# Pruning v2 state

`aimebu prune` uses `AIMEBU_CONFIG_DIR` (default `~/.aimebu`). It asks for
confirmation; `-y` skips the prompt. Stop the server and any standalone
supervisor first. Prune creates and takes their file locks even if their data
directories did not exist, and refuses to run while either is active. Plain
prune also refuses while an approved remote supervisor has a heartbeat from
the last two minutes. It works locally while the HTTP server is offline.
Both modes refuse an unmigrated v1 root or an interrupted v1 move, even with
`-y`. Start the v2 server to finish cutover before pruning shared data.

Plain `aimebu prune` marks agents stopped, invalidates their toolbox keys,
closes their sessions, settles unfinished or lost turns as cancelled, aborts
queued and uncertain notes, withdraws agent inbox items, disables agent-targeted
schedules, and clears pending answers, agent request keys, and writer
reservations. Exited turns still awaiting settlement become settled without
changing their execution result. Agent room memberships remain, so stopped
agents stay visible and can be reactivated. The open chats between agents are archived the way a stop archives them (a system line, history kept; they reopen when their agents are resumed), and people's chats with an agent are left alone. Prune emits a refresh event for
each project so its members' open web tabs receive it.
It also clears scope-control agent pauses and failure pauses, pending agent
switches, agent boundary grants and pending boundary approvals, and provider
limit and retry records. These controls and approvals must be set again as
needed. Agent identities,
session and turn history, and usage records stay: v2 uses usage history for
daily limits and cost reports. This deliberately differs from v1, which
removed agent and session rows in plain prune. It removes
`supervisor/journal.sqlite` and its SQLite sidecars,
`supervisor/agent-tools/` (an older supervisor's, if left), and the private `supervisor/codex/`,
`supervisor/pi/`, `supervisor/opencode/` and `supervisor/vibe/` runtime directories. Projects, rooms, messages, reactions,
attachments, memory, users, machines, settings (the quota switcher's configuration and
state included), and machine credentials stay.
Historical messages and reactions retain their agent authors.

`aimebu prune -a` removes the contents of `server/` and `supervisor/`, including
the database, attachments, machine credentials, journal, and private runtime
files. It preserves `server/backups/`, including the verified database copies
made before schema migrations. The two stable lock files (`server/.writer.lock` and
`supervisor/journal.sqlite.lock`) and their parent directories remain so a
starting process cannot race by locking a replacement inode. A fresh server
needs owner bootstrap again.

`aimebu prune -a` also keeps the server's log, `server/aimebu.log` and its rotated backups (`aimebu.log.1` to `.3`): they are
diagnostics, not data.

Agents' captured output and conversation logs, `supervisor/agent-logs/` (see
[the supervisor](supervisor.md#agent-output)), is left by plain prune and
removed by `prune -a` with the rest of `supervisor/`: it comes from
conversations, unlike the server's own log.

Both modes preserve `server/backups/`, `switcher/` (stored logins and backups), `usages/`
(provider secrets, settings, and cache), and unknown files directly under the
config root. They never walk project checkout paths, so harness session files
outside `AIMEBU_CONFIG_DIR` are untouched. Symlinked config roots, ancestors,
or `server/` and `supervisor/` directories are refused; symlinks within those
directories are removed as links in the all-data mode.
