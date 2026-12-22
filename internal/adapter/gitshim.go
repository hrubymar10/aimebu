package adapter

import (
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/hrubymar10/aimebu/v2/internal/runtimeignore"
)

// The reference-transaction hook of the checkout guard (checkoutguard.go) fires after git has already rewritten the working files and the
// index of a `git checkout <commit>`: it vetoes the HEAD move, but the tree stays overwritten. The git shim is the earlier half of the
// guard: a small POSIX-sh `git` the guard puts first on an agent's PATH, which refuses the tree-writing subcommands before git runs, when
// the invocation would act on a working tree it must not change. The hook stays underneath: it still protects refs, the held/* pins and
// every move the shim does not classify. Like the hook, this is a slip guard, not a security boundary: an agent that calls git by absolute
// path, unsets its environment or drops the shim from PATH is past it.
//
// The shim lives at <checkout>/.aimebu/guard/git, a path aimebu already keeps out of git (the store ignores .aimebu/ in .git/info/exclude,
// and every worktree's .aimebu/.gitignore ignores everything), so writing it leaves `git status` clean and it can never be committed. It
// finds the real git by searching PATH with every aimebu shim's directory removed — not just its own: a directory whose `git` carries the
// aimebu_git_shim() marker line is skipped too, so two guard directories on PATH can never treat each other as the real git and recurse
// (gitShimEnv also drops stale guard directories, keeping exactly one shim). Before it execs the real git it hands its children
// AIMEBU_GUARD_DEPTH one level higher; a shim that finds 16 or more, or a value that is not a number, refuses with a recursion message
// instead of running git, so a second guard shim on PATH cannot form an endless chain and a value an agent forges can only cause a
// refusal, never a bypass. It never uses a baked-in host path, because a Docker container has no
// /opt/homebrew, and it fails closed with a clear message when it finds none. It fails closed too when AIMEBU_GUARD_CHECKOUT is unset: the
// shim's classification is built on it (the checkout it must protect), and CheckoutGuardEnv always sets it in the same environment that puts
// the shim on PATH, so a missing value means the environment was stripped — the shim never runs git unguarded. The script starts with `#!/bin/sh`, so a caller that runs it without a shell (Go's exec, Node's execFileSync, `go build`) gets it run, not ENOEXEC. Global options are parsed before the subcommand (`-C`,
// `-c name=value`, `--git-dir`, `--work-tree`, any other `-*`: all but `-C`, which the shim's own `cd` applies one by one, are put back in front of the arguments of the git it execs), the resolved working tree is compared by file identity (`test -ef`), like the hook's, and
// the subcommand is resolved through its aliases, from the command line and from the repository config, before it is classified; an alias
// that starts with `!` runs a shell, so it is refused like the subcommand it hides. A non-lead agent loses the main checkout even when that
// main checkout is its own AIMEBU_GUARD_CHECKOUT (an agent without a worktree, a dispatcher's case): the own-checkout exemption is a linked
// worktree's alone, told apart by its git directory differing from the common one. A linked worktree of the project, the agent's own
// included, and every repository of its own go through, as does every read, and so does `git worktree add`, which the refusal names as the
// way to make a scratch worktree from the main checkout (the hook tells that HEAD creation from a detach by the half-built worktree, not by
// anything the shim sets). One subcommand is refused
// before any of that: `git stash` in every subcommand form (also behind leading options, through an alias that resolves to it, and in a
// repository of the agent's own) leaves through a gate that runs before the checkout identity is resolved, because the stash is shared by
// every worktree of the repository — no checkout identity can make a stash entry safe to push or pop. A reviewer, marked by
// AIMEBU_GUARD_REVIEWER, loses every working tree of the project's repository but its own, like the reviewer's hook. An index named
// through GIT_INDEX_FILE is refused when it is not the current checkout's own, so a command run in the agent's worktree cannot write the
// main checkout's index through the variable.
const gitShimScript = `#!/bin/sh
aimebu_git_shim() {
if [ -z "$AIMEBU_GUARD_CHECKOUT" ]; then
  echo "aimebu: refused: AIMEBU_GUARD_CHECKOUT is not set, so this environment's git guard was stripped (the test helper internal/testenv removes the guard variables and the shim from PATH for tests); the shim never runs git unguarded." >&2
  exit 128
fi
AIMEBU_GUARD_CHECKOUT=@CHECKOUT@
# A second guard shim on PATH must not turn into an endless chain. The lookup below already skips every shim, so this counter is the stop
# for any chain that still forms: the shim hands its children one more level, and 16 or more (or anything that is not a number) is refused
# before git runs. 16 leaves room for the nesting a real workflow makes (rebase -x running a commit whose hook calls git, aliases, hooks
# calling git) while still stopping a runaway within milliseconds. Refusing, never passing through, keeps the guard fail-closed even when
# an agent sets the variable itself.
depth=${AIMEBU_GUARD_DEPTH:-0}
case $depth in
  *[!0-9]*)
    echo "git guard recursion detected: two guard shims are calling each other; check PATH for duplicate .aimebu/guard dirs" >&2
    exit 1;;
esac
if [ "$depth" -ge 16 ]; then
  echo "git guard recursion detected: two guard shims are calling each other; check PATH for duplicate .aimebu/guard dirs" >&2
  exit 1
fi
AIMEBU_GUARD_DEPTH=$((depth + 1))
export AIMEBU_GUARD_DEPTH
sq() { sqv=$(printf '%s' "$1" | sed -e "s/'/'\\\\''/g"); printf "'%s'" "$sqv"; }
self_dir=$(CDPATH= cd -- "$(dirname -- "$0")" 2>/dev/null && pwd) || self_dir=
real=
savedIFS=$IFS; IFS=:
for d in $PATH; do
  IFS=$savedIFS
  [ -n "$d" ] || d=.
  [ "$d" -ef "$self_dir" ] && continue
  if [ -x "$d/git" ]; then
    # Skip every aimebu shim, not just this one. A shim is recognized by the marker line it carries, read from the head of the file as
    # isGitShimDir does, so a real git binary is never read whole and a second guard directory on PATH can never become the "real" git and
    # send the lookup back and forth (the process storm a two-shim smoke test caused).
    if head -c 4096 "$d/git" 2>/dev/null | grep -q 'aimebu_git_shim()'; then continue; fi
    real=$d/git; break
  fi
done
IFS=$savedIFS
if [ -z "$real" ] || [ "$real" -ef "$0" ]; then
  echo "aimebu: refused: the git guard found no git besides its own shim on PATH, and it never runs git unguarded. Tell the person in your home room." >&2
  exit 1
fi
pre=
cargs=
while [ $# -gt 0 ]; do
  case "$1" in
    --) pre="$pre --"; shift; break;;
    -C) cd -- "$2" 2>/dev/null || { echo "aimebu: refused: git -C $2 cannot be entered." >&2; exit 1; }; shift 2;;
    -c) pre="$pre -c $(sq "$2")"; cargs="$cargs -c $2"; shift 2;;
    --git-dir|--work-tree|--namespace|--super-prefix) pre="$pre $1 $(sq "$2")"; shift 2;;
    -*) pre="$pre $(sq "$1")"; shift;;
    *) break;;
  esac
done
run() { eval "exec \"\$real\" $pre \"\$@\""; }
stash_refused() {
  echo "aimebu: refused: git stash writes the stash, and the stash is shared by every worktree of the repository, so a pop can take another agent's entry and a push leaves yours where any agent can pop it. Commit a WIP on your own branch instead, or take a pristine copy with 'git archive <rev> | tar -x -C <scratch dir>', or read one file with 'git show <rev>:<path>'." >&2
  exit 128
}
c=$1
[ -n "$c" ] || run "$@"
depth=0
while [ "$depth" -lt 5 ]; do
  case "$c" in
    stash) stash_refused;;
  esac
  alias=$("$real" $cargs config --get "alias.$c" 2>/dev/null) || break
  [ -n "$alias" ] || break
  case "$alias" in
    \!*) break;;
  esac
  c=${alias%% *}
  depth=$((depth + 1))
done
case "$c" in
  stash) stash_refused;;
esac
envu="env -u GIT_DIR -u GIT_WORK_TREE -u GIT_INDEX_FILE"
here=$("$real" rev-parse --path-format=absolute --show-toplevel 2>/dev/null) || run "$@"
own=$($envu "$real" -C "$AIMEBU_GUARD_CHECKOUT" rev-parse --path-format=absolute --show-toplevel 2>/dev/null) || run "$@"
owncd=$($envu "$real" -C "$AIMEBU_GUARD_CHECKOUT" rev-parse --path-format=absolute --git-common-dir 2>/dev/null) || run "$@"
cd=$("$real" rev-parse --path-format=absolute --git-common-dir 2>/dev/null) || run "$@"
[ "$cd" -ef "$owncd" ] || run "$@"
gd=$("$real" rev-parse --path-format=absolute --git-dir 2>/dev/null) || run "$@"
if [ -n "$GIT_INDEX_FILE" ]; then
  case "$GIT_INDEX_FILE" in
    /*) idx=$GIT_INDEX_FILE;;
    *) idx=$PWD/$GIT_INDEX_FILE;;
  esac
  [ "$idx" -ef "$gd/index" ] || { echo "aimebu: refused: GIT_INDEX_FILE=$idx is not the index of $here, and an agent never writes another checkout's index. Work in your task worktree: $own" >&2; exit 128; }
fi
if [ -n "$AIMEBU_GUARD_REVIEWER" ]; then
  refused() { echo "aimebu: refused: git $1 would change the working files or index of $here, which is not your checkout, and a reviewer never changes another checkout's files or index. Your own checkout is $own." >&2; exit 128; }
  [ "$here" -ef "$own" ] && run "$@"
else
  # The own-checkout exemption is a linked worktree's alone: the main checkout is always foreign to a non-lead agent, even when
  # AIMEBU_GUARD_CHECKOUT is the main checkout itself (an agent without a worktree, the dispatcher's case). A linked worktree is told
  # apart by its git directory (per-worktree) differing from the common one.
  [ "$here" -ef "$own" ] && [ ! "$gd" -ef "$cd" ] && run "$@"
  [ "$gd" -ef "$cd" ] || run "$@"
  if [ "$here" -ef "$own" ]; then
    refused() { echo "aimebu: refused: $here is the project's main checkout, and a non-lead agent never changes its working files, index, HEAD or a branch there with git $1. Make a scratch worktree with 'git worktree add <tmp> <sha>' (detached) and run git $1 in it, or work in a temporary clone." >&2; exit 128; }
  else
    refused() { echo "aimebu: refused: $here is a main checkout that is not yours, and an agent never changes its working files or index with git $1. Work in your task worktree: $own" >&2; exit 128; }
  fi
fi
cmd=$1
[ -n "$cmd" ] || run "$@"
depth=0
while [ "$depth" -lt 5 ]; do
  alias=$("$real" $cargs config --get "alias.$cmd" 2>/dev/null) || break
  [ -n "$alias" ] || break
  case "$alias" in
    \!*) refused "$cmd (the alias runs a shell command, not a git subcommand)";;
  esac
  cmd=${alias%% *}
  depth=$((depth + 1))
done
case "$cmd" in
  # From its own main checkout an agent makes the scratch worktree the refusal above names; the hook allows that one HEAD creation because it
  # comes from 'git worktree add' itself (a registered worktree still missing its HEAD), not from any marker this shim sets.
  worktree) run "$@";;
  checkout|switch|restore|reset|merge|rebase|revert|cherry-pick|am|clean|rm|mv|commit|add|stage|pull|apply|update-index|read-tree) refused "$cmd";;
  sparse-checkout)
    case "$2" in
      list) run "$@";;
      *) refused "sparse-checkout ${2:-set}";;
    esac;;
  *) run "$@";;
esac
}
aimebu_git_shim "$@"
`

