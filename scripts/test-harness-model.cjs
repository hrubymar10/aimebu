// The Harnesses page's pure rules (web/js/pages/harnesses/model.js), run in a vm.
'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const load = name => fs.readFileSync(path.join(__dirname, '..', 'web', 'js', name), 'utf8').replace(/^import[^\n]*$/gm, '').replace(/^export /gm, '');
const shared = fs.readFileSync(path.join(__dirname, '..', 'web', 'js', 'model-order.js'), 'utf8');
assert.ok(!/^import /m.test(shared), 'model-order.js stays import-free so it can run here');
const source = load('model-order.js') + load('time.js') + load('pages/harnesses/model.js');
const context = {};
vm.createContext(context);
vm.runInContext(source.replace(/^export /gm, '') + '\nglobalThis.api = { modelCount, modelCount, PROVIDERS_MAX, emptyProvider, editableProvider, addProvider, removeProvider, updateProvider, providersError, providersBody, providerInUse, removeWithModelsLabel, inUseMessage, keyState, providerModelWarning, suggestionState, addSuggestions, MODELS_MAX, familyName, harnessLabel, addFoundModels, detectionFailure, lines, pairs, harnessFromLauncher, harnessStatus, harnessTitle, persistedDefinition, formFromHarness, launcherBody, enabledBody, createBody, addModel, removeModel, updateModel, modelsError, initialModels, detectNotes, detectInfo, sortModels, machineSummary, FAMILIES, tabTitle, staleModelsMessage, chosenHarness, tabKeyTarget, defaultLabel };', context);
const m = context.api;
const plain = value => JSON.parse(JSON.stringify(value));

// A launcher row reads as the saved definition plus what the supervisor observed.
const row = { config: { id: 'mln_1', tool: 'codex', name: 'harness-docker', label: '', command: 'docker', args: ['--a'], env_refs: { T: 'S' }, enabled: true, containerized: true, agent_server_url: '', path_maps: [{ host: '/h', visible: '/v' }], visible_roots: ['/r'], supports_toolbox: true }, resolved_command: '/usr/bin/docker', version: '29.1', available: true, active_agents: 2, models: [{ slug: 'm', label: 'M', note: '', default: true }] };
const harness = m.harnessFromLauncher(row);
assert.deepEqual([harness.variant, harness.launcher_path, harness.version, harness.active_agents, harness.models.length], ['harness-docker', '/usr/bin/docker', '29.1', 2, 1]);
assert.equal(m.harnessFromLauncher({ config: { id: 'x', name: 'n' } }).active_agents, 0, 'missing counts are zero');
assert.deepEqual([m.harnessStatus(harness), m.harnessStatus({ ...harness, available: false }), m.harnessStatus({ ...harness, enabled: false })], ['Available', 'Unavailable', 'Disabled']);
assert.equal(m.harnessTitle(harness), 'Codex · harness-docker', 'an unlabelled harness is named by its family and variant');
assert.equal(m.familyName('mystery'), 'mystery');

// Saves send only the saved definition, never what was observed or the models.
const definition = plain(m.persistedDefinition(harness));
for (const key of ['variant', 'launcher_path', 'version', 'available', 'unavailable_reason', 'active_agents', 'models']) assert.ok(!(key in definition), `${key} is not sent back`);
assert.deepEqual(plain(m.enabledBody(harness, false)), { ...definition, enabled: false }, 'the Enabled switch sends the saved definition with the new value only');
const form = m.formFromHarness(harness);
assert.deepEqual(plain(form), { label: '', command: 'docker', args: '--a', env_refs: 'T=S', containerized: true, agent_server_url: '', path_maps: '/h → /v', visible_roots: '/r', supports_toolbox: true });
const edited = { ...form, label: ' Box ', command: ' /opt/docker ', args: 'one\n\n two ', env_refs: 'A=B\nC = D', path_maps: '/a → /b', visible_roots: '' };
assert.deepEqual(plain(m.launcherBody(harness, edited, false)), { ...definition, label: 'Box', enabled: false, command: '/opt/docker', args: ['one', 'two'], env_refs: { A: 'B', C: 'D' }, containerized: true, agent_server_url: '', path_maps: [{ host: '/a', visible: '/b' }], visible_roots: [], supports_toolbox: true });
assert.throws(() => m.launcherBody(harness, { ...form, env_refs: 'nope' }, true), /Use one = pair per line/);
assert.throws(() => m.pairs('=x', '='), /pair per line/, 'a pair needs both sides');
assert.deepEqual(plain(m.createBody({ tool: 'pi', label: 'Pi', command: 'pi', containerized: true })), { tool: 'pi', label: 'Pi', command: 'pi', args: [], env_refs: {}, enabled: true, containerized: true, path_maps: [], visible_roots: [], supports_toolbox: false }, 'a containerized Pi has no agent toolbox');
assert.equal(m.createBody({ tool: 'pi', containerized: false }).supports_toolbox, true);

