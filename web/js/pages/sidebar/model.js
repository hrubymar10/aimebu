// What the room list shows and in which order, as plain functions of the projects and rooms: the order of projects and rooms, the unread badge of
// a row, the read marks and the tree of rows. No DOM: the page draws what this decides.
//
// Projects are ordered by the chosen sort: name, latest activity, or the person's own manual order (nothing is pinned). Rooms inside
// a project follow the same sort, except that a project's home room always leads and "manual" leaves them in the order the server
// lists them. When direct messages share the list, they use the same top-level order and can also be moved.
export const SORTS = [['name', 'By name'], ['activity', 'By latest activity'], ['manual', 'Manual']];
export const DEFAULT_SORT = 'manual';
export const DEFAULT_DM_SECTION = true;

const byName = (a, b) => String(a.name ?? a.title ?? '').localeCompare(String(b.name ?? b.title ?? ''), undefined, { numeric: true, sensitivity: 'base' });
const latest = (a, b) => String(b.last_activity_at || '').localeCompare(String(a.last_activity_at || ''));

// The newest activity among a project's rooms, '' for a project with none.
export function projectActivity(project, rooms) {
  let newest = '';
  for (const room of rooms) if (room.project_id === project.id && room.kind !== 'dm' && (room.last_activity_at || '') > newest) newest = room.last_activity_at;
  return newest;
}

// `projects` arrive in creation order. `manual` is the saved list of project ids; ids it does not know (new projects) follow the
// known ones in creation order, and ids that no longer exist are ignored.
const rankOf = manual => { const rank = new Map(manual.map((id, index) => [id, index])); return id => rank.has(id) ? rank.get(id) : Infinity; };
export function orderProjects(projects, rooms, sort, manual = []) {
  const rank = rankOf(manual);
  const position = new Map(projects.map((project, index) => [project.id, index]));
  const activity = new Map(projects.map(project => [project.id, projectActivity(project, rooms)]));
  const compare = sort === 'name' ? byName
    : sort === 'activity' ? (a, b) => (activity.get(b.id) || '').localeCompare(activity.get(a.id) || '') || byName(a, b)
      : (a, b) => rank(a.id) - rank(b.id);
  return [...projects].sort((a, b) => {
    const order = compare(a, b);
    return (order && !Number.isNaN(order) ? order : 0) || position.get(a.id) - position.get(b.id);
  });
}

// Every project id in manual order: what a move edits (ids the saved order does not know follow it, in creation order).
export function manualSequence(projects, manual = []) {
  const rank = rankOf(manual), position = new Map(projects.map((project, index) => [project.id, index]));
  return [...projects].sort((a, b) => (rank(a.id) - rank(b.id) || 0) || position.get(a.id) - position.get(b.id)).map(project => project.id);
}

// Rooms that are not nested under a project row, or the rooms nested under one (home room first, then the sort).
export function orderRooms(rooms, sort) {
  const compare = sort === 'name' ? byName : sort === 'activity' ? latest : () => 0;
  return [...rooms].sort((a, b) => (a.kind === 'home' ? 0 : 1) - (b.kind === 'home' ? 0 : 1) || compare(a, b));
}

// A routing room key is the default `routing` or a named track `routing-<name>`.
export const isRoutingRoomKey = key => key === 'routing' || (typeof key === 'string' && key.startsWith('routing-'));

// A project's system rooms: general, the routing room and any other flow room (advice, ...), as the server's `purpose` and `team_flow_room_key` say.
// They lead a project's rooms in that fixed order: general, routing, then the other flow rooms; task and research rooms follow in their own order.
export function systemRank(room) {
  if (room.kind === 'dm' || room.kind === 'home') return -1;
  // The server marks routing and advice rooms with purpose general too, so the general flow key must win before them.
  if (room.team_flow_room_key === 'general') return 0;
  if (isRoutingRoomKey(room.team_flow_room_key)) return 1;
  if (room.team_flow_room_key) return 2;
  return room.kind === 'lobby' || room.purpose === 'general' ? 0 : -1;
}

// The whole manual order after `id` moves one step up (-1) or down (+1).
export function moveProject(projects, manual, id, delta) {
  const sequence = manualSequence(projects, manual);
  const target = sequence[sequence.indexOf(id) + delta];
  return sequence.includes(id) && target ? placeProject(projects, manual, id, target, delta > 0) : manual;
}

