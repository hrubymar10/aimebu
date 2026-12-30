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
        late)
          sleep 1
          printf '{"id":%s,"result":{}}\n' "$id"
          printf '{"method":"thread/compacted","params":{"threadId":"` + threadID + `"}}\n'
          ;;
        exit)
          exit 0
          ;;
        lateexit)
          sleep 1
          exit 0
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

// A compaction of a large context can outlive the adapter's budget: the
// app-server is not bound to it (it runs on the caller's context), so the
// summary it is still writing can land after the budget ended the wait. The
// finished compaction must be reported as successful, not as the budget's
// timeout.
func TestCompactReportsACompactionThatFinishesAfterTheBudget(t *testing.T) {
	root := t.TempDir()
	script, _ := fakeAppServer(t, root, "thread_compact", "late")
	a := newTestAdapter(t)
	a.Command = script
	a.compactWait = 300 * time.Millisecond
	a.compactWindow = 5 * time.Second
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if _, err := a.Compact(ctx, compactSpec(root)); err != nil {
		t.Fatalf("a compaction that finished after the budget was reported as failed: %v", err)
	}
}

// When the notice never comes, the adapter cannot know whether the app-server
// completed the compaction after the budget: the result is unconfirmed, and
// the message has to say so instead of reporting a plain failure.
func TestCompactReportsAnUnconfirmedResultWhenTheNoticeNeverComes(t *testing.T) {
	root := t.TempDir()
	script, _ := fakeAppServer(t, root, "thread_compact", "hold")
	a := newTestAdapter(t)
	a.Command = script
	a.compactWait = 300 * time.Millisecond
	a.compactWindow = 500 * time.Millisecond
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	_, err := a.Compact(ctx, compactSpec(root))
	if err == nil || !strings.Contains(err.Error(), "unconfirmed") {
		t.Fatalf("error = %v, want an unconfirmed result", err)
	}
}

// An app-server that ends without the notice is a failure the adapter can
// see, not an unknown: the result is reported as one.
func TestCompactReportsAnEndedAppServerAsAFailure(t *testing.T) {
	root := t.TempDir()
	script, _ := fakeAppServer(t, root, "thread_compact", "exit")
	a := newTestAdapter(t)
	a.Command = script
	a.compactWait = 300 * time.Millisecond
	a.compactWindow = 500 * time.Millisecond
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	_, err := a.Compact(ctx, compactSpec(root))
	if !errors.Is(err, adapter.ErrWarmGone) {
		t.Fatalf("error = %v, want the ended app-server reported as a failure", err)
	}
}

// An app-server that ends after the budget, during the confirmation, is
// still a failure the adapter can see, not an unknown.
func TestCompactReportsAnAppServerThatEndsDuringTheGraceAsAFailure(t *testing.T) {
	root := t.TempDir()
	script, _ := fakeAppServer(t, root, "thread_compact", "lateexit")
	a := newTestAdapter(t)
	a.Command = script
	a.compactWait = 300 * time.Millisecond
	a.compactWindow = 5 * time.Second
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	_, err := a.Compact(ctx, compactSpec(root))
	if !errors.Is(err, adapter.ErrWarmGone) {
		t.Fatalf("error = %v, want the ended app-server reported as a failure", err)
	}
}

// The caller's own deadline still ends the compaction with the caller's
// error: it owns the app-server's process, so its end kills the process and
// the confirmation must not report the kill as a warm-process failure.
func TestCompactReportsTheCallerDeadlineWhileWaitingForCompaction(t *testing.T) {
	root := t.TempDir()
	script, _ := fakeAppServer(t, root, "thread_compact", "hold")
	a := newTestAdapter(t)
	a.Command = script
	a.compactWait = 5 * time.Second
	a.compactWindow = 5 * time.Second
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	_, err := a.Compact(ctx, compactSpec(root))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want the caller's deadline", err)
	}
}

// A cancel that reaches the caller during the confirmation ends the
// compaction with the caller's error, not the kill it sent to the process.
func TestCompactReportsTheCallerCancelDuringTheGrace(t *testing.T) {
	root := t.TempDir()
	script, _ := fakeAppServer(t, root, "thread_compact", "hold")
	a := newTestAdapter(t)
	a.Command = script
	a.compactWait = 300 * time.Millisecond
	a.compactWindow = 5 * time.Second
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(500*time.Millisecond, cancel)
	defer cancel()
	_, err := a.Compact(ctx, compactSpec(root))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want the caller's cancel", err)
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
