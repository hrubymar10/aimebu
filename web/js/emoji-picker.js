import { request } from './api.js';
import { emojiPickerAnchor } from './emoji-picker-lazy.js';
import { CATEGORIES, SKIN_TONES, WORK_EMOJI, entryOf, loadEmoji, matchedAlias, saveTone, savedTone, searchEmoji, withTone } from './emoji-data.js';
import { activeBlock, columnsFor, layoutRows, neighbour, placement, rowAt, rowOfCell, visibleRange } from './emoji-grid-model.js';
import { useAlive } from './hooks/use-alive.js';
import { IconButton } from './components/icon-button.js';
import { claimPopover, closePopover, releasePopover } from './popover-owner.js';
import { Fragment, createPortal, html, render, useLayoutEffect, useMemo, useRef, useState } from './ui.js';
// The Slack-style emoji picker: category tabs, a search box that is focused on open, a grid, a footer that previews the
// hovered emoji and a skin-tone selector. It is anchored to the control that opened it (a bottom sheet on a phone), and `onPick(glyph, entry)` runs after
// the picker has closed. One picker is open at a time: opening mounts the component, closing unmounts it, and between opens nothing of it is in the page.
//
// The grid is virtual: the database is about 1,900 emoji, so drawing them all took about 3,800 DOM nodes, half the size of a whole
// chat page, on every open. Every row has a fixed height (emoji-grid-model.js), a row is a heading or a line of cells, and only the rows in view (plus a
// few either side) are rendered. Tabs and search work on the list of entries, never on the DOM.
const PHONE = '(max-width: 700px)';
const SEARCH_LIMIT = 200;
const OVERSCAN = 3;
const ARROWS = ['ArrowLeft', 'ArrowRight', 'ArrowUp', 'ArrowDown', 'PageUp', 'PageDown', 'Home', 'End'];
// What is open now: { anchor, close(restoreFocus) }. The component is rendered into `root` (a fragment that never joins the page: the picker's own
// nodes are a portal into the dialog or the body, so Preact owns them without ever owning the page's `<body>`).
let current = null;
const root = new DocumentFragment();

// The entries of each category, once per database.
const grouped = new WeakMap();
function groupsOf(db) {
  if (!grouped.has(db)) grouped.set(db, [{ key: 'work', label: 'Getting work done', entries: WORK_EMOJI.map(glyph => entryOf(db, glyph, 'work')) },
    ...CATEGORIES.map(category => ({ key: category.key, label: category.label, entries: db.entries.filter(entry => entry.group === category.key) }))]);
  return grouped.get(db);
}

// The tabs of the two sections before the categories carry an SVG icon (the categories' are emoji): a clock for the person's own most used, a
// briefcase for the fixed set of work emoji (a check mark read as "done", the beta.4 review's C23).
const SECTION_TABS = [
  { key: 'frequent', label: 'Frequently used', paths: [['circle', { cx: 12, cy: 12, r: 9 }], ['path', { d: 'M12 7v5l3 2' }]] },
  { key: 'work', label: 'Getting work done', paths: [['rect', { x: 3.5, y: 7.5, width: 17, height: 12, rx: 2 }], ['path', { d: 'M9 7.5V6a2 2 0 0 1 2-2h2a2 2 0 0 1 2 2v1.5' }], ['path', { d: 'M3.5 12.5h17' }]] },
];
const SectionIcon = ({ paths }) => html`<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
  ${paths.map(([tag, attrs]) => html`<${tag} ...${attrs} />`)}</svg>`;

export function emojiPickerOpen() { return !!current; }
export function closeEmojiPicker(restoreFocus = true) { if (current) closePopover(current, restoreFocus); }
// How many cell buttons are in the page right now (the tests hold this to a bound).
export function emojiPickerCellCount() { return document.querySelectorAll('.emoji-picker .emoji-cell').length; }