// Moves `id` before (or after) `targetID` in the manual order.
export function placeProject(projects, manual, id, targetID, after) {
  const known = new Set(projects.map(project => project.id));
  if (!known.has(id) || !known.has(targetID) || id === targetID) return manual;
  const sequence = manualSequence(projects, manual).filter(other => other !== id);
  sequence.splice(sequence.indexOf(targetID) + (after ? 1 : 0), 0, id);
  return sequence;
}

// The shared top-level order uses project ids and direct-message room ids. New chats lead a manual list; new projects retain their existing place at the end.
export function orderTopLevel(projects, direct, rooms, sort, manual = []) {
  const items = [...projects, ...direct];
  if (sort === 'name') return items.sort(byName);
  if (sort === 'activity') return items.sort((a, b) => latest({ last_activity_at: a.kind === 'dm' ? a.last_activity_at : projectActivity(a, rooms) }, { last_activity_at: b.kind === 'dm' ? b.last_activity_at : projectActivity(b, rooms) }) || byName(a, b));
  const rank = rankOf(manual), newChats = direct.filter(room => !manual.includes(room.id)).sort(activityOrder);
  const newChatRank = new Map(newChats.map((room, index) => [room.id, index - newChats.length]));
  const original = new Map(items.map((item, index) => [item.id, index]));
  return items.sort((a, b) => {
    const position = item => newChatRank.has(item.id) ? newChatRank.get(item.id) : rank(item.id);
    return position(a) - position(b) || original.get(a.id) - original.get(b.id);
  });
}

// An edit covers only the rows currently shown. Keep known hidden and archived ids in place, but drop deleted rows.
export function mergeTopLevelOrder(previous, visible, known) {
  const shown = new Set(visible);
  let index = 0;
  const merged = previous.filter(id => known.has(id)).map(id => shown.has(id) ? visible[index++] : id);
  return [...merged, ...visible.slice(index)];
}

export function placeTopLevel(sequence, id, targetID, after) {
  if (!sequence.includes(id) || !sequence.includes(targetID) || id === targetID) return sequence;
  const next = sequence.filter(other => other !== id);
  next.splice(next.indexOf(targetID) + Number(after), 0, id);
  return next;
}

// The unread badge of a room row. Only a project's home room and a direct message carry one, and each counts only its own unread messages, folded
// or not (no sum over the rooms nested under a home row). Every other room, at any depth (general, routing, advice, task and research rooms),
// shows none: what happens there is told by its status and by the bell badge of Inbox items that wait on the person. The open room counts as read.
export const tracksStatus = room => room.kind === 'task' && room.purpose !== 'general' && !isRoutingRoomKey(room.team_flow_room_key);
export function roomUnread(room, activeID) {
  if (room.id === activeID || room.lifecycle === 'closed') return 0;
  if (room.kind !== 'home' && room.kind !== 'dm') return 0;
  return Math.max(0, room.unread_count || 0);
}

// What the pill shows: the count, capped at 999+ so a busy room's badge cannot keep growing across the row (the beta.4 review's Q4).
// The row's title and accessible name still say the real count.
export const unreadDisplay = count => (count > 999 ? '999+' : String(count));

// Whether a child room holds a message that names the person or replies to them (`unread_addressed`): its row shows a small mention dot, since a child
// shows no count. A home row and a direct message have their own bubble and need no dot; the open room and an archived room count as read.
export function roomMentioned(room, activeID) {
  if (room.id === activeID || room.lifecycle === 'closed' || room.kind === 'home' || room.kind === 'dm') return false;
  return (room.unread_addressed || 0) > 0;
}

// What kind of room a row is, as the server's `kind`, `purpose` and `agent_chat` say, never guessed from who is in it: the glyph (an icon-mask name) and the tooltip.
export function roomType(room) {
  if (room.kind === 'home') return { key: 'home', icon: 'house', label: 'Project home room' };
  if (room.kind === 'dm') return room.agent_chat ? { key: 'agent-chat', icon: 'switch', label: 'Chat between agents' } : { key: 'dm', icon: 'human', label: 'Direct message' };
  if (isRoutingRoomKey(room.team_flow_room_key)) return { key: 'routing', icon: 'route', label: 'Routing room' };
  if (room.kind === 'lobby' || room.purpose === 'general') return { key: 'general', icon: 'hash', label: 'General room' };
  if (room.purpose === 'research') return { key: 'research', icon: 'search', label: 'Research room' };
  return { key: 'task', icon: 'list-checks', label: 'Task room' };
}

