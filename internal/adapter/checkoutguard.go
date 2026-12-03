package adapter

import (
	"context"
	"fmt"
	"log"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/cmdprobe"
)

// The checkout guard keeps an agent's git from moving HEAD or a branch in a main checkout that is not its own. A task agent works in a worktree under
// the project's main checkout, and the main checkout is the owner's (his server builds from it); a Docker launcher mounts folders at their host
// paths, so the main checkout is writable from the container, and a native agent has no sandbox at all. The guard is git's own: environment
// variables (GIT_CONFIG_COUNT/KEY/VALUE) define a config-based hook on the reference-transaction event, which git runs in addition to the
// repository's own .git/hooks (so the owner's pre-push and the rest stay). It exists only in the agent's process: a person's shell has none of
// it. It needs git 2.54 or newer (config-based hooks); an older git ignores the variables, so the adapter checks the version and says so.

// checkoutGuardEnvName names the variable that holds the agent's own checkout path, as the agent's process sees it.
const checkoutGuardEnvName = "AIMEBU_GUARD_CHECKOUT"

// checkoutGuardHook is the hook's command. Git appends the phase to it as an argument, so it ends in a call of the function that reads it.
// In the prepared phase it refuses a transaction that moves HEAD or a branch when the working tree git runs in is the main working tree (its git
// directory is the common one) of THIS project's repository — the repository the agent's own checkout shares — and not the toplevel of the agent's
// own checkout. Every other repository, a scratch repo a test fixture builds and a clone of the agent's own checkout included, has a common git
// directory of its own and is never refused: the environment reaches every subprocess of the agent, so a guard on every standalone checkout would
// fail the agent's own tests. A linked worktree is never refused: an agent adds its own (`git worktree add` writes the new worktree's HEAD from
// inside it) and the main checkout is what the guard protects. A checkout that is no git repository, or a git that cannot tell, refuses nothing.
const checkoutGuardHook = `g() { [ "$1" = prepared ] || return 0; [ -n "$` + checkoutGuardEnvName + `" ] || return 0; ` +
	`own=$(env -u GIT_DIR -u GIT_WORK_TREE -u GIT_INDEX_FILE git -C "$` + checkoutGuardEnvName + `" rev-parse --show-toplevel 2>/dev/null) || return 0; ` +
	`owncd=$(env -u GIT_DIR -u GIT_WORK_TREE -u GIT_INDEX_FILE git -C "$` + checkoutGuardEnvName + `" rev-parse --path-format=absolute --git-common-dir 2>/dev/null) || return 0; ` +
	`here=$(git rev-parse --show-toplevel 2>/dev/null) || return 0; [ "$here" != "$own" ] || return 0; ` +
	`gd=$(git rev-parse --absolute-git-dir 2>/dev/null) || return 0; cd=$(git rev-parse --path-format=absolute --git-common-dir 2>/dev/null) || return 0; [ "$gd" = "$cd" ] || return 0; [ "$cd" = "$owncd" ] || return 0; ` +
	`while read -r old new ref; do case "$ref" in HEAD|refs/heads/*) ` +
	`echo "aimebu: refused: $here is a main checkout that is not yours, and an agent never moves HEAD or a branch there. Work in your task worktree: $own" >&2; return 1;; esac; done; return 0; }; g`

var gitVersionPattern = regexp.MustCompile(`(\d+)\.(\d+)`)

// gitHasConfigHooks says whether a "git --version" output names 2.54 or newer.
func gitHasConfigHooks(version string) bool {
	m := gitVersionPattern.FindStringSubmatch(version)
	if m == nil {
		return false
	}
	major, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	return major > 2 || (major == 2 && minor >= 54)
}

// guardGitVersions caches the answer per git (the host's, or one launcher's image): version output, or the reason there is none.
var guardGitVersions sync.Map // key -> guardGit

type guardGit struct {
	tooOld bool   // the version is known and older than 2.54: the guard cannot work
	reason string // why tooOld, or why the version is not known (the guard is then set anyway: an old git ignores it)
}

// hostGitHooks runs `git --version` on the machine, once.
func (g guardGit) ok() bool { return !g.tooOld }

func hostGitHooks() guardGit {
	if v, ok := guardGitVersions.Load("host"); ok {
		return v.(guardGit)
	}
	out, err := exec.Command("git", "--version").Output()
	var got guardGit
	switch {
	case err != nil:
		got.reason = "git --version failed on this machine: " + err.Error()
		log.Printf("adapter: main-checkout guard: %s; setting it anyway", got.reason)
	case !gitHasConfigHooks(string(out)):
		got = guardGit{tooOld: true, reason: "this machine's git is " + strings.TrimSpace(string(out)) + ", older than 2.54"}
	}
	guardGitVersions.Store("host", got)
	return got
}

