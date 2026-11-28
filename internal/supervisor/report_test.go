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

	"github.com/coder/websocket"
	"github.com/getsentry/sentry-go"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/telemetry"
)

type reportTransport struct {
	mu     sync.Mutex
	events []*sentry.Event
}

func (r *reportTransport) Flush(time.Duration) bool              { return true }
func (r *reportTransport) FlushWithContext(context.Context) bool { return true }
func (r *reportTransport) Configure(sentry.ClientOptions)        {}
func (r *reportTransport) Close()                                {}
func (r *reportTransport) SendEvent(event *sentry.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, event)
}
func (r *reportTransport) sent() []*sentry.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]*sentry.Event(nil), r.events...)
}

func startReporting(t *testing.T) *reportTransport {
	t.Helper()
	transport := &reportTransport{}
	tel, err := telemetry.Init(telemetry.Config{DSN: "https://public@example.invalid/1", Environment: "test", Release: "v1", TracesSampleRate: 1}, transport)
	if err != nil || tel == nil {
		t.Fatalf("telemetry.Init: %v %v", tel, err)
	}
	t.Cleanup(tel.Close)
	return transport
}

// What the supervisor says went wrong reaches Sentry, once per cause, as the call site's fixed phrase, and still reaches the local log whole; degraded is a warning;
// a failure with a Sentry report of its own (reportLocal) goes to the log only.
func TestReportSendsTheSupervisorsFailuresToSentry(t *testing.T) {
	telemetry.ResetCaptured()
	transport := startReporting(t)
	var logged []string
	c := &Client{OnError: func(err error) { logged = append(logged, err.Error()) }}
	c.report("journal write failed; killing harness", errors.New("agent agt_01M7KH0FE9BS turn turn_01M7KH0FE9XX: journal write failed; killing harness: disk full at /Users/alice/x"))
	c.report("journal write failed; killing harness", errors.New("agent agt_01M7ZZZZZZZZ turn turn_01M7ZZZZZZXX: journal write failed; killing harness: disk full")) // the same cause
	c.degraded("handing the turn to its warm process failed; the turn runs cold", errors.New("agent agt_01M7KH0FE9BS: handing the turn to its warm process: broken pipe; the turn runs cold"))
	c.reportLocal(errors.New("agent agt_01M7KH0FE9BS: refused; the turn runs cold"))
	c.report("anything", nil)
	events := transport.sent()
	if len(events) != 2 {
		t.Fatalf("want 2 events (one per cause), got %d", len(events))
	}
	if events[0].Level != sentry.LevelError || events[0].Tags["area"] != "supervisor" || events[0].Exception[0].Value != "journal write failed; killing harness" {
		t.Fatalf("the journal failure is an error with its fixed phrase: level=%v tags=%v value=%q", events[0].Level, events[0].Tags, events[0].Exception[0].Value)
	}
	if events[1].Level != sentry.LevelWarning {
		t.Fatalf("falling back to cold is a warning, got %v", events[1].Level)
	}
	if len(logged) != 4 || !strings.Contains(logged[0], "alice") {
		t.Fatalf("every failure still reaches the local log, whole (OnError), got %d lines: %v", len(logged), logged)
	}
}

// What a harness wrote (its stderr, in the tail of an error) never goes to Sentry: the event is the call site's phrase, the local log keeps all of it.
func TestReportKeepsAHarnessOwnWordsOutOfSentry(t *testing.T) {
	telemetry.ResetCaptured()
	transport := startReporting(t)
	var logged []string
	c := &Client{OnError: func(err error) { logged = append(logged, err.Error()) }}
	c.degraded("an idle warm process ended by itself", errors.New("agent agt_01M7KH0FE9BS: its idle warm process ended by itself: ERROR user alice@example.com token=hunter2 in /Users/alice/x"))
	c.report("harness failed to start", errors.New("exec: \"claude\": cannot run /home/bob/bin/claude: permission denied"))
	got := transport.sent()
	if len(got) != 2 || got[0].Exception[0].Value != "an idle warm process ended by itself" || got[1].Exception[0].Value != "harness failed to start" {
		t.Fatalf("only the phrase of each call site should go out, got %+v", got)
	}
	if len(logged) != 2 || !strings.Contains(logged[0], "hunter2") || !strings.Contains(logged[1], "permission denied") {
		t.Fatalf("the local log keeps the whole error: %v", logged)
	}
}

