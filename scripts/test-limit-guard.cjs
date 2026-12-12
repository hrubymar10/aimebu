// The status-only account-limit wording is pure browser-module code (no DOM).
'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

// limit-guard-format.js imports the percent formatter; both sources run in one scope with the import lines and export keywords stripped.
const strip = text => text.replace(/^import .*\n/gm, '').replace(/^export /gm, '');
const source = strip(fs.readFileSync(path.join(__dirname, '..', 'web', 'js', 'percent-text.js'), 'utf8')) + strip(fs.readFileSync(path.join(__dirname, '..', 'web', 'js', 'limit-guard-format.js'), 'utf8'));
const context = {};
vm.createContext(context);
vm.runInContext(source + '\nglobalThis.api = { guardSentence, guardHealthRow, heldTools };', context);
const { guardSentence, guardHealthRow, heldTools } = context.api;
const view = (state, percent, extra = {}) => ({ held: state === 'limit', result: { state, profile: 'main', percent, window: 'weekly', limit: 95 }, ...extra });

assert.equal(guardSentence('Claude', view('limit', 95)), 'Claude (main) is at 95% of its weekly window: new turns are held, running ones finish.');
assert.equal(guardSentence('Claude', view('limit', 95), 'left'), 'Claude (main) has 5% left of its weekly window: new turns are held, running ones finish.');
assert.equal(guardSentence('Claude', view('ok', 40)), 'Claude (main) is at 40% of its weekly window.');
assert.equal(guardSentence('Claude', view('ok', 42.7)), 'Claude (main) is at 42.7% of its weekly window.', 'a fractional reading keeps one decimal');
assert.equal(guardSentence('Claude', view('ok', 42.04)), 'Claude (main) is at 42% of its weekly window.', 'rounded to the tenth first, so 42.04 is 42%');
assert.equal(guardSentence('Claude', view('unknown', null)), 'Claude: no clear usage reading yet, nothing is held.');
assert.equal(guardHealthRow('claude', 'Claude', view('ok', 40)), null);
const row = guardHealthRow('claude', 'Claude', view('limit', 95));
assert.deepEqual({ tool: row.tool, state: row.state, held: row.held, percent: row.percent, limit: row.limit }, { tool: 'claude', state: 'limit', held: true, percent: 95, limit: 95 });
assert.equal(heldTools({ tools: { claude: view('limit', 95), codex: view('ok', 5) } }), 1);
assert.equal(heldTools(null), 0);
console.log('limit guard format test passed');
