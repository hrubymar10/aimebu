package supervisor

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
)

// coldAckFake is a warm adapter whose warm session never acknowledges the prompt, while the cold Start is supplied by the test.
type coldAckFake struct {
	*ackFake
	mu         sync.Mutex
	coldStarts int
	start      func(context.Context, adapter.TurnSpec) (adapter.Turn, error)
}

func (f *coldAckFake) Start(ctx context.Context, spec adapter.TurnSpec) (adapter.Turn, error) {
	f.mu.Lock()
	f.coldStarts++
	start := f.start
	f.mu.Unlock()
	return start(ctx, spec)
}

// silentColdTurn is a cold turn that never emits an event (or emits one activity event and then stays silent).
type silentColdTurn struct {
	events chan adapter.Event
	done   chan struct{}
	once   sync.Once
	exit   adapter.ExitInfo
}

func newSilentColdTurn(first bool) *silentColdTurn {
	t := &silentColdTurn{events: make(chan adapter.Event, 2), done: make(chan struct{})}
	if first {
		t.events <- adapter.Event{Kind: adapter.EventActivity, SourceEventID: "first"}
	}
	return t
}

func (t *silentColdTurn) Events() <-chan adapter.Event { return t.events }
func (t *silentColdTurn) Cancel() error {
	t.finish(137)
	return nil
}
func (t *silentColdTurn) finish(code int) { t.finishExit(code, code == 137) }
func (t *silentColdTurn) finishExit(code int, cancel bool) {
	t.once.Do(func() {
		t.exit = adapter.ExitInfo{ExitCode: code, CancelIntent: cancel}
		t.events <- adapter.Event{Kind: adapter.EventProcessExit, SourceEventID: "exit", Exit: &t.exit}
		close(t.events)
		close(t.done)
	})
}
func (t *silentColdTurn) Wait() (adapter.ExitInfo, error) {
	<-t.done
	return t.exit, nil
}

// coldOnlyFake is a plain adapter (no warm process) whose cold start emits one activity event and then stays silent.
type coldOnlyFake struct {
	mu    sync.Mutex
	start int
	turn  *silentColdTurn
}

func (f *coldOnlyFake) Catalog() []adapter.CatalogEntry { return nil }
func (f *coldOnlyFake) Capabilities(string, adapter.Environment) adapter.Capabilities {
	return adapter.Capabilities{}
}
func (f *coldOnlyFake) Start(context.Context, adapter.TurnSpec) (adapter.Turn, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.start++
	f.turn = newSilentColdTurn(true)
	return f.turn, nil
}

