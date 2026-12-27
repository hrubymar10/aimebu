package adapter

import (
	"context"
	"fmt"
	"log"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/cmdprobe"
)

// The checkout guard keeps an agent's git from moving HEAD or a branch in the project's main checkout, which is foreign to every non-lead
// agent even when that main checkout is the agent's own checkout (an agent without a worktree, a dispatcher's case). A task agent works in a worktree under
// the project's main checkout, and the main checkout is the owner's (his server builds from it); a Docker launcher mounts folders at their host
// paths, so the main checkout is writable from the container, and a native agent has no sandbox at all. The guard is git's own: environment
// variables (GIT_CONFIG_COUNT/KEY/VALUE) define a config-based hook on the reference-transaction event, which git runs in addition to the
// repository's own .git/hooks (so the owner's pre-push and the rest stay). The same injected config defines the author guard's pre-commit
// hook (authorGuardHook below), which refuses a commit whose author differs from the checkout's configured Git identity in every working
// tree of the project's repository; leads are exempt from both. It exists only in the agent's process: a person's shell has none of
// it. It needs git 2.54 or newer (config-based hooks); an older git ignores the variables, so the adapter checks the version and says so.

// checkoutGuardEnvName names the variable that holds the agent's own checkout path, as the agent's process sees it.
const checkoutGuardEnvName = "AIMEBU_GUARD_CHECKOUT"

