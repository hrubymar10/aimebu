// The reasoning-effort rules of the web UI (web/js/effort.js over message-usage-format.js), run in a vm: the select options per model, the
// no-control state, the value kept across a model change, the pool entry body, and the words for each source (unknown never shows a level).
'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const read = name => fs.readFileSync(path.join(__dirname, '..', 'web', 'js', name), 'utf8');
const strip = text => text.replace(/^import .*$/gm, '').replace(/^export /gm, '');
const context = { Intl };
vm.createContext(context);
vm.runInContext(strip(read('message-usage-format.js')) + strip(read('effort.js')) + '\nglobalThis.api = { levelsOf, effortOptions, keepEffort, poolItem, spawnEffort, preferenceText, snapshotText, snapshotNote, cardEffortText, effortName, HARNESS_DEFAULT, NO_CONTROL };', context);
const api = context.api;
const plain = value => JSON.parse(JSON.stringify(value));

// The select offers "Harness default" (empty value) and the model's own levels only; levels outside the vocabulary are dropped.
assert.deepEqual(plain(api.levelsOf({ effort_levels: ['low', 'medium', 'high', 'bogus'] })), ['low', 'medium', 'high']);
assert.deepEqual(plain(api.levelsOf({})), []);
assert.deepEqual(plain(api.levelsOf(null)), []);
const claude = plain(api.effortOptions(['low', 'medium', 'high']));
assert.equal(claude.disabled, false);
assert.deepEqual(claude.options.map(o => [o.value, o.label]), [['', 'Harness default'], ['low', 'Low'], ['medium', 'Medium'], ['high', 'High']]);
assert.deepEqual(plain(api.effortOptions(['off', 'minimal', 'low', 'medium', 'high', 'xhigh', 'max'])).options.map(o => o.value), ['', 'off', 'minimal', 'low', 'medium', 'high', 'xhigh', 'max']);

// A model with no levels shows "No effort control" and is disabled; a saved level the model no longer offers stays visible and flagged.
assert.deepEqual(plain(api.effortOptions([])), { disabled: true, options: [{ value: '', label: 'No effort control' }] });
const stale = plain(api.effortOptions(['low'], 'max'));
assert.equal(stale.disabled, false);
assert.deepEqual(stale.options.at(-1), { value: 'max', label: 'Max (not offered)' });

// Changing the model keeps a level the new model offers and otherwise falls back to the harness default (null).
assert.equal(api.keepEffort(['low', 'high'], 'high'), 'high');
assert.equal(api.keepEffort(['low'], 'high'), null);
assert.equal(api.keepEffort([], 'high'), null);
assert.equal(api.keepEffort(['low'], null), null);
assert.equal(api.keepEffort(['low'], ''), null);

// A pool entry and a spawn body carry effort only when one is set.
assert.deepEqual(plain(api.poolItem({ launcher_id: 'l', model: 'm', effort: 'high', extra: 1 })), { launcher_id: 'l', model: 'm', effort: 'high' });
assert.deepEqual(plain(api.poolItem({ launcher_id: 'l', model: 'm', effort: null })), { launcher_id: 'l', model: 'm' });
assert.deepEqual(plain(api.spawnEffort('low')), { effort: 'low' });
assert.deepEqual(plain(api.spawnEffort('')), {});
assert.deepEqual(plain(api.spawnEffort(null)), {});

// The snapshot's words, one per source. Unknown never invents a level, even when a level is present.
const snap = (effort_source, effort_requested, effort_effective, effort_provider_value = null) => ({ effort_source, effort_requested, effort_effective, effort_provider_value });
assert.equal(api.snapshotText(snap('launch_explicit', 'high', 'high')), 'High (chosen at launch)');
assert.equal(api.snapshotText(snap('launch_explicit', 'xhigh', null)), 'Extra high (chosen at launch)');
assert.equal(api.snapshotText(snap('harness_default', null, null)), 'Harness default');
assert.equal(api.snapshotText(snap('harness_default', null, 'medium')), 'Medium (harness default)');
assert.equal(api.snapshotText(snap('unknown', null, null)), 'unknown');
assert.equal(api.snapshotText(snap('unknown', 'high', 'high')), 'unknown', 'unknown shows no level');
assert.equal(api.snapshotText({}), 'unknown');
assert.equal(api.snapshotText(undefined), 'unknown');
assert.equal(api.snapshotText(snap('mystery', 'high', 'high')), 'unknown');

// The notes never claim the provider honored the level; the provider's own spelling is added when recorded.
assert.match(api.snapshotNote(snap('launch_explicit', 'high', 'high')), /does not prove what the provider honored/);
assert.match(api.snapshotNote(snap('launch_explicit', 'high', 'high', 'budget_tokens=8000')), /"budget_tokens=8000"/);
assert.doesNotMatch(api.snapshotNote(snap('launch_explicit', 'high', 'high')), /Sent to the provider/);

// The preference words, and the card line: the latest snapshot when the card carries one, else the preference, and nothing without either.
assert.equal(api.preferenceText(null), 'Harness default');
assert.equal(api.preferenceText('low'), 'Low (asked of the harness)');
assert.equal(api.cardEffortText({ effort_preference: 'high' }), 'Effort: High (preference)');
assert.equal(api.cardEffortText({ effort_preference: null }), 'Effort: Harness default');
assert.equal(api.cardEffortText({}), '');
assert.equal(api.cardEffortText({ effort_preference: 'high', latest_usage: snap('harness_default', null, null) }), 'Effort: Harness default');
assert.equal(api.cardEffortText({ effort_preference: 'high', latest_usage: snap('launch_explicit', 'high', 'high') }), 'Effort: High (chosen at launch)');
assert.equal(api.cardEffortText({ effort_preference: 'high', latest_usage: snap('unknown', null, null) }), 'Effort: unknown');

console.log('effort model ok');
