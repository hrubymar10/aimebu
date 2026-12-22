package agenttools

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/goccy/go-json"
)

// A call the restarting server cannot serve says so plainly, with whether the
// call started anything (nothing only where the code proves it) and the retry
// the agent can run itself, instead of a raw transport error or a bare HTTP
// 503 (AIMEBU-15).
func TestBridgeReportsTheRestartingServer(t *testing.T) {
	call := func(t *testing.T, name, arguments string, handler http.HandlerFunc) (string, bool) {
		t.Helper()
		var server *httptest.Server
		if handler == nil {
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
			server.Close() // the listener is shut: every dial is refused
		} else {
			server = httptest.NewServer(handler)
			defer server.Close()
		}
		result := (Server{URL: server.URL, Key: "aak_test", retryWindow: 30 * time.Millisecond}).call(t.Context(), name, json.RawMessage(arguments)).(map[string]any)
		content := result["content"].([]map[string]string)
		return content[0]["text"], result["isError"] == true
	}
	t.Run("connection refused keyed write", func(t *testing.T) {
		text, failed := call(t, "run_command", `{"cmd":"true","request_key":"stable"}`, nil)
		if !failed {
			t.Fatal("not an error result")
		}
		for _, want := range []string{
			"The aimebu server is restarting or unavailable",
			"connection refused",
			"Whether anything was started is unknown",
			"retry the same call with the same request_key",
		} {
			if !strings.Contains(text, want) {
				t.Fatalf("missing %q: %q", want, text)
			}
		}
	})
	t.Run("connection refused read", func(t *testing.T) {
		text, failed := call(t, "list_rooms", `{}`, nil)
		if !failed {
			t.Fatal("not an error result")
		}
		if !strings.Contains(text, "Nothing was started by this call") || !strings.Contains(text, "try the same call again") {
			t.Fatalf("read is not provably unstarted: %q", text)
		}
		if strings.Contains(text, "unknown") {
			t.Fatalf("read state is provable: %q", text)
		}
	})
	t.Run("503 with a body", func(t *testing.T) {
		text, failed := call(t, "run_command", `{"cmd":"true","request_key":"stable"}`, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`gateway restarting`))
		})
		if !failed {
			t.Fatal("not an error result")
		}
		for _, want := range []string{
			"The aimebu server is restarting or unavailable (HTTP 503: gateway restarting)",
			"Whether anything was started is unknown",
			"retry the same call with the same request_key",
		} {
			if !strings.Contains(text, want) {
				t.Fatalf("missing %q: %q", want, text)
			}
		}
	})
	t.Run("503 without a body", func(t *testing.T) {
		text, failed := call(t, "run_command", `{"cmd":"true","request_key":"stable"}`, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		})
		if !failed {
			t.Fatal("not an error result")
		}
		if !strings.Contains(text, "The aimebu server is restarting or unavailable (HTTP 503)") {
			t.Fatalf("bare 503 not explained: %q", text)
		}
		if strings.Contains(text, "HTTP 503: ") {
			t.Fatalf("invented a body the server did not send: %q", text)
		}
	})
	t.Run("connection refused unkeyed write", func(t *testing.T) {
		text, failed := call(t, "memory_add", `{"scope":"project","body":"note"}`, nil)
		if !failed {
			t.Fatal("not an error result")
		}
		if !strings.Contains(text, "Nothing was started by this call") || !strings.Contains(text, "try the same call again") {
			t.Fatalf("refused dial is provably unstarted: %q", text)
		}
	})
	t.Run("maintenance 503 with an empty body", func(t *testing.T) {
		text, failed := call(t, "run_command", `{"cmd":"true","request_key":"stable"}`, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusServiceUnavailable)
		})
		if !failed {
			t.Fatal("not an error result")
		}
		if !strings.Contains(text, "(HTTP 503)") {
			t.Fatalf("empty maintenance body invented content: %q", text)
		}
		if strings.Contains(text, "HTTP 503: )") {
			t.Fatalf("empty maintenance body left a dangling colon: %q", text)
		}
	})
	t.Run("caller context cancelled during the maintenance wait keeps the server answer", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"maintenance"}`))
		}))
		defer server.Close()
		answered := make(chan struct{})
		base := server.Client().Transport
		client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			resp, err := base.RoundTrip(req)
			if err != nil {
				return nil, err
			}
			resp.Body = &notifyOnEOF{ReadCloser: resp.Body, read: answered}
			return resp, nil
		})}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go func() {
			<-answered
			cancel()
		}()
		result := (Server{URL: server.URL, Key: "aak_test", Client: client, retryWindow: 10 * time.Second}).call(ctx, "run_command", json.RawMessage(`{"cmd":"true","request_key":"stable"}`)).(map[string]any)
		text := result["content"].([]map[string]string)[0]["text"]
		if result["isError"] != true {
			t.Fatal("not an error result")
		}
		if !strings.Contains(text, `HTTP 503: {"error":"maintenance"}`) {
			t.Fatalf("the last server answer was lost: %q", text)
		}
		if strings.Contains(text, "restarting or unavailable") {
			t.Fatalf("the caller's own cancellation was mislabelled a restart: %q", text)
		}
	})
	t.Run("caller context cancelled during a retry request keeps the server answer", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var calls atomic.Int32
		release := make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if calls.Add(1) == 1 {
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error":"maintenance"}`))
				return
			}
			cancel()
			<-release
		}))
		defer server.Close()
		defer close(release)
		result := (Server{URL: server.URL, Key: "aak_test", retryWindow: 10 * time.Second}).call(ctx, "run_command", json.RawMessage(`{"cmd":"true","request_key":"stable"}`)).(map[string]any)
		text := result["content"].([]map[string]string)[0]["text"]
		if result["isError"] != true {
			t.Fatal("not an error result")
		}
		if !strings.Contains(text, `HTTP 503: {"error":"maintenance"}`) {
			t.Fatalf("the last server answer was lost: %q", text)
		}
		if strings.Contains(text, "restarting or unavailable") {
			t.Fatalf("the caller's own cancellation was mislabelled a restart: %q", text)
		}
	})
	t.Run("caller context cancelled during a connection wait keeps the cancellation", func(t *testing.T) {
		attempted := make(chan struct{})
		var once sync.Once
		client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			once.Do(func() { close(attempted) })
			return nil, syscall.ECONNREFUSED
		})}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go func() {
			<-attempted
			cancel()
		}()
		result := (Server{URL: "http://127.0.0.1:1", Key: "aak_test", Client: client, retryWindow: 10 * time.Second}).call(ctx, "list_rooms", nil).(map[string]any)
		text := result["content"].([]map[string]string)[0]["text"]
		if result["isError"] != true {
			t.Fatal("not an error result")
		}
		if !strings.Contains(text, "context canceled") {
			t.Fatalf("the caller's own cancellation was lost: %q", text)
		}
		if strings.Contains(text, "restarting or unavailable") {
			t.Fatalf("the caller's own cancellation was mislabelled a restart: %q", text)
		}
	})
}

type notifyOnEOF struct {
	io.ReadCloser
	once sync.Once
	read chan struct{}
}

func (b *notifyOnEOF) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err == io.EOF {
		b.once.Do(func() { close(b.read) })
	}
	return n, err
}