func limitsFromStrings(t *testing.T, idle, max, ack, first string) TurnLimitOverrides {
	t.Helper()
	limits, err := TurnLimitsFromEnv(func(key string) string {
		switch key {
		case "AIMEBU_TURN_IDLE":
			return idle
		case "AIMEBU_TURN_MAX":
			return max
		case "AIMEBU_TURN_ACK":
			return ack
		case "AIMEBU_TURN_FIRST_EVENT":
			return first
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	return limits
}

// A warm turn that never acknowledges its prompt is restarted cold; when that cold turn emits no first event either, the turn ends
// as a bounded, classified start failure (never as AIMEBU_TURN_IDLE after the idle deadline).
func TestWarmAckFailureThenSilentColdTurnIsABoundedStartFailure(t *testing.T) {
	h := newWarmHarness(t)
	var coldTurn *silentColdTurn
	fake := &coldAckFake{ackFake: &ackFake{unacked: true}, start: func(context.Context, adapter.TurnSpec) (adapter.Turn, error) {
		coldTurn = newSilentColdTurn(false)
		return coldTurn, nil
	}}
	h.c.Adapter = fake
	h.c.TurnLimits = limitsFromStrings(t, "700ms", "0", "80ms", "120ms")
	h.spawn("agt_a")
	began := time.Now()
	h.run("agt_a", nil)
	if elapsed := time.Since(began); elapsed > 5*time.Second {
		t.Fatalf("the failed cold start took %s; it must be bounded by the cold first-event deadline, not the idle deadline", elapsed)
	}
	started, _, _ := fake.counts()
	if started != 1 {
		t.Fatalf("warm starts = %d, want 1", started)
	}
	fake.mu.Lock()
	coldStarts := fake.coldStarts
	fake.mu.Unlock()
	if coldStarts != 1 {
		t.Fatalf("cold starts = %d, want 1", coldStarts)
	}
	if coldTurn == nil || coldTurn.exit.CancelIntent != true || coldTurn.exit.ExitCode != 137 {
		t.Fatalf("the silent cold harness process was not killed and confirmed ended: %+v", coldTurn)
	}
	exits, err := h.c.Journal.PendingExits(context.Background())
	if err != nil || len(exits) != 1 {
		t.Fatalf("pending exits = %+v, err = %v", exits, err)
	}
	exit := exits[0].Exit
	if !exit.DefiniteFailure || !strings.HasPrefix(exit.StderrTail, "harness failed to start:") {
		t.Fatalf("the silent cold start must be a definite start failure: %+v", exit)
	}
	if exit.LimitStall || exit.Interrupted {
		t.Fatalf("the silent cold start must not be an idle/cancel stall: %+v", exit)
	}
	if !strings.Contains(exit.ErrorSummary, "cold harness emitted no first event") || !strings.Contains(exit.ErrorSummary, "AIMEBU_TURN_FIRST_EVENT") {
		t.Fatalf("error summary must name the bounded cold first-event start failure: %q", exit.ErrorSummary)
	}
	for _, e := range h.errs {
		if strings.Contains(e.Error(), "AIMEBU_TURN_IDLE") || strings.Contains(e.Error(), "turn produced no output") {
			t.Fatalf("a cold turn with no first event must never become an idle stall: %v", e)
		}
	}
	// The cold first-event deadline maps to the existing launcher deadline category and is transient.
	if got := startFailureCategory(errColdFirstEventDeadline, adapter.ExitInfo{}); got != StartFailureLauncherDeadline {
		t.Fatalf("category = %q, want %q", got, StartFailureLauncherDeadline)
	}
	if !startFailureTransient(errColdFirstEventDeadline) {
		t.Fatal("the cold first-event deadline must be transient for the existing start retry")
	}
}

// A first event before the deadline is replayed and the rest of the turn's events follow it, so a genuine idle stall after output
// still ends as AIMEBU_TURN_IDLE.
func TestColdTurnWithFirstEventStillEndsIdleWhenSilentAfterwards(t *testing.T) {
	h := newWarmHarness(t)
	fake := &coldOnlyFake{}
	h.c.Adapter = fake
	h.c.TurnLimits = limitsFromStrings(t, "250ms", "0", "", "120ms")
	h.spawn("agt_a")
	h.run("agt_a", nil)
	fake.mu.Lock()
	started, turn := fake.start, fake.turn
	fake.mu.Unlock()
	if started != 1 || turn == nil {
		t.Fatalf("cold starts = %d turn = %v", started, turn)
	}
	exits, err := h.c.Journal.PendingExits(context.Background())
	if err != nil || len(exits) != 1 {
		t.Fatalf("pending exits = %+v err=%v", exits, err)
	}
	exit := exits[0].Exit
	if !exit.LimitStall || exit.StartFailure {
		t.Fatalf("a cold turn that emitted a first event and then stayed silent must end as an idle stall, not a start failure: %+v", exit)
	}
	found := false
	for _, e := range h.errs {
		if strings.Contains(e.Error(), "AIMEBU_TURN_IDLE") {
			found = true
		}
	}
	if !found {
		t.Fatalf("the idle stall reason was not reported: %v", h.errs)
	}
}

// silentThenFake is a cold adapter whose first start emits no event and whose later starts answer normally.
type silentThenFake struct {
	*adapter.Fake
	mu     sync.Mutex
	starts int
	first  *silentColdTurn
}

func (f *silentThenFake) Start(ctx context.Context, spec adapter.TurnSpec) (adapter.Turn, error) {
	f.mu.Lock()
	f.starts++
	n := f.starts
	f.mu.Unlock()
	if n == 1 {
		f.mu.Lock()
		f.first = newSilentColdTurn(false)
		turn := f.first
		f.mu.Unlock()
		return turn, nil
	}
	return f.Fake.Start(ctx, spec)
}

// A cold first-event deadline is a transient start failure: the delivery retries the start within the existing window, and the
// second attempt runs to its answer instead of waiting out the idle deadline.
func TestColdFirstEventDeadlineIsRetriedAsTransientStartFailure(t *testing.T) {
	startRetryTiming(t, 2*time.Second, 5*time.Millisecond, 10*time.Millisecond, time.Millisecond)
	const agentID = "agt_cold_retry"
	fake := &silentThenFake{Fake: adapter.NewFake()}
	fake.Script("turn-cold-retry",
		adapter.Step{Kind: adapter.StepEmit, Event: adapter.Event{Kind: adapter.EventFinalAnswer, Answer: []byte(`{"messages":[]}`)}},
		adapter.Step{Kind: adapter.StepExit, Exit: adapter.ExitInfo{TerminalEvent: true}})
	_, peer := startRetryClientAdapter(t, agentID, fake, func(c *Client) {
		c.TurnLimits = limitsFromStrings(t, "5s", "0", "", "120ms")
	})
	peer.out <- testDelivery(agentID, "turn-cold-retry", "fake", "test", t.TempDir())
	process := peer.next(t, protocol.Process)
	if process.Exit == nil || !process.Exit.TerminalEvent || process.Exit.StartFailure {
		t.Fatalf("the retried cold turn must run after the transient first-event deadline failure: %+v", process.Exit)
	}
	fake.mu.Lock()
	starts, first := fake.starts, fake.first
	fake.mu.Unlock()
	if starts != 2 {
		t.Fatalf("cold starts = %d, want 2 (deadline then retry)", starts)
	}
	if first == nil || !first.exit.CancelIntent || first.exit.ExitCode != 137 {
		t.Fatalf("the first silent cold process was not killed and confirmed ended: %+v", first)
	}
}

// containerColdTurn is a cold Docker turn that never emits a first event and can end in its container by a confirmed
// launcher terminate (exit 143) or an unconfirmed kill (SIGKILL exit 137 while Docker still reports it running).
type containerColdTurn struct {
	*silentColdTurn
	containerID    string
	confirmEnd     bool
	mu             sync.Mutex
	terminated     bool
	terminateGrace time.Duration
}

func (t *containerColdTurn) Container() (string, bool) { return t.containerID, false }
func (t *containerColdTurn) Terminate(grace time.Duration) bool {
	t.mu.Lock()
	t.terminated = true
	t.terminateGrace = grace
	t.mu.Unlock()
	if t.confirmEnd {
		t.finishExit(143, true)
		return true
	}
	t.finishExit(137, true)
	return false
}
func (t *containerColdTurn) TerminateCalled() (bool, time.Duration) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.terminated, t.terminateGrace
}

// containerColdFake starts one containerColdTurn and then lets the embedded fake answer.
type containerColdFake struct {
	*adapter.Fake
	mu     sync.Mutex
	starts int
	first  *containerColdTurn
}

func (f *containerColdFake) Start(ctx context.Context, spec adapter.TurnSpec) (adapter.Turn, error) {
	f.mu.Lock()
	f.starts++
	if f.starts == 1 {
		turn := f.first
		f.mu.Unlock()
		return turn, nil
	}
	f.mu.Unlock()
	return f.Fake.Start(ctx, spec)
}
func (f *containerColdFake) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.starts
}

// A cold containerized turn that misses its first-event deadline is ended through the launcher's confirmed terminate
// (exit 143) before the transient start retries; the retry runs the same turn. An unconfirmed Docker end is never
// replaced by a second harness on the same session, and the failure reports the process alive.
func TestColdFirstEventContainerEndIsConfirmedBeforeRetry(t *testing.T) {
	oldGrace := coldFirstEventTerminateGrace
	coldFirstEventTerminateGrace = 20 * time.Millisecond
	t.Cleanup(func() { coldFirstEventTerminateGrace = oldGrace })
	startRetryTiming(t, 2*time.Second, 5*time.Millisecond, 10*time.Millisecond, time.Millisecond)
	const containerID = "0123456789ab"
	t.Run("confirmed terminate retries", func(t *testing.T) {
		h := newWarmHarness(t)
		h.c.Warm = WarmConfig{}
		base := adapter.NewFake()
		base.Script("turn_a",
			adapter.Step{Kind: adapter.StepEmit, Event: adapter.Event{Kind: adapter.EventFinalAnswer, Answer: []byte(`{"messages":[]}`)}},
			adapter.Step{Kind: adapter.StepExit, Exit: adapter.ExitInfo{TerminalEvent: true}})
		first := &containerColdTurn{silentColdTurn: newSilentColdTurn(false), containerID: containerID, confirmEnd: true}
		fake := &containerColdFake{Fake: base, first: first}
		h.c.Adapter = fake
		h.c.TurnLimits = limitsFromStrings(t, "5s", "0", "", "80ms")
		stateCalls := 0
		h.c.ContainerState = func(id string) (string, error) {
			stateCalls++
			if id != containerID {
				t.Fatalf("container state asked for %q, want %q", id, containerID)
			}
			return "running", nil
		}
		h.spawn("agt_a")
		h.run("agt_a", func(spec *adapter.TurnSpec) {
			spec.Agent.Tool = "fake"
			spec.Agent.Variant = "docker"
			spec.LauncherContainerized = true
		})
		if fake.count() != 2 {
			t.Fatalf("cold starts = %d, want 2 (confirmed deadline then retry)", fake.count())
		}
		called, grace := first.TerminateCalled()
		if !called || grace != coldFirstEventTerminateGrace {
			t.Fatalf("terminate called=%v grace=%v, want called with %v", called, grace, coldFirstEventTerminateGrace)
		}
		if first.exit.ExitCode != 143 || !first.exit.CancelIntent {
			t.Fatalf("the confirmed first turn's exit = %+v, want 143 cancel intent", first.exit)
		}
		if stateCalls == 0 {
			t.Fatal("the container state was not looked at before the terminate")
		}
	})
	t.Run("unconfirmed end does not retry", func(t *testing.T) {
		h := newWarmHarness(t)
		h.c.Warm = WarmConfig{}
		base := adapter.NewFake()
		first := &containerColdTurn{silentColdTurn: newSilentColdTurn(false), containerID: containerID, confirmEnd: false}
		fake := &containerColdFake{Fake: base, first: first}
		h.c.Adapter = fake
		h.c.TurnLimits = limitsFromStrings(t, "5s", "0", "", "80ms")
		h.c.ContainerState = func(string) (string, error) { return "running", nil }
		var mu sync.Mutex
		var exits []adapter.ExitInfo
		h.c.processSink = func(_ string, exit adapter.ExitInfo) {
			mu.Lock()
			exits = append(exits, exit)
			mu.Unlock()
		}
		h.spawn("agt_a")
		began := time.Now()
		h.run("agt_a", func(spec *adapter.TurnSpec) {
			spec.Agent.Tool = "fake"
			spec.Agent.Variant = "docker"
			spec.LauncherContainerized = true
		})
		if elapsed := time.Since(began); elapsed > 2*time.Second {
			t.Fatalf("an unconfirmed container end waited %s; it must fail without retrying", elapsed)
		}
		if fake.count() != 1 {
			t.Fatalf("cold starts = %d, want 1: a second harness must never start while the container end is unconfirmed", fake.count())
		}
		called, _ := first.TerminateCalled()
		if !called {
			t.Fatal("the containerized cold turn was not ended through Terminate")
		}
		mu.Lock()
		got := append([]adapter.ExitInfo(nil), exits...)
		mu.Unlock()
		if len(got) != 1 || !got[0].StartFailure || !got[0].ProcessAlive {
			t.Fatalf("exits = %+v, want one start failure with ProcessAlive=true", got)
		}
		if !strings.Contains(got[0].ErrorSummary, "could not be confirmed ended") ||
			!strings.Contains(got[0].ErrorSummary, "cold harness emitted no first event") {
			t.Fatalf("exit reason = %q, want the unconfirmed-end cold first-event failure", got[0].ErrorSummary)
		}
	})
}

// A cold first-event retry that misses its deadline too fails as a start failure: the retry's attempt is not retryable
// again, so exactly two cold processes start.
func TestColdFirstEventRetryMissesDeadlineAgainFailsBounded(t *testing.T) {
	startRetryTiming(t, 2*time.Second, 5*time.Millisecond, 10*time.Millisecond, time.Millisecond)
	const agentID = "agt_cold_retry_twice"
	var mu sync.Mutex
	var turns []*silentColdTurn
	silent := &multipleSilentFake{Fake: adapter.NewFake(), turns: &turns, mu: &mu}
	_, peer := startRetryClientAdapter(t, agentID, silent, func(c *Client) {
		c.TurnLimits = limitsFromStrings(t, "5s", "0", "", "80ms")
	})
	began := time.Now()
	peer.out <- testDelivery(agentID, "turn-cold-retry-twice", "fake", "test", t.TempDir())
	process := peer.next(t, protocol.Process)
	if elapsed := time.Since(began); elapsed > 2*time.Second {
		t.Fatalf("the failed retry waited %s; the retry's first-event deadline must fail it at once", elapsed)
	}
	if silent.count() != 2 {
		t.Fatalf("cold starts = %d, want 2 (one initial, one retry; the retry is not retried again)", silent.count())
	}
	if process.Exit == nil || !process.Exit.StartFailure || !process.Exit.DefiniteFailure ||
		!strings.Contains(process.Exit.ErrorSummary, "cold harness emitted no first event") {
		t.Fatalf("exit = %+v", process.Exit)
	}
}

type multipleSilentFake struct {
	*adapter.Fake
	mu     *sync.Mutex
	turns  *[]*silentColdTurn
	starts int
}

func (f *multipleSilentFake) Start(context.Context, adapter.TurnSpec) (adapter.Turn, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.starts++
	t := newSilentColdTurn(false)
	*f.turns = append(*f.turns, t)
	return t, nil
}
func (f *multipleSilentFake) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.starts
}

