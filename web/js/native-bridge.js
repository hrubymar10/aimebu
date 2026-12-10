// The bridge to the native app shell: the shell loads this page with `?native=ios|ipados|macos`. In that mode the page marks the body
// with a class, sends notifications and sounds to the shell through WebKit script message handlers instead of the Notification API and an
// audio element, and answers the shell's shortcuts. Without `?native=` (any browser) this module does nothing at all.

const PLATFORMS = ['ios', 'ipados', 'macos'];

function platformOf(search) {
  const value = new URLSearchParams(search).get('native');
  return PLATFORMS.includes(value) ? value : '';
}

export const nativePlatform = platformOf(globalThis.location?.search || '');
export const nativeMode = nativePlatform !== '';

// Posts a message to the shell's handler `name`; false when there is no such handler (the page runs in a browser, or the shell is older).
// It never throws: a missing or failing handler is not an error of the page.
export function postNative(name, body) {
  if (!nativeMode) return false;
  try {
    const handler = globalThis.webkit?.messageHandlers?.[name];
    if (!handler || typeof handler.postMessage !== 'function') return false;
    handler.postMessage(body);
    return true;
  } catch { return false; }
}

// The order the open dialogs were shown in (only recorded in native mode): the last one shown is the one on top, wherever it sits in the document.
const shownAt = new WeakMap();
let shownCount = 0;

// Closes the topmost open dialog the way Esc does (its `cancel` event first, which a dialog may refuse); true when one was closed.
function closeTopDialog() {
  const open = [...document.querySelectorAll('dialog[open]')];
  const dialog = open.reduce((top, item) => (top && (shownAt.get(top) || 0) > (shownAt.get(item) || 0) ? top : item), null);
  if (!dialog) return false;
  const cancel = new Event('cancel', { cancelable: true });
  dialog.dispatchEvent(cancel);
  if (!cancel.defaultPrevented && dialog.open) dialog.close();
  return true;
}

if (nativeMode) {
  document.body.classList.add('native', `native-${nativePlatform}`);
  document.documentElement.classList.add('native'); // the root element too: its overscroll behaviour is the viewport's (see components-extra.css)
  // The app may deliver a cold-start tap before the workspace finishes loading. The app consumes the latest request once ready.
  window.aimebuNativeOpenRoom = (roomID, messageID) => {
    if (typeof roomID !== 'string' || !roomID) return;
    window.aimebuNativePendingRoom = { roomID, messageID: typeof messageID === 'string' ? messageID : '' };
    document.dispatchEvent(new Event('aimebu:native-open-room'));
  };
  // An Inbox-item tap: the app opens the Inbox on the item once the workspace is ready, as for rooms.
  window.aimebuNativeOpenInboxItem = itemID => {
    if (typeof itemID !== 'string' || !itemID) return;
    window.aimebuNativePendingInbox = { itemID };
    document.dispatchEvent(new Event('aimebu:native-open-inbox'));
  };
  const showModal = HTMLDialogElement.prototype.showModal;
  HTMLDialogElement.prototype.showModal = function () { shownAt.set(this, ++shownCount); return showModal.apply(this, arguments); };
  // The shell's Cmd+W: closes the open dialog and says so, so the shell closes its window only when nothing was open. (Cmd+, is the page's own
  // shortcut in settings.js, and the shell's menu item calls window.aimebuNativeOpenSettings, which app.js defines: both only with a session.)
  window.aimebuNativeCloseModal = closeTopDialog;
  // Cmd+W while the page has the keyboard (a menu item of the shell takes it first when it has one).
  document.addEventListener('keydown', event => {
    if (event.metaKey && !event.ctrlKey && !event.altKey && event.key === 'w' && closeTopDialog()) event.preventDefault();
  });
  if (nativePlatform !== 'macos') {
    const viewport = document.querySelector('meta[name="viewport"]');
    if (viewport && !viewport.content.includes('viewport-fit=')) viewport.content += ', viewport-fit=cover';
  }
}
