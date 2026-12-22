package server

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"log"
	"net/http"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/answer"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// answerSettledResults are the receipt results under which the submitted candidate stands durably: it was committed, or
// it is held (for its target or a requested correction) and a later step delivers it. The tool's success text is written
// for these and only these — never for a frame that was merely sent.
var answerSettledResults = map[string]bool{"committed": true, "held": true, "correction_requested": true, "superseded": true}

// agentTurnAnswer is POST /api/agent/turns/{turn}/answer, the endpoint behind the submit_answer tool of a turn's HTTP MCP
// connection. The agent's key authenticates the caller; the turn must be the agent's one open running turn, owned by the
// supervisor instance the answer is routed to. The server validates the binding before anything is sent, journals nothing
// itself, and resolves the call only after the supervisor's answer_submit_result, verified against the receipt the
// server's own answer settlement wrote. A supervisor that did not declare supports_answer_submit is not routed: the
// endpoint answers unrouted and the tool behaves as it does today, with the answer travelling on stdout.
func (s *Server) agentTurnAnswer(w http.ResponseWriter, r *http.Request) {
	turn := r.PathValue("turn")
	if turn == "" || len(turn) > 100 {
		apiError(w, http.StatusBadRequest, "invalid_request", "invalid turn")
		return
	}
	candidate, err := io.ReadAll(io.LimitReader(r.Body, answer.MaxAnswerBytes+1))
	if err != nil {
		apiError(w, http.StatusBadRequest, "invalid_request", "unreadable answer")
		return
	}
	if len(candidate) > answer.MaxAnswerBytes {
		apiError(w, http.StatusRequestEntityTooLarge, "answer_too_large", "answer too large (max 2 MiB)")
		return
	}
	if len(bytes.TrimSpace(candidate)) == 0 {
		apiError(w, http.StatusBadRequest, "invalid_request", "empty answer")
		return
	}
	caller := agentToolCaller(r)
	targetAgent, mode, exec, journalID, turnGeneration, err := s.Store.TurnAnswerTarget(r.Context(), turn)
	if errors.Is(err, sql.ErrNoRows) {
		apiError(w, http.StatusNotFound, "no_open_turn", "no such open turn")
		return
	}
	if err != nil {
		fail(w, err)
		return
	}
	if targetAgent != caller.ID {
		apiError(w, http.StatusForbidden, "forbidden", "the turn belongs to another agent")
		return
	}
	if exec != "running" {
		apiError(w, http.StatusConflict, "no_open_turn", "the turn is not running")
		return
	}
	running, err := s.Store.RunningTurnID(r.Context(), caller.ID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		fail(w, err)
		return
	}
	if running != turn {
		apiError(w, http.StatusConflict, "no_open_turn", "the turn is not the agent's open running turn")
		return
	}
	agentRuntime, err := s.Store.AgentRuntimeByID(r.Context(), caller.ID)
	if err != nil {
		fail(w, err)
		return
	}
	if turnGeneration != agentRuntime.Generation {
		// The turn was dispatched for a generation the agent has since left (a switch or a restart): it is no longer the
		// agent's current turn, the same refusal a misplaced answer frame meets.
		apiError(w, http.StatusConflict, "no_open_turn", "the turn is not the agent's open running turn")
		return
	}
	conn, err := s.machineForOwner(agentRuntime.MachineID, journalID)
	if err != nil {
		// The turn's supervisor is not connected: nothing was sent and nothing is recorded, so the tool may submit
		// again once the supervisor is back.
		w.Header().Set("Retry-After", "1")
		apiError(w, http.StatusServiceUnavailable, "answer_submit_unavailable", "the turn's supervisor is not connected")
		return
	}
	if !conn.supportsAnswerSubmit {
		// No routed path: the tool answers as it does today and the answer travels on stdout.
		writeJSON(w, http.StatusOK, map[string]any{"routed": false})
		return
	}
	// Recheck the owner now that the connection is located: a turn-end or reassignment between the two reads must not
	// send the candidate to a supervisor that no longer owns the turn.
	owner, err := s.Store.TurnOwner(r.Context(), turn)
	if err != nil {
		fail(w, err)
		return
	}
	if owner != conn.journalID {
		w.Header().Set("Retry-After", "1")
		apiError(w, http.StatusServiceUnavailable, "answer_submit_unavailable", "the turn's supervisor is changing")
		return
	}
	sum := sha256.Sum256(candidate)
	digest := hex.EncodeToString(sum[:])
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		fail(w, err)
		return
	}
	reqID := hex.EncodeToString(nonce[:])
	frame := protocol.Frame{V: protocol.Version, Type: protocol.AnswerSubmit, ReqID: reqID, AgentID: caller.ID,
		Generation: turnGeneration, TurnID: turn, Digest: digest, Candidate: string(candidate)}
	// A candidate within the body bound can still encode past the machine frame limit (JSON escaping alone can grow it
	// beyond it), and a supervisor dropping the connection over an oversized frame would kill the turn's whole path:
	// refuse here, before anything is sent.
	encoded, err := json.Marshal(frame)
	if err != nil {
		fail(w, err)
		return
	}
	if len(encoded) > protocol.MaxMachineFrameBytes {
		apiError(w, http.StatusRequestEntityTooLarge, "answer_too_large", "the answer does not fit a machine frame")
		return
	}
	channel := make(chan protocol.Frame, 1)
	conn.harnessMu.Lock()
	if conn.pathPending == nil {
		conn.pathPending = make(map[string]chan protocol.Frame)
	}
	conn.pathPending[reqID] = channel
	conn.harnessMu.Unlock()
	defer func() { conn.harnessMu.Lock(); delete(conn.pathPending, reqID); conn.harnessMu.Unlock() }()
	if err := conn.send(frame); err != nil {
		apiError(w, http.StatusServiceUnavailable, "answer_submit_unavailable", "the turn's supervisor is not connected")
		return
	}
	// The bound exists so a silent or dying supervisor cannot hold the harness's tool call open for good; tests shorten
	// the field, zero keeps the two-minute default.
	wait := s.answerSubmitWait
	if wait <= 0 {
		wait = 2 * time.Minute
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case frame := <-channel:
		s.resolveAnswerSubmit(w, r, turn, mode, frame)
	case <-conn.done:
		apiError(w, http.StatusServiceUnavailable, "answer_submit_unavailable", "the turn's supervisor disconnected")
	case <-r.Context().Done():
		log.Printf("machine %s: answer submit abandoned: agent=%s turn=%s", conn.id, caller.ID, turn)
	case <-timer.C:
		apiError(w, http.StatusGatewayTimeout, "answer_submit_unavailable", "the turn's supervisor did not answer")
	}
}