// The small status a task or research room shows instead of a count; null for any other room (and an archived one). Closing comes first, then a person
// being waited on (an open attention item, seen or not), then an agent working (a pending or running turn, or a running long command), then an agent that
// finished with a message for this person they have not seen (`finished_unseen`, from their read cursor). What is left is idle; a research room that
// has been written in reads as done (the server has no separate report-delivered mark, so it is the quiet room after the work).
// A room whose work is a running long command (`run_command`) says "working" like any working room: a long label covered the room's name, so the
// command goes in the tooltip instead (the title names the command, how long it has been running and its place in the shared test queue when it
// waits in one).
export function roomStatus(room) {
  if (!tracksStatus(room) || room.lifecycle === 'closed') return null;
  if (room.lifecycle === 'closing') return { key: 'closing', label: 'Closing…', title: 'This room is closing' };
  if ((room.attention_open || 0) > 0) return { key: 'waiting', label: 'Waiting', title: 'Waiting for a person: an item needs an answer' };
  const command = (room.running_commands || [])[0];
  if (command) return { key: 'working', label: 'working', title: runningTitle(command) };
  if (room.working) return { key: 'working', label: 'working', title: 'An agent in this room is working' };
  if (room.finished_unseen) return { key: 'finished', label: 'Finished', title: 'An agent finished and left a message for you that you have not seen yet' };
  if (room.purpose === 'research' && (room.user_message_count || 0) > 0) return { key: 'done', label: 'Done', title: 'Quiet: no agent is working here' };
  return { key: 'idle', label: 'Idle', title: 'Nothing is running in this room' };
}

// How long a command has been running, as the agent card spells an age: M:SS under an hour, whole hours, whole days.
function commandAge(ms) {
  const total = Math.max(0, Math.floor(Number(ms) / 1000) || 0);
  if (total < 3600) return `${Math.floor(total / 60)}:${String(total % 60).padStart(2, '0')}`;
  if (total < 86400) return `${Math.floor(total / 3600)}h`;
  return `${Math.floor(total / 86400)}d`;
}

// What a running command says on hover: the command, how long it has been running, and its place in the shared test queue
// (`Test queue #N`) while scripts/test-lock.sh prints that it waits. A command with no confirmed start says only what it is.
export function runningTitle(command, now = Date.now()) {
  const lines = [String(command?.cmd || '').trim()];
  const started = Date.parse(command?.started_at || '');
  if (Number.isFinite(started)) lines.push(`running for ${commandAge(now - started)}`);
  if ((command?.queue || 0) > 0) lines.push(`Test queue #${command.queue}`);
  return lines.filter(Boolean).join('\n');
}

// The project indicator counts rooms, except that its working number counts agents (`working_agents` summed over the rooms, `workingAgents`). Keep the same
// priority as its own status display when several flags describe one room. Each
// count also keeps the rooms it names, in list order, so the pill's tooltip can
// name them and a click can open the first.
export function projectStatusCounts(projectID, rooms, pending = false) {
  if (pending) return null;
  const counts = { needs: 0, waiting: 0, working: 0, workingAgents: 0, rooms: { needs: [], waiting: [], working: [] } };
  for (const room of rooms) {
    if (room.project_id !== projectID || !tracksStatus(room) || room.lifecycle !== 'open') continue;
    const kind = room.finished_unseen || (room.attention_open || 0) > 0 ? 'needs' : room.gate === 'paused' ? 'waiting' : room.working ? 'working' : '';
    if (!kind) continue;
    if (kind === 'working') counts.workingAgents += Math.max(1, room.working_agents || 0); // a working room names at least the one agent that made it so
    counts[kind]++;
    counts.rooms[kind].push(room);
  }
  return counts;
}

export function memoProjectStatusCounts() {
  const cache = new Map();
  return (projectID, rooms, pending = false) => {
    if (pending) { cache.delete(projectID); return null; }
    const own = [];
    for (const room of rooms) if (room.project_id === projectID && tracksStatus(room)) own.push(room);
    const signature = own.map(room => `${room.id}:${room.lifecycle}:${!!room.finished_unseen}:${(room.attention_open || 0) > 0}:${room.gate}:${!!room.working}:${room.working_agents || 0}:${room.running_commands?.map(c => `${c.id}:${c.queue || 0}`).join(',') || ''}:${room.title}`).join('|');
    const previous = cache.get(projectID);
    if (previous?.signature === signature) return previous.counts;
    const next = projectStatusCounts(projectID, own);
    cache.set(projectID, { signature, counts: next });
    return next;
  };
}

