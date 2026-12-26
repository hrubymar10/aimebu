package supervisor

import (
	"context"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
)

func durationPtr(d time.Duration) *time.Duration { return &d }

func TestTurnLimitsFromEnvAndPerHarnessDefaults(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	none, err := TurnLimitsFromEnv(env(nil))
	if err != nil || none.Idle != nil || none.Max != nil || none.Ack != nil || none.FirstEvent != nil {
		t.Fatalf("unset: %+v %v", none, err)
	}
	// Every harness shares the defaults now: 30 minutes idle, 90 minutes overall, 90 seconds prompt acknowledgement,
	// 3 minutes for a cold turn's first event, and a 15-minute hung-tool report.
	defaults := TurnLimits{Idle: 30 * time.Minute, Max: 90 * time.Minute, Ack: 90 * time.Second, FirstEvent: 3 * time.Minute, ToolStall: 15 * time.Minute}
	if got := none.For("pi"); got != defaults {
		t.Fatalf("pi defaults: %+v", got)
	}
	for _, tool := range []string{"claude", "codex", "opencode", "vibe", "fake", ""} {
		if got := none.For(tool); got != defaults {
			t.Fatalf("%s defaults: %+v", tool, got)
		}
	}
	got, err := TurnLimitsFromEnv(env(map[string]string{TurnIdleEnv: "90s", TurnMaxEnv: "2h", TurnAckEnv: "45s", TurnFirstEventEnv: "4m"}))
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"pi", "codex"} {
		if limits := got.For(tool); limits != (TurnLimits{Idle: 90 * time.Second, Max: 2 * time.Hour, Ack: 45 * time.Second, FirstEvent: 4 * time.Minute, ToolStall: 15 * time.Minute}) {
			t.Fatalf("%s override: %+v", tool, limits)
		}
	}
	// "0" disables a deadline everywhere, including the default cap and the cold first-event deadline. The hung-tool report has no
	// override: it is always the 15-minute default.
	got, err = TurnLimitsFromEnv(env(map[string]string{TurnMaxEnv: "0", TurnFirstEventEnv: "0"}))
	if err != nil || got.For("pi") != (TurnLimits{Idle: 30 * time.Minute, Ack: 90 * time.Second, ToolStall: 15 * time.Minute}) {
		t.Fatalf("max=0: %+v %v", got, err)
	}
	for _, bad := range []string{"soon", "-5s"} {
		if _, err := TurnLimitsFromEnv(env(map[string]string{TurnIdleEnv: bad})); err == nil || !strings.Contains(err.Error(), TurnIdleEnv) {
			t.Fatalf("%q: err=%v", bad, err)
		}
		if _, err := TurnLimitsFromEnv(env(map[string]string{TurnAckEnv: bad})); err == nil || !strings.Contains(err.Error(), TurnAckEnv) {
			t.Fatalf("%q ack: err=%v", bad, err)
		}
		if _, err := TurnLimitsFromEnv(env(map[string]string{TurnFirstEventEnv: bad})); err == nil || !strings.Contains(err.Error(), TurnFirstEventEnv) {
			t.Fatalf("%q first event: err=%v", bad, err)
		}
	}
}

func TestTurnWatchPolicy(t *testing.T) {
	base := time.Unix(1000, 0)
	w := newTurnWatch(TurnLimits{Idle: 10 * time.Second, Max: time.Minute}, base)
	if d, r, ok := w.next(); !ok || r != turnStallIdle || !d.Equal(base.Add(10*time.Second)) {
		t.Fatalf("initial %v %v %v", d, r, ok)
	}
	w.observe(nil, base.Add(8*time.Second))
	if d, _, _ := w.next(); !d.Equal(base.Add(18 * time.Second)) {
		t.Fatalf("output must push the idle deadline, got %v", d)
	}
	w.observe([]adapter.ToolEvent{{ID: "a"}, {ID: "b"}}, base.Add(9*time.Second))
	if d, r, _ := w.next(); r != turnStallMax || !d.Equal(base.Add(time.Minute)) {
		t.Fatalf("running tools suspend idle: %v %v", d, r)
	}
	w.observe([]adapter.ToolEvent{{ID: "a", Done: true}}, base.Add(30*time.Second))
	if _, r, _ := w.next(); r != turnStallMax {
		t.Fatalf("one tool still running: %v", r)
	}
	w.observe([]adapter.ToolEvent{{ID: "b", Done: true}, {ID: "stray", Done: true}}, base.Add(40*time.Second))
	if d, r, _ := w.next(); r != turnStallIdle || !d.Equal(base.Add(50*time.Second)) {
		t.Fatalf("idle resumes after the last tool (a stray end must not go negative): %v %v", d, r)
	}
	w.observe(nil, base.Add(55*time.Second))
	if _, r, _ := w.next(); r != turnStallMax {
		t.Fatalf("wall-clock cap wins when nearer: %v", r)
	}
	if _, _, ok := newTurnWatch(TurnLimits{}, base).next(); ok {
		t.Fatal("zero limits disable all deadlines")
	}
	// An ID-less start (harness gave no ID) pairs with an ID-less end.
	w = newTurnWatch(TurnLimits{Idle: time.Second}, base)
	w.observe([]adapter.ToolEvent{{}}, base)
	if _, _, ok := w.next(); ok {
		t.Fatal("ID-less tool start must suspend idle")
	}
	w.observe([]adapter.ToolEvent{{Done: true}}, base)
	if _, r, ok := w.next(); !ok || r != turnStallIdle {
		t.Fatal("ID-less tool end must resume idle")
	}
}

