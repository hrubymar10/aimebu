import { html, h, render, useState, useRef, signal } from './ui.js';
import { openEmojiPicker, emojiPickerAnchor } from './emoji-picker-lazy.js';
import { openContextMenu } from './components/context-menu.js';
import { messageMenu } from './pages/chat/message-menu.js';
import { quickReactions } from './quick-reactions.js';
import { quoteMessage, stashMessageSelection } from './quote-popover.js';

// What a message offers: one compact toolbar of icon buttons (the person's quick reactions, the reaction picker, reply, reply in a thread,
// and a last ⋮ with the less common actions), chosen over two other looks in the A/B/C trial. Every control is a framed .btn-icon with a
// tooltip and an accessible name; hovering or focusing the message reveals them (always visible on touch screens).

const ICONS = {
  react: [['path', { d: 'M12 5v14M5 12h14' }]],
  find: [['path', { d: 'M21 12a9 9 0 1 1-9-9' }], ['path', { d: 'M8 14s1.5 2 4 2 4-2 4-2' }], ['path', { d: 'M9 9h.01M15 9h.01' }], ['path', { d: 'M19 2v6M16 5h6' }]],
  reply: [['path', { d: 'M9 14L4 9l5-5' }], ['path', { d: 'M20 20v-7a4 4 0 0 0-4-4H4' }]],
  // The composer toolbar's quote glyph (composer.js): the toolbar's Quote in reply action.
  quote: [['path', { d: 'M5 6v12' }], ['path', { d: 'M10 8h10M10 12h10M10 16h6' }]],
  thread: [['path', { d: 'M21 15a2 2 0 0 1-2 2H7l-4 4V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2z' }]],
  link: [['path', { d: 'M10 13a5 5 0 0 0 7.54.54l3-3a5 5 0 0 0-7.07-7.07l-1.72 1.71' }], ['path', { d: 'M14 11a5 5 0 0 0-7.54-.54l-3 3a5 5 0 0 0 7.07 7.07l1.71-1.71' }]],
  // The room header's "more" glyph (web/icons/more.svg) turned upright: the toolbar's last button, the message's shared menu.
  more: [['circle', { cx: 12, cy: 5, r: 1 }], ['circle', { cx: 12, cy: 12, r: 1 }], ['circle', { cx: 12, cy: 19, r: 1 }]],
};

// The toolbar's glyphs, also drawn by a message's context menu (pages/chat/message-menu.js).
export const Icon = ({ name }) => html`<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">${ICONS[name].map(([tag, attrs]) => h(tag, attrs))}</svg>`;

function IconButton({ name, label, className = '', title, buttonRef, ...rest }) {
  return html`<button type="button" class=${`btn-icon message-action ${className}`.trim()} title=${title || label} aria-label=${label} ref=${buttonRef} ...${rest}><${Icon} name=${name} /></button>`;
}

// The full picker, for a reaction that is not one of the quick ones. `anchor` is the visible control it opens from.
function findReaction(chat, message, anchor) { if (chat.reactionsOff?.()) return; openEmojiPicker({ anchor, onPick: glyph => chat.toggleReaction(message.id, glyph) }); }

// The toolbar's last button: it opens the message's shared menu (pages/chat/message-menu.js), the one a right-click opens, so
// there is one list of items. It sits anchored below the button (the shared placement rules keep it on the screen), Escape and a
// pick give the focus back to the button, and while it is open the toolbar keeps its aria-expanded (the bar stays visible with it).
function MoreButton({ chat, message, thread }) {
  const [open, setOpen] = useState(false), button = useRef(null);
  const show = () => {
    if (open) { closeContextMenu(false); return; }
    const box = button.current.getBoundingClientRect(), { label, items } = messageMenu(chat, message, { thread, anchor: button.current });
    setOpen(true);
    openContextMenu({ point: { x: box.right, y: box.bottom }, label, items, returnFocus: button.current, onClose: () => setOpen(false) });
  };
  return html`<${IconButton} name="more" label="More actions" className="message-more" aria-haspopup="menu" aria-expanded=${String(open)} buttonRef=${button} onClick=${show} />`;
}