// Sends read marks with at most one request per room in flight. A mark asked for while one is in flight is kept (the
// highest seq wins; 0 means the room's newest) and sent when the first one settles, if it goes further than that one.
// reset() (sign-out) forgets everything, and a request from before it neither re-issues nor reports its result.
// idle(roomID) answers a promise that settles once nothing is in flight or queued for the room, so a mark that moves the cursor back (mark unread)
// is sent after any mark forward that was already on its way, and the server applies them in that order.
export class ReadMarker {
  constructor(post) { this.post = post; this.generation = 0; this.inFlight = new Map(); this.wanted = new Map(); this.waiters = new Map(); }
  reset() { this.generation++; this.inFlight.clear(); this.wanted.clear(); for (const list of this.waiters.values()) for (const done of list) done(); this.waiters.clear(); }
  idle(roomID) {
    if (!this.inFlight.has(roomID)) return Promise.resolve();
    return new Promise(done => this.waiters.set(roomID, [...(this.waiters.get(roomID) || []), done]));
  }
  settle(roomID) { if (this.inFlight.has(roomID)) return; const list = this.waiters.get(roomID) || []; this.waiters.delete(roomID); for (const done of list) done(); }
  mark(roomID, seq, onState) {
    const further = (a, b) => a === 0 ? b !== 0 : b !== 0 && a > b;
    if (this.inFlight.has(roomID)) {
      const sent = this.inFlight.get(roomID), wanted = this.wanted.get(roomID);
      if (further(seq, sent) && (!wanted || further(seq, wanted.seq))) this.wanted.set(roomID, { seq, onState });
      return;
    }
    const generation = this.generation;
    this.inFlight.set(roomID, seq);
    Promise.resolve().then(() => this.post(roomID, seq)).then(state => { if (generation === this.generation) onState?.(state); }, () => {}).finally(() => {
      if (generation !== this.generation) return;
      this.inFlight.delete(roomID);
      const next = this.wanted.get(roomID); this.wanted.delete(roomID);
      if (next && further(next.seq, seq)) this.mark(roomID, next.seq, next.onState);
      this.settle(roomID);
    }).catch(() => {}); // an onState that throws must not surface as an unhandled rejection
  }
}

export const AGENT_CHAT_PROJECT = 'prj_agentdm';

// Whether a room shows under the text typed in the filter: its title or its project's name contains it.
export function matchesRoom(room, filter, projects) {
  const text = filter.trim().toLocaleLowerCase();
  return !text || (room.title || '').toLocaleLowerCase().includes(text) || (projects.get(room.project_id)?.name || '').toLocaleLowerCase().includes(text);
}

export const activityOrder = (a, b) => (b.last_activity_at || '').localeCompare(a.last_activity_at || '');

// The rows that close a project's room tree: its archived rooms (narrowed by the project's own archive search) and its hidden ones.
function tailOf(project, all, archiveFilter) {
  const closed = all.filter(room => room.project_id === project.id && !room.hidden && room.lifecycle === 'closed' && room.kind !== 'dm');
  const hidden = all.filter(room => room.project_id === project.id && room.hidden);
  const nodes = [];
  if (closed.length) {
    const text = (archiveFilter.get(project.id) || '').trim().toLocaleLowerCase();
    nodes.push({ kind: 'archived', project, count: closed.length, rooms: text ? closed.filter(room => (room.title || '').toLocaleLowerCase().includes(text)) : closed });
  }
  if (hidden.length) nodes.push({ kind: 'hidden', project, rooms: hidden });
  return nodes;
}

