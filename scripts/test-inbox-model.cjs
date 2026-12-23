// The Inbox's pure rules (web/js/pages/inbox/model.js), run in a vm.
'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const source = fs.readFileSync(path.join(__dirname, '..', 'web', 'js', 'pages', 'inbox', 'model.js'), 'utf8');
const context = vm.createContext({ JSON, Array, Object, Map, String, Number, Set, encodeURIComponent });
vm.runInContext(source.replace(/^export /gm, '') + '\nglobalThis.api = { humanize, questionParts, readablePreview, readableReport, deliveryEvidence, resolvedItems, bulkLabel, countView, groupItems, cardKey, decisionOptions, retryWarning, evidenceText, boundaryText, recoveryResult, evidenceSummary, recoveryView, abandonConfirm, retryableItems, retryCauseKey, retryGroups, retryConfirm, usageAlertSeenKey, storedUsageAlertIDs, nextUsageAlertIDs, USAGE_ALERT_SEEN_LIMIT, KIND_LABELS };', context);
const m = context.api;
const plain = value => JSON.parse(JSON.stringify(value));

assert.equal(m.humanize('plain text'), 'plain text');
assert.deepEqual([m.humanize(null), m.humanize(5)], ['', '5']);
assert.equal(m.humanize('{"messages":[{"body":"First"},{"text":"Second"}]}'), 'First\n\nSecond');
assert.equal(m.humanize('[{"content":"Only"}]'), 'Only');
assert.equal(m.humanize('{"state":"held","count":2,"ok":true}'), 'state: held · count: 2 · ok: yes');
assert.equal(m.humanize('{"messages":[{"body":"A long draft that was cut off by a'), 'A long draft that was cut off by a', 'a draft cut off by the server keeps its text');
assert.equal(m.humanize('{"messages":[{"nothing":'), 'The details are incomplete. Open the debug inspector for the raw record.');
assert.equal(m.humanize('{}'), 'No readable details. Open the debug inspector for the raw record.');

// A question card's heading is one short line; the rest of the question is its Markdown body, and no text is dropped.
assert.deepEqual(plain(m.questionParts('Deploy now?')), { title: 'Deploy now?', body: '' });
assert.deepEqual(plain(m.questionParts('Blocker: I cannot open the page:\n- no token\n- no CLI\n\nHow do you want to proceed?')),
  { title: 'Blocker: I cannot open the page:', body: '- no token\n- no CLI\n\nHow do you want to proceed?' }, 'the first line is the heading, the list stays Markdown');
assert.deepEqual(plain(m.questionParts('## **Pick one**\nA or B')), { title: '**Pick one**', body: 'A or B' }, 'the heading marker is removed and inline markdown stays for the renderer');
assert.deepEqual(plain(m.questionParts('`__others/x/`\nUse this path')), { title: '`__others/x/`', body: 'Use this path' }, 'a code span keeps its literal path');
const long = `${'word '.repeat(12)}is the first sentence. ${'and then more text '.repeat(10)}`.trim();
const split = plain(m.questionParts(long));
assert.equal(split.title, `${'word '.repeat(12)}is the first sentence.`, 'a long first line breaks at its first sentence');
assert.ok(split.body.startsWith('and then more text'), 'the rest of the line opens the body');
const run = 'x'.repeat(10) + ' ' + 'y '.repeat(80);
const cut = plain(m.questionParts(run));
assert.ok(cut.title.endsWith('…') && cut.title.length <= 121, 'a long line without a sentence break is cut at a word');
assert.equal(cut.body, run.trim(), 'and then the body repeats the whole text');
assert.equal(m.readablePreview(''), '');
assert.equal(m.readablePreview('{"messages":[{"body":"Hi"}]}'), 'Hi');
assert.equal(m.readablePreview('{"messages":[{}]}'), 'The reply draft contains no readable text. View the room for context.');
assert.equal(m.readablePreview('{"body":"cut'), 'cut', 'a draft cut off by the server keeps its text');
assert.equal(m.readablePreview('{"messages":'), 'The reply draft is incomplete. View the room for context.');
assert.equal(m.readableReport({ status: 'clean', details: { a_b: true, list: [1, 2] } }), 'status: clean\na b: Yes\nlist: 1\nlist: 2');
assert.equal(m.readableReport('not json'), 'The diagnostic details could not be displayed.');
assert.equal(m.readableReport({}), 'No diagnostic details available.');
assert.equal(m.deliveryEvidence({ held_reason: 'room_closed' }), 'The room was archived before this reply could be posted.');
assert.equal(m.deliveryEvidence({ held_reason: 'some_reason', delivery_error: '{"x":1}' }), 'some reason The reply did not pass validation.');
assert.equal(m.deliveryEvidence({ held_reason: 'other', delivery_error: 'Boom' }), 'other Boom');
assert.equal(m.deliveryEvidence({ held_reason: 'correction_unavailable', delivery_error: 'invalid_answer: message 0 cannot combine ask with attention controls' }), 'The agent could not repair its reply, which did not pass validation. Reason: invalid_answer: message 0 cannot combine ask with attention controls');
assert.equal(m.deliveryEvidence({ held_reason: 'invalid_after_correction', delivery_error: '{"x":1}' }), 'The revised reply still did not pass validation.');
assert.equal(m.deliveryEvidence({}), 'The reply was held; view the room for context.');

