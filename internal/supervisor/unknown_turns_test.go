package supervisor

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
)

// The hello_ack's unknown_turns settle (for a turn the store does not know or one of an agent no longer bound on the
// machine) takes a row's exec into account: a running row takes the recorded end and is acknowledged, an exited row is
// acknowledged, an answered row without a terminal receipt takes one, and a turn the journal does not hold settles
// nothing. Whatever the shape, the turn then leaves OpenTurns, PendingExits and PendingAnswers — the three readings Owes
// counts — so a journal whose only debt was that turn owes nothing.
func TestSettleUnknownTurnLeavesNoTraceInTheInventory(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	j, err := OpenJournal(ctx, filepath.Join(t.TempDir(), "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	const agent = "agent-unknown"
	start := func(turnID string) {
		t.Helper()
		if _, err := j.RecordStart(ctx, StartRecord{TurnID: turnID, AgentID: agent, Generation: 0, Mode: "normal", SpecJSON: json.RawMessage(`{}`)}); err != nil {
			t.Fatal(err)
		}
	}
	// Running: the settle records the end (the stop's cancel, exit 130) and acks it in one step.
	start("turn-unknown-running")
	// Exited and unacknowledged: the settle acks it.
	start("turn-unknown-exited")
	if err := j.RecordExitInfo(ctx, "turn-unknown-exited", adapter.ExitInfo{ExitCode: 7}); err != nil {
		t.Fatal(err)
	}
	// Answered, no terminal receipt: the settle writes one.
	start("turn-unknown-answered")
	if _, err := j.RecordAnswer(ctx, "turn-unknown-answered", 0, "digest-a", json.RawMessage(`{"messages":[]}`), true); err != nil {
		t.Fatal(err)
	}
	for _, turnID := range []string{"turn-unknown-running", "turn-unknown-exited", "turn-unknown-answered"} {
		if settled, err := j.SettleUnknownTurn(ctx, turnID); err != nil || !settled {
			t.Fatalf("settle %s: settled=%t err=%v", turnID, settled, err)
		}
	}
	// A turn the journal does not hold settles nothing.
	if settled, err := j.SettleUnknownTurn(ctx, "turn-never-recorded"); err != nil || settled {
		t.Fatalf("settle of an absent row: settled=%t err=%v", settled, err)
	}
	open, err := j.OpenTurns(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(open) != 0 {
		t.Fatalf("the inventory still holds turns: %+v", open)
	}
	exits, err := j.PendingExits(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(exits) != 0 {
		t.Fatalf("exits still pending: %+v", exits)
	}
	answers, err := j.PendingAnswers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(answers) != 0 {
		t.Fatalf("answers still pending: %+v", answers)
	}
	if j.Owes(ctx) {
		t.Fatal("the journal still owes work after every unknown turn settled")
	}
	// The running row's recorded end is the stop's cancel: exit 130 with a cancel intent.
	var exitCode, cancelIntent int
	if err := j.db.QueryRowContext(ctx, `SELECT exit_code,cancel_intent FROM turn_start WHERE turn_id='turn-unknown-running'`).Scan(&exitCode, &cancelIntent); err != nil {
		t.Fatal(err)
	}
	if exitCode != 130 || cancelIntent != 1 {
		t.Fatalf("the running row's recorded end: exit_code=%d cancel_intent=%d", exitCode, cancelIntent)
	}
}

// blockingTurn is a fake running turn whose Wait blocks until Cancel (or Terminate) is called, the way a live harness process waits.
type blockingTurn struct {
	events   chan adapter.Event
	cancel   chan struct{}
	tornDown chan struct{}
}

func newBlockingTurn() *blockingTurn {
	return &blockingTurn{events: make(chan adapter.Event), cancel: make(chan struct{}), tornDown: make(chan struct{})}
}

func (t *blockingTurn) Events() <-chan adapter.Event { return t.events }
func (t *blockingTurn) Cancel() error {
	select {
	case <-t.cancel:
	default:
		close(t.cancel)
	}
	return nil
}
func (t *blockingTurn) Wait() (adapter.ExitInfo, error) {
	<-t.cancel
	return adapter.ExitInfo{ExitCode: 130, CancelIntent: true}, nil
}

// The real race: SettleUnknownTurn writes the running row's end (exit 130, acked) while the process's own waiter is still
// alive. When that waiter later observes the exit it must neither reopen the settled row nor record a second end — the
// journal's RecordExitInfo updates only a row still running, so the waiter's write is refused with ErrNoRows and the turn
// ends quietly (internal/supervisor/client.go:1960-1972) — and no exit is sent for it (the settled row is not pending, and
// the server would refuse the frame anyway: the turn row is gone, or the agent is no longer bound on this machine).
func TestSettleUnknownTurnEndsTheLiveProcessOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	j, err := OpenJournal(ctx, filepath.Join(t.TempDir(), "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	const agent, turnID = "agent-live", "turn-unknown-live"
	if _, err := j.RecordStart(ctx, StartRecord{TurnID: turnID, AgentID: agent, Generation: 0, Mode: "normal", SpecJSON: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	turn := newBlockingTurn()
	client := NewClient("mch_test", "key", "http://127.0.0.1:1", j, adapter.NewFake())
	client.mu.Lock()
	client.active = map[string]string{agent: turnID}
	client.running = map[string]adapter.Turn{agent: turn}
	client.activeTurns = map[string]activeTurn{agent: {turnID: turnID, mode: adapter.ModeNormal}}
	client.mu.Unlock()
	// A pending exit of ANOTHER turn, so the test can tell a resend of it (the removed loop's behaviour) from sending nothing.
	if _, err := j.RecordStart(ctx, StartRecord{TurnID: "turn-other-exited", AgentID: agent, Generation: 0, Mode: "normal", SpecJSON: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	if err := j.RecordExitInfo(ctx, "turn-other-exited", adapter.ExitInfo{ExitCode: 3}); err != nil {
		t.Fatal(err)
	}
	if err := client.settleUnknownTurns(ctx, protocol.Frame{V: protocol.Version, Type: protocol.HelloAck, UnknownTurns: []protocol.UnknownTurn{{AgentID: agent, Generation: 0, TurnID: turnID}}}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-turn.cancel:
	default:
		t.Fatal("the live process was not asked to end")
	}
	// Admission is NOT freed by the settle: the process is still dying, so a new delivery for the agent is refused locally and
	// cannot start a second process on the session (the old code deleted c.active before the cancel, freeing admission early).
	// The check reads the same admission the delivery's busy guard reads (handleDeliver, internal/supervisor/client.go:1407-1409).
	client.mu.Lock()
	busy := client.active[agent] != ""
	client.mu.Unlock()
	if !busy {
		t.Fatal("the settle freed the agent's admission while its old process was still dying")
	}
	// The process ends, the way the real waiter would see it; its own exit write must not reopen the row or record a second end.
	exit, err := turn.Wait()
	if err != nil {
		t.Fatal(err)
	}
	if err := j.RecordExitInfo(ctx, turnID, exit); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("the waiter's exit write was not refused for the settled row: %v", err)
	}
	var exitCode, cancelIntent, exitAcked int
	if err := j.db.QueryRowContext(ctx, `SELECT exit_code,cancel_intent,exit_acked FROM turn_start WHERE turn_id=?`, turnID).Scan(&exitCode, &cancelIntent, &exitAcked); err != nil {
		t.Fatal(err)
	}
	if exitCode != 130 || cancelIntent != 1 || exitAcked != 1 {
		t.Fatalf("the settled row changed under the waiter: exit_code=%d cancel_intent=%d exit_acked=%d", exitCode, cancelIntent, exitAcked)
	}
	exits, err := j.PendingExits(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(exits) != 1 || exits[0].TurnID != "turn-other-exited" {
		t.Fatalf("the settled turn left the pending exits: %+v", exits)
	}
	// The other turn's pending exit is Owes' remaining debt; the server's own ack clears it in production, so clear it here the
	// same way before reading Owes.
	if err := j.AcknowledgeExit(ctx, "turn-other-exited"); err != nil {
		t.Fatal(err)
	}
	if j.Owes(ctx) {
		t.Fatal("the journal still owes the settled turn")
	}
}

// blockingTerminateTurn is a fake container turn whose Terminate blocks until the test releases it: a launcher that uses its
// whole terminate grace.
type blockingTerminateTurn struct {
	*blockingTurn
	releaseTerminate chan struct{}
	terminated       chan struct{}
}

func newBlockingTerminateTurn() *blockingTerminateTurn {
	t := &blockingTerminateTurn{blockingTurn: newBlockingTurn(), releaseTerminate: make(chan struct{}), terminated: make(chan struct{})}
	return t
}

func (t *blockingTerminateTurn) Terminate(time.Duration) bool {
	close(t.terminated)
	<-t.releaseTerminate
	return true
}

// The terminate of a container turn runs in its own goroutine (the way signalTurnInterrupt runs it,
// internal/supervisor/turn_interrupt.go:117-122), so the settle returns while the launcher is still using its grace: a hello
// handling must not wait turnInterruptTerminateGrace for a slow launcher. The journal row is settled regardless.
func TestSettleUnknownTurnReturnsWhileTerminateBlocks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	j, err := OpenJournal(ctx, filepath.Join(t.TempDir(), "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	const agent, turnID = "agent-terminate", "turn-unknown-terminate"
	if _, err := j.RecordStart(ctx, StartRecord{TurnID: turnID, AgentID: agent, Generation: 0, Mode: "normal", SpecJSON: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	turn := newBlockingTerminateTurn()
	client := NewClient("mch_test", "key", "http://127.0.0.1:1", j, adapter.NewFake())
	client.mu.Lock()
	client.active = map[string]string{agent: turnID}
	client.running = map[string]adapter.Turn{agent: turn}
	client.activeTurns = map[string]activeTurn{agent: {turnID: turnID, mode: adapter.ModeNormal, containerized: true, confirmsEnd: true}}
	client.mu.Unlock()
	done := make(chan error, 1)
	go func() {
		done <- client.settleUnknownTurns(ctx, protocol.Frame{V: protocol.Version, Type: protocol.HelloAck, UnknownTurns: []protocol.UnknownTurn{{AgentID: agent, Generation: 0, TurnID: turnID}}})
	}()
	<-turn.terminated // the terminate started; it now blocks until the test releases it
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the settle did not return while Terminate blocked: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("the settle blocked behind the terminate's grace period")
	}
	close(turn.releaseTerminate)
	var exitCode, cancelIntent, exitAcked int
	if err := j.db.QueryRowContext(ctx, `SELECT exit_code,cancel_intent,exit_acked FROM turn_start WHERE turn_id=?`, turnID).Scan(&exitCode, &cancelIntent, &exitAcked); err != nil {
		t.Fatal(err)
	}
	if exitCode != 130 || cancelIntent != 1 || exitAcked != 1 {
		t.Fatalf("the settled row: exit_code=%d cancel_intent=%d exit_acked=%d", exitCode, cancelIntent, exitAcked)
	}
	open, err := j.OpenTurns(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(open) != 0 {
		t.Fatalf("the inventory still holds turns: %+v", open)
	}
}