// The cold first-event deadline is its own sentinel: it maps to the existing launcher_deadline category and is transient,
// without masquerading as the Docker launcher probe timeout.
func TestColdFirstEventErrorIsLauncherDeadlineAndTransient(t *testing.T) {
	err := coldFirstEventError(time.Minute)
	if errors.Is(err, adapter.ErrLauncherProbeTimeout) {
		t.Fatalf("the cold first-event deadline must not wrap the probe timeout: %v", err)
	}
	if got := startFailureCategory(err, adapter.ExitInfo{}); got != StartFailureLauncherDeadline {
		t.Fatalf("startFailureCategory(%v) = %q, want %q", err, got, StartFailureLauncherDeadline)
	}
	if !startFailureTransient(err) {
		t.Fatalf("startFailureTransient(%v) = false, want true", err)
	}
}

// The cold first-event error keeps its own identity for errors.Is in the category and retry classifiers.
func TestColdFirstEventErrorWrapsSentinel(t *testing.T) {
	err := coldFirstEventError(3 * time.Minute)
	if !errors.Is(err, errColdFirstEventDeadline) || !strings.Contains(err.Error(), "AIMEBU_TURN_FIRST_EVENT") || !strings.Contains(err.Error(), "3m0s") {
		t.Fatalf("cold first-event error = %v", err)
	}
}

