package supervisor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/adapter/opencode"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

const removingMessage = "Error: Harness container is removing. Run: bin/harness-docker-ctrl start"

// restartHarness runs turns as a delivery to a container does, with short waits between the starts of one turn.
func restartHarness(t *testing.T, limit time.Duration) (*warmHarness, func() []adapter.ExitInfo) {
	t.Helper()
	oldLimit, oldEvery := containerRestartLimit, containerRestartEvery
	containerRestartLimit, containerRestartEvery = limit, 10*time.Millisecond
	t.Cleanup(func() { containerRestartLimit, containerRestartEvery = oldLimit, oldEvery })
	h := newWarmHarness(t)
	h.restartable = true
	h.f.failStderr = removingMessage
	var mu sync.Mutex
	var exits []adapter.ExitInfo
	h.c.processSink = func(_ string, exit adapter.ExitInfo) {
		mu.Lock()
		exits = append(exits, exit)
		mu.Unlock()
	}
	h.spawn("agt_a")
	return h, func() []adapter.ExitInfo {
		mu.Lock()
		defer mu.Unlock()
		return append([]adapter.ExitInfo(nil), exits...)
	}
}

// A delivery whose launcher finds the harness container being removed waits and is started again: the turn ends with the answer of the start
// that found a container, and its earlier failures are not reported.
func TestTurnIsStartedAgainWhileItsContainerIsRemoving(t *testing.T) {
	h, exits := restartHarness(t, 5*time.Second)
	h.c.Warm = WarmConfig{} // every start is a process of its own
	h.f.coldFailures = 2
	h.run("agt_a", containerTurn)
	if h.f.cold != 3 {
		t.Fatalf("the turn was started %d times, want 3", h.f.cold)
	}
	got := exits()
	if len(got) != 1 || !got[0].TerminalEvent || got[0].ExitCode != 0 {
		t.Fatalf("the turn's exits: %+v", got)
	}
}

// The wait is bounded: a container that does not come back fails the turn with the launcher's own message, as it did before.
func TestTurnFailsWhenItsContainerStaysAway(t *testing.T) {
	h, exits := restartHarness(t, 80*time.Millisecond)
	h.c.Warm = WarmConfig{}
	h.f.coldFailures = 1000
	started := time.Now()
	// The turn is over when its retry window is: the window is measured from the first failed start, and the logic is bounded by that
	// window alone. How long the turn takes in wall-clock time also holds the machine's load (delivery setup, scheduling), so only a hang
	// is caught here, not a slow run; the lower bound cannot be made by load.
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.run("agt_a", containerTurn)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Minute):
		t.Fatal("the turn went on waiting for a container after its window was over")
	}
	if took := time.Since(started); took < 80*time.Millisecond {
		t.Fatalf("the turn gave up after %v, before its window of 80ms was over", took)
	}
	if h.f.cold < 2 {
		t.Fatalf("the turn was started %d times", h.f.cold)
	}
	got := exits()
	if len(got) != 1 || got[0].TerminalEvent || got[0].ExitCode != 1 || !strings.Contains(got[0].StderrTail, "Harness container is removing") {
		t.Fatalf("the turn's exits: %+v", got)
	}
}

// Only a launcher that found its container going is started again: any other failure, and a turn nothing can start again, fail at once.
func TestOtherFailuresAreNotStartedAgain(t *testing.T) {
	t.Run("another failure", func(t *testing.T) {
		h, exits := restartHarness(t, 5*time.Second)
		h.c.Warm = WarmConfig{}
		h.f.failStderr = "Error: Docker is not running."
		h.f.coldFailures = 1
		h.run("agt_a", containerTurn)
		if got := exits(); h.f.cold != 1 || len(got) != 1 || got[0].ExitCode != 1 {
			t.Fatalf("starts=%d exits=%+v", h.f.cold, got)
		}
	})
	t.Run("a turn outside a container", func(t *testing.T) {
		h, exits := restartHarness(t, 5*time.Second)
		h.restartable = false
		h.c.Warm = WarmConfig{}
		h.f.coldFailures = 1
		h.run("agt_a", nil)
		if got := exits(); h.f.cold != 1 || len(got) != 1 || got[0].ExitCode != 1 {
			t.Fatalf("starts=%d exits=%+v", h.f.cold, got)
		}
	})
}

// A stop of the agent during the wait wins: nothing is started again, and the turn ends as the stop's cancel.
func TestStopDuringTheWaitForAContainerEndsTheTurn(t *testing.T) {
	h, exits := restartHarness(t, time.Minute)
	containerRestartEvery = 100 * time.Millisecond
	h.c.Warm = WarmConfig{}
	h.f.coldFailures = 1000
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.run("agt_a", containerTurn)
	}()
	eventually(t, "the first failed start", func() bool {
		h.f.mu.Lock()
		defer h.f.mu.Unlock()
		return h.f.cold >= 1
	})
	h.c.mu.Lock()
	desired := h.c.desired["agt_a"]
	desired.Desired = "stopped"
	h.c.desired["agt_a"] = desired
	h.c.mu.Unlock()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the turn went on waiting after its agent was stopped")
	}
	got := exits()
	if len(got) != 1 || got[0].ExitCode != 130 || !got[0].CancelIntent {
		t.Fatalf("the turn's exits: %+v", got)
	}
}

