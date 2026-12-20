package supervisor

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
)

// flakyStart is a fake harness whose first starts fail with one error before they reach the real fake: what a
// launcher that finds its transient environment not ready does.
type flakyStart struct {
	*adapter.Fake
	mu       sync.Mutex
	failures int
	err      error
	errs     []error // per-start errors, used when failures is zero (a scripted sequence; failures is checked first)
	starts   int
}

func (f *flakyStart) Start(ctx context.Context, spec adapter.TurnSpec) (adapter.Turn, error) {
	f.mu.Lock()
	f.starts++
	fail := false
	var err error
	if f.failures > 0 {
		fail = true
		f.failures--
		err = f.err
	} else if len(f.errs) > 0 {
		fail = true
		err = f.errs[0]
		f.errs = f.errs[1:]
	}
	f.mu.Unlock()
	if fail {
		return nil, err
	}
	return f.Fake.Start(ctx, spec)
}

func (f *flakyStart) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.starts
}

// startRetryTiming shortens the start retry's window, pauses and tick for one test.
func startRetryTiming(t *testing.T, limit, every, max, tick time.Duration) {
	t.Helper()
	oldLimit, oldEvery, oldMax, oldTick := startRetryLimit, startRetryEvery, startRetryMax, startRetryTick
	startRetryLimit, startRetryEvery, startRetryMax, startRetryTick = limit, every, max, tick
	t.Cleanup(func() {
		startRetryLimit, startRetryEvery, startRetryMax, startRetryTick = oldLimit, oldEvery, oldMax, oldTick
	})
}

// startRetryClient wires a flaky harness to a machine peer the way a start-failure test does.
func startRetryClient(t *testing.T, agentID string, flaky *flakyStart) (*Client, *machinePeer) {
	t.Helper()
	return startRetryClientConfigured(t, agentID, flaky, nil)
}

func startRetryClientConfigured(t *testing.T, agentID string, flaky *flakyStart, configure func(*Client)) (*Client, *machinePeer) {
	t.Helper()
	ctx := context.Background()
	j, err := openJournalForTest(ctx, t.TempDir()+"/journal.sqlite")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { j.Close() })
	peer := newMachinePeer(t, activeAck(agentID))
	c := NewClient("machine", "key", peer.server.URL, j, flaky)
	c.OnError = func(error) {}
	if err := c.setAgentKey(agentID, "aak_"+strings.Repeat("s", 43)); err != nil {
		t.Fatal(err)
	}
	if configure != nil {
		configure(c)
	}
	runClient(t, c, true)
	return c, peer
}

// A launcher that fails a start with a transient state twice and then starts one: the turn runs to its answer, and
// no start failure is reported.
func TestTransientStartFailureIsRetriedAndThenRuns(t *testing.T) {
	startRetryTiming(t, 5*time.Second, 5*time.Millisecond, 10*time.Millisecond, time.Millisecond)
	const agentID = "agt_start_retry"
	flaky := &flakyStart{Fake: adapter.NewFake(), failures: 2, err: errors.New("Error: Docker is not running.")}
	flaky.Script("turn-retry-ok",
		adapter.Step{Kind: adapter.StepEmit, Event: adapter.Event{Kind: adapter.EventFinalAnswer, Answer: []byte(`{"messages":[]}`)}},
		adapter.Step{Kind: adapter.StepExit, Exit: adapter.ExitInfo{TerminalEvent: true}})
	_, peer := startRetryClient(t, agentID, flaky)
	peer.out <- testDelivery(agentID, "turn-retry-ok", "fake", "test", t.TempDir())
	process := peer.next(t, protocol.Process)
	if process.TurnID != "turn-retry-ok" || process.Exit == nil || !process.Exit.TerminalEvent || process.Exit.ExitCode != 0 ||
		process.Exit.StartFailure || process.Exit.DefiniteFailure {
		t.Fatalf("the retried turn's exit=%+v", process.Exit)
	}
	if got := flaky.count(); got != 3 {
		t.Fatalf("the harness was started %d times, want 3", got)
	}
}

// The wait is bounded: a start that keeps failing transiently is reported as the definite start failure it always
// was once the window is over, and the window is measured from the first failure. Only a hang is caught here, not a
// slow run; the lower bound is the window itself.
func TestStartThatKeepsFailingTransientlyIsReportedAfterTheWindow(t *testing.T) {
	const limit = 200 * time.Millisecond
	startRetryTiming(t, limit, 40*time.Millisecond, 200*time.Millisecond, 5*time.Millisecond)
	const agentID = "agt_start_window"
	flaky := &flakyStart{Fake: adapter.NewFake(), failures: 1000, err: errors.New("Error: Harness is not started.")}
	_, peer := startRetryClient(t, agentID, flaky)
	started := time.Now()
	peer.out <- testDelivery(agentID, "turn-retry-cap", "fake", "test", t.TempDir())
	process := peer.next(t, protocol.Process)
	took := time.Since(started)
	if took < limit {
		t.Fatalf("the start gave up after %v, before its window of %v was over", took, limit)
	}
	if took > 10*time.Second {
		t.Fatalf("the start went on retrying long after its window was over: %v", took)
	}
	if process.Exit == nil || !process.Exit.StartFailure || !process.Exit.DefiniteFailure || process.Exit.ExitCode != 1 ||
		!strings.Contains(process.Exit.StderrTail, "Harness is not started") {
		t.Fatalf("the exhausted start's exit=%+v", process.Exit)
	}
	if got := flaky.count(); got < 2 || got > 5 {
		t.Fatalf("the harness was started %d times within the window", got)
	}
}

