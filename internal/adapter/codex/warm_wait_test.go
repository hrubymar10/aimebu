package codex

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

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

// dueContext is a context whose deadline has passed while its own cancel has
// not landed: between a parent's Done closing and the child's own cancel,
// context propagation leaves exactly this state, and the process the deadline
// killed can already be reaped inside it.
type dueContext struct{ context.Context }

func dueDeadlineContext() dueContext { return dueContext{context.Background()} }

func (dueContext) Deadline() (time.Time, bool) { return time.Now().Add(-time.Hour), true }

// lateCancelContext is a live context whose cancel lands a moment late: a
// plain cancel reaches a child a moment after the kill the caller's context
// sent, and the wait's settle gives it that moment.
func lateCancelContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	time.AfterFunc(time.Millisecond, cancel)
	return ctx
}

// The kill the caller's deadline sends can land between the deadline's own
// Done closing and the deadline's reach into the context the wait is on, so
// the wait can see the process ended while its context is not yet marked. A
// deadline already due is the same event read from the clock, and it wins over
// the exit.
func TestCallReportsADueDeadlineOverTheProcessEnd(t *testing.T) {
	stdinRead, stdinWrite, _ := os.Pipe()
	t.Cleanup(func() { _ = stdinRead.Close(); _ = stdinWrite.Close() })
	w := &codexWarmSession{stdin: stdinWrite, exited: closedChan(), pending: map[int64]chan rpcReply{}}
	err := w.call(dueDeadlineContext(), "initialize", map[string]any{}, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want the due deadline", err)
	}
}

func TestCallOnADeadSessionReportsADueDeadline(t *testing.T) {
	w := &codexWarmSession{exited: closedChan(), pending: map[int64]chan rpcReply{}}
	w.mu.Lock()
	w.dead = true
	w.mu.Unlock()
	err := w.call(dueDeadlineContext(), "initialize", map[string]any{}, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want the due deadline", err)
	}
}

// A cancel without a deadline reaches the wait's context through the same
// late propagation, so the wait gives it a moment to land before it calls the
// process dead on its own.
func TestCallReportsACancelThatLandsLate(t *testing.T) {
	stdinRead, stdinWrite, _ := os.Pipe()
	t.Cleanup(func() { _ = stdinRead.Close(); _ = stdinWrite.Close() })
	w := &codexWarmSession{stdin: stdinWrite, exited: closedChan(), pending: map[int64]chan rpcReply{}}
	err := w.call(lateCancelContext(t), "initialize", map[string]any{}, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want the late cancel", err)
	}
}

func TestAwaitCompactionReportsADueDeadlineOverTheProcessEnd(t *testing.T) {
	w := &codexWarmSession{exited: closedChan(), compactDone: make(chan struct{})}
	err := w.awaitCompaction(dueDeadlineContext())
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want the due deadline", err)
	}
	if !strings.Contains(err.Error(), "Codex did not report the compaction") {
		t.Fatalf("error = %v, want the compaction wait's own wording", err)
	}
}
