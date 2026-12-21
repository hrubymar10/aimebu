// Personal interface preferences live on the server (per user, the same on every device). The browser keeps a copy under its own keys
// only so the page can paint the right theme and sound before anyone signs in; the server's value wins once it is loaded,
// except when a failed save is waiting to be retried.
import { request, currentUser } from './api.js';
import { captureError } from './telemetry.js';

// Preference name -> the browser key that caches it. Layout state of one device (collapsed panels and rooms) is deliberately not here.
export const PREFERENCE_KEYS = {
  theme: user => `aimebu2.ui.theme.${user}`,
  winter_mode: user => `aimebu2.ui.winter_mode.${user}`,
  inbox_muted: user => `aimebu2:inbox-muted:${user}`,
  inbox_sound: user => `aimebu2:inbox-sound:${user}`,
  inbox_volume: user => `aimebu2:inbox-volume:${user}`,
  system_events: user => `aimebu2.ui.show-system-events.${user}`,
  debug_inspector: user => `aimebu2.ui.debug-inspector.${user}`,
  markdown_mode: user => `aimebu2.ui.markdown-mode.${user}`,
  long_code_lines: user => `aimebu2.ui.long-code-lines.${user}`,
  composer_formatting: () => 'aimebu2.composer.formatting',
  sidebar_sort: user => `aimebu2.ui.sidebar_sort.${user}`,
  sidebar_dm_section: user => `aimebu2.ui.sidebar_dm_section.${user}`,
  sidebar_project_order: user => `aimebu2.ui.sidebar_project_order.${user}`,
  notification_text: user => `aimebu2:notification-text:${user}`,
  sidebar_preview: user => `aimebu2.ui.sidebar_preview.${user}`,
  join_agent_chats: user => `aimebu2.ui.join_agent_chats.${user}`,
  onboarding_step: user => `aimebu2.onboarding.step.${user}`,
  // The person's date and time display (web/js/time.js applies them at every render): an IANA zone ('' = the browser's own),
  // a locale tag ('' = the browser's) and a 12/24-hour override ('' = the browser's). The zone the browser last reported is
  // saved server-side only (app.js reports it after sign-in; it is the agents' fallback), so it has no cache key here.
  time_zone: user => `aimebu2.ui.time_zone.${user}`,
  time_format: user => `aimebu2.ui.time_format.${user}`,
  time_hour12: user => `aimebu2.ui.time_hour12.${user}`,
};
// How long a value may be on the server (a word or a number, except the manual project order, which is a list of ids).
export const PREFERENCE_LIMITS = { sidebar_project_order: 32768 };
const limitOf = name => PREFERENCE_LIMITS[name] || 256;
const pendingKey = (name, owner) => `aimebu2.ui.pending.${name}.${owner}`;

let user = '';
let server = {};
let cache;
try { cache = globalThis.localStorage; } catch { /* private browsing has no cache */ }

// Read the cached value, or the server's copy when the cache is unavailable or has no key. An explicit empty string is a cleared value and wins over the server.
// A pending save (an unacknowledged clear, say) also wins over the older server value when the cache cannot be read.
export function savedPreference(name, userID) {
  try {
    const local = cache?.getItem(PREFERENCE_KEYS[name](userID));
    if (local != null) return local;
  } catch { /* cache blocked */ }
  try {
    const pending = cache?.getItem(pendingKey(name, userID));
    if (pending != null && pending !== '1') return pending;
  } catch { /* cache blocked */ }
  return server[name] || '';
}

// Called once after sign-in: server values replace the cache; values only the cache has (set before this feature, or offline) are
// uploaded, so an existing browser's choices are not lost. Answers what the server holds (an empty object when it could not be read), for
// the preferences that have no browser cache because they only matter at sign-in.
export async function loadPreferences(userID, { send = request, storage = cache } = {}) {
  user = userID;
  server = {};
  let stored;
  try { stored = (await send('/api/me/preferences')).preferences || {}; } catch { return {}; }
  server = { ...stored };
  const upload = {};
  for (const [name, keyOf] of Object.entries(PREFERENCE_KEYS)) {
    const key = keyOf(userID);
    try {
      const pending = storage.getItem(pendingKey(name, userID));
      if (pending !== null) {
        let local = null;
        try { local = storage.getItem(key); } catch { /* the cache value cannot be read: the pending marker holds it */ }
        const wanted = local ?? (pending === '1' ? null : pending);
        if (wanted !== null && wanted.length <= limitOf(name)) {
          try {
            await send('/api/me/preferences', { method: 'PUT', body: { preferences: { [name]: wanted } } });
            stored[name] = server[name] = wanted;
            storage.removeItem(pendingKey(name, userID));
          } catch { continue; } // Keep the local choice until a later sign-in can save it.
        } else if (wanted !== null) continue;
        else storage.removeItem(pendingKey(name, userID));
      }
      if (Object.hasOwn(stored, name)) storage.setItem(key, stored[name]);
      else { const local = storage.getItem(key); if (local !== null && local.length <= limitOf(name)) upload[name] = local; }
    } catch { /* private browsing: the server copy still applies on the next load */ }
  }
  if (Object.keys(upload).length) {
    try {
      await send('/api/me/preferences', { method: 'PUT', body: { preferences: upload } });
      Object.assign(server, upload);
    } catch (error) { captureError(error, 'preferences.upload'); /* retried on the next sign-in */ }
  }
  return stored;
}

// Stores one preference on the server; the caller has already written its own cache. A failed save is retried at the next sign-in.
// The saves of one name go out one after another, so a slow older value (the manual project order, say) can never land after a newer one.
// A queued save belongs to the person who made it: if the session has changed by the time it would be sent (signed out, or someone else
// signed in on this page), it is dropped, so it can never reach another person's preferences with their cookie. A caller that outlives its
// own use (a list that was reset) passes `live`: a queued save it no longer wants is dropped the same way.
const chains = new Map();
export function savePreference(name, value, { send = request, live = () => true, storage = cache } = {}) {
  if (!user || !Object.hasOwn(PREFERENCE_KEYS, name)) return Promise.resolve();
  const text = String(value);
  const owner = user, key = `${owner}\n${name}`;
  try { storage?.setItem(pendingKey(name, owner), text); } catch { /* private mode */ }
  const next = (chains.get(key) || Promise.resolve()).then(async () => {
    if (owner !== user || owner !== currentUser || !live()) {
      try { if (storage?.getItem(pendingKey(name, owner)) === text) storage.removeItem(pendingKey(name, owner)); } catch { /* private mode */ }
      return;
    }
    try {
      await send('/api/me/preferences', { method: 'PUT', body: { preferences: { [name]: text } } });
      if (owner === user) server[name] = text;
      try { if (storage?.getItem(pendingKey(name, owner)) === text) storage.removeItem(pendingKey(name, owner)); } catch { /* private mode */ }
    } catch {
      try { storage?.setItem(pendingKey(name, owner), text); } catch { /* private mode */ }
    }
  });
  chains.set(key, next);
  next.then(() => { if (chains.get(key) === next) chains.delete(key); });
  return next;
}

// The first-run onboarding's step, kept on the server (a preference) and in the cache: a reload resumes the wizard where it was.
export const ONBOARDING_STEP_KEY = userID => PREFERENCE_KEYS.onboarding_step(userID);
