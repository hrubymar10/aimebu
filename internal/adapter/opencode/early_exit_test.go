package opencode

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

// A Docker launcher that accepts the feature probe (including turn_activity) and then ends before its `docker exec` because its
// harness container is being replaced must make Start return ErrLauncherNeverStarted at once, not a live-looking Turn that the
// supervisor waits on, and its stderr must reach the supervisor so the transient container replacement is recognized.
func TestDockerLauncherEndingBeforeExecFailsStartAtOnce(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("script fixture")
	}
	for _, tc := range []struct {
		name    string
		message string
	}{
		{"removing", "Error: Harness container is removing. Run: bin/harness-docker-ctrl start"},
		{"does not exist", "Error: Harness container does not exist. Run: bin/harness-docker-ctrl start"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			path, _ := dockerLauncher(t, root, false, "")
			script := "#!/bin/sh\n" +
				`if [ "$HARNESS_DOCKER_PRINT_FEATURES" = 1 ]; then printf 'forward_env\nturn_activity\n'; exit 0; fi` + "\n" +
				"cat >/dev/null\n" +
				"printf '" + tc.message + "\\n' >&2\n" +
				"exit 1\n"
			if err := testenv.WriteExecutable(path, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			a := &Adapter{Command: path, Variant: "docker"}
			began := time.Now()
			turn, err := a.Start(context.Background(), dockerSpec(t, t.TempDir()))
			if err == nil || turn != nil {
				if turn != nil {
					_ = turn.Cancel()
				}
				t.Fatalf("a launcher that ended before its exec must fail Start, got turn=%v err=%v", turn, err)
			}
			if !errors.Is(err, adapter.ErrLauncherNeverStarted) {
				t.Fatalf("start error = %v, want ErrLauncherNeverStarted", err)
			}
			if !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("start error = %v, want the launcher's stderr preserved", err)
			}
			if elapsed := time.Since(began); elapsed > 3*time.Second {
				t.Fatalf("Start waited %s for a launcher that ended at once", elapsed)
			}
		})
	}
}
