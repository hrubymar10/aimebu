package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/agenttools"
	"github.com/hrubymar10/aimebu/v2/internal/answer"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// The answer-submit endpoint: a harness that accepted its answer through the submit_answer tool must see the tool's
// success only after the server's durable receipt exists, with the answer travelling the same answer → ApplyAnswer →
// receipt chain as a stdout answer.

func candidateFor(roomID string) string {
	return `{"messages":[{"room":"` + roomID + `","body":"done"}]}`
}

func answerOtherCandidateFor(roomID string) string {
	return `{"messages":[{"room":"` + roomID + `","body":"different"}]}`
}

// answerSubmitFixture is one agent with one running turn owned by the stand-in supervisor journal, with the agent's key.
func answerSubmitFixture(t *testing.T) (*fixture, store.Agent, store.Turn, string) {
	t.Helper()
	f := newFixture(t)
	agent, turn, _, _ := f.execution(t)
	const owner = "jrnl_answer"
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE turn SET exec='running', journal_id=? WHERE id=?`, owner, turn.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	key, err := f.srv.Auth.IssueAgentKey(t.Context(), agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	return f, agent, turn, key
}

// installAnswerMachine puts a stand-in connection for the agent's machine in place. answerSubmit, when set, plays the
// supervisor for each answer_submit frame: it applies the answer through the real machine route, reads the receipt the
// server sends back for it, and answers the frame the way a supervisor that journaled the answer would.
func installAnswerMachine(t *testing.T, f *fixture, supported, answerSubmit bool) (*machineConn, chan protocol.Frame, func()) {
	t.Helper()
	const owner = "jrnl_answer"
	machine := &machineConn{id: f.machineID, journalID: owner, sendQueue: make(chan protocol.Frame, 32), done: make(chan struct{}), bound: map[string]int{}, supportsAnswerSubmit: supported}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = machine
	f.srv.machineMu.Unlock()
	frames := make(chan protocol.Frame, 8)
	truth := true
	go func() {
		for {
			select {
			case frame := <-machine.sendQueue:
				frames <- frame
				if frame.Type != protocol.AnswerSubmit || !answerSubmit {
					continue
				}
				applied := protocol.Frame{V: protocol.Version, Type: protocol.Answer, AgentID: frame.AgentID, Generation: frame.Generation,
					TurnID: frame.TurnID, AnswerRev: 0, Digest: frame.Digest, Candidate: frame.Candidate, AnswerTool: &truth}
				if err := f.srv.handleAgentFrame(context.Background(), machine, applied, nil); err != nil {
					t.Errorf("apply the submitted answer: %v", err)
					return
				}
				select {
				case receipt := <-machine.sendQueue:
					frames <- receipt
					machine.harnessMu.Lock()
					waiter := machine.pathPending[frame.ReqID]
					machine.harnessMu.Unlock()
					if waiter != nil {
						waiter <- protocol.Frame{V: protocol.Version, Type: protocol.AnswerSubmitResult, ReqID: frame.ReqID, Result: receipt.Result, Digest: receipt.Digest}
					}
				case <-time.After(waitGuard):
					dumpGoroutines("the server never receipted the submitted answer")
					t.Errorf("the server never receipted the submitted answer within %s (the goroutines are on stderr)", waitGuard)
				case <-machine.done:
					return
				}
			case <-machine.done:
				return
			}
		}
	}()
	closeMachine := sync.OnceFunc(func() { close(machine.done) })
	t.Cleanup(closeMachine)
	return machine, frames, closeMachine
}

// mcpSubmitAnswer calls submit_answer through the server's HTTP MCP endpoint with the turn parameter a harness that
// offers the tool appends, and returns the text of the tool result.
func mcpSubmitAnswer(t *testing.T, f *fixture, key, turnID, candidate string) string {
	t.Helper()
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"submit_answer","arguments":` + candidate + `}}`
	req, err := http.NewRequest(http.MethodPost, f.http.URL+"/api/agent/mcp?answer_tool=1&turn="+turnID, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var decoded struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil || len(decoded.Result.Content) == 0 {
		t.Fatalf("MCP answer %s: %v", raw, err)
	}
	return decoded.Result.Content[len(decoded.Result.Content)-1].Text
}

func TestAnswerSubmitThroughEndpointIsDurableBeforeTheToolSucceeds(t *testing.T) {
	t.Parallel()
	f, agent, turn, key := answerSubmitFixture(t)
	candidate := candidateFor(f.room.ID)
	_, frames, _ := installAnswerMachine(t, f, true, true)
	text := mcpSubmitAnswer(t, f, key, turn.ID, candidate)
	if text != answerSubmitAcceptedText() {
		t.Fatalf("tool result %q, want the accepted text after the durable receipt", text)
	}
	select {
	case frame := <-frames:
		if frame.Type != protocol.AnswerSubmit || frame.AgentID != agent.ID || frame.TurnID != turn.ID ||
			frame.Digest != answerDigest(candidate) || frame.Candidate != candidate || frame.ReqID == "" {
			t.Fatalf("frame sent to the machine: %+v", frame)
		}
	default:
		t.Fatal("no answer_submit frame reached the machine before the tool returned")
	}
	digest, resultJSON, err := f.db.ReceiptByTurn(t.Context(), turn.ID, 0)
	if err != nil {
		t.Fatalf("the submitted answer left no durable receipt: %v", err)
	}
	if digest != answerDigest(candidate) {
		t.Fatalf("receipt digest %q, want the submitted candidate's", digest)
	}
	var receipt store.AnswerReceipt
	if err := json.Unmarshal([]byte(resultJSON), &receipt); err != nil || receipt.Result != "committed" {
		t.Fatalf("receipt %s %v", resultJSON, err)
	}
}

func TestAnswerSubmitMixedVersionOldSupervisorBehavesAsToday(t *testing.T) {
	t.Parallel()
	f, _, turn, key := answerSubmitFixture(t)
	candidate := candidateFor(f.room.ID)
	// A supervisor that did not declare supports_answer_submit: its connection is never routed.
	_, frames, _ := installAnswerMachine(t, f, false, false)
	text := mcpSubmitAnswer(t, f, key, turn.ID, candidate)
	if text != answerSubmitAcceptedText() {
		t.Fatalf("tool result %q, want today's accepted text", text)
	}
	select {
	case frame := <-frames:
		t.Fatalf("an old supervisor's connection was sent %+v", frame)
	default:
	}
	if _, _, err := f.db.ReceiptByTurn(t.Context(), turn.ID, 0); err == nil {
		t.Fatal("an unrouted submit left a durable receipt")
	}
}

func TestAnswerSubmitConflictFirstCandidateWins(t *testing.T) {
	t.Parallel()
	f, _, turn, key := answerSubmitFixture(t)
	candidate := candidateFor(f.room.ID)
	installAnswerMachine(t, f, true, true)
	if text := mcpSubmitAnswer(t, f, key, turn.ID, candidate); text != answerSubmitAcceptedText() {
		t.Fatalf("first candidate: %q", text)
	}
	other := answerOtherCandidateFor(f.room.ID)
	text := mcpSubmitAnswer(t, f, key, turn.ID, other)
	if !strings.Contains(text, "already recorded") || strings.Contains(text, "HTTP") {
		t.Fatalf("second candidate answered %q, want the conflict message, not a leaked error body", text)
	}
	digest, _, err := f.db.ReceiptByTurn(t.Context(), turn.ID, 0)
	if err != nil || digest != answerDigest(candidate) {
		t.Fatalf("the recorded answer changed: digest=%q %v", digest, err)
	}
}

func TestAnswerSubmitRefusesTurnsItMustNotAnswer(t *testing.T) {
	t.Parallel()
	f, _, turn, key := answerSubmitFixture(t)
	candidate := candidateFor(f.room.ID)
	installAnswerMachine(t, f, true, true)
	// A turn that is not running (a replayed URL from an old process) is refused.
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE turn SET exec='exited' WHERE id=?`, turn.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if text := mcpSubmitAnswer(t, f, key, turn.ID, candidate); strings.Contains(text, "Answer accepted") {
		t.Fatalf("an ended turn's submit answered %q", text)
	}
	// A second agent's running turn is refused for the first agent's key.
	foreign := otherRunningTurn(t, f, "")
	if text := mcpSubmitAnswer(t, f, key, foreign, candidate); strings.Contains(text, "Answer accepted") {
		t.Fatalf("a foreign turn's submit answered %q", text)
	}
}

// otherRunningTurn inserts a second agent with its own session and running turn and returns the turn id.
func otherRunningTurn(t *testing.T, f *fixture, _ string) string {
	t.Helper()
	ctx := t.Context()
	other, err := f.db.CreateAgent(ctx, store.Agent{Slug: "worker-2", ProjectID: f.project.ID, RoleID: "role_t6", Tool: "fake", Variant: "test", Model: "test", Provider: "test", MachineID: f.machineID, CheckoutID: "chk_t6", KeyHash: "pending", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.AddMember(ctx, f.room.ID, "agent", other.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES ('ses_answer2',?,0,'fresh_with_history','2026-10-13T00:00:00.000000000Z')`, other.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	turn, err := f.db.RecordTurn(ctx, store.Turn{AgentID: other.ID, SessionID: "ses_answer2", Generation: 0, RoomID: f.room.ID, Attempt: 1, Mode: "normal", Exec: "running"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE turn SET journal_id='jrnl_answer' WHERE id=?`, turn.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if turn.ID == "" {
		t.Fatalf("turn %+v", turn)
	}
	return turn.ID
}

// A submit whose supervisor disappears before it answers must not hang the tool call: the pending reply is dropped with
// the connection and the tool gets an error, never a silent acceptance.
func TestAnswerSubmitPendingReplyEndsWithTheConnection(t *testing.T) {
	t.Parallel()
	f, _, turn, key := answerSubmitFixture(t)
	candidate := candidateFor(f.room.ID)
	f.srv.answerSubmitWait = 300 * time.Millisecond
	machine, frames, closeMachine := installAnswerMachine(t, f, true, false)
	_ = machine
	done := make(chan string, 1)
	go func() { done <- mcpSubmitAnswer(t, f, key, turn.ID, candidate) }()
	select {
	case frame := <-frames:
		if frame.Type != protocol.AnswerSubmit {
			t.Fatalf("frame %+v", frame)
		}
	case <-time.After(waitGuard):
		timedOut(t, "the answer_submit frame reaching the machine", waitGuard)
	}
	// The stand-in supervisor dies without answering.
	closeMachine()
	select {
	case got := <-done:
		if strings.Contains(got, "Answer accepted") {
			t.Fatalf("a submit whose supervisor died answered %q", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the tool call outlived its supervisor's connection")
	}
}

func answerDigest(candidate string) string {
	sum := sha256.Sum256([]byte(candidate))
	return hex.EncodeToString(sum[:])
}

func answerSubmitAcceptedText() string {
	return agenttools.AnswerAccepted
}

// answerSubmitFixtureGens is answerSubmitFixture with the agent and its turn moved to the given generations before the
// agent's key is issued, the way a switch or a restart leaves the world: a new key bound to the agent's new generation,
// while a turn still running under the old one keeps its own row's generation.
func answerSubmitFixtureGens(t *testing.T, agentGeneration, turnGeneration int) (*fixture, store.Agent, store.Turn, string) {
	t.Helper()
	f := newFixture(t)
	agent, turn, _, _ := f.execution(t)
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE agent SET generation=? WHERE id=?`, agentGeneration, agent.ID); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE turn SET generation=? WHERE id=?`, turnGeneration, turn.ID); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE turn SET exec='running', journal_id=? WHERE id=?`, "jrnl_answer", turn.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	key, err := f.srv.Auth.IssueAgentKey(t.Context(), agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	return f, agent, turn, key
}

// TestAnswerSubmitCarriesTheTurnGeneration routes a submit whose agent and turn sit at generation 1: the frame must
// carry that generation, and a stand-in supervisor that checks it the way the real one does answers the tool.
func TestAnswerSubmitCarriesTheTurnGeneration(t *testing.T) {
	t.Parallel()
	f, agent, turn, key := answerSubmitFixtureGens(t, 1, 1)
	candidate := candidateFor(f.room.ID)
	_, frames, _ := installAnswerMachine(t, f, true, true)
	text := mcpSubmitAnswer(t, f, key, turn.ID, candidate)
	if text != answerSubmitAcceptedText() {
		t.Fatalf("tool result %q, want the accepted text after the durable receipt", text)
	}
	select {
	case frame := <-frames:
		if frame.Type != protocol.AnswerSubmit || frame.AgentID != agent.ID || frame.TurnID != turn.ID {
			t.Fatalf("frame sent to the machine: %+v", frame)
		}
		if frame.Generation != 1 {
			t.Fatalf("answer_submit frame generation %d, want the turn's 1", frame.Generation)
		}
	default:
		t.Fatal("no answer_submit frame reached the machine")
	}
}

// TestAnswerSubmitRefusesAStaleGenerationTurn routes a submit whose turn row names a generation the agent has moved off
// (the turn is still running under its old generation): the turn is not the agent's current one, the frame is never sent.
func TestAnswerSubmitRefusesAStaleGenerationTurn(t *testing.T) {
	t.Parallel()
	f, _, turn, key := answerSubmitFixtureGens(t, 1, 0)
	machine, frames, _ := installAnswerMachine(t, f, true, true)
	text := mcpSubmitAnswer(t, f, key, turn.ID, candidateFor(f.room.ID))
	if text == answerSubmitAcceptedText() {
		t.Fatalf("a stale-generation turn was answered: %q", text)
	}
	if len(frames) != 0 {
		t.Fatalf("%d frames reached the machine, want none for a stale-generation turn", len(frames))
	}
	_ = machine
	// The refusal answers nothing: the turn keeps running under its own generation.
	var exec string
	if err := f.db.DoctorReadDB().QueryRowContext(t.Context(), `SELECT exec FROM turn WHERE id=?`, turn.ID).Scan(&exec); err != nil {
		t.Fatal(err)
	}
	if exec != "running" {
		t.Fatalf("a refused stale-generation submit left the turn %q, want running", exec)
	}
}

// postAgentAnswer posts a raw candidate to the turn's answer endpoint the way the tool does, and returns the status,
// the Retry-After header and the body.
func postAgentAnswer(t *testing.T, f *fixture, key, turnID, candidate string) (int, string, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, f.http.URL+"/api/agent/turns/"+turnID+"/answer", strings.NewReader(candidate))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get("Retry-After"), string(raw)
}

// TestAnswerSubmitRefusesAnOversizedFrame submits a candidate within the 2 MiB body bound whose encoded frame passes
// the machine read limit (backslashes double under JSON escaping): the endpoint refuses it with answer_too_large and
// nothing reaches the machine connection, which an oversized frame would have torn down.
func TestAnswerSubmitRefusesAnOversizedFrame(t *testing.T) {
	t.Parallel()
	f, _, turn, key := answerSubmitFixture(t)
	_, frames, _ := installAnswerMachine(t, f, true, true)
	candidate := strings.Repeat("\\", answer.MaxAnswerBytes-1)
	status, _, body := postAgentAnswer(t, f, key, turn.ID, candidate)
	if status != http.StatusRequestEntityTooLarge || !strings.Contains(body, "answer_too_large") {
		t.Fatalf("an oversized frame submit answered HTTP %d %q, want 413 answer_too_large", status, body)
	}
	if len(frames) != 0 {
		t.Fatalf("%d frames reached the machine for an oversized frame", len(frames))
	}
	if _, _, err := f.db.ReceiptByTurn(t.Context(), turn.ID, 0); err == nil {
		t.Fatal("an oversized frame submit left a durable receipt")
	}
}

// TestAnswerSubmitWithoutASupervisorConnectionIsUnavailable submits while the turn's supervisor is not connected at
// all: the endpoint answers 503 with Retry-After — nothing was sent, so the tool may submit again — and only a
// connected supervisor without supports_answer_submit keeps the unrouted answer.
func TestAnswerSubmitWithoutASupervisorConnectionIsUnavailable(t *testing.T) {
	t.Parallel()
	f, _, turn, key := answerSubmitFixture(t)
	status, retryAfter, body := postAgentAnswer(t, f, key, turn.ID, candidateFor(f.room.ID))
	if status != http.StatusServiceUnavailable || !strings.Contains(body, "answer_submit_unavailable") {
		t.Fatalf("a submit with no supervisor connection answered HTTP %d %q, want 503 answer_submit_unavailable", status, body)
	}
	if retryAfter == "" {
		t.Fatal("a 503 for a missing supervisor connection carries no Retry-After")
	}
}

// installAnswerMachineReporting is installAnswerMachine whose stand-in answers every answer_submit with the given
// result, whatever the receipt its own answer application produced.
func installAnswerMachineReporting(t *testing.T, f *fixture, result string) chan protocol.Frame {
	t.Helper()
	const owner = "jrnl_answer"
	machine := &machineConn{id: f.machineID, journalID: owner, sendQueue: make(chan protocol.Frame, 32), done: make(chan struct{}), bound: map[string]int{}, supportsAnswerSubmit: true}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = machine
	f.srv.machineMu.Unlock()
	frames := make(chan protocol.Frame, 8)
	truth := true
	go func() {
		for {
			select {
			case frame := <-machine.sendQueue:
				frames <- frame
				if frame.Type != protocol.AnswerSubmit {
					continue
				}
				applied := protocol.Frame{V: protocol.Version, Type: protocol.Answer, AgentID: frame.AgentID, Generation: frame.Generation,
					TurnID: frame.TurnID, AnswerRev: 0, Digest: frame.Digest, Candidate: frame.Candidate, AnswerTool: &truth}
				if err := f.srv.handleAgentFrame(context.Background(), machine, applied, nil); err != nil {
					t.Errorf("apply the submitted answer: %v", err)
					return
				}
				machine.harnessMu.Lock()
				waiter := machine.pathPending[frame.ReqID]
				machine.harnessMu.Unlock()
				if waiter != nil {
					waiter <- protocol.Frame{V: protocol.Version, Type: protocol.AnswerSubmitResult, ReqID: frame.ReqID,
						TurnID: frame.TurnID, Result: result, Digest: frame.Digest}
				}
			case <-machine.done:
				return
			}
		}
	}()
	t.Cleanup(func() { close(machine.done) })
	return frames
}

// TestAnswerSubmitConflictOnTheStoredDigestIsTheDurableAnswer submits the digest the server's own receipt already
// records while the supervisor reports a conflict: the submitted candidate is the durable answer, so the tool sees the
// accepted text, never a conflict against itself.
func TestAnswerSubmitConflictOnTheStoredDigestIsTheDurableAnswer(t *testing.T) {
	t.Parallel()
	f, _, turn, key := answerSubmitFixture(t)
	installAnswerMachineReporting(t, f, "conflict")
	text := mcpSubmitAnswer(t, f, key, turn.ID, candidateFor(f.room.ID))
	if text != answerSubmitAcceptedText() {
		t.Fatalf("a conflict report on the stored digest answered %q, want the durable answer's success", text)
	}
	digest, resultJSON, err := f.db.ReceiptByTurn(t.Context(), turn.ID, 0)
	if err != nil {
		t.Fatalf("the submitted answer left no durable receipt: %v", err)
	}
	var receipt store.AnswerReceipt
	if err := json.Unmarshal([]byte(resultJSON), &receipt); err != nil || receipt.Result != "committed" {
		t.Fatalf("receipt %s %v", resultJSON, err)
	}
	if digest != answerDigest(candidateFor(f.room.ID)) {
		t.Fatalf("receipt digest %q, want the submitted candidate's", digest)
	}
}

// installAnswerMachineConflictingWithoutJournaling is a stand-in supervisor that reports conflict for every
// answer_submit without applying the candidate: no answer frame, no receipt — the state of a conflict report that
// outruns the first candidate's receipt (parallel submits, or the second result racing the first answer frame).
func installAnswerMachineConflictingWithoutJournaling(t *testing.T, f *fixture) chan protocol.Frame {
	t.Helper()
	const owner = "jrnl_answer"
	machine := &machineConn{id: f.machineID, journalID: owner, sendQueue: make(chan protocol.Frame, 32), done: make(chan struct{}), bound: map[string]int{}, supportsAnswerSubmit: true}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = machine
	f.srv.machineMu.Unlock()
	frames := make(chan protocol.Frame, 8)
	go func() {
		for {
			select {
			case frame := <-machine.sendQueue:
				frames <- frame
				if frame.Type != protocol.AnswerSubmit {
					continue
				}
				machine.harnessMu.Lock()
				waiter := machine.pathPending[frame.ReqID]
				machine.harnessMu.Unlock()
				if waiter != nil {
					waiter <- protocol.Frame{V: protocol.Version, Type: protocol.AnswerSubmitResult, ReqID: frame.ReqID,
						TurnID: frame.TurnID, Result: "conflict", Digest: frame.Digest}
				}
			case <-machine.done:
				return
			}
		}
	}()
	t.Cleanup(func() { close(machine.done) })
	return frames
}

// TestAnswerSubmitConflictWithoutAReceiptIsAConflict submits against a supervisor that reports conflict while no receipt
// exists yet for the revision: the endpoint answers 409 answer_conflict, not a 502 that masks the conflict, and the tool
// sees the conflict message.
func TestAnswerSubmitConflictWithoutAReceiptIsAConflict(t *testing.T) {
	t.Parallel()
	f, _, turn, key := answerSubmitFixture(t)
	installAnswerMachineConflictingWithoutJournaling(t, f)
	status, _, body := postAgentAnswer(t, f, key, turn.ID, candidateFor(f.room.ID))
	if status != http.StatusConflict || !strings.Contains(body, "answer_conflict") {
		t.Fatalf("a conflict report with no receipt answered HTTP %d %q, want 409 answer_conflict", status, body)
	}
	if _, _, err := f.db.ReceiptByTurn(t.Context(), turn.ID, 0); err == nil {
		t.Fatal("a conflict report with no journaling left a durable receipt")
	}
}