// gitShimRelDir is the checkout-relative directory the shim is written into. It is inside .aimebu/, which the project's checkout ignores
// (see the comment on gitShimScript), so the shim never shows in `git status` and can never be committed.
var gitShimRelDir = runtimeignore.RuntimeSubdir("", "guard")

// ShimGuardEnvName marks a reviewer to the shim. ShimDirEnvName carries the shim's directory to a Docker job's command line, where the
// supervisor's exportForwardedEnv exports it as a PATH prefix (a launcher's session refuses to forward PATH itself). DockerPathPrependEnv
// is set in the launcher's own environment for a Docker turn: the session puts the directory in front of the container's PATH
// (harness-docker's HARNESS_DOCKER_PATH_PREPEND; a launcher that does not know the variable ignores it).
const (
	ShimGuardEnvName = "AIMEBU_GUARD_REVIEWER"
	ShimDirEnvName   = "AIMEBU_GUARD_SHIMDIR"
	// DockerPathPrependEnv is harness-docker's variable name: the launcher reads it from its own environment.
	DockerPathPrependEnv = "HARNESS_DOCKER_PATH_PREPEND"
)

// gitShimScriptFor is the shim written for one agent's checkout: checkout, the path the agent's process sees, is baked into the script in
// place of the @CHECKOUT@ placeholder (gitShimScript). The shim reads that copy and not AIMEBU_GUARD_CHECKOUT from the environment, because
// the agent controls its environment: a variable set to the main checkout would otherwise make the main checkout look like the agent's own.
func gitShimScriptFor(checkout string) string {
	return strings.Replace(gitShimScript, "@CHECKOUT@", shellQuote(checkout), 1)
}

