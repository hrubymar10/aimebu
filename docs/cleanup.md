# Cleanup and disk usage

The server owns what aimebu leaves on disk: it makes a Git worktree for each
task room, prunes what nothing points at, removes old attachment files, and
shows where the space goes in **Health**. In 2.0 the cleanup only removes safe
things: **it never deletes a message or a room, and its own routine never
removes a worktree** (the close-time sweep does that; see below). Its record
of what it removed is called the *cleanup
log*; it is not part of any conversation.

## Worktrees

Each project has a **worktree mode** (the home room's settings → Project, `worktree_mode` on
`PUT /api/projects/{project}/settings`):

- `auto` (the default): agents in a task room work in their own checkout,
  `<project>/.aimebu/worktrees/<room-id>` on branch `aimebu/<room-id>`, made
  from the base ref. It applies to task rooms **created after** the setting
  took effect (the migration, or the moment it was switched on), so a room
  that already works in the project folder is never split. It is a
  convenience: if the worktree cannot be made for any reason (the folder is
  not the root of a Git repository, the repository has no commits yet, a
  branch or path is in the way, the supervisor is too old), the agent works
  in the project folder and the half-made request is dropped, so nothing is
  left pending on the room. An explicit request (`worktree:true` on room
  creation or spawn) still reports the failure.
- `off`: every room uses the project folder, as before.

The **first spawn into a task room decides** where its agents work, and the
decision stays (`room.checkout_mode`: `worktree` or `project_folder`). A
repository that gets its first commit after an agent fell back to the project
folder therefore does not give the next agent a worktree and split the room; an
explicit worktree request is the person's choice and does change it.

Before a spawn uses a task room's existing worktree, a clean checkout on
another local branch is switched back to the room branch `aimebu/<room-id>`
with a non-force checkout; the branch it was on is kept with all its commits.
A checkout with uncommitted, untracked or ignored work (other than aimebu's
own runtime files), a changed or populated submodule or an embedded
repository, a detached `HEAD`, an active agent or queued/running command in
the folder, or its room branch already checked out in another worktree is
refused with 409 `branch_conflict` (or `worktree_in_use` / `worktree_owned`
from the worktree guard) and left unchanged; the message names the checkout
path, the current branch and the room branch, and says how to clear the
refusal (commit, discard or remove the work, check out a named branch at a
detached commit, or wait for the active work to finish). A failed or
cancelled checkout reports the resulting state and makes no rollback promise.
A remote supervisor applies this only when it advertises
`supports_worktree_ensure_guard`; an older supervisor keeps its
`branch_conflict` refusal. The close sweep reads the checkout's branch shape
instead of refusing a worktree on another branch; its rules are under "The
close sweep and the agent worktree sweep" below.

The lead's home room always uses the project folder.

Any number of agents may share a room checkout or the project folder. The Git
worktree option separates task-room files when chosen; it is not required to
start another worker. If the project folder is not a Git repository, agents
work in that folder without a worktree.

Multiple projects may use the same folder on one machine. Each has its own
checkout record there, and agents in either project can start in that folder.

