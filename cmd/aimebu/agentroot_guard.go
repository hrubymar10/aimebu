package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/hrubymar10/aimebu/v2/internal/configroot"
)

// errAgentDefaultRoot is the refusal an agent environment gets when it asks an
// aimebu command to open the default data root.
var errAgentDefaultRoot = errors.New("this looks like an aimebu agent environment (an agent key or checkout guard is set), so the default data root is refused")

// agentGuardMarkers name the environment variables that say this process runs
// as an aimebu-managed agent: AIMEBU_AGENT_KEY rides every agent turn and
// run_command job, and AIMEBU_GUARD_CHECKOUT is the git guard's environment.
// AIMEBU_URL is deliberately not one: the server starts its detached local
// supervisor with AIMEBU_URL set on the default data root
// (cmd/aimebu/detached_supervisor.go), and a remote `aimebu supervisor` sets
// it on purpose. Only whether a value is non-empty is read; a value is never
// printed.
var agentGuardMarkers = []string{"AIMEBU_AGENT_KEY", "AIMEBU_GUARD_CHECKOUT"}

// inAgentEnvironment says whether the process carries one of the agent
// markers. A marker counts when its value is non-empty; an unset or empty one
// does not.
func inAgentEnvironment() bool {
	for _, name := range agentGuardMarkers {
		if os.Getenv(name) != "" {
			return true
		}
	}
	return false
}

// usesDefaultConfigRoot reports whether the configured data root is the
// default ~/.aimebu (unset, or an explicit value that resolves there). It
// resolves exactly as the server does, so an explicit AIMEBU_CONFIG_DIR is the
// escape hatch the refusal names.
func usesDefaultConfigRoot() (bool, error) {
	resolved, err := configroot.FromEnv()
	if err != nil {
		return false, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return false, err
	}
	return resolved == filepath.Join(home, ".aimebu"), nil
}

// refuseAgentDefaultRoot is the guard itself: an agent environment (one of the
// markers) with the default data root must not open the server database or any
// file under it — the corruption behind this guard was a second `aimebu
// server` started inside an agent checkout with no AIMEBU_CONFIG_DIR, on the
// machine's real root. An explicit non-default AIMEBU_CONFIG_DIR, or
// scripts/scratch-server.cjs, which sets one, escapes the guard.
func refuseAgentDefaultRoot() error {
	if !inAgentEnvironment() {
		return nil
	}
	defaultRoot, err := usesDefaultConfigRoot()
	if err != nil || !defaultRoot {
		// An unresolvable root is refused by the caller's own resolution
		// next; a non-default one is the escape hatch and passes.
		return nil
	}
	return fmt.Errorf("%w (a second server on the machine's real root corrupts it: %s); set AIMEBU_CONFIG_DIR to a temporary directory, or run a scratch server through scripts/scratch-server.cjs", errAgentDefaultRoot, strings.Join(agentMarkerNames(), ", "))
}

// agentMarkerNames lists the markers the guard saw, names only.
func agentMarkerNames() []string {
	var seen []string
	for _, name := range agentGuardMarkers {
		if os.Getenv(name) != "" {
			seen = append(seen, name)
		}
	}
	return seen
}