// A launcher that ended before starting its harness process is an immediate start failure through the delivery path: no retry wait,
// no live-looking Turn, and the exit carries the failed-start evidence and the docker_harness_not_started category.
func TestLauncherEndedBeforeProcessStartPropagatesImmediately(t *testing.T) {
	startRetryTiming(t, 2*time.Second, 20*time.Millisecond, 100*time.Millisecond, 10*time.Millisecond)
	const agentID = "agt_early_exit"
	flaky := &flakyStart{Fake: adapter.NewFake(), failures: 10, err: adapter.ErrLauncherNeverStarted}
	_, peer := startRetryClient(t, agentID, flaky)
	began := time.Now()
	peer.out <- testDelivery(agentID, "turn-early-exit", "fake", "test", t.TempDir())
	process := peer.next(t, protocol.Process)
	if elapsed := time.Since(began); elapsed > time.Second {
		t.Fatalf("launcher-ended-early took %s; it must propagate immediately, not wait for the start-retry window", elapsed)
	}
	if flaky.count() != 1 {
		t.Fatalf("a launcher that ended before starting anything must not be retried, starts=%d", flaky.count())
	}
	exit := process.Exit
	if exit == nil || !exit.StartFailure || !exit.DefiniteFailure || !strings.Contains(exit.StderrTail, "harness failed to start:") ||
		!strings.Contains(exit.ErrorSummary, "ended before it started the harness process") {
		t.Fatalf("exit = %+v", exit)
	}
	if got := startFailureCategory(adapter.ErrLauncherNeverStarted, adapter.ExitInfo{}); got != StartFailureDockerHarnessNotStarted {
		t.Fatalf("category = %q, want %q", got, StartFailureDockerHarnessNotStarted)
	}
}

