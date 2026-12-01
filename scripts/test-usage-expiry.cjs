// The token-expiry badge of the usages panel, DOM-free, run in a vm: the data the Preact caller draws the icon from.
'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const source = fs.readFileSync(path.join(__dirname, '..', 'web', 'js', 'usage-expiry.js'), 'utf8');
const context = {};
vm.createContext(context);
vm.runInContext(source.replace(/^export /gm, '') + '\nglobalThis.api = { expiryBadge, EXPIRED_HOURGLASS };', context);
const api = context.api;
const plain = value => JSON.parse(JSON.stringify(value));

assert.equal(api.expiryBadge(null), null);
assert.equal(api.expiryBadge({}), null);
assert.equal(api.expiryBadge({ expires_at: 'not a date' }), null, 'an unreadable date carries no badge');

const iso = '2030-01-02T03:04:05.000Z';
const ok = api.expiryBadge({ expires_at: iso, seconds_left: 7500, level: 'ok' });
assert.deepEqual(plain({ className: ok.className, dataset: ok.dataset, title: ok.title }), { className: 'switcher-expiry-icon', dataset: { level: 'ok' }, title: `Token expires: ${iso} (in 2h 5m)` });
assert.ok(ok.innerHTML.startsWith('<svg'), 'the icon is one of the SVG constants');

const soon = api.expiryBadge({ expires_at: iso, seconds_left: 30, level: 'expiring' });
assert.equal(soon.dataset.level, 'expiring');
assert.ok(soon.title.endsWith('(in < 1m)'));

const gone = api.expiryBadge({ expires_at: iso, seconds_left: -3700, level: 'ok' });
assert.equal(gone.className, 'switcher-expiry-icon switcher-expiry-icon--expired', 'a past expiry is expired whatever the level says');
assert.equal(gone.dataset.level, 'expired');
assert.ok(gone.title.endsWith('(expired 1h 1m ago)'));
assert.equal(gone.innerHTML, api.EXPIRED_HOURGLASS);
console.log('usage-expiry ok');
