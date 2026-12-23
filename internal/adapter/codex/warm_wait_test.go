package codex

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

// closedChan is an already-closed end marker: a wait on it observes the end
// at once, like a wait on a session whose process has just ended.
func closedChan() chan struct{} {
	closed := make(chan struct{})
	close(closed)
	return closed
}

// cancelledContext is a context whose cause is already set, the way a
// deadline the caller armed is set by the time the wait observes an end that
// the deadline itself caused.
func cancelledContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

// The caller's context can be done by the time the wait observes the process's
// end (an exec.CommandContext deadline kills the process), and the two can be
// observed at once: the context's own cause is what the caller classifies, so
// it wins over the exit in every branch of the wait.
func TestCallReportsTheContextOverTheProcessEnd(t *testing.T) {
	stdinRead, stdinWrite, _ := os.Pipe()
	t.Cleanup(func() { _ = stdinRead.Close(); _ = stdinWrite.Close() })
	w := &codexWarmSession{stdin: stdinWrite, exited: closedChan(), pending: map[int64]chan rpcReply{}}
	err := w.call(cancelledContext(t), "initialize", map[string]any{}, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want the context's cause", err)
	}
	if errors.Is(err, adapter.ErrWarmGone) {
		t.Fatalf("error = %v, want the context's cause over the process end", err)
	}
}

func TestCallOnADeadSessionReportsTheContext(t *testing.T) {
	w := &codexWarmSession{exited: closedChan(), pending: map[int64]chan rpcReply{}}
	w.mu.Lock()
	w.dead = true
	w.mu.Unlock()
	err := w.call(cancelledContext(t), "initialize", map[string]any{}, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want the context's cause", err)
	}
}

func TestAwaitCompactionReportsTheContextOverTheProcessEnd(t *testing.T) {
	w := &codexWarmSession{exited: closedChan(), compactDone: make(chan struct{})}
	err := w.awaitCompaction(cancelledContext(t))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want the context's cause", err)
	}
	if !strings.Contains(err.Error(), "Codex did not report the compaction") {
		t.Fatalf("error = %v, want the compaction wait's own wording", err)
	}
}
