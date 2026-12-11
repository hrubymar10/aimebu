package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// agentGuardTestMarkers lists the environment variables that say this process
// runs as an aimebu-managed agent (the guard's set in agentroot_guard.go, kept
// in step by the regression test below). AIMEBU_URL is deliberately absent:
// the server starts its detached local supervisor with AIMEBU_URL set on the
// default data root, so it must never count as an agent marker.
var agentGuardTestMarkers = []string{
	"AIMEBU_AGENT_KEY",
	"AIMEBU_GUARD_CHECKOUT",
}

// setAgentGuardEnv clears every agent marker and then sets the one named, so a
// test case sees exactly the agent environment it means to test (the testenv
// isolation of the package removed whatever the runner had). Values are
// realistic-looking strings; the guard counts any non-empty value, never a
// name alone, and never prints a value.
func setAgentGuardEnv(t *testing.T, marker string) {
	t.Helper()
	for _, name := range agentGuardTestMarkers {
		t.Setenv(name, "")
	}
	t.Setenv("AIMEBU_URL", "")
	if marker != "" {
		if marker == "AIMEBU_AGENT_KEY" {
			t.Setenv(marker, "aak_test")
		} else {
			t.Setenv(marker, "1")
		}
	}
}

func TestAgentDefaultRootRefusedInAgentEnvironment(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, marker := range agentGuardTestMarkers {
		setAgentGuardEnv(t, marker)
		for _, configDir := range []string{"", filepath.Join(home, ".aimebu")} {
			t.Setenv("AIMEBU_CONFIG_DIR", configDir)
			_, err := resolveServerConfig()
			if err == nil {
				t.Fatalf("marker %s with AIMEBU_CONFIG_DIR=%q: resolveServerConfig opened the default data root; want a refusal", marker, configDir)
			}
			if !strings.Contains(err.Error(), "agent environment") {
				t.Fatalf("marker %s with AIMEBU_CONFIG_DIR=%q: refusal does not name the agent environment: %v", marker, configDir, err)
			}
			if !strings.Contains(err.Error(), "AIMEBU_CONFIG_DIR") {
				t.Fatalf("marker %s with AIMEBU_CONFIG_DIR=%q: refusal does not name the fix (AIMEBU_CONFIG_DIR): %v", marker, configDir, err)
			}
			if !strings.Contains(err.Error(), "scripts/scratch-server.cjs") {
				t.Fatalf("marker %s with AIMEBU_CONFIG_DIR=%q: refusal does not name the scratch server script: %v", marker, configDir, err)
			}
		}
	}
}

func TestAgentDefaultRootAllowedOutsideAgentEnvironment(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	setAgentGuardEnv(t, "")
	t.Setenv("AIMEBU_CONFIG_DIR", "")
	if _, err := resolveServerConfig(); err != nil {
		t.Fatalf("no agent markers: resolveServerConfig refused the default root: %v", err)
	}
}

func TestAgentExplicitConfigDirEscapes(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	setAgentGuardEnv(t, "AIMEBU_GUARD_CHECKOUT")
	t.Setenv("AIMEBU_CONFIG_DIR", t.TempDir())
	if _, err := resolveServerConfig(); err != nil {
		t.Fatalf("explicit non-default AIMEBU_CONFIG_DIR: resolveServerConfig refused: %v", err)
	}
}

func TestAgentDefaultRootRefusedSessionsConfigRoot(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	setAgentGuardEnv(t, "AIMEBU_GUARD_CHECKOUT")
	t.Setenv("AIMEBU_CONFIG_DIR", "")
	if _, err := sessionsConfigRoot(); err == nil {
		t.Fatal("sessionsConfigRoot opened the default data root in an agent environment; want a refusal")
	} else if !strings.Contains(err.Error(), "agent environment") {
		t.Fatalf("sessionsConfigRoot refusal does not name the agent environment: %v", err)
	}
}

func TestAgentDefaultRootRefusedByServerStatusAndStop(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	setAgentGuardEnv(t, "AIMEBU_AGENT_KEY")
	t.Setenv("AIMEBU_CONFIG_DIR", "")
	for _, args := range [][]string{{"server", "status"}, {"server", "stop"}} {
		var stderr strings.Builder
		code := run(args, &strings.Builder{}, &stderr)
		if code != 1 {
			t.Fatalf("%v with the default root in an agent environment: exit %d, want 1", args, code)
		}
		if !strings.Contains(stderr.String(), "agent environment") {
			t.Fatalf("%v: stderr does not name the agent environment: %q", args, stderr.String())
		}
	}
	// The escape hatch: an explicit non-default config directory runs the
	// command as usual (a stopped temp root answers "not running").
	t.Setenv("AIMEBU_CONFIG_DIR", t.TempDir())
	for _, args := range [][]string{{"server", "status"}, {"server", "stop"}} {
		var stderr strings.Builder
		code := run(args, &strings.Builder{}, &stderr)
		if code == 0 {
			t.Fatalf("%v with an explicit non-default root: exit 0, want the not-running answer", args)
		}
		if strings.Contains(stderr.String(), "agent environment") {
			t.Fatalf("%v with an explicit non-default root: the guard refused it: %q", args, stderr.String())
		}
	}
}

// TestAgentURLAloneIsNeverAMarker protects a person's production start: the
// server starts its detached local supervisor with AIMEBU_URL in the
// environment (cmd/aimebu/detached_supervisor.go builds exactly this
// environment, startSupervisorInstance's `AIMEBU_URL=<local server url>` on
// the default data root), and a remote `aimebu supervisor` sets it on purpose.
// AIMEBU_URL alone, with no agent key and no checkout guard, must not be an
// agent environment: the test asks the guard the way the spawned supervisor
// would hit it, through resolveServerConfig with a default root.
func TestAgentURLAloneIsNeverAMarker(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, name := range agentGuardTestMarkers {
		t.Setenv(name, "")
	}
	t.Setenv("AIMEBU_CONFIG_DIR", "")
	config, err := resolveServerConfig()
	if err != nil {
		t.Fatalf("AIMEBU_URL without the agent markers refused the default root, which the detached local supervisor (cmd/aimebu/detached_supervisor.go) starts with: %v", err)
	}
	serverURL, err := localSupervisorURL(config)
	if err != nil {
		t.Fatalf("localSupervisorURL: %v", err)
	}
	// The environment the spawned supervisor inherits, AIMEBU_URL included:
	// re-resolving under it must still not be refused.
	t.Setenv("AIMEBU_URL", serverURL)
	if err := refuseAgentDefaultRoot(); err != nil {
		t.Fatalf("the detached supervisor's environment (AIMEBU_URL=%s set by the server) refused the default root: %v", serverURL, err)
	}
}
