# Feature reference

The details of what aimebu v2 does, collected in one place. [README.md](../README.md)
is the short introduction; [QUICKSTART.md](../QUICKSTART.md) gets you running. This
page keeps the long form of the behaviour: it is organised by topic but not meant
to be read top to bottom. The implementation contract is [contract.md](contract.md).


## Projects, rooms, people and limits

aimebu runs a team of AI agents around your projects and tasks. Each project
has a home, each task has a room, and questions needing your input collect in
one inbox. You can steer or stop agents, see their activity and usage, and
archive completed rooms with their history.
When a worker needs a recovery decision, the project lead receives it first;
unresolved items reach the people's Inbox after 30 minutes by default. Project
Settings → Recovery controls this routing and interval. A lead's own recovery
goes straight to the Inbox.
Settings → Server → Users & invites creates one-hour, single-use links to invite people into a
project as viewers, operators, or owners. New people choose a login and
password; existing users sign in and apply the invitation to their account.
Project owners can change roles or remove members of their projects. The
global owner can issue password-reset links and deactivate accounts. Viewers
can read project rooms but cannot post in ordinary rooms or control agents.
They can post, react, and share attachments in a two-person private chat while
both people remain active project members and no agent has joined. A viewer
who is a peer in a private chat can answer its pending questions. See
[authentication](auth.md) for permissions and API routes.
Owners and operators can pause, stop, or resume a whole room or project;
queued messages remain available when the scope resumes.
Optional daily cost and turn limits warn at 80% and pause dispatch at 100%.
Task rooms and the project home room can schedule a note for a member agent
or the room lead, once or on an interval, daily time, weekly time, or a
[cron expression](api.md) such as `0 8,12,16,20 * * *` (private
chats cannot). The Cron option of the form describes the expression in plain
English and lists its next five runs in the schedule's time zone as you type. Room settings shows each schedule's
time zone, next run in the viewer's local time, and last result. Schedules
stop when their room closes and stay stopped after it reopens.
Task rooms can opt into a Git worktree at
`<project>/.aimebu/worktrees/<room-id>` on `aimebu/<room-id>`.
New agents in that room use its worktree checkout, allowing separate rooms to
keep their files separate. A reviewer is the exception: it gets a worktree of
its own (`aimebu/<room-id>-<name>`) so it never works in the worker's, and its
git environment refuses ref moves in any other checkout ([adapter](adapter.md)). The worktree starts from committed HEAD of
the selected base ref; if the base has uncommitted changes, the room and API
show their count because those changes are not copied. Archiving removes a
clean, merged worktree and keeps its branch — the server runs that removal
itself when a task room's closure finishes (patch-equivalent commits count as
merged, and ignored build output in the project's reclaimable build dirs does
not keep it; see [cleanup](cleanup.md)) — and the owner can ask for it from Room
settings. Dirty, other-ignored or unmerged worktrees stay
on disk with a room notice and require explicit removal in Room settings.
Pending or failed opt-ins can be canceled while the room is open, and failed
creation can be retried. Removal waits while any active agent uses the
worktree checkout, including when forced. A queued or running command whose
working directory sits inside the worktree holds it the same way: the close
sweep leaves such a clean, merged worktree for a later pass, with the row and
the room notices unchanged, and removes it once the command ends.
A machine runs harnesses: the Claude Code, Codex, Pi, OpenCode and Mistral Vibe installs the owner sets up
under Settings → Agents → Harnesses & models (a harness is stored as a named launcher). A new machine has none:
nothing is seeded, and nothing is added until the owner adds it by hand or ticks what
Auto-detect found. Spawn and switch use the selected harness's stable ID. Upgraded machines keep the launchers that were enabled or in use. Migration 69 deletes unused
seeded ones and logs what it removed and moved.
When an existing v2 database has pending migrations, startup saves and verifies an
online SQLite snapshot in `server/backups/` before changing it. Each snapshot
is one standalone `.sqlite` file, and once its `integrity_check` has passed
the server writes a matching `.verified` record next to it (size, SHA-256,
check result, verification time), so doctor can trust a snapshot whose record
still matches without checking it again. Startup keeps the new copy and the four
newest older copies; if removal of an older copy fails, it logs a warning and
continues with the verified new copy. An agent's model that the old list lacked
is added to its harness
so no running agent changes model. A tool whose model list was edited keeps
one disabled harness so the list survives. After the first project is created and no machine has a harness with a model, the first run continues with a **Set up a harness** step (the
Settings → Agents → Harnesses & models component itself: Add, Auto-detect and models) and offers "Spawn your first agent" only once one is ready; "Skip for now" leaves a
"Set up a harness first" hint in place of the spawn button, and someone who cannot change harnesses (anyone but the owner) is told to ask the owner. The same step is offered
on its own to the owner who signs in while no machine has a harness with a model (after a v1 import, which carries none over, from another browser, or once
every harness was removed), once per browser session. That comes from the server, not the browser: Skip is stored with the account
(the `harness_setup_skipped` preference), so no browser asks again, until a harness with a model exists and the app resets it. Someone who cannot
change harnesses is never offered it. The spawn dialog
shows unavailable harnesses with the reason and points to Settings → Agents → Harnesses & models for setup (a link that opens it on
the dialog's machine for the owner; anyone else, an admin included, is told to ask the owner). A
harness can be selected by ID or by its name in `variant`; `native` and `docker` keep their
meaning for the harnesses named `native` and `harness-docker`.
"Only run agents in Docker" (Settings → Agents → Agent runtime, an owner or admin setting, off by
default; `GET`/`PUT /api/agent-isolation`) refuses to create an agent on, or switch one to, a native
launcher (409 `docker_only`) and holds the turns of one already there; the supervisor refuses
too, so a stale server or an older machine cannot get around it. A managed agent's key is held in
the supervisor's memory only: no file and no argument list holds it (see
[supervisor](supervisor.md)).
The inbox offers a one-time higher cap or a pause until the next local day.
Health flags identify stuck turns, provider quota, disconnected supervisors,
held answers, recovery waiting, and an orphaned recovery block (a block with no
open recovery or delivery-failed item, no pending or running turn, no unresolved lost turn, and no provider-limit hold) on agent cards, rooms, and the top bar. The agent card pills use plain words
("Not responding", "Reply not delivered", "Needs your decision"), and the Health list gives each problem a sentence and a
one-line explanation. A recovery block still held by a pending or running turn, an unresolved lost turn or a provider-limit hold shows "Recovery in progress" with no Inbox action until the hold ends. A recovery with people opens its exact Inbox item; a
manager-owned recovery names that manager and offers no personal Inbox action,
and an orphaned block stays visible and offers Clear block (409 while a hold remains);
a missing or stale Inbox item is reported briefly rather than focusing another item. If the room or agent disappears while navigating, a brief
notice explains why the profile could not open.


## Model switching, clearing context and the project handbook

Switching an agent to another model or harness now asks the outgoing session
for a structured handoff after its current turn finishes. The successor gets
that handoff, bounded recent room history, and the project handbook when it
is a lead. If the outgoing session cannot answer within three minutes of its
handoff turn, or the whole wait reaches 15 minutes, the server records an
automatic room-history summary. The agent card shows the source and offers
Cancel, Retry handoff, Continue without handoff, or Force handoff when those actions are
available; a persisted forced handoff is shown as a non-clickable indicator. Identity, role, and room membership stay with the agent; the new
harness starts a fresh native session. A quota-only limit-guard hold does not
by itself block an otherwise eligible switch; an unresolved genuine recovery
block keeps the switch refused until its recovery item is resolved.
An owner or operator can use Clear context on an active agent card to start a
fresh harness session after its current turn. The agent keeps its role, rooms,
handbook, and memory; the previous session stays in history. Manual clears and
harness-reported compactions appear in the system-event bell and room history.

A project handbook keeps the lead's durable working state across restarts and
lead switches. Its five Markdown sections are Current state, Open backlog,
Conventions, Gotchas, and Timeline. A lead maintains it through the agent
`handbook_get` and `handbook_update` tools; a dispatcher in a flow with a
dispatcher can read the first two sections. People can read the
handbook and its revision history in the project API; they cannot edit it.
A new lead session receives the prior handbook with an instruction to verify
it against current evidence. A `handbook_update` patch is raw text added to
the section as is, not a diff: it appends by default, and `position:"top"`
puts it first in the section (how a Timeline entry stays newest-first), while
a patch that looks like a unified diff is refused with the fix in the message.
Updates over about 1000 lines succeed with a
prompt to compress older Timeline entries. Each section's last update time is
stored in the database and shown by `handbook_get` as an `Updated YYYY-MM-DD`
stamp; prose in the section is not parsed for dates. Plain prune keeps handbook history;
`prune -a` and project deletion remove it. Repository docs remain canonical.


## Installing, building and updating the wrapper

Clone the repository and run `bin/aimebu`, a wrapper that builds the binary on
your machine on first use and re-uses the cached build afterwards. It needs a
Go toolchain at least as new as the `go` line in `go.mod`; an older Go
downloads the right one itself.

```sh
git clone https://github.com/hrubymar10/aimebu.git
export PATH="$PATH:<path-to-clone>/bin"
aimebu version   # builds on first run, then runs
```

A symlink to `bin/aimebu` on your `PATH` works too. The cached binary is
`aimebu-<os>-<arch>` in the clone and is not rebuilt when the source changes:
after `git pull`, delete it, or run once with `AIMEBU_FORCE_BUILD=1` to build
into a temporary binary for that run only (the cache is left alone; any other
value, including `0`, uses the cache). The binary reports the output of
`git describe` as its version.

The wrapper can also update the clone for you. Run in a terminal, a command
checks the remote at most once every 24 hours (a hard 5 second
limit, no credential or passphrase prompts, silent when the remote cannot be reached) and, when an update is available,
asks `aimebu update available. update now? (Y/n)`. Yes applies the update
and rebuilds the cached binary (the old one stays in place until the new build
succeeds; a failed update restores the checkout), then runs your command on the
new version. A dirty checkout or a checkout the channel does not track is
never touched: it only prints a one-line notice. Notices go to stderr, and the
check is skipped for `version`, `help`, `server`, `--json`, `--machine` and
`--plain` runs, for `AIMEBU_FORCE_BUILD=1`, and whenever stdin, stdout or stderr
is not a terminal (so `aimebu agent-tools`, pipes and services never check).
`aimebu update` updates on demand and `aimebu update --check` only reports
(`current`, `behind`, `dirty`, `non-default`, `diverged`, `no-release` or
`unreachable`). Settings:

| Variable | Effect |
| --- | --- |
| `AIMEBU_UPDATE_CHECK=0` | turn the automatic check off (`aimebu update` still works) |
| `AIMEBU_UPDATE_CHECK=apply` | update without asking, and without needing a terminal (still once per interval, never on a dirty or non-default checkout) |
| `AIMEBU_UPDATE_INTERVAL_HOURS` | hours between automatic checks, default `24`; `0` checks on every run. The last check is the mtime of `aimebu-update-check` in the clone's git directory |
| `AIMEBU_UPDATE_TIMEOUT_SECONDS` | time limit for the remote lookup, default `5` |
| `AIMEBU_UPDATE_FETCH_TIMEOUT_SECONDS` | time limit for the fetch once an update is accepted, default `60` |
| `AIMEBU_UPDATE_REMOTE` | the git remote to follow, default `origin` |
| `AIMEBU_UPDATE_CHANNEL` | the release channel: `stable`, `prerelease`, `edge` or `edge:<branch>`; it can also be set with a one-word `<config root>/update-channel` file, which wins nothing over the variable — the variable is read first. Without either, a checkout on the remote's default branch keeps the default-branch update below, a checkout with HEAD detached computes one (`prerelease` while the remote has no stable tag of the running major, otherwise `stable`), and a **named branch other than the default is never detached** when no channel is set: it only gets the `checkout is on '<branch>', not default branch '<default>'` warning, so developer clones stay put. Set the channel explicitly to move a named branch onto a tag |

### Release channels

A channel chooses what the update follows:

- `stable` follows the newest release tag of the running checkout's major
  (`v2.x.y` while running `v2.*`), releases only. `prerelease` follows the
  newest release tag of the major including prereleases (`-alpha.N`,
  `-beta.N`, `-rc.N`, which order `alpha.9 < alpha.10 < beta.1 < rc.1 <
  release`). Annotated and plain (lightweight) tags are both targets: a plain
  tag's target is its own commit, an annotated tag's is its peeled commit.
  When the remote has no tag of
  the running major on the channel, the state is `no-release` and nothing
  moves.
- `edge` follows the remote's default branch and `edge:<branch>` follows that
  branch; the checkout must be on the tracked branch. A branch with commits the
  remote tip does not have is reported as `diverged` and left alone, and so is
  one with commits on both sides (it cannot fast-forward); a v1-style
  default-branch checkout follows the same rule.
- Applying a tag update fetches exactly that tag (never a force fetch), verifies
  the peeled commit against what `ls-remote` advertised, checks the checkout out
  detached at the tag and rebuilds; a failed update restores the previous
  checkout (a detached HEAD stays detached, a branch you started on is checked out again).
- `edge` and the default-branch update never prompt the `server` subcommand;
  the running server has its own check (see the admin banner in the web UI).

The running server checks on its own when it was started from a wrapper clone
(the directory of its binary holds `.git` and `bin/aimebu`): first check 30-90 seconds
after start, then every 6 hours, and never under `AIMEBU_UPDATE_CHECK=0`.
It never updates anything and never prompts; it answers `GET /api/update-status`
with `available` (the channel's newest release is newer than the running
process), `installed` (the **built binary on disk**, read through its embedded
build information, is newer than the running process, so a restart picks it up)
or `unbuilt` (the checkout is newer than the running process but the binary was
not rebuilt, as after a manual `git pull`: delete the cached `aimebu-<os>-<arch>`
in the clone and run `aimebu version` once to rebuild it, then restart), and the web shows an admin banner with
copy-`aimebu update`, remind (24 h) and skip. `POST /api/update-status/skip`
and `.../remind` record each person's own answer.


## Testing, development server and defaults

