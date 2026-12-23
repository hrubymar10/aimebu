package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/getsentry/sentry-go"
	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
	"github.com/hrubymar10/aimebu/v2/internal/telemetry"
)

// executionWith is fixture.execution for a second distinct agent: unique checkout, session, role, message and turn IDs.
func (f *fixture) executionWith(t *testing.T, suffix string) (store.Agent, store.Turn, store.Note, protocol.Delivery) {
	t.Helper()
	if f.project.ID == "" {
		f.seed()
	}
	ctx := context.Background()
	checkoutID := "chk_" + suffix
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES (?,?,?,?)`, checkoutID, f.project.ID, f.machineID, filepath.Join(f.project.Folder, "chk_"+suffix))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	agent, err := f.db.CreateAgent(ctx, store.Agent{Slug: "worker-" + suffix, ProjectID: f.project.ID, RoleID: "role_worker_default", Tool: "fake", Variant: "test", Model: "test", Provider: "test", MachineID: f.machineID, CheckoutID: checkoutID, KeyHash: "pending-" + suffix, CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.AddMember(ctx, f.room.ID, "agent", agent.ID); err != nil {
		t.Fatal(err)
	}
	sessionID := "ses_" + suffix
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES (?,?,0,'fresh_with_history','2026-10-13T00:00:00.000000000Z')`, sessionID, agent.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	resp := f.request("POST", "/api/rooms/"+f.room.ID+"/messages", map[string]string{"body": "do a task " + suffix}, true)
	if resp.StatusCode != 201 {
		t.Fatalf("message status=%d", resp.StatusCode)
	}
	var message store.Message
	json.NewDecoder(resp.Body).Decode(&message)
	resp.Body.Close()
	note, err := f.db.NoteForAgentMessage(ctx, agent.ID, message.ID)
	if err != nil {
		t.Fatal(err)
	}
	turn, err := f.db.RecordTurn(ctx, store.Turn{AgentID: agent.ID, SessionID: sessionID, Generation: 0, RoomID: f.room.ID, Attempt: 1, Mode: "normal", Exec: "pending"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO turn_note(turn_id,note_id) VALUES (?,?)`, turn.ID, note.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	delivery := protocol.Delivery{AgentID: agent.ID, Generation: 0, DesiredRev: 0, TurnID: turn.ID, Mode: "normal", Agent: adapter.AgentSpec{ID: agent.ID, Tool: "fake", Variant: "test"}, Notes: []protocol.DeliveryNote{{NoteID: note.ID, RoomID: f.room.ID, MessageID: message.ID, Body: "do a task " + suffix, From: "owner"}}, Context: json.RawMessage(`{"role_body":"worker"}`)}
	return agent, turn, note, delivery
}

// dialLaneMachine sends hello with the given capability frame and reads hello_ack.
func dialLaneMachine(t *testing.T, f *fixture, journal string, hello protocol.Frame, agents []protocol.HelloAgent) (*websocket.Conn, protocol.Frame) {
	t.Helper()
	header := http.Header{}
	header.Set("X-Machine-ID", f.machineID)
	header.Set("Authorization", "Bearer "+f.machineKey)
	conn, _, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(f.http.URL, "http")+"/api/machine", &websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	hello.V = protocol.Version
	hello.Type = protocol.Hello
	hello.MachineID = f.machineID
	hello.JournalID = journal
	hello.Agents = agents
	writeCommandFrame(t, conn, hello)
	ack := readCommandFrame(t, conn, func(frame protocol.Frame) bool { return frame.Type == protocol.HelloAck })
	return conn, ack
}

type frameResult struct {
	frame protocol.Frame
	err   error
}

func waitFrameWithin(t *testing.T, conn *websocket.Conn, want func(protocol.Frame) bool, guard time.Duration, what string) protocol.Frame {
	t.Helper()
	ch := make(chan frameResult, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		for {
			_, raw, err := conn.Read(ctx)
			if err != nil {
				ch <- frameResult{err: err}
				return
			}
			var frame protocol.Frame
			if err := json.Unmarshal(raw, &frame); err != nil {
				ch <- frameResult{err: err}
				return
			}
			if want(frame) {
				ch <- frameResult{frame: frame}
				return
			}
		}
	}()
	select {
	case result := <-ch:
		if result.err != nil {
			t.Fatalf("%s: %v", what, result.err)
		}
		return result.frame
	case <-time.After(guard):
		t.Fatalf("%s did not arrive within %s", what, guard)
		return protocol.Frame{}
	}
}

func eventSourceIDs(t *testing.T, f *fixture, turnID, kind string) []string {
	t.Helper()
	var ids []string
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		rows, err := tx.QueryContextRows(`SELECT COALESCE(json_extract(payload_json,'$.source_event_id'),'') FROM event WHERE turn_id=? AND kind=? ORDER BY seq`, turnID, kind)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return ids
}

func countEvents(t *testing.T, f *fixture, agentID, kind string) int {
	t.Helper()
	count := 0
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		rows, err := tx.QueryContextRows(`SELECT COUNT(*) FROM event WHERE agent_id=? AND kind=?`, agentID, kind)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			return rows.Scan(&count)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return count
}

func taskAnswerRaw(t *testing.T, f *fixture, agentID, turnID string, generation int) ([]byte, string) {
	t.Helper()
	candidate := fmt.Sprintf(`{"messages":[{"room":%q,"body":"answer for %s"}]}`, f.room.ID, agentID)
	sum := sha256.Sum256([]byte(candidate))
	digest := hex.EncodeToString(sum[:])
	raw, err := json.Marshal(protocol.Frame{V: protocol.Version, Type: protocol.Answer, AgentID: agentID, Generation: generation,
		TurnID: turnID, AnswerRev: 0, Digest: digest, Candidate: candidate})
	if err != nil {
		t.Fatal(err)
	}
	return raw, digest
}

func waitCondition(t *testing.T, guard time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(guard)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// Red seam 1: a warm claim answered under 1 s while an answer commit is held in flight.
func TestWarmClaimAnsweredUnderOneSecondWhileAnswerCommitInFlight(t *testing.T) {
	f := newFixture(t)
	agent, turn, _, _ := f.execution(t)
	var saves atomic.Int64
	f.srv.saveWarmSeen = func(context.Context, string, string) error { saves.Add(1); return nil }
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	var enteredOnce sync.Once
	f.srv.applyAnswer = func(ctx context.Context, input store.AnswerInput) (store.AnswerReceipt, error) {
		enteredOnce.Do(func() { close(entered) })
		select {
		case <-release:
			return f.db.ApplyAnswer(ctx, input)
		case <-ctx.Done():
			return store.AnswerReceipt{}, ctx.Err()
		}
	}
	conn, _ := dialInstance(t, f, "red-warm-claim", "v1", nil, []protocol.HelloAgent{{AgentID: agent.ID, Generation: 0}})
	writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.WarmClaimFrame, ReqID: "claim-1", WarmSeq: 1, WarmCount: 1})
	readCommandFrame(t, conn, func(frame protocol.Frame) bool {
		return frame.Type == protocol.WarmClaimAckFrame && frame.ReqID == "claim-1"
	})
	if saves.Load() != 1 {
		t.Fatalf("initial warm claim saves=%d", saves.Load())
	}
	answerRaw, digest := taskAnswerRaw(t, f, agent.ID, turn.ID, 0)
	writeCtx, cancel := context.WithTimeout(t.Context(), machineWaitGuard)
	if err := conn.Write(writeCtx, websocket.MessageText, answerRaw); err != nil {
		cancel()
		t.Fatal(err)
	}
	cancel()
	select {
	case <-entered:
	case <-time.After(machineWaitGuard):
		t.Fatal("answer commit did not begin")
	}
	started := time.Now()
	writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.WarmClaimFrame, ReqID: "claim-2", WarmSeq: 2, WarmCount: 1})
	waitFrameWithin(t, conn, func(frame protocol.Frame) bool {
		return frame.Type == protocol.WarmClaimAckFrame && frame.ReqID == "claim-2"
	}, 3*time.Second, "warm_claim ack while answer is held")
	if elapsed := time.Since(started); elapsed >= time.Second {
		t.Fatalf("warm_claim ack took %s while answer commit was held", elapsed)
	}
	if saves.Load() != 1 {
		t.Fatalf("unchanged count should not rewrite the database: saves=%d", saves.Load())
	}
	unblock()
	receipt := waitFrameWithin(t, conn, func(frame protocol.Frame) bool { return frame.Type == protocol.Receipt && frame.TurnID == turn.ID }, machineWaitGuard, "answer receipt")
	if receipt.Result != "committed" || receipt.Digest != digest {
		t.Fatalf("receipt = %+v", receipt)
	}
}

// Red seam 2: a held answer does not block another agent's activity or fill the inbound queue.
func TestHeldAnswerDoesNotFillInboundQueueWithOtherAgentActivity(t *testing.T) {
	f := newFixture(t)
	f.seed()
	agentA, turnA, _, _ := f.executionWith(t, "a")
	agentB, turnB, _, _ := f.executionWith(t, "b")
	f.srv.machineInboundLimits = machineInboundLimits{warnFrames: 4, controlFrames: 4, machineFrames: 4, perAgentFrames: 12, maxAgentLanes: 2, maxFrames: 8}
	var saves atomic.Int64
	f.srv.saveWarmSeen = func(context.Context, string, string) error { saves.Add(1); return nil }
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	var enteredOnce sync.Once
	f.srv.applyAnswer = func(ctx context.Context, input store.AnswerInput) (store.AnswerReceipt, error) {
		if input.TurnID == turnA.ID {
			enteredOnce.Do(func() { close(entered) })
			select {
			case <-release:
			case <-ctx.Done():
				return store.AnswerReceipt{}, ctx.Err()
			}
		}
		return f.db.ApplyAnswer(ctx, input)
	}
	conn, _ := dialInstance(t, f, "red-held-answer", "v1", nil, []protocol.HelloAgent{{AgentID: agentA.ID, Generation: 0}, {AgentID: agentB.ID, Generation: 0}})
	active := activeMachineConn(t, f)
	answerRaw, digest := taskAnswerRaw(t, f, agentA.ID, turnA.ID, 0)
	writeCtx, cancel := context.WithTimeout(t.Context(), machineWaitGuard)
	if err := conn.Write(writeCtx, websocket.MessageText, answerRaw); err != nil {
		cancel()
		t.Fatal(err)
	}
	cancel()
	select {
	case <-entered:
	case <-time.After(machineWaitGuard):
		t.Fatal("agent A answer commit did not begin")
	}
	const activities = 10
	for i := 1; i <= activities; i++ {
		writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.Activity, AgentID: agentB.ID, Generation: 0,
			TurnID: turnB.ID, SourceEventID: fmt.Sprintf("b-%d", i), Summary: "working"})
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		ids := eventSourceIDs(t, f, turnB.ID, "supervisor_activity")
		if len(ids) == activities {
			for i, id := range ids {
				if id != fmt.Sprintf("b-%d", i+1) {
					t.Fatalf("activity order = %v", ids)
				}
			}
			break
		}
		if connectionClosed(active) {
			t.Fatalf("connection closed before agent B activity drained: cause=%q ids=%v", active.disconnectCause(), ids)
		}
		if time.Now().After(deadline) {
			t.Fatalf("agent B events did not progress while agent A answer was held: last=%v closed=%t cause=%q", ids, connectionClosed(active), active.disconnectCause())
		}
		time.Sleep(5 * time.Millisecond)
	}
	if connectionClosed(active) || strings.Contains(active.disconnectCause(), "handler queue full") {
		t.Fatalf("held answer filled inbound queue and stopped connection: %q", active.disconnectCause())
	}
	started := time.Now()
	writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.WarmClaimFrame, ReqID: "claim", WarmSeq: 1, WarmCount: 1})
	waitFrameWithin(t, conn, func(frame protocol.Frame) bool {
		return frame.Type == protocol.WarmClaimAckFrame && frame.ReqID == "claim"
	}, 3*time.Second, "warm_claim ack with held answer")
	if elapsed := time.Since(started); elapsed >= time.Second {
		t.Fatalf("warm_claim ack took %s", elapsed)
	}
	unblock()
	receipt := waitFrameWithin(t, conn, func(frame protocol.Frame) bool { return frame.Type == protocol.Receipt && frame.TurnID == turnA.ID }, machineWaitGuard, "agent A receipt")
	if receipt.Result != "committed" || receipt.Digest != digest {
		t.Fatalf("receipt = %+v", receipt)
	}
}

func TestKeepAliveScopeAnsweredUnderOneSecondWhileAnswerCommitInFlight(t *testing.T) {
	f := newFixture(t)
	agent, turn, _, _ := f.execution(t)
	f.srv.saveWarmSeen = func(context.Context, string, string) error { return nil }
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	var enteredOnce sync.Once
	f.srv.applyAnswer = func(ctx context.Context, input store.AnswerInput) (store.AnswerReceipt, error) {
		enteredOnce.Do(func() { close(entered) })
		select {
		case <-release:
			return f.db.ApplyAnswer(ctx, input)
		case <-ctx.Done():
			return store.AnswerReceipt{}, ctx.Err()
		}
	}
	conn, _ := dialInstance(t, f, "red-scope-claim", "v1", nil, []protocol.HelloAgent{{AgentID: agent.ID, Generation: 0}})
	answerRaw, _ := taskAnswerRaw(t, f, agent.ID, turn.ID, 0)
	writeCtx, cancel := context.WithTimeout(t.Context(), machineWaitGuard)
	if err := conn.Write(writeCtx, websocket.MessageText, answerRaw); err != nil {
		cancel()
		t.Fatal(err)
	}
	cancel()
	select {
	case <-entered:
	case <-time.After(machineWaitGuard):
		t.Fatal("answer commit did not begin")
	}
	started := time.Now()
	writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.KeepAliveScopeFrame, ReqID: "scope-on", AgentID: agent.ID, ScopeOn: true, ScopeGen: "g1", WarmSeq: 1})
	waitFrameWithin(t, conn, func(frame protocol.Frame) bool {
		return frame.Type == protocol.KeepAliveScopeAckFrame && frame.ReqID == "scope-on"
	}, 3*time.Second, "keep_alive_scope on ack")
	if elapsed := time.Since(started); elapsed >= time.Second {
		t.Fatalf("scope on took %s while answer held", elapsed)
	}
	if !f.srv.keepAliveScoped(agent.ID) {
		t.Fatal("scope on was not applied")
	}
	writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.KeepAliveScopeFrame, ReqID: "scope-off", AgentID: agent.ID, ScopeOn: false, ScopeGen: "g1"})
	waitFrameWithin(t, conn, func(frame protocol.Frame) bool {
		return frame.Type == protocol.KeepAliveScopeAckFrame && frame.ReqID == "scope-off"
	}, 3*time.Second, "keep_alive_scope off ack")
	if f.srv.keepAliveScoped(agent.ID) {
		t.Fatal("scope off was not applied")
	}
	unblock()
	waitFrameWithin(t, conn, func(frame protocol.Frame) bool { return frame.Type == protocol.Receipt && frame.TurnID == turn.ID }, machineWaitGuard, "receipt")
}

func TestSameAgentSaturationOrder(t *testing.T) {
	f := newFixture(t)
	f.seed()
	agent, turn, _, _ := f.executionWith(t, "sat")
	f.srv.machineInboundLimits = machineInboundLimits{warnFrames: 2, controlFrames: 2, machineFrames: 2, perAgentFrames: 4, maxAgentLanes: 4, maxFrames: 12}
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	var enteredOnce sync.Once
	f.srv.machineFrameHook = func(frame protocol.Frame) {
		if frame.Type == protocol.Activity {
			enteredOnce.Do(func() { close(entered) })
			<-release
		}
	}
	conn, _ := dialInstance(t, f, "same-agent-sat", "v1", nil, []protocol.HelloAgent{{AgentID: agent.ID, Generation: 0}})
	active := activeMachineConn(t, f)
	for i := 1; i <= 5; i++ {
		writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.Activity, AgentID: agent.ID, Generation: 0,
			TurnID: turn.ID, SourceEventID: fmt.Sprintf("src-%d", i), Summary: "working"})
	}
	select {
	case <-entered:
	case <-time.After(machineWaitGuard):
		t.Fatal("first activity did not start")
	}
	waitCondition(t, machineWaitGuard, "same-agent reader pause", func() bool {
		active.inbound.mu.Lock()
		defer active.inbound.mu.Unlock()
		return active.readerPaused.Load() && active.inbound.agentFrames == 4 && len(active.inbound.agents) == 1
	})
	if connectionClosed(active) || active.disconnectCause() != "" {
		t.Fatalf("same-agent saturation stopped connection: %q", active.disconnectCause())
	}
	unblock()
	waitCondition(t, machineWaitGuard, "five ordered events", func() bool {
		ids := eventSourceIDs(t, f, turn.ID, "supervisor_activity")
		if len(ids) != 5 {
			return false
		}
		for i, id := range ids {
			if id != fmt.Sprintf("src-%d", i+1) {
				t.Fatalf("activity order = %v", ids)
			}
		}
		return true
	})
	waitCondition(t, machineWaitGuard, "reservations released", func() bool {
		active.inbound.mu.Lock()
		defer active.inbound.mu.Unlock()
		return active.inbound.totalFrames == 0 && active.inbound.agentFrames == 0 && len(active.inbound.agents) == 0 && !active.readerPaused.Load()
	})
	if connectionClosed(active) {
		t.Fatalf("connection closed after drain: %q", active.disconnectCause())
	}
}

func TestManyDistinctAgentKeysBounded(t *testing.T) {
	f := newFixture(t)
	f.seed()
	agents := make([]protocol.HelloAgent, 0, 5)
	turns := make([]store.Turn, 0, 5)
	agentIDs := make([]string, 0, 5)
	for i := range 5 {
		a, turn, _, _ := f.executionWith(t, fmt.Sprintf("key%d", i))
		agents = append(agents, protocol.HelloAgent{AgentID: a.ID, Generation: 0})
		turns = append(turns, turn)
		agentIDs = append(agentIDs, a.ID)
	}
	f.srv.machineInboundLimits = machineInboundLimits{warnFrames: 2, controlFrames: 2, machineFrames: 2, perAgentFrames: 1, maxAgentLanes: 2, maxFrames: 8}
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	f.srv.machineFrameHook = func(frame protocol.Frame) {
		if frame.Type == protocol.Activity {
			<-release
		}
	}
	conn, _ := dialInstance(t, f, "many-keys", "v1", nil, agents)
	active := activeMachineConn(t, f)
	for i := range agents {
		writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.Activity, AgentID: agentIDs[i], Generation: 0,
			TurnID: turns[i].ID, SourceEventID: fmt.Sprintf("k-%d", i), Summary: "working"})
	}
	waitCondition(t, machineWaitGuard, "two agent lanes and one held frame", func() bool {
		active.inbound.mu.Lock()
		defer active.inbound.mu.Unlock()
		return active.readerPaused.Load() && len(active.inbound.agents) == 2 && active.inbound.totalFrames == 2
	})
	if connectionClosed(active) || active.disconnectCause() != "" {
		t.Fatalf("bounded keys stopped connection: %q", active.disconnectCause())
	}
	unblock()
	waitCondition(t, machineWaitGuard, "all five keys drained", func() bool {
		total := 0
		for i := range turns {
			total += len(eventSourceIDs(t, f, turns[i].ID, "supervisor_activity"))
		}
		active.inbound.mu.Lock()
		clean := active.inbound.totalFrames == 0 && len(active.inbound.agents) == 0
		active.inbound.mu.Unlock()
		return total == 5 && clean
	})
	if connectionClosed(active) {
		t.Fatalf("connection closed: %q", active.disconnectCause())
	}
}

func TestLaneDeletionAdmissionWake(t *testing.T) {
	f := newFixture(t)
	f.seed()
	a, turnA, _, _ := f.executionWith(t, "laneA")
	b, turnB, _, _ := f.executionWith(t, "laneB")
	f.srv.machineInboundLimits = machineInboundLimits{warnFrames: 2, controlFrames: 2, machineFrames: 2, perAgentFrames: 1, maxAgentLanes: 1, maxFrames: 8}
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	var enteredOnce sync.Once
	f.srv.machineFrameHook = func(frame protocol.Frame) {
		if frame.Type == protocol.Activity && frame.AgentID == a.ID {
			enteredOnce.Do(func() { close(entered) })
			<-release
		}
	}
	conn, _ := dialInstance(t, f, "lane-wake", "v1", nil, []protocol.HelloAgent{{AgentID: a.ID, Generation: 0}, {AgentID: b.ID, Generation: 0}})
	active := activeMachineConn(t, f)
	writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.Activity, AgentID: a.ID, Generation: 0, TurnID: turnA.ID, SourceEventID: "a-1", Summary: "working"})
	select {
	case <-entered:
	case <-time.After(machineWaitGuard):
		t.Fatal("agent A activity did not start")
	}
	writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.Activity, AgentID: b.ID, Generation: 0, TurnID: turnB.ID, SourceEventID: "b-1", Summary: "working"})
	waitCondition(t, machineWaitGuard, "reader waiting on single agent lane", func() bool {
		active.inbound.mu.Lock()
		defer active.inbound.mu.Unlock()
		return active.readerPaused.Load() && len(active.inbound.agents) == 1 && active.inbound.totalFrames == 1
	})
	unblock()
	waitCondition(t, machineWaitGuard, "second agent admitted after lane deletion", func() bool {
		return len(eventSourceIDs(t, f, turnA.ID, "supervisor_activity")) == 1 && len(eventSourceIDs(t, f, turnB.ID, "supervisor_activity")) == 1
	})
	waitCondition(t, machineWaitGuard, "lane map empty", func() bool {
		active.inbound.mu.Lock()
		defer active.inbound.mu.Unlock()
		return len(active.inbound.agents) == 0 && active.inbound.totalFrames == 0
	})
}

func TestStopDrainsAdmittedFrames(t *testing.T) {
	f := newFixture(t)
	f.seed()
	agent, turn, _, _ := f.executionWith(t, "drain")
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	var enteredOnce sync.Once
	f.srv.machineFrameHook = func(frame protocol.Frame) {
		if frame.Type == protocol.Activity {
			enteredOnce.Do(func() { close(entered) })
			<-release
		}
	}
	conn, _ := dialInstance(t, f, "stop-drain", "v1", nil, []protocol.HelloAgent{{AgentID: agent.ID, Generation: 0}})
	active := activeMachineConn(t, f)
	for i := 1; i <= 3; i++ {
		writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.Activity, AgentID: agent.ID, Generation: 0,
			TurnID: turn.ID, SourceEventID: fmt.Sprintf("d-%d", i), Summary: "working"})
	}
	select {
	case <-entered:
	case <-time.After(machineWaitGuard):
		t.Fatal("first activity did not start")
	}
	waitCondition(t, machineWaitGuard, "three admitted frames", func() bool {
		active.inbound.mu.Lock()
		defer active.inbound.mu.Unlock()
		return active.inbound.totalFrames == 3 && active.inbound.agents[agent.ID].reserved == 3
	})
	active.stopWithCause("test stop")
	if !connectionClosed(active) {
		t.Fatal("connection did not stop")
	}
	unblock()
	waitCondition(t, machineWaitGuard, "all admitted frames executed", func() bool {
		return len(eventSourceIDs(t, f, turn.ID, "supervisor_activity")) == 3
	})
	waitCondition(t, machineWaitGuard, "reservations released", func() bool {
		active.inbound.mu.Lock()
		defer active.inbound.mu.Unlock()
		return active.inbound.totalFrames == 0 && len(active.inbound.agents) == 0
	})
	// Returning from c.workers.Wait proves manager and lane workers have all exited.
	done := make(chan struct{})
	go func() { active.workers.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(machineWaitGuard):
		t.Fatal("connection workers did not finish after stop drained")
	}
}

func TestInboundEnqueueAndStopRace(t *testing.T) {
	f := newFixture(t)
	f.seed()
	agent, turn, _, _ := f.executionWith(t, "race")
	conn, _ := dialInstance(t, f, "race-stop", "v1", nil, []protocol.HelloAgent{{AgentID: agent.ID, Generation: 0}})
	active := activeMachineConn(t, f)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range 60 {
			frame := protocol.Frame{V: protocol.Version, Type: protocol.Activity, AgentID: agent.ID, Generation: 0,
				TurnID: turn.ID, SourceEventID: fmt.Sprintf("r-%d", i), Summary: "working"}
			raw, _ := json.Marshal(frame)
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			err := conn.Write(ctx, websocket.MessageText, raw)
			cancel()
			if err != nil {
				return
			}
		}
	}()
	time.Sleep(10 * time.Millisecond)
	active.stopWithCause("race stop")
	wg.Wait()
	waitCondition(t, machineWaitGuard, "race stop cleanup", func() bool {
		f.srv.machineMu.Lock()
		current := f.srv.machines[f.machineID]
		f.srv.machineMu.Unlock()
		active.inbound.mu.Lock()
		defer active.inbound.mu.Unlock()
		return current != active && active.inbound.closed && active.inbound.totalFrames == 0 && len(active.inbound.agents) == 0
	})
}

func TestLivenessPausedReaderIsNotStopped(t *testing.T) {
	f := newFixture(t)
	agent, turn, _, _ := f.execution(t)
	f.srv.MachinePingInterval = 20 * time.Millisecond
	f.srv.machineDeadAfter = 80 * time.Millisecond
	f.srv.machineInboundLimits = machineInboundLimits{warnFrames: 2, controlFrames: 2, machineFrames: 2, perAgentFrames: 1, maxAgentLanes: 1, maxFrames: 8}
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	var enteredOnce sync.Once
	f.srv.applyAnswer = func(ctx context.Context, input store.AnswerInput) (store.AnswerReceipt, error) {
		enteredOnce.Do(func() { close(entered) })
		select {
		case <-release:
			return f.db.ApplyAnswer(ctx, input)
		case <-ctx.Done():
			return store.AnswerReceipt{}, ctx.Err()
		}
	}
	conn, _ := dialInstance(t, f, "liveness-pause", "v1", nil, []protocol.HelloAgent{{AgentID: agent.ID, Generation: 0}})
	active := activeMachineConn(t, f)
	answerRaw, _ := taskAnswerRaw(t, f, agent.ID, turn.ID, 0)
	writeCtx, cancel := context.WithTimeout(t.Context(), machineWaitGuard)
	if err := conn.Write(writeCtx, websocket.MessageText, answerRaw); err != nil {
		cancel()
		t.Fatal(err)
	}
	cancel()
	select {
	case <-entered:
	case <-time.After(machineWaitGuard):
		t.Fatal("answer did not start")
	}
	// One activity behind the active answer fills this agent's single-frame reservation and pauses the reader.
	writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.Activity, AgentID: agent.ID, Generation: 0, TurnID: turn.ID, SourceEventID: "paused-1", Summary: "working"})
	waitCondition(t, machineWaitGuard, "reader paused", func() bool { return active.readerPaused.Load() })
	time.Sleep(250 * time.Millisecond) // > liveness window and several heartbeat intervals
	if connectionClosed(active) || active.disconnectCause() != "" {
		t.Fatalf("liveness check stopped a paused reader: %q", active.disconnectCause())
	}
	unblock()
	waitCondition(t, machineWaitGuard, "reader resumed", func() bool { return !active.readerPaused.Load() })
	if time.Since(time.Unix(0, active.lastSeen.Load())) > 80*time.Millisecond {
		t.Fatal("resume did not publish a fresh lastSeen before clearing readerPaused")
	}
	writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.Ping})
	// Read frames until both the receipt and the pong arrive; the trailing ping was unread while paused.
	waitFrameWithin(t, conn, func(frame protocol.Frame) bool { return frame.Type == protocol.Pong }, machineWaitGuard, "pong after resume")
	waitCondition(t, machineWaitGuard, "activity recorded after resume", func() bool {
		return len(eventSourceIDs(t, f, turn.ID, "supervisor_activity")) == 1
	})
}

func TestCompactBlockedMachineLaneStillAnswersPing(t *testing.T) {
	f := newFixture(t)
	f.seed()
	f.srv.machineInboundLimits = machineInboundLimits{warnFrames: 2, controlFrames: 2, machineFrames: 3, perAgentFrames: 2, maxAgentLanes: 2, maxFrames: 8}
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	var enteredOnce sync.Once
	f.srv.saveWarmSeen = func(ctx context.Context, _, _ string) error {
		enteredOnce.Do(func() { close(entered) })
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	conn, _ := dialInstance(t, f, "blocked-machine-lane", "v1", nil, nil)
	active := activeMachineConn(t, f)
	writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.WarmStateFrame, Warm: &protocol.WarmReport{Seq: 1, Processes: 1}})
	select {
	case <-entered:
	case <-time.After(machineWaitGuard):
		t.Fatal("warm save did not start")
	}
	for range 3 {
		writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.CommandReport})
	}
	waitCondition(t, machineWaitGuard, "machine lane paused with trailing ping unread", func() bool {
		active.inbound.mu.Lock()
		defer active.inbound.mu.Unlock()
		return active.readerPaused.Load() && active.inbound.machineFrames == 3 && active.inbound.totalFrames == 3
	})
	writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.Ping})
	if connectionClosed(active) || active.disconnectCause() != "" {
		t.Fatalf("blocked machine lane stopped connection: %q", active.disconnectCause())
	}
	unblock()
	waitFrameWithin(t, conn, func(frame protocol.Frame) bool { return frame.Type == protocol.Pong }, machineWaitGuard, "pong after releasing blocked machine lane")
}

// A cancel answer rides the machine lane, not the reader: behind a machine frame that is still being applied, the cancel answer queues
// after it (a ping delivered in the reader is answered while the queue is held).
func TestCancelResultQueuesBehindMachineFrames(t *testing.T) {
	f := newFixture(t)
	f.seed()
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	var enteredOnce sync.Once
	var mu sync.Mutex
	var applied []string
	f.srv.machineFrameHook = func(frame protocol.Frame) {
		mu.Lock()
		applied = append(applied, frame.Type)
		mu.Unlock()
		if frame.Type == protocol.WarmStateFrame {
			enteredOnce.Do(func() { close(entered) })
			select {
			case <-release:
			case <-time.After(machineWaitGuard):
			}
		}
	}
	conn, _ := dialInstance(t, f, "cancel-lane", "v1", nil, nil)
	active := activeMachineConn(t, f)
	writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.WarmStateFrame, Warm: &protocol.WarmReport{Seq: 1, Processes: 1}})
	select {
	case <-entered:
	case <-time.After(machineWaitGuard):
		t.Fatal("warm save did not start")
	}
	writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.CommandCancelResult, ReqID: "cr1", JobID: "cmd_x", Result: "ok"})
	writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.Ping})
	waitFrameWithin(t, conn, func(frame protocol.Frame) bool { return frame.Type == protocol.Pong }, machineWaitGuard, "inline ping answered while the machine lane is held")
	mu.Lock()
	sawCancel := false
	for _, kind := range applied {
		if kind == protocol.CommandCancelResult {
			sawCancel = true
		}
	}
	mu.Unlock()
	if sawCancel {
		t.Fatal("the cancel result must not be applied while an earlier machine frame is still being applied")
	}
	if connectionClosed(active) || active.disconnectCause() != "" {
		t.Fatalf("blocked machine lane stopped connection: %q", active.disconnectCause())
	}
	unblock()
	waitCondition(t, machineWaitGuard, "cancel result applied after the machine lane drains", func() bool {
		mu.Lock()
		defer mu.Unlock()
		for _, kind := range applied {
			if kind == protocol.CommandCancelResult {
				return true
			}
		}
		return false
	})
}

func TestWriterQueueTransientRecovery(t *testing.T) {
	c := &machineConn{id: "writer-transient", sendQueue: make(chan protocol.Frame, 1), done: make(chan struct{}), writerQueueWait: 200 * time.Millisecond}
	c.sendQueue <- protocol.Frame{Type: protocol.Ping}
	sent := make(chan error, 1)
	go func() { sent <- c.send(protocol.Frame{Type: protocol.Pong, ReqID: "after"}) }()
	time.Sleep(20 * time.Millisecond)
	first := <-c.sendQueue
	if first.Type != protocol.Ping {
		t.Fatalf("first queued frame = %+v", first)
	}
	select {
	case err := <-sent:
		if err != nil {
			t.Fatalf("send during transient full queue: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("sender did not recover when writer drained")
	}
	next := <-c.sendQueue
	if next.Type != protocol.Pong || next.ReqID != "after" {
		t.Fatalf("next delivered frame = %+v", next)
	}
	if connectionClosed(c) || c.disconnectCause() != "" {
		t.Fatalf("transient recovery stopped connection: %q", c.disconnectCause())
	}
}

func TestWriterQueueTimeoutUsesFixedCauseAndOneWarning(t *testing.T) {
	telemetry.ResetCaptured()
	transport := &captureTransport{}
	tel, err := telemetry.Init(telemetry.Config{DSN: "https://public@example.invalid/1", Environment: "test", Release: "v1", TracesSampleRate: 1}, transport)
	if err != nil || tel == nil {
		t.Fatalf("telemetry.Init: %v %v", tel, err)
	}
	t.Cleanup(tel.Close)
	c := &machineConn{id: "writer-timeout", sendQueue: make(chan protocol.Frame, 1), done: make(chan struct{}), writerQueueWait: 40 * time.Millisecond}
	c.sendQueue <- protocol.Frame{Type: protocol.Ping}
	started := time.Now()
	err = c.send(protocol.Frame{Type: protocol.Answer, ReqID: "a1"})
	if !errors.Is(err, ErrSlowMachine) {
		t.Fatalf("timeout send err = %v", err)
	}
	if elapsed := time.Since(started); elapsed < 25*time.Millisecond || elapsed > time.Second {
		t.Fatalf("bounded wait duration %s", elapsed)
	}
	if cause := c.disconnectCause(); cause != "writer queue full: depth=1 capacity=1 frame=answer" {
		t.Fatalf("writer queue cause = %q", cause)
	}
	if !c.writerQueueFullWarned.Load() {
		t.Fatal("writer queue-full warning not marked")
	}
	telemetry.Current().Flush(time.Second)
	transport.mu.Lock()
	events := append([]*sentry.Event(nil), transport.events...)
	transport.mu.Unlock()
	var warnings int
	for _, event := range events {
		if len(event.Exception) > 0 && event.Exception[0].Value == "writer queue full: the machine connection was stopped" {
			warnings++
			if event.Level != sentry.LevelWarning {
				t.Fatalf("warning level = %v", event.Level)
			}
		}
	}
	if warnings != 1 {
		t.Fatalf("writer queue-full warnings = %d", warnings)
	}
}

func TestWriterQueueCompetingFailureAndShutdown(t *testing.T) {
	t.Run("writer failure wins", func(t *testing.T) {
		c := &machineConn{id: "writer-failure", sendQueue: make(chan protocol.Frame, 1), done: make(chan struct{}), writerQueueWait: 500 * time.Millisecond}
		c.sendQueue <- protocol.Frame{Type: protocol.Ping}
		go func() {
			time.Sleep(20 * time.Millisecond)
			c.stopWithCause("write error: broken pipe")
		}()
		started := time.Now()
		err := c.send(protocol.Frame{Type: protocol.Ping})
		if !errors.Is(err, ErrMachineUnavailable) {
			t.Fatalf("competing writer failure err = %v", err)
		}
		if elapsed := time.Since(started); elapsed > 300*time.Millisecond {
			t.Fatalf("sender waited for queue timeout after writer failure: %s", elapsed)
		}
		if cause := c.disconnectCause(); cause != "write error: broken pipe" {
			t.Fatalf("cause = %q", cause)
		}
		if c.writerQueueFullWarned.Load() {
			t.Fatal("writer queue-full warning must not fire when writer failure wins")
		}
	})
	t.Run("shutdown wins", func(t *testing.T) {
		c := &machineConn{id: "writer-shutdown", sendQueue: make(chan protocol.Frame, 1), done: make(chan struct{}), writerQueueWait: 10 * time.Second}
		c.sendQueue <- protocol.Frame{Type: protocol.Ping}
		sent := make(chan error, 1)
		go func() { sent <- c.send(protocol.Frame{Type: protocol.Ping}) }()
		time.Sleep(20 * time.Millisecond)
		c.stopWithCause("server shutting down")
		select {
		case err := <-sent:
			if !errors.Is(err, ErrMachineUnavailable) {
				t.Fatalf("shutdown err = %v", err)
			}
		case <-time.After(time.Second):
			t.Fatal("sender did not return promptly on shutdown")
		}
		if cause := c.disconnectCause(); cause != "server shutting down" {
			t.Fatalf("cause = %q", cause)
		}
	})
}

func TestWriterQueueConcurrentTimeoutSendersOneWarning(t *testing.T) {
	telemetry.ResetCaptured()
	transport := &captureTransport{}
	tel, err := telemetry.Init(telemetry.Config{DSN: "https://public@example.invalid/1", Environment: "test", Release: "v1", TracesSampleRate: 1}, transport)
	if err != nil || tel == nil {
		t.Fatalf("telemetry.Init: %v %v", tel, err)
	}
	t.Cleanup(tel.Close)
	c := &machineConn{id: "writer-concurrent", sendQueue: make(chan protocol.Frame, 1), done: make(chan struct{}), writerQueueWait: 35 * time.Millisecond}
	c.sendQueue <- protocol.Frame{Type: protocol.Ping}
	const senders = 5
	errs := make(chan error, senders)
	for i := range senders {
		go func(i int) { errs <- c.send(protocol.Frame{Type: protocol.Ping, ReqID: fmt.Sprintf("s%d", i)}) }(i)
	}
	var slow int
	for range senders {
		err := <-errs
		if errors.Is(err, ErrSlowMachine) {
			slow++
		} else if !errors.Is(err, ErrMachineUnavailable) {
			t.Fatalf("concurrent sender err = %v", err)
		}
	}
	if slow == 0 {
		t.Fatal("no sender reported ErrSlowMachine")
	}
	if cause := c.disconnectCause(); cause != "writer queue full: depth=1 capacity=1 frame=ping" {
		t.Fatalf("cause = %q", cause)
	}
	telemetry.Current().Flush(time.Second)
	transport.mu.Lock()
	events := append([]*sentry.Event(nil), transport.events...)
	transport.mu.Unlock()
	warnings := 0
	for _, event := range events {
		if len(event.Exception) > 0 && event.Exception[0].Value == "writer queue full: the machine connection was stopped" {
			warnings++
		}
	}
	if warnings != 1 {
		t.Fatalf("concurrent timeout warnings = %d", warnings)
	}
}

func TestRealConnectionSetsWriterQueueWaitFromWriteTimeout(t *testing.T) {
	f := newFixture(t)
	f.seed()
	f.srv.WriteTimeout = 1234 * time.Millisecond
	conn, _ := dialInstance(t, f, "writer-wait-config", "v1", nil, nil)
	active := activeMachineConn(t, f)
	if active.writerQueueWait != 1234*time.Millisecond {
		t.Fatalf("real connection writerQueueWait = %s", active.writerQueueWait)
	}
	if got := (&Server{}).machineWriterQueueWait(); got != 5*time.Second {
		t.Fatalf("zero WriteTimeout default = %s", got)
	}
	_ = conn
}

func machineHarnessesJSON(t *testing.T, f *fixture) string {
	t.Helper()
	var raw string
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		rows, err := tx.QueryContextRows(`SELECT COALESCE(harnesses_json,'') FROM machine WHERE id=?`, f.machineID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			return rows.Scan(&raw)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return raw
}

func blockingMachineLane(t *testing.T, f *fixture, conn *websocket.Conn, active *machineConn) (unblock func()) {
	t.Helper()
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock = func() { releaseOnce.Do(func() { close(release) }) }
	var enteredOnce sync.Once
	f.srv.machineFrameHook = func(frame protocol.Frame) {
		if frame.Type == protocol.CommandReport && frame.ReqID == "lane-lead" {
			enteredOnce.Do(func() { close(entered) })
			<-release
		}
	}
	writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.CommandReport, ReqID: "lane-lead"})
	select {
	case <-entered:
	case <-time.After(machineWaitGuard):
		t.Fatal("leading frame did not start")
	}
	return unblock
}

func waitQueuedMachineFrames(t *testing.T, active *machineConn, n int) {
	t.Helper()
	waitCondition(t, machineWaitGuard, "queued machine frames", func() bool {
		active.inbound.mu.Lock()
		defer active.inbound.mu.Unlock()
		return len(active.inbound.machineQueue) == n
	})
}

func waitMachineFramesDrained(t *testing.T, active *machineConn) {
	t.Helper()
	waitCondition(t, machineWaitGuard, "machine lane drained", func() bool {
		active.inbound.mu.Lock()
		defer active.inbound.mu.Unlock()
		return active.inbound.machineFrames == 0
	})
}

func TestHarnessResultAndStatusShareMachineOrder(t *testing.T) {
	t.Run("older status then newer result", func(t *testing.T) {
		f := newFixture(t)
		f.seed()
		conn, _ := dialInstance(t, f, "harness-order-forward", "v1", nil, nil)
		active := activeMachineConn(t, f)
		unblock := blockingMachineLane(t, f, conn, active)
		defer unblock()
		resultCh := make(chan protocol.Frame, 1)
		active.harnessMu.Lock()
		active.harnessPending["h-res"] = resultCh
		active.harnessMu.Unlock()
		statusRow := protocol.HarnessRow{HarnessSetting: protocol.HarnessSetting{Tool: "codex", Variant: "native"}, Version: "status", Available: false}
		resultRow := statusRow
		resultRow.Version, resultRow.Available = "result", true
		writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.HarnessStatus, Harnesses: []protocol.HarnessRow{statusRow}})
		writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.HarnessResult, ReqID: "h-res", Harness: &resultRow})
		waitQueuedMachineFrames(t, active, 2)
		unblock()
		var got protocol.Frame
		select {
		case got = <-resultCh:
		case <-time.After(machineWaitGuard):
			t.Fatal("harness result waiter was not woken")
		}
		if got.Harness == nil || got.Harness.Version != "result" {
			t.Fatalf("harness result frame = %+v", got)
		}
		active.harnessMu.Lock()
		rows := append([]protocol.HarnessRow(nil), active.harnesses...)
		active.harnessMu.Unlock()
		if len(rows) != 1 || rows[0].Version != "result" || !rows[0].Available {
			t.Fatalf("snapshot after forward order = %+v", rows)
		}
		if raw := machineHarnessesJSON(t, f); !strings.Contains(raw, `"version":"result"`) || !strings.Contains(raw, `"available":true`) {
			t.Fatalf("persisted harnesses = %s", raw)
		}
		if mc, _, err := f.srv.selectedMachine(t.Context(), f.machineID, "codex", "native"); err != nil || mc != active {
			t.Fatalf("spawn resolution did not read winning harness snapshot: conn=%p err=%v", mc, err)
		}
	})
	t.Run("newer result then older status", func(t *testing.T) {
		f := newFixture(t)
		f.seed()
		conn, _ := dialInstance(t, f, "harness-order-reverse", "v1", nil, nil)
		active := activeMachineConn(t, f)
		unblock := blockingMachineLane(t, f, conn, active)
		defer unblock()
		resultCh := make(chan protocol.Frame, 1)
		active.harnessMu.Lock()
		active.harnessPending["h-res"] = resultCh
		active.harnessMu.Unlock()
		statusRow := protocol.HarnessRow{HarnessSetting: protocol.HarnessSetting{Tool: "codex", Variant: "native"}, Version: "status", Available: false}
		resultRow := statusRow
		resultRow.Version, resultRow.Available = "result", true
		writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.HarnessResult, ReqID: "h-res", Harness: &resultRow})
		writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.HarnessStatus, Harnesses: []protocol.HarnessRow{statusRow}})
		waitQueuedMachineFrames(t, active, 2)
		unblock()
		select {
		case <-resultCh:
		case <-time.After(machineWaitGuard):
			t.Fatal("harness result waiter was not woken")
		}
		waitMachineFramesDrained(t, active)
		active.harnessMu.Lock()
		rows := append([]protocol.HarnessRow(nil), active.harnesses...)
		active.harnessMu.Unlock()
		if len(rows) != 1 || rows[0].Version != "status" || rows[0].Available {
			t.Fatalf("later status must win: %+v", rows)
		}
		if raw := machineHarnessesJSON(t, f); !strings.Contains(raw, `"version":"status"`) || !strings.Contains(raw, `"available":false`) {
			t.Fatalf("persisted harnesses = %s", raw)
		}
		if _, _, err := f.srv.selectedMachine(t.Context(), f.machineID, "codex", "native"); !errors.Is(err, ErrMachineUnavailable) {
			t.Fatalf("spawn resolution did not read losing snapshot: %v", err)
		}
	})
}

func TestLauncherResultAndStatusShareMachineOrder(t *testing.T) {
	f := newFixture(t)
	f.seed()
	conn, _ := dialInstance(t, f, "launcher-order", "v1", nil, nil)
	active := activeMachineConn(t, f)
	unblock := blockingMachineLane(t, f, conn, active)
	defer unblock()
	resultCh := make(chan protocol.Frame, 1)
	active.harnessMu.Lock()
	active.launcherPending["l-set"] = resultCh
	active.launcherPendingKind["l-set"] = protocol.LauncherSet
	active.harnessMu.Unlock()
	statusRow := protocol.LauncherRow{LauncherDefinition: protocol.LauncherDefinition{ID: "l1", Tool: "codex", Name: "native"}, Version: "status"}
	resultRow := statusRow
	resultRow.Version = "result"
	writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.LauncherStatus, Launchers: []protocol.LauncherRow{statusRow}})
	writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.LauncherResult, ReqID: "l-set", Launcher: &resultRow})
	waitQueuedMachineFrames(t, active, 2)
	unblock()
	select {
	case got := <-resultCh:
		if got.Launcher == nil || got.Launcher.Version != "result" {
			t.Fatalf("launcher result = %+v", got)
		}
	case <-time.After(machineWaitGuard):
		t.Fatal("launcher result waiter was not woken")
	}
	waitMachineFramesDrained(t, active)
	active.harnessMu.Lock()
	rows := append([]protocol.LauncherRow(nil), active.launchers...)
	active.harnessMu.Unlock()
	if len(rows) != 1 || rows[0].Version != "result" {
		t.Fatalf("launcher snapshot = %+v", rows)
	}
	// A LauncherValidate result wakes its waiter without mutating the snapshot.
	validateCh := make(chan protocol.Frame, 1)
	active.harnessMu.Lock()
	active.launcherPending["l-val"] = validateCh
	active.launcherPendingKind["l-val"] = protocol.LauncherValidate
	active.harnessMu.Unlock()
	validateRow := resultRow
	validateRow.Version = "validate"
	writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.LauncherResult, ReqID: "l-val", Launcher: &validateRow})
	select {
	case <-validateCh:
	case <-time.After(machineWaitGuard):
		t.Fatal("launcher validate waiter was not woken")
	}
	waitMachineFramesDrained(t, active)
	active.harnessMu.Lock()
	rows = append([]protocol.LauncherRow(nil), active.launchers...)
	active.harnessMu.Unlock()
	if len(rows) != 1 || rows[0].Version != "result" {
		t.Fatalf("launcher validate mutated snapshot: %+v", rows)
	}
}

func TestInboundClassificationMatchesProtocolAndContract(t *testing.T) {
	// Parse the frame-type constant block from protocol/machine.go.
	fs := token.NewFileSet()
	protoFile, err := parser.ParseFile(fs, "../../internal/protocol/machine.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	constByName := map[string]string{}
	constByNameValue := map[string]string{}
	countConsts := 0
	for _, decl := range protoFile.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST || !gen.Lparen.IsValid() {
			continue
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok || len(vs.Values) != 1 {
				continue
			}
			lit, ok := vs.Values[0].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				continue
			}
			value, err := strconv.Unquote(lit.Value)
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range vs.Names {
				constByName[name.Name] = value
				constByNameValue[value] = name.Name
				countConsts++
			}
		}
	}
	if countConsts != 76 {
		t.Fatalf("frame-type constant count = %d, want 76", countConsts)
	}

	// Parse classifyInboundFrame's switch cases from machine.go.
	serverFile, err := parser.ParseFile(token.NewFileSet(), "machine.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	className := map[string]string{
		"inboundClassInline":  "inline",
		"inboundClassControl": "control",
		"inboundClassMachine": "machine",
		"inboundClassAgent":   "agent",
	}
	static := map[string]map[string]bool{"inline": {}, "control": {}, "machine": {}, "agent": {}}
	foundClassify := false
	for _, decl := range serverFile.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "classifyInboundFrame" || fn.Body == nil {
			continue
		}
		foundClassify = true
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			sw, ok := n.(*ast.SwitchStmt)
			if !ok {
				return true
			}
			for _, stmt := range sw.Body.List {
				clause, ok := stmt.(*ast.CaseClause)
				if !ok || len(clause.Body) != 1 {
					continue
				}
				ret, ok := clause.Body[0].(*ast.ReturnStmt)
				if !ok || len(ret.Results) != 1 {
					continue
				}
				ident, ok := ret.Results[0].(*ast.Ident)
				if !ok {
					continue
				}
				class, ok := className[ident.Name]
				if !ok {
					continue
				}
				for _, expr := range clause.List {
					sel, ok := expr.(*ast.SelectorExpr)
					if !ok {
						continue
					}
					name := sel.Sel.Name
					value, ok := constByName[name]
					if !ok {
						t.Fatalf("classifyInboundFrame references unknown protocol constant %s", name)
					}
					if static[class][value] {
						t.Fatalf("frame type %s classified twice", value)
					}
					static[class][value] = true
				}
			}
			return true
		})
	}
	if !foundClassify {
		t.Fatal("classifyInboundFrame not found")
	}
	wantCounts := map[string]int{"inline": 15, "control": 2, "machine": 12, "agent": 11}
	for class, want := range wantCounts {
		if len(static[class]) != want {
			t.Fatalf("class %s has %d entries, want %d: %v", class, len(static[class]), want, static[class])
		}
	}

	// Runtime classification must match the parsed switch exactly; every excluded constant is fallback.
	excludedNames := []string{
		"Hello", "HelloAck", "AgentKeys", "RetireAtIdle", "Deliver", "Receipt", "Spawn", "Control", "Error",
		"HarnessSet", "LauncherValidate", "LauncherSet", "Detect", "PathProbe", "DirectoryList", "WorktreeOp",
		"WorktreeGuardResult", "AgentLogRead", "AgentLogUsage", "CommandRun", "CommandCancel", "CommandLogRead",
		"SessionScan", "TelemetryConfig", "QuietHoursConfig", "DiskWatchConfig", "TurnInterrupt", "AttachmentSave",
		"AttachmentPut", "AnswerSubmit", "RetireWarm", "WarmClaimAckFrame", "KeepAlivePausedFrame", "AgentSettingsFrame",
		"KeepAliveScopeAckFrame", "ScopeRefused",
	}
	excluded := map[string]bool{}
	for _, name := range excludedNames {
		if _, ok := constByName[name]; !ok {
			t.Fatalf("excluded constant %s missing from protocol block", name)
		}
		excluded[name] = true
	}
	runtime := map[string]map[string]bool{"inline": {}, "control": {}, "machine": {}, "agent": {}, "fallback": {}}
	for name, value := range constByName {
		class := "inline"
		switch classifyInboundFrame(protocol.Frame{Type: value}) {
		case inboundClassInline:
			class = "inline"
		case inboundClassControl:
			class = "control"
		case inboundClassMachine:
			class = "machine"
		case inboundClassAgent:
			class = "agent"
		case inboundClassFallback:
			class = "fallback"
		default:
			t.Fatalf("unknown class for %s", name)
		}
		runtime[class][value] = true
		if class == "fallback" && !excluded[name] {
			t.Fatalf("inbound frame constant %s (%s) fell through to fallback", name, value)
		}
		if class != "fallback" && excluded[name] {
			t.Fatalf("outbound/handshake constant %s (%s) classified as %s", name, value, class)
		}
	}
	for class, want := range wantCounts {
		if len(runtime[class]) != want {
			t.Fatalf("runtime class %s count = %d, want %d", class, len(runtime[class]), want)
		}
		for value := range static[class] {
			if !runtime[class][value] {
				t.Fatalf("runtime class %s missing %s", class, value)
			}
		}
		for value := range runtime[class] {
			if !static[class][value] {
				t.Fatalf("runtime class %s has unparsed %s", class, value)
			}
		}
	}
	if len(runtime["fallback"]) != len(excludedNames) {
		t.Fatalf("fallback count = %d, want %d", len(runtime["fallback"]), len(excludedNames))
	}
	if got := classifyInboundFrame(protocol.Frame{Type: "future_frame_xyz"}); got != inboundClassFallback {
		t.Fatalf("unknown type class = %v, want fallback", got)
	}

	// Parse the four backticked frame lists from docs/contract.md's ordering bullet and compare with the classification.
	docRaw, err := os.ReadFile("../../docs/contract.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(docRaw)
	start := strings.Index(doc, "- Inbound dispatch and ordering:")
	if start < 0 {
		t.Fatal("contract ordering bullet missing")
	}
	end := strings.Index(doc[start:], "\n### 4.2")
	if end < 0 {
		t.Fatal("contract ordering bullet end missing")
	}
	bullet := doc[start : start+end]
	backtick := regexp.MustCompile("`([^`]+)`")
	extract := func(from, to, what string) map[string]bool {
		t.Helper()
		i := strings.Index(bullet, from)
		if i < 0 {
			t.Fatalf("contract %s list start %q missing", what, from)
		}
		j := strings.Index(bullet[i:], to)
		if j < 0 {
			t.Fatalf("contract %s list end %q missing", what, to)
		}
		out := map[string]bool{}
		for _, match := range backtick.FindAllStringSubmatch(bullet[i:i+j], -1) {
			token := match[1]
			if _, ok := constByNameValue[token]; ok {
				out[token] = true
			}
		}
		return out
	}
	docSets := map[string]map[string]bool{
		"inline":  extract("`ping`,", "are delivered in the reader when read.", "inline"),
		"control": extract("`warm_claim`", "form one bounded, ordered control queue", "control"),
		"machine": extract("`command_report`", "form one bounded, ordered machine queue", "machine"),
		"agent":   extract("Agent-scoped frames (", "form one bounded FIFO per agent", "agent"),
	}
	for class, want := range wantCounts {
		if len(docSets[class]) != want {
			t.Fatalf("contract %s list count = %d, want %d: %v", class, len(docSets[class]), want, docSets[class])
		}
		for value := range static[class] {
			if !docSets[class][value] {
				t.Fatalf("contract %s list missing %s", class, value)
			}
		}
		for value := range docSets[class] {
			if !static[class][value] {
				t.Fatalf("contract %s list has extra %s", class, value)
			}
		}
	}
	if docSets["inline"]["harness_result"] || docSets["inline"]["launcher_result"] {
		t.Fatal("inline list must not contain harness_result or launcher_result")
	}
}
