'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const source = fs.readFileSync(path.join(__dirname, '..', 'web', 'js', 'readonly-key-guard.js'), 'utf8').replace(/^export /gm, '');
const listeners = [];
const context = vm.createContext({ Set, document: { addEventListener: (type, listener, options) => listeners.push({ type, listener, options }) } });
vm.runInContext(source + '\nglobalThis.api = { isEditableTarget, shouldPreventKey };', context);
const { isEditableTarget, shouldPreventKey } = context.api;

const input = (type, extra = {}) => ({ tagName: 'INPUT', type, readOnly: false, disabled: false, ...extra });
const textarea = (extra = {}) => ({ tagName: 'TEXTAREA', readOnly: false, disabled: false, ...extra });
for (const type of ['text', 'search', 'url', 'tel', 'email', 'password', 'number', 'date', 'datetime-local', 'month', 'time', 'week']) {
  assert.equal(isEditableTarget(input(type)), true, type);
  assert.equal(isEditableTarget(input(type, { readOnly: true })), false, `read-only ${type}`);
  assert.equal(isEditableTarget(input(type, { disabled: true })), false, `disabled ${type}`);
}
assert.equal(isEditableTarget(textarea()), true);
assert.equal(isEditableTarget(textarea({ readOnly: true })), false);
assert.equal(isEditableTarget(textarea({ disabled: true })), false);
assert.equal(isEditableTarget({ tagName: 'DIV', isContentEditable: true }), true);
for (const target of [input('checkbox'), input('radio'), input('button'), input('file'), { tagName: 'SELECT' }, { tagName: 'BUTTON' }, { tagName: 'BODY' }, null]) {
  assert.equal(isEditableTarget(target), false, JSON.stringify(target));
}

const key = (target, init = {}) => ({ key: 'Backspace', target, defaultPrevented: false, isComposing: false, metaKey: false, ctrlKey: false, altKey: false, shiftKey: false, preventDefault() { this.defaultPrevented = true; }, ...init });
assert.equal(shouldPreventKey(key(input('text', { readOnly: true }))), true);
assert.equal(shouldPreventKey(key(input('text', { disabled: true }))), true);
assert.equal(shouldPreventKey(key(input('checkbox'))), true);
assert.equal(shouldPreventKey(key({ tagName: 'BODY' })), true);
assert.equal(shouldPreventKey(key(input('text', { readOnly: true }), { key: 'Delete' })), true);
assert.equal(shouldPreventKey(key(input('text', { readOnly: true }), { shiftKey: true })), true);
assert.equal(shouldPreventKey(key(input('text'))), false);
assert.equal(shouldPreventKey(key(textarea())), false);
assert.equal(shouldPreventKey(key({ tagName: 'DIV', isContentEditable: true })), false);
assert.equal(shouldPreventKey(key(input('text', { readOnly: true }), { key: 'Enter' })), false);
for (const flag of ['defaultPrevented', 'isComposing', 'metaKey', 'ctrlKey', 'altKey']) {
  assert.equal(shouldPreventKey(key(input('text', { readOnly: true }), { [flag]: true })), false, flag);
}

assert.equal(listeners.length, 1);
assert.equal(listeners[0].type, 'keydown');
assert.equal(listeners[0].options.capture, true);
const handled = key(input('text', { readOnly: true }));
listeners[0].listener(handled);
assert.equal(handled.defaultPrevented, true);
const editable = key(input('text'));
listeners[0].listener(editable);
assert.equal(editable.defaultPrevented, false);
console.log('readonly key guard tests passed');