// shellQuote makes one word of a value for sh: single quotes, each quote inside it closed, escaped and reopened.
func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

func gitShimPath(checkout string) string {
	return filepath.Join(checkout, filepath.FromSlash(gitShimRelDir), "git")
}

// writeGitShim writes the shim into the checkout and says whether it is there. A checkout that exists but cannot take the file logs why and
// goes without it (the reference-transaction hook still guards); a checkout that does not exist (a spec built for a probe) is skipped
// silently.
func writeGitShim(dir, checkout string) bool {
	if dir == "" {
		return false
	}
	if _, err := os.Stat(dir); err != nil {
		return false
	}
	path := gitShimPath(dir)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		log.Printf("adapter: the git shim could not be written (%s): %s; going without it", path, err)
		return false
	}
	if err := os.WriteFile(path, []byte(gitShimScriptFor(checkout)), 0o755); err != nil {
		log.Printf("adapter: the git shim could not be written (%s): %s; going without it", path, err)
		return false
	}
	return true
}

// gitShimMarker is the line every aimebu git shim carries. The shim's own lookup (gitShimScript) and gitShimEnv recognize a guard directory
// by what its `git` is, not by the path a caller happens to know, so a shim left on PATH by an earlier environment is recognized too.
const gitShimMarker = "aimebu_git_shim()"

