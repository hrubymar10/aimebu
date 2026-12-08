// The app icon badge (web/js/app-badge.js): in the native app it posts the count to the shell's `badge` handler; in a browser it sets it
// on the Badging API where that exists, and is silent where it does not. A count of 0, a signed-out person (a null count) and an
// unsupported API all clear the badge instead of setting it. Runs both modules' source in a vm, browser mode and native mode.
'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const read = name => fs.readFileSync(path.join(__dirname, '..', 'web', 'js', name), 'utf8');
// native-bridge.js first (app-badge.js imports `postNative` from it); the import line goes, the rest is plain source.
const source = read('native-bridge.js').replace(/^export /gm, '') + '\n' +
  read('app-badge.js').replace(/^import .*$/gm, '').replace(/^export /gm, '') +
  '\nglobalThis.api = { updateAppBadge, nativeMode };';

// Browser mode: no `location`, so `?native=` is absent and the bridge is out of the picture entirely. There is no `document` here
// either: an update without the Inbox page open (the call sits in the app-wide adapter, not the view) needs no page at all.
function browserContext(extra = {}) {
  const context = vm.createContext({ Promise, Math, Number, URLSearchParams, ...extra });
  vm.runInContext(source, context);
  assert.equal(context.api.nativeMode, false);
  assert.equal(vm.runInContext('typeof document', context), 'undefined', 'no page, no document: the update still runs');
  return context.api;
}

// Native mode (`?native=macos`): the shell's handlers are `webkit.messageHandlers`, and the mode's own start-up touches the document.
function nativeContext(handlers = {}) {
  const context = vm.createContext({
    Promise, Math, Number, URLSearchParams,
    location: { search: '?native=macos' },
    document: { body: { classList: { add() {} } }, documentElement: { classList: { add() {} } }, addEventListener() {} },
    window: {},
    HTMLDialogElement: class { showModal() {} },
    webkit: { messageHandlers: handlers },
  });
  vm.runInContext(source, context);
  assert.equal(context.api.nativeMode, true);
  return context.api;
}

function fake(extra = {}) {
  const calls = [];
  return { calls, setAppBadge: n => { calls.push(['set', n]); return Promise.resolve(); }, clearAppBadge: () => { calls.push(['clear']); return Promise.resolve(); }, ...extra };
}

(async () => {
  const browser = browserContext();
  assert.equal(await browser.updateAppBadge(3, undefined), false, 'no navigator');
  assert.equal(await browser.updateAppBadge(3, {}), false, 'unsupported API');

  let nav = fake();
  assert.equal(await browser.updateAppBadge(3, nav), true);
  assert.deepEqual(nav.calls, [['set', 3]]);

  nav = fake();
  await browser.updateAppBadge(0, nav);
  assert.deepEqual(nav.calls, [['clear']], 'count 0 clears');

  nav = fake();
  await browser.updateAppBadge(null, nav);
  assert.deepEqual(nav.calls, [['clear']], 'sign-out (null count) clears');

  nav = fake();
  await browser.updateAppBadge(-2, nav);
  assert.deepEqual(nav.calls, [['clear']], 'a negative count clears');

  const calls = [];
  await browser.updateAppBadge(0, { setAppBadge: n => { calls.push(n); return Promise.resolve(); } });
  assert.deepEqual(calls, [0], 'without clearAppBadge, setAppBadge(0) clears');

  nav = fake({ setAppBadge: () => Promise.reject(new Error('denied')) });
  assert.equal(await browser.updateAppBadge(2, nav), false, 'a rejection is swallowed');
  nav = fake({ clearAppBadge: () => Promise.reject(new Error('denied')) });
  assert.equal(await browser.updateAppBadge(0, nav), false, 'a rejected clear is swallowed');
  nav = fake({ setAppBadge: () => { throw new Error('sync'); } });
  assert.equal(await browser.updateAppBadge(2, nav), false, 'a synchronous throw is swallowed');

  // Native mode, the `badge` handler present: the count goes to the shell and the Badging API is never touched.
  const posts = [];
  const native = nativeContext({ badge: { postMessage: body => posts.push(body) } });
  nav = fake();
  assert.equal(await native.updateAppBadge(3, nav), true);
  assert.deepEqual(JSON.parse(JSON.stringify(posts)), [{ count: 3 }]); // the body crosses the vm boundary, so compare plain JSON
  assert.deepEqual(nav.calls, [], 'the Badging API stays idle in the app');

  posts.length = 0;
  assert.equal(await native.updateAppBadge(0, nav), true, 'count 0 clears at the shell');
  assert.equal(await native.updateAppBadge(null, nav), true, 'sign-out clears at the shell');
  assert.deepEqual(JSON.parse(JSON.stringify(posts)), [{ count: 0 }, { count: 0 }]);

  // Native mode, the handler missing (an older shell): the Badging API path stays the answer.
  const older = nativeContext({ notify: { postMessage() {} } });
  nav = fake();
  assert.equal(await older.updateAppBadge(3, nav), true);
  assert.deepEqual(nav.calls, [['set', 3]]);
  assert.equal(await older.updateAppBadge(3, undefined), false, 'and without a navigator, nothing');
  console.log('app-badge ok');
})().catch(e => { console.error(e); process.exit(1); });
