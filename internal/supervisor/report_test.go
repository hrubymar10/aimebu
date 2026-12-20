package supervisor

import (
	"context"
	"errors"
	"fmt"
	"os"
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
	"github.com/hrubymar10/aimebu/v2/internal/testenv"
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
	c.report("harness failed to start: unknown", errors.New("exec: \"claude\": cannot run /home/bob/bin/claude: permission denied"))
	got := transport.sent()
	if len(got) != 2 || got[0].Exception[0].Value != "an idle warm process ended by itself" || got[1].Exception[0].Value != "harness failed to start: unknown" {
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

// A failed start of a containerized harness whose Docker daemon is not running is an environment condition, not a
// defect: the single start-failure handler checks the daemon once (only for a Docker launcher, only on a failed
// start) and marks the error, and the reporting choke point sends nothing for it, while the local log keeps the
// whole error. The same failure is reported when the daemon answers. A probe that cannot be asked (it hangs past
// its short limit, or it fails for another reason) leaves the failure reported as before, and a non-Docker launcher
// is never probed at all. The table runs every harness's Docker launcher kind, plus a containerized launcher known
// by its launcher row rather than the harness row.
func TestStartFailureDaemonCheckAcrossLauncherKinds(t *testing.T) {
	rows := []struct {
		name              string
		tool              string
		variant           string
		launcherID        string
		launcherContainer bool   // the Containerized of the launcher row, when launcherID names one
		dockerScript      string // the fake `docker` the probe meets
		wantReported      bool
		wantProbed        bool
	}{
		// every Docker launcher kind, daemon down: not reported
		{"claude docker, daemon down", "claude", "docker", "", false, "down", false, true},
		{"codex docker, daemon down", "codex", "docker", "", false, "down", false, true},
		{"pi docker, daemon down", "pi", "docker", "", false, "down", false, true},
		{"opencode docker, daemon down", "opencode", "docker", "", false, "down", false, true},
		{"vibe docker, daemon down", "vibe", "docker", "", false, "down", false, true},
		// every Docker launcher kind, daemon up: reported as before
		{"claude docker, daemon up", "claude", "docker", "", false, "up", true, true},
		{"codex docker, daemon up", "codex", "docker", "", false, "up", true, true},
		{"pi docker, daemon up", "pi", "docker", "", false, "up", true, true},
		{"opencode docker, daemon up", "opencode", "docker", "", false, "up", true, true},
		{"vibe docker, daemon up", "vibe", "docker", "", false, "up", true, true},
		// a containerized launcher known by its launcher row, daemon down: not reported
		{"launcher row, daemon down", "claude", "", "l1", true, "down", false, true},
		// a non-Docker launcher is never probed: the fake docker never runs, and a daemon it would call down
		// must not silence the report. The launcher row decides over the variant: this row is native although the
		// harness's variant says docker (a launcher can be native under any name).
		{"claude native, never probed", "claude", "native", "", false, "marker-down", true, false},
		{"docker variant, native launcher row", "claude", "docker", "l-native", false, "marker-down", true, false},
		// a probe that hangs past its short limit does not stall the handler: the failure is reported as before
		{"pi docker, probe hangs", "pi", "docker", "", false, "hang", true, true},
		// a probe that fails for another reason says nothing about the daemon: reported as before
		{"pi docker, probe fails otherwise", "pi", "docker", "", false, "other", true, true},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			journal, err := openJournalForTest(context.Background(), filepath.Join(t.TempDir(), "journal.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			journal.Close() // the exit cannot be recorded, so the failure returns before any frame would be written to a connection
			telemetry.ResetCaptured()
			transport := startReporting(t)
			var logged []string
			client := NewClient("machine", "key", "http://127.0.0.1:1", journal, adapter.NewFake())
			client.OnError = func(err error) { logged = append(logged, err.Error()) }
			if row.launcherID != "" {
				client.Launchers = []protocol.LauncherRow{{LauncherDefinition: protocol.LauncherDefinition{ID: row.launcherID, Containerized: row.launcherContainer}, Available: true}}
			}
			probeDir := fakeDockerOnPath(t, row.dockerScript)
			began := time.Now()
			delivery := protocol.Delivery{AgentID: "agt_x", Generation: 1, TurnID: "turn_x",
				Agent: adapter.AgentSpec{ID: "agt_x", Tool: row.tool, Variant: row.variant, LauncherID: row.launcherID}}
			err = client.reportStartFailure(context.Background(), nil, delivery, errors.New("exec: \"claude\": cannot run the harness: broken launcher"))
			if err == nil {
				t.Fatal("the exit was recorded in a closed journal")
			}
			if elapsed := time.Since(began); elapsed > 5*time.Second {
				t.Fatalf("the failure handler was stalled by the daemon probe for %s", elapsed)
			}
			telemetry.Current().Flush(time.Second)
			got := transport.sent()
			if row.wantReported {
				if len(got) != 1 || got[0].Exception[0].Value != "harness failed to start: unknown" ||
					got[0].Tags["cause_category"] != "unknown" {
					t.Fatalf("the start failure must be reported once, by its category-qualified phrase with its tag: %+v", got)
				}
			} else if len(got) != 0 {
				t.Fatalf("a start failure with the daemon down must not be reported: %+v", got)
			}
			if len(logged) != 1 || !strings.Contains(logged[0], "broken launcher") {
				t.Fatalf("the whole failure stays in the local log: %v", logged)
			}
			if !row.wantProbed {
				if _, err := os.Stat(filepath.Join(probeDir, "probed")); err == nil {
					t.Fatal("a non-Docker launcher's start failure must not be probed")
				}
			}
		})
	}
}

// fakeDockerOnPath writes a `docker` executable answering as script says and puts its directory first on PATH, so
// the daemon probe the start-failure handler runs meets it. The marker script also writes a `probed` file beside
// itself, so a test can tell the probe ran.
func fakeDockerOnPath(t *testing.T, script string) string {
	t.Helper()
	dir := t.TempDir()
	body := "#!/bin/sh\n"
	switch script {
	case "down":
		body += "echo 'Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running?' >&2\nexit 1\n"
	case "up":
		body += "echo 27.3.1\nexit 0\n"
	case "hang":
		// Hang inside the shell process itself: a `sleep` child would keep the stdout pipe open after the kill,
		// and the probe's wait for the pipe's end would outlast the limit for a reason the real Docker CLI never
		// causes (it holds the pipe itself).
		body += "while :; do :; done\n"
	case "other":
		body += "echo 'some unrelated docker CLI failure' >&2\nexit 1\n"
	case "marker-down":
		body += "touch " + filepath.Join(dir, "probed") + "\necho 'Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running?' >&2\nexit 1\n"
	default:
		t.Fatalf("unknown fake docker script %q", script)
	}
	if err := testenv.WriteExecutable(filepath.Join(dir, "docker"), []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return dir
}

// The server's classified refusals are the protocol working and are not reported; any other error code is, by its code alone.
func TestServerErrorFramesAreReportedOnlyWhenTheyAreFailures(t *testing.T) {
	telemetry.ResetCaptured()
	transport := startReporting(t)
	var logged int
	c := &Client{OnError: func(error) { logged++ }}
	for _, code := range []string{"stale_generation", "stale_rev", "conflict", "forbidden", "invalid_transition", "worktree_gone"} {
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
	if logged != 8 {
		t.Fatalf("every error frame stays in the local log, got %d", logged)
	}
}

// A worktree_gone error frame is a classified refusal: the local log keeps it, Sentry gets nothing.
func TestWorktreeGoneErrorFrameIsQuiet(t *testing.T) {
	telemetry.ResetCaptured()
	transport := startReporting(t)
	var logged int
	c := &Client{OnError: func(error) { logged++ }}
	c.handleServerError(protocol.Frame{Type: protocol.Error, Code: "worktree_gone", Message: "the room's worktree was removed /Users/alice/removed"})
	if got := transport.sent(); len(got) != 0 {
		t.Fatalf("a classified worktree_gone refusal was reported: %+v", got)
	}
	if logged != 1 {
		t.Fatalf("the refusal must stay in the local log, got %d", logged)
	}
}

// A known shape of the server's unclassified failures narrows the fixed cause class, so unrelated server failures stop sharing one
// Sentry issue; a message that matches no shape reports under the code alone.
func TestServerErrorFrameCauseClasses(t *testing.T) {
	telemetry.ResetCaptured()
	transport := startReporting(t)
	c := &Client{}
	c.handleServerError(protocol.Frame{Type: protocol.Error, Code: "invalid_request", Message: "agent frame spawn_result failed: database disk image is malformed (11)"})
	c.handleServerError(protocol.Frame{Type: protocol.Error, Code: "invalid_request", Message: "agent frame activity failed: database is locked (5)"})
	telemetry.Current().Flush(time.Second)
	if got := transport.sent(); len(got) != 1 || got[0].Exception[0].Value != "server error frame: invalid_request: database" {
		t.Fatalf("the store shapes of one code must share the database class: %+v", got)
	}
	telemetry.ResetCaptured()
	transport = startReporting(t)
	c = &Client{}
	c.handleServerError(protocol.Frame{Type: protocol.Error, Code: "invalid_request", Message: "agent frame answer failed: something no shape names"})
	telemetry.Current().Flush(time.Second)
	if got := transport.sent(); len(got) != 1 || got[0].Exception[0].Value != "server error frame: invalid_request" {
		t.Fatalf("an unknown message reports under the code alone: %+v", got)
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
// The waits are on signals, not on a fixed wall-clock budget: Run is left reconnecting in a goroutine while the test waits for the failure
// counter (OnError counts every failed attempt, reportLocal runs on each) to pass reconnectPersistent — proof that enough attempts happened —
// and, for the long case, for the report itself to arrive, with a generous cap so a starved scheduler cannot turn the assertion into a flake
// (a fixed 400 ms budget was raced out by the -race suite: with fewer than reconnectPersistent attempts inside it, nothing is reported and the
// test failed at about 1 run in 60 on the integration tip). The goroutine is stopped by cancelling the context and joined before anything it
// uses is closed.
func TestReconnectOutageIsReportedOnlyWhenLong(t *testing.T) {
	journal, err := openJournalForTest(t.Context(), filepath.Join(t.TempDir(), "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	run := func(outage time.Duration, attempts int, want []*sentry.Event) []*sentry.Event {
		t.Helper()
		telemetry.ResetCaptured()
		transport := startReporting(t)
		old := reconnectOutage
		reconnectOutage = outage
		defer func() { reconnectOutage = old }()
		c := NewClient("machine", "key", "http://127.0.0.1:1", journal, adapter.NewFake())
		c.ReconnectDelay = 5 * time.Millisecond
		var failures int
		done := make(chan struct{})
		c.OnError = func(error) {
			failures++
			if failures == attempts {
				close(done)
			}
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		finished := make(chan struct{})
		go func() {
			defer close(finished)
			_ = c.Run(ctx)
		}()
		// The short case stops once enough attempts have failed (the outage is an hour, so nothing can be reported):
		// the assertion then has its evidence. The long case stops once the report has arrived: the condition
		// (reconnectPersistent failures and an outage past reconnectOutage) is met within a few attempts, so the event
		// arrives deterministically; the cap only bounds a wedged run, and a wedged run fails the test.
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			cancel()
			<-finished
			t.Fatalf("the reconnect loop stopped after %d failures, wanted %d", failures, attempts)
		}
		if want != nil {
			deadline := time.After(30 * time.Second)
			for {
				if got := transport.sent(); len(got) >= len(want) {
					break
				}
				select {
				case <-deadline:
					cancel()
					<-finished
					t.Fatalf("the outage report did not arrive within the cap; the local log saw %d failed attempts", failures)
				case <-time.After(time.Millisecond):
				}
			}
		}
		cancel()
		<-finished
		telemetry.Current().Flush(time.Second)
		return transport.sent()
	}
	if got := run(time.Hour, reconnectPersistent+1, nil); len(got) != 0 {
		t.Fatalf("a short outage was reported: %+v", got)
	}
	if got := run(50*time.Millisecond, reconnectPersistent+1, []*sentry.Event{{}}); len(got) != 1 {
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