// wrapperOnlyFake returns a never-event cold turn for the attempt-wrapping test.
type wrapperOnlyFake struct{ turn *silentColdTurn }

func (f *wrapperOnlyFake) Catalog() []adapter.CatalogEntry { return nil }
func (f *wrapperOnlyFake) Capabilities(string, adapter.Environment) adapter.Capabilities {
	return adapter.Capabilities{}
}
func (f *wrapperOnlyFake) Start(context.Context, adapter.TurnSpec) (adapter.Turn, error) {
	f.turn = newSilentColdTurn(false)
	return f.turn, nil
}

// Keep-alive cold starts and cold turns with AIMEBU_TURN_FIRST_EVENT disabled still carry their pending attempt, so
// their first event or exit logs the same structured attempt line as any other cold start.
func TestColdAttemptWrapsKeepAliveAndDisabledFirstEvent(t *testing.T) {
	zero := time.Duration(0)
	cases := []struct {
		name   string
		spec   adapter.TurnSpec
		limits TurnLimitOverrides
	}{
		{"keep-alive", adapter.TurnSpec{TurnID: "ka_1", Agent: adapter.AgentSpec{Tool: "fake"}, KeepAlive: true}, TurnLimitOverrides{}},
		{"first-event disabled", adapter.TurnSpec{TurnID: "turn_nf", Agent: adapter.AgentSpec{Tool: "fake"}}, TurnLimitOverrides{FirstEvent: &zero}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logged := captureLog(t)
			fake := &wrapperOnlyFake{}
			c := &Client{Adapter: fake, TurnLimits: tc.limits}
			turn, err := c.startColdProcess(context.Background(), tc.spec, false)
			if err != nil {
				t.Fatal(err)
			}
			ct := coldAttemptOf(turn)
			if ct == nil || ct.attempt == nil || ct.attempt.TurnID != tc.spec.TurnID {
				t.Fatalf("cold attempt wrapper missing: turn=%T attempt=%+v", turn, ct)
			}
			if ct.attempt.RetryFirstEvent {
				t.Fatal("a keep-alive or first-event-disabled attempt must not be first-event retryable")
			}
			// Drive the attempt to a clean end so the log line is emitted and no event channel leaks.
			c.logColdFailure(turn, "ended_before_event")
			_ = turn.Cancel()
			_, _ = turn.Wait()
			line := "turn_id=" + tc.spec.TurnID + " route=cold warm=false"
			if !strings.Contains(logged(), line) {
				t.Fatalf("the cold attempt was not logged (%q): %s", line, logged())
			}
		})
	}
}

