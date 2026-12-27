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
// the shim on PATH, so a missing value means the environment was stripped — the shim never runs git unguarded. The script starts with `#!/bin/sh`, so a caller that runs it without a shell (Go's exec, Node's execFileSync, `go build`) gets it run, not ENOEXEC. Global options are parsed before the subcommand from explicit allow-lists — the value options (`-C`, `-c name=value`, `--config-env`, `--git-dir`, `--work-tree`, `--namespace`, `--super-prefix`, `--attr-source`, with the `=` forms of each) and the named valueless ones (`-p`, `--paginate`, `--no-pager`, `--bare`, `--no-replace-objects`, `--literal-pathspecs`, `--version`, `--help` and the like), all but `-C`, which the shim's own `cd` applies one by one, put back in front of the arguments of the git it execs; an option whose value is missing is refused, not looped on, and an option neither list names is refused rather than shifted as valueless, because one that really takes a value would leave its value as the subcommand and every gate below would classify the wrong word (how `--attr-source HEAD config ...` used to slip past every gate). The -c and --config-env pairs reach the alias probe single-quoted, so an alias value with spaces or a `!` body is probed as the one word the caller's git sees. The repository the invocation acts on is compared by file identity (`test -ef`) like the hook's and, when the command names a git dir itself (`--git-dir`, an inherited `GIT_DIR`), by canonical containment, with the probes run against that named git dir and a git dir that does not answer refused rather than passed through, and
// the subcommand is resolved through its aliases, from the command line and from the repository config (the probes carry a `--git-dir` the
// command names, so a repository whose config holds the alias is probed through it from a directory with no repository of its own too), before
// it is classified; an alias
// that starts with `!` runs a shell — whose git is real git past the shim, since git puts its own exec path first on PATH while an alias
// runs — so a shell alias is refused in the first alias loop, before any pass-through: from the agent's own worktree, under the reviewer
// mark, from a directory with no repository of its own, and in the main checkout alike. A non-shell alias is refused when it resolves —
// through chains — to `config`, `init`, `clone`, `remote` or `submodule`: the gates classify those subcommands by the arguments the
// caller typed, and the
// arguments an alias body carries are ones the gates never saw, so the alias is refused instead of run with hidden arguments, and the
// refusal names the underlying command to run typed out. A non-lead agent loses the main checkout even when that
// main checkout is its own AIMEBU_GUARD_CHECKOUT (an agent without a worktree, a dispatcher's case): the own-checkout exemption is a linked
// worktree's alone, told apart by its git directory differing from the common one. A linked worktree of the project, the agent's own
// included, and every repository of its own go through, as does every read, and so does `git worktree add`, which the refusal names as the
// way to make a scratch worktree from the main checkout (the hook tells that HEAD creation from a detach by the half-built worktree, not by
// anything the shim sets). One subcommand is refused
// before any of that: `git stash` in every subcommand form (also behind leading options, through an alias that resolves to it, and in a
// repository of the agent's own) leaves through a gate that runs before the checkout identity is resolved, because the stash is shared by
// every worktree of the repository — no checkout identity can make a stash entry safe to push or pop. A reviewer, marked by
// AIMEBU_GUARD_REVIEWER, loses every working tree of the project's repository but its own — its own counting only when it is a linked
// worktree the server's own-worktree fact grants (AIMEBU_GUARD_OWN_WORKTREE unset or exactly 1; any set value other than 1 —
// a 0, an empty one, garbage — closes the exemption, the swept
// reviewer's shared worktree included), never when it is the project's main checkout — like the reviewer's hook. An index named
// through GIT_INDEX_FILE is refused when it is not the current checkout's own, so a command run in the agent's worktree cannot write the
// main checkout's index through the variable. Once the invocation has resolved into the protected repository, from the main checkout or any
// of its linked worktrees, four repository-wide gates follow, because the common config is one file every worktree shares (a config write
// from any worktree lands in the main checkout's .git/config): every `git config` write whose target is that common config is refused — the
// default set form, `--local`, and a `--file` whose target resolves into the git dir, every path compared canonicalised (a final symlink
// to a file followed, the same file by device and inode counted as the common config whatever the path spelling) so a `..` segment
// or a symlink cannot steer it — while `--global` and `--system` stay allowed while their `GIT_CONFIG_GLOBAL`/`GIT_CONFIG_SYSTEM` targets
// stay outside the git dir (one inside is refused), and `--worktree` and every read stay allowed; the git 2.98 `config get/set/...`
// subcommand forms are classified like the flag forms, every positional is scanned for the two keys below, and an option whose value is
// missing is refused rather than guessed at; and a write of `core.bare` or `core.worktree` is refused on any route into the repository's
// config files, whatever the current `core.bare` value is. `git init` and `git clone` are refused when the git directory they would use
// resolves into the protected git dir (an explicit `GIT_DIR` or `--git-dir`, a `--separate-git-dir` inside it, a `--bare` target that is
// the git dir or the main checkout itself, a re-init of the main checkout or of a worktree of it; every target canonicalised, one that
// cannot be resolved up front — a `..` segment behind a part that does not exist yet, or a symlink loop — refused rather than counted
// either way), while the value-taking options the subcommands carry (`--branch`, `--reference`,
// `--reference-if-able`, `--object-format`, `--ref-format`, `--ref-storage-format`, `--object-storage-format`, `--revision` among the rest) are consumed so a legit clone is not refused, and a plain `git init` in a
// scratch directory outside it creates a repository of
// the agent's own and is fine; and, defensively, when `core.bare` is set in the common config the main checkout stops having a working tree
// as far as git is concerned, the working-tree probes the guard builds on fail there, and the shim would fall open and run every command
// unguarded — it refuses every command instead, from the main checkout and from every linked worktree, and keeps only the read of that one
// key (`git config --get core.bare`) alive so the broken state stays visible and the message an agent sends the person carries the fact. The
// fourth gate refuses the remote and submodule subcommands whose write forms (`remote add/set-url/set-branches/rename/remove/rm`,
// `submodule add/init/update/sync/deinit`) land in that same common config, with the reason named: the owner pushes from the main checkout,
// so an agent changing `remote.<name>.url` there could redirect his push; the reads and an unrelated repository stay allowed. The
// gates run before the per-checkout allow-lines, since a write from the agent's own worktree reaches the shared files all the same; a probe
// that fails under the broken state is answered by the defensive refusal, not by a pass-through, because the common-dir probes are the ones
// that still answer when `core.bare` is set (only the working-tree probes fail).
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
# canon prints the canonical path of $1: an existing directory resolved through cd -P/pwd -P, a final symlink resolved through a bounded
# readlink loop (40 hops; a loop or an unresolvable link fails), and anything else through its nearest existing ancestor directory, so a
# .. segment and a symlink in the argument cannot steer a string-prefix comparison away from the path it really names. A path that carries
# a .. or . segment behind a component that does not exist yet cannot be resolved up front (git would create the missing part first and
# only then collapse the segment, so what the path names depends on what git creates), and canon fails on it rather than guess; every
# caller refuses on a failed canon instead of guessing.
canon() {
  cnpt=$1
  case "$cnpt" in
    /*) ;;
    *) cnpt=$PWD/$cnpt;;
  esac
  if [ "$cnpt" != "/" ]; then
    while [ "${cnpt%/}" != "$cnpt" ]; do cnpt=${cnpt%/}; done
  fi
  cnhops=0
  while [ -L "$cnpt" ]; do
    cnhops=$((cnhops + 1))
    [ "$cnhops" -le 40 ] || return 1
    cnlk=$(readlink -- "$cnpt" 2>/dev/null) || return 1
    case "$cnlk" in
      /*) cnpt=$cnlk;;
      *) cnpt=${cnpt%/*}/$cnlk;;
    esac
  done
  if [ -d "$cnpt" ]; then
    (CDPATH= cd -P -- "$cnpt" 2>/dev/null && pwd -P) || return 1
    return 0
  fi
  cnd=$cnpt
  cntail=
  while [ ! -d "$cnd" ]; do
    case "$cnd" in
      /) return 1;;
      */*) cncomp=${cnd##*/}; cnd=${cnd%/*};;
      *) return 1;;
    esac
    case "$cncomp" in
      ..|.) return 1;;
    esac
    cntail=/$cncomp$cntail
  done
  cndcan=$(CDPATH= cd -P -- "$cnd" 2>/dev/null && pwd -P) || return 1
  printf '%s%s' "$cndcan" "$cntail"
}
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
gdopt=
while [ $# -gt 0 ]; do
  case "$1" in
    --) pre="$pre --"; shift; break;;
    -C) if [ $# -ge 2 ]; then cd -- "$2" 2>/dev/null || { echo "aimebu: refused: git -C $2 cannot be entered." >&2; exit 1; }; shift 2; else echo "aimebu: refused: git -C without its directory cannot be classified." >&2; exit 128; fi;;
    -c) if [ $# -ge 2 ]; then pre="$pre -c $(sq "$2")"; cargs="$cargs -c $(sq "$2")"; shift 2; else echo "aimebu: refused: git -c without its name=value pair cannot be classified." >&2; exit 128; fi;;
    --git-dir|--work-tree|--namespace|--super-prefix) if [ $# -ge 2 ]; then pre="$pre $1 $(sq "$2")"; if [ "$1" = --git-dir ]; then gdopt=$2; fi; shift 2; else echo "aimebu: refused: git $1 without its value cannot be classified." >&2; exit 128; fi;;
    --git-dir=*) pre="$pre $(sq "$1")"; gdopt=${1#--git-dir=}; shift;;
    --work-tree=*|--namespace=*|--super-prefix=*) pre="$pre $(sq "$1")"; shift;;
    --config-env) if [ $# -ge 2 ]; then pre="$pre --config-env $(sq "$2")"; cargs="$cargs --config-env $(sq "$2")"; shift 2; else echo "aimebu: refused: git --config-env without its name=value cannot be classified." >&2; exit 128; fi;;
    --config-env=*) pre="$pre $(sq "$1")"; cargs="$cargs $(sq "$1")"; shift;;
    --attr-source) if [ $# -ge 2 ]; then pre="$pre --attr-source $(sq "$2")"; shift 2; else echo "aimebu: refused: git --attr-source without its value cannot be classified." >&2; exit 128; fi;;
    --attr-source=*|--exec-path=*|--list-cmds=*) pre="$pre $(sq "$1")"; shift;;
    --exec-path) pre="$pre --exec-path"; shift;;
    # The valueless global options, by name: anything else that starts with a dash is refused, because an option shifted as valueless
    # that really takes one would leave its value as the subcommand and every gate below would classify the wrong word (how
    # --attr-source HEAD config ... used to slip past every gate).
    -p|-P|-v|-h|--paginate|--no-pager|--bare|--no-replace-objects|--no-lazy-fetch|--no-optional-locks|--no-advice|--literal-pathspecs|--glob-pathspecs|--noglob-pathspecs|--icase-pathspecs|--version|--help|--html-path|--man-path|--info-path)
      pre="$pre $(sq "$1")"; shift;;
    -*) echo "aimebu: refused: git $1 is a global option the guard does not know, so it cannot tell whether it takes a value and cannot classify what follows; run the command without it, or tell the person in your home room if this one is what the task needs." >&2
      exit 128;;
    *) break;;
  esac