// checkoutGuardHook is the hook's command. Git appends the phase to it as an argument, so it ends in a call of the function that reads it.
// In the prepared phase it refuses a transaction that moves HEAD or a branch when the working tree git runs in is the main working tree (its git
// directory is the common one) of THIS project's repository — the repository the agent's own checkout shares — and not the toplevel of the agent's
// own checkout; two paths are one checkout when they are the same file (test -ef: device and inode), not when their strings match, because git
// can spell one directory two ways (a firmlink or a bind mount, a symlinked parent) and the leader's own checkout then looked like a foreign one.
// The same hook also holds the held rule, in every working tree of THIS project's repository (the main checkout and every worktree, the
// agent's own included, because the refs are shared): a transaction that deletes, renames (a deletion of the old name), moves or force-updates
// a refs/heads/held/* branch or a refs/tags/held/* tag that already exists is refused with a message that names the rule (held-branch rule
// for a branch, held-tag rule for a tag), while creating a new held/* branch or tag stays allowed.
// Held branches are the lead's pins, so a lead (which gets no guard) is exempt. The event's old value is the caller's expectation, not the ref's
// current one — a `git branch -f` that updates an existing branch reports the zero OID, and a rename creates the new name with no event at all —
// so the hook checks existence itself (`git rev-parse --verify`) instead of trusting old. An update that changes nothing (the ref already points at
// the new value, as when pack-refs re-records a ref it has just packed) is no move and stays allowed, and so does pack-refs retiring the loose copy
// of a ref that packed-refs already carries: there the loose file goes and the packed entry stays, so the ref survives the deletion, and `git gc`
// and `git pack-refs` keep working in a worktree. That retirement exception is narrowed to the shape the retirement actually has — the event's
// new value is the zero OID and its old value is not — because the packed-plus-loose state (packed-refs carries the ref and a loose file sits
// beside it) used to excuse every change of the ref, deletes and force-updates included: on git 2.98.0 a real delete of a packed-plus-loose ref
// reports zero to zero (with an expected value, an old-to-zero transaction first, which is safe because the delete of the packed entry it
// prepares is a zero-to-zero transaction this rule refuses, so the ref survives in packed-refs), and a force-update reports old to new; only
// pack-refs' retirement reports an old value to the zero OID while both the packed entry and the loose file exist. Every other change to an
// existing held ref is refused, a commit or reset
// on a held branch checked out in a worktree included: it moves the held ref, so pins are frozen once created.
// Every other repository, a scratch repo a test fixture builds and a clone of the agent's own checkout included, has a common git
// directory of its own and is never refused: the environment reaches every subprocess of the agent, so a guard on every standalone checkout would
// fail the agent's own tests. A linked worktree is never refused: an agent adds its own (`git worktree add` writes the new worktree's HEAD from
// inside it) and the main checkout is what the guard protects. The main checkout is foreign to every non-lead agent, even when it is that
// agent's own checkout (an agent without a worktree, a dispatcher's case): the own-checkout exemption is the linked worktree's alone, told
// apart by its git directory differing from the common one. `git worktree add` from that own main checkout stays allowed, told apart by what
// the transaction moves rather than by any environment variable: the transaction that creates the new worktree's HEAD runs in the main checkout
// with GIT_DIR unset and reads HEAD 0000-><sha>, just like `git checkout --detach <sha>` does, but at that moment `.git/worktrees/<name>`
// exists without its HEAD file yet, whereas a detach finds every registered worktree's HEAD in place. A checkout that is no git repository,
// or a git that cannot tell, refuses nothing.
//
// The hook is assembled as checkoutGuardHead (everything through the held rule, shared by every agent) + the own-checkout exit
// (checkoutGuardOwnExit, or the reviewer's reviewerGuardOwnCheck) + the tail (checkoutGuardTail, or the reviewer's reviewerGuardTail).
const checkoutGuardHead = `g() { [ "$1" = prepared ] || return 0; [ -n "$` + checkoutGuardEnvName + `" ] || return 0; ` +
	`own=$(env -u GIT_DIR -u GIT_WORK_TREE -u GIT_INDEX_FILE git -C "$` + checkoutGuardEnvName + `" rev-parse --show-toplevel 2>/dev/null) || return 0; ` +
	`owncd=$(env -u GIT_DIR -u GIT_WORK_TREE -u GIT_INDEX_FILE git -C "$` + checkoutGuardEnvName + `" rev-parse --path-format=absolute --git-common-dir 2>/dev/null) || return 0; ` +
	`here=$(git rev-parse --show-toplevel 2>/dev/null) || return 0; ` +
	`gd=$(git rev-parse --absolute-git-dir 2>/dev/null) || return 0; cd=$(git rev-parse --path-format=absolute --git-common-dir 2>/dev/null) || return 0; [ "$cd" -ef "$owncd" ] || return 0; ` +
	`moves=; headold=; held=; while read -r old new ref; do case "$ref" in HEAD|refs/heads/*) moves="$moves $ref"; [ "$ref" = HEAD ] && headold=$old;; refs/tags/held/*) ;; *) continue;; esac; ` +
	`case "$ref" in refs/heads/held/*|refs/tags/held/*) ;; *) continue;; esac; ` +
	`cur=$(git rev-parse --verify --quiet "$ref" 2>/dev/null) || cur=; ` +
	`if [ -n "$cur" ] && [ "$new" != "$cur" ]; then ` +
	`if [ "$new" = 0000000000000000000000000000000000000000 ] && [ "$old" != 0000000000000000000000000000000000000000 ] && grep -q " $ref\$" "$cd/packed-refs" 2>/dev/null && [ -f "$cd/$ref" ]; then continue; fi; held="$held $ref"; fi; done; ` +
	`if [ -n "$held" ]; then for r in $held; do ` +
	`case "$r" in refs/tags/*) echo "aimebu: refused (held-tag rule): the held tag $r already exists, and an agent never deletes, renames, moves or force-updates it. Pin your work as a new held/ tag instead; the lead unpins and repins." >&2;; *) echo "aimebu: refused (held-branch rule): the held branch $r already exists, and an agent never deletes, renames, moves or force-updates it. Pin your work as a new held/ name instead; the lead unpins and repins." >&2;; esac; done; return 1; fi; `