// A stop of the agent during the wait ends it at once: the turn is reported as the stop's cancel, and nothing is
// started again.
func TestStopDuringTheStartRetryEndsTheWait(t *testing.T) {
	startRetryTiming(t, time.Minute, 10*time.Millisecond, time.Second, 20*time.Millisecond)
	const agentID = "agt_start_stop"
	flaky := &flakyStart{Fake: adapter.NewFake(), failures: 1000, err: errors.New("Error: Docker is not running.")}
	c, peer := startRetryClient(t, agentID, flaky)
	peer.out <- testDelivery(agentID, "turn-retry-stop", "fake", "test", t.TempDir())
	deadline := time.After(waitGuard)
	for flaky.count() < 1 {
		select {
		case <-deadline:
			t.Fatal("the harness was never started once")
		case <-time.After(time.Millisecond):
		}
	}
	c.mu.Lock()
	desired := c.desired[agentID]
	desired.Desired = "stopped"
	c.desired[agentID] = desired
	c.mu.Unlock()
	process := peer.next(t, protocol.Process)
	if process.Exit == nil || process.Exit.ExitCode != 130 || !process.Exit.CancelIntent ||
		process.Exit.StartFailure || process.Exit.DefiniteFailure {
		t.Fatalf("the stopped start's exit=%+v", process.Exit)
	}
	if got := flaky.count(); got > 3 {
		t.Fatalf("the harness was started %d times after the stop", got)
	}
}

// A container-layer timeout is transient with an explicit retry-once cap: a repeated typed timeout performs exactly
// two starts and then reports the start failure. The entry into the backoff is signalled by the hook; no sleeps.
func TestHarnessContainerTimeoutIsRetriedOnce(t *testing.T) {
	startRetryTiming(t, time.Minute, time.Millisecond, time.Millisecond, time.Millisecond)
	const agentID = "agt_timeout_once"
	flaky := &flakyStart{Fake: adapter.NewFake(), failures: 1000, err: adapter.ErrHarnessContainerTimeout}
	entered := make(chan struct{})
	var once sync.Once
	_, peer := startRetryClientConfigured(t, agentID, flaky, func(c *Client) {
		c.startRetryBackoff = func() { once.Do(func() { close(entered) }) }
	})
	peer.out <- testDelivery(agentID, "turn-timeout-once", "fake", "test", t.TempDir())
	select {
	case <-entered:
	case <-time.After(waitGuard):
		t.Fatal("the repeated timeout never entered the backoff")
	}
	process := peer.next(t, protocol.Process)
	if process.Exit == nil || !process.Exit.StartFailure || !process.Exit.DefiniteFailure || process.Exit.ExitCode != 1 {
		t.Fatalf("the exhausted timeout's exit=%+v", process.Exit)
	}
	if got := flaky.count(); got != 2 {
		t.Fatalf("the harness was started %d times, want exactly 2 (the first attempt plus one retry)", got)
	}
}

// When the retry after a timeout finds a different, permanent failure, that failure counts at once: no further tries.
func TestPermanentSecondStartErrorAfterTimeoutCountsAtOnce(t *testing.T) {
	startRetryTiming(t, time.Minute, time.Millisecond, time.Millisecond, time.Millisecond)
	const agentID = "agt_timeout_permanent"
	flaky := &flakyStart{Fake: adapter.NewFake(), errs: []error{adapter.ErrHarnessContainerTimeout, errors.New("permanent start failure")}}
	entered := make(chan struct{})
	var once sync.Once
	_, peer := startRetryClientConfigured(t, agentID, flaky, func(c *Client) {
		c.startRetryBackoff = func() { once.Do(func() { close(entered) }) }
	})
	peer.out <- testDelivery(agentID, "turn-timeout-permanent", "fake", "test", t.TempDir())
	select {
	case <-entered:
	case <-time.After(waitGuard):
		t.Fatal("the timeout never entered the backoff")
	}
	process := peer.next(t, protocol.Process)
	if process.Exit == nil || !process.Exit.StartFailure || !process.Exit.DefiniteFailure ||
		!strings.Contains(process.Exit.StderrTail, "permanent start failure") {
		t.Fatalf("the permanent second failure's exit=%+v", process.Exit)
	}
	if got := flaky.count(); got != 2 {
		t.Fatalf("the harness was started %d times, want 2", got)
	}
}

