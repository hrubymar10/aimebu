package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/telemetry"
)

func TestHandledHTTP500LogsAndReportsTheScrubbedErrorChain(t *testing.T) {
	transport := &captureTransport{}
	if _, err := telemetry.Init(telemetry.Config{DSN: "https://public@example.invalid/1", Environment: "test", TracesSampleRate: 1}, transport); err != nil {
		t.Fatal(err)
	}
	defer telemetry.Current().Close()
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	root := errors.New("database token=verysecret failed")
	handler := http.NewServeMux()
	handler.HandleFunc("POST /api/rooms/{room}/agents", func(w http.ResponseWriter, _ *http.Request) {
		fail(w, fmt.Errorf("spawn agent: %w", root))
	})
	response := httptest.NewRecorder()
	telemetry.Middleware(handler).ServeHTTP(response, httptest.NewRequest("POST", "/api/rooms/room1/agents", nil))
	if response.Code != 500 {
		t.Fatalf("status = %d", response.Code)
	}
	if text := logged.String(); !strings.Contains(text, "spawn agent:") || !strings.Contains(text, "database token=[redacted] failed") || strings.Contains(text, "verysecret") {
		t.Fatalf("server log lost cause or leaked token: %q", text)
	}
	telemetry.Current().Flush(time.Second)
	var captured, generic bool
	transport.mu.Lock()
	for _, event := range transport.events {
		if strings.HasPrefix(event.Message, "HTTP 500") {
			generic = true
		}
		for _, exception := range event.Exception {
			if strings.Contains(exception.Value, "spawn agent") && strings.Contains(exception.Value, "database token=[redacted] failed") {
				captured = true
			}
			if strings.Contains(exception.Value, "verysecret") {
				t.Errorf("Sentry leaked token: %q", exception.Value)
			}
		}
	}
	transport.mu.Unlock()
	if !captured || generic {
		t.Fatalf("underlying error captured=%t generic report=%t", captured, generic)
	}
}

func TestFailDistinguishesClientAndServerCancellation(t *testing.T) {
	transport := &captureTransport{}
	if _, err := telemetry.Init(telemetry.Config{DSN: "https://public@example.invalid/1", Environment: "test", TracesSampleRate: 1}, transport); err != nil {
		t.Fatal(err)
	}
	defer telemetry.Current().Close()
	handler := telemetry.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fail(w, fmt.Errorf("rooms lookup: %w", context.Canceled))
	}))
	clientCtx, cancel := context.WithCancel(context.Background())
	cancel()
	client := httptest.NewRecorder()
	handler.ServeHTTP(client, httptest.NewRequest("GET", "/api/rooms", nil).WithContext(clientCtx))
	if client.Code != 499 {
		t.Fatalf("cancelled client status = %d", client.Code)
	}
	server := httptest.NewRecorder()
	handler.ServeHTTP(server, httptest.NewRequest("GET", "/api/rooms", nil))
	if server.Code != 500 {
		t.Fatalf("server cancellation status = %d", server.Code)
	}
	telemetry.Current().Flush(time.Second)
	transport.mu.Lock()
	defer transport.mu.Unlock()
	var exceptions, generic int
	for _, event := range transport.events {
		if len(event.Exception) > 0 {
			exceptions++
		}
		if strings.HasPrefix(event.Message, "HTTP 500") {
			generic++
		}
	}
	if exceptions != 1 || generic != 0 {
		t.Fatalf("cancellation reports: exceptions=%d generic=%d", exceptions, generic)
	}
}

