package supervisor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"

	"github.com/coder/websocket"
	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
)

// An answer_submit frame carries an answer a turn's harness accepted through its answer-tool endpoint. The supervisor
// treats it exactly like a final answer seen on stdout: it journals the candidate with RecordAnswer under the turn's
// answer revision, sends the answer frame, and answers answer_submit_result once the server's receipt for that revision
// arrives — the same RecordAnswer → answer → ApplyAnswer → receipt chain as stdout, so a replay sends the answer too.

// answerSubmitReceiptWait bounds how long the handler waits for the server's receipt after its answer frame. The server
// answers a settled answer immediately; the bound exists so a connection that dies between the two frames cannot hold
// the harness's tool call for good.
var answerSubmitReceiptWait = 2 * time.Minute

// answerSubmitWaiter is one pending answer_submit: the receipt channel the server's receipt case feeds.
type answerSubmitWaiter struct {
	turnID    string
	answerRev int
	receipts  chan protocol.ReceiptBody
}

// answerSubmitResult builds the frame that answers one answer_submit.
func answerSubmitResult(request protocol.Frame, result, digest, message string) protocol.Frame {
	return protocol.Frame{V: protocol.Version, Type: protocol.AnswerSubmitResult, ReqID: request.ReqID, AgentID: request.AgentID,
		TurnID: request.TurnID, Result: result, Digest: digest, Message: message}
}

// handleAnswerSubmit applies one answer_submit frame and returns the result frame for it. The turn must still be this
// supervisor's active turn for the agent; the candidate journals under the turn's answer revision (0 normal, 1
// correction, the same slots a stdout answer uses), so a second, different candidate is a conflict and the first durable
// answer stands whichever path submitted it.
func (c *Client) handleAnswerSubmit(ctx context.Context, conn *websocket.Conn, frame protocol.Frame) protocol.Frame {
	c.mu.Lock()
	info := c.activeTurns[frame.AgentID]
	_, tracked := c.desired[frame.AgentID]
	ok := tracked && c.active[frame.AgentID] == frame.TurnID && info.turnID == frame.TurnID && info.answerAccepted != nil
	mode, answerTool := info.mode, info.answerTool
	generation := frame.Generation
	if ok {
		generation = c.desired[frame.AgentID].Generation
	}
	c.mu.Unlock()
	if !ok || generation != frame.Generation {
		return answerSubmitResult(frame, "not_running", "", "")
	}
	if frame.Candidate == "" {
		return answerSubmitResult(frame, "error", "", "the answer carries no candidate")
	}
	sum := sha256.Sum256([]byte(frame.Candidate))
	digest := hex.EncodeToString(sum[:])
	answerRev := 0
	if mode == adapter.ModeCorrection {
		answerRev = 1
	}
	if _, err := c.Journal.RecordAnswer(ctx, frame.TurnID, answerRev, digest, json.RawMessage(frame.Candidate), answerTool); err != nil {
		if errors.Is(err, ErrJournalConflict) {
			return answerSubmitResult(frame, "conflict", digest, "")
		}
		c.report("an answer submit could not be journaled", err)
		return answerSubmitResult(frame, "error", digest, "the answer could not be journaled")
	}
	// The answer is durable: the turn's idle watchdog ends here, the way a stdout answer's does, and the answer-stop
	// grace becomes the only deadline left.
	c.signalAnswerAccepted(frame.AgentID, frame.TurnID)
	answer := protocol.Frame{V: protocol.Version, Type: protocol.Answer, AgentID: frame.AgentID, Generation: generation,
		TurnID: frame.TurnID, AnswerRev: answerRev, Digest: digest, Candidate: frame.Candidate, AnswerTool: &answerTool}
	if err := c.send(ctx, conn, answer); err != nil {
		// The answer is journaled, so a reconnect replays it; the failed send is the connection's fault.
		c.unsent(err)
		return answerSubmitResult(frame, "error", digest, "the answer could not be sent")
	}
	receipt, ok := c.waitAnswerSubmitReceipt(ctx, frame.ReqID, frame.TurnID, answerRev)
	if !ok {
		return answerSubmitResult(frame, "error", digest, "the server's receipt for the answer never arrived")
	}
	return answerSubmitResult(frame, receipt.Result, digest, "")
}

// waitAnswerSubmitReceipt registers the pending submit and waits for the receipt case to feed it.
func (c *Client) waitAnswerSubmitReceipt(ctx context.Context, reqID, turnID string, answerRev int) (protocol.ReceiptBody, bool) {
	waiter := &answerSubmitWaiter{turnID: turnID, answerRev: answerRev, receipts: make(chan protocol.ReceiptBody, 1)}
	c.answerSubmitMu.Lock()
	if c.answerSubmitWaiters == nil {
		c.answerSubmitWaiters = make(map[string]*answerSubmitWaiter)
	}
	c.answerSubmitWaiters[reqID] = waiter
	c.answerSubmitMu.Unlock()
	defer func() {
		c.answerSubmitMu.Lock()
		delete(c.answerSubmitWaiters, reqID)
		c.answerSubmitMu.Unlock()
	}()
	timer := time.NewTimer(answerSubmitReceiptWait)
	defer timer.Stop()
	select {
	case receipt := <-waiter.receipts:
		return receipt, true
	case <-ctx.Done():
		return protocol.ReceiptBody{}, false
	case <-timer.C:
		return protocol.ReceiptBody{}, false
	}
}

// signalAnswerSubmitWaiters feeds a recorded receipt to the answer_submit that waits for it. Called from the read loop's
// receipt case, after the receipt is in the journal.
func (c *Client) signalAnswerSubmitWaiters(receipt protocol.ReceiptBody) {
	c.answerSubmitMu.Lock()
	defer c.answerSubmitMu.Unlock()
	for reqID, waiter := range c.answerSubmitWaiters {
		if waiter.turnID == receipt.TurnID && waiter.answerRev == receipt.AnswerRev {
			delete(c.answerSubmitWaiters, reqID)
			select {
			case waiter.receipts <- receipt:
			default:
			}
		}
	}
}

// signalAnswerAccepted closes the turn's answerAccepted channel once, so the turn's loop applies the transition a stdout
// answer applies. The caller holds nothing; the channel is only ever closed here, under c.mu.
func (c *Client) signalAnswerAccepted(agentID, turnID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	info := c.activeTurns[agentID]
	if info.turnID != turnID || info.answerAccepted == nil {
		return
	}
	select {
	case <-info.answerAccepted:
	default:
		close(info.answerAccepted)
	}
}

// turnAnswerAccepted is the channel the turn's loop waits on for an endpoint answer. It exists from the turn's admission
// on, so a submit that arrives while the harness is still starting is not lost.
func (c *Client) turnAnswerAccepted(agentID, turnID string) <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	info := c.activeTurns[agentID]
	if info.turnID != turnID {
		return nil
	}
	return info.answerAccepted
}