// A stop during a timeout's backoff ends the retry at once: the turn is reported as the stop's cancel and no second
// start is made. The hook holds the delivery at the backoff entry until the stop is recorded.
func TestStopDuringHarnessTimeoutBackoffEndsTheRetry(t *testing.T) {
	startRetryTiming(t, time.Minute, time.Second, time.Second, time.Millisecond)
	const agentID = "agt_timeout_stop"
	flaky := &flakyStart{Fake: adapter.NewFake(), failures: 1000, err: adapter.ErrHarnessContainerTimeout}
	entered, release := make(chan struct{}), make(chan struct{})
	c, peer := startRetryClientConfigured(t, agentID, flaky, func(c *Client) {
		c.startRetryBackoff = func() { close(entered); <-release }
	})
	peer.out <- testDelivery(agentID, "turn-timeout-stop", "fake", "test", t.TempDir())
	select {
	case <-entered:
	case <-time.After(waitGuard):
		t.Fatal("the timeout never entered the backoff")
	}
	c.mu.Lock()
	desired := c.desired[agentID]
	desired.Desired = "stopped"
	c.desired[agentID] = desired
	c.mu.Unlock()
	close(release)
	process := peer.next(t, protocol.Process)
	if process.Exit == nil || process.Exit.ExitCode != 130 || !process.Exit.CancelIntent ||
		process.Exit.StartFailure || process.Exit.DefiniteFailure {
		t.Fatalf("the stopped start's exit=%+v", process.Exit)
	}
	if got := flaky.count(); got != 1 {
		t.Fatalf("the harness was started %d times after the stop during backoff, want 1", got)
	}
}

// A turn interrupt that arrived during a timeout's backoff is honoured: the start is not retried, and the timeout
// failure stands.
func TestPendingInterruptDuringHarnessTimeoutBackoffEndsTheRetry(t *testing.T) {
	startRetryTiming(t, time.Minute, time.Millisecond, time.Millisecond, time.Millisecond)
	const agentID = "agt_timeout_interrupt"
	const turnID = "turn-timeout-interrupt"
	flaky := &flakyStart{Fake: adapter.NewFake(), failures: 1000, err: adapter.ErrHarnessContainerTimeout}
	entered, release := make(chan struct{}), make(chan struct{})
	c, peer := startRetryClientConfigured(t, agentID, flaky, func(c *Client) {
		c.startRetryBackoff = func() { close(entered); <-release }
	})
	peer.out <- testDelivery(agentID, turnID, "fake", "test", t.TempDir())
	select {
	case <-entered:
	case <-time.After(waitGuard):
		t.Fatal("the timeout never entered the backoff")
	}
	c.mu.Lock()
	if c.turnInterrupts == nil {
		c.turnInterrupts = make(map[string]*turnInterrupt)
	}
	c.turnInterrupts[agentID] = &turnInterrupt{turnID: turnID, released: make(chan struct{})}
	c.mu.Unlock()
	close(release)
	process := peer.next(t, protocol.Process)
	if process.Exit == nil || !process.Exit.StartFailure || !process.Exit.DefiniteFailure {
		t.Fatalf("the interrupted timeout's exit=%+v", process.Exit)
	}
	if got := flaky.count(); got != 1 {
		t.Fatalf("the harness was started %d times after the interrupt during backoff, want 1", got)
	}
}

// A cancelled parent context (the supervisor/disconnect ending) during a timeout's backoff ends the retry with the
// last start error and makes no second start.
func TestCancelledRunDuringHarnessTimeoutBackoffEndsTheRetry(t *testing.T) {
	startRetryTiming(t, time.Minute, time.Second, time.Second, time.Millisecond)
	const agentID = "agt_timeout_cancel"
	flaky := &flakyStart{Fake: adapter.NewFake(), failures: 1000, err: adapter.ErrHarnessContainerTimeout}
	ctx, cancel := context.WithCancel(context.Background())
	j, err := openJournalForTest(ctx, t.TempDir()+"/journal.sqlite")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { j.Close() })
	peer := newMachinePeer(t, activeAck(agentID))
	c := NewClient("machine", "key", peer.server.URL, j, flaky)
	c.OnError = func(error) {}
	if err := c.setAgentKey(agentID, "aak_"+strings.Repeat("s", 43)); err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	c.startRetryBackoff = func() { close(entered); <-release }
	done := make(chan error, 1)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		done <- c.RunOnce(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-finished:
		case <-time.After(waitGuard):
			t.Error("the supervisor run did not stop")
		}
	})
	peer.out <- testDelivery(agentID, "turn-timeout-cancel", "fake", "test", t.TempDir())
	select {
	case <-entered:
	case <-time.After(waitGuard):
		t.Fatal("the timeout never entered the backoff")
	}
	cancel()
	close(release)
	select {
	case <-done:
	case <-time.After(waitGuard):
		t.Fatal("the cancelled supervisor run did not return")
	}
	if got := flaky.count(); got != 1 {
		t.Fatalf("the harness was started %d times after the cancellation, want 1", got)
	}
}
