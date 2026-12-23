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
