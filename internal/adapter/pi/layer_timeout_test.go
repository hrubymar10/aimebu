package pi

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

// A launcher that does not answer within the deadline gives an error that says so, not an empty ": signal: killed".
func TestLayerAgentDirNamesItsDeadline(t *testing.T) {
	old := layerTimeout
	layerTimeout = 300 * time.Millisecond
	t.Cleanup(func() { layerTimeout = old })
	root := t.TempDir()
	launcher := filepath.Join(root, "launcher")
	if err := testenv.WriteExecutable(launcher, []byte("#!/bin/sh\nexec sleep 120\n"), 0700); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	err := layerAgentDir(context.Background(), launcher, nil, root, filepath.Join(root, "checkout", "agent"), nil)
	if err == nil {
		t.Fatal("a launcher that never answers succeeded")
	}
	if time.Since(started) > 10*time.Second {
		t.Fatalf("took %v", time.Since(started))
	}
	if !errors.Is(err, adapter.ErrHarnessContainerTimeout) {
		t.Fatalf("a layer deadline is not classified as ErrHarnessContainerTimeout: %v", err)
	}
	if errors.Is(err, adapter.ErrLauncherKilled) {
		t.Fatalf("the layer deadline was also classified as a killed launcher: %v", err)
	}
	for _, want := range []string{"did not answer within 0.3 s", "harness-docker generation", "retry"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q lacks %q", err, want)
		}
	}
}

// A launcher that is killed on a signal is its own error kind, and an empty output no longer renders the doubled
// ": : signal: killed". This test keeps its own layer budget, isolated from the 300 ms deadline test above.
func TestLayerAgentDirClassifiesAKilledLauncher(t *testing.T) {
	old := layerTimeout
	layerTimeout = 5 * time.Second
	t.Cleanup(func() { layerTimeout = old })
	root := t.TempDir()
	launcher := filepath.Join(root, "launcher")
	if err := testenv.WriteExecutable(launcher, []byte("#!/bin/sh\nkill -KILL $$\n"), 0700); err != nil {
		t.Fatal(err)
	}
	err := layerAgentDir(context.Background(), launcher, nil, root, filepath.Join(root, "checkout", "agent"), nil)
	if err == nil {
		t.Fatal("a launcher that killed itself succeeded")
	}
	if !errors.Is(err, adapter.ErrLauncherKilled) {
		t.Fatalf("a killed launcher is not classified as ErrLauncherKilled: %v", err)
	}
	if errors.Is(err, adapter.ErrHarnessContainerTimeout) {
		t.Fatalf("a killed launcher was classified as a layer timeout: %v", err)
	}
	if strings.Contains(err.Error(), ": :") {
		t.Fatalf("the empty output rendered a doubled colon: %q", err)
	}
	if !strings.Contains(err.Error(), "Pi Docker agent directory: signal: killed") {
		t.Fatalf("the killed launcher's error does not render the signal reason: %q", err)
	}
}

// A parent cancellation and a parent deadline that comes first are the parent's conditions, never the layer's own
// timeout or a killed launcher.
func TestLayerAgentDirDoesNotClassifyParentCancellationOrEarlierDeadline(t *testing.T) {
	old := layerTimeout
	layerTimeout = 30 * time.Second
	t.Cleanup(func() { layerTimeout = old })
	root := t.TempDir()
	launcher := filepath.Join(root, "launcher")
	if err := testenv.WriteExecutable(launcher, []byte("#!/bin/sh\nexec sleep 120\n"), 0700); err != nil {
		t.Fatal(err)
	}
	checkParent := func(t *testing.T, ctx context.Context, want error) {
		t.Helper()
		started := time.Now()
		err := layerAgentDir(ctx, launcher, nil, root, filepath.Join(root, "checkout", "agent"), nil)
		if err == nil {
			t.Fatal("a launcher under an ended parent succeeded")
		}
		if time.Since(started) > 10*time.Second {
			t.Fatalf("took %v", time.Since(started))
		}
		if !errors.Is(err, want) {
			t.Fatalf("error %q does not wrap %v", err, want)
		}
		if errors.Is(err, adapter.ErrHarnessContainerTimeout) || errors.Is(err, adapter.ErrLauncherKilled) {
			t.Fatalf("an ended parent was classified as a layer failure: %v", err)
		}
	}
	t.Run("cancelled parent", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		checkParent(t, ctx, context.Canceled)
	})
	t.Run("earlier parent deadline", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		checkParent(t, ctx, context.DeadlineExceeded)
	})
}
