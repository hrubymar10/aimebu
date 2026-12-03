import { reportChunkFailure } from './lazy.js';
import { signal } from './ui.js';

// The anchor the emoji picker is open from (null when none): the openers read it for their aria-expanded, so no code writes into a
// control its own component does not own (the message toolbar's find button, the quick-reaction slots; chat.js bridges the two static
// composer buttons). Defined here, beside the open/close entry points, so an opener never loads the picker chunk to read the state.
export const emojiPickerAnchor = signal(null);

// What the chat and the message menus hold in place of emoji-picker.js (a chunk the page fetches the first time a picker is opened). Opening is the person's
// click, so the one fetch it waits for is the only change; closing what was never opened is nothing to do.
let loaded = null, loading = null, openGeneration = 0, activeCancel = null;

// The chunk load is asynchronous: a keypress or a tap that lands in the loading window (the person pressed
// Escape, or tapped elsewhere while the picker was still fetching) must not materialize as a picker that
// opens afterwards, into a UI state the person has already left — an open picker with the anchor's
// aria-expanded stuck true held the message toolbar open after the tap that dismissed it. So every open
// is registered synchronously under its own generation (a per-open token held in its own closure): the
// open is cancelled by an Escape or a pointerdown while its chunk is still loading (any pointerdown: the
// opening click's own pointerdown always precedes the open, so one inside the window is a newer
// interaction), and a newer open supersedes an older one — only the newest open's callback may mount, so
// a second quick tap on the opener inside the window opens exactly one picker (the second tap's intent),
// never two, and never swallows the open.
const CANCEL_KEYS = new Set(['Escape']);

const stopListening = cancel => {
  document.removeEventListener('keydown', cancel, true);
  document.removeEventListener('pointerdown', cancel, true);
  if (activeCancel === cancel) activeCancel = null;
};

export function openEmojiPicker(options) {
  if (activeCancel) stopListening(activeCancel); // the newer open takes over the loading window
  const generation = ++openGeneration;
  let stale = false;
  const cancel = event => {
    if (CANCEL_KEYS.has(event.key) || event.type === 'pointerdown') { stale = true; stopListening(cancel); }
  };
  activeCancel = cancel;
  document.addEventListener('keydown', cancel, true);
  document.addEventListener('pointerdown', cancel, true);
  loading ||= import('./emoji-picker.js').then(module => { loaded = module; return module; }, error => { loading = null; reportChunkFailure(error, 'emoji-picker'); return null; });
  return loading.then(module => {
    if (activeCancel === cancel) stopListening(cancel);
    if (generation !== openGeneration || stale) return null; // a newer open superseded it, or the person moved on during the load
    return module?.openEmojiPicker(options);
  });
}

export function closeEmojiPicker(restoreFocus = true) { loaded?.closeEmojiPicker(restoreFocus); }