const item = (patch = {}) => ({ id: 'i', kind: 'question', project_id: 'p', room_id: 'r', rev: 1, ...patch });
assert.deepEqual(plain(m.resolvedItems([item({ kind: 'delivery_failed', can_decide: true, room_lifecycle: 'closed' }), item({ kind: 'delivery_failed', can_decide: true, room_lifecycle: 'closing' }), item({ kind: 'delivery_failed', can_decide: true, room_lifecycle: 'open' }), item({ kind: 'delivery_failed', can_decide: false, room_lifecycle: 'closed' }), item({ kind: 'recovery', can_decide: true, room_lifecycle: 'closed' })])).length, 2);
assert.deepEqual(plain(m.resolvedItems(undefined)), []);
assert.equal(m.bulkLabel(3), 'Dismiss all resolved (3)');
assert.equal(m.KIND_LABELS.system_alert, 'System alert', 'a system alert has its own kind label');
assert.deepEqual([plain(m.countView(0)), plain(m.countView(4))], [{ text: '0', hidden: true, name: 'Inbox', title: 'aimebu' }, { text: '4', hidden: false, name: 'Inbox, 4 waiting', title: '(4) aimebu' }]);
const names = { projects: new Map([["p", { name: "Alpha" }]]), rooms: new Map([["r", { title: "Login" }]]) };
assert.deepEqual(plain(m.groupItems([item({ id: 'a' }), item({ id: 'b', room_id: 'r2' }), item({ id: 'c' })])).map(group => [group.key, group.items.map(entry => entry.id)]), [['p/r', ['a', 'c']], ['p/r2', ['b']]]);
assert.deepEqual([m.cardKey(item()), m.cardKey(item({ kind: 'recovery', rev: 2, room_lifecycle: 'closed' })), m.cardKey(item({ kind: 'usage_alert', question: 'Q' }))], ['i', 'i|2|closed', 'i|Q']);
assert.deepEqual([plain(m.decisionOptions(item({ kind: 'recovery', turn_id: 't' }))).map(o => o[0]), plain(m.decisionOptions(item({ kind: 'recovery' }))).map(o => o[0]), plain(m.decisionOptions(item({ kind: 'recovery', recovery_phase: 'quiescence_wait', turn_id: 't' }))).map(o => o[0]), plain(m.decisionOptions(item({ kind: 'usage_limit', options: ['Continue: now', 'Stop'] })))],
  [['Resume', 'Retry', 'Abandon', 'Abandon and stop'], ['Continue', 'Abandon', 'Abandon and stop'], ['Override', 'Abandon', 'Abandon and stop'], [['Continue: now', 'continue'], ['Stop', 'abandon']]]);