// The model list: exact ids, no default, duplicates are ignored, OpenCode ids are provider/model.
let models = m.addModel([], 'codex', ' gpt-a ', '', ' note ');
assert.deepEqual(plain(models), [{ slug: 'gpt-a', label: 'gpt-a', note: 'note', source: 'manual' }]);
models = m.addModel(models, 'codex', 'gpt-b', 'B');
assert.equal(m.addModel(models, 'codex', 'gpt-b'), models, 'a listed slug leaves the list as it is');
assert.throws(() => m.addModel(models, 'codex', 'bad id'), /"bad id" is not a valid model id/);
assert.throws(() => m.addModel([], 'opencode', 'model'), /provider\/model/);
assert.equal(m.addModel([], 'opencode', 'p/model').length, 1);
assert.deepEqual(plain(m.removeModel(models, 'gpt-a')), [{ slug: 'gpt-b', label: 'B', note: '', source: 'manual' }], 'removing a model removes just that one');
assert.equal(m.updateModel(models, 'gpt-b', { note: 'n' })[1].note, 'n');
assert.equal(models[1].note, '', 'updates return a new list and leave the old one alone');
assert.equal(m.modelsError([]), '', 'an empty list is allowed');
assert.equal(m.modelsError(models), '');
assert.deepEqual(plain(m.sortModels([
  { slug: 'z-10', label: 'Z 10' }, { slug: 'z-2', label: 'z 2' }, { slug: 'a', label: 'A' },
])).map(model => model.slug), ['a', 'z-10', 'z-2'], 'a-z with numeric runs larger-first (model-order.js)');
// Auto-fill after adding from auto-detect: at most MODELS_MAX, already listed ones skipped.
const candidates = Array.from({ length: m.MODELS_MAX + 2 }, (_, index) => ({ slug: `pi-${index}`, label: index === 1 ? '' : `Pi ${index}`, already_listed: index === 0 }));
const filled = m.initialModels(candidates);
assert.deepEqual([filled.models.length, filled.cut, filled.models[0].slug, filled.models[0].label], [m.MODELS_MAX, 1, 'pi-1', 'pi-1']);
assert.deepEqual(plain(m.initialModels(undefined)), { models: [], cut: 0 });
assert.equal(m.detectNotes([{ saved: true, cut: 0 }]), '');
assert.equal(m.detectNotes([{ saved: true, cut: 2, kept: m.MODELS_MAX }, { saved: false, cut: 0, reason: 'It failed.' }]), 'A harness has no models yet. It failed. Open Models to retry Auto-detect, in a folder you choose if the harness needs one, or add a model by hand.');
assert.equal(m.detectInfo([{ saved: true, cut: 0 }]), '');
assert.equal(m.detectInfo([{ saved: true, cut: 2, kept: m.MODELS_MAX }]), `A harness offered more than ${m.MODELS_MAX} models. The first ${m.MODELS_MAX} were added; open Models to choose others.`);
assert.ok(m.detectNotes([{ saved: false }, { saved: false }]).startsWith('2 harnesses have no models yet. Open Models'));

assert.equal(m.machineSummary({ approved: false }), 'Approval pending');
assert.equal(m.machineSummary({ approved: true }), 'Never connected');
assert.ok(m.machineSummary({ last_seen: '2026-10-21T10:00:00Z' }).startsWith('Last seen '));
// The label a card names a harness by, and the capped list from detected models.
assert.equal(m.harnessLabel({ tool: 'codex', containerized: true }), 'Codex (Docker)');
assert.equal(m.harnessLabel({ tool: 'pi', label: 'Mine' }), 'Mine');
const nearlyFull = Array.from({ length: m.MODELS_MAX - 1 }, (_, index) => ({ slug: `m-${index}`, label: '', note: '' }));
const fill = m.addFoundModels(nearlyFull, 'codex', [{ slug: 'x-1', label: 'X1' }, { slug: 'x-2', label: 'X2' }]);
assert.deepEqual([fill.models.length, fill.added, fill.status], [m.MODELS_MAX, 1, `1 added to the list (limit ${m.MODELS_MAX}). Save models to keep them.`]);
assert.equal(m.addFoundModels(fill.models, 'codex', [{ slug: 'x-3' }]).status, `The list is full (limit ${m.MODELS_MAX}).`);
assert.equal(m.addFoundModels([], 'codex', []).status, 'Nothing new to add.');

