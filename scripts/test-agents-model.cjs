// The agent cards' pure rules (web/js/pages/agents/model.js), run in a vm.
'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const strip = text => text.replace(/^import .*\n/gm, '').replace(/^export /gm, '');
const source = strip(fs.readFileSync(path.join(__dirname, '..', 'web', 'js', 'time.js'), 'utf8')) +
  strip(fs.readFileSync(path.join(__dirname, '..', 'web', 'js', 'recovery-state.js'), 'utf8')) +
  strip(fs.readFileSync(path.join(__dirname, '..', 'web', 'js', 'pages', 'agents', 'model.js'), 'utf8'));
const context = vm.createContext({ Date, Number, Math, JSON, Map, Intl, Object, Array, String });
vm.runInContext(source + '\nglobalThis.api = { reconcile, stateBadge, stateDot, stateOf, activityOf, warmOf, dotOf, keepAliveOf, switchStatusOf, grantsOf, contextOf, liveOf, actionsOf, quickActionsOf, profileRows, outputStatus, outputFailure };', context);
const m = context.api;
const plain = value => JSON.parse(JSON.stringify(value));

// The class of the state badge and of the dot before the name: v1's where v1 has the state, v2's own for the rest (amber when paused or waiting for a
// decision, red when dead).
assert.deepEqual(['idle', 'working', 'paused', 'attention', 'error', 'stopped'].map(m.stateBadge), ['idle', 'thinking', 'paused', 'attention', 'error', 'stopped']);
assert.deepEqual(['idle', 'working', 'paused', 'attention', 'error', 'stopped', 'offline', 'unknown'].map(m.stateDot), ['active', 'active', 'stale', 'stale', 'dead', 'stopped', 'dead', 'offline'], 'a stopped agent is grey, not red (the beta.4 review Q7)');

// A refresh keeps the record it holds for an unchanged agent, and the whole map when nothing changed or moved.
const a = { id: 'a', name: 'ada', health_flags: [] }, b = { id: 'b', name: 'bert' };
const held = new Map([['a', a], ['b', b]]);
assert.equal(m.reconcile(held, [{ id: 'a', name: 'ada', health_flags: [] }, { id: 'b', name: 'bert' }]), held);
const changed = m.reconcile(held, [{ id: 'a', name: 'ada', health_flags: [] }, { id: 'b', name: 'bea' }]);
assert.notEqual(changed, held); assert.equal(changed.get('a'), a); assert.notEqual(changed.get('b'), b); assert.equal(changed.get('b').name, 'bea');
const moved = m.reconcile(held, [{ id: 'b', name: 'bert' }, { id: 'a', name: 'ada', health_flags: [] }]);
assert.deepEqual([...moved.keys()], ['b', 'a']); assert.equal(moved.get('a'), a); assert.equal(moved.get('b'), b);
assert.deepEqual([...m.reconcile(held, [{ id: 'a', name: 'ada', health_flags: [] }]).keys()], ['a']);
assert.deepEqual([...m.reconcile(held, [...held.values(), { id: 'c' }]).keys()], ['a', 'b', 'c']);
assert.equal(m.reconcile(new Map(), []).size, 0);

// The state words, the dot and the age's starting point.
const at = '2026-01-01T10:00:00Z';
const state = patch => plain(m.stateOf({ desired: 'active', observed: 'idle', last_activity_at: at, ...patch }));
assert.deepEqual(state({}), { name: 'idle', kind: 'idle', title: 'Idle; waiting for new work.', since: at, observed: 'Idle' });
assert.deepEqual(state({ observed: 'in_turn', activity_at: '2026-01-01T10:05:00Z' }), { name: 'working', kind: 'working', title: 'Working on a turn.', since: '2026-01-01T10:05:00Z', observed: 'Working' });
assert.equal(state({ observed: 'in_turn' }).since, at, 'a working agent without a turn start counts from its last activity');
assert.equal(state({ desired: 'stopped', observed: 'stopped' }).since, '', 'a stopped agent has no state age');
assert.deepEqual([state({ desired: 'stopped', observed: 'stopped' }).name, state({ desired: 'stopped', observed: 'in_turn' }).name, state({ observed: 'interrupting' }).name, state({ desired: 'not_accepting' }).name, state({ observed: 'lost' }).name, state({ boundary_pending: true }).name],
  ['stopped', 'stopping', 'stopping', 'paused', 'lost', 'awaiting approval']);
