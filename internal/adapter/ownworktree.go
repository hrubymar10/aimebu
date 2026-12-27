package adapter

// OwnWorktreeEnvName carries, to the checkout guard's hook and shim, whether the agent's checkout is its own agent-worktree
// folder (the deliver's agent_checkout_is_own_worktree): a reviewer that works in a worktree of its own may move refs inside
// that folder, a reviewer that shares a checkout may not. Set on every guarded process (a turn, a run_command job) and read
// by the guard's reviewer gate, which grants the exemption only while the variable is unset or names exactly 1, so an older
// supervisor that names nothing keeps the permissive fallback for an unset variable and any set value the gate does not
// know closes it.
const OwnWorktreeEnvName = "AIMEBU_GUARD_OWN_WORKTREE"

// OwnWorktreeGuardEnv adds OwnWorktreeEnvName with the spec's own-worktree fact to env. The fact is a tri-state on the wire: a
// newer server always names it (false included), an older server names nothing at all, and only a present value reaches the
// environment — an absent field sets nothing, so the guard keeps today's permissive fallback for an unset variable (an old
// server's delivery must not read as "not its own" once the guard scripts learn the variable). A Docker launcher is told by
// name to forward the variable (harness-docker forwards nothing to a process by default) only when it is set; a native one
// gets it directly.
func OwnWorktreeGuardEnv(spec TurnSpec, env []string, docker bool) []string {
	if spec.Agent.ID == "" || spec.Mode == ModeDiagnostic || spec.AgentOwnWorktree == nil {
		return env
	}
	env = append(env, OwnWorktreeEnvName+"="+boolEnv(*spec.AgentOwnWorktree))
	if docker {
		env = AppendForwardEnv(env, OwnWorktreeEnvName)
	}
	return env
}

// GuardEnv is CheckoutGuardEnv plus the own-worktree variable: one call for every guarded process's environment, so a new
// guard input is added once here and not re-wired at each call site.
func GuardEnv(spec TurnSpec, env []string, docker bool, command string) []string {
	return OwnWorktreeGuardEnv(spec, CheckoutGuardEnv(spec, env, docker, command), docker)
}

func boolEnv(b bool) string {
	if b {
		return "1"
	}
	return "0"
}
