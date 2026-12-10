// The one model-name comparator every model list sorts with (web/js/model-order.js), run in a vm: the owner's examples, the a-z rule and the
// tie where one name continues the other.
'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const source = fs.readFileSync(path.join(__dirname, '..', 'web', 'js', 'model-order.js'), 'utf8');
assert.ok(!/^import /m.test(source), 'model-order.js stays import-free so it can run here');
const context = {};
vm.createContext(context);
vm.runInContext(source.replace(/^export /gm, '') + '\nglobalThis.compareModelNames = compareModelNames;', context);
const compare = context.compareModelNames;
const order = names => [...names].sort(compare);

// The owner's examples: numeric runs read as numbers, larger first, and the longer name before the one it continues.
assert.deepEqual(order([
  'claude-sonnet-3-6', 'claude-sonnet-5', 'claude-sonnet-5-5', 'claude-sonnet-4-5',
]), ['claude-sonnet-5-5', 'claude-sonnet-5', 'claude-sonnet-4-5', 'claude-sonnet-3-6']);
assert.deepEqual(order(['gpt-5.6-luna', 'gpt-6-sol']), ['gpt-6-sol', 'gpt-5.6-luna']);

// Plain a-z outside the numbers (the digits themselves come out larger-first), case-insensitive; the provider prefix sorts like any other text.
assert.deepEqual(order(['opus', 'Alpha', 'gpt-6-sol', 'gpt-5.6-luna']), ['Alpha', 'gpt-6-sol', 'gpt-5.6-luna', 'opus']);
assert.deepEqual(order(['GPT-6-SOL', 'gpt-5.6-luna']), ['GPT-6-SOL', 'gpt-5.6-luna']);
assert.deepEqual(order(['anthropic/claude-sonnet-5', 'anthropic/claude-sonnet-5-5', 'openai/gpt-6-sol']),
  ['anthropic/claude-sonnet-5-5', 'anthropic/claude-sonnet-5', 'openai/gpt-6-sol']);

// Two digits of different widths: 10 after 9.
assert.deepEqual(order(['model-9', 'model-10', 'model-2']), ['model-10', 'model-9', 'model-2']);

// Equal names compare equal, so a sort stays stable about them.
assert.equal(compare('claude-sonnet-5-5', 'CLAude-Sonnet-5-5'), 0);

// One model list keeps the default first: the sorters above the comparator put it there, the comparator itself does not care.
assert.equal(compare('a', 'b') * compare('b', 'a'), -1);

console.log('model order tests passed');