const notVisible = { code: 'detect_failed', detectDir: '/home/x/.aimebu2/detect', message: "Couldn't detect the models: the folder does not exist or is not visible in the harness container." };
assert.deepEqual(plain(m.detectionFailure(notVisible, true)), { summary: 'Detection blocked — please mount /home/x/.aimebu2/detect to your harness Docker, or pick a mounted folder below.', detail: notVisible.message });
assert.deepEqual(plain(m.detectionFailure({ code: 'detect_failed', message: "Couldn't detect the models: pi reports no models — is it logged in? Run /login in it" }, true)), { summary: 'pi reports no models — is it logged in? Run /login in it', detail: "Couldn't detect the models: pi reports no models — is it logged in? Run /login in it" });
assert.deepEqual(plain(m.detectionFailure({ code: 'detect_failed', message: 'timed out' }, true)), { summary: 'timed out', detail: '' });
assert.deepEqual(plain(m.detectionFailure({ code: 'detect_failed', message: 'exit status 1' }, false)), { summary: 'Model detection failed. Check the harness or try another folder.', detail: 'exit status 1' });
assert.deepEqual(plain(m.detectionFailure({}, false)), { summary: "Couldn't detect the models.", detail: '' });

// Mistral Vibe is a family like the others, and a read keeps the revision of the stored models so a save can name it.
assert.deepEqual(plain(m.FAMILIES).map(([key]) => key), ['claude', 'codex', 'pi', 'opencode', 'vibe']);
assert.equal(m.familyName('vibe'), 'Mistral Vibe');
assert.equal(m.harnessFromLauncher({ ...row, models_rev: 'r7' }).models_rev, 'r7');
assert.equal(m.harnessFromLauncher(row).models_rev, '', 'a row without a revision reads as an empty one');
assert.ok(!('models_rev' in plain(m.persistedDefinition(m.harnessFromLauncher({ ...row, models_rev: 'r7' })))), 'the revision is never sent back with the harness definition');

// The tab of a harness in the list beside the detail.
assert.deepEqual([0, 1, 13].map(n => m.modelCount({ models: Array(n).fill({}) })), ['0 models', '1 model', '13 models']);
assert.equal(m.tabTitle({ ...harness, label: 'Docker Codex' }), 'Docker Codex: Available, 1 models');
assert.equal(m.tabTitle({ ...harness, enabled: false, models: [] }), 'harness-docker: Disabled, 0 models');
assert.equal(m.chosenHarness([{ id: 'a' }, { id: 'b' }], 'b'), 'b', 'the chosen harness stays chosen');
assert.equal(m.chosenHarness([{ id: 'a' }, { id: 'b' }], 'gone'), 'a', 'a harness that is gone falls back to the first');
assert.equal(m.chosenHarness([], 'a'), '', 'no harness, nothing chosen');
assert.deepEqual([['ArrowDown', 0], ['ArrowDown', 2], ['ArrowUp', 0], ['ArrowUp', 2], ['Home', 1], ['End', 1], ['ArrowRight', 2], ['ArrowLeft', 0], ['x', 1]].map(([key, at]) => m.tabKeyTarget(key, at, 3)), [1, 0, 2, 1, 0, 2, 0, 2, -1], 'the arrow keys (down and right forward, up and left back) wrap; Home and End jump; other keys do nothing');