v2 is the rewrite. The server, embedded and standalone
supervisors, web UI, and managed adapters are implemented.
Run `make test-full` for the same formatting, vet, and race-test checks used
in CI; its web unit tests run in a pinned Docker image, so it needs Docker (or
`WEB_TEST_RUNNER=local` and a local `node`, see
[CONTRIBUTING.md](../CONTRIBUTING.md#the-web-tests-in-docker)). New contributors should start with [CONTRIBUTING.md](../CONTRIBUTING.md)
(prerequisites, an isolated `make dev`, the test commands, the web UI layout
and conventions).

For local development, `make dev` defaults to `~/.aimebu-dev`, HTTP port
9897, HTTPS port 9896, and telemetry environment `development`, with Sentry off (a sandbox run can never
report unless `AIMEBU_DEV_SENTRY_DSN` is set explicitly). Set
`AIMEBU_DEV_CONFIG_DIR`, `AIMEBU_DEV_PORT`, `AIMEBU_DEV_TLS_PORT`, or
`AIMEBU_DEV_SENTRY_ENV` to override them. The dev runner ignores inherited
production `AIMEBU_*` settings except `AIMEBU_FORCE_BUILD` and
`AIMEBU_AGENT_DEBUG`. Any `AIMEBU_DEV_<name>` maps to `AIMEBU_<name>` for the
dev server, so `AIMEBU_DEV_BIND`, `AIMEBU_DEV_ALLOW`, and
`AIMEBU_DEV_TLS_CERT` / `AIMEBU_DEV_TLS_KEY` can select different network
settings. Without those overrides, dev binds loopback, allows loopback, and
has no TLS listener. It sets `AIMEBU_DEV_SKIP_V1_PROBE=1` by default.
A normal `bin/aimebu server` run and the Homebrew service use the release
defaults (`~/.aimebu`, HTTP port 9997, HTTPS port 9996).


## Command-line tools: doctor, version, usages, sessions, prune

The `aimebu doctor` command runs read-only health checks on the installation:
the config directory, the SQLite database (integrity and schema version),
server reachability, the TLS certificate, the bind/allowlist settings, free
disk space, backups, machines, pending stops, launchers and provider limits.
Each check reports ok, warn, or fail with a hint on fixing it; the exit code is
0 unless at least one check fails (`--strict` also fails on warnings).
`--live` adds what only the running server knows (connected supervisors'
capabilities, launcher availability); `--machine` checks a host that runs only
the supervisor. When the account switcher is set up, doctor also checks its
state and active profiles. Use `aimebu doctor --json` for machine-readable
output. Doctor also warns if v1 external credential targets were not carried
over and fails if two token refreshers claim the same live credential file.
See [docs/doctor.md](doctor.md).

`aimebu version` prints the version plus the VCS revision, commit time and a
`dirty` marker when the binary was built inside a checkout (a
`-ldflags "-X main.version=..."` override is printed unchanged). `aimebu help`
lists every command and the `AIMEBU_*` environment variables.

`AIMEBU_TURN_MAX` sets the wall-clock cap for a whole agent turn, including
tool calls (default `90m`; `0` disables it). When it ends a turn, the
supervisor logs `turn exceeded the <duration> turn limit`, and recovery
evidence delivered to the lead carries the same reason (the kill is the
watchdog working, so it is only logged, not sent to telemetry).
`AIMEBU_TURN_IDLE` separately bounds silence (default `30m`) and reports a
stalled turn. `AIMEBU_TURN_ACK` bounds how long a warm harness process may
stay silent before acknowledging that it read the turn's prompt (default
`90s`; a warm turn that misses it is ended, and rerun cold once its process is
confirmed gone, reported to telemetry under its own phrase).
`AIMEBU_TURN_FIRST_EVENT` bounds how long a cold harness may take to emit its
first event from the start attempt's beginning, including the adapter's start
and its launcher probe (default `3m`). On expiry the process is ended (a
containerized one through its launcher's confirmed terminate where the launcher
advertises `stop_on_signal`, and its end confirmed by that terminate or Docker's
container state); once confirmed gone the failure is reported as a transient
start failure mapping to `launcher_deadline`, never as `AIMEBU_TURN_IDLE`. A
container end that cannot be confirmed is not retried and is reported with the
process still alive. All four accept Go durations. See
[supervisor turn limits](supervisor.md).
`AIMEBU_COMPACTION_LOOP_LIMIT` (default `3`) and
`AIMEBU_COMPACTION_LOOP_WINDOW_MINUTES` (default `10`) set the compaction-loop
guard: an active agent whose automatic compactions reach the limit within the
window without durable progress between adjacent compactions is paused with a
`compaction_loop` recovery item (Continue or Abandon) and its running ordinary
turn is interrupted without stopping the agent. Non-positive or unparsable
values fall back to these defaults.

`aimebu usages [provider] [--json|--plain]` prints the usage snapshots the server last
cached, read straight from the config root (no login, no network, works with
the server stopped); see [usage snapshots](usages.md).

`aimebu sessions` lists managed agents from the local server database and
recent turns from the local supervisor journal. It merges matching agent IDs
and shows state, tool, launcher, room, latest turn, and a native resume hint
when available. The server database is read only after acquiring its startup
lock; while the server runs, those rows come from the authenticated
`GET /api/doctor/sessions` route. The local supervisor journal still
contributes its rows. A missing database contributes
no rows. Codex hints include its private `CODEX_HOME`, Pi
hints include the checkout's session directory, OpenCode hints name its
private session database, and Vibe hints name its private home and session directory. Remote Pi sessions and Codex,
OpenCode and Vibe sessions on remote or containerized launchers have runtime paths that cannot
be determined locally, so no command is guessed for them. Set
`AIMEBU_CONFIG_DIR` to inspect another v2 data root; unrelated server bind
settings do not affect this command.

`aimebu prune` clears agent runtime state after confirmation; add `-y` to
skip the prompt. `aimebu prune -a` also clears all server and supervisor data.
Both modes require the server and supervisor to be stopped, and both preserve
`switcher/` and `usages/` under `AIMEBU_CONFIG_DIR`. See
[pruning](prune.md) for the exact paths and retention effects. The server also cleans up after itself, safely (old attachment files after 90 days by default, orphaned uploads, a bloated database; never a message, a room or a worktree — a closed task room's merged worktree is the close sweep's, not the cleanup's) and shows disk usage in Health: see [cleanup](cleanup.md).
The server also checks the database it depends on: `PRAGMA quick_check` on a
read connection two minutes after start and then every
`AIMEBU_DB_CHECK_INTERVAL` (a Go duration, default `1h`, `0` disables it). WAL
mode keeps writers unblocked while the check runs, and one that outlives its
ten-minute budget is a warning, not a failure. Every completed check writes
`server/db-check.json` (`at`, `result`, `duration_ms`, mode 0600) beside the
database, and `aimebu doctor` reads that record as its **db quick_check** row
instead of opening the live database. A result other than `ok`, or the `PRAGMA`
itself failing, is logged at error level, sent to Sentry as
`db quick_check failed` with the first lines of SQLite's finding, and recorded
as a `db_check_failed` system event in the owner's notices (once an hour for an
unchanged finding). See [doctor](doctor.md).

`aimebu prune-branches` removes the worktrees of closed rooms that have no
uncommitted changes, and their branches (`aimebu/room_*`) when every commit is on
master by SHA or `git patch-id` (pins are cherry-picked). It never touches a
branch checked out in a worktree that stays. `--held` also prunes `held/*`
branches under the same rule. It is a dry run unless `--apply` is given, and it
asks the running server for the closed rooms through `GET
/api/doctor/closed-rooms` (same-host doctor key, answered from the server's own
store; the command never opens the server database). See
[prune-branches](prune-branches.md).


## Message expiry, prompts, the variant gate and telemetry

Old messages are never deleted to save space; **message expiry** only keeps old
AI group-tag chatter out of what an agent is given (a mention, reply, DM or human
message is always delivered). The window is a setting under Settings → Server → Storage & performance; see
[message expiry](retention.md).

Settings → Agents → Prompts lets the owner or an admin reword the shared sentences of an agent's turn
prompt globally, and a project's owner or operator for that project (the response format stays fixed); the owner or an admin also sets
whether a lead is always asked to attach the full plan under a visual plan
(Inline plans, default optional). While a save or reset is pending the page is locked (the scope
select, every box and button), so an answer always belongs to the page it was asked from; see
[adapters](adapter.md).

Before a cutover, `node scripts/variant-gate.cjs` drives every tool and container
variant through task, pause, kill, and recovery on a real server; see
[the variant gate](variant-gate.md).

Error and performance reporting to Sentry is **on by default, once the owner has answered a one-time popup** (its toggle starts on, with the maintainers' DSN filled in; "Not now" turns it off). Set
`AIMEBU_SENTRY_DSN=off` (or another DSN), or use Settings → Server → Telemetry, to stop or redirect the sending of crashes, 5xx answers and traces from the server and
the web UI to a Sentry project (the maintainers', yours, or a self-hosted one); `AIMEBU_SENTRY_ENV` and
`AIMEBU_SENTRY_TRACES_SAMPLE_RATE` tune it (the trace sample rate defaults to `0.1`: a tenth of the requests and page loads; the polling reads the web UI repeats are traced at 1%). There is no Session Replay.
Message bodies, prompts, attachments, tokens, cookies, headers, environment values and query strings are never sent: see
[telemetry](telemetry.md) for exactly what is and how to self-host.

See [the architecture](architecture.md) for component decisions and
[the contract](contract.md) for the data and protocol contract.


## Running the server: web UI address, log, start and stop, bootstrap, network

`aimebu fe` opens the web UI of the configured server in the browser (`AIMEBU_PUBLIC_URL` when set, otherwise the
address from `AIMEBU_BIND` and `AIMEBU_PORT`); over SSH or with no display it only prints the address.

The server writes `server/aimebu.log`: what it prints (each line stamped with its UTC time) and what the rest of the process logs, but not
the one-time setup token and link (those go to the terminal only). The file is capped by rotation at 10 MiB, with the three newest older
files kept as `aimebu.log.1` to `.3`; a start that loses the race to run only appends to it, and rotation begins once the server holds the
lock. `aimebu prune -a` keeps the log and its backups.

`aimebu server` runs in the foreground; `aimebu server start` runs the same server in the background (the way v1's `server start`
did), `aimebu server status` says whether one is running (exit status 0 or 1) and `aimebu server stop` shuts it down cleanly. A
server is "running" while it holds the lock on `server/.writer.lock`, so these also see a server started in the foreground or by a
service manager. The lock file also carries an owner record — the host id, PID and boot id of the process that holds the lock, with the
time it was taken and a heartbeat the server refreshes every 30 seconds — written under the lock and cleared when it is released, so a
filesystem that cannot lock across hosts (a shared folder a container host also mounts, say) refuses a second server while the first
lives: a lock whose record names another host and beats refuses, on this host the flock stays the authority, and a cross-host lockout
ends when the record's heartbeat is more than two minutes stale. One read, judgement and write of that record runs under a short-lived claim file
beside the lock (`server/.writer.lock.claim`, published as a hard link, so it appears complete or not at all): the flock cannot order two hosts, and the
claim is what stops two of them from both reading an empty record before either writes one. A holder keeps the claim for the length of one decision — a
heartbeat's record write included — and removes it after, so a reader never sees the truncate-before-write gap of a record being refreshed; a claim left
by a process that died holding it is taken down by the next taker, and a filesystem that cannot hard-link keeps the record's heartbeat as the only
decider. `aimebu prune` and the supervisor journal lock take the same owner
record. The server writes its own pid file, `server/aimebu.pid`, once it holds the lock (in every mode) and removes it when
it exits; `stop` signals only the process that file names, only while the lock is held, and only if that process can be inspected and
is an aimebu server (otherwise nothing is signalled and the message says what to do by hand), so a stale file does not get an unrelated
process killed (use the service manager's own stop for a managed server, or it restarts it). `start` succeeds only when its server holds
the lock and answers as an aimebu server (another service on the port is not mistaken for it); after 30 seconds without that it fails
(exit status 1). It tells you when the server dies at startup (with the end of its log), and prints the one-time setup link when no owner
exists yet. Two starts at once run one server. The detached server does not inherit the caller's file descriptors (`start` marks every one above stderr close-on-exec before it launches it), so a lock held by the command that ran `start` (such as `flock`) or a pipe of the calling script is not kept alive by the server after that command ends. `status` and `stop` leave a config directory that still holds v1's files alone. `start`
also
refuses a config directory that still holds v1's files: the first start moves them, with notices, so run `aimebu server`
in the foreground for that one (see [the cutover runbook](cutover-runbook.md)). Stop waits up to a minute for a clean
shutdown and never kills the process. To run the server as a service, give the service manager the foreground `aimebu server`
(see [release notes](release.md#running-as-a-service)).

Owner and host-machine bootstrap is available through `aimebu server`. With
no owner yet, the server prints a one-time setup token (and writes it to
`.setup_token` in the config directory); open the server's address and enter it to
create the owner in the browser ([owner setup](auth.md#first-run-owner-setup)).
For a headless start set `AIMEBU_OWNER_LOGIN` and `AIMEBU_OWNER_PASSWORD`
before the first run instead. Either way the server writes the host machine key to `server/host-machine.key` (0600) and
prints that path. Its database defaults to
`~/.aimebu/server/aimebu.sqlite`; `AIMEBU_CONFIG_DIR` selects another
absolute root. A leading `~` or `~/` expands to the home directory; relative
paths are rejected before the server opens data. Commands that open the data
root refuse the default root inside an agent environment (an agent key or
checkout guard set): the refusal names the fix, an explicit
non-default `AIMEBU_CONFIG_DIR` or a scratch server through
`scripts/scratch-server.cjs`; see [doctor](doctor.md#configuration) for the
list of commands. The server listens on `127.0.0.1:9997` after bootstrap. Set
`AIMEBU_BIND` to an IP literal and `AIMEBU_PORT` to a TCP port to change the
listener. `AIMEBU_ALLOW` limits client source IPs to comma-separated IPs or
CIDRs; its default is `127.0.0.0/8,::1/128`. When binding to a non-loopback
address, include the remote network explicitly, for example
`AIMEBU_BIND=0.0.0.0 AIMEBU_ALLOW=127.0.0.0/8,::1/128,192.168.1.0/24`.
The aimebu-server serves HTTPS on `AIMEBU_TLS_PORT` (default `9996`) with a
generated certificate when no certificate is configured. Set `AIMEBU_TLS_CERT`
and `AIMEBU_TLS_KEY` together to use your own pair instead. HTTP remains on
its port. A generated listener that cannot bind its port (it is in use, or
`AIMEBU_PORT` is the HTTPS port) is skipped with a `warning: HTTPS off:` line
and the server keeps serving HTTP; a certificate or HTTPS port you configured
stays fatal. The owner can save **Redirect other machines to HTTPS** in Settings →
Server → Network & HTTPS; it defaults off for a generated certificate and on
for an owner-provided one. The public certificate can be downloaded there.
Both listeners use the same bind and allowlist.
Sign-in, setup, invites and pairing answer only a `Host` of `localhost`, an IP address,
the public URL's host or a name in `AIMEBU_ALLOWED_HOSTS` (comma-separated), which
you set when you reach the server by a LAN name; when upgrading, read the [upgrade notes](upgrade-notes.md). See [HTTPS setup](tls.md) for certificates,
remote supervisors, and a Caddy example. Behind such a proxy, set
`AIMEBU_TRUSTED_PROXIES` to the proxy's IPs or CIDRs (default empty) so login
throttling tells clients apart by `X-Forwarded-For`; the allowlist never
reads that header.
Startup logs the effective allowlist and warns when a non-loopback bind still
uses the default loopback policy. The authenticated JSON API and WebSocket
event stream are described in [the API guide](api.md). See
[authentication](auth.md).
The local supervisor's loopback address is added to the effective
allowlist when necessary; with a specific interface IP in `AIMEBU_BIND` the
server also listens on loopback for it.
The API can close (archive) and reopen non-home rooms while preserving their
history; see the room lifecycle routes in the API guide.

For profiling a live server, start it with `AIMEBU_DEBUG_PPROF=1` and
`/api/debug/pprof/` serves Go's standard pprof handlers (off by default: the
paths 404 like any unknown API route). An owner or admin session is required;
any other signed-in account gets 403 and a request without a session 401.
`GET /api/debug/pprof/` answers the profile index; `/api/debug/pprof/goroutine`
and the other runtime profiles answer at once, `profile?seconds=N` profiles the
CPU for N seconds and `trace?seconds=N` takes an execution trace. To take a
30 s CPU profile with `curl`, sign in first and reuse the session cookie (a
real token never goes into a command that is shared or kept in a log):

```sh
curl -s -c /tmp/aimebu-cookies -H 'Content-Type: application/json' \
  -d '{"login":"<owner login>","password":"<password>"}' \
  http://127.0.0.1:9997/api/login
curl -s -b /tmp/aimebu-cookies \
  'http://127.0.0.1:9997/api/debug/pprof/profile?seconds=30' -o cpu.pprof
```

Read the result with `go tool pprof cpu.pprof`, and remove the cookie file
afterwards.

## The configuration file

Most `AIMEBU_*` settings can also live in a file: `<config dir>/config.toml`,
by default `~/.aimebu/config.toml` (`AIMEBU_CONFIG_DIR` moves the whole root,
the file with it). One resolver decides every value everywhere — the server,
the detached supervisor, the CLI — with the precedence **environment > file >
default**: a variable that is set wins even when it is set empty, a key in the
file applies when its variable is not set, and anything else keeps the
documented default. `aimebu help env` shows, for each variable, its config-file
key and its current value with the source that decided it (secrets are masked).

`aimebu config init [--force]` writes a commented file with the current
effective values and their documentation; it refuses to overwrite an existing
file without `--force`. The keys are snake_case inside TOML tables: `[server]`
(bind, port, allow, trusted_proxies, allowed_hosts, public_url, owner_login,
embedded_supervisor, force_enable_remote_machines, allow_native, usages,
effort_enabled, debug_pprof), `[tls]` (cert, key, port — the auto-generated TLS and its
redirect stay server settings in the database, see [HTTPS setup](tls.md)),
`[telemetry]` (sentry_dsn, sentry_env, sentry_traces_sample_rate), `[update]`
(channel, check, remote), `[supervisor]` (stuck_minutes, turn_idle, turn_max, turn_ack, turn_first_event,
warm_idle, warm_max_lifetime, warm_min_free_mb, warm_min_free_percent,
quiet_hours_schedule, quiet_hours_tz, command_env_pass), `[debug]`
(base_drift_min, log_lookups), `[tokens]` (token_lead_claude, token_lead_codex)
and `[client]` (url). Durations are Go durations (`30m`, `90m`), booleans are
`true`/`false`. What stays out of the file on purpose: `AIMEBU_CONFIG_DIR`
(which names the file), `AIMEBU_OWNER_PASSWORD` (the server clears it after
reading it; a file would keep it at rest), and the test-only, dev-only and
per-agent variables the supervisor sets for its agents.

An unknown key or a wrong type refuses the start with the file, line and key
named; a missing file is fine. A secret in the file (`tls.key`,
`telemetry.sentry_dsn`) is accepted only when the file is mode 0600 — the
server refuses to start otherwise and says so.

Settings → Config file in the web UI shows the same rows (grouped like the
tables, each with its effective value and a source badge — `env` naming the
variable, `file` or `default`; a row the environment decides is read-only and
notes a file value it ignores; a line at the top counts the rows by source and
filters on a click). Changes collect in a save bar at the bottom of the pane
(Save, Discard, and the password field only when a security-sensitive key
changed). Saving validates with the same resolver and rewrites
the file atomically, mode 0600, in aimebu's commented format — hand-written
comments are lost, the generated header says so too. The write is durable:
the generated contents go to a unique temp file, are synced to the disk, and
a rename publishes them, followed by a sync of the directory, so a crash
loses neither the contents nor the rename. A failure of that final directory
sync is reported even though the rename already happened: the file is
published, and a caller must not treat the error as the write not having
taken place. The configured path's own parent directory is created before
the symlinks are resolved, so a missing subdirectory behind a symlinked
parent is created inside the link's target — meant for the configured
config directory; a resolution that would land outside it still finds its
directory already there or fails. A `config.toml` that is itself a
symlink keeps pointing where it did: the write follows the link — every
component, with a bound of forty symlink levels, beyond which the save fails
with a too-many-links error and changes nothing — and replaces the file
behind it; a dangling link's missing target is created (its directory must
already exist, or the write fails and changes nothing) and the link is left
in place. Under the replace policy a writer running as root keeps the owner
of the file it replaces; when the target path ends in a symlink, that is
the owner of the file behind the link. `aimebu config init --force` saves through the same writer. Saving a
security-sensitive
key (bind, allow, allowed_hosts, trusted_proxies, allow_native,
force_enable_remote_machines, debug_pprof and the `[tls]` keys) asks for the
owner's password again. The answer marks which changed settings a running
server reads only at its next start, and warns that a changed bind, allow or
port may lock you out of a remote server. The routes are
`GET/PUT /api/settings/config` (read for the owner and the admins, save for the
owner only), documented in [the API guide](api.md).

The detached supervisor reads the file once when it starts, like the server. A
supervisor that has been running since before the file was written (or last
changed) keeps its old values until it is restarted (`aimebu supervisor
restart`); `aimebu doctor` warns when it sees that.

## Team flows and project setup

A new project starts with its home room and a `general` task room beneath it.
The home room shows a team-flow setup card until a project owner or operator
chooses a flow: **A · Leader and workers**, **B · Leader and dispatcher**,
**C · Leader and advisor**, **D · Leader, advisor and dispatcher**, or
**E · Custom**. A vertical list shows each flow's
description beside an agent topology drawn from who may spawn whom (three
worker positions; C and D also draw the advisor under the leader with a dashed
"consults" edge); the diagram opens at full size. Rooms to create appear in
the change preview. Choosing A, B, C, or D starts a wizard for the leader's
machine, harness, and model, a dispatcher for B or D, an advisor for C or D,
worker and reviewer defaults when enabled, and project settings. In a
dispatcher flow the Dispatcher step starts with one dispatcher, which is
usually enough (the leader can open and close tracks at runtime), and can add
several by hand (up to eight), each with its own track name: `routing` for the first, or
`routing-<name>` for another, with a duplicate track refused; the step shows
each dispatcher's seat and track, and the migration wizard shows the tracks
kept and the track rooms the change will create. Each role
step preselects the role's saved default, else the harness default; the
Advisor step asks for a stronger model than the leader's. A summary previews
the changes; **Create team** applies them and starts the leader (and B's
dispatcher or dispatchers, C's advisor, or D's dispatcher or dispatchers and
advisor) together. Back keeps
the unsaved choices. E ends with **Keep
current**. Existing projects start on E; saving it closes the setup prompt.
The "Maximum workers and reviewers" setting counts task roles; the flow's
leader and optional dispatcher or advisor are excluded, as the wizard's hint explains.
Project settings also has **Workers per dispatcher** (`dispatcher_worker_quota`,
0 to 100, default 0 for unlimited): the live non-core agents one dispatcher's
track may hold, checked before the project cap; a spawn, resume or track move
over it is refused naming the dispatcher, its live count and the quota.
While setup is open, the wizard fills the message area and scrolls within it;
the composer remains visible but disabled with a setup hint. Choosing a flow
enables it without a reload, and the room's messages return when setup closes.
If the flow list fails to load, the composer remains usable and the card offers Retry.
Each card also says when its flow fits, and Custom, always last, follows the
four flows.
Settings → Agents → Agent runtime has a **Compaction ceiling** group. The
global default is 80% of the model window with a 730,000-token cap; saving
another percentage or cap changes future turns. A model override keyed by
`provider/model` beats a bare model id. The role editor and an agent's profile
each offer a percentage or token override; the agent wins over the role, the
role over the model, and the model over the global default. The global cap
still applies to every override. A supervisor must advertise
`supports_compaction_setting` to use these settings; the memory tooltip says
when it needs an update. Claude Code uses its own compaction behavior because
its model window is known only after launch; its tooltip says the layered
setting does not apply.

Settings → Agents → Agent runtime has an instance-wide **Reviewer agents**
switch, off by default on a new install (the bootstrap seeds it off; an
install that already stored a value keeps it). Initial team setup asks about
reviewer agents in its own step — keep off is preselected and labelled
"(recommended)", turn on is the alternative, and the step shows the trade-off
(an independent second agent reviews every result before it is accepted, and
catches bugs, missing tests and gaps against the brief; about twice the tokens
and wall time per task, waiting for review rounds, occasional false findings,
and the reviewer role needs its own model pool). Project settings offers
Inherit, On, and Off per project, with the same trade-off beside the switch. A
new project's stored value is off. When off, new reviewer agents and roles
extending reviewer cannot be spawned or assigned to another agent; existing
reviewers keep running. Turning the setting on makes the reviewer role used,
so the empty-pool popup asks for its pool. The setup wizard and Spawn dialog
omit reviewer choices while the effective setting is off.
Project settings → Team flow shows the current flow and a **Change team flow**
button that opens the same wizard the home room uses in a wide dialog above
settings (full screen on a phone). The current flow has an explicit
**Current** badge, and on a phone each flow diagram sits below its
description. Closing the wizard returns to settings; applying a change
closes it. For a project that
already has a flow the wizard is a migration: the leader is the only constant,
and every other agent is kept, added, or handed off and stopped. After you pick
a flow the server returns a plan, and each role of the new flow gets a step
with a status banner ("Leader is kept between A → B migration", "Dispatcher is
new in B and will be added", "Dispatcher isn't used in A. It will hand off its
context to the leader and will be stopped", "Workers are kept between B → A
migration"). A kept agent shows what it runs now and an owner or operator can
switch it to another harness or model; a new agent gets the same machine, tool,
model and name pickers as Spawn; the Workers step lists the kept workers and
reviewers and sets the defaults for new ones. Stopped agents stay as they are,
so the steps and the summary list only the active agents and count the stopped
ones in one line ("28 stopped agents, unchanged"). A 💡 panel groups recommended
models for the role and flow by every available harness on the selected
machine, checks each against its live catalog, and highlights the selected
harness. It is hidden when none is offered. The summary previews the
agents that are kept, added and leaving, new rooms, restrictions and
incompatible memberships (each removed only when ticked), and warns that
every agent first finishes its current turn, so the change can take a while.
Archived rooms do not appear as conflicts or get reused for new flow rooms.
Switching waits for current turns and any departing role's handoff; the
progress view shows each agent (waiting, finishing its current turn, done),
warns when a turn has stalled for fifteen minutes, offers **Cancel** until
applying starts, and reopens by itself if a change is already running. A change
that waits for a long turn can **Continue in background** (an icon button in the
progress view): the dialog closes, the change keeps going, and Project settings →
Team flow shows its progress (and the outcome, until dismissed; the dismissal
is remembered per project in the browser, so the outcome is still there after
a reload). Next to an agent
the change is waiting for, **Interrupt now** (after a confirmation) cuts its turn,
so the change goes on. The agent keeps running and what it was asked is queued
again; an agent the new flow does not keep then hands off and stops as planned.
On a machine with an older supervisor the turn is cut by stopping the agent
instead: a kept agent is started again once its turn is gone and the change
waits for that restart, an agent the new flow stops anyway stays stopped. When a change finishes, one system message (`Team flow changed: a → b.
Added: … Stopped: …`) is posted in the project's home and general rooms. The
drain marks idle kept agents ready and tells them the change is pending even
while another agent is still finishing. A departing agent that is stopped or
blocked by recovery uses an automatic handoff instead of waiting for a turn
it cannot run; an unresolved turn still holds the drain until recovery ends.
The preview labels stopped kept agents as stopped and omits leaving agents
from membership-removal choices. Progress shows planned new roles during the
drain, before their agent records are created.
The completed progress view lists each agent's result until the person selects
**Done**. The leader receives the departing role's handoff as readable
labeled text in their restricted room. A stopped dispatcher or advisor can
be reactivated with the same identity and a fresh agent-tools key if a later
flow needs it again. Handoff details stay in a shared restricted room or an
agent DM; general gets a short notice without that content.
Already-stopped roles outside the new flow do not appear as departing roles.
Transient drain errors retry, while an unconfirmed start or stop after twenty
minutes fails the migration.
An idle departing agent settles as soon as its supervisor confirms the stop.
Unchanged kept agents continue without a restart and receive their own role
notice in an open home room, addressed only to them. Changed agents use the
normal switch with handoff. A
departing dispatcher or advisor hands off active task work to the leader and
stops; the leader joins its task rooms. The project keeps every room, message,
and agent record. Archived projects cannot change flow. Choosing Custom keeps
the one-step apply; no agents change. Viewers see the current flow read-only.
In B, a private routing room connects the leader with the
singleton dispatcher. The leader writes specs there; the dispatcher manages
task rooms, workers, and reviewers. Research and planning questions the leader
may hand to a researcher directly: the leader spawns its own researchers (from
the role's pool) and reads their reports, while the dispatcher spawns the
workers a specification calls for. For that the leader may also create rooms
with purpose `research` (`create_room`, under home or `general`) and is a
member of them; every other purpose stays with the dispatcher (409
`team_flow_rule` for the leader). A task-room message can reference a
routing brief by `#N`; the worker-room chat shows the one granted message
inline, without exposing the routing conversation.
In A, B, C and D, `general` is the project-wide room for announcements and
coordination: the leader belongs to it in every flow, a dispatcher also
belongs to it in B and D while the advisor belongs to it in C only.
Specifications still pass through the right track's routing room, while task work stays in task rooms.
In C and D, a restricted `advice` room connects the leader with the advisor:
the advisor joins advice and general in C and advice only in D; in both it may
join home explicitly.
The advisor is a singleton core role excluded from the live-agent cap, wakes
on addressed messages and human direct messages, and never edits, implements
or spawns. Only the leader consults the advisor; any other agent asking to
message it is refused with 403 `forbidden` ("only the project leader may
consult the advisor; bring the question to the leader instead"). The leader
may cite a task-room message in advice to grant the advisor that one message.
In D, the leader writes specifications and consults the advisor, every
dispatcher manages its own routing room and task track, and the leader is
never a member of a task room. The leader joins home, routing rooms, advice
and general automatically; the advisor joins advice only and stays out of
routing, general and task rooms. Migrating from C lists existing leader
task-room memberships and the advisor's `general` membership as conflicts to
remove.
Flow-created `routing` and `general` rooms sit beneath the project's home
room in the sidebar. Existing flow rooms at the project root are moved beneath
the home room when the database upgrades.
A lead's or dispatcher's home room follows its seat: whenever a lead or
dispatcher is seated in its role's flow room, that room becomes its home — the
project home room for a lead and the flow's routing room (the room the flow
stores with the `routing` key, whatever its title) for a dispatcher — replacing
a task-room home or none, never another flow room. A worker's home comes from
the first non-DM room it joins. A database upgrade applied the same rule to
existing seats. A coordinator that was never seated in its flow room keeps no
home: with a NULL home it is skipped by bulk control, and once stopped it still
holds its name (a NULL home is treated as open, so the 24-hour name-free rule
never fires) — accepted, since a stopped coordinator cannot be resumed anyway.
Owners and operators see restricted rooms in the sidebar with a lock icon.
Initial A/B/C/D setup also has a keyed team-setup API that commits the flow,
project settings, role defaults, and the initial leader (plus one or more
dispatchers and their routing track rooms for B, advisor for C, dispatcher(s)
and advisor for D) together before requesting their supervisor spawns.
The home room is the lead's: with the project setting **Home room: lead only**
(on by default, in the home room's Project section) the spawn dialog there
offers only lead roles and the server refuses others with `home_is_lead_only`;
workers go into task rooms such as `general`. Turning it on leaves agents
already in the home room alone.
The home room header opens the leader-maintained **Project handbook** in its
own read-only page beside Room settings. Project members see five rendered
Markdown sections, the last update's author and time, line-budget status,
and paginated revision history with diffs and older
snapshots. The web view is read-only; the leader maintains the handbook through
agent tools.

## Usage, limits and account switching

Settings → Server → Accounts shows Codex, Claude Code, GitHub Copilot, Mistral, and
Ollama Cloud usage snapshots. Codex and Claude use local OAuth files; the
other providers are configured in Settings. Provider secrets stay in the
private `usages/config.json` under the v2 config root. Usage polling never
refreshes harness tokens or writes their credential files; expired tokens
retain a stale snapshot until the harness renews them (on an install migrated
with `aimebu switcher migrate-copies` the server's token refresher renews them
instead; see [account switching](switcher.md#token-refresher)). Optional
scheduled idle-profile warmup opens five-hour usage windows through a short CLI
request ([warmup settings](usages.md#scheduled-idle-account-warmup-account-maintenance)). The optional account
switcher can capture and swap Codex and Claude file-based logins on the host
machine. The server can also switch accounts for you when a profile runs out of
quota ([automatic account switching](quota-switcher.md), off by default). Each account has
one Session % and Weekly % limit in the switcher (whole percentages 0 to 100,
where 0 is unrestricted and 100 is valid and reached at 100% used); reaching
either holds new turns on the active account, and a persisted `limit_guard_reached`
event alerts the owner once until usage falls below the limit. Those limits and
the profile order remain editable while automatic switching is off; saving keeps
it off and the saved limits still hold new turns. Separately, **daily limits** cap what a
project may spend in a day (cost and turns, all its rooms together): the owner sets a
default in Settings → Server → Accounts, and each project inherits it, sets its own, or has no
limit in Project settings. Fresh provider windows at or below 20% and 10%
remaining create global Inbox alerts for the owner and global admins. The
owner can change those thresholds in Settings → Server → Accounts; only the owner sees
account details or changes anything there, and global admins can open the
Usages view read-only (limits and profile names, nothing that names an account
or how it signs in). See
[usage snapshots](usages.md) and
[account switching](switcher.md). An explicit
`aimebu switcher use <tool> <profile> --force` installs stored credentials
without an incoming refresh when an expired account needs a new login.
Its files use the v1 switcher format under the selected config root. The
default `~/.aimebu` root uses existing profiles in place; an explicit
`AIMEBU_CONFIG_DIR` selects another root when needed.
Set `AIMEBU_USAGES=0` to disable credential reads and usage requests. The web UI is served as one entry script (`/bundle/app.js`) the server bundles when it starts (esbuild as a Go library, no node), with code splitting: Settings' dialog and pages, the v1 import wizard, Memory (knowledge), the project handbook, Health, Onboarding, the first-run setup, the team setup page, the emoji picker and the agent log popup are chunks (`/bundle/<name>-<hash>.js`, served packed and cached for good under their content-hashed names) that the page fetches when it first needs them (`web/js/lazy.js` and `lazy-panels.js` queue the calls the app makes meanwhile and replay them; the likely ones, Settings among them, are also fetched when the browser is idle after sign-in). Each script has its source map beside it (`<script>.map`, served unpacked) and a debug id shared by the two (see docs/telemetry.md). Code the entry shares with them is a chunk the page hints (`modulepreload`) so it starts with the entry. The sign-in page stays in the entry, so a signed-out page always draws. A chunk that cannot be fetched (the new build's server has none of the old build's chunks) makes the page ask `/api/buildinfo`: another build reloads the page when nothing typed would be lost, or keeps a "A new version is ready, reload to continue" bar; the same build shows a short error and is retried on the next use. What was queued for a chunk is dropped when the session ends. The entry and all scripts together have exact byte ceilings (not the measured sizes: esbuild's output is byte-stable for the same sources; `internal/server/web_bundle_test.go` holds the constants). No gzipped size is gated: the gzip comes from Go's compress/flate and its output differs between Go toolchains, so the test only logs it; `AIMEBU_WEB_BUNDLE=off` serves its ~240 separate modules instead, for debugging in a browser. The server starts or adopts its local supervisor, a process of its own,
automatically unless the host machine is Disabled in Settings → Machines.
`AIMEBU_EMBEDDED_SUPERVISOR=0` disables the local supervisor for a remote-only server;
`=1` does not override a disabled host machine. A machine can be limited to selected
projects there; an empty selected list admits none, while All projects is the
default. Stop or move active agents before excluding their project or disabling
the host.
`AIMEBU_SUPERVISOR` no longer selects anything: a server that has it set logs
that it is ignored.
Set `AIMEBU_STUCK_MINUTES` to a whole number from 1 to 1440 to change the
stuck-turn threshold (default 10 minutes). The server compares the running
turn's latest activity or usage event with that threshold, and a running
tool (an announced start or a probing turn's busy answer) keeps the turn from
counting as stuck until it finishes or the turn ends.

Set `AIMEBU_BASE_DRIFT_MIN` (default 5; 0 turns it off) to the number of
commits a room worktree must be behind the tip of its base ref before the
turn context says so (see [adapter.md](adapter.md)). `AIMEBU_DEBUG=1` logs
the lookups that could not be answered.


## The web UI: chat, composer, messages and settings

Settings is a tree, as on an iPad or iPhone. On a wide screen the left column has a search box and the sections with their categories; the right column
shows the chosen category: its icon, name and a line about it, its subcategories as rows with ›, then its settings. On a phone the levels stack: the list of
categories, then one category under a ← button and a centred title.

- **Personal:** Appearance (theme, room preview), Chat (system events, debug inspector, join agent chats automatically: joins you to every agent chat you may join, now and as new ones start, and leaves your existing joins alone when turned off), Notifications, Account (password, signed-in sessions, date and time).
- **Server:** Users & invites, Accounts, Usage (owner or admin), Telemetry, Storage & performance (message expiry, prompt cache), Backup & restore (owner or admin).
- **Agents** (owner or admin, except Agent runtime, which everyone can read): Roles, Prompts, Macros, Harnesses & models, Machines, Agent runtime.

The box above the sections searches every setting by name, description and keywords, in categories you have not opened. A result shows its path (Agents ›
Prompts › Mentions); clicking it (or Enter on the first) opens the category and briefly highlights the setting. Settings your account may not open are never
found. Every level has an address, so the browser's Back and Forward move between the levels and a link opens Settings where it points: `#settings`,
`#settings/personal/chat`, `#settings/server/storage/prompt-cache`. Opening Settings adds a history entry and closing it returns the address to the room; a link
opened with no room behind it closes onto the open room instead of leaving the app. Who sees a category is the rule of the page it holds; an unknown or hidden
address opens the nearest level the account may see. `web/js/pages/shell/registry.js` is the one list the navigation, the addresses and search read (each
category, and each setting with its name, description and keywords); `scripts/test-settings-registry.cjs` fails when a page draws a setting the registry does
not know. The old page names (`settings.open('usages')`) still work.

A room's settings and a project's are the same kind of dialog: the shell, registry and search are shared (`createRegistry` builds one registry per scope), and
each scope has its own registry. **Room settings** (every room) has the categories General (title, details, hide room), Members, Notifications, Agents
(Control, Schedules), Memory & notes, Workspace (Git worktree, Room usage, with a link to the project's usage in a home room) and Leave & remove. In the home
room the dialog is **Project settings** and the project's categories come first: General (the project folder), Agents (control, role defaults, reviewers,
home room), Team flow, Recovery & worktrees, Commands & Git (commit guard, command environment, reclaimable build dirs), Limits & usage, Claude Code
sessions (when the importer applies) and Danger zone (archive, reopen, delete). A
category with nothing the viewer may see is not listed. Subcategory links to controls hidden for this room are omitted too (for example, agent control and Git
worktrees in a private chat). The addresses are `#room/<room id>/settings[/<category>[/<sub>]]` and `#project/<project id>/settings[/<category>[/<sub>]]`
(a project's resolves to its home room); `#settings/...` stays the global Settings, and `#<room id>` is
still a room. They behave like the global Settings' (Back and Forward walk the levels, a link opens the dialog once the room is open and closes onto the room).
When another room is selected, a history entry for the previous room's settings gives way to the selected room's address.
`web/js/pages/shell/room-registry.js` is the list they read; `scripts/test-room-registry.cjs` and `scripts/test-room-settings-nav-page.cjs` cover it.

Open `http://127.0.0.1:9997/` for the embedded web UI. It currently supports
owner sign-in, projects and their task rooms, chat, replies, reactions, and
live updates. Message text fills the whole bubble on every screen (there is no line-length cap). Message bodies render a safe Markdown subset, including GFM
tables with column alignment, inline formatting in cells, and horizontal
scrolling for wide tables, bare-URL autolinks, `#42` message links,
indented code, `~~strikethrough~~`, `<u>underline</u>` (the only HTML tag recognised; any other angle bracket stays text), and `mailto:` links (also `[text](address "title")`, which carries the title, addresses with spaces, which are encoded, and `<https://…>`; only http, https and mailto links are ever live). Lists nest by indentation (bulleted and numbered, mixed), `- [ ]` and `- [x]` items show a disabled checkbox, and `---` is a horizontal rule. Backtick and tilde fences close only on a run of the same character at least as long as the opener. A fence inside a list item may sit up to three columns past the item's text column at any nesting depth, and the server's mention scanner reads it the same way, so what shows as code never wakes an agent. A fence that never closes is shown as typed, with the rest read as Markdown. Mentions and room references inside closed code blocks are not live. Code blocks have a
Copy button on hover, focus, and touch (also in the raw view; it falls back
to `execCommand` on non-secure origins). A fenced block that names a
language (`go`/`golang`, `js`, `ts`, `python`, `bash`, `sql`, `yaml`, ... 27
grammars) is syntax-highlighted with the vendored highlight.js, loaded only
when such a block is shown and only for that language, with token colours from
the theme variables; blocks over 40 000 characters, unknown languages and
unlabelled blocks stay plain. ```` ```diff ````/```` ```patch ```` blocks, and
unlabelled blocks that are unified diffs, get green added lines, red removed
lines and styled hunk and file headers from our own renderer. Highlighting
only wraps the same text in spans, so Copy still copies the raw source. Live `@mentions` in messages are
highlighted and typing `@` in the composer offers group tags, role keys, room
agents, and human logins (in an ordinary room that is every active project
member; a private chat offers only its two people). Typing `:` and two or more
letters in the composer offers emoji by `:shortcode:` (Enter, Tab or a click
inserts the glyph; a complete `:shrug:` converts in place; code spans, fenced
blocks, URLs and times like `10:30` are left alone). The emoji button in the
composer, and "Find another reaction" on a message, open the emoji picker:
two sections before the categories, each with an SVG tab icon ("Frequently used":
the person's own most used emoji, counted on the server from the reactions they
add and the emoji in messages they send, at most 36, hidden while it is empty;
and "Getting work done": a fixed set of 26), then category tabs, search by name, alias or tag, keyboard navigation, a hover
preview, and a skin-tone selector remembered in `localStorage` (every person in
a joined emoji such as 🧑‍🤝‍🧑 or 💏 gets the tone; a bottom sheet on a phone). It is one shared popover that opens beside its button (to the right of it, above it where there is room, inside the window) and draws only the rows in view of its virtual grid, about a hundred cells instead of the 1,900 of the database; between opens it is out of the page. The emoji data is the vendored gemoji database in
`web/vendor/gemoji/` (see `web/vendor/README.md`). A reply is a message in the room like any other and shows its quote; the conversation it belongs to (the root and everything replying down the chain) opens in a side panel.
Menus and popovers are one-at-a-time across the web UI: opening a system-events panel, top-bar overflow, room or project menu, context menu, emoji picker, sort menu, health or usages panel, message usage popover or the spawn dialog's continue menu closes the previously open one without moving focus back to its old anchor; focus stays in the newly opened overlay. Escape, a close button or clicking the same toggle restores focus to its anchor, while outside clicks and unmounting close without the focus bounce.
Agent final answers can add display-only visual plan blocks using the v1
vocabulary (Markdown, file tree, data model, endpoint, annotated code, diff,
checklist, question form, diagram, canvas, or prototype) and collapsed Markdown
appendix pages. Imported v1 messages use the same renderer. Unknown shapes
appear as escaped raw content, except that a block whose `data` is a bare string is read as its text. Plan diff blocks use the same diff renderer as fenced diffs, and plan blocks keep quote line breaks and the compact code block styling. Mermaid diagrams load the vendored v1 renderer
only when needed, with strict security, one retry when the first render ends in an error graphic, and a source fallback on render failure.
Agents also receive a bounded text rendering of visual blocks and appendix
pages in room notes. Put the substance of a plan or handoff in its message body.
The composer accepts up to four files per message (10 MB each) through paste,
drop, or the file picker. Files
upload immediately, and sending waits until they finish. Images open in a
mobile-friendly viewer; other files download. An SVG that passes a strict
safety check (no script, no external references) counts as an image and is
shown only through an `<img>` thumbnail, never as page markup; agents get its
source text; one that fails stays a download. Room access protects every file,
including private chats. Agents fetch delivered files on demand through a
scoped MCP tool or, for Pi Docker, a turn-scoped HTTP endpoint.
Agent messages show the agent's room name and role emoji, a harness icon whose
tooltip names the tool and model recorded when that message was sent (unknown
history has no model tooltip), and a liveness dot (green working or idle, amber when
the agent waits for a recovery or approval decision, red when stopped or lost;
a sender with no live agent record shows as departed once the room's roster is accepted (including an accepted empty list),
and one that exists only in imported v1 history is red too, with the tooltip
"Imported from v1 (no live agent)"). While the roster is loading, stale or unavailable, a
native sender whose record is not known yet says "Agent details loading" (loading, or a stale
last-known roster) or "Agent details unavailable" (a roster that could not be read) with no
departed label, liveness dot, runtime claim or profile action; a roster that cannot be read or
has not been refreshed yet is not a departure. A message that needs a
human shows a bell icon. A task-result handoff shows its outcome next to the sender
as a bordered word with a glyph: ✓ Done (green border), ◐ Partial (dashed
amber border) or ✕ Failed (white on solid red, bold, so it stands out in every
theme without relying on colour). A handoff from before outcomes, or from a turn
dispatched to a supervisor that predates them, shows no badge. A model switch handoff appears as a compact card naming the
agent, old and new runtimes, and summary source; its **Show** button opens a
dialog with the handoff and a Copy button. The dialog follows the viewer's
rendered or raw Markdown setting. Older handoffs without card metadata still hide their
routing prefix in the message text.
Each room keeps its last accepted roster for the session: a room change shows the destination
room's last-known cards and sender records at once, marked stale while its roster is read again,
with their controls off; a room not yet opened this session shows loading until its roster is
accepted. Only an accepted empty list is proof that its agents have left. A 404 or a failed read
is unavailable (keeping any last-known cards shown but not confirmed), and a retry shows stale or
loading again; records from another room's session cache never populate this room, and open
profiles, mentions and output do not carry over a room change. Signing out, session loss, or a
confirmed open room or project removal clears the per-room cache and resets the source's
records, output sharing and epoch, so late responses and event callbacks from before the reset
cannot restore them.
System notices are one small grey line centred in the chat column in every
theme. A long one
(over 160 characters or more than one line) shows its first line and an inline
**Show more** link. It opens a dialog with the full body and Copy;
the rendered or raw Markdown setting applies there too. Shorter notices stay inline.
A chart icon beside an agent message's
`#42` opens a popover with what the turn behind it spent
(tokens, cost labelled when it uses the dated [model price list](pricing.md),
model, and its place among the turn's messages, such as "2 of 3"); these are the turn's figures, not
per-message ones, and an unreported figure shows as a dash, never zero. The `#42` number is the message's own number, one sequence across every room (as in v1, where an imported message keeps its v1 number); it copies itself, a `#42` in text links to that message (opening its room when it is elsewhere), and an agent may name a message by it. Hovering or focusing a
message shows its actions as one compact toolbar that overlays and reserves no space and covers no text: at the top-right corner of the message, over
its top edge (it extends to the left when the bubble is narrower than the toolbar), for every message, starting with the person's three **quick reactions** (👍 🆗 ✅ until they choose others in Settings → Chat → Quick reactions, kept on the server so every device shows the same; one click adds the reaction and the next removes it; on a phone or a touch screen they lead the message's menu instead) and ending with a ⋮ **More actions** button that opens the message's menu, anchored to the button and kept on the screen (flipped or shifted near an edge). Every sender line is at the left, clear of it. The toolbar also holds a **Quote in reply** button between the reply and the thread buttons: it quotes the message into a reply — the text selected inside it when the press began, otherwise the whole message — setting the reply chip and putting a blockquote excerpt at the caret in the composer: at most 400 characters, every line prefixed `> `, and its Markdown escaped outside inline code spans (`\` first, then a backtick, a tilde, `@` and `#`), so a quoted mention or `#42`/`#room_…` reference reads as prose and no code fence can open out of the quote. The renderer consumes those escapes inside bare URLs, autolinks and link destinations before building a link, so a quoted recognised link (http, https, mailto, aimebu or an agent-output address) keeps its text and href, including inside emphasis or `<u>`; a relative or unsupported link destination renders only its label as escaped prose, with no live reference, and an over-long cut leaves the escaped `#`/`@` literal with no dangling escape. An inline code span of one or two backticks that closes stays a `code` element with its `#` and `@` inside code while the excerpt fits; an over-long excerpt escapes all code spans before cutting so no raw span text leaks. A bare entity id selected inside the quoted excerpt (`agt_…`, `usr_…`, `msg_…`, `cmd_…` or `room_…`) still resolves to its chip or link, an escaped `@agt_…` or `@usr_…` renders once as a single literal `@` id, and the escaped `@` mention stays prose; a blockquote a person types is ordinary Markdown, so its references resolve as anywhere else. No Quote is offered in a restricted room, in a room the viewer cannot write in, or on a system notice. Selecting text inside one message with a mouse or a pen opens a small **Quote** popover over the selection with the same one job; a selection that reaches into another message, or into a system notice, and a selection made by touch (the platform's own selection menu is there) opens none — on a touch screen the toolbar's Quote button, shown with the toolbar when the tap selects the message, is the way. Escape, a press outside the popover, or a scroll (a moment's grace keeps it over the drag that made the selection) dismiss it, and quoting clears the highlight.
On a phone a tap selects a message (its own or anyone's) and the toolbar floats at its top-right corner, overlapping its top edge, out of the flow, so the row never grows when it opens. A restricted room shows a lock beside its title in the
chat header as well as in the sidebar. With the sidebar's last-message previews on, a room that holds only system notices says "Only system messages", and one whose newest message from a person has no text
(only an attachment) says "Attachment" with a paperclip icon (the room list carries `user_message_count` for this). On a touch screen a tap on a message shows it under the message: find another reaction (opens the emoji picker), reply (↩), reply in a thread, and a last ⋮ **More actions** button. The ⋮ opens the message's menu (the one a right-click opens, below) anchored to the button, so the less common actions — among them copy text and copy link, which are not separate toolbar buttons — stay one short bar: reactions, reply, quote, thread, ⋮. The root of a conversation
shows an "N replies" chip counting the whole conversation. In the panel, a message's reply button makes the panel's next send answer that message (a chip above the box names it; cancelling answers the root again), and there is no thread button there. The panel shows the conversation like `tree` (depth first, a reply under its parent, with guide lines). A reply that comes in away from the end is marked by a pill that leads to it, and a send goes to its own row. Arrow keys, Home and End move through the buttons. A row's toolbar is not in the page until the row is hovered, focused or touched (it is about 30 DOM nodes a row, more than half of a 100-message room's page); only the last three rows reached keep theirs, and a row that holds the focus, the pointer or an open menu keeps its own. System messages
appear as compact inline notices. UI experiments run behind an A/B/C pill (up to A–E, one letter per option label) in the top bar (`web/js/ui-variant.js`): an
experiment registers a name and labels for its options, the pill then reads "UI A | B | C … — TESTING: <name>" with the chosen option
underlined (`?ui=<experiment>:<a|b|c|d|e>` forces one and a bare or stale `?ui=` is stripped; the choice is kept per experiment in this browser), and with no experiment active the pill is hidden. An experiment can also be hidden: its pill shows only in a browser that opted in (`?ui=` naming it, once), and everyone else gets option A. No experiment is running now; pages moving to Preact replace their legacy module directly (see [docs/design/frontend-preact.md](design/frontend-preact.md)). The message composer (`web/js/composer.js`, main and thread) is a rich-text editor (ProseMirror, vendored in `web/vendor/prosemirror/` and loaded the first time it is used) with a Slack-like toolbar (a row across the full width over the input, with attach and emoji as its first items; on a small screen they move to the bottom row; on a phone, and on a touch screen up to 900px wide, the composer is one row of attach, emoji, **Aa**, the input and send, in the thread composer too, and the toolbar opens above it when Aa is pressed and closes when it is pressed again, a view state of each composer that is not stored, while a phone held sideways hides the toolbar and puts Aa in the input's corner): bold, italic, underline, strikethrough, link, numbered and bulleted lists, quote, code and code block. Each button shows as pressed while its mark or block is on at the selection. The link button (or Ctrl or ⌘ + K) opens a small address row under the toolbar row: Enter adds the link, Escape cancels, and anything but an http, https or mailto address is refused with an inline message; on a link the button takes the link off. Keyboard shortcuts are Ctrl or ⌘ + B, I, U, K; + Shift X for strikethrough, 7/8/9 for the lists and quote, C for code; + Alt + Shift C for a code block. Typing converts as in a chat editor (`**x**`, `_x_`, `~~x~~`, backticks, `- `, `1. `, `> `, a code fence); Shift+Enter continues a list and a plain Enter sends. The **Aa** button at the toolbar's right end (or inside the textarea, when it is off; on a phone it shows or hides the toolbar instead, and with formatting off it turns formatting on) turns formatting off: a plain textarea with no toolbar, frame or editor, where Markdown is typed as text. The choice is kept in this browser and shared by the message and thread composers; the Markdown text is exactly what it was when you switch either way (the editor shows a draft as plain text, so switching writes nothing back unless you edited in the editor). Pasting Markdown text into the editor (`**bold**`, `` `code` ``, lists, quotes, code fences, links) turns it into formatting; so does HTML that a code editor copies as plain spans, and HTML copied from a rendered message keeps its formatting without the code blocks' Copy buttons. Plain prose stays plain, and so does a paste with something the editor has no place for (a heading, a table, a rule, an image or a task list) or one made with Shift held (paste as plain text). The `@`, `<`, `/` and `:` pickers and image paste work in both modes. The message always goes out as the Markdown in the box, with underline as `<u>…</u>`; characters typed in the editor are not escaped (the renderer has no escapes either), so a literal `**` in the editor is sent as bold, and pasted links are kept only for http, https and mailto. The top-bar Knowledge viewer curates
project memory, which starts disabled
for each project. Enabling it lets project agents save facts and receive them
with normal turns. The Notes button in each task room stores notes with that
task even when project memory is disabled. Each edit records its author and
revision; project viewers can read but cannot change records.
The viewer opens on **All visible**, which lists the facts of the project chosen in its "Project facts from" picker, every user
profile and the shared agent notes together, each tagged with its scope. A usage
bar per scope (project, each profile, shared notes) shows bytes used against
that scope's cap. **Clear filtered** deletes the editable records of the current
view and **Clear all** does the same across All visible.
When approving a pending profile or shared note would exceed its scope cap,
Inbox reports the current bytes used and the cap with a suggestion to shorten
or delete a record. The approval card stays open for another attempt.
Room settings can turn off message and task-note recall for one room while the
project setting stays on. This does not erase saved records. Agent tools can
list, revise, and remove records with revision checks, and link new facts to a
source message from a joined room.
Each successful agent add, update, or removal writes a system notice in the
room of the calling turn. It names the agent, scope, action, and approval
state, and links to the record in Memory at that notice's revision
(`aimebu:memory:<scope>:<scope_key>:<record_id>:<rev>`). A pending profile or
shared note also links to its Inbox approval item. A task note may belong to
another room; the notice names that room while staying in the calling room.
Memory links render as safe inline Markdown links in both the short notice row
and the opened notice dialog, and following one routes within the app. Old
links without a revision still open the current record; a malformed address
stays plain text, and a link to a missing or inaccessible record reports an
unavailable state in the viewer.
Each record has a read-only history: the History button opens its newest
snapshot, and a memory link with a revision opens exactly that snapshot
instead of the live record (a revision link never redirects into a pending
review). Revision 1 shows its body without a diff; a later revision shows its
body and a unified or split diff against the nearest lower recorded snapshot,
says "No earlier version recorded." when that earlier snapshot is missing,
and a deleted record keeps its earlier snapshots with a tombstone final
revision. Back to current returns to the scope list. Profile history is
available only to the profile's person and the installation owner or admins;
peers see no History action.
An agent memory write without a running turn is refused so it cannot change
memory without a room notice.


## Agents: cards, spawn, roles and private chats

Agent cards show harness icons, a role emoji with its name on hover, a state pill, and a live working timer when an
agent is in a turn — or is running a long command (`run_command`): an idle harness with a running command says "working" in the pill like any working agent (a long "Running: <label>" overflowed the collapsed card; the age counts from the command's confirmed start), with the command, its age and its place in the shared test queue (`Test queue #N`) on hover, and the members column says Running for the same state. Expand a card for activity, the memory gauge, and its
last-seen tooltip; secondary actions appear on hover, focus, or touch. Agent
cards offer a tool/model switch that keeps
the agent identity, role, and rooms. Before confirmation, a preview shows
the handoff and context the new session will receive. The old agent finishes
its current turn and prepares a handoff; the new session receives it with
recent room history, plus the project handbook for a leader. If handoff is
unavailable, an automatic summary is used. The card shows handoff, switch,
and start progress, with controls to retry handoff, continue without it, or
cancel before the new session starts. A memory gauge shows reported context
use against the reported window, with input/output tokens and recorded cost
(labelled when it includes a price-list estimate)
in its tooltip;
Claude Code uses its last main-thread assistant message for the context
estimate, and the gauge label caps at 100%;
unknown values appear as “—”. Compaction posts a room notice with the reported
before and after token counts. The spawn dialog's Name field starts with a free name from the server's pool (its dice button asks for another; an empty field lets the server pick), and a refused name is answered under the field. The dialog reads tool availability,
detected CLI versions, and model choices from the server catalog (the owner edits
the models of each harness in Settings → Agents → Harnesses & models; there is no
default model: the Spawn dialog preselects the first model of the role's pool, labelled "(recommended)" when
Auto-decide wrote it, and a manually removed model is never replaced, while an agent keeps a detected model that disappears from the harness); unavailable
tools show the reason and cannot be selected. Settings → Agents → Roles edits the
global role names, emoji, instructions, cardinality, capabilities, and ordered
default harness/model choices. Each role also has an **Extension** field (the
instance owner's alone): text added after the instructions without replacing
them, so an update to a built-in default keeps flowing, and a **Show final
prompt** preview of what an agent of the role is told, extension included, as
last saved. Each role picks defaults in turn (with a durable
cursor per project and role), randomly, or by priority (always the first
entry that is not skipped: its login is rejected, its usage is at or above the
project's prelimit threshold, or its launcher is unavailable; no cursor moves,
so the first entry wins again once healthy). In turn stays the default for every
role, and project settings can inherit or
override each role's list and mode; an empty list leaves the choice manual.
For built-in roles, the shipped instructions of the running build are used
until the owner saves different text. Saving the shipped text or resetting the
role returns to that default. On upgrade to this behavior, the prior saved
body is archived for manual recovery as described in [upgrade notes](upgrade-notes.md#built-in-role-instructions-follow-the-running-build).
When the shipped instructions change after a built-in role's body was edited,
Settings → Agents → Roles marks that role quietly. Its editor compares the
default saved when the edit was made with the new default. For an older edit
whose earlier default is unknown, it compares the owner's text with the new
default and says why. **Use the new default** asks for confirmation and discards only the
body edit. **Keep my version** retains the body and acknowledges the current
default. Existing edits whose earlier default is unknown show the marker once.
The marker stays in Settings and does not create an Inbox item or notification.
Unavailable machines, unmapped project folders, launchers, and models are skipped. So is an entry whose provider's active login is already known rejected in the usage snapshot (`auth_missing`, or an expired token), or whose provider is at a usage cap now: the active profile reads a window at 100% whose reset has not come, or the store still holds the provider limit the tool's last turn on the launcher's machine met. The pool also skips an entry whose provider's latest fresh reading (at most 15 minutes old) puts any session or weekly window at or above the project's prelimit threshold (the `usage_skip_threshold` project setting, default 90, shown as "Usage prelimit threshold (%)" on the project settings page), naming the windows and their resets in the skip ("skipped codex/native/gpt-6-sol: usage prelimit (session 92% resets 2026-12-06T00:26:00Z)"). The pool picks the next healthy entry in rotation order and the spawn notice names the skip ("skipped codex/native/gpt-6-sol: login rejected", "skipped codex/native/gpt-6-sol: usage limited"); an errored snapshot alone does not establish a cap (the profile keeps its previous windows under an errored status, and that retained cap is not the account's confirmed state) while the store's provider limit — recorded from the turn's own process evidence — can still skip whatever the snapshot says; a snapshot skip needs an `ok` status, and a transient HTTP 429 without an exhausted window is not a cap either; the prelimit skip follows the same rule and never fires without a fresh reading. An explicit harness/model spawn is never prelimit-checked. When every entry is rejected, limited or prelimited the pool does not loop: it falls back to the first skipped entry and the notice says every configured default entry is unhealthy. The Spawn dialog
prefills the next available choice and remains editable. Roles are global
only, with no per-project roles.

There is no default model, and pools hold only explicit models. The leader and
worker roles must have a non-empty pool (instance pool or project override);
every other role needs one while an open room of the project uses it — a live
agent of the role in an open room, or the project's active flow naming the role.
A spawn into a role whose effective pool is empty is refused (409 `empty_pool`)
with the settings paths that fix it, and a project cannot be created while its
leader or worker pool is empty. A popup after login — and whenever the server
reports a room starting to use a role with an empty pool — lists the empty roles
per project: a person who may edit pools gets a picker per role and an
**Auto-decide (recommended)** button, a viewer a notice pointing at the people
who can fix it. Auto-decide fills each empty pool with the first pattern of the
recommended-models list (Settings → Harnesses & models, editable, with Reset to
built-in) that names one of the detected models — the listed models of enabled
launchers on approved machines, host first — and writes it as an explicit pool
entry marked `recommended`, which the Spawn dialog and the team wizard label
"(recommended)".
Project settings → Agents also has **Role prompt extensions** (owner or
operator): an extension textarea per role, added after the role's instructions
without replacing them, and the same **Show final prompt** preview, composed by
the server exactly as dispatch delivers it — a team flow's role text override
replaces the base, and the global and project extensions still append (a
dispatcher's own routing-room line is added per agent at dispatch, so the role
preview does not name it).
Each role is a card; Edit opens it in the editor below, and Cancel, Esc or the
card's close button shut the editor without saving (asking first when it holds
changes).
Changing a role's capabilities requires an owner. Deleted roles remain on stopped agent
history and can be recreated under the same key; those agents cannot restart
with the deleted role.
Fresh projects include leader, dispatcher, worker, reviewer, security reviewer, test
reviewer, UX reviewer, and researcher roles. The researcher is a read-only role a
lead spawns on demand for questions such as how another project does something,
comparisons, pre-design analysis, or digging through logs and history: it never
commits, edits files, or pushes, may read the tools' configuration files but
never writes there or reads credential files, cites its sources, separates what
it verified from what it infers, and hands off with a recommendation and its
risks. Alpha upgrades add it with an insert that leaves an existing
`researcher` role alone. The built-in instructions cover task-room
handoffs, independent plans and reviews, evidence-backed verification, and
structured human asks. Global instructions refer agents to each project's
`AGENTS.md` for local test and commit rules. Upgrades refresh only untouched
global defaults; edited roles retain their
instructions.
The dispatcher's instructions carry four duties beyond the shared ones
(`dispatcherRuleDuties` in `internal/store/role_defaults.go`). Watch: on every
wake it goes through its active workers. A paused one (a runaway or recovery
item) it decides with `list_recoveries` and `resolve_recovery`; one silent for
more than about 30 minutes with no running `run_command` of its own and no
handoff it reads with `agent_output`, nudges with a mention or replaces in the
same room, and tells the leader in one line; one whose first turn failed it
replaces right away. Scope: it gives workers only what the specification asks
for, and an extra check, an experiment or a question for a person goes to the
leader as a proposal first, never to a worker and never through one. Evidence:
every brief requires each causal claim in a commit body ("X happens because Y")
to cite the code line as `file:line`, and when a handoff arrives the dispatcher
opens the cited lines before it passes the handoff on, saying in its relay to
the leader when a citation does not hold; it never claims a gate passed on a
worker's assertion alone, accepts test evidence only for the exact commit being
accepted, checks the regression proof or its stated reason, and checks the
reported SHA against the pin and reads the suite summary, not just the tail.
Quick reads: every brief tells the
worker to read with `rg`, `cat` and `git show` through its own shell tool and to
keep `run_command` for long jobs such as tests and builds. The dispatcher also
takes whoever the role's pool gives it and briefs it normally: it replaces a
worker only after a concrete failure, and reports that failure and its reason
to the leader.
Assignments to spawned agents need a live mention in ordinary prose to wake
them. Agent replies to other agents keep their thread link without waking the
parent author; an explicit mention or handoff wakes the intended agent. A
handoff wakes the room's lead, or in a task room of a flow with a dispatcher
(which has no lead) the dispatcher. Every handoff carries an outcome, `done`,
`partial` or `failed`, which the woken lead or dispatcher reads on the note,
in room history and in `message_get`; a handoff without one is held and its
author is told to resend it. An agent message that reached nobody at all,
in a room of agents alone (no human member, not home), earns its author a short
system note saying so, so a chain never stops silently; a lead's messages never do.
Agent slugs and people's logins share one namespace: a name held by one agent
and by people (an account whose login equals the agent's slug) addresses the
agent and those people, so a bare `@slug` always wakes the agent, and
`@slug@<project>` names the agent alone. A name two agents of the room share is
ambiguous and addresses neither; the author gets an immediate system note,
in any room, naming the full `@agt_…` ID of each. Names are reusable: an agent
that is stopped, whose home room is closed, and that has been stopped for at
least 24 hours no longer holds its name, and a new agent of the project can
take it (a person's login always blocks agent names, and holds one against new
agents). Two live agents of one room that share a name are shown in creation
order as `name` and `name-2` (then `-3`, ...), `@name-2` addresses the later
one, and reactivating the old agent never renames it. Mentions are stored by
agent ID under the hood — a written `@name` is saved as `@agt_<id>` — so old
messages keep pointing at the agent they meant after a name is reused. Ids
are the truth and the human view is only a translation layer: agents read the
stored `@agt_<id>` text with an `entities` table naming who is who, and only
people see `@name` (with the `-2` ordinal in a duplicate room). Server-written
notices and Inbox questions follow the same rule: a recovery handover, a spawn
or stop notice, a schedule note, for one, name the agents they are about as
`@agt_<id>` and the rooms they refer to as `#room_<id>`, so agents get both in
the entities table and people get names (the Inbox card translates its
question the way a room's messages are translated). A person's own login in a
notice stays a login: person mentions are stored as written logins, and a
login is unique. Rooms are
referenced by id the same way: an agent writes `#room_<id>`, and a person may
type `#<title>`, which the composer on send (and the save itself) resolves to
the id when exactly one room the author can see has that title. The web
renders `#room_<id>` as `#<room title>` and a link that opens the room (`#<title>-2`
when two visible rooms share a title in the view); a room the reader has no
access to renders as plain `#private-room` with no title, and an unknown or
deleted id as `#unknown-room` — nothing a reader may not see is ever named,
not in the entities table either. A system notice renders its references the
same way, drawn as plain text or opened in its dialog. The existing `#N`
message references are unchanged. Agent
replies to humans still target them, and human replies still wake their parent
author, and also the agent that started the conversation when that is someone
else. A message has one link, `reply_to`; the conversation it belongs to
(`thread_root`) is derived from the reply chain; a `thread_root` a writer sends is ignored.
An agent may name the message an answer replies to by its number (`#N` or a
bare number) as well as by its id. A reply link that names nothing or a message
of another room never costs the agent its answer: the message is posted without
the link and the receipt says exactly why, and a reply the server does hold
names the exact cause — which message and field, what was wrong, and how to fix
it.
The UI uses v1's dark
palette and compact room layout. Settings → Personal → Appearance offers ten themes
(Dark, Light, Red/Blue/Green Dark/Light, and High Contrast Dark/Light).
The choice is saved to the account (`/api/me/preferences`), so it follows
the person to other devices; the browser keeps a cached copy to apply it
before the page renders. Winter mode adds an optional snowfall overlay, off by default and hidden when the system requests reduced motion.
Settings → Personal → Chat holds two chat switches, saved
the same way: the
System events bell (on by default; a feed of what needs a look, with an unread count
that counts only what the feed shows: agents spawned, started, stopped or removed, failures, a
process that exited with a code other than 0, lost or unstarted turns, the loop guard,
credential alerts, usage limits and their clears, a rejected usage login, automatic account switches, a session reset, an admin changed or a user deactivated. Routine events (an exit with
code 0, a key rotated, a rename, someone joining, a machine approved) are left out, with no
"show all". A start, stop or pause is one row, "owen@test: started by wren". Each row is one
line, event, agent and room, time; a click or Enter on it opens the detail, such as an exit
code. The server decides which events are notable, marks them `notable` and can return only those with `?notable=1`; see the API guide) and the Message
debug inspector (off by default; v1's bug icon in each message's header line, next to its `#id`, opens its
stored record, who it addressed, the wake note and turn each agent got,
and the related events, with previous and next to walk the room's messages and the Reply in thread, Copy
text and Copy link actions). The HTML revalidates on refresh and its CSS and JS
modules use a content version, so a deploy reaches a normal browser refresh.
Settings → Agents → Agent runtime has an owner-only **Supervisor replacement
grace (minutes)**. After a server update, or a change of its environment, the
supervisor on the server's machine has to be replaced, and until it is no local
agent gets a new turn ("restart pending" in Machines and Health). It first waits
for running turns. After the grace (5 minutes unless you set another) the turns
still running are interrupted and continue by themselves on the new supervisor.
Long commands started with `run_command` are not cut and keep the old
supervisor up until they end. 0 waits for the turns without limit.
A Codex agent warms within the same Keep agents
warm window as Claude Code; there is no separate switch for it. It works with a ChatGPT subscription once
token auto-refresh is on (Settings → Server → Accounts), or with an API key; otherwise it
runs cold. Its card shows warm or sleeping from the
supervisor's report. Full credentials with a refresh token run cold.
The New project button (+) sits to the right of the Filter rooms box. Its dialog takes a project name and a workspace folder path: a path that is not there yet is answered with the reason and a Create folder offer beside it, and choosing it has the server make the path (all the missing levels, 0755) on its own machine before it creates the project, while a relative path or a path that runs through a file keeps the plain reason. Typing in the folder field takes the offer back. The room header
shows the room kind glyph and a member-count chip, with the full count in its
tooltip, with the Room settings button right beside it (on a phone it is the first entry of the room's overflow menu instead), and
the room's icon buttons (task notes (v1's brain; in task rooms, and in the home room it
opens the project's memory instead), go to
message, raw Markdown, export). Every room has the same Room settings dialog: the settings shell
(categories on the left, one category on the right; on a phone a list, then a category with a back arrow), with
the categories that apply to it (see Settings above). The home room title is **Project settings**;
other rooms use **Room settings**. In the home room, project and room usage
have separate headings, and the project danger zone is last. Default agent
rows lead with harness and model, with the machine after them; their section
has one Save button, enabled only after a change. Bulk agent controls name
their room or project scope. Its **Title** field (for owners and operators; a
private chat has none) is the only place a room is renamed: the header and the
room list follow at once, and the home room's title is the project's name, so
editing it renames the project too (the project's owner or an admin). Renaming
a routing room must keep `routing` or `routing-<name>`; its key follows the
title, a duplicate open track is refused, and its owner and members stay; a
project owner or operator may also move a task room to another dispatcher from
the room panel (`POST /api/rooms/{room}/reassign`). The home room's adds a **Project** section, the
project's own settings (name and folder, agents in this project, daily
limits, recovery and worktrees; there is no separate Settings → Project page),
its Schedules, a Project memory entry where task rooms have Task notes, and one
line saying that the home room works in the project folder while task rooms can
have their own Git worktree. Project folder inputs offer matching directories
as a path is typed, using the machine that holds the folder. Tab completes the
highlighted or first suggestion and keeps focus in the field; `/` after a
complete directory name accepts it and continues to the next level. The
folder is read-only with an inline reason while agents or worktrees depend
on it (stopped agents count too); remove those agents and their worktrees to
change it. The project details Save button is disabled until an editable field
changes. Room settings (one control size throughout; Kind and Room ID show only while the message debug
inspector is on) offers
Archive/Reopen for non-home rooms and, for a task room, a destructive
Delete room (project owner only; open rooms are archived and their agents stopped
before the room and its messages are deleted for good,
see `DELETE /api/rooms/{room}`; a room removed elsewhere leaves every other open page's list, and
opening one a page still lists shows "<room> no longer exists." and goes to the project's home room, the
same as when the person lost access to it), and shows room information (Room settings also
lists the room's members read-only: people with their project role, agents with
their role emoji and label, and each singleton role with the agent holding it
or "vacant"), message-number
jump, raw Markdown view, and Markdown/JSON export. A jump lands on its message (a `#N` link, a reply quote, jump-to or an Inbox item, in another room too) and highlights it for 3 seconds: the ring holds, then fades out over the last part, or a plain outline when reduced motion is preferred. Archiving confirms that
agents homed in the room stop and open questions are withdrawn; its history
stays readable. Chat opens the latest 25 messages, loads 50 older messages
when scrolled to the top, and fetches context for jumps to older messages.
At most 800 messages stay rendered: scrolling back past that drops the newest
ones and turns the view into a history window, as a jump to an older message
does. A history window loads 50 newer messages when scrolled to the bottom
(dropping the oldest past the same limit) and becomes the latest view again
when it reaches the end. Older and newer pages never overlap in one window: an older page asked for
while a newer one is out is queued and fetched from the cursor the window settled on once it lands, and
an older page whose cursor moved while it was out is dropped, with the next fetch reading from the
current cursor. Messages that arrive while it is shown are not
appended; they are announced and counted on its Back to latest button
(`Back to latest · 3 new`). Sending a message from a history window jumps to
the latest view, keeping an open thread and its unsent reply.
At the latest view, messages that arrive while the room stays open drop the
oldest rendered rows once more than 300 are shown (800 while the list is
scrolled up, never rows on screen); scrolling to the top loads them again.
Live updates use a message cursor; room export still includes full history. The export is written by the server (`GET /api/rooms/{room}/export`), so a script can fetch it too: it names replies and attachments and carries reactions.
Message timestamps are relative (`5m ago`) with the full date as a tooltip. Every relative time in the web UI (messages, system events, agent cards, machines, usages, handbook and knowledge records, Claude sessions) shows its absolute date and time to the second, with the zone abbreviation, in the person's own locale in the app's tooltip bubble on hover, focus or a touch long press (`web/js/time.js` `absoluteTime`, shown by `web/js/time-tip.js`), and keeps it when the relative text refreshes. The tooltip shows on hover, on keyboard focus where the element is focusable, and on a touch long press (half a second; it goes away by itself); times are not made focusable on purpose. Every absolute date and time the web app renders goes through `web/js/time.js`, which applies the person's date and time settings: Settings → Personal → Account → Date and time holds the time zone (an IANA zone, default "Browser (detected: …)"), the regional format (cs-CZ, en-GB, en-US and the rest, default "Browser") and a 12-hour/24-hour override (default "Browser"). The settings are saved on the account, so they follow the person to every browser, take effect on the views' next render with no reload, and the tooltip reads in the same zone and format. An agent that answers a person sees that person's zone on its turn context (the person entity's `time_zone`, the account setting, else the zone the person's browser last reported, else UTC), so it writes times the way the person reads them (see the [implementation contract](contract.md)). A machine's quiet hours still run in the machine's own zone, and a schedule keeps the zone its row names — those are machine times, not the person's.

The left and right panel collapse state persists across reloads. A message list scrolled to the
bottom stays pinned there while images, diagrams, and attachments finish
loading; one scrolled up keeps the visible message in place.
Opening a conversation (from the chip, or from any reply: it opens its root's) shows the latest 100 messages of it, loads 50 older replies at a
time, and shows the full reply count on the root message and panel. Jumping
to a reply shows its row in the room; opening the conversation from it shows it in the panel with a way back to the latest replies.
The latest-replies button stays hidden when a jump's context already reaches
the newest reply.
New replies while viewing that older context update the count and appear
behind a new-replies control until the latest page is opened.
Archived rooms move into a collapsible sidebar section with
Reopen actions, name filtering, and message search with direct jump to a hit.
Every room row starts with an SVG icon and a tooltip that name its kind: a house for a project's home room, a checklist for a task room, a
magnifier for a research room, `#` for a general room, a route for every routing room (`routing` and every `routing-*`, told by its `team_flow_room_key`, in every flow with a dispatcher), a person for a direct message and two arrows for a chat between agents
(the room's `kind`, `purpose` and `agent_chat` decide, never who is in it). Only a project's home room and a direct message carry a blue unread
count, and each counts only its own unread messages: the home row's count is the same folded or expanded, and nothing under it is added. Every room
nested under a home row (general, routing, advice, task and research rooms) shows no unread count at all. A task or research room shows in
its place a small status: Working (an agent has a pending or running turn, or a running long command — when a `run_command` runs in the room the status reads "working" like any working room, with the command line, how long it has been running and `Test queue #N` while the command waits for the shared test lock, on hover), Waiting (an open Inbox item needs an answer), Finished (an agent that is neither in a turn nor running a command left a message for you that you have not seen: it follows your own read cursor, so it clears when you open the room, not on a reconnect, and another person in the room has their own; a worker's completion goes to its coordinator and never sets it), Idle, Done (a research room that has been
written in and is quiet) or Closing…; its member count is in the row's tooltip instead of a grey number. General, coordination and direct-message
rooms keep the member count; project home rows omit it. A child room keeps its bell badge for the open Inbox items that wait on the person, and shows a small mention dot, in the theme's accent colour (tooltip and label "You were mentioned"), while it holds an unread message that names the person or replies to them (`unread_addressed`); reading the room clears the dot. A folded home row shows the dot when any room under it does, and still no count. High-contrast themes use their own accent for the dot.
The agent card says "finished" instead of "idle" for the same state, in bold, until you have seen the message. The warning and bell badges stay on every row. A turn starting or ending, and a long command (`run_command`) starting or ending, redraws the status.
Unread counts come from per-user read cursors; the bell badge counts open Inbox items
this person has not seen. Both states live on the server and follow you across
browsers. Opening a room marks visible messages read and visible Inbox items
seen. Seen items stay open in the Inbox until answered or dismissed. The
project home room's bell badge totals unseen open items in its rooms. Refreshes while
a history window is shown do not mark the
room read; returning to the latest view does. The open room is only ever marked
read up to the newest message the chat has shown: if a window cannot load the
messages that arrived while it was shown, it stays a window with them counted
and the room stays unread until they are shown.
Right-click a room row (or long-press it on a touch screen, or press the context-menu key or Shift+F10 on the focused row) for its menu — a long press opens it after half a second, and moving the finger more than about ten pixels before that, as a scroll or a drag off the row does, cancels it so no menu opens: **Mark as
read** when it holds something unread, else **Mark unread** (its newest message becomes unread again), then the room or project settings, a new task
room, the notification level, a mute, Hide and, as the room settings allow, Archive, Reopen or Leave chat. A message has the same kind of menu with
**Mark unread from here**: your own read position moves to just before that message, so it and everything after count as unread (the home room's
bubble and a child room's mention dot follow), then the message's own actions (react, reply, the conversation, copy the text or the link, and the
debug inspector while it is on). The toolbar's ⋮ More actions button opens this same menu (one component, one list of items), anchored to the button, with Escape closing it back onto the button and the arrows, Home, End and Enter moving and picking; the room's menu keeps its own list. A link, an image or selected text keeps the browser's own menu. Marking the open room unread holds it unread: it is
not marked read again while you stay in it, and is read as usual the next time you open it. Only your own position moves; nobody else's, and no
agent's. Room settings → Notifications sets, per person and room, how the room notifies you: **Default** (the Inbox, and chat messages that address you), **All messages**, **Only mentions and replies to me** (the room's unread badge then counts only those) or **Nothing** (no sound or notification from the room, its Inbox items included; they still arrive in the Inbox), plus a mute for 1 hour, 8 hours or until tomorrow 08:00. A room that is quiet this way (Nothing, or a running mute) shows a disabled bell in the room list; the open room, in a focused tab, needs no alert. The settings are stored on the server with the rest of the person's view of the room (`PATCH /api/rooms/{room}/preferences`). Hide is a per-user button in Room settings (the rows carry none). Nothing is
pinned. The sort button in the ROOMS header orders projects, and the rooms inside them, by name, by latest
activity, or manually (drag a project by its ☰ handle; the whole row opens the project's home room; in the manual sort the rooms keep
the order the server lists them); the choice and the manual order are personal preferences that follow the person across devices. A separator in that menu precedes the checked-by-default **Direct messages in their own section** option. Turning it off lists direct messages among projects by title, latest message activity, or the shared manual order. A new direct message starts at the top in manual order; its ☰ menu offers Move up and Move down, and its handle can be dragged like a project. This choice follows the person across devices. The room list is
one list across projects, with no section labels (on opening, each project is drawn as its name in its final place the moment the project list arrives, and its rooms replace it when its own list lands, in whatever order they come; the order by latest activity waits for every list, since it depends on the rooms): each project's home
room (`⌂ name`) is the parent row and every task room of the project sits directly under it (one level: the hierarchy is flat by data).
Under a project row the system rooms come first, in a fixed order (general, routing, then advice and any other flow room), then a thin divider line (`role=separator`, drawn only when both groups are there), then the task and research rooms in the chosen sort; the project's Archived and Hidden rows stay last.
The project row also shows a compact task status indicator beside its unread count, including while collapsed. It counts open task rooms that need you (an unseen agent finish or an open attention item), are waiting on a hold, or have an agent working. Idle, done, closed and direct-message rooms do not count. The indicator is absent while a project's rooms load and when all three counts are zero. Its tooltip names the rooms behind the shown status, each with its reason in words — an unseen agent finish as `(finished)`, an open attention item as `(needs an answer)`, a hold as `(paused)`, a working agent as `(working)` — for example `Needs you: api-work (finished)`, at most five rooms named, then `and N more`, never a raw room id, with the full count summary (`1 need you, 1 waiting, 1 working`) as a second line below them, and the tooltip stays inside the viewport. The tooltip appears on hover and on keyboard focus; a click that opens the room hides it, and it stays hidden until the pointer moves over the pill again, and scrolling, resizing or opening another room also hides it. It shows the highest-priority status as a labelled pill (needs you, then waiting, then working). The status pill always starts a second line, aligned with the first letter of the project name, for both short and long names; any preview follows it. Warning and attention badges stay together beside the pill when there is room. Hover actions remain on the name line and have their own hit area. The name is cut only when it alone is wider than the column while hover actions are hidden, and the house icon and expand chevron stay vertically centred on the whole row. Hover and focus actions sit at the right end of the top line, clear of the visible name. The home row has no member count; other eligible rows keep theirs. Clicking a needs-you or waiting indicator opens the first room behind that status through the same selection a room row uses, and expands a collapsed project as well. Clicking the working indicator opens the project home room without changing its fold state; its accessible name says `Open <project> room — N agents working` (or `1 agent working`): N is the sum of the `working_agents` the room list reports for the project's working rooms (agents in a turn, or running a long command), and the pill's visible `N working` text is that same number; its tooltip shows that same line. Clicking the project row or its name still opens the home room; the chevron folds or unfolds its rooms. The accessible name names the project, the rooms and the action (`Expand <project>: …` while the project is folded, `<project>: … Click to open.` otherwise); the count summary is its screen-reader description. Live status changes batch for about one second while unread rows can update immediately.
If an open task room has no live parent link, the room list places it under
that project's home row when one exists, including while the project is
collapsed. Open room rows show `#name` and their member count; only home and direct-message rows add an unread badge,
archived rooms keep their history without one. Rows also show a
project chip when there are several projects (left off a home room that only
repeats the project name); a task room row's `+` shows on hover or keyboard focus, and always on touch screens; in manual sort a project's home row has a ☰ button next to it (same visibility; no arrows), whose menu holds New room, Move up and Move down, and the button is also the drag handle for a mouse or pen (on a touch screen it does not start a drag; Move up and Move down in the menu are how a touch user reorders projects). A project row has no `+` of its own any more. The last message is
previewed only under the open room, and with the default setting one Direct messages section covers every project and
always comes last. The box on top only filters the list as you type (Enter does nothing); rooms
are created with a task room row's `+`, with a project's New room row, or with a project's ☰ menu. An expanded project ends its rooms with a narrow New room row — a small `+` in front of the words "New room", in the secondary text colour — before its Archived and Hidden rows; a collapsed project shows none, and the row is offered only to someone who may create a room there. It opens the same dialog as the ☰ menu's New room. A project's tree ends with an
`Archived (N)` row that lists its archived rooms inline. A chevron on a root room hides or shows
its children (and that Archived row). A project starts collapsed the first time this browser sees it; after that the choice is remembered in this browser (a project you opened stays open), and a collapsed
root shows no more than an expanded one: its own unread count, never its children's, plus the mention dot of any room under it. The collapse button in the ROOMS header folds every project at once
(or opens them all again once everything is folded). A `Hidden (N)` row closes the tree the same way and can show a room again.
The home row's attention bell counts the rooms represented in its tree; an
archived room with an actionable Inbox item also has its own bell, while a
hidden room cannot add an untraceable count to the home row.
The Archived projects section starts collapsed. Its muted project rows open the
same one-level room list, and all sidebar disclosures use the same chevron. A
filter match in an archived task room keeps the project's name row above it.
The chat header shows the room's path before its title (`project › room`, each a button to that room; a project's home room has none), and on a phone only the nearest crumb stays, truncated. A hidden room returns when a new message addresses that user or someone joins
the room. These preferences are stored on the server and shared across that
user's tabs.
Closing rooms show their state and any stop-blocked
reason. With no choice of your own, the Rooms column starts collapsed in a window 701-900px wide (that default is not stored: expanding it keeps it expanded, and a choice you made always wins). The Rooms and Members columns keep their header row (and the rooms filter) in place while their list scrolls, and on desktop the Rooms column, the chat (with an open thread beside it) and the Members column are separate rounded panels with a 6px gap between them, and the gap is the resize handle: drag it to resize the column beside it, with a grip of three dots that shows while the pointer moves over the window, stays three seconds after it stops, then fades out over a quarter of a second (no fade with reduced motion), and the gap turns accent-coloured while hovered or dragged (or resize by keyboard: arrows move 16px, Home and End go to the ends); a double click (or a double tap on a touch display) puts the column back to its default width. The widths (Rooms 180-480px, Members 200-520px, and the chat keeps at least 360px, counting the gaps and an open thread beside it) are kept per browser, not per account. Both sidebars can collapse on desktop, each to nothing: a collapsed column is 0px wide and its outlined chevron button (v1's) moves into the chat header, left of the room name for Rooms and at the right end for Members; the members header sits on the chat header's row;
on phones a horizontal swipe does the same, but only from the edge: a swipe that starts within 20px of the left edge and moves right opens Rooms, one that starts within 20px of the right edge and moves left opens Agents (the zones move inward by the safe-area insets, `env(safe-area-inset-left/right)`, read through `--swipe-inset-left/right` in `web/css/base.css`, so a notch in landscape is not counted); the opposite swipe closes the open panel from anywhere on it or its overlay; on a touch tablet (701px or wider, a coarse pointer) the same edge swipes drive the desktop column toggles: a left-edge swipe opens Rooms when they are closed and a right-edge swipe opens Members when they are closed; above 900px a swipe acts only on its own side's column from an edge and never closes the one on the other side (the columns stay open together, and opening Rooms dismisses the Inbox view, as the Rooms toggle does), while at 701–900px the layout keeps one side panel open at a time, so an edge swipe that opens a closed column closes the column on the other side exactly like the header toggles do (an edge swipe on an already-open column does nothing at either width); a swipe from the middle of the chat keeps the close-anywhere chain and closes whichever column is open; a mouse desktop still does not swipe; it needs 60px of travel, mostly sideways (the horizontal movement at least twice the vertical), and a vertical movement larger than the horizontal one cancels it; it is ignored over a dialog, in a focused field, in a sideways-scrolling element, with text selected, or while a long press on a proposed answer holds the touch (`web/js/swipe-panels.js`), and v1's bottom bar (Rooms | Chat | Agents) opens and closes the drawers (the top-bar Rooms button and the title bar's drawer buttons are not shown there; the top-bar icons are named as in v1: Usages, Memory, System events, Settings) (on desktop the column toggles replace the Rooms button, the room list stays beside the Inbox view so any room is one click away, and the Inbox button toggles back to the chat),
the room's controls (Notes, Room settings, Go to message, raw
Markdown, Export) collapse into one ⋯ menu so the title keeps room, and
the composer stays at the bottom. The top bar is 43px high on a desktop (a window over 700px wide that is not a touch screen), 53px on a touch tablet and
on a phone (49px up to 480px wide), and every control in it is an icon button with a tooltip and an accessible name (Inbox,
Health, Usages, Memory, Settings, Sign out, and Rooms on phones; the Agents button is an icon too; the members
panel's Spawn button is the one exception, the green Send look with a glyph and the word "Spawn"); the Inbox and Health counts are a small pill in the button's corner, and the accessible name carries the
number. Only the experiment pill is text. The same rule covers the close buttons, the sidebar's +, person and reopen buttons, a task room row's +, the code-block and profile Copy buttons, the agent card's Message, Pause, Stop, Switch, Start (Resume on a paused agent) and Remove buttons, the scroll helpers (Back to latest and its thread twins, with a count pill), the room menu's ⋯: icons with a tooltip and an accessible name, from glyph files in `web/icons/` (sources are credited in `web/vendor/README.md`). The Inbox card's way into its room is one of the exceptions: a text button, "Open in room", after the beta.4 review retired its lone icon. The sidebar's New room row is another: the owner asked for a small + and the words "New room". Primary dialog and form actions, tabs and content-driven buttons (answer choices, reactions, #ids) stay text. The glyphs are files in `web/icons/` drawn through a CSS mask, so one is
replaced by replacing its file. Secondary controls such as machine Refresh and
Copy command, card Approve, memory activation and row Delete use the same
tooltip and accessible-name rule; their icon and label follow the current
action. The bar
also has a live connection indicator
at its far right. The controls align to the right of the logo. At any width,
when space runs out, Sign out, System events, Memory, then Health move into the
More menu in that order (the version text and the experiment pill's long label
go first on a touch tablet); controls that fit remain in the bar, and the More
button is there only while one is folded (or, at most 360px wide, while the brand with the version in it is hidden: there the version shows as the
More menu's first row, a static one that takes no click or focus, and the More button opens for it alone). More carries
the Health warning color only while Health is in the menu. The Usages icon opens the usages column in place of the members column (the owner
and global admins; admins read it, and Refresh and Switch are the owner's), laid out as in v1: a toolbar on the left (close, refresh, group by) and the title on
the right; one card per provider with its icon, "Updated Ns ago" and each profile (the active
one first with an ACTIVE badge; every profile with its token-expiry icon, a SWITCH pill on the
inactive ones, and its plan), Session/Weekly bars with the expected-pace
tick, "N% left" with the reset countdown, and the reserve/deficit line. The group button lists
each provider's active profile first, then a divider and the other profiles (remembered in this
browser); with no provider enabled the column offers an Open Settings → Usages button. Settings → Server → Accounts and this column draw the same view: v1's tiles (the layout above, in a grid on the page), with the 48-hour line as a hairline under each bar; on the page each tile has a gear that holds Enable, order, Add profile and the credential forms, and the column is view-only apart from Switch. The one-row composer
grows as text is entered, sends with Enter, and
inserts a newline with Shift+Enter. On a phone or an iPad with no fine pointer (touch only: `(hover: none) and (pointer: coarse)`, read at every key, so an iPad with a trackpad or keyboard acts like a desktop) Enter makes a new line in the room and the thread composers and only the send button sends; an open picker still takes Enter. Pressing ↑ in an empty composer (or with the
caret at its start) recalls your earlier messages in that room, newest first;
↓ walks forward and Esc restores the draft. It works in the rich composer (over the whole document, so ↑ on the second line of a draft only moves the caret) and in the thread panel's composer, where it recalls your messages of that conversation; Shift, Ctrl, Alt and ⌘ with the arrows, composing text, and an open picker (mentions, macros, commands, emoji) keep the keys for themselves. Settings → Agents → Macros edits shared `<KEY>`
composer expansions for the owner and global admins; all signed-in users can insert
them from prefix suggestions (typing `<` opens the list, as in v1: an outlined
list over the composer, one line per macro with its first 40 characters; ↑/↓
move, Enter or Tab expands it in place, `\<` writes a literal `<`) and edit the
draft before sending. The `@` mention, `<` macro and `/` command lists are one list box:
a single active row (the pointer moves the keyboard selection, so two rows are never
highlighted), `aria-activedescendant` on the composer, and the active row scrolled
into view. The v1 import wizard previews copied macros and
keeps conflicting v2 text unless the owner selects the v1 version. Managed
agents can read the shared map with `list_macros`; they cannot edit it.
The inbox shows open questions,
approvals, recovery items, and held deliveries, with a specific held reason
when the server provides one. A recovery waiting on a manager says who owns it
and is not offered as a personal Inbox action; a recovery block with no open item
stays visible with an explanation and a Clear block action (409 while a hold remains). The Health button counts affected agents across
rooms and opens a list that jumps to an affected room. Room badges count
affected agents, while agent cards name each flag and show a known provider
reset time. A provider limit pauses further turns, keeps the failed request
queued with a caution to check prior actions when needed, and offers
"Retry now" in its informational inbox item. A normal-mode turn whose
process evidence names the provider's usage cap, on an agent that was not
being cancelled, ends as provider-limited whatever its exit code was and
whatever order the exit report and the answer receipt arrive in: a turn that
answers and exits cleanly after the provider's 429 "session usage
limit" errors does not count as answered — its notes go back to the queue,
one usage-limit notice goes to the person, and the answer receipt itself is
kept as what the harness said. The owner sees one
informational Inbox item per account (a machine's agents of a tool on one
login, whatever reset time each paused agent met), naming the account and the
number of paused agents and saying the paused turns continue on their own when
the limit lifts (without a reset time: once fresh usage shows headroom); the
latest reset time also rides in the payload and the client
renders it in the viewer's own zone. A usable account switch or a fresh usage reading
confirming headroom releases the hold and retries each agent once. A repeated
limit after that retry waits for a manual recovery decision; a repeat within
three minutes says why. Retry now and Abandon remain available on the notice.
The display refreshes on
events and every 30 seconds.


## Inbox, questions, notifications and recovery

Agent messages can request a human answer with `needs_attention: true`.
They may add two to four `proposed_answers` for quick buttons or up to ten
`open_questions`, each with two to eight options and an optional description.
The inbox and room show the same pending request. In the room the buttons are a row under the message's card, outside it and aligned with it (the viewer's own messages on the right), as in v1. A proposed answer is a compact button (as in v1): a click sends it addressed to the requesting agent (`@author answer`); Shift-click puts the same text in the composer with the reply link, to change before sending — on a touch screen a long press (about half a second) on the button does the same, with no text-selection callout or context menu during the press; while it is down the press holds the phone's panel swipe off its touch, and a move that turns it into a scroll gives the touch back. Sending that edited draft submits the answer. A free answer is typed in the composer as a reply to a plain free-text request. Other replies, including replies to Open Questions, leave the request open; answer Open Questions with the dialog, whose Shift-click also starts an editable answer draft. A free answer can also be sent from the Inbox's "Answer…" button under the chips. Each open question adds Other text. Sending resolves one inbox
item and posts a structural reply addressed to the requesting agent. After room changes and reloads, a resolved request keeps the answer and answerer visible in the selected style and links to the person's reply. A free-text request keeps its secondary-text history line. A closed unanswered request says "No longer pending"; a superseded one shows no history line.
Suggested answers and Open Questions stay on their message for good, until a person answers: a reply, a clarification question or newer messages never take them away, and a question that left the Inbox (superseded by a newer card, or dismissed from the Inbox) is still listed for the room and still answerable, however old, as long as its room is open and its agent exists (an answer is only a reply). A card the server or the asking agent withdrew — a room close, a chat archive, an agent removal, a restart, or `withdraw_ask` — is final and draws its options in the resolved style with the withdrawal receipt. An answer to an older question is posted as a reply to that message, so the agent has the context even when the conversation has moved on. Once answered, the room shows an A/B/C interface experiment controlled by the top-bar pill, saved in this browser; A is the default. A collapses the answer and answerer into a chip that expands the disabled original options. B shows quiet option pills with the chosen one filled, followed by the answerer. C shows an inline answer with the answerer's avatar and offered options on hover or keyboard focus. All three keep a link to the reply. Explicit ask options also stay visible, switched off with the selected option marked, after an answer and a reload. Open Questions show the submitted answers together. Open Questions have no partial state on the server (one reply carries every answer): the "N/M" on the button is this page's own draft count until the answers are sent. When the room is closed or the agent was removed the choices are drawn switched off, with "No longer pending" (an answer would reach nobody). The Inbox itself does not change: it lists open cards only, and an agent's newer card in a room still replaces its older ones there.
The Inbox's Dismiss action closes an ordinary question or approval without
sending an answer.
The Open Questions dialog shows one question at a time with a numbered
stepper (answered questions are marked), an "N/M answered" counter and a
review step; Send is enabled only once every question is answered, and an
Other answer must not be empty. In a room, Shift-click or a touch long press on Send answers puts
the formatted answers in the composer as a reply, ready to edit before sending.
Picking an option with a click, Enter or Space moves on to the next question (and from the last to the review once everything is answered); with the arrow keys the arrows pick and Next moves on. Answers are kept per request: closing the
dialog, a re-render, or a page reload (same tab) keeps them, and they are
dropped when sent or when the questions change. On phones the dialog fills the screen with a pinned
action bar, every control is at least 40px, and tapping the Other box chooses
Other. The button shows the same
count. An explicit `ask` cannot be combined with these fields; `proposed_answers` and
`open_questions` cannot be combined with each other.

The open-item count appears on the Inbox button and in the tab title, and, in an installed app on a browser with the Badging API, on the app icon (cleared at 0 and on sign-out). Settings → Personal → Notifications → "Show message text in notifications" (off by default, kept on your account) puts the start of a chat message in the desktop notification instead of only saying that one arrived; the text is read through the room's own message list, so only what you may read is shown. New items play a short chime after a tab interaction. So do chat messages that address you (a mention, a reply, a group you are in), unless the room is quiet for you (Room settings → Notifications). Usage alerts deduplicate notifications by the server's alert ID in memory for the page session, independent of the bounded `sessionStorage` history (newest 100 IDs per signed-in user and server): guard hide/release cycles, even with more than 100 open alerts, and eviction cannot replay an unchanged alert. A reload retains only the newest 100 persisted IDs, so an older alert reappearing after a reload can announce again; another tab, user or server starts fresh, and a new ID (escalation, account, or reset cycle) announces once. Identity is the ID, never the displayed text.
The Inbox lists open items with message requests highlighted beside their replies. A card's heading is one short line: a long question shows its first line (or that line's first sentence) as the heading and the rest as rendered Markdown under it, never as heading text. Delivery-failed notices show readable draft text when
available and can be dismissed after review; failures of archived rooms can be dismissed all at once ("Dismiss all
resolved"). Usage alerts show the provider, account name, window, remaining percentage and reset time inline and can be dismissed by an admin. The Inbox never shows raw JSON: a payload that is JSON is summarised in plain words, and the raw record is behind a
bug icon that appears when Settings → Personal → Chat turns the debug inspector on. Resume, Retry and Continue are normal buttons; Abandon,
Stop, and Remove actions use the destructive style. A phone login lands on the room you last had open, not on the Inbox; when this browser has nothing to remember (or the remembered room is gone), no room opens and the Rooms list is shown. On desktop, the main panel asks you to pick a room from the list.
The first time something needs your attention (an Inbox item, or a chat message that addresses you) while the browser has not been asked yet, a quiet bar under the room header offers browser notifications: its bell button is the click that raises the permission prompt, and its close button dismisses it for good on your account (the `notification_banner_dismissed` preference), so no browser shows it again. It never shows once the permission was granted or refused, and nothing of the message is put in it.
The Apple app ([Apple app](apple.md)) loads this page with `?native=ios`, `?native=ipados` or `?native=macos` (`web/js/native-bridge.js`); any other value, or none, leaves the page exactly as in a browser: no body class, no `window.aimebuNative*` hook, no changed behaviour. In native mode `<body>` gets the classes `native` and `native-<platform>`; the Notification API and the audio element are never used, so the Inbox and chat notifications are posted to the shell instead, through the WebKit script message handlers `notify` (`{title, body, room, msg_id?, inbox?, tag?}`) and `sound` (`{sound_id, volume}`), and they are posted with the tab in front too. A missing handler posts nothing and raises no error. Settings → Notifications says that the app shows them (its permission button reads "Shown by the app" and is disabled), `available` is false (so the browser-permission button and the offer bar above never appear), and on iOS and iPadOS `viewport-fit=cover` plus safe-area padding on the top bar and side panels keep the content clear of the system bars. An Inbox item's `notify` carries `inbox` (the item's id) next to `room`, and a tap on it opens the Inbox scrolled to and flashing that item: a pool_change, recovery, usage or delivery item has no card in its room to land on. A message notification keeps opening the room at the message. The shell calls these hooks: `window.aimebuNativeOpenRoom(roomID, messageID)` after a message-notification tap (the page opens that room and jumps to the message once the workspace is ready), `window.aimebuNativeOpenInboxItem(itemID)` after an Inbox-item notification tap (the page opens the Inbox on that item once the workspace is ready), `window.aimebuNativeOpenSettings()` for its Settings menu item (only with a signed-in session; the page's own Cmd+, shortcut is unchanged) and `window.aimebuNativeCloseModal()` for Cmd+W (closes the dialog on top, the one shown last, and returns true; false when none is open). In the app the document itself neither scrolls nor bounces (`<html>` and `<body>` get the class `native`, clip their overflow and take `overscroll-behavior: none`), so a trackpad or touch scroll moves only the panes inside the page, as in a browser (the sign-in, setup and theme views are one window tall and scroll themselves). `scripts/test-native-bridge-page.cjs` (in `make test-ui`) covers all of this, including the unchanged page without `?native=`.
Settings → Personal → Notifications has a mute switch, a choice of inbox sound (Chime, Ding, Beep, Knock, or
any .mp3/.wav the owner uploads, up to ten files of 1 MB each) and a volume slider that shows its value as a percentage; the mute switch, choice and volume are
personal preferences saved to the account (`/api/me/preferences`), so they follow the person across devices (the browser only caches them to paint before sign-in); uploads live under `server/sounds/`, and a choice that no longer plays (for example, deleted by the owner) falls back to the chime. In a secure context (HTTPS or
`localhost`), that page also offers an explicit browser-permission button. Browser notifications appear only
while the tab is hidden, and clicking one opens its item in the Inbox or room,
according to the selected UI variant. Elsewhere,
Settings explains that browser notifications are unavailable. The mute switch is the master switch for every chime, Inbox and chat. Recovery
actions use the decision endpoint: uncertain turns offer Resume,
Retry, and Abandon; a turn that failed before it did anything (an error result such as
an expired sign-in, with no tool run) shows the harness's sentence with its raw output folded
away and offers Retry and Abandon only, and a retry that fails the same way says so;
loop budget items offer Continue and Abandon. Every recovery card also offers Abandon and stop (Abandon, then the agent is stopped, in one step). Abandon and Abandon and stop ask for confirmation first, saying how many queued notes the Abandon withdraws and in how many rooms (a count taken when the card was loaded), and for Abandon and stop that the agent will be stopped. Settings →
Project has an off-by-default auto-resume toggle for clean diagnostic reports,
with the risk of repeated actions explained beside it. Open
`/?mock_inbox=1` to exercise questions without agent messages, or
`/?mock_recovery=1` to preview recovery and budget decisions. The
right-hand room-members column and Spawn dialog can run the listed fake
adapter through the local supervisor. The column lists the room's people and
agents one per line (state-coloured presence dot, role emoji, the full name, the state and how long it has lasted as small
text, as in v1: `idle 0:44`, `working 1:12`, `paused`, `stopped`; an agent running a long command (`run_command`) while its harness is idle reads `Running`); DM, Pause and Stop are icon buttons that appear on hover or focus (a stopped agent shows Start, a play icon, in place of Pause and Stop; a paused one shows Resume in place of Pause; one that is still stopping shows only its Stop; always
shown on touch screens); clicking a row opens that agent's Agent profile in place
of the list, as in v1 (status, presence, last seen, runtime, role, native session,
a copyable resume command for a confirmed native session on the host (including its private session path when needed), working directory and branch, machine, launcher,
project, who spawned it, its owner dispatcher (`assigner_slug`) when one owns it, the last 24 hours' turns and cost, memory; the state shows as a pill, and the actions are labelled
buttons: Message, Pause, Stop (the red one), Switch…, Start (Resume on a paused agent) and Remove (the red trash can: a project owner or operator removes a **stopped** agent for good after a confirmation; it leaves its rooms, its name and role slot are free, its worktree of its own is removed by the worktree rules, and its messages stay, shown as "name (removed)"), each with a tooltip saying what it does and, when
unavailable, why; the profile scrolls through its full contents and keeps the actions in one row, including on a phone. Cards show one primary activity status; process and cache details appear on a labelled secondary line;
a project viewer does not get the session id, resume command or working directory; a project owner or an admin also gets an **Output** section with the end of what the agent's harness printed to stderr, read from its machine on demand and kept there for 14 days, see [the supervisor](supervisor.md#agent-output));
the × button or Escape returns to the members. The Spawn dialog's **Continue a Claude Code session…** entry (the one item of the ⋯ menu in its title row) lists the Claude Code sessions a machine already has for the project's folder (or one by id) and starts an agent that continues the chosen one with `claude --resume` (or works on a copy of it with `--fork-session`, your choice), in a room of its own by default; no history is copied. The home room's settings → Project can import many sessions at once, one room and one copy-working agent per session. See [continuing a Claude Code session](claude-sessions.md). Settings opens on General. Agent rows show the latest turn activity from the live event
stream. Open `/?mock_agents=1` to preview cards and controls
without spawning. Run `make test-ui` against an isolated scratch server; it
requires Chromium or Chrome (set `CHROMIUM_PATH` if needed) and globally
available `puppeteer-core`.
Collapsed member cards use one centered title row for agents and people; the
person's role and optional private-message control do not alter its height.
On a stopped agent's card, **Start** continues its last native session when
available. **Start fresh** begins a new session with recent conversation from
the agent's rooms.
Agent cards open a private chat with the signed-in user, and a person's card in the
members panel opens one with that person (project members, including people with viewer
access); the Direct messages section only lists the chats. Each pair has one room per
project, listed with unread counts; archived chats can be reopened. Only the
participants see its room, messages, and events. A private agent turn stays
in that chat.
The human peer may archive or reopen their private chat, while the project
owner may manage any private chat. Recovery from a private turn is visible
to the peer but only a project owner or operator can decide it, since the
recovery block affects the agent across all rooms.


## Importing from v1

The v2 binary remains `aimebu` and now defaults to v1's directory and port.
Stop v1 before starting v2; use `AIMEBU_CONFIG_DIR` and `AIMEBU_PORT` only
if v1 used custom values. Startup backs up the v1 layout under
`.old-v1-bkp/` with crash recovery, then first owner sign-in opens a Review → Check
→ Import wizard. This is the only import opportunity; Skip import closes it permanently. The wizard
offers per-room, person, project, memory, setting, and role
choices; a dry run shows counts and access gaps before commit. Start over (after a
confirmation) clears the review choices before import; the finished page summarizes counts and destination projects. Start with
[Migrating from aimebu v1](migrating-from-v1.md); see
[the import guide](import-v1.md) for detailed mapping choices.

The wizard imports v1 rooms, messages, attachments, reactions, all three memory scopes, shared
macros, compatible global roles, each mapped human's read
position per room, and the owner's custom notification sounds. Rooms start open
unless you choose to archive them. The mapping makes project visibility and human identity explicit; see
[the import guide](import-v1.md). Message numbers and reply links retain their
v1 IDs; native messages continue above the highest v1 number. Imported messages
use native message fields and renderers.
Imported history cannot wake agents. The Memory viewer (the brain button) is v1's
layout: a full-height pane with a filter row (what to show, which project, Refresh),
the Clear button at the top right (it asks first), one usage bar per scope with its
record count, and a card per record that leads with the scope's badge and key, then
its version, author's name and date, the text, and Save (off until the text is
edited) and Delete (Deactivate, Activate or Approve for a global record), with the
add form below. It shows project facts, user
profiles and shared agent notes. Project memory remains disabled after import
unless the owner selects an enabled destination project. Imported facts,
profiles and shared notes arrive as ordinary active records.

## Supported harnesses

`internal/adapter` defines the process-per-wake adapter interface, a scripted
fake for recovery and protocol tests, and native Claude Code, Codex, Pi,
OpenCode, and Mistral Vibe adapters. Claude Code probes the installed CLI, starts a stream-JSON print
process per wake, and resumes only with an explicit native session handle.
The Codex adapter resumes its JSONL thread on later turns. Pi uses a
server-issued session ID and parses JSON lifecycle events. OpenCode allocates
its own session ID on the first turn (like Codex) and resumes it with `-s`. Mistral Vibe runs `vibe -p`
with a private `VIBE_HOME` per agent, reports its session ID after a clean exit and resumes it with
`--resume`; its usage is read from the session's stats once it has exited. The spawn catalog
keeps CLI discovery separate from bounded model choices.

| Harness | Native launcher | Docker launcher | Managed agent toolbox |
| --- | --- | --- | --- |
| Claude Code | Yes | Yes | Native and Docker |
| Codex | Yes | Yes | Native and Docker |
| Pi | Yes | Yes | Native and Docker |
| OpenCode | Yes | Yes | Native and Docker (the launcher must forward environment variables) |
| Mistral Vibe | Yes | Yes | Native and Docker (the launcher must forward environment variables) |

Other harnesses are not supported by v2:

| Harness | Status |
| --- | --- |
| Cursor | Not supported |
| Cline | Not supported |
| Aider | Not supported |

OpenCode and Mistral Vibe in Docker are configured through environment variables alone, so their launcher must be a harness-docker
that forwards the variables the adapter names (`HARNESS_DOCKER_FORWARD_ENV`; see the harness-docker lifecycle guide): an older
launcher is refused with a message saying to update it, before a turn runs.

Launchers must be available on the selected machine and enabled by the owner.
The scripted fake adapter is for local demos and tests.

Account switching ([`aimebu switcher`](switcher.md)) is a separate axis
from these tables and covers Claude Code and Codex only, and only when they
keep credentials in a file rather than the macOS Keychain.

The native live canaries are opt-in:

`AIMEBU_LIVE_CC=1 go test ./internal/adapter/claude` and
`AIMEBU_LIVE_CODEX=1 go test ./internal/adapter/codex` and
`AIMEBU_LIVE_PI=1 go test ./internal/adapter/pi`, and
`AIMEBU_LIVE_CC_MCP=1 go test ./internal/adapter/claude` checks that the real
`claude` lists the toolbox next to a person's disabled or enabled v1 `aimebu`
server (no login needed). See [the adapter guide](adapter.md).
Docker variants launch `claude-docker`, `codex-docker`, and `pi-docker` when
those commands are on the supervisor's `PATH`. They require a mirrored
checkout. All Docker variants need a server bind/allowlist reachable from
the container: Claude, Codex and Pi use it for their toolbox, and Pi Docker
additionally uses it to fetch delivered attachments. Their
two-turn canaries are
`AIMEBU_LIVE_CC_DOCKER=1 go test ./internal/adapter/claude` and
`AIMEBU_LIVE_CODEX_DOCKER=1 go test ./internal/adapter/codex` and
`AIMEBU_LIVE_PI_DOCKER=1 go test ./internal/adapter/pi`; OpenCode and Vibe have
`AIMEBU_LIVE_OPENCODE_DOCKER=1 go test ./internal/adapter/opencode` (and, for a custom
OpenCode provider, `AIMEBU_LIVE_OPENCODE_PROVIDER=1` with `AIMEBU_LIVE_OPENCODE_PROVIDER_URL`,
`AIMEBU_LIVE_OPENCODE_PROVIDER_MODEL` and the key in the variable named by
`AIMEBU_LIVE_OPENCODE_PROVIDER_KEY_ENV`, default `LIVE_OPENCODE_PROVIDER_KEY`; add
`AIMEBU_LIVE_OPENCODE_PROVIDER_DOCKER=1` for the Docker launcher) and
`AIMEBU_LIVE_VIBE_DOCKER=1 go test ./internal/adapter/vibe`, and the Claude Code
fork canary is `AIMEBU_LIVE_CLAUDE_FORK=1 go test ./internal/adapter/claude`.


## Machines, folders and approvals

The owner can add a remote machine in Settings → Agents → Machines. Add machine
shows a short-lived, single-use pairing command to copy and run on that
host. The same page lists pending, approved, and revoked machines; the owner
approves a paired machine there or revokes an existing one.
Remote machines are disabled in the v2.0 series: they are experimental and
come back in v2.1. By default the Pair button and every remote choice in the
machine pickers (spawn, switch, resume, session continue, team setup) are
hidden, creating a pairing, redeeming it and approving a machine are refused
with 409 `remote_machines_disabled`, and starting, switching, resuming or
continuing an agent on any non-host machine is refused the same way. Machines
that were already paired stay listed with a "disabled in v2.0" icon: their
supervisor is disconnected at its hello, its agents do not run, and stop or
pause do not reach them until the mode is force-enabled. Setting
`AIMEBU_FORCE_ENABLE_REMOTE_MACHINES=1` in the server's environment force-enables
everything as it was, and the Machines page shows an experimental banner.
Each approved machine also has a stop icon that stops every agent running on it (after a confirmation); owner and admins use it, within the agents they may manage. The supervisor
sends executable detection and versions for its configured harnesses.
The owner or an admin can open Quiet hours on each machine and add, edit or
remove schedules with day toggles, start/end times and positive core limits.
There is one IANA zone per machine; the dialog uses the browser's zone when
the first schedule is set and shows the next start and end in that zone. A
window crossing midnight belongs to its start day; the lowest core limit
wins when schedules overlap. An empty list turns quiet hours off. The machine
row shows each schedule in 24-hour time with duration, days and core limit,
plus a clock icon with a tooltip naming the active schedule. If the supervisor has an
explicit quiet-hours variable in its environment, the row and dialog show that
the saved setting is overridden. The setting reaches new turns and long
commands without restarting the supervisor. Every new agent turn's context
carries the machine's quiet-hours state (`quiet_hours`: `{active, schedule,
until, core_limit}`) when a window is active. The agent's prompt says that
the field describes the active schedule, end time and core limit, and that
the supervisor caps cores for `run_command` jobs during the window. Agents
keep working, do not pause for the time of day, and run long commands through
`run_command`. The prompt makes no assumption about a project's test lock.
Settings → Agents → Harnesses & models (owner only) has a machine picker and that machine's harnesses.
Closing Settings with unsaved form edits asks whether to Discard them or Keep editing.
The harnesses are a list with the chosen one's detail beside it (above it on a phone): its summary
and Enabled switch, then its models, each with a labelled switch per role. Ticking a role on a model makes it one of that role's pool
agents; it saves at once, as the role's own change, and a model not yet saved cannot be ticked.
Role defaults, below the harnesses, shows each role's ordered defaults (move up or down, remove) and
its pick mode (the Pick order choice shows only for a role with at least two defaults, there being nothing to order otherwise; the same holds in the Roles form). Settings → Agents → Roles edits the same lists; a save in either place shows in the other. Saving a role there closes its form.
Unsaved model edits stay while the page redraws (until Save models, a machine change, or closing Settings). Save models sends the revision of the list the edit started from, so a list someone else saved in the meantime is not overwritten: the save is refused (409), the stored list is shown and the page says so.
Add harness takes a family, an executable name or path and a label; Auto-detect harnesses lists what
the supervisor found on PATH and in the usual user-level install directories
(`~/.local/bin`, `/usr/local/bin`, `/opt/homebrew/bin`, `~/.npm-global/bin`, `~/.bun/bin`,
`~/.opencode/bin`, the global npm prefix), once per real file, and adds only the ones ticked; each added
harness then has its models detected and saved, and one that cannot answer is
left empty with its reason and a note to use Models, where it can be retried. Each
harness is one summary row (label, status, version and active agents, its command, an Enabled
switch that saves on its own, Models and an Edit icon); Edit opens the label, executable, arguments,
environment, container and path settings, and Models opens its model list: slug (the exact id, never
an alias), label, a note with the full text on hover, and one default. Each row has a visible radio
erence

The details of what aimebu v2 does, collected in one place. [README.md](../README.md)
is the short introduction; [QUICKSTART.md](../QUICKSTART.md) gets you running. This
page keeps the long form of the behaviour: it is organised by topic but not meant
to be read top to bottom. The implementation contract is [contract.md](contract.md).


## Projects, rooms, people and limits

aimebu runs a team of AI agents around your projects and tasks. Each project
has a home, each task has a room, and question
icon reloads and saves the models the harness currently offers in one click. Reload models asks Pi (`pi --offline
--list-models`), OpenCode (`opencode models`) and Codex (`codex debug models --bundled`, the models
it lists) on the machine itself, native or containerized alike (for Mistral Vibe, which has no listing
command, it reads the `[[models]]` of the machine's Vibe config by alias and adds Vibe's built-in default): the harness's own arguments come
first, and the command runs in a fresh private `detect/run-*` subfolder of that machine's aimebu config
directory (`AIMEBU_CONFIG_DIR`, by default `~/.aimebu`). The supervisor removes the run folder after
detection, even when the command fails; a failed removal is logged without hiding a successful model list.
Before the next detection with the default folder, it also removes its own marked `run-*`
folders older than one hour; owner-chosen folders, even under `detect/run-*`, and recent runs
stay untouched. Collapsed Details contain the run path and the end of what the command printed to
stderr; the panel has a "Run the command in this folder" field: an absolute path on that machine, sent with the Retry
(nothing remembers it). When a Docker harness cannot see that working folder, the page gives only
the private `detect` folder to mount into the container and suggests retrying in another mounted folder;
login and timeout failures retain their own messages. Native failures use a short
message; both keep the harness's full error under collapsed Details. The same guidance appears when
auto-filling models after adding a harness. For Claude, native or containerized, the server reads the model constants of the
`anthropic-sdk-go` source on GitHub (only when the owner clicks, 5 s, cached by ETag, with a built-in
list when it cannot be reached). Reload models removes detected models the harness no longer offers, keeps models added by hand and labels edited locally, and adds newly offered models. When detected models from different providers share a label, sync uses their full provider/model ids as labels; an edited label stays as entered. The model editor points out another model with the same label. Model choices in Spawn, Switch, team setup, role defaults and session import show provider/model ids, with friendly labels in tooltips. Choices append the machine name when multiple machines are offered, and Add uses the first matching choice when a filter is active. It shows the numbers and ids added and removed; a list of more than six ids starts collapsed. It also counts models hidden by provider credentials or the person's provider filters, grouped by provider. An agent already using a removed detected model retains it as an unavailable choice until switched; new agents cannot choose it. Models are shown in natural, case-insensitive order by visible text. At most 1000 models can be
added to one harness. Spawn, switch and the team wizard pick the model in one searchable combobox: focus it and type to filter, arrows move, Enter picks, Escape closes the list. Empty lists or login prompts from Pi, OpenCode, or Codex report that the
harness has no models and suggest running `/login` in it. A successful reload saves immediately; manually added or edited models still need Save models. An OpenCode harness can also have custom providers. Those are defined in the
machine's own OpenCode config (`$XDG_CONFIG_HOME` or `~/.config/opencode`,
`opencode.json` or `.jsonc`): an id, a name, an OpenAI-compatible `npm`
package, a base URL, the NAME of the environment variable its key is read from
and, for each of its models, an optional context and output limit. aimebu stores
only the ids the harness uses; the supervisor reads the config at the start of
every turn, including a Docker turn (the supervisor runs on the host), so a
change in that file changes the next turn without touching aimebu. The turn's
private OpenCode config refers to the key as `{env:NAME}`, native turns pass
that variable through and Docker turns forward it by name; set it where the turn
runs (the supervisor's environment, or the launcher's environment references).
A provider's key variable and base URL are the owner's to set, like a launcher's
command and environment references: the refused names (`PATH`, `HOME`, `LD_*`,
`XDG_*`, `OPENCODE_*`, `AIMEBU*`, …, and the keys of OpenCode's own providers
such as `OPENAI_API_KEY`, whose host value would otherwise go to the custom base
URL) keep a saved provider from disturbing the harness itself, not from naming
another variable of the supervisor's environment, so only someone trusted with a
machine's harness settings should be allowed to add providers. Its models are
listed like any other, as `<provider id>/<model>`. A turn is refused up front,
naming the config file and the provider or model, when the config no longer
declares the provider or the model, and naming the variable when the key is not
set on that machine; a model the config gives no context limit fails the start with
the keys to set named, and is flagged the same way on the page. A machine whose supervisor
predates providers holds such turns with a note in the room. On initial harness
detection and Reload models, the supervisor reads the machine's OpenCode config
(on the host for Docker), adds valid OpenAI-compatible providers with
`{env:NAME}` or no key by id, and takes their config-listed models plus models
from each provider's `GET <baseURL>/models`. Endpoint failure keeps the
config-listed models. A literal key in the config is never copied; that provider
is skipped with a warning because agent turns use a private config. An already
saved provider is never rewritten by a sync. In Settings → Agents → Harnesses &
models the Advanced providers section is collapsed by default. It shows the live
values read from the machine read-only, with the file they came from, each
model's limits and a warning with the keys to set for a model without a context limit; it lets the
owner choose which provider ids the harness uses (Add, Remove, and Read the
providers from the OpenCode config to pick from what that file declares). Save
providers checks the list revision, and removing a provider whose models are
still listed offers to remove those models too. Key status shows whether a
variable is set on the machine, never its value. A provider the config no longer
declares is shown as a start that would fail, not removed on its own. Aimebu's
database keeps no endpoint, key name or limit for a provider: migration 199
dropped those columns, so the config on the machine is the only source.
OpenCode model discovery runs in the same private config as a turn and asks each custom provider's own endpoint for its models, and
`aimebu doctor` reads this machine's own OpenCode config: it warns about key variables that have no value where the enabled OpenCode
launchers resolve them (directly or through the launcher's environment references), about a model with no context limit (a start that fails until `limit.context` is set), and about a saved
provider the config no longer declares. Disabled or
unavailable harnesses stay visible with a reason; they cannot be selected for
spawn. Each change is shown in Activity. The supervisor validates definitions,
so changing an offline machine returns an error until it reconnects. The
supervisor saves its machine key locally
with 0600 permissions; revocation closes its
socket and invalidates the key. Spawn and Switch each have a machine picker that
defaults to the host; Switch defaults to the agent's current machine. The
remote project's folder can be mapped and saved in either dialog before
submitting. Tool and model choices come from the selected machine's catalog;
an offline remote machine cannot accept a new spawn or switch. Switch waits
for active work before moving. See [the supervisor guide](supervisor.md)
for VPN bind/allowlist setup and folder requirements.

A project's host folder is its default agent folder. A remote machine's mapped
folder needs one owner admission before project agents can start there. A spawn,
switch, or reactivation outside an admitted machine/folder waits in the owner's
Inbox; approval grants that agent's canonical folder once, and the agent does
not start until approved. Changing a remote project's mapped folder clears its
machine admission. Agent cards show pending approvals and prior grants.
The server asks the remote supervisor to resolve paths before comparing folder components,
including symlinks. An older supervisor without this path check must be
updated before a remote agent can be admitted. Existing agents keep running;
their next spawn, switch, or reactivation is checked. This is a mistake guard;
machine keys and user/agent authorization remain the access controls.
Room worktree paths are inside the mapped project folder, so the same boundary
check admits them. Remote supervisors create worktrees in their own mapped
project copies; Docker agents use the checkout mount supplied by their
adapter.


## The standalone supervisor and the agent tools

Settings → Machines shows an "older build than the server" badge for a
supervisor with an older parseable release tag. It also labels the individual
older instances; the badge is informational. The tooltip shows both builds
and links to [the side-by-side update steps](supervisor.md#side-by-side).
`aimebu doctor --live` prints one warning for each affected machine.

`aimebu supervisor` remains available as a standalone remote-machine mode.
Both modes use a separate SQLite journal under `~/.aimebu/supervisor/`,
authenticate with a private machine key, and maintain the machine WebSocket.
The server queues wake notes with messages and dispatches
eligible note batches to connected supervisors. The authenticated agent API
can spawn agents and control their desired state. The CLI fake replies
with a short echo of the latest human message for local demos. See
[the supervisor guide](supervisor.md).
The supervisor also creates a private per-agent config for `aimebu
agent-tools`, a stdio MCP server with `list_rooms`, `list_agents`,
`room_history`, `create_room`, `dm_agent`, `dm_human`, `close_room`, `add_agent_to_room`, `reassign_room`, `open_dispatcher_track`, `close_dispatcher_track`, `list_macros`, `list_schedules`, `create_schedule`, `delete_schedule`, `usage_left`, `run_command`, `list_commands`, `command_log`, `cancel_command`, `spawn_agent`, `stop_agent`, `resume_agent`, `agent_output`, `set_role`,
`memory_add`, `memory_list`, `memory_update`, `memory_remove`, `memory_recall`,
`attachment_get`, `compact_agent`, `message_get` and `react` (`attachment_get` returns an image or small text inline and saves any
other file up to 10 MB to `.aimebu/attachments/<id>/<name>` in the agent's checkout, for Docker agents through
their supervisor; see [the adapter guide](adapter.md)). `memory_list` of a project while its memory is disabled
answers an empty list with `project_memory_enabled:false` instead of the `memory_disabled` error, which writes
keep. The shared-notes scope is global for every project, so `memory_list` defaults an omitted `scope_key` to
`global`, while `user_profile` requires the person's `usr_` id and says so when it is missing; `memory_update`
and `memory_remove` keep the base rules, so an omitted `scope_key` there stays an invalid-scope error and a
project write always means the caller's own project. A project `memory_list` with a `scope_key` naming another
project is refused with 403 instead of being answered with
the caller's own project. `memory_remove` answers the removed record itself with its fields flat, `active:false` and
`deleted:true`, not wrapped. An error a tool returns ends, unless its error code is one the agent corrects itself, with this line: "If this looks wrong, or it blocks you and no tool can fix it, it may be an aimebu bug: tell the person in your home room what you called, the result and what you expected.". Its HTTP routes use the agent's key and scope
reads and mutations to that agent's project; only an active lead, or an
active coordinator the flow lets manage agents (a dispatcher in a flow with a
dispatcher), can manage rooms, schedules or agents. The
coordinator can close a completed worker's task room to stop its workers; the
close holds a 30-second grace period before the room fully closes (the close
answer carries the room's fields with `grace_seconds` and `closes_at` (the
end of the grace period at the latest); a
replay of an answer stored by an older version carries neither). A room that
is the home room of an active lead or dispatcher of the project — or, with
cascade, of a descendant room that would close in the same request — is
refused with 409 `lead_home_room`, naming that agent; the room stays open.
The lead can move a task room to another dispatcher's track with
`reassign_room(room_id, dispatcher)`, naming the target dispatcher by agent id
or slug; the room's ordinary subtree, workers, open rounds and open inbox
items move with it in one transaction, and a move over the target's
`dispatcher_worker_quota` is refused with 429 `spawn_limit`. The lead opens a
dispatcher track with `open_dispatcher_track` and closes one into another
track with `close_dispatcher_track`; the last track cannot be closed.
`resume_agent` restarts a stopped worker in that room with its previous
worktree and harness session while the room is open, closing or closed.
Resuming during the closing grace period cancels the closure; once the room
has fully closed, resuming reopens it in the same call and records who
reopened it and why in the room history. A closure a person started is never
cancelled: the resume answers 409 `room_closing_by_person`, and a person can
reopen the room. A room whose row was removed, or whose worktree was removed
while the worker's own checkout is that worktree, cannot be resumed;
the error names the reason and says to spawn a new worker (a detached agent
worktree re-points the worker to its room's checkout, so resuming still
works).

`compact_agent` queues a native-session compaction for an active agent's own
session, or for a managed agent: a leader may request it for its dispatcher
or a worker; a dispatcher may request it for a worker it manages. Every other
target is refused. It waits for the current turn to finish and runs
before the next turn. The tool returns `compaction_unsupported` with the
target harness name if that adapter has no explicit Compact operation for its
variant.
It returns `compact_unsupported` when the supervisor needs an update. A
supervisor downgraded after a request was queued settles that request as
failed and runs the next turn normally. A compaction failure also settles
the request as failed and lets the turn start; the requester gets a notice.
On an agent card, a project owner or operator, or a person who shares a room
with the agent, can choose **Compact now**. It uses the same queue and
refusals. The card shows the pending request and its eventual result; a
person's result also appears in system events. A completed or failed result
stays on the card for at most two minutes, the same window as a finished
switch line, and goes sooner once a newer turn of the agent has been
dispatched. The result carries `expires_in_ms` (the milliseconds left in the
window computed on the server clock at response time); a card already open
re-reads the room's agents once that long passes, and renders only what the
API sends rather than hiding the line on its own clock.
Codex compaction resumes the stored thread and waits for the app-server's
`thread/compacted` notification (it reports no token counts). OpenCode
compaction runs the harness's `/session/{id}/summarize` endpoint against the
agent's runtime database, with a fresh random password on the private server
and basic auth on every request; the Docker variant runs the same requests
through one driver in the agent's container, via the launcher's command mode
(docs/adapter.md, "OpenCode in Docker"). Claude Code print-mode `/compact` has
fixture coverage but is unverified live.

A reaction does not
stop an agent. The
coordinator may `dm_agent` only agents of its own project that it manages;
any other active agent may `dm_agent` only its own project's lead or dispatcher;
only an active lead can start a private chat across projects, and then only with
that project's lead (`dm_agent`; the server checks that the people behind the
turn may reach that project, see [the API](api.md)); the target is an agent ID
or `slug@project-slug`, and a delivered note about a message from an agent of
another project carries that agent's ID next to its name (`from_name`, and
`agent_id` in `in_reply_to`/`conversation`), so a reply by ID is always possible. Any active agent can
message a person of its own project with `dm_human`. Reach an agent in a room you share with it: `dm_agent` to an agent of your own project that shares an open room with you (home, task or general) is refused with `shared_room_exists`, naming the rooms, unless the call sets `force:true`.
`room_history` returns bounded message excerpts with `next_before` for paging;
private chats require current membership. `set_role` changes an idle or
stopped agent in the same project, updates its revision, and records the change
in the room and system events. A team-flow refusal for `stop_agent`,
`resume_agent` or `set_role` names that operation and any role allowed to
perform it for the target role.
`spawn_agent` takes `role_key` and uses the next available role default when
the tool and model are omitted. An explicit machine limits defaults to that
machine; a matching default supplies the machine when none was named. A
lead or dispatcher should check `team_roster` before spawning: it includes idle
agents of the recipient's project in open rooms they share. An agent-tool
spawn of a role already held by an
active idle agent in the target room returns 409 `idle_agent_exists` with that
agent's name and id. Pass `reason` to create an intentional second agent; a
person's spawn is unaffected. The roster has up to 20 detailed and 200 compact
entries, with `team_roster_more` counting any remaining agents. A
`launcher_id` names the launcher to run the agent on: it is validated like on
the person's spawn route (an unknown one answers 409 `launcher_unavailable`)
and counts as a harness choice for the model-approval gate, so one outside the
role's default pool needs `approved_by` like a tool, variant or model does. The approving message must carry a line of its own: `approve-model tool=<tool> variant=<variant> model=<model>`; leading @mentions on that line are ignored, any other word before the marker refuses it. An expired approval is refused pointing to “Make standing approval” on the message; a `standing=true` marker on a message that is not a standing approval is refused the same way (only that message action sets the scope), and the marker the refusal suggests keeps the `standing` value the message used. Free text approves nothing; a marker with a missing or different requested field is refused naming that field. Every gate refusal prints the marker built from the request, ready to paste. The leader asks for the marker with a structured ask whose options include the bare marker, alone and with no prose beside it: the person's click posts that option as the answer, so the marker lands on its own line. An ask option that mixes a marker with prose is refused when the ask is written (`put the marker alone in the option`), and the reply is not posted. A role the project has disabled (today reviewer and the roles extending it, with reviewer agents off) is refused with 409 `reviewer_agents_disabled` unless `approved_by` cites a message a person wrote (not an agent or the system), in a room of the same project the agent may read, no more than 24 hours old unless it is an unrevoked standing approval, with a line of its own `approve-role role=<role_key>` (optional `standing=true|false` as for `approve-model`; leading @mentions ignored, any other word before the marker refuses it; the role key is compared case-insensitively). The refusal names the reason and prints the exact marker to ask for. The approval opens that spawn only and the project setting stays off; `set_role` is not opened by it; the message id is recorded on the agent as `approved_by`. An unknown `role_key` is refused with 400 `unknown_role`, naming the role keys that exist. An unknown `machine_id` is refused with 404 `machine_not_found`, naming the machines the project's spawn may use (`list_agents` shows the same list as `machines` to an active lead or dispatcher); a machine name that matches one of them is accepted for its id. A flow refusal (409 `team_flow_rule`) names what the project's flow allows the caller: the roles it may spawn and the room kinds each may join, or the roles the target room admits; a role the flow does not offer is named as the project owner's flow choice, never as a change the caller could make. A
lead
choosing a different harness or model from an available
default supplies a reason, recorded in the room. Using a default is recorded
there too. An explicit choice is required when the role has no available
default; the 400 `invalid_request` for an incomplete harness choice lists the
tool/variant pairs of the project's own default-pool entries for the role, each
with its model and the entry's launcher id, all spawnable without `approved_by`, or says
the role has none. One agent is started per call; the response identifies a default
that was used, and names the pool entries skipped because their provider's active login is known rejected. `join_parent` was removed: a request that sends it is refused with 400 `invalid_request`.
`run_command` starts a long command outside the turn: it runs under the
supervisor in the agent's own checkout (the same rights its Bash has there,
with none of its keys), and when it ends the agent is woken with a note — exit
code, duration, the tail of the output and the path to the full log in
`<checkout>/.aimebu/commands/`. While the job runs, the supervisor watches its
output: when it has not changed for the job's `stall_seconds` (default 900 —
15 minutes; 0 disables the watchdog; anything else is 60 to 21600, and the
server refuses values outside that range with a 400 `invalid_request`) the agent is woken
once with a stall note — the job, how long the output has been silent, the last
lines of the log, and `cancel_command` or waiting as the two things it can do;
a second note comes only after the output has grown and stalled again. Its optional `cwd` may be relative to that
checkout or an absolute path in the view shown by `visible_cwd`; the resolved
directory must exist inside the resolved checkout. A native refusal names the
resolved request and compared root. A mapped launcher names only its visible
checkout root and gives the same refusal for missing or escaping paths. The
completion note lands in the room the call
was made from: a turn served from a room of the agent's project, or from a chat
whose other agent members all belong to that project (its people are members of
it, or the instance owner), may run commands in the
agent's checkout, while a chat with an agent of another project (a cross-project
lead-to-lead chat included) is refused (`scope_mismatch`, 403 `forbidden`) with what is wrong and what to do: run the command with a room of the agent's own project (the refusal names the destination: the `room_id` given, or by default the room that woke the turn) — the
scope is the agent and its checkout, not the room's project, and one project's
output never lands in another project's room. `list_commands`, `command_log` and
`cancel_command` list, read and end them; at most two run at a time per agent.
`list_commands` takes an optional `agent_id`: an active lead or the flow's dispatcher may list another agent of
its project's jobs (a worker listing another agent's is 403 `forbidden`, an unknown or foreign id 404). A stop
of an agent that still has a job `queued` or `running` is refused with 409 `agent_has_running_commands` naming
the jobs, and goes through only when repeated with `cancel_commands:true`, which also cancels the queued jobs —
a lead ending a worker never silently kills a long command it did not know about, and the person's Stop button
shows the refusal's message in a confirmation the same way. An active lead or dispatcher may also cancel any command of its project (a runaway job of a stuck worker would otherwise hold the test lock): the room gets a system notice naming who cancelled it, and the job's own agent is woken by the end as usual. A worker still cancels only its own commands.
After starting a command, end the turn; its completion wakes the agent. A
`command_log` read of a running job advises this when repeated without new
output, and escalates after three unchanged repeats in the same turn.
An agent in Docker needs a launcher whose harness-docker has the `run_command`
feature, and is refused with the update to make until it does (see
[the design note](design/harness-docker-run-command.md)).
A project may also refuse the inline form: its **Command guard** setting
(`command_guard_patterns` in the project settings) lists anchored globs over the
whole bash command, and a matching command is blocked in the agent's bash tool
with one sentence telling it to run the command through `run_command` instead
(on Codex the harness's `PreToolUse` hook asks the server, which parses the
command before it matches; the block is a slip guard, not a security boundary;
an empty list ships the guard off — [Adapter](adapter.md), "Command guard"). A Pi agent's bash tool also
gets a ten-minute default timeout when the model sets none, which ends a command
that would otherwise hold the pipe open for the whole turn.
See [the API guide](api.md) for the toolbox routes.

## Agent names, the loop guard and recovery

Spawned agents receive short names from a human-like pool, avoiding agent
names and member logins in their project, with numeric suffixes if the pool
is exhausted. The server pauses an agent that reaches 60 turns in one room within ten minutes when the wake was caused by another agent's message (a finished `run_command`, a scheduled or any other system note, and a person's message never count) and raises a
recovery inbox notice to prevent automatic reply loops. A worker's pause goes to
whoever manages it (the agent that spawned it, or an active project lead)
like any worker recovery, except in the project's home room, where it stays
with people.
A worker recovery waits for its manager for the configured interval, then goes
to the people's Inbox — except that while the manager's own turns keep failing
on missing resources (a turn that never started, a resource retry or
continuation, a reported start failure) each sweep tick stretches the wait by
the same interval again, at most four times per item. A manager may still
decide an item the sweep has already handed to the people's Inbox, until a
person resolves it.
Agent cards and health entries carry that ownership (`recovery_state`, the exact
`recovery_inbox_id`, and the manager id and slug) from both open recovery and
`delivery_failed` items, people owned first, then manager owned, then oldest;
a block that still has an open item, a pending or running turn, an unresolved
lost turn, or a provider-limit hold is not orphaned, and an orphaned
recovery block remains visible until it is cleared or repaired. Recovery decisions are available through the inbox API: uncertain turns can
Resume, Retry, or Abandon, and loop-budget pauses can Continue or Abandon.
Project settings can opt into automatic continuation after a clean verified
read-only diagnostic; the default is off because a model report can miss an
unobserved effect.

## Project lifecycle, bulk controls and usage

A project can be archived and deleted from its home room's settings → Project (its owner or an admin; icons with a confirmation).
Archiving makes the project and all its rooms read-only (changes are refused with `project_archived`), stops its agents,
switches its schedules off and moves it to "Archived projects" in the room list, where its rooms stay readable; reopening
lifts that and leaves the agents stopped. Deleting a project by typing its name archives a live one first, then removes every
room, message, attachment, agent, memory and setting in it (a running agent or live worktree refuses), while the files in the
project folder and any worktrees on disk are left alone.
Room settings and Project settings also show bulk agent controls. Pause holds
dispatch and sets active agents to not accepting; Stop requests an ordinary
stop for current agents homed in the room or project agents. Non-home room
gates pause dispatch without changing the agent. Resume reopens dispatch and
releases that scope's hold. An agent remains paused or stopped while another
scope still holds it; a later individual control takes precedence over bulk
restoration. The controls show persisted per-agent Pause/Stop failures, which
can be retried with a new request key after the blocking condition clears.
A failed Resume can be retried after the affected agent exits.
The same settings views let owners set a daily cost cap and turn cap for each
room or project. They show today's usage, cost coverage (including estimates),
the server's local day, and whether dispatch is active or paused. A blank
field removes that cap. At the cap, dispatch pauses and an inbox decision
lets the owner continue with a raised cap or leave the scope paused.
Room settings and Project settings also have a Usage section (`GET /api/rooms/{room}/usage` and
`GET /api/projects/{project}/usage`) that sums what the turns spent today, over seven days or
for all time, by role and by model, with counts of turns with a cost and turns
priced from the [model price list](pricing.md). A Claude
turn is priced as the difference from its session's running total, so a resumed session is not
counted again from the start.
Input in the Usage section, each message's turn stats, and the agent card means all prompt
tokens: uncached input plus cache reads and cache writes. The Usage input,
turn stats, and agent card tooltips list those categories, including cache write where the harness
reports it. The By role rows group agents by their current role, since a
turn does not store the role at its time; an agent with no matching role is
listed as "no role." Each role row counts distinct agents and turns. Existing
stored turns are displayed as recorded; no past usage is recalculated.
