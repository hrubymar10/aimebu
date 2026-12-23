// Import-free: scripts/test-inbox-model.cjs runs this module in a vm.

// The server cuts a long draft off with an ellipsis, which leaves invalid JSON; the text of its "body" fields is still there.
function salvageBodies(text) {
  const bodies = [];
  for (const match of text.matchAll(/"body"\s*:\s*"((?:[^"\\]|\\.)*)/g)) {
    let body = match[1];
    try { body = JSON.parse(`"${body}"`); } catch { body = body.replace(/\\n/g, '\n').replace(/\\"/g, '"').replace(/\\\\/g, '\\'); }
    if (body.trim()) bodies.push(body.trim());
  }
  return bodies;
}

// Nothing the human reads in the Inbox may be raw JSON. A string that is JSON is turned into a short plain summary
// (the message text when it has one, else a few "label: value" lines); the raw record is behind the debug inspector.
export function humanize(value) {
  if (typeof value !== 'string') return value == null ? '' : String(value);
  const text = value.trim();
  if (!/^[{[]/.test(text)) return value;
  let data;
  try { data = JSON.parse(text); } catch {
    const salvaged = salvageBodies(text);
    return salvaged.length ? salvaged.join('\n\n') : 'The details are incomplete. Open the debug inspector for the raw record.';
  }
  const messages = Array.isArray(data) ? data : data?.messages || [data];
  const bodies = messages.map(entry => entry?.body || entry?.text || entry?.content || entry?.message).filter(entry => typeof entry === 'string' && entry.trim());
  if (bodies.length) return bodies.join('\n\n');
  const lines = [];
  const visit = (node, label, depth) => {
    if (depth > 3 || lines.length >= 4 || node == null) return;
    if (Array.isArray(node)) { for (const entry of node) visit(entry, label, depth + 1); return; }
    if (typeof node === 'object') { for (const [key, entry] of Object.entries(node)) visit(entry, key.replaceAll('_', ' '), depth + 1); return; }
    lines.push(`${label || 'Detail'}: ${typeof node === 'boolean' ? (node ? 'yes' : 'no') : node}`);
  };
  visit(data, '', 0);
  return lines.join(' · ') || 'No readable details. Open the debug inspector for the raw record.';
}

// A card's heading is one short line; an agent's question is often a whole message (paragraphs, a list, code). The heading is its
// first line, or that line's first sentence when the line is long; whatever follows is the body, which the card renders as Markdown.
// A long first line with no sentence break is cut at a word and the body repeats the whole text, so nothing is ever dropped.
const TITLE_MAX = 120;
export function questionParts(value) {
  const text = humanize(value).replace(/\r\n?/g, '\n').trim();
  const heading = line => line.replace(/^#{1,6}\s+/, '').trim();
  const newline = text.indexOf('\n');
  const first = newline < 0 ? text : text.slice(0, newline).trim(), rest = newline < 0 ? '' : text.slice(newline + 1).trim();
  if (first.length <= TITLE_MAX) return { title: heading(first), body: rest };
  const sentence = first.slice(0, TITLE_MAX + 1).match(/^(.{20,}?[.!?:])(?=\s)/);
  if (sentence) return { title: heading(sentence[1]), body: [first.slice(sentence[1].length).trim(), rest].filter(Boolean).join('\n') };
  const cut = first.lastIndexOf(' ', TITLE_MAX);
  return { title: `${heading(first.slice(0, cut > 40 ? cut : TITLE_MAX))}…`, body: text };
}

export function readablePreview(raw) {
  if (!raw) return '';
  const value = raw.trim();
  if (!/^[{[]/.test(value)) return value;
  try {
    const data = JSON.parse(value);
    const messages = Array.isArray(data) ? data : data.messages || [data];
    const bodies = messages.map(message => message?.body || message?.text || message?.content).filter(text => typeof text === 'string' && text.trim());
    return bodies.length ? bodies.join('\n\n') : 'The reply draft contains no readable text. View the room for context.';
  } catch {
    const salvaged = salvageBodies(value);
    return salvaged.length ? salvaged.join('\n\n') : 'The reply draft is incomplete. View the room for context.';
  }
}

export function readableReport(report) {
  if (typeof report === 'string') {
    try { report = JSON.parse(report); } catch { return 'The diagnostic details could not be displayed.'; }
  }
  const lines = [];
  function visit(value, label, depth = 0) {
    if (depth > 3 || lines.length >= 30) return;
    if (Array.isArray(value)) { for (const entry of value) visit(entry, label, depth + 1); return; }
    if (value && typeof value === 'object') { for (const [key, entry] of Object.entries(value)) visit(entry, key.replaceAll('_', ' '), depth + 1); return; }
    if (value == null) return;
    lines.push(`${label || 'Detail'}: ${typeof value === 'boolean' ? value ? 'Yes' : 'No' : value}`);
  }
  visit(report, 'Detail');
  return lines.join('\n') || 'No diagnostic details available.';
}

// Why a reply was held, in a sentence. A reason we know needs no technical error after it (that is in the raw record).
export function deliveryEvidence(item) {
  const known = {
    room_closed: 'The room was archived before this reply could be posted.',
    correction_unavailable: 'The agent could not repair its reply, which did not pass validation.',
    invalid_after_correction: 'The revised reply still did not pass validation.',
  };
  const error = item.delivery_error && /^[{[]/.test(item.delivery_error.trim())
    ? 'The reply did not pass validation.' : item.delivery_error;
  // A validation failure carries the actual reason, so the person can see what to fix; a closed room needs none.
  if (item.held_reason === 'correction_unavailable' || item.held_reason === 'invalid_after_correction') {
    return [known[item.held_reason], error && error !== 'The reply did not pass validation.' ? `Reason: ${error}` : ''].filter(Boolean).join(' ');
  }
  if (known[item.held_reason]) return known[item.held_reason];
  // The server words this reason as sentences already; a code in front of it would only glue the two together.
  if (item.held_reason === 'not_member' && error) return error;
  const reason = item.held_reason?.replaceAll('_', ' ');
  return [reason, error].filter(Boolean).join(' ') || 'The reply was held; view the room for context.';
}

export const KIND_LABELS = { approval: 'Approval', question: 'Question', recovery: 'Recovery', delivery_failed: 'Delivery failed', usage_info: 'Usage notice', usage_limit: 'Usage limit', usage_alert: 'Usage alert', pool_change: 'Pool change', system_alert: 'System alert' };

const ARCHIVED = ['closed', 'closing'];

export const resolvedItems = items => (items || []).filter(item => item.kind === 'delivery_failed' && item.can_decide && ARCHIVED.includes(item.room_lifecycle));

// Usage alerts keep the same ID while a limit guard hides and releases them; an escalation, a new reset cycle or another account
// produces a new ID. The browser remembers every announced ID in memory for this page session, independent of the bounded
// sessionStorage history (newest 100 per signed-in user and server), so eviction cannot replay unchanged open alerts or guard
// hide/release cycles. A reload retains only those newest 100, so an older alert that reappears after a reload may announce once.
// Identity is always the server ID, never the display text.
export const USAGE_ALERT_SEEN_LIMIT = 100;
export const usageAlertSeenKey = (user, server) => `aimebu2:usage-alert-seen:${encodeURIComponent(String(user || ''))}:${encodeURIComponent(String(server || ''))}`;
export function storedUsageAlertIDs(text) {
  if (!text) return [];
  try {
    const list = JSON.parse(text);
    return Array.isArray(list) ? list.filter(id => typeof id === 'string').slice(-USAGE_ALERT_SEEN_LIMIT) : [];
  } catch { return []; }
}
export function nextUsageAlertIDs(seen, fresh) {
  const previous = Array.isArray(seen) ? seen : [];
  const added = Array.isArray(fresh) ? fresh : [];
  if (!added.length) return previous;
  const next = [...previous.filter(id => !added.includes(id)), ...added];
  return next.length > USAGE_ALERT_SEEN_LIMIT ? next.slice(next.length - USAGE_ALERT_SEEN_LIMIT) : next;
}

export const bulkLabel = count => `Dismiss all resolved (${count})`;

export function countView(count) {
  return { text: String(count), hidden: !count, name: count ? `Inbox, ${count} waiting` : 'Inbox', title: count ? `(${count}) aimebu` : 'aimebu' };
}

export function groupItems(items) {
  const groups = new Map();
  for (const item of items) { const key = `${item.project_id}/${item.room_id}`; if (!groups.has(key)) groups.set(key, []); groups.get(key).push(item); }
  return [...groups].map(([key, list]) => ({ key, items: list }));
}

// A card is drawn again, not updated in place, when what it shows changes under the same id.
export function cardKey(item) {
  if (item.kind === 'usage_alert') return `${item.id}|${item.question}`;
  if (item.kind === 'recovery' || item.kind === 'delivery_failed') return `${item.id}|${item.rev}|${item.room_lifecycle || ''}`;
  return item.id;
}

// A pool change's list: each affected agent counted once under its own room, "<room>: leader, 2 workers"; never an agent id.
export function poolGroups(agents) {
  const rooms = new Map();
  for (const agent of agents || []) {
    const key = agent.room_id || '';
    if (!rooms.has(key)) rooms.set(key, { room: agent.room_title || 'Room', roles: new Map() });
    const roles = rooms.get(key).roles, label = (agent.role_label || agent.role_key || 'agent').toLowerCase();
    roles.set(label, (roles.get(label) || 0) + 1);
  }
  return [...rooms.values()].map(({ room, roles }) => ({ room, text: [...roles].map(([label, count]) => (count === 1 ? label : `${count} ${label}s`)).join(', ') }));
}

export const POOL_CHOICES = [['Respawn on the pool model', 'respawn', 'refresh', 'btn btn-primary'], ['Keep the current model', 'keep', 'check', 'btn']];

// A recovery item's Abandon comes with Abandon and stop (the same, then the agent is stopped, in one step).
export function decisionOptions(item) {
  const options = baseDecisionOptions(item);
  if (item.kind === 'usage_limit' || item.kind === 'usage_info') return options;
  return options.flatMap(option => (option[1] === 'abandon' ? [option, ['Abandon and stop', 'abandon_stop']] : [option]));
}

const plural = (count, word) => `${count} ${word}${count === 1 ? '' : 's'}`;

// The confirmation an Abandon or an Abandon and stop asks for: how many queued notes it withdraws and in how many rooms (counted by the server
// when the item was read), and that the agent will be stopped. Null for any other choice: nothing is asked.
export function abandonConfirm(item, choice) {
  if (item.kind === 'usage_limit' || choice !== 'abandon' && choice !== 'abandon_stop') return null;
  if (item.kind === 'usage_info') return { confirm: 'Abandon', message: 'Withdraw requests?' };
  const notes = item.withdraw_notes || 0, rooms = item.withdraw_rooms || 0;
  const withdraws = notes ? `This withdraws ${plural(notes, 'queued note')} in ${plural(rooms, 'room')}.` : 'No queued notes are withdrawn.';
  if (choice === 'abandon') return { title: 'Abandon', confirm: 'Abandon', message: `Abandon this recovery? ${withdraws}` };
  return { title: 'Abandon and stop', confirm: 'Abandon and stop', message: `Abandon this recovery and stop the agent? ${withdraws} The agent will be stopped.` };
}

function baseDecisionOptions(item) {
  if (item.kind === 'usage_info') return [['Retry now', 'retry'], ['Abandon', 'abandon']];
  if (item.kind === 'usage_limit') return (item.options || []).map(label => [label, label.startsWith('Continue:') ? 'continue' : 'abandon']);
  if (item.recovery_phase === 'quiescence_wait') return [['Override', 'override'], ['Abandon', 'abandon']];
  if (item.recovery_phase === 'broken_session') return [['Restart', 'restart'], ['Abandon', 'abandon']];
  if (item.recovery_phase === 'answer_held') return [['Retry', 'retry'], ['Abandon', 'abandon']];
  // A turn that failed before it did anything has nothing to resume: Retry is the one way on.
  if (item.turn_id && item.definite_failure) return [['Retry', 'retry'], ['Abandon', 'abandon']];
  return item.turn_id ? [['Resume', 'resume'], ['Retry', 'retry'], ['Abandon', 'abandon']] : [['Continue', 'continue'], ['Abandon', 'abandon']];
}

// A warning under the decisions, only where an offered choice can repeat an action: the override of a wait for an old process, and the
// resume or retry of a turn. Every other kind (a question, a provider limit, whose Retry only resumes the paused turns) and every other
// phase (a broken session restarts, a held answer retries without a resume) stays silent or names only what the card actually offers.
export const retryWarning = item => (item.kind !== 'recovery' ? ''
  : item.recovery_phase === 'quiescence_wait' ? 'The old process may still be running. Override can overlap it and repeat an action.'
  : item.recovery_phase === 'broken_session' ? ''
  : !decisionOptions(item).some(([, choice]) => choice === 'resume' || choice === 'retry') ? ''
  : item.turn_id && item.start_failure ? 'The harness did not run. Retry is safe once the start problem is fixed.'
  : item.turn_id && item.definite_failure ? 'Retry is safe: the turn failed before it did anything. It fails the same way until the cause is fixed.'
  : decisionOptions(item).some(([, choice]) => choice === 'resume') ? (item.turn_id ? 'Resume may repeat an action if the diagnostic missed an effect. Retry repeats the task.' : '')
  : 'Retry repeats the task.');

// What the harness said went wrong, as a sentence, with the raw output kept apart: a recovery card shows `text` and folds `raw` behind a
// details toggle. Null when the harness gave no sentence of its own.
export function recoveryResult(item) {
  if (item.kind !== 'recovery' || !item.result_text) return null;
  return { text: humanize(item.result_text), raw: humanize(item.evidence || '') };
}

// One line of what went wrong, for the top of a recovery card, taken from the raw text a harness left when it gave no sentence of its own: the exit
// code the process ended with, and the harness's own words from the JSON result inside the output when there are some; else the first line of the
// text, cut short. The whole text goes behind the card's Details.
export function evidenceSummary(text) {
  const clean = String(text || '').trim();
  if (!clean) return '';
  const exit = /^Process exited with code (-?\d+)/i.exec(clean);
  let cause = '';
  const result = /"result"\s*:\s*"((?:[^"\\]|\\.)*)"/.exec(clean);
  if (result) { try { cause = JSON.parse(`"${result[1]}"`); } catch { cause = result[1]; } cause = cause.replace(/\s+/g, ' ').trim(); }
  const cut = (value, length) => (value.length > length ? `${value.slice(0, length - 1).trimEnd()}…` : value);
  if (exit) return cause ? `The agent's process exited with code ${exit[1]}: ${cut(cause, 160)}` : `The agent's process exited with code ${exit[1]}.`;
  if (cause) return cut(cause, 200);
  return cut(clean.split('\n').find(line => line.trim()).trim().replace(/\s+/g, ' '), 200);
}

// What a recovery card says: `summary` is the line shown first (the harness's sentence when it gave one, else a line made from its output, else what
// is known about the turn), and `details` are the labelled texts folded behind the card's Details (the raw output when it says more than the summary,
// and the diagnostic report), so the decision is on screen without scrolling past a wall of output.
export function recoveryView(item) {
  const result = recoveryResult(item);
  const evidence = humanize(item.evidence || '');
  const details = [];
  let summary;
  if (result) {
    summary = result.text;
    if (result.raw) details.push({ label: 'Raw output', text: result.raw });
  } else {
    summary = evidenceSummary(evidence) || evidenceText(item);
    if (evidence && evidence.trim() !== summary) details.push({ label: 'Output', text: evidence });
  }
  if (item.diagnostic_report) details.push({ label: 'Diagnostic report', text: readableReport(item.diagnostic_report) });
  return { summary, details };
}

export function evidenceText(item) {
  const result = recoveryResult(item);
  if (result) return result.text;
  return humanize((item.kind === 'delivery_failed' && deliveryEvidence(item)) || item.evidence || (item.kind === 'delivery_failed' ? 'The reply was held; view the room for context.'
    : item.diagnostic_report ? 'A diagnostic report is available below.' : item.turn_exec === 'lost' ? 'The previous process may still be running; no diagnostic was run.' : 'No diagnostic report is available yet.'));
}

export const boundaryText = item => humanize(`Requested by ${item.boundary_requester} · Machine ${item.boundary_machine} · Folder ${item.boundary_path}`);

// The open items a bulk Retry may cover: a recovery or a held reply this person can decide, whose decision row offers Retry — a
// failed turn, or a held answer. Cards whose only ways on are Override, Restart or Continue (nothing to send again) are never
// selected, and a provider limit's Retry (the paused turns continue) is not the bulk run's Retry either.
export function retryableItems(items) {
  return (items || []).filter(item => (item.kind === 'recovery' || item.kind === 'delivery_failed') && item.can_decide !== false
    && decisionOptions(item).some(([, choice]) => choice === 'retry'));
}

// Why an item failed, as one key the bulk Retry groups by: the harness's own sentence when it gave one (two agents that failed the
// same way read the same sentence), else the phase the server stored (a held answer), else the kind. Cards with no way to Retry
// were already dropped by retryableItems, so a group never mixes a Restart-only card into a Retry run.
export function retryCauseKey(item) {
  const sentence = typeof item.result_text === 'string' ? item.result_text.trim() : '';
  if (sentence) return sentence;
  return item.recovery_phase || item.kind;
}

// The open retryable items grouped by cause, as entries of {key, items}; groups of one are left out, so the bulk bar only offers a
// same-cause run when at least two open items share it.
export function retryGroups(items) {
  const groups = new Map();
  for (const item of retryableItems(items)) {
    const key = retryCauseKey(item);
    if (!groups.has(key)) groups.set(key, []);
    groups.get(key).push(item);
  }
  return [...groups].filter(([, list]) => list.length > 1).map(([key, list]) => ({ key, items: list }));
}

// The confirmation a bulk Retry asks for: which agents it sends the work to, and what that does. The names are the slugs the server
// put on the items, each agent named once however many of its items are in the run.
export function retryConfirm(items) {
  const list = items || [];
  const names = [...new Set(list.map(item => item.requester_name).filter(Boolean))];
  const unnamed = list.filter(item => !item.requester_name).length;
  const who = [...names, ...(unnamed ? [`${unnamed} agent${unnamed === 1 ? '' : 's'}`] : [])].join(', ') || '0 agents';
  return { title: 'Retry all', confirm: `Retry ${list.length}`, message: `Send the failed work again to ${who}? Each agent's task runs once more on a new turn.` };
}