func TestTurnWatchPromptAck(t *testing.T) {
	base := time.Unix(1000, 0)
	turn := &promptAckTurn{required: true}
	w := newTurnWatch(TurnLimits{Idle: 30 * time.Minute, Max: 2 * time.Hour, Ack: 90 * time.Second}, base)
	w.expectPromptAck(turn, base)
	if d, r, ok := w.next(); !ok || r != turnStallAck || !d.Equal(base.Add(90*time.Second)) {
		t.Fatalf("initial ack deadline: %v %v %v", d, r, ok)
	}
	// Output before the acknowledgement pushes the ack deadline forward with the idle deadline, so a CLI busy with its own
	// query is not mistaken for one that never took the prompt.
	w.touch(base.Add(60 * time.Second))
	if d, r, ok := w.next(); !ok || r != turnStallAck || !d.Equal(base.Add(150*time.Second)) {
		t.Fatalf("ack deadline after raw output: %v %v %v", d, r, ok)
	}
	w.observe(nil, base.Add(70*time.Second))
	if d, r, ok := w.next(); !ok || r != turnStallAck || !d.Equal(base.Add(160*time.Second)) {
		t.Fatalf("ack deadline after event output: %v %v %v", d, r, ok)
	}
	// Acknowledging the prompt drops the deadline and leaves the idle and wall-clock deadlines untouched.
	turn.ack(base.Add(10 * time.Second))
	w.clearAcknowledgedPrompt(turn)
	if d, r, ok := w.next(); !ok || r != turnStallIdle || !d.Equal(base.Add(70*time.Second+30*time.Minute)) {
		t.Fatalf("after ack: %v %v %v", d, r, ok)
	}
	// A turn that does not require an acknowledgement arms nothing, and zero disables the deadline.
	quiet := &promptAckTurn{required: false}
	w = newTurnWatch(TurnLimits{Idle: 30 * time.Minute, Ack: 90 * time.Second}, base)
	w.expectPromptAck(quiet, base)
	if d, r, _ := w.next(); r != turnStallIdle || !d.Equal(base.Add(30*time.Minute)) {
		t.Fatalf("no prompt acknowledgement required: %v %v", d, r)
	}
	w = newTurnWatch(TurnLimits{Idle: 30 * time.Minute, Ack: 0}, base)
	w.expectPromptAck(turn, base)
	if d, r, _ := w.next(); r != turnStallIdle || !d.Equal(base.Add(30*time.Minute)) {
		t.Fatalf("ack deadline disabled: %v %v", d, r)
	}
}

type promptAckTurn struct {
	at       time.Time
	required bool
}

func (t *promptAckTurn) PromptAck() (time.Time, bool) { return t.at, t.required }
func (t *promptAckTurn) ack(at time.Time)             { t.at = at }

func TestTurnLimitReasonText(t *testing.T) {
	limits := TurnLimits{Idle: 30 * time.Minute, Max: 2 * time.Hour, Ack: 90 * time.Second}
	if got := turnStallMax.describe(limits); got != "turn exceeded the 2h0m0s turn limit" {
		t.Fatalf("max reason = %q", got)
	} else if kind, duration, ok := protocol.ParseTurnLimitReason(got); !ok || kind != "max" || duration != limits.Max {
		t.Fatalf("max watchdog reason does not parse: %q, %s, %t", kind, duration, ok)
	}
	if got := turnStallIdle.describe(limits); got != "turn produced no output for 30m0s (AIMEBU_TURN_IDLE)" {
		t.Fatalf("idle reason = %q", got)
	} else if kind, duration, ok := protocol.ParseTurnLimitReason(got); !ok || kind != "idle" || duration != limits.Idle {
		t.Fatalf("idle watchdog reason does not parse: %q, %s, %t", kind, duration, ok)
	}
	if got := turnStallAck.describe(limits); got != "the warm harness did not acknowledge the turn prompt within 1m30s (AIMEBU_TURN_ACK)" {
		t.Fatalf("ack reason = %q", got)
	} else if kind, duration, ok := protocol.ParseTurnLimitReason(got); !ok || kind != "ack" || duration != limits.Ack {
		t.Fatalf("ack watchdog reason does not parse: %q, %s, %t", kind, duration, ok)
	}
}

// stallWindDownBudget bounds how long a killed turn may take to finish winding down.
const stallWindDownBudget = 60 * time.Second

