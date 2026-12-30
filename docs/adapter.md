# Adapter interface and fake

`internal/adapter.Adapter` starts one process per wake with a `TurnSpec`:
agent identity and tool selection, checkout path, optional native session
handle and started flag, mode (`normal`, `correction`, `diagnostic`), note and context JSON, and allowed
tools. The agent's reasoning effort preference rides in the spec
(`Agent.Effort`): each adapter passes it in its harness's own spelling and
rechecks it at launch against the shared static level table
(`internal/adapter/effort.go`, the one list the spawn catalog and the
dispatch-time snapshot read), refusing an unsupported level before the
process starts; see [api.md](api.md#launch-wiring-stage-b).
The one switch `AIMEBU_EFFORT` (config key `server.effort_enabled`, default
off in v2.0) sits on the server, never in an adapter: while it is off the
dispatch sends no effort on any delivery, so every launch runs at the harness
default whatever preference the agent or its role pool stores. An adapter
always passes the effort a delivery carries and never reads the switch.
`Turn.Events()` reports activity, usage, compaction, final-answer,
native-session-started, and process-exit events. Every event has a stable
`source_event_id`. An activity event that begins a tool call carries its
`Name` and `Command` (the shell command line, or a short summary of the
arguments), already truncated and redacted, so a hung-tool report can name the
call in flight. The first native-session-started event records a native
session handle in the supervisor journal and server session. Later deliveries
carry that handle and `native_session_started=true` so the adapter can resume.
The final-answer event carries the tool's raw candidate text; the server later
validates its room targets and answer schema. A single surrounding Markdown
fence (`json` or unlabelled) is accepted around the whole JSON document on
every adapter path. The parser also reads three near-miss shapes as the
envelope they mean: a lone message object or a bare array of message objects
becomes `{"messages":[...]}`, and prose around an otherwise empty
`{"messages":[]}` counts as the empty answer itself, so it neither holds the
reply nor raises a recovery (a receipt warning names it). Other prose outside
the document remains invalid: text around a non-empty answer still holds, with
the exact reason. A message body that carries no content is refused like any
other invalid answer: a body of one character, a placeholder word
(`x`, `placeholder`, `todo`, `tbd`, `...`, compared trimmed and
case-insensitively), or a body that is only a mention plus such a word. The
held-reply note names the placeholder body without quoting it, and the agent
sends a real body again; an empty body is refused as ever, whatever the
attachments or an ask carry. The
wire retains the exact raw candidate, including any fence. A normal candidate has a
`messages` array. Each entry requires `room` and `body` and may add
`reply_to`, `attachments`, `ask`, `needs_attention`,
`proposed_answers`, `open_questions`, `handoff`, `outcome`, `visual_plan`,
`appendix_pages`, and `force`. Set `force:true` on a message to bypass the
missed-agent-mention guard for that message — including the unresolved-
mention hold below: force commits a message whose id-shaped token names
nobody, as plain text addressed to nobody. It does not forward a pointer, so
when the message names a live same-project agent that receives nothing, the
server sends the author only one delivery warning per answer naming each
affected `#no`, missed agent and how to reach it (an open shared room to post
a short pointer in, else `dm_agent` or asking the lead or dispatcher to relay).
The visible placeholder carries no details and the warning never quotes the
original body; do not repeat it, send only a short pointer. The guard also holds an
id-shaped mention that names nobody (`@usr_…` or `@agt_…` matching no member
of the room and no known entity — a prefixed token that is an exact login of
a member or a role key of the room resolves like the word it is), with the
room's members listed as the
alternatives, and treats a word that names a person who cannot read the room
like an absent agent; code, an email-shaped `@`, a package-style name and a
role key are not mentions. When such a held token is within an edit distance
of two of exactly one live member's id (case-insensitively — the distance a
one-character typo stays inside), the hold's repair note adds a did-you-mean
sentence naming that member, for example "`@agt_…JQ1…` matches nobody; did you
mean `@agt_…GQ1…` (hal2)?"; the token is echoed as written and nothing in the
held answer is rewritten, the agent corrects it. A token with zero or several
near matches, and a token equal to a member's id (which resolves instead of
holding), gets no suggestion. A message with `handoff:true`
needs `outcome`: `done` (the task is complete and verified), `partial` (some
of it is done; the body names the rest) or `failed` (the task could not be
done; the body says why). If a required command fails and prevents completion,
the agent hands off with `outcome:"failed"` and explains the cause in
the body. The prompt also states when a handoff is due: `handoff:true` only
when reporting the end of an assigned task back to whoever assigned it —
answering a question, giving a status, asking, acknowledging or replying in
conversation is never a handoff. Every adapter's prompt states this rule right after
its output contract (`prompt.HandoffOutcome`, not an overridable sentence),
and the Claude and Codex response schemas carry `outcome` as a nullable enum.
A supervisor with these prompts reports `supports_handoff_outcome` in `hello`,
and only in the answer to a turn dispatched to such a supervisor (recorded on
the turn at dispatch) does the server hold a handoff without an outcome as invalid
("message N is a handoff without an outcome; set outcome to done, partial or
failed"); an outcome on any other message is dropped with a receipt warning. `needs_attention` creates a free-text human question;
`proposed_answers` adds two to four concrete choices for a nonblocking human response with `needs_attention:true`; it is not combined with `ask` or `open_questions`. `open_questions` adds
up to ten questions with two to eight options each. The two answer formats
cannot appear together. An `ask` already puts the message in the person's
Inbox, so `needs_attention`, `proposed_answers` and `open_questions` sent with it are dropped
with a receipt warning instead of rejecting the reply. Claude's schema flag and the
`submit_answer` MCP tool use the same answer-envelope schema, selected by the turn's
role: a dispatcher's message schema requires `expects_replies` (normally `null`),
while a worker's schema omits the field. OpenCode and Pi
prompt normal turns to call that tool; a successful call supplies the final answer,
with the last call winning over later text. When no call is made, their existing
free-text answer path remains available. Their fallback prompt and held-reply
repair note include the exact schema JSON for the turn's role. An invalid tool argument returns a
field-specific, content-free error so the agent can correct it in the turn;
the adapter adopts a call's input only when `answer.Parse` accepts it (the harness
reports a rejected call as finished too), otherwise the text candidate stands, and
a later valid call still wins until one is accepted.
Once `aimebu_submit_answer` returns its acceptance (`agenttools.AnswerAccepted`), the
OpenCode adapter ends the turn itself: it takes the accepted arguments as the final
answer, sends the process group SIGTERM through `turn.stop` without recording a cancel
intent, ignores whatever OpenCode prints while it dies except the accepting step's
`step_finish`, whose usage and cost still count for the turn, and reports a terminal exit 0.
On a turn whose HTTP MCP connection carries `?answer_tool=1&turn=<id>` and whose
supervisor announced `supports_answer_submit`, that acceptance reflects the durable
settlement rather than the mere receipt of the call: the toolbox POSTs the raw candidate
to the turn's answer endpoint and the tool answers from the supervisor's verified result —
the settled results (`committed`, `held`, `correction_requested`, `superseded`) succeed,
a conflict (a different candidate is already durably recorded) fails the call, and an
unrouted supervisor (without the flag) answers as it does today, succeeding at once with
the answer travelling on stdout. A supervisor that is not connected at all is not that
fallback: the endpoint answers 503 with `Retry-After` and the tool retries within a short
bound before it fails the call, so a later submit of the same candidate can settle it.
An OpenCode worker told "End the turn now." can keep calling the tool every few seconds
until the turn limit (the beta.3 self-test's opencode worker mia3 resubmitted at about
one call per 5 s to the 1h30m limit, exit 143), so waiting for OpenCode to stop is not
enough. Claude, Codex and Vibe need no such stop: their turns are never offered the
tool, so they cannot loop on it.
The tool instruction is gated by the probed CLI version: OpenCode 1.19.6 and
Pi 1.6.1 or newer receive it; older or unknown versions keep the original
free-text prompt. The tool is also listed only to those turns: the MCP catalog
leaves `submit_answer` out unless the endpoint carries `?answer_tool=1`, which the
OpenCode and Pi adapters add at a supported version. Claude, Codex and Vibe never
see it (no adapter of theirs reads the call, so it would be acknowledged and its
answer lost); a call to it on such a connection fails as an unknown tool. `aimebu doctor` and `aimebu doctor --machine` name an upgrade for a detected
older version. Pi receives the tool through its existing aimebu MCP entry and
`mcp__*` allowlist (also `aimebu_*` in Docker); no separate installation is
needed. The native provider extension loaded with `--extension` is unrelated
to this toolbox.
When a final answer is invalid and the
harness cannot be asked for a correction (no `no_action_mode`, as for Claude), the reply is held
and the agent gets a system note that wakes it: "Your previous reply was held: <error>" (a known parser field is named; answer content is never echoed). For OpenCode and Pi the note includes the exact schema, and asks for `submit_answer` exactly when that turn was offered the tool: the supervisor reports the fact on the turn's answer frame, from the same mode-and-version test its adapter applied (a launcher agent's turn included, and the server keeps the fact on the turn). An answer that carries no report — an older supervisor's — falls back to the machine's probed version of that harness, which knows nothing about a launcher's and keeps the schema without the tool line, as do an older or unprobed version; it is a nonempty repair prompt. A turn woken by such a note and held again gets no further note.
A message refused only for its target (a room in another project, a closed room, a room the agent is not in) never holds the whole reply: the other messages are delivered and the agent gets a note "Part of your previous reply was held: ..." with the held text and, for another project's room, the hint to use `dm_agent`. When the refusal is one a corrected answer cannot repair (a room the agent is not in, a closed room), the note ends with the line "If this looks wrong, or it blocks you and no tool can fix it, it may be an aimebu bug: tell the person in your home room what you called, the result and what you expected."
An unknown room remains a structural error and holds the whole answer. The
repair note names every unsent message by its zero-based index and target room
(a bounded list of at most 16 valid room IDs is listed too), and points out a
`room_` target whose suffix matches a known `usr_` or `agt_` ID. This keeps the existing atomic correction
path for structural errors: no valid message is published before the agent
corrects the batch, at the cost of delaying those valid messages.
A final answer may go into a private chat between agents of one project, or into the private chat the turn was woken in, whichever room woke the turn; a chat that includes an agent of another project takes a final answer from any turn through the delivery rules `dm_agent` itself applies: the answer path runs the same gate and caps through the helpers `DMAgentAsTool` also uses (the caller-class permission, the people-behind-the-turn reach rule `leadMayReach`, the fan-out cap `AgentDMNewChatsPerHour` and the per-chat turn cap `AgentDMTurnsPerHour`), so the two paths share one implementation. A non-member of the chat keeps the membership sentence below; the gate and the caps apply only to an active member. A refusal there states `dm_agent`'s own error (for example, that the chat used its agent turns for the hour, or that the people behind the turn may not reach the other project); a chat or room the agent is not in, "The agent is not a member of this room."; a room of another project, "This room is outside the agent's project." followed by the membership sentence. When every message of a held reply goes to other agents (a private chat with an agent, a mention of an agent, a reply to an agent's message, and no person addressed, no ask) the failure raises no Inbox card: the author gets a note "Your previous reply was held: a message to another agent was not delivered, ..." in the room it was woken in, with the reason and the full text, to send again with `dm_agent`. A reply held whole because every message was addressed to another room from a turn woken in a private chat with a person (the redirect gate's missing reference or lost person footing) also raises no card: the author gets the redirect note telling it to reply in this chat or ask the person to name an accessible room with #room, and the chat gets one neutral public system line saying the reply was held and nothing was posted there; neither copies the reply text, room title, or a raw reason, and a note that cannot be written (closed chat, missing/revoked seat, or a turn already woken by a held-reply note) still raises no card or loop. A message to a person, one that names an agent and a person, a mixed set of refusal classes, an ordinary target failure, an author that no longer exists, a room the note cannot be written in, or a turn already woken by such a note still raises the card.
`Turn.Wait()` returns exit code,
terminal-event evidence, and cancel intent separately. Exit code zero alone
does not mean the answer completed.
Each delivery context includes `you_are` (the current agent's ID, name, role,
harness, and model) and `team_roster` (those fields for up to 20 current agent
members of the turn's room). The recipient, leads, and agents who authored or
were mentioned in delivered notes come first. `team_roster_more` says `N more`
when members are omitted. A `#N` in a delivered note is a message number: the messages
it names (at most five, not ones the delivery already carries, code spans ignored) are
listed in the context as `referenced_messages` (`{no, available, room_id?, room?, from?,
body?, created_at?}`, the body cut to 1500 characters). Only rooms of the agent's own
project qualify (a private chat only for a member of it), plus a message of another
project that a person who can read it cited (`#N`) in a message of a room the agent is in:
it carries `project`, the source project's name, and the person's access is re-checked on
each read; anything else is `{no, available:false}` with nothing more, so another project's
uncited messages and unknown numbers look alike. The roster is read at dispatch time, so a later
turn reflects joins, leaves, and role changes. A recipient may be absent from
the roster after leaving a room but is still identified by `you_are` for a
recovery turn. The roster is a snapshot, not an access grant; room membership
is still checked when a candidate is committed.
A normal turn that runs in its room's worktree may carry
`worktree_base_drift`: the room's worktree is ready on the host machine and the
agent's checkout is that folder, so the line describes the folder the turn
builds in. `{line, newest_subjects}`, where `line` reads "your
worktree is N commits behind `<base>`" and `newest_subjects` holds the subjects
of the 5 newest of those commits (control and format characters removed, each
capped at 120 characters; untrusted text). It is present only when N reaches
`AIMEBU_BASE_DRIFT_MIN` (default 5; 0 turns it off) and is absent when there is
no drift or the base ref cannot be resolved. A turn whose checkout is not the
room's worktree carries nothing: a lead or a dispatcher works in the project's
main checkout, so a line about the room's worktree would describe a folder that
turn never builds in. The git lookup (`rev-list --count`,
then `log -5`, each with a 5 s limit) never runs inside the dispatch: the
dispatch reads a 30 s cache and a missing or stale entry starts a background
refresh, so a room's first dispatch carries nothing and a lookup that fails is
silent. Remote machines carry nothing.
A turn whose agent runs on a machine with saved quiet-hours schedules carries
`quiet_hours`: `{active, schedule, until, core_limit}`, evaluated from the
machine's saved schedules and zone (`internal/quiet`) at dispatch time.
`active` is true inside any window; `schedule` is the matching row in the
24-hour display form (the active row with the lowest core limit, e.g.
`Mon-Fri 09:00-18:00/4` or `22:00-09:00`); `until` is the end of the current
window as RFC 3339 in the machine's zone, empty when inactive; `core_limit`
is the lowest active limit, or 0 when inactive. A machine with no saved
schedules, or one whose every row is disabled (an empty day list disables a
row, the same rule the lock's serializer and the Machines editor follow),
carries nothing: the field appears only when a row is actually active. The
evaluation uses the machine's saved IANA zone; a machine that saves none
carries the field only when it is the host machine (whose zone the server
knows as its own local zone) — a remote machine without a saved zone gets no
field, because the server cannot know which zone its lock enforces in. A
dispatch evaluates the state at its own pinned instant — so a saved change
reaches the next turn without a supervisor restart, and the field follows
the same row rules `scripts/test-lock.sh` enforces (an empty day list is off
for both). One exception, documented for the owner in the Machines editor:
an explicit quiet-hours variable in the supervisor's launch environment
takes precedence in enforcement (the lock applies it) while the context
evaluates the saved setting — the server keeps the override in the
machine's connection state (`hello`'s `quiet_window_override` /
`quiet_zone_override` and their values) and the Machines page shows it, but
it does not reach the dispatch path; a machine run with such an override
gets a context that may disagree with its lock until the override is
removed. The prompts give every agent fixed quiet-hours guidance, even when
the field is absent: when `context.quiet_hours` is present, it describes the
active schedule, end time and core limit; the supervisor caps cores for
`run_command` jobs during that window. Agents keep working, do not pause for
the time of day, and run long commands through `run_command`. The guidance
does not assume the agent's project has a test lock.
The context's `role_body` and `knowledge` blocks are the same from turn to turn,
and the harness session keeps what an earlier turn delivered in its own
context, so a wake whose session already holds the current text carries a short
marker instead: `{"unchanged":true,"rev":"…"}`, where `rev` is the SHA-256 of
the exact delivered content. The full text goes out again on the first turn of
a harness session, after a context reset or a compaction, when the revision
changes, and whenever the delivery that carried it may not have reached the
harness (a turn whose dispatch was never confirmed, such as a lost turn): when
in doubt, the full text goes out. A delivery counts as seen once the turn
reports a usage event; an earlier activity event proves nothing about the
session's persistence, and neither does a background usage (the spend of a
result that is not the turn's answer, below). The marker is only sent to Claude:
its compaction events are reported and its session loss is detected, so its
session is provably still holding what an earlier turn delivered in full. OpenCode
native Linux reports compaction events too (including a synthetic event when a
step's measured context drops by at least 30%), but it cannot prove the session
still holds what was delivered, so it still receives the full text; every other
harness remains as before. For
Claude the role body additionally rides in the `--append-system-prompt`
argument of every turn (`role_body_system` in the context, stripped from the
turn JSON), so the system prompt and the warm process fingerprint stay stable.
The prompts tell the agent what the marker
means.
Mention ranking uses the original message body and the same addressing rules
as wake delivery. Mentions only in visual blocks or appendix pages do not
affect roster order.
On an exit without a final answer, both native and Docker adapters attach the
last 4 KiB of launcher stderr to the exit evidence. Agent, machine and session
keys and tokens (`aak_`, `amk_`, `as_`, `amp_`, `aui_`, `setup_`, `csrf_`), provider and host API keys (`sk-ant-…`, `sk-…`, `ghp_…`, `gho_…`, `ghs_…`, `github_pat_…`, `xox?-…`, `AKIA…`; the one list is `internal/secretpattern`, which the telemetry scrubber uses too), PEM private keys, bearer tokens,
`x-api-key` values, cookie and set-cookie headers and `api_key`/`*_key`/`token`/`*secret*`
assignments are redacted before the tail enters the supervisor journal, server
events, recovery inbox, or agent-card tooltip (and a command's stored tail and log reads are redacted again on the server; and before the per-agent output log is written). Every adapter also tees the
whole of the harness's stderr into `TurnSpec.StderrSink` when the supervisor
sets one (the per-agent output log, see
[the supervisor](supervisor.md#agent-output)); a sink that fails never stops
the stderr pipe from being read. Once the harness process has exited and been
reaped, what is still unread is drained bounded: a descendant that inherited a
pipe and still holds it open cannot hold the turn's `ProcessExit`. The adapters
own the harness's stdout and stderr pipes (adapter.OwnStreams), the stdout scan
runs beside the process wait (adapter.ScanStdout), and the stderr copy runs
beside the turn (adapter.CopyStderr) until adapter.DrainStderr — the stderr
drain — ends it, both bounded the same way once the process has been reaped:
their idle clock starts at the later of the stream's last progress and the
reap, so there is always a full grace (adapter.StdoutGrace, adapter.StderrGrace)
of post-reap drain before the first cut and a final line the harness wrote is
never lost; the wait is never cut while the stream still moves — a line waiting
in the pipe or in a handler, a copy still writing, keeps it going — but progress
may only extend the wait to an absolute cap measured from the reap
(adapter.StdoutMaxDrain, adapter.StderrMaxDrain), so a descendant that inherited
a pipe and keeps writing is cut there, and a handler that never returns outside
`Emit` — parked in a sink, a slow parse — cannot hold the scan past it either.
One wait is exempt on the stdout side: a handler inside `Emit`, queueing the turn's
own output into a full event channel, is the turn's progress, so the cap neither
bounds that handler's wait nor counts its time — the turn's own cancel does
(each adapter closes a per-turn cancel channel from its `Cancel`, its terminate
and kill paths, or the turn's context ending, and hands it to the scan's
`Finish`), and the time spent inside `Emit` is added back to the cap, so a
backlog a stalled consumer held up still gets the full cap to drain once the
consumer returns. A handler blocked on anything else — a sink, a slow parse —
keeps the cap. At
the cut the read end is closed, which ends the scan or the copy, the scan is
marked abandoned so later handler calls are dropped before they run, and the
call in hand gets a short moment to finish queueing what it holds; the adapter
then seals the scan (adapter.StdoutScan.Seal) right before it emits the exit
record, and from that moment every emission a still-running handler makes
through the gate (adapter.StdoutScan.Emit) is dropped, so the exit record stays
the last event the consumer sees whatever the handler does afterwards — not by
timing, but because an emission either completes wholly before the seal or is
dropped. The scan goroutine ends once that call returns, and the adapters wait
on that end (adapter.StdoutScan.Done) before they read anything a handler wrote
and close the channel its handlers emit into, so no adapter reads state an
abandoned handler could still write, and the close never races the last blocked
send; the read ends are closed on
the scan's own end and after the stderr copy just as on a cut, so a finished
turn never leaks the descriptor.

Three limits are part of this contract. First, closing a turn requires an active
consumer: the supervisor drains the events channel until it closes, and the
helper bounds only what it owns — the scan and the drains — while the exit
record's own send, like any event's, blocks on a channel nobody drains, and a
handler waited for inside `Emit` is bounded by the turn's cancel, not by the
cap — but only once that emission is stuck, past `stuckEmitDelay` inside `Emit`:
the cancel cuts a handler parked in a full event channel. The threshold is a
25 ms wall-clock heuristic: a passing emission normally takes microseconds, so a
cancel that lands on an ordinary drain — a cancel after the process has ended,
the no-op the conformance contract requires — ends nothing; but when a cancel is
already closed and the consumer stalls past the threshold inside an emission — a
scheduler or consumer pause under load — the cut fires on an emission that would
have passed, and it can drop the unread tail, the final answer included. Second,
the cap is the intended trade-off: a stream's unread tail is lost, so output
written but not handled within the cap is dropped — a final answer behind a
stalled consumer is not: a handler queueing it is inside `Emit` and waited for,
so only a stalled sink, a handler blocked outside `Emit`, or the turn's own
cancel — cutting a stuck emission — can still cost a turn its answer. That cap
bounds `Finish` alone: after
it returns, the adapters still wait on the scan's own end (`Done`) before they
classify anything and close the events channel, and a handler that never returns
outside `Emit` holds that wait — and so the turn's end — past any cap, until the
handler returns or the process holding it dies; the supervisor's timeout reaches
it only through a `Cancel` that closes the turn's cancel channel, which bounds a
handler stuck inside `Emit` but not one parked elsewhere — and the `Finish` wait
that bounds a handler inside `Emit` is not the later `Done` wait, which still
lasts until the consumer drains the channel and the last handler returns. Third, a stderr sink blocked in Write cannot
be interrupted by closing the read end, so a drain may outlive its cap while its
sink is stuck in Write; the production sink is a local file append, which does
not block.
Every adapter also writes the turn's conversation to `TurnSpec.ConversationSink`
when the supervisor sets one (the per-agent conversation log, see
[the supervisor](supervisor.md#conversation-log)): the model's text and
reasoning, each tool call with its input, each tool result and each error, from
the event stream it already parses, never from the harness's transcript files.
An adapter writes through `adapter.ConversationFor(spec)`, whose methods are
safe when there is no sink, and which masks secrets and bounds every record
before the sink sees it. An event the adapter does not know or cannot read is
written with `Event` or `Unreadable` (its type, none of its content), never
dropped silently. `adaptertest.RunConversation` is the contract: a
recorded stream gives the expected records, its key and bearer token reach none
of them, and its long tool result is cut. `adaptertest.RunUnknownEvents` is its
other half: a stream with unknown and mis-shaped events runs to its end and
leaves an `event` record for each.
Normal turns carry `AgentTools` (`adapter.AgentToolsAccess`): the server address, the agent's own id and `aak_` key, the path of the `aimebu`
executable and the rest of the bridge's environment (telemetry). It is built per turn from the supervisor's memory, never journaled (`json:"-"`) and
never written to a file, and it holds no other agent's key. An adapter gives the key to the harness through the harness's **environment**
(`AIMEBU_AGENT_KEY`), never through its argument list (`ps` shows that to every local user): Claude gets an inline stdio MCP entry whose key is
`${AIMEBU_AGENT_KEY}`, Codex's private config names the variable (`env_vars`), Pi's header is `Bearer ${AIMEBU_AGENT_KEY}`, and the Docker variants build
their HTTP endpoint from the same access and forward the variable by name (`HARNESS_DOCKER_FORWARD_ENV`). `adapter.BridgeEntry`, `NativeMCP` and
`DockerMCPAt` validate the access (the agent id must match the turn's) and build those entries. No key-bearing file is written in the checkout:
agents homed in the same task room share a checkout, and a co-tenant Docker agent running as the same container user could read another agent's
bearer and act as it. A key in a process's environment is still readable by a same-user process that can read its environment (see
[the supervisor](supervisor.md)). Correction and diagnostic turns have no access; no messaging tools are given to them.
A key works only for what it was issued for: the server records the machine and generation a key was
issued for (migration 172) and the toolbox refuses a key whose agent has since changed generation or
machine, with the same unauthorized answer any bad credential gets; a new key arrives with the spawn
of the new generation (a reactivation's replacement comes through the same pre-delivery grant a
fresh instance gets), and keys issued before the binding existed keep working until they are
replaced. A pause or resume raises no generation and keeps the key.

The in-process `Fake` consumes a script keyed by turn ID. Scripts can emit
events, append a file or run an effect hook, wait on a gate, hang until
cancelled, exit with or without terminal evidence, or crash. An effect
followed by a crash before its activity event models the recovery gate case:
the effect happened, but the observer has no event proving it. The fake
assigns deterministic source IDs from the turn ID and event order when a
script does not specify one. A default script can cover turn IDs allocated by
the dispatcher during tests. It preserves malformed final-answer bytes.
The CLI enables the fake's default echo for local demos. Test scripts take
priority over the echo.

`adapter/adaptertest.Run` checks event order and unique IDs, cancellation
(including a repeated cancel, a cancel after the process has exited, and a cancel
in the gap between the process being reaped and the exit being reported, which
must all be no-ops that record no cancel intent — the cancel channel is still
closed by a reap-window `Cancel`, but the closed channel bounds only a handler
stuck inside `Emit`: an ordinary drain that does not stall past the threshold is
left alone, one that does is cut with its unread tail (the threshold is a 25 ms
wall-clock heuristic, so a consumer pause under load can cost a drain its tail,
the final answer included). The same paragraph checks zero exit without
terminal evidence and crash after an unreported effect. Every adapter signals its process group through
`adapter.SignalGroup` and records the reap with `adapter.Reaper`: a reaped process
is never signalled, and a group that is already gone (Linux answers `ESRCH`, macOS
may answer `EPERM`) is success once the process has been reaped, while a
permission error on a live process is still returned.
The native adapter fixtures run the same scenarios. Each adapter lists
its detected tool versions and environments through `Catalog`; the
supervisor derives its `hello` capability reports from that list. `Registry`
stores capabilities by exact tool, version, and environment; an upgraded version
or different environment starts unverified. The fake advertises all flags
except `readonly_verified`, which tests may explicitly enable. The supervisor
journals deliveries and answers before
sending them to the server. Its `hello` reports verified capabilities for an
exact tool, version, and environment; a missing or unmatched report grants no
capability.

## Claude Code native adapter

The native Claude Code adapter starts one `claude -p --output-format
stream-json` process for each wake. When the agent has a reasoning effort
preference the launch adds `--effort <level>` (a level outside the static
Claude list is refused before the process starts), and the argument is part
of the warm fingerprint, so a changed preference ends the warm process.
When a delivery carries a native session
handle and the started flag, it passes that exact value with `--resume`; a
handle without the started flag (the first turn) goes out as `--session-id`. A turn
with the fork flag (the first turn of an agent working on a copy of an existing
Claude Code session, see [claude-sessions](claude-sessions.md#working-on-a-copy-fork))
resumes the original with `--resume <id> --fork-session`, and reports the first
session id that differs from the original as the turn's `native_session_started`
(the copy's id); later turns resume that id. Whether a turn resumes is not left to the started flag alone: before
launching, the adapter looks for `<id>.jsonl` under `projects/` in the
`CLAUDE_CONFIG_DIR` (else `~/.claude`) that launch will use (one stat of the
folder Claude would name for the working directory, then one glob of the project
folders). A started turn whose transcript is not there (the quota switcher moved
the agent to another config dir, or the first turn died before Claude wrote
one) starts fresh with `--session-id` and the same id, since nothing there can
collide; a first turn whose transcript already exists resumes it rather than
collide. Each change is logged in one line (no secrets), for example
`claude: session <id> has no transcript in this launch's config dir; starting it fresh with the same id instead of --resume`,
`claude: session <id> already has a transcript in this launch's config dir; resuming it instead of --session-id`, or, when the read fails with
anything but "not found", `claude: could not check the transcript of session <id> (<error>); keeping started=<flag>`. The id never changes, so
the server's record stays right. The directory is the host's: for a Docker
launcher that shares the host's Claude home (`claude_home_shared`) it is the
host's own config dir; for one whose `CLAUDE_CONFIG_DIR` reference points at a
path inside its container, the supervisor's launcher path maps translate that
path back (longest container prefix) to the host path. When no host path can be
named (the Docker variant without a launcher, a launcher that neither shares the
home nor maps the dir, an empty reference) the flag decides, and one line says
why: `claude: not checking the transcript of session <id>: <reason>; keeping
started=<flag>`. A read error and a fork also keep the flag's behaviour (an error is logged).
It never uses ambiguous
continue-last-session flags.

**Session-env guard (E2BIG).** Claude keeps each session's shell environment in
`<config dir>/session-env/<session id>/*.sh` and sources those files into every shell it
starts. They can grow until a shell's command line outgrows the OS limit on one argument
and the session can start no shell
(`Could not start /bin/zsh: ... exceed the OS exec argument limit (E2BIG)`). Before it
launches a turn that continues a session (native, and the Docker variant, which uses the
host's own config dir), the adapter looks at that session's `*.sh` files. A file of 64 KB or
less is never touched. A larger file whose every non-empty line is exactly one assignment, `export NAME=value`
or `NAME=value`, is rewritten so each name appears once, with its last value, in the order of the last occurrences: sourcing the
result gives the same environment as the original. A value is plain characters, single-quoted strings and double-quoted strings
without `$`, backtick or backslash; unquoted whitespace and shell operators (`; & | ( ) < > { } # \`) make the line a command, a
list or several bindings, and so the whole file not plain. A value whose unquoted part holds an expanding tilde (`~`, `~/`, `~+`,
`~-`) is plain only while the variable it expands against (`HOME`, `PWD`, `OLDPWD`) is assigned once in the file: with the base
reassigned, the rewrite would make the value expand against a different home than the original gave it, so such a file is left as it is.
The rewrite follows a symlink at the path and writes the file it resolves to,
leaving the link in place; it is a temporary file plus a rename that keeps the
file's existing mode (a new file gets 0600), and the renamed file is published
only while it still matches the contents the rewrite was built from: a file
that changed is re-read and the rewrite is rebuilt from the fresh contents —
up to three attempts — so a line Claude appends mid-rewrite is kept (a name it
duplicates is deduped by the last value) rather than lost, and a file that
keeps changing is left as it is. Any other file over 64 KB is left as it is:
one log line, and the agent's conversation log and activity get one notice naming the file
and its size. When a tool result reports E2BIG, they carry one notice per session naming the
cause and saying that restarting the agent applies the fix.

Troubleshooting: a Claude agent whose every shell command fails with E2BIG has an
oversized session-env file; restart the agent (the shrink runs at its next launch). A notice that names a file aimebu would not rewrite means removing that file by hand first.

The input prompt is one JSON object containing
the turn ID, notes, context, and allowed tools.
The Claude schema spells out `ask:{kind,text,options,free_text}` for inbox
questions. Its prompt tells a lead to continue after `create_room` and target
the returned room ID; `context.rooms` is only the turn-start snapshot. The
server still verifies current membership before committing any message.
Claude and Codex final-answer schemas also expose `needs_attention`,
`proposed_answers`, `open_questions`, `visual_plan` blocks, and
`appendix_pages`. A delivered note appends the appendix text within a 16 KiB cap; when the
cap cuts it, the note names `message_get #N`, which returns all pages (`room_history` and
`referenced_messages` show only `appendix_page_count`). Their strict native schemas list every object property in
`required`; optional message fields such as `force` use a nullable type and
the server treats `null` as unset. A block's `data` is a JSON-encoded object
string in those native schemas; Pi may send an object directly. The server accepts either,
stores the raw block, and warns when its shape does not match a known renderer.
Every prompt's output contract (`prompt.HumanResponse`, not an overridable sentence) says that a question the agent needs a person to answer, or an
approval it needs from them, always goes in `ask` (kind `question` or `approval`, with 2-8 concrete options when choices are known), never only in the body or in
`proposed_answers`; `proposed_answers` and `open_questions` are for a human response that does not block the agent. The live eval's
scenarios s07 and s08 measure it (`docs/eval.md`).
For an Inbox `ask`, the native prompts show `needs_attention:false`,
`proposed_answers:null`, and `open_questions:null` in the same message.
An agent's reply to another agent's message wakes that agent, but only up to four
times in a room with no human message between them (then it keeps the thread and
wakes nobody); replies to humans still target them. The native
prompts state this rule and direct agents to avoid
acknowledgement-only turns and to publish a completed lead summary promptly.
They also carry the etiquette toward people (the `human_reply` sentence): don't narrate;
message a person only for a decision, an answer, an approval, or a result they asked for;
batch questions into one numbered message; give commands for a person ready to paste into
their shell; acknowledge with a reaction (👍 seen, ✅ done)
instead of a text ack; and when a person addresses the agent directly (a mention, a reply to
its message, a DM), always respond, with an answer if there is anything to say and otherwise
a reaction, never with no sign at all. Each adapter's acknowledgement instruction names its
callable `react` tool; Codex and Pi choose the name for the turn's native or Docker variant.
Every prompt asks the agent to set `reply_to` when its message answers a
delivered one (a reply joins that message's conversation; there is no separate thread link), and
explains the note's `why`, `in_reply_to` and `conversation`. A `reply_to`
target must come from a delivered note or be verified with `message_get`; the
agent uses null when it has no verified message to answer. An agent that
answers a human with an empty `messages` list is following a stored rule, not failing; the
turn commits normally. Every prompt also says (a fixed sentence, not an override slot) that
harness background jobs (a background shell command, a Monitor or another watcher) do not wake
the agent and die with its process when the turn ends, that a long command belongs in the aimebu
`run_command` tool, which wakes the agent with its exit code, that any command
that may wait in a queue or take longer than a few minutes (tests, builds,
gates) goes through `run_command` instead of being waited out inside a turn,
and that a turn must not end with
an empty `messages` array while work or a report is still owed: an addressed turn that ends
without a message is announced in the room and wakes whoever addressed the agent (the
silent-turn notice, docs/contract.md §3.3). A running `run_command` job alone
does not call for a waiting message: its completion wakes the agent, so an
otherwise idle turn returns an empty `messages` array.
After spawning, they direct the lead to use a live mention in the assignment;
a name in code formatting does not wake the new agent.
On a failed Claude `result`, the adapter keeps a bounded, redacted copy of
the event in process-exit evidence. This lets the server identify a provider
limit and any reported reset time even when stderr is empty.
Claude, Codex, Pi, OpenCode, and Vibe prompts tell the agent to honor `retry_notice` on a
requeued note (an attempt interrupted by a provider limit or a lost session)
by checking the state before repeating actions.
The five native prompts (Claude Code, Codex, Pi, OpenCode, Vibe) are built by `internal/adapter/prompt` from sentences they
share plus each adapter's own deltas (where the turn JSON comes from, the role
line, how to fetch attachments, the output contract, the acknowledgement rule,
and the closing line); each adapter's golden tests pin the exact bytes, so a
wording change shows up as a golden diff. The six shared sentences can be
overridden (Settings → Agents → Prompts): a turn whose context carries
`prompt_overrides` builds its prompt with them, and every other part, the
output contract included, stays as shipped. The overrides reach the agent only
through that instruction text: every adapter forwards the context to the agent
without `prompt_overrides` (`prompt.WithoutOverrides`), so the agent never reads
them twice. A turn without overrides uses the shipped bytes, so the goldens are
unchanged.
Input attachments on notes carry an ID, safe display name, MIME type, size,
and digest. Claude Code, Codex, native Pi, OpenCode and Vibe fetch content
through the room-scoped `attachment_get` MCP tool. It returns a PNG, JPEG, GIF
or WebP image and UTF-8 text up to 64 KB inline. Anything else up to 10 MB
(`agenttools.MaxAttachmentBytes`, the upload limit; a bigger one is refused
with a message saying so) is saved as a file where the tool can reach the
agent's workspace, and `save: true` saves an inline image or text too. Where
the tool runs decides that:

An agent stages a file it produced with `attachment_put{room_id,path}`. The
returned ID belongs to that agent and room and can go in its final answer's
`attachments`. A relative path starts at its checkout or worktree root, and
the resolved path must remain inside that root. The upload is limited to 10 MB
and shares the person's type checks. The native
stdio bridge reads the file directly. The HTTP MCP endpoint sends an
`attachment_put` frame to the supervisor for the active turn; the supervisor
maps a Docker path from the container's checkout to its host mount, reads the
confined file, and uploads it using the agent's key.

- Native Claude Code and native Codex start the `aimebu agent-tools` stdio
  bridge on the supervisor's machine, next to the checkout. The adapter puts
  the workspace in the bridge entry (`AIMEBU_AGENT_WORKDIR`: Claude's launch
  folder, else the checkout), and the bridge writes
  `<workspace>/.aimebu/attachments/<attachment_id>/<name>`, mode 0600 under
  folders it creates 0700, and answers with
  `{"saved":true,"path","mime","size"}` (the absolute path, which the agent
  sees as is). The name is the stored display name reduced to one safe file
  name: the last path element, no control or format characters, no leading
  dots, valid UTF-8, at most 200 bytes with a short extension kept, and
  `attachment` when nothing is left. `.aimebu/` gets its `*` `.gitignore`
  (`runtimeignore.Ensure`), so a saved file can never be staged. A folder on the
  way that is a link, or a path that resolves outside the workspace, is
  refused and nothing is written. The file is written under a temporary name
  and renamed into place; asking again replaces it. Nothing is extracted or
  run: the agent opens the file with its own tools.
- Docker variants (Claude, Codex, OpenCode, Vibe) and native Pi, OpenCode and
  Vibe reach the HTTP MCP endpoint, which runs the same tool inside the
  server. The server may be on another machine and does not know the agent's
  checkout, so it asks the agent's supervisor (`POST
  /api/agent/attachments/{id}/save`, then the `attachment_save` frame; see
  [the supervisor guide](supervisor.md)); the server reads only the type and
  size (a HEAD) and downloads the bytes itself only for a file that may come
  back inline, so the file is downloaded once. The supervisor writes the file into
  the turn's checkout with the same helper and the same rules, except that the
  folders under `.aimebu/attachments` and the file take the checkout's owner
  and its read access for group and others (never write, never more than the
  checkout), and `.aimebu/` gains only the checkout's search bits, so a
  container user other than the supervisor's can read it. The answer
  carries the path the agent sees: for a Docker launcher, the host path mapped
  through its path map (a mirrored checkout keeps the host path). A supervisor
  from before the frame, or a machine that is offline, gets the file answered
  with its type, its size and the reason it could not be saved.
- Pi Docker reaches the same HTTP MCP endpoint as the other Docker harnesses
  (below), and its prompt also receives a turn-scoped HTTP bearer
  and reachable URL for on-demand download to its own temporary directory. The
  bearer is omitted from the supervisor journal and stops working when the
  turn ends.

Its parser retains the result event's `result` string byte-for-byte as the
final candidate (the last result that answers the turn; see "Which result is the
turn's" under warm mode for the results the CLI's own queries produce). Assistant, tool-progress, system, user, and rate-limit
records become activity; server tool blocks (`server_tool_use` starts and
`*_tool_result` results) count as tool activity like local `tool_use` and
`tool_result` pairs, so an error result after only server tool work is not a
definite failure; usage and context/cost fields are forwarded when
reported. Claude context use adds input, cache-read, and cache-creation tokens
from a reported result; its model costs are summed and flagged `cost_cumulative` (a resumed session's
result reports the whole session's spend, so the store subtracts the session's
previous total to get the turn's own cost), and a context window is
used only when all reported models agree. `system/compact_boundary` becomes a
compaction event. Fields Claude does not emit remain unknown. Cancellation
kills the per-wake process and
records cancel intent independently of its exit code. A stdout line longer
than the parser's 8 MiB limit stops parsing; the adapter then kills the
process group, as the Codex, Pi, OpenCode, and Vibe adapters do, and reports a
non-terminal exit instead of waiting on a child blocked on its unread pipe.

Normal Claude turns register a `SessionStart` hook for the `compact` source in
session-only `--settings`. The hook calls the agent's own `reorientation` MCP
tool after Claude compacts; the server supplies a fresh, bounded block with
identity, open room IDs and titles, the lead's handbook Current state and Open
backlog, ten recent messages each from the joined home and routing rooms,
open `run_command` jobs, and unanswered asks to people. Room content is
recorded as a turn read before the hook receives it. The hook does not alter
the person's Claude settings or home. Claude's MCP tool hooks are available
after a compaction, even though they are unavailable at initial session start.
The shared harness prompt tells agents to preserve IDs verbatim and list
pending sends and owed replies when compaction occurs. Codex also receives
that text as its `compact_prompt` in its private runtime config or a Docker
launch override. Codex currently has no
verified post-compaction context-injection hook in its CLI integration. Its
app-server reports `thread/compacted`; after that event, the next turn carries
the fresh re-orientation block. The same next-turn fallback applies to any
other harness that reports a compaction without an injection hook. The gap is
the interval between compaction and that next turn.

The catalog probes `claude --version` at supervisor startup and advertises it
only when the executable is available. CLI version is discovery data, not a
model choice: the server's spawn catalog separately bounds Claude models to
the list the owner sets on the harness in Settings → Agents → Harnesses & models (nothing is seeded; Auto-detect offers the current models). Normal turns receive the aimebu MCP entry
inline through `--mcp-config` and are not strict: the person's own MCP servers and connectors
(user, project and local scope, claude.ai) stay available to the agent, as in their
terminal. The toolbox entry is named `aimebu-agent` (its tools are
`mcp__aimebu-agent__<tool>`), not `aimebu`: Claude applies a project's
`disabledMcpServers` by name to every source, an inline `--mcp-config` entry
included, so a person who switched off a v1 bus called `aimebu` in a project
would otherwise switch off the toolbox of every agent working there. A Docker
agent runs in the host's spelling of the checkout with the host's mounted
Claude home, so it inherits that project state too. A v1 bus named `aimebu`,
of any scope, is instead hidden with `--disallowedTools mcp__aimebu` (a deny
rule holds under `bypassPermissions`), so it never reaches a v2 agent. The same deny list
holds `Monitor`, and every turn runs with `CLAUDE_CODE_DISABLE_BACKGROUND_TASKS=1` (in Docker
the variable is added to `HARNESS_DOCKER_FORWARD_ENV`, next to the agent key): a harness-native
background job does not wake the agent and dies with the process, so a worker that started one
and ended its turn waited for a wake that never came. The switch drops `run_in_background` from
the Bash and Agent tools and stops a long command from being moved to the background on its own;
it was checked in the Claude Code 2.1.329 bundle, where it feeds the check that hides
`run_in_background` from the tool description and runs such a command in the foreground.
`AIMEBU_LIVE_CC_MCP=1 go test ./internal/adapter/claude` runs the real
`claude` (on `PATH`, no login needed) through the Docker entry against a fake
toolbox, with a user-scope v1 `aimebu` server enabled and then disabled in the
project, and checks that `mcp__aimebu-agent__react` is listed and the v1 tools are not.
**CLI version table.** `internal/adapter/claude/versions.go` is one table (`cliFeatures`) of the
version-dependent flags, environment variables, stream events and control requests the adapter
uses, each with the first Claude Code release whose changelog says it was added:
`--replay-user-messages` 1.0.86, `--max-budget-usd` 2.0.28, `CLAUDE_CODE_DISABLE_BACKGROUND_TASKS`
2.1.4. Everything else the adapter passes or reads has no such changelog entry and is baseline,
passed to every version (the list is in the table's comment); the adapter sends no control
requests. The supervisor puts the version it probed for the turn's harness (the launcher's, for an
agent on a launcher) in `TurnSpec.HarnessVersion`, and the launch passes only what that version
supports: an older CLI gets no background-tasks variable, a CLI without `--replay-user-messages`
runs every turn cold (`ErrNoWarm`: a live turn needs the repeat of its input), and a budget set for
a CLI without `--max-budget-usd` refuses the turn rather than run it uncapped. An unknown or
unreadable version gets everything, so a launch is what it was before the table; so does the
pinned CLI (2.1.330). A new capability is one row in the table and one `supports` check where the
launch builds its arguments.
Diagnostic turns pass `--strict-mcp-config` with the narrow read-only tool flags. Its capability report advertises schema, compaction,
context-window, cost, and confirmed-cancel support; it does not claim
verified no-action or read-only modes. The normal test suite uses a scripted
`claude` binary.
Set `AIMEBU_LIVE_CC=1` to opt into the separately gated live canary.

### Warm mode (adapter side)

The Claude and Codex adapters implement `adapter.WarmAdapter`. Claude: it can keep one `claude -p
--input-format stream-json --output-format stream-json` process up between turns, so a
turn that follows another soon after is written to the live process instead of starting
a process and resuming the session. The supervisor decides when a process starts and
ends; the adapter feeds the turns. Both use the same warm window (`Keep agents warm
(minutes)`; 0 turns warm off for every agent).

- `WarmFingerprint(spec)` hashes everything a warm process is started with (command,
  arguments, environment with the agent key only as a hash, directory) and leaves out which
  session is continued and the turn itself. A correction, a diagnostic or a fork returns
  `ErrNoWarm` and runs one process per turn as before.
- `deliver` carries `tool_catalog_rev`, the revision of the toolbox's tool catalogue (`agenttools.CatalogRevision`), to a supervisor
  that advertised `supports_tool_catalog_rev`. The revision includes the connection's role because `submit_answer`'s schema differs
  for a dispatcher and a worker. A harness reads `tools/list` once, at launch, so a warm process started before an
  aimebu-server upgrade or a role change keeps the old tool schemas while the role text (rebuilt every turn) already names the new ones. The
  supervisor stores the revision in the warm entry and, when a turn arrives with another one (or a process started under none
  meets one), ends the process at the turn boundary like a fingerprint change; the turn starts a new warm process resuming the
  same session, which lists the tools again. An adapter that starts a process per turn needs nothing, and an older server sends
  no revision, so nothing changes under it.
- `StartWarm(ctx, spec)` starts the process with `--replay-user-messages` too;
  `WarmSession.Run(spec)` writes one stream-json user message (the same JSON a one-turn
  process reads on standard input). The returned `Turn` ends at that turn's own `result`
  event: a successful result with an answer is a terminal exit with code 0 and the process
  stays up. Any other ending (an error result, a crash, a cancel, input the CLI refuses)
  ends the process too, and the turn's exit is the process's own. After an error result
  or a result without an answer the process is given two seconds to end and is then killed:
  the CLI does not always end on its own (with CLI 2.1.330 an `is_error` result for an API
  refusal was followed by `idle`, and the process stayed up until its input was closed), so
  the kill is what ends it. A live session takes one
  turn at a time (`ErrWarmBusy`). An error result that names a rejected or expired login
  (`Failed to authenticate: OAuth token revoked`, `OAuth access token has expired`) ends
  the turn the same way; the supervisor, not the adapter, decides what becomes of it: it
  re-delivers the turn once on the same session when a newer login reached the credentials
  file the process reads (see `docs/supervisor.md`, the login bullet), so the warm
  fingerprint's login stamp and the session handle are all the adapter is asked about
  again.
- **Which container.** With `TurnSpec.LauncherReportsContainer` (the launcher has
  `turn_activity`), a warm Claude or Codex process in a container is started with
  `HARNESS_DOCKER_REPORT_EXEC_ID=1`, outside the fingerprint, and its session is an
  `adapter.ContainerSession`: `Container()` returns the ID of the container the launcher
  named before its `docker exec` (never a name), and says when a launcher that was asked
  ended without naming one, which means it started nothing in a container. The supervisor
  uses both to confirm an end the launcher did not (see `docs/supervisor.md`, Containers).
  Sometimes a cold launch is not a warm one: every adapter also asks a
  `turn_activity`-capable Docker launcher for `HARNESS_DOCKER_REPORT_EXEC_ID=1`
  on a cold turn and filters the exec ID line out of stderr; `Container()` then
  reports the same ID and a launcher that was asked and ended without the line
  fails `Start` with `adapter.ErrLauncherNeverStarted` immediately (never a
  live-looking turn), carrying the launcher's sanitized stderr. The supervisor
  maps that failure to `docker_harness_not_started`; when the stderr says the
  harness container is being removed or does not exist, the failure is instead
  the transient container replacement retried under the container-restart
  window (see `docs/supervisor.md`, A container that is being replaced). A cold
  turn whose process emits no first event within the supervisor's
  `AIMEBU_TURN_FIRST_EVENT` deadline is ended: a containerized turn whose
  launcher advertises `stop_on_signal` is told to terminate with a grace,
  otherwise it is killed, and its container end must be confirmed before a
  retry or a `ProcessAlive=false` report; a confirmed end reports a
  `launcher_deadline` start failure, and an unconfirmed container end fails
  with the process reported alive and no second harness started.
  On close, the adapter sends TERM to the launcher PID after the input grace,
  allowing its Docker client to finish while the launcher verifies the session
  end. It waits up to twenty-five seconds for a legacy launcher's retries before the
  last-resort process-group KILL. When `session_end_report` is advertised, it sets
  `HARNESS_DOCKER_SESSION_END_FD=3` and `HARNESS_DOCKER_STOP_GRACE=2` on the
  launcher, passes a private pipe as fd 3, and accepts a matching
  `HARNESS_DOCKER_SESSION_END=<exec ID> <how>` line from that pipe only
  (`exited`, `stopped`, `killed`, `cancelled`) after the pipe reaches EOF.
  The same text on stderr proves nothing. It uses a fifteen-second TERM
  backstop. Missing, mismatched and unknown reports leave the end unconfirmed.
  A zero launcher exit after synchronous EOF
  cleanup remains confirmation even if TERM arrived during that cleanup;
  exit 143 confirms the launcher's TERM path. Other outcomes remain unknown.
- **Prompt acknowledgement.** The turn's `PromptAck()` reports zero (required) until the CLI
  first repeats this turn's input line, and then the time it did; a cold turn reports not
  required. The supervisor's `AIMEBU_TURN_ACK` deadline bounds silence before that signal
  (output the turn watch sees, raw stdout included, pushes it forward) and kills a warm
  process that accepted the prompt bytes but stayed silent without reading them (see
  `docs/supervisor.md`).
  Codex does not need that watchdog: `WarmSession.Run` waits for the `turn/start` JSON-RPC
  answer (60 seconds) and a failure ends the process and falls back cold.
- **Which result is the turn's.** Claude Code runs queries of its own in the session: when
  a background task (a `run_in_background` command) ends, or a resumed session finds one
  that outlived its previous process (a deploy, the warm window's end), it reports it in a
  query that ends with its own `result`, marked `origin.kind: "task-notification"`. On a
  resume that happens before the CLI reads the turn's input (an empty result, no usage, no
  assistant event; taken as the answer, it was an `invalid_answer: EOF`), and a task that
  ends while the process is idle can run a full query (assistant events, a non-empty
  result) just before it. So a live turn accepts a result only after the CLI has repeated
  its input (the replayed user message whose text begins with `{"turn_id":"<this turn>"`).
  On either path, a result with `origin.kind` `task-notification`, or an empty one that
  spent nothing and followed no assistant event, is not an answer either (a result after
  the repeat with any other origin is not known to mean anything, so it is accepted and
  its origin journaled). Such a result is ignored: it does not end the turn or start the
  kill that follows a result without an answer. What its query spent is still reported,
  as a usage event of its own (its tokens, and the session's running cost, which the
  store turns into that query's cost as for any result), marked `background`: it can
  come before the CLI has read the turn's input, so it does not confirm the turn's
  context delivery. So is the partial spend of a turn that ends (killed, cancelled,
  crashed) before the CLI repeated its input: those API responses belong to the CLI's own
  query. One that reports no spend at all gets no usage event. An error result always counts (it ends the process, by the kill above if the CLI stays up, and what it says, a provider
  limit or a failed sign-in, is the session's). Recorded with CLI 2.1.329 against a local
  stand-in for the API: `internal/adapter/claude/testdata/stream`.
- **What the journal keeps.** Every `result` is summarized in an event's `detail`
  (journal only; it is not in the frame sent to the server): `subtype`, `is_error`,
  `num_turns`, the length of `result`, whether `structured_output` is present,
  `session_id`, `origin`, and the count of assistant events before it. An answering
  result's summary is on its usage event, and so is an ignored one's (with why it was
  ignored); an ignored result that spent nothing gets an activity event `result` instead. Output a live process writes while no turn runs is not dropped
  silently: its event types (up to 32) and the first three lines (300 bytes each,
  redacted) are journaled with the next turn, as a `between_turns` activity event. A
  successful `task-notification` result among that output (the agent's answer to a
  background job that ended while it was idle, such as a handoff it wrote then) reaches
  nobody, so the adapter also calls the spec's `OnBackgroundResult`, once per such result:
  the supervisor sends `background_job_ended` and the server gives the agent a real turn
  with the note "a background job of yours ended; check and report" (at most one per turn;
  see docs/contract.md §6).
- **Not the idle event (read this before trying it again).** With
  `CLAUDE_CODE_EMIT_SESSION_STATE_EVENTS=1` the CLI writes
  `{"type":"system","subtype":"session_state_changed","state":"running"|"idle"}` (`running` before
  each query's init). It was checked with CLI 2.1.330: a warm process started with the adapter's
  stream-json flags, an isolated `HOME` and `CLAUDE_CONFIG_DIR`, a placeholder API key and
  `ANTHROPIC_BASE_URL` pointing at a local stand-in for the Messages API (no credentials, no paid
  calls), whose model answers by calling `StructuredOutput`, a background `Bash` command, or with
  a 400. It is not used as the end of a warm turn, because the state is the session's, not the
  turn's:
  1. `idle` follows the turn's `result` by a millisecond or two (an `is_error` result too), so it
     ends nothing sooner than the result does.
  2. When a background task ends during a turn, there is no `idle` after the turn's result: the
     CLI stays `running` into its own query about the task and says `idle` only after that
     query's result (5.6 s later with the stand-in, a full model query in real use). A task that
     ends while the process is idle gets its own `running` … result … `idle` between turns.
  3. When the turn's input arrives while such a query of the CLI's runs, there is no `idle`
     between that query's result and the turn's: `idle` comes only after the turn's result.

  Ending a turn at `idle` would hold the turn open for the CLI's own query (2) and pull that
  query's answer into the turn, where the background-result wake (`OnBackgroundResult`) does not
  see it. The turn keeps ending at its own result, as above.
- Measured with a real run (haiku, CLI 2.1.318): `--json-schema` gives `structured_output`
  on every result of a multi-turn stream; `total_cost_usd` stays cumulative per session (the
  existing delta logic applies); an interrupt and a malformed input line each make the CLI
  exit 1, which is why any abnormal event means the process is gone; one idle process is
  about 240 MB resident.

Codex warm mode uses `codex app-server` over newline JSON-RPC. It initializes
against the private `CODEX_HOME`, resumes the journaled thread or starts one,
and sends the same turn text and output schema through `turn/start`. A completed
turn with a final answer keeps the process; an error, missing answer, crash, or
handshake/resume failure ends it and the supervisor falls back to `codex exec`.
The adapter declines app-server approval requests and never asks it to refresh
credentials. Docker app-server has no `--ignore-user-config` flag: the adapter
disables host MCP servers the cold Docker path would omit, and falls back cold
when a server name or config cannot be overridden safely. The warm process
gets the toolbox the same way a cold turn does: its launcher environment
carries the agent's key and, set after every owner reference, the
`HARNESS_DOCKER_FORWARD_ENV` list that names it (an owner's own list merges
into the one entry), so the container's `bearer_token_env_var` finds the key
and Codex starts the aimebu MCP server.
`model` and
`mcp_servers` are handled separately; `projects` (trust), `notice`, `tui`,
`history`, `file_opener`, and `desktop` are allowed. Both credential-store
keys (`cli_auth_credentials_store`, `mcp_oauth_credentials_store`) are allowed
only when set to `file`. App-server `model/list` supplies the model's default
reasoning effort; every `turn/start` sends it explicitly. If that default is
absent, both native and Docker warm mode fall back cold and name the missing
default in the refusal — except when the agent has an effort preference: the
preference wins on every `turn/start` anyway, so the lookup is skipped and the
preference is used as the turn's effort directly. Host `personality` can remain because Codex 0.169 no
longer uses its former styles. The known `js_repl`, `plugins`, and `remote_plugin` features are
reset to their cold defaults (`false`, `true`, and `true`). Host plugin entries
are disabled individually with `plugins.<id>.enabled=false` overrides,
preserving plugin loading and the cold path's account-installed plugins.
Codex's `-c` parser treats quoted path segments as literal key names, so IDs
containing dots or other unsafe characters force a cold turn. Marketplace
tables only define plugin sources and can remain in the host config. Malformed
plugin tables also force a cold turn.
Codex 0.169 deprecates `personality`: its former styles no longer select a
style, so the host key can remain during a warm turn. Docker warm is allowed
by default for other host settings, including unknown future top-level keys;
each unknown key is logged once per agent and reported once as a warning.
Provider/account (`model_provider`, `model_providers`, `profile`, `profiles`,
`chatgpt_base_url`, and non-file credential stores), permission
(`approval_policy`, `sandbox_mode`, `sandbox_workspace_write`,
`shell_environment_policy`), instruction and prompt settings
(`developer_instructions`, `instructions`, instruction files, compaction),
tool settings (`tools`, `web_search`, `notify`, `features.*`, `experimental_*`),
output settings, and the `analytics` telemetry setting are checked
explicitly. A host `otel` table is carried, not refused, so the person's
collector sees every turn kind's telemetry: a native turn (cold and warm
alike) runs with a private `CODEX_HOME` whose generated config.toml carries a
copy of the host `[otel]` table; a cold Docker turn (in every mode,
correction and diagnostic turns included) runs
`--ignore-user-config`, so the adapter rebuilds the table as `-c otel.*`
overrides with loopback endpoints rewritten to `host.docker.internal` (the way
an MCP server address is rewritten for a container) and header values in the
per-signal variables `OTEL_EXPORTER_OTLP_TRACES_HEADERS` and
`OTEL_EXPORTER_OTLP_METRICS_HEADERS` (verified against the installed Codex:
a value set on one reaches only that signal's exporter requests, so one
exporter's credentials never reach the other's collector), forwarded into the
container by name, never in an argument list; a warm Docker app-server reads
the mounted config.toml, so only its loopback endpoints are overridden and a
`headers` table under it is never made into an argument. A table that cannot
be carried whole keeps the old behaviour: the cold Docker turn carries no
telemetry and a warm turn falls back cold. That is the case for a key whose
path segment cannot be given on a command line, a value that is not a table, a
`headers` value that is not a table of strings, a header value that contains a
comma (the variables are comma-separated `name=value` lists, so a comma would
split a value into another entry), headers under the legacy `exporter` field
(which has no signal to give them to), an exporter value outside the known
variants (`none`, `statsig`, `otlp-http`, `otlp-grpc`, verified against the
installed binary's own error message), and an `otlp-http` entry without a
string endpoint or a known protocol (`binary`, `json`): unlike a config.toml,
which Codex reads with a warning and defaults, an invalid `-c` value kills the
process at startup. The installed Codex exports on a
batch timer of about ten seconds and at shutdown, and its exported logs and
spans carry `conversation.id` and `turn.id`, so turns stay distinguishable;
closing an idle warm process that carries otel waits up to 15 seconds for the
exporter's flush before it signals the process, while a close during a turn
(an interrupt) keeps the caller's grace. Additional known `config.toml` inputs for agents, skills, hooks,
environment context, permissions, model catalogs, and output limits also
force cold turns. A test classifies the Codex source's `ConfigToml` fields;
the app-server schema test rejects newly added, unclassified keys while
allowing older installed Codex versions to omit keys. MCP servers and
plugins are disabled or reset when safe; settings that cannot be overridden
force a cold turn with a reason naming the key. Each classified warm refusal
is reported once per tool and reason class as a warning, except the
`credentials` class: a login the warm process cannot keep is the person's
account state, so it is only logged. The
latest classified warm refusal appears in the agent card's cold tooltip.
The generated private config bytes (or Docker host config bytes) are part of the warm
fingerprint, so a change retires the old process before reuse. A token-only auth callback can receive a newer access token only
from the same account's live `auth.json`; otherwise it gets an error. Fake
app-server tests cover the protocol; live Codex compatibility still needs the
gated canary.
For the first turn of a resumed thread, token usage is the change in thread
totals from the first update's pre-turn baseline, so multiple model requests
in that turn are counted without charging prior history. A warm turn that ends
failed, interrupted, or without an answer still reports the usage observed so
far as partial (when any update arrived), and the session's totals advance by
that amount so a later resumed or cold turn subtracts the right baseline.
Codex's `thread/tokenUsage/updated` also carries the last request's raw
`inputTokens` (cached and cache-write shares included) and a nullable
`modelContextWindow`. The adapter reports the positive `inputTokens` as
`context_used` and a positive `modelContextWindow` as `context_window`, kept
separate from the billing delta above. Both fields are replaced together from
the same update, so a missing, zero, or malformed window leaves
`context_window` nil instead of pairing a new count with an older window; a
zero or missing last input leaves both unchanged. `thread/compacted` clears
both fields until a fresh token update is measured.
Codex warm mode works with a ChatGPT subscription once token auto-refresh is
on (Settings → Server → Accounts), or with an API key; otherwise the agent runs cold. The
eligible `auth.json` is token-only (no refresh token), or holds an API key
without refresh credentials. A full Codex login runs cold and logs
"Codex warm needs token-only credentials" once per credential stamp and
reason; the same check runs before reuse.
The supervisor stamps the native adapter's linked auth file (following its
symlink), or `auth.json` under the Docker launcher's reported `codex_home=`
directory, before reusing a process; a change to that file starts a new process.
The launcher reports `codex_home=` from the running container in its cached
feature probe. A missing answer, failed probe, or timeout keeps that turn
cold with a reason. Docker warm never infers the home from host environment
variables. A changed launcher re-probes and a changed home changes the warm
fingerprint.

## Codex native adapter

The native Codex adapter uses `codex exec --json` and `codex exec resume`
with the journaled thread handle. A turn whose project sets a command-guard
pattern also passes the `PreToolUse` hook config and
`--dangerously-bypass-hook-trust` as global `-c`/flag arguments of `exec`
(Command guard); a warm session carries the hook in its `app-server`
arguments and bypasses hook trust per thread (Command guard). When the agent
has a reasoning effort
preference a cold turn passes `-c model_reasoning_effort="<level>"` (a level
outside the static Codex list is refused before the process starts) and a
warm turn's `turn/start` carries `effort` taken from the preference over the
model/list default; without a preference today's behaviour stands, the
warm session's `model/list` default. It passes turn input on stdin, keeps the
exact final candidate bytes, and parses thread, activity, usage, and
completion events through `internal/harness`. `turn.completed.usage` counts
the cached share inside `input_tokens` (`cached_input_tokens` is part of it), so
the adapter reports Input as `input_tokens` less the reported cache-read and
cache-write shares (never below zero), with those shares shown separately.
When Codex omits either cache figure, that share stays unknown and is treated
as zero in the estimate. Codex 0.162.1 also prints
`reasoning_output_tokens`; output already includes it. `turn.completed.usage`
carries the thread's running token totals (the same totals the warm path
baselines against), earlier turns included, so the cold usage event is marked
as session totals and the store prices the turn as the difference from the
session's previous totals: a thread's first turn is its own usage, and a
thread resumed from history the store never measured records none. For listed models,
the adapter estimates a dollar cost from the dated
[model price list](pricing.md) and marks its source `estimated`, the cost
priced over the totals and marked cumulative the same way. An unlisted
model, missing input/output, or inconsistent token shares leave cost unknown.
The cold path reads context occupancy from the current thread's Codex rollout
under the same private `CODEX_HOME`
(`sessions/.../rollout-...-<threadID>.jsonl`), or under the Docker launcher's
reported `codex_home`. Only a bounded tail and a bounded number of session
entries are examined, with each directory enumerated only up to its share of
that bound before entries are sorted or processed, and only
`event_msg`/`token_count` metadata is read: the
newest positive `last_token_usage.input_tokens` becomes `context_used` (cache
shares included, never the cumulative total) and a positive
`model_context_window` becomes `context_window`. Scanning stops at
`compacted`/`context_compacted` or a zero/missing reading, so a pre-compaction
value is never reused; a missing or unreadable rollout leaves both nil.

Its private per-agent `CODEX_HOME` holds the structured-output schema and a
translated MCP config. Only the private config contains the agent key; the
inherited process environment excludes `AIMEBU_*`. A native normal turn also
carries the person's own MCP servers: the `mcp_servers` of the `config.toml` next to their
`auth.json` are read with a TOML parser (so a server counts however TOML writes it: tables
and sub-tables, dotted keys, an inline table, spaces or quotes in a header) and written into the
private config, and the environment variables those servers name (`env_vars`,
`bearer_token_env_var`, `env_http_headers`) pass through. A server called `aimebu`
is not copied (nor any server that is aimebu's own bus of v1 under another name: one
whose command is the aimebu binary with an `mcp` argument, or that points at
the `/mcp` route on a loopback-style host; the v2 `/api/agent/mcp` route on
port 9997 stays available. A server that only mentions aimebu, such as a filesystem server in
an aimebu checkout, is kept), so a v1 bus
never reaches an agent: aimebu's own entry is the only one under that name (a merge
would mix the two, since Codex merges same-named tables). A config that is not valid TOML
(a table defined twice, an open string) is not read at all, with a line in the supervisor's log
that names the line and column and never the content, so a person's config cannot break a turn;
the rest of the person's config (model, profile, approvals) still does not apply.

The same rules hold for every harness that carries a person's own servers (Codex,
OpenCode, Pi and Vibe: normal turns only, a read-only turn gets none). A Docker turn
carries the person's remote (HTTP or SSE) servers only, because a command on the host is
not in the container (each one left out is logged once per supervisor process and config version with that reason): Codex passes each as
a `-c mcp_servers.<name>=…` override and keeps `--ignore-user-config`, with aimebu's own two entries
last. The Codex path fails closed: a server is carried only when its parsed table holds nothing but a
`url`, `enabled = true` and the two timeouts. Any other key (a header or tools table in any
writing, an unknown key, a command) leaves the whole server out with a log line, never carried in
a weaker form: that covers a server that is switched off (it would be switched on), tool lists,
`required`, and a token variable or headers (a literal header is a credential, and the override sits
on a command line that any process of the host can read; Codex also has no way to hand the container
a variable). For every harness, a url the container cannot use as written is left out: the host
itself in any spelling (`localhost`, loopback or unspecified addresses, numeric forms), user name and
password in the url, a query string or a fragment (likely tokens); and for Codex a server whose
name is not a plain word (Codex reads a quoted `-c` key with its quotes) or is `aimebu_docker`; OpenCode puts them
in the inline config and forwards the `{env:NAME}` variables by name like the provider keys;
Vibe writes them into the private home, with their `api_key_env` variables forwarded; Pi
Docker carries only an entry that holds nothing but a `url`, which is written into the
private `mcp.json` under the mirrored checkout, and leaves one with a header, a command or
any other field out entirely, logging the server and the reason once per session, not on every turn (see [Pi](#pi-native-and-docker-adapters)). A variable a server names is passed to the harness, except one that would
undo the isolation: the tool's own homes and config locations, `AIMEBU*`,
`CLAUDE*`, `XDG_*`, `HOME` and `PATH`, `SSH_AUTH_SOCK` and `GIT_*`, and what injects code
(`LD_*`, `DYLD_*`, `NODE_OPTIONS` and `NODE_PATH`, the interpreters' own option and path
variables, `JAVA_TOOL_OPTIONS`). The adapter's own values are written last. A config that cannot be
read is left out and logged by path, never by content. A variable or a token a
server names is readable by the agent itself, not only by the server: it reaches
the harness process, and so its shell tool, and an OpenCode header token sits in
`OPENCODE_CONFIG_CONTENT`. Carry only what an agent may see. Normal turns use the
approved action-enabled CLI mode; correction and diagnostic turns request
read-only sandboxing and omit the toolbox. Container sandbox verification
failed during the spike, so Codex does not claim `readonly_verified` or
`no_action_mode`. Capabilities tested against Codex CLI 0.162.1 on Linux are
not carried to a new version or OS. Set `AIMEBU_LIVE_CODEX=1` to run the
opt-in two-turn native resume canary.

The Codex conversation log maps these item shapes, checked against real
`codex exec --json` turns and written in both spellings (snake_case for exec,
camelCase for the app-server): `agent_message` (assistant), `reasoning`
(thinking), `command_execution` (`shell` call and result, the exit status when
it is not 0), `mcp_tool_call` (`<server>.<tool>`; the result is its text
content blocks, else its structured content, else the result as JSON; text
mixed with other blocks and no structured content keeps the text with one
`[<type> omitted]` line per other block, `[image omitted]` for an image and
`[block omitted]` for a block with no type; the
error is the message of its error object), `file_change` (one `kind path`
line per change; the app-server's kind object gives its type),
`collab_tool_call` / `collabAgentToolCall` (`collab.<tool>` with its prompt
and receiver threads; the result is the status and any agent states),
`web_search`, an `error` item, and the `error` and `turn.failed` events
(error records, except a transient `error`: see below). `thread.started`, `turn.started`, `turn.completed`,
`item.updated`, `user_message` and `todo_list` items, the app-server's
deltas and its thread, rate-limit and MCP-startup notifications leave no
record. Any other item type stays generic: a tool call and result under its
own type name with the rest of the item as input. A transient `error` event does not fail a
turn. Codex prints `Reconnecting... N/5` as an `error` while it retries a dropped stream, and a turn that
reconnects and then completes keeps its final answer. A reconnect notice is written at once as an `event` record
`warning: <message>`; any other top-level `error` is held until the turn ends: a later `turn.completed` makes it a
warning too, while one with no completion after it (or after the completion) fails the turn as before, and
`turn.failed` always does. The app-server's `error` notification is a warning when it says `willRetry` or reads as a
reconnect notice, and an error record otherwise; its turn already ends only by `turn/completed`. Any other event or
notification, and one that cannot be read, is an `event` record. App-server
shapes were not seen in a recorded stream; they follow the exec items and the
Codex protocol's camelCase names.

A v2 turn continues an existing harness session when the agent's session row
has a native session id and `native_session_started_at`: `claude --resume <id>`,
`codex exec resume <id>`, `opencode run -s <id>`, `vibe -p --resume <id>`; Pi passes `--session-id <id>` on
every turn. Claude Code reads v1's transcript from the user's own home.
Codex, Pi, OpenCode and Vibe run with private state per agent, so the
supervisor first copies the selected v1 native session into that state (see
[Start as v2 agent](import-v1.md#start-as-v2-agent)).

Every supervisor, local or remote, routes `fake`, `claude`, `codex`, `pi`, `opencode`, and `vibe`
turns through `adapter.Multi` when their CLIs are available.

## Pi native and Docker adapters

Pi starts one `pi -p --mode json` process per wake. The server allocates a
session UUID at spawn or reactivation; the adapter passes it with
`--session-id` and uses a stable per-agent `--session-dir` below the mirrored
checkout. When the agent has a reasoning effort preference the launch adds
`--thinking <level>` (a level outside the static Pi list is refused before
the process starts); Pi itself may clamp the requested level to the model,
so the turn's snapshot records what was passed and never claims the provider
accepted it. The turn prompt goes through piped stdin so a batch of large notes
cannot exceed the operating system's per-argument limit. The first `session`
lifecycle event must confirm that ID before a
candidate can be final. The parser takes the terminal assistant text from
`turn_end`, retains malformed JSON for the server's correction path, and
forwards usage and `compaction_end` token counts. The adapter's explicit
`Compact` operation uses Pi RPC `{"type":"compact"}`; sending `/compact` as a
print prompt does not compact a session. The compact's process runs through
the same launcher argv and environment references as the turn itself, so an
owner's launcher wrapper and referenced env values reach the compact too.
The managed `compact_agent` request uses this operation at the next turn
boundary. Its supervisor ends an idle warm process first and records the
result as a compaction event before starting that turn. A failed compaction
records a failed result and does not block the turn. The server requires the
supervisor to advertise `supports_compact_request` before queuing the manual
request; if that capability disappears before delivery, the server settles
the request as failed and delivers the turn without it. The queued request
rides the turn's `deliver` frame as `compact_request_id` (with `compact_session`
the same request for a provider-limit continuation): the supervisor compacts
before the turn starts and the `compaction` frame settles the request; a
supervisor older than the field ignores it and starts the turn without
compacting, and the server then settles the request as failed, needing a
newer supervisor.
The Claude Code adapter resumes a print-mode session with `-p /compact` and
requires a compaction boundary to confirm it; an empty successful result
without a boundary is not a confirmed compaction. Its command and parser have
fixture coverage; the paid live path is unverified.
Codex resumes the stored thread (`thread/resume` with `excludeTurns`) and
sends `thread/compact/start`, then waits for the `thread/compacted`
notification; the notification completes the compaction even when the start
request's reply is absent. A compaction budget bounds the resume, the start
call and the wait; when the budget ends the wait, a short confirmation grace
keeps waiting for the notification, so a compaction the app-server finished
after the budget still reports success, while silence through the grace
reports the compaction as unconfirmed (settled as failed with that wording).
Only the caller's context ending — it owns the app-server's process, so its
deadline or cancel kills the process — or an app-server refusal or exit
fails the compaction outright. The app-server reports no token counts for
that compaction, so the recorded event leaves them zero. OpenCode starts a
private
`opencode serve --pure` on a free loopback port against the agent's runtime
database and posts `/session/{sessionID}/summarize` with the provider and
model. The server is reachable by every local process, so the adapter gives
it a fresh random password through `OPENCODE_SERVER_PASSWORD` and authenticates
every request; it refuses to compact if the server answers an unauthenticated
request. The retained summary is the assistant message marked `summary`, and
the adapter reports its output tokens as the post-compaction size. The Docker
variant runs the same requests through one driver inside the agent's container
(see "OpenCode in Docker" below).
Compaction threshold: Pi compacts at `contextWindow - reserveTokens` from the
agent directory's settings. A turn's private agent directory gets a
`compaction.modelOverrides` entry for the turn's model that pulls that threshold
down to the lower of 80% of the model's declared window in `models.json` and
730,000 tokens. An exact `provider/model` entry wins over a bare model id.
Settings → Agents → Agent runtime can change the global percentage and cap,
and save a model override; the role editor and an agent's profile can save a
more specific override. The server sends the winning raw percentage or token
count and the global cap to a supervisor that advertises
`supports_compaction_setting`; the supervisor resolves it against the model
window it reads. A token count takes precedence over a percentage and every
resolved value is capped. Pi writes the resulting reserve in the current
turn's private `compaction.modelOverrides` entry. If the catalog lacks a
window, Pi leaves its own compaction behavior in place.
The margin follows the
recorded provider incident: the last accepted request carried 915,714 tokens,
and the next request was refused; the earlier fixed trigger was roughly 80% of
that accepted size. The cap remains because this provider refused a request
before its declared window filled; a large catalog window alone cannot rule
out that failure. The ratio scales smaller model windows. A window whose
derived reserve would fall below Pi's own default reserve (16,384 tokens)
gets no override: the default reserves more, so Pi then compacts earlier
than the derived threshold would, never later. A native turn reads
the person's linked `models.json` and never copies their settings in; a Docker
turn merges the copy the layer step makes of the
container's own `settings.json` and `models.json`, so the person's settings ride
along in the merged file that replaces the linked-in one for the turn. A model
the catalog does not name, or one with no declared window, is left alone.

Pi retries retryable provider failures itself (three retries, 2, 4 and 8
seconds apart) and can exit 0 when they run out, with no settled run. The
adapter treats that as a non-terminal exit and keeps the last provider error
Pi reported in the exit evidence, so recovery shows the real cause rather than
a clean exit code. When Pi ends an assistant message with an error but reports
no error message for it and no retry names one either, the exit still carries
a provider-error label: a generic one when that message carries no text, and
one that says its partial text is not the answer when it does; a retry that
succeeds drops the label again, since the turn recovered. Only that provider error counts, and only wording such as
`usage limit`, `usage_limit` or a weekly, hourly, monthly or daily limit (never a
plain `rate limit`) routes into the provider-limit gate.
A provider refusal whose error carries the code `uncached_tokens_limit` (an
HTTP 429 that says the prompt would re-read too many uncached tokens within
the provider's window) is its own kind: it is neither a usage cap for the
gate nor an ordinary failure. The store continues the turn once on its own
and marks the continuation turn `compact_session`, so the supervisor runs the
explicit `Compact` operation on the session before the turn starts; a second
refusal of the same agent within 15 minutes is recorded as a provider limit
that resets when that window ends. See docs/contract.md, the deliver field
`compact_session`.
An oversized stored session is caught before the turn: Pi ends a turn whose
stored native session is already larger than the model's declared context
window silently (exit 0, no answer, no provider error). Before such a turn
starts, the adapter compares the session's newest measured prompt size (the
uncached input plus the cache reads and writes of the last assistant message
in the session file) with the window declared for the turn's model in the
catalog (`models.json`, the same source the compaction override reads; a
Docker turn reads the copy its layer step makes, so a restricted Docker turn,
whose layer does not run, has no window and skips the check). A session that
exceeds the window is compacted first with the same explicit `Compact`
operation a turn marked `compact_session` gets, and a successful result rides
the turn as a compaction event. A compact that fails fails the start: the
exit's reason names the stored size and the declared window and is classified
as a context overflow, so the store continues the agent on a fresh native
session with the overflow handoff and the re-orientation block, the way it
continues an overflow the harness itself reported. A session whose size is
unknown (no usage in the session file) or whose model has no declared window
skips the check; the named silent-exit evidence below is the backstop. The
compact's `--session-dir` is the checkout path the harness process sees (the
visible path of a Docker turn), since the compact's process runs where the
turn's does. The compact's own refusal when the stored session has nothing
left to compact — Pi's exact `Nothing to compact (session too small)`, on the
RPC response or wrapped in the `Compaction failed: ` compaction-end message —
is typed `adapter.ErrSessionUncompactable`: the branch after the newest
compaction holds no complete turn to summarize, so the refusal is structural
and a retry cannot succeed. The adapter treats that refusal as a no-op
success: the turn starts on the original stored session without a precompaction
event. The wording is matched exactly, never by a substring: any other refusal
stays an ordinary failed compact.
Once `aimebu_submit_answer` returns its acceptance (`agenttools.AnswerAccepted`), the Pi adapter
ends the turn itself: it takes the accepted arguments as the final answer, sends the process group
SIGTERM without recording a cancel intent, ignores whatever Pi prints while it dies, and reports a
terminal exit 0. A Pi worker told "End the turn now." can keep calling the tool every few seconds
until the turn limit (the beta.2 self-test's pi + `ollama-cloud/gemma4:31b` s01 results show 427 to 581
submit calls in 8 minutes, exit 143), so waiting for Pi to stop is not enough.

An exit 0 without an answer is named when Pi's events say why, with the
`silent exit: ` marker (`adapter.SilentExitMarker`) in the exit's error event. The supervisor still treats it as
an interruption (it is continued automatically) and uses the text as the reason. Two labels exist.
"Pi model ended the turn with a reasoning-only reply" is the case of the pi + `ollama-cloud/gemma4:31b`
turns that ended "without an answer (exit code 0)": the last assistant message held only a thinking
block, no text and no tool call, so Pi's agent loop ended the run cleanly. Pi would have reported a
stream that ended without `finish_reason` as a provider error (pi-ai `openai-completions`: "Stream ended
without finish_reason"), which the adapter already keeps, so those turns are not cut streams; their
last thinking blocks were 227 to 11055 characters long and their runs lasted 19 to 90 s, so neither a
fixed output limit nor a timeout explains them. Whether the stop reason was `stop` or `length` was not
logged; the label and the turn log's event line now carry it (`stop reason: length` for an output cut). The
reasoning-only label fires even when an earlier message in the run had text: the stale text of an
earlier assistant message is no longer delivered as the answer, so the reasoning-only final message is
named instead. "Pi exited 0 before the end of a model turn" is the case of no
`turn_end` event at all.

If Pi reports that the native session it was asked to resume is missing and
creates a new one with the same ID, the adapter marks the exit as a recreated
session. The server clears the old native handle and context delivery state,
then sends full context on the next wake. The same notice on a first turn is
expected and does not reset its session.

Normal native turns allow the built-in action tools and aimebu MCP tools over
HTTP. Their MCP config is a private 0600 file under the supervisor's Pi
runtime root, isolated with `PI_CODING_AGENT_DIR`. The `mcpServers` of the
person's own global `mcp.json` are copied into it next to aimebu's entry (a server
called `aimebu` is not copied, so a v1 bus never reaches an agent), the `${NAME}`
variables they name pass through, and the tool allowlist names `codemode` for them
plus `mcp__*` for every MCP tool: Pi keeps an unmatched MCP tool registered but
inactive, and a direct one (aimebu's entry) is never declared to the model until
the allowlist matches it, while the person's own entries are rewritten to the
`codemode` exposure, which stays callable through that tool without being
declared (checked in Pi 1.1.0 and 1.6.0). The project's `.pi/mcp.json` is not
carried over. The installed Ollama Cloud provider extension is loaded explicitly for
the bounded model without loading other user packages. Correction and diagnostic turns
allow only `read,grep,find,ls`, disable MCP, and do not load project context
files or skills. Pi 1.1.0 has no response-schema flag; the server validates
the raw candidate. The verified no-action tool list enables one correction
turn, while read-only isolation remains unverified. Native execution is
controlled by the selected machine launcher.

Pi Docker runs through `pi-docker` from a mirrored checkout and uses the same
session directory. A normal turn gets the same toolbox as the native one: the
adapter writes the private `mcp.json` (aimebu's HTTP entry, plus the person's
own servers that are safe to carry into a container) under the mirrored
checkout's `.aimebu/pi/<agent hash>/`, points `PI_CODING_AGENT_DIR` at it, and
lists that variable and `AIMEBU_AGENT_KEY` in `HARNESS_DOCKER_FORWARD_ENV`, so
the launcher hands both to the harness by name and the key is in neither argv
nor a file (the config file names the variable, as natively). A launcher that
cannot forward environment variables, or run a command in the container
(`run_command`), is refused before the turn starts. Pi reads its providers, models,
login, settings and packages from that same directory, so the private one must not
replace the container's own: before each turn the adapter runs one command through the
launcher's command mode (nothing forwarded, no key) that links every entry of the
container's agent directory (`$PI_CODING_AGENT_DIR` as the container sees it, else
`~/.pi/agent`) into the private one, except `mcp.json` (the adapter's own file) and
`sessions` (the turn has its own `--session-dir`). Links, not copies: Pi writes
`auth.json` through a link, so a refreshed login stays in the one file. A real file or
directory already in the private one under a linked entry's name is left as it is
(only links are replaced, with `ln -sfn`); the run writes an exit marker, and a 126
without it (a container image from before command runs) is reported with the rebuild hint. The run has 60 seconds; when
the launcher does not answer in that time the start fails saying so (the harness container did not answer within 60 s, a
fresh harness-docker generation may still be starting, or Docker is busy; retry) rather than with an empty killed error. Pi's built-in
MCP support has no flag for an extra config file, and trusting the project's
`.pi/mcp.json` would also load the repository's own Pi extensions, so the directory is
the one lever. The container may run the person's configuration with the pi-mcp-adapter
package in place of the built-in support; it names tools `<server>_<tool>`
(`aimebu_run_command`) rather than `mcp__<server>__<tool>`, so a Docker turn's allowlist
names both spellings. A native turn links only the person's `models.json` and
`auth.json` into its private directory (their settings, extensions and packages stay
out), so a model only their `models.json` defines is found there too. An own
server is carried only when its entry holds nothing but a `url` (and its
exposure): a command points at a binary the container does not have, and a
header or another field is a credential the shared checkout's file must not
hold; anything else is left out with the reason, never carried in a weaker
form. Pi Docker's turn attachment bearer is included in its prompt and may
remain in the checkout's Pi session transcript. The bearer
works only while that turn is live, for delivered files in rooms where the
agent remains a member; a saved transcript cannot fetch files after the turn.
No long-lived agent key is written in the checkout. The
owner lists the models of a Pi harness in Settings → Agents → Harnesses & models (Auto-detect models
runs `pi --offline --list-models` on the machine; ids are `provider/model`).
Pi's listing already considers its configured credentials and providers. Detection
also applies the host `~/.pi/agent/settings.json` `enabledModels` patterns when
that list is non-empty, for native and Docker launchers; `--list-models` itself
does not apply the setting. A model excluded by the setting is counted under
`hidden_models` and a saved detected model is named as removed on the next sync.
The matcher accepts case-insensitive exact provider/model or model ids and
`*`/`?` globs (the `*` pattern does not cross a provider/model separator).
If any pattern needs Pi's fuzzy matching, globstar, `:thinking` suffix,
or another form the matcher cannot safely apply, detection ignores the
whole `enabledModels` setting and reports a notice in `provider_warnings`;
it leaves Pi's credential-filtered listing intact. Pi applies those forms
to session model scope in `dist/core/model-resolver.js`
`resolveModelScopeFromModels`.
Set `AIMEBU_LIVE_PI=1` or `AIMEBU_LIVE_PI_DOCKER=1` to run the respective
two-turn nonce-recall canary. `AIMEBU_LIVE_PI_DOCKER_TOOLBOX=1` with
`AIMEBU_LIVE_PI_MODEL=<provider/model>` runs one real Docker turn against a stand-in
MCP server (an ephemeral port; `AIMEBU_LIVE_PI_VISIBLE_HOST=<address>` when the
container's host gateway is not the machine running it) and requires that Pi finds its
model, lists the aimebu tools and calls `run_command` with the bearer key. It is not a
unit test and does not need the test lock.

## OpenCode native adapter

OpenCode starts one `opencode run --pure --format json -m <provider/model> --dir
<checkout>` process per wake. `--pure` keeps it from installing external
plugins, which otherwise blocks a cold start on the network. OpenCode picks a
reasoning effort with `run --variant <name>`, but the variant names are
model-specific and none are discovered yet, so an agent with an effort
preference is refused before the process starts. The prompt goes in
on stdin, which must reach EOF: OpenCode appends piped stdin to the message and
otherwise waits for it forever. OpenCode allocates its own session ID
(`ses_…`) on the first turn, so the handle comes from the first event and later
turns pass `-s <id>`; an unknown ID makes it print `Error: Session not found` on
stderr, which resets the session the way a missing Codex thread does.
The delivery names the canonical directory (symlinks resolved) the session was
first started in (`native_session_cwd`). A resumed turn whose stored directory
no longer exists or resolves to a different directory than its own checkout
starts fresh without `-s` and reports the recreation in its exit
(`session_recreated`); its first session event carries the recreated marker
(`native_session_recreated`), so the server records the fresh handle and
directory in place of the lost ones and the next turn resumes the session the
turn actually worked in. The server still posts the `native_session_reset`
notice and clears the session's context-delivery state, also when the fresh
turn is killed or stalls; a fresh turn that dies before reporting any session
leaves nothing to keep, and the next turn starts fresh. A
checkout reached through another path to the same directory still resumes. A
resume that exits 1 before the session produced any output gets the same
treatment once per delivery — one fresh-session retry, no loop. Other adapters
record `native_session_cwd` and ignore it; only this adapter acts on it today.

The stream is JSONL (`step_start`, `text`, `tool_use`, `step_finish`, `error`).
A turn is terminal only when a step finishes with reason `stop` after text or
`submit_answer`, no
error event, and the session ID stayed the same. The answer is all the text
parts of the last step, joined as they arrive; narration in earlier steps
(before a tool call) is ignored. A successful `submit_answer` call overrides
text, with the last call winning. Usage sums the turn's steps
(tokens, cost, and the last step's prompt as context used). A finished tool
call is reported once and is activity; the start of a tool call is not reported, so the supervisor takes a process under
the harness that began after its last output as a tool in flight (native turns only; see the turn limits in
[the supervisor](supervisor.md)). A long silent tool call in a Docker turn can still trip the idle deadline: raise `AIMEBU_TURN_IDLE` for such work. Provider failures are
retried by OpenCode for about 70 seconds without events and then end with one
`error` event; it goes into the exit evidence as `OpenCode error: APIError
(HTTP 429): …`, and wording such as `usage limit`, `usage_limit` or a
weekly, hourly, daily or monthly limit (never a plain `rate limit`) routes into
the provider-limit gate.

Normal turns run with `--auto` (permissions not explicitly denied are
approved, like the Claude and Codex bypass modes) and get the aimebu MCP
toolbox over HTTP through an inline `OPENCODE_CONFIG_CONTENT` with the agent's
private bearer. The inline `permission.external_directory` object allows
`<root>/*` for the turn's checkout and for every room worktree the agent is
currently a member of on its machine (the delivery's `joined_room_worktrees`,
built on every dispatch from active `room_member` rows and ready
`room_worktree_instance` paths on that machine), plus OpenCode's private
runtime and state root, plus, on containerized turns only, each launcher
visible root and path-map host; each root is listed in both its configured and
symlink-resolved spelling, translated through the launcher's path map on
containerized turns (an unmapped joined worktree keeps its own path), with a
catch-all `*` deny. Native turns receive no launcher roots: only their
checkout, joined room worktrees, and runtime/state root are allowed. It never
allows the project's main checkout (the delivery's `main_checkout_path`, in
either spelling or container translation) for a non-lead: a joined room record
naming it is excluded and a non-lead whose current checkout sits there gets no
rule for it, while a lead keeps the main checkout when it is its checkout. It
does not allow the machine temp directory, aimebu's config directory, command
logs, or checkouts the agent is not a member of. The rule map is built for
every turn, and OpenCode has no warm process (only Claude and Codex are warm
adapters), so a join, a leave or a moved checkout reaches the next turn with
no restart detector. OpenCode's glob `*` crosses path separators, so
each rule covers nested paths, and the last matching rule wins (the JSON writer
sorts `*` before the absolute paths, so the allow rules follow the deny). Every
unlisted external path is denied rather than raising a permission ask that no
one in the turn can answer; OpenCode's own tool-output rule stays after the
inline rules and keeps tool output readable. A project command guard's
`permission.bash` map sits beside `external_directory`. A native turn also
carries the `mcp` entries of the person's own global
`opencode.jsonc` / `opencode.json` there (comments allowed; an entry that reads a
`{file:…}` is left out, and the `{env:NAME}` variables the others name pass through); an
entry called `aimebu` is not copied, since OpenCode deep-merges same-named entries and a
v1 bus would leave keys behind. Project config stays off. Correction and diagnostic turns drop `--auto` and the MCP and
deny `bash`, `edit`, `webfetch`, and `external_directory`, which removes those
tools from the model's tool list. Isolation: the user's data directory is kept
so OpenCode finds its own `auth.json` (the turn adapter does not copy it; model
detection reads only which providers have a credential), but
the agent gets a private `XDG_CONFIG_HOME`, a private session database
(`OPENCODE_DB`) under the supervisor's `opencode` runtime root, and the inline
config with autoupdate and sharing disabled, project config and Claude Code
compatibility files ignored, and the title-generation call turned off. Only a
bounded list of provider API-key variables passes through.
Compaction: a custom provider's models are configured with a request-size
ceiling in `limit.context` and `limit.input`, each the lower of 80% of the
context window the machine's OpenCode config declares for that model and
730,000 tokens. The cap follows the provider-ceiling incident described for Pi
above. The config pins `compaction.reserved` to OpenCode's default 20,000
tokens, reduced to at most one quarter of the smallest configured
window when needed, so auto-compaction starts below the reduced input limit.
The 80% ratio follows that same incident. A model whose config declares no
context window is refused when the turn is on it (above); carried in a turn on
another model of the same provider, its entry keeps the incident-based
730,000-token trigger plus the shared reserved buffer as its window. A missing
output limit uses OpenCode's 32,000-token default assumption, capped by the
reduced context window. Turns without custom providers are unchanged.
A provider refusal whose error carries the code `uncached_tokens_limit` is
its own kind here too: the store continues the turn once on its own in a
fresh native session, with the same handoff note and re-orientation block a
context overflow gets (OpenCode has no explicit compact operation), and a
second refusal of the same agent within 15 minutes is recorded as a provider
limit that resets when that window ends. See docs/contract.md, the deliver
field `compact_session`.
For a custom provider model with a saved compaction setting, the current
turn's `limit.context` and `limit.input` are set so `limit.input` minus
`compaction.reserved` equals the resolved threshold. With a declared context
window that ceiling is also capped so it stays below the window and leaves
room for the model's output limit (half the window when the output limit alone
reaches half), and the threshold reported in usage is the one derived from the
capped ceiling; the saved setting is not changed. The unchanged global
default keeps the existing input limit and reserve. A model without a
declared window can use a token count and gets no cap; a percentage needs a
window.

Codex accepts `model_auto_compact_token_limit` as a process configuration
override. A token count is passed directly; a percentage is passed only when
its configuration declares `model_context_window`: the launcher-reported Codex
home's `config.toml` for Docker, the host config next to `auth.json` for
native. A warm process is replaced when this configuration changes. The
unchanged global default leaves Codex's own compaction limit in place.

Claude Code keeps its own auto-compaction threshold. Its model window is
reported only after the process runs, so a prelaunch percentage could exceed
the global cap. The layered setting does not apply to Claude Code. Its usage
continues to report its own configured threshold when available; the memory
bar tooltip says the layered setting does not apply.
When an imported v1 OpenCode session is continued natively, the supervisor
snapshots the user's database read-only and keeps only the selected session,
its project, and their related rows before placing the result at the agent's
private `OPENCODE_DB`. The source database and its account rows stay untouched.

The owner lists the models of an OpenCode harness in
Settings → Agents → Harnesses & models (Reload models runs `opencode models` and saves the result);
ids must be `provider/model`. During that action the supervisor reads the
machine's OpenCode config and adds the usable OpenAI-compatible providers it
declares to the harness by id (aimebu stores the id alone), with the models
each one names in that config. Those models and the models returned by each
provider's `GET <baseURL>/models` join the launcher list. An endpoint failure
leaves config-listed models available. A provider with a literal key is skipped
with a warning because agent turns use a private config and cannot read that
key. The same sync runs when a harness is first added by auto-detection,
including the Docker variant whose config is read on the host. An already
saved provider is the owner's decision and is never rewritten by a sync, even
when the config now declares other models.
Detection reads the person's OpenCode `enabled_providers` and
`disabled_providers` from that machine's config and applies them after the
listing, including for Docker. The listing uses an isolated
`OPENCODE_CONFIG_CONTENT` and `XDG_CONFIG_HOME`, so without this step it would
ignore the person's filters. Built-in provider models are offered only when
their key variable is set on the machine or the provider has an entry in
OpenCode's auth store; custom providers remain offered. For Docker, a built-in
provider's key must be set under its own host variable name, because only
those set variables are forwarded into the container. The response groups
excluded catalogue models by provider in `hidden_models`. Sync names added and
removed model ids and retains manual models.
The adapter's capabilities are pinned to the verified release, 1.19.0 on
Linux.

#### Custom providers

An OpenCode harness may have custom providers (Settings → Agents → Harnesses & models): OpenAI-compatible
endpoints defined in the machine's own OpenCode config (`$XDG_CONFIG_HOME` or `~/.config/opencode`,
`opencode.json` or `.jsonc`). aimebu stores only which provider ids the harness uses; the endpoint, the
npm package, the name, the name of the environment variable the key is read from and the context and
output limits of each model are read from that config at the start of **every** turn by the supervisor of
the machine the turn runs on, so editing the config changes the next turn with no aimebu action
(`internal/supervisor/client.go`, `internal/opencodeconfig`). The Docker variants are covered by the same
read: the supervisor runs on the host, and it builds the `OPENCODE_CONFIG_CONTENT` the container gets.
A turn whose model id starts with `<id>/` of one carries that provider (`TurnSpec.Providers`: id and the
harness's model ids of it; the supervisor fills in the live values), and the adapter adds it to the same
private inline config as `provider.<id>` with `npm`, `name`, `options.baseURL` and the models, each with
its own `limit` from the config. The key is written only as the reference `"apiKey": "{env:NAME}"`,
which OpenCode resolves from its own environment: the key's value is never in the config, the argument
list, a delivery, the database or a log. Natively the variable is passed through by name (with the other
provider keys); in Docker it is added to `HARNESS_DOCKER_FORWARD_ENV` and the launcher forwards it by name.
Where the owner's launcher references another variable for the key (`env_refs`), that variable's value
is what the provider's variable holds. A turn is refused before anything starts, naming the config file
and the provider or model, when the config no longer declares the provider, does not declare the model,
names a package other than `@ai-sdk/openai-compatible` (OpenCode installs a provider's package at run
time), writes its key into the config as text instead of `{env:NAME}`, uses a key variable the
harness uses itself (`PATH`, `OPENCODE_*`, `XDG_*`, …) or the key of one of OpenCode's own providers
(`OPENAI_API_KEY`, …: the host's value of one would be sent to the custom base URL, in Docker and natively
alike), names an id with a slash, a URL that is not http(s), one that carries credentials, a query or
a fragment (the refusal names the file and the provider, never the URL: a credential in it would reach
the launch config and the logs), or a plain-http URL to a host that is
neither this machine (loopback, `localhost`, `host.docker.internal`) nor a private network address —
plain http is only allowed there, https anywhere; the key would otherwise cross the network in the
clear. There is no silent fallback to a stale endpoint: a missing provider
or model fails the start. A model the config declares without a context
limit fails the start too, naming the file, the provider and the model and the keys to set
(`limit.context`, and `limit.output` too when the config declares none either): there is no fallback
compaction point, and the Providers page and `aimebu doctor` name the same keys. A model the config
gives a context limit but no output limit starts with OpenCode's own default output limit.
Trust boundary: the refused key-variable names are a denylist of what the harness or its launcher uses itself, which keeps a saved provider
from redirecting the harness; it does not stop whoever may save a provider from naming any other variable of the supervisor's environment
as the key and an endpoint of their choosing as its URL, so the key would be sent there. That is not more than the same person can do with
a launcher's command and environment references, which is why saving providers belongs to the owner, never to an admin or a project role.
A supervisor that does not say `supports_providers` in its hello is never given such a turn: it is held
with a note in the room (see `docs/contract.md`).
The opt-in canary `AIMEBU_LIVE_OPENCODE_PROVIDER=1 go test ./internal/adapter/opencode` runs the same two
real turns (a nonce, then a resumed turn that must return it) on a custom provider the person names with
`AIMEBU_LIVE_OPENCODE_PROVIDER_URL`, `AIMEBU_LIVE_OPENCODE_PROVIDER_MODEL` and the key in the variable named by
`AIMEBU_LIVE_OPENCODE_PROVIDER_KEY_ENV` (default `LIVE_OPENCODE_PROVIDER_KEY`; a name the harness uses itself is refused; unset: the endpoint takes
no key), natively or, with `AIMEBU_LIVE_OPENCODE_PROVIDER_DOCKER=1`, through `opencode-docker`. It spends a little on the
endpoint and is never part of the gate. The config shape and the `{env:NAME}` key were also checked offline
against opencode 1.19.5 and a local stand-in for an OpenAI-compatible endpoint: the request carried the key from
the environment, the provider's model id and a streamed answer, and the turn ended with its final answer.

### OpenCode in Docker

The Docker variant runs the same turn through the `opencode-docker` launcher. OpenCode is configured
by environment variables alone (the inline config document with the toolbox and its bearer key, the
private session database, the config folder), and the launcher starts the harness with
`docker exec`, which does not carry the supervisor's environment into the container. Putting those
values in the arguments would show the bearer key in every local user's process list. The adapter
therefore lists the variables in `HARNESS_DOCKER_FORWARD_ENV` and puts their values in the launcher's own
environment: the launcher passes them to the harness by name (`docker exec -e NAME`), so they never
appear in argv. The list is the config document (`OPENCODE_CONFIG_CONTENT`), `OPENCODE_DB`,
`XDG_CONFIG_HOME`, the three `OPENCODE_DISABLE_*` switches the native adapter sets, and the provider
API-key variables that are set on the host. Everything else of the supervisor's environment stays
behind, and an owner's environment reference to any of these names (a provider key that is set on the
host included, so it cannot be swapped for another variable's value), or to the launcher's flag and
forwarding variables, is ignored: such references configure the launcher, not the agent.

The agent's private state lives in `<checkout>/.aimebu/opencode/<agent hash>/` (its config folder
and `opencode.db`), seen from the container under the launcher's path mapping; OpenCode's own data
folder, with its `auth.json`, is the one the launcher's container mounts. The MCP endpoint is
the same `/api/agent/mcp` as for the other Docker harnesses (see below), with `localhost` mapped to
`host.docker.internal`. `OPENCODE_LAUNCH_FLAGS=` (empty) is set because the launcher's built-in
`--auto` comes before the subcommand and would start the interactive interface instead of `run`; the
adapter passes `--auto` itself, after `run`, for normal turns.

A launcher that predates the feature would start the harness with none of this. The checkout preflight
and every turn therefore run the launcher with `HARNESS_DOCKER_PRINT_FEATURES=1 … --version`: a launcher
that has the feature prints `forward_env` and exits before it touches Docker, and one that does not
prints a version. The latter is refused with a message to update harness-docker. A turn start bounds one probe
with a 10-second deadline and, when the launcher does not answer within it, asks again with a back-off (2 s
doubling up to 8 s) for up to 24 s and two attempts: a host whose disk I/O a heavy run saturates delays the
launcher's own `docker exec`, and a turn that would start must not fail for it. Only an unanswered attempt is
retried; a launcher that answers with an error fails at once. When the budget runs out and the same launcher file
answered an earlier probe, that last-known-good answer is used, with a logged warning; otherwise the start fails
with the reason that the host was too slow to answer the probe, with the elapsed time and the attempt count.
The supervisor retries such a start inside its own transient-start window: the wait from the first transient
failure stays under `startRetryLimit + startRetryMax + LauncherProbeBudget + LauncherProbeAttempt +
cmdprobe.Grace` (125 s at the defaults; the grace is what a launcher the attempt killed can hold the probe's
output pipe for), and from the turn's start the first start's own probe wait comes on top, so the worst case
before the definite start failure is about 160 s; see `docs/supervisor.md`. The
supervisor also runs the probe once
when it inspects such a launcher in a project folder of the machine and reports the answer with the launcher row
(`features`, and `feature_problem` when the probe failed or the launcher is too old). For Docker Codex, a missing
`codex_home=` also appears as `feature_problem` while a warm window is set; it may mean a stopped container or an old
launcher and clears once a later probe finds the home. `GET /api/machines/{id}/launchers` passes the field on and
`aimebu doctor --live` reads it. The row stays available; preflight refuses a turn only when a required feature is
missing. The opt-in live canary
(`AIMEBU_LIVE_OPENCODE_DOCKER=1 go test ./internal/adapter/opencode`) runs two real turns through the
launcher (a nonce, then a `-s` resume that must give it back) and checks the session id and the usage of
each. The provider key comes from the environment (`OLLAMA_API_KEY` for the default model
`ollama-cloud/gemma4:31b`; `AIMEBU_LIVE_OPENCODE_MODEL` names another `provider/model` whose key is among
the forwarded variables), never from the person's home. The Docker variant still claims no capabilities:
read-only turns, cancel and cost inside a container are not verified by it.

An explicit compaction of a Docker OpenCode agent runs in the container, where the session database is.
The adapter starts the launcher once in its command mode (`HARNESS_DOCKER_RUN_COMMAND`), running a single
in-container driver: `node -e "$AIMEBU_OPENCODE_COMPACT_JS"`. The driver's source is embedded in the
adapter and handed to the container in the forwarded variable the command names, so it never appears in
an argument list; the fresh server password (`OPENCODE_SERVER_PASSWORD`) and the summarize arguments
(`AIMEBU_OPENCODE_COMPACT_SESSION`, `AIMEBU_OPENCODE_COMPACT_PROVIDER`, `AIMEBU_OPENCODE_COMPACT_MODEL`
and `AIMEBU_OPENCODE_COMPACT_DIRECTORY`: the session handle, the provider and model ids, the visible
checkout directory) ride the same forward list,
whose launcher limit of 64 names the adapter checks before it starts anything. A launcher without the
`run_command` and `run_command_forward_env` features is refused with the update message before anything
starts, as a turn without `forward_env` is. The driver starts `opencode serve --pure` on a free loopback
port inside the container with the forwarded configuration and database, proves the server answers an
unauthenticated request with 401 (and refuses to go on when it does not), measures the session's context
before and after the summarize request with the same requests and token model as the native compaction,
and prints exactly one JSON result line on its standard output — `{"ok":true}` with the before and
after token counts, or an error class and a short message that never carries the password — then
stops the server itself. The result line is the source of truth, and a line counts as a record only
in the driver's own shape (`ok:true` with numeric counts, or a non-empty `error`): an error record
is that error whatever the launcher's exit was, an ok record with a non-zero exit is still an error
naming both, anything else the launcher or its container printed is not a result, and only without a
record does the adapter fall back to the exit code, whose path the launcher hands through from the
container (143 a stop, 125 a stop the launcher could not confirm — the container session may still run —
and 126 an image whose session wrapper predates command mode, rebuild it). A cancelled compaction terminates the launcher's process group first, with a short
`HARNESS_DOCKER_STOP_GRACE` for this one run, so the launcher stops the in-container server; the adapter
kills the group only after its own grace has passed, never as the first answer, and reports the context's
cancellation. The compaction never touches the host's runtime paths: the driver sees the same visible
paths a Docker turn's environment carries.

An agent turn does not see the person's own OpenCode configuration (the config folder is private and project
config is off), so a provider defined only there, such as a custom OpenAI-compatible endpoint, is unavailable to
it unless the owner adds it to the harness as a custom provider (see above); otherwise only the built-in
providers whose key variables are in the forwarded list can be used.

A model that reasons in its reply text (GLM over an OpenAI-compatible provider) streams `<think>…</think>`
ahead of the JSON in the same text part. The adapter passes the text through unchanged; the server's answer
parser removes leading reasoning elements (see the contract).

## Mistral Vibe native adapter

Vibe starts one `vibe -p --output streaming --trust --workdir <checkout>` process per wake. With no
`TEXT` argument `-p` reads the prompt from stdin, which must reach EOF. Vibe has per-model thinking
configuration and `VIBE_*` overrides but no launch flag for it (2.25.0), so an agent with an effort
preference is refused before the process starts. Vibe allocates its own session
ID (a UUID) on the first turn; later turns pass `--resume <id>`, and an unknown ID makes it print
`Error: Session not found: <id>` on stderr, which resets the session the way a missing Codex thread
does. The model is `VIBE_ACTIVE_MODEL=<alias>`: there is no `--model` flag, and the alias is one the
agent's config knows (see below), because Vibe silently falls back to its default model for an alias it
cannot find.

The stream is one JSON entry per line, each a finished entry of the session's history (`message`,
`reasoning`, `effect`, ...; camelCase keys `sessionId`, `generationStatus`, `source`). A resumed
session replays its earlier history first, so only what follows the entry that carries this turn's own
prompt (`type` `message`, `role` `user`, `source` `turn_start`) counts. The answer is the last
assistant message after it; narration before a tool call is ignored. A turn is terminal only when the
process exited 0, that prompt was seen, an answer followed, no `<vibe_stop_event>` message ended the
turn, and the session ID stayed the same. A stop event (a turn, price or token limit) is evidence
(`Vibe stopped the turn: …`), never an answer, and aimebu sets none of those limits. An `effect` is
reported once it has finished, so the supervisor takes a process under the harness that began after its last output as a tool in
flight (native turns only; see the turn limits in [the supervisor](supervisor.md)). A long silent tool call in a Docker turn can
still trip the idle deadline: raise `AIMEBU_TURN_IDLE` for such work. API and configuration failures come on stderr as `Error: …` with exit
status 1; the last such line goes into the exit evidence as `Vibe error: …`, and wording such as
`usage limit` or a weekly, hourly, daily or monthly limit (never a plain `rate limit`) routes into the
provider-limit gate.

A session exists only after Vibe exits cleanly, and a cancelled or killed turn persists nothing. The
native session handle is therefore reported after a clean exit, never from the first entry, so a first
turn that is cancelled leaves nothing to resume. Cancel signals the process group (SIGTERM, then
SIGKILL after five seconds).

Vibe streams no usage. After the process has exited, the adapter reads the session's `meta.json`
(`<save dir>/session_<time>_<first 8 of the id>/meta.json`, its `stats`): the session totals are
cumulative across resumes, and cached tokens are counted inside the prompt tokens, so a turn's own
usage is the totals now less what they were before it, with the cached tokens split out of the input.
The cost is Vibe's own `session_cost`, cumulative (the store takes the difference), and unknown for a
model with no price. A turn that left the totals unchanged (killed before Vibe saved) reports nothing;
one that ended without an answer reports what it spent as partial. A resumed session whose totals
before the turn cannot be read has nothing to subtract from, so its tokens stay unknown (logged) and
only the cumulative cost is reported.

Isolation: every agent runs with its own `VIBE_HOME` and session directory
(`VIBE_SESSION_LOGGING__SAVE_DIR`) under the supervisor's `vibe` runtime root. Before every turn the
adapter writes that home's `config.toml` with the person's `[[models]]` and `[[providers]]` tables
and (for a native turn) `[[mcp_servers]]` tables copied from their own config (`$VIBE_HOME` or `~/.vibe`;
a container gets no server of the person's, only aimebu's endpoint; nothing else of it, so their hooks, skills and agents never reach an agent; a server called `aimebu` is dropped, and
aimebu's own entry comes through `VIBE_MCP_SERVERS`, which Vibe layers above the user and project
files and which replaces a same-named entry) under settings that turn off telemetry, update
checks, auto-update, notifications and connectors, and links the person's `.env` into it (it is never
opened by aimebu). Only a bounded environment passes: `MISTRAL_API_KEY` and the key variables the copied
providers and MCP servers (`api_key_env`) name. Normal turns run with `--trust --yolo` and get the aimebu toolbox through `VIBE_MCP_SERVERS`,
whose `api_key_env` names a variable that carries the agent's private bearer: the bearer is in neither
argv nor a file. `--trust` (this invocation only; nothing is saved to `trusted_folders.toml`) makes Vibe
load the checkout's own configuration, a `.vibe` or `.agents` folder and `AGENTS.md`, the way the other
harnesses read theirs; Vibe has no switch that keeps `AGENTS.md` but ignores the rest, and the agent
already runs with every tool approved. Correction and diagnostic turns drop `--yolo`, `--trust` and the
toolbox and pass `--enabled-tools read_file --enabled-tools grep`, which with `-p` disables every other
tool; the untrusted checkout's hooks, MCP servers, skills and agents are never loaded into them (Vibe
prints a warning about it on stderr). The variables the adapter sets itself (`VIBE_HOME`,
`VIBE_ACTIVE_MODEL`, `VIBE_SESSION_LOGGING__SAVE_DIR`, `VIBE_MCP_SERVERS` and the bearer's variable)
come last and an owner's environment reference to one of them is ignored.

The owner lists the models of a Vibe harness in Settings → Agents → Harnesses & models; as Vibe
has no command that lists them, Auto-detect models reads the `[[models]]` of the machine's Vibe config
(by alias) and adds Vibe's built-in default, `mistral-medium-3.5`. A model with no
`display_name` is labelled by its model and provider (`devstral-small-latest (llamacpp)`), not only by the alias.
For a Docker launcher the detect request says so (`containerized`), and a model whose provider's
`api_base` is the machine's own loopback address (`127.0.0.1`, `localhost`, `::1`, `0.0.0.0`) is
listed with `unreachable`, the reason, and cannot be ticked: inside a container that address is the
container, so an agent on it could never reach its model. Add such a model by hand if the container
reaches the provider some other way. The adapter's capabilities are
pinned to the verified release, 2.25.0 on Linux, and claim cost and cancel confirmation only: no-action
mode is not claimed until a live canary has shown that a read-only turn loads none of the person's MCP
servers. `AIMEBU_LIVE_VIBE=1` is reserved for that opt-in canary, which has not been written or run.
The `recorded_*` fixtures in the tests follow the keys and values of real `vibe -p --output streaming` runs and their `meta.json` files (ids and prompt text trimmed); the other fixtures are shaped from the Vibe 2.25.0 sources. (The two-turn Docker canary below, `AIMEBU_LIVE_VIBE_DOCKER=1`, is a different test from the reserved no-action canary above.)

### Mistral Vibe in Docker

The Docker variant runs the same turn through the `vibe-docker` launcher, on the same channel as
OpenCode in Docker (see above): the container does not inherit the supervisor's environment, so the
adapter lists the variables it sets (`VIBE_HOME`, `VIBE_ACTIVE_MODEL`, `VIBE_SESSION_LOGGING__SAVE_DIR`,
`VIBE_MCP_SERVERS` with the variable that carries the bearer key, and the provider key variables
that are set on the host: `MISTRAL_API_KEY` and the ones the copied provider tables name) in
`HARNESS_DOCKER_FORWARD_ENV` and puts their values in the launcher's own environment. A harness-docker
that has the matching feature passes them by name, so no value is ever in argv, and a launcher that
does not is refused before the turn runs. The launcher's own flags are cleared
(`VIBE_LAUNCH_FLAGS=`): its built-in `--yolo` would also apply to a read-only turn, so the adapter
passes its flags itself, as natively.

The agent's private home (with the `config.toml` seeded from the person's models and providers, read
on the host, and their `.env` linked in) and its session folder are `<checkout>/.aimebu/vibe/<agent hash>/home`
and `.../sessions`, seen from the container under the launcher's path mapping; the stats of a
finished turn are read from the host side of the same folder. The `.env` link points at the person's
own Vibe home, so it resolves in the container only if the harness container mounts that folder at the same
path (harness-docker mirrors `VIBE_HOME`, `~/.vibe` by default). The adapter cannot see a container's mounts:
when Vibe reports a missing key, the exit evidence says the key reaches the container from the host environment
(forwarded by name) or from that `.env` under the condition above, and naming the host folder. Setting
`MISTRAL_API_KEY` on the host avoids the question. `PYTHONUNBUFFERED=1` is forwarded as natively, so the
streamed entries arrive as they are written. The MCP endpoint is the same
`/api/agent/mcp` as for the other Docker harnesses, with `localhost` mapped to `host.docker.internal`.
The opt-in live canary (`AIMEBU_LIVE_VIBE_DOCKER=1 go test ./internal/adapter/vibe`) runs two real turns
through the launcher (a nonce, then a `--resume` that must give it back) and checks the session id and the
usage of each. It reads `MISTRAL_API_KEY` from the environment only (the test home is a temporary one, so
`~/.vibe/.env` is not consulted) and takes the model alias from `AIMEBU_LIVE_VIBE_MODEL` (default
`mistral-medium-3.5`). The Docker variant still claims no capabilities: read-only turns, cancel and cost inside
a container are not verified by it.

## Docker variants

The `docker` variants use `claude-docker`, `codex-docker`, `pi-docker`, `opencode-docker` and `vibe-docker` from the
supervisor's `PATH`. The launchers receive the same turn arguments and stdin
as the native CLIs. A configured path map translates Codex's `-C` checkout
and output schema paths to their container-visible locations; Pi translates
its session directory. The supervisor runs a bounded
launcher version probe from the requested checkout before recording the agent;
an unmounted path fails spawn with the launcher's error. The supervisor
resolves the requested checkout through symlinks once and runs every launcher
check and path translation against the resolved path; a symlinked spelling of
the checkout therefore starts and maps exactly as the resolved one, a missing
target still fails spawn with the gone message, and a resolved path outside
the launcher's visible roots is still refused. The adapters create
`<checkout>/.aimebu/` for generated state, write `.aimebu/.gitignore` containing `*` when missing, and add `.aimebu/` to the
repository's `info/exclude` (shared by its worktrees, carried by no commit) so an agent's `git add -A` cannot publish that
runtime state. Ordinary `git clean -fd` leaves ignored state alone; `git clean -fdx` can still remove it. The Docker
launcher version probe supplies the catalog version. The owner adds and enables
native or containerized harnesses per machine in Settings → Agents → Harnesses & models; a new
machine has none.

Claude and Codex Docker turns connect to the server's `/api/agent/mcp` HTTP endpoint using the
supervisor's private agent key. Localhost URLs are mapped to
`host.docker.internal` for the container, so the server must listen on a
non-loopback IP with `AIMEBU_BIND`, and `AIMEBU_ALLOW` must admit the Docker
network source. Pi Docker needs the same network access for turn attachments.
A loopback-only bind makes Docker catalog entries unavailable and blocks direct
spawn, switch, and reactivation requests.
The server checks the agent key and exposes the same managed toolbox as stdio
MCP. Neither entry runs a command inside the container, so the toolbox does not
depend on an `aimebu` binary in the harness image.

An image that installs `aimebu` anyway (for an agent to run by hand, or for a
v1 `aimebu mcp` entry in the mounted Claude configuration) must install it from
the v2 line. Until a v2 tag is published in the public repository, pin a
commit of `master`:

```sh
go install github.com/hrubymar10/aimebu/v2/cmd/aimebu@$(git ls-remote https://github.com/hrubymar10/aimebu refs/heads/master | cut -f1)
```

After a v2 tag is published, install it with
`go install github.com/hrubymar10/aimebu/v2/cmd/aimebu@<tag>`.
Codex's response schema is written below the mirrored checkout, while its
credentials stay in the container's configured Codex home. The adapter checks
that the schema still exists immediately before launch and recreates it
if checkout cleanup removed it after preparation. A forced `git clean -fdx`
or another cleanup of the shared checkout can still remove it during a turn.
Codex Docker turns
pass `exec --ignore-user-config`, retaining those credentials while skipping
the mounted user's `config.toml` and its MCP servers. The only MCP configured
for a normal turn is aimebu's HTTP endpoint. Claude Docker is not strict
(see above): whatever MCP servers the container's Claude configuration has stay available next to aimebu's. On a failed Codex turn, the
last stdout `error` or `turn.failed` event is included with the stderr tail in
recovery evidence after redaction. Docker capabilities
do not claim confirmed cancellation until container-session teardown can be
verified. Set `AIMEBU_LIVE_CC_DOCKER=1` or
`AIMEBU_LIVE_CODEX_DOCKER=1` to run the respective two-turn Docker canary;
the canary checkout is created below this repository's ignored `tmp/`.

`claude-docker` does not forward `CLAUDE_CONFIG_DIR` (it is not among the variables the Claude Docker turn lists in
`HARNESS_DOCKER_FORWARD_ENV`, and `docker exec` carries nothing else of the supervisor's environment): a Claude Docker turn
always uses the container's Claude home, never a per-run or temporary one: the host's own `CLAUDE_CONFIG_DIR`, which harness-docker
mounts at the same path. A launcher that says so (the `claude_home_shared` feature of its probe, recorded on the launcher row)
can therefore continue or copy a session made on the host, and the server allows `resume_session` through it; any other
containerized launcher is refused for both `resume_mode`s (409 `needs_native`, with the reason). The fork canary below runs
native, because it needs a temporary Claude home that the container would not use.

`AIMEBU_LIVE_CLAUDE_FORK=1 go test ./internal/adapter/claude` runs the fork canary: a real first turn on a throwaway
session, then a second that resumes it with `--fork-session`. The copy must report a session id of its own and recall what
the first turn was told, and the original transcript must be byte for byte unchanged. Claude Code runs with the test's
temporary `CLAUDE_CONFIG_DIR`; its login is `ANTHROPIC_API_KEY`, or a copy of the file named by
`AIMEBU_LIVE_CLAUDE_CREDENTIALS` (refused when it holds a refresh token, so that a copy cannot rotate the real login).

## Main-checkout guard

An agent works in its own checkout (a task worktree under the project's main checkout). The main
checkout is the owner's, and a Docker launcher mounts folders at their host paths, so the
main checkout is writable from a container; a native agent has no sandbox. Every adapter (claude, codex, pi,
opencode, vibe; native, Docker, warm) therefore adds a guard to the agent's process environment
(`adapter.CheckoutGuardEnv`, internal/adapter/checkoutguard.go): `GIT_CONFIG_COUNT/KEY/VALUE` define a config-based
`reference-transaction` hook (`hook.aimebu-guard.*`, git 2.54+) and `AIMEBU_GUARD_CHECKOUT` is set to the agent's checkout as its
process sees it. The hook does not read that variable from the environment: `CheckoutGuardEnv` puts the checkout in front of the hook
command (`guardHookFor`, internal/adapter/checkoutguard.go), so an `AIMEBU_GUARD_CHECKOUT` the agent sets itself (to the main checkout, say) changes nothing the hook
guards. In the `prepared` phase the hook refuses a transaction that moves `HEAD` or a `refs/heads/*` branch in the project's main working
tree (its git directory is the common one) of the repository the agent's own checkout belongs to. The main checkout is foreign to every
non-lead agent even when it is that agent's own checkout (an agent without a worktree: the dispatcher's case), so the own-checkout exemption
is the linked worktree's alone, told apart by its git directory differing from the common one; the hook compares
directories by file identity (`test -ef`: same device and inode), never by path string, so one checkout reached through two paths (a firmlink, a bind mount, a symlinked
parent) is one checkout:
`git checkout`, `switch`, `commit`, `reset` and `branch` fail in the project's main checkout, with a message that names the agent's own worktree or, when the main checkout is the agent's own checkout, the scratch worktree or temporary clone to use instead. The hook needs a shell whose `[` supports `-ef`; on one that lacks it `[` exits 2 and the hook fails
open (allows the move), as it does for any check git cannot answer. A repository
of its own is never refused — the guard's variables reach every subprocess of the agent, so a scratch repository a test fixture builds, or a clone of the
agent's own checkout, must work; only the main checkout of the project's own repository is refused. A linked worktree is never refused by that half, so everything in the agent's own worktree works, `git worktree add`
(from its own checkout, for a scratch worktree) included; reading is never refused. `git worktree add` run inside a main checkout that is not
the agent's own is refused like any other ref move there; from the agent's own main checkout the hook lets the one HEAD creation `git
worktree add` makes through (a transaction whose only move is HEAD created from zero while a worktree registered under the common git
directory still lacks its HEAD file — a `git checkout --detach` there also reads zero to a SHA, but finds every registered worktree's HEAD in
place, and with no linked worktree at all the `worktrees/*/` glob matches nothing and allows nothing, so a detach is refused in both cases;
no branch moves and no environment marker is involved), so the scratch-worktree way out of the refusal works. The limit of that test is a
crashed `git worktree add` that leaves a HEAD-less `worktrees/<name>` directory: until it is pruned or removed, one direct-real-git
`checkout --detach` in the main checkout passes the hook (the shim still refuses `checkout` itself, so that takes a deliberate shim bypass).
The same hook also freezes the lead's held pins, in every working tree of the project's repository (the main checkout and every worktree, the agent's own included, because the refs are shared): a transaction that
deletes, renames, moves or force-updates a `refs/heads/held/*` branch or a `refs/tags/held/*` tag that already exists is refused with a message that names the rule (held-branch rule for a branch, held-tag rule for a
tag), while creating a new `held/*` branch or tag stays allowed. The hook checks existence
itself (`git rev-parse --verify`) instead of trusting the event's old value, which is the caller's expectation, not the ref's current one — a `git branch -f` of an existing branch reports the zero OID. An update that
changes nothing stays allowed, and so does pack-refs retiring the loose copy of a ref it has just packed (the packed entry keeps the ref), so `git gc` and `git pack-refs` keep working in a worktree: that exception
is narrowed to the shape the retirement actually has, an event whose new value is the zero OID and whose old value is not, because the packed-plus-loose state (packed-refs carries the ref and a loose file sits beside
it) used to excuse every change of the ref, a delete or force-update included — on git 2.98.0 a real delete of a packed-plus-loose ref reports zero to zero (with an expected value, an old-to-zero transaction first,
which is safe because the delete of the packed entry it prepares is a zero-to-zero transaction the rule refuses, so the ref survives in packed-refs), and a force-update reports old to new; only pack-refs' retirement
reports an old value to the zero OID while both the packed entry and the loose file exist. A fetch is refused when it would overwrite an existing held tag and passes when it only adds one (a `fetch +refs/tags/*:refs/tags/*`
of a remote that re-points an existing held tag is refused and the tag keeps its old value). A branch renamed
into `held/*` under a fresh name is not seen — git's rename creates the new name without a reference-transaction event; a rename out of `held/*` is caught through the deletion of the held name. A commit or reset on a held branch checked out in a worktree is refused too, because it moves the held ref: pins are frozen once created.
Config hooks run in addition to the repository's `.git/hooks`
(the owner's pre-push stays), the variables exist only in agent processes (a person's shell, in the same checkout, is not affected),
and a Docker launcher forwards them by name.

The hook fires after git has already rewritten the working files and the index of a `git checkout <commit>`: it vetoes the HEAD move, but
the tree stays overwritten. The earlier half of the guard is a git shim (`gitShimScript`, internal/adapter/gitshim.go): a small POSIX-sh
`git` (it starts with `#!/bin/sh`, so a caller that runs it without a shell, as Go's exec, Node and `go build` do, gets it run) the guard writes to `<checkout>/.aimebu/guard/git` — a path the checkout already ignores (`info/exclude` carries `.aimebu/`, and each
worktree's `.aimebu/.gitignore` ignores everything), so it never shows in `git status` and can never be committed — and puts first on the
agent's `PATH` (native turns and native `run_command` jobs; `gitShimEnv`). The shim resolves the repository the invocation acts on (global options
parsed from an allow-list — `-C`, `-c`, `--config-env`, `--git-dir`, `--work-tree`, `--namespace`, `--super-prefix`, `--attr-source`,
`--exec-path` (with its optional `=` value) and `--list-cmds=<value>`, and the named valueless ones (`-p`, `-P`, `--paginate`,
`--no-pager`, `--bare`, `--no-replace-objects`, `--no-lazy-fetch`, `--no-optional-locks`, `--no-advice`, `--literal-pathspecs`,
`--version`, `--help`, `-v`, `-h`, `--html-path`, `--man-path`, `--info-path` and the like), everything passed on to the git it execs
but `-C`, which the shim's own `cd` applies; an option the allow-lists do not name is
refused instead of shifted as valueless, because one that really takes a value would leave its value as the subcommand and every gate would
classify the wrong word; an inherited `GIT_DIR` or a `--git-dir` steers the common-dir probe, the alias probe and the working-tree probes
too, and a git dir the command names that does
not answer is refused, never passed through; every path the gates compare is canonicalised — an existing directory through `cd -P`, a final
symlink through a bounded `readlink` loop, anything else through its nearest existing ancestor, and a path that carries a `..` or `.`
segment behind a component that does not exist yet cannot be resolved up front and fails, so a `..` segment or a symlink cannot steer the
comparison) and refuses the
tree-writing subcommands — `checkout`, `switch`, `restore`, `reset`, `merge`, `rebase`, `revert`, `cherry-pick`, `am`, `clean`, `rm`, `mv`,
`commit`, `add`, `stage`, `pull`, `apply`, `update-index`, `read-tree`, and every `sparse-checkout` form but the read-only
`list` — before git runs, when the tree is the project's main checkout, even when that main checkout is the agent's own
`AIMEBU_GUARD_CHECKOUT` (an agent without a worktree; only a linked worktree, whose git directory differs from the common one, is exempt),
so the files and the index stay exactly what they were. The refusal names a scratch worktree, `git worktree add <tmp> <sha>` (detached),
or a temporary clone; `git worktree add` from the agent's own main checkout is allowed because the hook sees its HEAD creation as such (above),
not because the shim marks it. One subcommand is refused earlier still, before the checkout identity is resolved and in every checkout the
agent works in, its own worktree and a repository of its own included: `git stash`, in every subcommand form (`stash`,
`stash push/save/pop/apply/drop/clear/list/show/branch/create/store`), also behind leading options (`-C`, `-c name=value`,
`--git-dir`), through an alias that resolves to it, and for a reviewer like for a worker — the stash is shared by every worktree of the
repository, so no checkout identity can make a stash entry safe to push or pop; the refusal names what to do instead (commit a WIP on
your own branch, `git archive <rev> | tar -x -C <scratch dir>` for a pristine copy, `git show <rev>:<path>` for one file). It resolves
the remaining subcommand through its aliases (command-line `-c alias.x=...` and `--config-env`, and the repository's
`alias.*` config — the alias probe carries a `--git-dir` the command names, so a repository-config alias is seen even from a directory
with no repository of its own, matching where the caller's git would read it) before classifying, and an alias that starts with `!` runs a shell — whose git is real git past the shim, since git puts
its own exec path first on `PATH` while an alias runs — so the shell alias is refused in the first alias loop, before any pass-through:
from the agent's own worktree, under the reviewer mark, from a directory with no repository of its own, and in the main checkout alike. A
non-shell alias that resolves — through chains — to `config`, `init`, `clone`, `remote` or `submodule` is refused in that loop too: the
gates below classify
those subcommands by the arguments the caller typed, and the arguments an alias body carries are ones the gates never saw, so the alias is
refused instead of run with hidden arguments (how `git -c 'alias.cb=config core.bare true' cb` wrote the common config), and the refusal
names the underlying command to run typed out; aliases to every other subcommand still run. Both alias loops follow at most five hops and
fail closed at the cap: a chain still unresolved when the cap is reached is refused, because the caller's git would expand the rest of the
chain itself, past the shim. The limits of the alias handling are known and accepted for now: the resolver splits the alias value on the
first space, so it is not `split_cmdline`-faithful — a quoted, tabbed or backslashed first word of an alias value, and an alias name that
collides with a builtin, are not seen as `config`/`init`/`clone` — and a command that names the protected repository through
`--git-dir`/`GIT_DIR` can still run any subcommand outside the gated ones (for example `tag`). Still outside the model entirely: git invoked
past the shim (calling the real git binary directly, or reordering
`PATH`), and `HOME` pointed at the protected `.git` (a `--global` write lands in the repository). An
index named through `GIT_INDEX_FILE` is refused when it is not the current checkout's own, so a command run in the agent's worktree cannot
write the main checkout's index through the variable.

Past that check the shim adds four repository-wide gates, for everything that resolves into the protected repository — the main checkout or
any of its linked worktrees — because the common config is one file every worktree shares: a config write from any worktree lands in the
main checkout's `.git/config` and changes git's behavior everywhere at once (one such write set `core.bare = true` there and broke every git
command in the main checkout; the writer was not proven, and a scratch directory with no `.git` of its own under a worktree is one route,
because `git config` there walks up to the worktree's common config). The gates run before the per-checkout allow-lines, since a write from
the agent's own worktree reaches the shared files all the same. First, every `git config` write whose target is the protected common config
is refused before git runs — the default set form (`git config name value`), `--add`, `--replace-all`, `--unset`, `--unset-all`,
`--rename-section`, `--remove-section`, `--edit`, and a `--file` whose target resolves into the git dir — canonicalised so `..` and a
symlink cannot steer it, with a final symlink to a file resolved too, and the same file by device and inode (`-ef`) counted as the common
config whatever the path spelling: the common config file itself, or any path inside the git dir for the `core.*` keys below — while
`--global` and
`--system` write outside the repository and stay allowed as long as `GIT_CONFIG_GLOBAL`/`GIT_CONFIG_SYSTEM` do not name a target inside the
git dir (one that does — by canonical containment or by identity — is refused, because the environment can point the allowed scopes at the
protected config; a deliberate
`HOME=<main checkout>/.git` is outside the model, which the docs say rather than calling the scopes harmless), `--worktree` writes the
per-worktree config and stays allowed, and every read (`--get`, `--get-all`, `--get-regexp`, `--get-urlmatch`, `--get-color`,
`--get-colorbool`, `--list`, `-l`, the flagless one-positional get form, and git 2.98's `config get` and `config list` subcommands) stays
allowed; the shim parses the subcommand's arguments for the action, the key and the scope — the git 2.98 `config
set/unset/add/replace-all/rename-section/remove-section/edit` subcommand forms are classified as the writes they are, and an option whose
value is missing (`--file`, `--blob`, `--default`, `--type` with nothing after it) is refused rather than looped on or passed through — and
the refusal names `--global`, a `-c key=value` argument or a `--file`
outside the repository as the ways to set a value. Second, a write of `core.bare` or `core.worktree` is refused on any route into the
protected repository's config files, whatever the current `core.bare` value is — default, `--local`, `--worktree`, or a `--file` inside the
git dir — and every positional of a write on a protected route is scanned for the two keys, so an unrecognized value-taking option (say
`--type bool` before the key) cannot mislabel the key past the check; those two keys decide what the main checkout's working tree even is
(the refusal leaves the fix to the person; an agent cannot unset the key either). Third, `git init` and `git clone` are refused when the
git directory they would use resolves into the protected git dir: an explicit `GIT_DIR` or `--git-dir` inside it, a `--separate-git-dir`
inside it, a `--bare` or `--mirror` target that is the git dir or the main checkout itself, a re-init of the main checkout or of one of its
worktrees, or a clone into a directory inside it — every target canonicalised, one that cannot be resolved up front (a `..` segment behind
a part that does not exist yet, or a symlink loop) refused rather than counted either way — while
the value-taking options the subcommands carry (`--branch`, `--reference`, `--reference-if-able`, `--object-format`,
`--ref-format`, `--ref-storage-format`, `--object-storage-format`, `--revision` among the rest, in their separate and `=` forms) are
consumed, so `git clone --branch <name>` and `git init --ref-format <name>` are not falsely refused; a plain
`git init` in a scratch directory that is not inside the protected git dir (under a worktree, say) creates a repository of the agent's own
and is fine, and a config write inside that new repo is the agent's own business. A target the parser cannot pin down (more positionals
than the subcommand takes, or one it cannot resolve) is refused with a message that says plainly which of the two happened, rather than
guessing at where the git directory would land. Fourth, the write forms of `git remote` and `git submodule` are refused for the same shared
file: `remote add`, `set-url`, `set-branches`, `rename`, `remove` and `rm`, and `submodule add`, `set-url`, `init`, `update`, `sync` and
`deinit` are refused (`remote.<name>.url`, `submodule.<name>.url` and their friends live in the common config for every worktree), and the
owner pushes from
the main checkout, so an agent changing a remote or submodule URL there could redirect his push — the refusal names that reason and says to
tell the person in the home room if the change is what the task needs. Two conservatisms are known and accepted: bare `submodule update`
without `--init` does not write the common config, but `--init` does, and the gate does not parse arguments, so the word alone is refused;
and `submodule init` is refused the same way. `submodule set-branch` is allowed: it writes `branch = <name>` into the working tree's
`.gitmodules` file, not the common config, and `.gitmodules` is a tracked file a worktree commit can carry, the same class of write the
per-checkout rules already govern. The gate sits with the others, before the per-checkout allow-lines,
so no route (the main checkout, a linked worktree, `--git-dir`, `GIT_DIR`, `-C`) reaches real git first, and the first word after the
subcommand that is not an option decides (git remote's only pre-subcommand options are the valueless `-v`/`--verbose`, and the write words
come first in every form the two subcommands take). Every read stays allowed — `remote`, `remote -v`, `remote show`, `remote get-url`,
`remote update`, `submodule status`, `submodule foreach`, `submodule set-branch` — as does the same write in a repository that is not the
protected one, and an
alias that resolves to either subcommand is refused outright like the other gated ones. Known out-of-scope writes that remain: `submodule
absorbgitdirs` relocates a submodule's git dir into `.git/modules` without touching the config, and the read-classified `submodule foreach`
runs its shell command in each submodule's own repository — neither reaches the common config the gate protects. Also still outside this
gate, each accepted rather than closed: `git push -u`, `git branch -u`, `git checkout --track` and `git worktree add --track` write
`branch.<name>.remote` and `branch.<name>.merge` into the common config — they never write `remote.<name>.url`, so they cannot redirect a
push by themselves (a config gate write, which the earlier gates cover, would be needed for that); the internal plumbing `git
submodule--helper add` is not gated (the public `git submodule add` is; a caller invoking the helper by name is git-invoked-past-the-guard
territory); and a spoofed environment `GIT_DIR=<other>/.git GIT_COMMON_DIR=<main>/.git` can point the classification at another
repository's git dir while reading the protected common one, which is out of the model — the guard is a slip guard, not a boundary. And defensively: when `core.bare` is set in the common config, the main
checkout stops having a working tree as far as git is concerned, the working-tree probes the rest of the guard builds on
(`rev-parse --show-toplevel`) fail there, and the shim would fall open and run every command unguarded, the tree-writing ones included. It
refuses every command instead, from the main checkout and from every linked worktree, with a message that names the state and says to tell
the person in the home room, and keeps only the read of that one key alive — `git config --get core.bare` (and `--get-all`, and git 2.98's
`config get core.bare`) still runs, from
any of the repository's checkouts, so the broken state itself stays visible and the message an agent sends carries the fact rather than a
guess. The common-dir probes are the ones that still answer when `core.bare` is set, so the refusal is reached; a probe that fails is
answered by the classification the guard already has (a git that cannot tell refuses nothing), not by the defensive state. The shim finds the real git by searching `PATH` with every aimebu shim directory removed
— its own and any other guard directory, recognized by the `aimebu_git_shim()` marker line in its `git` file, not by the path a caller knows —
so two guard directories on `PATH` can never treat each other as the real git and recurse (never a
baked-in host path: a Docker container has no `/opt/homebrew`), and it fails closed with a clear message when it finds none. Before it execs
the real git it hands its children `AIMEBU_GUARD_DEPTH` one level higher; a shim that finds 16 or more, or a value that is not a number,
refuses with a recursion message before git runs, so a second guard shim on `PATH` cannot form an endless chain, and a value an agent sets
only ever causes that refusal, never a bypass. `gitShimEnv` also drops every guard directory
already on `PATH` (the same marker line) and puts its own first, so exactly one shim stands in front of git. It fails closed
too when `AIMEBU_GUARD_CHECKOUT` is unset or empty: the shim's classification is built on the checkout it must protect, and
`CheckoutGuardEnv` always sets it in the same environment that puts the shim on `PATH` (native `gitShimEnv`; a Docker job gets it in
`HARNESS_DOCKER_FORWARD_ENV`, exported on the command line by `exportForwardedEnv`), so a missing value means the environment was stripped —
the shim then refuses up front, naming the variable, instead of resolving the agent's checkout to the caller's own tree and running git
unguarded (the test helper `internal/testenv` strips the guard variables and the shim's directory from `PATH` for tests; a process that
keeps the shim but loses the variable gets the explicit refusal). Past that check the shim does not read the variable: `gitShimScriptFor`
(internal/adapter/gitshim.go) writes the agent's checkout into the script, which assigns it over any value the environment carries, so a
value the agent sets to the main checkout is ignored. The shim is a slip guard: an agent that unsets its git config variables or drops the
shim from `PATH` is past it, and so is one that edits `<checkout>/.aimebu/guard/git` in its own worktree. A non-lead agent loses
the main checkout, its own included (a dispatcher has no worktree, so its `AIMEBU_GUARD_CHECKOUT` is the main checkout): a linked
worktree of the project, the agent's own or another's, and every repository of its own go through, as does every read — the stash refusal
above is the one rule that reaches every checkout the shim sees. A reviewer (`AIMEBU_GUARD_REVIEWER`) loses every working tree of the project's repository but its own — its own counting only when it is a linked worktree the server's own-worktree fact grants (`AIMEBU_GUARD_OWN_WORKTREE` unset or exactly `1`; any set value other than `1` — a `0`, an empty one, garbage — closes the exemption, the swept reviewer's shared worktree included), never when it is the project's main checkout — like the reviewer's hook. A
Docker `run_command` job gets the shim as a `PATH` prefix the supervisor exports at the start of the job's command line
(`exportForwardedEnv`, internal/supervisor/commands.go, from `AIMEBU_GUARD_SHIMDIR`), because a launcher's session refuses to forward
`PATH` itself. A Docker turn's launcher is given `HARNESS_DOCKER_PATH_PREPEND=<shim directory>` in its own environment
(`CheckoutGuardEnv`, internal/adapter/checkoutguard.go), set only for guarded agents (a lead gets none) and never named in
`HARNESS_DOCKER_FORWARD_ENV` (whose names reach the container's harness): a harness-docker launcher that supports the variable puts it in
front of the container's `PATH` for the session, so the turn's own git is shimmed too; a launcher that does not know the variable ignores
it, so aimebu needs no version check. The shim is written into the checkout before the launcher's environment is built, so the directory
exists when the session reads it. A native agent that calls git by absolute path, unsets its
environment or drops the shim from `PATH` is past it: like the hook, this is a slip guard, not a security boundary.

A reviewer gets a stricter hook and a checkout of its own. The aimebu-server gives an agent whose role is the reviewer role, or extends it
(`Store.RoleIsReviewer`), a git worktree made for it when it is spawned into a task room (`<project>/.aimebu/worktrees/<room-id>-<name>`, branch
`aimebu/<room-id>-<name>`, from the room's base ref: the same worktree an agent gets for a session copy), instead of the room's shared worktree, which
is the worker's. When none can be made and the folder could not hold a worktree at all (the project's worktree mode off, the
folder not a Git root, or the machine's supervisor predates worktree support) the reviewer shares the room's checkout and the server logs why — the room's own `project_folder`
decision alone never allows the sharing, so a stale one in a project that can hold worktrees refuses like any other, and a
validation the supervisor cannot answer (it is disconnected, did not answer in time, or refuses otherwise) refuses the reviewer
too instead of failing open: only the never-worktree reasons the automatic worktree's fallback keeps (`autoWorktreeFallback`) allow the sharing; where a worktree could be made, the
spawn is refused with 409 `reviewer_checkout_required` instead (docs/contract.md, the spawn's reviewer rule), so a reviewer is
never silently seated in the project's main checkout — and a resume that would put one back there is refused the same way on
every activation path (a person's control resume and a lead's `resume_agent` alike, both under the agent's own worktree lock,
and a lead's resume answers another project's agent with its 404 before the refusal says anything). The paths that turn an
agent active without that refusal — a delivery to an already-active agent, and the automatic unpauses (a recovery decision, a
boundary approval, a switch) — are left as they are; a later resume of one of those agents is refused like any other.

A spawn request that fails after making that worktree rolls it back, and the rollback never uses force: the removal runs
without it under the same keep rules a manual removal applies (docs/cleanup.md, the failed-request rollback), and the
worktree guard is asked first, so a checkout an active agent or queued command works in, a record of another room owns (the
spawning room's own records are exempt — the name is fresh to the request, so a same-room record can only describe the
folder the request itself just ensured), or one the guard cannot answer about is retained, not removed. A retained checkout keeps its branch and its folder, and the reason it
was kept is logged once in the server log; the next request for the same name ensures the worktree from its branch again
(an ensure finds the checkout on the right branch and answers it as it stands), so a checkout still on the branch is
reused, never re-created over. A checkout kept because its `HEAD` left the branch is the exception: the ensure refuses it
with `branch_conflict`, so the next request answers 409 `worktree_unavailable` until the folder is put back on the branch
or removed by hand.
The git guard's environment names whether the checkout is the reviewer's own worktree folder (`AIMEBU_GUARD_OWN_WORKTREE`,
set from the S→M `deliver`'s `agent_checkout_is_own_worktree` — a tri-state: a newer server sends it on every delivery,
`false` included — and for a `run_command` job from the frame's field of the same name with the agent's last admitted
delivery as the fallback, and left unset for a delivery from an older server or an agent this supervisor has no delivery
for, the hook's permissive fallback): a fact the guard's hook and shim read for the reviewer's own-checkout exemption. The exemption
stands while the variable is unset — the permissive fallback for a delivery from an older server, an agent this supervisor has no
delivery for, or an older supervisor, unchanged — or while it names exactly `1`; any set value other than `1` (a `0`, an empty one,
garbage) closes it, so the gate reads `= 1` and never fails open on a value it does not know. When the variable names `0` the server
has said this checkout is not
the reviewer's own worktree (a sweep pointed the reviewer back at the room's shared worktree), so nothing is exempt there: the
reviewer's own linked worktree, the room's shared one and the project's main checkout are all refused, and both halves (the hook and
the shim) apply the same rule and tell the refusal of the fact-denied linked worktree apart from the main checkout's. The stricter hook is chosen by role lineage: the S→M `deliver` carries `agent_is_reviewer` (decided by role lineage, as `Store.RoleIsReviewer` does, so a
custom role extending the reviewer role under another key is included), which the supervisor puts on the turn spec; a supervisor that gets no field
falls back, for an absent field, to the role key in the turn context (`adapter.IsReviewerRole`: `reviewer` or `*-reviewer`), which covers an older server, and an older supervisor ignores the field. The hook refuses a move of `HEAD`
or a branch in every working tree of the project's repository that is not the reviewer's own — the reviewer's own counting only when it is a
linked worktree of the project's repository the own-worktree fact grants (the variable above is `1` or unset; any path; the hook tells a
linked worktree apart by its git directory differing from the common one): when the reviewer was given no worktree of its own, or a sweep sent it back to the
room's checkout, its checkout may be the project's main checkout, where the same refusal applies and a HEAD-only move (`checkout --detach`,
`switch --detach`, a reset) is caught too, not only a `refs/heads/*` one — a linked worktree (the worker's) included, where the
ordinary hook refuses only the main checkout, and it names the reviewer's own checkout and `git checkout --detach <commit>` as the way to move it.
Even in its own checkout a branch that another worktree of the repository has checked out stays refused: low-level plumbing (`git update-ref
refs/heads/<branch>`) does not check worktree ownership the way `git branch -f` does, so the hook looks the moved branch up in `git worktree list`
itself and refuses when another checkout holds it; `HEAD` and a branch checked out nowhere still move there.
`git worktree add` run by a reviewer is refused too (it writes the new worktree's `HEAD` from inside it); scratch work goes in a copy
(`git archive <rev> | tar -x -C <scratch dir>`) or a clone of its own checkout under a scratch directory, which has a git directory of its own and is never refused. The held-branch and held-tag rule applies as for everyone. The hook sees ref moves only: a reviewer's
file edits and `git add` in the worker's worktree are not stopped (no sandbox exists where the reviewer runs), but nothing it writes there can be
committed, and its working directory is not the worker's tree. A reviewer's delivered role text states all of this (`reviewerCheckoutRule`), the detach instruction gated on an own linked worktree and the main-checkout and scratch-copy fallback spelled out. A
reviewer's `run_command` jobs get the reviewer's hook too: a job frame carries no role and no reviewer flag, so the aimebu-supervisor remembers, per agent,
whether the agent's last admitted delivery named it a reviewer (`Client.noteReviewer`, internal/supervisor/commands.go; a delivery that admission refuses
records nothing, and `forgetAgentKey` drops the entry) and `commandGuardSpec` sets `AgentIsReviewer` from it. The memory is in the supervisor's process
only, and a turn can begin on the instance a supervisor swap replaced, so an agent this instance has no delivery for is guarded as a reviewer until its
first delivery here: the reviewer's hook refuses only ref moves outside the agent's own checkout, so an unknown worker's job loses only a scratch
`git worktree add` (and any other move in another worktree) for that short while; a lead's job stays exempt (`agent_is_lead`).

Leads are exempt from this guard and from the author check below (a lead fast-forwards master in the main checkout and commits under its own
identity; the author check is the one commit check leads do not get, while the commit guard's server hooks below still apply to them): the
delivery carries the lead capability its role row names (`cap_is_lead`, as `agent_is_lead` on the S→M `deliver`, which the supervisor puts
on the turn spec). `DeliverFrame` and `Frame.Delivery` carry that flag and `agent_is_reviewer` across the wire, including a resumed or warm
turn; a context that names the `lead` role key is exempt too, which a supervisor that gets no field falls back to; an older
supervisor ignores the field. Dispatchers and every other role are guarded, a dispatcher's own main checkout included (it has no
worktree). A turn with no agent (a probe) and a diagnostic turn get no guard. A git older than 2.54 ignores the variables, so the adapter runs
`git --version` once per machine (native) or per launcher (`HARNESS_DOCKER_RUN_COMMAND`, Docker); the probe runs synchronously
on the agent's first turn for that machine or launcher, and its answer is cached after it. When the version is known and older it adds
no guard (the author check and the commit guard below included), logs `adapter: the git guards (main-checkout, author, commit) are not active for agent <id>: <reason>`,
and writes one notice per agent to the conversation log. A version that cannot be read counts as new enough (the guard is set; an old git
ignores it). The guard stops an
accident, not an agent that unsets its own environment.

A `run_command` job gets the same guard: the aimebu-supervisor builds the same
environment from a turn-like spec at each job's start (`commandGuardSpec`,
internal/supervisor/commands.go), with the agent's own checkout and, for a Docker
job, the launcher's command and the checkout as the container sees it, so the hook's
`AIMEBU_GUARD_CHECKOUT` is the path git inside the container runs under and the git
version is probed in that container, once per launcher, like a turn's. A lead's job is
exempt exactly as the lead's turns are: the server tells the supervisor with
`agent_is_lead` on the `command_run` frame, from `cap_is_lead` of the calling agent's
role row — the leader's release-gate job moves worktrees in the main checkout. A job
that comes with no flag (an older server) stays guarded: jobs fail closed. A job gets
the checkout guard and the author check (both need no server key or agent key: they
are the same non-lead block of `CheckoutGuardEnv`), so a commit inside a non-lead
`run_command` job whose author differs from the checkout's configured Git identity is
refused like a turn's. A job does not get the commit guard: its hooks authenticate as
the agent, and a job carries none of the agent's keys (docs/contract.md, `command_run`),
so a commit made inside a `run_command` job is not checked against the owner's
prohibited-substring list — a commit that needs that check belongs in a turn, where the
agent's own Bash runs with the full guard.

## Commit guard

The owner's prohibited-substring list used to live in briefs and in the owner's own pre-push hook, so a slip was found late. The same
injected git config as the main-checkout guard (`adapter.CheckoutGuardEnv`, internal/adapter/checkoutguard.go; the commit-guard hooks
themselves are in internal/adapter/commitguard.go) also defines the commit guard's `commit-msg` and `pre-commit` hooks
(`hook.aimebu-commit-msg.*`, `hook.aimebu-pre-commit.*`) in every agent's process, native and Docker, leads included (the lead
exemption of the checkout guard is about a different concern), whenever the turn has agent access (a turn that cannot reach the server as
the agent gets no commit hooks). That same injected config defines the author check's own `pre-commit` hook (`hook.aimebu-author.*`) for
every non-lead agent, native and Docker; it needs no server access or agent key, and it is the one commit check leads do not get. The
owner's own hooks keep running. A `run_command` job carries no agent key and so no commit guard: its git commits are not checked against
the prohibited-substring list (the main-checkout guard section above names the rule), but a non-lead job does carry the author check.

- **The author check** (`hook.aimebu-author.*`, a third hook in the same injected config, `authorGuardHook` in
  internal/adapter/checkoutguard.go) refuses a commit whose author differs from the checkout's configured Git identity. Git resolves the
  author before `pre-commit` and exports `GIT_AUTHOR_NAME`/`GIT_AUTHOR_EMAIL`, so this one hook catches `--author`,
  `GIT_AUTHOR_NAME`/`GIT_AUTHOR_EMAIL`, `-c user.*`, `-c author.*` and `GIT_CONFIG_*` overrides. The checkout's configured identity is
  what `git -c user.useConfigOnly=true var GIT_AUTHOR_IDENT` prints in the hook's working tree after unsetting `GIT_AUTHOR_NAME`,
  `GIT_AUTHOR_EMAIL`, `GIT_AUTHOR_DATE`, `GIT_CONFIG_PARAMETERS` and `GIT_CONFIG_COUNT`; the hook compares that with its own
  `git var GIT_AUTHOR_IDENT`, stripping the two trailing date/timezone fields from both and comparing the rest byte for byte. It covers
  every working tree of the project's repository — the main checkout and every linked task worktree, because the comparison is of the
  common Git directory (`rev-parse --path-format=absolute --git-common-dir`) by file identity — since that is where agents commit. A
  scratch repository or a clone has a common Git directory of its own and is never refused. An unset identity passes: when no file
  configures both name and email the reference call fails or prints nothing (a plain commit cannot succeed there anyway). Leads are
  exempt and get no `hook.aimebu-author` config key at all: the author check is the one commit check leads do not get, while the commit
  guard's server hooks still run for a lead turn with agent access. `run_command` jobs get the author check too (the same non-lead
  `CheckoutGuardEnv` block; it needs no agent key), so a non-lead job's foreign-author commit is refused like a turn's. A refusal names
  both identities: `aimebu: refused: the commit's author "<got>" is not this checkout's configured Git identity "<want>"; commit
  without --author, GIT_AUTHOR_* or -c user.*/author.* (for an amend add --reset-author).` An amend keeps the original commit's author,
  so amending a foreign-authored commit is refused and needs `--reset-author` (or an `--author` that matches the configured identity).
  Only the author is checked; the committer (`GIT_COMMITTER_*`, `-c committer.*`) is out of scope. Limits: like the commit guard this is
  a slip guard, not a security boundary: `git commit --no-verify` skips it, an agent can unset its environment, and commands that create
  commits without running `pre-commit` (a `git cherry-pick` replay, plumbing such as `git commit-tree`) are not checked.
- **The hooks do no matching.** They are POSIX sh, `git`, `curl`, `mktemp` and `cut`: the `commit-msg` hook posts the message file, the
  `pre-commit` hook posts `git diff --cached -U0`, to the server's `POST /api/agent/commit-guard` (docs/api.md) as the agent. The agent's
  own `AIMEBU_AGENT_KEY` goes in a header file, never an argument list; `AIMEBU_COMMIT_GUARD_URL` is the server address as the agent's
  process reaches it (a container gets the launcher's address, or `host.docker.internal` for a loopback server). Both variables are
  forwarded to a Docker launcher by name. One Go matcher (internal/commitguard) therefore serves every platform, and the pattern file never
  enters a container.
- **Pattern file:** `commit-guard-patterns` in the server's config directory (`AIMEBU_CONFIG_DIR`, default `~/.aimebu`), or the path in
  `AIMEBU_COMMIT_GUARD_PATTERNS` in the server's environment. One case-insensitive regular expression per line (Go's `regexp` syntax,
  which holds what an extended expression needs); `#` comment lines and blank lines are ignored, white space around a line is trimmed.
  No file, or one without a pattern, means no check at all. The server reads the file at each check, so an edit needs no restart. It is
  the owner's local file and is never committed (it contains the words it forbids).
- **Project patterns:** each project also has its own list in its settings (Project settings, "Commit guard"; `commit_guard_patterns` in
  `PUT /api/projects/{project}/settings`, stored in `settings_project`): the same format, one regular expression per line, `#` comments
  and blank lines ignored. A check runs the union of the server file and the calling agent's project's list, so a project's words can
  be forbidden for its agents alone without blocking any other project. Each line is validated on save: a line that does not compile is
  refused with its number (`line 3 is not a valid regular expression: ...`) and nothing is stored. An empty setting adds nothing, so a
  project that does not use it is checked exactly as before. A setting that no longer compiles (a hand-edited row) fails closed like a
  broken file. The matching is case-insensitive by default; `(?-i)` on a line makes that line case-sensitive.
- **`message`** checks the commit message (the editor's `#` lines and anything under a scissors line are not the message); **`staged`**
  checks only the lines the staged diff adds, never context or removed lines, and never file names. Matching is per line.
- **The refusal** names the text that matched, where, and which pattern matched by its place (`server file line N` or `project setting
  line N`), and says to reword or remove it. It never prints a pattern or the list. A message
  hit prints `commit guard: refused: the commit message contains "<text>" (pattern: <place>): reword or remove it. This check is a slip guard, not a security
  boundary.`; an added-line hit prints `commit guard: refused: the added line <file>:<line> contains "<text>" (pattern: <place>): reword or remove it. ...` with the
  same ending.
- **A match of the empty string never counts.** A pattern that only matches nothing (`a*`) is a no-op, and one that can also match text
  (`x|`) still refuses on that text and names it. This is knowing, not a gap to fix.
- **The pattern list is not secret from the instance's agents.** The route tells any active agent which substring of what it sent matched, so an
  agent can probe the list one commit text at a time. That is accepted: the guard stops a slip, and there is no rate limit.
- **It fails closed.** A pattern file that exists but cannot be read, or holds an expression that does not compile, refuses the commit with
  "commit guard: the owner's pattern file does not compile (or cannot be read); tell the person in your home room", naming no pattern and
  never telling the agent to edit a file it does not own. A server that cannot be reached (or refuses the key) refuses it with "commit
  guard could not reach aimebu (...); tell the person in your home room", and a text over the route's limit with "commit guard: the text to
  check is too large; tell the person in your home room". The hook removes its temporary directory with a `trap`, however it ends.
- **Too-old git** (before 2.54): no guard at all (the author check included), with the notice of the main-checkout guard above.
- **Limits:** `git commit --no-verify` skips both commit-guard hooks and the author check, and an agent can unset its environment. This is
  a slip guard, not a security boundary; the owner's pre-push hook stays the last line. Pattern syntax is Go's, not POSIX's, in the rare
  case they differ.

## Command guard

A command an agent runs inline in its harness's bash tool runs in that tool's own process group and pipe, so a command that never returns
hangs the turn: two agents ran `timeout -k 10 300 cargo test ... | tail -8` inline, the test binaries outlived the timeout and held the pipe
open, and each turn ran into its 1h30 cap (about three worker-hours). A brief asking for `run_command` did not hold, so the guard is
generated from a project setting and carried by the harness itself.

- **The setting.** `command_guard_patterns` in the project settings (`PUT /api/projects/{project}/settings`, docs/api.md; Project
  settings, "Command guard"), stored in `settings_project` (migration 197). Like the project's commit-guard list it is one pattern per line,
  `#` comment lines and blank lines ignored, white space around a line trimmed, at most 32 KiB; an empty setting ships nothing enabled, and a
  new project starts empty. The store reads the text on every turn (internal/commandguard) and carries the patterns on `AgentSpec` to the
  supervisor, which holds no project settings of its own.
- **The dialect.** A pattern is an anchored glob over the WHOLE command string: `*` matches any run of characters, everything else is a
  literal, and there is no regex, no escape and no case folding. `*cargo test*` refuses `timeout -k 10 300 cargo test ./... | tail -8`;
  `cargo test` refuses only that exact command. A pattern is matched as the harness reports the command, with nothing trimmed. The refusal is
  the same sentence everywhere: "This command is blocked in the bash tool by the project's command guard; run it through the aimebu
  run_command tool."
- **Normal turns only.** A correction or diagnostic turn may not act (its harness denies bash), so the guard text is generated for a normal
  turn and never for those: a second rule that disagreed with the harness's own denial would be worse than none.
- **The carriers, one per harness.** Each harness gets the guard the way that harness can take it, and each has its own limit:
  - **OpenCode:** the patterns become the keys of `permission.bash` in the inline `OPENCODE_CONFIG_CONTENT` document, each `"deny"`, and
    never a catch-all `"*"` key (the last matching rule wins, so one `"*"` would swallow the rest). OpenCode matches the pattern against the
    whole command string, the same dialect. A denied call fails inside the tool before the process starts, and the model reads the refusal as
    the tool's error. The map is asserted in a test; if the `opencode` binary is installed a test also asks `opencode debug agent build`
    what it resolves, in an isolated HOME with no model call.
  - **Pi:** one generated extension, `aimebu-command-guard.ts`, is written into the turn's private agent directory (a real file, which the
    Docker layer leaves alone and which is loaded with `--extension`, on native and Docker turns alike, by the path the harness sees). It
    blocks a matching bash call through the `tool_call` hook (`{block: true, reason: <refusal>}`) and, whatever the project's patterns, gives
    a bash call whose model named no timeout a default of 600 seconds, so an inline command that never returns ends in ten minutes instead.
    The file is written on every normal turn, so a changed setting reaches a warm process on its next turn.
  - **Codex:** a per-turn `PreToolUse` hook. The turn's private runtime directory gets a `command-guard/` pair — `hook.sh` (0700) and the
    pattern snapshot (`patterns`, 0600) — and the launch passes the hook in with `-c "hooks.PreToolUse=[{matcher=\"*\",hooks=[{type=\"command\",
    command=\"sh '<path>'\"}]}]"`, so nothing outside the turn's own runtime is touched and nothing is written into a person's shared
    `CODEX_HOME`, on a native or a Docker turn alike. A runtime directory an older build prepared can still carry the execpolicy rules file
    that build wrote into it (`rules/aimebu-guard.rules`, which Codex keeps reading), so every prepared turn deletes that file and removes
    the `rules` directory when the deletion leaves it empty, whatever the turn's mode or guard setting. The hook posts the command the
    harness hands it to the server's
    `POST /api/agent/command-guard` with the turn's agent key (an environment variable, never an argument) and the snapshot, and turns the
    answer into the PreToolUse refusal. The server parses the command with a POSIX shell parser (internal/commandguard/shell.go) over every
    string the shell could run — the raw text, each segment between separators, and the canonical simple commands behind wrappers
    (`env`, `sudo`, `command`, `exec`, `nohup`, `xargs`, `nice`, `stdbuf`, `ionice`, `setsid`, `flock -c`), assignment prefixes, chains,
    pipes, subshells, `if`/`while`/`for`/`case` bodies, redirections and nested `sh -c`-style scripts and command substitutions — and answers
    `allow` or `deny` — for a command it cannot parse, `unparseable: <reason>`, which the hook denies with the parse failure and its reason
    instead of the generic one; the reason is the guard's own vocabulary for why the parse stopped, never the command text — so the wrapper
    forms a prefix rule could not see through are now parsed instead of skipped, and `timeout` stays
    visible so `timeout -k 10 300 *` still matches. A command the parser cannot see through is refused (fail closed), and so is everything the
    hook cannot get an answer for: a hook that cannot reach the server, cannot authenticate, or carries no snapshot refuses the command
    rather than pass it.
    Hook trust: a hook that comes from outside the person's config is not trusted by Codex, and an
    untrusted hook is silently not run — so the guarded turn bypasses hook trust for itself, with
    `--dangerously-bypass-hook-trust` on a cold `exec` turn and `bypass_hook_trust` in the warm session's
    `thread/start` and `thread/resume` (and the manual compaction's `thread/resume`); the snapshot and the
    hook are hashed into the warm fingerprint, so a changed guard ends the warm process instead of outliving
    its turn.

    Version: the hook shape and the flags are probed against 0.180.0 (`tool_name` is `Bash`, `tool_input.command` is the
    raw string, the hook inherits the turn's environment, and the deny JSON `{"decision":"block","reason":…}` stops the call
    and reaches the model as the blocked tool call's output — the `hookSpecificOutput` permissionDecision shape also stops the
    call, but the model never sees the reason); a harness older than that takes no hook and the guard does
    not apply there. `write_stdin` text bypasses hooks, and an agent can edit files under `.aimebu` (its own runtime included) or unset its
    environment: this is a slip guard, not a security boundary, like every carrier here. Upstream tracks the standing gaps in issues
    #66013 and #69010 (`write_stdin`), open as of 2026-12-26.
  - **Claude Code:** `Bash(<pattern>)` entries appended to the normal turn's existing `--disallowedTools` value, so a denied bash call never
    starts. A changed setting changes that argument, which ends a warm process through its fingerprint. The Claude Code permissions
    documentation says a deny or ask Bash rule is checked against each subcommand of a compound command, split on `&&`, `||`, `;`, `|`,
    `|&`, `&`, and newlines, including a command nested in a subshell, a command substitution, or a control-flow body such as a `for` loop:
    a chain is therefore stopped when one subcommand matches the pattern. A prefix rule does not cover the same program invoked in another
    form: the documented examples have `Bash(rm *)` stop `rm -rf build/` but not `bash -c 'rm -rf build/'`, and `Bash(curl *)` not stop
    `sh -c 'curl ...'`. Before matching, Claude Code strips `timeout`, `time`, `nice`, `nohup`, `stdbuf`, `command`, `builtin`, and zsh's
    `noglob`, and deny/ask rules match past leading environment assignments (`FOO=bar rm ...`); `env` itself is not in the stripped list,
    so a prefix rule does not cover `env <program>`. A `*` at the end with a space and the `:*` suffix are the same prefix rule. A rule
    with a leading `*` (for example aimebu's `*cargo test*`) matches command text after those splits and strips: the docs show
    `Bash(* --version)` matching `bash -c 'echo hi' --version`, meaning the leading `*` matches across the whole command text including
    the quoted argument up to the literal tail. Whether such a rule matches text inside the quotes is unverified, and it is not a
    boundary. These are documented limits from the Claude Code permissions page, checked against how `commandGuardRules` emits
    `Bash(<pattern>)`; no running Claude Code harness was used, and the `env` wrapper and inside-quote cases are unverified.
- **Verified offline and against the real harness.** These carriers are asserted by unit tests (the generated configuration, the generated
  extension, the argument lists, the fingerprint) and, for Codex, by a real-harness test: when the `codex` binary is installed, a turn runs
  against a loopback fake Responses API with the hook installed and a loopback guard endpoint, a blocked command never runs, and the model
  reads the refusal; a Docker turn of the same shape runs behind its own opt-in gate. The other harnesses stay offline-only: whether Claude
  Code's `Bash(...)` rule holds under `bypassPermissions`, and whether a rule written with a stripped wrapper such as `timeout` matches after
  wrapper stripping, are not exercised by a test: no such test here starts a harness against a model.
- **It is a slip guard, not a security boundary**, like the commit guard. An agent can pass the same command through `run_command` (which is
  the point), rename it into a script, or use another tool; the guard makes the obvious inline slip unprofitable, and it leaves a project
  that does not set a pattern exactly as it was — except on Pi, whose extension is written even then, so every bash call still gets the
  600-second default timeout the carrier above describes.