// checkoutGuardOwnExit ends the shared part of the hook for an agent that is not a reviewer. In the agent's own linked worktree (its git
// directory is not the common one) every ref move is the agent's own business (a commit there moves its branch, a detach moves its HEAD),
// however the move is spelled. Its own main checkout is not: the main checkout is foreign to a non-lead agent even when AIMEBU_GUARD_CHECKOUT
// names it, so a move of HEAD or a branch there is refused, with the scratch-worktree way out — except the one HEAD creation `git worktree
// add` makes: a transaction whose only move is HEAD created from 0000 while a directory under the common git directory's worktrees/ is
// still missing its HEAD file, the half-built worktree `git worktree add` has at that point. A detach of the main checkout's HEAD also reads
// 0000-><sha> (HEAD stops being symbolic), but every worktree there already has its HEAD, and with no linked worktree at all the glob
// matches nothing and the literal pattern is not a directory (test -d skips it), so a detach is refused in both cases. A crashed add
// leaving a HEAD-less worktree directory does let one direct-real-git detach through; the shim still refuses checkout itself.
const checkoutGuardOwnExit = `if [ "$here" -ef "$own" ]; then ` +
	`[ "$gd" -ef "$cd" ] || return 0; ` +
	`[ -n "$moves" ] || return 0; ` +
	`if [ "$moves" = " HEAD" ] && [ "$headold" = 0000000000000000000000000000000000000000 ]; then ` +
	`for wtd in "$cd"/worktrees/*/; do [ -d "$wtd" ] && [ ! -e "$wtd/HEAD" ] && return 0; done; fi; ` +
	`echo "aimebu: refused: $here is the project's main checkout, which is never a non-lead agent's to move; make a scratch worktree with 'git worktree add <tmp> <sha>' (detached) or use a temporary clone, and move HEAD or a branch there." >&2; return 1; fi; `

// reviewerGuardOwnCheck replaces checkoutGuardOwnExit for a reviewer. The exemption is a linked worktree's alone, as for
// the worker, and only while the server's own-worktree fact grants it: the variable OwnWorktreeEnvName is a tri-state on
// the wire (unset on an older server's delivery, 1 or 0 on a newer one), and the exemption stands when the variable is
// unset — the permissive fallback an older server's delivery must keep — or when it names exactly 1; any set value other
// than 1 (a 0, an empty one, garbage) closes it, so the gate reads `= 1` and never fails open on a value it does not know.
// When the variable names 0 the server has said this checkout is not the reviewer's own worktree (a sweep pointed the
// reviewer back at the room's shared worktree, which is a linked worktree of
// the project and would otherwise pass the two -ef tests), so the condition does not hold and the reviewer's tail below refuses
// every move, in the shared worktree and in the project's main checkout alike. When the reviewer's own checkout IS the project's
// main checkout (a reviewer that was given no worktree of its own), the linked-worktree condition does not hold either way and
// the tail refuses every move there, HEAD-only ones included. Even in its own linked worktree a branch that another worktree of
// this repository has checked out is not the reviewer's to move: low-level plumbing (`git update-ref refs/heads/<branch>`) does
// not check worktree ownership the way `git branch -f` does, so without this check a reviewer could move a worker's checked-out
// branch from its own checkout and never reach the refusal below. HEAD and a branch checked out nowhere (a scratch branch, the
// reviewer's own) still move.
const reviewerGuardOwnCheck = `[ "$here" -ef "$own" ] && [ ! "$gd" -ef "$cd" ] && [ "${` + OwnWorktreeEnvName + `-1}" = 1 ] && { for r in $moves; do case "$r" in refs/heads/*) ;; *) continue;; esac; ` +
	`wt=$(git worktree list --porcelain 2>/dev/null | awk -v r="$r" '$1=="worktree"{w=$2} $1=="branch"&&$2==r{print w}'); [ -n "$wt" ] || continue; ` +
	`[ "$wt" -ef "$here" ] && continue; ` +
	`echo "aimebu: refused: the branch $r is checked out in another checkout ($wt), and a reviewer never moves a branch there. Work in your own checkout: $own" >&2; return 1; done; return 0; }; `

// checkoutGuardHook is the hook's command, as the comment above describes it.
const checkoutGuardHook = checkoutGuardHead + checkoutGuardOwnExit + checkoutGuardTail

// reviewerGuardHook is the hook of a reviewer (see CheckoutGuardEnv): checkoutGuardHook with reviewerGuardOwnCheck and
// reviewerGuardTail in place of checkoutGuardOwnExit and checkoutGuardTail.
const reviewerGuardHook = checkoutGuardHead + reviewerGuardOwnCheck + reviewerGuardTail

