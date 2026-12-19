// The in-app link parser (web/js/app-ref.js): memory links with an optional revision and Inbox links, and what stays plain.
const assert = require('node:assert/strict');
const path = require('node:path');
const { pathToFileURL } = require('node:url');

(async () => {
  const { parseAppRef, isAppRef } = await import(pathToFileURL(path.join(__dirname, '..', 'web', 'js', 'app-ref.js')));
  for (const [address, expected] of [
    ['aimebu:memory:project:prj_1:knw_2', { kind: 'memory', scope: 'project', scopeId: 'prj_1', id: 'knw_2', rev: null, address: 'aimebu:memory:project:prj_1:knw_2' }],
    ['#aimebu:memory:project:prj_1:knw_2:3', { kind: 'memory', scope: 'project', scopeId: 'prj_1', id: 'knw_2', rev: 3, address: 'aimebu:memory:project:prj_1:knw_2:3' }],
    ['aimebu:memory:task:room_1:knw_9:12', { kind: 'memory', scope: 'task', scopeId: 'room_1', id: 'knw_9', rev: 12, address: 'aimebu:memory:task:room_1:knw_9:12' }],
    ['aimebu:memory:user_profile:usr_1:knw_3:1', { kind: 'memory', scope: 'user_profile', scopeId: 'usr_1', id: 'knw_3', rev: 1, address: 'aimebu:memory:user_profile:usr_1:knw_3:1' }],
    ['aimebu:memory:agent_shared_notes:global:knw_4:2', { kind: 'memory', scope: 'agent_shared_notes', scopeId: 'global', id: 'knw_4', rev: 2, address: 'aimebu:memory:agent_shared_notes:global:knw_4:2' }],
    ['aimebu:inbox:inb_7', { kind: 'inbox', id: 'inb_7', address: 'aimebu:inbox:inb_7' }],
  ]) assert.deepEqual(parseAppRef(address), expected, address);
  for (const bad of [
    '', 'aimebu:', 'aimebu:memory', 'aimebu:memory:project:prj_1', 'aimebu:memory:project:prj_1:knw_2:',
    'aimebu:memory:project:prj_1:knw_2:0', 'aimebu:memory:project:prj_1:knw_2:-1', 'aimebu:memory:project:prj_1:knw_2:1:2',
    'aimebu:memory:project:../../x:knw_2', 'aimebu:memory:other:prj_1:knw_2', 'aimebu:memory:project:prj 1:knw_2',
    'aimebu:memory:project:prj_1:mem_2', 'aimebu:inbox:', 'aimebu:inbox:inb_7:1', 'aimebu:protocol:room_1',
    'https://x.test/aimebu:memory:project:prj_1:knw_2', 'memory:project:prj_1:knw_2',
  ]) assert.equal(parseAppRef(bad), null, `${JSON.stringify(bad)} stays plain text`);
  assert.equal(isAppRef('aimebu:inbox:inb_7'), true);
  assert.equal(isAppRef('aimebu:inbox:inb x'), false);
  console.log('app-ref test passed');
})().catch(error => { console.error(error); process.exit(1); });