// isGitShimDir reports whether dir holds an aimebu git shim: a `git` whose file carries gitShimMarker. It reads only the head of the file,
// where the marker sits, so a real git binary on PATH is not read whole.
func isGitShimDir(dir string) bool {
	f, err := os.Open(filepath.Join(dir, "git"))
	if err != nil {
		return false
	}
	defer f.Close()
	buf := make([]byte, 4<<10)
	n, _ := io.ReadFull(f, buf)
	return strings.Contains(string(buf[:n]), gitShimMarker)
}

// gitShimEnv puts the shim first on the PATH of a native agent's process and drops every guard directory already on it, so exactly one
// shim stands in front of git: two shims (one left by an earlier environment, the shape of the smoke test that caused the process storm)
// would otherwise each treat the other as the real git. A non-guard PATH entry keeps its order, so the shim's own search still finds the
// real git behind it.
func gitShimEnv(env []string, shimDir string) []string {
	out := make([]string, 0, len(env)+1)
	put := false
	addPath := func(old string) {
		kept := make([]string, 0, len(filepath.SplitList(old))+1)
		kept = append(kept, shimDir)
		for _, d := range filepath.SplitList(old) {
			if d == "" {
				d = "."
			}
			if filepath.Clean(d) == filepath.Clean(shimDir) || isGitShimDir(d) {
				continue
			}
			kept = append(kept, d)
		}
		out = append(out, "PATH="+strings.Join(kept, string(filepath.ListSeparator)))
	}
	for _, item := range env {
		if old, ok := strings.CutPrefix(item, "PATH="); ok {
			if !put {
				addPath(old)
				put = true
			}
			continue
		}
		out = append(out, item)
	}
	if !put {
		addPath(os.Getenv("PATH"))
	}
	return out
}