// Touch: a tap on a message selects it and shows its actions (the .actions-open class, see components-app.css); a tap on another message, on
// empty space or Escape hides them. Taps on links, mentions, buttons (reactions, the actions themselves, attachments, copy) and
// while text is selected do nothing here, and a tap on a button in another message only hides the open one.
// The class itself is the rows' (pages/chat/rows.js read `openActionsID`): a node Preact owns is never written by other code,
// so the selection is only named here.
const TAPPABLE = 'button, a, summary, details, input, textarea, select, label, .mention, [role=button], [role=menu]';
export const openActionsID = signal(''); // 'main:<id>' or 'thread:<id>': the row selected, in its own list
let selectedEl = null;
function clearSelectedMessage() { openActionsID.value = ''; selectedEl = null; }
document.addEventListener('click', event => {
  if (!matchMedia('(hover: none)').matches) return;
  if (selectedEl && !selectedEl.isConnected) { selectedEl = null; openActionsID.value = ''; }
  const message = event.target.closest?.('.chat-msg:not(.chat-msg-system), .thread-entry');
  // A tap on empty space clears the selection and must also drop the focus a closed toolbar is holding
  // (the picker's Escape hands the focus back to its opener inside the toolbar, and the browser keeps it
  // on the non-focusable tap target): focus-within or :focus-visible would otherwise hold the toolbar
  // open after the tap, which the toolbar's own state says is closed.
  if (!message) {
    const active = document.activeElement;
    if (active?.closest?.('.message-actions')) active.blur();
    clearSelectedMessage();
    return;
  }
  if (event.target.closest(TAPPABLE)) { if (message !== selectedEl) clearSelectedMessage(); return; }
  if (getSelection()?.toString()) return;
  if (message === selectedEl) { clearSelectedMessage(); return; }
  clearSelectedMessage(); selectedEl = message; openActionsID.value = `${message.classList.contains('thread-entry') ? 'thread' : 'main'}:${message.dataset.messageId || ''}`; // a thread root has a row in each list; the tap selects the one tapped
});
document.addEventListener('keydown', event => { if (event.key === 'Escape') clearSelectedMessage(); });


export function messageActionsProps(message) {
  return { tag: 'div', class: 'message-actions', role: 'toolbar', 'aria-label': `Actions for message #${message.no}` };
}

// Quoting starts and stops with the room's facts (a restricted room, a viewer, an archived project): bumped when Chat.setRoomFacts changes them, and read by the toolbar.
const quoteVersion = signal(0);
export function refreshQuoteActions() { quoteVersion.value++; }

function Toolbar({ chat, message, label, thread }) {
  const off = !!chat.reactionsOff?.();
  quoteVersion.value;
  const quotesOff = typeof chat.quotesOff === 'function' ? !!chat.quotesOff() : !!chat.room?.restricted || !!chat.draft?.disabled;
  const react = emoji => { if (!off) chat.toggleReaction(message.id, emoji); };
  const [find, setFind] = useState(null);
  // Inside the panel a send answers the conversation's last message, so neither a reply nor a thread button is offered there (reply to an older message from the room).
  // The person's three quick reactions come first: one click adds the reaction, the next removes it (hidden on a phone, where the message's menu has them).
  const quick = quickReactions.value.map(emoji => html`<button type="button" class="btn-icon message-action message-quick" key=${emoji} title=${off ? 'Reactions are off in this room' : `React ${emoji}`} aria-label=${`React ${emoji}`} data-emoji=${emoji} disabled=${off} onClick=${() => react(emoji)}><span aria-hidden="true">${emoji}</span></button>`);
  return html`${quick}<${IconButton} name="find" label="Find another reaction" title=${off ? 'Reactions are off in this room' : undefined} className="message-find" ref=${setFind} aria-haspopup="dialog" aria-expanded=${String(emojiPickerAnchor.value === find)} disabled=${off} onClick=${event => findReaction(chat, message, event.currentTarget)} />
    ${!thread && html`<${IconButton} name="reply" label=${`Reply to #${message.no}`} className="message-reply" onClick=${() => chat.setReply(message)} />`}
    ${!quotesOff && message.author_kind !== 'system' && html`<${IconButton} name="quote" label=${`Quote #${message.no} in reply`} className="message-quote" onMouseDown=${event => stashMessageSelection(event.currentTarget.closest('article[data-message-id]'), message.id)} onClick=${() => quoteMessage(chat, message)} />`}
    ${!thread && html`<${IconButton} name="thread" label=${label ?? chat.threadLabel(message.id)} className="thread-action" onClick=${() => chat.openConversation(message)} />`}
    <${MoreButton} chat=${chat} message=${message} thread=${thread} />`;
}

