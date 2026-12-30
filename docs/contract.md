# Implementation contract (revision 23)

This contract defines the data model, state machines, and wire protocol.
It implements the architecture decisions and validated adapter behavior.
Implementation must cover lost acknowledgements after process start, stale
delivery after stop/reactivation, journal loss versus intact-journal absence,
delayed tool events after side effects, inbox answer versus room close, and
account switch versus new dispatch. Corrections require a verified
`no_action_mode` capability, and diagnostics require verified read-only
isolation. Migrations may reshape tables later.

Final-answer delivery checks each live prose mention of a current project
agent against membership in its message room. When every absent addressee
shares another open project room with the author, the answer commits and the
server posts a short targeted pointer in each shared room. The pointer cites
the single committed message, lets only its addressed agent read it
through the reference path, and wakes that agent; it does not grant room
history. Routing takes priority when the dispatcher reports to the leader.
If an absent addressee has no shared room, a message whose agent mentions are
all absent holds the entire candidate before publication. A message with
another present addressee still commits with a warning for an unshared absent
mention. A per-message
`force:true` bypasses this guard and does not forward a pointer. A committed
message whose live ordinary-prose mention named a live same-project agent that
received nothing — every such absent agent under `force:true`, and an absent
agent with no shared room in an otherwise deliverable message without force —
gives its author one sender-only delivery warning per answer. The warning names
each affected message `#no`, the missed agent and an actionable route, preferring
an open non-DM shared room (`post a short pointer in #room`) and otherwise
`dm_agent` or asking the lead or dispatcher to relay a short pointer. It never
quotes the original body. Its visible system placeholder is neutral and carries
no details; the full warning and its `missed_mention` wake reason stay on the
sender's private note delivery. Self mentions, revoked agents, people, room role
keys, group tags, unresolved or ambiguous tokens, code, escaped mentions, room
members and repeated tokens are not warned; a message that gets this warning
gets no `woke nobody` note, and a turn already woken by such a warning gets no
second one. Verified
no-action harnesses get one correction turn for a held answer. Other
harnesses get a targeted one-sentence system note naming the held outbox
message ID, without quoting candidate content; the receipt offers
`dm_agent` or `force:true` when no shared task room exists.
The held-answer hint names no room that the author cannot post in. A future agent toolbox room-send
tool must apply the same guard and report the missed agent and alternatives.
The answer validator resolves an `@slug` to the target room's current member first, then to a live agent.

An agent's final answer is also held when a live-prose id-shaped token
(`@agt_…`, `@usr_…`) matches no known entity, room role key, or project
login: it can only be a typo, so the hold lists each such token
with the members the room's mentions may name, each as `@<id> (name)`, through
the same held/correction path as the other validation errors (the wake note
repeats the rejection). For each unresolved token of a hold that sits within an
edit distance of two of exactly one live member's id (case-insensitively; an
exact match is not a near miss — it would have resolved), the rejection adds
`@<token> matches nobody; did you mean @<member id> (<name>)?`; a token with
zero or several near matches is named without a suggestion. The same member
list follows either way. Nothing in the answer is ever rewritten — the agent
corrects the token itself. A prefixed token that is nevertheless an exact login
of a project member (a login beginning `usr_` or `agt_`) resolves like the
unprefixed word it is, and so does a prefixed token that is a role key of the
room (`roleKeyPattern` admits such keys; a real id that exists wins over a
same-named role); only a token matching no id, no role key of the room and no
login is held as unresolved. A word-shaped `@<name>` that matches a known
person of the project who cannot read the room follows the absent-addressee rule above,
without a pointer for persons: held when nothing else is addressed, a warning
beside a present addressee, and `force:true` publishes as before. A known
person ID that names someone who cannot read the room follows the same hold,
warning, and force rules as that person's login; an addressed person also
counts as a present addressee beside an absent agent. An explicit
`force:true` covers this hold too: it skips the check entirely and commits the
message with the token as plain text, addressed to nobody — the
same escape hatch the other holds give, for the rare case where the author
means to write the token. Never
rejected, because they are not mentions: a token inside inline code, a fenced
or indented code block, or an escaped `\@`; an `@` glued to a preceding word
character (an email address); a name that matches no known agent or person at
all (a package-style name's head, a Java annotation); a group tag; and a role
key, which still addresses the agents holding it. A person's messages are
never rejected, whatever they mention.

## Project handbook

Each project has a durable handbook with fixed Markdown sections Current state,
Open backlog, Conventions, Gotchas, and Timeline. SQLite keeps a current
snapshot and append-only revision snapshots, including section, operation,
author, time, per-section last-update timestamps, and a textual diff. Prose
`Updated ...` lines are never parsed for dates. No existing file is imported. A lead role
identified by `cap_is_lead` can read and update it by section using optimistic
revisions. Only a dispatcher in a flow with a dispatcher role can read Current
state and Open backlog; workers and reviewers cannot access it. Any project
member can read the document, snapshots, and paginated history through the
user API, with no human write route. The first delivery of each new native
lead session includes the full handbook and marks it as previous-leader state
to verify; later deliveries carry an over-budget nudge when needed. Plain
prune preserves the handbook, while full prune and project deletion remove it.

Agent `handbook_get` accepts optional `section`, 1-based `offset`, positive
`limit`, and case-insensitive substring `grep`. With no arguments it returns
every visible section's name, line count, and its stored `Updated YYYY-MM-DD`
last-update stamp (falling back to the handbook update time), plus the first
50 lines per section. A section read defaults to 50
lines. A grep read returns matching lines with one adjacent line on each side,
section names, and line numbers. Every response includes `total_lines`,
`has_more`, and `next_offset`; the response is capped at 16 KiB on a line
boundary and supplies continuation instructions. A dispatcher sees only
Current state and Open backlog. `handbook_update` returns only `rev`,
per-section `line_count`, and `over_budget`. `handbook_update` takes exactly
one of `content` (replace the section) or `patch` (raw text added to the
section as is; not a diff); with a `patch`, optional `position` is `end` (the
default; the patch is appended after the section's last line, starting on a
new line when the section does not end with one) or `top` (the patch text is
put first in the section, on its own line(s)). A `patch` whose first line
matches `@@ -N[,M] +N[,M] @@` is refused with 400 `invalid_request` telling
the caller to send the plain lines as the patch and use `position:"top"` to
prepend. `handbook_update` rejects content
with a line longer than 8 KiB (400 `invalid_request`, naming the line and section);
a stored line that still exceeds the read cap is skipped with a notice and the next offset.
A lead turn gets one warning line when Current state is over 48 hours old or
Open backlog exceeds 60 lines. The
Current state age uses the stored last-update time of the Current state
section, or the handbook update time for documents that predate stored
per-section stamps.

## 1. Identifiers and ordering

- Server ids: opaque sortable `<prefix>_<ulid>` (`prj_ room_ msg_ agt_ ses_
  turn_ note_ out_ inb_ mch_ usr_ role_ att_ evt_ chk_ req_ rcv_`).
- **One global monotonic `seq`** (int64) shared by `message` and `event`
  (a convenience, not a correctness requirement), allocated from a dedicated
  transactional `seq_counter` row. Reconnect = filtered
  replay from a client high-watermark; if the gap exceeds retention or
  permissions changed, the server answers `snapshot_required` and the client
  reloads a snapshot.
- **Message numbers** (`message.no`, int64, unique): the "#N" people read, copy
  and write, and agents may name a message by. One sequence across every room,
  counted by messages alone (system messages included) from the
  `message_no_counter` row, so events never take one and a number has no gaps.
  A trigger numbers every message row inserted without a number, in the same
  transaction; the v1 import writes the v1 id as the number and raises the
  counter to the highest, so native messages continue after it. `seq` stays the
  internal order shared with events (paging, read cursors, the event stream).
  Migration 71 refuses a database that already holds messages: nothing is
  renumbered, a development database is reset.
- Supervisor-local stable output identity: `(turn_id, answer_rev, idx)`;
  mapped to `out_` ids at commit. `answer_rev` increments per correction.

## 2. Tables

Projects, rooms, people
- **project**(id, name, folder, repo_url?, gate[open|
  paused], gate_rev, control_desired[active|paused|stopped], created_at,
  archived_at?, system 0|1, team_flow_key, team_flow_rev,
  team_flow_review_pending) — `archived_at` (migration 80) is NULL for a live
  project; see §3.5b. `system` (migration 81) is 1 only for the one reserved
  project (`prj_agentdm`) that chats between agents hang off: it has no members,
  folder or agents, is never listed, and migration 82 makes triggers refuse
  changing or deleting its row and adding a member to it. Every query that
  enumerates projects filters `system=0`.
- **room**(id, project_id, parent_id?, depth, kind[home|task|lobby|dm],
  dm_key? UNIQUE, lifecycle[open|closing|closed], gate[open|paused],
  gate_rev, control_desired[active|paused|stopped], lifecycle_rev, title,
  summary?, created_by, created_at, closed_at?, team_flow_room_key,
  restricted 0|1, purpose[task|research|general], assigner_agent_id? (migration 212)) — `assigner_agent_id` is the durable owner of a task
  or routing room (NULL is owned by the project's lead); routing rooms belong
  to their dispatcher, migration 212 backfilled existing task rooms and routing
  rooms, and closing a routing room clears it. A research task room a
  dispatcher creates through the create-room tool belongs to that dispatcher
  (`assigner_agent_id` stores its id), so its track can spawn into it, add
  existing agents and close it; a research room a person or the project's lead
  creates stays unowned (it follows whoever is lead later), and task-purpose
  rooms keep the rule that a lead-created room stores the lead's id. `purpose`
  (migration 126) is
  what a task room is for and is set when it is created (`create_room`'s optional
  `purpose` defaults to `task`; a team flow's general, routing and advice rooms and a
  project's first `general` room are `general`); it is never inferred from members
  or roles, and every other kind of room keeps `task`. A task room's title can be
  changed (`room_renamed`); a routing room's rename keeps `team_flow_room_key`
  in step with the title (`routing` or a valid `routing-<name>`), an open
  routing room already holding that key answers 409 `routing_room_exists`, and
  its owner and members stay; an ordinary task room's key and restriction stay
  as they are even when its title starts with `routing-`. The home room's title is its project's name and
  changes only together with it; a project is created with
  one home room and a `general` task room beneath it (also a project the v1
  import creates; an import into an existing project fills its open `general`
  rather than adding a second one, and uses a closed `general` only for v1
  rooms that are all imported archived). A chat between two agents is a `dm`
  room under the reserved project, keyed `agents:<id>:<id>` (one per pair); it
  is the only room whose agents belong to different projects, and the agent's
  own project, not the room's, decides its dispatch gate, caps, billing and
  memory. Task rooms are flat: every task room of a project that has a home room is a
  direct child of that home room (depth 1), whoever creates it (a lead, the
  dispatcher, a worker's spawn into a new room, a flow, a person); a `parent_id`
  a caller sends is ignored. Migration 161 re-parents existing task rooms to
  their project's home room; home rooms, `dm` rooms, lobby rooms and projects
  without a home room are unchanged. Closing a room therefore never closes
  another task room. Stored `depth` is the physical nesting level (home is 0, a
  task room 1); the room-depth setting and the schema's depth cap of 5 still
  apply to it.
- **team flow** (migration 106): new projects start with an empty key and must
  choose `leader-workers`, `leader-dispatcher`, `leader-advisor`,
  `leader-advisor-dispatcher`, or `custom`; existing projects
  start `custom` with review pending. Revision guards apply. The template
  catalog carries room, spawn, join, diagram, and `core_roles` data. Applying a flow creates
  missing rooms and preserves agents, messages, and rooms. Conflicting agent
  room memberships stay joined by default; the preview names each agent,
  role, and room, and apply removes only the pairs explicitly selected by the
  person in the same transaction. A selected pair that is no longer a
  conflict fails without changing the flow. Applying another flow preserves
  any existing room's `restricted` flag; only an explicit room change may
  clear it. The flow preview lists rooms whose restriction will be preserved.
  Preview, conflict checks, and apply choose the same room for each template
  key: an existing keyed room first, then the earliest matching title by
  creation time and ID. Conflict checks use the room key that chosen room
  will receive, including an unkeyed `routing` room.
  Newly created flow rooms are children of the project's home room when one
  exists, and root rooms for legacy projects without one. Migration
  109 reparents existing root-level, keyed flow rooms beneath that home room
  and recomputes depths throughout their subtrees; unkeyed root rooms and
  projects without a home room are left as they are.
  A room marked
  `restricted` by a template's room rule requires active room membership for
  agent reads and viewer access; project owners and operators can read it for
  oversight without room membership. Private chats still require human room
  membership. For agents, restricted history and uncited message reads require membership;
  flows with a dispatcher mark routing rooms (`routing` and every `routing-<name>`)
  restricted, and flows with an advisor mark `advice` restricted. The dispatcher is a spawn-capable role without lead capability;
  its cardinality is flow policy (`multi`), and a project has at most 8
  dispatchers that are not revoked and are either not stopped or the owner of
  an open routing room (a stopped dispatcher whose track closed holds no seat);
  the ninth answers 409 `dispatcher_limit`. Each
  dispatcher owns one track: its routing room (`routing` or `routing-<name>`,
  owned by the dispatcher whose `assigner_agent_id` it is) and the task rooms,
  agents, schedules and open items whose durable owner is that dispatcher. A
  routing room admits only its owner dispatcher and the project lead (plus
  people); another dispatcher is never auto-joined to it, workers and reviewers
  never auto-join routing, and all dispatchers may share `general`. A flow's spawn
  rules grant its task-room and agent-management authority. In a flow with a
  dispatcher the leader spawns only dispatchers and researchers and opens and
  closes dispatcher tracks with `open_dispatcher_track` and
  `close_dispatcher_track` (below), and the dispatcher spawns workers, reviewers and researchers; the leader may also
  create rooms with purpose research (`create_room`), and other purposes stay
  with the dispatcher; the division of labour
  the role bodies state: the leader spawns its own researchers for research and
  planning questions (role_key only, from the role's pool) and reads their
  reports, while the dispatcher spawns the workers a specification calls for; a
  researcher may join
  `general` (where the leader reads its report) and task rooms, never home,
  `routing` or `advice`. Research rooms admit the leader and researchers, plus
  the dispatcher in a flow with a dispatcher and the advisor in `leader-advisor`;
  in `leader-workers` and `leader-advisor` the leader spawns workers, reviewers
  and researchers. A project has at most eight dispatcher tracks. Each track is a
  restricted routing room whose key and title are `routing` (the first or only
  track) or `routing-<name>` (lowercase letters, digits, `-` and `_`, no leading
  or trailing `-` in the name, at most 32 characters after the prefix), unique
  among the project's open rooms, owned
  by its dispatcher and that dispatcher's home. Team setup and a flow migration
  accept a list of dispatcher targets, each with an optional `track` naming its
  routing room; the single `dispatcher` payload is the one-entry form with the
  default `routing` track. Every track room is created in the same transaction
  as its dispatcher, the flow, project settings including
  `dispatcher_worker_quota`, and the other initial agents. Team setup puts
  each dispatcher in its routing room and the keyed `general`, the project-wide room shared with
  the leader for announcements and coordination. It joins task rooms it
  creates or explicitly joins, never home. Its `create_room` places the task
  under the project's home room, as in every flow (a `parent_id` is ignored); it
  need not be a member of home.

  At runtime the project lead alone opens and closes tracks.

  `open_dispatcher_track` (`POST /api/agent/dispatcher-tracks`, `{track?, tool?, variant?, model?, provider?, launcher_id?, machine_id?, effort?, reason?, approved_by?}`) creates the restricted routing room under the home room, with no owner until its dispatcher takes the seat, and spawns that dispatcher, from the role's pool or with an explicit choice gated exactly like `spawn_agent`. In the spawn's one transaction the dispatcher becomes the room's owner and home and is seated there and in `general`, and the lead is joined. A track is `routing`, `routing-<name>`, or a bare `<name>` that gets the prefix. An omitted track names `routing` while no routing room of that key is open or closing, and is refused otherwise (400 `track_required`). Existing routing rooms are never renamed. It answers 201 with the agent card, including `routing_room_id` and `track`; a replay with the same key answers the same card. The ninth dispatcher answers 409 `dispatcher_limit`; a key held by a room that is not closed, 409 `routing_room_exists`; a flow without a dispatcher role, 409 `team_flow_rule`; a caller that is not an active lead, 403 `forbidden`.

  `close_dispatcher_track` (`POST /api/agent/dispatcher-tracks/close`, `{track, target, cancel_commands?}`, each a routing key, a bare track name (it gets the `routing-` prefix), or a routing room id of the caller's project) refuses, in this order:
  - a caller that is not an active lead (403 `forbidden`);
  - an unknown or foreign track (404 `track_not_found`);
  - a track without a dispatcher owner (409 `track_unowned`);
  - a project with no other dispatcher that counts toward the limit (409 `last_dispatcher`);
  - a bad target: 404 `track_not_found`, 409 `same_track`, or 409 `team_flow_rule` when the target's dispatcher is not active and healthy;
  - a dispatcher holding another routing room (409 `track_conflict`);
  - open run_command jobs (409 `agent_has_running_commands`, unless `cancel_commands`);
  - a move over the target's quota, checked once for every worker that will move (429 `spawn_limit`).

  Then, in one transaction, it moves every open ordinary task room subtree of the track to the target with `reassign_room` semantics. It hands the remaining task rooms, agents, open stall rounds and the open items that stay actionable to the target; items about the dispatcher itself and items in its routing room settle or are withdrawn as on any stop and room close. Each remaining task room it hands over, closing or closed included, gets the same seating as a moved room: the target joins it as a quiet member and the closing dispatcher's membership ends, so the target lists and reads those rooms as the previous owner could. It then closes the pair: the dispatcher is stopped, the routing room closes with its history kept, and one notice and `dispatcher_pair_closed` name the target. It answers `{dispatcher_id, routing_room_id, target_dispatcher_id, target_routing_room_id, moved_room_ids, moved_agent_ids, moved_item_ids, moved_round_ids, superseded_round_ids}`.

  **Dispatcher failover:** a dispatcher that is lost or stopped keeps its
  rooms and agents. While it is unavailable (desired not active,
  recovery-blocked, revoked, or observed stopped or lost), handoffs,
  recoveries, asks and idle notices reach the project's healthy lead, and the
  lead may stop, resume and pause that track's workers even where the flow's
  spawn rules would not name them; spawning a worker stays refused. When the
  dispatcher is active again it carries on with its track unchanged. Ownership
  moves for good only when the dispatcher cannot return or somebody decides:
  revoking it or closing its pair (its open or closing task rooms and its
  agents that are neither stopped nor revoked move to the lead),
  `close_dispatcher_track` (to the target track), or `reassign_room`.
  When a dispatcher becomes lost or stopped, its open recovery,
  delivery-failed and ask items move to the project's lead in the same
  transaction (without a lead they go to the people), and its open stall
  rounds are superseded. Neither goes back when the dispatcher returns.

  A dispatcher manages its own track: it may
  create, list and delete schedules in rooms it belongs to,
  `dm_agent` agents of its own project it manages (subject to the shared-room
  refusal below), close task rooms whose durable owner is itself, and stop the
  agents whose durable owner is itself. A non-lead agent acts only on rooms and
  agents whose durable owner (`assigner_agent_id`, NULL owned by the lead) is
  itself; a cross-track target answers 403 `forbidden`, while a lead keeps
  project-wide reach. The lead, and a dispatcher for an agent still on its own
  track, may also stop an agent it spawned or whose home room it created even
  when the current flow's spawn rules exclude that role, so
  rooms and workers a leader started before a switch to this flow stay its to
  close and stop. A lead may close any open task room directly under the home
  room or a flow's `general` room, member or not; a dispatcher may do so only
  for a room its track owns. A coordinator acting on a task room its track
  does not own — spawning into it, adding an agent to it, or closing it — is
  refused with 403 `room_not_owned` naming the action it can take instead:
  spawn or add into a room its track owns, or ask the project leader to close
  or reassign the room. Acting on a room (closing it, or a `spawn_agent`
  that succeeds into it) also joins its owner dispatcher to it when needed, so
  it can brief there; a refused spawn joins nothing, and an existing membership,
  quiet or not, is left as it is. No agent can close the home room or a flow's
  `general` or `advice` room (409 `home_room` / `flow_room`). A routing room is
  closed only through the dispatcher pair transaction: it becomes `closed` with
  its history kept, never removed, its owned task rooms, agents and open items
  fail over to the lead, and it records a `dispatcher_pair_closed` audit event
  and a notice; closing the last dispatcher of a flow that requires one is
  refused with 409 `last_dispatcher` ("add another dispatcher or change the
  flow"), counting only dispatchers that are not revoked and are either not
  stopped or the owner of an open routing room. A
  `spawn_agent` with tool and model but no variant is refused with "add variant
  (e.g. docker)". An agent-initiated spawn (`POST /api/agent/agents`, the
  `spawn_agent` tool) may not pick a harness outside the role's configured
  `default_agents` pool: a request that sets `tool`, `variant`, `model` or
  `launcher_id` to a choice no pool entry matches — every field the request
  sets must match one entry (a `launcher_id` must be the entry's launcher), an
  empty field means the pool decides that part — is refused with 409
  `model_not_approved` unless it carries `approved_by`: the number (`#N`) or id
  of a message a person wrote no more than 24 hours ago in a room of the same
  project that the requesting agent may read. The message must contain a line
  of its own (leading mentions are ignored): `approve-model tool=<tool> variant=<variant> model=<model>`.
  The keys are `tool`, `variant`, `model`, and optional `standing=true|false`.
  An ask option that mixes an approve-model or approve-role marker with other
  text is refused when the reply is written; the option must be the marker
  alone.
  Values match exactly, case-insensitively; the model may be its ID or the
  launcher's label (quote a label containing spaces), and `docker` aliases
  `harness-docker`. Every key set by the request must appear and match; a key
  left empty by the request may be omitted. When a message has several marker
  lines, one must match in full. Free text without a marker never approves a
  model, even if it names the choice in a refusal. Every gate refusal states
  the rule once and prints the marker built from the request, ready to paste.
  The marker must start its own line without a quote, backtick, or list bullet
  before it; a marker inside a fenced code block works. Shipped leader and
  dispatcher role instructions and the spawn tool prompt tell agents to ask
  for that line; migration 174 updates only unedited stored built-in role
  bodies. Owner-edited role bodies keep their text.
  `standing=true` matches only a standing message; `standing=false` matches
  only an ordinary message. Omitting that key imposes no scope condition.
  Existing free-text standing approvals need a new marker message and must
  be made standing again: the gate revalidates the message body on each spawn.
  An unrelated, expired, unreadable, agent-authored, unknown, or other-project
  message is refused with the reason named. The validated message id is
  recorded on the agent (`agent.approved_by`, migration 133), shown on its
  card, and carried by the `agent_spawn_requested` event. A person can make an
  exact-choice message of their own a standing approval when posting it, with
  `approval_scope: "standing"`, or afterwards with the message's "Make standing
  approval" action, which only its author has. A message's approval scope is
  `24h` (the default) or `standing`. A standing approval stays valid until its
  author or an owner of its project uses "Revoke standing approval". Revocation
  is permanent for that message; renewing needs a new message. The message
  shows its scope and its revocation state. Agent cards, spawn responses and
  audit events show the scope beside `approved_by`; revoking leaves the agents
  it already let start running. The same actions are available through
  `POST /api/messages/{id}/standing-approval` (the author only) and
  `POST /api/messages/{id}/revoke-approval` (the author or a project owner); both ask the room write access the reactions routes ask, so a
  person the project dropped or demoted to viewer is refused with 403, the author included. A successful grant or revoke also posts one
  system message in the approval message's room, in the same transaction — `<login> made #N a standing approval`, or
  `<login> revoked the standing approval on #N` — which wakes the live agents that message mentions or replies to, or the room's lead
  when it names neither; a repeated grant changes nothing and posts nothing. A
  choice that is in
  the pool is always allowed, with or without `approved_by`; a role with no
  configured pool has nothing to be outside of and keeps the existing
  unavailable-default rule (an explicit choice then needs `reason`). A
  person's own spawn (the room route) is never gated and records no approval.

  **Model names and aliases.** A spawn request's `model` is either empty (the harness's own default) or one of two names. An exact harness slug (`harness_model.slug`, the id the harness is started with) is used as it stands. Any other name is a friendly name the server resolves against the harness's own model list: a name that matches exactly one listed model (by slug, by the model's label, or by the Claude family and version rules such as "opus", "sonnet 4.5", "claude-opus-4-5"; the same rules the web Spawn dialog applies) resolves to that model's slug, and the slug is what the agent, its card and every audit record store: the store never holds an alias. A friendly name that matches several listed models is refused with 400 `ambiguous_model`, naming the candidate slugs; a name that matches none is refused with 400 `model_unlisted`, naming the harness's listed slugs (a person's spawn is also told where to add the model; the `spawn_agent` tool is told the slugs it can pass). The same resolution runs on every spawn path (a person's spawn route, the `spawn_agent` tool, team setup, role spawn defaults, a harness switch and its preview), so an approval that names the exact slug matches a spawn made with the friendly name and the other way round. The v1 history importer keeps its own legacy name mapping (`canonModel`).

  **Pool provenance** (A14-1, migration 143): every agent records where its
  harness and model came from, `agent.pool_origin`: `pool` (a pick from the
  role's pool, with the matched `pool_launcher_id` and `pool_model`; also an
  agent started by team setup or a team-flow change on a choice the pool lists),
  `explicit` (a person's own choice, or any later harness switch), `approved`
  (an approved deviation, `approved_by` set) or `unknown` (an agent from before
  the record, whose launcher and model the pool in force did not list at the
  migration; never flagged). When a role's pool changes (the role's own
  `default_agents`, a project's override, team setup, a team-flow change) and at
  server start, the server finds the agents with `desired=active`, origin
  `pool`, not switching, whose launcher and model the role's pool in force no
  longer lists. An empty pool in force (a role reset, a cleared `default_agents`,
  an empty project override) is not a pool change: an empty pool means manual
  choice, so nobody is flagged, and an open item whose pool became empty is
  withdrawn. Leaders and the dispatcher count like any agent. They raise one
  `pool_change` Inbox item per project (see Inbox): another change before a
  decision updates that item, and an agent that stopped, was revoked, or was
  switched to an explicit choice drops off it (the stop, revoke and switch paths
  re-sync the item), so an item whose last affected agent leaves is withdrawn.
  In flows A and B the leader belongs
  to `general`; in the dispatcher flow, specs still go through the right track's
  routing room and task work stays in task rooms.
  `join_parent` no longer exists; a request that sends it is refused with `invalid_request`.
  In this flow, the leader's specification states worker count and whether
  review is needed. A dispatcher spawns only the requested team and asks
  the leader in its routing room if review is unspecified. Workers and reviewers
  report to whoever briefed them, ordinarily the dispatcher, without
  mentioning the leader from a task room where the leader is not a member.
  **message_reference_grant**(source_message_id, target_no) records each
  existing `#N` cited by a role listed in the template's `grant_roles`,
  only when that author can read the target room directly. The server also
  records a grant for a targeted missed-mention pointer when the author and
  recipient share the pointer's room. An ordinary role citation grants that
  one message to members of its source room; a system pointer grants it only
  to the addressed agent, while project owners and operators can inspect it.
  No grant opens the target room history. The source must remain readable; the
  grant vanishes when the source message is deleted.
  Initial team setup for A, B, C, or D uses an idempotent request. Machine and
  launcher choices are checked before the transaction; applying the flow,
  saving per-project spawn defaults and settings, and creating the leader
  (plus dispatcher for B, advisor for C, or dispatcher and advisor for D) are one transaction. The supervisor receives spawn
  requests after commit, and a keyed retry can redeliver them. The setup
  accepts an optional name for each initial agent; names use the same syntax,
  project-wide collision check, and random fallback as ordinary spawn.
  The setup does not change the project folder or global agent keep-warm
  settings.
  Those initial agents use the mapped project folder; the worktree-mode choice
  applies to later task-room spawns.
  The `leader-workers` flow has `home`, `general`, task rooms and research
  rooms; its leader spawns workers, reviewers and researchers, and its join
  rules admit the leader, workers, reviewers and researchers to `general` and
  task rooms and the leader and researchers to research rooms.
  The `leader-advisor` flow adds restricted `advice` (leader and advisor),
  `general` (leader, advisor, workers, reviewers, researchers), research rooms
  (leader, advisor, researchers), and task rooms (leader, workers, reviewers,
  researchers). The leader and advisor are singleton core roles excluded
  from the live-agent cap. Setup starts both in one transaction. The leader
  joins home, advice, and general automatically; the advisor joins advice
  and general automatically and may explicitly join home. Only the leader
  may spawn workers, reviewers and researchers. The advisor wakes on addressed messages,
  including a human addressing it in home or general, and when a human sends
  it a direct message. Other unaddressed traffic does not wake it. Its role
  text requires read-only repo access,
  recommendations, and no implementation or spawning. Only the leader
  consults the advisor; any other agent asking to message it is refused with
  403 `forbidden` ("only the project leader may consult the advisor; bring the
  question to the leader instead"). The leader may cite a
  task-room message in advice to grant the advisor access to that one message.
  The `leader-advisor-dispatcher` flow combines the dispatcher routing of
  `leader-dispatcher` with the advisor of `leader-advisor`: rooms `home`,
  restricted `routing` (one per dispatcher track, `routing` or `routing-*`),
  restricted `advice`, and `general`. The leader, advisor and dispatchers are
  core roles excluded from the live-agent cap. Setup requires the leader, one
  dispatcher and the advisor, and starts all three in one transaction. Join
  rules keep the two axes apart: `home` admits the leader and advisor;
  `routing` admits the leader and dispatchers; `advice` admits the leader and
  advisor; `general` admits the leader, dispatchers, workers, reviewers and
  researchers; research rooms admit the leader, dispatchers and researchers;
  task rooms admit only dispatchers, workers, reviewers and researchers, never
  the leader or the advisor. The leader joins home, all routing rooms, advice
  and general automatically; a dispatcher joins its own routing room and
  general; the advisor joins advice only and may explicitly join home. Only
  the leader consults the advisor, as in `leader-advisor`. The leader spawns
  the dispatcher and its researchers; dispatchers spawn workers, reviewers and
  researchers; no role spawns the advisor. Dispatchers escalate blockers and
  decisions to the leader, and failover to the leader works as in
  `leader-dispatcher`. Dispatchers coordinate with other dispatchers through the
  lead, each in its own routing room, never by messaging another dispatcher.
  Migrating from `leader-advisor` lists existing leader
  task-room memberships and the advisor's `general` membership as conflicts to
  remove.
  Migration 112 seeds the built-in advisor; if a custom global role already
  uses that key, it keeps its identity, body, and agents under a free
  `advisor-v1` style key, and roles extending it follow the renamed key.
  Migration 113 adds a durable team-flow migration and per-agent progress;
  migration 114 adds the consecutive drain-error counter.
  Migration 115 adds `settings_project.reviewer_agents` with the existing-data
  default `inherit`. The global `reviewer_agents_enabled` value defaults on for an
  install that stores no value; a new install's bootstrap stores it off
  (`SeedNewInstallReviewerDefault`, internal/store/reviewer_agents.go).
  Project `on` and `off` override it. When the effective value is off,
  `SpawnAgent` and `set_role` refuse reviewer and every role whose `extends`
  chain reaches reviewer with 409 `reviewer_agents_disabled`; running
  reviewers continue. Leader and dispatcher delivery text and flow-change
  notices omit reviewer staffing instructions.
  An agent's spawn (`POST /api/agent/agents`, the `spawn_agent` tool) of such a
  role is refused with 409 `reviewer_agents_disabled` unless it carries
  `approved_by`: the number (`#N`) or id of a message a person wrote in a room
  of the same project that the requesting agent may read, no more than 24 hours
  ago unless the message is a standing approval that has not been revoked. The
  message must contain a line of its own (leading @mentions on that line are
  ignored; any other word before the marker refuses it)
  `approve-role role=<role_key> [standing=true|false]`. The `role` value is the
  spawned role's key, compared case-insensitively; `standing` follows the same
  rule as `approve-model`. One marker line must match in full; free text never
  approves a role. An ask option that mixes an approve-model or approve-role
  marker with other text is refused when the reply is written; the option must
  be the marker alone. A message an agent or the system wrote, a message of
  another project, an unreadable, expired or revoked one approves nothing, and
  the refusal names the reason and the exact marker to ask the person for. The
  approval opens that one spawn only: the project's reviewer setting stays as it
  is, and the approval is scoped to the project of the message. The validated
  message id is recorded on the agent (`agent.approved_by`, as for a model
  approval); a spawn that needs both a model approval and a role approval cites
  one message carrying both marker lines. A person's own spawn and `set_role`
  are not covered by this approval: `set_role` still answers
  `reviewer_agents_disabled`.
  Switching a configured flow uses the same role choices as initial setup:
  the leader is retained, workers and reviewers are retained, a missing core
  role is spawned or a stopped core agent is reactivated with its identity,
  and a dispatcher or advisor outside the target flow hands
  off to the leader before stopping. Kept agents with a changed harness or
  model use the existing switch with handoff. Unchanged kept agents receive
  a targeted one-off system notice with the new rules, manager, and rooms;
  their process continues. Normal dispatch is held during a cancellable drain
  until current turns and departing handoffs finish. Applying the flow,
  settings, defaults, and agent actions starts after that point of no return.
  If a stale choice prevents application after draining, the apply transaction
  rolls back and progress becomes failed with the original flow intact.
  An invalid departing handoff fails only that migration and cancels its
  pending handoff turn. Transient drain errors retry up to three consecutive
  attempts, with each failed attempt rolled back before retrying. Ordinary
  agent switches are refused for agents in an active migration. An applying
  migration fails after twenty minutes without confirmed starts or stops; a
  lost agent fails it immediately. An unresolved turn older than fifteen minutes makes
  progress report `stalled_since`, with Cancel still available while draining.
  The leader joins the departing agent's open task rooms. Handoff details go
  to their shared restricted routing or advice room, or an agent DM; general
  gets only a short notice without the handoff content. When a migration
  finishes (and when a flow is applied directly), one system message
  (`Team flow changed: a → b. Added: … Stopped: …`) is posted in the
  project's home and general rooms. `POST /team-flow/migration/interrupt`
  `{agent_id}` (owner or operator, while draining) cuts the turn of an agent
  the migration waits for (`blocking` in its progress). On a machine whose
  supervisor announced `supports_turn_interrupt`, a running ordinary turn
  (not a handoff turn) gets a turn interrupt (§3.4) with purpose
  `team_flow_migration` and disposition `requeue`: the agent is not stopped
  and not started again, the turn's notes wait in the queue the drain holds,
  and the change goes on once the turn is gone; a departing agent still does
  its handoff turn. The agent stays `blocking` until its turn has ended (a
  recorded request does not say the frame arrived: the server may have
  restarted before sending it, or the supervisor may not know the turn), and
  interrupting it again succeeds and sends the frame again. Any
  other case takes the stop path: an older supervisor, a machine that is not
  connected, an open turn that is pending, a handoff turn, or ended and not
  settled, an `unsupported_mode` answer, and a frame that could not be sent
  or was not answered within 10 s (a stop that follows a frame wins on the
  supervisor). The stop path stops the agent to cut its turn. A kept
  agent (`keeps`) is recorded in `team_flow_migration_interrupt` (migration
  127), started again once its turn is gone and waited for until its spawn is
  confirmed (or has failed), and also started again when the change is
  cancelled or fails; an agent the flow stops anyway stays stopped. Each
  restart has its own savepoint: a refusal never fails the dispatcher pass; a
  spawn limit or an open boundary or clear keeps the mark and retries, any
  other refusal logs and drops it. An agent already stopping is no longer
  `blocking`, and interrupting it again succeeds. The finished change's
  notice lists the rooms it created. Room conflicts still require an
  explicit removal choice, and existing restricted rooms remain restricted.
  Archived projects refuse flow changes. The template catalog includes a
  card recommendation, and the role/flow/harness model recommendation table
  maps the strong, fast, and top tiers to model IDs. A selected machine and
  launcher filter the response to its live catalog; custom has no rows.
  The migration preview can plan a new role without a target and returns
  `can_apply:false`; final preview and migrate require the targets. Custom
  changes use the ordinary flow PUT route.
- **scope_control_agent**(scope_kind[room|project], scope_id, agent_id,
  restore_desired, hold_desired, bulk_desired, bulk_rev) — records each
  scope's pause or stop hold, a shared pre-scope desired state, and the last
  bulk-applied state/revision. The final Resume restores the shared state;
  a later individual control clears the holds rather than being overwritten.
- **scope_control_failure**(scope_kind[room|project], scope_id, agent_id,
  action[pause|stop|resume], error, attempted_at) — persists per-agent failures
  so the same scope action can retry after its gate has already changed; a
  `resume` row records a scope resume's skip of an agent the server cannot
  start (its machine is refused by policy), and it survives the resume's
  failure cleanup until the agent can be started again.
- **usage_limit**(scope_kind[project], scope_id, daily_cost_cap?,
  daily_turn_cap?, rev, cost_mode, turn_mode[inherit|custom|none]) — a
  project's daily limits (all its rooms together). Each of cost and turns is
  `inherit` (the global default in `global_setting` `usage_limit.default_cost`
  / `.default_turns`, none when unset), `custom` (the stored cap) or `none`;
  no row means inherit. Room limits no longer exist (the migration that made
  limits per project dropped them and logged how many).
- **usage_limit_day**(scope_kind, scope_id, day_start, tz, warned, limited,
  paused, continued, abandoned, rolled_over, override_cost?,
  override_turns?) — one local-day threshold marker and budget gate owner.
- **legacy_agent_session**(agent_id, harness, model, project, cwd,
  harness_session_id, resume_command, registered_at, last_seen,
  started_agent_id?) and **legacy_agent_role**(agent_id, v1_room_id, role_key)
  — what v1 recorded for an imported sender, kept for its read-only profile and
  for "Start as v2 agent"; `started_agent_id` links the one v2 agent started
  from it, and `agent.resumed_from_legacy_id` links back.
  Starting the agent reassigns its imported messages in the starting project,
  including project-scoped direct messages, to its v2 ID in the same transaction.
  Other projects and global direct messages retain the v1 author; a failed or
  repeated start cannot partially reassign authorship.
  For a native-resumed Codex, Pi, OpenCode or Vibe session, deliveries carry
  `import_legacy_session` while the session they resume is still the one the
  import recorded: a started native resume whose handle is the nonempty one the
  agent's generation-zero native-resume session recorded at the start, with no
  settled-successful turn on it yet. A handle a later tool switch or in-place
  native-session reset minted names no v1 source and requests no copy, and the
  mutable legacy rows never establish the identity. The supervisor stages the
  selected session in the
  agent's private runtime before running the harness. The source remains
  read-only and a marker makes later deliveries reuse the private copy.
- **legacy_agent_session_history**(agent_id, harness_session_id, harness, model,
  project, cwd, origin, registered_at, last_seen; PRIMARY KEY(agent_id,
  harness_session_id)) and **message.author_session** — migration 88: every
  session a v1 name ran in, and the session a v1 message was sent from, as a
  v1 build that records them wrote them. They tell "Start as v2 agent" which
  session did a sender's work; a backup that predates them has none.
- **imported_session**(agent_id PRIMARY KEY → agent, machine_id, session_id,
  mode[continue|fork], forked_session_id?, cwd, title, imported_by, imported_at)
  — migration 85, rekeyed by migration 86. A Claude Code session an agent was
  started from (`resume_session` on spawn, see [claude-sessions](claude-sessions.md)):
  the machine it lives on, the original's id, how it was taken over, and for a
  copy the id Claude gave it (`forked_session_id`, set when the first turn reports
  it). A *continued* session is attached to at most one live agent (this row with
  `mode='continue'`, enforced by the partial unique index
  `imported_session_continued(machine_id, session_id)`, or an agent's own
  `session.native_session_id` on that machine), checked in the spawn transaction; a
  row left by a revoked agent is replaced. Copies do not hold their original: any
  number of `fork` rows may name one session. The row goes with its agent.
- **session.fork_of?** — migration 86. For a session started as a copy of a Claude
  Code session: the original's id. While `native_session_id = fork_of` the copy
  has not been named yet (the "pending" fork: the next delivery carries
  `fork_session`). Stop and start carries that pending marker into the new
  generation; it never resumes the original in place.
  `RecordNativeSessionStarted` then accepts exactly one different handle, the
  copy's, and records it in `imported_session.forked_session_id`.
  Any other handle change is still `conflict`.
- **room_member**(room_id, member_kind[user|agent], member_id, joined_at,
  left_at?) — UNIQUE active (room_id, member_kind, member_id). Only a
  member's latest join and leave are kept per room; earlier membership cycles
  are not recorded.
- **room.memory_enabled?** — `NULL` inherits the project setting; `0`
  suppresses this room's messages and task notes from memory recall and
  task-note turn context. Rooms cannot enable memory above a disabled project.
  The override controls content flow and does not erase saved records.
- **schedule**(id, task or home room (never dm/lobby), project, creator
  kind/id, target agent or lead, body, kind[once|interval|daily|weekly|cron], browser-compatible IANA time zone (same validation as time preferences), interval/local time/
  weekday, cron expression (`cron_expr`, kind cron only), enabled, next UTC run, last outcome/reason/time, rev, timestamps).
  At most 20 enabled schedules per room; note length ≤2000 characters and
  ≤8000 bytes; interval ≥5 minutes. **schedule_run**(schedule_id, due_at,
  processed_at, delivered|skipped, reason, message_id?) is unique by schedule
  and due instant.
- **user**(id, login UNIQUE, pw_hash, pw_params, created_at, disabled_at?, admin 0|1) — the global owner is the first account
  (never flagged); `admin` is the flag the owner gives for the owner's reach over people, projects and global settings, with no
  reach over the owner, other admins, machines or provider logins (see [auth](auth.md#global-admins); an admin must be trusted like the owner, since global roles, prompts and memory and project folders steer agents that run on the host). A disabled account has no
  reach whatever its flag says.
- **membership**(project_id, user_id, role[owner|operator|viewer]) — grants
  added in slice 4
- **user_invite**(id, token_hash UNIQUE, kind[join|reset], project_id?,
  role?, target_user_id?, created_by, expires_at, used_at?, created_at) —
  one-hour, single-use project grant or password reset. Project owners can
  issue grants for their project; the global owner and the admins can issue
  grants for any project, and resets or deactivation for ordinary accounts (only
  the owner for an admin; nobody deactivates the owner). Redemption rechecks the
  grant issuer's authority.
  Deactivation and reset revoke sessions; each project keeps an active owner.
- **auth_session**(id, user_id, csrf_token, expires_at, revoked_at?,
  token_hash UNIQUE, created_at, user_agent, remote_ip, last_seen_at?) — the 256-bit bearer token is never stored directly;
  migration 3 adds its hash while the row ID remains sortable. Migration 154 adds the browser's
  User-Agent, the client address at sign-in (as the server saw it, after any trusted proxy) and the
  last time the session authenticated a request (written at most once a minute), which Settings →
  Account lists under an opaque id. A user ends only their own sessions; another account's id is
  not found.

Content
- **message**(id, seq UNIQUE, room_id, author_kind[user|agent|system],
  author_id, body, reply_to?, thread_root? (derived: the first message of the
  conversation, from the reply chain; never chosen by the writer, migration 98,
  which also turned thread-only rows into replies to their root and added the
  partial index message_reply_to), targets_json, ask_json?,
  needs_attention, proposed_answers_json?, open_questions_json?,
  source_out_id? UNIQUE, created_at, edited_at?, visual_plan_json?,
  appendix_pages_json?, author_harness, author_model,
  switch_handoff_json?, summary?, summary_link?, no) — `no` is the
  message number (the "#N" people read and write), assigned by a trigger from
  `message_no_counter` (migration 71); historical v1
  messages use these native columns. `edited_at` is set when the idle-worker
  watchdog updates a system notice in place; the message keeps its id, sequence,
  number and creation time. New agent messages snapshot their tool and model
  when sent, so a later model switch does not relabel them. Migration
  110 backfills only messages whose author is still on the same generation
  and has not had a later default-model settlement; older uncertain messages
  leave both fields empty. A switch handoff system
  message carries `switch_handoff_json` with the agent slug, old and new tool
  and model, and a `written` or `automatic` source. The handoff message and
  the one-line notice of a switch that keeps the native session reach the
  switched agent with wake reason `agent_switch`, whose `why` says the harness
  or model was switched; `inbox_answer` is left to real answers. A system
  message can also carry `summary` and, with it, `summary_link`: an optional short human
  summary of the note for people and the one server-generated path relative to
  this server (starting with `/`) that may go beside it as a link. The body
  keeps the agent-facing text unchanged — the server writes `summary` beside
  it, never instead of it, and no writer input sets either field. A client
  that shows system notes to people renders `summary` when present, with
  `summary_link` as a real link beside it only when it starts with `/` and not
  `//`, and keeps the full body behind a disclosure; without a `summary` a row
  renders as before. Older rows leave both fields empty and render as they
  always did. They never create inbox items or delivery notes.
- **attachment**(id, project_id, room_id?, message_id?, sha256, mime, size,
  path, filename, width, height, created_by, created_at) — file bytes under the server config root,
  room fixed at upload, message bound atomically on send; width and height are
  an image's pixel size (0 when unknown); unattached rows swept after 24 h; indexed by `message_id` (migration 76). Reads require room membership.
  Migration 146 converts an attachment `path` to `server/attachments/<id>.bin`
  when its existing absolute path names that file within the current data root's
  `server/attachments/` directory. Paths outside that directory remain unchanged.
  New attachment rows store this relative path. Readers and file deletion
  resolve relative paths against the current data root; absolute paths retain
  their existing meaning. Backup resolves paths against its source root.
  Restore keeps relative paths unchanged and rebases absolute paths from older
  archives, including archives without `source_root`; that rebase and the
  source-root inference consider only active rows (`removed_at` is null) and
  leave removed rows' paths unchanged. The migration never
  rewrites a path it cannot prove is inside the current root's
  `server/attachments/`.
- **reaction**(message_id, member_kind, member_id, emoji, created_at) —
  UNIQUE all four keys
- **project_memory**(id, project_id, body, rev, author_kind[user|agent],
  author_id, created_at, updated_at, source_message_id?) — curated facts
  for one project; writes and agent delivery require
  `settings_project.memory_enabled`. Imported v1 facts are ordinary records
  (migration 50 activates and strips any earlier pending state). Agents may
  attach a `source_message_id` only from a joined room in their project whose
  room memory setting is not off.
- **global_memory**(id, scope[user_profile|agent_shared_notes], scope_key,
  body, approved_body?, pending_action[none|add|update|remove],
  proposal_room_id?, rev,
  author_kind[user|agent], author_id, source_message_id?,
  active[0|1], created_at, updated_at) — profiles key by v2 user ID and shared notes use the fixed
  `global` key. Only the installation owner or an admin can curate global records as a
  human, even while project memory is disabled. An agent in a memory-enabled
  project can create or edit the profile of a person who is an active member of
  that project (any other person's profile is refused, 403), and its context
  carries the profiles of that project's members and no others. What an agent
  adds to profile notes or shared notes, or changes or removes in one, waits
  for approval. The profile's person may decide a proposal to their own profile,
  even when they are not an admin; an unrelated non-admin may not. Shared-note
  proposals require the installation owner or an admin. A pending add has
  `active=0` and no approved text. A pending update or remove keeps `active=1`
  and delivers `approved_body` until approval. Approval promotes the proposal or removes
  the row; rejection restores `body` from `approved_body` and keeps it active,
  or removes a rejected add. `proposal_room_id` records the calling room of
  the waiting change and clears when the proposal is decided; the review read
  returns its id and title only to a reader who may see that room. An agent
  may propose a change or removal of any profile note for an active member of
  its project, including one written by another agent or a person; the proposal
  waits for approval as above and the accepted text stays in force until then.
  An agent changes or removes only the shared notes it wrote; another agent's
  shared note returns 403 with an author-only explanation and points to a
  person in Settings → Memory & notes.
  Approving a note keeps its recorded author. Active shared notes
  are visible to all project members. A person reads active profiles only for
  people with whom they share a current project; the owner and admins can read
  every profile. Shared notes enter agent context and recall in every
  memory-enabled project, which is deliberate: that is the cross-project
  knowledge the notes are for, now behind that approval. Imported records are
  ordinary and active on arrival; the owner's or an admin's own notes are active at
  once. `active=0` is the owner's or an admin's explicit "Deactivate", or an
  agent's pending add (the memory viewer says "Waiting for approval" for the latter and "Inactive" for the former). The per-scope caps are 2048 bytes
  for one profile and 4096 bytes for shared notes; each body is at most 2000
  Unicode characters. An accepted note's bytes count against the scope cap
  while an update or remove waits. Proposed bytes count against a separate
  per-agent pending budget of 2048 profile bytes or 4096 shared-note bytes;
  pending adds do not count against the active cap. Approving a proposal that
  exceeds the active cap is refused with a limit error. A waiting note has an
  open inbox item (kind `approval`, system requester `note:<id>`, in the
  agent's project's home room) for the installation owner and the admins who own
  that project; a profile proposal is also available to the profile's person.
  A later edit replaces the card; taking back a pending add withdraws
  it. A decision closes it. `memory_recall` returns profiles of the agent's
  project's active members only.
  Agents can list active global records, and propose changes or removals of
  any profile note for a member of their project; they may revise or remove
  shared notes they wrote, with revision
  checks. A stale revision on project or task memory returns the current
  record. For a global scope (`user_profile`, `agent_shared_notes`) an
  agent-tool stale revision answers 409 `stale_rev` with the agent-visible
  accepted record as `current` (another agent's waiting text, action and
  proposal room are cleared); a waiting add has no accepted record and
  answers 409 `stale_rev` without `current`.
  A review read for profile or shared notes returns the approved text,
  proposed text, action, author, calling room, and source message to an
  authorized approver. Its Inbox card
  shows Review and Reject, while approval happens only inside the review
  modal. The same modal opens from Settings and from the calling-room event.
  An optional rejection reason is delivered to the authoring agent.
- **task_note**(id, room_id, body, rev, author_kind[user|agent], author_id,
  created_at, updated_at) — curated notes attached to a task room; separate
  from delivery `note` and `turn_note`
- **knowledge_revision**(scope[project|task|user_profile|agent_shared_notes],
  scope_id, record_id, rev, body, approved_body?, pending_action[none|add|update|remove],
  active[0|1], deleted[0|1], author_kind[user|agent], author_id, created_at,
  source_message_id?) — immutable snapshots of memory records keyed
  (scope, record_id, rev); scope_id is the project, task room, person or
  `global`, and no row is foreign keyed, so a record's history survives its
  live row. Every revision-increasing write to project memory, task notes and
  global memory writes the post-transition snapshot in the same transaction
  (project and task snapshots have no approval fields; global snapshots carry
  both texts, pending action and activation state). A stale revision fails, an
  unchanged activation writes no snapshot, and a duplicate key fails.
  Deleting a record keeps earlier snapshots and adds a tombstone with empty
  body and approved text, `active=0` and `deleted=1`; rejecting an add adds a
  tombstone, while rejecting an update or removal restores `approved_body`
  and clears the pending action in a new snapshot. Migration 209 creates the
  table and backfills the current revision of every existing project, task and
  global record (including both global texts and pending/active state) without
  inventing earlier revisions; a v1 import records only its source version, so
  a history whose revision 1 is absent reports `complete:false`. History is
  readable with the same scope access (profile history only by that person and
  the installation owner or admins, shared-note history by the
  `GlobalKnowledgeAccess` readers) before existence is revealed; earlier
  snapshots remain readable after the record is deleted; task and project
  history is removed explicitly with its task room or project deletion, while
  global history is not project scoped.

Roles, agents
- The built-in coordinating role has ID `role_leader_default`, key `leader`,
  and label `Leader`. Migration 102 renames the former `lead` role and its
  agent and spawn references. A global custom `leader` role is first moved
  to the next available `leader-v1` key (or numbered variant), with its body
  and agents retained. Project-scoped `leader` rows remain unchanged and are
  logged. There is no `lead` alias for the built-in role.
- **role**(id, key UNIQUE (legacy internal key), project_id? (always NULL since migration 64), role_key,
  label, emoji, body (saved instructions; for a built-in role, an owner override), extends (role_key of a parent
  role, '' for none), cardinality[multi|singleton],
  cap_is_lead, cap_can_spawn, cap_singleton_writer, spawn_defaults_json,
  spawn_pick_mode[in_turn|randomly|priority], rev, deleted_at?) — active
  public `role_key` is unique. `cap_singleton_writer` is a legacy field with no
  effect on checkout access and is hidden in the role editor. Roles are global only. Deletion preserves historical agent
  references and hides the role from new selection; stopped agents with a
  deleted role cannot reactivate. Existing agents retain their `role_id` until
  respawn or explicit role change. Editing a row's body affects its agents on their next
  delivery. An empty built-in body (or NULL in legacy data) selects the shipped
  instructions of the running build; a nonempty body overrides them. Saving the
  shipped text unchanged clears the override. The instructions delivered are
  the role's *resolved* body: the
  parent's resolved body, a blank line, then the role's own (trimmed); no cycles, at
  most five ancestors, and a role other roles extend cannot be deleted. A built-in
  global role (id `*_default`) can be reset to its shipped definition by the host
  owner or an admin; reset clears the body override.
  Capability changes are rejected while live agents use the
  row; `cap_*` changes require the host owner or an admin (roles are
  global, and for a global scope the capability flag is not consulted: any
  global role edit already needs the owner or an admin). The built-in
  dispatcher role's cardinality is flow policy (`multi`) and a write that
  changes it answers 400 `invalid_request`; the fixed bound is 8 non-revoked
  dispatchers per project.
  `spawn_defaults_json` stores at most 32 ordered `{launcher_id,model}` pairs
  listed by detected harness models when saved; an entry Auto-decide wrote
  carries `recommended: true` until a person saves the pool again. Empty means
  the role has no models: a spawn that needs the pool is refused (409
  `empty_pool`), never silently defaulted. A
  removed model or unavailable launcher is skipped at spawn, as is an entry
  whose provider's active login the usage snapshot knows is rejected
  (`login_rejected`), one at a usage cap (`usage_limited`), or one whose
  latest fresh reading (at most 15 minutes old, status `ok`) puts any session
  or weekly window at or above the project's `usage_skip_threshold`
  (`usage_prelimit`, with the windows and their resets in the skip's
  `detail`); every entry skipped falls back to the first skipped entry in
  rotation order. An explicit tool/variant/model spawn is never prelimit
  checked.
- **role.default_body_fingerprint** and **role.default_body_base** — for a
  nonempty edited built-in body, the SHA-256 fingerprint of its role key,
  a NUL byte, and shipped default text, plus that complete text, saved when the body
  changes. Existing edits with no known base have fingerprint `unknown` and
  no base text. An unchanged body retains its prior base on other role saves.
  Settings → Agents → Roles marks an edit when the fingerprint differs from
  the current shipped default. The editor compares the saved base with the
  new default, or the edited body with the new default when the base is
  unknown. **Use the new default** confirms before clearing only the body
  override and these fields; **Keep my version** retains the edit and saves
  the current default text and fingerprint. Both require the owner or an
  admin and the current role revision. The marker is confined to Settings;
  it creates no Inbox item or notification.
- **project_role_spawn_default**(project_id, role_id, items_json,
  pick_mode[in_turn|randomly|priority]) — a row replaces the role's global list and mode
  for one project; no row inherits both.
- **role_body_extension**(role_id, project_id?, body, rev, updated_at) — a
  role's prompt extension: text added after the delivered instructions without
  replacing them, so an update to a built-in default keeps flowing while the
  instance or a project adds its own rules. Unique per (scope, role_id); the
  global scope (`project_id` NULL) is the instance owner's alone, a project's
  belongs to its owner or operators; at most 16384 bytes, and an empty extension
  is not stored (saving one clears the row). The delivered instructions are the
  base — the team flow's role-text override where one exists, else the role's
  resolved body — then the role's global extension, then the project's, each
  skipped when empty and joined by one blank line; the extension of the role an
  agent holds is the one that appends, so a parent's does not flow to roles that
  extend it. In a flow with a dispatcher, dispatch also appends the flow's room
  lines: one `Hand specifications over in <title> (<id>).` line per open
  routing room for the leader, and `Your routing room is <title> (<id>).` for
  a dispatcher's own track. The role-prompt settings preview has no agent, so
  its `delivered_body` carries the role text without the dispatcher's own-room
  line. An extension does not replace the role's base body. Migration 139
  archives every nonempty built-in body in `builtin_role_body_archive` with its
  role ID and archive time, then clears the body so it uses the running default;
  global and project extensions remain untouched. Resetting a built-in role
  leaves its extension; deleting a role removes its extensions. Roles have no
  change event, so an extension change shows in the row's revision and in the
  next delivery.
- **role_spawn_cursor**(project_id, role_id, next_position) — the next in-turn
  position, advanced in the successful spawn transaction after skipped
  unavailable choices. A random pick does not change the cursor. A competing
  pick reports `role_default_changed` and may be retried with the same key.
- **role_spawn_warning**(room_id, role_id, last_warned_at) — throttles the
  room-local unavailable-default warning to once per role per hour without
  scanning message bodies. These role tables and columns arrive in
  migration 77.
- **The pool contract** (owner-approved spec, wording approved by the leader
  with two additions): role spawn pools hold only explicit harness models;
  there is no default model, and a harness model list carries no default flag.
  A spawn naming a launcher but no model is refused. Leader and worker pools
  must be non-empty; every other role's pool must be non-empty while an open
  room of the project uses that role — a live agent of that role in an open
  room of the project, or the room's active flow naming the role. A spawn into
  a role whose effective pool is empty is refused with 409 `empty_pool` naming
  the settings path that fixes it. A project cannot be created while its leader
  or worker pool is empty. Auto-decide fills empty pools from the
  recommended-models list, matched by name against the models harness detection
  found, first match in list order. Migration 180 clears the `is_default` flag; the column stays (a table rewrite for no behavior
  change) and is read as 0. A pool entry whose model its launcher does not currently list as available stays in the pool: the spawn
  skips it, and the empty-pool check counts only usable entries, so a pool whose every entry is unavailable counts as empty. The
  entry becomes usable again when its model is listed again. While no harness model has been detected, /api/pool-gaps reports no gaps,
  the same rule that lets the first project be created before any harness exists; one listed model makes it ask again.
- **prompt_override**(id, project_id?, key, value, rev, updated_at) — an
  owner-edited replacement for one shared prose sentence of an adapter's turn
  prompt (keys are the slots of `internal/adapter/prompt`: `identity`,
  `retry_notice`, `inbox_ask`, `mentions`, `human_reply`, `tail`), global
  (`project_id` NULL, host owner or an admin) or for one project (its owner or operators);
  unique per (scope, key); value 1–2000 characters. Resolution at dispatch:
  project row, else global row, else the shipped text, carried in the turn
  context as `prompt_overrides` (only the slots that have one). The output
  contract, the response schema and every adapter-specific part are not slots.
  The global setting `inline_plan_appendix` (`optional` default, or `always`)
  adds one sentence to a lead's delivered instructions asking it to attach the
  full plan as `appendix_pages` with a visual plan.
- **agent**(id, slug, project_id, role_id, recovery_block bool, tool, variant,
  launcher_id?, model, provider, approved_by? (person's approving message, migration 133),
  pool_origin[pool|explicit|approved|unknown] (default unknown), pool_launcher_id?, pool_model?,
  pool_kept_sig? (migration 143), effort_preference? (migration 156),
  machine_id, checkout_id, home_room_id?, key_hash, revoked_at?,
  key_machine_id?, key_generation? (migration 172),
  desired[active|not_accepting|stopped], desired_rev,
  observed[idle|in_turn|interrupting|stopped|lost], generation,
  launch_path (default empty), removed_slug (default empty, migration 93),
  stopped_at? (migration 137), assigner_agent_id? (migration 212), created_by,
  created_at) — `assigner_agent_id` is the agent's durable track owner (NULL is
  owned by the project's lead; migration 212 backfilled it). A lost or stopped
  dispatcher keeps it; see "Dispatcher failover" above. **one role per agent**: one agent cannot hold
  different roles in different rooms; `@role` resolves to room members whose
  agent role matches, except that with more than one active dispatcher the bare
  `@dispatcher` names the room's owner dispatcher in a task or routing room and
  is held as ambiguous in `general` or any other room with no single dispatcher
  owner (the refusal lists the dispatcher ids; an id or slug addresses one
  explicitly); with one active dispatcher the role token keeps its ordinary
  meaning. `home_room_id` follows the seat: whenever a lead or
  dispatcher is seated in its role's flow room, that room becomes its home —
  the project home room for a lead and its own routing room for a
  dispatcher, replacing a task-room home or none, never another flow room. A
  worker's home comes from its first non-DM agent join; a database upgrade
  applied the same rule to existing seats. It limits room bulk control to
  that agent's current home membership; `generation`
  is a **session** counter; `key_machine_id` and `key_generation`
  (migration 172) record what a key was issued for: issuing a key stores its
  hash together with the agent's current machine and generation read in the
  same transaction, and the toolbox key lookup refuses a key whose recorded
  binding no longer matches the row (the same generic unauthorized answer any
  bad credential gets). Keys issued before the migration have no recorded
  binding and keep authenticating, so a running agent survives the upgrade
  without a rotation; every statement that raises the generation (a respawn,
  a context clear, a switch) and every reassignment to another machine clears
  the stored key in the same transaction. A reactivation raises the generation
  and clears the key; its replacement is issued by the same grant that would
  hand over to a fresh instance (the standalone `agent_keys` frame before the
  next delivery, extended to grant whenever the stored key can no longer
  authenticate, so a stop on the same instance — whose supervisor dropped its
  copy at the stop ack — does not leave the reactivated agent keyless). A pause
  or resume raises no generation and keeps the key.
  `launch_path` (migration 87) is a spelling of the
  checkout's folder a Claude Code session was saved under (a link to it). The server
  validates the spelling against the checkout's resolved path on the host machine: a
  spelling that resolves to the checkout's folder — even one written identically to
  the stored checkout path — is kept in `agent.launch_path` and sent as `launch_path`
  on the delivery, and a spelling that resolves to a different folder keeps the hold
  for a supervisor whose hello lacks `supports_launch_path`. The harness is started
  in the spelling (`launch_path` on the delivery), and it is ignored once the agent is
  not a Claude agent and cleared when a switch moves it to another checkout
  (for a remote machine the server does not resolve: the launch spelling is kept and
  sent unresolved, and the remote supervisor validates it against the checkout's
  resolved path on its own machine)
  (a removed agent — `DELETE /api/agents/{id}` — is revoked; its `slug` is
  rewritten to a tombstone and `removed_slug` keeps the name its messages are
  shown under). **A slug is unique only among live agents** (migration 137
  dropped the per-project UNIQUE): a name is held by an agent that is not
  removed and not (stopped, with its home room closed, for at least 24 hours —
  `stopped_at`, backfilled from the agent's stop events, set when the desired
  state enters `stopped` and cleared when it leaves it; the 24 hours read an
  injectable clock). A freed name can be given to a new agent of the project;
  an old agent reactivated next to its successor keeps its name and the room
  shows the later duplicate as `name-2` (below).
  `approved_by` (migration 133) is the message of a person that approved this
  agent's exact harness and model choice outside its role's default pool, set
  only on an agent-initiated spawn that carried it (a person's own spawn and a
  pool choice record none)
- **session**(id, agent_id, generation, native_session_id?,
  native_session_cwd?, native_session_started_at?,
  start_mode[native_resume|fresh_with_history],
  started_at, ended_at?)
  Stopping and starting an agent increments the generation but carries the
  latest native session handle into a `native_resume` session when the harness
  has reported one. An explicit Start fresh creates `fresh_with_history`.
  `native_session_cwd` is the canonical working directory of the harness —
  symlinks resolved, path cleaned, taken on the host where the harness runs —
  at the turn whose `native_session_started` first reported the handle;
  `RecordNativeSessionStarted` records it beside the handle and every later
  `deliver` of the same session carries it as `native_session_cwd`, so a resume
  can tell that the checkout moved. A recreated turn's fresh report carries the
  recreated marker (`native_session_recreated`: the harness recreated the
  session it was delivered — the stored session directory was gone) and
  replaces the stored handle and directory when the turn's dispatch recorded
  the handle that is still stored, overwriting the replaced directory; any
  other differing handle is still `conflict`, including a marked report from a
  dispatch that recorded no handle (an older server build); a marked report
  into a session that has no stored handle is accepted like any first report.
  The exit reset keeps a handle the turn itself
  reported, while the notice and the context-delivery clear still apply.
  NULL — a session from before the column
  existed, or a handle never reported — resumes as before. A missing or broken
  native session also starts fresh. The first turn of a
  fresh session receives up to 40 recent messages from rooms the agent is in,
  newest selected by message sequence and shown in chronological order;
  imported messages and the agent's own messages are included. Each body is
  limited to 1,500 characters. These are prior context, not new requests.
  If starting needs folder or machine approval, the pending request retains
  the explicit fresh choice until it is approved.
  A model-only switch — the same harness, variant, launcher, machine and
  checkout, a different model — can keep the session instead of replacing it.
  When the agent begins such a switch, the handoff row is written with the
  status `kept` and the agent stays not-accepting while it drains: no handoff
  turn runs and no handoff summary is written. At the cutover the new
  `native_resume` session copies the outgoing session's native handle and its
  start stamp — it never mints a handle of its own — so the first turn under
  the new model resumes the same native conversation. The generation still
  rises by one, so the toolbox key clears and a warm process of the old
  generation retires. The agent is told in one targeted notice naming the old
  and new model. The switch keeps the session only when the harness resumes a
  native session under another model (Claude Code and Codex), the outgoing
  session has a started native handle, and the latest usage report puts the
  session's context under 90% of the new model's window; anything else falls
  back to the ordinary handoff path. A model name that marks a long-context
  variant matches its base model both ways when the window is looked up.
  A kept session whose first turn under the new model fails before any answer
  and with nothing a special path owns (a provider limit, a cancel, an
  interrupt, resource exhaustion) falls back once, on its own: the kept
  native session is reset and a fresh one starts with a handoff note naming
  the reason, the switch row moving `kept` to `kept_fallback`. A first turn
  that already reported spend takes the ordinary recovery path instead. A
  kept lead's first turn is not a fresh leader start: the project handbook is
  not re-sent as state from the previous leader.
  An owner or operator may request Clear context for an active agent. The
  request waits for any running turn to finish, then ends the current session
  and increments the generation. The new `fresh_with_history` session has no
  prior native session handle; the old session and turns remain in history.
  Its first turn receives the normal role, handbook, memory, and bounded
  room-history bootstrap. A warm harness process is ended before the new
  generation starts, so it cannot carry the old conversation into the next
  turn.
  A manual clear records a notable `agent_context_cleared` event with the
  requesting user; a harness-reported compaction records a notable
  `agent_context_compacted` event. Each also posts a one-line system notice in every non-archived room the agent is a member of.
- **cost_reset_marker**(id PRIMARY KEY, session_id UNIQUE → session, turn_id,
  created_at) — written when a harness session's native thread is reset (the
  harness lost the session it was to resume; the event
  `native_session_reset` carries `cost_reset:"1"` and a one-line room notice
  posts). The reset also clears the session's `session_context_delivery` row
  and nulls `cost_total` and the `tokens_*_total` of its usage rows, while
  the rows themselves remain. Until a report follows, the baseline checks
  read the session as fresh: the first report after the reset — its own
  tokens and cost, or a warm turn's deltas that seed the totals — is recorded
  as its own spend, and recording a turn report consumes the marker. A
  keep-alive ping never consumes it: a ping with no baseline records nothing
  and leaves the fresh treatment standing for the session's next real turn.
- **session_context_delivery**(session_id PRIMARY KEY → session,
  role_revision, role_turn_id, role_confirmed, knowledge_revision,
  knowledge_turn_id, knowledge_confirmed) — the role body and knowledge
  revisions a harness session last received in full, and the turns that
  carried them. A wake whose session already holds the current text (same
  revision, the carrying turn confirmed by a supervisor event, no compaction
  in the session since) delivers `{"unchanged":true,"rev":…}` instead of the
  block; the full text returns on a new session, after a compaction or a
  changed revision, and whenever the carrying turn was never confirmed. The
  marker applies only to Claude: its compaction events are reported and its
  session loss is detected, so its session is provably still holding what an
  earlier turn delivered in full. OpenCode native Linux reports compaction
  events too (including a synthetic event when a step's measured context drops
  by at least 30%), but it cannot prove the session still holds what was
  delivered, so it still receives the full text; every other harness can
  compact without reporting it, or silently start a new session when its
  session files are gone, so it always receives the full text. For Claude the role body
  additionally rides in the `--append-system-prompt` argument of every turn
  (`role_body_system` in the context, stripped from the turn JSON), so the
  system prompt and the warm process fingerprint stay stable. A full delivery
  counts as seen once the turn reports a usage event that is not `background`;
  an earlier activity event proves nothing about the session's persistence,
  and neither does a background usage, and the turn's own
  outcome settles through the process exit, not here.

On Claude SessionStart with source compact, a session-scoped hook calls the
agent's authenticated reorientation tool. It returns current identity, open
room IDs and titles; for a lead, handbook Current state and Open backlog; up
to ten recent messages each from the agent's joined home room and its own
routing room (a routing room admits only its owner dispatcher and the lead); open command
jobs; and the agent's open questions and approvals — explicit asks and
attention cards alike — each with its card message's number, room and age.
The server records quoted room content as a turn read before returning it.
The compaction prompt tells agents to retain IDs
verbatim and enumerate pending sends and owed replies. For a harness without
a compaction hook, the agent receives the same block at the start of its next
turn after a compaction is observed. Every agent's turn context carries the
same list (`open_asks`, present only when non-empty, at most ten, newest
first), so a stale card it can withdraw with `withdraw_ask` is never hidden
from it. The hook is registered per session and
never written to the harness's own configuration home.
- **agent_switch**(agent_id UNIQUE, room_id, tool, variant, launcher_id?, model,
  provider, machine_id?, checkout_path?, effort_preference?, force_handoff=0,
  state[draining|starting|failed], error, requested_at) — durable target for an
  in-place tool, model, or machine change; an omitted machine target retains the
  agent's machine

Machines and workspace
- **machine**(id, name, key_hash, approved, is_host, scope_mode[all|listed],
  disabled, redeemed_from?, revoked_at?, last_seen?, supervisor_version?, journal_id?,
  capabilities_json, harnesses_json) — the host machine is
  created approved at bootstrap; `journal_id` records the active supervisor
  journal identity. Only the active instance's capability reports are stored
  here and matched when admitting a turn. Revoking a machine also stops its
  agents in the same transaction: their key hashes are blanked and `desired`
  set to `stopped`, and the toolbox key lookup joins an approved, unrevoked
  machine on an unarchived project, so an agent key whose machine is gone (or
  whose project is archived) no longer resolves. A pending machine records
  `redeemed_from`, the address its pairing was redeemed from; `GET
  /api/machines` shows it with `key_fingerprint` (the first 16 hex chars of
  the stored key hash, computed the same way by the redeemer's supervisor
  from its plaintext key and printed there) while the machine is pending, for
  the owner to compare before approving. Only one machine
  is the host; remote machines start pending and require owner approval.
  Migration 147 adds `scope_mode TEXT NOT NULL DEFAULT 'all'` and
  `disabled INTEGER NOT NULL DEFAULT 0`. `all` admits every project;
  `listed` admits only rows in **machine_project_scope**(machine_id,
  project_id), including none when it has no rows. Both keys reference their
  parent with `ON DELETE CASCADE`; deleting a project removes its row without
  changing the machine's `scope_mode`. Only the host can be disabled, and a
  disabled machine runs no agents. `GET /api/machines` includes `scope_mode`,
  `allowed_project_ids`, and `disabled`. The owner or a global admin updates
  them with `PUT /api/machines/{id}/scope`, sending those three fields and
  receiving the updated machine. An excluded or disabled machine returns
  409 `machine_scope`, naming it and the project. Narrowing or disabling
  while an affected agent has `desired!='stopped' OR observed!='stopped'`, or
  an agent switch is draining or starting toward that machine,
  returns 409 `machine_scope_active`, listing each agent slug and project and
  saying to stop or move them first. Invalid project IDs, scope mode, or
  disabling a remote machine return 400 `invalid_request`.
  Migration 157 adds **machine_quiet_hours**(machine_id PRIMARY KEY → machine
  ON DELETE CASCADE, schedules_json, time_zone), with no row meaning off. The owner or
  a global admin updates it through `PUT /api/machines/{id}/quiet-hours`.
  Each row has `days` (a subset of Mon–Sun), `window` (one or two hour digits,
  two minute digits, 00–23 hours and 00–59 minutes) and `cores` (integer at
  least 1, default 2). A crossing window belongs to its start weekday; an
  empty day set or equal endpoints disable the row. Overlapping active rows
  use the lowest core limit. A malformed row returns 400 naming its one-based
  number; zones `time.LoadLocation` cannot load return 400. The machines list
  includes stored settings, a zone-adjusted settings object, and override
  flags and raw values from the connected supervisor's hello. An explicit
  window value supersedes the stored schedules when its override flag is true.
  The machines API also returns `server_version` and `older_build` beside
  `supervisor_version`. `older_build` is true only when the supervisor's
  parseable release tag in its hello is older than the server's parseable
  release tag. A describe-style `-N-g<sha>` suffix counts as its tag, so a
  development build of the same tag is equal; an unknown build has no badge.
  Remote machines are disabled in the v2.0 series (experimental; they come
  back in v2.1): unless the server's environment sets
  `AIMEBU_FORCE_ENABLE_REMOTE_MACHINES=1`, creating a pairing
  (`POST /api/machine-pairings`), redeeming a token
  (`POST /api/machine-pairings/redeem`) and approving a pending remote
  machine (`POST /api/machines/{id}/approve`) are refused with 409
  `remote_machines_disabled`, and so is starting, switching, resuming or
  continuing an agent on any machine that is not the host — spawn, switch,
  resume, Claude-session continue and team setup all go through the same
  helper (`requireMachineAllowed`, internal/server/machine_remote_guard.go).
  The enforcement boundary is the machine's connection: while the mode is
  off, the server does not admit a remote supervisor's `hello` at all — it is
  answered with an `remote_machines_disabled` error frame (whose message names
  `AIMEBU_FORCE_ENABLE_REMOTE_MACHINES`) and the connection is closed, so no
  frame of any kind (a spawn, a turn, a pending spawn, a resume) can reach a
  remote machine from any path. The host machine is unaffected in both modes.
  The per-request 409s are the user-facing messages for the same rule, not the
  boundary. Already-paired remote machines stay listed; their supervisor is
  disconnected at its hello, its agents do not run, and stop or pause do not
  reach them while the mode is off. A scope resume
  that would start an agent on a remote machine skips it as not runnable: the
  skip is persisted with the agent's id, the scope keeps its hold on the agent,
  and a retry posts no further change. `GET /api/machines` carries
  `remote_machines_enabled` so the web can hide pairing and remote machine
  choices.
- **supervisor_instance**(machine_id, journal_id, build, environment,
  state[active|retiring|gone], first_seen_at, last_seen_at, gone_at?) — PK
  (machine_id, journal_id) (migration 140). A machine can run several
  supervisor processes at once, local or remote, each with its own journal; an
  instance is named by its `journal_id` (the one `hello` carries). `build` and
  `environment` are what its `hello` reported. A local hello matching the
  server's build and environment becomes active. A remote hello becomes active
  when its build matches, or when no connected build matches. A `drain_only`
  hello never becomes active. `retiring` is an instance that finishes the
  work it holds; `gone` is one whose journal is finished or lost, and marking
  one gone loses only the open turns and jobs it owns. The migration creates one
  active instance per machine that has a `journal_id` and gives every open turn
  and job that journal as owner. `GET /api/machines/{id}/instances` lists the
  host and remote instances, including each instance's `server_version` and
  `older_build`. The badge is informational: it does not change dispatch,
  drain, or an instance's open turns. Only a remote instance can be marked
  gone by hand. When two instances of a machine are recorded active and one has
  had no server connection for about ten minutes, the server emits one
  `supervisor_multiple_active` event per machine and instance until only one is
  active again.
- **machine_harness_setting**(machine_id, tool, variant, enabled,
  override_path) and **machine_harness_activity**(machine_id, tool, variant,
  actor, old/new enabled and path, created_at) — owner settings and their
  append-only audit history. The supervisor validates executable paths before
  a setting is persisted.
- **machine_pairing**(token_hash, name, created_by, expires_at,
  redeemed_at?, machine_id?) — a ten-minute, single-use pairing token. Its
  redemption creates a pending machine, records the redeemer's address on
  it, and returns a private key once; the redeem update is guarded by
  `redeemed_at IS NULL` with a rows-affected check. Minting a new token for
  the same name expires the name's earlier unredeemed tokens at once.
- **project_machine_folder**(project_id, machine_id, folder) — the remote
  machine's path for a project. The host uses `project.folder` directly. Only
  the instance owner or an admin can set a remote mapping.
- **project_machine_allowed**(project_id, machine_id, approved_by,
  approved_at) — owner admission of a remote machine for one project; the
  host is implicitly allowed. Migration backfills machines already hosting
  agents in their mapped folder. A new remote mapping alone does not admit
  agents; changing the mapped folder clears admission, withdraws pending
  approvals against the old mapping, and opens replacement requests.
- **agent_boundary_grant**(agent_id, machine_id, canonical_path, approved_by,
  approved_at) — one-time owner approval for that agent at that exact folder
  on that machine. It does not grant another agent or another machine.
- **boundary_pending**(inbox_id, agent_id, machine_id, canonical_path,
  operation[spawn|switch|reactivate], mapped_root, prior_desired, requester,
  state) — one open admission request per agent, linked to an ordinary
  approval inbox item. Approval checks that the machine's mapping still
  matches the requested mapping and preserves a prior pause on spawn.
- **room_worktree**(room_id, base_ref, base_commit, branch_name,
  relative_path, state[pending|ready|failed|preserved|removed], reason,
  dirty_base_count) and **room_worktree_instance**(room_id, machine_id,
  canonical_path, base_commit, dirty_base_count, state, reason) — a task
  room's opt-in checkout and each
  machine's independent Git worktree. No row means the project folder.
- **agent_worktree**(agent_id, room_id, machine_id, name, branch_name,
  canonical_path, base_ref, base_commit, dirty_base_count,
  state[ready|preserved|removed]) — an agent-specific Git worktree created by
  an earlier release. Agents may share a room checkout; no writer slot is
  required. Existing worktrees remain available until explicitly removed.
- **machine_launcher**(id, machine_id, tool, name, label, command, args_json,
  env_refs_json, enabled, containerized, agent_server_url?, path_maps_json,
  visible_roots_json, supports_toolbox, preset) — the **harness** a machine
  offers (the product calls it a harness; the table keeps its name because
  agents, switches and dispatch reference it): one unique name per tool and
  machine, an owner-facing `label`. Owner configuration and stable ID select
  execution; `variant` is a compatibility alias. Environment references store
  variable names only. **machine_launcher_activity** records owner changes
  (`save`, `delete`, `models`, `providers`, and `model_default` when an agent's removed model
  was replaced by the default). Nothing is seeded: a new machine has no
  harness. Migration 69 deleted the seeded launchers that were disabled and
  unused, cleared `preset`, set labels and copied the old per-tool model list
  into each kept harness; migration 28 had carried forward Docker choices and
  sampled `AIMEBU_ALLOW_NATIVE=1` once. `docker` is a reserved name (an alias
  for `harness-docker` in older API requests). Active or stopping agents
  (including revoked agents) and in-flight switch targets block edits and
  removal until their stop or switch is observed.
- **harness_provider**(launcher_id → machine_launcher ON DELETE CASCADE, id,
  position) — PRIMARY KEY (launcher_id, id). A custom OpenCode provider: an
  OpenAI-compatible endpoint whose models are ordinary `harness_model` rows with the
  slug `<id>/<model>`. **Only the id is stored**: the endpoint, its npm package, its
  name, the NAME of the environment variable its key is read from and the context and
  output limit of each model are the machine's own OpenCode config, read by the
  supervisor at the start of every turn (see the `deliver` and `detect` provider
  fields). No key or key value is stored anywhere. `id` matches
  `^[a-z][a-z0-9-]{0,39}$` and is not one OpenCode ships (`openai`, …); at most 16
  providers per harness. The list is replaced whole, with the same revision check as
  models (`stale_providers`); dropping a provider that models still use is refused
  (`provider_in_use`) unless its models are removed in the same transaction (the
  refusal lists every such provider, `in_use`). Changes are logged as `providers` in
  `machine_launcher_activity`. Migration 91; migration 199 rebuilds the table to just
  those three columns (the endpoint, key and limit columns are dropped, not left dead:
  the machine's config is the only source; the server log names each dropped provider by
  id, endpoint and key variable name before the drop).
- **harness_model**(launcher_id → machine_launcher ON DELETE CASCADE, slug,
  label, note, is_default, position, source, available) — PRIMARY KEY (launcher_id, slug); a
  partial unique index allows one default per harness. The slug is the exact model
  id the harness is started with (never an alias). There is no default model:
  `is_default` stays in the schema, unused and read as 0 (dropping the column
  would rewrite every row for no behavior change; migration 180 clears it), and
  an edit payload that still carries the retired `default` flag is accepted and
  stored without it. `source` is `manual` for old rows and hand-added models, or
  `detected` for models found by a harness listing. The one-click reload detects and saves, removing missing detected
  models while retaining manual ones. A detected model still used by an
  agent remains as `available=0`: it stays in that agent's configuration and
  is hidden from the harness list and new spawn choices. A model the owner
  removes is never replaced: the agent keeps the model it has, and a harness
  that refuses it fails the turn through the ordinary recovery path; the agent
  card carries `model_unlisted` while its model is not on its harness's list.
  Spawn and switch accept only available models, and every spawn and switch
  names its model (an omitted model is refused, 400 `model_required`). A spawn that names part of the
  harness but no model — a tool and variant without a launcher, or a model alone — is completed by the role's
  default pool entry that matches what it names, and counts as the role default; when no pool entry matches, it
  is refused, 400 `model_required`. A spawn that names a
  launcher but no model is never completed by the pool and stays refused, 400 `model_required`. The old global
  `spawn_model` table is gone. Migration 69 copies the old per-tool list into every
  kept harness (its first entry the default) and adds, after them at position 1000
  and up and never as the default, each model an existing agent or pending switch
  uses that the list lacked, so that no live agent changes model; a harness that
  would only have those gets its first as the default. Migration 104 adds
  provenance and availability, treating all existing rows as manual. A tool whose launchers would
  all be deleted (disabled, unused, seeded) keeps one disabled launcher (the host's
  native one, else its first by name) when its list differs from the seeded one in an id, a label or its length,
  so an edited list survives; a list that is dropped is written in full to the log.
- **checkout**(id, project_id, machine_id, canonical_path, writer_agent_id?,
  writer_state[none|reserved|releasing]) — UNIQUE (project_id, machine_id,
  canonical_path); container mounts map to the host canonical path so
  aliases within a project resolve to the same checkout. Different projects
  may use the same physical folder and retain separate checkout records.

Execution
- **note**(id, agent_id, message_id, room_id, state (§3.1), wake_reason,
  created_at) — notes other than `worker_idle` remain unique per
  `(agent_id,message_id)`; separate idle-worker stretches may queue distinct
  `worker_idle` notes referencing the same message.
- **dispatcher_round**(assignment_message_id PRIMARY KEY, project_id, room_id,
  dispatcher_id, expected_json, created_at, superseded_at?, canceled_at?,
  alerted_at?, alerted_event_id?, alerted_message_id?) — migration 206; one
  row per committed dispatcher assignment that declared `expects_replies`.
  The assignment message ID is the round key, `expected_json` is the validated
  distinct recipient ID list, and the advance/alert timestamps keep the stall
  sweep bounded and idempotent. No reply or wait state is stored here: replies
  and durable waits are recomputed from the existing message, note, turn,
  command_job and inbox_item rows.
- **turn**(id, agent_id, session_id, generation, room_id (originating),
  parent_turn_id?, attempt, mode[normal|correction|diagnostic],
  exec (§3.2a), outcome (§3.2b), settle[pending|settled], cancel_intent,
  terminal_event, report_json?, policy_json?, login?, journal_id?,
  effort_requested?, effort_effective?, effort_source?, effort_provider_value?,
  started_at?, ended_at?)
  — at most one turn per agent with exec in (pending, running); `journal_id`
  (migration 140) is the supervisor instance that owns the turn: it is set when
  the turn is dispatched (the journal of the connection it is sent on) and read
  only by that instance's `hello` reconcile (§5). Spawn effort overrides the
  selected role-pool entry, the resolved preference stays on the agent, and
  each turn snapshots it before launch. An explicit `effort: ""` on a spawn is
  the clear: the agent gets no preference, so the pool entry's effort does not
  stand in for it, while an omitted field leaves the pool default to apply.
  A turn dispatched to a supervisor whose `hello` said `supports_effort`
  records the selection from the preference (§4.1); one dispatched to a
  supervisor without it records unknown, even when an earlier dispatch of the
  same turn had recorded more, because the supervisor would drop
  `Delivery.Agent.Effort` as an unknown JSON field and launch with the
  harness's own effort. Null means no reliable level was
  observed; reasoning content or token usage alone never supplies one. A
  non-null value is not evidence of provider acceptance. A preference the
  selected harness cannot pass is refused before the harness process starts,
  with a named error, and is never silently clamped or relabeled. The dispatch
  records the selection while the turn is pending, from the same static level
  list the launch rechecks; a turn without a preference, a harness without
  effort control, or a level outside the list records unknown, and a
  redelivered turn keeps the snapshot it already has.
  While `server.effort_enabled` (`AIMEBU_EFFORT`) is off, the default, the
  dispatch passes no effort on any delivery and records the turn's selection as
  unknown, so every turn runs at the harness's own effort; stored preferences
  and pool entries are kept and apply again once the switch is on, and the
  supervisor never gates effort itself. Responses that describe effort (the
  spawn catalog, agent cards, message usage, the session) carry
  `effort_enabled` so a client can hide effort while it is off.
- **turn_note**(turn_id, note_id)
- **turn_room_read**(turn_id, room_id) — PK (turn_id, room_id); a room whose
  content the turn was given beyond its notes: what a toolbox read returned
  (`message_get`, `room_history`, `memory_recall`, `memory_list` of a task
  room, `list_schedules`, the lead's recoveries, `agent_output`), recorded against the agent's
  active turn and its most recently started one before the read answers (a
  read that cannot be recorded answers an error, not the content), and what
  the turn's context quotes (`recent_room_history`, `referenced_messages`, the
  rooms of a worker turn whose `worker_output` a notice delivers);
  migration 129. A turn that started before migration 129 ran (its
  `schema_version.applied_at`) and has no row here is judged by every room its
  agent was a member of when it started (`room_member` joined/left), private
  chats included, so it is withheld from a reader who cannot read one of them;
  the project owner is no exception: such a turn whose agent was then in a
  private chat the owner is not an active member of is withheld from the owner
  too, as any turn that served that chat is;
  when that membership is not recoverable (no membership of the turn's own
  room covers its start) the turn cannot be placed and is withheld from every
  reader. One store rule gives these rooms to the log viewer, `agent_output`
  and a notice's `worker_output`
- **command_job**(id, agent_id, generation, machine_id, project_id, room_id,
  label?, cmd, cwd, timeout_seconds,
  state[queued|running|done|cancelled|cancelled_unconfirmed|timed_out|lost|
  failed], exit_code?, log_path, visible_log_path?, visible_cwd?, log_bytes,
  tail_truncated, error?, inferred, note_message_id?, started_at?, ended_at?,
  created_at, journal_id?) — one long
  command an agent starts **outside its turn** (migration 121; `journal_id`,
  migration 140, is the supervisor instance that holds the job, set when it
  is created): it runs under
  the supervisor in the agent's own checkout, with no turn row, no usage and no
  turn limit, and its end wakes the agent with a note. The log lives at
  `<checkout>/.aimebu/commands/<id>.log` (the runtime state no commit carries),
  so the path the note quotes is one the agent can open from its own Bash. At
  most 2 per agent (`queued` or `running`); `cwd` stays inside the checkout;
  `timeout_seconds` defaults to 3600 and is capped at 21600. `failed` is a job
  the machine refused to start (the tool call itself says why, so nothing
  wakes); `inferred` (migration 228) says the server recorded the end on its
  own inference, not on the machine's report: the cancel path's `not_running`
  branch, the `command_report` sweep and the hello reconcile each close a job
  they hold as `running` as `lost` with it set, as do the never-started
  `failed` and the cancelled-before-start `cancelled` ends, including the
  ones the stop with `cancel_commands` closes (the migration
  backfills the flag for existing rows of those two; older `lost` rows cannot
  be told apart and stay terminal). Only an inferred end gives way to the
  machine's evidence: a reported `command_ended` replaces it — state, exit
  code and error — and rewrites the job's one completion note in place
  (`note_message_id`), so the agent is woken once and the note never stays a
  false statement; a machine-reported end, including a reported `lost`, and
  every other terminal state stay final. `lost` is one whose end a supervisor
  restart could not learn (an inferred end: a cancel answered `not_running`, a
  report that stopped listing it, a hello that named it in no open list), or
  one the machine itself reported lost (final);
  `cancelled_unconfirmed` is a cancel in a container that could not be
  confirmed gone. A running job that its supervisor's latest `command_report`
  (§4.1) does not list also ends `lost`, with an unknown exit.
- **command_cancel**(job_id, actor_id, actor_slug, created_at) — one pending
  attribution for a cancel the supervisor answered `ok` for another agent's
  running job (migration 221): the caller who asked for it. Written only
  while the job is still `running`, first writer wins, and never for the job's
  own agent. Consumed and deleted in the transaction that records the job's
  end; that transaction posts the room notice naming the actor only when the
  end reports a cancel kill, never when the job ended on its own. If the job's
  end was already recorded as a cancel kill when the `ok` result arrives, the
  cancel path posts the notice itself and writes no row. A cancel the
  supervisor answers `not_running` posts no notice: an inferred `lost` is not
  a cancel kill, and a cancelled job that really finished (its late end
  replaces the inference) keeps only its real end's completion note. A job
  that ends `lost` posts no notice.
- **outbox**(id, turn_id, answer_rev, idx, agent_id, room_id, body,
  visual_plan_json?, appendix_pages_json?,
  reply_to?, thread_root?, ask_json?, needs_attention,
  proposed_answers_json?, open_questions_json?, attachments_json?, digest,
  state[proposed|validated|invalid|committed|held|superseded],
  held_reason?[invalid_after_correction|room_closed|not_member|
  stale_generation|correction_unavailable], dedupe_key UNIQUE)
- **receipt**(id, turn_id, answer_rev, digest, result_json, created_at) —
  UNIQUE (turn_id, answer_rev); the server's durable answer acknowledgement
- **request_key**(actor_kind, actor_id, kind[spawn|team_spawn|control|
  scope_control|switch|inbox_answer|recovery_decision|room_create|room_close|
  schedule_create|leaderboard_start|dm_agent|dm_human|command_run], key,
  request_digest, result_json, created_at) —
  UNIQUE (actor_kind, actor_id, kind, key); same key + same digest → original
  result; same key + different digest → `conflict`. The `kind` column has a
  CHECK constraint (migration 52 rebuild, extended with `dm_agent` by migration
  81, `dm_human` by migration 87 and `command_run` by migration 121) listing
  exactly the values above, so a new kind needs a migration. `team_spawn` is reused by keyed team-flow
  migration requests; `leaderboard_start` is retired (the leaderboard rows
  were deleted by migration 56). The kinds written today are spawn, team_spawn,
  switch, scope_control, control (agent lead tool), room_create, room_close,
  schedule_create, inbox_answer, recovery_decision, dm_agent (a private
  message to an agent, named by agent ID or `slug@project`: a lead to an agent of its own project or the lead of another
  project, the dispatcher to an agent of its project it manages (its durable owner),
  any other agent to its own project's lead or its durable owner dispatcher (or
  the sole live dispatcher when the project has exactly one); a non-leader
  message to the project's advisor is refused with 403 `forbidden` ("only the
  project leader may consult the advisor; bring the question to the leader
  instead"); a dispatcher messaging another dispatcher is refused with 403
  `dispatcher_dm_lead_only` ("dispatchers coordinate through the lead, each in
  its own routing room");
  `dm_agent` from an agent to another agent of its own project with which it shares an open non-DM room (home, task or general) is refused with 409 `shared_room_exists`. The error names those rooms (id and title) and tells the caller to post there. `force:true` bypasses it. A chat that already exists between the two still receives a forced message. Cross-project lead chats are unaffected;
  the name resolves only among projects the people behind the
  turn may reach, `not_found` is answered only for a reachable project, and a note from an agent of another project carries its agent ID), dm_human (an agent's private message to a person of
  its project) and command_run (an agent's long command outside its turn).

Inbox, usage, events, settings
- **inbox_item**(id, project_id, room_id, message_id?, turn_id?,
  agent_id?, requester_kind, requester_id,
  kind[question|approval|recovery|delivery_failed|usage_info|usage_limit|pool_change|system_alert],
  options_json?, state[open|resolved|withdrawn|superseded], rev, answer_message_id?,
  resolved_by?, resolved_at?, created_at, lead_due_at?, recovery_lead_id?) — `assignee` returns in slice 4.
  A provider usage-limit exit holds the agent's new turns and leaves the failed
  turn's notes queued. It creates no recovery item while the limit holds. The
  owner sees one open `usage_info` notice per machine, tool and account (the
  login, or the tool when none was recorded), whatever reset time each paused
  agent met; it names the account and the number of paused agents, and says
  the paused turns continue on their own when the limit lifts (without a
  reset time in the payload: once fresh usage shows headroom). The latest
  reset time also rides in the payload (`reset_at`, ISO UTC, with the count
  and account) and the client renders it in the viewer's own zone. The notice
  updates in place as agents join or leave and resolves when none remain.
  Retry now and Abandon remain available by hand. A card an older schema left
  open (keyed by an exact reset time) is folded into the account card on the
  next sync. A repeated limit
  after an automatic retry raises an ordinary recovery item instead of
  automatically retrying again in the same window. If it repeats within three
  minutes, that item explains that the automatic retry failed again within
  three minutes.
  A worker recovery is assigned to whoever manages the worker when `worker_recovery_to_lead` is on: its durable owner (`assigner_agent_id`, NULL owned by the project's lead) while that owner is an active healthy manager able to lead or spawn, otherwise an active project lead. While `lead_due_at` is set it is hidden from the people's Inbox and cannot be decided by a person; a `worker_recovery` note wakes that manager. It may list and decide its project's assigned recoveries (`list_recoveries`, `resolve_recovery`), and it may still decide an open one the sweep has already handed to the people's Inbox: that take-back resolves the item, closes the Inbox card, and the room notice names the manager that decided it, until a person resolves the item first. The periodic dispatcher sweep clears `lead_due_at` after the configured interval or when the manager becomes unavailable, and emits `inbox_item_created` so the ordinary human card and notification appear — except that each sweep tick that finds an infrastructure failure on the manager's own turns that the item has not been credited with yet (a turn that never started, a resource retry or continuation, or a process exit the harness reported as a failed start) stretches the wait by the configured interval again instead of escalating, at most four stretches per item, so a manager failing on resources keeps the decision but cannot hold the item for ever. A lead's own recovery goes directly to people. A worker paused by the loop budget (60 turns woken by another agent's message in one room within ten minutes) raises the same kind of item — choices Continue and Abandon, no `turn_id`, reason `turn_budget` — and is routed to its manager the same way, except in the project's home room, where it stays with people. Only a wake caused by another agent's message counts toward that budget: a finished `run_command`, a scheduled or any other system note, and a person's message never do. A worker paused by a compaction loop (three automatic compactions of an active agent within the configured window, default ten minutes, in the current supervisor capability epoch without durable progress between every adjacent pair) raises a `compaction_loop` recovery item with the same Continue/Abandon choices, no `turn_id`, and the same manager routing, except in the project's home room, where it stays with people. The pause sets `desired=not_accepting`, requests a `requeue` turn interrupt of a running ordinary turn, and never falls back to stopping the agent; every missing capability, non-running turn, non-interruptible mode, failed send or timeout stays recorded on the open item while queued notes remain queued. A successful Continue appends `agent_compaction_loop_reset` and makes the agent active; Abandon withdraws only the item's room's notes queued at or before the item. A second automatic compaction while the item is open creates no second item, event or interrupt; a team-flow migration in progress defers evaluation. The people's Inbox may offer a bulk Retry over the open recovery cards a person can decide; each card is decided on its own through the same decision endpoint, with its own revision and idempotency key, after one confirmation names the agents whose work would run again. Agent cards and health flags expose the current ownership without guessing: an open recovery or delivery-failed item with people is `recovery_state=people` and carries the exact `recovery_inbox_id`; one still with a manager is `manager`, with `recovery_manager_id` and `recovery_manager_slug`; a `recovery_block` that has no open recovery or delivery-failed item, no pending or running turn (normal, diagnostic or continuation), no unresolved lost turn (a lost turn with no `recovery_override`, `recovery_quiescent` or `recovery_overlap_override` event), and no provider-limit hold stays `orphaned` until the block is repaired, and its health entry carries `recovery_orphaned` (a block that still has any of those holds is not orphaned even when no open item carries it). An orphaned block is cleared by the project owner, an operator or the instance owner through `POST /api/agents/{id}/recovery/clear` (204, idempotent; 409 `invalid_transition` while a hold remains), by startup repair, and by the dispatcher maintenance sweep once no hold remains. Held and recovery health flags carry `owner` (`people` or `manager`), `inbox_id` only for the exact item with people, and `manager_id`/`manager_slug` when with a manager.
  An agent's ask (a question or approval raised through `ask`, kinds `question` and `approval`) from a non-lead agent is routed to whoever manages it when `worker_recovery_to_lead` is on: its durable owner (`assigner_agent_id`) while that owner is an active healthy manager able to lead or spawn, otherwise the project's healthy active lead. An agent a person spawned, which has no durable owner, and a lead's own ask go to people as today. While `lead_due_at` is set the ask is hidden from the people's Inbox and a person's answer route answers 409 `with_manager`; a `worker_ask` note wakes that manager in a room they share (the ask's room when the manager is seated there, else the project's home room). The manager answers or escalates it with `answer_ask`; the periodic dispatcher sweep escalates it after `worker_recovery_escalate_minutes`, or at once when the manager becomes unavailable, and emits `inbox_item_created` so the ordinary human card and notification appear. People still see the ask in its room while it waits: its card says it waits for the manager and when it escalates, with its answer controls unavailable.
  An agent's attention card (a message with `needs_attention`, `proposed_answers` or `open_questions` and no `ask`) of the same non-lead agent is handed to the same manager the same way: while `lead_due_at` is set the card is hidden from the people's Inbox and carries no `attention` mark, a `worker_ask` note wakes that manager, `answer_ask` answers or escalates it, the sweep escalates it as for an ask, and once escalated it is an ordinary open question item listed in the people's Inbox in any room; an agent with no manager keeps its card with the people as before.
  A `pool_change` item (requester `system`, `requester_id` `pool:<project>`, in the
  project's home room, at most one open per project) lists the agents a pool
  change left on a model the pool no longer lists. Every transition emits the
  events the web client refreshes on: `inbox_item_created` when the item is
  raised, `inbox_item_updated` when the open one changes (a respawn failure
  recorded, an agent added or dropped), and `inbox_item_resolved` when it is
  decided or withdrawn — each with `inbox_item_id`. A re-check that changes
  nothing (a role save that did not touch the pool in force) writes nothing and
  leaves the item's revision alone, so a card on screen does not go stale. Only
  the project's owner and
  admins who are members see it (an operator does not) and may decide it
  (`POST /api/inbox/{item}/decision`, 403 for anyone else): `respawn` (the
  default) switches each listed agent to its role's next pool choice through the
  harness switch with its handoff, starting each one once no turn of it is
  running; `keep` leaves them. `keep_agents` names agents to leave as they are
  under `respawn`. The switch runs on the server's behalf with the decider
  recorded as its actor (the decision was authorised when made, so the person's
  owner/operator membership check of the switch route is skipped for this path
  only), and each respawn advances the role's rotation cursor as a spawn does,
  so several agents of a role spread over the pool. An agent
  switched to an explicit choice (a person's own switch) is taken off the
  respawn queue when the switch is requested, and the queue's pass drops any
  queued agent whose origin is no longer `pool`. The dispatcher pass
  re-checks before each switch begins that the decision's decider is still an
  owner or admin of the project; one who is not any more fails the respawn with
  that reason, and the agent stays as it is. A respawn that cannot begin
  (machine unavailable, launcher missing, ...) raises the item again, or
  updates the open one, listing the agent with `respawn_error` (`respawn
  failed: <reason>`); the person can respawn again or keep. A kept agent is recorded against the pool in force
  (`pool_kept_sig`) and is flagged again only when that pool changes. The
  listing carries `pool_agents` (agent, role, room, harness, model, `busy`),
  read live, so a stopped or switched agent leaves it.
  A `system_alert` item is server-written and read-only: its requester is
  `system`, it lives in the project's home room, its `options_json.inboxAsk`
  carries a `subtype` (`disk_space_low`) and the notice text, it is visible to
  the project's owners and instance owners/admins and hidden from
  operators/viewers, `can_decide` is false, and answer, dismiss, decide and
  withdraw refuse it. There is one open item per project and requester
  `disk_space_low:<machine_id>:<volume>`; `RecordMachineDiskReport` creates it
  on the rising edge of the disk-space-low notice alongside the existing
  system-room message, even when that notice was already present, and resolves
  it automatically with reason `below the notice level` when hysteresis clears,
  `volume no longer reported` when the volume leaves the report, or `machine
  revoked` on `RevokeMachine`; `ArchiveProject` withdraws it.
  `inbox_item_created` carries `{inbox_item_id, kind:"system_alert", subtype}`
  and `inbox_item_resolved` carries
  `{inbox_item_id, resolution:"resolved", reason, source:"system", subtype}`.
  `usage_alert` is not a stored kind: the inbox listing appends it as a
  virtual row for each open provider usage alert (built in
  `internal/server/inbox.go`, shown to admins), with no table row behind it.
  Its ID uses the `usage_alert_` prefix and stays stable across a limit
  guard hiding and releasing the row; stored items keep `inb_` IDs. The
  browser deduplicates `usage_alert` notifications by that ID in memory for
  the page session, independent of a bounded `sessionStorage` history (the
  newest 100 IDs per signed-in user and server), never by text or membership
  in the previous snapshot. A guard holding and releasing alerts, even more
  than 100 at once, does not replay unchanged IDs, and eviction from the
  persisted history cannot make an unchanged open alert fresh; a new ID
  (escalation, reset cycle or account) announces once. A reload keeps only
  those newest 100 persisted IDs, so an older alert that reappears after a
  reload can announce again; another tab, user or server starts fresh. The
  native shell routes both `inb_` and `usage_alert_` targets to the Inbox
  item. A usage window reset is not an alert: it is listed as a virtual
  `usage_notice` row in state `notice` for an hour, which the Inbox list and
  count leave out and the browser shows once as a toast.
  A rejected usage login is a virtual `usage_alert` row too, one per
  rejection episode of a profile whose poll got HTTP 401 or 403: its
  question names the tool, the profile and how to log in again, it closes
  when the profile reads `ok` again or its account disappears, an inactive
  profile gets only the notable `usage_login_rejected` system event, and the
  episode state is stored in `usages/alerts.json`, so a restart inside an
  episode raises nothing; it is not behind a toggle and account-limit holds do
  not hide it.
  An open agent `ask` question or approval (a card carrying an ask object: an
  approval, a question with options, or a free-text question) waits for its
  answer through the ask itself; no message of a person's supersedes it,
  threaded or plain, so its answer controls stay until the person picks an
  option or answers a free-text question through the ask. It becomes
  `superseded` only when the asking agent commits a later ask for the same
  question in the same room (an ask whose text is the same) or explicitly
  replaces it (a later ask posted as a reply to the ask's card); a plain
  message, a newer attention card and a different question leave it open, and
  the agent closes an ask it no longer wants with `withdraw_ask`. System
  messages, other agents' messages and messages in other rooms never supersede
  it. Any open question or approval attention card (a
  card without an ask object) also becomes `superseded` when the same agent
  raises a newer card in the same room or when that agent replies to the card.
  A person's reply in the card's thread supersedes it only if the card offers
  no proposed answers or open questions. A card with proposed answers or open
  questions remains answerable until a person answers it through its controls
  or the Inbox answer route. Supersession and
  the new message commit in one transaction. A superseded item only leaves the
  Inbox listing and the unseen count: it is not closed, its chat answer
  controls stay active, and an inbox answer still resolves it
  (`superseded → resolved`). Migration 117 applies this rule once to existing
  open agent asks with a later qualifying room message.
  A recovery raised in a chat between agents is shown to every person who is
  a member of that chat and to every owner or operator of the item's project, whether or not they are a member of
  that chat; seeing it does not
  widen who may decide it, which stays as the recovery rules above say. A
  question raised there keeps the question rule above.
- **usage_record**(id, source_event_id UNIQUE, turn_id, agent_id, room_id,
  project_id, tokens_in?, tokens_out?, tokens_cache_read?, tokens_cache_write?,
  context_used?, context_window?, compaction_threshold?, cost_est?, cost_total?, tokens_in_total?,
  tokens_out_total?, tokens_cache_read_total?, tokens_cache_write_total?,
  model?, partial,
  source[measured|estimated|unavailable], created_at) — `cost_est` is what one
  turn cost and is the only cost anything sums (limits, cards, totals). Claude
  reports a resumed session's whole spend in every result, so the store keeps
  that running total in `cost_total` and prices a turn as the difference from
  the native session's previous total, including across a stopped/start
  generation boundary (a fresh session's first report is its own cost; a
  total that went down is an unknown cost, never zero). The first report of a
  session that continues history the store never measured (a native resume of
  a v1 legacy session, a fork) has no baseline: it records no cost and is
  marked `estimated`, never the whole lifetime. The four `tokens_*_total`
  columns remember a session's last reported token totals the same way
  `cost_total` remembers its cost total: a cold Codex turn reports the
  thread's running token totals (earlier turns included), so the store prices
  the tokens as the difference from the session's previous totals, under the
  same fresh/resumed/unknown rules, and a native session that is lost takes
  its remembered totals with it. A row of own per-turn deltas (a warm Codex
  turn) remembers the totals the session is left at — the previous totals
  plus its own — so the next cold report subtracts the warm turns too. A row
  that records no cost carries the chain's last remembered cost total forward
  unchanged, so the next costed report subtracts from that total; a chain with
  no costed row yet has no baseline, and its first costed report counts in
  full.
  `partial` marks what a
  turn spent before it ended without a report (killed, crashed): Claude gives
  its input and cache tokens only (its output tokens and cost stay unknown),
  opencode its steps' totals, and vibe the session's totals less what they were
  before the turn, with Vibe's own cumulative cost as for Claude (a resumed
  session whose earlier totals cannot be read reports no tokens, only the
  cumulative cost; a killed turn that left the totals unchanged reports nothing).
  Codex uses the dated model price list when its model
  and token counts permit; those rows have `source=estimated`, while a cost
  reported by a harness has `source=measured` (a report the store cannot turn
  into the turn's own spend is marked `estimated` too). `model` is the one the harness
  named, else the agent's.
  `compaction_threshold?` is the context size the harness auto-compacts at, as the
  harness's own configuration named it when the turn ran and carried it on the usage
  report (nil when its configuration names none, or the launch could not read it).
  The agent card's memory bar divides `context_used` by the first threshold that
  names one — this column, else the pre-compaction context of the most recent
  automatic compaction (a manual request or a forced pre-start compaction does not
  teach it) observed for the same harness and model from any agent in the project
  (`learned`; a harness compacts by harness and model, not per agent, so one
  agent's compaction teaches every card on that model), else `context_window`
  (`model_window`) — and says which of the three it used: a harness that compacts
  well below its model's window (Claude Code, Codex) would otherwise read far from
  its next compaction. The model-window fallback is labelled "compaction point
  not known yet", never as the compaction point.
  Indexed by
  (agent_id, created_at), (room_id, created_at), (project_id, created_at) and (turn_id) (migration 75),
  and by (created_at) for the usage insights range (migration 201),
  with turn(room_id, started_at) and room(project_id), so the limit checks, the
  agent card and the profile never scan the table; a test asks SQLite for
  each plan
- **`GET /api/usages/insights?range=7d|30d|90d&tz=<IANA zone>`** answers one
  document for the Usage tab's Insights view: the KPI tiles, the daily cost by
  model and the model table, the cost per hour and the weekend,
  evening-and-night and working-hours splits, the switches and limit stops per
  day, the cost by project, room and role with the sessions by role and harness,
  the quota peaks in each five-hour window per account, the per-harness tables,
  and the list of what the data cannot answer. `range` defaults to `30d` and an
  unknown value answers `400`; `tz` defaults to `UTC` and an unknown IANA zone
  answers `400`. Days and hours are bucketed in `tz`. The range is half-open:
  a quota reading sampled at the range's end instant belongs to the next
  range, not this one. Every figure comes from
  aimebu's own data: `usage_record`, `turn`, the agent's role and harness, the
  provider-limit and quota-switch events, and the quota switcher's decision
  journal. A token count nobody reported is `null`, never `0`, and so is any
  figure that cannot be known. The route requires a signed-in person and reads
  only the projects that person belongs to; another project's name or room never
  appears. The account and quota sections are filled only for the owner and the
  global admins; anyone else reads `quota.available: false`, an empty
  `kpi.peak_weekly_quota`, `kpi.accounts_seen: null`, `switches.automatic: 0`
  and the `accounts_restricted` gap. `kpi.projects` counts the projects with
  usage in the range, not the projects the person belongs to, and
  `kpi.accounts_seen` counts the accounts with a weekly quota reading in the
  range, `0` when a reader with access has none. Each `by_harness.codex` row
  also carries `responses`, the number of responses the harness recorded. The
  route reads the read pool, never the write lock.
  Every per-series figure carries the four metrics side by side: `cost` (the
  summed cost, `null` when no turn reported one), `tokens` (input plus output,
  with `tokens_cache_read` and `tokens_cache_write` beside it as the split),
  `turns` (the number of turns) and `agent_seconds` (the summed turn duration,
  `null` when no turn recorded an end). A metric nobody reported is `null`,
  never `0`. Where a series already carried one of these names it keeps it and
  no duplicate is added: `cost` on every series, the `tokens_in`, `tokens_out`,
  `tokens_cache_read` and `tokens_cache_write` split on the daily-by-model and
  model-table series, and `turns` on the model table, the breakdown groups and
  the tiles; only the missing names are new. A turn's duration is its wall-clock
  start to end, counted for a closed turn (one with an end) that overlaps the
  range, including one that started before it; an open turn adds nothing. A
  turn's seconds ride every group its usage names (the
  day, the hour, the model, the project, the room and the role), the same
  once-per-group semantics the turn counts already use, so groups need not add
  up when a turn spans days or models.
  `first_record` is the time of the earliest usage record in the projects the
  caller can read, as an RFC 3339 UTC string, whatever `range` asks for; it is
  the empty string when there is none.
- **event**(id, seq UNIQUE, kind, project_id?, room_id?, agent_id?,
  turn_id?, payload_json, created_at, raw_hash?) — same transaction as the change;
  `raw_hash` is the sha256 of a supervisor event's raw frame, for the replay-conflict check (migration 155); NULL on every other event and on rows written before the migration, which are checked against the frame their payload still carries
- **settings_project**(project_id, max_live_agents=10, spawn_rate_per_min=6,
  dispatcher_worker_quota=0 (migration 215; 0–100, 0 unlimited: the live
  non-core agents one dispatcher's track may hold),
  auto_resume_after_clean_diagnostic=false, memory_enabled=false,
  worktree_mode='auto', worktree_auto_since, home_lead_only=true,
  reviewer_agents='inherit', worker_recovery_to_lead=true,
  worker_recovery_escalate_minutes=30, worker_idle_notice_minutes=20,
  commit_guard_patterns='' (migration 171),
  reclaimable_build_dirs='target, node_modules, dist, build, .venv,
  __pycache__, .gradle' (migration 188; the directory names whose ignored
  contents a closed room's worktree removal reclaims),
  usage_skip_threshold=90) (migration 173; 1–100, the percent of a session or
  weekly usage window at or above which the role spawn pool's default pick
  passes the provider over when its reading is at most 15 minutes fresh);
  The threshold is editable in project settings (1–100, default 90); the control
  is scoped to the role spawn pool's default pick only, and explicit spawns and
  safety holds are unaffected.
  **global_setting** holds reviewer_agents_enabled
  (absent means on); **cleanup_log**(id, seq, category, target, project_id,
  reason, bytes, action, actor, created_at) (the cleanup log: what each cleanup
  removed and why; also `attachment.removed_at`, `removed_after_days`)
- **seq_counter**(id=1, value) — internal sequence allocator, seeded in
  migration 1; `schema_version` records migrations only.
- **room_member.auto** (migration 72): 1 when the membership is only the lead
  being put into a project room (a new room, a newly spawned lead, the backfill):
  quiet (no join event, nothing un-hidden), addressable, and not woken by
  unaddressed human messages. Joining the room on purpose (spawn, the lead
  creating it) makes it 0. Private chats and closed rooms get no automatic
  lead. Reopening a room joins the
  project's leads then. An automatic member has full member rights (closing and
  reopening rooms, sub-rooms, recall scope): the lead manages its project's rooms.
- **Message references from agents** are project-wide on purpose: an agent may
  read, by number, any message of any room of its own project (rooms it is not
  in and archived ones included; a private chat only as a member), for
  `referenced_messages`, `message_get`, and paginated `room_history`. Another project's messages never,
  except one a person cited: when a person (never an agent) writes `#N` for a message of another
  project's non-private room they can read at that moment, the agents of the citing room may read
  that message alone (`referenced_messages`, `message_get`, with `project` naming its project), for
  as long as the person keeps that access; the grant opens neither the room nor `room_history`,
  and an uncited number stays `{no,available:false}`. A lead also reads a message of another project that
  that project's lead cited (`#N`) in their shared chat between agents, while both are leads and the citing
  lead reads the cited room; no other agent gets that;
  except a chat between agents the agent is a member of (it belongs to no project, so its text is readable by its two agents and its people only). `list_agents` lists only agents in the caller's project: by default every agent that is not stopped (active or paused), and with `include_stopped:true` also the stopped ones, and each one carries the context of its latest complete usage report in its current generation: `context_used`, `context_window` and, when that report carried one, `compaction_threshold`, in tokens, each null (never 0) where the value is unknown — no complete report, or a report without that size; the list is paged: `limit` (default 50, at most 200) bounds a page and the answer carries an opaque `next_cursor`, which passed back as `cursor` returns the next page, ordered by creation so pages are stable and together hold every agent of the project exactly once, and `has_more` says whether another page exists; so a lead or dispatcher reads how close an agent is to its next compaction, and who is still there, from the tool; each agent also carries a `can_compact` bool (whether its harness variant implements explicit compaction, not whether the caller may request it); an active lead also gets `other_leaders` (id, slug, project_slug, observed state of the active leads of other projects), filtered by the `dm_agent` reach rule, and no other caller gets that key. An active lead or dispatcher also gets `machines` (id, name, host): the machines a spawn in the caller's project can name, namely approved, not revoked, not disabled, within the machine's project scope, and the host or a machine the project has a folder on (neither `other_leaders` nor `machines` is paged); no other caller gets that key. Only an active lead may use `set_role`; it cannot assign the lead role or change a lead, requires the target to be idle or stopped and the current desired revision, preserves role cardinality, and refuses reviewer-lineage roles while reviewers are disabled.
- **Commit guard** (`POST /api/agent/commit-guard`, any active agent): the
  agents' commit hooks ask whether a commit message (`kind: message`) or the
  staged diff (`kind: staged`, `git diff --cached -U0`) holds a pattern of the
  owner's list. The server reads the list itself, from `commit-guard-patterns`
  in its config directory or the file `AIMEBU_COMMIT_GUARD_PATTERNS` names, at
  each call, and applies it together with the calling agent's project's own
  `commit_guard_patterns` project setting (one RE2 expression per line, `#`
  comments; validated on save, a bad line refused with its number); the check
  runs the union of both lists and one project's list never applies to another
  project. It answers `{ok: true}` or `{match, where, pattern}` (the matching
  substring, `message` or `file:line` of an added line, and the place of the
  pattern that matched, `server file line N` or `project setting line N`) and
  never the list or a pattern. The list is not secret from the instance's agents: any active
  agent learns which substring of its own text matched, and the route has no
  rate limit. A match of the empty string never counts: a pattern that only
  matches nothing is a no-op, and `x|` still matches `x`. Matching is case-insensitive and per line, on added lines only.
  No file, an empty one or one of comments only answers ok; a file that exists
  but cannot be read, or holds a pattern that does not compile, answers 409 `pattern_file_unreadable` or
  `pattern_file_does_not_compile`, so the hook refuses and never passes.
- **Command guard** (`POST /api/agent/command-guard`, any active agent): the
  Codex `PreToolUse` hook asks whether one bash-tool command holds a pattern
  of the turn's `command_guard_patterns` snapshot. The request carries the
  hook's input and the snapshot; the server parses the command (compound
  commands, nested shells, wrappers and assignments, redirections) and
  answers `allow` when no parsed occurrence matches an anchored glob of the
  snapshot, `deny` when one does. A malformed request or unusable snapshot
  answers an error, and the hook refuses and never passes. An unparseable
  command answers the plain answer `unparseable: <reason>` — the guard's fixed
  vocabulary for why the parse stopped — and the hook refuses with that
  reason, naming the parse failure end to end. It returns neither a pattern
  nor matched command text.
- Every non-2xx toolbox error that an agent cannot fix by correcting its
  input, and a held-answer note refused for a room it cannot post in, ends
  with: "If this looks wrong, or it blocks you and no tool can fix it, it may
  be an aimebu bug: tell the person in your home room what you called, the
  result and what you expected." The `selfCorrectCodes` list in
  `internal/agenttools/mcp.go` defines the exclusions.
- **`agent_output`** (`GET /api/agent/agents/{id}/output?turns=1..10`) is for
  an active lead (any non-lead agent of its project) or a dispatcher whose
  durable `assigner_agent_id` owns the target agent; others get 403, and
  another project's agent gets 404. It returns the latest turns of the agent's
  conversation log, at most 32 KiB, marked `untrusted`, with `turn_ids` naming
  one turn per turn shown in display order (a withheld turn contributes none). A
  turn the caller may not read under the `room_history` rule becomes one
  `withheld` line. While the newest shown turn is running and an open tool is
  known, the text ends with `in flight: <tool> since <time>` (RFC 3339; the
  harness's tool name when it announces the start, otherwise `tool`), omitted
  for a completed or withheld turn. The rooms of the shown turns are recorded
  against the caller's turn before it answers. It shares the viewer's
  30-reads-a-minute limit, sends `no-store` and is logged.
- **message_no_counter**(id=1, value) — the message-number allocator
  (migration 71); `message.no` is unique where it is positive.
- **room_view_preference**(user_id, room_id, hidden 0|1, notify[default|all|
  mentions|none], muted_until?) — a person's per-room view and notification
  setting (primary key user_id + room_id); `notify` and `muted_until` (an
  instant in the future) arrive in migration 73; `pinned` was dropped.
- **room_read_cursor**(user_id, room_id, last_read_seq) — how far a person has
  read a room (migration 43). Reading moves it forward only; the person's own
  "mark unread" (`POST /api/rooms/{room}/unread`) is the one way it moves back,
  to just before a message, and never touches another person's cursor or an
  agent's seen marker.
  A move emits `room_read_changed` (room-wide) and `read_cursor_moved`, which the
  event stream sends only to the person named in its payload, so their other
  tabs and devices update live.
  Unread counts include only messages after the person's read cursor that are
  agent-authored (`author_kind='agent'`) and whose stored `counts_unread` flag
  is true. The flag is true by default and only routine room notices that wake
  nobody set it false; system events and any person's own messages never count,
  even when their flag is true, and they remain in the room history while
  reading advances the cursor past them normally. A room set to `notify=mentions`
  counts only addressed messages that also count as unread. `unread_addressed`
  keeps the unchanged addressed-message rule for any author kind, so a
  person's mention of another person still raises the addressed dot while the
  unread count stays zero. Inbox attention and `finished_unseen` remain derived
  from their own addressed-message rules.
  A room's agent list and the person's room list report `finished_unseen`: an agent
  with no running turn has written a message for the asking person after their read
  cursor. It is derived from the cursor and stored nowhere. A message asks for the
  person's attention only when it names or replies to them, or when it carries
  needs_attention and its author has no manager to take it: an agent a manager took
  on speaks to that manager.
  The person's room list also reports `working_agents`, the number of distinct agents with a pending or running turn in that room or a running long command (`run_command`) started in it, and `working` is true exactly when `working_agents` is above zero; both are derived from turns and running commands and stored nowhere.
- **agent_room_seen**(room_id, agent_id, seq) — the newest message of a room
  the router handed an agent with nothing for it to do (not addressed to it,
  system chatter, or an unaddressed message for the worker while it is the
  lead put in the room), kept as it is routed, and only for an agent that is
  not stopped (a stopped agent saw nothing after it stopped); one of the
  inputs of the agent's seen marker (`GET /api/rooms/{room}/read-receipts`),
  which reads it as at most the message before the agent's oldest queued or
  dispatched note in the room, so chatter after a waiting note does not carry
  the marker past it. Primary key room_id + agent_id; migration 96 creates it
  and fills it from the existing `message_not_woken` events.
- **user_preference**(user_id, key, value, updated_at) — a person's interface
  preferences (theme, notification sound, sidebar project order,
  `join_agent_chats`, which joins the person to every chat between agents they
  may join, off by default, and the date and time display: `time_zone` (an
  IANA zone, `''` for the browser's own), `time_format` (a regional locale
  tag, `''` for the browser's), `time_hour12` (`12`, `24` or `''`) and
  `browser_time_zone` (the zone the person's browser last reported, the
  agents' fallback)), following them across devices (migration 57).
- **user_quick_reaction**(user_id, slot 0..2, emoji) — a person's three quick
  reactions (the emoji in their message toolbar). No row exists until they save
  a choice; the defaults 👍 🆗 ✅ apply then. `user_id` references `user(id)`
  with `ON DELETE CASCADE`, so deleting a user removes their rows (migration
  152).
- **user_emoji_usage**(user_id, emoji, uses, last_used_at) — how often a person
  uses each emoji: a reaction they add counts once when it is stored (removing
  it does not take the use back) and each emoji in a message they post counts
  once per occurrence, at most 20 per message. Agents have no user and are
  never counted. It orders the picker's "Frequently used" and starts empty.
  `user_id` references `user(id)` with `ON DELETE CASCADE` (migration 152,
  replayable: `CREATE TABLE IF NOT EXISTS`).
- **macro**(key, body) and **macro_default_seen**(key) — the editable quick
  commands and the shipped defaults already offered (migrations 37 and 40).
- **sound**(id, name, ext[mp3|wav], size, created_by, created_at) — uploaded
  notification sounds, bytes under the server config root (migration 44).
- **quota_switcher_config**(tool[claude|codex], config_json, updated_at),
  **quota_switcher_state**(tool, state_json, updated_at) and
  **quota_switcher_decision**(id, tool, at, decision_json) — the automatic
  provider account switcher's per-tool settings, current state and decision
  log (migration 48). The config has no `dry_run` (removed): a stored document
  that still carries it is rewritten without it at startup, and an enabled
  `dry_run: true` tool then switches for real, announced once by the owner
  event `quota_dry_run_removed`. Each profile has one `session_max` and
  `weekly_max` percentage in the switcher config (0 means no limit; 100 is
  valid), and `new_profile_limit` seeds both windows for later accounts. Usage
  at or above a positive limit reaches it, including exactly 100% used; a
  missing window cannot reach a limit of 0. The owner can save the limits and
  order while automatic switching is off, and those saved limits still hold
  new turns on the active account.
- **quota_limit_notice**(tool, profile, reached_at) — the persisted first-edge
  marker for the active account's reached limit (migration 168). A fresh
  below-limit reading clears it, including a reset or a limit raised above
  current usage. Migration
  168 folds old guard soft thresholds into switcher limits using the lower
  positive value, sets the new-profile default from the old global soft
  threshold, and removes `limit_guard.claude` and `limit_guard.codex` settings.
- **update_status_ack**(user_id, version, state, kind, until) — per person the
  last update-status notice they answered: `version` is the release the state
  was about, `state` is `available`, `installed` or `unbuilt`, `kind` is `skip`
  (permanent for that version and state) or `remind` (hidden until `until`,
  24 hours after the ask; migration 128). The server's own update check
  (stdlib-only `internal/updatecheck`) follows the same release-channel rules
  as the `bin/aimebu` wrapper: first check 30-90 seconds after start,
  then every 6 hours, only when the clone is detectable (`<dir of os.Executable()>/.git`
  plus `bin/aimebu`), and never under `AIMEBU_UPDATE_CHECK=0`. It reports three
  states: `available` (the newest release for the channel is newer than the
  running process), `installed` (the cached binary on disk, read with
  `debug/buildinfo` for its embedded version or VCS revision, is newer than the
  running process, so a restart picks it up) and `unbuilt` (the checkout is
  newer than the running process but the binary was not rebuilt, so a restart
  alone changes nothing). `GET /api/update-status` is for
  admins and the owner; `POST /api/update-status/skip` and
  `POST /api/update-status/remind` record the ack of the signed-in person. A
  state change (including a later empty check clearing a stored status) emits
  an `update_status` event, which the owner and every active admin see (it is
  the one project-less event beyond the owner's); the web shows an admin-only
  banner with copy-`aimebu update`, remind and skip actions, and brings the
  banner back when a remind runs out. Both ack endpoints need the owner or an
  admin. Versions compare as `git describe` answers: a build `<n>` commits past
  a tag is newer than the tag (never offered it again) and two builds on one tag
  compare by `<n>`. Only tags of the form `vMAJOR.MINOR.PATCH[-(alpha|beta|rc).N]`
  (numbers of one to five digits, no leading zeros) are releases. The leader
  approved these contract edits. The check offers only what `aimebu update` would do: nothing for
  a dirty checkout, a named non-default branch with no channel set, or a clone
  with commits the target tag lacks (a followed branch with commits on both sides
  is `diverged` as well); a default-branch clone with no channel is
  reported `available` (channel `default-branch`, version the short remote
  commit) when it is behind its remote.

Project memory starts disabled and saved records remain readable to humans
when disabled. Owners/operators and current project agents can write project
memory when enabled; owners/operators and current task room agents can write
task notes. Viewers may read but not write. Each record stores its last
author and revision; every edit emits an event with actor and revision.
Updates and deletes compare revisions atomically. Body storage is capped at
4096 UTF-8 bytes per scope and 2000 Unicode characters per record.
Agents can list, revise, and remove project facts and joined task notes.
`memory_recall` returns `memory_disabled` while project memory is off. A
restrictive room override excludes that room's messages and notes from recall;
source-linked writes from that room fail, while unsourced writes remain
available in an enabled project. `PUT /api/rooms/{room}/memory-enabled`
requires `enabled`: `false` sets the restrictive override and explicit `null`
clears it; an omitted field is invalid. The first ordinary agent turn carries
the current enabled project facts, active global knowledge, and joined task
notes.

### v1 history import (migrations 25, 31, 37, 38, 50, and 51)

On a same-root first start, the server backs up the v1 layout under
`.old-v1-bkp/` before creating the owner. It reads the copied v1 history
read-only and reserves the highest v1 message ID in the shared sequence
counter before owner or host setup can append events. The first owner sign-in
opens the Review → Check → Import wizard when a backup has rooms. The owner
imports during setup or chooses Skip import forever. A durable
`import_v1_choice` row closes preview, dry run, and commit after either choice;
there is no Settings or normal CLI entry. The old CLI path is available only
with `AIMEBU_DEV_IMPORT_V1=1` for development tests.

The mapping assigns rooms to projects, v1 humans to v2 users or historical
names, and memory scopes. The dry run is a rolled-back transaction and
returns a digest; commit requires that digest. Maintenance pauses writes and
dispatch while copying files and inserting rows. Imported messages keep their
v1 numeric IDs as string `message.id` values and the same integer `message.seq`
shown after `#` in the UI. Reply links, attachment ownership, reactions, and
memory source links use those IDs. An overlap with an existing v2 event number
fails clearly; native writes continue above the highest source message ID.

Imported messages use native author kind and ID, harness and model, targets,
attention, proposed answers, open questions, visual plans, and appendix pages.
System messages and DMs remain ordinary native history. Unknown v1 message
fields and nonempty source tables without an importer appear in the dry-run
`not_carried` report and stay only in the backup. Migration 50 removes the
old message payload, author-label, attachment raw-metadata, and memory payload,
legacy-source and pending-review columns from existing v2 databases,
including databases that already hold imported rows. Historical messages do
not wake agents or create inbox items. Imported memory is native: active records with `source_message_id` set to the
kept v1 message ID when that message was imported.
Migration 50 activates imported records except those the owner deactivated (the record of that choice is the
latest `global_knowledge_updated` event with `active:false`). Migration 51 repairs databases that ran an earlier
migration 50: it switches off any global record whose latest such event is a deactivation but which is active;
it changes nothing on a database whose records agree with their events.

A marker is synced after commit. If a crash leaves committed ledger rows but
no marker, the pending wizard can resume its saved mapping. Once the marker
and durable choice say done, import is closed. The backup remains on disk.

The planned `spawn_code` table is not implemented. Boundary admission uses an
`approval` inbox item; membership grants and usage caps are described above.

## 3. State machines (who writes: S = server, M = supervisor report)

### 3.1 note
`queued → dispatched → in_turn → done | aborted | dropped | unknown`
- Created `queued` atomically with the triggering message whenever the agent
  is eligible (§6), **regardless of pause/busy/recovery**; gates are checked
  at dispatch, not at creation.
- `dispatched` (S, on M `ack persisted`); `in_turn` (S, on M `ack
  accepted`); `done` (S, when the turn's outcome is final and settled);
  `aborted` (S, cancelled before acceptance or Abandon); `dropped` (S, agent
  left the room / revoked / retired, with event); `unknown` (S, recovery).
- Recovery transitions: `dispatched → queued` **only** when the `hello`
  journal exchange proves the turn never started (otherwise → `unknown`);
  `in_turn → unknown`; `unknown → queued` (Retry: new immutable turn,
  attempt+1, linked to the original note set); Resume: a new continuation
  turn, notes → `done` **only when that continuation completes**;
  `unknown → aborted` (Abandon).

### 3.2 turn — execution, outcome, settlement are separate
a) **exec** (M-reported, S-stored): `pending → running | killed`;
   `running → exited | killed | lost`. `pending → killed` records cancellation
   before supervisor acceptance and frees the active-turn slot.
   `lost` = no evidence the process ended. `lost` resolves only by
   a `hello` whose journal shows the process ended (then classify) or an
   owner override (→ `unknown` → recovery; the override UI states that an
   old process may still be running) — **no timeout**, so a second
   process is never started silently. A hello never loses a turn its
   journal reports with a settled answer — any recorded receipt except a
   held one, `correction_requested` included — whatever it reports of the
   process: the answer is durable and the journal owes the exit. A held
   answer is not settled, so the hello treats a turn whose answer the
   server held as an ordinary dead turn. `lost` is shown
   in the UI, never an
   invisible limbo. A late process exit or kill reported for a turn whose
   own recovery is already resolved by hello proof, owner override, or
   confirmed quiescence is evidence only: it records the process report
   (and may confirm quiescence for a waiting continuation), but it cannot
   re-open or raise `recovery_block` for that resolved origin, overwrite a
   newer observed state such as a running continuation, or disturb recovered
   notes. Duplicate identical exits are idempotent and an opposite terminal
   target is refused as already terminal; a newer turn's own failure still
   raises its own block and recovery item.
b) **outcome** (S-decided): `none → completed | partial_failed | failed |
   cancelled | unknown`
   - `completed`: terminal event with a final answer (later committed
     **or** held — validity is the settlement axis, not the outcome).
   - `failed`: terminal error and no possible effect, proven mechanically
     (mode verifiably effect-free) — never inferred from absent events.
   - `partial_failed`: terminal error after effects were possible → treated
     like `unknown` for recovery, but with the terminal evidence attached.
   - `cancelled`: cancel_intent and no possible effect.
   - `unknown`: no terminal event while effects were possible.
c) **settle**: `pending → settled` when every outbox row of the latest
   answer_rev is `committed` or `held` (zero items still settles via the
   receipt). Note `done` requires `settled`.
d) A **correction** turn has its own revision-1 receipt and settles its parent
   turn's pending output. A **diagnostic** turn's validated JSON is stored
   without a surrounding Markdown fence in `turn.report_json` and shown in
   the recovery inbox item — it is never
   delivered into the room as ordinary task messages.

### 3.3 outbox (per answer revision)
`proposed → validated | invalid | held`, then all-or-none:
- all `validated` → re-check room lifecycle, membership and ask
  permissions **inside** the commit transaction → `committed` in that one
  transaction with the message rows,
  inbox items derived from `ask`, wake notes, events and the receipt;
- any `invalid` → if the adapter capability `no_action_mode` is true, one
  correction turn (`mode=correction`, tools disabled, parent_turn_id set,
  answer_rev+1; **all** previous revision rows, including already-validated
  rows, → `superseded`); else, or if the
  correction is invalid too → all rows `held` + `delivery_failed` inbox item
  with a bounded, redacted candidate preview, **except** that a worker's
  malformed answer never goes to people first: the author gets the note below
  (the error only; parser errors are described, not echoed) and a fresh turn to resend; if that turn's
  answer is held too, the item is the project lead's (`delivery_failed`, phase
  `answer_held`, routed and escalated like a worker recovery). Two empty
  answers in a row from one agent with no tool activity raise a lead recovery
  (phase `broken_session`, choices `restart` with a fresh native session or
  `abandon`) and no card. A turn that ends with a context-length error (see
  docs/api.md) raises the same lead recovery (phase `broken_session`, choices
  `restart` and `abandon` only, no diagnostic turn); `restart` starts a fresh
  native session in the same checkout, requeues the turn's notes and sends it
  a `Handoff:` system note naming the last commit and the open commands. A
  context-length error includes a provider request-size rejection
  (`sealed_routing_request_too_large`, the 400 `request_too_large` wording): it
  sets `context_overflow` like every other wording, and the first such exit of
  a session continues by itself — the server resets the native session, requeues
  the turn's notes and sends the `Handoff:` note with the re-orientation block
  attached — while a second one raises the recovery item; the launch config
  keeps each harness's compaction trigger below the request size the provider is
  known to accept. Only a lead's own failure, or a worker's with no lead
  to hand to, is a card for people, and only once its repair failed too: a lead
  or a worker with no lead gets the same note and fresh turn first, so a hold
  that the agent's own next answer settles raises no Inbox item and no room
  notice; when the repair note cannot wake the agent into a repair turn at all
  (it is stopped or not accepting, blocked, recorded lost, or its machine has
  not been seen for five minutes), the card — or the lead's `answer_held`
  recovery for a worker with a lead — comes at once, and the note still waits
  for when the agent can act again; `room_closed` and `not_member` holds are
  never re-asked and stay with people, except a reply held whole whose every
  message goes to other agents (a private chat with an agent, a mention of an
  agent present in the target room, a reply to an agent's message) and
  addresses no person (no person in the chat, no mention of a person, no reply
  to a person's message, no `ask`, `needs_attention`, `proposed_answers` or
  `open_questions`): that raises no Inbox item and no room notice; its author
  gets one system note (`OnlyTargets` the author) in the room its turn was
  woken in, starting "Your previous reply was held: a message to another agent
  was not delivered", with the reason but without the refused text; the
  original reply remains in the author's session for resending with `dm_agent`.
  If that tool refuses the target, the author asks its lead or dispatcher to
  relay without posting private text in the room. If the author cannot take a
  repair turn, a delivery-failure card is raised immediately. A reply that
  addresses a person (a message naming
  both an agent and a person included), an author that no longer exists, a turn
  room that is not open, and a turn already woken by a held-reply note keep the
  card. Every empty answer logs the harness exit
  code and the last stderr lines, and every answered turn logs one server line
  (`turn answered: agent=… turn=… mode=… result=… messages=N held_reason=…`,
  `none` when nothing was held).
  **Silent-turn notice:** a normal turn of an agent without lead capability
  that commits with no message, and that carried a note from an agent or a
  person other than itself whose wake reason is not `broadcast` (`fyi`) or
  `group`, posts the system line "<agent> ended its turn without a message" in
  each open room such a note came from (`OnlyTargets` empty: it wakes nobody by
  itself) and wakes each agent author of those notes that is still an active
  member there (reason `silent_turn`), unless the silent agent already answered
  that author: after the note it posted a message in that room that mentions the
  author or replies to one of the author's messages, or it reacted to the
  author's message that woke it; a note judged answered or reacted is judged
  before the requester dedup and gives no line and no wake (the worker answered,
  and nothing records it, so a later unanswered note of the same author still
  warns); a person author reads the line. A turn
  woken only by system notes (a command's end, a scheduled note) gives none —
  unless the agent still owes work and its role can neither spawn nor manage
  the flow (a worker, researcher or reviewer; not a dispatcher, coordinator or
  advisor, which never hand off, so their window would reach back to their
  spawn): it has been addressed by
  an agent or a person since its last handoff (or since it was spawned, when
  it has never handed off) and has not handed off since — its last handoff is
  a committed message it authored with a non-empty `outcome` or a `handoff`
  wake note (the same committed-handoff predicate as the idle-worker notice),
  so an outcome handoff in an agent chat or a room with no lead/coordinator
  counts even when no `handoff` wake note exists — it has no command job
  of its own queued or running (the command's end will wake it), and no note
  is queued for it; an address the agent already answered or acknowledged
  (after the address it posted a message in that room that mentions the
  author or replies to one of the author's messages, or it reacted to the
  address or to a later message of the author that made it) is not owed, and the
  notice then goes to whoever
  addressed it last among the addresses it has not answered, in the room that
  note came from (a person author reads the line), with the same line, wake
  reason and debounce. A turn that carried a `broadcast` or `group`
  note stays excluded either way, and neither does a lead give one.
  The `react` MCP tool is in the role-independent catalog for normal turns over both stdio and HTTP. Claude Code exposes it as `mcp__aimebu-agent__react`, and its acknowledgement instruction names that callable tool and says to load it with ToolSearch when it is listed as deferred.
  A turn in which the agent added a reaction (to any
  message, from when the turn started running) has answered, since the prompt
  asks for a reaction instead of an acknowledgement message: it gives none. A direct notice is said once per requester (the author of
  the note that woke the turn, by kind and ID) and room, until the silent agent
  posts a message in that room (event `silent_turn` with the agent and turn,
  its payload also naming the requester and room pairs it announced in
  `addresses`; a later notice to a requester it has already announced there is
  skipped while no message of the agent follows it in that room, and a post in
  another room re-arms nothing), so a different requester in the same room
  still gets one and the same requester's repeated mentions before such a post
  get no second one; an address the owed path has
  announced is not announced again even after the agent posts elsewhere; the
  author's own silent
  answer to it never raises another, since that note is a system note.
  While the agent has a command job of its own queued or running, the notice
  is put off, because the command's end wakes the agent: every such silent
  turn records a `silent_turn_deferred` event with the requesters and rooms it
  would have told and each addressing message's sequence. The first later
  silent turn with no command of its own open fires all of them, judging each
  address at its own sequence, and records `silent_turn_deferred_fired`. An
  address answered or reacted to before that gives nothing; the others give
  one line per room and one wake per requester, however many events name
  them. A turn that carried a `broadcast` or `group` note neither defers nor
  fires.
  **Person switch and resume notice:** a person's successful switch of an
  agent's harness, variant or model, or resume, writes a system line in that
  agent's room naming the person, the agent, and old and new values. The same
  transaction notes each other active lead and the agent's durable owner
  dispatcher when that dispatcher is active and healthy, else the sole live
  dispatcher (reason `agent_changed`) in an open room where that recipient is
  seated: the agent's room when possible, else the recipient's home or oldest
  open project room. The changed agent is never noted. A change
  note waits one minute before dispatch; for one recipient and agent, changes
  during that minute extend its message, leaving one wake for the burst.
  **Stop notice:** a stop by a person (the agent control route with
  `desired:stopped`, one agent) of a worker that is not a lead notes the
  project's active lead (the worker's durable owner when it is a lead, else an
  active lead; reason `worker_stopped`, a system message in the lead's room:
  the worker's room when the lead is seated there, else the home room) when the
  worker had a normal turn started after its last message; event
  `agent_stopped_to_lead` names the worker, its last turn, `lead_id` and
  `message_id`. The line names the person who stopped the worker as
  `A person (<login>)`; an agent-initiated stop that notes another agent uses
  the stopping agent's name. In a flow with a dispatcher the same stop also
  copies the message and output note to the worker's durable owner dispatcher
  when it is active and healthy, else the sole live dispatcher, in an open room
  it is seated in; event `agent_stopped_to_dispatcher` names `dispatcher_id`
  and `message_id`. `stop_agent` by the lead itself, a machine's stop of all its agents
  and every system stop (archive, room close, team-flow, scope control) give
  no stop note to that lead, and neither does a worker with no fresh turn or a
  closed lead room. The system line of a `stop_agent` stop is unchanged.
  **Dispatcher stall notice:** a dispatcher may declare an assignment's expected replies with
  `expects_replies` (§4.4); its message ID is the round key and the declaration is stored in
  `dispatcher_round` atomically with the message (migration 206; historical messages create none, so a
  deployment raises no historical alerts). Expected responders must belong to
  the declaring dispatcher's track, and the generic `@dispatcher` token counts
  as a reply to a round only when the room's owner is that dispatcher or it is
  the project's sole active dispatcher; an explicit id or slug always addresses
  one dispatcher. When a dispatcher fails over, its open rounds are superseded
  in the same transaction with a summary notice to the lead. Open rounds also
  close when their room or responders are gone: a room's final close
  (`lifecycle='closed'`; a closing or paused room does not) cancels its open
  rounds with `room_closed`; removing an expected responder from the room
  (`room_member.left_at`) cancels its rounds with `responder_gone`; and
  revoking an expected responder cancels its rounds with `responder_revoked`.
  Stopping an expected responder does not cancel its rounds until the age
  cutoff. A stopped, lost or revoked dispatcher's own rounds are left for
  failover rather than canceled by the room-close or responder rules. A bounded sweep beside the idle-worker checks re-checks a rotating
  keyset batch of the open rounds in its own transaction — the cursor rotates through the whole open set across
  sweeps, so coverage is fair and no round starves behind the same oldest window — and alerts only when every
  expected responder has at least one committed reply to the assignment (linked by explicit `reply_to` or by its
  originating turn note from the assignment, including a mention-only vote targeting the dispatcher; never thread
  root alone, a reaction, a held message, or an unrelated reply; read by exact linkage queries, not a capped tail
  of the room's history), and the dispatcher is active, healthy, observed
  idle, with no open/unsettled turn, no queued note in an open room, no queued or running command job,
  and no open blocking `question`/`approval` inbox item of its own; an open room/project gate or a paused room/project
  control, an archive, a closed room, or a stopped/lost/revoked dispatcher stays quiet. A lead's hold order addressed to
  the dispatcher (for example "hold until 08:30Z, no new jobs") is also a recorded wait: a parseable time stops
  counting once it has passed, and an order without one counts as a hold. Those durable waits are
  reevaluated after their wake, and unrelated schedules or attention cards do not suppress the round.
  A reaction-only or empty dispatcher turn creates no message and does not advance a round. A project lead's
  linked plain reply closes a round even before every expected responder has completed. For an expected
  responder, a plain reply is interim regardless of role; only a handoff or a nonempty outcome completes
  that responder's part. A round with any expected responder outstanding stays open; a linked successor
  does not erase that wait. Once all expected responders have completed, any later dispatcher message in
  the round room ends the round, including an unrelated plain message. A new declared assignment whose
  expected recipients overlap the older round's recipients supersedes it; another same-room message
  cancels it. A message in another room advances the round only when it explicitly replies to the
  assignment or a qualifying reply, or its originating turn unambiguously consumed one of them. A linked
  handoff, outcome, or report to the project lead cancels the round. Another incomplete declared round by
  the same dispatcher in the same room is a recorded wait, including one issued before the completing
  reply. Independent completed rounds remain independently alertable only until a later message in their
  room ends them under this rule. An unrelated message in another room leaves a round open. The dispatcher's history after the assignment is walked in complete paginated chunks, so a
  long room history can neither hide an advance nor cap the scan. A stalled round creates
  atomically one system notice and one targeted lead wake note (reason `dispatcher_stall`) in an
  accessible open lead seat — the assignment room when the lead is seated there, else the lead's
  home/oldest open project seat — with safe assignment and reply references (`#N` and message IDs in
  the same room; message and room IDs across rooms), plus one `dispatcher_stall_notice` event naming
  the assignment, dispatcher, room, lead and notice message as the durable dedupe record. A round
  is stale after 7 days, so a round left open with live responders for 7 days is silently canceled
  instead of alerting on a later sweep, whether or not it already alerted. Before judging alerts a
  bounded pre-pass of the sweep cancels at most 200 qualifying rounds per sweep with cause
  precedence `room_closed`, `responder_gone`, `responder_revoked`, `aged_out`, writing `canceled_at`
  and one `dispatcher_round_canceled` event per claimed round naming the assignment, dispatcher,
  room and cause, and for responder causes the responder (`responder_id`); every cause applies
  whether or not the round already alerted, and canceling never withdraws a delivered stall notice.
  The cancellation event is durable bookkeeping and not part of the system-events feed. If no lead
  seat is available nothing is written and no delivery is recorded, so a later sweep retries. A reply "completes" the round only
  when it is a handoff (`handoff` or a handoff note) or carries a non-empty `outcome`; a plain reply is interim
  regardless of role, even while its command job is open or its prose describes next
  steps. Every expected responder needs one completing reply, and the earliest completing reply per responder fixes the completion
  sequence; all qualifying replies stay causal seeds for links and successor assignments. The
  event dedupes each assignment across retries, concurrent sweeps and restarts; idle-worker behavior
  is unchanged, and the silent-turn owed-work window uses the same committed-handoff predicate (a
  committed message authored by the agent with a non-empty `outcome` or a `handoff` wake note). Overlapping assignments in a room stay independent unless a
  later one is explicitly linked or supersedes the older one by this same-room rule; a reply counts only
  for its own assignment.
  **Idle-worker notice:** an agent that has a durable owner (an agent another
  agent spawned, or one a failover handed to the lead) and is neither a lead nor
  a flow coordinator,
  whose newest committed handoff across its turns is missing or only partial
  handoff (a committed handoff message whose outcome
  is `partial`; outcome `done` or `failed`, and a handoff from before outcomes
  — one with no outcome that drew a `handoff` wake note — end the work, but a
  later turn that consumed a note addressing the worker in person — another
  agent's or a person's note whose wake reason is neither `broadcast` nor
  `group` — reopens the work), with
  no command job of its own queued or running, no open ask to a person (no
  open `question` or `approval` inbox item of its own) and no queued note for
  it, and that has then stayed idle for `worker_idle_notice_minutes` (project
  setting, default 20, 1–1440), gets its manager — its durable owner while that
  owner is an active healthy manager able to lead or spawn (not stopped, not
  lost — a manager mid-turn still gets the notice), otherwise an active project
  lead — one system line, "worker
  @<agent> managed by @<manager> idle since HH:MMZ with no handoff, last
  message #N" (HH:MMZ in UTC; #N is the worker's last message in the room of
  its last turn, and the #N clause is dropped when the agent never posted
  there), or, after a partial handoff, "worker @<agent> managed by @<manager>
  idle since HH:MMZ after a partial handoff #N" (#N is the handoff message's
  number), in a room the manager belongs to —
  the room of the worker's last turn while it is open and the manager is
  seated there, else the worker's home room when it is open and the manager is
  seated there, else the manager's home-room seat, else its oldest open seat in
  the project, else an active lead's seat — waking it (reason `worker_idle`).
  The seats the fallback may pick are open and ungated ones: dispatch delivers
  a note only from an open room whose gate and whose project's gate are open,
  so a notice stored in a gated seat would sit undelivered while the dedup
  called the stretch noticed. A paused scope defers the notice instead of
  falling around it: while the project's gate or the gate of the room of the
  worker's last turn is paused, the sweep raises neither notice nor
  `worker_idle_notice` event, so the same idle stretch notices exactly once
  once the scope resumes.
  Each idle stretch queues one `worker_idle` note for the manager. The first
  stretch creates one system message; a later stretch updates that message's
  idle time and turn in place instead of adding a line, until the worker posts
  its own message in the room of the turn being noticed; the next stretch after
  that creates a new message. The `worker_idle_notice`
  event names the turn the stretch ended with and the message created or
  updated for it. A stopped, paused or recovery-blocked agent, one not observed
  idle, one whose last turn has not settled, an agent a person spawned, a
  worker whose last-turn room and home room are both closing or closed, and a
  worker whose project or last-turn room sits behind a paused gate give none.
  Closing a task room stops every active worker whose task room it is and posts a system note in it: 'stopped because the room closed; resume with `resume_agent`'. An agent `close_room` is refused with 409 `room_agents_busy`, changing nothing, when the close would stop a worker whose home is the room or a descendant closing in the same call while that worker has a pending or running turn in another open room or an open `run_command` job started for another open room; the answer lists each worker, room and whether a `turn` or `command` keeps it busy, and says to wait and close later or repeat with `force: true`, which closes as before and stops those workers. A worker busy only in the room being closed does not block; a person close, a track close and internal closes do not run this check. A deliberate stop raises no recovery. Reactions never stop an agent. A reaction write (the person and agent reaction routes) is accepted while the room is closing — it is the acknowledgement a closing room's last turns still need, and it still stops the silent-turn wake — while a closed room refuses it with 409 `room_closed` "room is closed; no acknowledgement is needed". A message post answers 409 `room_closing` while the room is closing and 409 `room_closed` once it has closed; the message names the reopen when the room's close permission lets the caller reopen it (after the close finishes, for a closing room) and otherwise says to ask whoever may reopen it. `resume_agent(agent_id, reason?)` lets the active lead or the worker's durable owner dispatcher reactivate a stopped worker in its task room while that room is open, closing, or closed (resuming cancels the closure and reopens the room in the same call, recording who reopened it and why in the room history: `room_close_cancelled` while closing, `room_reopened` once closed), restoring room membership and retaining its worktree and harness session; it rejects cross-project and removed-agent targets.
  When the agent's folder needs a boundary approval, `resume_agent` returns `status: "pending_approval"` with the approval id; `agent_resumed` is emitted only once the agent is activated.
  `resume_agent` does not cancel a closure that a person started; it returns 409 `room_closing_by_person` while the room is closing and after it has closed, until a person reopens it. A room whose row was removed answers 409 `room_removed`, and one whose worktree was removed answers 409 `room_worktree_removed`; both name the reason and say to spawn a new worker. `close_room`'s answer carries the grace: `closing` becomes `closed` when the 30-second grace period (`RoomCloseGrace`) ends with no running turn and no resumable worker — a room with nothing holding the close closes on the next sweep before that — and `resume_agent` can still cancel the closure or reopen the room afterwards; an idempotent replay of an answer stored before the grace was added carries neither field. A stale `lifecycle_rev` returns 409 `stale_rev` with the room's current `lifecycle_rev` in the body, so the caller can retry without listing rooms; `list_rooms` takes an optional `room_id` that narrows the answer to that one room (still only a room the caller is a member of; an unknown or foreign id answers an empty list), so one room's `lifecycle_rev` can be read without the whole list. A room that is the home room of an active lead or dispatcher of the project — or, with `cascade`, of a descendant room that would close in the same request — is refused with 409 `lead_home_room`, naming that agent: closing it would stop the agent; a stopped lead cannot be resumed, and a dispatcher resumes only while its track stays open (a closed track answers 409 `track_closed`), so the room stays open. A routing room closes through its pair transaction instead, and a worker's home room in a task room stays closable. A task room has no child rooms, so `cascade` closes only the room itself. The busy-worker refusal runs in the same transaction as the close before anything is paused, and a room already closing or closed in another call does not count as another open room. Every one of these 409 messages names the reason and never points at an action the caller cannot take; where the caller can do something, it names that action.
  **Worker output on a notice:** a delivered `silent_turn`, `worker_recovery` or
  `worker_stopped` note names the stopping person's login or the stopping agent and carries `worker_output` `{untrusted, agent_id, turn_id, text?,
  truncated?, withheld?, reason?}`: the end of that turn's conversation records (at most
  2 KiB, cut at a line, keys and tokens masked again), read exactly for that turn from the worker's
  machine through `agent_log_read` with `log_turn_id`, never stored on the server and never posted to the room. The read
  starts in the background when the notice is written (at most 3 s, a bounded
  number at once) and is kept in memory per worker turn and recipient; a
  delivery waits for an unfinished one at most about 250 ms. The server decides from the durable accepted-ack start status before reading: `failed` or `unavailable` gives `unreadable` with `reason` saying the turn's start marker was not written; `unknown`, or a supervisor without `supports_agent_log_turn`, gives `unreadable` with `reason` naming the outdated or uncertain supervisor. A `written` status with exact-read `turn_not_found` gives `output_rotated` with `reason` "the turn's output is older than the kept logs"; this is a rotation limitation, not a `not_found`. Other machine/offline/read failures give `unreadable`, with `reason` when available. The server never tail-filters a known turn or returns tail-derived text from an outdated supervisor. Without text,
  `withheld` is also `room_not_readable` (the turn served a room the recipient may not read) or `not_ready` (the read had not finished when the note was delivered); legacy stored `not_found` values remain readable data, but new code never emits `not_found` for a known turn. The turn is judged by the agent room-read rule, and
  its served rooms are recorded as `turn_room_read` of the recipient's turn
  before the text is delivered. A turn sent again carries the notes it carried
  first. The `silent_turn` event payload names its notice messages
  (`notices`), and `recovery_handed_to_lead` and `agent_stopped_to_lead` name `message_id`. An open originating room also
  receives a system notice for answers held during validation. When the answer
  was held because no correction could be requested (`no_action_mode` false),
  the author also gets a system note "Your previous reply was held: <reason>"
  (`OnlyTargets` the author; a known parser field is named and answer content
  is never echoed). The reason uses the canonical form (`answer.CanonicalHeldReason`):
  semantic validator detail names the zero-based message index and field, while
  a raw JSON decoder failure is replaced by one fixed sentence that echoes no
  decoder text; control characters and spacing are normalised, a 480-rune cap
  applies, and legacy receipts are classified from their stored detail. Every
  message line names its zero-based index, safe room and canonical reason, and
  the held, partial-held and dropped note prefixes all count as a prior repair
  wake. For OpenCode and Pi the note includes the exact role-specific
  `submit_answer` schema as a fallback repair guide, and asks for
  `submit_answer` exactly when that turn was offered the tool — the fact the
  turn's `answer` frame reported, kept on the turn (`turn.answer_tool`,
  migration 145), a launcher turn's included. An answer that carried no
  report (an older supervisor's) is judged by the machine's last probed
  harness version instead. The note is written once
  per held receipt (a replay of the same digest returns the stored receipt).
  It wakes the author, so a turn
  that was itself woken by such a note and is held again gets no second note:
  a repeating invalid reply ends in the delivery-failed card, not a loop. When
  that card is raised the author also gets one agent-only drop note
  ("Your previous reply was dropped: ...") in an eligible open room — the
  parent assignment room if open and still a member, else its home room, else
  the earliest open member room — naming each held or intended message's
  zero-based index, safe room and canonical reason with no candidate text; a
  replay cannot duplicate it (the existing card and drop note coexist), and if
  no open member room exists the server records event
  `answer_drop_note_skipped` with reason `no_open_member_room` and writes no
  note. The drop note derives its action from the latest receipt's `held_kind`
  so a missed mention can offer the correct action, and legacy receipts
  without it take the ordinary held path. A
  committed reply clears the author's earlier open delivery failures for its
  own parent turn, for the rooms it actually posted a message to, and for the
  cards whose recorded intended target rooms it reached: a delivery-failure
  card stores the rooms its held reply meant to reach, so the reply's
  successful resend settles the card even when the card was raised in the
  turn's room while the reply was meant for another one. Such a settled card
  records `resolved_by` `system (auto-settled)` and one `inbox_item_resolved`
  event (`choice: dismiss`, `reason: answer delivered`, `source: auto_settle`,
  `actor` the author agent id); the update requires the card to still be
  open, so a race or replay writes nothing and bumps the revision once. While
  the card is still assigned to a healthy manager in an open lead room
  (`lead_due_at` set and the same healthy predicate as recovery placement), it
  gets one system notice and one queued `worker_recovery` note naming the
  worker and item. When the card settles within a minute of that notice and no
  person has read past it yet, the notice is rewritten in place instead of a
  second one being written: it comes to say the held answer was delivered and
  the failure settled automatically, with the held reason, and the wake note
  points at the rewritten line — the lead still wakes once, to one line, not
  two a few seconds apart. A notice a person has already read past, or one
  older than the minute, keeps both lines as before. A notice whose handover
  wake note the lead has already received keeps both lines as well. An
  escalated card, a blocked or revoked manager, or a closed lead room settles
  silently. A late manager decision then reports
  `already resolved by system (auto-settled) (choice dismiss)`. The lead's
  recovery line for a held answer says whether a held-reply resend note or a
  correction note did not settle it.
- `room_closed` / `not_member` targets (a room outside the agent's project,
  a closed room, a room the agent is not an active member of, a private chat
  with a person that is not the turn's own, a private chat between agents the
  agent is not a member of) are authorisation/lifecycle failures, not
  formatting errors: never re-asked (the model must not reroute content).
  The one exception is the answer of the turn that closed the room itself:
  when the newest `room_closing` event of the target room records that turn's
  ID and the closing agent as its actor, that agent's message to the room
  commits into the closing room (the close already skipped its wakes, so
  nobody is woken by it); a later turn by the same agent, another agent's
  answer, and every person-initiated close keep the hold.
  They hold **only the message that names them**. When at least one other
  message of the reply is valid, that message is delivered, the refused rows
  are `held(room_closed|not_member)` and the receipt is `committed` with
  `held_messages[{index,reason,error,room,body}]` (and `held_reason`/`error`
  of the first). A reply whose messages are *all* refused is `held` whole with
  the reason, as before. Any structural error (malformed JSON, schema errors,
  an unknown room, a bad reply reference or attachment, a missed mention, an
  `ask` with no recipient) still holds the whole reply, whatever else it
  holds. An unknown target room is a structural error and holds the entire
  answer. Its repair notice lists currently open rooms the author belongs to
  (at most 16, followed by `; and N more`), identifies a room-prefixed ID whose
  suffix matches a known person or agent ID, and opens with "None of the N
  messages in this answer were sent" before enumerating every message that was
  not sent by its zero-based index and target.
  A final answer may go into a private chat when the author is an active
  member and every agent member of that chat belongs to the author's project,
  from a turn woken in any room.
  A final answer may also go into a cross-project agent chat the author is an active member of, from any turn; it is delivered exactly as
  `dm_agent` would deliver it: the answer path applies the same gate and caps through the helpers `DMAgentAsTool` also uses (the
  caller-class permission, the people-behind-the-turn reach rule (`leadMayReach`), the fan-out cap (`AgentDMNewChatsPerHour`) and the
  per-chat turn cap (`AgentDMTurnsPerHour`)), and a refusal there is a held answer, so the two paths share one implementation. An ask into
  an agent chat needs an eligible person in that chat, not merely in the turn's
  room. A turn woken in a private chat with a
  person keeps replying in that chat; it may also post into a room the
  person's waking message names with a live #room_<id> reference, when the
  person who wrote it and the agent are both current members of that room, and
  the ordinary target rules (the room's project, lifecycle and the agent's
  membership) still apply. Without a live reference, or when the person no
  longer has a footing in the named room, the target is refused; the refusal
  says to reply in this chat instead and to ask the person to name an
  accessible room with #room and send the answer again. When every message of
  a held reply met that private-chat redirect gate, the whole hold takes a
  neutral path: no Inbox item and no delivery-failure card are raised, the
  author gets one agent-only note starting "Your previous reply was held: none
  of the messages were sent. You tried to post in another room from a private
  chat with a person. Reply in this chat instead, or ask the person to name an
  accessible room with #room and send the answer again." listing only each
  message number and safe room reference plus the gate's hint ("The person
  must name that room with #room in their message before you may post there."
  or "The person who woke this turn cannot enter that room."), and the
  person's chat gets one neutral public system line "An agent reply was held
  because it was addressed to another room, not this chat; nothing was posted
  there. Ask the agent to reply here, or name an accessible room with #room in
  your next message." Neither copies the reply text, the room title, or a raw
  refusal reason; the line is written once per turn. If the note cannot be
  written (the chat is closed, the agent has no live seat, or the turn was
  already woken by a held-reply note), no loop and no card is created, and an
  open chat still gets its neutral line. Other holds (a closed room, a room
  outside the project, the ordinary membership failure, or a mixed set of
  refusal classes) still raise the delivery-failure card. Each
  refusal reason is one sentence:
  "This room is outside the agent's project.", "The agent is not a member of
  this room." (a room of another project gets both), "This room is closing
  or closed." and, for a cross-project agent chat the agent is a member of
  that the turn was not woken in, "This private chat includes an agent of
  another project, and this turn was woken in a different room, so a final
  answer cannot go there. Use the `dm_agent` tool to reach that chat." (an
  agent that is not a member of that chat gets the membership sentence
  instead). A partial hold raises **no** inbox item while its author can
  receive the held-reply note; if the author has left that room, the failure
  reaches people instead. An open originating room gets a
  system row "<agent> reply was only partly delivered: message 1 of 2
  (<room>): This room is outside the agent's project. held; the other 1
  delivered. The author was asked to resend it." The author gets one system
  note (`OnlyTargets` the author, once
  per turn, like the invalid-reply note above) starting "Part of your previous
  reply was held: the other messages were delivered and must not be sent
  again." It lists each held message without its text and with a hint; the
  original reply remains in the author's session. For a room
  outside the project, "This room is in another project; to reach an agent
  there use the `dm_agent` tool, and to reach a person use your own project's
  rooms."; for the cross-project chat reason, to send it with the `dm_agent`
  tool and keep private text out of the room that woke the turn; for a closed
  room, to use an open room of the project; otherwise,
  to send it to a room of the project the agent is a member of. A partial or
  whole hold in a turn that was itself woken by a held-reply note raises a
  delivery-failure card instead of another note, so a repair cannot loop. A replay of
  the same digest returns the stored receipt, so the delivered part is never
  delivered twice; the committed reply clears earlier delivery failures as
  described above (by parent turn, by the rooms it posted to, and by a
  card's recorded intended target rooms, any of them). Release or retry of the held part needs
  the agent to resend just that message. Closing a room can move a still
  `proposed` row directly to `held(room_closed)`. Correction is only for
  repairable formatting/reference errors.
- Dedupe: same dedupe_key + same digest → return the original receipt;
  same key + different digest → `conflict` error, nothing written.

### 3.4 agent — desired (admin) vs observed (execution)
- **desired** (S, from UI/lead/API): `active→not_accepting`,
  `not_accepting→active`, `active→stopped` (direct Stop),
  `not_accepting→stopped`, and `stopped→active` (Reactivate). No other
  edges. Every change bumps `desired_rev`; supervisor applies only the
  newest rev.
- **observed** (M): `idle→in_turn`, `in_turn→idle`,
  `in_turn→interrupting`, `interrupting→stopped`, `idle→stopped` (immediate
  stop), `stopped→idle` (Reactivate), `in_turn→lost`,
  `interrupting→lost`, and `lost→idle|stopped` only after reconciliation.
  A hello journal that proves termination, or an owner override that first
  classifies the turn outcome as `unknown`, resolves `lost` according to the
  current desired state. There is no `idle→lost` edge.
  Process-per-wake: `idle` with no process is the normal resting state and
  **never** implies stop.
- `stop` with no running **or pending** turn, after any dispatch/start
  uncertainty is reconciled with the supervisor → desired=stopped,
  observed=stopped immediately. With a running turn → interrupt sent, observed=interrupting
  → stopped on M `process{exited}`; kill after timeout (default 30 s). If
  that confirmation is lost after the turn is recorded as ended, the next
  `hello` that does not report the agent settles it `stopped`, as it does an
  `in_turn` left by an exit that raced the stop.
- **Stop with open commands:** a stop of an agent that still has a
  `run_command` job `queued` or `running` — through the agent tool's
  `POST /api/agent/agents/{id}/stop` or the person's
  `POST /api/agents/{id}/control` with `desired:stopped` — is refused with
  `409 agent_has_running_commands` naming the open jobs (id, label, state),
  checked inside the stop's own transaction so a job that starts between the
  check and the stop cannot slip past. Repeating the stop with
  `cancel_commands:true` accepts it: the queued jobs are closed `cancelled`
  (`cancelled before the machine confirmed its start`, a `command_finished`
  event with reason `agent_stopped` that wakes nobody; the machine may have
  started a job all the same, so each closed row reads `inferred` and a real
  end the machine reports replaces it, the same as the cancel path) and the
  running ones
  are left to the stop's machine kill as usual. A bulk scope Stop
  (`POST /api/rooms/{room}/control` or `POST /api/projects/{project}/control`
  with `action:"stop"`) applies the same guard to each agent inside the
  scope's own transaction: an agent with a queued or running `run_command`
  job is left with its desired state and commands untouched, its per-agent
  result error names the open jobs (id, label, state) and directs the caller
  to cancel them with `cancel_command` and repeat the Stop, and that refusal
  is persisted as the scope's failure while the other agents of the scope
  still stop. The guard lives in those request paths only, so the other
  stop callers keep working unchanged:
  recovery `abandon_stop` (StopAgentAsTool), room close, team flow and the
  machine's stop-all still end agents with open jobs.
- **Removed room worktree:** a transition that would make an agent
  `desired='active'` while its home room's worktree is `removed` and its
  checkout is that worktree on its machine is refused with
  `ErrResumeWorktreeGone`: the folder it would return to is gone. The check
  runs in the same transaction as the desired-state write and covers every
  path that can activate an agent: person control (`409 worktree_gone`, checked
  before launchers are loaded or the machine probed), the lead's
  `resume_agent` (`409 room_worktree_removed`), the person Inbox decision route
  for boundary approvals/denials and recovery Continue (`409 worktree_gone`
  with the person-control message, leaving the item open), bulk Resume (the
  refused agent appears as an error in `results` and a failure with
  `action:"resume"`; an all-refused Resume leaves the scope's hold, dispatch
  gate, desired/effective state and revision unchanged, while a Resume with at
  least one successful agent still resumes the others and releases the gate),
  room-close restores, automatic switch advance (the switch is marked
  `failed` with a clear error and an `agent_switch_failed` event instead of
  aborting the pass), switches, recovery Continue, automatic restores and
  retries. Pause and Stop stay allowed, and a detached agent worktree is not
  this case because detaching re-points the worker to its room's checkout.
- Admission (supervisor-side, serialised with control application): a new
  turn is admitted only when `deliver.desired_rev` **equals** the latest
  desired_rev the supervisor has applied, desired=active, and no other turn
  is pending/running for the agent; admission is journaled (`turn_start`)
  before the process starts. A repeated turn_id returns its recorded state
  and never starts again. `not_accepting` is a **drain**: already-admitted
  work runs to completion; `stopped` interrupts it. Socket order alone is
  not relied on across reconnect.
- **Turn interrupt** (S, then M): one running ordinary turn is cut and its
  agent stays as it is. Desired state, `desired_rev` and generation do not
  change; observed goes `in_turn→idle` when the supervisor reports the exit,
  never through `interrupting` or `stopped`. The server first records a
  `turn_interrupt_requested{actor, actor_kind, purpose, disposition}` event on
  the turn (only for a turn that is `running` in mode `normal` and is not a
  switch or departing handoff turn, which has a `switch_handoff_turn` row and
  whose answer the server waits for), then sends
  `turn_interrupt` (§4.2). The disposition applies when the turn's exit
  arrives marked `interrupted`, not terminal and not a cancel:
  `continue` continues the turn on its own like a turn whose process was cut
  off (a child turn with the turn's notes and the note `your previous turn was
  interrupted (…); check state and continue`), outside the one automatic
  continuation a chain of turns has: it neither needs that allowance nor uses
  it up (its `turn_interrupted_continuation` event carries `requested:"1"`).
  `requeue` settles the turn `cancelled`, puts its notes back to `queued`
  with no turn made for them (the next dispatch delivers them, with the
  `retry_notice` caution when the turn had started working), and leaves the
  agent idle with no recovery block and no inbox item. A request whose turn
  ends another way (it answered first, the agent was stopped, a provider
  limit or a lost thread was recognised) changes nothing. An exit marked
  `interrupted` with no request keeps the one-per-chain continuation.
- Human- or close-requested interrupt with recorded termination → outcome
  `cancelled` if no effect was possible; otherwise `partial_failed` with
  the observed effects posted as a system message ("interrupted after:
  edited X, ran Y") and **no immediate inbox item** — the human caused it
  and gives the next instruction. Pressing Stop is not consent to replay:
  the next delivery to that agent carries the unreconciled effects as
  `recovery_evidence`, and any continuation of that work goes through
  reconciliation (§5), never a blind re-run. A requested kill without recorded termination is
  `unknown`.
- **Reactivate** (admin; named so it never collides with the recovery
  "Resume" button): desired → active; a new session that resumes the last
  known native handle bumps `generation`. Start fresh explicitly drops that
  handle and supplies recent room history on the first turn.
  Clear context does not interrupt a running turn or change the agent's
  desired state, role, room memberships, or queued notes.
- **Switch model/tool** (owner/operator): an active or not-accepting agent
  enters a durable handoff wait. An in-progress turn finishes without
  interruption; no new ordinary turn starts. A dedicated normal-adapter turn
  with a switch-handoff marker then asks the outgoing agent for structured
  task, work-state, next-step, question, and caution fields. Its answer is
  captured by the server, not published as an agent message. The handoff turn
  has three minutes from dispatch; the entire wait has a 15-minute cap.
  If it cannot answer, the server marks the source automatic and builds a
  bounded summary from the selected room only. The old execution must be
  quiescent before generation changes. Continue without handoff is available
  while waiting; Cancel before the new session starts restores the old
  desired state. A room-local system message records the handoff or fallback.
  The fresh successor session receives that handoff and up to 40 recent joined
  room messages; a lead also gets the project handbook. The same agent ID,
  role, room memberships, and queued notes survive, and the generation rises
  by one. A pre-existing `not_accepting` state is restored after spawn.
  A failed switch can retry the same target. The switch cannot start from a
  stopped or recovery-blocked agent or a closing/closed room. A quota-only
  limit-guard hold does not by itself block an otherwise eligible switch; a
  genuine recovery block is refused with 409 `invalid_transition` until its
  recovery item is resolved and the block clears.
  A switch's `effort_preference` is the same tri-state as spawn: NULL keeps the
  outgoing agent's preference, an empty value clears it, and a level sets it;
  it is validated against the target harness and stored on the pending switch,
  then applied to the agent only when the successor generation is confirmed. The
  outgoing agent keeps its own preference while it drains, and a cancelled,
  denied, or otherwise abandoned switch leaves that preference unchanged.
  The switch request may carry `session_plan`: `"keep"` asks for the kept
  session above, `"fresh"` asks for today's handoff path, and an absent field
  keeps the session where possible. The plan joins the request key, so a
  repeated confirm replays the same plan. The preview answers
  `keep_possible` and `keep_blocked_reason` for the chosen target whatever
  the requested plan is, and `session_plan` with the plan the request will
  follow (a requested keep that cannot be kept is answered `fresh` with the
  reason in `session_plan_reason`). The dialog's "Start as a new session"
  checkbox is disabled only when keeping is impossible for the target, titled
  with `keep_blocked_reason`, and changing it re-previews without clearing
  the rest of the form. A kept switch writes the handoff row `kept` at the
  begin and moves it to `kept_started` when the new session is confirmed; the
  card shows "Session kept" instead of the handoff line. A kept switch writes
  no cost-reset marker and nulls no totals. Codex prices each report from
  tokens, so at the cutover the chain's remembered cost total — the newest
  total in the chain, including one a cost-less row carried forward — is
  re-priced at the new model's base rate over the tokens the chain has
  already spent: spend already reported is unchanged, and the next
  cumulative report subtracts the rebased baseline. Claude Code reports its
  own cumulative cost, so its remembered total stays as reported. Pool respawns keep the
  session where possible; a team-flow migration starts fresh.
  A person may force a pending switch handoff with
  `POST /api/agents/{id}/switch/force-handoff`, `{rev}`, and an Idempotency-Key.
  The switch is offered this action as `can_force_handoff` on its draining card;
  only an explicit person action triggers it — never automatically. For a
  `waiting` handoff (no turn yet) the flag applies to the future
  `beginSwitchHandoffTurn`; for a `pending` handoff the existing turn uses the
  flag without creating a duplicate. The flag is consumed when that turn is
  dispatched; it never authorizes a second turn. The flag permits that switch's
  dedicated `switch_handoff_turn` to pass the host `ToolHold` and an ordinary
  provider-limit hold, and never `dispatchHeldForSwitch`, a switch gate,
  `recovery_block`, or the lifecycle, room, project, generation, observed, or
  open-turn gates. A running turn is refused unless already forced; replaying
  the key returns the same card, and repeating with a new key while the flag is
  set is a no-op. If the provider actually refuses the forced turn, the single
  automatic-summary fallback applies and a retry-handoff resets the flag,
  requiring a fresh explicit force. `continue` remains the person's manual skip
  to the automatic summary, and a kept switch offers neither force nor continue.
  `POST /api/agents/{id}/compact` with `{rev}` queues manual compaction for the agent’s next turn boundary and returns the agent card. The project owner, an operator, or a person who is an active member of a room containing the agent may request it. The session, pending-request, and supervisor-capability refusals are the same as for `compact_agent`.
- **Set effort preference** (owner/operator): `PUT /api/agents/{id}/effort`
  with `{effort}` sets (`"high"`) or clears (`""`) the agent's
  `effort_preference` without a switch or a turn. The value is checked the
  way spawn checks it: the shared vocabulary first, then the agent's current
  harness's static level list; anything else is 400 `invalid_effort` naming
  the supported levels, and a harness without effort control refuses every
  level. The answer is the fresh agent card; the next turn snapshots the
  preference as every turn does, and nothing else about the agent changes.

### 3.5 room
lifecycle `open → closing → closed → open`; gate `open ⇄ paused`.
- Close: persist lifecycle=closing (no new dispatch) → children closed
  first or cascade (confirmed) → room agents desired=not_accepting, running
  turns get ≤ 30 s to settle, then interrupt, then desired=stopped (close
  releases agents) → pending outbox for the room `held(room_closed)`, except
  the closing agent's own same-turn answer, which commits (see §3.3) →
  lifecycle=closed. `closing` is distinct from a manual pause. The
  `room_closing` event records the closing agent's turn ID when an agent
  closed the room.
- Reopen: lifecycle=open, gate follows the room's bulk control state; no
  automatic respawn.
- Delete: a task room's project owner, a private chat's human member, or the
  instance owner or an admin may archive it and remove it when closure finishes.
  For a chat between agents, a person who owns either agent's project may also
  do so. Agents have no delete tool: removing history is a person's decision.
  The room and its history disappear for everyone; its attachments, Inbox items,
  notes, memory revision snapshots, usage and room-scoped references follow the
  task-room removal path.
  A new chat between the same peers starts with an empty history.
- **Task-room worktree on spawn:** before a spawn uses a task room's
  worktree, a clean checkout on another local branch is switched back to the
  room branch `aimebu/<room-id>` with a non-force checkout; the branch it was
  on is kept with all its commits. Uncommitted, untracked or ignored work
  (other than aimebu's own runtime files), a changed or populated submodule or
  an embedded repository, a detached `HEAD`, an active agent or queued/running
  command in the folder, another room or agent record owning it, or the room
  branch checked out in another worktree refuses the spawn with 409
  `branch_conflict`, `worktree_in_use` or `worktree_owned` and leaves the
  checkout untouched; the message names the path, the current branch, the
  room branch and how to clear the refusal. A failed or cancelled checkout is
  reported with the resulting state and no rollback promise. The close sweep
  reads the checkout's branch shape instead of refusing a worktree on another
  branch (below). A remote supervisor
  applies this only when it advertises `supports_worktree_ensure_guard`; an
  older supervisor keeps the `branch_conflict` refusal. Agent own-worktree
  ensure is unchanged and stays strict.
- When a task room's closure finishes, the server removes its worktree without
  `--force` and with the keep rules of
  [supervisor](supervisor.md) ("Worktree removal": uncommitted or untracked
  non-ignored files, changed or populated submodules, embedded repositories,
  unreadable paths, too many files). An ignored file keeps the worktree unless
  one of its directory components is one of the project's `reclaimable_build_dirs`
  (default `target, node_modules, dist, build, .venv, __pycache__, .gradle`,
  comma separated); aimebu's own `.aimebu/` runtime directories never keep it,
  while a loose scratch file directly under `.aimebu/` does. Content under
  `.aimebu/tmp/`, `.aimebu/scratch/` and `.aimebu/logs/` is reserved scratch
  and cache: it never keeps a swept worktree, in the closed-room sweep and in
  the agent worktree sweep below, a worktree kept for another reason still
  gives it back together with its build output, and the scratch inspection
  still lists it. A file or symlink with one of those names directly under
  `.aimebu/` still keeps the worktree. The
  server sends the list with the worktree remove frame, and a supervisor that
  ignores the field keeps every ignored file, as before. The
  dispatcher's sweep runs it after the close, at most once a minute and a few
  rooms at a time. It removes only when no active agent checkout uses the
  worktree and the removal can prove the worktree clean (no nested repository,
  no uncommitted or untracked work, no kept ignored file): a proven-clean
  worktree is removed even when the room branch is unmerged or no base
  candidate resolves, because the branch keeps every commit and reopening the
  room re-adds the worktree from it (`worktree.Ensure`). The closed-room
  removal also reads the checkout's branch shape: a repository of another kind
  at the path is refused outright and nothing in it is reclaimed; a Git
  operation in progress (a paused rebase, a merge, a cherry-pick, a revert, a
  bisect), a detached `HEAD` whose commit no local branch holds
  (`for-each-ref --contains` over `refs/heads/` only — tags, remote-tracking
  refs and stashes do not count), a `HEAD` on an unborn branch, a `HEAD` whose
  ref is not a local branch and an unreadable `HEAD` keep the worktree as
  `preserved` with the reclaim; a proven-clean worktree on another named local
  branch, or detached at a commit a local branch holds, is removed with both
  branches kept, and the reason says so. The agent worktree sweep below
  applies the same rules. The recorded reason
  says which held: none when the branch counts as merged, `branch unmerged;
  worktree reclaimed, branch kept` when a base candidate exists and the branch
  is unmerged by the manual rule below, `base branch unknown; worktree
  reclaimed, branch kept` when none does. For a manual removal the branch
  still counts as merged when its tree is exactly the tree of the recorded
  base commit or of any resolved base tip (`git rev-parse <rev>^{tree}`
  equality, checked before `git cherry`); otherwise every commit on the branch
  that the base lacks has a patch-equivalent commit in the base (`git cherry`
  prints no `+` line; a cherry-picked or re-created commit counts, a squash of
  several commits does not). Patch-id equality passes when `git cherry` prints
  no `+` line against any of: the recorded base when it still names a local
  branch; the branch the project folder has checked out; origin's default
  branch. The list is deduplicated and a candidate that does not resolve is
  skipped, so a project whose rooms are cut from a local, never pushed branch
  is merged once that branch carries the room's commits even when origin's
  default branch does not. The server sends the room's recorded base commit with the removal call
  (and the `worktree_op` frame's optional `base_commit`); a supervisor that
  predates the field ignores it and keeps the worktree, which is safe.
  Anything the removal would keep is recorded as `preserved` with the reason
  and the room notice, like a manual removal; a machine that cannot be asked,
  or one whose supervisor predates `supports_worktree`, keeps the worktree
  `ready` for a later pass. One whose supervisor predates
  `supports_worktree_cleanup_guard` is refused the reclaim and the closed-room
  removal frame (`supervisor_update_needed`) and keeps the worktree `ready` for
  a later pass the same way. When a closed room's worktree is preserved, the sweep still
  reclaims its ignored reclaimable build directories (each matched by its own
  name) that the reclaim can prove plain: a build directory holding a `.git`
  entry (file or directory) or reached through a symlink, at its root, in an
  ancestor between the worktree root and it, or below it, stays, as does one
  the check cannot prove plain (unreadable, too many files to check, cancelled
  check); a keep whose reason is itself an embedded repository leaves the build
  output alone entirely, because every candidate below the nested repository
  would be kept anyway. A kept or failed candidate is recorded as a
  `worktree_build` `kept` cleanup-log row naming the candidate and why
  (`safety_skip`, `io_error`); a reclaim target that is not itself a Git
  worktree root is skipped with `not_worktree_root` (an older supervisor's
  `not_git_root` is the same skip), leaving the folder and its build output
  untouched, logging the skip once per (target, reason) per server run, and
  recording one `kept` row naming the target and `folder is not a Git
  worktree root`; what a failed run removed before it stopped
  still travels beside the failure and is recorded, so a cleanup error never
  replaces the preserved state and never vanishes into a log line only; the daily cleanup does the
  same for preserved closed-room worktrees and for unowned orphan worktrees
  older than 24 hours, with dry runs reported as `would_remove`. Before
  reclaiming or removing an orphan, the server and supervisor re-check that no
  active agent checkout or queued/running `run_command` cwd is inside the
  target and that no room/agent record owns it; preserved closed-room reclaim
  ignores only records of its own closed room. A closed room's own clean, merged
  worktree is held the same way: the sweep's candidate list marks a pair whose
  machine has a queued or running `run_command` whose working directory resolves
  inside the worktree (a relative `cwd` resolves against the job's checkout
  path), and the removal itself asks the same guard once more before a clean
  removal, so a command that starts between the list and the removal still
  blocks it; the pair is offered again after the rotation wraps, and a command
  that has ended frees the worktree for the ordinary removal with no person's
  hand and no preserved notice.

  The same sweep also removes the own worktree of a fully stopped agent
  (`desired='stopped' AND observed='stopped'`) — a reviewer's `<slug>`-named
  worktree included — whatever state its room is in, ready rows in the minute
  pass and preserved rows in the hourly rotation beside the room rows. It
  removes by the same clean rule: no active process may use it, and the folder
  may hold nothing but aimebu's ignored runtime files, reserved `.aimebu/tmp/`,
  `.aimebu/scratch/` and `.aimebu/logs/` content and reclaimable build output;
  the room's own live records still hold
  the removal the same way. The removal holds the agent's worktree lock and
  re-reads the row under it. If the agent is started while the folder is being
  taken away, the row is left exactly as it was — never marked removed — but
  the folder is already gone, the branch is kept under its own name, and the
  agent's spawn then fails with `worktree_gone` and it remains desired active;
  once it is stopped again, the next sweep pass completes the removal of the
  missing path and the detach, which puts the agent on its room's checkout. A
  resume after that does not re-create the agent's own worktree — the resumed
  agent works in the room checkout — and the kept branch is made into a
  worktree again only by a new spawn naming the same slug, which ensures it
  from the branch with its HEAD on the branch's last commit. Where the agent
  goes when its own worktree is gone is decided before the folder is taken
  away: the room's worktree when one exists on disk (ready, or preserved — a
  removal was refused because content was kept, so the folder is still there),
  else the project folder. While the project could hold worktrees, the project
  folder is the project's main checkout, and an agent sent there stays there
  for good (a resume keeps the stored checkout, and adding the agent to
  another room never moves it), so a reviewer keeps its own worktree instead
  only where the spawn's shared-checkout rule refuses the sharing (the project
  could hold worktrees and the folder can hold one, so the project folder is
  not a sound destination): the sweep leaves the row and the folder as they
  are and offers the pair again (a room whose worktree comes back — a reopen —
  gives the next pass its destination), and a person's removal is refused with
  409 `no_detach_destination` and the ways out. Where the sharing is allowed
  (the project's `worktree_mode` is off, the folder is not the root of a Git
  repository, or the machine's supervisor predates worktree support — the same
  question the spawn's reviewer rule asks), the project folder is the
  reviewer's destination like a worker's: the sweep removes the reviewer's own
  worktree and detaches it there, and a person's removal proceeds and detaches
  it there. A worker keeps the project-folder fallback it always had. A resume
  of an agent whose checkout is
  the main checkout is refused rather than run there, on the person's control
  resume and the lead's `resume_agent` alike: a reviewer whenever the
  project could hold worktrees (409 `reviewer_checkout_required`, the spawn's
  reviewer rule in §7), and
  any other agent when its room's decision is a worktree (409
  `main_checkout_refused`, with the way out). Its guard question
  carries the worktree's name as `room_id` and the owning room as
  `worktree_allowed_room`; when a supervisor that predates
  `worktree_allowed_room` asks the guard question, the server reads its
  `room_id` as the allowed room. For the agent sweep that is the worktree's
  name, so the question exempts nothing and fails closed with the agent's own
  worktree kept until the supervisor is updated; room worktree operations,
  whose operation's room is the owning room, are the ones exempted today.

  `GET /api/disk` lists unowned
  worktrees under `orphans` (only folders under the project's
  `.aimebu/worktrees/`, nested ones included; a worktree registered elsewhere
  is never an orphan); `aimebu prune-branches` lists them in its dry run
  as `Orphan worktree:` lines; `DELETE
  /api/projects/{project}/orphan-worktrees` names the orphan by its path
  relative to `.aimebu/worktrees/` and lets the server resolve its path from its
  scan (a name that is not such a relative path is 400, an unknown name 404); it removes
  one with the keep rules and typed confirmation described in [api](api.md),
  and omits the absolute path in its answer to anyone who is not
  an admin. Only the worktree is removed: the branch stays (so
  reopening restores the worktree), branch pruning stays with `aimebu
  prune-branches`, and `held/*` is never touched. Once the keep rules pass, a
  manual, closed-room, or orphan worktree removal moves the folder to a hidden
  `.aimebu/worktrees/.trash-<id>` path, requires the original path to be
  absent, unregisters only the exact matching Git worktree admin entry whose
  recorded `gitdir` (resolved against the admin entry folder when relative)
  resolves under the project's own `.aimebu/worktrees/` folder — failing closed
  if it resolves elsewhere, a locked worktree is refused for both force modes
  and left untouched, or the admin folder is not a real directory, and a
  target `.git` pointer resolving outside `<common>/worktrees/` is refused;
  the comparisons judge resolved real locations, so the same real folder
  spelled through an alias or mount of the project root passes while a path
  that really escapes, through a symlink planted inside, is still refused —
  and falls back to `git worktree prune --expire=now` only
  when every prunable entry is provably in that folder, then deletes the hidden
  trash and verifies both paths absent. If deleting the trash fails, the
  original path stays absent, the hidden trash remains on disk (reserved, never
  listed or removed as an orphan) until the next locked mutating worktree
  operation deletes it; a trash that a live operation marker names, or whose
  marker cannot be read, is left alone. The removal reports an error instead of
  success; `.trash-` names
  are reserved and are never listed as orphan worktrees. The owner may request
  worktree removal from a live room; the request starts its normal archive and
  proceeds when closure finishes immediately. Dirty, ignored (the manual rule
  ignores everything under `.aimebu/` — aimebu's own runtime files and any
  loose scratch a person left there alike; reclaimable build output included),
  or unmerged
  content is preserved with a room
  notice. Transient failures retain ready state. Reading a room's worktree
  checks that its path still exists: a `ready` or `preserved` worktree whose
  directory is gone (removed outside the API) is recorded as `removed`, with a
  `room_worktree_updated` event, once; the room list does not check.
  Reopen restores the worktree from its retained branch. A user may
  explicitly remove preserved content from an archived room with a separate
  destructive confirmation, provided no active agent uses that checkout.
  A project owner or operator may list a ready or preserved worktree's scratch
  files (`GET /api/rooms/{room}/worktree/scratch`) and discard one category
  (`POST /api/rooms/{room}/worktree/scratch/discard`,
  `{category:"untracked"|"ignored",paths_digest}`). The two categories are
  untracked non-ignored paths and ignored non-build paths (the same keep rules
  as the close sweep; aimebu's own `.aimebu/` runtime subdirectories are not
  scratch, while a loose file directly under `.aimebu/` is). Each category
  lists at most 200 paths with its total and a `scratch_truncated` flag, and
  the answer carries a `paths_digest` binding the discard to the shown list.
  Discard deletes only the listed files of that category, leaves the worktree,
  its branch and empty parent directories, and refuses (`409`) any tracked
  change, a truncated list, a changed digest, a symlink or directory in a
  scratch path, a nested repository, an active agent or command, another
  owner, a branch change, or a worktree in another repository; it re-checks
  these under the worktree lock, lstat without following symlinks and removes
  through the worktree's OS root, and sends the worktree guard frame before it
  changes anything. Only a person who is a project owner or operator may use either endpoint; an agent key is refused and a viewer gets `403`. The supervisor
  advertises `supports_worktree_scratch` and handles `inspect_scratch` and
  `discard_scratch`; an older remote supervisor is refused with
  `supervisor_update_needed` and listed by doctor's `supports_worktree_scratch`
  check.
- Closing a room disables all its schedules in the close transaction;
  reopening leaves them disabled. In the same transaction each disabled
  schedule's creator and target, those that are agents (for a lead schedule,
  the room's lead), get one targeted system message naming the schedule and
  the closed room, in an open room of the project they all share (routing,
  then general, then home, then the oldest); with none shared, each gets its
  own in an open room it is a member of, and one in no open room gets none
  (the server logs it). The message quotes the schedule's text only when the
  closed room is neither restricted nor a private chat; otherwise it names
  only the schedule ID and says its room closed, leaving out both the text
  and the room title, since the destination (general) may be read by more
  people. The server dispatcher processes each due
  schedule transactionally before dispatch, including once at startup. It
  catches up at most one missed occurrence and advances directly to the next
  future occurrence. A delivered run is a targeted system message and normal
  wake note. A stored schedule whose next occurrence cannot be computed at its
  due instant — a cron expression that does not parse, or one that parses but
  has no occurrence within the scan horizon — is paused and skipped in a
  transaction of its own: the row's `enabled` drops to 0 with
  `last_outcome=skipped` and the real reason recorded (`last_reason` keeps the
  parse error with the expression, or `next beyond horizon` for a sparse
  expression), the due instant stays in `next_run_at`, one `skipped`
  `schedule_run` row is written, and the pass advances to the next schedule
  instead of failing; repeated failures with the same reason post one room
  notice until the reason changes, and enabling again refuses while the
  expression still has no run within the horizon. Room/project pause, usage-limit gate, stopped/absent/revoked
  target, or closed room skips the due run. Skips are stored individually;
  repeated skips with the same reason post one room notice until the result
  changes. Each delivered run posts a room message naming creator, due time,
  and processing time. For local daily/weekly/cron times, a spring DST gap shifts
  to the next valid instant, and a fall overlap runs once at its first
  occurrence. A cron schedule (`internal/cron`, Vixie semantics, five fields
  or an `@` macro) computes `next_run_at` from `cron_expr` in the schedule's
  zone and, like daily/weekly, fires once after downtime.

### 3.5b project — live → archived → deleted
- Archive (owner or admin, who need not be a member): `archived_at` is set, the
  project gate closes (`gate=paused`, `gate_rev` +1) so nothing dispatches,
  every agent that is not stopped goes `desired=stopped` (the actor's
  membership is not required per agent: the owner or an admin decides for the
  project), its schedules are switched off, and its open question, approval,
  `usage_info` and `usage_limit` inbox items are withdrawn (recovery and
  delivery-failure items stay, to be resolved). Daily usage-limit evaluation,
  day rollover and cap reconciliation skip an archived project: its gate stays
  `paused` and no usage-limit day, notice or inbox item is created or changed;
  a usage-limit decision on an archived project is refused with `409
  project_archived`. Rooms and messages are
  untouched. Each agent is stopped in a savepoint of its own: one that cannot
  be stopped (its execution is unknown until a recovery decision, `lost`) does
  not keep the project live; it is listed in the answer's `stop_failed` and
  stays as it is until its recovery item is decided (below). Archiving an archived project changes nothing. Event
  `project_archived`.
- Read-only: while `archived_at` is set the server refuses, with `409
  project_archived`, every change a person makes through a project, room,
  agent, inbox or message route (`POST|PUT|PATCH|DELETE`), except reopening,
  deleting, archiving again, marking a room read or unread, a person's own room
  notification preference, resolving a recovery decision or a failed delivery
  (`POST /api/inbox/{item}/decision|dismiss`), stopping or pausing one agent
  (`POST /api/agents/{id}/control`, whose `active` is refused inside the store),
  and removing a room worktree (so the project can be deleted). In an archived
  project a recovery decision can only be Abandon (any other choice, which would
  start work, is `409 project_archived`), and it ends with the agent stopped
  and its machine told, which counts as the stop confirmation delete needs.
  Reading is unaffected. Whoever may write to the project at all (a member, the
  instance owner, an admin) is refused with `409 project_archived`, admins
  included; anyone else gets what the route answers for an object they cannot
  see. A start through `POST /api/agents/{id}/control` is refused before the
  launcher, Docker and remote-folder checks. The transactions that start work
  check it too, so an archive that commits between a route's check and its
  transaction still wins: spawning into an archived project, or restarting one
  of its agents, fails with `project_archived`. Agents are stopped and the gate
  is closed, so no turn runs either.
- Reopen: `archived_at` is cleared and the gate returns to what the project's
  own control and daily limits say (`open` only when `control_desired=active`
  and no usage limit has paused it today, else `paused`). Agents stay stopped
  and schedules stay off. Event `project_reopened`.
- Delete (owner or admin; the body must carry the project's exact name, else
  400 before any archive): archives a live project first, then waits for the
  stops its own archive asked for and removes it in the same request, so one
  Delete is enough. The wait is at most 30 s and is not tied to the request (a
  closed tab or a proxy that gave up does not abandon a deletion whose stops
  are already applied); it is a wait rather than a state of its own because
  the deletion happens in one transaction, so an unfinished wait leaves the
  project archived and whole, never half-removed, and a server that restarts
  during it has nothing to reconcile (the person deletes again). When a stop
  does not come within the wait, the answer is 409 `project_busy` naming the
  agents and the machines it waits on (the route also carries them as
  `pending`), and the project stays archived for a retry. Deletion is refused
  with 409 `project_busy` unless every
  agent that is not revoked is confirmed stopped (`desired` and `observed` both
  `stopped`) or sits on a revoked machine, which can never come back (an agent
  on an approved machine that is merely offline may still be running its turn,
  and would run on, unknown to the server, when the machine returns: bring the
  machine online or revoke it), and while a room worktree is not `removed` (an
  instance still `ready` or `preserved`). It
  deletes the project's rows in every table that depends on it (rooms
  including the home room, messages, reactions, attachments and their files,
  agents and their turns, usage, memory and its revision snapshots, schedules,
  task notes, inbox items, worktree records, members, machine permissions and
  folders, role spawn defaults, its events), and the rows that name the project
  with no foreign key (cleanup log, usage limits, scope control). Rows that point at the
  project through an optional column (project-scoped prompt overrides, roles
  and invites, whose empty project means "global", and events, whose empty
  project means the owner's) are deleted, never turned into global ones. A
  schema test fails when a table that names a project is in neither group.
  Files in the project folder, worktrees on disk and output logs kept on
  machines are not touched. The one event `project_removed` has no project
  (its project is gone) and names `user_ids`, the members it concerned, who are
  the people it is visible to (plus the instance owner).

### 3.6 checkout sharing
Agents in the same room may use the same checkout. Role cardinality still
limits singleton roles. The legacy writer-reservation columns remain in the
schema for compatibility but do not gate spawn, reactivation, role changes,
switches, or dispatch. Checkout identity includes the project, so projects
that use one physical folder do not share a checkout record.

### 3.7 inbox item
`open → resolved | withdrawn | superseded`, `superseded → resolved`, and
`withdrawn → resolved` only for an agent's attention card with structured choices
(proposed answers or open questions, no explicit `ask`) withdrawn by a non-system actor with no withdraw reason, whose room is open and whose agent exists (a system withdrawal, one with no resolver or a `system` resolver, and an author `withdraw_ask` that records a reason are final);
compare-and-set on (state, rev) — an answer to an open item matches
`state=open`, an answer to a superseded ask matches `state=superseded`:
- Boundary admission is a distinct use of `approval`: only a project owner
  may choose Approve or Deny. Approve records the project-machine admission
  and the agent's exact canonical path grant in the same transaction as
  releasing the pending spawn, switch, or reactivation. Deny leaves the
  agent stopped or cancels the pending switch. A paused legacy spawn stays paused on approval. Stop, room close, and machine
  revocation withdraw pending admission. Request-key replay returns the same
  decision; a stale revision cannot release the agent.
- Answer: in one transaction write a **message** (author = user, reply_to =
  the ask message), set resolved + answer_message_id + resolved_by, bump rev,
  create the requester's note, emit event; idempotent by request_key. A
  superseded ask is answered the same way and reaches its requester as an open
  one does.
- A message with needs_attention or answer controls creates one ordinary
  question inbox item in any room, so the chat keeps the card's live controls;
  when its author has a manager that routing hands it to (the ask routing
  above), the card waits with that manager first and is listed only once it
  escalates.
  `GET /api/inbox` returns every such item, flagged `inbox_hidden: true` when its
  room is not the project's home room; the Inbox view leaves a hidden item out
  of its list, and the server leaves it out of every Inbox count (the per-room
  `attention_count` and `attention_open`, the read-cursor attention count and the
  seen-marking). An explicit `ask`, recovery and delivery-failed items are never
  hidden. An item created before the flag existed is not marked and stays listed
  until it settles. Proposed answers always allow free text; open questions
  collect one answer per question and add a free-text Other choice to each.
  The room and inbox use the same item and answer endpoint. An explicit ask
  cannot be combined with attention controls.
- Supersede (agent asks and attention cards only): a later qualifying room
  message from the asking agent — for an attention card, also the same
  agent's newer card in the room or a person's reply anywhere in the card's
  thread — sets `open → superseded` in that message's transaction. An explicit
  ask (an approval, a question with options, a free-text question) is never
  superseded by a person's message, and the asking agent's own messages
  supersede it only when they re-ask the same question (a later ask whose text
  is the same) or explicitly replace it (a later ask posted as a reply to the
  ask's card); a plain message, a newer attention card and a different question
  leave it open, and the agent closes an ask it no longer wants with
  `withdraw_ask`. Until then it waits for its answer through the ask
  itself. It only removes the item
  from the Inbox listing and the unseen count — the ask is not closed, so the
  chat keeps its answer controls and an answer resolves it.
  A person's ordinary reply never answers an open ask: only an answer-mode draft sent through `POST /api/inbox/{item}/answer` does. The agent receives that answer once, as a note whose `why` states whether the answer is one of its offered options (exact text, mention aside) or the person's own; the message view carries `answer_at` (the answer message's time).
  Supersession also ends the manager wait: the same close clears `lead_due_at`, so a superseded routed ask lists in the people's Inbox again and answers there like any superseded ask, while the manager's `answer_ask` with a body still resolves it and `escalate:true` stays open-only.
- Withdraw (requester or system): open → withdrawn. `resolved` stays final and
  rejects answers (`already_resolved`); so does `withdrawn` (`already_withdrawn`),
  except a card with structured choices withdrawn by a non-system actor with no withdraw reason in an open room whose agent exists: its
  choices wait for an answer, which is only a reply, so it answers like a
  superseded ask and `GET /api/inbox` keeps listing it for the chat. A system withdrawal (a room close, a chat archive, an agent removal, or one with no resolver or a `system` resolver) is final, as is an author `withdraw_ask`.
  A person's dismissal of a routed item, and the author's `withdraw_ask`, clear `lead_due_at` the same way: a dismissed routed card with structured choices stays listed and answerable, a dismissed routed explicit ask stays final (`already_withdrawn`), and the manager's later `answer_ask` on a dismissed item answers `already_withdrawn`.
  The author agent may call `withdraw_ask{item_id|no,reason}` on its own
  open question or approval: an explicit ask, or its own attention card (a
  needs_attention card with no ask object). `no` is the card message's
  number; it is resolved only among the caller's own open question/approval
  items, and a number matching two of them is refused with `ambiguous_no`
  (which cannot normally occur: message numbers are unique per server and a
  card message has one item, so the refusal is only a defensive check). The
  reason is required, trimmed, and at most 500 characters. The agent routes
  `POST /api/agent/inbox/{item}/withdraw` (by item id) and
  `POST /api/agent/inbox/withdraw` (by message number) require an
  `Idempotency-Key` header (400 `invalid_request` when it is missing); they
  change `open → withdrawn`, record the author and reason,
  emit `inbox_item_resolved`, and write a system notice in the room in one
  transaction. A keyed replay with the same body returns 204 without touching the item again, and the same key with a different body answers 409 `conflict`. Another author's card gets 403; an answered, withdrawn or
  superseded card gets 409 with its state named.
  An author withdraw (`withdraw_ask`) is final: it does not use the
  structured-choices exception, so the item leaves the Inbox listing and the
  chat's answer controls close with the reason shown.
  A final withdrawn ask keeps its question in the room and shows one muted
  receipt, `Withdrawn by <agent>: <full reason>`. A final withdrawal made by
  the system rather than an agent shows `Withdrawn: <reason>`, or `Withdrawn`
  when no reason is recorded. An answered ask shows
  `Answered by <person>: <choice or text>`, and an expired ask shows `Expired`.
  These final cards render their options in the same resolved style as an
  answered card, and the withdrawal reason wraps in full. A withdrawn
  structured-choice card that remains answerable under the exception above
  keeps live controls until it settles. The withdrawal system notice names
  the agent and contains no Inbox item ID.
- Close vs answer: closing a room withdraws its open question/approval
  items in the close transaction (an answer committed first wins). A
  recovery decision after close is stored as a control/audit decision
  (event) without posting into the closed room or reopening it.
- Authorisation: question = project owner/operator (assignee if set),
  ordinary approval = project owner; a private-chat human peer may answer
  either ordinary kind regardless of project role. Boundary admission stays
  owner-only;
  withdraw = requester, owner, or the system. Same request_key → original
  result; a different answer to a resolved item → `already_resolved`.
- Errors: `already_resolved`, `already_withdrawn`, `stale_rev`.
- Recovery items: a compaction-loop pause is a recovery item with choices Continue and Abandon (Continue resets the guard and makes the agent active; Abandon follows the no-turn pause scope below), never offering Resume/Retry because it has no turn. **Retry** and **Resume** are the same mechanics — new
  turn, attempt+1, same note set (`unknown → queued → in_turn`), notes
  `done` only when that turn settles. Retry delivers the notes raw (and the
  UI warns it repeats the task); Resume delivers notes + evidence + report
  with "continue, do not repeat"; **Abandon** = notes aborted,
  recovery_block cleared; `desired` is untouched (so a manual stop or
  room/project pause survives). **Abandon and stop** (choice `abandon_stop`)
  is Abandon plus `desired=stopped` for the agent, committed in the same
  transaction as the Abandon: if either part fails, neither is applied. It is
  offered next to Abandon on every recovery item that offers Abandon, for a
  person and for the lead through `resolve_recovery`. It is the only recovery
  choice that changes the admin state, and it changes it like any stop (the
  agent's machine is told). Through `resolve_recovery`, `abandon_stop`
  requires the same permission as `stop_agent`. A
  decision is rejected (`stale_rev`) if newer
  evidence or a newer turn exists.
  Abandoning a recovery withdraws every note that was queued for the agent when the decision is made, not only the notes of the failed turn; the agent stays active and is woken again only by notes created after it. A stop is different: a note addressed to an already stopped agent stays queued for its restart, except that abandoning a recovery withdraws them as well. The Inbox item carries `withdraw_notes` and `withdraw_rooms`: the number of notes the Abandon would withdraw and in how many rooms, counted by the server when the item is read (the agent's queued notes in every room, or, for a loop-budget or compaction-loop pause, only the item's room's notes created at or before the item; none for a held answer or a broken session that was not a context overflow). The numbers are a snapshot; the Abandon withdraws what is queued when it commits. The web confirmation for Abandon and for Abandon and stop states both numbers, and for Abandon and stop that the agent will be stopped.
  When a system action resolves open recovery items automatically (a continuation after a context overflow or provider refusal, a resumed turn, or quiescence), it records one `inbox_item_resolved` event and posts one system room line per item, and notes the manager when the item was still routed.

## 3b. Supervisor journal (per machine, durable local SQLite)

Records (all keyed by turn_id + generation):
- `turn_start{turn_id, generation, desired_rev, note_ids, mode, started_at}`
  — written and fsynced **before** the tool process is started; the
  `accepted` ack is sent only after it. Once the process runs, the record
  also carries its identity (`pid`, `pgid`, `pid_start`: the pid, the
  process group it leads, and the system's record of when that process
  started; NULL on rows from before the identity was kept, whose process is
  never signalled). A supervisor that finds turns a dead predecessor left
  running — at its start, before the first hello, and in a drain — settles
  each only by that identity: a process that is gone (no such pid, or the
  pid now carries a process that started at another time) proves the turn
  dead and it is ended `supervisor_lost`; an orphan still running with the
  same pid and start time is terminated (its process group: SIGTERM, 5 s,
  SIGKILL) and ended the same way only after its termination is verified.
  An identified row whose process lookup or termination cannot be verified
  stays `running` and is owed to a later drain; the same-debt back-off reports
  it once instead of starting drains in a loop. A row without an identity
  keeps the drain's old behaviour.
- `activity{source_event_id, kind, summary, ts}` — appended as parsed.
- `process_exit{exit_code, terminal_event, cancel_intent, stderr_tail?, error_event?, ts,
  acked}` — replayed until the server acknowledges its durable process
  update. On a non-terminal exit, `stderr_tail` contains at most 4 KiB of
  launcher stderr with agent keys and bearer tokens redacted before the
  journal write. `error_event` holds the last Codex stdout `error` or
  `turn.failed` JSON event, or for Pi the last provider error it reported
  (`Pi provider error: …`, from `auto_retry_start`, a failed `auto_retry_end`,
  or an assistant message with `stopReason` `error`), or for OpenCode the
  `error` event it reported (`OpenCode error: APIError (HTTP 429): …`), or for Vibe
  the last `Error: …` line it printed on stderr (`Vibe error: …`) or the text of a
  `<vibe_stop_event>` message that ended the turn (`Vibe stopped the turn: …`), subject
  to the same limit and redaction. Pi's "creating a new session with that id" notice is dropped
  from `stderr_tail` because every fresh turn prints it. The server
  shows the exit code and available diagnostics in recovery evidence and the
  agent-card state tooltip.
- `answer{answer_rev, digest, candidate}` — written before sending `answer`;
  `candidate` is the exact raw final-answer text and `digest` is SHA-256 of
  its UTF-8 bytes.
- `receipt{answer_rev, result}` — on terminal receipt; then the answer
  payload may be pruned.
- `command_start{job_id, agent_id, generation, pid, pid_start, cmd, log_path,
  started_at, stall_seconds}` — one long command outside a turn, written after its process
  starts and before anything else may claim it; a command with no such record
  is not running. `stall_seconds` is the job's stall-watchdog threshold, so a
  supervisor that adopts the job after a restart keeps watching it (0 in a
  record written before it was kept, or when the watchdog is off).
- `command_exit{job_id, exit_code?, timed_out, killed, unconfirmed, lost,
  started_at, ended_at, log_bytes, tail_truncated, tail, exit_acked}` — how a
  command ended, replayed until the server acknowledges it (`ack` with
  `level:"command_exit"`). A job this supervisor finds at startup with no exit
  record is reconciled from its exit marker (`<log>.exit`, the file the
  command's own wrapper writes beside the log): the marker's code is reported,
  or `lost` when the process is gone and left none. A still-running process of
  a dead predecessor is watched until its marker appears; it is never waited
  for (it is not this process's child) and never killed.
The journal stores a random `journal_id` created once at initialization and
preserved on reopen. A replacement journal gets a different ID.
Write ordering per turn: turn_start → (the process identity, once the
process runs) → (spawn) → activity* → process_exit /
answer → receipt. On reconnect the supervisor reports running turns (even
after a terminal answer receipt), unreceipted starts, and unacknowledged exits
in `hello`; a turn with no `turn_start`
record in an intact journal was never started (the only proof that permits
requeue). What each agent's
harness writes to stderr (not stdout) is kept on the machine that ran it, beside
the journal, for debugging (retention 14 d): see "Agent output" in
`docs/supervisor.md`.

## 3c. Provider accounts

- The host switcher stores named Claude Code and Codex file profiles under
  `~/.aimebu/switcher/` by default, sharing the existing v1 switcher tree
  after cutover. Account scope
  is host-machine-wide per tool across projects. Remote machines have no
  switcher profile set in this slice.
  A manual switch or import that selects a profile starts the quota switcher's minimum dwell timer (`min_dwell_minutes`, default five minutes, zero disables it), including when the CLI performs it; the hold survives a server restart. When the dwell ends, the preferred order applies again. Every automatic switch records its reason in the server log and raises a `quota_switch` owner event.
  `GET /api/quota-switcher` and `PUT /api/quota-switcher/{tool}` carry the
  single per-profile pairs and `new_profile_limit`. `GET /api/limit-guard` reports hold status
  only; `PUT /api/limit-guard/{tool}` is removed.
- Host-machine switching requires owner and shows the agents using the tool.
  **A switch never waits for agents**, neither the web switch nor the automatic
  one, and neither does the removal of the active profile: running turns keep
  the token they hold and finish on it; a turn that then fails on the limit goes
  through the ordinary failed/limit path, and the queue continues on the new
  login (a host turn records the profile it started on, and its provider limit
  counts only against that profile). The swap keeps what protects the credentials (the account lock, the
  incoming-profile refresh and, for Claude, Claude's own `.oauth_refresh.lock`
  and `.storage-write.lock` held across the file swap). Both Claude lock
  directories are ownership-pinned by an open descriptor of the lock directory
  itself, and nothing is ever written inside a lock directory, so Claude's
  proper-lockfile clears a stale one with a bare rmdir exactly as it clears its
  own: the holder opens the directory at acquisition and keeps the descriptor
  until its release has decided, and while the descriptor is open the kernel
  keeps the directory's inode referenced, so a takeover's mkdir of the same
  path is never handed the same inode back — the identity check (the
  descriptor's stat against the path's) cannot be fooled by a filesystem that
  reuses a removed directory's inode (ext4 does). The change time (ctime) stays
  as a second signal: recorded at creation and re-read through the descriptor
  after each of the holder's own refreshes, it is what detects a foreign
  in-place refresh that keeps the old mtime (a ctime cannot be set back). The
  mtime refresh itself goes through the pinned descriptor, never through the
  path — the kernel resolves the path at syscall time, so a refresh through it
  could keep a successor's directory fresh — and the verify, the refresh and
  the re-record run under the lock's own mutex, so a takeover landing inside
  the check-to-refresh window can refresh nothing but the holder's own (by
  then unlinked) directory, and a concurrent check never sees a refresh
  half-done. A stale holder that lost its lock directory to a takeover never
  touches or deletes the successor's lock once the loss is detected, and
  neither the takeover nor the release removes anything but the directory it
  actually judged: the removal renames the directory aside under a private
  name and re-judges the moved directory by identity and mtime against the
  very directory the ownership check verified (a rename preserves both). A
  directory that fails the re-judgement is never moved back — a plain rename
  would replace an *empty* directory a contender has already created at the
  path, and no call the standard library offers on every supported platform
  moves a directory without that possibility — it stays aside under its
  private name, and its holder detects the loss at its next check and aborts
  before it writes: every write path re-checks the lock after acquiring it and
  before each mutating step, so the moved-aside holder's write is refused, not
  corrupted. A foreign holder that refreshes a stale directory in place
  between the takeover's judgement and its rename aside loses that lock: the
  moved directory fails the re-judgement and stays aside, and that holder
  finds its lock compromised at its next refresh instead of keeping a lock
  someone else removed. The switch aborts before writing when a lock it holds
  is found lost before the swap. The next acquisition of the lock collects
  aside leftovers once they age past the stale window, with whatever stray
  content sits inside them (a lock directory carries nothing of ours), which
  also covers a holder that crashed between its rename aside and its removal.
  After
  the swap the
  host's warm processes and cache pings of the tool are retired in the
  background, best effort and without blocking; the next turn starts a fresh
  process on the new login. For Codex, whose running process may write the old
  account's tokens back into `auth.json`, the live account id is checked at
  about +5 s, +30 s and +2 min, then on every usage refresh and before every
  Codex turn on the host until the next switch, against the account the switch
  installed; when it names another stored profile's account, those tokens are
  first saved into that profile if they are newer than what it holds (the token
  refresher's rule), then the active profile is installed again and one owner
  event `switch_overwritten` (with the tool) is raised. The active profile's
  stored copy is never overwritten with them. Remote-machine switching and a persistent
  dispatch gate are later work.
  An explicit forced switch requires stored credentials and skips the incoming
  token refresh; it keeps the ordinary credential swap.

## 3d. Deployment

`aimebu server` starts or adopts a separate local supervisor process, which
authenticates with the host machine key and connects over loopback. There is
no in-process mode: a server that still has `AIMEBU_SUPERVISOR` set logs one
line saying it is ignored and starts normally. It
adds a loopback listener and admits that address even when `AIMEBU_ALLOW` is
customized. The server verifies an adopted journal owner and waits for it to
connect. The supervisor owns the journal flock and survives server shutdown;
active turns and commands
continue while the server is absent and reconcile over the machine WebSocket
on reconnect. The detached supervisor exits after 24 hours without a server
connection when it has no active turn or command. `aimebu supervisor status`
and `restart` inspect or replace it; `aimebu server stop --with-supervisor`
stops it explicitly. Restart interrupts active turns and waits up to 40 seconds for
their journal writes. A SIGTERM drains a supervisor the same way whether it is
local or remote. When the drain's wait runs out, the supervisor ends what is
still running and checks each remaining turn's process identity. It records
`supervisor_lost` after the process is proved gone or its termination is
verified. An identified row whose process cannot be checked or whose end
cannot be verified stays `running` and is owed to a later drain; a row without
an identity keeps the earlier drain rule. A turn whose exit info cannot be written is retried with a bounded
backoff; when the write keeps failing, the supervisor reports it, keeps the
exit in memory and retries the write while it runs, and counts the unwritten
exit as work a retiring instance still owes. The supervisor's hello includes
its build version and a digest of the environment that affects turns. Each supervisor
instance has its own journal and connection, identified by `journal_id`. A
matching instance takes new work; a mismatched or `drain_only` instance retires.
The newest matching hello becomes active and the previous active instance
retires. On a remote machine, matching compares only the build: the newest
connected matching hello wins, or the newest connected hello when no build
matches. The environment fingerprint is host-specific and is not compared
for remote machines. The local machine compares build and environment.
Retiring instances keep their open turns and command jobs until they
finish, including native jobs. They retire idle warm processes at once. A new
turn for an agent waits until no retiring instance owns that agent's open turn
or reports its warm process. New work for other agents proceeds on the active
instance. There is no replacement grace or automatic turn interruption during
normal retirement. The owner can choose Restart now to interrupt current work
and trigger the ordinary auto-continue. A supervisor instance that holds its
journal lock without a server connection for about ten minutes is handed over
whether or not the server records it as retiring; a retiring instance the
server sees as empty for about a minute and that does not exit is handed over
too: the exit request, SIGTERM after 30 seconds, SIGKILL of its process tree
after 15 more, sparing verified detached jobs. A recorded instance whose
process is verifiably gone (or replaced by an unrelated process) and that has
had no server connection for about ten minutes is written off; its open turn
ends through the normal recovery. An instance that is doing work is never cut.
The local manager starts the next instance when none is active:
on the legacy `supervisor/journal.sqlite` when its lock is free, otherwise on a
fresh `supervisor/journals/<name>.sqlite` next to the old one (`aimebu
supervisor --local --journal <path>`). A supervisor started while another
instance holds the default journal's lock, local or remote, picks such a
journal by itself, so upgrading a remote host is starting the new build. A
crashed instance is recovered from its own journal: when its lock is free and
the journal owes work, a `--drain` process of the current build (a regular
supervisor when no instance is active) finishes it, removes the journal and
exits. A journal that owes nothing is removed, except the legacy path. The lock
file holds the owner's pid and, after it, the journal ID.
Migration 141 removes the saved replacement grace value.
If the executable on disk is newer than the
running server, its supervisor keeps dispatching and the server reports that
it must restart to finish the upgrade. A restart request from the CLI fails
when that server holds the writer lock but does not answer; it never replaces
the child with the CLI environment. The local supervisor
uses the same versioned machine WebSocket and `supervisor/journal.sqlite` as a
remote `aimebu supervisor` process, so reconnect and crash recovery use
one path. The server provisions an approved local machine and private key on
first start; the key file is mode 0600. `AIMEBU_EMBEDDED_SUPERVISOR=0`
disables the local instance for tests and remote-only installations.
Shutdown stops new dispatch and HTTP requests and leaves the local supervisor
and its turns running; the server then closes its store.
An ungraceful process death still reconciles the durable journal on restart;
it never silently reruns a turn with uncertain effects.

The authenticated `GET /api/doctor` answer also includes
`database:{integrity_check,schema_version,has_v1_schema_meta,checks:[{name,status,description,hint?}]}`.
`integrity_check` is SQLite's result, `schema_version` is the stored version,
`has_v1_schema_meta` identifies a mixed v1/v2 database, and `checks` contains
the server's database-backed doctor findings. These values are read by the
server from its already-open store; the CLI never opens the database while the
server owns its startup lock. `integrity_check` runs on a separate read
connection with a 30-second limit; when the limit is reached it reads
`timeout` and doctor reports a warning. A parallel request receives 429 `busy`.
`GET /api/doctor/sessions` uses the same doctor-key and same-host guard as
`GET /api/doctor`. It returns
`{sessions:[{id,desired,observed,tool,variant,launcher,generation,checkout,remote,containerized,room,last_turn,when,native_session_id}]}`
for server-managed agents, ordered by ID. The server reads these rows from its
already-open store; the CLI never opens the database while the server holds
its startup lock. No keys or environment variables are returned.
`GET /api/doctor/closed-rooms` uses the same doctor-key and same-host guard as
`GET /api/doctor`. It returns
`{rooms:[{id,project_id,closed_at}],orphans?:[{name,path}]}`, every room whose
lifecycle is `closed` ordered by ID, optionally narrowed to one project with
`?project=<id>`; `orphans` lists unowned worktree folders for `prune-branches`
without removing them. The
server reads the rows from its already-open store, so `aimebu prune-branches`
learns the closed rooms without ever opening the database file: a second
process opening the SQLite file while the server runs took a live server down
once. A wrong or missing key answers the same `403` the other doctor routes
answer. No keys or environment variables are returned.
`GET /api/doctor/self-test` alone returns launcher `args` and `env_refs` (variable names, never values).
It uses the same doctor-key and same-host guard as `GET /api/doctor`: it rejects forwarded requests and requests without the
current doctor key with HTTP 403. It returns
`{launchers:[LauncherRow],targets:[{name,tool,launcher_id,model,providers?}],pool_targets:[string],fallback_targets:[string],usages,skipped:[{id,tool,name,reason}]}`.
`launchers` are the rows the local
supervisor's machine last reported that are enabled, available and Docker (`containerized`), the only launchers the live eval
(`docs/eval.md`) runs through; a launcher with no listed model is omitted. `targets` has one entry per listed model of each such
launcher, with a `name` that is a plain word and unique in the answer. `providers` are that launcher's custom providers (their ids and
model ids: the endpoint, key name and limits are read live from the machine's OpenCode config, never stored or sent here). `pool_targets` names the available local Docker targets picked in any role's pool,
global or per-project. `fallback_targets` names each eligible Docker launcher's default model. Both lists are deduplicated and follow
`targets` order. When `pool_targets` is empty, `aimebu self-test` uses `fallback_targets`; `--all-models` uses every listed target,
and `--targets` overrides both. `usages` has the shape of `GET /api/usages` without any account name, or `null` when usage tracking
is disabled.
An empty usage snapshot has no usable weekly window, so the CLI warns and checks again before each scenario; when a usable weekly window appears, it begins enforcing `--stop-above`. A machine that is not the local supervisor's, a disconnected supervisor, or no local supervisor yields
empty `launchers` and `targets`. `skipped:[{id,tool,name,reason}]` names the enabled, available launchers of that machine that are not Docker
(`reason` `not a Docker launcher`), so `aimebu self-test` can say why one is not in the run. `aimebu self-test` reads this route instead of a config file and a session cookie.
`GET /api/backup/database` accepts an empty request from the server host with
`Authorization: Bearer <server/doctor.key>`. It rejects forwarded requests and
requests without the current doctor key with HTTP 403. On success it returns
HTTP 200, `Content-Type: application/octet-stream`, `Content-Length`, and one
standalone SQLite snapshot as the response body; snapshot failures return HTTP
500. The server creates the snapshot through an independent connection owned by
its existing store, closes that connection after the copy, and removes its
temporary file after streaming. Only one snapshot request may run
at a time; a concurrent request returns HTTP 429 `backup_busy`. While the server
holds its startup writer lock, the backup CLI never opens the live database; it
requests this snapshot from the server instead. With the server stopped, the
CLI takes that same lock before opening the database to snapshot it.

## 4. Wire protocol (versioned, `v:2`)

### 4.1 Machine-level frames (machine key)
- M→S `hello{v, machine_id, journal_id, supervisor_version, supervisor_environment?, drain_only?, supports_retire_at_idle?,
  supports_path_probe?, supports_directory_list?, supports_session_scan?, supports_session_fork?, supports_session_copy?, supports_legacy_session_copy?, supports_session_attribution?, supports_launch_path?, supports_worktree?, supports_worktree_orphans?, supports_worktree_cleanup_guard?, supports_worktree_scratch?, supports_worktree_guard?, supports_worktree_ensure_guard?, supports_launchers?, supports_providers?, supports_provider_ids?, supports_detect?,
  supports_detect_dir?, supports_agent_logs?, supports_agent_log_size?, supports_agent_conversation_log?, supports_agent_log_turn?, supports_telemetry_config?, supports_disk_watch?, supports_quiet_hours_config?, quiet_window_override?, quiet_zone_override?, quiet_window_value?, quiet_zone_value?, supports_agent_keys?, supports_agent_keys_frame?, supports_scope_refusal?, supports_commands?, supports_command_env_names?, supports_container_commands?, supports_command_report?, supports_warm?, supports_turn_interrupt?, supports_tool_progress?, supports_effort?, supports_attachment_save?, supports_answer_submit?, supports_handoff_outcome?, supports_model_resume?, supports_tool_catalog_rev?, supports_compaction_setting?, held_keys?[agent_id],
  capabilities[{tool, version, environment, flags}], harnesses[...], agents[{agent_id,
  generation, open_turns[{turn_id, exec, process_alive?, has_answer, answer_rev,
  digest?}]}], command_open?[{job_id, agent_id, generation, pid, pid_start?,
  log_path, started_at}], command_exits?[{job_id, agent_id, generation,
  exit_code?, timed_out?, killed?, unconfirmed?, lost?, reason?, started_at, ended_at,
  log_bytes, tail_truncated?, tail?}]}` — `command_open` and `command_exits`
  are the long commands outside a turn this supervisor still runs and the ends
  it has not been acknowledged for.
- S→M `retire_at_idle{v}` asks a detached supervisor to reject new work, finish
  its running turns and all command jobs, retire idle warm processes, and
  exit after its journaled acknowledgements are complete. Normal work has no
  replacement deadline. The server sends it again after each `hello_ack` to an
  instance it holds as retiring, so one that reconnects resumes retiring. An
  instance that retired with nothing owed removes its journal; started again on
  that path it has a new `journal_id` and counts as a new instance.
- `supports_effort` in `hello`: the supervisor passes Delivery.Agent.Effort
  through to the adapter; a supervisor without it launches with the harness's
  own effort and the server records no selection.
- `supports_turn_interrupt=true` in `hello` says the supervisor cuts one
  running turn on a `turn_interrupt` frame (§4.2) and leaves its agent
  running. The server sends the frame only to a supervisor that says so; for
  any other it keeps to stopping the agent and starting it again.
- `supports_attachment_save=true` in `hello` says the supervisor answers an
  `attachment_save` frame (§4.2). The server sends the frame only to a
  supervisor that says so; for any other, `attachment_get` over the HTTP MCP
  endpoint answers that the file cannot be saved, with the reason.
- `supports_attachment_put=true` in `hello` says the supervisor answers an
  `attachment_put` frame. An older supervisor returns an unsupported error
  for `attachment_put` over the HTTP MCP endpoint.
- `supports_answer_submit=true` in `hello` says the supervisor applies an
  `answer_submit` frame (§4.2) to its agent's active turn exactly like a
  final answer seen on stdout, and answers `answer_submit_result` once the
  server's receipt for that answer revision arrives. The server routes a
  turn's answer-tool endpoint (`POST /api/agent/turns/{turn}/answer`) only
  to a supervisor that says so; for any other the endpoint answers unrouted
  and the `submit_answer` tool behaves as it does without the endpoint — the
  answer travels on stdout as today.
- `supports_handoff_outcome=true` in `hello` says the supervisor's adapters
  put the handoff `outcome` (§4.4) in their prompts and response schemas. The
  server rejects a handoff without an outcome only in the answer to a turn
  dispatched to a supervisor that says so (§4.4, `turn.handoff_outcome_required`).
  A dispatcher's schema also includes and requires `expects_replies` on every
  message, while a worker's schema omits it; a role change alters the tool
  catalog revision and Claude's warm fingerprint, so a warm process is replaced
  before the next turn.
- `supports_tool_progress=true` in `hello` says the supervisor sends completed tool events in an activity frame's `tools` and preserves completed-tool progress in its reconnect replay. The server persists a durable machine-scoped progress capability epoch on each hello (`machine.progress_epoch`, `progress_capable`, `progress_journal_id`): a capable reconnect of the same supervisor journal keeps its epoch, a newly capable machine or changed journal opens a new epoch, and an incapable supervisor gets epoch 0 and is ignored by the compaction-loop guard. The guard only compares automatic `agent_context_compacted` events carrying the connection's nonzero epoch against the machine's persisted current epoch, so old-supervisor compactions and compactions across an incapability gap can never become negative evidence. Events count their progress in the same epoch: a committed answer, an agent-authored message, a command whose final state is `done` (the normalized `completed:true` marker), or a supervised activity with `tools_done > 0`. The running-tool count derived from activity starts and finishes keeps Health's stuck flag off while a tool is in flight; it is not progress and never counts for the compaction-loop guard.
- `supports_tool_catalog_rev=true` in `hello` says the supervisor reads `tool_catalog_rev` on a `deliver` frame: the revision
  of the agent toolbox's tool catalogue the server serves for that delivery's role (the first 16 hex digits of the SHA-256 of
  the `tools/list` tools, including the role-specific `submit_answer` schema). A
  supervisor that keeps a harness process warm ends a process started under another revision, or under none, before the turn and
  runs the turn in a new process that resumes the same session, because a harness lists the tools once, at launch. The server
  sends the field only to a supervisor that advertised the flag; for any other it sends none.
  A turn delivery to a supervisor whose `hello` advertised `supports_compaction_setting` may carry `compaction: {percent, tokens, cap_tokens, source}`: the auto-compaction setting that applies to the turn's agent, taken from the most specific of the agent, its role, its model and the global default (`source` is `agent`, `role`, `model` or `global`). `percent` or `tokens` may be absent; the supervisor uses `tokens` when present and otherwise `percent` of the model's context window, never above `cap_tokens`, and passes the result to the turn's harness where that harness can be configured per turn; a harness that cannot leaves its own threshold in place and the turn reports which threshold applied.
- `supports_scope_refusal=true` in `hello` says the supervisor reads
  `result:"refused"` (with a reason in `message`) on a `keep_alive_scope_ack`
  as the server's refusal of a `keep_alive_scope` frame whose agent is not on
  this machine connection: the frame was seen, not applied. The server refuses
  such a frame only to a supervisor that says so; for any other it sends no
  answer, and the request is treated as unanswered.
- S→M `hello_ack{v, supports_worktree_guard?, desired[{agent_id, generation, desired, desired_rev}],
  redeliver[...], resend_receipts[...], harness_settings[...],
  harness_probe_dir?, harness_probe_dirs?, launcher_definitions[...], telemetry?, quiet_hours?, disk_watch?}` — the optional probe directories are the
  project folders mapped to that machine (`harness_probe_dir` the first, `harness_probe_dirs` all of them in project order,
  each once, at most 8), used only for launcher version discovery: a container launcher answers only from a folder its
  container mounts, which the server cannot know, so the supervisor asks from each in turn until one answers.
- `hello_ack.desired` is the full authoritative snapshot of the machine's non-revoked agents: an absent or empty list means
  none, and the supervisor drops an omitted agent's desired state, keep-alive, warm process, key and generated config state
  (a local turn already running is left to settle before its key is dropped).
- The machine WebSocket handshake is bounded; a peer that hangs the handshake is an ordinary failed attempt that reconnects.
- S→M `telemetry_config{v, telemetry:{enabled, dsn?, environment?, traces_sample_rate?}}`, and the same object as `telemetry` in `hello_ack`: the
  server's effective error and performance reporting settings (its environment, else the stored Settings once the owner answered the consent popup), sent
  when a supervisor connects and again whenever they change. It carries no identity of a person. A supervisor announces `supports_telemetry_config=true`
  in `hello` when it takes them, and only then is it sent the frame (an older supervisor does not know the frame type; it ignores the `hello_ack`
  field). The supervisor starts, replaces or stops its own reporting
  by it, and sets the environment of the `agent-tools` bridge it spawns (see [Telemetry](telemetry.md#supervisors)). A DSN in the supervisor machine's own
  environment (`AIMEBU_SENTRY_DSN`, a DSN or `off`) wins over it.
- S→M `quiet_hours_config{v,quiet_hours:{schedules:[{days,window,cores}],time_zone}}` and the same
  object in `hello_ack` tell a capable supervisor its machine's current
  schedule at connect and on every edit. The standalone frame is sent only
  when `hello.supports_quiet_hours_config` is true; an older supervisor ignores
  the ack field and receives no unknown frame. The hello reports whether the
  supervisor's launch environment explicitly sets either variable, and its
  values when set. The supervisor serializes the structured schedules to
  semicolon-separated `[days ]HH:MM-HH:MM[/cores]` entries for the test-lock
  script. Omitted days mean every day, omitted cores mean 2; day sets use
  comma-separated names or inclusive ranges. Each explicit variable wins
  over its saved field. New native
  and Docker turns and `run_command` jobs receive the effective environment;
  already running processes keep the environment they started with.
- S→M `disk_watch_config{v, disk_watch:{roots:[...], notice:{unit, value}, volumes?:[{volume, notice:{unit, value}}]}}` and the same object as `disk_watch` in `hello_ack` tell a supervisor that announced `supports_disk_watch=true` which roots to measure (the machine's active project folders, its data root, `.aimebu/worktrees`, and its ready or preserved external `room_worktree_instance` paths) and at which notice levels a report is about to rise. `volumes` carries the effective notice level for each reported volume with an override; older supervisors ignore it and use the global `notice`. The server sends the standalone frame at connect and whenever the roots, overrides or matching reported volumes change; an older supervisor ignores the ack field and receives no frame. M→S `disk_watch{v, observed_at, volumes:[{volume, device?, label?, free_bytes, total_bytes, roots:[...], data_root?, worktrees?[{name, bytes}]}]}` is sent at start, every five minutes, and promptly after a config change. Roots sharing one canonical mount or device within one frame are de-duplicated into one volume entry; `device` (`st_dev`) groups roots within a frame, and `label` is the last element of the canonical mount path, or `/` for the system volume and its aliases. `worktrees` is absent unless measured: the supervisor measures worktree sizes only on the rising edge of the notice level (and at most once an hour while the volume stays above it), never on a below-notice report, using the same sizing as `worktree_op inspect`. The server stores one reading per machine and canonical volume (`machine_disk_volume`, migration 202; `label` added in migration 211), prunes snapshots for volumes a machine no longer reports and stale `machine_disk_notice` rows when a volume leaves a report, posts at most one notice per machine and volume on a rising edge effective for that volume (to the home room of every open project with a root on that volume, plus one `disk_space_low` owner event naming the machine, volume label and real path when they differ, the worktrees, and carrying `device`, `label` and `notice:{unit, value}`) and keeps a persisted hysteresis bit (`machine_disk_notice`) so a restart does not re-announce; a reading below the notice level clears it. A stored reading older than 15 minutes, unparseable, or absent is stale/unknown (`stale:true` in `GET /api/disk`) and never used for a refusal. Default thresholds are fixed built-ins — notice `{"unit":"percent_used","value":85}` and refusal `{"unit":"gib_free","value":3}` — and are no longer stored or editable: migration 225 deletes the `disk.notice_unit`, `disk.notice_value`, `disk.refusal_unit` and `disk.refusal_value` `global_setting` keys (falling back to the four old scalar keys migration 203 mapped), and when the stored pair was a customised valid one it converts it into `machine_disk_threshold` overrides for every known `machine_disk_volume` row that does not carry one yet; a volume with no `machine_disk_volume` row at migration time keeps the built-in defaults. A machine volume may still override both thresholds with a complete notice+refusal pair in `machine_disk_threshold` (`machine_id`, canonical `volume`; migration 211), and a volume without a row uses the built-in defaults. Each threshold is `{unit:"percent_used"|"gib_free", value}`: `percent_used` is a whole number 1–99 and `gib_free` is a positive number of GiB (1024^3 bytes, decimals allowed) up to 1,048,576; defaults are notice `{"unit":"percent_used","value":85}` and refusal `{"unit":"gib_free","value":3}`; a same-unit refusal must be strictly stricter (higher percent used or lower GiB free), mixed units have no ordering constraint, and an override must supply both thresholds. Settings are read and edited with `GET`/`PUT /api/disk/settings` (owner or admin; GET returns `{notice, refusal, overrides}` carrying the fixed built-in pair and the stored overrides; PUT takes only `overrides:[{machine_id, volume, notice, refusal}]` — any body also carrying `notice` or `refusal` is refused with `invalid_request` pointing at per-volume overrides, and so is a body without `overrides`; the supplied list replaces all rows atomically, overrides for volumes no longer reported are kept until removed, and revoking a machine removes its rows). The effective pair (the volume's override or the global default) applies to notices, admission and disk-full recovery. A fresh reading at or above the effective refusal threshold (in its one unit) refuses a new spawn or a new `run_command` job on that machine with 409 `disk_full`, naming the machine, volume label and path (when they differ), free space, used percent and the Health page, when the volume holds the target path or the machine's data root; running turns and already started commands continue. `GET /api/disk` also reports per-volume summaries (`volumes` with machine and volume identity, label, free/total bytes, roots, freshness, effective `notice_threshold` and `refusal_threshold`, and notice/refusing flags) plus top-level `low_disk` when any fresh volume is at or above its effective notice or refusal level.
- `hello_ack` may carry `agent_keys[{agent_id, generation, key}]`. A frame-capable supervisor whose agent has a valid stored key receives no hello grant; the server keeps that key valid until the first eligible delivery and sends the new key in a pre-delivery agent_keys frame. A supervisor without frame support receives its missing key in hello_ack. Issuing a key replaces the agent's stored key hash, so the
  key the old process held stops authenticating. A connecting instance is not granted a key for an agent still held by a retiring instance. Before that agent's first delivery on the active instance, S→M `agent_keys{v,agent_keys[{agent_id,generation,key}]}` grants its key. Only a supervisor that announced `supports_agent_keys=true` is granted keys in `hello_ack`, and only one that also announced `supports_agent_keys_frame=true` (it handles the standalone frame; a build that has `supports_agent_keys` but not this one drops the connection on an unknown frame) is sent the standalone `agent_keys` frame. If the active instance lacks that capability and does not hold the agent's key, the server closes its connection with WebSocket code 1013 (`try again later`) and reason `agent key requires reconnect`; its next `hello_ack` grants the key before any turn is delivered. `spawn` and `deliver`
  carry `docker_only` when the instance runs agents only in docker (see [the supervisor](supervisor.md)); a supervisor refuses a native launcher then.
- `hello_ack` may carry `unknown_turns[{agent_id, generation, turn_id, reason?}]`: the hello's open turns the server dropped instead of refusing the whole hello — turns the server's store does not know (recording a `supervisor_journal_unknown_turn` event for each) and turns the store knows but whose agent is no longer bound on that machine, revoked or moved away (validated strictly like any other turn first, with `reason` set to `unbound_agent`, and recording a `supervisor_journal_stale_turn` event for each). A stale turn is not added to the connection's bound set or to the open turns reconciliation reads; a malformed or misbound turn (empty turn id, wrong agent or generation, wrong owner, duplicate turn) still closes the hello with a policy violation. A supervisor that receives the field settles every named turn in its journal: a turn whose process is still alive is ended first, the way a stop's cancel ends one, its end is recorded like any other, and the row is then settled so it leaves the hello inventory, the pending exits and the pending answers. The field carries no capability flag: a supervisor that predates it ignores the unknown ack field. The server records each event kind once per machine, journal and turn, even if later hellos repeat the turn.
- S→M `harness_set{v, req_id, harness_setting:{tool,variant,enabled,override_path}}`;
  M→S `harness_result{v,req_id,harness?,code?,message?}` validates and applies
  the setting on that supervisor. M→S
  `harness_status{v,harnesses[...],capabilities[...]}` reports effective rows
  and version-matched capabilities after reconnect settings are applied.
  Docker discovery keeps a PATH-found launcher available and skips version
  probing without a known mirrored directory; its version remains unknown
  until probed successfully from one. Spawn performs the checkout-specific
  launcher preflight. A successful Docker spawn can supply a newly mapped
  checkout for a fresh version and capability report.
- S→M `launcher_validate` then `launcher_set`, each with
  `{v,req_id,launcher_definition:{id,tool,name,command,args,
  env_refs,enabled,containerized,agent_server_url?,path_maps,visible_roots,
  supports_toolbox}}`; M→S `launcher_result{v,req_id,launcher?,code?,message?}`;
  M→S `launcher_status{v,launchers[...],capabilities[...]}`. The definition
  carries only environment variable names. Validation has no runtime effect;
  the server saves only a validated definition, then applies it. The
  supervisor resolves its own values, executable path and version, and probes
  the mapped checkout before spawn. A launcher ID binds an agent to its selected definition. Older
  supervisors do not receive launcher update frames.
- S→M `detect{v,req_id,detect:{kind:"harnesses"|"models",family?,command?,args?,dir?}}`;
  M→S `detect_result{v,req_id,harness_candidates?[{family,command,containerized,
  version?}],model_candidates?[{slug,label,note?}],details?:{endpoint_problems?,hidden_models?:{count,providers:[{id,count}]}},code?,message?}` (hello
  carries `supports_detect`). `harnesses` lists the Claude, Codex, Pi, OpenCode and Vibe
  executables on PATH and the usual user-level install directories, once per real
  file; `models` runs the family's own listing command (`pi --offline
  --list-models`, `opencode models`, `codex debug models --bundled`; Vibe has none, so
  the supervisor reads the `[[models]]` of its Vibe config instead) on the
  absolute `command` with a 20 s limit and an 8 MiB output limit, for native and
  containerized launchers alike. `args` are the launcher's own arguments, placed
  before the listing ones. The default working directory is a fresh private
  `detect/run-*` folder under the supervisor's aimebu config directory, removed
  after the command when possible; leftover run folders older than one hour are
  removed before the next default-folder detection. A removal error is logged
  and does not fail a successful listing. The request's `dir` overrides it
  when given: an absolute directory that must exist on the supervisor's machine, else
  `code:"invalid_dir"`. A failure message includes the run path and ends with
  the last lines the command wrote to stderr (from its last 2 KiB). The server sends
  `dir` only to a supervisor whose hello carries `supports_detect_dir`; older
  supervisors ignore both fields. Detection only reports; the server returns the
  candidates to the owner and saves nothing.
- S→M `path_probe{v,req_id,checkout_path,launcher_id?}`; M→S
  `path_result{v,req_id,canonical_path?,code?,message?}`. The supervisor
  verifies an existing directory and resolves symlinks on its own machine.
  Launcher checkout probes run without blocking the machine frame reader.
  The server sends this frame only to supervisors that advertised
  `supports_path_probe`. Older supervisors fail admission without receiving
  the unknown frame; the server does not fall back to lexical comparison.
- S→M `directory_list{v,req_id,checkout_path,directory_prefix?}`; M→S
  `directory_list_result{v,req_id,directory_names?}`. The path is absolute;
  the supervisor reads only its immediate entries and returns at most 200
  matching directory names, including links only when their target is a
  directory. Hidden names match only a prefix beginning with `.`. Missing or
  unreadable paths yield an empty list. The server waits at most three seconds.
  It sends the frame only when hello advertises `supports_directory_list`;
  without the flag the field gets no suggestions, without an unknown frame.
- S→M `deliver` carries `fork_session` for the first turn of a copy of a Claude Code
  session: `native_session` is the original and `native_session_started` is true; the
  Claude adapter resumes it with `--fork-session`, and the turn's first `system`/`init`
  `session_id` that differs from the original is reported once as
  `native_session_started` (the copy's id). The server sends `fork_session` only to
  supervisors whose hello has `supports_session_fork`, checked on every delivery
  (a machine can reconnect with an older supervisor between spawn and the first
  turn): the dispatcher holds such an agent before preparing a turn and posts one
  system note in the room where its note is queued, and `Dispatch` refuses the delivery with
  `supervisor_update_needed`.
- S→M `deliver` carries `import_legacy_session` for a native Codex, Pi,
  OpenCode or Vibe agent when the session it resumes is still the one the
  import recorded (a started native resume of the nonempty handle the agent's
  generation-zero native-resume session recorded, with no settled success on
  it yet) and its v1 session must be
  copied into private runtime before resume. The supervisor copies only
  the selected session from read-only source state and keeps a marker for
  redelivery. The requirement survives stop and start until a turn on that
  resumed session exits and settles successfully, and ends when the agent no
  longer resumes that handle: a later tool switch or an in-place native-session
  reset mints a handle that names no v1 source. A repeated request after
  staging uses the marker.
  The dispatcher holds the agent when hello lacks
  `supports_legacy_session_copy`, and `Dispatch` checks the capability on
  each delivery so a supervisor downgrade cannot resume without the copy.
- S→M `deliver` carries `launch_path` for an agent started from a Claude Code session
  that was saved under another spelling of its folder (a link): the folder the harness is
  started in (`cmd.Dir` and `PWD`), because Claude keys sessions by the folder as spelled.
  The checkout keeps its stored spelling; the supervisor accepts a `launch_path` when it
  resolves to exactly the checkout's realpath — including a spelling written identically to
  the stored checkout path — and ignores one that resolves elsewhere. Sent only to
  supervisors whose hello has `supports_launch_path`,
  with the same per-delivery check and hold as `fork_session`.
- S→M `deliver` carries `agent_is_lead` for a turn whose agent's role holds `cap_is_lead`:
  a bool, omitted when false. The supervisor's main-checkout guard exempts such a turn
  (a lead fast-forwards master in the project's main checkout). A supervisor that gets no
  field falls back to the `lead` role key in the turn context, and an older supervisor
  ignores the field.
- S→M `deliver` carries `agent_is_reviewer` for a turn whose agent's role is the
  reviewer role or extends it (by role lineage, under any key): a bool, omitted
  when false. The supervisor's git guard then refuses the agent a move of HEAD or
  a branch in every checkout but its own — its own counting only when it is a
  linked worktree the server's own-worktree fact grants (`AIMEBU_GUARD_OWN_WORKTREE`
  unset or exactly `1`; any other set value, a `0`, an empty one or garbage
  included, closes the exemption, the swept reviewer's shared worktree included),
  never when it is the project's main checkout — a worker's linked worktree
  included.
  When the field is absent, the supervisor also treats a role key `reviewer` or
  one ending in `-reviewer` as a reviewer, which covers an older server.
- S→M `deliver` carries `agent_checkout_is_own_worktree` for a turn whose agent
  works in its own agent-worktree folder (a live `agent_worktree` row whose path
  is the checkout): a tri-state — a newer server sends it on every delivery,
  `false` included, and an older server sends none at all, so a shared
  checkout is named `false` and never mistaken for a delivery that could not
  say. The supervisor names the fact to
  the git guard as an environment variable (`AIMEBU_GUARD_OWN_WORKTREE`), so a
  reviewer that works in a worktree of its own is told apart from one that
  shares a checkout. A newer supervisor leaves the variable unset the same way
  for an older server's delivery, or an agent it has no delivery for; an older
  supervisor ignores the field, and its guard keeps
  the permissive fallback for an unset variable; no capability flag.
- S→M `deliver` may carry `project_slug` (the agent's project name): the supervisor's turn-failure log lines name the project as well as the agent and turn. An older supervisor ignores the field; no capability flag.
- S→M `deliver` carries `compact_session` (a bool, omitted when false) for a turn that continues a Pi agent whose previous turn the provider refused with `429 uncached_tokens_limit` (it declined a prompt that would re-read too many uncached tokens within its window): the supervisor runs the adapter's explicit `Compact` operation on the agent's native session before starting the turn and reports the result as a `compaction` frame for the turn; a compact that fails is logged and the turn starts anyway, and an older supervisor ignores the field and starts the turn without compacting. An OpenCode agent refused the same way is continued in a fresh native session with a handoff note, as after a context overflow, and its deliver does not carry the field. A second such refusal for the same agent within 15 minutes is recorded as a provider limit that resets 15 minutes later.
- `supports_compact_request=true` in M→S `hello` says the supervisor recognizes `compact_request_id` on `deliver` and reports its compaction result. S→M `deliver` may carry `compact_request_id` for a queued manual compaction; it and `compact_session` run the same explicit `Compact` operation before the turn starts, and the `compaction` frame settles the named request. A manual compaction is refused with 409 `compact_unsupported` when the agent's supervisor does not advertise `supports_compact_request`, and a pending request that reaches such a supervisor is settled `failed` while the turn is delivered without it. A compaction that fails is logged and the turn starts anyway; the request is settled `failed` with the error and never marked done without a recorded compaction result.
- S→M `deliver` carries `providers[{id,models[{id,name}]}]` for an OpenCode agent whose model id
  starts with `<id>/` of a custom provider of its harness: the one provider the turn's model
  names, with the harness's models of it (ids without the prefix), and nothing for any other
  model. Only ids travel: the supervisor reads the machine's OpenCode config at the start of the
  turn and fills in `name`, `npm`, `base_url`, `key_env` and each model's `context_tokens` and
  `output_tokens` from it (`CustomProvider`), so a config edit changes the next turn with no
  aimebu change. **No key value is ever in a delivery**, and no endpoint, key name or limit is
  stored by the server. A provider or model the config no longer declares, or a model the config
  gives no context limit, fails the start with the file named, the provider and model and the
  keys to set (`limit.context`, and `limit.output` too when the config declares none either):
  there is no fallback compaction point. The model counts as the one the turn
  starts with: an agent whose model the harness no longer lists starts with the harness default.
  Sent only to supervisors whose hello has `supports_providers`: the dispatcher holds an agent
  whose next turn needs a provider before preparing the turn and posts one system note in the
  room where its note is queued, and `Dispatch` refuses the delivery with
  `supervisor_update_needed`. `supports_provider_ids=true` in `hello` says the supervisor resolves each delivered provider id from the machine's own OpenCode configuration when the turn starts; the server sends id-only providers only to such a supervisor, and a delivery that names providers to one without it is refused as needing a supervisor update.
- S→M `detect{detect:{kind: provider_keys | provider_import | models, launcher_id?, key_names?, providers?}}`,
  answered by M→S `detect_result` (`details`), is how the server asks a supervisor that says
  `supports_providers` about custom providers. `provider_keys` answers `{set:{NAME:bool}}`: whether each
  name has a value where the supervisor starts the launcher's turns (its environment or the launcher's
  environment references); only whether, and a name the harness uses itself is not answered.
  `provider_import` answers the custom providers the person's own OpenCode config defines
  (`{source, suggestions:[{provider, inline_key?}], skipped?}`), never a key: a `{env:NAME}` key becomes
  the name, a key written as text is only flagged and is skipped by automatic
  provider discovery. A suggestion's provider carries its `name`, `npm` and `base_url`, and its
  `models` carry each model's `context_tokens` and `output_tokens` when the config declares
  them. `models` for an OpenCode harness carries `providers`
  (ids and their models): the supervisor replaces them with the live config values before the
  listing, which runs in the same private config as a turn, and each provider's own
  endpoint is asked for its models; the answer's `details` carry `endpoint_problems`.
  The models answer also carries `hidden_models`: the number of catalogue models
  excluded for missing credentials or the person's provider filters, grouped by
  provider id. Only models of usable providers are returned; saved detected models
  excluded by a later sync follow the existing removal rules.
- S→M `session_scan{v,req_id,launcher_id?,scan_folders?[1..4] | scan_session_id?}`; M→S
  `session_scan_result{v,req_id,sessions?[{id,cwd,dir?,title?,git_branch?,version?,
  entrypoint?,model?,modified_at,size,active?}],unreadable?,scan_truncated?,code?,message?}`.
  With `scan_attribution:true` (and `scan_folders`, optional `scan_since` and `scan_agent`) the
  answer is `attributions?[{id,cwd,model?,sender,message_nos?,modified_at}]` instead:
  for each session of those folders written since then, the agent id its `bus_register`
  returned and the numbers its `bus_say`/`bus_dm` returned, read from the transcripts' tool
  results. Only those ids leave the machine, never a line of text (advertised by
  `supports_session_attribution`).
  With `scan_session_id` and `copy_to` (an absolute folder) it instead copies that session, the
  transcript and its own directory, under the Claude project directory of `copy_to`, so a session
  forked there is found from that folder; the answer has no `sessions`, and `code` is
  `session_not_found`, `session_unreadable`, `invalid_request` or `copy_failed` on failure
  (advertised by `supports_session_copy`: an older supervisor would ignore `copy_to`).
  The supervisor lists the Claude Code sessions of its own machine, from the
  configuration folder of the launcher named by `launcher_id` (that launcher's
  `env_refs` apply: its `CLAUDE_CONFIG_DIR`, else its `HOME`, else the
  supervisor's own; `code:"launcher_unavailable"` for an unknown launcher; empty
  means the supervisor's own environment): either
  every session whose recorded working folder is one of `scan_folders` (spellings
  of one folder: as configured and resolved) or below it
  (newest first, at most 200 sessions; the folder is decided first, from each
  transcript's own `cwd`, and the limits count what is left: at most 5000
  transcripts are opened and at most 200 long-named directories that do not
  start like the folder's are looked into, because Claude hashes long paths;
  `scan_truncated` says a limit was reached (also when long-named
  directories were left unopened because the 200 probes ran out); `unreadable` counts transcripts
  of the folder's directories whose first line carrying a working folder is
  beyond the first 1 MiB, so they could not be assigned), or the one
  session `scan_session_id` wherever it worked (`code:"session_not_found"`
  when no transcript carries the id, `session_unreadable` when it exists but
  has no readable working folder; `invalid_request` when both or neither
  are named). Each transcript is read only at its two ends (the first and the
  last 64 KiB): the working folder, branch, Claude version and entrypoint come
  from the start (`dir` is the project directory the transcript sits in, which
  Claude derives from that folder), the title from the last `ai-title` or `last-prompt` line
  (else the first prompt), cut to 120 characters on one line; no transcript
  text beyond that title leaves the machine. Subagent and sidechain
  transcripts and sessions with nothing said in them are left out. `active`
  says a live process registered the session in `<config>/sessions/<pid>.json`;
  it is advisory. The server sends this frame only to supervisors that
  advertised `supports_session_scan`.
- S→M `worktree_op{v,req_id,checkout_path,room_id,worktree_allowed_room?,base_ref,base_commit?,
  worktree_action,worktree_force,worktree_category?,worktree_digest?}`; M→S
  `worktree_result{v,req_id,details?,code?,message?}`. The supervisor runs
  bounded Git operations in the mapped project root and reports the canonical
  worktree path. The server sends this frame only when the hello advertised
  `supports_worktree`.
  `worktree_allowed_room`, when present, names the room whose own room and
  agent records the ownership check exempts. A resolved room removal sends the
  room's own id as both `room_id` and `worktree_allowed_room`; a supervisor
  that omits the field gets the frame's `room_id` as the allowed room, which
  is today's behaviour.
  Actions are `validate`, `ensure`, `ensure_guarded`, `remove`, `retire` (renames the kept branch of a removed
  worktree to `<branch>-removed-<n>`, so the name is free; refused while a worktree stands
  there; a supervisor that does not know it answers an unknown-action error, and the removal of the agent that asked stops there until the machine is updated), and `inspect` (read-only: size,
  uncommitted file count, merge state, head commit and last activity, used by
  the cleanup); typed Git error codes are preserved in `worktree_result`.
  A supervisor that advertises `supports_worktree_ensure_guard` accepts
  `ensure_guarded` for a room worktree: when the existing folder is a clean
  worktree on another local branch it asks the worktree guard under the
  worktree lock before changing anything and, if no active agent or command
  uses the folder and no other record owns it, switches the folder back to
  the room branch with a non-force checkout, keeping the branch it was on and
  its commits. Uncommitted, untracked or ignored work (other than aimebu
  runtime files), a changed or populated submodule or an embedded repository,
  a detached `HEAD`, an active or owned folder, or the room branch checked out
  elsewhere refuses and leaves the folder untouched; a failed or cancelled
  checkout reports the resulting state and makes no rollback promise. The
  server sends `ensure_guarded` only to a supervisor that advertised the
  capability; an older supervisor receives the existing `ensure` and its
  `branch_conflict` refusal stays in force. Agent own-worktree ensure remains
  the strict `ensure` on every supervisor.
  `base_commit`, when present and non-empty, is the room's recorded base
  commit: the merged test also counts a branch whose tree equals its tree (and
  the tree of any resolved base tip), checked before `git cherry`; a
  supervisor that predates the field ignores it and keeps the worktree. A
  supervisor that advertised `supports_worktree_scratch` also accepts
  `inspect_scratch` (read-only: `tracked_changes`,
  `untracked_paths`/`untracked_total`, `ignored_paths`/`ignored_total`,
  `scratch_truncated`, `paths_digest` and `state`, using `worktree_reclaimable`
  for ignored build dirs; each list is capped at 200 paths and the digest
  covers the shown paths and their lstat metadata) and `discard_scratch`
  (requires `worktree_category` `untracked`|`ignored` and `worktree_digest`):
  it deletes only the listed files of that category under the worktree lock,
  leaves the worktree and branch, and refuses tracked changes, a truncated
  list, a changed digest, a symlink or directory in a path, a nested
  repository, an active owner, or a worktree outside the same repository; it
  asks the guard frame before changing files. The server sends these two
  actions only to a supervisor that advertised `supports_worktree_scratch`; an
  older one gets `409 supervisor_update_needed`.
  A supervisor that also advertised `supports_worktree_orphans` accepts
  `orphans` (lists unowned worktree folders under the project's
  `.aimebu/worktrees/`), `reclaim` (removes ignored
  reclaimable build directories under `worktree_target`, which must be a Git
  worktree root or the answer is `not_worktree_root` and nothing changes,
  honoring `worktree_dry_run` and `worktree_reclaimable`) and `remove_orphan` (removes
  one folder with `worktree_force`); the server sends `reclaim` — and the
  closed-room `remove` that carries the reclaimable list — only to a supervisor
  that also advertised `supports_worktree_cleanup_guard`, the hello flag of the
  nested-repository safeguard, and refuses both to an older one, because a
  supervisor without the safeguard would delete a nested repository inside a
  build directory. A reclaim that stopped partway answers its `code` and its
  partial `details` in one frame: what was removed and what stayed (with a
  structured issue per kept candidate) travel beside the error, so the server
  records both. Those actions that change files send
  S←M `worktree_guard{v,req_id,room_id?,worktree_allowed_room?,worktree_target}` while holding the
  worktree lock and wait for M→S
  `worktree_guard_result{v,req_id,worktree_owned,worktree_in_use,code?,message?}`;
  the guard question carries the operation's room as `room_id` and the exempt
  room as `worktree_allowed_room`. A server that predates the field reads
  `room_id` as the allowed room — the same room as the exempt room for every
  operation today except the agent worktree sweep, whose operation's room is
  the worktree itself, so there the pre-field question exempts nothing —
  so a removal it cannot exempt is answered `worktree_owned` and stays kept.
  The server answers ownership and active-process state and the supervisor
  also checks its own live turns and command cwd. An owned or in-use target is
  refused before removal or an `ensure_guarded` switch. The supervisor announces `supports_worktree_guard` in `hello` and sends `worktree_guard` only to a server whose `hello_ack` carried it; a guarded mutation asked of a server that did not advertise the flag fails with an unsupported-ownership-check error and changes nothing, and a server that predates the flag still answers a legacy `worktree_guard` frame unconditionally.
- S→M `agent_log_read{v,req_id,agent_id,log_lines?,log_max_bytes?,log_stream?,log_turn_id?}`; M→S
  `agent_log_result{v,req_id,agent_id,details?,code?,message?}`. The server asks
  the machine that ran an agent for the end of one of that agent's two logs,
  only for a project's owner or an admin who asked (`GET
  /api/rooms/{room}/agents/{agent}/output`), and only when the hello advertised
  `supports_agent_logs`. `log_stream` names the log: absent or `stderr` is the
  agent's captured stderr, `conversation` is its conversation log. The server
  sends `conversation` only when the hello advertised
  `supports_agent_conversation_log`, because a supervisor that predates the
  field ignores it and would answer with stderr; for stderr it leaves the field
  out, so that frame is unchanged. `log_turn_id` asks for one exact turn of the
  conversation stream and is sent only to a supervisor that advertised
  `supports_agent_log_turn`; it never falls back to a tail read. The exact reader
  scans retained conversation files oldest-to-newest for that turn's
  `turn_start`, returns only records through its `turn_end` or before the next
  `turn_start`, and answers `turn_not_found` when no retained file has its
  start. `details` is `{text, bytes, files, truncated,
  updated_at, turn?}`: at most `log_lines` lines (default 200, never more than 2000)
  and `log_max_bytes` bytes (never more than 256 KiB), cut at a line start. A
  conversation is cut at the first line of a record, so it may hold more lines
  than `log_lines`; only when one record is longer than `log_max_bytes` does it
  begin with the line `... earlier part cut` and the end of that record. `turn`
  (a conversation only) is a proven attribution: on a tail it names the open
  turn whose `turn_start` precedes the page with no later `turn_end` before the
  cut, and is empty when the nearest boundary is a `turn_end` or no boundary is
  retained; an exact read returns the requested turn only when populated by the
  exact reader. The server treats an older supervisor's unprovable prefix
  `turn` as unknown. The server needs the
  turn of every record: the rooms a turn served are its own room, the room of
  each message it was given, and each room in `turn_room_read` (content a tool
  result or its context carried, which the log records too; for a turn with no
  such row that started before migration 129 ran, every room its agent was a
  member of when it started, private chats included, and a turn whose
  membership then is not recoverable cannot be placed); before it returns
  a conversation it replaces each turn
  that served a private chat by one line unless the reader is an active member
  of that chat (private chats require room membership, see the room rules
  above), each turn that served a restricted room unless the reader can read
  that room under the same room rules (project owner or operator, or a seat in
  it; being a global admin does not open it), and it does the same, for every
  reader, with a turn it cannot place
  in a room, which includes the records before the first `turn_start` of a page
  that carries no `turn`;
  `code` is `no_log` when nothing was captured for the agent in that stream,
  `turn_not_found` when an exact turn read has no retained `turn_start` for
  that turn, `invalid_stream` for a stream the supervisor does not keep, and
  `log_failed` when it could not be read. The frame names an agent id, never a path.
- S→M `agent_log_usage{v,req_id}`; M→S `agent_log_usage_result{v,req_id,
  details?,code?,message?}`. The server asks a remote machine how much
  agent output it keeps, for the Health disk report, only when the hello
  advertised `supports_agent_log_size`. `details` is `{bytes, agents}`: the
  bytes in the machine's `supervisor/agent-logs` and how many agents have
  output there; `code` is `no_log` when the machine keeps none. Only the size
  crosses the wire.
- S→M `command_run{v,req_id,job_id,agent_id,generation,launcher_id?,tool?,
  variant?,agent_is_lead?,agent_checkout_is_own_worktree?,checkout_path,cmd,cwd,timeout_seconds,log_path,
  command_env_names?[name]}`; M→S
  `command_started{v,req_id,job_id,agent_id,generation,result[ok|error],
  message?,log_path?,visible_log_path?,visible_cwd?}`. One long command
  outside a turn, started by the agent's own toolbox (`run_command`); the
  request carries `stall_seconds` (0 to disable the job's stall watchdog,
  otherwise 60 to 21600, default 900 — the server bounds it with a 400
  `invalid_request` and resolves the default, so a supervisor that gets none
  watches nothing); the room
  the completion note goes to (the turn's room, or the `room_id` the call
  names) must be one of the agent's project or a chat whose other agent members
  all belong to that project and whose people are members of it, or the
  instance owner — a chat with an agent of another project is refused
  (`403 forbidden`: the note carries this checkout's output tail, and one
  project's output never lands in another project's room), and so is any other
  room of another project; the server
  sends it only when the hello advertised `supports_commands`. It sends it to
  the instance the job names (`journal_id`, chosen once when the job is
  created), not to whichever instance is active at the moment of sending, and a
  `command_started` from any other instance is refused; when the named instance
  is no longer connected the start fails cleanly (`409 command_refused`) and
  the job is `failed`, never `running` on the wrong instance. The
  supervisor runs it in its own process group in the agent's checkout (`cwd` may be relative to the checkout or absolute in the agent's visible checkout view; after resolving symlinks, it must stay inside the checkout), captures stdout and stderr into the
  job's log (redacted, capped, in `<checkout>/.aimebu/commands/`), and records
  `command_start` before anything else may claim it. The wrapper writes its
  exit code beside the log before it exits. A containerized launcher (or,
  without `launcher_id`, a `docker` `variant`: that `tool`'s Docker harness)
  runs it in the agent's container through harness-docker's command mode and
  needs the `run_command` feature (`HARNESS_DOCKER_PRINT_FEATURES=1`); one
  without it is refused with the update to make (harness-docker), and never
  falls back to the host, nor does an unknown `launcher_id`. A command that
  belongs in a container (a `docker` `variant`, or a `launcher_id` the hello
  reports containerized or does not report) is sent only when the hello also
  advertised `supports_container_commands`: an older supervisor ignores
  `tool`/`variant` and would run it on the host, so the server refuses it
  instead (`409 command_refused`, naming the update). A Docker start may be
  answered after later frames. The command gets none of the agent's keys. Every command job also carries `AIMEBU_RUN_COMMAND=1` (native jobs in their allowlisted environment, Docker jobs through the forwarded environment), so `scripts/test-lock.sh` can tell a `run_command` job from a command run inline in an agent turn; the variable carries no key.   `agent_is_lead` says the calling agent's role holds
  `cap_is_lead` (the same source `deliver` names it from): the supervisor exempts such a job from the main-checkout git guard like a
  lead's turn (its release-gate job may move worktrees in the main checkout); a frame without it, or from an older server, stays
  guarded. `agent_checkout_is_own_worktree` says the calling agent's checkout is its own agent-worktree folder (a live
  `agent_worktree` row whose path is the checkout, the same source `deliver` names it from): the supervisor names the fact
  to the git guard as an environment variable like a turn's delivery does, and keeps it a tri-state there too. A frame
  without the field falls back to what the agent's last admitted delivery on that supervisor said (the delivery's own field,
  present or absent); a delivery from an older server, or an agent with neither a frame nor a delivery, leaves the variable
  unset — the guard's permissive fallback, the state an older supervisor always ran its jobs in. `command_env_names` are the names of the agent's project's
  "Environment passed to commands" setting (the project settings, edited by the owner or an operator only): the supervisor adds those
  variables of its own environment to a native command's, on top of the basic allowlist and the machine-wide `AIMEBU_COMMAND_ENV_PASS`
  (project names first, then the pass variable), and refuses a name that says it holds a secret with the same warning either list gets.
  The server sends the field only when the hello advertised `supports_command_env_names`, and a Docker job ignores it: a container
  command's environment comes from the container and harness-docker's forward list, not from this setting. A supervisor that never
  advertised the flag is never sent the field and keeps the Go toolchain names (`GOPATH`, `GOCACHE`, `GOMODCACHE`, `GOFLAGS`,
  `GOTOOLCHAIN`, `GOPROXY`, `GOPRIVATE`, `GONOSUMDB`, `GONOPROXY`) its own build carries in the basic allowlist; migration 179 seeded
  them into every project that predates the setting, and a new project starts with an empty list.
- M→S `command_ended{v, job_id, agent_id, generation, command_exit:{exit_code?,
  timed_out?, killed?, unconfirmed?, lost?, refused?, reason?, started_at, ended_at,
  log_bytes, tail_truncated?, tail?}}`; S→M `ack{v, job_id, level=command_exit}` after the
  end commits. The end is replayed until it is acknowledged, like a turn's
  process exit. `tail` is the last lines of the job's output, redacted before
  it is sent; it is what the wake note shows. `unconfirmed` (a kill in a
  container the launcher did not confirm) makes the job
  `cancelled_unconfirmed`, whatever the reason for the kill; `refused` (the
  Docker launcher refused the command before it ran: an image from before
  command runs) makes it `failed` with that message and no exit code.
  `reason: supervisor_replaced` (with `killed` and `exit_code` -1) says the
  supervisor ended the command on its exit while being replaced: the job is
  `cancelled` with the error `supervisor_replaced: …` and the agent is woken;
  a server that does not know the reason reads the end as a kill.
  `reason: lost_in_swap` (with `lost` and `exit_code` -1) says a supervisor
  that adopted the command found its process gone without an exit marker: the
  job is `lost` with the error `lost_in_swap: …` and the agent is woken.
- M→S `command_stalled{v, job_id, agent_id, generation, command_stall:{
  job_id, agent_id, generation, stalled_seconds, tail?}}` — one report of a
  still-running job whose output has not grown for its `stall_seconds` (see
  `command_run` above; docs/supervisor.md, "The stall note"). It changes no job
  state and is never acknowledged: the job's end still arrives as
  `command_ended`, an ack level an older supervisor does not know would end its
  connection, and the supervisor's own once-per-episode rule bounds the
  reports. The server posts the wake note (reason `command_stalled`) for each
  report of a job it still holds as `queued` or `running`, redacting the tail
  again, and records nothing for a job that has already ended. A supervisor
  sends the frame only when the `command_run` that started the job carried a
  `stall_seconds` above 0 (an older server never does), so a server that does
  not know the frame never receives one.
- M→S `tool_stalled{v, agent_id, generation, turn_id, tool_stall:{
  agent_id, generation, turn_id, tool?, command?, stalled_seconds}}` — one
  report of a turn whose tool call has stayed open with no adapter events for
  the hung-tool watchdog's threshold (15 minutes; docs/supervisor.md, "The
  hung-tool report"). It changes no turn state and is never acknowledged: the
  turn keeps running and its own limits still bound it, an ack level an older
  server does not know would end the supervisor's connection, and the
  supervisor's own once-per-episode rule bounds the reports. `tool` and
  `command` are truncated and redacted before they are sent, and are empty
  when the harness announces no tool (the watchdog then watched a tool
  process). The server posts the notice (reason `tool_stalled`) to the manager
  resolved as for the idle-worker notice (the fresh assigner of that turn, else
  its durable owner, else an active lead) for each report of a turn it still
  holds as `pending` or `running`, and records nothing for a turn that has
  already ended. The frame is applied in the agent's own inbound queue, and a
  rejected or failed frame is never answered with an `error` frame.
- M→S `background_job_ended{v, agent_id, generation}` — the agent's live
  (warm) harness process answered, between turns, a query it ran on its own
  because a background job the agent had started ended (Claude Code's
  `task-notification` result). That answer belongs to no turn, so the server
  queues the system note "a background job of yours ended; check and report"
  for the agent (§6). Accepted only from the machine that runs the agent; a
  stale generation is ignored. Not acknowledged: best effort, the answer is
  also journaled with the agent's next turn.
- S→M `command_cancel{v,req_id,job_id}`; M→S `command_cancel_result{v,req_id,
  job_id,result[ok|not_running|error],message?}` — SIGTERM to the process group, SIGKILL
  after a grace; for a command in a container the SIGTERM goes to the Docker
  launcher alone (it ends the command in the container), and the group gets
  the SIGKILL after the grace. The end still arrives as `command_ended`. The
  supervisor holds a job until its end frame was written (the end is journaled
  first, the frame sent second, the job released third), so a cancel that
  arrives while the job is ending is answered `ok`: the process was already
  reaped, nothing is signalled, and the server — the `command_ended` the
  supervisor sent before the cancel answer has been applied by then — finds
  the job already terminal and returns the live row to the caller (a keyed
  retry that finds the job terminal returns that live row too, since the
  terminal check precedes the request key). A cancelled job that really
  finished posts no cancel notice: its end's completion note is the record.
  `not_running` says the supervisor runs no such command: its end will never
  be reported, so the server closes the job as `lost` (exit unknown,
  inferred), wakes the agent, frees its slot and posts no cancel notice. A
  `command_ended` that arrives for a job closed as an inferred `lost`
  replaces the inference with the real outcome, rewrites the completion note
  in place and wakes nobody again; one that arrives for a machine-reported
  `lost` is acknowledged without error, changes nothing and does not wake the
  agent again. A supervisor that predates `not_running` answers `error`, and
  the server then keeps the job as it is (409 `command_cancel_failed`).
- S→M `command_log_read{v,req_id,log_path,log_max_bytes?}`; M→S
  `command_log_result{v,req_id,log_path,log?,log_truncated?,result,
  message?}` — a bounded tail of one job's log (default 64 KiB, never more
  than 1 MiB), cut at a line start and redacted.
- M→S `command_report{v,command_open?[{job_id,agent_id,generation,pid,
  pid_start?,log_path,started_at}],command_exits?[{job_id,agent_id,
  generation}]}` — every 60 s, sent only when the hello advertised
  `supports_command_report`; a frame from a supervisor that did not is ignored.
  It lists the commands the supervisor runs and the ids of the ends it still
  owes (not yet acknowledged). The server keeps the latest report per
  connection. Every 10 s it closes as `lost` (exit unknown; the agent is woken
  and its slot freed) each job of that supervisor instance it holds as
  `running` that was created more than two minutes before the report arrived
  and is not in the report, when the report is at most three minutes old. A
  report speaks only for the jobs of the instance (journal) that sent it: a job
  of another instance of the machine, or one no instance owns, is left alone.
  A supervisor that never sends the report is never swept, and a
  `command_ended` arriving later for a job closed this way is acknowledged and
  changes nothing.
- M⇄S `ping/pong` every 15 s → `machine.last_seen`; offline after 60 s.
- S→M `spawn{v, req_id, agent_id, generation, desired_rev,
  agent:{id, tool, variant, launcher_id?, model, provider}, agent_key,
  checkout_path}` —
  authorised for this machine; the new agent channel is bound here.
  `req_id` is stable as `agent_id/generation` and is reused until a matching
  `spawn_result` confirms the request. The raw `agent_key` is held only in
  server memory for retries. After a server restart, a new key is issued;
  only its verifier is stored durably. The supervisor never writes the raw
  key to its journal or logs. A stored `checkout_path` may reach the
  supervisor through symlinks: the supervisor resolves it on its own machine
  (`filepath.EvalSymlinks`) and uses the resolved path for every check and
  translation that follows — the launcher's visible roots and path maps, the
  Docker preflight, the guard's checkout, the command and worktree checks. A
  folder that does not exist is still refused with the
  `checkout folder does not exist on this machine: ` message, and a path whose
  resolved target lies outside the launcher's visible roots is still refused; a
  spelling that resolves inside them starts and translates exactly as its
  resolved path would.

- Inbound dispatch and ordering: the server reads the machine WebSocket in
  arrival order and dispatches each frame to one of four classes. `ping`,
  `pong`, and the result frames that answer a server request
  (`detect_result`, `path_result`, `directory_list_result`,
  `session_scan_result`, `worktree_result`, `agent_log_result`,
  `agent_log_usage_result`, `retire_warm_result`, `command_log_result`,
  `turn_interrupt_result`, `attachment_save_result`,
  `attachment_put_result`, `answer_submit_result`) are delivered in the reader when read.
  `warm_claim` and `keep_alive_scope` form one bounded, ordered control queue,
  applied one at a time in arrival order. `command_report`, `command_started`,
  `command_ended`, `command_stalled`, `command_cancel_result`,
  `harness_status`, `harness_result`,
  `launcher_status`, `launcher_result`, `disk_watch`, `worktree_guard` and
  `warm_state` form one bounded, ordered machine queue, applied one at a time
  in arrival order; `command_started` is applied before its waiter receives
  the result; `harness_result` applies its connection snapshot before waking
  its waiter, and `launcher_result` applies its connection snapshot before
  waking its waiter only for a `LauncherSet` result (`LauncherValidate` wakes
  its waiter without mutating the snapshot), so results stay ordered with
  `harness_status` and `launcher_status`. Agent-scoped frames (`spawn_result`,
  `ack`, `activity`, `usage`, `compaction`, `native_session_started`, `answer`,
  `process`, `warm_process_ended`, `background_job_ended`, `tool_stalled`,
  `keep_alive`, whose
  agent is carried in `keep_alive.agent_id`) form one bounded FIFO per agent,
  applied one at a time in arrival order. Any other type takes the existing
  authorisation and unknown-agent-frame error path on the agent lane named by
  its `agent_id`, or on the machine lane when it names none; it is never
  silently ignored.

  For frames already read and admitted to a lane, the classes may be applied
  concurrently: a frame admitted to the control lane is not queued behind
  machine or agent frames, and another agent's admitted frame does not queue
  behind this agent's handler; the shared durable store or outbound writer can
  still delay any acknowledgement. When a lane, a class budget or the
  connection budget is full, the reader has already read the trigger frame,
  holds that one unadmitted frame in memory and reads no further frames; only
  frames not yet read (including later control frames) remain in the socket
  until the reader resumes and admits the trigger frame, and admission budgets
  reserve capacity for control and machine frames separately from the agent
  class. Later frames in another lane can be applied and answered while an
  earlier control save is still waiting for the shared durable store or the
  outbound writer; no wall-clock latency is promised across lanes.

  A reader paused for backpressure does not end the connection through
  either side's heartbeat or a read deadline: the machine socket has no read
  deadline, the server suspends its last-seen age check while the reader is
  paused and measures liveness from the resumed read, and the supervisor has
  no pong deadline. A supervisor write that fails or times out can still
  disconnect and reconnect.

  A `warm_claim` is acknowledged only after its count is saved (or, for the
  same connection and a nonzero `WarmSeq`, when a newer sequence is already
  saved); a `keep_alive_scope` `on` applies its scope only when its warm
  count is saved or already superseded on that connection; and a `warm_state`
  whose nonzero `Seq` is not newer than the highest saved for that connection
  is ignored in full (count, stored snapshot, warm-working notification and
  retiring drop). A zero sequence keeps the earlier unsequenced behaviour,
  and a replacement connection starts its sequence watermark at zero even
  when the stored snapshot was inherited.

  A successful answer receipt is enqueued after its answer commits, when the
  connection is still available, and before that agent's next queued frame is
  taken; a conflict receipt from the same lane is enqueued before that lane
  takes its next frame too. If the connection is gone no receipt is enqueued
  and the journal replays the answer. The connection's single outbound writer
  preserves enqueue order, so responses can be delayed by a slow writer but
  are not reordered.

### 4.2 Agent channel frames (bound to agent_id + generation)
- M→S `spawn_result{v, req_id, agent_id, generation, result:"ok"|"error",
  message?}`
  A supervisor's refusal because its checkout folder does not exist on the
  machine (result "error" whose message starts `checkout folder does not exist
  on this machine: `) is stored as the path-free terminal failure reason
  `worktree_gone` (never the folder path); the server logs it locally and
  answers no error frame. A supervisor's refusal because the agent's previous
  process is not confirmed ended (result "error" with that message) is also
  terminal for the generation; the server records it and logs it, and answers
  no error frame — each refusal is the supervisor's outcome, not a server
  error. Any other error spawn_result is recorded and reported as a server
  error. Agent cards expose the newest failed spawn of the current generation
  as `spawn_refusal`: `worktree_gone`, `previous_process_unconfirmed`, or
  `spawn_refused` for any other stored reason; the class never echoes a path.
- S→M `control{v, agent_id, generation, desired_state, desired_rev}` — acked
  by `ack{level:"control", ref:"<desired_rev>"}` so the server knows the
  newest rev is applied. A stop ack waits until any running process exits.
  A supervisor advertises `supports_stop_replay=true` in `hello` when it can
  apply a stop control at the same revision as the desired snapshot. On
  reconnect, after `hello_ack`, the server sends
  one stop control for each agent with `desired=stopped` whose stop is not
  confirmed by `agent_control_applied` at that revision, or whose observed
  state is not stopped. The snapshot alone does not confirm application or
  start the control frame's kill fallback. A stopped agent on a machine that
  can reconnect keeps its project from deletion until the stop is applied.
  Older supervisors receive the stop replay too, with the stopped revision
  one behind in the snapshot so their equal-revision filter accepts the
  control and starts its kill fallback. An older supervisor's replay ack is
  not proof of application. An older supervisor acks a control when it sees it,
  not when the process has exited, and sends no later ack, so its ordinary
  live-control ack counts only if the agent is already observed stopped at that
  moment (an agent with no running turn is). The ack for a stop that interrupts
  a running turn arrives while the agent is still interrupting and is dropped:
  that stop stays pending, and deleting the project stays refused (409) until
  the supervisor is upgraded or the machine is revoked. The same holds for a
  stop missed while the machine was offline.
- S→M `deliver{v, agent_id, generation, turn_id, mode, parent_turn_id?,
  notes[{note_id, room_id, from, message_id, no?, body, reply_to?, thread_root?,
  attachments[{id,name?,mime,size,sha256}], why?, fyi?, in_reply_to?:{no, from,
  body, yours?}, conversation?:{no, from, body, yours?}}], attachment_bearer?,
  context{role_body, rooms[{room_id, title, kind}],
  you_are:{id,name,role,harness,model},
  team_roster:[{id,name,role,observed,harness?,model?}],
  team_roster_more?:string, referenced_messages?:[{no, available, room_id?, room?, project?, from?, body?, created_at?}],
  quiet_hours?:{active, schedule, until, core_limit},
  knowledge?:{project_memory_enabled, project_memory[], user_profiles[],
  agent_shared_notes[], task_notes[]},
  control_changes?, recovery_evidence?, correction_error?}, desired_rev,
  project_slug?, allowed_tools?, agent:{id, tool, variant, model, provider},
  native_session?, native_session_started?, native_session_cwd?,
  import_legacy_session?}` — rooms in context list every current open agent room membership, including restricted rooms, with its title and kind; they are information, not grants. Closed rooms are omitted. In a flow with a dispatcher, the leader's role body names each live routing room's title and ID (one line per open routing room). `quiet_hours` is present only when a
  saved row of the agent's machine is active at the dispatch instant:
  `{active:true, schedule, until, core_limit}`, evaluated from the machine's
  SAVED rows by the same rules `scripts/test-lock.sh` applies (a window
  belongs to the day it starts, the lowest active core limit wins, an empty
  day list disables the row); an explicit quiet-hours variable in the
  supervisor's own environment takes precedence in what the lock enforces,
  so a field may disagree with it until the override is removed (disclosed
  on the machine row); `schedule` is
  the row in the 24-hour display form, `until` the window's end as RFC 3339
  in the machine's zone (resolved to the first valid instant at or after the
  end minute on a spring gap, and to the first occurrence on a fall overlap). For pi agents on gemma models `knowledge` is trimmed to a
  shared 2048-byte budget of record bodies; later records are dropped. The
  `team_roster` lists every non-revoked agent of the recipient's project with
  `desired=active` who belongs to an open room the recipient is a member of,
  once per agent, with `id`, `name`,
  `role` and `observed`. The recipient, leads, and agents involved in delivered
  notes also have `harness` and `model`; other entries are compact. The roster
  is a dispatch-time snapshot. Full entries are capped at 20. Compact entries
  are capped separately at 200; `team_roster_more` counts what was left out.
  The recipient and leads come first, then agents involved in delivered notes,
  then everyone else by observed state: idle, in_turn, then other states.
  `spawn_agent` through the agent tool refuses with 409 `idle_agent_exists`
  when an agent with `desired=active`, `observed=idle`, the same `role_key`,
  and membership in the target room already exists. The error names that
  agent's slug and id. A non-empty `reason` permits an intentional duplicate.
  The person's spawn route is unaffected.
  The
  attachment bearer is used only by Pi Docker, never journaled, and authorizes
  reads only for a delivered file in a live turn while the agent remains a
  member of its room; MCP agents use `attachment_get` with the same checks.
  `attachment_get` returns an image or text up to 64 KB inline; any other
  file up to 10 MB, or any file with `save:true`, is saved into the agent's
  workspace and the result carries `{saved:true, path, mime, size}` with the
  path the agent sees (the stdio bridge writes it itself; over the HTTP MCP
  endpoint the server asks the supervisor with `attachment_save`).
  `attachment_put{room_id,path}` stages one nonempty file for a room the calling agent is a member of. `path` is absolute or relative to the agent's checkout or worktree root, and is read in the agent's own filesystem view (inside its container for a Docker agent). After symlinks are resolved it must lie inside that agent's own checkout or worktree; any other path is rejected. The same 10 MB limit and content checks as a person's upload apply. The returned attachment ID may be used only in that agent's final-answer `attachments` for the same room; a staged file that is never sent expires like a person's unsent upload. The stdio bridge reads local files; the HTTP toolbox asks the agent's supervisor to read them through a turn-scoped machine frame.
  `native_session_cwd` rides a started resume whose session recorded the directory it was started in (see **session**); the supervisor compares it with the turn's checkout and may start the harness fresh (docs/adapter.md, OpenCode native adapter). Every adapter records it; only the OpenCode adapter acts on it today — the others ignore it. `native_session_recreated` rides the recreated turn's own `native_session_started` report: the OpenCode adapter sets it on the fresh session's first event when it started fresh because the stored session directory was lost, the supervisor copies it onto the frame and its journal replay, and the server records the fresh handle and directory in place of the lost ones when the turn's dispatch recorded the handle that is still stored (see **session**); any other differing handle is still `conflict`.
- S→M `attachment_save{v, req_id, agent_id, generation?, turn_id, attachment_id}`; M→S
  `attachment_save_result{v, req_id, agent_id, turn_id, attachment_id,
  details?:{path, mime, size}, code?, message?}`. Sent only when the hello
  advertised `supports_attachment_save`, when `attachment_get` runs in the
  server (the HTTP MCP endpoint: Docker variants, native Pi, OpenCode and
  Vibe) and the file must become a file in the agent's workspace. The server
  first applies the download's rule (a note delivered in the caller's live
  turn, room membership still held), refuses a turn whose generation is not
  the agent's current one, and names that turn and generation. `generation`
  is the turn's dispatched generation, carried with `omitempty`; a generation
  of 0 is unchecked, so an older server that sends none and an older
  supervisor that ignores the field keep working. The supervisor saves only
  for the agent's active ordinary turn with that id whose admitted generation
  matches the frame's when the frame names a nonzero one (otherwise
  `code:"turn_not_running"`), fetches the bytes from
  `/api/agent/attachments/{id}` with the agent's own key (so the same rule
  applies again), and writes `<checkout>/.aimebu/attachments/<id>/<name>`:
  name reduced to one safe file name, the checkout's owner and its read access
  for group and others (never more; `.aimebu/` gains only its search bits),
  no linked folder on the way,
  an atomic write, at most 10 MB. `details.path` is the path as the agent sees
  it: the host path mapped through the agent's launcher path map, as its
  checkout is. Other codes: `no_workspace`, `no_key`, `fetch_failed`,
  `save_failed`; `message` says why. Nothing is extracted or run.
- S→M `attachment_put{v,req_id,agent_id,turn_id,room_id,attachment_path}`;
  M→S `attachment_put_result{v,req_id,agent_id,turn_id,room_id,details?,code?,message?}`.
  The supervisor accepts only its active ordinary turn for that agent,
  translates a Docker path through the launcher's checkout mapping, and
  reads it confined to the checkout. It sends the bytes to the server's
  agent upload route with that agent's key; `details` is the staged attachment.
- S→M `turn_interrupt{v, req_id, agent_id, generation, turn_id, reason}`;
  M→S `turn_interrupt_result{v, req_id, agent_id, generation, turn_id,
  result[ok|not_running|unsupported_mode]}`. It cuts one running turn without
  stopping its agent: no desired state, revision or generation changes, and
  the agent's next delivery is admitted as usual. Sent only when the hello
  advertised `supports_turn_interrupt`. `ok`: the turn's process was told to
  end (a repeat for the same turn is `ok` and signals nothing again; a turn
  the agent's stop is already ending is `ok` and stays a stop; so is one that arrives while the supervisor shuts down).
  `not_running`: the supervisor runs no such turn for that agent and
  generation (it ended, or never started there). `unsupported_mode`: the turn
  is not an ordinary one (a correction or a diagnostic), and is left alone.
  The process is cancelled like a stopped turn's, and killed after 30 s; a
  process in a container whose launcher confirms the end of its session is
  told to terminate instead and given 8 s before it is killed. The turn's end
  arrives as its `process` frame with `interrupted:true`,
  `cancel_intent:false` and the reason `the turn was interrupted on request`
  as `error_event`. An answer that was in before the process ended wins: the
  exit is terminal and not interrupted (a container turn's slot is still held
  as below when the supervisor ended its wrapper and the end is unconfirmed). A stop of the agent that follows the
  frame wins too: the exit is the stop's cancel. When the process ran in a
  container and its end there is not confirmed (the terminate ran out, the
  launcher confirms no end, or the wrapper was killed), the supervisor holds
  the agent's admission slot: it reports the turn's exit, and admits another
  turn, only after the 150 s quarantine an unconfirmed keep-alive ping gets,
  or at once when the agent is stopped or the supervisor shuts down. `reason`
  is a few words for the supervisor's log. What becomes of the turn's notes is
  the server's decision, recorded before the frame is sent (§3.4).
- M→S `ack{v, agent_id, generation, ref, level[persisted|accepted], conversation_start?[written|failed|unavailable]}` —
  on `accepted`, `conversation_start` reports whether the turn's conversation
  `turn_start` was written (`written`), the log opened but the write failed
  (`failed`, the turn still runs), or logging was unavailable or the log could
  not be opened (`unavailable`); omitted means unknown, as for an older
  supervisor. The server stores it in `turn_ack_accepted` and carries a prior
  valid status forward on a replayed accepted ack without the field.
- M→S `activity{…, turn_id, source_event_id, kind, summary, tools?}`,
  `tools` being the finished and started native tool events of the activity frame (each entry is a start or a finish by `id`; the server derives a turn's running-tool count from starts minus finishes, clears it when the turn ends, and stores no tool names or arguments),
  `usage{…, source_event_id, tokens_in?, tokens_out?, tokens_cache_read?,
  tokens_cache_write?, context_used?, context_window?, compaction_threshold?, cost_est?,
  cost_source?, cost_cumulative?, tokens_cumulative?, model?, partial?,
  background?}`,
  `compaction{…,
  pre_tokens, post_tokens}`. `cost_source=estimated` marks a price-list cost;
  an omitted source means the harness reported it. `tokens_cumulative` says
  the token figures are the harness session's running totals, which the store
  subtracts the session's previous totals from. `background` marks the spend
  of a result that is not the turn's answer (the Claude CLI's own query about
  a background task, which can come before the CLI reads the turn's input, or
  the partial spend of a turn that ended before the CLI read its input): it is
  recorded like any usage but does not confirm the turn's context delivery.
  `compaction_threshold?` is the context size the harness auto-compacts at, read
  read-only from the harness's own configuration for the turn (Claude Code's
  per-model `/autocompact` window — `settings.json`'s `modelSettings.<model>.autoCompactWindow`,
  else its top-level `autoCompactWindow`, else the served window cache in `.claude.json`;
  Codex's `config.toml` `model_auto_compact_token_limit`, native turns only). A turn
  whose container's configuration the host cannot name reports no threshold: a Docker
  Claude turn's config dir has no host path map, and a Docker Codex turn ignores the
  person's config (`--ignore-user-config`). An omitted value names no threshold — Claude
  Code's own in-process default (which a default-only install compacts at) is never
  persisted, and no stream-json event reports it (the init, result and compaction
  events carry none) — so the card falls back to the threshold learned from the most
  recent automatic compaction of the same harness and model by any agent in the
  project, then to the model window labelled "compaction point not known yet".
- M→S `answer{v, agent_id, generation, turn_id, answer_rev, digest,
  candidate}`. `candidate` is the raw final-answer string, including malformed
  output or an empty string. The digest covers its exact UTF-8 bytes. The
  server parses it into items during validation; items are not a wire field.
  Machine frames are capped at 4 MiB and final answers at 2 MiB. The
  supervisor sends `answer_too_large:true` with the original digest and no
  candidate when either limit would be exceeded, so the server records a
  receipt with an `answer too large` error instead of dropping the socket.
  `answer_tool:true|false` says whether that turn was offered the
  `submit_answer` tool (§4.4): the supervisor sends what its adapter decided
  for the turn — the same mode-and-probed-version test that marked the turn's
  bus endpoint with `answer_tool=1` — and journals the fact with the answer,
  so a replay after a reconnect sends it too. The server keeps the fact on
  the turn (`turn.answer_tool`, migration 145) and the held-reply repair note
  follows it. An `answer` without the field is one an older supervisor sent:
  the server then judges the note by the machine's last probed harness
  version. Machine frames decode with plain JSON unmarshalling on both sides,
  so a server that does not know the field ignores it and keeps working.
- S→M `answer_submit{v, req_id, agent_id, generation, turn_id, digest, candidate}`;
  M→S `answer_submit_result{v, req_id, agent_id, turn_id,
  result[committed|held|correction_requested|superseded|conflict|not_running|error],
  digest, message?}`. The answer-tool endpoint behind the `submit_answer` tool
  of a turn's HTTP MCP connection sends this frame only for a running turn of
  the calling agent that is the agent's one open running turn and is owned by
  the supervisor connection it is routed on — the owner is rechecked after
  the connection is located, and a turn whose owner changed in between
  answers 503 with `Retry-After: 1` (the same candidate replays idempotently,
  so the call retries). The server journals nothing itself:
  the supervisor treats the candidate exactly like a final answer seen on
  stdout — it journals it under the turn's answer revision (0 normal, 1
  correction), ends the turn's idle watchdog and arms the answer-stop grace,
  and sends the ordinary `answer` frame; a final answer the harness still
  writes on stdout after an accepted submit is a replay of the recorded
  candidate: it is dropped without a journal write and sends no second
  `answer` frame, even when its bytes differ (a differing replay is only
  logged, with both digests), and the result goes out only after the
  server's `receipt` for that revision arrives, and the server answers the
  tool call only after verifying that result against that receipt (same
  digest, same result). The first durable candidate wins: a second,
  different candidate for the revision is `conflict` (the harness sees a
  failed tool result), while the same candidate replays idempotently and
  sends the answer again. `not_running`: the supervisor runs no such active turn
  for that agent, or the frame's generation is not the generation the turn
  was admitted for — a turn whose agent was switched or restarted since its
  dispatch is refused the same way, never answered. `error`: the candidate could not be
  journaled, its answer frame could not be sent (it stays durable, so a
  reconnect replays it), or the receipt never arrived within the result
  bound. A supervisor that did not declare `supports_answer_submit` is never
  sent the frame: the endpoint answers `{"routed":false}` and the tool
  succeeds at once, with the answer travelling on stdout.
- M→S `process{v, agent_id, generation, turn_id,
  exit:{exit_code, terminal_event, cancel_intent, stderr_tail?, error_event?,
  session_recreated?, limit_stall?, interrupted?, resource_exhausted?,
  resource_never_started?, work_tree?}}`. `work_tree` rides a `limit_stall`
  exit: the supervisor's description of the turn's checkout at the kill
  (`tip <git log -1 --oneline>, tree clean` or `, N dirty files`; absent when
  the folder is not a git checkout or git did not answer within 5 s). The
  server puts it in the automatic continuation's note and in the
  `turn_limit_continuation` event's payload (`work_tree`). For a `limit_stall` exit, a recognized idle or wall-clock deadline in `error_event` supplies the limit and duration shown in the continuation note and room system event (`limit_message`). The continuation note and room system event also name the stopped turn's id and kind (`normal` or `scheduled`, from the turn's notes and internal scheduled-note wake reason) and a short summary of the source note or message it was answering; a stopped keep-alive (empty-answer) turn produces no note and no continuation. Unrecognized evidence, including an older supervisor's exit without a deadline descriptor, keeps the preceding generic wording. `interrupted` marks a turn whose process was
  cut off without an answer and without the agent being stopped: by itself (a
  signal, a restarted session, a stopped container), by the owner's restart of
  the local supervisor, or by a `turn_interrupt` frame.
  `resource_exhausted` is true only when aimebu-supervisor identifies resource
  exhaustion from the harness's own launch or exit error; tool output is
  excluded.   `resource_never_started` is true only together with
  `resource_exhausted`, when the harness process could not be launched (the
  exec or spawn failed), so no harness code ran. Both fields are optional
  booleans. An older supervisor omits them, and aimebu-server follows the
  existing failure and recovery path. `session_recreated` says the harness
  continued with a new native session after losing the one it was asked to
  resume; the server reads it for the native-session reset and its
  `native_session_reset` room notice, also for a turn that was killed or
  stalled after starting fresh. Before the interrupted and resource
  fields, the server also reads the exit's own text (`error_event`,
  `stderr_tail`) for a full disk: a match marks the `turn_process_exit` event
  with `disk_full=1`, and no automatic continuation is created. The turn's
  result text (`result_text`, from the summary) never counts, so an agent that
  only talked about a full disk is not classified as one.
- S→M `ack{v, turn_id, level=process}` after the process update commits;
  the supervisor marks that exit acknowledged and stops replaying it.
- Frames whose agent is revoked, not bound to this machine, or of a stale
  generation are rejected for control/state; a stale-generation `answer`
  whose turn is journaled goes through reconciliation (§5).

### 4.3 Answer receipt
S→M `receipt{v, turn_id, answer_rev, digest, result[committed|held|
correction_requested|superseded|conflict], details}` — written durably before sending;
re-sent on hello. `details` carries `held_reason`, `error`, `message_ids`, and
`warnings`: advisory strings such as `message 1: 'worker:' prefix detected ...`, one
per message that opens with an IRC-style `name:` prefix or an inline
`a, b —` / `a and b:` form naming known room members, which addresses nobody
(use `@name`). Warnings never change the result. The supervisor may
delete its journaled answer only after
a **terminal** receipt (`committed`, `held`, or `superseded`, whose content the
server has durably retained). Revision 0 moves from nonterminal
`correction_requested` to terminal `superseded` when its correction turn
settles. `correction_requested` and `conflict` never permit cleanup.
`no_action_mode` is taken from the matching machine capability report at
turn admission and fixed in `turn.policy_json`; missing or ambiguous reports
leave it false.

### 4.4 Agent I/O (one canonical schema)
Final answer (from the adapter's final-answer event; native schema flag on
CC/Codex, prompt-only on pi):
`{"messages":[{"room":"…","body":"…","reply_to":"msg_…?",
"attachments":["att_…"]?,"ask":{"kind":"question|approval",
"text":"…","options":["…"]?,"free_text":bool}?,
"needs_attention":bool?,"proposed_answers":["…"]?,
"open_questions":[{"question":"…","description":"…"?,"options":["…"]}]?,
"handoff":bool?,"outcome":"done|partial|failed"?,
"visual_plan":[{"id":"…"?,"type":"…","title":"…"?,"data":{},
"order":0?}]?,"appendix_pages":[{"title":"…"?,"body":"…"}]?,
"expects_replies":["agt_…"]?}],
"reconciliation":{"status":"clean|uncertain","findings":["…"]}?}`
- A message may use `proposed_answers` or `open_questions`, but not both.
  The optional decorations never hold the reply: one that breaks its rule is
  dropped, the message is posted without it, and the receipt carries a warning
  naming the field and the rule. They are `proposed_answers` (2 to 4 entries,
  each non-empty and at most 500 characters), `open_questions` (at most 10
  questions, each with text, a description of at most 1000 characters and 2 to
  8 options), both set together (`proposed_answers` is dropped, `open_questions`
  kept), `visual_plan` (a block of an unknown type, with data that does not fit
  its type, a title over 160 characters or a size over its bound is dropped on
  its own, and more than 80 blocks drop the whole field), and `appendix_pages`
  (a page that is not an object with a body, with a title over 160 characters
  or a body over 32000 bytes is dropped on its own; more than 10 pages, or
  bodies over 128000 bytes together, drop the whole field). Faults in the core
  still hold the reply: room, body, handoff without an outcome, an invalid
  `outcome`, a bad `ask` kind or text, an unknown field in `ask`, a wrong JSON
  shape, an attachment, a mention of an absent agent, and so on.
  An `ask` implies attention: `needs_attention`, `proposed_answers` and
  `open_questions` sent with it are dropped, with a receipt warning, instead of
  invalidating the reply.
- One concept, the reply: a message that answers a delivered note sets
  `reply_to` to it (its `no` or message ID) and so joins that message's
  conversation; `thread_root` is derived, not part of the answer (one still
  sent is ignored). `fyi: true` marks a note that was not addressed to the agent (an
  agent's broadcast, §6). Each note says why it reached the agent (`why`: "a reply to your
  message #N", "you are mentioned", "a person's message to the room", "a
  person's reply in a conversation you started"…), and carries the message it
  replies to (`in_reply_to`) and the first message of its conversation when
  that is another one (`conversation`): number, author, a 500-character
  excerpt, and `yours:true` when the agent wrote it, so a reply is never an
  opaque ID.
- A reply wakes the author of the message it answers (agents behind the reply
  hop guard). A person's reply anywhere in a conversation also wakes the agent
  that started it, when that is not the author replied to (wake reason
  `conversation`); an agent's reply never widens this way.
- Default `reply_to` (server-side, conservative): when a normal turn was woken
  by exactly one note, written in the turn's room by a person (or by an agent,
  when the answer is a `handoff`), and the answer holds exactly one message to
  that room with no `reply_to` and no `ask`, the server sets `reply_to` to that
  note's message and records a `reply_defaulted` event (`message_id`,
  `reply_to`) on the turn. Any other shape (several notes, several messages,
  another room, a plain message after an agent's note) keeps exactly the link
  the agent wrote, or none; the server never guesses there.
- `expects_replies` is dispatcher-only: on an assignment message it lists the distinct,
  current, non-self agent IDs expected to reply, and each must actually be addressed by that message
  in its room (a live mention, role/group target, reply or handoff; an unaddressed broadcast or an
  absent/revoked/stopped/self recipient rejects the answer as invalid). When this validation refuses
  an agent ID, the refusal appends `; valid mentions: ` followed by the room's current mention
  candidates (agent IDs with slugs and addressable user logins). Each expected responder must
  belong to the declaring dispatcher's track. A project lead cannot be a recipient:
  validation refuses `expects_replies` naming a lead, so a READY or report to the lead opens no round. A dispatcher turn's schema
  (Claude's native schema, the `submit_answer` MCP tool, and prompted schemas) requires the key on
  every message and sets it to `null` on messages that assign no work; a worker turn's schema omits
  the field altogether, and the tool catalog revision changes when the connection's role changes.
  The committed message ID is the round key, stored atomically in `dispatcher_round`; an ordinary
  message, mention-only or not, creates no round. The dispatcher's shipped role text and prompt tell
  it to set the field and to act after all expected replies arrive (§3.3 Dispatcher stall notice);
  migration 206 updates only an unedited stored dispatcher body and leaves owner-edited text unchanged.
  The shipped dispatcher body and both dispatcher-flow prompts speak of the
  dispatcher's own routing room and track, and the shipped dispatcher body
  routes coordination with other dispatchers through the lead, each dispatcher
  in its own routing room; migration 216 moves only the exact unedited stored
  dispatcher body onto the own-track wording, migration 217 moves only the
  exact unedited stored dispatcher body onto the lead-coordination sentence,
  migration 220 adds the post-the-closing-note-before-`close_room` sentence,
  and all three leave owner-edited text unchanged.
- `handoff:true` = task-result handoff: it wakes the room's durable owner
  (reason `handoff`); a room with no owner is owned by the lead. A task room
  whose owner is a dispatcher wakes that dispatcher, not another dispatcher or
  the flow coordinator at large. When the owner cannot be woken because it is
  not a member of the room or is not a healthy manager, the handoff notice is
  written in the lead's home room with a link to the source room. A handoff
  that reaches nobody is read as if it were not one, so an unaddressed one is a
  broadcast. `reconciliation` only in diagnostic turns.
- `outcome` (enum `done|failed|partial`) is required on `handoff:true`: `done`
  = the task is complete and verified, `partial` = some of it is done and the
  body names the rest, `failed` = the task could not be done and the body says
  why. A handoff without one, or any other value, is an invalid answer whose
  error names the allowed values (held, or a correction turn, as for any
  invalid answer). It is stored with the message (`message.outcome`, NULL on
  every other message and on older handoffs, which show no outcome) and
  returned by the message API, delivery notes and agent history. An outcome
  on a message that is not a handoff is dropped with a receipt warning. The
  requirement applies only to a turn dispatched to a supervisor that reports
  `supports_handoff_outcome` (§4.1): an older one's response schema has no
  `outcome` field, so its agents' handoffs are committed without one. Each
  dispatch records the dispatching connection's flag on the turn
  (`turn.handoff_outcome_required`, migration 132, 0 for every turn
  dispatched before it), and the answer is judged by that column, never by
  the connection that delivers it: an answer an older supervisor journaled
  and a newer one replays after a swap is committed without an outcome. A
  correction turn is judged by its own dispatch, not its parent's.
- A committed agent message that ends with no target at all (no agent, no
  person) and no wake note, no forwarded mention pointer, and is not a reply,
  not in a private chat, not an ask of a person, not written in a turn a
  person in that room woke, not an unaddressed message the broadcast limit
  stopped, not written by an agent with lead capability, and not in a room
  with a person in it (an explicit human member, or the home room: people
  read their rooms without a wake), gets its author one targeted system message (`Your message
  woke nobody: #N …`) asking it to mention who should act. One per answer; a
  turn woken by such a message gets no second one.
- A committed agent message (outside a chat between agents) with a live
  `@slug` that two or more agents of its room answer to addresses none of
  them for that token, so its author gets one targeted system message
  (`Your mention addressed nobody: #N: @slug is ambiguous …`) naming the full
  `@agt_…` ID of each candidate. It is sent whatever else the message reached
  and in every room, a person's included; such a message gets no `woke
  nobody` note as well. One per answer; a turn woken by such a message gets
  no second one. A slug one agent shares only with people's logins is not
  ambiguous (§6 Addressing).
- `visual_plan` and `appendix_pages` are message-scoped display content. The
  v1 block vocabulary is supported; Codex and Claude structured-output
  schemas encode each block's `data` object as a JSON string. Unknown or
  mismatched shapes are kept in the message and outbox, exposed as escaped
  raw content in the web UI, and named in receipt warnings. A block of an
  unknown type or with data that does not fit its type is dropped from a new
  answer (see the decorations rule above); an imported v1 message keeps such
  blocks. The server assigns a missing block ID and replaces input `order` with
  its array index among the kept blocks. An
  imported v1 message uses these native fields. Diagrams load the exact v1 vendored Mermaid bundle
  lazily with strict security; failed diagrams show their escaped source.

  The `data` object uses the v1 vocabulary:

  | Type | Data keys |
  |---|---|
  | `markdown` | `markdown` (Markdown text) |
  | `file-tree` | `root:{name,type,children?,note?}` |
  | `data-model` | `entities:[{name,fields:[{name,type,notes?}]}]` |
  | `api-endpoint` | `method`, `path`, `request?`, `response?`, `notes?` |
  | `annotated-code` | `code`, `annotations?:[{line,text}]` |
  | `diff` | `diff` (patch text) |
  | `checklist` | `items:[{text,checked}]` |
  | `question-form` | `questions:[{question,description?,options?}]` |
  | `diagram` | `mermaid` (source text) |
  | `canvas` | `nodes:[{label,x,y,w,h}]` (percent positions) |
  | `prototype` | `screens:[{id,title,elements:[{text,x,y,w,h,target?}]}]` |
  | `chart` | `kind:"bar"|"line"|"stacked_bar"`, `labels:[string]`, `series:[{name,values:[number]}]`, `title?`, `x_label?`, `y_label?`, `unit?` |

  A `chart` has 1 to 8 series and at most 200 numeric values altogether.
  Each series has one finite number per label; labels and series names are
  non-empty and at most 80 Unicode characters. The optional title, axis
  labels and unit are strings of at most 160 Unicode characters. The general
  64000-byte data and 64 KiB block limits also apply. aimebu-server drops an
  invalid chart block and names the reason in the answer receipt. The web UI
  loads its Preact SVG renderer when a chart is shown, with axes, a legend for
  multiple series and exact values on hover or keyboard focus. A stored chart
  the browser cannot draw stays visible as raw text; aimebu-app-ios and
  aimebu-app-mac show chart blocks as raw text.

  Blocks are display-only. `question-form` is not an inbox request; use `ask`
  for a blocking human question. `appendix_pages` trail the blocks in one
  default-collapsed Full plan panel. Keep substantive decisions, evidence, and
  next actions in `body` too: agent turn notes append a readable text form of
  the blocks and appendix Markdown, capped at 16 KiB beyond the original body.
  When that cap cuts the text short, the note ends with a line naming `message_get #N`.
  `message_get` returns the message's `appendix_pages` in full (and
  `appendix_page_count`); `room_history` and `referenced_messages` carry only
  `appendix_page_count`, so the pages are fetched on demand.
  A block the server drops produces an answer receipt warning; a stored block
  the browser cannot draw (an imported one) stays visible as raw content.

- A message body that carries no content is refused like any other invalid
  answer: a trimmed body of one character, the placeholder words `x`,
  `placeholder`, `todo`, `tbd` and `...` (trimmed, case-insensitive), or a
  body that is only a mention plus such a word. A body of two or more
  characters that is not one of those, and a bare longer mention, stay
  accepted; the refusal names the placeholder body without quoting it.
- Bounds: whole answer ≤ 2 MiB, ≤ 10 messages, body ≤ 32 KiB each,
  ≤ 80 visual blocks of ≤ 64 KiB each (≤ 64000 data bytes), ≤ 160 runes per
  block or page title, and ≤ 10 appendix pages of ≤ 32000 body bytes each
  and ≤ 128000 body bytes total. An answer over these decoration bounds is not
  rejected: the offending block, page or field is dropped with a receipt
  warning (the 2 MiB, 10 message and 32 KiB body bounds still reject).
  Unknown top-level and nested
  `ask` fields are rejected. Unknown message-level fields are ignored only
  when the remaining answer is valid, with their names recorded as receipt
  warnings.
  These bounds apply to the raw candidate, including an optional single
  surrounding Markdown fence (`json` or unlabelled). The server removes that
  fence for JSON validation on every adapter path; the wire and receipt retain
  the exact original text. Diagnostic `report_json` stores the validated JSON
  without the fence. Prose outside the fence or a second fence remains invalid,
  except that prose around an otherwise empty `{"messages":[]}` counts as the
  empty answer itself: the reply commits with no messages, with a receipt
  warning, instead of being held. A lone message object or a bare array of
  message objects is read as `{"messages":[...]}` the same way; text around a
  non-empty answer still holds, with the exact reason.
  A model that reasons in its reply text puts the reasoning ahead of the JSON as
  an element such as `<think>…</think>`. The server also removes any number of
  leading complete `<name>…</name>` elements (no attributes, any name, since the
  JSON never starts with `<`) before the fence handling, with a receipt warning
  that says how many; an element that never closes, one with attributes, and
  text before it stay invalid, and the wire and receipt keep the original text.
  Malformed raw output remains available for a held receipt or correction
  request. Cleanup clears `candidate_raw` from settled, non-held receipts after
  10 days and marks them `candidate_raw_trimmed:true`; committed outbox bodies
  are likewise cleared, while message bodies and receipt results remain. The
  authorized delivery-failure Inbox shows the redacted parse
  error and bounded candidate excerpt; the room notice shows only the canonical
  held reason, and the separate drop note shows the canonical reason plus message
  indexes and safe rooms without candidate text.

## 5. Recovery

1. On `hello`, merge server turns with the supervisor journal by turn_id +
   generation; `lost` stays visible until resolved (§3.2a). Journal
   start/completion tombstones are retained after answer-payload pruning.
   The supervisor replays unacknowledged process exits and unreceipted answers
   after `hello_ack`; a durable server receipt proves the turn started but
   does not prove that its process exited. If no live process or journaled
   exit can be shown, the turn becomes `lost` and requires recovery.
   A `hello` speaks for its own supervisor instance, named by its `journal_id`,
   on every machine: it reconciles only the open dispatched turns and command
   jobs whose `journal_id` is its own, never those another instance owns. A
   turn or job with no recorded owner (from before instances were tracked)
   keeps the old rule: it is lost when the `journal_id` differs from the last
   accepted one for the machine, or on a first hello when the machine already
   has such turns. A journal that vanishes (the instance is marked gone) marks
   only the open turns it owned `lost`/`unknown` with recovery blocked and a
   visible `supervisor_journal_changed` event, and ends its open jobs. Journal
   loss classifies uncertainty, never invites replay. A first hello without
   open dispatched turns records the ID. A new `hello` does not mark another
   recorded instance gone. On a remote machine, an older instance remains
   listed, retiring or disconnected, and keeps its open turns and jobs until
   it reports, finishes, or its journal is marked gone.
   On a remote machine the owner or an admin can mark a disconnected instance
   gone by hand (`POST /api/machines/{id}/instances/{journal}/gone`, refused
   with 409 while it is connected or was seen in the last minute, by a hello
   or a connection that ended within it). It takes the same path and gives each
   affected turn its `supervisor_journal_changed` event, and the decision is
   recorded as a `supervisor_instance_gone` event naming the person. A `hello`
   from an instance marked gone makes it active again, as a hello proves it
   runs; the turns and jobs it lost stay lost.
   A dispatched turn with no recorded owner (from before instances were
   recorded) keeps the earlier rule: a hello with a journal other than the last
   accepted one makes it uncertain.
2. Classify:
   - **intact journal has no `turn_start`** → never started → note
     `queued` (redeliver); a missing ack alone proves nothing;
   - journaled answer → reconcile by digest via receipt;
   - outcome `cancelled|failed` (no possible effect) → final;
   - operation-level idempotency contract → retry (no current adapter provides
     one; HTTP `request_key` replay does not make a harness turn safe to repeat);
   - else `unknown` / `partial_failed`.
   A normal turn ending on the provider's usage-limit error is a distinct
   known failure, even if its answer receipt exists: the answer does not mark
   its notes done. The server records the account and limit window, holds the
   agent and queues those notes. An account switch to a usable account releases
   the hold immediately; when the error gives a reset time, release waits until
   that time passes and, if the tool has a usage snapshot, until a fresh snapshot
   confirms headroom (without a usage snapshot, the reset time alone releases
   it); when the error gives no reset time, a fresh snapshot confirming headroom
   releases the hold. On release,
   waiting agents retry in order of their oldest queued note, with agent ID
   breaking ties. Each agent gets at most one automatic retry per limit
   window; the retry time and window survive a server restart. A person may
   still choose Retry now or Abandon while the agent is held.
3. `unknown`/`partial_failed` → agent `recovery_block=true` (dispatch
   blocker separate from `desired`) → if capability
   `readonly_verified` for (tool, variant): diagnostic turn
   (`mode=diagnostic`, shell/network/MCP/write disabled) producing
   `reconciliation`; then `recovery` item (the worker's manager — its durable owner
  or the project's active lead — first when enabled) — unless
   `auto_resume_after_clean_diagnostic` is on **and** status=clean **and**
   readonly_verified (store policy + actor in `turn.policy_json`).
   If not readonly_verified → straight to the recovery item. A launch or turn
   whose evidence names a full disk ("No space left on device" or the word
   `ENOSPC` in the harness's error event or stderr tail of a failed exit; the
   turn's result text never counts) also skips the diagnostic
   and goes straight to the recovery item with `recovery_phase=disk_full`: a
   diagnostic writes too. The card names the cause, the sentence the process
   gave, and the free space on the volume holding the turn's checkout on the
   agent's machine (matched against the reported volume roots, else that
   machine's data-root volume, else the host data volume when the machine has
   no fresh reading), naming the volume label and path when they differ. The item is not routed to a worker's manager, because
   resuming into a full volume repeats the death. A launch that never started
   offers Retry and Abandon only; Resume is refused — naming the machine's volume label and path (when they differ), its free space, used percent and the effective refusal threshold (the volume's `machine_disk_threshold` override or the fixed built-in default of 3 GiB free) — until the volume has room; a volume whose free space cannot be read, or whose machine reading is stale or unknown, does not block the decision and never counts as full for admission. A `lost` turn also
   goes straight to recovery routing even if read-only diagnostics are supported:
   its previous process may still be running, so a diagnostic could overlap
   it. The item states that no diagnostic was run and that resuming may
   repeat an action. A Resume/Retry decision creates a linked continuation
   but dispatch waits for positive quiescence evidence: the supervisor reports
   the old process gone in hello, or its exit/kill is recorded. Journal
   absence after replacement is insufficient. Every hello records that evidence
   for each unsettled lost turn it covers, whether or not a continuation exists
   yet, so a decision made after the hello does not wait for another one. The
   waiting item says why nothing proved the process gone. The owner sees a
   waiting item and may explicitly override the overlap risk; that risk and
   actor are recorded. The lead never decides it: the overlap risk is a person's
   call. An intact journal proving a continuation never started replaces
   it with another linked continuation carrying the same recovery context if
   the agent remains active. If Stop arrived first, its notes are aborted and
   the stop is confirmed.
7. In an archived project (§3.5b) the only recovery decision is Abandon: it
   ends with the agent `desired=stopped`, its machine told to stop it, and the
   notes of the lost turn aborted. That counts as the stop confirmation a
   project delete needs; Resume, Retry, Continue and Override are refused with
   `409 project_archived`, since they would start work again.

## 6. Wake eligibility (note creation)

Computed in the message-insert transaction; every decision → note or
"not woken because …" event:
- human message → every AI member of the room, unless it addresses specific
  members (then only those). The exception is a lead whose membership is
  `auto` (below; never in the home room, where the project lead is a full member
  and migration 116 cleared the mark of existing leads): it is not woken by an unaddressed human message
  (`message_not_woken` reason `auto_member`), only when addressed by name,
  role, group tag, reply or handoff;
- AI message → resolved targets (mentions, addressed role), the human peer in
  a DM; `handoff` → the room's durable owner (`assigner_agent_id`; a task room
  with no owner belongs to the lead, and a room whose owner is a dispatcher
  wakes that dispatcher rather than every dispatcher). An AI message that names nobody and answers
  nothing (no live `@mention` token of any kind, no `reply_to`, no `handoff`
  that reached the room's durable owner or the lead,
  not in a private chat with a person, not `OnlyTargets`) is a **broadcast**: it
  wakes every other AI agent in the room as an FYI (reason `broadcast`; the
  sender is never woken; a lead whose membership is `auto` is skipped with
  `message_not_woken` reason `auto_member`, as for a person's unaddressed
  message). A mention that reaches nobody (an unknown name, a person) is still
  a mention, so it is not a broadcast; a mention written inside code is not a
  mention, so it is. Nor is what an agent writes in a turn that has a note from a
  person written in the same room (found through the message's outbox row and
  the turn's notes): it is said to that person, however many notes or messages
  there are, and does not wake the room. Nor is a message that asks a person
  for something (an Inbox ask, `needs_attention`, proposed answers, open
  questions): it is addressed to that person. The delivered note says it was not addressed to the agent
  (`fyi: true`, and its `why`), and the agent answers only if it has to act,
  otherwise it returns an empty `messages` array. A broadcast is room-wide AI
  chatter like a group tag: message expiry drops it the same way
  (docs/retention.md). A broadcast is an automatic wake like a reply, and the
  hop guard below counts both together: after 4 such wakes in the room with no
  person's message between them, the next broadcast is stored and shown and
  wakes nobody (`loop_guard` event with `kind: broadcast`, one system notice
  per run). The prompt's etiquette (always `@mention` whoever should act next)
  keeps them rare. An AI reply to another AI wakes the parent author
  (reason `reply`) while the room has seen fewer than 4 such wakes (replies and
  broadcasts together) since the last person's message, within 30 minutes (the
  hop guard, counted per room, not per chain); the next reply keeps its thread link and wakes nobody, with one
  `loop_guard` event and one system notice per run, and a person's message
  resets the count. Mentions and handoffs are not limited and are never
  overwritten by the `reply` reason.
  An AI reply to a human still targets that human;
- inbox answer → the requester;
- a worker's silent turn (§3.3) → the agents whose note it ended without a
  message and that it has not already answered or acknowledged in that room,
  reason `silent_turn`;
- an idle worker past its project's `worker_idle_notice_minutes` with no
  handoff or only a partial one — or whose done, failed or legacy handoff a
  later turn reopened by consuming a note that addressed it in person (§3.3)
  → its manager, reason `worker_idle`;
- a completed dispatcher assignment whose dispatcher settled idle without
  advancing or recording a durable wait (§3.3 Dispatcher stall notice) → the
  project lead, reason `dispatcher_stall`;
- a command that ends (`command_job`) → its agent, reason `command_finished`,
  with the system message the end writes in the room the command was started
  from (exit code or how it ended, duration, the tail of its output and the
  path to the full log). It is ordinary queued work: not an ambient reason, so
  the hop guard counts it with nothing else and it does not change. An agent
  that is stopped or gone, or a room that is closed or left, gets no note: the
  event records `not_woken`, and the result stays in `list_commands`;
- a running command whose output has not grown for its `stall_seconds`
  (`command_job`, default 900, 0 disables, otherwise 60 to 21600 — the server
  bounds the value) → its agent, reason `command_stalled`, with the system
  message the report writes in the room the command was started from (the job
  and its label, that the output has not changed for N min, the last lines of
  the log, and `cancel_command` or waiting as the owner's actions). One note
  per stall episode: the supervisor reports a stall once and again only after
  the output has grown and stalled again, and each report it sends posts one
  note. The report changes no job state, and a report that crosses the job's
  end on the wire notes nothing. An owner that is stopped or has left the room
  hands the note to its manager (its durable owner while active and healthy,
  else an active project lead) in a seat that reaches them; a closed room, or a manager with
  no seat, gets no note: the event records `not_woken`;
- a turn whose tool call has stayed open with no events for the hung-tool
  watchdog's threshold (`tool_stalled`, default 15 minutes) → its agent's
  manager, reason `tool_stalled`, with the system message the report writes
  (the agent, the tool, its command line and how long it has been silent) in
  the worker's room when the manager is seated there, else in a seat of its
  own. The manager is resolved as for the idle-worker notice (the fresh
  assigner of that turn, else its durable owner, else an active lead). The
  report changes no turn state and the turn's own limits still bound
  it; one note per episode, the supervisor reports a tool only once and again
  only after a new event or a new tool call, and each report it sends posts
  one note. A report that crosses the turn's end on the wire notes nothing. A
  manager that is gone or has no seat falls through to an active project lead
  that has one; with none, the event records `not_woken`;
- a background job's answer between turns (`background_job_ended`, §4.1) →
  its agent, reason `background_job`, with the system message "a background
  job of yours ended; check and report" in the room of the agent's last ended
  normal turn. At most one per turn: further reports after the same turn
  queue nothing (an agent whose jobs keep ending, or that keeps arming new
  ones, is not woken in a loop). An agent that is not active, a closed room
  or one the agent left gets no note: a `background_job_ended` event records
  `not_woken`; the woken one records `message_no`;
- in a chat between agents (`room.project_id` is the reserved project, `kind=dm`,
  `dm_key` `agents:<id>:<id>`): an agent's message → only the other agent of the
  pair, reason `agent_dm` (mentions, group tags, replies and handoffs are not
  read, and people are not addressed); at most 30 agent turns per chat in the
  last hour, after which an agent's message wakes nobody
  (`message_not_woken` reason `dm_turn_cap`, one system notice an hour); a
  person's message → the agents it names, or both when it names none, but only
  agents whose project that person reaches (owner or operator there, or the
  instance owner): the others get `message_not_woken` reason `no_reach`, and the
  message stays visible;
- a chat between agents is archived (lifecycle closed, a system line, a `room_closed` event with reason
  `agent_stopped`) when an agent in it reaches desired=stopped, and reopened (`room_reopened`, reason
  `agent_resumed`) when that agent is resumed and no agent in the chat is stopped or revoked. `dm_agent` into an
  archived chat reopens it (`room_reopened`, reason `dm_agent`) and delivers the message;
  Archiving a chat also withdraws what waits in it: normal turns created for
  it but not yet admitted to a machine are cancelled (`turn_dispatch_cancelled`,
  reason `chat_archived`; their notes stay queued for the reopen), and its
  open question, approval and usage inbox items are withdrawn. Its recovery and
  failed-delivery items settle the way a room close settles them: abandoned when
  their turn is decidable, dismissed when failed, left open where the close rules
  leave them (a live agent's pause, a lost turn nothing has proved gone). Running and admitted turns finish. `aimebu prune` archives
  the chats of every agent it stops the same way;
- never: own messages, duplicates, routine system chatter, agents that are
  revoked or have left the room. An agent's own role/control changes ride in
  the next `deliver` context; a person's changes use the coordinator notice
  above. The wake is judged at note creation, in the message's own
  transaction: a **closing or closed room** creates no note at all — addressed
  or not — and every would-be recipient gets a `message_not_woken` event with
  reason `room_closing` or `room_closed` (the room can hand no turn out any
  more; a re-opened room's history is read on the next turn); a **stopped
  agent** gets no note from an unaddressed reason (`human_message`,
  `broadcast`, `group`), with reason `agent_stopped`, while a note addressed to
  it (a mention, a reply, a handoff) stays queued in an open room for when it
  is started again — the stop guarantee is that a stopped agent is never put
  back to work by room chatter, and dispatch refuses a stopped agent anyway;
  a person's plain message in their `dm` room with an agent counts as addressed to that agent, so its note stays queued for a stopped agent too.
Dispatch (separate): agent desired=active, room/project gate open, switch
gate open, room lifecycle=open, `recovery_block=false`, no pending **and**
no running turn → batch =
all `queued` notes of the agent's oldest-queued room, ≤ 20, rooms
round-robin.
- Special turns: a **diagnostic** turn may dispatch while
  `recovery_block=true`; a **correction** turn may dispatch while its parent
  awaits settlement. Neither bypasses desired=stopped, a room/project pause
  or the switch gate. Their own execution settles via their own receipt;
  the correction's answer settles the parent's output, the diagnostic's
  result settles the parent's report. No ordinary queued work dispatches
  for the agent until the original turn's settlement/recovery is resolved.

Addressing: `@login` resolves against the room's user members and, in a
non-DM room, every active human of the room's project (they can read the room
without a `room_member` row); a DM resolves only its peers. Group tags
(`@channel`, `@humans`, ...) still mean the room's explicit members. A login
that equals the slug of exactly one agent of the room addresses that agent and
every person with the login (a live mention of an agent always wakes it; the
`@slug@<project>` form names the agent alone). Two live agents with one slug
are ambiguous and address nobody; the later one (creation order in that room)
is displayed, and addressable, as `@name-2`, then `@name-3`, ..., and an exact
slug always wins over the ordinal reading (an agent really called `name-2` is
not shadowed). A login is refused when it equals (case-insensitive) the slug
of any **live** agent in any project, and an agent's slug is refused when it
equals any login (409 `login_in_use` / `name_in_use`, naming the name and what
holds it; an unauthenticated redemption answers `login_in_use` without naming
the holder, and the agent toolbox's spawn answers `name_in_use` with a generic
text that names the name but never the holder). Collisions that predate the
rule stay, and `aimebu doctor` lists them.

Mentions are stored by member ID (migration 137 converted the stored bodies of
old messages once, idempotently). When a message is written, the server
rewrites every live-prose mention that names exactly one member of the room —
an agent's `@slug`, `@slug@<project>` or `@slug-2` to `@agt_<id>`, and a
person's unambiguous `@<login>` to `@usr_<id>` — in the stored body; an
`@agt_<id>` or `@usr_<id>` written directly is accepted when it names a member
the room may address. Code (fenced, inline, indented), escaped `\@`, ambiguous
names (a login equal to an agent slug addresses both, so it stays written),
role keys and group tags are stored as written. Wake
and addressing resolve the stored IDs (a full member ID has always been a
valid token), so a mention keeps reaching the same agent after its name is
freed and reused. **Ids are the truth; the human view is only a translation
layer.** Agents see and write IDs: the agent-facing reads (room history,
message view, delivered notes and their quoted parents, the conversation log)
keep the stored `@agt_<id>` and `@usr_<id>` bodies untouched — no translation
to a name — and
carry an `entities` table instead: one `{id,name,kind}` entry per distinct id
the live prose mentions, in body order (`kind` is `agent`, `person` or `room`;
an `@usr_<id>` an agent wrote is covered as a person). A name is present only
when the reading agent may see it — an agent of its own project (its slug, or
a removed agent's kept `removed_slug`), a member agent of a private chat
between agents it sits in, or a person addressable in the message's room; an
id whose holder is gone is left out entirely and the body keeps its stored
text. A `person` entry also carries `time_zone`: the IANA zone the person's
dates and times render in (their account setting, else the zone their browser
last reported at sign-in, else omitted), so an agent addressing the person
writes times the way the person reads them; with none stored the agent assumes
UTC. The delivered prompt says to mention agents and people by id. Only the
web and the other human-facing paths translate: the room history and previews
for people, the archive search snippets and the human message list rewrite
each stored ID to `@<name>` — with the `-2` suffix in a duplicate room — and
carry `mentions: [{id,name,resolved}]`; a person's `usr_` id shows the
person's login. A stored body is internal: the debug inspector shows
it as stored, and its addressing trace resolves it by ID.

Rooms are referenced by id: a `#room_<id>` token in a stored body stays the
id. When a message is written, a person's typed `#<title>` is resolved to the
id on save — an exact, case-insensitive match among the rooms the author can
see, and only when it names exactly one; an ambiguous title, a room the author
cannot see, a bare `#<n>` message reference, and the id form itself stay as
written, and code is never resolved. Agent bodies are never rewritten. The
`entities` table carries `kind:"room"` entries under the same no-leak rule as
agents: the title only when the reader may see the room, and an unknown or
deleted id has no entry at all. No data migration exists: no stored form of a
room-name reference ever did.

## 7. Spawn / move / role change checks

Adapter-listed (tool, variant, model, provider) with provider pinned; actor
authorised (owner/operator, or an agent whose role has `cap_can_spawn`);
`max_live_agents` counts live workers and reviewers, excluding the
template's core roles (leader for A and E, leader and every dispatcher for B,
leader and advisor for C, leader, every dispatcher and advisor for D).
`live_agents` and `live_slots_left` in the `usage_left` result count only
metered agents (workers and reviewers), excluding the flow's core roles
(its leader, dispatchers and advisor), as `max_live_agents` does. Custom projects exclude
singleton roles with lead capability; multi-instance lead roles use worker
slots. The spawn rate still counts every new agent; depth cap, singleton role
cardinality and the fixed bound of 8 dispatchers that are not revoked and are
either not stopped or the owner of an open routing room (a stopped dispatcher
whose track closed holds no seat) also apply.
`dispatcher_worker_quota` (migration 215; 0–100, 0 unlimited) is checked
before `max_live_agents`, in the same transaction and with the same live
predicate and core-role exclusion, but per dispatcher: it counts the live
non-core agents whose `assigner_agent_id` is that dispatcher, so agents the
lead spawns do not count. A spawn or resume over the quota answers 429
`spawn_limit` naming the dispatcher, the live count and the quota.
The lead may reassign a task room and its whole track subtree to a live
healthy dispatcher of the same project with the `reassign_room` agent tool
(`POST /api/agent/rooms/{room}/reassign`, body `{dispatcher}` naming the
target by agent id or slug). The moved subtree is the top room and its
descendants that have no `team_flow_room_key`; every worker homed in those
rooms, every open stall round, every open item of a moved worker and every
open inbox item in the moved rooms naming the previous owner moves with them
in one transaction, the target is seated in every moved
room and woken in the top room. The top-room notice is the target's hand-off
note: it lists by message ID the latest 20 messages in the moved rooms whose
frozen `targets_json` names the previous owner (newest first, excluding the
previous owner's own messages), and every open inbox item in the moved rooms
by ID. The previous dispatcher gets a left-track note in a room it still
receives and leaves the moved rooms. A
move that would exceed the target's quota answers 429 `spawn_limit` before any
row changes. The operation answers `{room_id, moved, moved_room_ids,
moved_agent_ids, moved_item_ids}`: `room_id` is the reassigned top room,
`moved` is the number of workers reassigned (kept for compatibility), and the
lists name the rooms of the moved subtree, the moved workers and the open
inbox items that moved with them (every open item of a moved worker and every
open item in the moved rooms naming the previous owner); an unknown or
non-dispatcher target, or one that is not active and healthy, answers 409
`team_flow_rule`, a flow room or non-task room 409
`flow_room`, a closed room 409 `invalid_transition`, and a caller that is not
an active lead 403 `forbidden`. Repeating a move to the owner a room already
has returns the same answer and reconciles moved room owners, owner
memberships, open rounds and open inbox items without a second notice. A
project owner or operator may do the same from the room panel
(`POST /api/rooms/{room}/reassign`); the room notice names the person or the
lead who made the move.

`close_dispatcher_track` applies the same move to every open subtree a track
owns, including the same hand-off and left-track notes.

An ACTIVE project lead or a dispatcher that owns the room may add an existing
agent of the same project to an open task room with
`add_agent_to_room(room_id, agent_id)` (agent tool route
`POST /api/agent/rooms/{room_id}/agents`, body `{agent_id}`). A non-lead actor
must own both the room and the target agent (`assigner_agent_id`); a dispatcher
cannot move another track's agent into its room (403 `forbidden`), and an actor
whose coordinator does not own the room is refused with 403 `room_not_owned`
naming the reassign alternative. The target
must exist in the project, must not be stopped or revoked, and its role must be
allowed to join that room by the current team flow. The operation
validates and joins in one transaction through the ordinary room membership
path. It returns `{agent: <agent card>, joined: true}` for a new membership,
emits the ordinary member-join event, and adds one system line to the room:
`<coordinator slug> added <agent slug> to this task room.` An existing active
membership returns the same card with `joined: false`, without another
event or notice. An explicit join of a flow-automatic member turns it into
ordinary membership while still returning `joined: false` without another
event or notice. Joining does not wake the target; a later addressed message
can wake it as usual. The tool cannot add anyone to a project home room or
a private chat. A caller that is not an ACTIVE lead or the room's owner
dispatcher receives 403 `forbidden`; an unknown or other-project room or
agent receives 404 `room_not_found` or `agent_not_found`, respectively. A
non-task room receives 409 `invalid_kind`; a closing or closed task room
receives 409 `room_closed`; a stopped or revoked target receives 409
`agent_stopped`; and a role disallowed by the team flow receives 409
`team_flow_rule`. These refusals leave membership and room history unchanged.
Adding a reviewer whose checkout is the project's main checkout to a task room
that has a ready worktree on the reviewer's machine receives 409
`reviewer_checkout_required`: adding an agent never moves its checkout, so the
reviewer would keep working in the main checkout inside a room whose agents
work in a worktree — the state a spawn refuses to create. The refusal says the
way out: spawn a fresh reviewer in that room (it gets a worktree of its own).
Every other agent joins as before — a worker whose checkout is the main
checkout included (dispatchers and leads legitimately sit there): a worker
there is covered by the resume refusal where its room's decision is a
worktree, and by the git guard, not by the add refusal.

When the role has a nonempty effective default list, a spawn that omits the harness
and model uses its next available `{launcher_id,model}`. In-turn selection
starts at the durable project/role cursor and skips unavailable machines,
unmapped project folders, launchers, and models;
random selection samples uniformly from available entries. The cursor
advances only in the successful spawn transaction. An agent's explicit
deviation from an available default requires a reason in the room notice.
When none is available, an explicit choice is accepted with a room warning;
an omitted choice is refused and also warns the room. The original request,
before default resolution, is the idempotency digest, so a retry replays the
same spawned agent even if the next default changed. While the
project's `home_lead_only` is on (the default, migration 70 turns it on for
existing projects), a spawn into its home room needs a role with
`cap_is_lead` (`home_is_lead_only` otherwise; agents already there are not
touched); idempotent via request_key; system message + event for each.
Folder admission runs before a new supervisor process starts. The host project
folder and an owner-admitted remote project's mapped folder are allowed
roots. Paths are compared by path components after both sides are resolved on
the owning machine, so a stored spelling that reaches the folder through
symlinks admits exactly what its resolved path admits. Outside roots and unadmitted remote machines create an owner
approval inbox item; the pending agent or switch does not dispatch. A grant
is one-time per `(agent_id,machine_id,canonical_path)`. Existing processes
continue at deployment and are checked at the next spawn, switch, or
reactivation. Boundary admission is a mistake guard, separate from machine
keys, user permissions, and per-agent key revocation.
A task room (opted in, or by default while the project's `worktree_mode` is
`auto`, the room was created after that took effect, and the worktree can be
made, else the project folder is used; see [cleanup](cleanup.md)) creates
`<project>/.aimebu/worktrees/<room-id>` on
`aimebu/<room-id>` from the committed HEAD of its base ref. "Can be made"
means only that the folder can hold a worktree at all: the mode is not off and
the folder is the root of a Git repository, or the machine's supervisor predates
worktree support (or its scratch directories) altogether. Every other failure — an ensure
the folder could satisfy but did not (a leftover worktree on another branch, a
machine the owner has not admitted for the project), or any later error — is
refused, so the room's checkout decision stays open and a fix (or the
admission) is followed by a retry that makes the worktree; the room is never
pinned to the project's main checkout by a failure a retry could clear, and an
unborn HEAD still falls back to the project folder (there is nothing to branch
from yet), as does a supervisor that cannot manage worktrees at all (it never
could on that machine). A `branch_conflict` refusal that does not already name the folder
names the room worktree's path and the way out. The server adds
`.aimebu/` once to Git's `info/exclude` and creates
`.aimebu/.gitignore` with `*` when absent; neither is committed. Dirty base files stay in the base checkout, and their count is
reported in the room and API. New agents homed in the room use that path;
an existing lead that joins another room keeps its current checkout. Each
machine creates the equivalent worktree in its mapped project root, and the
folder boundary validates the resulting path. Creation is retriable after
failure; no agent starts in a pending or failed worktree.
Launcher admission then checks the selected machine's enabled launcher,
reported availability, container network bind, the checkout path resolved
through symlinks to its realpath (a symlinked spelling is accepted; every
later check uses the realpath), visible host roots, and longest-prefix
host-to-visible path mapping. A containerized
launcher may specify an agent-reachable server origin; toolbox availability
is reported per launcher, subject to the adapter's actual credential channel.
The server passes launcher commands and argument arrays without a shell.
The Git root is validated before opt-in persists. An open room may cancel a
pending or failed opt-in if no machine created its checkout. A same-machine
model switch keeps its current checkout; only newly spawned agents select the
room worktree.

A reviewer spawned into a task room never works in the room's checkout (the
worker's) and never in the project's main checkout: it gets a worktree of its
own at the room's base (`<project>/.aimebu/worktrees/<room-id>-<slug>` on
`aimebu/<room-id>-<slug>`, from the room's base ref), and where none can be
made the spawn is refused with 409 `reviewer_checkout_required`, naming the
way out (remove what blocks the worktree, reopen the room's worktree decision
if it was settled without one, or turn the worktree mode off) — except where a
worktree could never be made anyway (the project's `worktree_mode` is off, or
the folder is not the root of a Git repository, or the machine's supervisor
predates worktree support), where the reviewer shares the
checkout and the server logs why. The classification is the automatic
worktree's own (`autoWorktreeFallback`), and the question never fails open: a
validation the supervisor cannot answer — it is disconnected, did not answer
in time, the context is gone, or it refuses otherwise — refuses the reviewer
like any fixable failure. The room's own checkout decision never
allows the sharing on its own: a stale `project_folder` room in a project that
can hold worktrees refuses the reviewer like any other room, so a decision a
failure stamped cannot seat a reviewer in the main checkout. The same refusal
guards every activation of an agent already recorded in the main checkout (a
person's control resume and a lead's `resume_agent` alike, both under the
agent's own worktree lock, and a lead's `resume_agent` answers another
project's agent with its 404 before the refusal says anything): a reviewer whenever
the project could hold worktrees (409 `reviewer_checkout_required`), any other
agent when its room's decision is a worktree (409 `main_checkout_refused`),
while an agent that legitimately works in the project folder — the mode off, a
project-folder decision, a dispatcher in its home room — resumes as before.
The paths that turn an agent active without the refusal — a delivery to an
already-active agent, and the automatic unpauses (a recovery decision, a
boundary approval, a switch) — are left as they are; a later resume of one of
those agents is refused like any other. Where the room worktree a detach would
fall back to is recorded but its folder is gone, the host passes the stale
destination over (a remote machine's folder is the supervisor's to answer
for).

## 8. Adapter capability registry (code, per tool × variant × tool
version × environment; a capability verified for one version is re-verified
on upgrade)

`schema_flag`, `no_action_mode` (correction), `readonly_verified`
(diagnostic: requires negative tests that shell, network, MCP and writes are
blocked), `compaction_events`, `context_window`, `cost`, `cancel_confirmed`.
Initial values from the spikes: CC/Codex `schema_flag` true, pi false; Codex
`compaction_events` false; Pi 1.1.0 has verified no-action tool selection for
corrections and emits compaction events; **`readonly_verified` false for all**
until the negative tests in T5 pass (Codex additionally needs host sandbox
verification).

## 9. Error codes

`room_closed`, `room_closing`, `not_member`,
`worktree_gone`, `stale_generation`, `stale_rev`, `snapshot_required`, `spawn_limit`,
`invalid_answer`, `conflict`, `unauthorized`,
`forbidden`, `depth_exceeded`, `already_resolved`, `already_withdrawn`,
`agent_not_active`, `invalid_transition`, `already_terminal`, `invalid_request`, `not_found`,
`agent_has_running_commands`,
`invalid_csrf`, `invalid_credentials`, `rate_limited`, `project_archived`,
`docker_only`, `scope_mismatch`, `checkout_scope_mismatch`. docs/api.md lists
the codes of each route. Each documented as retryable or not.

## 10. Idle-profile warmup

`warmup_mode` and `warmup_schedule` are owner settings. The token-copy
refresher scans persisted usage snapshots for inactive, unpinned, unlinked
profiles with no active session window. It uses the same account lock,
spend-once journal, and rotated-credential commit as refresh, but never
forces an access token to expire. One-hour attempt times persist separately
from credentials.
