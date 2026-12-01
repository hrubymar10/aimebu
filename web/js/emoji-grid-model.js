// The emoji picker's grid, as pure arithmetic (import-free, so `make test-web` runs it in a vm). The grid is virtual: a block is a heading, then lines of
// `cols` cells; every row has a fixed height, so the row at a scroll offset is a binary search and nothing needs the DOM.

// Lays the blocks ({key, label, entries}) out as rows: a heading per block, then lines of `cols` cells. Returns the rows ({kind: 'heading', label, top, height}
// or {kind: 'cells', first, count, top, height}), every entry in order, each block's top (the tabs jump to it) and the canvas height.
export function layoutRows(blocks, cols, cell, heading) {
  const rows = [], entries = [], tops = []; let top = 0;
  for (const block of blocks) {
    tops.push({ key: block.key, top });
    rows.push({ kind: 'heading', label: block.label, top, height: heading }); top += heading;
    for (let at = 0; at < block.entries.length; at += cols) {
      const line = block.entries.slice(at, at + cols);
      rows.push({ kind: 'cells', first: entries.length, count: line.length, top, height: cell }); top += cell;
      for (const entry of line) entries.push(entry);
    }
  }
  return { rows, entries, blocks: tops, height: top };
}

export function columnsFor(width, cell) { return Math.max(1, Math.floor((width || 328) / (cell || 34))); }

// The index of the row at a scroll offset (rows are sorted by top).
export function rowAt(rows, offset) {
  let low = 0, high = rows.length - 1;
  while (low < high) { const mid = (low + high + 1) >> 1; if (rows[mid].top <= offset) low = mid; else high = mid - 1; }
  return low;
}

// The rows to draw for a scroll offset and a viewport height: the ones in view plus `overscan` either side.
export function visibleRange(rows, scrollTop, viewHeight, overscan) {
  if (!rows.length) return [0, -1];
  return [Math.max(0, rowAt(rows, scrollTop) - overscan), Math.min(rows.length - 1, rowAt(rows, scrollTop + viewHeight) + overscan)];
}

// The row index that holds cell `index`, or -1.
export function rowOfCell(rows, index) { return rows.findIndex(row => row.kind === 'cells' && index >= row.first && index < row.first + row.count); }

// The tab that is current: the last block whose top is at or above the scroll offset (the first block when nothing is scrolled), none while searching.
export function activeBlock(blocks, scrollTop, query) {
  let active = query || !blocks.length ? '' : blocks[0].key;
  if (!query) for (const block of blocks) if (block.top <= scrollTop + 8) active = block.key;
  return active;
}

// Moves along a row (left/right), or to the cell nearest in the line above or below, over the headings. `pageLines` is how many lines a Page key moves.
// Returns the cell index, or null when there is nowhere to go.
export function neighbour(rows, count, index, key, pageLines) {
  if (key === 'ArrowLeft') return index - 1;
  if (key === 'ArrowRight') return index + 1;
  if (key === 'Home') return 0;
  if (key === 'End') return count - 1;
  const at = rowOfCell(rows, index); if (at < 0) return null;
  const column = index - rows[at].first, step = key === 'ArrowDown' || key === 'PageDown' ? 1 : -1, lines = key.startsWith('Page') ? Math.max(1, pageLines) : 1;
  let target = at, moved = 0;
  for (let next = at + step; next >= 0 && next < rows.length && moved < lines; next += step) if (rows[next].kind === 'cells') { target = next; moved++; }
  if (target === at) return null;
  const row = rows[target]; return row.first + Math.min(column, row.count - 1);
}

// Where the picker sits: above the anchor when there is room (the composer is at the bottom), else below; its left edge on the anchor's, so it opens to
// the right of it, moved left only as far as the viewport needs. `anchor` is a rect ({top, bottom, left}); `size` the picker's {width, height}.
export function placement(anchor, size, viewport) {
  const width = size.width || 340, height = size.height || 380, margin = 8;
  const below = anchor.bottom + 6, above = anchor.top - 6 - height;
  const top = above >= margin ? above : Math.min(below, Math.max(margin, viewport.height - height - margin));
  return { top: Math.max(margin, top), left: Math.min(Math.max(margin, anchor.left), Math.max(margin, viewport.width - width - margin)) };
}
