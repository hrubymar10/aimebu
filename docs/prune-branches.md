# prune-branches

`aimebu prune-branches` removes the worktrees and branches of closed rooms. A person or the project lead runs it; it is a dry
run unless `--apply` is given.

## Usage

```sh
aimebu prune-branches [--repo <path>] [--apply] [--held]
```

- `--repo` is the project checkout. Without it the command uses the main checkout of the repository it runs in (the parent of
  `git rev-parse --git-common-dir`), so running it from inside a room worktree still finds `<repo>/.aimebu/worktrees`.
- `--apply` deletes what the dry run lists.
- `--held` also considers `held/*` branches.

Which rooms are closed comes from the running server through
`GET /api/doctor/closed-rooms` (see [api](api.md)), authenticated with the
doctor key in `<config root>/server/doctor.key` and answered from the server's
own store, the root `AIMEBU_CONFIG_DIR` resolves to (the same root as
`aimebu prune`); `--repo` only selects the git repository. The command never
opens the server database: a second process opening the SQLite file while the
server runs can take the server down. With no server reachable, no doctor key,
or a server too old to answer the route, nothing is pruned: the command says so
on stderr and exits non-zero.

## What it removes

- **Worktrees** under `<repo>/.aimebu/worktrees/<room id>` of closed rooms, with non-force worktree removal through the confined
  atomic path: the folder is moved to hidden `.aimebu/worktrees/.trash-<id>`, its exact confined Git worktree admin entry is
  unregistered (or a confined `git worktree prune` fallback runs), and the hidden trash is deleted; a locked worktree is refused
  and left untouched. A worktree with tracked changes, untracked files, or a nested repository is listed as
  `Skip preserved worktree` with the reason; a directory that is not a git worktree of its own is listed as
  `Skip non-worktree directory`. Neither is touched, and ignored files are removed with the worktree. The merged rule below is
  the close-time sweep's (the sweep also keeps ignored files outside reclaimable build dirs), and the branch step keeps every
  branch with a commit that is not on master.
- **Room branches** `aimebu/<room id>` of closed rooms, when every commit that is not on master by SHA has the same
  `git patch-id` as a commit on master (pins are cherry-picked, so the SHAs differ). The patch-ids of master are computed once per
  run, and only when a branch needs them.
- **`held/*` branches**, only with `--held`, under the same patch-id rule.

The room id keeps its `room_` prefix: the branch is `aimebu/room_<ulid>`, the directory `room_<ulid>`.

## What it never removes

`master`, tags, `int/*`, the main checkout, any branch with a commit that is not on master, and any branch checked out in a
worktree that is not itself being removed in the same run. The checked-out set is read from `git worktree list --porcelain`
(which prints `branch refs/heads/<name>`), covers the main checkout, and a failure to read it stops the run. A branch checked
out in a dirty or unlisted worktree is therefore skipped, and the next run takes it once that worktree is gone.

## Deleting a branch

`git branch -d` first. It refuses a cherry-picked pin (not merged into HEAD), and the command never falls back to `-D`.
Instead it re-reads the checked-out set and runs `git update-ref -d refs/heads/<name> <tip>` with the tip the report judged:
a branch that moved since the report is left alone.

## Output

```text
Dry-run report:
Prune worktree: /repo/.aimebu/worktrees/room_01M9...
Skip preserved worktree: /repo/.aimebu/worktrees/room_01M9... (1 uncommitted or generated files)
Skip non-worktree directory: /repo/.aimebu/worktrees/room_01M9...
Orphan worktree: /repo/.aimebu/worktrees/leftover
Prune branch: aimebu/room_01M9...
Skip branch (checked out, or commits not all on master): aimebu/room_01M9...
```

`Orphan worktree:` lines come from the server's unowned worktree scan (the
same list Health's Disk section shows) and are informational: this command
does not remove orphan folders, even with `--apply`; remove one from Health or
with `DELETE /api/projects/{project}/orphan-worktrees`.

With `--apply`, each removal prints `Removed worktree:` and each branch `Deleted branch:`; a worktree the predicate preserves
prints `Preserved worktree:` with its reason and its branch is reported skipped, and a failure prints to stderr and the run goes on.

## Close-time removal

When a task room's closure finishes, the server runs this same worktree removal itself: the dispatcher's sweep, a few rooms at a
time, with the supervisor's keep rules (see [supervisor](supervisor.md), "Worktree removal"). It adds two gates this command does not
apply to worktrees: no agent checkout may still use the worktree, and the room branch must be merged into its base — every
commit on the branch that the base lacks has a patch-equivalent commit in the base (`git cherry` prints no `+` line; a
cherry-picked or re-created pin counts, a squash of several commits does not). The branch counts as merged when any of these
bases carries every commit: the recorded base when it still names a local branch, the branch the project folder has checked
out, and origin's default branch; a candidate that does not resolve is skipped. Unlike this command, which removes ignored
files with the worktree, the sweep keeps a closed room's worktree for an ignored file outside the project's reclaimable build
dirs (and removes it for ignored build output in them), so a scratch file is not lost there.
When the sweep keeps a preserved closed room's worktree, it still reclaims its ignored build dirs and logs each under
`worktree_build`; the daily cleanup does the same for preserved closed rooms and unused orphans older than 24 hours. What the removal would keep, or cannot decide
(a machine away or too old for
worktree operations), stays for a later pass. Only the worktree goes; the branch is never touched (`held/*` included), so
branch pruning remains this command's job and reopening a room still restores its worktree.