// The tree of rows the list draws. `state` is { projects: Map, rooms: Map, filter, sort, manual, collapsed: Set, active, archiveFilter: Map, offers }.
// Every row is a view: { room, nest, chip, controls, children, tail, collapsible, collapsed, unread, mention }.
export function treeOf(state) {
  const { projects, rooms, filter, sort, manual, collapsed, active, archiveFilter, offers } = state;
  const splitDMs = state.splitDMs !== false;
  // The open room counts as read, unless the person marked it unread (`held`): then it shows its count and dot like any other until they leave it.
  const counted = countedActive(active, state.held);
  // While the lists are still arriving (`pending`: projects with no list yet), a project is drawn as a placeholder in its place, and the projects that
  // would be folded the first time they are seen are drawn folded now (`provisional`, without saving it), so what lands later does not reflow the list:
  // the project holding the room the app means to open (`expected`) stays open.
  const pending = state.pending || new Set(), provisional = !!state.provisional, seen = state.seen || new Set(), expected = state.expected || '';
  const archivedProjects = [...projects.values()].filter(project => project.archived_at && !pending.has(project.id));
  const live = [...projects.values()].filter(project => !project.archived_at), many = live.length > 1;
  const all = [...rooms.values()].filter(room => !projects.get(room.project_id)?.archived_at), filtering = !!filter.trim();
  const shown = all.filter(room => !room.hidden && room.lifecycle !== 'closed' && matchesRoom(room, filter, projects));
  const direct = shown.filter(room => room.kind === 'dm').sort(activityOrder);
  const ordinary = shown.filter(room => room.kind !== 'dm');
  const homes = new Map();
  for (const room of all) if (room.kind === 'home' && room.lifecycle !== 'closed' && !room.hidden && !homes.has(room.project_id)) homes.set(room.project_id, room.id);
  // The hierarchy is one level: every room except a home room and a chat sits directly under its project's home row, whatever its parent_id says.
  const displayParentID = room => room.kind !== 'home' && room.kind !== 'dm' ? homes.get(room.project_id) || '' : '';
  const tails = new Map(live.map(project => [project.id, filtering ? [] : tailOf(project, all, archiveFilter)]));
  const collapsible = new Set(), nested = new Set(), holdsActive = new Set(), tailed = new Set();
  // The open room and everything above it, however deep and whether or not the rooms in between are shown (archived or hidden ones count too).
  const holders = new Set();
  const focus = active || (provisional ? expected : '');
  for (let room = focus && rooms.get(focus), guard = 0; room && guard < 64; room = rooms.get(displayParentID(room)), guard++) holders.add(room.id);
  if (focus) holders.add(focus);
  // A room nested under a project row (opts.nest) lists its open child rooms and gets an expander when it has any. Only the project-level rows take part in the first-seen folding (`collapsible`, `nested`, `holdsActive`).
  const view = (room, opts) => {
    const expands = opts.nest;
    let children = expands && room.lifecycle !== 'closed' ? orderRooms([...rooms.values()].filter(other => displayParentID(other) === room.id && other.lifecycle !== 'closed' && !other.hidden && other.kind !== 'dm' && matchesRoom(other, filter, projects)), sort) : [];
    // Under a project's home row the system rooms lead, then a divider, then the rest (the divider only when both groups are there).
    let divider = -1;
    if (opts.nest && room.kind === 'home') {
      const rank = other => { const value = systemRank(other); return value < 0 ? Infinity : value; };
      children = children.map((child, index) => ({ child, index })).sort((a, b) => rank(a.child) - rank(b.child) || a.index - b.index).map(item => item.child);
      const system = children.filter(child => systemRank(child) >= 0).length;
      if (system > 0 && system < children.length) divider = system;
    }
    const tail = opts.tail || [];
    const kids = children.length + tail.length;
    if (opts.nest) nested.add(room.id);
    if (opts.nest && holders.has(room.id)) holdsActive.add(room.id);
    if (opts.nest && kids) collapsible.add(room.id);
    const folded = kids > 0 && (collapsed.has(room.id) || (provisional && opts.nest && !seen.has(room.id) && !holders.has(room.id)));
    const childViews = children.map(child => view(child, { chip: false, nest: false }));
    // A folded row stands for the rooms under it for the mention dot only (never for a count): `below` says whether one of them is mentioned.
    const below = childViews.some(child => child.mentioned || child.below);
    return { room, nest: !!opts.nest, chip: !!opts.chip, controls: opts.controls || null, children: childViews, ...(divider > 0 ? { divider } : {}), tail, collapsible: expands && kids > 0, folded, unread: roomUnread(room, counted),
      mentioned: roomMentioned(room, counted), below, mention: roomMentioned(room, counted) || (folded && below) };
  };
  const place = (room, nest, extra) => {
    const tail = room.kind === 'home' && tails.get(room.project_id)?.length && !tailed.has(room.project_id) ? tails.get(room.project_id) : null;
    if (tail) tailed.add(room.project_id);
    return view(room, { chip: many, nest, tail, ...extra });
  };
  const sections = [];
  const ordered = splitDMs ? orderProjects(live, all, sort, manual) : orderTopLevel(live, direct, all, sort, manual);
  for (const [index, project] of ordered.entries()) {
    if (project.kind === 'dm') { sections.push({ ...leafView(project, counted, many), controls: sort === 'manual' && !filtering ? { first: index === 0, last: index === ordered.length - 1 } : null }); continue; }
    if (pending.has(project.id) && !filtering) { sections.push({ placeholder: true, project }); continue; }
    const roots = orderRooms(ordinary.filter(room => room.project_id === project.id && (filtering || !displayParentID(room))), sort);
    for (const room of roots) sections.push(place(room, !filtering, room.kind === 'home' && !filtering ? { controls: { first: index === 0, last: index === ordered.length - 1 } } : {}));
    // A project with no visible home room still gets its archived and hidden rows, after its rooms.
    if (!tailed.has(project.id)) sections.push(...tails.get(project.id).map(node => ({ tailOnly: true, node })));
  }
  const archivedShown = [];
  for (const project of archivedProjects) {
    const visible = [...rooms.values()].filter(room => room.project_id === project.id && !room.hidden);
    const matching = visible.filter(room => matchesRoom(room, filter, projects));
    const home = visible.find(room => room.kind === 'home');
    const own = (filtering && matching.length && home && !matching.includes(home) ? [home, ...matching] : matching)
      .sort((a, b) => (a.kind === 'home' ? 0 : 1) - (b.kind === 'home' ? 0 : 1) || (a.title || '').localeCompare(b.title || ''));
    if (!filtering || own.length) archivedShown.push({ project, rooms: own });
  }
  const text = filter.trim().toLocaleLowerCase();
  const joinable = (offers || []).filter(offer => !text || (offer.title || '').toLocaleLowerCase().includes(text));
  return { filtering, many, sections, noMatch: filtering && !shown.length && !archivedShown.length && !joinable.length && !pending.size ? `No rooms match “${filter.trim()}”.` : '', archived: archivedShown, direct: splitDMs ? direct : [], offers: joinable, collapsible, nested, holdsActive, closedProjects: live.filter(project => !all.some(room => room.project_id === project.id && room.lifecycle === 'closed' && !room.hidden && room.kind !== 'dm')).map(project => project.id) };
}

