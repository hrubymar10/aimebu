// The installed app's icon badge: the number of open Inbox items. In the native app it goes to the shell's `badge` message handler
// (WKWebView has no Badging API); in a browser it uses the Badging API where it exists (an installed PWA). A count of 0, a signed-out
// person (a null count) and an unsupported API all clear the badge instead of setting it.
import { postNative } from './native-bridge.js';

export function updateAppBadge(count, nav = globalThis.navigator) {
  const n = Math.max(0, Math.floor(Number(count) || 0));
  if (postNative('badge', { count: n })) return Promise.resolve(true);
  if (!nav || typeof nav.setAppBadge !== 'function') return Promise.resolve(false);
  try {
    const pending = n > 0 ? nav.setAppBadge(n) : typeof nav.clearAppBadge === 'function' ? nav.clearAppBadge() : nav.setAppBadge(0);
    return Promise.resolve(pending).then(() => true, () => false);
  } catch { return Promise.resolve(false); }
}
