package agenttools

import (
	"io"
	"net/http"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/goccy/go-json"
)

// A write guarded by an optimistic revision is safe to replay: the revision
// decides, not a request key. A refused dial (which provably started nothing)
// is therefore retried across the restart window for it, like a read or a
// keyed write.
func TestBridgeRetriesARefusedDialForARevGuardedWrite(t *testing.T) {
	calls := 0
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls++
		if calls < 3 {
			return nil, syscall.ECONNREFUSED
		}
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	})}
	result := (Server{URL: "http://127.0.0.1:1", Key: "aak_test", Client: client, retryWindow: 10 * time.Second}).call(t.Context(), "handbook_update", json.RawMessage(`{"section":"current_state","content":"note","rev":1}`)).(map[string]any)
	if result["isError"] != false {
		t.Fatalf("the retried write failed: %v", result)
	}
	if calls != 3 {
		t.Fatalf("calls=%d, want the refused dials retried", calls)
	}
}

// The revision can also ride in the query string (memory_remove).
func TestBridgeRetriesARefusedDialForARevisionedDelete(t *testing.T) {
	calls := 0
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls++
		if calls < 2 {
			return nil, syscall.ECONNREFUSED
		}
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	})}
	result := (Server{URL: "http://127.0.0.1:1", Key: "aak_test", Client: client, retryWindow: 10 * time.Second}).call(t.Context(), "memory_remove", json.RawMessage(`{"scope":"project","id":"knw_01TEST","rev":2}`)).(map[string]any)
	if result["isError"] != false {
		t.Fatalf("the retried delete failed: %v", result)
	}
	if calls != 2 {
		t.Fatalf("calls=%d, want the refused dial retried", calls)
	}
}

// A replay of a rev-guarded write that already went through answers 409
// stale_rev. When the call rode out a restart first, the error says the
// earlier attempt may have landed during the restart and to re-read before
// retrying, instead of leaving a bare conflict.
func TestBridgeExplainsAStaleReplayAfterARestart(t *testing.T) {
	calls := 0
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			return nil, syscall.ECONNREFUSED
		}
		return &http.Response{StatusCode: http.StatusConflict, Status: "409 Conflict",
			Body: io.NopCloser(strings.NewReader(`{"error":"stale_rev","message":"stale rev"}`))}, nil
	})}
	result := (Server{URL: "http://127.0.0.1:1", Key: "aak_test", Client: client, retryWindow: 10 * time.Second}).call(t.Context(), "handbook_update", json.RawMessage(`{"section":"current_state","content":"note","rev":1}`)).(map[string]any)
	text := result["content"].([]map[string]string)[0]["text"]
	if result["isError"] != true {
		t.Fatal("not an error result")
	}
	for _, want := range []string{
		"stale_rev",
		"an earlier attempt may have landed",
		"re-read",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q: %q", want, text)
		}
	}
	if calls != 2 {
		t.Fatalf("calls=%d, want the refused dial retried into the conflict", calls)
	}
}

// Without a restart the bare conflict is reported as before.
func TestBridgeKeepsAStaleRevWithoutARestartBare(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusConflict, Status: "409 Conflict",
			Body: io.NopCloser(strings.NewReader(`{"error":"stale_rev","message":"stale rev"}`))}, nil
	})}
	result := (Server{URL: "http://127.0.0.1:1", Key: "aak_test", Client: client}).call(t.Context(), "handbook_update", json.RawMessage(`{"section":"current_state","content":"note","rev":1}`)).(map[string]any)
	text := result["content"].([]map[string]string)[0]["text"]
	if !strings.Contains(text, "stale_rev") || strings.Contains(text, "may have landed") {
		t.Fatalf("conflict without a restart mislabelled: %q", text)
	}
}
