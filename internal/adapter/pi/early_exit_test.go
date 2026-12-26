package pi

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

// A Pi Docker launcher that answers the probe and the directory layering run, then ends before its harness exec, must fail Start
// with ErrLauncherNeverStarted immediately instead of returning a live-looking Turn.
func TestDockerLauncherEndingBeforeExecFailsStartAtOnce(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("script fixture")
	}
	root := t.TempDir()
	realDir := filepath.Join(root, "real-agent")
	if err := os.MkdirAll(realDir, 0700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"models.json": `{}`, "settings.json": `{}`} {
		if err := os.WriteFile(filepath.Join(realDir, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PI_CODING_AGENT_DIR", realDir)
	path := filepath.Join(root, "pi-docker")
	script := "#!/bin/sh\n" +
		`if [ "$HARNESS_DOCKER_PRINT_FEATURES" = 1 ]; then printf 'forward_env\nrun_command\nturn_activity\n'; exit 0; fi` + "\n" +
		`if [ -n "${HARNESS_DOCKER_RUN_COMMAND+x}" ]; then PI_CODING_AGENT_DIR="` + realDir + `" exec sh -c "$HARNESS_DOCKER_RUN_COMMAND"; fi` + "\n" +
		"cat >/dev/null\n" +
		"printf 'launcher ended before exec\\n' >&2\n" +
		"exit 2\n"
	if err := testenv.WriteExecutable(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	a := &Adapter{Command: path, Variant: "docker"}
	began := time.Now()
	turn, err := a.Start(context.Background(), adapter.TurnSpec{TurnID: "early-exit", Agent: adapter.AgentSpec{ID: "agt_test", Variant: "docker", Model: "ollama-cloud/gemma4:31b"},
		CheckoutPath: t.TempDir(), AgentTools: testToolsConfig(t, "agt_test"), NativeSessionHandle: testSession, Mode: adapter.ModeNormal})
	if err == nil || turn != nil {
		if turn != nil {
			_ = turn.Cancel()
		}
		t.Fatalf("a launcher that ended before its exec must fail Start, got turn=%v err=%v", turn, err)
	}
	if !errors.Is(err, adapter.ErrLauncherNeverStarted) {
		t.Fatalf("start error = %v, want ErrLauncherNeverStarted", err)
	}
	if elapsed := time.Since(began); elapsed > 3*time.Second {
		t.Fatalf("Start waited %s for a launcher that ended at once", elapsed)
	}
}