Existing agent-specific worktrees are still listed in Health and can be removed
there or with `DELETE /api/agents/{agent}/worktree`. A clean, merged worktree
is removed (an unpopulated submodule's empty folder does not count as work).
Whatever the removal cannot prove clean is preserved unless the person uses
`force` and confirms `REMOVE <name>`: uncommitted or unmerged work; a changed
submodule, a submodule folder that is not empty, or a submodule checked out
earlier (its repository left in the worktree's git dir under `modules/`); a
`.git` anywhere below the top level; a path the check cannot read; and a tree
of more than 200,000 entries, which it does not walk to the end (`too many
files to check`). A running agent's worktree cannot be
removed (`worktree_in_use`). After removal, that agent uses its room's checkout.

Once a removal has passed its safety checks, it moves the worktree folder to a
hidden `.aimebu/worktrees/.trash-<id>` entry and requires the original path to
be absent before continuing. It unregisters only the exact matching Git
worktree admin entry whose recorded `gitdir` (resolved against the admin entry
folder when relative) resolves under this project's own
`.aimebu/worktrees/` folder, checking `<common>/worktrees/*/gitdir` through
real directories and symlink-free paths and failing closed when a registration
points elsewhere or the admin folder is not a real directory; a locked
worktree is refused for both force modes and left untouched, and a target
`.git` pointer resolving outside `<common>/worktrees/` is refused. Every path
comparison here judges the resolved real locations (symlinks resolved on the
longest existing prefix), so the same real folder spelled through an alias or
mount of the project root passes and a path that really escapes — through a
symlink planted inside — is still refused. When no exact
entry matches, stale registrations are cleaned with `git worktree prune
--expire=now` only after proving every prunable entry lies inside that folder;
a person's outside worktree registration is never pruned. The hidden trash is
then deleted and both the original path and the trash are checked absent. If
deleting the trash fails, the original path stays absent, the hidden trash
remains on disk (reserved, never listed or removed as an orphan), and the
removal reports an error instead of success; the next locked mutating worktree
operation sweeps leftover `.trash-*` directories under the worktree lock,
leaving any trash named by a live operation marker, or whose marker cannot be
read, alone. `.trash-` names are reserved and are never listed as orphan
worktrees.

**The daily cleanup never removes a worktree.** The server removes one on its
own once, outside this routine: when a task room's closure finishes, a sweep
runs a removal close to the manual one (without `force`, with the keep rules
of [the supervisor](supervisor.md)) on a
closed room's worktree when no agent checkout uses it and the removal can
prove the worktree clean: a proven-clean worktree is removed even when its
branch is unmerged or no base can be named, because the branch keeps every
commit and reopening the room re-adds the worktree from it, and the recorded
reason says which held (`branch unmerged; worktree reclaimed, branch kept`, or
`base branch unknown; worktree reclaimed, branch kept`). A queued or running command whose working directory sits
inside the worktree holds it the same way an active agent checkout does, and a
guard that reports an active agent or command in the folder — or another room
or agent record that owns it — leaves the row exactly as it was, with no
record and no room notice, for a later pass: a command that ends frees the
worktree for the ordinary removal on its own. Unlike a manual removal, the sweep does not keep a
worktree for ignored build output in a directory the project lists in its
"reclaimable build dirs" setting (default `target`, `node_modules`, `dist`,
`build`, `.venv`, `__pycache__`, `.gradle`; a nested `node_modules` counts), so
a built closed room is removed instead of piling up. Only directory components
match: an ignored regular file whose own name equals a listed directory name,
such as a file named `build`, is not build output and keeps the worktree. Any
other ignored file,
including a loose scratch file directly under `.aimebu/`, keeps it, and the
preserved reason names those files' size and first paths so a person can clean
them up by hand. Ignored content under the shared sweep-exempt list
(`runtimeignore.SweepIgnoredDirs`: `.aimebu/tmp/`, `.aimebu/scratch/` and
`.aimebu/logs/`) is the exception: the sweep reclaims it instead of keeping
the worktree for it, while the scratch inspection still lists it. An ignored
regular file directly in `.aimebu/` named like one of those directories is
still a loose scratch file and keeps the worktree. For a **manual** removal, the branch counts as merged when
every commit the branch has that the base lacks has a patch-equivalent commit
in the base (`git cherry` prints no `+` line), so a cherry-picked or
re-created pin counts; the check passes when `git cherry` prints no `+` line
against any of the recorded base (when it still names a local branch), the
branch the project folder has checked out, or origin's default branch. Before
the patch-id check, exact tree-SHA equality (`git rev-parse <rev>^{tree}`)
counts the branch as merged when its tree is the tree of the recorded base
commit or of any resolved base tip: a branch that reverts its changes, carries
only an empty commit, or reaches the same tree as the base by different
commits counts, and comparing with the recorded base commit also catches a
branch with no net change after the base has moved on. A squash of several
commits still has no matching patch-id, so a manual removal keeps the worktree
unless its resulting tree equals the base tree; a branch that merged the base
into itself after its patch landed can likewise still show a `+` line. Those
patch-id limits stay documented rather than guessed at from commit subjects.
The close sweep and the agent worktree sweep do not ask the merge question as
a gate: they remove every proven-clean worktree and word the recorded reason
from the same checks the manual removal uses, so a branch whose merge neither
the tree equality nor the patch-id rules above can prove is still removed, with
`branch unmerged; worktree reclaimed, branch kept` when a base candidate exists
and `base branch unknown; worktree reclaimed, branch kept` when none resolves.
What the removal cannot prove clean, or cannot decide (a machine away, a
supervisor too old for worktree operations), stays for a later pass, recorded
as `preserved` with its reason or left `ready`. The closed-room removal reads
the checkout's branch shape instead of refusing every HEAD that is not the
room branch. A repository of another kind at the path is refused outright
(`path_exists`, the same identity check a spawn's ensure applies first) and
nothing in it is reclaimed. A Git operation in progress in the checkout — a
paused rebase, a merge, a cherry-pick, a revert, a bisect — keeps the worktree
as `preserved` with the reclaim of the build output, as do a detached `HEAD`
whose commit no local branch holds (`git for-each-ref --contains` over local
branches only: tags, remote-tracking refs and stashes do not count as
reachable), a `HEAD` on an unborn branch, a `HEAD` whose ref is not a local
branch, and a `HEAD` that cannot be read. A proven-clean worktree on another
named local branch is removed — both branches keep every commit, and the
reason says so (`on branch <name>; worktree reclaimed, branches kept`) — as is
one detached at a commit a local branch holds. A worktree on another branch
that still holds work the keeps name (uncommitted files, an ignored
non-build file such as `tmp/`) stays `preserved` and only loses its build
directories, so the preserved row count does not drop to zero. The path
occupied by something the worktree is not stays a refusal recorded as
`preserved` with the worktree's real path; the reason and the row show where
the worktree state is shown (the room's settings and Health's worktree list),
and an expected keep is never reported to telemetry, because a report per room
would turn one cause into one issue per room. A keep is not permanent: once at
server start and then about hourly, the server offers preserved worktrees of
closed rooms to the removal again, so a keep that has cleared — the work
committed or switched back to the room branch — is removed by the ordinary
removal, with nothing to telemetry. One re-check offers at most 50
preserved room worktrees, ordered by room and machine id from a cursor that
carries across runs and wraps to the start once the end is reached; preserved
agent worktrees join the same hourly re-check on their own cursor over agent
and machine id, also at most 50 per run, wrapping the same way. A server with
many kept worktrees spreads the git work over hours instead of running all of
it in one dispatcher pass; every preserved row still gets its turn. Ready
agent worktree rows are offered in the minute pass beside the closed rooms;
preserved agent rows wait for the hourly rotation like the room rows. A clean
worktree whose branch is unmerged is no longer kept at all: the
first sweep pass after the close removes it and keeps the branch, so the
re-check no longer sees that keep. The re-check covers the keeps that remain —
uncommitted work, kept ignored files, a refusal. The removal judges against
the base ref the local repository knows, and the re-check never fetches: a
merge that happened on the remote is seen only after the local base ref is
updated, which is the project folder's own Git — the owner's `git pull` (or
any local merge) moves it; the sweep asks nothing of the network and no remote
credentials. Any other sweep
error still goes to telemetry, with the room id in a tag rather than in the
message, so the same failure in many rooms groups into one issue. Only the
worktree goes; the branch is kept, so reopening a room restores its worktree,
and branch pruning stays with `aimebu prune-branches`.

One more removal runs outside the sweeps: a spawn request that made an agent a
worktree of its own (a session copy, or a reviewer's checkout) and then failed
takes the worktree back, so no folder is left on disk with no agent and no
record behind it. That rollback is a removal without `force`, judged by the
same keep rules a manual removal applies: a clean checkout still standing
exactly at its recorded base is removed, and its branch stays for the next
request to reuse. Anything the removal cannot prove clean is preserved, not
deleted — work that turned up between the making and the rollback (a late
edit, files the failed start left behind), a commit on the branch, a nested
repository or a populated submodule, a `HEAD` that left the worktree's branch —
and the worktree guard is asked first, so a folder an active agent or a queued
or running command works in, a folder a record of another room or agent owns
(the spawning room's own records are exempt — the name is fresh to the request,
so a same-room record can only describe the folder the request itself just
ensured), or one the guard cannot answer about is kept too. Why a checkout was
kept is logged once
in the server log with the reason; there is no row to record a state on (the
request failed before the agent existed), so the log line and the folder
itself are the report, and the next request for the same name reuses the
checkout as it stands when it still stands on the worktree's branch (its
ensure finds it on the branch and answers it), so nothing is re-created over
what was kept. A checkout kept because its `HEAD` left the branch is the
exception: the ensure refuses the folder with `branch_conflict`, so the next
request answers 409 `worktree_unavailable` until the folder is put back on
the branch or removed by hand.

The same sweep also removes the own worktree of a fully stopped agent, whatever
state its room is in: no active process may use it, and the folder may hold
nothing but aimebu's ignored runtime files, ignored content under the shared
sweep-exempt directories (`.aimebu/tmp/`, `.aimebu/scratch/`, `.aimebu/logs/`)
and reclaimable build output — the branch's merge state is not a gate, and the
branch is kept under its own name either way. The branch-shape rules above
apply to the agent's own worktree the same way: a proven-clean one on the
agent's own local branch is removed with both branches kept, and the other
shapes (an operation in progress, a detached commit no local branch holds, an
unborn branch) keep it as `preserved` with the reclaim. The removal holds the agent's
worktree lock and re-reads the row under it; an agent that starts while its
folder is being taken away leaves the row as it was, its spawn then fails with
`worktree_gone` and it remains desired active, and once it is stopped again the
next pass completes the removal of the missing path and the detach, which puts
the agent on its room's checkout. A resume after that does not re-create the
agent's own worktree — the resumed agent works in the room checkout — and the
kept branch is made into a worktree again only by a new spawn naming the same
slug, which ensures it from the branch with its HEAD on the branch's last
commit. When a supervisor that predates `worktree_allowed_room` asks the guard
question, the server reads its `room_id` as the allowed room. For the agent
sweep the operation's room is the worktree itself, so an old supervisor's
question exempts nothing and fails closed with the agent's own worktree kept
until the supervisor is updated; room worktree operations, whose operation's
room is the owning room, are the ones exempted today.

The agent sweep's expected refusals are
logged once per (worktree, reason) per server run — the hourly re-check asks
the same preserved refusal again for ever, and an hourly line per kept
worktree would drown the host log — and a refusal whose reason changes is
logged again; every other sweep error keeps its telemetry report once per run
beside the log line.

The close sweep, the stopped-agent sweep and the daily cleanup also reclaim
regenerable build output and the sweep-exempt directories inside worktrees that
stay preserved. When a closed room's or stopped agent's worktree is kept for
another reason — uncommitted or untracked files, a non-build ignored file, a
branch-shape keep — its ignored reclaimable build directories (the same project
setting, matched by each directory's own name, so a listed parent does not make
an ignored child reclaimable) and the sweep-exempt directories
(`.aimebu/tmp/`, `.aimebu/scratch/`, `.aimebu/logs/`, reclaimed even when the
build list is empty) are removed and logged as `worktree_build` entries with
each directory's path and bytes; the worktree itself and the files that kept it
stay. The daily cleanup does the same for a preserved closed-room worktree once
its room is no longer active, and for an unowned orphan worktree older than 24
hours. Before any of them removes a candidate, the server checks again that no active agent
checkout or queued/running `run_command` works inside the target and that no
room or agent record owns a folder inside it; an owned or in-use folder is
refused (`worktree_owned` or `worktree_in_use`) and stays untouched. Preserved
closed-room reclaim is allowed to pass the records of its own closed room;
records of any other room or active work still protect the folder. The reclaim
itself then proves each candidate plain without git and without following
symlinks: it lstats every path component between the worktree root and the
candidate, refuses a `.git` entry (file or directory) at the candidate's root,
in any ancestor between the worktree root and the candidate, or anywhere below
it, and refuses a symlink anywhere on the way. A path it cannot read, a scan
that hits the entry limit, or a cancelled check keeps the candidate too: when
unsure, keep. The check runs before the size walk, before the candidate is
accepted and before a dry run reports it, so `would_remove` never lists a
directory the reclaim would refuse, and a kept candidate keeps its whole
subtree: a child candidate under a kept parent is not removed either. A kept
or failed candidate is recorded as a `worktree_build` `kept` cleanup-log row
naming the candidate and why (`safety_skip` for a nested repository or a
symlink, `io_error` for a failure), in the dry run the same way as in Clean
now; directories removed before a failure are still recorded as `removed`
rows. A worktree the closed-room removal keeps because it holds an embedded
repository (the keep reason itself) has its build output left alone entirely:
every candidate below the nested repository would be kept anyway, and the
nested work is the one thing nothing may touch. A reclaim target must itself
be a Git worktree root: a folder under the worktrees directory that is not its
own worktree root (a leftover folder, or one whose worktree is gone) is
an expected skip with `not_worktree_root` (an older supervisor's `not_git_root`
is the same skip), so the folder and its build output stay untouched and the
reclaim never reaches up to the containing project repository's build output;
the server logs the skip once per (target, reason) per server run and records
one `worktree_build` `kept` row saying `build-output reclaim skipped: folder
is not a Git worktree root`. The target and the top Git reports are compared
by filesystem identity, so a real worktree reached through a mount alias of
the project root still reclaims from its own top. A dry run
lists these directories as `would_remove` and removes nothing.

**Scratch files in a worktree.** A person can clean a worktree's scratch files
without removing the worktree or touching tracked changes. The room's settings
show a **Scratch files** control for a ready or preserved worktree
(`GET /api/rooms/{room}/worktree/scratch`): it lists the untracked
non-ignored paths and the ignored non-build paths that also keep the closed
sweep's worktree, while ignored build output (the project's "reclaimable build
dirs") and aimebu's own `.aimebu/` runtime directories are not scratch; content
under the sweep-exempt `.aimebu/tmp/`, `.aimebu/scratch/` and `.aimebu/logs/`
directories is still listed by the scratch inspection, and a loose file directly
under `.aimebu/` is scratch. Each category is capped at 200 paths
and carries its total and a `scratch_truncated` flag, and the list carries a
`paths_digest` over the shown paths and their lstat metadata. Discard is per
category (`POST /api/rooms/{room}/worktree/scratch/discard` with
`{category:"untracked"|"ignored",paths_digest}`): it deletes only the listed
files of that category, leaves their empty parent directories alone and leaves
the worktree and branch in place. Under the worktree lock it re-checks that the
path is the room's branch in the same repository, that there is no nested
repository, no active agent or command and no other owner, re-classifies the
worktree, refuses with `409 tracked_changes` when any tracked file changed or a
scratch path is tracked, refuses with `409 scratch_truncated` when the list is
too long to show in full, and refuses with `409 scratch_changed` when the
digest no longer matches the list the person confirmed (a file added, removed
or changed since it was shown). Every listed path is checked without following
symlinks before any file is removed, and removal goes through the worktree's OS
root; a symlink or directory in a scratch path refuses with `409 unsafe_path`,
names the refused path and leaves every listed file in place. Only a project owner or operator
may list or discard scratch (a viewer gets `403 forbidden`); a supervisor that
predates the scratch actions answers `409 supervisor_update_needed` and is
listed by doctor's `supports_worktree_scratch` check.

Health lists each worktree with its
size and state (*in use*, *uncommitted work*, *merged*, *room closed,
unmerged*, *idle*, *ready*) so you can see what is worth removing, and removing
one is your action: archive the room, then remove its worktree from the room's
settings (`DELETE /api/rooms/{room}/worktree`; a clean, merged one is removed,
and removing uncommitted or unmerged content needs `force` and a typed
confirmation). The close sweep may remove a clean closed-room worktree on its
own even when it is unmerged (branch kept), so *room closed, unmerged* is a
short-lived state between the close and the next sweep pass.

Health's Disk section also lists **orphan worktrees**: real worktree folders or
leftover directories under `<project>/.aimebu/worktrees/` (nested ones
included; a worktree registered anywhere else, such as one you made by hand, is
never an orphan and is never listed, removed or reclaimed) that no open room,
agent or active checkout owns, with their size, last modification, Git status, branch and dirty
file count. Remove an orphan with `DELETE
/api/projects/{project}/orphan-worktrees` naming it in the body (the server
resolves the path from its scan; the name is the orphan's path relative to
`.aimebu/worktrees/`, so nested orphans never share one, and a name that is not
such a path answers 400; anyone who is not an admin gets
no absolute path back), or from its row in Health. It uses
the same keep rules as an agent's worktree: a clean worktree is removed, one
with uncommitted or generated files, a non-worktree folder, or other evidence
of work answers `{state:"preserved",reason}` and needs `force:true` with
`confirm:"REMOVE <name>"`. A folder that has become owned since it was listed
answers 409 `worktree_owned`; an active agent or running command in it answers
409 `worktree_in_use`. A `.aimebu` or `.aimebu/worktrees` that is a symlink is not the worktrees
folder: nothing behind it is listed, reclaimed or removed (`unsafe_path`). Removing an orphan keeps its branch. `aimebu
prune-branches` lists orphan worktrees in its dry-run report as `Orphan
worktree:` lines without deleting them (its worktree and branch deletion rules
are unchanged).

## What the cleanup removes

One routine decides, and it plans and removes with the same code:

| What | Removed when | Kept (and said so) |
| --- | --- | --- |
| Attachment files | the attachment arrived in v2 more than **N days** ago (Health, default **90**, `0` keeps them for ever) | newer ones |
| Uploaded files nothing points at | no attachment record names the file (matched by its `<id>.bin` name) and it is over an hour old | files with a record, fresh uploads; and the whole sweep is skipped, with a warning in Health, when the registry has rows but none of their files is in the folder (it is not the folder the registry describes) |
| Database | at least 20% of its pages and 32 MB are free: the write-ahead log is folded back and the file rebuilt | smaller gaps |
| Supervisor events | a `supervisor_activity` or `supervisor_usage` event older than **48 hours** whose turn has settled | younger ones, the newest activity row of every turn, and everything of a turn that has not settled; every other event kind and table stays |
| Gone supervisor instances | beyond the three newest gone instances per machine, with no turn, command or current machine journal naming them | the newest three and any instance still named by one of those records |
| Raw answer copies | after **10 days**, clear `candidate_raw` in a settled, non-held receipt and `body` in its committed outbox rows | younger values, held receipts, receipts of unsettled turns, and bodies of outbox rows that are not committed; receipt results and message history stay |
| Reclaimable build dirs and sweep-exempt dirs | inside a preserved closed-room worktree or an unowned orphan worktree older than 24 hours, when the folder is still unused and unowned (`.aimebu/tmp/`, `.aimebu/scratch/` and `.aimebu/logs/` content counts as a candidate too; the stopped-agent sweep reclaims the same dirs from a kept agent worktree) | active or owned folders, non-ignored files, and every other ignored file |
| Cleanup log | entries older than 90 days | |

**Attachments:** the age counts from when the attachment **arrived in v2** (`attachment.arrived_at`): when it was uploaded, or, for one imported from v1 or already here when retention came in, when it was imported or the migration ran. A year-old v1 attachment is therefore kept for the retention after the import, never removed by the first run. The file is removed, but the attachment record and the message
it belongs to stay. The record is marked (`removed_at`, and the retention in
force as `removed_after_days`); the chat then shows "*name*: attachment removed
after 90 days" where the image was, `GET /api/attachments/{id}` answers `410`,
and agents are not offered it. A file that two records share goes only with the
last of them. If the file cannot be deleted at that moment, the record is still
marked and the file is an orphan the next sweep collects.

**Never:** a message, a room, a reaction, memory, a worktree, a branch.
(The daily cleanup may remove ignored reclaimable build directories and
sweep-exempt `.aimebu/tmp/`, `.aimebu/scratch/` and `.aimebu/logs/` content
inside a preserved closed-room or unused orphan worktree as described above,
but it never removes the worktree folder itself.)
The raw-answer window is fixed, like the supervisor-event window. After it passes,
the debug view shows an empty `candidate_raw` and `candidate_raw_trimmed: true`
for trimmed receipts; receipt results and delivery metadata remain readable.
Outbox body is a duplicate of the delivered message body, and the message
itself remains in history.
`TestCleanupNeverDeletesAMessageOrARoom` runs every category and checks that
the counts of messages and rooms are unchanged and that the cleanup's source
contains no statement that deletes either.

Agents' captured stderr and conversation logs (`supervisor/agent-logs/`) are not part of this routine:
the supervisor that wrote it removes files older than 14 days, and the oldest
ones when all of them pass 256 MiB (see [the supervisor](supervisor.md#agent-output)). On the host machine it counts under **Agent runtime** in Health; a remote machine's counts under **Remote agent logs**, asked of that machine (see below).

Aimebu's agent runtime state (`supervisor/`: adapter homes, sessions, its
journal file), the v1 backup `.old-v1-bkp`, schema-migration copies under
`server/backups/`, `switcher/` and `usages/` are reported in Health and left
alone by cleanup and `aimebu prune`. Startup normally keeps the newly verified
schema-migration copy and the four newest older copies; if rotation fails,
it logs a warning and retains the verified new copy.

## When it runs

- **Daily**, at the configured hour (default 03:00 server time; a server that
  was down then still does it in the following six hours, across midnight
  too), once per day, unless switched off. A day counts as done only after a
  run that succeeded; a failing run is retried at most three times, 30 minutes
  apart, until the server restarts.
  `GET/PUT /api/cleanup/settings`: `{enabled, hour (0-23), orphan_days (1-365),
  attachment_days (0-3650)}`; `orphan_days` is when an idle worktree is
  labelled *idle* in Health.
- **Clean now** in Health. It always plans first (`POST /api/cleanup
  {dry_run:true}`), shows each item with its size and reason, and removes only
  when you confirm (`{dry_run:false}`), so the preview is what happens.

Every removal is written to the **cleanup log** (`GET /api/cleanup/log`: what,
why, how many bytes, who or what asked: a user or `schedule`). A dry run writes
nothing. Everything above needs the owner or an admin.

## Disk usage in Health

`GET /api/disk` feeds the top of the Health panel: a total, the breakdown by
project (attachments and worktrees), by kind (database, attachments,
worktrees, agent runtime, remote agent logs, sounds, v1 backup, migration backups, account switcher, usage cache),
each worktree with its size, state and volume, each orphan worktree with its path, size, modification time and Git status
(`orphans` on the report), each remote machine's agent output logs, free space on the data disk (the host data-root volume, also
kept as the legacy top-level `free_bytes`/`volume_bytes` fields), the global notice and refusal thresholds, every reported machine volume with its `notice` and `stale` flag, a `volumes` summary of every fresh or stale machine volume plus the host data-root volume (with `machine_id`, `machine_name`, `volume`, `label`, `free_bytes`, `total_bytes`, `roots`, `observed_at`, `notice`, `refusing`, `stale`, `data_root`, `host`, `notice_threshold` and `refusal_threshold`, the effective thresholds after any machine-volume override), and the last cleanup. Top-level `low_disk` is true when any fresh volume is at or above its effective notice or refusal level. Health shows one warning line per low, refusing or stale volume naming the machine, label, free and total bytes, and groups project and worktree rows by volume; its volume rows show the effective notice and refusal thresholds read-only, while the Machines page edits overrides. Worktree sizes come from the
machine that holds them (`worktree_op` action `inspect`; a remote supervisor
needs the matching version). The host's own agent output logs are part of
"Agent runtime"; a remote machine keeps its logs in its own `supervisor/agent-logs`,
so the server asks it for the size (`agent_log_usage`, only when its hello
advertised `supports_agent_log_size`) and adds the answers up as "Remote agent
logs". `machines` lists them one row per approved remote machine; one that is
offline or too old to answer gets an `error` on its row and counts as zero. The
report is cached for two minutes and rebuilt after a cleanup. Attachments
already removed do not count.

Storage: migrations add `settings_project.worktree_mode`, `room.checkout_mode`,
the `cleanup_log` table and `attachment.removed_at` / `removed_after_days`; the
schedule and retention live in `global_setting` (`cleanup.*`).
