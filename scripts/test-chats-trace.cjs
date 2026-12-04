// scripts/chats-trace.cjs against a fake page: the answer it records, the rooms it reports, and that it never asks the page for anything.
'use strict';
const assert = require('node:assert/strict');
const { traceChats, chatsReport } = require('./chats-trace.cjs');

const fakePage = () => { const page = { handlers: [], evaluated: 0, rooms: ['rm_a:task'], on(name, fn) { assert.equal(name, 'response'); page.handlers.push(fn); }, async evaluate(fn) { page.evaluated++; return page.rooms; } }; return page; };
const response = (url, status, body, method = 'GET') => ({ url: () => url, status: () => status, request: () => ({ method: () => method }), text: async () => (typeof body === 'string' ? body : JSON.stringify(body)) });
const settle = () => new Promise(resolve => setImmediate(resolve));

(async () => {
  const page = fakePage(), trace = traceChats(page);
  assert.equal(trace.last, null);
  assert.match(await chatsReport(trace, page), /none seen/);
  // other paths and other methods are ignored
  page.handlers[0](response('http://x/api/projects', 200, []));
  page.handlers[0](response('http://x/api/agent-dms', 200, {}, 'POST'));
  assert.equal(trace.last, null);
  // the latest chats answer wins; its room ids and offers are listed
  page.handlers[0](response('http://x/api/agent-dms', 200, { rooms: [{ id: 'rm_chat' }], joinable: [{ id: 'rm_offer' }] }));
  page.handlers[0](response('http://x/api/agent-dms', 200, { rooms: [{ id: 'rm_chat' }, { id: 'rm_two' }], joinable: [] }));
  await settle();
  assert.deepEqual(trace.last, { status: 200, ids: ['rm_chat', 'rm_two'] });
  let report = await chatsReport(trace, page);
  assert.match(report, /answer observed on the network .*: 200 \[rm_chat, rm_two\]/);
  assert.match(report, /rooms drawn \(id:kind\): rm_a:task/);
  // a refusal and an unreadable body are said as they are
  page.handlers[0](response('http://x/api/agent-dms', 403, { error: 'fault' }));
  await settle();
  assert.deepEqual(trace.last, { status: 403, ids: [] });
  page.handlers[0](response('http://x/api/agent-dms', 502, '<html>bad'));
  await settle();
  assert.match(await chatsReport(trace, page), /502 unreadable: <html>bad/);
  // a page that cannot be read still gives the answer
  page.evaluate = async () => { throw new Error('closed'); };
  assert.match(await chatsReport(trace, page), /rooms drawn \(id:kind\): could not be read: Error: closed/);
  // listening and reporting ask the page for nothing beyond that one read
  const quiet = fakePage(); traceChats(quiet); assert.equal(quiet.evaluated, 0);
  console.log('chats-trace tests passed');
})().catch(error => { console.error(error); process.exit(1); });
