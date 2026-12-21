// The preference saver is browser-module code with no DOM, so this runs it in a vm: the saves of one name go out in order, so a slow
// older value cannot land after a newer one, and different names do not wait for each other.
'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const source = fs.readFileSync(path.join(__dirname, '..', 'web', 'js', 'preferences.js'), 'utf8')
  .replace(/^import \{ captureError \}.*$/gm, 'const captureError = () => false;')
  .replace(/^import .*$/gm, 'const request = () => { throw new Error("no network in this test"); }; let currentUser = "user1";').replace(/^export /gm, '');
const defaultCache = new Map();
const localStorage = { getItem: key => defaultCache.has(key) ? defaultCache.get(key) : null, setItem: (key, value) => defaultCache.set(key, value), removeItem: key => defaultCache.delete(key) };
const context = { Object, Promise, String, Map, localStorage };
vm.createContext(context);
vm.runInContext(source + '\nglobalThis.api = { loadPreferences, savedPreference, savePreference, PREFERENCE_KEYS, PREFERENCE_LIMITS, setSession: id => { currentUser = id; } };', context);
const { loadPreferences, savedPreference, savePreference, PREFERENCE_KEYS, PREFERENCE_LIMITS, setSession } = context.api;

(async () => {
  assert.ok('sidebar_sort' in PREFERENCE_KEYS && 'sidebar_project_order' in PREFERENCE_KEYS);
  assert.equal(PREFERENCE_LIMITS.sidebar_project_order, 32768);
  // Nothing is sent before sign-in, nor for a name the server does not know.
  const sent = [];
  const gates = [];
  const send = (url, options) => new Promise(resolve => {
    const entry = { value: options?.body?.preferences, done: () => resolve({}) };
    sent.push(entry);
    gates.push(entry);
  });
  await savePreference('sidebar_sort', 'name', { send });
  assert.equal(sent.length, 0, 'no save before sign-in');
  await loadPreferences('user1', { send: async () => ({ preferences: {} }), storage: { getItem: () => null, setItem() {} } });
  // What the server holds is answered too, for the preferences that have no browser cache (the offer to set up a harness is decided at sign-in).
  assert.deepEqual(JSON.parse(JSON.stringify(await loadPreferences('user1', { send: async () => ({ preferences: { harness_setup_skipped: '1', theme: 'dark' } }), storage: { getItem: () => null, setItem() {} } }))), { harness_setup_skipped: '1', theme: 'dark' });
  assert.deepEqual(JSON.parse(JSON.stringify(await loadPreferences('user1', { send: async () => { throw new Error('offline'); }, storage: { getItem: () => null, setItem() {} } }))), {}, 'an unreadable server answers nothing stored');
  await savePreference('nonsense', 'x', { send });
  assert.equal(sent.length, 0, 'an unknown name is not sent');

  // Two saves of one name: the second is not sent until the first has finished, and then it is the last word.
  const first = savePreference('sidebar_project_order', '["a","b"]', { send });
  const second = savePreference('sidebar_project_order', '["b","a"]', { send });
  const third = savePreference('sidebar_project_order', '["b","a","c"]', { send });
  await new Promise(resolve => setTimeout(resolve, 10));
  assert.equal(sent.length, 1, 'the second save waits for the first');
  assert.equal(sent[0].value.sidebar_project_order, '["a","b"]');
  sent[0].done(); await first; await new Promise(resolve => setTimeout(resolve, 10));
  assert.equal(sent.length, 2); assert.equal(sent[1].value.sidebar_project_order, '["b","a"]');
  sent[1].done(); await second; await new Promise(resolve => setTimeout(resolve, 10));
  assert.equal(sent.length, 3); assert.equal(sent[2].value.sidebar_project_order, '["b","a","c"]', 'the newest value goes last');
  sent[2].done(); await third;

  // A different name does not wait behind a slow one.
  sent.length = 0;
  savePreference('sidebar_project_order', '["x"]', { send });
  savePreference('sidebar_sort', 'manual', { send });
  await new Promise(resolve => setTimeout(resolve, 10));
  assert.deepEqual(sent.map(entry => Object.keys(entry.value)[0]).sort(), ['sidebar_project_order', 'sidebar_sort']);
  sent.forEach(entry => entry.done());

  // A failed save does not block the one after it.
  const failing = (url, options) => { if (options.body.preferences.sidebar_sort === 'bad') return Promise.reject(new Error('down')); sent.push({ value: options.body.preferences }); return Promise.resolve({}); };
  sent.length = 0;
  await savePreference('sidebar_sort', 'bad', { send: failing });
  await savePreference('sidebar_sort', 'name', { send: failing });
  assert.deepEqual(sent.map(entry => entry.value.sidebar_sort), ['name']);

  // A save queued behind a slow one belongs to the person who made it: when the session changes before it would go out (a sign-out, or
  // another person signing in on the same page), it is dropped instead of reaching the other person's preferences.
  sent.length = 0;
  const slow = savePreference('sidebar_project_order', '["a","b"]', { send });
  const queued = savePreference('sidebar_project_order', '["b","a"]', { send });
  await new Promise(resolve => setTimeout(resolve, 10));
  assert.equal(sent.length, 1);
  setSession('user2');
  await loadPreferences('user2', { send: async () => ({ preferences: {} }), storage: { getItem: () => null, setItem() {} } });
  sent[0].done(); await slow; await queued; await new Promise(resolve => setTimeout(resolve, 10));
  assert.equal(sent.length, 1, "the first person's queued save was not sent with the second person's session");
  // The second person's own saves still go out, and a sign-out stops them.
  const own = savePreference('sidebar_sort', 'name', { send }); await new Promise(resolve => setTimeout(resolve, 10));
  assert.equal(sent.length, 2); sent[1].done(); await own;
  const blocked = savePreference('sidebar_sort', 'manual', { send });
  setSession(''); await blocked;
  assert.equal(sent.length, 2, 'nothing is sent after sign-out');
  // A caller that no longer wants a queued save says so with `live`: the save behind a slow one is dropped, the slow one is left alone.
  sent.length = 0;
  setSession('user3');
  await loadPreferences('user3', { send: async () => ({ preferences: {} }), storage: { getItem: () => null, setItem() {} } });
  let wanted = true;
  const out = savePreference('sidebar_sort', 'name', { send });
  const dropped = savePreference('sidebar_sort', 'manual', { send, live: () => wanted });
  await new Promise(resolve => setTimeout(resolve, 10));
  wanted = false; sent[0].done(); await out; await new Promise(resolve => setTimeout(resolve, 10));
  assert.equal(sent.length, 1, 'a queued save its caller no longer wants is not sent');
  await dropped;
  // A failed save keeps the newer local order across sign-in and retries it before applying the older server copy.
  setSession('user4');
  const cache = new Map();
  const storage = { getItem: key => cache.has(key) ? cache.get(key) : null, setItem: (key, value) => cache.set(key, value), removeItem: key => cache.delete(key) };
  const orderKey = PREFERENCE_KEYS.sidebar_project_order('user4');
  storage.setItem(orderKey, '["new","old"]');
  await loadPreferences('user4', { send: async () => ({ preferences: { sidebar_project_order: '["old","new"]' } }), storage });
  storage.setItem(orderKey, '["new","old"]');
  await savePreference('sidebar_project_order', '["new","old"]', { send: async () => { throw new Error('offline'); }, storage });
  assert.equal(storage.getItem('aimebu2.ui.pending.sidebar_project_order.user4'), '["new","old"]');
  const stale = async (url, options) => options ? Promise.reject(new Error('offline')) : { preferences: { sidebar_project_order: '["old","new"]' } };
  await loadPreferences('user4', { send: stale, storage });
  assert.equal(storage.getItem(orderKey), '["new","old"]', 'a failed retry does not overwrite the local move');
  const retried = [];
  const fresh = async (url, options) => { if (options) retried.push(options.body.preferences); return { preferences: { sidebar_project_order: '["old","new"]' } }; };
  const loaded = await loadPreferences('user4', { send: fresh, storage });
  assert.deepEqual(JSON.parse(JSON.stringify(retried)), [{ sidebar_project_order: '["new","old"]' }]);
  assert.equal(loaded.sidebar_project_order, '["new","old"]');
  assert.equal(storage.getItem('aimebu2.ui.pending.sidebar_project_order.user4'), null);
  // Choosing the default sound removes its cache key; a failed save must still retry that explicit value.
  const soundKey = PREFERENCE_KEYS.inbox_sound('user4');
  storage.removeItem(soundKey);
  await savePreference('inbox_sound', 'builtin:chime', { send: async () => { throw new Error('offline'); }, storage });
  assert.equal(storage.getItem('aimebu2.ui.pending.inbox_sound.user4'), 'builtin:chime');
  const soundCalls = [];
  const soundSend = async (url, options) => {
    if (options) { soundCalls.push(options.body.preferences); return { preferences: {} }; }
    return { preferences: { inbox_sound: 'custom:old', sidebar_project_order: '["new","old"]' } };
  };
  const sounds = await loadPreferences('user4', { send: soundSend, storage });
  assert.deepEqual(JSON.parse(JSON.stringify(soundCalls)), [{ inbox_sound: 'builtin:chime' }]);
  assert.equal(sounds.inbox_sound, 'builtin:chime');
  assert.equal(storage.getItem(soundKey), 'builtin:chime');
  // Without an explicit storage the browser's own cache receives server values and keeps a failed save for retry.
  setSession('user5');
  await loadPreferences('user5', { send: async () => ({ preferences: { markdown_mode: 'raw' } }) });
  assert.equal(localStorage.getItem(PREFERENCE_KEYS.markdown_mode('user5')), 'raw', 'the default storage caches server values');
  await savePreference('markdown_mode', 'rendered', { send: async () => { throw new Error('offline'); } });
  assert.equal(localStorage.getItem('aimebu2.ui.pending.markdown_mode.user5'), 'rendered', 'the default storage keeps a failed save');
  // A save still in flight when the page goes is retried on the next load instead of letting an older server value win.
  setSession('user6');
  const raceCache = new Map();
  const raceStorage = { getItem: key => raceCache.has(key) ? raceCache.get(key) : null, setItem: (key, value) => raceCache.set(key, value), removeItem: key => raceCache.delete(key) };
  const stepKey = PREFERENCE_KEYS.onboarding_step('user6');
  raceStorage.setItem(stepKey, '');
  await loadPreferences('user6', { send: async () => ({ preferences: {} }), storage: raceStorage });
  savePreference('onboarding_step', '', { send: () => new Promise(() => {}), storage: raceStorage });
  assert.equal(raceStorage.getItem('aimebu2.ui.pending.onboarding_step.user6'), '', 'an in-flight save is marked pending at once');
  const retriedNow = [];
  await loadPreferences('user6', { send: async (url, options) => { if (options) retriedNow.push(options.body.preferences); return { preferences: { onboarding_step: 'how' } }; }, storage: raceStorage });
  assert.deepEqual(JSON.parse(JSON.stringify(retriedNow)), [{ onboarding_step: '' }], 'a reload retries the in-flight clear before applying the older server step');
  assert.equal(raceStorage.getItem(stepKey), '');
  // The same reload race with the onboarding key's cache read blocked: the pending marker alone carries the clear and wins over the older server step.
  setSession('user7');
  const step7 = PREFERENCE_KEYS.onboarding_step('user7');
  const pending7 = 'aimebu2.ui.pending.onboarding_step.user7';
  const baseCache = { getItem: localStorage.getItem, setItem: localStorage.setItem, removeItem: localStorage.removeItem };
  localStorage.getItem = key => { if (key === step7) throw new Error('blocked'); return baseCache.getItem(key); };
  localStorage.setItem = (key, value) => { if (key === step7) throw new Error('blocked'); baseCache.setItem(key, value); };
  localStorage.removeItem = key => { if (key === step7) throw new Error('blocked'); baseCache.removeItem(key); };
  await loadPreferences('user7', { send: async () => ({ preferences: { onboarding_step: 'how' } }) });
  assert.equal(savedPreference('onboarding_step', 'user7'), 'how', 'the older server step is what is known before the clear');
  savePreference('onboarding_step', '', { send: () => new Promise(() => {}) });
  assert.equal(localStorage.getItem(pending7), '', 'the pending clear is marked even when the value cache throws');
  assert.equal(savedPreference('onboarding_step', 'user7'), '', 'the pending clear immediately hides the older server step');
  const failedRetry = await loadPreferences('user7', { send: async (url, options) => { if (options) throw new Error('offline'); return { preferences: { onboarding_step: 'how' } }; } });
  assert.equal(failedRetry.onboarding_step, 'how', 'the server still holds the older step while the clear cannot be sent');
  assert.equal(savedPreference('onboarding_step', 'user7'), '', 'the pending clear still hides the older server step while it is unsent');
  const blockedPut = [];
  const cleared = await loadPreferences('user7', { send: async (url, options) => { if (options) blockedPut.push(options.body.preferences); return { preferences: { onboarding_step: 'how' } }; } });
  assert.deepEqual(JSON.parse(JSON.stringify(blockedPut)), [{ onboarding_step: '' }], 'a reload retries the clear with the value cache blocked on read');
  assert.equal(cleared.onboarding_step, '', 'the reloaded preferences carry the cleared step');
  assert.equal(localStorage.getItem(pending7), null, 'the acknowledged clear retires the pending marker');
  assert.equal(savedPreference('onboarding_step', 'user7'), '', 'the wizard stays closed');
  Object.assign(localStorage, baseCache);
  console.log('preferences test passed');
})().catch(error => { console.error(error); process.exit(1); });