// resolveAnswerSubmit verifies the supervisor's answer_submit_result against the receipt the server's own answer
// settlement wrote for the turn, then answers the tool call: success only for a result under which the candidate stands.
func (s *Server) resolveAnswerSubmit(w http.ResponseWriter, r *http.Request, turn, mode string, frame protocol.Frame) {
	if frame.Result == "not_running" {
		apiError(w, http.StatusConflict, "no_open_turn", "the turn is no longer running on its supervisor")
		return
	}
	rev := 0
	if mode == "correction" {
		rev = 1
	}
	storedDigest, resultJSON, err := s.Store.ReceiptByTurn(r.Context(), turn, rev)
	if err != nil {
		// A conflict report with no receipt row still means a different durable candidate won: answer the conflict the
		// harness expects instead of masking it as a failed submit.
		if errors.Is(err, sql.ErrNoRows) && frame.Result == "conflict" {
			apiError(w, http.StatusConflict, "answer_conflict", "a different answer is already recorded for this turn: the first durable candidate wins")
			return
		}
		log.Printf("answer submit: no receipt to verify: turn=%s rev=%d result=%q: %v", turn, rev, frame.Result, err)
		apiError(w, http.StatusBadGateway, "answer_submit_failed", "the submitted answer left no verifiable receipt")
		return
	}
	var receipt store.AnswerReceipt
	if err := json.Unmarshal([]byte(resultJSON), &receipt); err != nil {
		apiError(w, http.StatusBadGateway, "answer_submit_failed", "the submitted answer's receipt is unreadable")
		return
	}
	if storedDigest == frame.Digest && answerSettledResults[receipt.Result] {
		// The stored digest is the submitted one: the candidate stands durably whatever the supervisor reported, a stale
		// conflict report included — the same digest replays idempotently, it never conflicts with itself.
		writeJSON(w, http.StatusOK, map[string]any{"routed": true, "result": receipt.Result})
		return
	}
	if frame.Result == "conflict" {
		// A different candidate is already durably recorded for the revision; the harness sees a failed tool result.
		apiError(w, http.StatusConflict, "answer_conflict", "a different answer is already recorded for this turn: the first durable candidate wins")
		return
	}
	if storedDigest != frame.Digest || receipt.Result != frame.Result {
		log.Printf("answer submit: receipt mismatch: turn=%s rev=%d result=%q stored=%q digest=%s", turn, rev, frame.Result, receipt.Result, storedDigest)
		apiError(w, http.StatusBadGateway, "answer_submit_failed", "the submitted answer's receipt does not match the supervisor's report")
		return
	}
	if !answerSettledResults[receipt.Result] {
		log.Printf("answer submit: unsettled receipt: turn=%s rev=%d result=%q", turn, rev, receipt.Result)
		apiError(w, http.StatusBadGateway, "answer_submit_failed", "the submitted answer was not settled: "+receipt.Result)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"routed": true, "result": receipt.Result})
}