// A role default is named by its machine, harness and model, or by its ids while the harness is unknown.
const item = { launcher_id: 'mln_x', model: 'm' };
assert.equal(m.defaultLabel(item, null, undefined), 'mln_x · m');
assert.equal(m.defaultLabel(item, { harness: { label: 'Codex', models: [{ slug: 'm', label: 'Model M' }] }, machine: 'Host' }, undefined), 'Host · Codex · Model M');
assert.equal(m.defaultLabel(item, { harness: { name: 'native', models: [] }, machine: 'Host' }, undefined), 'Host · native · m (unavailable)', 'a model the harness no longer lists is marked unavailable');
assert.equal(m.defaultLabel(item, { harness: { name: 'native', models: [{ slug: 'other' }] }, machine: 'Host' }, undefined), 'Host · native · m (unavailable)', 'an unlisted model among listed ones is marked unavailable');
assert.equal(m.defaultLabel(item, null, { machine: 'Other', label: 'Pi', models: [{ slug: 'm', label: 'Local' }] }), 'Other · Pi · Local', 'another machine\'s harness is named by its own machine');
assert.equal(m.staleModelsMessage({ label: 'Claude Code', name: 'native' }), 'Someone changed the models of Claude Code in the meantime. The list was reloaded; make your changes again.');
assert.equal(m.staleModelsMessage({ name: 'native' }), 'Someone changed the models of native in the meantime. The list was reloaded; make your changes again.');


