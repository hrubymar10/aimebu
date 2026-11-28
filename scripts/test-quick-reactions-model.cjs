'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const source = fs.readFileSync(path.join(__dirname, '..', 'web/js/quick-reactions.js'), 'utf8')
  .replace(/^import .*;\n/gm, '').replace(/^export /gm, '');
const requests = [];
const signal = value => ({ value });
const request = (url, options = {}) => new Promise((resolve, reject) => requests.push({ url, options, resolve, reject }));
const context = vm.createContext({ signal, request });
vm.runInContext(source + '\nglobalThis.model = { quickReactions, loadQuickReactions, chooseQuickReaction, resetQuickReactions };', context);
const { quickReactions, loadQuickReactions, chooseQuickReaction, resetQuickReactions } = context.model;
const tick = () => new Promise(resolve => setImmediate(resolve));

async function main() {
  const aLoad = loadQuickReactions();
  assert.equal(requests.length, 1);
  resetQuickReactions();
  const bLoad = loadQuickReactions();
  const bChoice = chooseQuickReaction(0, '🚀');
  assert.equal(requests.length, 2, 'the choice waits for B to load before sending PUT');
  requests[0].resolve({ emoji: ['🎉', '👀', '🙏'] });
  await aLoad;
  assert.deepEqual(Array.from(quickReactions.value), ['👍', '🆗', '✅'], 'A late response cannot replace B defaults');
  assert.equal(requests.length, 2, 'A completion cannot release B choice');
  requests[1].resolve({ emoji: ['✅', '🆗', '👍'] });
  await bLoad;
  await tick();
  assert.equal(requests.length, 3, 'B PUT begins only after its GET completed');
  assert.deepEqual(Array.from(requests[2].options.body.emoji), ['🚀', '🆗', '👍']);
  requests[2].resolve({ emoji: ['🚀', '🆗', '👍'] });
  assert.equal(await bChoice, true);
  assert.deepEqual(Array.from(quickReactions.value), ['🚀', '🆗', '👍']);

  const oldChoice = chooseQuickReaction(1, '👀');
  assert.equal(requests.length, 4);
  resetQuickReactions();
  const newLoad = loadQuickReactions();
  requests[4].resolve({ emoji: ['👍', '🎉', '✅'] });
  await newLoad;
  requests[3].resolve({ emoji: ['🚀', '👀', '👍'] });
  assert.equal(await oldChoice, false);
  assert.deepEqual(Array.from(quickReactions.value), ['👍', '🎉', '✅'], 'A late PUT cannot replace B state');
  console.log('quick reactions model: ok');
}

main().catch(error => { console.error(error); process.exitCode = 1; });
