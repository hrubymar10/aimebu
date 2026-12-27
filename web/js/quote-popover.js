// Quoting a selection into a reply: the small popover a selection inside one message opens (its Quote glyph), the
// message toolbar's Quote action, and the one path both take (`quoteMessage`). The excerpt's rules are quote-reply.js;
// this file reads the selection, places and dismisses the popover, and hands the excerpt to `Chat.quoteInto`, which
// sets the reply and inserts the text. The popover is a body-level Preact root (pages/mount-host.js makes its host),
// like the context menu; it opens for a pointer-made selection only (a mouse or a pen: keyboard and touch quote
// through the toolbar's button), because a keyboard selection scrolls the list under it and on a touch screen the
// platform's own selection menu competes with it.
import { html, render, useLayoutEffect, useRef, useState } from './ui.js';
import { mountHost } from './pages/mount-host.js';
import { quoteExcerpt, quotePlacement } from './quote-reply.js';
import { Icon } from './message-actions.js';

// The controls a pointerup inside must not open the popover over: the row's own buttons and links, the composer's
// fields, the pickers' menus (message-actions.js' touch list, with the popover's row scope).
const TAPPABLE = 'button, a, summary, details, input, textarea, select, label, [role="button"], [role="menu"]';

function QuotePopover({ rect, onQuote, onDismiss }) {
  const box = useRef(null);
  const [place, setPlace] = useState(null);
  // Measured hidden at 0,0, then placed by the pure rule and drawn again in place: no style is written by hand.
  useLayoutEffect(() => {
    const node = box.current;
    if (!node) return;
    const size = node.getBoundingClientRect();
    setPlace(quotePlacement(rect, { width: Math.ceil(size.width), height: Math.ceil(size.height), viewport: { width: innerWidth, height: innerHeight } }));
  }, [rect]);
  return html`<div class="quote-popover" role="toolbar" aria-label="Quote the selected text" ref=${box} style=${place ? { left: `${place.left}px`, top: `${place.top}px` } : 'left:0;top:0;visibility:hidden'}>
    <button type="button" class="row-btn quiet-glyph quote-popover-btn" title="Quote the selected text in a reply" aria-label="Quote the selected text in a reply" onMouseDown=${event => event.preventDefault()} onClick=${onQuote}><${Icon} name="quote" /></button>
  </div>`;
}

// The live selection and the row it lies in when it is one selection inside one message alone. A thread root has a row in
// the room list and another in the thread panel, so the row is the one that holds the selection, never the first match.
function selectionRow() {
  const selection = document.getSelection?.();
  if (!selection || selection.rangeCount !== 1 || selection.isCollapsed) return null;
  const range = selection.getRangeAt(0);
  const elementOf = node => (node?.nodeType === 1 ? node : node?.parentElement);
  const start = elementOf(range.startContainer)?.closest?.('article[data-message-id]');
  const end = elementOf(range.endContainer)?.closest?.('article[data-message-id]');
  return start && start === end ? start : null;
}

// The current selection when it is one selection inside `row` alone: its plain text and its viewport rectangle.
// A selection that starts or ends in another message, or outside any, answers null — a quote is of one message.
function selectionIn(row) {
  if (!row || selectionRow() !== row) return null;
  const selection = document.getSelection();
  const range = selection.getRangeAt(0);
  const text = String(selection);
  if (!text.trim()) return null;
  const box = range.getBoundingClientRect();
  if (!box || (!box.width && !box.height)) return null;
  return { text, rect: { left: box.left, top: box.top, right: box.right, bottom: box.bottom } };
}

const rowOf = id => document.querySelector(`article[data-message-id="${CSS.escape(id)}"]`);

// Whether quoting is closed: the room is restricted, or the draft is disabled (a viewer, an archived project, a closed room).
function quotesOff(instance) {
  if (typeof instance?.quotesOff === 'function') return !!instance.quotesOff();
  return !!instance?.room?.restricted || !!instance?.draft?.disabled;
}

// A selection stashed on the quote button's press (a browser may clear the selection between the press and the
// click): the message it belongs to and the text, used once by quoteMessage for that message and then dropped.
let stashed = null;
export function stashMessageSelection(row, messageID) {
  const selection = row ? selectionIn(row) : null;
  stashed = selection && messageID ? { id: messageID, text: selection.text } : null;
}

// The one quote action, for the popover's button and the message toolbar's alike: the selection inside the message
// when there is one (the stashed one when the press already cleared it), otherwise the whole message. Quotes into
// an ordinary reply to the message; answers whether it did.
export function quoteMessage(chat, message) {
  if (!chat || !message || message.author_kind === 'system' || quotesOff(chat)) return false;
  const selected = selectionRow();
  const row = selected?.dataset.messageId === message.id ? selected : rowOf(message.id);
  const selection = selectionIn(row) || (stashed?.id === message.id ? stashed : null);
  stashed = null;
  const excerpt = quoteExcerpt(selection ? selection.text : message.body);
  if (!excerpt) return false;
  return chat.quoteInto(message, excerpt);
}

let host = null, chat = null, current = null, openedAt = 0;

function close() {
  if (!current) return;
  current = null;
  render(null, host.node);
}

function open(pick) {
  close();
  if (!host) host = mountHost({ tag: 'div', className: 'quote-popover-host' });
  current = pick;
  openedAt = performance.now();
  render(html`<${QuotePopover} rect=${pick.rect} onQuote=${onQuote} onDismiss=${close} />`, host.node);
}

function onQuote() {
  const pick = current;
  if (!pick) return;
  quoteMessage(chat, pick.message);
  close();
  document.getSelection?.()?.removeAllRanges(); // the text is quoted; the highlight goes with the popover
}

// A pointerup that ends a mouse or pen selection inside one quotable message opens the popover; touch quote
// through the message toolbar's button instead. A press on one of the row's own controls never opens it.
function onPointerUp(event) {
  if (event.button !== 0 || (event.pointerType !== 'mouse' && event.pointerType !== 'pen')) return;
  if (host?.node.contains(event.target)) return;
  if (event.target.closest?.(TAPPABLE)) return;
  const row = event.target.closest?.('article[data-message-id]');
  const selection = selectionIn(row);
  const message = row && selection && chat?.entryMessage?.(row.dataset.messageId);
  if (message && message.author_kind !== 'system' && !quotesOff(chat)) open({ message, rect: selection.rect });
  else close();
}

function onPointerDown(event) {
  if (current && !(event.target instanceof Node && host.node.contains(event.target))) close();
}

function onScroll(event) {
  // A scroll already under way when the popover opened (the drag that made the selection, momentum) does not close it.
  if (current && performance.now() - openedAt > 150 && !(event.target instanceof Node && host.node.contains(event.target))) close();
}

function onSelectionChange() {
  if (!current) return;
  if (quotesOff(chat)) { close(); return; }
  const row = selectionRow();
  if (!row || row.dataset.messageId !== current.message.id || !selectionIn(row)) close();
}

// Binds the document listeners once and points the module at this chat; a second call (a rebuilt Chat) only moves it.
let bound = false;
export function initQuoteReply(instance) {
  chat = instance;
  if (bound) return;
  bound = true;
  document.addEventListener('pointerup', onPointerUp, true);
  document.addEventListener('pointerdown', onPointerDown, true);
  document.addEventListener('scroll', onScroll, true);
  document.addEventListener('keydown', event => { if (event.key === 'Escape') close(); });
  document.addEventListener('selectionchange', onSelectionChange);
}
