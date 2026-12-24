package server

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/getsentry/sentry-go"
	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
	"github.com/hrubymar10/aimebu/v2/internal/telemetry"
)

func TestMachineHeldWriterDoesNotDelayFrameBehindHeartbeat(t *testing.T) {
	for _, heartbeat := range []string{protocol.Ping, protocol.Pong} {
		t.Run(heartbeat, func(t *testing.T) {
			f := newFixture(t)
			f.seed()
			f.srv.MachinePingInterval = time.Hour
			conn, machine := f.dialReportingInstance(t, "journal-heartbeat-writer-"+heartbeat, true)
			sendCommandReport(t, conn, machine)
			ctx := context.Background()
			if err := f.db.Tx(ctx, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE machine SET last_seen=? WHERE id=?`, "2000-01-01T00:00:00.000000000Z", f.machineID)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			held := make(chan struct{})
			release := make(chan struct{})
			writerDone := make(chan error, 1)
			go func() {
				writerDone <- f.db.Tx(ctx, func(tx *store.Tx) error {
					_, err := tx.Exec(`UPDATE machine SET name=name WHERE id=?`, f.machineID)
					close(held)
					<-release
					return err
				})
			}()
			<-held
			defer func() {
				close(release)
				if err := <-writerDone; err != nil {
					t.Errorf("held writer: %v", err)
				}
			}()
			machine.commandReport.Store(nil)
			writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: heartbeat})
			writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.CommandReport, MachineID: machine.id,
				CommandOpen: []protocol.CommandOpen{{JobID: "job-behind-heartbeat", AgentID: "agt_test", Generation: 0, Pid: 42}}})
			deadline := time.Now().Add(waitGuard)
			for {
				snapshot := machine.commandReport.Load()
				if snapshot != nil && snapshot.ids["job-behind-heartbeat"] {
					return
				}
				if time.Now().After(deadline) {
					dumpGoroutines("a held writer delayed the frame queued behind " + heartbeat)
					t.Fatalf("a held writer delayed the frame queued behind %s within %s (the goroutines are on stderr)", heartbeat, waitGuard)
				}
				time.Sleep(10 * time.Millisecond)
			}
		})
	}
}

func TestMachineSeenIsFlushedFromMemory(t *testing.T) {
	f := newFixture(t)
	f.seed()
	f.srv.MachinePingInterval = 500 * time.Millisecond
	conn, _ := f.dialReportingInstance(t, "journal-seen-flush", true)
	ctx := context.Background()
	old := "2000-01-01T00:00:00.000000000Z"
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE machine SET last_seen=? WHERE id=?`, old, f.machineID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.Pong})
	deadline := time.Now().Add(10 * time.Second)
	for {
		machine, err := f.db.MachineByID(ctx, f.machineID)
		if err != nil {
			t.Fatal(err)
		}
		if machine.LastSeen.String != old {
			seen, err := time.Parse(time.RFC3339Nano, machine.LastSeen.String)
			if err != nil {
				t.Fatalf("flushed last_seen=%q: %v", machine.LastSeen.String, err)
			}
			if time.Since(seen) > time.Minute {
				t.Fatalf("flushed last_seen=%s is stale", seen)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("machine last_seen was not flushed from memory")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A reconnecting supervisor is answering heartbeats while its handshake settles pending spawns:
// a held store write must not keep the read loop from replying to its ping until the writer releases.
func TestMachineReconnectAnswersHeartbeatWhilePendingSpawnsWaitForWriter(t *testing.T) {
	f := newFixture(t)
	f.seed()
	f.srv.MachinePingInterval = time.Hour
	f.dialReportingInstance(t, "journal-reconnect-writer", true)

	handshake := make(chan struct{})
	releaseHandshake := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(releaseHandshake) }) }
	defer release()
	f.srv.machineMu.Lock()
	f.srv.machineHelloAckQueued = func() {
		close(handshake)
		<-releaseHandshake
	}
	f.srv.machineMu.Unlock()

	header := http.Header{}
	header.Set("X-Machine-ID", f.machineID)
	header.Set("Authorization", "Bearer "+f.machineKey)
	conn, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(f.http.URL, "http")+"/api/machine", &websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.Hello, MachineID: f.machineID, JournalID: "journal-reconnect-writer",
		SupportsStopReplay: true, SupportsCommands: true, SupportsContainerCommands: true, SupportsCommandReport: true})
	readCommandFrame(t, conn, func(frame protocol.Frame) bool { return frame.Type == protocol.HelloAck })
	select {
	case <-handshake:
	case <-time.After(waitGuard):
		timedOut(t, "the reconnecting handshake queueing its hello acknowledgement", waitGuard)
	}

	held := make(chan struct{})
	releaseWriter := make(chan struct{})
	writerDone := make(chan error, 1)
	go func() {
		writerDone <- f.db.Tx(context.Background(), func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE machine SET name=name WHERE id=?`, f.machineID)
			close(held)
			<-releaseWriter
			return err
		})
	}()
	<-held
	defer func() {
		close(releaseWriter)
		if err := <-writerDone; err != nil {
			t.Errorf("held writer: %v", err)
		}
	}()

	release()
	writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.Ping})
	for {
		_, raw, err := readWithin(t, conn, "pong for the reconnecting supervisor's ping")
		if err != nil {
			t.Fatalf("a held writer left the reconnecting supervisor's ping unanswered during the handshake: %v", err)
		}
		var frame protocol.Frame
		if err := json.Unmarshal(raw, &frame); err != nil {
			t.Fatal(err)
		}
		if frame.Type == protocol.Pong {
			return
		}
	}
}

// blockMachineSeenTouches makes each last_seen save wait out its bound and fail with the context error until the
// returned func lets saves reach the store again.
func blockMachineSeenTouches(s *Server) func() {
	var blocked atomic.Bool
	blocked.Store(true)
	s.machineSeenTouch = func(ctx context.Context, id string) error {
		if blocked.Load() {
			<-ctx.Done()
			return ctx.Err()
		}
		return s.Store.TouchMachine(ctx, id)
	}
	return func() { blocked.Store(false) }
}

func reportedEvents(transport *captureTransport) []*sentry.Event {
	transport.mu.Lock()
	defer transport.mu.Unlock()
	var out []*sentry.Event
	for _, event := range transport.events {
		if len(event.Exception) > 0 {
			out = append(out, event)
		}
	}
	return out
}

func clearCapturedEvents(transport *captureTransport) {
	transport.mu.Lock()
	transport.events = nil
	transport.mu.Unlock()
}

func waitMachineWarning(t *testing.T, transport *captureTransport, phrase string) *sentry.Event {
	t.Helper()
	deadline := time.Now().Add(waitGuard)
	for {
		telemetry.Current().Flush(time.Second)
		for _, event := range reportedEvents(transport) {
			if event.Exception[0].Value == phrase {
				return event
			}
		}
		if time.Now().After(deadline) {
			dumpGoroutines(fmt.Sprintf("warning %q missing", phrase))
			t.Fatalf("no warning %q arrived within %s (the goroutines are on stderr)", phrase, waitGuard)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A last_seen save that runs past its bound is expected under load: it is logged locally and not reported to Sentry, and
// once saves work again the activity is persisted. Not parallel: telemetry is process-wide.
func TestMachineSeenFlushDeadlineIsOnlyLogged(t *testing.T) {
	telemetry.ResetCaptured()
	transport := &captureTransport{}
	tel, err := telemetry.Init(telemetry.Config{DSN: "https://public@example.invalid/1", Environment: "test", Release: "v1", TracesSampleRate: 1}, transport)
	if err != nil || tel == nil {
		t.Fatalf("telemetry.Init: %v %v", tel, err)
	}
	t.Cleanup(tel.Close)
	t.Cleanup(telemetry.ResetCaptured)

	f := newFixture(t)
	f.seed()
	f.srv.machineSeenFlushTimeout, f.srv.machineSeenStaleThreshold = 50*time.Millisecond, time.Hour
	f.srv.MachinePingInterval = 20 * time.Millisecond
	unblockTouch := blockMachineSeenTouches(f.srv)
	old := "2000-01-01T00:00:00.000000000Z"
	if err := f.db.Tx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE machine SET last_seen=? WHERE id=?`, old, f.machineID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	conn, machine := f.dialReportingInstance(t, "journal-seen-deadline", true)
	writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.Pong})
	deadline := time.Now().Add(waitGuard)
	for machine.lastSeenFlushFailures.Load() < 2 {
		if time.Now().After(deadline) {
			dumpGoroutines("the flusher attempts")
			t.Fatalf("the flusher made %d failed attempts within %s, want at least 2 while saves time out (the goroutines are on stderr)", machine.lastSeenFlushFailures.Load(), waitGuard)
		}
		time.Sleep(5 * time.Millisecond)
	}
	telemetry.Current().Flush(time.Second)
	if got := reportedEvents(transport); len(got) != 0 {
		t.Fatalf("a deadline-exceeded liveness save reached Sentry: %+v", got)
	}
	unblockTouch()
	waitFor(t, func() bool {
		stored, err := f.db.MachineByID(context.Background(), f.machineID)
		return err == nil && stored.LastSeen.String != old
	})
}

// A last_seen that stays unsaved past the threshold is reported once for the episode, not on every failed attempt and
// not merely because of the once-a-day deduplication: clearing that dedupe shows no second event until the episode is
// reset, and after the reset a sustained failure reports again. Not parallel: telemetry is process-wide.
func TestMachineSeenStaleEscalatesOncePerEpisode(t *testing.T) {
	telemetry.ResetCaptured()
	transport := &captureTransport{}
	tel, err := telemetry.Init(telemetry.Config{DSN: "https://public@example.invalid/1", Environment: "test", Release: "v1", TracesSampleRate: 1}, transport)
	if err != nil || tel == nil {
		t.Fatalf("telemetry.Init: %v %v", tel, err)
	}
	t.Cleanup(tel.Close)
	t.Cleanup(telemetry.ResetCaptured)

	f := newFixture(t)
	f.seed()
	f.srv.machineSeenFlushTimeout, f.srv.machineSeenStaleThreshold = 50*time.Millisecond, 80*time.Millisecond
	f.srv.MachinePingInterval = 20 * time.Millisecond
	blockMachineSeenTouches(f.srv)
	old := "2000-01-01T00:00:00.000000000Z"
	if err := f.db.Tx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE machine SET last_seen=? WHERE id=?`, old, f.machineID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	conn, machine := f.dialReportingInstance(t, "journal-seen-stale", true)
	writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.Pong})
	const phrase = "the machine's last-seen time has not been saved for minutes"
	first := waitMachineWarning(t, transport, phrase)
	if first.Level != sentry.LevelWarning || first.Tags["area"] != "machine" {
		t.Fatalf("the liveness escalation is a machine warning: level=%v tags=%v", first.Level, first.Tags)
	}
	// More failed attempts within the episode must not report again, even with the daily dedupe cleared.
	clearCapturedEvents(transport)
	telemetry.ResetCaptured()
	failures := machine.lastSeenFlushFailures.Load()
	deadline := time.Now().Add(waitGuard)
	for machine.lastSeenFlushFailures.Load() < failures+2 {
		if time.Now().After(deadline) {
			dumpGoroutines("the flusher attempts")
			t.Fatalf("the flusher made %d failed attempts within %s, want at least %d (the goroutines are on stderr)", machine.lastSeenFlushFailures.Load(), waitGuard, failures+2)
		}
		time.Sleep(5 * time.Millisecond)
	}
	telemetry.Current().Flush(time.Second)
	if got := reportedEvents(transport); len(got) != 0 {
		t.Fatalf("a second warning went out within the same episode: %+v", got)
	}
	// Ending the episode lets a sustained failure report once more.
	clearCapturedEvents(transport)
	telemetry.ResetCaptured()
	machine.noteSeenFlushed()
	second := waitMachineWarning(t, transport, phrase)
	if second.Level != sentry.LevelWarning {
		t.Fatalf("the escalated warning level is %v, want warning", second.Level)
	}
}