// A warm process whose launcher found the container being removed started nothing there, so its slot is free at once: the turn is started
// again in a new warm process without a quarantine in between.
func TestWarmTurnIsStartedAgainWithoutAQuarantine(t *testing.T) {
	oldRetry, oldQuarantine := warmRetryEvery, warmStuckQuarantine
	warmRetryEvery, warmStuckQuarantine = time.Hour, time.Hour
	t.Cleanup(func() { warmRetryEvery, warmStuckQuarantine = oldRetry, oldQuarantine })
	h, exits := restartHarness(t, 5*time.Second)
	defer func() { // the watchers read the intervals: they end before the intervals go back
		pool := h.c.pool()
		h.c.shutdownWarm()
		pool.watchers.Wait()
	}()
	h.c.ContainerState = func(string) (string, error) { return "running", nil }
	h.f.neverStartedNext = true
	h.f.next = "fail"
	h.run("agt_a", containerTurn)
	got := exits()
	if h.f.started != 2 || h.f.cold != 0 || len(got) != 1 || !got[0].TerminalEvent || !got[0].ProcessAlive {
		t.Fatalf("warm starts=%d cold starts=%d exits=%+v", h.f.started, h.f.cold, got)
	}
	if !h.idle("agt_a") {
		t.Fatal("the process that answered was not kept")
	}
}

// An upgraded launcher whose container is being replaced exits before its docker exec and fails the start with
// ErrLauncherNeverStarted carrying its stderr. That early exit is the same transient container replacement as a turn
// whose process ended that way, so the delivery retries the start inside the container-restart window instead of
// reporting a definite docker_harness_not_started.
func TestEarlyExitLauncherRemovingContainerIsRetried(t *testing.T) {
	oldLimit, oldEvery := containerRestartLimit, containerRestartEvery
	containerRestartLimit, containerRestartEvery = 5*time.Second, 10*time.Millisecond
	t.Cleanup(func() { containerRestartLimit, containerRestartEvery = oldLimit, oldEvery })
	const agentID = "agt_removing_start"
	flaky := &flakyStart{Fake: adapter.NewFake(), errs: []error{&adapter.LauncherNeverStartedError{Stderr: removingMessage}}}
	flaky.Script("turn-removing-start",
		adapter.Step{Kind: adapter.StepEmit, Event: adapter.Event{Kind: adapter.EventFinalAnswer, Answer: []byte(`{"messages":[]}`)}},
		adapter.Step{Kind: adapter.StepExit, Exit: adapter.ExitInfo{TerminalEvent: true}})
	_, peer := startRetryClient(t, agentID, flaky)
	peer.out <- testDelivery(agentID, "turn-removing-start", "fake", "test", t.TempDir())
	process := peer.next(t, protocol.Process)
	if process.Exit == nil || !process.Exit.TerminalEvent || process.Exit.ExitCode != 0 || process.Exit.StartFailure {
		t.Fatalf("exit = %+v, want the retried turn's answer", process.Exit)
	}
	if got := flaky.count(); got != 2 {
		t.Fatalf("starts = %d, want 2 (early exit while removing, then the start that found a container)", got)
	}
}

// warmFallbackAdapter adds a warm path that refuses to start, so a turn falls back to the embedded adapter's cold
// start: the path a warm agent takes when its warm process cannot be launched.
type warmFallbackAdapter struct {
	*opencode.Adapter
	warmErr  error
	attempts int
}

func (a *warmFallbackAdapter) WarmFingerprint(adapter.TurnSpec) (string, error) {
	return "test-warm-fingerprint", nil
}

func (a *warmFallbackAdapter) StartWarm(context.Context, adapter.TurnSpec) (adapter.WarmSession, error) {
	a.attempts++
	return nil, a.warmErr
}