// A row with nothing under it (the rooms of a tail, an archived project's rooms, a direct message). `counted` is the room that counts as read for
// being open (countedActive).
export function leafView(room, counted, chip = false) {
  return { room, nest: false, chip, controls: null, children: [], tail: [], collapsible: false, folded: false, unread: roomUnread(room, counted), mentioned: roomMentioned(room, counted), below: false, mention: roomMentioned(room, counted) };
}

// The room whose unread count and mention dot are not drawn because it is open: the open room, except one the person marked unread (`held`).
export const countedActive = (active, held) => (active && active === held ? '' : active || '');

// What the context menu of a room row offers, by the room and what the person may do (`role` in its project, `archivedProject`). Mark as read when
// the room holds something unread (a count, or a message that addresses the person), else Mark unread; then the actions the row and the room
// settings already have: the settings, the notification level and the mute, a new task room, hiding it, and archiving, reopening or leaving it as
// the room settings allow (archive for an open task room, for the project's owner or an operator, as the archive quick command;
// reopen as the row's own button; leave for a chat between agents, which the server allows even in an archived project). An archived project is
// otherwise read-only: only the read marks, the settings, hiding and the person's own notification choices stay.
export function rowMenu(room, { role = '', archivedProject = false } = {}) {
  const open = !room.lifecycle || room.lifecycle === 'open';
  const unread = (room.unread_count || 0) > 0 || (room.unread_addressed || 0) > 0;
  const writer = role === 'owner' || role === 'operator';
  return {
    read: unread ? 'read' : 'unread',
    settings: room.kind === 'home' ? 'Project settings' : 'Room settings',
    notify: true,
    newRoom: !archivedProject && open && room.kind !== 'dm',
    hide: !room.hidden,
    archive: !archivedProject && open && room.kind === 'task' && writer,
    reopen: !archivedProject && room.lifecycle === 'closed',
    leave: !!room.agent_chat,
  };
}