// An idle warm process that ended by itself is a warning the first two times within the hour (the system recovers by
// starting a new one on the next turn), an error from the third within the hour (a harness that keeps falling over is a
// failure to triage), and a warning again once the hour has passed. The error carries its own fixed phrase, because every
// cause is sent once a day: under the warning's phrase the escalated level would never go out. ResetCaptured between the
// phases lets each severity be seen despite that once-a-day dedupe; the local log keeps every end.
func TestWarmIdleEndEscalatesOnRepeatsWithinAnHour(t *testing.T) {
	telemetry.ResetCaptured()
	transport := startReporting(t)
	var logged []string
	c := &Client{OnError: func(err error) { logged = append(logged, err.Error()) }}
	base := time.Unix(1700000000, 0)
	clock := base
	c.warmEndClock = func() time.Time { return clock }
	end := func() {
		c.warmEndedByItself("agt_a", errors.New("agent agt_a: its idle warm process ended by itself"))
	}
	want := func(level sentry.Level, phrase string) {
		t.Helper()
		telemetry.Current().Flush(time.Second)
		got := transport.sent()
		if len(got) != 1 || got[0].Level != level || got[0].Exception[0].Value != phrase {
			t.Fatalf("want one %v event %q, got %+v", level, phrase, got)
		}
		transport.mu.Lock()
		transport.events = nil
		transport.mu.Unlock()
	}
	end()
	want(sentry.LevelWarning, "an idle warm process ended by itself") // the first within the hour
	telemetry.ResetCaptured()
	clock = base.Add(time.Minute)
	end()
	want(sentry.LevelWarning, "an idle warm process ended by itself") // the second within the hour
	telemetry.ResetCaptured()
	clock = base.Add(2 * time.Minute)
	end()
	want(sentry.LevelError, "an idle warm process ended by itself repeatedly within an hour") // the third within the hour
	telemetry.ResetCaptured()
	clock = base.Add(3 * time.Minute)
	end()
	want(sentry.LevelError, "an idle warm process ended by itself repeatedly within an hour") // still within the hour
	telemetry.ResetCaptured()
	clock = base.Add(time.Hour + 4*time.Minute)
	end()
	want(sentry.LevelWarning, "an idle warm process ended by itself") // an hour has passed since the last end
	if len(logged) != 5 {
		t.Fatalf("every end still reaches the local log, got %d: %v", len(logged), logged)
	}
}

// The server's classified refusals are the protocol working and are not reported; any other error code is, by its code alone.
func TestServerErrorFramesAreReportedOnlyWhenTheyAreFailures(t *testing.T) {
	telemetry.ResetCaptured()
	transport := startReporting(t)
	var logged int
	c := &Client{OnError: func(error) { logged++ }}
	for _, code := range []string{"stale_generation", "stale_rev", "conflict", "forbidden", "invalid_transition"} {
		c.handleServerError(protocol.Frame{Type: protocol.Error, Code: code, Message: "refused"})
	}
	if got := transport.sent(); len(got) != 0 {
		t.Fatalf("a classified refusal was reported: %+v", got)
	}
	c.handleServerError(protocol.Frame{Type: protocol.Error, Code: "invalid_request", Message: "bad frame from /Users/alice/x"})
	c.handleServerError(protocol.Frame{Type: protocol.Error, Code: "invalid_request", Message: "another"}) // the same code
	got := transport.sent()
	if len(got) != 1 || got[0].Level != sentry.LevelError || got[0].Exception[0].Value != "server error frame: invalid_request" {
		t.Fatalf("an unclassified code is reported once, by its code: %+v", got)
	}
	if logged != 7 {
		t.Fatalf("every error frame stays in the local log, got %d", logged)
	}
}

// An unauthorized refusal of a late frame for an agent this supervisor already stopped is expected: logged only. Any other unauthorized is reported.
func TestServerUnauthorizedForStoppedAgentIsNotReported(t *testing.T) {
	telemetry.ResetCaptured()
	transport := startReporting(t)
	c := &Client{desired: map[string]protocol.DesiredAgent{
		"agt_stopped": {AgentID: "agt_stopped", Desired: "stopped"},
		"agt_active":  {AgentID: "agt_active", Desired: "active"},
	}}
	c.handleServerError(protocol.Frame{Type: protocol.Error, Code: "unauthorized", AgentID: "agt_stopped"})
	if got := transport.sent(); len(got) != 0 {
		t.Fatalf("an expected late-ack refusal was reported: %+v", got)
	}
	c.handleServerError(protocol.Frame{Type: protocol.Error, Code: "unauthorized", AgentID: "agt_active"})
	got := transport.sent()
	if len(got) != 1 || got[0].Exception[0].Value != "server error frame: unauthorized" {
		t.Fatalf("an unauthorized for an active agent must still be reported: %+v", got)
	}
}

