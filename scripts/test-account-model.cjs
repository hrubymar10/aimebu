// The Account page's pure rules (web/js/pages/account/model.js), run in a vm.
'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const source = fs.readFileSync(path.join(__dirname, '..', 'web', 'js', 'pages', 'account', 'model.js'), 'utf8');
const context = vm.createContext({});
vm.runInContext(source.replace(/^export /gm, '') + '\nglobalThis.api = { MIN_PASSWORD, passwordProblem, changedText, orderedSessions, othersCount, revokedText };', context);
const m = context.api;
const plain = value => JSON.parse(JSON.stringify(value));

assert.equal(m.MIN_PASSWORD, 12);
assert.equal(m.passwordProblem({ current: '', next: 'long enough password', confirm: 'long enough password' }), 'Enter your current password.');
assert.equal(m.passwordProblem({ current: 'x', next: 'short', confirm: 'short' }), 'The new password must have at least 12 characters.');
assert.equal(m.passwordProblem({ current: 'x', next: 'long enough password', confirm: 'long enough passwore' }), 'The new password and its confirmation differ.');
assert.equal(m.passwordProblem({ current: 'x', next: 'long enough password', confirm: 'long enough password' }), '');
assert.equal(m.changedText(0), 'Password changed.');
assert.equal(m.changedText(1), 'Password changed. 1 other session was signed out.');
assert.equal(m.changedText(3), 'Password changed. 3 other sessions were signed out.');
const sessions = [{ id: 'a', current: false }, { id: 'b', current: true }, { id: 'c', current: false }];
assert.deepEqual(plain(m.orderedSessions(sessions)).map(s => s.id), ['b', 'a', 'c'], 'this device first, the server order otherwise');
assert.equal(m.othersCount(sessions), 2);
assert.equal(m.othersCount([{ current: true }]), 0);
assert.equal(m.revokedText(0), 'No other sessions were signed in.');
assert.equal(m.revokedText(1), 'Signed out 1 other session.');
assert.equal(m.revokedText(4), 'Signed out 4 other sessions.');
console.log('account model tests passed');
