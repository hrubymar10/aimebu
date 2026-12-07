package pi

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
	for _, want := range []string{"did not answer within 0.3 s", "harness-docker generation", "retry"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q lacks %q", err, want)
		}
	}
}
