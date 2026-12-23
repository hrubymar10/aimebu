package codex

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

// The compaction's start can fail because the deadline fired (the app-server
// is killed with the context), so the context's own cause is what the caller
// classifies: it wins over the start's error.
func TestAwaitCompactStartReportsTheContextOverTheStartFailure(t *testing.T) {
	w := &codexWarmSession{exited: closedChan(), compactDone: make(chan struct{})}
	started := make(chan error, 1)
	started <- adapter.ErrWarmGone
	err := w.awaitCompactStart(cancelledContext(t), started, make(chan struct{}))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want the context's cause", err)
	}
}

func TestAwaitCompactStartKeepsTheStartFailure(t *testing.T) {
	w := &codexWarmSession{exited: closedChan(), compactDone: make(chan struct{})}
	started := make(chan error, 1)
	started <- errors.New("Codex thread/compact/start: cannot compact (-32603)")
	err := w.awaitCompactStart(context.Background(), started, make(chan struct{}))
	if err == nil || !strings.Contains(err.Error(), "cannot compact") {
		t.Fatalf("error = %v, want the start's own failure", err)
	}
}

// The start's own error can be the kill the caller's deadline sent (the
// process's stdin closed under it), observed before the deadline has reached
// this context: a deadline already due is the same event read from the clock,
// and it wins over the start's error.
func TestAwaitCompactStartReportsADueDeadlineOverTheStartFailure(t *testing.T) {
	w := &codexWarmSession{exited: closedChan(), compactDone: make(chan struct{})}
	started := make(chan error, 1)
	started <- errors.New("write |1: file already closed")
	err := w.awaitCompactStart(dueDeadlineContext(), started, make(chan struct{}))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want the due deadline", err)
	}
}

// The compacted notification, the start's failure and the context's end can
// land in the same select round, and the round's winner is random. When the
// notification wins, the start error it drains can still be the kill the
// caller's deadline sent, so the context's own cause wins there too: over
// enough runs the wait that reports the start's error instead is red.
func TestAwaitCompactStartReportsTheContextOverTheStartErrorAfterTheNotice(t *testing.T) {
	w := &codexWarmSession{exited: closedChan(), compactDone: make(chan struct{})}
	for i := 0; i < 100; i++ {
		started := make(chan error, 1)
		started <- errors.New("write |1: file already closed")
		err := w.awaitCompactStart(cancelledContext(t), started, closedChan())
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("run %d: error = %v, want the context's cause", i, err)
		}
	}
}
