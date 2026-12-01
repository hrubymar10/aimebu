// The emoji picker's virtual grid arithmetic, DOM-free, run in a vm.
'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const source = fs.readFileSync(path.join(__dirname, '..', 'web', 'js', 'emoji-grid-model.js'), 'utf8');
const context = {};
vm.createContext(context);
vm.runInContext(source.replace(/^export /gm, '') + '\nglobalThis.api = { layoutRows, columnsFor, rowAt, visibleRange, rowOfCell, activeBlock, neighbour, placement };', context);
const api = context.api;
const plain = value => JSON.parse(JSON.stringify(value));
const list = (n, tag) => Array.from({ length: n }, (_, i) => `${tag}${i}`);

// Two blocks of 5 and 3 entries in 2 columns: heading, 3 lines, heading, 2 lines.
const laid = api.layoutRows([{ key: 'a', label: 'A', entries: list(5, 'a') }, { key: 'b', label: 'B', entries: list(3, 'b') }], 2, 10, 4);
assert.deepEqual(plain(laid.rows.map(row => [row.kind, row.top, row.height, row.first, row.count])), [
  ['heading', 0, 4, null, null], ['cells', 4, 10, 0, 2], ['cells', 14, 10, 2, 2], ['cells', 24, 10, 4, 1],
  ['heading', 34, 4, null, null], ['cells', 38, 10, 5, 2], ['cells', 48, 10, 7, 1]]);
assert.equal(laid.height, 58);
assert.deepEqual(plain(laid.blocks), [{ key: 'a', top: 0 }, { key: 'b', top: 34 }]);
assert.equal(laid.entries.length, 8);
assert.deepEqual(plain(api.layoutRows([], 3, 10, 4)), { rows: [], entries: [], blocks: [], height: 0 });

assert.equal(api.columnsFor(100, 34), 2);
assert.equal(api.columnsFor(0, 34), 9, 'no width yet: the default 328 px');
assert.equal(api.columnsFor(10, 34), 1);

assert.deepEqual([0, 3, 4, 33, 34, 57, 999].map(offset => api.rowAt(laid.rows, offset)), [0, 0, 1, 3, 4, 6, 6]);
assert.deepEqual(plain(api.visibleRange(laid.rows, 14, 10, 0)), [2, 3]);
assert.deepEqual(plain(api.visibleRange(laid.rows, 0, 10, 3)), [0, 4]);
assert.deepEqual(plain(api.visibleRange([], 0, 10, 3)), [0, -1]);
assert.deepEqual([0, 4, 5, 7, 8].map(index => api.rowOfCell(laid.rows, index)), [1, 3, 5, 6, -1]);

assert.equal(api.activeBlock(laid.blocks, 0, ''), 'a');
assert.equal(api.activeBlock(laid.blocks, 30, ''), 'b', 'a block is current 8 px before its top');
assert.equal(api.activeBlock(laid.blocks, 99, 'x'), '', 'none while searching');
assert.equal(api.activeBlock([], 0, ''), '');

const { rows } = laid;
assert.equal(api.neighbour(rows, 8, 3, 'ArrowLeft', 1), 2);
assert.equal(api.neighbour(rows, 8, 3, 'ArrowRight', 1), 4);
assert.equal(api.neighbour(rows, 8, 3, 'Home', 1), 0);
assert.equal(api.neighbour(rows, 8, 3, 'End', 1), 7);
assert.equal(api.neighbour(rows, 8, 0, 'ArrowDown', 1), 2);
assert.equal(api.neighbour(rows, 8, 3, 'ArrowDown', 1), 4, 'the last cell of a short line: the nearest in the next one');
assert.equal(api.neighbour(rows, 8, 4, 'ArrowDown', 1), 5, 'down over the next block heading');
assert.equal(api.neighbour(rows, 8, 5, 'ArrowUp', 1), 4);
assert.equal(api.neighbour(rows, 8, 1, 'ArrowUp', 1), null, 'nothing above the first line');
assert.equal(api.neighbour(rows, 8, 7, 'ArrowDown', 1), null, 'nothing below the last');
assert.equal(api.neighbour(rows, 8, 0, 'PageDown', 2), 4);
assert.equal(api.neighbour(rows, 8, 0, 'PageDown', 0), 2, 'a page moves at least one line');
assert.equal(api.neighbour(rows, 8, 99, 'ArrowDown', 1), null);

// Above the anchor when there is room, else below, clamped to the viewport; the default size before the picker is measured.
const view = { width: 800, height: 600 };
assert.deepEqual(plain(api.placement({ top: 500, bottom: 520, left: 100 }, { width: 340, height: 380 }, view)), { top: 114, left: 100 });
assert.deepEqual(plain(api.placement({ top: 100, bottom: 120, left: 100 }, { width: 340, height: 380 }, view)), { top: 126, left: 100 });
assert.deepEqual(plain(api.placement({ top: 100, bottom: 120, left: 700 }, { width: 340, height: 380 }, view)), { top: 126, left: 452 });
assert.deepEqual(plain(api.placement({ top: 500, bottom: 520, left: -50 }, { width: 0, height: 0 }, view)), { top: 114, left: 8 });
console.log('emoji-grid-model ok');
