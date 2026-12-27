package adapter

import (
	"strings"
	"testing"
)

// The own-worktree fact is a tri-state on the wire, and the guard environment keeps it one: a present value (true or false)
// sets AIMEBU_GUARD_OWN_WORKTREE to 1 or 0 (and is forwarded by name to a Docker launcher), an absent field — an older
// server's delivery — sets nothing, so the guard keeps its permissive fallback for an unset variable.
func TestOwnWorktreeGuardEnvFollowsTheTriState(t *testing.T) {
	t.Parallel()
	spec := func(own *bool) TurnSpec {
		return TurnSpec{Agent: AgentSpec{ID: "agt_own"}, Mode: ModeNormal, CheckoutPath: "/project", AgentOwnWorktree: own}
	}
	one, zero := true, false
	has := func(env []string, item string) bool {
		for _, entry := range env {
			if entry == item {
				return true
			}
		}
		return false
	}
	names := func(env []string) string {
		for _, entry := range env {
			if list, ok := strings.CutPrefix(entry, "HARNESS_DOCKER_FORWARD_ENV="); ok {
				return list
			}
		}
		return ""
	}
	if env := OwnWorktreeGuardEnv(spec(&one), nil, false); !has(env, OwnWorktreeEnvName+"=1") {
		t.Fatalf("a present true must set the variable to 1: %v", env)
	}
	if env := OwnWorktreeGuardEnv(spec(&zero), nil, false); !has(env, OwnWorktreeEnvName+"=0") {
		t.Fatalf("a present false must set the variable to 0, not omit it: %v", env)
	}
	if env := OwnWorktreeGuardEnv(spec(nil), nil, false); has(env, OwnWorktreeEnvName+"=0") || has(env, OwnWorktreeEnvName+"=1") {
		t.Fatalf("an absent field (an older server) must leave the variable unset: %v", env)
	}
	if env := OwnWorktreeGuardEnv(spec(&one), nil, true); !strings.Contains(names(env), OwnWorktreeEnvName) {
		t.Fatalf("a present fact is forwarded to a Docker launcher: %v", env)
	}
	if env := OwnWorktreeGuardEnv(spec(nil), nil, true); strings.Contains(names(env), OwnWorktreeEnvName) {
		t.Fatalf("an absent fact is not forwarded: %v", env)
	}
	// The combined GuardEnv (the one call every guarded process makes) behaves the same on a turn.
	if env := GuardEnv(spec(&zero), nil, false, ""); !has(env, OwnWorktreeEnvName+"=0") {
		t.Fatalf("GuardEnv carries the present false: %v", env)
	}
	if env := GuardEnv(spec(nil), nil, false, ""); has(env, OwnWorktreeEnvName+"=0") || has(env, OwnWorktreeEnvName+"=1") {
		t.Fatalf("GuardEnv leaves the absent field unset: %v", env)
	}
}
