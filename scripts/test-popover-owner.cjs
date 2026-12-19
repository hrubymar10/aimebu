// The one-owner registry (web/js/popover-owner.js) in a vm: a new claim closes the
// previous handle without restoring focus, and stale handles cannot release or close
// the newer overlay.
'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const source = fs.readFileSync(path.join(__dirname, '..', 'web', 'js', 'popover-owner.js'), 'utf8');
assert.doesNotMatch(source, /^import /m, 'the registry must stay import-free');
const context = vm.createContext({});
vm.runInContext(source.replace(/^export /gm, '') + '\nglobalThis.api = { claimPopover, releasePopover, closePopover, currentPopover };', context);
const { claimPopover, releasePopover, closePopover, currentPopover } = context.api;

assert.throws(() => claimPopover(), { name: 'TypeError' }, 'claim needs a handle');
assert.throws(() => claimPopover({}), { name: 'TypeError' }, 'a handle needs close(restoreFocus)');
assert.equal(currentPopover(), null, 'nothing owns the page at first');
assert.equal(releasePopover(null), undefined, 'releasing nothing is harmless');
assert.equal(closePopover(null, true), false, 'closing nothing is false');

const calls = [];
const handle = (name, log = calls) => ({
  name,
  close(restoreFocus) { log.push([name, restoreFocus, currentPopover()]); },
});

const a = handle('a');
assert.equal(claimPopover(a), a, 'claim returns the handle');
assert.equal(currentPopover(), a);

// Claiming the same handle again is a no-op: it does not close itself.
claimPopover(a);
assert.deepEqual(calls, []);

// A new claim makes the new owner current before the old owner closes, and closes it
// without restoring focus. A stale release/close from the old handle cannot affect it.
const b = handle('b');
claimPopover(b);
assert.deepEqual(calls, [['a', false, b]]);
assert.equal(currentPopover(), b);
releasePopover(a);
assert.equal(currentPopover(), b, 'a stale release leaves the new owner');
assert.equal(closePopover(a, true), false, 'a stale close is ignored');
assert.equal(currentPopover(), b);
assert.deepEqual(calls, [['a', false, b]]);

// Closing the current owner clears ownership first, passes the boolean restore flag,
// and is idempotent.
assert.equal(closePopover(b, true), true);
assert.deepEqual(calls, [['a', false, b], ['b', true, null]]);
assert.equal(currentPopover(), null);
assert.equal(closePopover(b, true), false, 'a handle closes only once');
assert.deepEqual(calls, [['a', false, b], ['b', true, null]]);

// Release clears ownership without calling close.
const c = handle('c');
claimPopover(c);
releasePopover(c);
assert.equal(currentPopover(), null);
assert.deepEqual(calls, [['a', false, b], ['b', true, null]], 'release does not close the handle');

// A replacement claim's old handle close can claim again without losing the newest handle.
const log = [];
const d = handle('d', log);
const e = { name: 'e', close(restoreFocus) { log.push(['e', restoreFocus, currentPopover() === f]); claimPopover(f); } };
const f = handle('f', log);
claimPopover(d);
claimPopover(e);
claimPopover(f);
assert.deepEqual(log, [['d', false, e], ['e', false, true]]);
assert.equal(currentPopover(), f, 'the last claim wins even from inside an earlier close');
assert.equal(closePopover(e, true), false);
assert.equal(currentPopover(), f);

console.log('popover owner: ok');