// An unmade toolbar holds one button, visually hidden, so the keyboard and screen readers can still find it (Tab stop, browse mode); the row's
// pointer, focus and touch handlers replace it with the real buttons when the row is reached (Chat.wakeActions).
const Placeholder = () => html`<button type="button" class="row-btn message-actions-wake">Message actions</button>`;

// The toolbar of a row is built when the row is first reached (hovered, focused, touched) and released again once the reader has moved on: it is
// about 30 DOM nodes a row, which on a room of 100 rows was more than half of the page. `bar` is the row's empty .message-actions element, owned by
// the row; its contents are a Preact root of their own, drawn here at once (so a caller reads the buttons back) and cleared when the row goes.
const toolbars = new WeakMap();
// Bumped whenever a bar's made state changes: rows.js reads it to render the bar's data-built (the stylesheet keeps an unmade toolbar
// invisible by that attribute), so no code writes an attribute onto a node the rows own.
const builtVersion = signal(0);
function draw(bar) {
  const state = toolbars.get(bar); if (!state) return;
  if (state.drawn === state.built) { render(state.built ? html`<${Toolbar} chat=${state.chat} message=${state.message} label=${state.label} thread=${state.thread} />` : html`<${Placeholder} />`, bar); return; }
  state.drawn = state.built;
  render(state.built ? html`<${Toolbar} chat=${state.chat} message=${state.message} label=${state.label} thread=${state.thread} />` : html`<${Placeholder} />`, bar);
  builtVersion.value++;
}
// Whether the row's real toolbar (not the placeholder) is in the bar.
export const messageActionsBuilt = bar => !!toolbars.get(bar)?.built;
// The version of the made states across bars, for rows.js to re-read messageActionsBuilt on.
export const actionsBuiltVersion = builtVersion;
// Draws a row's toolbar (the placeholder, or the made toolbar when the row's was already made); called again when the row's message or label changes.
export function drawMessageActions(bar, { chat, message, label, thread = !!bar.closest('.thread-panel') }) {
  const state = toolbars.get(bar) || {}; toolbars.set(bar, Object.assign(state, { chat, message, label, thread })); draw(bar);
}
export function clearMessageActions(bar) { toolbars.delete(bar); render(null, bar); }
export function wakeMessageActions(chat, bar, message) {
  const state = toolbars.get(bar); if (!state || state.built) return false;
  state.built = true; state.chat = chat; state.message = message; draw(bar);
  return true;
}

// Returns whether the toolbar was released: one that holds the focus, the pointer, a tapped selection or an open pop-up is kept.
export function releaseMessageActions(bar) {
  const state = toolbars.get(bar); if (!state || !state.built) return true;
  const row = bar.closest('.chat-msg, .thread-entry');
  if (row && (row.matches(':hover, :focus-within, .actions-open') || bar.querySelector('[aria-expanded="true"]'))) return false;
  state.built = false; draw(bar); // a released toolbar is an unmade one again, so the keyboard can still find it
  return true;
}