assert.deepEqual([state({ observed: 'lost' }).kind, state({ boundary_pending: true }).kind, state({ desired: 'stopped', observed: 'stopped' }).kind], ['error', 'paused', 'stopped']);
assert.equal(state({ recovery_block: true, last_exit_evidence: 'The process vanished', observed: 'lost' }).title, 'The previous process is unconfirmed; recovery is needed.\nThe process vanished');
assert.equal(state({ last_activity_at: '' }).since, '');
// A failed spawn is a path-free refusal class on the card: the agent says so instead of looking idle, and its stopped/paused states still win.
const spawnGone = state({ spawn_refusal: 'worktree_gone' });
assert.deepEqual([spawnGone.name, spawnGone.kind], ['spawn failed', 'error']);
assert.match(spawnGone.title, /worktree was removed/);
assert.match(state({ spawn_refusal: 'previous_process_unconfirmed' }).title, /previous process could not be confirmed ended/);
assert.match(state({ spawn_refusal: 'spawn_refused' }).title, /supervisor refused the spawn/);
assert.equal(state({ desired: 'stopped', observed: 'stopped', spawn_refusal: 'worktree_gone' }).name, 'stopped');
assert.equal(state({ desired: 'not_accepting', spawn_refusal: 'worktree_gone' }).name, 'paused');
assert.equal(state({ observed: 'lost', spawn_refusal: 'worktree_gone' }).name, 'lost');
assert.equal(state({ boundary_pending: true, spawn_refusal: 'worktree_gone' }).name, 'awaiting approval');
// An idle agent that will not start is not "idle": it needs a decision (orange), or the limit guard holds its tool's new turns (orange, with why).
const needs = state({ recovery_block: true, recovery_state: 'people', last_exit_evidence: 'OAuth session expired' });
assert.deepEqual([needs.name, needs.kind], ['needs decision', 'attention']);
assert.match(needs.title, /^Needs your decision: .*decide what to do in Inbox\.\nOAuth session expired$/);
assert.equal(needs.why.includes('OAuth'), false, 'the sentence beside the state is the decision, the evidence stays in the title');
// An idle agent that finished with a message for this person, not read yet: still idle (dot and badge), worded "finished" and marked unseen.
const unseenState = state({ finished_unseen: true });
assert.deepEqual([unseenState.name, unseenState.kind, unseenState.unseen], ['finished', 'idle', true]);
assert.match(unseenState.title, /^Finished: .*not seen yet\.$/);
assert.equal(state({ finished_unseen: false }).name, 'idle');
assert.equal(state({ finished_unseen: true, observed: 'in_turn' }).name, 'working', 'a working agent is not finished');
assert.equal(state({ finished_unseen: true, desired: 'not_accepting' }).name, 'paused');
assert.equal(state({ finished_unseen: true, desired: 'stopped', observed: 'stopped' }).name, 'stopped');
assert.equal(state({ finished_unseen: true, recovery_block: true, recovery_state: 'people' }).name, 'needs decision', 'a decision to make outranks it');
assert.equal(state({ finished_unseen: true, hold: { code: 'limit_guard', text: 'x', detail: 'y' } }).name, 'held: x');
// A running long command (run_command) is work even on an agent the harness calls idle: the pill says "working" like any working agent
// (a long "Running: <label>" overflowed the collapsed card), counts from the command's start; the title names the command and its place
// in the shared test queue.
const runAt = '2026-01-01T10:00:00Z';
const commandOf = patch => ({ id: 'j1', cmd: 'go test ./...', started_at: runAt, ...patch });
const running = state({ running_commands: [commandOf()] });
assert.deepEqual([running.name, running.kind, running.since, running.observed], ['working', 'working', runAt, 'Idle']);
assert.match(running.title, /^go test /, 'the title names the command');
assert.match(running.title, /running for /, 'and how long it has run');
assert.equal(state({ running_commands: [commandOf({ label: 'red store test' })] }).name, 'working', 'a labelled command still reads "working"; the label stays in the title');
assert.match(state({ running_commands: [commandOf({ label: 'red store test' })] }).title, /^go test \.\/\.\.\.\nrunning for \d+[:dh]/, 'the title is the command line and its age (the label is not spelled again there)');
assert.equal(state({ running_commands: [{ cmd: 'make test' }] }).since, at, 'a command with no confirmed start counts from the last activity');
assert.match(state({ running_commands: [commandOf({ queue: 3 })] }).title, /Test queue #3$/);
assert.equal(state({ running_commands: [commandOf()], observed: 'in_turn' }).name, 'working', 'a turn and a command of one agent say the same working pill');
assert.equal(state({ running_commands: [commandOf()], desired: 'stopped', observed: 'stopped' }).name, 'stopped', 'a stopped agent stays stopped');
assert.equal(state({ running_commands: [commandOf()], desired: 'not_accepting' }).name, 'paused', 'a paused agent stays paused');
assert.equal(state({ running_commands: [commandOf()], observed: 'interrupting' }).name, 'stopping', 'a stopping agent stays stopping');
assert.equal(state({ running_commands: [commandOf()], boundary_pending: true }).name, 'awaiting approval');
assert.equal(state({ running_commands: [commandOf()], recovery_block: true, recovery_state: 'people' }).name, 'needs decision', 'a decision to make outranks a running command');
assert.equal(state({ running_commands: [commandOf()], finished_unseen: true }).name, 'working', 'the server keeps finished down while a command runs, and the command wins regardless');
const guardHold = { code: 'limit_guard', text: 'claude session 95%', detail: 'The limit guard is holding new claude turns.' };
const guardHeld = state({ hold: guardHold });
assert.deepEqual([guardHeld.name, guardHeld.kind, guardHeld.title, guardHeld.why], ['held: claude session 95%', 'attention', guardHold.detail, guardHold.detail]);
const heldCommand = state({ running_commands: [commandOf()], hold: guardHold });
assert.deepEqual([heldCommand.name, heldCommand.kind, heldCommand.title, heldCommand.why], ['held: claude session 95%', 'attention', guardHold.detail, guardHold.detail], 'an active hold outranks a running command');
assert.equal(state({ running_commands: [commandOf()] }).name, 'working', 'without the hold the command resumes precedence');
assert.equal(state({ running_commands: [commandOf()], hold: guardHold, recovery_block: true, recovery_state: 'people' }).name, 'needs decision', 'recovery still outranks the hold and command');
assert.equal(m.activityOf({ hold: guardHold }, guardHeld).text, guardHold.detail, 'the card says why nothing happens');
assert.equal(m.activityOf({ recovery_block: true, recovery_state: 'people' }, needs).text, needs.why);
assert.equal(state({ recovery_block: true, recovery_state: 'people', hold: guardHold }).name, 'needs decision', 'a decision outranks the hold');
// Only a free idle agent shows either: a working one is working, a stopped or paused one is that, a lost one is lost (red), and one waiting for approval waits for it.
for (const patch of [{ observed: 'in_turn' }, { desired: 'stopped', observed: 'stopped' }, { desired: 'not_accepting' }, { observed: 'lost' }, { boundary_pending: true }]) {
  const other = state({ ...patch, recovery_block: true, hold: guardHold });
  assert.notEqual(other.kind, 'attention', JSON.stringify(patch));
  assert.equal(other.why, undefined, JSON.stringify(patch));
}
assert.equal(state({ observed: 'lost' }).kind, 'error', 'a lost process is still red');
assert.equal(m.activityOf({}, state({})).text, '', 'an idle agent that has done nothing has no line (the pill says idle, and for how long)');
// Warm mode: an idle agent says it is warm (and for how many more minutes) or sleeping; it says nothing when warm mode does not apply, or the agent is working.
const nowMs = Date.parse('2026-11-08T16:00:00Z');
assert.equal(m.warmOf({ observed: 'idle', warm: { state: 'warm', sleeps_at: '2026-11-08T16:04:10Z' } }, nowMs).text, 'Warm · sleeps in 5 min');
assert.equal(m.warmOf({ observed: 'idle', warm: { state: 'warm', sleeps_at: '2026-11-08T16:00:20Z' } }, nowMs).text, 'Warm · sleeps in 1 min', 'a window almost over still says one minute, never zero');
assert.equal(m.warmOf({ observed: 'idle', warm: { state: 'warm', sleeps_at: 'garbage' } }, nowMs).text, 'Warm');
assert.equal(m.warmOf({ observed: 'idle', warm: { state: 'sleeping' } }, nowMs).text, 'Sleeping');
assert.equal(m.warmOf({ observed: 'in_turn', warm: { state: 'warm', sleeps_at: '2026-11-08T16:04:10Z' } }, nowMs), null);
assert.equal(m.warmOf({ observed: 'idle' }, nowMs), null);
assert.equal(m.activityOf({ observed: 'idle', warm: { state: 'sleeping' } }, state({ observed: 'idle' })).text, '', 'the idle status stays primary; sleep appears in process details');
assert.equal(m.warmOf({ observed: 'idle', tool: 'codex', warm: { state: 'warm', sleeps_at: '2026-11-08T16:04:10Z' } }, nowMs).text, 'Warm · sleeps in 5 min', 'Codex follows the same reported warm state');
assert.equal(m.warmOf({ observed: 'idle', tool: 'codex', warm: { state: 'sleeping' } }, nowMs).text, 'Sleeping');

assert.equal(m.activityOf({ woken_by: 'reply', activity: 'tool inspect' }, state({})).text, 'Woken by reply · tool inspect');
assert.equal(m.activityOf({}, state({ observed: 'in_turn' })).text, 'Working…');
assert.equal(m.activityOf({}, state({})).text, '');
assert.equal(m.activityOf({ woken_by: 'reply' }, state({})).text, 'Woken by reply', 'no dangling separator when it only says it was woken');
assert.deepEqual(plain(m.switchStatusOf({ boundary_pending: true }, String)), { hidden: false, text: 'Folder or machine approval needed · Open Inbox', inbox: true });
assert.deepEqual(plain(m.switchStatusOf({ switch: { state: 'failed', tool: 'claude', model: 'opus', error: 'no room' } }, String)), { hidden: false, text: 'Switch failed: claude · opus — no room', inbox: false });
assert.deepEqual(plain(m.switchStatusOf({ switch: { state: 'draining', tool: 'claude', model: 'opus' } }, tool => tool.toUpperCase())), { hidden: false, text: 'Finishing current turn: CLAUDE · opus', inbox: false });
assert.deepEqual(plain(m.switchStatusOf({ switch: { state: 'draining', handoff_status: 'pending', tool: 'claude', model: 'opus' } }, String)), { hidden: false, text: 'Handing off: claude · opus', inbox: false });
assert.deepEqual(plain(m.switchStatusOf({ switch: { state: 'starting', handoff_status: 'automatic', tool: 'claude', model: 'opus' } }, String)), { hidden: false, text: 'Starting new session: claude · opus', inbox: false });
// A kept switch says the session was kept, while it drains and after the new session is confirmed (docs/contract.md). A kept_fallback
// switch never reaches the card: the store only sends a finished row whose status is started or kept_started, so the function has no
// branch for it and the ordinary wording answers if a card ever carries one.
assert.deepEqual(plain(m.switchStatusOf({ switch: { state: 'draining', handoff_status: 'kept', tool: 'claude', model: 'opus' } }, String)), { hidden: false, text: 'Session kept: claude · opus', inbox: false });
assert.deepEqual(plain(m.switchStatusOf({ switch: { state: 'starting', handoff_status: 'kept_started', tool: 'claude', model: 'opus' } }, String)), { hidden: false, text: 'Session kept: claude · opus', inbox: false });
assert.equal(m.switchStatusOf({}, String).hidden, true);
// A finished switch keeps its line for two minutes from the completion time the server recorded, then the card hides it without a
// reload; the server drops the switch at the same bound. A failed switch keeps its line, and so does a started one with no time.
const completedAt = '2026-01-01T10:00:00Z', completedMs = Date.parse(completedAt);
const finished = { switch: { state: 'started', tool: 'claude', model: 'opus', completed_at: completedAt } };
assert.deepEqual(plain(m.switchStatusOf(finished, String, completedMs + 60000)), { hidden: false, text: 'New session started: claude · opus', inbox: false });
assert.equal(m.switchStatusOf(finished, String, completedMs + 120000).hidden, false, 'exactly two minutes still shows');
assert.equal(m.switchStatusOf(finished, String, completedMs + 120001).hidden, true, 'past two minutes the line is gone');
assert.equal(m.switchStatusOf(finished, String, completedMs + 600000).hidden, true);
assert.equal(m.switchStatusOf({ switch: { state: 'failed', tool: 'claude', model: 'opus', error: 'no room' } }, String, completedMs + 600000).hidden, false, 'a failed switch stays until the next switch or a retry');
assert.equal(m.switchStatusOf({ switch: { state: 'started', tool: 'claude', model: 'opus' } }, String, completedMs + 600000).hidden, false, 'a started switch without a recorded completion time keeps its line');
// A kept switch's confirmed line says the session was kept, and it expires with the same started window.
const keptFinished = { switch: { state: 'started', handoff_status: 'kept_started', tool: 'claude', model: 'opus', completed_at: completedAt } };
assert.deepEqual(plain(m.switchStatusOf(keptFinished, String, completedMs + 60000)), { hidden: false, text: 'Session kept: claude · opus', inbox: false });
assert.equal(m.switchStatusOf(keptFinished, String, completedMs + 120001).hidden, true, 'a kept line expires with the started window too');
assert.deepEqual(plain(m.grantsOf({ boundary_grants: [{ machine_id: 'm1', path: '/a' }, { machine_id: 'm2', path: '/b' }] })), { hidden: false, text: 'Approved: m1 · /a · Approved: m2 · /b' });
assert.equal(m.grantsOf({}).hidden, true);

// The Memory bar and its title.
assert.deepEqual(plain(m.contextOf(undefined)), { known: false, width: '0%', value: '—', title: 'Context — / — tokens · Input — · Output — · Cost so far —' });
const usage = plain(m.contextOf({ tokens_in: 5000, tokens_out: 1200, context_used: 150000, context_window: 200000, cost_so_far: 0.35, cost_estimated: true }));
assert.deepEqual([usage.known, usage.width, usage.value], [true, '75%', '75%']);
assert.equal(usage.title, 'Context 150,000 / 200,000 tokens (compaction point not known yet) · Input 5,000 (5,000 uncached) · Output 1,200 · Cost so far $0.35 (includes estimates)', 'a window-only bar says the compaction point is not known yet, whatever card supplied it');
assert.match(m.contextOf({ tokens_in: 12, tokens_cache_read: 90, tokens_cache_write: 4 }).title, /Input 106 \(12 uncached, 90 cache read, 4 cache write\)/);
assert.equal(m.contextOf({ context_used: 300, context_window: 200 }).width, '100%', 'the bar never passes its end');
assert.match(m.contextOf({ cost_so_far: 0.004 }).title, /\$0\.0040/);
// A harness compacts below its model's window, so the bar divides by the compaction threshold when the card knows one, and says
// which source named it: the harness's configuration, the last automatic compaction of the same harness and model in the
// project, or — labelled honestly, since a default-only install's window is not where the harness compacts — "compaction point not known yet".
const threshold = plain(m.contextOf({ context_used: 380000, context_window: 1000000, compaction_threshold: 400000, compaction_threshold_source: 'compaction_threshold' }));
assert.deepEqual([threshold.width, threshold.value], ['95%', '95%']);
assert.equal(threshold.title, 'Context 380,000 / 400,000 tokens (compaction threshold) · Input — · Output — · Cost so far —');
const learned = plain(m.contextOf({ context_used: 380000, context_window: 1000000, compaction_threshold: 400000, compaction_threshold_source: 'learned' }));
assert.match(learned.title, /Context 380,000 \/ 400,000 tokens \(learned from the last automatic compaction on this model\)/);
const modelWindow = plain(m.contextOf({ context_used: 380000, context_window: 1000000, compaction_threshold: 1000000, compaction_threshold_source: 'model_window' }));
assert.match(m.contextOf({ context_used: 200, context_window: 1000, compaction_threshold: 500, compaction_threshold_source: 'compaction_threshold' }, 'claude').title, /setting does not apply to this harness/);
for (const [source,label] of [['setting_global','global setting'],['setting_model','model setting'],['setting_role','role setting'],['setting_agent','agent setting']]) {
  assert.match(m.contextOf({ context_used: 200, context_window: 1000, compaction_threshold: 500, compaction_threshold_source: source }).title, new RegExp(label));
}
assert.match(m.contextOf({ context_used: 200, context_window: 1000, compaction_threshold: 500, compaction_threshold_source: 'needs_newer_supervisor' }).title, /needs a newer supervisor/);
assert.deepEqual([modelWindow.width, modelWindow.value], ['38%', '38%']);
assert.match(modelWindow.title, /Context 380,000 \/ 1,000,000 tokens \(compaction point not known yet\)/);
assert.doesNotMatch(modelWindow.title, /model window/, 'the fallback never implies the model window is the compaction point');
assert.doesNotMatch(m.contextOf({ context_used: 150000, context_window: 200000, compaction_threshold: 400000 }).title, /\(/, 'a threshold without a named source divides quietly (an older card)');
assert.deepEqual(m.contextOf({ context_used: 380000, context_window: 1000000, compaction_threshold: 400000 }).width, '95%', 'the threshold is the denominator even when the source is missing (an older card)');
assert.deepEqual(plain(m.liveOf({ observed: 'in_turn', activity: 'tool inspect', activity_at: at })), { at, label: 'tool' });
for (const activity of ['tool_use', 'tool_execution_start']) assert.deepEqual(plain(m.liveOf({ observed: 'in_turn', activity, activity_at: at })), { at, label: 'tool' }, `an explicit tool start reads as a tool: ${activity}`);
for (const activity of ['tool_execution_end', 'working', 'step_start']) assert.deepEqual(plain(m.liveOf({ observed: 'in_turn', activity, activity_at: at })), { at, label: 'working' }, `a completion or generic activity is not a running tool: ${activity}`);
assert.deepEqual(plain(m.liveOf({ observed: 'idle', activity_at: at })), { at: '', label: 'working' });
assert.deepEqual(plain(m.liveOf({ observed: 'idle', activity: 'tool_use', activity_at: at })), { at: '', label: 'tool' }, 'an idle agent has no live time even when its last activity named a tool');

// Every action says what it does, or why it cannot.
const reasons = (agent, options) => Object.fromEntries(plain(m.actionsOf(agent, options)).map(action => [action.name, action.disabled ? action.hint : '']));
assert.deepEqual(reasons({ desired: 'active' }), { message: '', 'act-pause': '', 'act-stop': '', reactivate: 'Start is unavailable: it is already active.', 'start-fresh': 'Start fresh is unavailable: stop this agent first.', 'clear-context': '', remove: 'Remove is unavailable: stop it first.', switch: '' });
assert.equal(reasons({ desired: 'stopped', observed: 'stopped' })['start-fresh'], '');
assert.equal(reasons({ desired: 'stopped', observed: 'stopped', role_deleted: true })['start-fresh'], 'Start fresh is unavailable: its role was deleted.');
// Remove is for a stopped agent only (nothing may still run for it), and says so otherwise.
assert.equal(reasons({ desired: 'stopped', observed: 'stopped' }).remove, '');
assert.equal(reasons({ desired: 'stopped', observed: 'interrupting' }).remove, 'Remove is unavailable: stop it first.');
assert.equal(reasons({ desired: 'not_accepting', observed: 'idle' }).remove, 'Remove is unavailable: stop it first.');
assert.equal(reasons({ desired: 'stopped' })['act-pause'], 'Pause is unavailable: it is stopped; start it first.');
assert.equal(reasons({ desired: 'not_accepting' })['act-pause'], 'Pause is unavailable: it is already paused.');
assert.equal(reasons({ desired: 'stopped' })['act-stop'], 'Stop is unavailable: it is already stopped.');
assert.equal(reasons({ desired: 'active', health_flags: [{ code: 'out_of_quota' }] }).reactivate, '', 'a quota-held agent can be reactivated');
assert.deepEqual(plain(m.quickActionsOf({ desired: 'active', health_flags: [{ code: 'out_of_quota' }] })), ['start', 'pause', 'stop'], 'the collapsed card offers the enabled quota restart');
assert.equal(reasons({ desired: 'stopped', role_deleted: true }).reactivate, 'Start is unavailable: its role was deleted.');
assert.equal(reasons({ desired: 'stopped', boundary_pending: true }).reactivate, 'Start is unavailable: it is waiting for folder or machine approval.');
assert.equal(reasons({ desired: 'stopped', writer_blocked_by: { holder: 'alice@test' } }).reactivate, '', 'legacy writer data does not block starting');
assert.equal(plain(m.stateOf({ desired: 'stopped', observed: 'stopped' })).why, undefined);
assert.equal(reasons({ desired: 'active' }, { lifecycle: 'archived' }).switch, 'Switch is unavailable: reopen the room first.');
// A block held only by a pending or running turn, an unresolved lost turn or a provider-limit hold has no Inbox item and reports recovery in progress, not a decision to make.
const holdState = state({ recovery_block: true });
assert.deepEqual([holdState.name, holdState.kind], ['recovery in progress', 'attention']);
assert.equal(holdState.title, 'Recovery in progress: a pending or running turn, an unresolved lost turn or a provider-limit hold is still holding it, so nothing new starts until it finishes.');
assert.equal(m.activityOf({ recovery_block: true }, holdState).text, holdState.title);
assert.equal(reasons({ desired: 'active', recovery_block: true }).switch, 'Switch is unavailable: wait for the recovery in progress to finish.');
assert.equal(reasons({ desired: 'active', recovery_block: true })['clear-context'], 'Clear context is unavailable: wait for the recovery in progress to finish.');
// A people-owned recovery still asks for the Inbox decision and names the item in switching.
assert.equal(state({ recovery_block: true, recovery_state: 'people' }).name, 'needs decision');
assert.match(state({ recovery_block: true, recovery_state: 'people' }).title, /^Needs your decision: .*decide what to do in Inbox\.$/);
assert.equal(reasons({ desired: 'active', recovery_block: true, recovery_state: 'people' }).switch, 'Switch is unavailable: resolve the recovery item first.');
assert.equal(reasons({ desired: 'active', recovery_block: true, recovery_state: 'manager', recovery_manager_slug: 'lead' }).switch, 'Switch is unavailable: wait for @lead to decide the recovery.');
// An orphaned block is cleared (Clear block, startup repair or the maintenance sweep) rather than waiting on a state repair.
const orphanedState = state({ recovery_block: true, recovery_state: 'orphaned' });
assert.deepEqual([orphanedState.name, orphanedState.kind], ['recovery blocked', 'attention']);
assert.equal(orphanedState.title, 'Recovery blocked: its last turn did not finish cleanly, but no open recovery item exists. It stays blocked until it is cleared or repaired; use Clear block in Health.');
assert.equal(reasons({ desired: 'active', recovery_block: true, recovery_state: 'orphaned' }).switch, 'Switch is unavailable: clear or repair the recovery block with no open item first.');
assert.equal(reasons({ desired: 'active', recovery_block: true, recovery_state: 'manager', recovery_manager_slug: 'lead' })['clear-context'], 'Clear context is unavailable: wait for @lead to decide the recovery.');
assert.equal(reasons({ desired: 'active', switch: { state: 'draining' } }).switch, 'Switch is unavailable: a switch is already in progress.');
assert.equal(reasons({ desired: 'active', switch: { state: 'failed' } }).switch, '');
assert.equal(reasons({ desired: 'active', switch: { state: 'started' } }).switch, '', 'a completed switch does not block the next one');
assert.deepEqual(reasons({ desired: 'active' }, { down: 'Agent controls are unavailable' }).message, '');
assert.equal(reasons({ desired: 'active' }, { down: 'Agent controls are unavailable' })['act-stop'], 'Stop is unavailable: Agent controls are unavailable.');
const [message, pause] = plain(m.actionsOf({ desired: 'active' }));
assert.deepEqual([message.title, pause.title, pause.label, pause.hint], ['Send this agent a private message', 'Pause: finish the current turn, then accept no new work', 'Pause', '']);

// The profile's rows: the card's facts first, the profile read's after; empty values are left out.
const harness = tool => ({ codex: 'Codex' }[tool] || tool), relative = value => `rel(${value})`;
const rows = (agent, profile) => plain(m.profileRows(agent, profile, { harness, relative }));
const base = { id: 'a1', tool: 'codex', variant: 'native', model: 'gpt-6-sol', role_key: 'worker', role_emoji: '🔧', desired: 'active', observed: 'in_turn', last_activity_at: at };
assert.deepEqual(rows(base, null).map(row => row[0]), ['Runtime', 'Agent ID']);
assert.deepEqual(rows(base, null).slice(0, 2).map(row => row[1]), ['gpt-6-sol · Codex/native', 'a1']);
assert.equal(rows({ ...base, variant: 'docker' }, null)[0][1], 'gpt-6-sol · Codex/docker');
assert.equal(rows({ ...base, variant: 'codex' }, null)[0][1], 'gpt-6-sol · Codex', 'a variant that is the tool itself adds nothing');
// Effort rows come from the words the page passes in: the saved preference (a missing field is no row) and the latest snapshot (none, no row).
const effortRows = (agent, profile) => plain(m.profileRows(agent, profile, { harness, relative, effortPreference: value => `pref(${value})`, effortSnapshot: value => `snap(${value.effort_source})`, effortWords: () => 'effort: words' }));
assert.deepEqual(effortRows(base, null).map(row => row[0]), ['Runtime', 'Agent ID'], 'no effort_preference field, no row');
assert.deepEqual(effortRows({ ...base, effort_preference: null }, null).slice(1, 2), [['Effort preference', 'pref(null)']]);
assert.deepEqual(effortRows({ ...base, effort_preference: 'high' }, { effort_preference: 'low' }).slice(1, 2), [['Effort preference', 'pref(low)']], 'the profile read wins over the card');
assert.deepEqual(effortRows({ ...base, effort_preference: 'high', latest_usage: { effort_source: 'unknown' } }, null).slice(1, 3), [['Effort preference', 'pref(high)'], ['Latest effort', 'snap(unknown)']]);
assert.deepEqual(effortRows(base, null)[0], ['Runtime', 'gpt-6-sol · Codex/native', { tip: 'effort: words' }], 'the model row tooltip carries the effort words');
assert.deepEqual(rows(base, null)[0], ['Runtime', 'gpt-6-sol · Codex/native', null], 'no effort wording passed, no tooltip');
// The state is not a row: the card's pill is the one status line, so Status, Presence and Last seen are not repeated.
assert.deepEqual(['Status', 'Presence', 'Last seen'].filter(label => rows(base, null).some(row => row[0] === label)), []);
const full = rows(base, { native_session_id: 's1', resume_command: 'codex resume s1', cwd: '/w', branch: 'main', machine_name: 'Host', launcher_name: 'Codex', project_name: 'Alpha', repo_url: 'git@x', spawned_by: 'owner', spawned_at: at, resumed_from: 'old-bot', turns_today: 1, cost_today: 0.004, cost_today_estimated: true });
assert.equal(rows(base, { native_session_id: 's1' }).some(row => row[0] === 'Resume'), false, 'an unconfirmed session has no resume action');
assert.deepEqual(full.map(row => row[0]), ['Runtime', 'Session', 'Resume', 'CWD', 'Branch', 'Machine', 'Launcher', 'Project', 'Repo', 'Spawned', 'Continues', 'Last 24 h', 'Agent ID']);
assert.deepEqual(full.find(row => row[0] === 'Resume'), ['Resume', 'codex resume s1', { mono: true, copy: true }]);
assert.equal(full.find(row => row[0] === 'Last 24 h')[1], '1 turn · $0.0040 estimated');
assert.equal(full.find(row => row[0] === 'Spawned')[1], `owner · rel(${at})`);

assert.equal(m.outputStatus({ text: '' }), 'No output has been captured for this agent yet.');
assert.equal(m.outputStatus({ text: 'x', truncated: true }), 'Earlier output is not shown.');
assert.equal(m.outputStatus({ text: 'x' }), '');
assert.equal(m.outputFailure({ code: 'no_output', message: 'x' }), 'No output has been captured for this agent yet.');
assert.equal(m.outputFailure({ message: 'The machine is offline' }), 'The machine is offline');
assert.equal(m.outputFailure({}), 'The output could not be read.');
console.log('agents model: ok');

// Keep-alive on a card: the interval and what a stretch of pings costs, and a warning when the last ping failed or missed the cache.
const keepLine = keep => m.keepAliveOf({ keep_alive: keep });
assert.equal(m.keepAliveOf({}), null);
assert.equal(keepLine({ interval_minutes: 50, pings_per_stretch: 28 }).text, 'Cache kept warm every 50 min');
assert.equal(keepLine({ interval_minutes: 50, pings_per_stretch: 28, estimate_usd: 1.26 }).text, 'Cache kept warm every 50 min, up to 28 pings after its last turn ≈ $1.3');
assert.equal(keepLine({ interval_minutes: 50, pings_per_stretch: 28, estimate_usd: 0.04 }).text, 'Cache kept warm every 50 min, up to 28 pings after its last turn ≈ $0.04');
assert.equal(keepLine({ interval_minutes: 50, pings_per_stretch: 28, estimate_usd: 0.002 }).text.endsWith('≈ <$0.01'), true);
assert.equal(keepLine({ interval_minutes: 50, pings_per_stretch: 28, last_ok: true }).warning, '');
{
  // The warning names the ping's time (local) and shows only while the stretch of pings is still running.
  const pingAt = '2026-11-08T15:41:00Z', clock = new Date(pingAt).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', hour12: false });
  const base = { interval_minutes: 50, pings_per_stretch: 28, last_at: pingAt, last_ping_at: pingAt };
  assert.equal(keepLine({ ...base, stretch_active: true, last_ok: false, last_error: 'no key' }).warning, `Ping failed at ${clock}`);
  assert.equal(keepLine({ ...base, stretch_active: true, last_ok: true, missed: true }).warning, `Cache miss at ${clock} · rewritten`);
  // The full explanation, with any error text, is the tooltip, and `at` is the raw ping time a dismissal is keyed on.
  assert.equal(keepLine({ ...base, stretch_active: true, last_ok: false, last_error: 'no key' }).detail, `The last ping at ${clock} failed: no key.`);
  assert.equal(keepLine({ ...base, stretch_active: true, last_ok: true, missed: true }).detail, `The last ping at ${clock} did not find the cache (it had expired, or the ping differed from a real turn): it paid to write it again.`);
  assert.equal(keepLine({ ...base, stretch_active: true, last_ok: true, missed: true }).at, pingAt, 'at is the raw ping time, exactly what the card keys a dismissal on');
  assert.equal(keepLine({ ...base, stretch_active: true, last_ok: false, last_error: '' }).detail, `The last ping at ${clock} failed.`, 'a failure without an error text still spells itself out in the tooltip');
  assert.equal(keepLine({ ...base, stretch_active: false, last_ok: true, missed: true }).warning, '', 'a miss after the stretch ended shows nothing');
  assert.equal(keepLine({ ...base, stretch_active: false, last_ok: false, last_error: 'no key' }).warning, '', 'a failure after the stretch ended shows nothing');
  assert.equal(keepLine({ ...base, last_ok: true, missed: true }).warning, '', 'without stretch_active nothing is shown');
}
// The one status dot: green and cold, green and warm, red offline, orange when it is not known.
{
  const dot = (agent, at = nowMs) => plain(m.dotOf(agent, m.stateOf(agent), at));
  const idle = { desired: 'active', observed: 'idle', tool: 'claude' };
  assert.equal(dot({ ...idle, warm: { state: 'warm', sleeps_at: '2026-11-08T16:04:10Z' } }).kind, 'warm');
  assert.equal(dot({ ...idle, warm: { state: 'warm', sleeps_at: '2026-11-08T16:04:10Z' } }).title, 'Online \u00b7 warm, the next answer skips the start (\u22485 min left)');
  assert.match(dot({ ...idle, warm: { state: 'warm', sleeps_at: '2026-11-08T16:00:20Z' } }).title, /\(\u22481 min left\)$/, 'a window almost over still says one minute, never zero');
  assert.deepEqual(dot({ ...idle, warm: { state: 'warm', sleeps_at: 'garbage' } }), { kind: 'warm', title: 'Online \u00b7 warm, the next answer skips the start' }, 'an end that cannot be read is still warm, without minutes');
  assert.deepEqual(dot({ ...idle, warm: { state: 'sleeping' } }), { kind: 'cold', title: 'Online \u00b7 cold, the next answer starts the agent' });
  assert.equal(dot({ ...idle, tool: 'codex', warm: { state: 'sleeping', reason: 'Codex host config key "features" changes turn behavior' } }).title, 'Online \u00b7 cold, the next answer starts the agent; last warm attempt: Codex host config key "features" changes turn behavior');
  assert.equal(dot({ ...idle }).kind, 'cold', 'warm mode off or not applicable: cold, the next answer starts the agent');
  assert.equal(dot({ ...idle, warm: undefined }).kind, 'cold', 'a missing first supervisor report leaves the dot green and cold');
  assert.equal(dot({ ...idle, tool: 'codex' }).kind, 'cold');
  assert.equal(dot({ ...idle, tool: 'codex', warm: { state: 'warm', sleeps_at: '2026-11-08T16:04:10Z' } }).kind, 'warm');
  assert.equal(dot({ ...idle, tool: 'codex', warm: { state: 'sleeping' } }).kind, 'cold');
  assert.equal(dot({ ...idle, tool: 'codex', warm: { state: 'na' } }).kind, 'na', 'Codex remains n/a while the experiment is off');
  assert.equal(dot({ ...idle, warm: { state: 'unknown' } }).kind, 'unknown', 'a warm state that is not known is orange, not cold');
  assert.match(dot({ ...idle, warm: { state: 'unknown' } }).title, /^State unknown/);
  assert.equal(dot({ desired: 'active', observed: 'in_turn', tool: 'claude' }).kind, 'working', 'a working agent is online');
  assert.deepEqual(dot({ desired: 'active', observed: 'in_turn', tool: 'claude', warm: { state: 'working' } }), { kind: 'warm', title: 'Online \u00b7 warm \u00b7 working\nWorking on a turn.' }, 'a live warm process remains warm during its turn');
  assert.deepEqual([dot({ desired: 'stopped', observed: 'stopped' }).kind, dot({ desired: 'active', observed: 'lost' }).kind], ['stopped', 'offline'], 'stopped is grey; lost stays red (the beta.4 review Q7)');
  assert.match(dot({ desired: 'stopped', observed: 'stopped' }).title, /^Stopped/);
  assert.deepEqual([dot({ desired: 'not_accepting', observed: 'idle' }).kind, dot({ desired: 'active', observed: 'idle', boundary_pending: true }).kind], ['unknown', 'unknown'], 'paused or waiting for a decision: orange');
  assert.deepEqual([dot({ desired: 'not_accepting', observed: 'idle' }).title, dot({ desired: 'active', observed: 'idle', boundary_pending: true }).title], ['Paused; no new work is accepted.', 'Waiting for project owner approval in Inbox.'], 'a paused or waiting agent says so, in its own words');
  assert.equal(m.warmOf({ observed: 'idle', warm: { state: 'unknown' } }, nowMs), null, 'and says neither warm nor sleeping');
}
console.log('agents model: keep-alive ok');