// The cold first-event deadline confirms an end only from the accepted signals: a clean exit, a confirmed terminate,
// a launcher that never started its process, or Docker reporting a previously seen container gone, removing, exited or
// dead. A running or unknown container, a state query error, or an ID never seen before the end stays unconfirmed.
func TestColdEndConfirmedStates(t *testing.T) {
	const id = "0123456789ab"
	state := func(value string, err error) func(string) (string, error) {
		return func(string) (string, error) { return value, err }
	}
	cases := []struct {
		name        string
		terminated  bool
		exit        adapter.ExitInfo
		id          string
		never       bool
		seen        bool
		state       func(string) (string, error)
		wantConfirm bool
	}{
		{"clean exit", false, adapter.ExitInfo{ExitCode: 0}, "", false, false, nil, true},
		{"confirmed terminate", true, adapter.ExitInfo{ExitCode: 143}, "", false, false, nil, true},
		{"never started", false, adapter.ExitInfo{ExitCode: 1}, "", true, false, nil, true},
		{"container gone", false, adapter.ExitInfo{ExitCode: 137}, id, false, true, state("", nil), true},
		{"container removing", false, adapter.ExitInfo{ExitCode: 137}, id, false, true, state("removing", nil), true},
		{"container exited", false, adapter.ExitInfo{ExitCode: 137}, id, false, true, state("exited", nil), true},
		{"container dead", false, adapter.ExitInfo{ExitCode: 137}, id, false, true, state("dead", nil), true},
		{"container still running", false, adapter.ExitInfo{ExitCode: 137}, id, false, true, state("running", nil), false},
		{"state query failed", false, adapter.ExitInfo{ExitCode: 137}, id, false, true, state("", errors.New("docker down")), false},
		{"container never seen", false, adapter.ExitInfo{ExitCode: 137}, id, false, false, state("exited", nil), false},
		{"invalid container id", false, adapter.ExitInfo{ExitCode: 137}, "not-an-id", false, true, state("exited", nil), false},
		{"terminated but killed", true, adapter.ExitInfo{ExitCode: 137}, id, false, true, state("running", nil), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := coldEndConfirmed(tc.terminated, tc.exit, tc.id, tc.never, tc.seen, tc.state)
			if got != tc.wantConfirm {
				t.Fatalf("coldEndConfirmed = %v, want %v", got, tc.wantConfirm)
			}
		})
	}
}