export function openEmojiPicker({ anchor, onPick }) {
  const wasAnchor = current?.anchor === anchor;
  closeEmojiPicker(false);
  if (wasAnchor) return;
  const handle = {
    anchor,
    contains: node => {
      const picker = document.querySelector('.emoji-picker'), scrim = document.querySelector('.emoji-picker-scrim');
      return !!((picker && picker.contains(node)) || (scrim && scrim.contains(node)));
    },
    close: restoreFocus => {
      if (current !== handle) return;
      current = null;
      if (emojiPickerAnchor.value === anchor) emojiPickerAnchor.value = null;
      render(null, root);
      if (restoreFocus && anchor.isConnected) anchor.focus();
      releasePopover(handle);
    },
  };
  const close = (restoreFocus = true) => { if (current === handle) closePopover(handle, restoreFocus); };
  claimPopover(handle);
  current = handle;
  emojiPickerAnchor.value = anchor; // the openers' aria-expanded reads this
  // Inside a modal dialog (Settings) the rest of the page is inert, so the picker joins it.
  render(html`<${EmojiPicker} anchor=${anchor} onPick=${onPick} close=${close} target=${anchor.closest('dialog[open]') || document.body} />`, root);
}

function useSizes(gridRef, canvasRef, rootRef, rows, tick) {
  // What the style sheet and the viewport decide, read from the page after every layout: the cell and heading heights come from the root's custom
  // properties (they differ on a phone), the columns from the canvas width. The rows made the grid scroll, and a classic scrollbar takes its width from the
  // canvas: a column counted without it would be cut in half under it, so a changed count is measured again, at most twice per layout.
  const [sizes, setSizes] = useState({ cols: 9, cell: 34, heading: 28, view: 380 });
  const passes = useRef(0), seen = useRef('');
  useLayoutEffect(() => {
    const style = getComputedStyle(rootRef.current);
    const cell = parseFloat(style.getPropertyValue('--emoji-cell')) || 34, heading = parseFloat(style.getPropertyValue('--emoji-heading')) || 28;
    const key = `${rows}/${tick}`; if (key !== seen.current) { seen.current = key; passes.current = 0; }
    const next = { cols: columnsFor(canvasRef.current.clientWidth, cell), cell, heading, view: gridRef.current.clientHeight || 380 };
    if (next.cols !== sizes.cols || next.cell !== sizes.cell || next.heading !== sizes.heading || next.view !== sizes.view) {
      if (passes.current++ < 3) setSizes(next);
    }
  });
  return sizes;
}