done
run() { eval "exec \"\$real\" $pre \"\$@\""; }
# The git dir the command names itself (--git-dir option or inherited GIT_DIR), the way the probes below must see the repository the
# caller's git will see: an alias defined in that repository's config only reaches the alias probe when the probe carries the same
# --git-dir, and a probe run without it from a directory with no repository answers nothing and used to pass the command through unguarded
# (how a git --git-dir=<main>/.git <alias> from a scratch directory ran a repository-config alias with real git). gdp is the absolute path,
# sq-quoted into gdpb for the eval'd alias probe (a path with a space must stay one word) and double-quoted at the direct probe sites.
gdp=
if [ -n "$gdopt" ]; then
  case "$gdopt" in
    /*) gdp=$gdopt;;
    *) gdp=$PWD/$gdopt;;
  esac
elif [ -n "$GIT_DIR" ]; then
  case "$GIT_DIR" in
    /*) gdp=$GIT_DIR;;
    *) gdp=$PWD/$GIT_DIR;;
  esac
fi
case "$gdp" in
  '') gdpb=;;
  *) gdpb="--git-dir=$(sq "$gdp")";;
esac
# aliasprobe resolves one alias the way the git the caller invoked will: through the -c and --config-env pairs the command line carries,
# each value single-quoted, so an alias value with spaces or a ! body reaches the probe as the one word it is (an unquoted cargs split the
# body into words and the probe never saw the alias the caller's git was about to run), and through the git dir the command names.
aliasprobe() { eval "\"\$real\" $gdpb $cargs config --get \"alias.\$1\""; }
stash_refused() {
  echo "aimebu: refused: git stash writes the stash, and the stash is shared by every worktree of the repository, so a pop can take another agent's entry and a push leaves yours where any agent can pop it. Commit a WIP on your own branch instead, or take a pristine copy with 'git archive <rev> | tar -x -C <scratch dir>', or read one file with 'git show <rev>:<path>'." >&2
  exit 128
}
alias_shell_refused() {
  echo "aimebu: refused: git $1 is the shell alias $2: an alias that starts with ! runs a shell command, and the git that shell runs is outside the shim's reach (git puts its own exec path first on PATH while an alias runs), so the guard refuses the alias instead of running it. Run the underlying git commands yourself." >&2
  exit 128
}
c=$1
origc=$1
[ -n "$c" ] || run "$@"
aliasused=
depth=0
while [ "$depth" -lt 5 ]; do
  case "$c" in
    stash) stash_refused;;
  esac
  alias=$(aliasprobe "$c" 2>/dev/null) || break
  [ -n "$alias" ] || break
  case "$alias" in
    # Refused here, before every pass-through below (the own-worktree line, the reviewer line, the repository-less classification and
    # the main-checkout branch alike): the alias would run a shell whose git is real git past the shim, so waiting for the per-checkout
    # lines let the own-worktree and repository-less branches execute it first.
    \!*) alias_shell_refused "$c" "$alias";;
  esac
  c=${alias%% *}
  aliasused=1
  depth=$((depth + 1))
done
# The cap must fail closed: when the loop leaves $c still an alias name (a chain longer than the cap), the caller's git would expand
# the rest of the chain itself, past the shim, so the invocation is refused instead of run (how a 6-hop chain to config wrote the
# common config). A chain the cap covers is resolved fully and classified normally.
if [ -n "$aliasused" ] && [ -n "$(aliasprobe "$c" 2>/dev/null)" ]; then
  echo "aimebu: refused: git $origc resolves through an alias chain longer than the guard follows, so the command the chain ends at was never classified; run the underlying git command yourself." >&2
  exit 128
fi
case "$c" in
  stash) stash_refused;;
esac
if [ -n "$aliasused" ]; then
  # A non-shell alias's own words never reach the config/init/clone/remote/submodule gates: the gates parse the argv the caller typed,
  # whose first word is the alias name, not the arguments the alias body carries (how a git -c 'alias.cb=config core.bare true' cb wrote
  # the common config). An alias that resolves — through chains — to one of these is refused outright rather than run with hidden
  # arguments the gates never saw; running the underlying command typed out is the way past it.
  case "$c" in
    config|init|clone|remote|submodule)
      echo "aimebu: refused: git $origc is an alias that resolves to git $c, and the guard classifies $c by the arguments the caller typed, not the ones the alias hides; run the underlying git $c command yourself." >&2
      exit 128;;
  esac
fi
envu="env -u GIT_DIR -u GIT_WORK_TREE -u GIT_INDEX_FILE -u GIT_COMMON_DIR -u GIT_CONFIG_GLOBAL -u GIT_CONFIG_SYSTEM -u GIT_CONFIG_COUNT"
owncd=$($envu "$real" -C "$AIMEBU_GUARD_CHECKOUT" rev-parse --path-format=absolute --git-common-dir 2>/dev/null) || run "$@"
# The repository this invocation acts on. When the command names a git dir itself (the --git-dir option or an inherited GIT_DIR) the
# probes must follow it: a git config with --git-dir at the protected git dir run from a scratch directory with no repository of its own
# would otherwise fail the probe here and pass through to real git unguarded. The probe runs with that git dir, and when it cannot
# answer the guard refuses instead of guessing — a git dir that does not resolve is exactly the one the command would act on. Without an
# explicitly named git dir a failed probe means the current directory holds no repository; the repository-wide gates below classify
# config, init and clone by the paths they name rather than by the current directory, so those three still pass through them there, and
# every other subcommand (which cannot reach the protected repository from a directory with no repository) goes through.
if [ -n "$gdopt" ] || [ -n "$GIT_DIR" ]; then
  if [ -n "$gdopt" ]; then expgd=$gdopt; else expgd=$GIT_DIR; fi
  case "$expgd" in
    /*) ;;
    *) expgd=$PWD/$expgd;;
  esac
  cd=$($envu "$real" --git-dir="$expgd" rev-parse --path-format=absolute --git-common-dir 2>/dev/null) || { echo "aimebu: refused: the git directory this command names ($expgd) does not answer, so the guard cannot classify it; run it from your worktree without --git-dir/GIT_DIR, or tell the person in your home room if it is what the task needs." >&2; exit 128; }
else
  cd=$($envu "$real" rev-parse --path-format=absolute --git-common-dir 2>/dev/null) || cd=
fi
owncdc=$(canon "$owncd") || { echo "aimebu: refused: the protected repository's git directory ($owncd) could not be resolved, so the guard cannot classify the command; tell the person in your home room." >&2; exit 128; }
inprot=
if [ -n "$cd" ]; then
  if [ "$cd" -ef "$owncd" ]; then inprot=1; else
    # Not the same file by identity, so the paths decide: canonicalised on both sides, and contained (the git dir itself or anything
    # inside it, an embedded repository's included) counts as the protected repository. An unrelated --git-dir resolves outside and
    # passes, which is the fix for the false refusal it used to draw.
    cdcan=$(canon "$cd") || { echo "aimebu: refused: the git directory this command acts on ($cd) could not be resolved, so the guard cannot classify it; tell the person in your home room." >&2; exit 128; }
    case "$cdcan" in
      "$owncdc"|"$owncdc"/*) inprot=1;;
    esac
  fi
fi
if [ -z "$inprot" ] && [ -n "$cd" ]; then
  # The invocation acts on a repository of its own (an unrelated --git-dir included): nothing below applies to it.
  run "$@"
fi
if [ -z "$inprot" ]; then
  # No repository resolved at all: config, init and clone are still classified, by the paths they name; everything else cannot reach
  # the protected repository from here and goes through.
  case "$c" in
    config|init|clone) ;;
    *) run "$@";;
  esac
fi
# Past this line the invocation acts on the protected repository, from its main checkout or any of its linked worktrees — reached from a
# repository-less current directory too, when the command names the git dir itself — and the gates below
# are repository-wide: the common config is one file for the main checkout and every worktree, so a config write one worktree makes lands in
# the main checkout's .git/config and changes git's behavior everywhere at once. One such write set core.bare=true there and broke every git
# command in the main checkout; the writer was not proven, and a scratch directory with no .git of its own under a worktree is one route,
# because git config there walks up to the worktree's common config. The gates run before the per-checkout allow-lines further down, since a
# write from the agent's own worktree reaches the shared files all the same.
lower() { printf '%s' "$1" | tr '[:upper:]' '[:lower:]'; }
# cfgword records one positional as the key-ish word it is: cfgkey keeps the first one (with a value spelled into it split off), and
# cfgkeyhit marks every positional whose key part is core.bare or core.worktree (git matches section and key case-insensitively), so a
# value-taking option the parser does not know cannot mislabel the key and wave the two through.
cfgword() {
  cfgw=${1%%=*}
  [ "$cfgw" = "$1" ] || cfgeq=1
  if [ -z "$cfgkey" ]; then cfgkey=$1; fi
  case "$(lower "$cfgw")" in
    core.bare|core.worktree) cfgkeyhit=1;;
  esac
}
# cfgparse classifies the arguments after "config": cfgact is read or write (a named action flag decides; the flagless default form is a
# write when it names a key and a value — two positionals, or one with the value spelled into it — and a read when it names a key alone,
# which is the get form), cfgkey the first key-ish positional, cfgfile the --file target and cfgscope the
# --global/--system/--worktree/--local scope. The values of the options that take one are consumed so they are not mistaken for
# positionals. git 2.98's subcommand forms are classified too: the first positional being get or list makes the invocation a read, set,
# unset, add, replace-all, rename-section, remove-section or edit a write, with the key in the positionals after the action word; an
# unknown first positional stays a key of the flagless form. An option whose value is missing (a truncated --file, --blob, --default or
# --type) cannot be classified, and the parser refuses instead of looping or passing through.
cfgparse() {
  cfgact=; cfgkey=; cfgfile=; cfgscope=; cfgn=0; cfgeq=; cfgkeyhit=
  shift
  p=0
  while [ $# -gt 0 ]; do
    if [ "$p" = 1 ]; then
      cfgn=$((cfgn + 1))
      cfgword "$1"
      shift
      continue
    fi
    case "$1" in
      --) p=1; shift;;
      -f|--file) if [ $# -ge 2 ]; then cfgfile=$2; shift 2; else echo "aimebu: refused: git config --file without its path cannot be classified." >&2; exit 128; fi;;
      --file=*|-f=*) cfgfile=${1#*=}; shift;;
      --blob|--default|--type) if [ $# -ge 2 ]; then shift 2; else echo "aimebu: refused: git config $1 without its value cannot be classified." >&2; exit 128; fi;;
      --blob=*|--default=*|--type=*) shift;;
      --get|--get-all|--get-regexp|--get-urlmatch|--get-color|--get-colorbool|--list|-l)
        if [ -z "$cfgact" ]; then cfgact=read; fi
        shift;;
      --unset|--unset-all|--add|--replace-all|--rename-section|--remove-section|--edit|-e)
        cfgact=write; shift;;
      --global|--system|--worktree|--local) cfgscope=$1; shift;;
      -*|--*) shift;;
      *)
        if [ "$cfgn" = 0 ]; then
          case "$1" in
            get|list) if [ -z "$cfgact" ]; then cfgact=read; fi; shift; continue;;
            set|unset|add|replace-all|rename-section|remove-section|edit)
              if [ -z "$cfgact" ]; then cfgact=write; fi; shift; continue;;
          esac
        fi
        cfgn=$((cfgn + 1))
        cfgword "$1"
        shift;;
    esac
  done
  if [ -z "$cfgact" ]; then
    if [ "$cfgn" -ge 2 ]; then cfgact=write; fi
    if [ "$cfgn" = 1 ]; then
      if [ -n "$cfgeq" ]; then cfgact=write; else cfgact=read; fi
    fi
  fi
}
if [ "$c" = config ]; then
  cfgparse "$@"
fi
# The defensive half. When core.bare is set in the common config, the main checkout stops having a working tree as far as git is concerned,
# so the probes the rest of the guard builds on (rev-parse --show-toplevel) fail there and the shim would fall open and run every command
# unguarded, the tree-writing ones included. It refuses instead: every command, from the main checkout and from every linked worktree, with
# one exception — the read of that single key stays possible, so the broken state itself stays visible and an agent can still tell the
# person exactly what is wrong.
bare=$($envu "$real" -C "$AIMEBU_GUARD_CHECKOUT" config --get core.bare 2>/dev/null) || bare=
case $bare in
  [Tt][Rr][Uu][Ee]|[Yy][Ee][Ss]|[Oo][Nn]|1)
    if [ "$c" = config ] && [ "$cfgact" = read ] && [ "$(lower "$cfgkey")" = core.bare ]; then
      run "$@"
    fi
    echo "aimebu: refused: core.bare is set in the protected repository's common config ($owncd/config), so every git command in its checkouts fails and the guard cannot classify them; tell the person in your home room. The one command the guard still runs is reading that key: git config --get core.bare." >&2
    exit 128;;
esac
# Every git config write whose target is the protected repository's common config is refused: the default and --local forms (the common
# config is what a worktree writes), and a --file whose target resolves into the git dir — the common config file itself, or any path
# inside the git dir for the core.* keys. --global and --system write outside the repository and stay allowed while their environment
# targets (GIT_CONFIG_GLOBAL, GIT_CONFIG_SYSTEM) do not name a path inside the git dir — one that does is refused, because the
# environment can point the allowed scopes at the protected config; --worktree writes the per-worktree config and stays allowed; every
# read stays allowed. A write of core.bare or core.worktree is refused on any route into the repository's config files, whatever the
# current core.bare value is, because those two keys decide what the main checkout's working tree even is; every positional is scanned
# for the two keys, so an option the parser does not know cannot mislabel them past the check.
if [ "$c" = config ] && [ "$cfgact" = write ]; then
  cfgcommon=; cfgprot=
  if [ -n "$cfgfile" ]; then
    cfgc=$(canon "$cfgfile")
    if [ -z "$cfgc" ]; then
      echo "aimebu: refused: git config --file $cfgfile names a path the guard cannot resolve, so it cannot classify the write; tell the person in your home room if this one is what the task needs." >&2
      exit 128
    fi
    case "$cfgc" in "$owncdc"|"$owncdc"/*) cfgprot=1;; esac
    # Identity too: the same file by device and inode is the common config whatever the path spelling, a symlink included.
    [ "$cfgc" -ef "$owncd/config" ] && { cfgcommon=1; cfgprot=1; }
  else
    case "$cfgscope" in
      --global|--system)
        if [ "$cfgscope" = --global ]; then cnenv=GIT_CONFIG_GLOBAL; else cnenv=GIT_CONFIG_SYSTEM; fi
        eval "cnval=\$$cnenv"
        if [ -n "$cnval" ]; then
          cnct=$(canon "$cnval")
          if [ -z "$cnct" ]; then
            echo "aimebu: refused: $cnenv=$cnval names a path the guard cannot resolve, so it cannot classify this git config --global/--system write; tell the person in your home room if this one is what the task needs." >&2
            exit 128
          fi
          case "$cnct" in "$owncdc"|"$owncdc"/*) cfgcommon=1; cfgprot=1;; esac
          [ "$cnct" -ef "$owncd/config" ] && { cfgcommon=1; cfgprot=1; }
        fi;;
      --worktree) cfgprot=1;;
      *) cfgcommon=1; cfgprot=1;;
    esac
  fi
  if [ -n "$cfgkeyhit" ] && [ -n "$cfgprot" ]; then
    echo "aimebu: refused: git config $cfgkey changes what the main checkout's working tree is, for the protected repository and every worktree of it, and one write of it is how the main checkout was once broken; tell the person in your home room." >&2
    exit 128
  fi
  if [ -n "$cfgcommon" ]; then
    echo "aimebu: refused: git config would write the common config of the protected repository ($owncd/config), which every worktree of the project shares; one write there changes git's behavior in the main checkout and in every worktree. Read all you like; write with 'git config --global', a '-c key=value' argument on the command itself, or 'git config --file <path outside the repository>'." >&2
    exit 128
  fi
fi
# git remote and git submodule get the same repository-wide gate as the config gate, for the same shared file: remote add/set-url/
# set-branches/rename/remove/rm and submodule add/set-url/update/sync/deinit write the common config (remote.<name>.url and
# submodule.<name>.url and friends live there for every worktree), and the owner pushes from the main checkout, so an agent changing a
# remote or submodule URL there could redirect his push. The gate sits before the per-checkout allow-lines, so no route — the main
# checkout, a linked worktree, --git-dir, GIT_DIR, -C — reaches real git first; an unrelated repository already ran above. The first word
# after the subcommand that is not an option decides: git remote's only pre-subcommand options are the valueless -v/--verbose, the write
# words all come first in every form the two subcommands take, and a value that spells a write word is not a shape their grammar
# produces. submodule init is refused conservatively too: a bare 'submodule update' without --init does not write the common config, but
# --init does, and telling one from the other needs argument parsing the gate does not do. Everything else — the reads (remote, remote
# -v, remote show, remote get-url, submodule status, submodule foreach, submodule set-branch, which writes .gitmodules in the working
# tree, not the common config) and an unclassifiable word — runs.
if [ "$c" = remote ] || [ "$c" = submodule ]; then
  remact=read
  remi=1
  for remw in "$@"; do
    if [ "$remi" = 1 ]; then remi=2; continue; fi
    case "$remw" in
      -*) continue;;
    esac
    case "$c:$remw" in
      remote:add|remote:set-url|remote:set-branches|remote:rename|remote:remove|remote:rm) remact=write;;
      submodule:add|submodule:init|submodule:update|submodule:set-url|submodule:sync|submodule:deinit) remact=write;;
    esac
    break
  done
  if [ "$remact" = write ]; then
    echo "aimebu: refused: git $c $remw writes the common config of the protected repository ($owncd/config) — remote.<name>.url and submodule.<name>.url and friends live there for every worktree — and the owner pushes from the main checkout, so an agent changing a remote or submodule URL there could redirect his push. Read all you like; tell the person in your home room if the change is what the task needs." >&2
    exit 128
  fi
fi
# git init and git clone are refused when the git directory they would use resolves into the protected repository's git dir: a plain git
# init in a scratch directory that is not inside it creates a repository of its own and is fine, while an init or clone aimed at the
# protected git dir (an explicit GIT_DIR or --git-dir, a --separate-git-dir inside it, a --bare target that is the git dir or the main
# checkout itself, a re-init of the main checkout or of a worktree of it) would write its config there. Every target is compared
# canonicalised, so a .. segment or a symlink cannot steer the comparison away from the git dir it really names, and a target that cannot
# be resolved up front (a .. segment behind a part that does not exist yet — git would create the missing part first and only then collapse
# the segment — or a symlink loop) is refused rather than counted either way. A target the parser cannot pin down (more positionals
# than the subcommand takes, an unrecognized
# option's value swallowed as one) is refused rather than guessed at; the value-taking options the subcommands carry (--branch,
# --reference, --reference-if-able, --object-format, --ref-format, --ref-storage-format, --object-storage-format, --revision among the
# rest) are consumed in their separate and = forms, so a legit clone with --branch or init with --ref-format is not refused.
inprotected() {
  cnipt=$(canon "$1")
  if [ -z "$cnipt" ]; then return 0; fi
  case "$cnipt" in "$owncdc"|"$owncdc"/*) return 0;; esac
  return 1
}
initparse() {
  initn=0; initpos1=; initpos2=; initbare=; initsep=
  shift
  p=0
  while [ $# -gt 0 ]; do
    if [ "$p" = 1 ]; then
      initn=$((initn + 1))
      if [ -z "$initpos1" ]; then initpos1=$1; elif [ -z "$initpos2" ]; then initpos2=$1; fi
      shift
      continue
    fi
    case "$1" in
      --) p=1; shift;;
      --bare|--mirror) initbare=1; shift;;
      --template|--separate-git-dir|-b|--initial-branch|-o|--origin|-u|--upload-pack|--depth|--shallow-since|--shallow-exclude|-c|--config|-j|--jobs|--filter|--server-option|--bundle-uri|--branch|--reference|--reference-if-able|--object-format|--ref-format|--ref-storage-format|--object-storage-format|--revision)
        if [ $# -ge 2 ]; then
          if [ "$1" = --separate-git-dir ]; then initsep=$2; fi
          shift 2
        else
          break
        fi;;
      --separate-git-dir=*) initsep=${1#*=}; shift;;
      --ref-format=*|--ref-storage-format=*|--object-format=*|--object-storage-format=*) shift;;
      -*|--*) shift;;
      *)
        initn=$((initn + 1))
        if [ -z "$initpos1" ]; then initpos1=$1; elif [ -z "$initpos2" ]; then initpos2=$1; fi
        shift;;
    esac
  done
}
case "$c" in
  init|clone)
    initparse "$@"
    initrefuse=
    initinside=
    initunres=
    initunclear=
    inhit() {
      inprotected "$1" || return 1
      initrefuse=1
      if [ -n "$cnipt" ]; then initinside=1; else initunres=1; fi
    }
    if [ "$c" = init ]; then
      if [ "$initn" -gt 1 ]; then initrefuse=1; initunclear=1; fi
      if [ -n "$initpos1" ]; then
        inittgt=$initpos1
      else
        # No directory given: git init works on the current directory only, creating ./.git there when there is none (it never walks up to
        # the repository a parent directory holds), so the git dir it would use is the current directory's own.
        inittgt=$PWD
      fi
    else
      if [ "$initn" -gt 2 ]; then initrefuse=1; initunclear=1; fi
      if [ -n "$initpos2" ]; then
        inittgt=$initpos2
      elif [ -n "$initpos1" ]; then
        inittgt=$initpos1
        while [ "${inittgt%/}" != "$inittgt" ]; do inittgt=${inittgt%/}; done
        case "$inittgt" in */*) inittgt=${inittgt##*/};; esac
        case "$inittgt" in *.git) inittgt=${inittgt%.git};; esac
      fi
    fi
    if [ -n "$inittgt" ]; then
      case "$inittgt" in
        /*) ;;
        *) inittgt=$PWD/$inittgt;;
      esac
    fi
    if [ -n "$inittgt" ]; then
      inhit "$inittgt" || true
      inhit "$inittgt/.git" || true
      if [ -f "$inittgt/.git" ]; then
        initwt=$(sed -n 's/^gitdir: //p' "$inittgt/.git" 2>/dev/null)
        if [ -n "$initwt" ]; then
          case "$initwt" in
            /*) ;;
            *) initwt=$inittgt/$initwt;;
          esac
          inhit "$initwt" || true
        fi
      fi
    fi
    if [ -n "$gdopt" ] || [ -n "$GIT_DIR" ]; then
      if [ -n "$gdopt" ]; then initgd=$gdopt; else initgd=$GIT_DIR; fi
      case "$initgd" in
        /*) ;;
        *) initgd=$PWD/$initgd;;
      esac
      inhit "$initgd" || true
    fi
    if [ -n "$initsep" ]; then
      case "$initsep" in
        /*) ;;
        *) initsep=$PWD/$initsep;;
      esac
      inhit "$initsep" || true
    fi
    if [ -n "$initrefuse" ]; then
      if [ -n "$initinside" ]; then
        echo "aimebu: refused: git $c would put a git directory inside the protected repository's git dir ($owncd), where its config would become part of the repository every worktree shares. A scratch repository of your own is fine anywhere outside that git dir; tell the person in your home room if this one is what the task needs." >&2
      elif [ -n "$initunres" ]; then
        echo "aimebu: refused: git $c names a target the guard cannot resolve up front (a .. segment behind a part that does not exist yet, or a symlink loop), so it cannot tell where the git directory would land and refuses rather than guess; spell the target as a plain existing path outside the protected git dir, or tell the person in your home room if this one is what the task needs." >&2
      else
        echo "aimebu: refused: git $c carries more directory arguments than the guard can classify (an option the guard does not know may have swallowed one), so it cannot tell where the git directory would land; run it with the option forms the guard knows, or tell the person in your home room if this one is what the task needs." >&2
      fi
      exit 128
    fi;;
esac
if [ -n "$gdp" ]; then
  # The probes carry the named git dir; one that does not answer here is refused, not passed through — the common-dir probe above
  # already refused a git dir that does not resolve, so a failure here is the same unclassifiable case.
  here=$("$real" --git-dir="$gdp" rev-parse --path-format=absolute --show-toplevel 2>/dev/null) || { echo "aimebu: refused: the git directory this command names ($gdp) does not answer, so the guard cannot classify it; run it from your worktree without --git-dir/GIT_DIR, or tell the person in your home room if it is what the task needs." >&2; exit 128; }
  own=$($envu "$real" -C "$AIMEBU_GUARD_CHECKOUT" rev-parse --path-format=absolute --show-toplevel 2>/dev/null) || run "$@"
  gd=$("$real" --git-dir="$gdp" rev-parse --path-format=absolute --git-dir 2>/dev/null) || { echo "aimebu: refused: the git directory this command names ($gdp) does not answer, so the guard cannot classify it; run it from your worktree without --git-dir/GIT_DIR, or tell the person in your home room if it is what the task needs." >&2; exit 128; }
else
  here=$("$real" rev-parse --path-format=absolute --show-toplevel 2>/dev/null) || run "$@"
  own=$($envu "$real" -C "$AIMEBU_GUARD_CHECKOUT" rev-parse --path-format=absolute --show-toplevel 2>/dev/null) || run "$@"
  gd=$("$real" rev-parse --path-format=absolute --git-dir 2>/dev/null) || run "$@"
fi
if [ -n "$GIT_INDEX_FILE" ]; then
  case "$GIT_INDEX_FILE" in
    /*) idx=$GIT_INDEX_FILE;;
    *) idx=$PWD/$GIT_INDEX_FILE;;
  esac
  [ "$idx" -ef "$gd/index" ] || { echo "aimebu: refused: GIT_INDEX_FILE=$idx is not the index of $here, and an agent never writes another checkout's index. Work in your task worktree: $own" >&2; exit 128; }
fi
if [ -n "$AIMEBU_GUARD_REVIEWER" ]; then
  # The reviewer's own-checkout exemption is a linked worktree's alone, exactly as for the worker below, and only while the
  # server's own-worktree fact grants it: AIMEBU_GUARD_OWN_WORKTREE is a tri-state (unset on an older server's
  # delivery, 1 or 0 on a newer one), the exemption stands when it is unset — the permissive fallback an older server's
  # delivery must keep — or when it names exactly 1, and any set value other than 1 (a 0, an empty one, garbage) closes it,
  # so the gate reads = 1 and never fails open on a value it does not know. When it names 0 the server has said this
  # checkout is not the reviewer's
  # own worktree (a sweep pointed the reviewer back at the room's shared worktree, which is a linked worktree of the project
  # and would otherwise pass the two -ef tests), so nothing is exempt there. The main checkout is never the reviewer's to
  # change, even when it is the checkout the guard named for it (a reviewer that was given no worktree of its own shares
  # the room's checkout). A linked worktree is told apart by its git directory (per-worktree) differing from the common one.
  [ "${AIMEBU_GUARD_OWN_WORKTREE-1}" = 1 ] && [ "$here" -ef "$own" ] && [ ! "$gd" -ef "$cd" ] && run "$@"
  if [ "$here" -ef "$own" ]; then
    if [ ! "$gd" -ef "$cd" ]; then
      refused() { echo "aimebu: refused: $here is a linked worktree the server has not made yours (the own-worktree fact does not grant it), and a reviewer never changes a checkout that is not its own worktree: the room's worktree belongs to its worker. Work in a temporary clone of your own checkout under a scratch directory, and run git $1 there." >&2; exit 128; }
    else
      refused() { echo "aimebu: refused: $here is the project's main checkout, and a reviewer never changes its working files, index, HEAD or a branch there with git $1. Work in a temporary clone of your own checkout under a scratch directory, and run git $1 there." >&2; exit 128; }
    fi
  else
    refused() { echo "aimebu: refused: git $1 would change the working files or index of $here, which is not your checkout, and a reviewer never changes another checkout's files or index. Your own checkout is $own." >&2; exit 128; }
  fi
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
  alias=$(aliasprobe "$cmd" 2>/dev/null) || break
  [ -n "$alias" ] || break
  case "$alias" in
    \!*) refused "$cmd (the alias runs a shell command, not a git subcommand)";;
  esac
  cmd=${alias%% *}
  case "$cmd" in
    remote|submodule)
      echo "aimebu: refused: git $cmd reached through an alias here, and the guard classifies remote and submodule by the arguments the caller typed, not the ones the alias hides; run the underlying git $cmd command yourself." >&2
      exit 128;;
  esac
  depth=$((depth + 1))
done
# The same fail-closed cap as the first loop: a chain longer than the guard follows ends at a command the guard never classified, and
# the caller's git would expand the rest past the shim (how a 6-hop chain to checkout switched the main checkout's branch).
if [ -n "$(aliasprobe "$cmd" 2>/dev/null)" ]; then
  echo "aimebu: refused: git $1 resolves through an alias chain longer than the guard follows, so the command the chain ends at was never classified; run the underlying git command yourself." >&2
  exit 128
fi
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
