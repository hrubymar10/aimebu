package supervisor

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/getsentry/sentry-go"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/telemetry"
)

// captureTransport collects what the supervisor reports, so a test can assert
// the severity a stall is given (an idle stall is a degraded state the server
// recovers from, not an error to triage) and that an outcome of normal
// operation, which the call site declares expected, never reaches it.
type captureTransport struct {
	mu     sync.Mutex
	events []*sentry.Event
}

func (c *captureTransport) Flush(time.Duration) bool              { return true }
func (c *captureTransport) FlushWithContext(context.Context) bool { return true }
func (c *captureTransport) Configure(sentry.ClientOptions)        {}
func (c *captureTransport) SendEvent(event *sentry.Event) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, event)
}
func (c *captureTransport) Close() {}
func (c *captureTransport) sent() []*sentry.Event {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]*sentry.Event(nil), c.events...)
}

// A stall report goes out once, as a warning, under the fixed cause phrase — the same key the error-level report used
// before, so the change of severity does not split the issue's history.
func TestRunTurnStallIsReportedAsAWarning(t *testing.T) {
	transport := &captureTransport{}
	tel, err := telemetry.Init(telemetry.Config{DSN: "https://public@example.invalid/1", Environment: "test", Release: "v1", TracesSampleRate: 1}, transport)
	if err != nil || tel == nil {
		t.Fatalf("Init: %v %v", tel, err)
	}
	t.Cleanup(tel.Close)
	telemetry.ResetCaptured()
	stalledTurn(t, "claude", TurnLimitOverrides{Idle: durationPtr(80 * time.Millisecond)}, adapter.Step{Kind: adapter.StepHang})
	// The test's client has no server to send to, so unrelated send failures may be reported too; only the stall report is asserted.
	var stall *sentry.Event
	for _, event := range transport.sent() {
		if len(event.Fingerprint) == 1 && strings.Contains(event.Fingerprint[0], "a turn stalled; killing harness") {
			stall = event
		}
	}
	if stall == nil {
		t.Fatalf("no stall report among %d events", len(transport.sent()))
	}
	if got := fmt.Sprintf("%v", stall.Level); got != "warning" {
		t.Fatalf("a stall must be a warning, got %q", got)
	}
	if stall.Tags["area"] != "supervisor" {
		t.Fatalf("area tag: %v", stall.Tags)
	}
	if got := stall.Exception[0].Value; got != "a turn stalled; killing harness" {
		t.Fatalf("idle event = %q", got)
	}
}

// A kill by the wall-clock cap (AIMEBU_TURN_MAX) is normal operation, not a defect: the watchdog did its job, and the server
// continues the turn once on its own. The call site declares it expected, so it stays in the local log and never reaches the
// Sentry transport; the idle stall beside it (TestRunTurnStallIsReportedAsAWarning) is still a warning, so a degraded state does go out.
func TestRunTurnWallClockLimitKillIsOnlyLogged(t *testing.T) {
	transport := &captureTransport{}
	tel, err := telemetry.Init(telemetry.Config{DSN: "https://public@example.invalid/1", Environment: "test", Release: "v1", TracesSampleRate: 1}, transport)
	if err != nil || tel == nil {
		t.Fatalf("Init: %v %v", tel, err)
	}
	t.Cleanup(tel.Close)
	telemetry.ResetCaptured()
	_, _, logged := stalledTurn(t, "claude", TurnLimitOverrides{Idle: durationPtr(time.Second), Max: durationPtr(80 * time.Millisecond)}, adapter.Step{Kind: adapter.StepHang})
	for _, event := range transport.sent() {
		if strings.Contains(strings.Join(event.Fingerprint, " "), "turn exceeded") || strings.Contains(event.Exception[0].Value, "turn exceeded") {
			t.Fatalf("a turn-limit kill reached the Sentry transport: %+v", event)
		}
	}
	if !strings.Contains(logged, "turn exceeded the 80ms turn limit") {
		t.Fatalf("the local log must keep the turn-limit kill, got %q", logged)
	}
}

// A delivery that waits out the quarantine of the agent's last warm process is normal operation: the quarantine is the
// designed recovery for a container end the launcher did not confirm, and the delivery goes on when it releases. The call
// site declares it expected, so it is only logged; a defect reported beside it still reaches the transport.
func TestDeliveryWaitingForWarmQuarantineIsOnlyLogged(t *testing.T) {
	transport := &captureTransport{}
	tel, err := telemetry.Init(telemetry.Config{DSN: "https://public@example.invalid/1", Environment: "test", Release: "v1", TracesSampleRate: 1}, transport)
	if err != nil || tel == nil {
		t.Fatalf("Init: %v %v", tel, err)
	}
	t.Cleanup(tel.Close)
	telemetry.ResetCaptured()
	oldRetry, oldQuarantine := warmRetryEvery, warmStuckQuarantine
	warmRetryEvery, warmStuckQuarantine = 10*time.Millisecond, 60*time.Millisecond
	t.Cleanup(func() { warmRetryEvery, warmStuckQuarantine = oldRetry, oldQuarantine })
	h := newWarmHarness(t)
	// The harness's own collector is read by the test only after its goroutines end; this wait runs beside the stuck
	// watcher, so the log is collected under a mutex from the start, before any goroutine of the test exists.
	var logMu sync.Mutex
	var logged []string
	if base := h.c.OnError; base != nil {
		h.c.OnError = func(err error) { logMu.Lock(); logged = append(logged, err.Error()); logMu.Unlock(); base(err) }
	}
	h.spawn("agt_a")
	h.run("agt_a", func(s *adapter.TurnSpec) { s.LauncherContainerized = true })
	h.f.sessions[0].lingers.Store(true)
	if h.c.retireWarm("agt_a", "test") {
		t.Fatal("an unconfirmed container end was treated as confirmed")
	}
	slot := h.c.pool().slot("agt_a")
	slot.mu.Lock()
	stuck := slot.stuck
	slot.mu.Unlock()
	if stuck == nil {
		t.Fatal("the slot is not stuck")
	}
	h.c.warmStuckWait = time.Second
	h.c.warmStuckPoll = 5 * time.Millisecond
	done := make(chan error, 1)
	go func() { done <- h.c.waitWarmStuck(context.Background(), "agt_a") }()
	if err := <-done; err != nil {
		t.Fatalf("the wait did not end with the quarantine's release: %v", err)
	}
	telemetry.Current().Flush(time.Second)
	if got := transport.sent(); len(got) != 0 {
		t.Fatalf("the quarantine wait reached the Sentry transport: %+v", got)
	}
	h.c.report("journal write failed; killing harness", errors.New("agent agt_a turn turn_b: journal write failed; killing harness: disk full"))
	telemetry.Current().Flush(time.Second)
	got := transport.sent()
	if len(got) != 1 || got[0].Exception[0].Value != "journal write failed; killing harness" {
		t.Fatalf("a defect reported beside the wait must still reach the transport: %+v", got)
	}
	logMu.Lock()
	defer logMu.Unlock()
	if !strings.Contains(strings.Join(logged, "\n"), "waits up to") {
		t.Fatalf("the local log must keep the delivery waiting for the quarantine: %v", logged)
	}
}
