package supervisor

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/cmdprobe"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/testenv"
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

// A feature probe whose own retry budget the adapter exhausted is a transient state: the start is started again
// within the start-retry window (the bound keeps the two layers from multiplying, see start_retry.go), the failure
// is classified by the sentinel, and the exit carries the adapter's honest reason.
func TestLauncherProbeTimeoutIsTransientClassifiedByTheSentinel(t *testing.T) {
	err := fmt.Errorf("%w after 22s and 2 attempts: Docker launcher feature probe: context deadline exceeded", adapter.ErrLauncherProbeTimeout)
	if !startFailureTransient(err) {
		t.Fatal("a probe budget the adapter exhausted must be retried within the window that is left")
	}
	exit := startFailureExit(err, true)
	if !strings.Contains(exit.StderrTail, "harness failed to start: the host was too slow to answer the Docker launcher feature probe after 22s") ||
		!strings.Contains(exit.ErrorSummary, "too slow") {
		t.Fatalf("the exit does not say why the host failed the start: %+v", exit)
	}
	if got := startFailureCategory(err, exit); got != StartFailureLauncherDeadline {
		t.Fatalf("category = %q, want launcher_deadline", got)
	}
	if !StartFailureLauncherDeadline.warning() {
		t.Fatal("a slow host is a degradation, reported as a warning")
	}
}

// The two retry layers must not multiply: a start whose launcher never answers its feature probe is started again
// within the start-retry window, but the whole wait stays under the stated bound (start_retry.go), and the one
// Process frame the exchange ends with is the one recovery. The harness is the real probe path: its Start asks
// adapter.ProbedDockerFeatures about a launcher script that always hangs, the way pi's start does, so every start
// costs what a start really costs — the probe budget the adapter waits out, and the grace (cmdprobe.Grace) the
// killed launcher's leftover child holds the probe's output pipe for.
type probeHarness struct {
	*adapter.Fake
	mu       sync.Mutex
	launcher string
	dir      string
	starts   int
}

func (f *probeHarness) Start(ctx context.Context, spec adapter.TurnSpec) (adapter.Turn, error) {
	f.mu.Lock()
	f.starts++
	f.mu.Unlock()
	features, err := adapter.ProbedDockerFeatures(ctx, f.launcher, nil, f.dir, adapter.DockerBaseEnv())
	if err != nil {
		return nil, err
	}
	return nil, fmt.Errorf("the hanging launcher answered: %v", features) // not reached while the launcher hangs
}

func (f *probeHarness) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.starts
}

// alwaysHangLauncher writes a launcher whose feature probe hangs forever, its sleeper child holding the output
// pipe so a killed attempt costs its deadline plus cmdprobe.Grace, the way a real hung launcher costs.
func alwaysHangLauncher(t *testing.T, dir, name, count string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	script := "#!/bin/sh\n" +
		`if [ "$HARNESS_DOCKER_PRINT_FEATURES" = 1 ]; then` + "\n" +
		"  n=$(cat " + count + " 2>/dev/null || echo 0); n=$((n+1)); echo $n > " + count + "\n" +
		"  sleep 30\n" +
		"fi\necho 1.0\n"
	if err := testenv.WriteExecutable(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLauncherProbeTimeoutStartsAreBoundedByTheWindowPlusOneBudget(t *testing.T) {
	probeRetryTiming(t, 100*time.Millisecond, 20*time.Millisecond, 40*time.Millisecond, 600*time.Millisecond, 2)
	startRetryTiming(t, 2*time.Second, 50*time.Millisecond, 200*time.Millisecond, 20*time.Millisecond)
	const agentID = "agt_probe_bound"
	root := t.TempDir()
	launcher := alwaysHangLauncher(t, root, "hang", filepath.Join(root, "count"))
	hanging := &probeHarness{Fake: adapter.NewFake(), launcher: launcher, dir: root}
	_, peer := startRetryClient(t, agentID, hanging)
	started := time.Now()
	peer.out <- testDelivery(agentID, "turn_probe_bound", "fake", "test", root)
	process := peer.next(t, protocol.Process)
	took := time.Since(started)
	if process.Exit == nil || !process.Exit.StartFailure || !process.Exit.DefiniteFailure ||
		!strings.Contains(process.Exit.ErrorSummary, "too slow") {
		t.Fatalf("exit = %+v", process.Exit)
	}
	startedCount := hanging.count()
	if startedCount < 2 {
		t.Fatalf("a probe-timeout start must be started again within the window, started %d times", startedCount)
	}
	// The stated bound (start_retry.go) with this test's numbers, asserted with no slack beyond it. The wait is
	// the first start's own probe wait (the budget the adapter waits out, one attempt past it, and the grace the
	// killed launcher's leftover child holds the probe's output pipe for: 0.6 + 0.1 + 1 = 1.7 s) + the window
	// (startRetryLimit 2 s, with at most startRetryMax 0.2 s of pause before a start admitted inside it runs past
	// the window's end) + the same start cost for that one in-flight start: 1.7 + 2.2 + 1.7 = 5.6 s.
	startCost := adapter.LauncherProbeBudget + adapter.LauncherProbeAttempt + cmdprobe.Grace
	if took > startCost+startRetryLimit+startRetryMax+startCost {
		t.Fatalf("the two layers waited %s, past the stated bound %s", took, startCost+startRetryLimit+startRetryMax+startCost)
	}
	// Exactly one recovery: no further Process frame comes, and no start is admitted once the window is over.
	count := hanging.count()
	if _, err := peer.wait(2*time.Second, protocol.Process); err == nil {
		t.Fatal("a second recovery frame came")
	}
	if still := hanging.count(); still != count {
		t.Fatalf("the window's end admitted another start: %d, was %d", still, count)
	}
}

// probeRetryTiming shrinks the adapter's feature-probe budget for one test.
func probeRetryTiming(t *testing.T, attempt, backoff, backoffMax, budget time.Duration, maxAttempts int) {
	t.Helper()
	oldAttempt, oldBackoff, oldBackoffMax, oldBudget, oldMaxAttempts := adapter.LauncherProbeAttempt, adapter.LauncherProbeBackoff, adapter.LauncherProbeBackoffMax, adapter.LauncherProbeBudget, adapter.LauncherProbeMaxAttempts
	adapter.LauncherProbeAttempt, adapter.LauncherProbeBackoff, adapter.LauncherProbeBackoffMax, adapter.LauncherProbeBudget, adapter.LauncherProbeMaxAttempts = attempt, backoff, backoffMax, budget, maxAttempts
	t.Cleanup(func() {
		adapter.LauncherProbeAttempt, adapter.LauncherProbeBackoff, adapter.LauncherProbeBackoffMax, adapter.LauncherProbeBudget, adapter.LauncherProbeMaxAttempts = oldAttempt, oldBackoff, oldBackoffMax, oldBudget, oldMaxAttempts
	})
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
func startRetryClient(t *testing.T, agentID string, flaky adapter.Adapter) (*Client, *machinePeer) {
	t.Helper()
	return startRetryClientAdapter(t, agentID, flaky, nil)
}

func startRetryClientAdapter(t *testing.T, agentID string, implementation adapter.Adapter, configure func(*Client)) (*Client, *machinePeer) {
	t.Helper()
	ctx := context.Background()
	j, err := openJournalForTest(ctx, t.TempDir()+"/journal.sqlite")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { j.Close() })
	peer := newMachinePeer(t, activeAck(agentID))
	c := NewClient("machine", "key", peer.server.URL, j, implementation)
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