// dockerGitHooks runs `git --version` in the launcher's container through its command mode, once per launcher. A launcher or image that cannot
// run it gives no answer: the guard is set anyway (an old git ignores it), and one line is logged.
func dockerGitHooks(command string, spec TurnSpec) guardGit {
	key := "docker\x00" + command + "\x00" + strings.Join(spec.LauncherArgs, "\x00")
	if v, ok := guardGitVersions.Load(key); ok {
		return v.(guardGit)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, command, spec.LauncherArgs...)
	cmd.Dir = spec.CheckoutPath
	cmd.Env = append(DockerControlEnv(spec.LauncherEnvRefs), "HARNESS_DOCKER_RUN_COMMAND=git --version", "HARNESS_DOCKER_CWD=", "HARNESS_DOCKER_TIMEOUT_SECONDS=20")
	out, err := cmdprobe.CombinedOutput(cmd)
	var got guardGit
	switch {
	case err != nil:
		got.reason = "could not run git --version in the container: " + err.Error()
		log.Printf("adapter: main-checkout guard: %s; setting it anyway", got.reason)
	case !gitHasConfigHooks(string(out)):
		got = guardGit{tooOld: true, reason: "the container's git is " + strings.TrimSpace(string(out)) + ", older than 2.54"}
	}
	guardGitVersions.Store(key, got)
	return got
}

// guardNoticed holds the agents that have been told the guard is not active: one notice per agent.
var guardNoticed sync.Map

// RoleOf is the role the turn's context names for its agent ("lead", "worker", ...), or "" when it names none.
func RoleOf(spec TurnSpec) string {
	var context struct {
		YouAre struct {
			Role string `json:"role"`
		} `json:"you_are"`
	}
	if json.Unmarshal(spec.ContextJSON, &context) != nil {
		return ""
	}
	return context.YouAre.Role
}

// CheckoutGuardEnv adds the checkout guard to the environment of an agent's process: a config-based reference-transaction hook (see above) and
// the agent's own checkout as its process sees it. A lead is exempt (it fast-forwards master in the main checkout): the turn's lead capability
// (the role's cap_is_lead, carried on the spec) or a context that names the "lead" role key, as older contexts did, exempts the turn. A turn with
// no agent (a probe) is exempt, as is a diagnostic turn. A Docker launcher is told by name to forward the variables. command is what a Docker
// launcher is run as. When the git that will run is too old for config hooks, the env is returned unchanged (a version that cannot be found counts
// as new enough), one line is logged and the agent's conversation log gets one notice that the guard is not active.
func CheckoutGuardEnv(spec TurnSpec, env []string, docker bool, command string) []string {
	if spec.Agent.ID == "" || spec.AgentIsLead || RoleOf(spec) == "lead" || spec.Mode == ModeDiagnostic {
		return env
	}
	var git guardGit
	switch {
	case docker && spec.LauncherPath != "":
		git = dockerGitHooks(command, spec)
	case docker:
		// A bare launcher command (no configured launcher) is not run for a probe: its git is not known, and the guard is set.
	default:
		git = hostGitHooks()
	}
	if git.tooOld {
		if _, told := guardNoticed.LoadOrStore(spec.Agent.ID, struct{}{}); !told {
			log.Printf("adapter: the main-checkout guard is not active for agent %s: %s", spec.Agent.ID, git.reason)
			ConversationFor(spec).Warning("The main-checkout guard is not active for this agent (" + git.reason + "): nothing stops a git command of yours from moving HEAD or a branch in a checkout that is not your own. Work only in your task worktree.")
		}
		return env
	}
	checkout := spec.CheckoutPath
	if spec.VisibleCheckoutPath != "" {
		checkout = spec.VisibleCheckoutPath
	}
	count := 0
	for _, item := range env {
		if v, ok := strings.CutPrefix(item, "GIT_CONFIG_COUNT="); ok {
			count, _ = strconv.Atoi(v)
		}
	}
	out := make([]string, 0, len(env)+4)
	for _, item := range env {
		if !strings.HasPrefix(item, "GIT_CONFIG_COUNT=") {
			out = append(out, item)
		}
	}
	out = append(out,
		fmt.Sprintf("GIT_CONFIG_COUNT=%d", count+2),
		fmt.Sprintf("GIT_CONFIG_KEY_%d=hook.aimebu-guard.event", count), fmt.Sprintf("GIT_CONFIG_VALUE_%d=reference-transaction", count),
		fmt.Sprintf("GIT_CONFIG_KEY_%d=hook.aimebu-guard.command", count+1), fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", count+1, checkoutGuardHook),
		checkoutGuardEnvName+"="+checkout)
	names := []string{"GIT_CONFIG_COUNT", checkoutGuardEnvName}
	for i := 0; i < count+2; i++ {
		names = append(names, fmt.Sprintf("GIT_CONFIG_KEY_%d", i), fmt.Sprintf("GIT_CONFIG_VALUE_%d", i))
	}
	if docker {
		out = AppendForwardEnv(out, names...)
	}
	return out
}
