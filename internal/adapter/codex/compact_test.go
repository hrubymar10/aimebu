package codex

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

// fakeAppServer answers the compaction handshake and records every request it
// receives, so a test can report what the adapter actually sent.
func fakeAppServer(t *testing.T, root, threadID, compactResult string) (string, string) {
	t.Helper()
	log := filepath.Join(root, "requests.log")
	script := filepath.Join(root, "codex")
	body := `#!/bin/sh
log="` + log + `"
while IFS= read -r line; do
  printf '%s\n' "$line" >> "$log"
  id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9][0-9]*\).*/\1/p')
  case "$line" in
    *'"method":"initialize"'*)
      printf '{"id":%s,"result":{"codexHome":"%s"}}\n' "$id" "$CODEX_HOME"
      ;;
    *'"method":"thread/resume"'*)
      printf '{"id":%s,"result":{"thread":{"id":"` + threadID + `"}}}\n' "$id"
      ;;
    *'"method":"thread/compact/start"'*)
      case '` + compactResult + `' in
        fail)
          printf '{"id":%s,"error":{"code":-32603,"message":"cannot compact"}}\n' "$id"
          ;;
        notify-only)
          printf '{"method":"thread/compacted","params":{"threadId":"` + threadID + `"}}\n'
          ;;
        hold)
          ;;
        *)
          printf '{"id":%s,"result":{}}\n' "$id"
          printf '{"method":"thread/compacted","params":{"threadId":"` + threadID + `"}}\n'
          ;;
      esac
      ;;
  esac
done
`
	if err := testenv.WriteExecutable(script, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	return script, log
}

func compactSpec(checkout string) adapter.TurnSpec {
	return adapter.TurnSpec{
		TurnID:               "turn_compact",
		Agent:                adapter.AgentSpec{ID: "agt_compact", Tool: "codex", Variant: "native", Model: "gpt-test"},
		CheckoutPath:         checkout,
		Mode:                 adapter.ModeNormal,
		NativeSessionHandle:  "thread_compact",
		NativeSessionStarted: true,
	}
}

func newTestAdapter(t *testing.T) *Adapter {
	t.Helper()
	home := t.TempDir()
	auth := filepath.Join(home, "auth.json")
	if err := os.WriteFile(auth, []byte(`{"auth_mode":"apikey","OPENAI_API_KEY":"test-key"}`), 0600); err != nil {
		t.Fatal(err)
	}
	a := New(filepath.Join(home, "runtime"))
	a.AuthPath = auth
	return a
}

func TestCompactResumesAndCompactsTheThread(t *testing.T) {
	root := t.TempDir()
	script, log := fakeAppServer(t, root, "thread_compact", "")
	a := newTestAdapter(t)
	a.Command = script
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if _, err := a.Compact(ctx, compactSpec(root)); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	requests := string(data)
	if !strings.Contains(requests, `"method":"thread/resume"`) ||
		!strings.Contains(requests, `"excludeTurns":true`) ||
		!strings.Contains(requests, `"threadId":"thread_compact"`) {
		t.Fatalf("requests = %s, want a resume of the stored thread", requests)
	}
	if !strings.Contains(requests, `"method":"thread/compact/start"`) {
		t.Fatalf("requests = %s, want a compact/start", requests)
	}
}

func TestCompactReportsAppServerFailure(t *testing.T) {
	root := t.TempDir()
	script, _ := fakeAppServer(t, root, "thread_compact", "fail")
	a := newTestAdapter(t)
	a.Command = script
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	_, err := a.Compact(ctx, compactSpec(root))
	if err == nil || !strings.Contains(err.Error(), "cannot compact") {
		t.Fatalf("error = %v, want the app-server refusal", err)
	}
}

func TestCompactAcceptsCompactedNotificationWithoutStartReply(t *testing.T) {
	root := t.TempDir()
	script, _ := fakeAppServer(t, root, "thread_compact", "notify-only")
	a := newTestAdapter(t)
	a.Command = script
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if _, err := a.Compact(ctx, compactSpec(root)); err != nil {
		t.Fatalf("compacted notification did not complete the compaction: %v", err)
	}
}

func TestCompactHonorsContextDeadlineWhileWaitingForCompaction(t *testing.T) {
	root := t.TempDir()
	script, _ := fakeAppServer(t, root, "thread_compact", "hold")
	a := newTestAdapter(t)
	a.Command = script
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	_, err := a.Compact(ctx, compactSpec(root))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want context deadline exceeded", err)
	}
}

func TestCompactNeedsAStartedThread(t *testing.T) {
	_, err := New(t.TempDir()).Compact(context.Background(), adapter.TurnSpec{
		TurnID:       "turn_compact",
		Agent:        adapter.AgentSpec{ID: "agt_compact", Tool: "codex", Variant: "native", Model: "gpt-test"},
		CheckoutPath: t.TempDir(),
		Mode:         adapter.ModeNormal,
	})
	if err == nil {
		t.Fatal("compaction of an unstarted thread was accepted")
	}
}