// The 503 the server answers while it is in maintenance, and the one an agent tool gets while the local supervisor's connection is missing
// inside the bounded restart or start-up window (a connection registered within the window, one whose connection ended within it, a deliberate
// restart within it, or a supervisor configured but not yet connected), are the restart notice the agent's toolbox already serves
// (internal/agenttools): not defects, so the telemetry middleware keeps the generic report to itself. A supervisor missing longer than the
// window — an outage, including one with a restart still pending whose replacement never connected — and a genuine 503 from another machine
// are still reported.
func TestMaintenanceAndRestartWindow503AreNotReported(t *testing.T) {
	transport := &captureTransport{}
	if _, err := telemetry.Init(telemetry.Config{DSN: "https://public@example.invalid/1", Environment: "test", TracesSampleRate: 1}, transport); err != nil {
		t.Fatal(err)
	}
	defer telemetry.Current().Close()

	maintenance := &Server{}
	maintenance.maintenance.Store(true)
	chain := telemetry.Middleware(maintenance.maintenanceMiddleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("a write in maintenance reached the routes")
	})))
	response := httptest.NewRecorder()
	chain.ServeHTTP(response, httptest.NewRequest("POST", "/api/agent/commands", nil))
	if response.Code != 503 {
		t.Fatalf("maintenance status = %d", response.Code)
	}

	s := &Server{}
	s.LocalSupervisorID = "machine-local"
	now := time.Now()
	answer := func(w http.ResponseWriter, machineID string) {
		s.machineUnavailable(w, machineID, ErrMachineUnavailable, "machine unavailable")
	}
	// Start-up: configured, no connection yet.
	s.localSupervisorConfiguredAt.Store(now.Add(-time.Minute).Unix())
	startup := telemetry.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { answer(w, "machine-local") }))
	response = httptest.NewRecorder()
	startup.ServeHTTP(response, httptest.NewRequest("POST", "/api/agent/commands", nil))
	if response.Code != 503 {
		t.Fatalf("start-up status = %d", response.Code)
	}
	// Reconnect: the supervisor's connection was registered within the window; a pending restart is judged by the same timestamps, so a
	// pending flag whose replacement never connects does not keep the window open by itself.
	s.localSupervisorConfiguredAt.Store(now.Add(-time.Hour).Unix())
	s.localSupervisorLastSeen.Store(now.Add(-time.Minute).Unix())
	s.localSupervisorPending.Store(true)
	reconnect := telemetry.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { answer(w, "machine-local") }))
	response = httptest.NewRecorder()
	reconnect.ServeHTTP(response, httptest.NewRequest("POST", "/api/agent/commands", nil))
	if response.Code != 503 {
		t.Fatalf("reconnect status = %d", response.Code)
	}
	// The outage and the genuine remote 503 each get their own route, so their generic reports are told apart.
	reported := http.NewServeMux()
	reported.HandleFunc("POST /api/agent/outage", func(w http.ResponseWriter, _ *http.Request) { answer(w, "machine-local") })
	reported.HandleFunc("POST /api/agent/remote", func(w http.ResponseWriter, _ *http.Request) { answer(w, "machine-remote") })
	reported.HandleFunc("POST /api/agent/restart", func(w http.ResponseWriter, _ *http.Request) { answer(w, "machine-local") })
	reported.HandleFunc("POST /api/agent/restart-expired", func(w http.ResponseWriter, _ *http.Request) { answer(w, "machine-local") })
	reported.HandleFunc("POST /api/agent/stale-restart", func(w http.ResponseWriter, _ *http.Request) { answer(w, "machine-local") })
	// Local outage: the supervisor has been gone longer than the window, even with a restart still pending (a replacement that never
	// connected); the pending flag must not mask an outage past the bound.
	s.localSupervisorLastSeen.Store(now.Add(-15 * time.Minute).Unix())
	s.localSupervisorPending.Store(true)
	// Deliberate restart of a long-lived connection: the restart time opens its own window, so its 503 is the restart notice even though the
	// registration is an hour past.
	s.localSupervisorLastSeen.Store(now.Add(-time.Hour).Unix())
	s.localSupervisorRestartAt.Store(now.Add(-time.Minute).Unix())
	response = httptest.NewRecorder()
	telemetry.Middleware(reported).ServeHTTP(response, httptest.NewRequest("POST", "/api/agent/restart", nil))
	if response.Code != 503 {
		t.Fatalf("/api/agent/restart status = %d", response.Code)
	}
	// Expired restart window: the same restart, but the replacement never connected and the window has run out; the 503 is reported again.
	s.localSupervisorRestartAt.Store(now.Add(-15 * time.Minute).Unix())
	// The unmarked 503s above are counted as zero by asserting the routes they would have used are absent from the transport.
	unmarked := []string{"POST /api/agent/commands"}
	for _, path := range []string{"/api/agent/outage", "/api/agent/remote", "/api/agent/restart-expired"} {
		response = httptest.NewRecorder()
		telemetry.Middleware(reported).ServeHTTP(response, httptest.NewRequest("POST", path, nil))
		if response.Code != 503 {
			t.Fatalf("%s status = %d", path, response.Code)
		}
	}
	// A stale restart followed by a fresh gap: the restart ran 15 minutes ago, the supervisor then reconnected and its (new) connection
	// dropped one minute ago. The gap's own timestamps are newer than the restart's, so the latest one opens the window and the gap's 503
	// is the restart notice, not an outage the stale restart would have written off.
	s.localSupervisorLastSeen.Store(now.Add(-time.Minute).Unix())
	response = httptest.NewRecorder()
	telemetry.Middleware(reported).ServeHTTP(response, httptest.NewRequest("POST", "/api/agent/stale-restart", nil))
	if response.Code != 503 {
		t.Fatalf("/api/agent/stale-restart status = %d", response.Code)
	}

	telemetry.Current().Flush(time.Second)
	transport.mu.Lock()
	defer transport.mu.Unlock()
	var outageReported, remoteReported, restartReported, restartExpiredReported, staleRestartReported, unmarkedReported int
	for _, event := range transport.events {
		switch {
		case strings.HasPrefix(event.Message, "HTTP 503 POST /api/agent/outage"):
			outageReported++
		case strings.HasPrefix(event.Message, "HTTP 503 POST /api/agent/remote"):
			remoteReported++
		case strings.HasPrefix(event.Message, "HTTP 503 POST /api/agent/restart-expired"):
			restartExpiredReported++
		case strings.HasPrefix(event.Message, "HTTP 503 POST /api/agent/stale-restart"):
			staleRestartReported++
		case strings.HasPrefix(event.Message, "HTTP 503 POST /api/agent/restart"):
			restartReported++
		default:
			for _, path := range unmarked {
				if strings.HasPrefix(event.Message, "HTTP 503 "+path) {
					unmarkedReported++
				}
			}
		}
	}
	// Every marked 503 above went through POST /api/agent/commands: a report naming commands is an unmarked 503 reaching Sentry, a report
	// naming /restart is the within-window restart reported (the regression a long-lived connection hit), a report naming /restart-expired
	// is the expired restart window reported again, and a report naming /stale-restart is a fresh gap judged by the stale restart instead of
	// its own newer timestamps.
	if outageReported != 1 || remoteReported != 1 || restartReported != 0 || restartExpiredReported != 1 || staleRestartReported != 0 || unmarkedReported != 0 {
		t.Fatalf("outage reports=%d, genuine remote reports=%d, within-window restart reports=%d, expired-restart reports=%d, stale-restart fresh-gap reports=%d, unmarked restart-window reports=%d", outageReported, remoteReported, restartReported, restartExpiredReported, staleRestartReported, unmarkedReported)
	}
}