// The session_end_report container path has its own shorter terminate grace than the legacy launcher cleanup bound.
func TestColdTerminateGraceUsesReportedBound(t *testing.T) {
	old := coldFirstEventTerminateGrace
	coldFirstEventTerminateGrace = adapter.ContainerLauncherTermGrace
	t.Cleanup(func() { coldFirstEventTerminateGrace = old })
	if got := coldTerminateGrace(adapter.TurnSpec{}); got != adapter.ContainerLauncherTermGrace {
		t.Fatalf("legacy grace = %v, want %v", got, adapter.ContainerLauncherTermGrace)
	}
	if got := coldTerminateGrace(adapter.TurnSpec{LauncherReportsSessionEnd: true}); got != adapter.ContainerReportedTermGrace {
		t.Fatalf("reported session-end grace = %v, want %v", got, adapter.ContainerReportedTermGrace)
	}
}

// A deadline clock driven by the test: the adapter's Start advances it, so the first-event deadline can be checked
// against the attempt's beginning instead of the moment Start returned.
type deadlineClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *deadlineClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *deadlineClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

type deadlineStartFake struct {
	*adapter.Fake
	clock *deadlineClock
	delay time.Duration
	mu    sync.Mutex
	turn  *silentColdTurn
}

func (f *deadlineStartFake) Start(context.Context, adapter.TurnSpec) (adapter.Turn, error) {
	f.clock.Advance(f.delay)
	turn := newSilentColdTurn(false)
	f.mu.Lock()
	f.turn = turn
	f.mu.Unlock()
	return turn, nil
}