// Custom providers: aimebu stores the ids only, so a row is an id and a save sends the ids and the revision. Everything else is the machine's
// live OpenCode config: the panel shows it read-only, the key's state comes from that read plus the key-status answer, and a model without a
// context limit is flagged with the keys to set: a turn on it fails to start.
{
  const stored = { id: 'acme' };
  const editable = m.editableProvider({ ...stored, name: 'Acme', base_url: 'https://acme.example/v1' });
  assert.deepEqual(plain(editable), { id: 'acme' }, 'a stored provider becomes the id alone');
  assert.deepEqual(plain(m.providersBody([editable], 'p1')), { providers: [{ id: 'acme' }], expected_rev: 'p1' });
  assert.deepEqual(plain(m.providersBody([editable], 'p1', true)), { providers: [{ id: 'acme' }], expected_rev: 'p1', remove_models: true }, 'remove_models only when asked');
  assert.deepEqual(plain(m.providersBody([editable], '')), { providers: [{ id: 'acme' }], expected_rev: '' }, 'the revision is whatever the edit started from');
  const bad = change => m.providersError([{ ...editable, ...change }]);
  assert.equal(bad({}), '');
  assert.match(bad({ id: 'Bad Id' }), /lowercase letters/); assert.match(bad({ id: '' }), /lowercase letters/); assert.match(bad({ id: '1acme' }), /starting with a letter/);
  assert.match(m.providersError([editable, editable]), /Two providers are called acme/);
  assert.equal(m.addProvider(Array.from({ length: m.PROVIDERS_MAX }, () => editable), undefined).length, m.PROVIDERS_MAX, 'the list stops at its limit');
  assert.deepEqual(plain(m.addProvider([], { id: 'lab', name: 'Lab' })), [{ id: 'lab' }], 'an added row keeps its id only');
  assert.deepEqual(plain(m.removeProvider([1, 2, 3], 1)), [1, 3]);
  assert.deepEqual(plain(m.updateProvider([{ id: 'a' }, { id: 'b' }], 1, { id: 'c' })), [{ id: 'a' }, { id: 'c' }]);
  assert.equal(m.harnessFromLauncher({ config: { id: 'x', name: 'n' }, providers: [stored], providers_rev: 'p9' }).providers_rev, 'p9');
  assert.equal('providers' in m.persistedDefinition({ id: 'x', providers: [stored], providers_rev: 'p9' }), false, 'a launcher save never carries the providers');
  assert.deepEqual(plain(m.providerInUse({ code: 'provider_in_use', body: { provider_id: 'acme', model_count: 2 } })), { providers: [{ id: 'acme', count: 2 }], count: 2 }, 'an older answer names one provider');
  const two = m.providerInUse({ code: 'provider_in_use', body: { provider_id: 'acme', model_count: 2, in_use: [{ provider_id: 'acme', model_count: 2 }, { provider_id: 'lab', model_count: 1 }] } });
  assert.deepEqual(plain(two), { providers: [{ id: 'acme', count: 2 }, { id: 'lab', count: 1 }], count: 3 }, 'every provider that would lose models is listed');
  assert.equal(m.providerInUse({ code: 'other' }), null);
  assert.deepEqual([m.removeWithModelsLabel(m.providerInUse({ code: 'provider_in_use', body: { provider_id: 'acme', model_count: 1 } })), m.removeWithModelsLabel(two)], ['Remove acme with its 1 model', 'Remove acme, lab with their 3 models']);
  assert.equal(m.inUseMessage(two), 'acme (2), lab (1) still have models listed.');
  // A model's limits are the config's: a declared context limit is shown, and a missing one names the keys to set, never a fallback point.
  assert.equal(m.providerModelWarning({ id: 'big', context_tokens: 128000, output_tokens: 8192 }), '');
  assert.equal(m.providerModelWarning({ id: 'small', context_tokens: 32000 }), '', 'a context limit alone is enough to start a turn');
  assert.equal(m.providerModelWarning({ id: 'small' }), 'no context limit in opencode config: set limit.context and limit.output, a turn on it fails to start', 'no limit at all: both keys are named');
  assert.equal(m.providerModelWarning({ id: 'small', output_tokens: 2000 }), 'no context limit in opencode config: set limit.context, a turn on it fails to start', 'an output limit alone is not a context limit');
  // The key's state: the config's variable name and the key-status answer, never a value.
  const key = (live, status) => m.keyState(live, status);
  assert.deepEqual([key(null, null).text, key({ id: 'acme', present: false }, null).text], ['Not in the OpenCode config', 'Not in the OpenCode config'], 'a provider the config does not declare has no key to check');
  assert.equal(key({ id: 'acme', present: true }, null).text, 'No key variable');
  assert.equal(key({ id: 'acme', present: true, key_env: 'ACME_KEY' }, null).text, 'Key not checked');
  assert.equal(key({ id: 'acme', present: true, key_env: 'ACME_KEY' }, { machine_online: false }).text, 'Machine offline: key not checked');
  assert.equal(key({ id: 'acme', present: true, key_env: 'ACME_KEY' }, { machine_online: true, supervisor_supported: false }).text, 'Supervisor update needed to check the key');
  assert.equal(key({ id: 'acme', present: true, key_env: 'ACME_KEY' }, { machine_online: true, supervisor_supported: true, keys: [{ provider_id: 'acme', set: true }] }).text, 'ACME_KEY is set');
  assert.equal(key({ id: 'acme', present: true, key_env: 'ACME_KEY' }, { machine_online: true, supervisor_supported: true, keys: [{ provider_id: 'acme', set: false }] }).text, 'ACME_KEY is not set on that machine');
  assert.equal(key({ id: 'acme', present: true, key_env: 'ACME_KEY' }, { machine_online: true, supervisor_supported: true, keys: [{ provider_id: 'acme', set: null }], error: 'no answer' }).text, 'Key not checked: no answer');
  assert.equal(key({ id: 'acme', present: true, key_env: 'ACME_KEY' }, { machine_online: true, supervisor_supported: true, keys: [{ provider_id: 'lab', set: true }] }).text, 'Key not checked', 'another provider\u2019s answer is not this one');
  // Import suggestions: one already there, one with a problem or an inline key is not taken; the others join the unsaved list as ids.
  const suggestion = (id, extra = {}) => ({ provider: { id, name: id, npm: '@ai-sdk/openai-compatible', base_url: `https://${id}.example/v1`, key_env: '' }, models: [], ...extra });
  const picked = [suggestion('acme'), suggestion('lab', { inline_key: true }), suggestion('bad', { problem: 'nope' }), suggestion('team', { already_added: true }), suggestion('fresh')];
  assert.deepEqual(['acme', 'lab', 'bad', 'team', 'fresh'].map(id => m.suggestionState(picked.find(item => item.provider.id === id), [editable])), ['already', 'problem', 'problem', 'already', 'ok']);
  const result = m.addSuggestions([editable], picked);
  assert.deepEqual(plain(result.providers.map(item => item.id)), ['acme', 'fresh']);
  assert.equal(result.taken, 1); assert.match(result.status, /1 added to the list\. Save providers to keep it\./);
  assert.equal(m.addSuggestions([editable], [suggestion('acme')]).status, 'Nothing new to add.');
  // Only what was added counts: an inline-key suggestion that was not taken (the list is full, or its id is there) does not.
  const full = Array.from({ length: m.PROVIDERS_MAX - 1 }, (_, index) => m.editableProvider({ id: `p${index}` }));
  const capped = m.addSuggestions(full, [suggestion('one'), suggestion('two', { inline_key: true })]);
  assert.deepEqual([capped.taken, capped.status], [1, '1 added to the list. Save providers to keep it.']);
  assert.equal(m.addSuggestions(Array.from({ length: m.PROVIDERS_MAX }, (_, index) => m.editableProvider({ id: `p${index}` })), [suggestion('one')]).status, `The list is full (limit ${m.PROVIDERS_MAX}).`);
}
console.log('harness model tests passed');