// The author guard is the third config hook, a pre-commit hook that refuses a commit whose author differs from the checkout's configured
// Git identity. Git resolves the author before pre-commit and exports GIT_AUTHOR_NAME/EMAIL, so hooking pre-commit catches --author,
// GIT_AUTHOR_*, -c user.*/author.* and GIT_CONFIG_* overrides without any change to the shim. It applies to every working tree of THIS
// project's repository, the main checkout and every linked task worktree alike (the comparison of common git directories), because that
// is where agents commit; a scratch repository or a clone has a common git directory of its own and is never refused. An unset identity
// passes: when no file configures both name and email, the reference call fails or prints nothing (user.useConfigOnly=true stops git from
// guessing from the host), and a plain commit cannot succeed there anyway. The two dates/timezones are stripped before comparing the
// idents byte for byte. Leads are exempt (the author check is the one commit check leads do not get), and only the author is compared:
// the committer is out of scope.
const authorGuardHook = `g() { ` +
	`[ -n "$` + checkoutGuardEnvName + `" ] || return 0; ` +
	`owncd=$(env -u GIT_DIR -u GIT_WORK_TREE -u GIT_INDEX_FILE git -C "$` + checkoutGuardEnvName + `" rev-parse --path-format=absolute --git-common-dir 2>/dev/null) || return 0; ` +
	`cd=$(git rev-parse --path-format=absolute --git-common-dir 2>/dev/null) || return 0; [ "$cd" -ef "$owncd" ] || return 0; ` +
	`want=$(env -u GIT_AUTHOR_NAME -u GIT_AUTHOR_EMAIL -u GIT_AUTHOR_DATE -u GIT_CONFIG_PARAMETERS -u GIT_CONFIG_COUNT git -c user.useConfigOnly=true var GIT_AUTHOR_IDENT 2>/dev/null) || return 0; [ -n "$want" ] || return 0; ` +
	`got=$(git var GIT_AUTHOR_IDENT 2>/dev/null) || return 0; [ -n "$got" ] || return 0; ` +
	`want=${want% *}; want=${want% *}; got=${got% *}; got=${got% *}; ` +
	`if [ "$got" != "$want" ]; then echo "aimebu: refused: the commit's author \"$got\" is not this checkout's configured Git identity \"$want\"; commit without --author, GIT_AUTHOR_* or -c user.*/author.* (for an amend add --reset-author)." >&2; return 1; fi; }; g`

// guardHookFor puts the agent's own checkout in front of a hook command as an assignment to the variable the hook reads. The assignment
// overrides any AIMEBU_GUARD_CHECKOUT the agent's environment carries, so the hook compares against the checkout CheckoutGuardEnv chose
// for this agent, never against a value the agent set (the hook text itself still arrives through GIT_CONFIG_VALUE_n, a slip guard).
func guardHookFor(hook, checkout string) string {
	return checkoutGuardEnvName + "=" + shellQuote(checkout) + "; " + hook
}

// checkoutGuardTail ends the hook of every agent but a reviewer: only a main working tree (its git directory is the common one) is refused;
// a linked worktree is the agent's to add to and use.
const checkoutGuardTail = `[ "$gd" -ef "$cd" ] || return 0; [ -n "$moves" ] || return 0; ` +
	`echo "aimebu: refused: $here is a main checkout that is not yours, and an agent never moves HEAD or a branch there. Work in your task worktree: $own" >&2; return 1; }; g`

// reviewerGuardTail ends the hook of a reviewer: a reviewer's own checkout is a worktree made for it, so it has no reason to move HEAD or a branch
// in any other working tree of the project's repository, a worker's linked worktree included (the room's shared worktree is where a reviewer
// once wrote and committed a whole implementation). The same refusal covers the main checkout and every linked worktree that is not its own,
// HEAD-only moves included (a `checkout --detach`, a `switch --detach`, a reset: the hook reads the transaction's HEAD rows as moves too).
// When the checkout git runs in IS the one the guard named for the reviewer but is the project's main checkout — a reviewer that was given no
// worktree of its own, or one a sweep pointed back at the room's checkout — the own-check exemption above does not apply and this tail
// refuses there as well: the main checkout is never a reviewer's to move, and its scratch work goes in a clone under a scratch directory
// (its own `git worktree add` is refused, since it writes the new worktree's HEAD from inside it). The tail tells the two shapes of that
// refusal apart: when the own-worktree fact names 0 and the checkout is a linked worktree after all, the checkout is the room's shared one
// (the swept reviewer), and the refusal says so instead of calling it the project's main checkout.
const reviewerGuardTail = `[ -n "$moves" ] || return 0; ` +
	`if [ "$here" -ef "$own" ]; then if [ ! "$gd" -ef "$cd" ]; then echo "aimebu: refused: $here is a linked worktree the server has not made yours (the own-worktree fact does not grant it), and a reviewer never moves HEAD or a branch in a checkout that is not its own. Work in a temporary clone of your own checkout under a scratch directory, and move HEAD or a branch there." >&2; return 1; fi; echo "aimebu: refused: $here is the project's main checkout, which is never a reviewer's to move: a reviewer's own checkout is only ever a linked worktree made for it. Work in a temporary clone of your own checkout under a scratch directory, and move HEAD or a branch there." >&2; return 1; fi; ` +
	`echo "aimebu: refused: $here is not your checkout, and a reviewer never moves HEAD or a branch in another checkout, the worker's worktree included. Your own checkout is $own: move it to the commit under review with git checkout --detach <commit> there, and keep any scratch work in a clone of your own." >&2; return 1; }; g`