// What the supervisor journals or re-sends (a turn frame, an exit, the warm state) and could not send while the server is down is only logged.
func TestUnsentJournaledFramesAreOnlyLogged(t *testing.T) {
	telemetry.ResetCaptured()
	transport := startReporting(t)
	var logged int
	c := &Client{OnError: func(error) { logged++ }}
	c.unsent(errors.New("machine socket disconnected"))
	telemetry.Current().Flush(time.Second)
	if got := transport.sent(); len(got) != 0 || logged != 1 {
		t.Fatalf("an unsent journaled frame must reach the local log only: events=%+v logged=%d", got, logged)
	}
}

// A server that stays unreachable is reported once, and only after the outage has lasted reconnectOutage; a short outage is only logged.
func TestReconnectOutageIsReportedOnlyWhenLong(t *testing.T) {
	journal, err := openJournalForTest(t.Context(), filepath.Join(t.TempDir(), "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	run := func(outage time.Duration, wait time.Duration) []*sentry.Event {
		telemetry.ResetCaptured()
		transport := startReporting(t)
		old := reconnectOutage
		reconnectOutage = outage
		defer func() { reconnectOutage = old }()
		c := NewClient("machine", "key", "http://127.0.0.1:1", journal, adapter.NewFake())
		c.ReconnectDelay = 5 * time.Millisecond
		c.OnError = func(error) {}
		ctx, cancel := context.WithTimeout(t.Context(), wait)
		defer cancel()
		_ = c.Run(ctx)
		telemetry.Current().Flush(time.Second)
		return transport.sent()
	}
	if got := run(time.Hour, 300*time.Millisecond); len(got) != 0 {
		t.Fatalf("a short outage was reported: %+v", got)
	}
	if got := run(50*time.Millisecond, 400*time.Millisecond); len(got) != 1 {
		t.Fatalf("a long outage must be reported once: %+v", got)
	}
}

// An activity frame is not journaled for replay: only logged while there is no connection, reported (by its phrase) when a send on a live connection fails.
func TestUnsentActivityIsReportedOnlyWhileConnected(t *testing.T) {
	telemetry.ResetCaptured()
	transport := startReporting(t)
	var logged int
	c := &Client{OnError: func(error) { logged++ }}
	c.unsentLive("a turn frame could not be sent to the server", errors.New("machine socket disconnected"))
	telemetry.Current().Flush(time.Second)
	if got := transport.sent(); len(got) != 0 || logged != 1 {
		t.Fatalf("a disconnected activity send must be only logged: %+v logged=%d", got, logged)
	}
	c.currentConn = &websocket.Conn{} // a live connection (only its presence matters here)
	c.unsentLive("a turn frame could not be sent to the server", errors.New("write failed"))
	telemetry.Current().Flush(time.Second)
	got := transport.sent()
	if len(got) != 1 || got[0].Exception[0].Value != "a turn frame could not be sent to the server" || logged != 2 {
		t.Fatalf("a failed send on a live connection must be reported: %+v logged=%d", got, logged)
	}
}

// A journal that cannot be read to replay is reported, except when the context is cancelled (a shutdown).
func TestReplayReadFailureIsNotReportedOnShutdown(t *testing.T) {
	telemetry.ResetCaptured()
	transport := startReporting(t)
	c := &Client{OnError: func(error) {}}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	c.replayReadFailed(ctx, context.Canceled)
	telemetry.Current().Flush(time.Second)
	if got := transport.sent(); len(got) != 0 {
		t.Fatalf("a shutdown was reported: %+v", got)
	}
	c.replayReadFailed(t.Context(), errors.New("disk I/O error"))
	telemetry.Current().Flush(time.Second)
	if got := transport.sent(); len(got) != 1 {
		t.Fatalf("a replay read failure must be reported: %+v", got)
	}
}

// While the connection is down every send meets the same error: the local log has it once, with the reconnect interval, and one line
// with the count once the connection is back.
func TestDisconnectedSendsAreLoggedOncePerOutage(t *testing.T) {
	var lines []string
	c := &Client{ReconnectDelay: 5 * time.Second, OnError: func(err error) { lines = append(lines, err.Error()) }}
	for range 40 {
		if err := c.sendCurrent(t.Context(), protocol.Frame{}); !errors.Is(err, errMachineDisconnected) {
			t.Fatalf("send without a connection: %v", err)
		}
		c.unsent(fmt.Errorf("a frame: %w", errMachineDisconnected))
	}
	c.unsent(errors.New("something else"))
	c.logDisconnectedDrops()
	want := []string{
		"a frame: machine socket disconnected; further sends are counted until it is back (reconnecting every 5s)",
		"something else",
		"machine socket reconnected: 40 sends failed while it was disconnected (reconnecting every 5s)",
	}
	if strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Fatalf("log lines:\n%s", strings.Join(lines, "\n"))
	}
	lines = nil
	c.logDisconnectedDrops()
	c.unsent(errMachineDisconnected)
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "machine socket disconnected;") {
		t.Fatalf("a new outage is logged again: %q", lines)
	}
}