// A real launcher script that advertises turn_activity and exits before its docker exec with the container-replacing
// message fails Start with ErrLauncherNeverStarted carrying its stderr; the delivery retries the start inside the
// container-restart window, both for a cold start and when a warm start fell back to cold.
func TestEarlyExitLauncherScriptContainerReplacingIsRetried(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("script fixture")
	}
	oldLimit, oldEvery := containerRestartLimit, containerRestartEvery
	containerRestartLimit, containerRestartEvery = 500*time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() { containerRestartLimit, containerRestartEvery = oldLimit, oldEvery })
	messages := []struct{ name, message string }{
		{"removing", removingMessage},
		{"does not exist", "Error: Harness container does not exist. Run: bin/harness-docker-ctrl start"},
	}
	modes := []struct {
		name string
		warm bool
	}{
		{"cold", false},
		{"warm fallback", true},
	}
	for _, mode := range modes {
		for _, text := range messages {
			t.Run(mode.name+" "+text.name, func(t *testing.T) {
				root := t.TempDir()
				launcher := filepath.Join(root, "opencode-docker")
				counter := filepath.Join(root, "launches")
				script := "#!/bin/sh\n" +
					"if [ \"$HARNESS_DOCKER_PRINT_FEATURES\" = 1 ]; then printf 'forward_env\\nturn_activity\\n'; exit 0; fi\n" +
					"case \"$1\" in --version) echo 1.19.0; exit 0;; esac\n" +
					"printf 'launch\\n' >> '" + counter + "'\n" +
					"cat >/dev/null\n" +
					"printf '" + text.message + "\\n' >&2\n" +
					"exit 1\n"
				if err := testenv.WriteExecutable(launcher, []byte(script), 0700); err != nil {
					t.Fatal(err)
				}
				oc := &opencode.Adapter{Command: launcher, Variant: "docker"}
				var implementation adapter.Adapter = oc
				fallback := &warmFallbackAdapter{Adapter: oc, warmErr: errors.New("warm start refused for test")}
				if mode.warm {
					implementation = fallback
				}
				c := NewClient("machine", "key", "http://127.0.0.1:1", nil, implementation)
				c.OnError = func(error) {}
				c.desired["agt_test"] = protocol.DesiredAgent{AgentID: "agt_test", Generation: 1, Desired: "active", DesiredRev: 1}
				if mode.warm {
					c.Warm = WarmConfig{Idle: time.Minute}
				} else {
					c.Warm = WarmConfig{}
				}
				checkout := canonicalTempDir(t)
				spec := adapter.TurnSpec{TurnID: "turn-early-script",
					Agent:        adapter.AgentSpec{ID: "agt_test", Tool: "opencode", Variant: "docker", Model: "ollama-cloud/gemma4:31b"},
					CheckoutPath: checkout, Mode: adapter.ModeNormal, NotesJSON: json.RawMessage(`[]`), ContextJSON: json.RawMessage(`{}`),
					AgentTools: &adapter.AgentToolsAccess{AgentID: "agt_test", ServerURL: "http://127.0.0.1:9897", Key: "aak_test", Command: "/usr/bin/aimebu"}}
				delivery := protocol.Delivery{AgentID: "agt_test", TurnID: spec.TurnID, Generation: 1, DesiredRev: 1, Mode: spec.Mode, Agent: spec.Agent, CheckoutPath: checkout}
				_, err := c.startTurnRetried(context.Background(), delivery, spec, nil, credentials{stamp: "login-1", ok: true, containerOK: true})
				if err == nil || !errors.Is(err, adapter.ErrLauncherNeverStarted) || !strings.Contains(err.Error(), text.message) {
					t.Fatalf("start error = %v, want ErrLauncherNeverStarted carrying %q", err, text.message)
				}
				data, readErr := os.ReadFile(counter)
				if readErr != nil {
					t.Fatal(readErr)
				}
				if got := strings.Count(string(data), "\n"); got < 2 {
					t.Fatalf("launcher started %d times, want at least 2 retries inside the container window", got)
				}
				if mode.warm && fallback.attempts == 0 {
					t.Fatal("the warm start was not attempted before the cold fallback")
				}
				if got := startFailureCategory(err, startFailureExit(err, true)); got != StartFailureDockerHarnessNotStarted {
					t.Fatalf("category = %q, want %q", got, StartFailureDockerHarnessNotStarted)
				}
			})
		}
	}
}

// The early-exit container-replacement window is bounded and keeps the launcher's stderr when it ends.
func TestEarlyExitLauncherRemovingContainerWindowIsBounded(t *testing.T) {
	const limit = 100 * time.Millisecond
	oldLimit, oldEvery := containerRestartLimit, containerRestartEvery
	containerRestartLimit, containerRestartEvery = limit, 10*time.Millisecond
	t.Cleanup(func() { containerRestartLimit, containerRestartEvery = oldLimit, oldEvery })
	const agentID = "agt_removing_bound"
	errs := make([]error, 1000)
	for i := range errs {
		errs[i] = &adapter.LauncherNeverStartedError{Stderr: removingMessage}
	}
	flaky := &flakyStart{Fake: adapter.NewFake(), errs: errs}
	_, peer := startRetryClient(t, agentID, flaky)
	began := time.Now()
	peer.out <- testDelivery(agentID, "turn-removing-bound", "fake", "test", t.TempDir())
	process := peer.next(t, protocol.Process)
	if took := time.Since(began); took < limit || took > 2*time.Second {
		t.Fatalf("the early-exit container window took %s, want at least %s and bounded", took, limit)
	}
	if got := flaky.count(); got < 2 {
		t.Fatalf("starts = %d, want at least 2 inside the container window", got)
	}
	exit := process.Exit
	if exit == nil || !exit.StartFailure || !exit.DefiniteFailure || !strings.Contains(exit.ErrorSummary, "Harness container is removing") {
		t.Fatalf("exit = %+v, want a start failure carrying the launcher's removing message", exit)
	}
	if got := startFailureCategory(&adapter.LauncherNeverStartedError{Stderr: removingMessage}, adapter.ExitInfo{}); got != StartFailureDockerHarnessNotStarted {
		t.Fatalf("category = %q, want %q", got, StartFailureDockerHarnessNotStarted)
	}
}
