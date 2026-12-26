package supervisor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

// The launcher row's feature answer is the probe's last-known-good: after the supervisor has inspected a launcher
// once, a turn whose own probe budget runs out — the first turn after a restart, before the launcher has ever
// answered a turn's probe — starts on the row's answer instead of failing. The key matches what a turn's probe
// computes (the row's resolved command and args, which ApplyLauncher puts in the spec), so the answer is found.
func TestLauncherRowFeaturesSeedTheProbeLastKnownGood(t *testing.T) {
	root := t.TempDir()
	command := filepath.Join(root, "pi-docker")
	count := filepath.Join(root, "count")
	// Probe call 1 (the row's inspection) answers; every later one hangs, the way a host busy with a heavy run
	// delays the launcher's own docker exec.
	write := func(body string) {
		t.Helper()
		if err := testenv.WriteExecutable(command, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write(`if [ "$HARNESS_DOCKER_PRINT_FEATURES" = 1 ]; then
  sleep 0.3
  n=$(cat ` + count + ` 2>/dev/null || echo 0); n=$((n+1)); echo $n > ` + count + `
  if [ "$n" -ge 2 ]; then sleep 30; fi
  printf 'forward_env\nrun_command\n'; exit 0
fi
echo 2.0`)
	def := protocol.LauncherDefinition{ID: "mln_seed", Tool: "pi", Name: "docker", Command: command, Enabled: true, Containerized: true, Toolbox: true}
	checkout := filepath.Join(root, "project")
	if err := os.Mkdir(checkout, 0o700); err != nil {
		t.Fatal(err)
	}
	row, err := inspectLauncher(def, checkout)
	if err != nil || !row.Available || strings.Join(row.Features, ",") != "forward_env,run_command" {
		t.Fatalf("the inspected row: %+v %v", row, err)
	}

	// A turn start now: the probe hangs past the shrunk budget, and the row's answer is used.
	oldAttempt, oldBackoff, oldBackoffMax, oldBudget, oldMaxAttempts := adapter.LauncherProbeAttempt, adapter.LauncherProbeBackoff, adapter.LauncherProbeBackoffMax, adapter.LauncherProbeBudget, adapter.LauncherProbeMaxAttempts
	adapter.LauncherProbeAttempt, adapter.LauncherProbeBackoff, adapter.LauncherProbeBackoffMax, adapter.LauncherProbeBudget, adapter.LauncherProbeMaxAttempts = 2*time.Second, 20*time.Millisecond, 40*time.Millisecond, 500*time.Millisecond, 2
	t.Cleanup(func() {
		adapter.LauncherProbeAttempt, adapter.LauncherProbeBackoff, adapter.LauncherProbeBackoffMax, adapter.LauncherProbeBudget, adapter.LauncherProbeMaxAttempts = oldAttempt, oldBackoff, oldBackoffMax, oldBudget, oldMaxAttempts
	})
	features, err := adapter.ProbedDockerFeatures(t.Context(), row.ResolvedCommand, row.Args, checkout, adapter.DockerBaseEnv())
	if err != nil || !features[adapter.FeatureForwardEnv] || !features[adapter.FeatureRunCommand] {
		t.Fatalf("the turn start must fall back to the row's answer: %v %v", features, err)
	}
	if data, rerr := os.ReadFile(count); rerr != nil || strings.TrimSpace(string(data)) != "2" {
		t.Fatalf("the probe ran %q times, want 2: %v", data, rerr)
	}
}