// IsReviewerRole says whether a role key names a reviewer: the reviewer role or one of its specialists ("sec-reviewer", "test-reviewer",
// "ux-reviewer"), the same names the team flows treat as reviewers. It is the fallback for a turn whose delivery carries no
// agent_is_reviewer (an older server): the delivery's flag is decided by role lineage, which also covers a custom role extending the
// reviewer role under another key.
func IsReviewerRole(key string) bool {
	return key == "reviewer" || strings.HasSuffix(key, "-reviewer")
}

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
	out, err := dockerRun(command, spec, "git --version")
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

// dockerRun runs one shell command in the launcher's container through its command mode (20 seconds at most) and gives its output.
func dockerRun(command string, spec TurnSpec, line string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, command, spec.LauncherArgs...)
	cmd.Dir = spec.CheckoutPath
	cmd.Env = append(DockerControlEnv(spec.LauncherEnvRefs), "HARNESS_DOCKER_RUN_COMMAND="+line, "HARNESS_DOCKER_CWD=", "HARNESS_DOCKER_TIMEOUT_SECONDS=20")
	return cmdprobe.CombinedOutput(cmd)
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

// IsDispatcherTurn reports whether the turn's agent has the dispatcher role, from the carried role key or the context fallback.
func IsDispatcherTurn(spec TurnSpec) bool {
	return IsDispatcherRole(spec.Agent.RoleKey) || IsDispatcherRole(RoleOf(spec))
}

