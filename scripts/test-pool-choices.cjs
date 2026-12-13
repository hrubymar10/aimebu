// The default-agent rows' choice model (web/js/pool-choices.js over the shared model-order and model-choice rules), run in a vm: the words of
// an entry, the picker's groups in catalog order, the a-z-with-numbers order inside a group, the search, and the entry a row keeps when the
// catalog no longer offers it.
'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const read = name => fs.readFileSync(path.join(__dirname, '..', 'web', 'js', name), 'utf8');
const strip = text => text.replace(/^import .*$/gm, '').replace(/^export /gm, '');
const context = {};
vm.createContext(context);
vm.runInContext([strip(read('model-order.js')), strip(read('model-choice.js')), strip(read('pool-choices.js')),
  'globalThis.api = { choiceKey, choiceText, choiceGroup, matchesChoice, entryLabel, rowChoices, choiceOf, modelChoice };'].join('\n'), context);
const api = context.api;
const plain = value => JSON.parse(JSON.stringify(value));

const choices = [
  { launcher_id: 'pi', model: 'cloud/zulu', label: 'Pi · cloud/zulu', group: 'Pi', effort_levels: ['low'] },
  { launcher_id: 'pi', model: 'cloud/alpha', label: 'Pi · cloud/alpha', group: 'Pi' },
  { launcher_id: 'docker', model: 'acme/claude-sonnet-5', label: 'Claude (Docker) · acme/claude-sonnet-5', group: 'Claude (Docker)' },
  { launcher_id: 'docker', model: 'acme/claude-sonnet-5-5', label: 'Claude (Docker) · acme/claude-sonnet-5-5', group: 'Claude (Docker)' },
];

// An entry is named by its launcher and model; a model the catalog no longer offers keeps its words, called unavailable.
assert.equal(api.choiceKey({ launcher_id: 'pi', model: 'a' }), 'pi:a');
assert.equal(api.entryLabel({ launcher_id: 'l1', model: 'a' }, choices), 'l1 · unknown/a (unavailable)');
assert.equal(api.entryLabel({ launcher_id: 'pi', model: 'cloud/alpha' }, choices), 'Pi · cloud/alpha');
assert.equal(api.choiceText({ launcher_id: 'pi', model: 'x', label: 'Pi · x' }), 'Pi · x');
assert.equal(api.choiceGroup({ launcher_id: 'pi', model: 'x', label: 'Pi · x' }), 'pi');
assert.equal(api.choiceGroup({ launcher_id: 'pi', model: 'x', label: 'Pi · x', group: 'Pi' }), 'Pi');

// The picker's rows: groups in the catalog's order, each group's models sorted by compareModelNames (a-z, larger numbers first), every row
// carrying its group's caption and the value it is picked by.
const rows = plain(api.rowChoices(choices));
assert.deepEqual(rows.map(row => [row.group, row.value]), [['Pi', 'pi:cloud/alpha'], ['Pi', 'pi:cloud/zulu'], ['Claude (Docker)', 'docker:acme/claude-sonnet-5-5'], ['Claude (Docker)', 'docker:acme/claude-sonnet-5']]);
assert.equal(rows[0].text, 'Pi · cloud/alpha');
assert.equal(api.choiceOf(choices, { launcher_id: 'pi', model: 'cloud/zulu' }).model, 'cloud/zulu');
assert.equal(api.choiceOf(choices, { launcher_id: 'l1', model: 'a' }), null);

// Filter models narrows the rows but a row keeps its own choice; the search runs over the words, the title, the model id and the launcher.
assert.deepEqual(plain(api.rowChoices(choices, { launcher_id: 'pi', model: 'cloud/zulu' }, 'claude')).map(row => row.value), ['docker:acme/claude-sonnet-5-5', 'docker:acme/claude-sonnet-5', 'pi:cloud/zulu']);
assert.deepEqual(plain(api.rowChoices(choices, null, 'zulu')).map(row => row.value), ['pi:cloud/zulu']);
assert.equal(api.matchesChoice(choices[0], ''), true);
assert.equal(api.matchesChoice({ launcher_id: 'pi', model: 'x', label: 'Pi · x', title: 'X · Box' }, 'box'), true);

// A pool entry the catalog no longer offers is listed first, unavailable, so the row shows what it holds and cannot pick it anew.
const gone = plain(api.rowChoices(choices, { launcher_id: 'l1', model: 'a' }));
assert.deepEqual([gone.length, gone[0].value, gone[0].text, gone[0].unavailable, gone[0].group], [5, 'l1:a', 'l1 · unknown/a (unavailable)', true, '']);
assert.deepEqual(plain(api.rowChoices([], { launcher_id: 'l1', model: 'a' })).map(row => row.value), ['l1:a']);

// The shared model-choice rule behind the pickers: a harness with no provider control (claude, codex) shows its plain slug — the value the
// dialogs send — while a harness that takes providers keeps its prefix and an unknown harness keeps the unknown/ fallback.
assert.equal(api.modelChoice('claude-sonnet-5-5', 'Sonnet 5.5', 'claude').text, 'claude-sonnet-5-5', 'claude shows the plain slug the dialog sends');
assert.equal(api.modelChoice('claude-opus-5-5', '', 'Claude Code (Docker)').text, 'claude-opus-5-5', 'the docker harness family is claude too');
assert.equal(api.modelChoice('gpt-6-sol', '', 'codex').text, 'gpt-6-sol', 'codex shows the plain slug');
assert.equal(api.modelChoice('acme/claude-sonnet-5', '', 'claude').text, 'acme/claude-sonnet-5', 'a slug that carries its own provider is shown as it stands');
assert.equal(api.modelChoice('zulu', '', 'pi').text, 'ollama-cloud/zulu', 'a harness with providers keeps its prefix');
assert.equal(api.modelChoice('a', '', '').text, 'unknown/a', 'an unknown harness keeps the unknown fallback');

console.log('pool choice tests passed');
