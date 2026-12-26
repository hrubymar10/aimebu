package supervisor

import (
	"context"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
)

// answeredHangTurn is a harness that delivers its final answer and then never
// ends: the field path this file is about (an accepted answer whose process
// hangs, or a supervisor that died between the answer and the exit).
type answeredHangTurn struct {
	events chan adapter.Event
	done   chan struct{}
	once   sync.Once
	// exit is what Wait reports; the zero value is a killed harness (a signal
	// exit, no terminal event).
	exit adapter.ExitInfo
}

func (t *answeredHangTurn) Events() <-chan adapter.Event { return t.events }

func (t *answeredHangTurn) Cancel() error {
	t.once.Do(func() { close(t.events); close(t.done) })
	return nil
}

func (t *answeredHangTurn) Wait() (adapter.ExitInfo, error) {
	<-t.done
	exit := t.exit
	if exit.ExitCode == 0 && !exit.TerminalEvent {
		// The zero value stands for a killed harness.
		exit.ExitCode = 137
	}
	return exit, nil
}

// waitGraceArmed waits until the turn loop has armed the answer-stop grace
// deadline (a waiter due within about two seconds of the clock's now), so the
// clock only moves once the deadline it must fire exists.
func waitGraceArmed(t *testing.T, clock *fakeTurnClock, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		clock.mu.Lock()
		armed := false
		for _, w := range clock.waiters {
			if w.at.Before(clock.now.Add(2 * time.Second)) {
				armed = true
			}
		}
		clock.mu.Unlock()
		if armed {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the answer-stop grace was never armed")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestRunTurnEndsAnsweredWhenHarnessHangsAfterItsAnswer(t *testing.T) {
	ctx := context.Background()
	journal := openTestJournal(t)
	if _, err := journal.RecordStart(ctx, StartRecord{TurnID: "turn-grace", AgentID: "agent", Mode: "normal", SpecJSON: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	clock := newFakeTurnClock()
	client := NewClient("machine", "key", "http://127.0.0.1:1", journal, adapter.NewFake())
	// A long idle deadline that never fires under the fake clock: only the
	// answer-stop grace may end this turn.
	client.TurnLimits = TurnLimitOverrides{Idle: durationPtr(time.Hour), Max: durationPtr(0)}
	client.turnClockNow = clock.Now
	client.turnClockAfter = clock.After
	oldGrace := answerStopGrace
	answerStopGrace = 200 * time.Millisecond
	t.Cleanup(func() { answerStopGrace = oldGrace })

	turn := &answeredHangTurn{events: make(chan adapter.Event), done: make(chan struct{})}
	client.active["agent"] = "turn-grace"
	client.running["agent"] = turn
	client.turns.Add(1)
	go client.runTurn(ctx, protocol.Delivery{AgentID: "agent", TurnID: "turn-grace", Mode: adapter.ModeNormal, Agent: adapter.AgentSpec{Tool: "opencode"}}, turn)
	finished := make(chan struct{})
	go func() { client.turns.Wait(); close(finished) }()

	// The harness answers, then hangs.
	if !clock.waitArmed(5 * time.Second) {
		t.Fatal("the turn's watchdog never armed its first deadline")
	}
	go func() {
		turn.events <- adapter.Event{Kind: adapter.EventFinalAnswer, Answer: []byte(`{"messages":[{"role":"assistant","content":"done"}]}`)}
	}()
	waitGraceArmed(t, clock, 5*time.Second)

	clock.advance(time.Second)
	select {
	case <-finished:
	case <-time.After(10 * time.Second):
		t.Fatal("a harness that answered and hung was never ended")
	}

	exits, err := journal.PendingExits(ctx)
	if err != nil || len(exits) != 1 {
		t.Fatalf("exits=%+v %v", exits, err)
	}
	exit := exits[0].Exit
	if !exit.TerminalEvent {
		t.Fatalf("a grace-ended turn must be terminal: %+v", exit)
	}
	if exit.ExitCode != 0 {
		t.Fatalf("a grace-ended turn ends answered with exit 0, got %d", exit.ExitCode)
	}
	if exit.CancelIntent || exit.Interrupted {
		t.Fatalf("a grace-ended turn is answered, not cancelled or interrupted: %+v", exit)
	}
	if !strings.Contains(exit.ErrorEvent, "answer") {
		t.Fatalf("the exit must carry the grace evidence: %+v", exit)
	}
	answers, err := journal.PendingAnswers(ctx)
	if err != nil || len(answers) != 1 {
		t.Fatalf("the answer must be journaled: %+v %v", answers, err)
	}
}

func TestRunTurnHarnessExitsWithinGraceIsUntouched(t *testing.T) {
	ctx := context.Background()
	journal := openTestJournal(t)
	if _, err := journal.RecordStart(ctx, StartRecord{TurnID: "turn-grace2", AgentID: "agent", Mode: "normal", SpecJSON: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	clock := newFakeTurnClock()
	client := NewClient("machine", "key", "http://127.0.0.1:1", journal, adapter.NewFake())
	client.TurnLimits = TurnLimitOverrides{Idle: durationPtr(time.Hour), Max: durationPtr(0)}
	client.turnClockNow = clock.Now
	client.turnClockAfter = clock.After
	oldGrace := answerStopGrace
	answerStopGrace = 200 * time.Millisecond
	t.Cleanup(func() { answerStopGrace = oldGrace })

	events := make(chan adapter.Event)
	done := make(chan struct{})
	once := sync.Once{}
	turn := &answeredHangTurn{events: events, done: done, exit: adapter.ExitInfo{ExitCode: 0, TerminalEvent: true}}
	go func() {
		events <- adapter.Event{Kind: adapter.EventFinalAnswer, Answer: []byte(`{"messages":[{"role":"assistant","content":"done"}]}`)}
		// The harness ends by itself well within the grace, with its own exit:
		// its event stream closes with it.
		once.Do(func() { close(events); close(done) })
	}()
	client.active["agent"] = "turn-grace2"
	client.running["agent"] = turn
	client.turns.Add(1)
	go client.runTurn(ctx, protocol.Delivery{AgentID: "agent", TurnID: "turn-grace2", Mode: adapter.ModeNormal, Agent: adapter.AgentSpec{Tool: "opencode"}}, turn)
	finished := make(chan struct{})
	go func() { client.turns.Wait(); close(finished) }()

	select {
	case <-finished:
	case <-time.After(10 * time.Second):
		exits, err := journal.PendingExits(ctx)
		stacks := make([]byte, 1<<20)
		stacks = stacks[:runtime.Stack(stacks, true)]
		t.Fatalf("the turn never ended: exits=%+v %v; stacks:\n%s", exits, err, stacks)
	}
	exits, err := journal.PendingExits(ctx)
	if err != nil || len(exits) != 1 {
		t.Fatalf("exits=%+v %v", exits, err)
	}
	if exits[0].Exit.ExitCode != 0 || !exits[0].Exit.TerminalEvent || strings.Contains(exits[0].Exit.ErrorEvent, "answer") {
		t.Fatalf("a harness that ends within the grace keeps its own exit: %+v", exits[0].Exit)
	}
}

// TestSettleDeadTurnsEndsAnAnsweredTurnAsAnswered covers the restart path: a
// supervisor died after the turn's answer was journaled but before its exit.
// The next holder settles that turn as answered — never as supervisor_lost.
func TestSettleDeadTurnsEndsAnAnsweredTurnAsAnswered(t *testing.T) {
	ctx := context.Background()
	journal := openTestJournal(t)
	if _, err := journal.RecordStart(ctx, StartRecord{TurnID: "turn-answered", AgentID: "agent", Mode: "normal", SpecJSON: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	digest := strings.Repeat("a", 64)
	if _, err := journal.RecordAnswer(ctx, "turn-answered", 0, digest, []byte(`{"messages":[]}`), true); err != nil {
		t.Fatal(err)
	}
	// Backdate the answer so its stop grace is provably spent before
	// settleDeadTurns runs: RecordAnswer stamps the current time, and on a
	// fast host settleDeadTurns can otherwise land inside the grace and take
	// the asynchronous path instead of settling synchronously here.
	if _, err := journal.db.ExecContext(ctx, `UPDATE answer SET created_at=? WHERE turn_id=?`,
		time.Now().UTC().Add(-time.Minute).Format("2006-01-02T15:04:05.000000000Z"), "turn-answered"); err != nil {
		t.Fatal(err)
	}
	oldGrace := answerStopGrace
	answerStopGrace = time.Millisecond
	t.Cleanup(func() { answerStopGrace = oldGrace })

	client := NewClient("machine", "key", "http://127.0.0.1:1", journal, adapter.NewFake())
	client.ProcessStartState = func(int) (ProcessStartState, string) { return StartGone, "" }
	if _, err := client.settleDeadTurns(ctx, false); err != nil {
		t.Fatal(err)
	}
	exits, err := journal.PendingExits(ctx)
	if err != nil || len(exits) != 1 {
		t.Fatalf("exits=%+v %v", exits, err)
	}
	exit := exits[0].Exit
	if !exit.TerminalEvent || exit.ExitCode != 0 {
		t.Fatalf("an answered turn must be settled answered, got %+v", exit)
	}
	if exit.ErrorEvent == "supervisor_lost" || strings.Contains(exit.ErrorEvent, "supervisor died") {
		t.Fatalf("an answered turn must not be settled as supervisor_lost: %+v", exit)
	}
}

// The turn's answer disarms the hung-tool watch: once the final answer is journaled the answer-stop grace is the only deadline left, and
// no tool_stalled report is sent after it, even when the tool call was still open when the answer arrived.
func TestRunTurnAnswerDisarmsTheHungToolReport(t *testing.T) {
	ctx := context.Background()
	journal := openTestJournal(t)
	if _, err := journal.RecordStart(ctx, StartRecord{TurnID: "turn-grace-tool", AgentID: "agent", Mode: "normal", SpecJSON: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	clock := newFakeTurnClock()
	client := NewClient("machine", "key", "http://127.0.0.1:1", journal, adapter.NewFake())
	// A long idle deadline that would outlive the whole test: only the hung-tool report and the answer-stop grace may act on this turn.
	client.TurnLimits = TurnLimitOverrides{Idle: durationPtr(time.Hour), Max: durationPtr(0)}
	client.turnClockNow = clock.Now
	client.turnClockAfter = clock.After
	reports := make(chan protocol.ToolStall, 4)
	client.toolStallSink = func(stall protocol.ToolStall) { reports <- stall }
	oldGrace := answerStopGrace
	answerStopGrace = time.Hour // the grace must not outrun the advance that proves the report timer is gone
	t.Cleanup(func() { answerStopGrace = oldGrace })

	turn := &answeredHangTurn{events: make(chan adapter.Event, 4), done: make(chan struct{})}
	client.active["agent"] = "turn-grace-tool"
	client.running["agent"] = turn
	client.turns.Add(1)
	go client.runTurn(ctx, protocol.Delivery{AgentID: "agent", TurnID: "turn-grace-tool", Mode: adapter.ModeNormal, Agent: adapter.AgentSpec{Tool: "opencode"}}, turn)
	finished := make(chan struct{})
	go func() { client.turns.Wait(); close(finished) }()

	// A tool call opens and stays open with no events.
	if !clock.waitArmed(5 * time.Second) {
		t.Fatal("the turn's watchdog never armed its first deadline")
	}
	turn.events <- adapter.Event{Kind: adapter.EventActivity, SourceEventID: "start", Summary: "tool_execution_start",
		Tools: []adapter.ToolEvent{{ID: "cmd", Name: "bash", Command: "cargo test"}}}
	waitJournalEvent(t, journal, "tool_execution_start")

	// The harness answers while the tool is still open: the answer is journaled, the watch is swapped for an empty one, and the
	// answer-stop grace becomes the only deadline left — the hung-tool timer with it.
	turn.events <- adapter.Event{Kind: adapter.EventFinalAnswer, Answer: []byte(`{"messages":[{"role":"assistant","content":"done"}]}`)}
	waitJournaledAnswer(t, journal)

	// Past the hung-tool threshold nothing is reported: the swap disarmed the report timer, and the stale timer the clock still fires
	// reaches a channel the turn no longer reads.
	clock.advance(15 * time.Minute)
	select {
	case stall := <-reports:
		t.Fatalf("a tool_stalled report after the answer: %+v", stall)
	case <-time.After(200 * time.Millisecond):
	}

	// The grace still ends the turn as answered, and no report arrives for that either.
	clock.advance(time.Hour)
	select {
	case <-finished:
	case <-time.After(10 * time.Second):
		t.Fatal("the answered turn was never ended")
	}
	exits, err := journal.PendingExits(ctx)
	if err != nil || len(exits) != 1 {
		t.Fatalf("exits=%+v %v", exits, err)
	}
	exit := exits[0].Exit
	if !exit.TerminalEvent || exit.ExitCode != 0 || exit.CancelIntent {
		t.Fatalf("the turn must end answered: %+v", exit)
	}
	answers, err := journal.PendingAnswers(ctx)
	if err != nil || len(answers) != 1 {
		t.Fatalf("answers=%+v %v", answers, err)
	}
	select {
	case stall := <-reports:
		t.Fatalf("a tool_stalled report after the answer: %+v", stall)
	default:
	}
}