// CheckoutGuardEnv adds the git guards to the environment of an agent's process: the checkout guard, a config-based reference-transaction
// hook (see above) with the agent's own checkout as its process sees it, the author guard, a config-based pre-commit hook (see above) that
// refuses a commit whose author differs from the checkout's configured identity, and the commit guard (commitguard.go), a commit-msg and a
// pre-commit hook that ask the server (when the turn has agent access). A lead is exempt from the checkout guard and the author guard (it
// fast-forwards master in the main checkout and commits under its own identity, and the author check is the one commit check leads do not
// get): the turn's lead capability (the role's cap_is_lead, carried on the spec) or a context that names the "lead" role key, as older
// contexts did, exempts the turn from both. The commit guard runs for every agent. A turn with no agent (a probe) and a diagnostic turn get
// neither. A Docker launcher is told by name to forward the variables. command is what a Docker launcher is run as. When the git that will run
// is too old for config hooks, the env is returned unchanged (a version that cannot be found counts as new enough), one line is logged and the
// agent's conversation log gets one notice that the guards are not active.
func CheckoutGuardEnv(spec TurnSpec, env []string, docker bool, command string) []string {
	if spec.Agent.ID == "" || spec.Mode == ModeDiagnostic {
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
			log.Printf("adapter: the git guards (main-checkout, author, commit) are not active for agent %s: %s", spec.Agent.ID, git.reason)
			ConversationFor(spec).Warning("The git guards are not active for this agent (" + git.reason + "): nothing stops a git command of yours from moving HEAD or a branch in a checkout that is not your own, nothing checks a commit's author against the checkout's configured identity, and nothing checks your commits against the owner's prohibited-substring list. Work only in your task worktree.")
		}
		return env
	}
	var settings [][2]string // git config key and value, in order
	var vars []string        // the variables that carry what the hooks read
	forward := []string{}
	if !spec.AgentIsLead && RoleOf(spec) != "lead" {
		checkout := spec.CheckoutPath
		if spec.VisibleCheckoutPath != "" {
			checkout = spec.VisibleCheckoutPath
		}
		reviewer := spec.AgentIsReviewer || IsReviewerRole(RoleOf(spec))
		hook := guardHookFor(checkoutGuardHook, checkout)
		if reviewer {
			hook = guardHookFor(reviewerGuardHook, checkout)
		}
		settings = append(settings, [2]string{"hook.aimebu-guard.event", "reference-transaction"}, [2]string{"hook.aimebu-guard.command", hook})
		settings = append(settings, [2]string{"hook.aimebu-author.event", "pre-commit"}, [2]string{"hook.aimebu-author.command", guardHookFor(authorGuardHook, checkout)})
		vars = append(vars, checkoutGuardEnvName+"="+checkout)
		if reviewer {
			vars = append(vars, ShimGuardEnvName+"=1")
		}
		// The shim is the earlier half of the guard: it refuses the tree-writing git subcommands before git runs (gitshim.go), where the
		// reference-transaction hook above can only veto the ref move after git has already rewritten the files. A native process gets it
		// first on PATH; a Docker job's command line gets the shim directory exported by the supervisor (exportForwardedEnv), because a
		// launcher's session refuses to forward PATH (the gap that leaves a Docker turn's harness git unguarded by the shim).
		if writeGitShim(spec.CheckoutPath, checkout) {
			shimDir := filepath.Join(checkout, filepath.FromSlash(gitShimRelDir))
			if docker {
				vars = append(vars, ShimDirEnvName+"="+shimDir)
				forward = append(forward, ShimDirEnvName)
				// A Docker turn's harness git is shimmed by the launcher itself: the session reads HARNESS_DOCKER_PATH_PREPEND from its
				// host environment and puts the directory in front of the container's PATH (harness-docker; a launcher that does not know
				// the variable ignores it, so no version check is needed). The variable is set in the launcher's own environment, not in
				// HARNESS_DOCKER_FORWARD_ENV, whose names reach the container's harness.
				env = append(env, DockerPathPrependEnv+"="+shimDir)
			} else {
				env = gitShimEnv(env, filepath.Join(spec.CheckoutPath, filepath.FromSlash(gitShimRelDir)))
			}
		}
	}
	if url := commitGuardURL(spec, docker); url != "" {
		settings = append(settings, commitGuardSettings()...)
		vars = append(vars, commitGuardURLEnvName+"="+url)
		// The hooks ask the server as the agent, with its own key; a harness that did not put it in the process environment gets it here.
		have := false
		for _, item := range env {
			have = have || strings.HasPrefix(item, AgentKeyEnv+"=")
		}
		if !have {
			vars = append(vars, AgentKeyEnv+"="+spec.AgentTools.Key)
		}
		forward = append(forward, AgentKeyEnv)
	}
	if len(settings) == 0 {
		return env
	}
	count := 0
	for _, item := range env {
		if v, ok := strings.CutPrefix(item, "GIT_CONFIG_COUNT="); ok {
			count, _ = strconv.Atoi(v)
		}
	}
	out := make([]string, 0, len(env)+2*len(settings)+len(vars)+1)
	for _, item := range env {
		drop := strings.HasPrefix(item, "GIT_CONFIG_COUNT=")
		for _, v := range vars {
			drop = drop || strings.HasPrefix(item, v[:strings.IndexByte(v, '=')+1])
		}
		if !drop {
			out = append(out, item)
		}
	}
	names := []string{"GIT_CONFIG_COUNT"}
	out = append(out, fmt.Sprintf("GIT_CONFIG_COUNT=%d", count+len(settings)))
	for _, v := range vars {
		out = append(out, v)
		names = append(names, v[:strings.IndexByte(v, '=')])
	}
	for i, kv := range settings {
		out = append(out, fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", count+i, kv[0]), fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", count+i, kv[1]))
	}
	for i := 0; i < count+len(settings); i++ {
		names = append(names, fmt.Sprintf("GIT_CONFIG_KEY_%d", i), fmt.Sprintf("GIT_CONFIG_VALUE_%d", i))
	}
	if docker {
		out = AppendForwardEnv(out, append(names, forward...)...)
	}
	return out
}