assert.deepEqual([plain(m.decisionOptions(item({ kind: 'recovery', recovery_phase: 'broken_session', turn_id: 't' }))).map(o => o[1]), plain(m.decisionOptions(item({ kind: 'delivery_failed', recovery_phase: 'answer_held' }))).map(o => o[1])], [['restart', 'abandon', 'abandon_stop'], ['retry', 'abandon', 'abandon_stop']]);
// A turn that failed before it did anything is offered Retry alone, with the sentence the harness gave and the raw output kept apart.
const failed = item({ kind: 'recovery', turn_id: 't', definite_failure: true, result_text: 'Failed to authenticate: OAuth session expired · Please run /login', evidence: 'Process exited with code 1.\nClaude Code error result: {"type":"result","is_error":true}' });
assert.deepEqual(plain(m.decisionOptions(failed)).map(o => o[0]), ['Retry', 'Abandon', 'Abandon and stop']);
assert.deepEqual(plain(m.decisionOptions(item({ kind: 'recovery', turn_id: 't', definite_failure: false }))).map(o => o[0]), ['Resume', 'Retry', 'Abandon', 'Abandon and stop']);
assert.match(m.retryWarning(failed), /^Retry is safe: the turn failed before it did anything/);
const startFailed = item({ ...failed, start_failure: true, result_text: 'normal turn requires agent tools access' });
assert.deepEqual(plain(m.decisionOptions(startFailed)).map(o => o[0]), ['Retry', 'Abandon', 'Abandon and stop']);
// The confirmation says how many queued notes the Abandon withdraws and in how many rooms (the server's counts), and that Abandon and stop stops the agent.
const withdrawing = item({ kind: 'recovery', turn_id: 't', withdraw_notes: 3, withdraw_rooms: 2 });
assert.equal(m.abandonConfirm(withdrawing, 'resume'), null);
assert.equal(m.abandonConfirm(item({ kind: 'usage_limit' }), 'abandon'), null);
assert.match(m.abandonConfirm(withdrawing, 'abandon').message, /withdraws 3 queued notes in 2 rooms/);
assert.ok(!/stopped/.test(m.abandonConfirm(withdrawing, 'abandon').message));
assert.match(m.abandonConfirm(withdrawing, 'abandon_stop').message, /withdraws 3 queued notes in 2 rooms\. The agent will be stopped/);
assert.match(m.abandonConfirm(item({ kind: 'recovery', turn_id: 't', withdraw_notes: 1, withdraw_rooms: 1 }), 'abandon').message, /1 queued note in 1 room\./);
assert.match(m.abandonConfirm(item({ kind: 'recovery', turn_id: 't' }), 'abandon_stop').message, /No queued notes are withdrawn\. The agent will be stopped/);
assert.equal(m.retryWarning(startFailed), 'The harness did not run. Retry is safe once the start problem is fixed.');
assert.equal(m.evidenceText(failed), 'Failed to authenticate: OAuth session expired · Please run /login');
assert.deepEqual(plain(m.recoveryResult(failed)), { text: 'Failed to authenticate: OAuth session expired · Please run /login', raw: failed.evidence });
assert.equal(m.recoveryResult(item({ kind: 'recovery', evidence: 'x' })), null, 'no sentence from the harness, no split');
assert.equal(m.recoveryResult(item({ kind: 'delivery_failed', result_text: 'x' })), null);
assert.deepEqual([m.retryWarning(item()), m.retryWarning(item({ kind: 'recovery', turn_id: 't' })).startsWith('Resume may repeat'), m.retryWarning(item({ kind: 'recovery', recovery_phase: 'quiescence_wait' })).startsWith('The old process')], ['', true, true], 'the resume warning belongs to a recovery card that offers Resume, not to every card with a turn');
assert.equal(m.retryWarning(item({ kind: 'usage_info', turn_id: 't', options: ['Retry now', 'Abandon'] })), '', 'a provider limit offers the paused turns\' retry only: no resume warning');
assert.equal(m.retryWarning(item({ kind: 'recovery', recovery_phase: 'broken_session', turn_id: 't' })), '', 'a broken session offers a restart, which repeats nothing');
assert.equal(m.retryWarning(item({ kind: 'recovery', recovery_phase: 'answer_held', turn_id: 't' })), 'Retry repeats the task.', 'a held answer retries without a resume, so the sentence names no resume');
assert.equal(m.retryWarning(item({ kind: 'delivery_failed', recovery_phase: 'answer_held', turn_id: 't' })), '', 'a held reply outside the recovery kind carries no decision warning');
assert.equal(m.retryWarning(item({ kind: 'delivery_failed', recovery_phase: 'quiescence_wait', turn_id: 't' })), '', 'a non-recovery item waiting for an old process carries no recovery warning');
assert.deepEqual([m.evidenceText(item({ kind: 'recovery', evidence: 'Seen.' })), m.evidenceText(item({ kind: 'recovery', diagnostic_report: {} })), m.evidenceText(item({ kind: 'recovery', turn_exec: 'lost' })), m.evidenceText(item({ kind: 'recovery' })), m.evidenceText(item({ kind: 'delivery_failed' }))],
  ['Seen.', 'A diagnostic report is available below.', 'The previous process may still be running; no diagnostic was run.', 'No diagnostic report is available yet.', 'The reply was held; view the room for context.']);