function EmojiPicker({ anchor, onPick, close, target }) {
  const alive = useAlive();
  const rootRef = useRef(null), searchRef = useRef(null), gridRef = useRef(null), canvasRef = useRef(null), scrimRef = useRef(null);
  const frame = useRef(0), pendingFocus = useRef(-1), pendingJump = useRef(null);
  const [db, setDb] = useState(null), [frequent, setFrequent] = useState([]), [failed, setFailed] = useState(false);
  const [text, setText] = useState(''), [tone, setTone] = useState(savedTone);
  const [scrollTop, setScrollTop] = useState(0), [pinned, setPinned] = useState(-1), [focused, setFocused] = useState(0), [hovered, setHovered] = useState(null);
  // The phone sheet's swipe-down (the beta.4 review's C21): the offset while the grip is dragged, 0 at rest. The moves are coalesced to a
  // frame, the same way the grid's scroll redraws are.
  const [drag, setDrag] = useState(0);
  const dragStart = useRef(null), dragValue = useRef(0), dragFrame = useRef(0);
  const [tick, setTick] = useState(0), [place, setPlace] = useState(null);
  const query = text.trim();

  // The blocks of the entries on show, and the rows they make at the current sizes.
  const blocks = useMemo(() => {
    if (!db) return [];
    if (query) { const results = searchEmoji(db, query, SEARCH_LIMIT); return results.length ? [{ key: '', label: 'Search results', entries: results }] : []; }
    return [...(frequent.length ? [{ key: 'frequent', label: 'Frequently used', entries: frequent }] : []), ...groupsOf(db)];
  }, [db, frequent, query]);
  const empty = !!db && !blocks.length;
  const message = failed ? 'Emoji could not be loaded.' : !db ? 'Loading emoji…' : empty ? `No emoji found for “${query}”` : '';
  const sizes = useSizes(gridRef, canvasRef, rootRef, `${blocks.length}/${blocks[0]?.entries.length}/${query}`, tick);
  const laid = useMemo(() => layoutRows(blocks, sizes.cols, sizes.cell, sizes.heading), [blocks, sizes.cols, sizes.cell, sizes.heading]);
  const { rows, entries } = laid;
  const focusIndex = Math.min(focused, Math.max(0, entries.length - 1));

  // Between opens the picker has no cells at all, and nothing here is kept after close.
  useLayoutEffect(() => {
    // The anchor and the person's focus belong to the page, not to this tree: the search box takes focus on open.
    searchRef.current.focus();
    const outside = event => { if (!rootRef.current.contains(event.target) && !anchor.contains(event.target) && event.target !== scrimRef.current) close(false); };
    const resize = () => setTick(value => value + 1);
    // The search box takes focus on open, but until it has (the emoji data still loading) the focus can
    // be anywhere — a keydown there does not reach the root's handler. Escape closes the picker wherever
    // the focus is; without this, an Escape before the search box was focused left the picker open with
    // the anchor's aria-expanded stuck true, which held the message toolbar open after a tap elsewhere.
    const escape = event => {
      if (event.key !== 'Escape' || event.defaultPrevented) return;
      // Inside an open <dialog> the dialog owns Escape: its native cancel is this keydown's default
      // action, and a preventDefault here would keep the dialog open — a visible change for keyboard
      // users. The picker can be mounted inside a dialog (the quick-reaction picker opens from Settings'
      // chat preferences, pages/general/chat-preferences.js:22), so the listener steps aside there; what
      // happens to a picker left mounted in a closed dialog is the behaviour this fix found, unchanged.
      // Outside a dialog the listener only covers the window before the search box holds the focus; the
      // root's own keydown handler handles the Escape when the focus is inside the picker.
      if (event.target instanceof Element && event.target.closest('dialog[open]')) return;
      event.preventDefault();
      event.stopPropagation();
      close();
    };
    document.addEventListener('pointerdown', outside, true);
    document.addEventListener('keydown', escape);
    window.addEventListener('resize', resize);
    return () => { document.removeEventListener('pointerdown', outside, true); document.removeEventListener('keydown', escape); window.removeEventListener('resize', resize); cancelAnimationFrame(frame.current); cancelAnimationFrame(dragFrame.current); };
  }, []);
  // The person's most used emoji come from the server; without them (an error, a server without the list) the picker simply has no such section.
  useLayoutEffect(() => {
    const usage = request('/api/me/emoji-usage').then(body => (Array.isArray(body?.emoji) ? body.emoji.filter(glyph => typeof glyph === 'string').slice(0, 36) : []), () => []);
    Promise.all([loadEmoji(), usage]).then(([loaded, used]) => { if (!alive()) return; setFrequent(used.map(glyph => entryOf(loaded, glyph, 'frequent', true))); setDb(loaded); }, () => { if (alive()) setFailed(true); });
  }, []);
  // Where the picker sits: measured from the picker's own box once it is in the page, and again when the window is resized.
  useLayoutEffect(() => {
    if (matchMedia(PHONE).matches) { setPlace(null); return; }
    const box = rootRef.current;
    setPlace(placement(anchor.getBoundingClientRect(), { width: box.offsetWidth, height: box.offsetHeight }, { width: innerWidth, height: innerHeight }));
  }, [tick]);
  // A cell that was asked to take the focus gets it once it is rendered (the rows around it may only now be in range).
  useLayoutEffect(() => {
    if (pendingFocus.current < 0) return;
    const index = pendingFocus.current; pendingFocus.current = -1;
    canvasRef.current.querySelector(`.emoji-cell[data-i="${index}"]`)?.focus({ preventScroll: true });
  });

  useLayoutEffect(() => { if (pendingJump.current !== null && !query && blocks.length) { const key = pendingJump.current; pendingJump.current = null; jump(key); } });
  const syncScroll = () => {
    const active = document.activeElement, cell = active && gridRef.current.contains(active) ? active.closest('.emoji-cell') : null;
    // The row holding the focus stays however far the grid is scrolled (a wheel or a scrollbar can move it away), or the focus would fall to <body>.
    setPinned(cell ? Number(cell.dataset.i) : -1); setScrollTop(gridRef.current.scrollTop);
  };
  const scheduled = () => { if (!frame.current) frame.current = requestAnimationFrame(() => { frame.current = 0; syncScroll(); }); };
  const reset = value => { setText(value); setFocused(0); setHovered(null); setPinned(-1); gridRef.current.scrollTop = 0; setScrollTop(0); };
  // Makes cell `index` the one that takes the Tab stop, scrolls it into view and (with `focus`) focuses it.
  const focusCell = (index, focus = true) => {
    if (!entries.length) return;
    index = Math.min(Math.max(0, index), entries.length - 1);
    const row = rows.find(item => item.kind === 'cells' && index >= item.first && index < item.first + item.count), grid = gridRef.current;
    if (row && focus) {
      if (row.top < grid.scrollTop) grid.scrollTop = row.top;
      else if (row.top + row.height > grid.scrollTop + grid.clientHeight) grid.scrollTop = row.top + row.height - grid.clientHeight;
    }
    setFocused(index); setScrollTop(grid.scrollTop);
    if (!focus) return;
    setPinned(index);
    const node = canvasRef.current.querySelector(`.emoji-cell[data-i="${index}"]`);
    if (node) node.focus({ preventScroll: true }); else pendingFocus.current = index;
  };
  const jump = key => {
    if (query) { pendingJump.current = key; reset(''); return; } // the block is in the next layout, without the search
    const block = laid.blocks.find(item => item.key === key); if (!block) return;
    gridRef.current.scrollTop = block.top;
    const row = rows[rowAt(rows, block.top) + 1];
    setScrollTop(block.top); setFocused(row?.kind === 'cells' ? row.first : focusIndex);
  };
  const pick = entry => { if (!entry) return; const glyph = withTone(entry, tone); close(true); onPick?.(glyph, entry); };
  const chooseTone = key => { setTone(key); saveTone(key); };
  // The sheet head's swipe-down: the sheet follows the pointer below its rest, and a drag past a quarter of the sheet closes it; anything
  // shorter springs back. A swipe up, or a drag that never moved, is nothing.
  const gripDown = event => { dragStart.current = event.clientY; event.currentTarget.setPointerCapture?.(event.pointerId); };
  const gripMove = event => {
    if (dragStart.current === null) return;
    dragValue.current = Math.max(0, event.clientY - dragStart.current);
    if (!dragFrame.current) dragFrame.current = requestAnimationFrame(() => { dragFrame.current = 0; setDrag(dragValue.current); });
  };
  const gripUp = () => {
    if (dragStart.current === null) return;
    dragStart.current = null;
    cancelAnimationFrame(dragFrame.current); dragFrame.current = 0;
    const dragged = dragValue.current; dragValue.current = 0;
    const height = rootRef.current?.offsetHeight || 400;
    if (dragged > height / 4) { setDrag(0); close(); return; }
    setDrag(0);
  };
  const keydown = event => {
    if (event.key === 'Escape') { event.preventDefault(); event.stopPropagation(); close(); return; }
    if (event.key === 'Tab') {
      const stops = [...rootRef.current.querySelectorAll('button, input')].filter(node => !node.disabled && node.tabIndex >= 0 && node.getClientRects().length);
      const first = stops[0], last = stops.at(-1);
      if (event.shiftKey && document.activeElement === first) { event.preventDefault(); last.focus(); } else if (!event.shiftKey && document.activeElement === last) { event.preventDefault(); first.focus(); }
      return;
    }
    const node = event.target;
    if (node === searchRef.current) {
      if (event.key === 'ArrowDown' && entries.length) { event.preventDefault(); focusCell(focusIndex); }
      else if (event.key === 'Enter' && query && entries.length) { event.preventDefault(); pick(entries[0]); }
      return;
    }
    if (node.classList?.contains('emoji-cell') && ARROWS.includes(event.key)) {
      event.preventDefault();
      const lines = Math.floor(gridRef.current.clientHeight / sizes.cell) - 1, next = neighbour(rows, entries.length, Number(node.dataset.i), event.key, lines);
      if (next !== null && next >= 0 && next < entries.length) focusCell(next); else if (event.key === 'ArrowUp') searchRef.current.focus();
    }
  };
  const cellOf = event => { const cell = event.target.closest?.('.emoji-cell'); return cell ? entries[Number(cell.dataset.i)] : null; };

  // The rows in view, and the one that holds the focus.
  const [from, to] = visibleRange(rows, scrollTop, sizes.view, OVERSCAN);
  const drawn = [];
  for (let index = from; index <= to; index++) drawn.push(index);
  const pinnedRow = pinned >= 0 ? rowOfCell(rows, pinned) : -1;
  if (pinnedRow >= 0 && (pinnedRow < from || pinnedRow > to)) drawn.push(pinnedRow);
  drawn.sort((a, b) => a - b);

  const preview = message ? null : hovered;
  const alias = preview ? (query ? matchedAlias(preview, query) : preview.aliases[0]) : '';
  const active = activeBlock(laid.blocks, scrollTop, query);
  const status = failed || !db || empty ? message : query ? `${entries.length} emoji found` : '';
  const style = { '--cols': String(sizes.cols), ...(place ? { top: `${place.top}px`, left: `${place.left}px` } : {}), ...(drag ? { transform: `translateY(${drag}px)` } : { transition: 'transform .18s ease' }) };

  return createPortal(html`<${Fragment}>
    <div class="emoji-picker-scrim" ref=${scrimRef} onClick=${() => close()}></div>
    <div class="emoji-picker" role="dialog" aria-label="Emoji picker" ref=${rootRef} style=${style} onKeyDown=${keydown}>
      <div class="emoji-sheet-head">
        <span class="emoji-sheet-grip" aria-hidden="true" onPointerDown=${gripDown} onPointerMove=${gripMove} onPointerUp=${gripUp} onPointerCancel=${gripUp}></span>
        <${IconButton} name="close" label="Close emoji picker" className="emoji-sheet-close" onClick=${() => close()} />
      </div>
      <input class="emoji-search" type="search" placeholder="Search emoji" aria-label="Search emoji" autocomplete="off" spellcheck=${false} ref=${searchRef}
        value=${text} onInput=${event => reset(event.currentTarget.value)} />
      <div class="emoji-tabs" role="group" aria-label="Emoji categories">
        ${[...SECTION_TABS, ...CATEGORIES].map(category => html`<button class="row-btn emoji-tab" type="button" title=${category.label} aria-label=${category.label} key=${category.key}
          hidden=${category.key === 'frequent' && !frequent.length} aria-current=${category.key === active ? 'true' : null} onClick=${() => jump(category.key)}>${category.paths ? html`<${SectionIcon} paths=${category.paths} />` : category.icon}</button>`)}
      </div>
      <div class="emoji-grid" role="grid" aria-label="Emoji" aria-colcount=${message ? null : sizes.cols} aria-rowcount=${message ? null : rows.length} ref=${gridRef} onScroll=${scheduled}
        onClick=${event => pick(cellOf(event))} onMouseEnterCapture=${event => { const entry = cellOf(event); if (entry) setHovered(entry); }} onFocusIn=${event => { const entry = cellOf(event); if (entry) setHovered(entry); }}>
        <div class="emoji-canvas" ref=${canvasRef} style=${message ? undefined : { height: `${laid.height}px` }}>
          ${message ? html`<p class="emoji-empty">${message}</p>` : drawn.map(index => rowNode(rows[index], index, sizes.cols, entries, focusIndex, tone))}
        </div>
      </div>
      <div class="sr-only" role="status">${status}</div>
      ${preview?.skin_tones && html`<div class="emoji-tones" role="group" aria-label="Skin tone"><span class="emoji-tones-label">Skin tone</span>
        ${SKIN_TONES.map(item => html`<button class="row-btn emoji-tone" type="button" title=${`${item.label} skin tone`} aria-label=${`${item.label} skin tone`} aria-pressed=${String(item.key === tone)} key=${item.key} onClick=${() => chooseTone(item.key)}>${withTone(preview, item.key)}</button>`)}</div>`}
      <div class="emoji-footer">
        <div class="emoji-preview"><span class="emoji-preview-glyph" aria-hidden="true">${preview ? withTone(preview, tone) : ''}</span>
          <span class="emoji-preview-text"><strong class=${`emoji-preview-name${preview ? '' : ' emoji-preview-idle'}`}>${preview ? preview.name : 'Pick an emoji'}</strong><span class="emoji-preview-code">${alias ? `:${alias}:` : ''}</span></span></div>
      </div>
    </div>
  </${Fragment}>`, target);
}

function rowNode(row, index, cols, entries, focused, tone) {
  if (row.kind === 'heading') return html`<div class="emoji-heading" role="row" aria-rowindex=${index + 1} style=${{ top: `${row.top}px` }} key=${index}><span role="rowheader" aria-colspan=${cols}>${row.label}</span></div>`;
  const cells = [];
  for (let at = 0; at < row.count; at++) {
    const cell = row.first + at, entry = entries[cell];
    cells.push(html`<button class="row-btn emoji-cell" type="button" role="gridcell" tabIndex=${cell === focused ? 0 : -1} title=${entry.name} aria-label=${entry.name} data-i=${String(cell)} key=${cell}><span aria-hidden="true">${withTone(entry, tone)}</span></button>`);
  }
  return html`<div class="emoji-row" role="row" aria-rowindex=${index + 1} style=${{ top: `${row.top}px` }} key=${index}>${cells}</div>`;
}