func stalledTurn(t *testing.T, tool string, limits TurnLimitOverrides, steps ...adapter.Step) (*Journal, *Client, string) {
	t.Helper()
	ctx := context.Background()
	journal, err := openJournalForTest(ctx, filepath.Join(t.TempDir(), "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { journal.Close() })
	fake := adapter.NewFake()
	fake.Script("turn-stall", steps...)
	turn, err := fake.Start(ctx, adapter.TurnSpec{TurnID: "turn-stall", Mode: adapter.ModeNormal})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := journal.RecordStart(ctx, StartRecord{TurnID: "turn-stall", AgentID: "agent", Mode: "normal", SpecJSON: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	client := NewClient("machine", "key", "http://127.0.0.1:1", journal, fake)
	client.TurnLimits = limits
	reported := make(chan error, 4)
	client.OnError = func(err error) {
		if strings.Contains(err.Error(), "stalled") || strings.Contains(err.Error(), "turn exceeded the") {
			select {
			case reported <- err:
			default:
			}
		}
	}
	client.active["agent"] = "turn-stall"
	client.running["agent"] = turn
	client.turns.Add(1)
	go client.runTurn(ctx, protocol.Delivery{AgentID: "agent", TurnID: "turn-stall", Agent: adapter.AgentSpec{Tool: tool}}, turn)
	done := make(chan struct{})
	go func() { client.turns.Wait(); close(done) }()
	// The watchdog fires at the limit (tens or hundreds of milliseconds here), but winding the killed turn down
	// (draining its events, journalling the exit) is disk and CPU work, which took seconds on a machine running
	// other suites. This wait only bounds a turn that never ends, so it is generous; what the tests prove (that
	// a stall is recorded, and as which limit) is asserted on the journal afterwards, not on how fast it happened.
	began := time.Now()
	select {
	case <-done:
	case <-time.After(stallWindDownBudget):
		// A turn that does not end in this long is either a machine starved of CPU and disk or a real hang: the goroutines say which (the stack of the
		// wind-down, or the journal write it waits on), so a failure under load leaves its own evidence.
		stacks := make([]byte, 1<<20)
		stacks = stacks[:runtime.Stack(stacks, true)]
		t.Fatalf("hung turn was never killed (waited %s); goroutines:\n%s", time.Since(began).Round(time.Millisecond), stacks)
	}
	select {
	case err := <-reported:
		return journal, client, err.Error()
	default:
		return journal, client, ""
	}
}

func assertStallRecorded(t *testing.T, journal *Journal, want string) {
	t.Helper()
	exits, err := journal.PendingExits(context.Background())
	if err != nil || len(exits) != 1 {
		t.Fatalf("exits=%+v %v", exits, err)
	}
	exit := exits[0].Exit
	if exit.CancelIntent {
		t.Fatal("a watchdog kill must not look like an owner cancel")
	}
	if exit.TerminalEvent || exit.ExitCode == 0 {
		t.Fatalf("exit=%+v", exit)
	}
	if !strings.Contains(exit.ErrorEvent, want) || !strings.Contains(exit.StderrTail, want) {
		t.Fatalf("diagnostic missing %q: %+v", want, exit)
	}
}

func TestRunTurnKillsSilentHarness(t *testing.T) {
	journal, _, report := stalledTurn(t, "claude", TurnLimitOverrides{Idle: durationPtr(80 * time.Millisecond)}, adapter.Step{Kind: adapter.StepHang})
	assertStallRecorded(t, journal, "no output")
	if !strings.Contains(report, "stalled") {
		t.Fatalf("report=%q", report)
	}
	exits, err := journal.PendingExits(context.Background())
	if err != nil || len(exits) != 1 || !exits[0].Exit.LimitStall {
		t.Fatalf("a watchdog kill must be marked as a limit stall: %+v %v", exits, err)
	}
}

func TestRunTurnWallClockCapKillsChattyHarness(t *testing.T) {
	// Output every 30ms keeps the idle deadline fresh; only the cap can fire.
	var steps []adapter.Step
	for i := 0; i < 400; i++ {
		steps = append(steps,
			adapter.Step{Kind: adapter.StepEmit, Event: adapter.Event{Kind: adapter.EventActivity, SourceEventID: fmt.Sprintf("tick-%d", i), Summary: "turn_start"}},
			adapter.Step{Kind: adapter.StepEffect, Effect: func(context.Context) error { time.Sleep(30 * time.Millisecond); return nil }})
	}
	journal, _, report := stalledTurn(t, "pi", TurnLimitOverrides{Idle: durationPtr(time.Second), Max: durationPtr(150 * time.Millisecond)}, steps...)
	assertStallRecorded(t, journal, "turn exceeded the 150ms turn limit")
	if !strings.Contains(report, "turn exceeded the 150ms turn limit") || strings.Contains(report, "stalled") {
		t.Fatalf("supervisor log = %q", report)
	}
}

func TestRunTurnWithoutLimitsLeavesCleanExitAlone(t *testing.T) {
	journal, _, report := stalledTurn(t, "codex", TurnLimitOverrides{Idle: durationPtr(time.Second), Max: durationPtr(time.Minute)},
		adapter.Step{Kind: adapter.StepExit, Exit: adapter.ExitInfo{ExitCode: 0, TerminalEvent: true}})
	exits, err := journal.PendingExits(context.Background())
	if err != nil || len(exits) != 1 || exits[0].Exit.ErrorEvent != "" || report != "" {
		t.Fatalf("exits=%+v report=%q %v", exits, report, err)
	}
}

// A harness that has announced a running tool and then goes silent (Codex
// and Claude emit nothing while a long command runs) must survive the idle
// deadline; only the wall-clock cap, when one applies, ends it.
func TestRunTurnSilentToolSuspendsIdleKill(t *testing.T) {
	for _, tool := range []string{"codex", "claude", "pi"} {
		t.Run(tool, func(t *testing.T) {
			started := adapter.Step{Kind: adapter.StepEmit, Event: adapter.Event{Kind: adapter.EventActivity, SourceEventID: "tool-start", Summary: "tool", Tools: []adapter.ToolEvent{{ID: "cmd"}}}}
			journal, _, _ := stalledTurn(t, tool, TurnLimitOverrides{Idle: durationPtr(60 * time.Millisecond), Max: durationPtr(400 * time.Millisecond)}, started, adapter.Step{Kind: adapter.StepHang})
			exits, err := journal.PendingExits(context.Background())
			if err != nil || len(exits) != 1 {
				t.Fatalf("exits=%+v %v", exits, err)
			}
			if !strings.Contains(exits[0].Exit.ErrorEvent, "turn exceeded the 400ms turn limit") {
				t.Fatalf("a running tool must defer the idle kill to the wall-clock cap, got %q", exits[0].Exit.ErrorEvent)
			}
		})
	}
}

func TestRunTurnChattyHarnessFinishesUnderDefaults(t *testing.T) {
	// Defaults (30m idle, 90m cap): a chatty turn that finishes is never killed.
	var steps []adapter.Step
	for i := 0; i < 10; i++ {
		steps = append(steps,
			adapter.Step{Kind: adapter.StepEmit, Event: adapter.Event{Kind: adapter.EventActivity, SourceEventID: fmt.Sprintf("t-%d", i), Summary: "assistant"}},
			adapter.Step{Kind: adapter.StepEffect, Effect: func(context.Context) error { time.Sleep(10 * time.Millisecond); return nil }})
	}
	steps = append(steps, adapter.Step{Kind: adapter.StepExit, Exit: adapter.ExitInfo{TerminalEvent: true}})
	journal, _, report := stalledTurn(t, "claude", TurnLimitOverrides{}, steps...)
	exits, err := journal.PendingExits(context.Background())
	if err != nil || len(exits) != 1 || exits[0].Exit.ErrorEvent != "" || report != "" {
		t.Fatalf("exits=%+v report=%q %v", exits, report, err)
	}
	if exits[0].Exit.LimitStall {
		t.Fatal("a clean exit is not a limit stall")
	}
	if got := (TurnLimitOverrides{}).For("claude").Max; got != 90*time.Minute {
		t.Fatalf("claude max default = %s", got)
	}
}

// streamingTurn emits no adapter events but reports raw stdout liveness, like
// a harness streaming one long generation.
type streamingTurn struct {
	events chan adapter.Event
	last   atomic.Int64
	done   chan struct{}
	once   sync.Once
}

func (t *streamingTurn) Events() <-chan adapter.Event { return t.events }
func (t *streamingTurn) LastOutput() time.Time        { return time.Unix(0, t.last.Load()) }
func (t *streamingTurn) Cancel() error {
	t.once.Do(func() { close(t.events); close(t.done) })
	return nil
}
func (t *streamingTurn) Wait() (adapter.ExitInfo, error) {
	<-t.done
	return adapter.ExitInfo{ExitCode: 137}, nil
}

// fakeTurnClock is the clock the turn watchdog of one test waits by (Client.turnClockNow and Client.turnClockAfter). The test moves it
// by hand, so the deadlines are checked against times the test chose, not against whatever spacing the scheduler left between real
// writes; it is the same clock-injection pattern the fake warm harness and the server's HandoverClock use.
type fakeTurnClock struct {
	mu      sync.Mutex
	now     time.Time
	waiters []fakeClockWaiter
}

type fakeClockWaiter struct {
	at time.Time
	ch chan time.Time
}

func newFakeTurnClock() *fakeTurnClock { return &fakeTurnClock{now: time.Unix(1000, 0)} }

func (c *fakeTurnClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// After arms one deadline like time.After: a channel that receives once when the clock reaches it. A past or zero duration fires at
// once, as a timer reset into the past does.
func (c *fakeTurnClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := make(chan time.Time, 1)
	at := c.now.Add(d)
	if !at.After(c.now) {
		ch <- c.now
		return ch
	}
	c.waiters = append(c.waiters, fakeClockWaiter{at: at, ch: ch})
	return ch
}

// waitArmed blocks until the watchdog has armed its first deadline. The turn goroutine must be inside its wait before the clock
// moves: a watchdog that reads the clock only after the last advance would take its start time from the clock's end and wait for a
// deadline no further advance ever fires.
func (c *fakeTurnClock) waitArmed(within time.Duration) bool {
	deadline := time.Now().Add(within)
	for {
		c.mu.Lock()
		armed := len(c.waiters) > 0
		c.mu.Unlock()
		if armed {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(time.Millisecond)
	}
}

// advance moves the clock and fires every waiter whose deadline it reached or passed.
func (c *fakeTurnClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.step(d, nil)
}

// advanceWriting moves the clock, fires the reached waiters and records one output write while it holds the clock: a watchdog that
// reads the clock cannot do so without the write that belongs to it, so no wake order can make the turn look quieter than the test
// made it.
func (c *fakeTurnClock) advanceWriting(d time.Duration, write func(now time.Time)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.step(d, write)
}

// step moves the clock under the held mutex, fires the reached waiters and runs the write, if one is given.
func (c *fakeTurnClock) step(d time.Duration, write func(now time.Time)) {
	c.now = c.now.Add(d)
	now := c.now
	var keep []fakeClockWaiter
	for _, w := range c.waiters {
		if !w.at.After(now) {
			w.ch <- now
		} else {
			keep = append(keep, w)
		}
	}
	c.waiters = keep
	if write != nil {
		write(now)
	}
}

func TestRunTurnRawOutputCountsAsIdleLiveness(t *testing.T) {
	ctx := context.Background()
	journal, err := openJournalForTest(ctx, filepath.Join(t.TempDir(), "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	if _, err := journal.RecordStart(ctx, StartRecord{TurnID: "turn-stream", AgentID: "agent", Mode: "normal", SpecJSON: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	clock := newFakeTurnClock()
	client := NewClient("machine", "key", "http://127.0.0.1:1", journal, adapter.NewFake())
	client.TurnLimits = TurnLimitOverrides{Idle: durationPtr(time.Second), Max: durationPtr(0)}
	client.turnClockNow = clock.Now
	client.turnClockAfter = clock.After
	turn := &streamingTurn{events: make(chan adapter.Event), done: make(chan struct{})}
	client.active["agent"] = "turn-stream"
	client.running["agent"] = turn
	client.turns.Add(1)
	go client.runTurn(ctx, protocol.Delivery{AgentID: "agent", TurnID: "turn-stream"}, turn)
	finished := make(chan struct{})
	go func() { client.turns.Wait(); close(finished) }()
	if !clock.waitArmed(5 * time.Second) {
		t.Fatal("the turn's watchdog never armed its first deadline")
	}
	// Keep writing for several idle periods: the turn must survive. The writes ride the clock's own advance (one mutex), so no wake
	// order can make the turn look quieter than the test made it: a deadline the watchdog reads is always at least half a period
	// ahead of the clock, whatever the scheduler does between the goroutines.
	for i := 0; i < 12; i++ {
		clock.advanceWriting(500*time.Millisecond, func(now time.Time) { turn.last.Store(now.UnixNano()) })
		select {
		case <-finished:
			t.Fatal("a turn that is still writing output was killed as idle")
		default:
		}
	}
	// Output stops: now it is a stall.
	clock.advance(time.Second)
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("silent turn was never killed")
	}
	exits, err := journal.PendingExits(ctx)
	if err != nil || len(exits) != 1 || !strings.Contains(exits[0].Exit.ErrorEvent, "no output") {
		t.Fatalf("exits=%+v %v", exits, err)
	}
}

// probedTurn is a harness that never announces a tool and says only, through ToolProcessSince, whether a process of a tool call is
// running (OpenCode and Vibe).
type probedTurn struct {
	events  chan adapter.Event
	done    chan struct{}
	once    sync.Once
	running atomic.Bool
	probes  chan struct{}
}

func (t *probedTurn) Events() <-chan adapter.Event { return t.events }
func (t *probedTurn) Cancel() error {
	t.once.Do(func() { close(t.events); close(t.done) })
	return nil
}
func (t *probedTurn) Wait() (adapter.ExitInfo, error) {
	<-t.done
	return adapter.ExitInfo{ExitCode: 137}, nil
}
func (t *probedTurn) ToolProcessSince(time.Time) bool {
	select {
	case t.probes <- struct{}{}:
	default:
	}
	return t.running.Load()
}

func runProbedTurn(t *testing.T, running bool) (*probedTurn, *Journal, <-chan struct{}) {
	t.Helper()
	return runProbedTurnLimits(t, running, 80*time.Millisecond, 0)
}

func runProbedTurnLimits(t *testing.T, running bool, idle, max time.Duration) (*probedTurn, *Journal, <-chan struct{}) {
	t.Helper()
	ctx := context.Background()
	journal, err := openJournalForTest(ctx, filepath.Join(t.TempDir(), "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { journal.Close() })
	if _, err := journal.RecordStart(ctx, StartRecord{TurnID: "turn-probe", AgentID: "agent", Mode: "normal", SpecJSON: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	client := NewClient("machine", "key", "http://127.0.0.1:1", journal, adapter.NewFake())
	client.TurnLimits = TurnLimitOverrides{Idle: durationPtr(idle), Max: durationPtr(max)}
	turn := &probedTurn{events: make(chan adapter.Event), done: make(chan struct{}), probes: make(chan struct{}, 16)}
	turn.running.Store(running)
	client.active["agent"] = "turn-probe"
	client.running["agent"] = turn
	client.turns.Add(1)
	go client.runTurn(ctx, protocol.Delivery{AgentID: "agent", TurnID: "turn-probe", Mode: adapter.ModeNormal, Agent: adapter.AgentSpec{Tool: "opencode"}}, turn)
	finished := make(chan struct{})
	go func() { client.turns.Wait(); close(finished) }()
	return turn, journal, finished
}

// An open child process blocks the idle kill: the harness is silent for many idle periods and is left alone; when the process ends
// it gets one fresh idle period and is then killed as before.
func TestRunTurnToolProcessSuspendsIdleKill(t *testing.T) {
	turn, journal, finished := runProbedTurn(t, true)
	for range 2 {
		select {
		case <-turn.probes:
		case <-finished:
			t.Fatal("a turn with a running tool process was killed as idle")
		case <-time.After(10 * time.Second):
			t.Fatal("the tool process was not checked again")
		}
	}
	select {
	case <-finished:
		t.Fatal("a turn with a running tool process was killed as idle")
	default:
	}
	turn.running.Store(false)
	select {
	case <-finished:
	case <-time.After(10 * time.Second):
		t.Fatal("the turn was not killed after its tool process ended")
	}
	exits, err := journal.PendingExits(context.Background())
	if err != nil || len(exits) != 1 || !exits[0].Exit.LimitStall || !strings.Contains(exits[0].Exit.ErrorEvent, "no output") {
		t.Fatalf("exits=%+v %v", exits, err)
	}
}

// With no tool process, the idle kill applies.
func TestRunTurnWithoutToolProcessIsKilledAsIdle(t *testing.T) {
	_, journal, finished := runProbedTurn(t, false)
	select {
	case <-finished:
	case <-time.After(10 * time.Second):
		t.Fatal("an idle turn with no tool process was never killed")
	}
	exits, err := journal.PendingExits(context.Background())
	if err != nil || len(exits) != 1 || !exits[0].Exit.LimitStall {
		t.Fatalf("exits=%+v %v", exits, err)
	}
}

type probeActivity struct {
	Source string
	Tools  []adapter.ToolEvent
}

func readProbeActivity(t *testing.T, journal *Journal, turnID string) []probeActivity {
	t.Helper()
	rows, err := journal.db.Query(`SELECT source_event_id,payload_json FROM journal_event WHERE turn_id=? AND kind='activity' ORDER BY rowid`, turnID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []probeActivity
	for rows.Next() {
		var item probeActivity
		var payload string
		if err := rows.Scan(&item.Source, &payload); err != nil {
			t.Fatal(err)
		}
		var event adapter.Event
		if err := json.Unmarshal([]byte(payload), &event); err != nil {
			t.Fatal(err)
		}
		item.Tools = event.Tools
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func waitProbeActivity(t *testing.T, journal *Journal, turnID string, want func([]probeActivity) bool) []probeActivity {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		got := readProbeActivity(t, journal, turnID)
		if want(got) {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("probe activity = %+v", got)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func hasProbeActivity(events []probeActivity, done bool) bool {
	for _, event := range events {
		for _, tool := range event.Tools {
			if tool.ID == "probe:turn-probe" && tool.Done == done {
				return true
			}
		}
	}
	return false
}

// A tool process that the harness cannot announce becomes a synthetic activity start with id probe:<turn_id>, and its end becomes the
// matching finish with a distinct source event id. Health sees the tool in flight through that start/finish pair.
func TestProbeEmitsSyntheticActivityStartAndFinish(t *testing.T) {
	turn, journal, finished := runProbedTurnLimits(t, true, 200*time.Millisecond, 0)
	started := waitProbeActivity(t, journal, "turn-probe", func(events []probeActivity) bool { return hasProbeActivity(events, false) })
	turn.running.Store(false)
	both := waitProbeActivity(t, journal, "turn-probe", func(events []probeActivity) bool { return hasProbeActivity(events, true) })
	if len(both) < 2 || both[0].Source == both[len(both)-1].Source {
		t.Fatalf("synthetic activity events = %+v (started=%+v)", both, started)
	}
	select {
	case <-finished:
		t.Fatal("the turn ended before its idle kill")
	default:
	}
}

// A tool that starts between the last scheduled probe and the idle deadline must still be seen at the deadline. With the real 30 minute
// idle limit the poll can fall after the deadline (here the 29m30s probe is the last, its next poll at 30m30s); the deadline timer must
// probe again rather than kill the harness with the tool running.
func TestProbeRunsAtIdleDeadlineBetweenPolls(t *testing.T) {
	ctx := context.Background()
	journal, err := openJournalForTest(ctx, filepath.Join(t.TempDir(), "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { journal.Close() })
	if _, err := journal.RecordStart(ctx, StartRecord{TurnID: "turn-probe", AgentID: "agent", Mode: "normal", SpecJSON: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	clock := newFakeTurnClock()
	client := NewClient("machine", "key", "http://127.0.0.1:1", journal, adapter.NewFake())
	client.TurnLimits = TurnLimitOverrides{Idle: durationPtr(30 * time.Minute), Max: durationPtr(0)}
	client.turnClockNow = clock.Now
	client.turnClockAfter = clock.After
	turn := &probedTurn{events: make(chan adapter.Event), done: make(chan struct{}), probes: make(chan struct{}, 16)}
	client.active["agent"] = "turn-probe"
	client.running["agent"] = turn
	client.turns.Add(1)
	go client.runTurn(ctx, protocol.Delivery{AgentID: "agent", TurnID: "turn-probe", Mode: adapter.ModeNormal, Agent: adapter.AgentSpec{Tool: "opencode"}}, turn)
	finished := make(chan struct{})
	go func() { client.turns.Wait(); close(finished) }()
	defer turn.Cancel()
	probeAfter := func(d time.Duration) {
		t.Helper()
		if !clock.waitArmed(5 * time.Second) {
			t.Fatal("the turn's watchdog never armed its next deadline")
		}
		clock.advance(d)
		select {
		case <-turn.probes:
		case <-finished:
			t.Fatal("the turn ended before the expected probe")
		case <-time.After(5 * time.Second):
			t.Fatal("the tool process was not probed when due")
		}
	}
	// Probes at 30s and then every 60s while idle: the 30th probe is at 29m30s, just before the 30m idle deadline.
	probeAfter(30 * time.Second)
	for i := 0; i < 29; i++ {
		probeAfter(60 * time.Second)
	}
	if !clock.waitArmed(5 * time.Second) {
		t.Fatal("the idle deadline was not armed after the last probe")
	}
	turn.running.Store(true)
	clock.advance(30 * time.Second)
	select {
	case <-turn.probes:
	case <-finished:
		t.Fatal("a turn whose tool started after the last probe was killed at the idle deadline")
	case <-time.After(5 * time.Second):
		t.Fatal("the idle deadline did not probe the tool process")
	}
	select {
	case <-finished:
		t.Fatal("the turn was killed after the deadline probe found its tool running")
	default:
	}
	events := waitProbeActivity(t, journal, "turn-probe", func(events []probeActivity) bool { return hasProbeActivity(events, false) })
	if !hasProbeActivity(events, false) {
		t.Fatalf("the deadline probe did not emit a synthetic start: %+v", events)
	}
}

// A harness that exits while a probed tool is still marked running never has another probe to finish it: the turn's end emits the missing
// synthetic finish so server-side tools_running cannot stay open past the turn.
func TestProbeFinishIsEmittedWhenTheTurnEnds(t *testing.T) {
	turn, journal, finished := runProbedTurnLimits(t, true, 200*time.Millisecond, 0)
	waitProbeActivity(t, journal, "turn-probe", func(events []probeActivity) bool { return hasProbeActivity(events, false) })
	_ = turn.Cancel()
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("turn did not end")
	}
	events := readProbeActivity(t, journal, "turn-probe")
	if !hasProbeActivity(events, false) || !hasProbeActivity(events, true) {
		t.Fatalf("turn end dropped the probe finish: %+v", events)
	}
}

// A wall-clock kill while a probed tool runs is the other way a finish can be missed; the turn's exit still emits it, before the max limit can
// leave tools_running open forever.
func TestProbeFinishIsEmittedWhenMaxLimitKillsABusyTurn(t *testing.T) {
	turn, journal, finished := runProbedTurnLimits(t, true, 200*time.Millisecond, 700*time.Millisecond)
	defer turn.Cancel()
	waitProbeActivity(t, journal, "turn-probe", func(events []probeActivity) bool { return hasProbeActivity(events, false) })
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("busy turn did not hit the max limit")
	}
	events := readProbeActivity(t, journal, "turn-probe")
	if !hasProbeActivity(events, false) || !hasProbeActivity(events, true) {
		t.Fatalf("max limit dropped the probe finish: %+v", events)
	}
	exits, err := journal.PendingExits(context.Background())
	if err != nil || len(exits) != 1 || !exits[0].Exit.LimitStall {
		t.Fatalf("exits=%+v %v", exits, err)
	}
}

// The prober is asked every 30s while silent and while busy, and backs off to every 60s once a probe finds no tool; output schedules the
// next silent probe 30s after it.
func TestTurnWatchProbeSchedule(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	w := newTurnWatch(TurnLimits{Idle: 30 * time.Minute, Max: 90 * time.Minute}, base)
	if want := base.Add(30 * time.Second); !w.probeAt.Equal(want) {
		t.Fatalf("first probe at %v, want %v", w.probeAt, want)
	}
	w.observe(nil, base.Add(10*time.Second))
	if want := base.Add(40 * time.Second); !w.probeAt.Equal(want) {
		t.Fatalf("probe after output at %v, want %v", w.probeAt, want)
	}
	activeAt := base.Add(40 * time.Second)
	w.setBusy(true, activeAt)
	if want := activeAt.Add(30 * time.Second); !w.probeAt.Equal(want) {
		t.Fatalf("busy probe at %v, want %v", w.probeAt, want)
	}
	w.setBusy(false, base.Add(70*time.Second))
	if want := base.Add(130 * time.Second); !w.probeAt.Equal(want) || !w.last.Equal(base.Add(70*time.Second)) {
		t.Fatalf("idle probe at %v last=%v", w.probeAt, w.last)
	}
}

func TestTurnWatchHungToolReport(t *testing.T) {
	base := time.Unix(2000, 0)
	w := newTurnWatch(TurnLimits{ToolStall: 10 * time.Second}, base)
	if _, ok := w.toolStallNext(); ok {
		t.Fatal("no tool open: nothing to report")
	}
	w.observe([]adapter.ToolEvent{{ID: "cmd", Name: "bash", Command: "go test ./..."}}, base.Add(time.Second))
	deadline, ok := w.toolStallNext()
	if !ok || !deadline.Equal(base.Add(11*time.Second)) {
		t.Fatalf("deadline %v %v", deadline, ok)
	}
	if w.toolStallDue(base.Add(10 * time.Second)) {
		t.Fatal("a tool reported before its threshold")
	}
	if !w.toolStallDue(base.Add(11 * time.Second)) {
		t.Fatal("a silent open tool was not due at its threshold")
	}
	if name, command, ok := w.openTool(); !ok || name != "bash" || command != "go test ./..." {
		t.Fatalf("open tool %q %q %v", name, command, ok)
	}
	w.markToolReported()
	if _, ok := w.toolStallNext(); ok {
		t.Fatal("the same episode reported twice")
	}
	// A new event (even with no tool) starts the next episode at its own time.
	w.observe(nil, base.Add(20*time.Second))
	if deadline, ok := w.toolStallNext(); !ok || !deadline.Equal(base.Add(30*time.Second)) {
		t.Fatalf("new episode %v %v", deadline, ok)
	}
	// A tool that ends leaves nothing to report.
	w.observe([]adapter.ToolEvent{{ID: "cmd", Done: true}}, base.Add(21*time.Second))
	if _, ok := w.toolStallNext(); ok {
		t.Fatal("an ended tool still armed the report")
	}
	// A tool process the harness does not announce (OpenCode, Vibe) arms it too.
	w.setBusy(true, base.Add(22*time.Second))
	if deadline, ok := w.toolStallNext(); !ok || !deadline.Equal(base.Add(31*time.Second)) {
		t.Fatalf("busy tool process %v %v", deadline, ok)
	}
	if _, _, ok := w.openTool(); ok {
		t.Fatal("an unannounced tool process has no details to name")
	}
	if _, ok := newTurnWatch(TurnLimits{}, base).toolStallNext(); ok {
		t.Fatal("a zero threshold disables the report")
	}
	// The hung-tool deadline sits beside the limit deadlines: ToolStall never changes what next() arms. A tool in flight suspends the
	// idle deadline and the wall-clock cap is untouched, so the report can neither move a kill earlier nor hold one back, and the
	// watch's idle and max behaviour is the same with the threshold on and off.
	quiet := newTurnWatch(TurnLimits{Idle: time.Minute, Max: 10 * time.Minute}, base)
	watched := newTurnWatch(TurnLimits{Idle: time.Minute, Max: 10 * time.Minute, ToolStall: 15 * time.Minute}, base)
	tool := []adapter.ToolEvent{{ID: "cmd", Name: "bash", Command: "cargo test"}}
	for _, stage := range []struct {
		name    string
		observe []adapter.ToolEvent
	}{{"before any tool", nil}, {"with a tool open", tool}} {
		quiet.observe(stage.observe, base.Add(time.Second))
		watched.observe(stage.observe, base.Add(time.Second))
		dQuiet, rQuiet, okQuiet := quiet.next()
		dWatched, rWatched, okWatched := watched.next()
		if okQuiet != okWatched || dQuiet != dWatched || rQuiet != rWatched {
			t.Fatalf("%s: ToolStall changed the limit deadlines: quiet %v %v %v, watched %v %v %v",
				stage.name, dQuiet, rQuiet, okQuiet, dWatched, rWatched, okWatched)
		}
	}
}

// eventTurn is a turn whose events the test feeds by hand: it can hold a tool open and stay silent (the hung-tool case), then produce
// another event, without depending on real timing.
type eventTurn struct {
	events chan adapter.Event
	done   chan struct{}
	once   sync.Once
}

func (t *eventTurn) Events() <-chan adapter.Event { return t.events }
func (t *eventTurn) LastOutput() time.Time        { return time.Time{} }
func (t *eventTurn) Cancel() error {
	t.once.Do(func() { close(t.events); close(t.done) })
	return nil
}
func (t *eventTurn) Wait() (adapter.ExitInfo, error) {
	<-t.done
	return adapter.ExitInfo{ExitCode: 137}, nil
}

// A tool call that stays open with no events produces one report per episode, the turn keeps running, and the report names the tool and
// its command line. A new tool call (a new tool ID) starts a new episode; the default 15-minute threshold is the report's.
func TestRunTurnReportsAHungToolOncePerEpisode(t *testing.T) {
	ctx := context.Background()
	journal, err := openJournalForTest(ctx, filepath.Join(t.TempDir(), "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	if _, err := journal.RecordStart(ctx, StartRecord{TurnID: "turn-tool", AgentID: "agent", Mode: "normal", SpecJSON: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	clock := newFakeTurnClock()
	client := NewClient("machine", "key", "http://127.0.0.1:1", journal, adapter.NewFake())
	client.TurnLimits = TurnLimitOverrides{Idle: durationPtr(0), Max: durationPtr(0)}
	client.turnClockNow = clock.Now
	client.turnClockAfter = clock.After
	reports := make(chan protocol.ToolStall, 4)
	client.toolStallSink = func(stall protocol.ToolStall) { reports <- stall }
	turn := &eventTurn{events: make(chan adapter.Event, 8), done: make(chan struct{})}
	client.active["agent"] = "turn-tool"
	client.running["agent"] = turn
	client.turns.Add(1)
	go client.runTurn(ctx, protocol.Delivery{AgentID: "agent", TurnID: "turn-tool", Mode: adapter.ModeNormal}, turn)
	finished := make(chan struct{})
	go func() { client.turns.Wait(); close(finished) }()
	turn.events <- adapter.Event{Kind: adapter.EventActivity, SourceEventID: "start", Summary: "tool_execution_start",
		Tools: []adapter.ToolEvent{{ID: "cmd", Name: "bash", Command: "timeout 300 cargo test | tail -8"}}}
	stall := waitToolStallReport(t, clock, reports)
	if stall.AgentID != "agent" || stall.TurnID != "turn-tool" || stall.Tool != "bash" || !strings.Contains(stall.Command, "cargo test") {
		t.Fatalf("report %+v", stall)
	}
	if stall.StalledSeconds < 900 {
		t.Fatalf("stalled seconds %d", stall.StalledSeconds)
	}
	select {
	case <-finished:
		t.Fatal("the hung-tool report must not kill the turn")
	default:
	}
	// The same episode reports once.
	clock.advance(15 * time.Minute)
	select {
	case stall := <-reports:
		t.Fatalf("a second report in one episode: %+v", stall)
	case <-time.After(100 * time.Millisecond):
	}
	// A new tool call — a new tool ID, the first one ended — starts the next episode, and the report names the call that hangs now.
	turn.events <- adapter.Event{Kind: adapter.EventActivity, SourceEventID: "end", Summary: "tool_execution_end",
		Tools: []adapter.ToolEvent{{ID: "cmd", Done: true}}}
	turn.events <- adapter.Event{Kind: adapter.EventActivity, SourceEventID: "start-2", Summary: "tool_execution_start",
		Tools: []adapter.ToolEvent{{ID: "cmd2", Name: "cargo", Command: "cargo build --all targets"}}}
	stall = waitToolStallReport(t, clock, reports)
	if stall.Tool != "cargo" || !strings.Contains(stall.Command, "cargo build") {
		t.Fatalf("the second episode must name the new tool call: %+v", stall)
	}
	if err := turn.Cancel(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("turn did not end")
	}
}

// The tool-start activity the supervisor journals and stores keeps the tool's name and a command overview at the overview cap only: the
// full command line stays in the watch and goes out solely in the tool_stalled report.
func TestRunTurnStoredToolActivityStaysAtTheOverviewCap(t *testing.T) {
	ctx := context.Background()
	journal, err := openJournalForTest(ctx, filepath.Join(t.TempDir(), "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	if _, err := journal.RecordStart(ctx, StartRecord{TurnID: "turn-cap", AgentID: "agent", Mode: "normal", SpecJSON: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	clock := newFakeTurnClock()
	client := NewClient("machine", "key", "http://127.0.0.1:1", journal, adapter.NewFake())
	client.TurnLimits = TurnLimitOverrides{Idle: durationPtr(0), Max: durationPtr(0)}
	client.turnClockNow = clock.Now
	client.turnClockAfter = clock.After
	reports := make(chan protocol.ToolStall, 4)
	client.toolStallSink = func(stall protocol.ToolStall) { reports <- stall }
	turn := &eventTurn{events: make(chan adapter.Event, 8), done: make(chan struct{})}
	client.active["agent"] = "turn-cap"
	client.running["agent"] = turn
	client.turns.Add(1)
	go client.runTurn(ctx, protocol.Delivery{AgentID: "agent", TurnID: "turn-cap", Mode: adapter.ModeNormal}, turn)
	finished := make(chan struct{})
	go func() { client.turns.Wait(); close(finished) }()
	long := "go test ./internal/... -run TestSomethingVeryLong"
	for len(long) < 400 {
		long += " ./internal/more/packages/..."
	}
	longName := strings.Repeat("bash-tool-with-a-very-long-name-", 8) // far past ToolNameLimit
	turn.events <- adapter.Event{Kind: adapter.EventActivity, SourceEventID: "start", Summary: "tool_execution_start",
		Tools: []adapter.ToolEvent{{ID: "cmd", Name: longName, Command: long}}}
	stall := waitToolStallReport(t, clock, reports)
	var stored struct {
		Tools []adapter.ToolEvent `json:"tools"`
	}
	if err := journal.db.QueryRow(`SELECT payload_json FROM journal_event WHERE source_event_id='start'`).Scan(new([]byte)); err != nil {
		t.Fatalf("no stored tool-start activity: %v", err)
	}
	var raw []byte
	if err := journal.db.QueryRow(`SELECT payload_json FROM journal_event WHERE source_event_id='start'`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatal(err)
	}
	if len(stored.Tools) != 1 {
		t.Fatalf("stored tools %+v", stored.Tools)
	}
	// What stands before the cut marker is what the store kept: it must be within the overview cap itself, so a field longer than the
	// cap cannot pass by hiding behind the marker.
	capped := func(field string) {
		t.Helper()
		head, tail, cut := strings.Cut(field, "\n... ")
		if !cut {
			if len(field) > adapter.ToolNameLimit {
				t.Fatalf("a stored field exceeds the overview cap with no cut marker: %d bytes", len(field))
			}
			return
		}
		if len(head) > adapter.ToolNameLimit {
			t.Fatalf("the stored field keeps %d bytes before the cut marker, past the overview cap", len(head))
		}
		if !strings.HasSuffix(tail, "bytes cut") {
			t.Fatalf("the cut marker is not a byte count: %q", tail)
		}
	}
	capped(stored.Tools[0].Name)
	capped(stored.Tools[0].Command)
	if !strings.Contains(stored.Tools[0].Name, "bytes cut") || !strings.Contains(stored.Tools[0].Command, "bytes cut") {
		t.Fatalf("an over-cap field must be cut, name %q command %q", stored.Tools[0].Name, stored.Tools[0].Command)
	}
	if stall.Command != long {
		t.Fatalf("the report must carry the full command: %q", stall.Command)
	}
	if stall.Tool != longName {
		t.Fatalf("the report must carry the full name: %q", stall.Tool)
	}
	if err := turn.Cancel(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("turn did not end")
	}
}

// waitToolStallReport advances the fake clock until the turn's hung-tool report arrives. One advance covers the ordinary order —
// the turn loop observed the tool and armed the timer before the advance — and a repeat covers the other one: the turn goroutine
// may still be draining the buffered event channel when the clock first moves, and its timer then counts from the moved clock, so
// only a further advance fires it. Every advance keeps the watch past its threshold, so a late arming is caught either way.
func waitToolStallReport(t *testing.T, clock *fakeTurnClock, reports <-chan protocol.ToolStall) protocol.ToolStall {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		select {
		case stall := <-reports:
			return stall
		case <-time.After(50 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			t.Fatal("no hung-tool report")
		}
		clock.advance(15 * time.Minute)
	}
}

// waitProbeEvent polls the journal for the synthetic probe:<turn> activity the tool-process probe forwards, until one whose done flag
// matches want shows up.
func waitProbeEvent(t *testing.T, journal *Journal, want bool) adapter.Event {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		rows, err := journal.db.Query(`SELECT payload_json FROM journal_event WHERE summary='tool probe' ORDER BY created_at, source_event_id`)
		if err != nil {
			t.Fatal(err)
		}
		var last adapter.Event
		for rows.Next() {
			var raw []byte
			if err := rows.Scan(&raw); err != nil {
				t.Fatal(err)
			}
			var event adapter.Event
			if err := json.Unmarshal(raw, &event); err != nil {
				t.Fatal(err)
			}
			last = event
		}
		rows.Close()
		if len(last.Tools) == 1 && last.Tools[0].Done == want {
			return last
		}
		if time.Now().After(deadline) {
			t.Fatalf("no probe event with done=%v: %+v", want, last)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// proberTurn is a turn the harness's process probe watches: ToolProcessSince answers a flag the test flips, and the test counts the
// calls, so the hung-tool report must never drive the probe (a report that called setBusy would desynchronise probeOpen and Health's
// tools-running flag).
type proberTurn struct {
	eventTurn
	active    atomic.Bool
	probes    atomic.Int64
	answerend chan struct{}
}

func (t *proberTurn) ToolProcessSince(since time.Time) bool {
	t.probes.Add(1)
	return t.active.Load()
}

// The hung-tool report on a probe-watched turn leaves the probe's state alone: one report, no extra ToolProcessSince call, and when the
// tool process ends the synthetic probe finish still closes Health's tools-running.
func TestRunTurnToolStallKeepsTheProbeInSync(t *testing.T) {
	ctx := context.Background()
	journal, err := openJournalForTest(ctx, filepath.Join(t.TempDir(), "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	if _, err := journal.RecordStart(ctx, StartRecord{TurnID: "turn-probe", AgentID: "agent", Mode: "normal", SpecJSON: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	clock := newFakeTurnClock()
	client := NewClient("machine", "key", "http://127.0.0.1:1", journal, adapter.NewFake())
	client.TurnLimits = TurnLimitOverrides{Idle: durationPtr(0), Max: durationPtr(0)}
	client.turnClockNow = clock.Now
	client.turnClockAfter = clock.After
	reports := make(chan protocol.ToolStall, 4)
	client.toolStallSink = func(stall protocol.ToolStall) { reports <- stall }
	turn := &proberTurn{eventTurn: eventTurn{events: make(chan adapter.Event, 8), done: make(chan struct{})}}
	turn.active.Store(true)
	client.active["agent"] = "turn-probe"
	client.running["agent"] = turn
	client.turns.Add(1)
	go client.runTurn(ctx, protocol.Delivery{AgentID: "agent", TurnID: "turn-probe", Mode: adapter.ModeNormal}, turn)
	finished := make(chan struct{})
	go func() { client.turns.Wait(); close(finished) }()
	// The probe fires 30 s after the last output: it finds the tool process and emits its synthetic start (it is forwarded, so the
	// journal holds it).
	if !clock.waitArmed(5 * time.Second) {
		t.Fatal("the watchdog never armed")
	}
	clock.advance(31 * time.Second)
	probeStart := waitProbeEvent(t, journal, false)
	if probeStart.Summary != "tool probe" || len(probeStart.Tools) != 1 || probeStart.Tools[0].Done {
		t.Fatalf("probe start %+v", probeStart)
	}
	if turn.probes.Load() != 1 {
		t.Fatalf("probe calls %d", turn.probes.Load())
	}
	// The hung-tool report fires with no tool announced: it names nothing and never touches the probe.
	clock.advance(15 * time.Minute)
	select {
	case stall := <-reports:
		if stall.Tool != "" || stall.Command != "" {
			t.Fatalf("an unannounced tool process must not be named: %+v", stall)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no hung-tool report")
	}
	if turn.probes.Load() != 2 {
		// Two calls so far: the first probe and the 30 s poll the 15-minute advance crossed. The report itself added none.
		t.Fatalf("the hung-tool report drove the probe: %d calls", turn.probes.Load())
	}
	// The tool process ends: the deadline path's probe closes it, so Health's tools_running goes false again.
	turn.active.Store(false)
	clock.advance(61 * time.Second)
	probeDone := waitProbeEvent(t, journal, true)
	if probeDone.Summary != "tool probe" || len(probeDone.Tools) != 1 || !probeDone.Tools[0].Done {
		t.Fatalf("probe finish %+v", probeDone)
	}
	if turn.probes.Load() != 3 {
		t.Fatalf("probe calls %d", turn.probes.Load())
	}
	if err := turn.Cancel(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("turn did not end")
	}
}