// A recovery card's first line is made from the raw output when the harness gave no sentence: the exit code, and its own words from the JSON inside.
const wall = 'Process exited with code 1.\nSessionEnd hook failed: /bin/sh: node: command not found\nCodex error event: {"is_error":true,"result":"Failed to authenticate: OAuth session expired","usage":{"input_tokens":0}}';
assert.equal(m.evidenceSummary(wall), "The agent's process exited with code 1: Failed to authenticate: OAuth session expired");
assert.equal(m.evidenceSummary('Process exited with code 137.'), "The agent's process exited with code 137.");
assert.equal(m.evidenceSummary('Something broke\nand more'), 'Something broke', 'the first line when there is nothing better');
assert.equal(m.evidenceSummary('The server said: {"result":"Out of credit"}'), 'Out of credit', 'the harness\'s words win over the rest of the line');
assert.equal(m.evidenceSummary('x'.repeat(500)).length, 200, 'a long line is cut');
assert.deepEqual([m.evidenceSummary(''), m.evidenceSummary(null)], ['', '']);
assert.equal(m.evidenceSummary('Process exited with code 2.\nx {"result":"' + 'y'.repeat(400) + '"}').length <= 200, true);
const noSentence = plain(m.recoveryView(item({ kind: 'recovery', turn_id: 't', evidence: wall })));
assert.deepEqual([noSentence.summary, noSentence.details.map(d => d.label), noSentence.details[0].text], ["The agent's process exited with code 1: Failed to authenticate: OAuth session expired", ['Output'], wall], 'the line first, all of the output behind it');
assert.deepEqual(plain(m.recoveryView(item({ kind: 'recovery', evidence: 'Seen.' }))), { summary: 'Seen.', details: [] }, 'nothing more to fold when the output is the summary');
assert.deepEqual(plain(m.recoveryView(item({ kind: 'recovery', turn_exec: 'lost' }))), { summary: 'The previous process may still be running; no diagnostic was run.', details: [] }, 'no output: what is known of the turn');
const withReport = plain(m.recoveryView(item({ kind: 'recovery', evidence: 'Seen.', diagnostic_report: { status: 'clean' } })));
assert.deepEqual([withReport.summary, withReport.details.map(d => [d.label, d.text])], ['Seen.', [['Diagnostic report', 'status: clean']]]);
const withSentence = plain(m.recoveryView(failed));
assert.deepEqual([withSentence.summary, withSentence.details.map(d => d.label)], ['Failed to authenticate: OAuth session expired · Please run /login', ['Raw output']], 'the harness sentence is the summary and the raw output is behind it');
assert.equal(m.boundaryText(item({ boundary_requester: 'lead', boundary_machine: 'Remote', boundary_path: '/w' })), 'Requested by lead · Machine Remote · Folder /w');

// The bulk Retry covers the open cards whose decision row offers Retry: a failed turn, or a held answer. A broken session or a
// wait for an old process offers Restart or Override (nothing to send again), a card this person cannot decide is out, and a
// provider limit's Retry means its paused turns continue, so none of them join.
const retryBase = { kind: 'recovery', turn_id: 't', can_decide: true };
assert.deepEqual(plain(m.retryableItems([item(retryBase), item({ ...retryBase, recovery_phase: 'broken_session' }), item({ ...retryBase, recovery_phase: 'quiescence_wait' }), item({ ...retryBase, can_decide: false }), item({ kind: 'delivery_failed', recovery_phase: 'answer_held', can_decide: true }), item({ kind: 'usage_info', options: ['Retry now', 'Abandon'], can_decide: true }), item({ kind: 'question', options: ['A'] }), item({ kind: 'recovery' })])).map(entry => entry.kind + ':' + (entry.recovery_phase || 'turn')),
  ['recovery:turn', 'delivery_failed:answer_held'], 'only failed turns and held answers join a bulk Retry');