// A long-lived local supervisor connection (registered an hour past) whose connection ends: the disconnect itself is the start of the
// missing-connection window, so the gap's 503s before a replacement connects are the restart notice, not an outage; past the window the
// supervisor is genuinely gone and the 503 is reported again.
func TestLongLivedSupervisorDisconnectOpensTheRestartWindow(t *testing.T) {
	transport := &captureTransport{}
	if _, err := telemetry.Init(telemetry.Config{DSN: "https://public@example.invalid/1", Environment: "test", TracesSampleRate: 1}, transport); err != nil {
		t.Fatal(err)
	}
	defer telemetry.Current().Close()

	f := newFixture(t)
	f.srv.SetLocalSupervisorID(f.machineID)
	// The server and its connection have been up for an hour: neither the configuration nor the registration is recent.
	hourAgo := time.Now().Add(-time.Hour).Unix()
	f.srv.localSupervisorConfiguredAt.Store(hourAgo)
	f.srv.localSupervisorLastSeen.Store(hourAgo)

	header := http.Header{}
	header.Set("X-Machine-ID", f.machineID)
	header.Set("Authorization", "Bearer "+f.machineKey)
	conn, _, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(f.http.URL, "http")+"/api/machine", &websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), waitGuard)
	hello, _ := json.Marshal(protocol.Frame{V: protocol.Version, Type: protocol.Hello, MachineID: f.machineID, JournalID: "journal-drop",
		SupervisorVersion: f.srv.Version, SupervisorEnvironment: f.srv.LocalSupervisorEnvironment})
	if err := conn.Write(ctx, websocket.MessageText, hello); err != nil {
		t.Fatal(err)
	}
	_, raw, err := readWithin(t, conn, "hello acknowledgement")
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	var ack protocol.Frame
	if err := json.Unmarshal(raw, &ack); err != nil || ack.Type != protocol.HelloAck {
		t.Fatalf("hello acknowledgement = %+v, %v", ack, err)
	}
	// The registration refreshed the timestamp; put the long-lived state back, so only the disconnect can open the window.
	f.srv.localSupervisorLastSeen.Store(hourAgo)
	conn.Close(websocket.StatusNormalClosure, "")
	deadline := time.Now().Add(waitGuard)
	for {
		if seen := f.srv.localSupervisorLastSeen.Load(); seen != hourAgo && time.Since(time.Unix(seen, 0)) < localSupervisorRestartWindow {
			break
		}
		if time.Now().After(deadline) {
			dumpGoroutines("the disconnect did not open the restart window")
			t.Fatalf("the disconnect did not open the restart window within %s (the goroutines are on stderr): lastSeen=%d", waitGuard, f.srv.localSupervisorLastSeen.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}
	answer := func(w http.ResponseWriter) {
		f.srv.machineUnavailable(w, f.machineID, ErrMachineUnavailable, "machine unavailable")
	}
	// A ServeMux names the route pattern in the report's message, so the two cases are told apart (an unrouted handler hides the route).
	dropped := http.NewServeMux()
	dropped.HandleFunc("POST /api/agent/drop", func(w http.ResponseWriter, _ *http.Request) { answer(w) })
	dropped.HandleFunc("POST /api/agent/drop-expired", func(w http.ResponseWriter, _ *http.Request) { answer(w) })
	wrapped := telemetry.Middleware(dropped)
	response := httptest.NewRecorder()
	wrapped.ServeHTTP(response, httptest.NewRequest("POST", "/api/agent/drop", nil))
	if response.Code != 503 {
		t.Fatalf("dropped status = %d", response.Code)
	}
	// Past the window the supervisor is genuinely gone and the 503 is reported again.
	f.srv.localSupervisorLastSeen.Store(time.Now().Add(-15 * time.Minute).Unix())
	response = httptest.NewRecorder()
	wrapped.ServeHTTP(response, httptest.NewRequest("POST", "/api/agent/drop-expired", nil))
	if response.Code != 503 {
		t.Fatalf("drop-expired status = %d", response.Code)
	}
	telemetry.Current().Flush(time.Second)
	transport.mu.Lock()
	defer transport.mu.Unlock()
	var droppedReported, expiredReported int
	for _, event := range transport.events {
		switch {
		case strings.HasPrefix(event.Message, "HTTP 503 POST /api/agent/drop-expired"):
			expiredReported++
		case strings.HasPrefix(event.Message, "HTTP 503 POST /api/agent/drop"):
			droppedReported++
		}
	}
	if droppedReported != 0 || expiredReported != 1 {
		t.Fatalf("disconnect-window reports=%d, expired-disconnect reports=%d", droppedReported, expiredReported)
	}
}