// The cold first-event deadline counts the adapter's start time: a 300ms Start with a 200ms first-event limit arms
// the deadline in the past (the remaining budget is zero) rather than giving another full 200ms after Start returns.
func TestColdFirstEventDeadlineCountsStartDuration(t *testing.T) {
	h := newWarmHarness(t)
	h.c.Warm = WarmConfig{}
	clock := &deadlineClock{now: time.Unix(1_700_000_000, 0)}
	h.c.turnClockNow = clock.Now
	var mu sync.Mutex
	var delays []time.Duration
	h.c.turnClockAfter = func(d time.Duration) <-chan time.Time {
		mu.Lock()
		delays = append(delays, d)
		mu.Unlock()
		return make(chan time.Time)
	}
	fake := &deadlineStartFake{Fake: adapter.NewFake(), clock: clock, delay: 300 * time.Millisecond}
	h.c.Adapter = fake
	h.c.TurnLimits = limitsFromStrings(t, "10s", "0", "", "200ms")
	h.spawn("agt_a")
	go func() {
		for {
			fake.mu.Lock()
			turn := fake.turn
			fake.mu.Unlock()
			if turn != nil {
				time.Sleep(20 * time.Millisecond)
				turn.finish(0)
				return
			}
			time.Sleep(time.Millisecond)
		}
	}()
	h.run("agt_a", nil)
	mu.Lock()
	defer mu.Unlock()
	if len(delays) == 0 {
		t.Fatal("the first-event deadline was never armed")
	}
	if delays[0] > 0 {
		t.Fatalf("the first-event deadline was armed %v after Start returned; the 300ms start must count against the 200ms limit", delays[0])
	}
}

// A warm start that fails with ErrWarmLaunch logs its structured attempt before returning the error.
func TestWarmStartFailureLogsAttempt(t *testing.T) {
	logged := captureLog(t)
	h := newWarmHarness(t)
	h.spawn("agt_a")
	h.f.startErr = fmt.Errorf("%w: fd rejected", adapter.ErrWarmLaunch)
	spec := adapter.TurnSpec{TurnID: "turn-warm-log", Agent: adapter.AgentSpec{ID: "agt_a", Tool: "claude", Model: "haiku"}, Mode: adapter.ModeNormal}
	if _, err := h.c.startTurn(context.Background(), spec, nil, h.cred); !errors.Is(err, adapter.ErrWarmLaunch) {
		t.Fatalf("warm start error = %v, want ErrWarmLaunch", err)
	}
	var found string
	for _, line := range strings.Split(logged(), "\n") {
		if strings.Contains(line, "turn_id=turn-warm-log route=warm warm=true") {
			found = line
		}
	}
	if found == "" || strings.Contains(found, "failure_class=none") {
		t.Fatalf("the failed warm launch was not logged with a failure class: %q", found)
	}
}

// A warm process that cannot be tracked falls back cold and still logs its failed warm attempt.
func TestWarmFallbackLogsAttempt(t *testing.T) {
	logged := captureLog(t)
	h := newWarmHarness(t)
	h.spawn("agt_a")
	h.c.ProcessStart = func(int) string { return "" }
	h.run("agt_a", nil)
	var found string
	for _, line := range strings.Split(logged(), "\n") {
		if strings.Contains(line, "route=warm warm=true harness=claude/native") {
			found = line
		}
	}
	if found == "" || strings.Contains(found, "failure_class=none") {
		t.Fatalf("the untracked warm process fallback was not logged with a failure class: %q", found)
	}
}
