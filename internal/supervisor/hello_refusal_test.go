package supervisor

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
)

// A hello the server refuses with an Error frame comes back as
// helloRefusalError carrying the code and the message (which names
// AIMEBU_FORCE_ENABLE_REMOTE_MACHINES), not a bare "expected hello_ack".
func TestRunOnceReportsTheHelloRefusal(t *testing.T) {
	journal, err := openJournalForTest(t.Context(), filepath.Join(t.TempDir(), "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		if _, err := readFrame(r.Context(), conn); err != nil {
			return
		}
		refusal, _ := json.Marshal(protocol.Frame{V: protocol.Version, Type: protocol.Error,
			Code: "remote_machines_disabled", Message: "remote machines are disabled in v2.0; set AIMEBU_FORCE_ENABLE_REMOTE_MACHINES=1"})
		if err := conn.Write(r.Context(), websocket.MessageText, refusal); err != nil {
			return
		}
		_ = conn.Close(websocket.StatusPolicyViolation, "remote machines disabled")
	}))
	defer server.Close()
	client := NewClient("machine", "key", server.URL, journal, adapter.NewFake())
	err = client.RunOnce(t.Context())
	var refusal helloRefusalError
	if !errors.As(err, &refusal) {
		t.Fatalf("refused hello error = %v (want helloRefusalError)", err)
	}
	if refusal.code != "remote_machines_disabled" || !strings.Contains(refusal.message, "AIMEBU_FORCE_ENABLE_REMOTE_MACHINES") {
		t.Fatalf("refusal = %q %q", refusal.code, refusal.message)
	}
}

// The backoff after a refused hello doubles from 1 s to the 60 s cap.
func TestHelloRefusalBackoffSchedule(t *testing.T) {
	for attempt, want := range map[int]time.Duration{0: time.Second, 1: 2 * time.Second, 2: 4 * time.Second, 3: 8 * time.Second, 5: 32 * time.Second, 6: 60 * time.Second, 20: 60 * time.Second} {
		if got := helloRefusalBackoff(attempt); got != want {
			t.Fatalf("helloRefusalBackoff(%d) = %v, want %v", attempt, got, want)
		}
	}
}

// The run loop sleeps the backoff (through the injected sleep, not real time)
// after a refusal, and resets it once a hello is admitted.
func TestRunLoopBacksOffAfterARefusal(t *testing.T) {
	journal, err := openJournalForTest(t.Context(), filepath.Join(t.TempDir(), "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	var attempts atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) > 3 {
			// After three refusals, admit the hello: the count must reset.
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer conn.CloseNow()
			if _, err := readFrame(r.Context(), conn); err != nil {
				return
			}
			ack, _ := json.Marshal(protocol.Frame{V: protocol.Version, Type: protocol.HelloAck})
			_ = conn.Write(r.Context(), websocket.MessageText, ack)
			select {} // the client stays until its context ends
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		if _, err := readFrame(r.Context(), conn); err != nil {
			return
		}
		refusal, _ := json.Marshal(protocol.Frame{V: protocol.Version, Type: protocol.Error,
			Code: "remote_machines_disabled", Message: "disabled"})
		_ = conn.Write(r.Context(), websocket.MessageText, refusal)
		_ = conn.Close(websocket.StatusPolicyViolation, "remote machines disabled")
	}))
	defer server.Close()
	waits := make(chan time.Duration, 8)
	previousSleep := helloRefusalSleep
	helloRefusalSleep = func(ctx context.Context, d time.Duration) error {
		waits <- d
		return ctx.Err()
	}
	t.Cleanup(func() { helloRefusalSleep = previousSleep })
	client := NewClient("machine", "key", server.URL, journal, adapter.NewFake())
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- client.Run(ctx) }()
	for _, want := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second} {
		select {
		case got := <-waits:
			if got != want {
				t.Fatalf("backoff wait = %v, want %v", got, want)
			}
		case <-time.After(waitGuard):
			t.Fatalf("no backoff wait for %v", want)
		}
	}
	// The fourth attempt is admitted; the client's next refusal cycle starts again at 1 s — cancel here.
	cancel()
	<-done
}