assert.deepEqual(plain(m.retryableItems(undefined)), []);
// The cause a group shares is the harness's own sentence when it gave one, else the phase, else the kind.
assert.equal(m.retryCauseKey(item({ ...retryBase, result_text: 'Failed to authenticate: OAuth session expired' })), 'Failed to authenticate: OAuth session expired');
assert.equal(m.retryCauseKey(item({ ...retryBase, recovery_phase: 'answer_held' })), 'answer_held');
assert.equal(m.retryCauseKey(item(retryBase)), 'recovery');
// Groups of one stay out of the bulk bar; equal sentences share one group, and a held answer without a sentence of its own keeps
// its own key, so it never joins a sentence group.
const sameFailure = item({ ...retryBase, result_text: 'can\'t fork: resource temporarily unavailable', requester_name: 'wade3' });
assert.deepEqual(plain(m.retryGroups([sameFailure, item({ ...sameFailure, requester_name: 'lena2' }), item({ ...retryBase, result_text: 'something else', requester_name: 'wren' }), item({ ...retryBase, requester_name: 'wren' })])),
  [{ key: "can't fork: resource temporarily unavailable", items: [sameFailure, item({ ...sameFailure, requester_name: 'lena2' })] }], 'two items share the harness sentence, the two one-offs stay out');
assert.deepEqual(plain(m.retryGroups([sameFailure, item({ kind: 'delivery_failed', recovery_phase: 'answer_held', can_decide: true, requester_name: 'lena2' })])), [], 'a held answer without a sentence groups by its phase, not with a sentence group');
assert.deepEqual(plain(m.retryGroups([item(retryBase)])), []);
// The confirmation names each agent once and says what a retry does.
assert.equal(m.retryConfirm([sameFailure, item({ ...sameFailure, requester_name: 'wade3' }), item({ ...sameFailure, requester_name: 'lena2' })]).message,
  'Send the failed work again to wade3, lena2? Each agent\'s task runs once more on a new turn.');
assert.equal(m.retryConfirm([item(retryBase)]).message, 'Send the failed work again to 1 agent? Each agent\'s task runs once more on a new turn.');
assert.equal(m.retryConfirm([]).message, 'Send the failed work again to 0 agents? Each agent\'s task runs once more on a new turn.');
assert.deepEqual([m.retryConfirm([sameFailure]).title, m.retryConfirm([sameFailure]).confirm], ['Retry all', 'Retry 1']);
// Usage-alert seen IDs are stored per user and server, parsed defensively, merged without duplicates and bounded to the newest 100.
assert.equal(m.USAGE_ALERT_SEEN_LIMIT, 100);
assert.equal(m.usageAlertSeenKey('usr_1', 'https://a.test'), 'aimebu2:usage-alert-seen:usr_1:https%3A%2F%2Fa.test');
assert.notEqual(m.usageAlertSeenKey('usr_1', 'https://a.test'), m.usageAlertSeenKey('usr_2', 'https://a.test'), 'user scopes the key');
assert.notEqual(m.usageAlertSeenKey('usr_1', 'https://a.test'), m.usageAlertSeenKey('usr_1', 'https://b.test'), 'server origin scopes the key');
assert.deepEqual(plain(m.storedUsageAlertIDs('')), []);
assert.deepEqual(plain(m.storedUsageAlertIDs('not-json')), [], 'corrupt storage starts empty');
assert.deepEqual(plain(m.storedUsageAlertIDs('{"ids":["a"]}')), [], 'a non-list starts empty');
assert.deepEqual(plain(m.storedUsageAlertIDs('["a",2,null,"b"]')), ['a', 'b'], 'only string IDs survive');
const storedMany = m.storedUsageAlertIDs(JSON.stringify(Array.from({ length: 105 }, (_, i) => `id${i}`)));
assert.deepEqual([storedMany.length, storedMany[0], storedMany.at(-1)], [100, 'id5', 'id104'], 'a stored list is read bounded to the newest 100');
assert.deepEqual(plain(m.nextUsageAlertIDs(['a', 'b'], ['c'])), ['a', 'b', 'c']);
assert.deepEqual(plain(m.nextUsageAlertIDs(['a', 'b'], ['b', 'c'])), ['a', 'b', 'c'], 'a repeated ID is not stored twice');
assert.deepEqual(plain(m.nextUsageAlertIDs(['a'], [])), ['a'], 'no fresh IDs keeps the list');
const boundedSeen = m.nextUsageAlertIDs(Array.from({ length: 100 }, (_, i) => `id${i}`), ['new']);
assert.deepEqual([boundedSeen.length, boundedSeen[0], boundedSeen.at(-1)], [100, 'id1', 'new'], 'adding drops the oldest ID');
console.log('inbox model tests passed');
