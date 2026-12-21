import { savePreference } from './preferences.js';
import { currentUser, request } from './api.js';
import { roomSilenced, messageNotifies } from './room-notify.js';
import { nativeMode, postNative } from './native-bridge.js';
import { roomRefsText } from './room-refs-text.js';

const DEFAULT_SOUND = 'builtin:chime';
const BUILTIN_SOUNDS = ['chime', 'ding', 'beep', 'knock'];
// An inbox item and the chat message it came from reach the browser as two events. Whichever is first speaks; the other, paired by the
// message id within this window, stays quiet. A burst of messages in one room is likewise one sound; the desktop note still follows the
// newest message of the burst.
const COALESCE_MS = 3000;

// The most of a message a desktop notification shows when the person asked for its text: the first lines, flattened to one.
export function notificationSnippet(body, max = 140) {
  const flat = String(body || '').replace(/\s+/g, ' ').trim();
  return flat.length > max ? `${flat.slice(0, max - 1).trimEnd()}…` : flat;
}

export class InboxNotifications {
  constructor(onOpen, onOpenRoom) {
    this.onOpen = onOpen; this.onOpenRoom = onOpenRoom;
    // Called whenever something needs the person's attention (an Inbox item or a message that addresses them), whatever the room's sound level.
    this.onAttention = null; this.onPermission = null; this.onToast = null;
    // Messages and items pair by the message id an ask or attention item carries; the burst throttle is a room's own messages only.
    this.spokenMessages = new Map(); this.spokenItems = new Map(); this.roomClaimed = new Map();
    // Whether the note a room last asked for — posted or still fetching its text — was for the person, and the order of the note
    // requests: an addressed note is not overwritten or dropped by later chatter, and with the text setting on, two reads can resolve
    // out of order.
    this.noteAddressed = new Map(); this.noteSeq = new Map();
    this.audio = new Audio('/sounds/chime.wav');
    this.audio.preload = 'auto';
    this.audio.volume = 0.7;
    // A chosen sound that fails to load (deleted by the owner, possibly from another tab) plays the
    // chime for that one play only. The saved choice is kept; Settings drops it once the server list
    // confirms the sound is gone, and the next play re-points the element at the choice.
    this.audio.addEventListener('error', () => {
      if (!this.pending || this.audio.getAttribute('src') === this.soundURL(DEFAULT_SOUND)) return;
      this.pending = false;
      this.audio.src = this.soundURL(DEFAULT_SOUND);
      this.audio.play().catch(() => {});
    });
    this.audio.addEventListener('playing', () => { this.pending = false; });
    const prime = () => {
      if (this.primed) return;
      this.primed = true;
      this.audio.muted = true;
      this.audio.play().then(() => {
        this.audio.pause(); this.audio.currentTime = 0; this.audio.muted = false;
      }).catch(() => { this.audio.muted = false; });
    };
    if (!nativeMode) { // the shell plays the sound itself, with no gesture to unlock it
      document.addEventListener('pointerdown', prime, { once: true });
      document.addEventListener('keydown', prime, { once: true });
    }
  }
  get soundID() { return localStorage.getItem(`aimebu2:inbox-sound:${currentUser}`) || DEFAULT_SOUND; }
  set soundID(value) { if (value && value !== DEFAULT_SOUND) localStorage.setItem(`aimebu2:inbox-sound:${currentUser}`, value); else localStorage.removeItem(`aimebu2:inbox-sound:${currentUser}`); savePreference('inbox_sound', value || DEFAULT_SOUND); }
  get volume() { const stored = localStorage.getItem(`aimebu2:inbox-volume:${currentUser}`); return stored === null || !Number.isFinite(Number(stored)) ? 70 : Math.min(100, Math.max(0, Number(stored))); }
  set volume(value) { const level = String(Math.min(100, Math.max(0, Math.round(Number(value) || 0)))); localStorage.setItem(`aimebu2:inbox-volume:${currentUser}`, level); savePreference('inbox_volume', level); }
  // Bundled sounds live under /sounds; uploads are served by the API.
  soundURL(id) {
    if (id.startsWith('user:')) return `/api/sounds/${encodeURIComponent(id.slice(5))}`;
    const name = id.startsWith('builtin:') ? id.slice(8) : '';
    return BUILTIN_SOUNDS.includes(name) ? `/sounds/${name}.wav` : `/sounds/chime.wav`;
  }
  // Point the shared audio element at the chosen sound and volume.
  sync() {
    const url = this.soundURL(this.soundID);
    if (this.audio.getAttribute('src') !== url) this.audio.src = url;
    this.audio.volume = this.volume / 100;
  }
  play() {
    if (nativeMode) { postNative('sound', { sound_id: this.soundID, volume: this.volume }); return; }
    this.sync();
    this.pending = true;
    this.audio.pause(); this.audio.currentTime = 0;
    this.audio.play().catch(() => {});
  }
  get muted() { return localStorage.getItem(`aimebu2:inbox-muted:${currentUser}`) === '1'; }
  set muted(value) { localStorage.setItem(`aimebu2:inbox-muted:${currentUser}`, value ? '1' : '0'); savePreference('inbox_muted', value ? '1' : '0'); }
  // Whether a desktop notification for a chat message shows the start of its text (off by default: the text of a room can be private to
  // whoever sits at the screen). The inbox items' own notifications already show their question.
  get showText() { return localStorage.getItem(`aimebu2:notification-text:${currentUser}`) === '1'; }
  set showText(value) { localStorage.setItem(`aimebu2:notification-text:${currentUser}`, value ? '1' : '0'); savePreference('notification_text', value ? '1' : '0'); }
  // The text of one message, read through the room's own message list so the room's access rules apply; '' when it cannot be had.
  // The room references the read path's entities table covers are rewritten to their text form, the way the chat draws them.
  async snippetOf(roomID, messageID, send = request) {
    try {
      // The room's message list answers with a bare array.
      const list = await send(`/api/rooms/${encodeURIComponent(roomID)}/messages?around=${encodeURIComponent(messageID)}&limit=3`);
      const message = (Array.isArray(list) ? list : []).find(item => item.id === messageID);
      return notificationSnippet(roomRefsText(message?.body, message?.entities));
    } catch { return ''; }
  }
  // In the native app the Notification API is never used: the shell shows the notes (see native-bridge.js).
  get available() { return !nativeMode && window.isSecureContext && 'Notification' in window; }
  get status() {
    if (nativeMode) return 'Notifications are shown by the aimebu app while it runs.';
    if (!window.isSecureContext) return 'Browser notifications require a secure context (HTTPS or localhost); this page cannot show them.';
    if (!('Notification' in window)) return 'Browser notifications are unavailable in this browser.';
    const words = { default: 'not asked yet', granted: 'allowed', denied: 'blocked' }[Notification.permission] || Notification.permission; // the browser's own words are "default", "granted" and "denied"
    return `Browser permission: ${words}. Notifications appear only while this tab is hidden.`;
  }
  async requestPermission() {
    if (!this.available || Notification.permission !== 'default') return;
    await Notification.requestPermission();
    this.onPermission?.(); // whoever shows an offer of notifications (the bar) re-reads the answer
  }
  arrived(items, projects, rooms) {
    // A room set to nothing, or muted for now, stays quiet; the item is in the Inbox all the same. An item is dropped only when the
    // message it came from already spoke, never by another message that merely shares its room.
    this.prune(this.spokenMessages);
    items = items.filter(item => !roomSilenced(rooms.get(item.room_id)) && !(item.message_id && this.recent(this.spokenMessages, item.message_id)));
    if (!items.length) return;
    this.onAttention?.();
    const now = Date.now();
    this.prune(this.spokenItems);
    for (const item of items) if (item.message_id) this.spokenItems.set(item.message_id, now);
    if (!this.muted) {
      this.play();
    }
    if (!nativeMode && (!this.available || Notification.permission !== 'granted' || !document.hidden)) return;
    for (const item of items) {
      const room = item.kind === 'usage_alert' ? 'Usages' : rooms.get(item.room_id)?.title || 'a room';
      const project = projects.get(item.project_id)?.name;
      // The tap carries the item itself, not just its room: a pool_change or delivery item has no card in its room to land on, and a usage alert has no room at all.
      if (nativeMode) { postNative('notify', { title: `aimebu · ${room}`, body: `${project ? `${project} · ` : ''}${item.question || 'New inbox item'}`.slice(0, 180), room: item.room_id, inbox: item.id, tag: `aimebu-inbox-${item.id}` }); continue; }
      try {
        const note = new Notification(`aimebu · ${room}`, {
          body: `${project ? `${project} · ` : ''}${item.question || 'New inbox item'}`.slice(0, 180),
          icon: '/icons/icon-192.png',
          tag: `aimebu-inbox-${item.id}`,
          silent: true,
        });
        note.onclick = () => { window.focus(); this.onOpen(item); note.close(); };
      } catch { /* Permission may have changed between the check and display. */ }
    }
  }
  // A notice (a usage window reset: good news, not a task) is a toast, plus a desktop notification while the tab is hidden; no sound, and it
  // never asks for attention.
  notice(item) {
    const text = item.question || 'Usage notice';
    this.onToast?.(text);
    if (nativeMode) { postNative('notify', { title: 'aimebu · Usages', body: text.slice(0, 180), room: item.room_id, tag: `aimebu-notice-${item.id}` }); return; }
    if (!this.available || Notification.permission !== 'granted' || !document.hidden) return;
    try {
      const note = new Notification('aimebu · Usages', { body: text.slice(0, 180), icon: '/icons/icon-192.png', tag: `aimebu-notice-${item.id}`, silent: true });
      note.onclick = () => { window.focus(); note.close(); };
    } catch { /* Permission may have changed between the check and display. */ }
  }
  // Claims older than the window mean nothing, and a map keyed by message id otherwise grows for the life of the page.
  prune(claims) { const now = Date.now(); for (const [key, at] of claims) if (now - at >= COALESCE_MS) claims.delete(key); }
  recent(claims, key) { return Date.now() - (claims.get(key) || 0) < COALESCE_MS; }
  // A chat message from the event stream. `watching` is true when the person is looking at that room right now, which needs no alert.
  // The global mute is the master switch for the sound; the desktop note only shows while the tab is hidden, as for the inbox.
  message(message, room, projects, me, watching) {
    if (!messageNotifies(room, message, me)) return;
    const addressed = Array.isArray(message.targets) && message.targets.includes(me);
    if (addressed) this.onAttention?.();
    if (message.message_id && this.recent(this.spokenItems, message.message_id)) return;
    const burst = this.recent(this.roomClaimed, room.id);
    // The message is claimed by its id, watching or not: the Inbox item it opens must not chime for what is on screen. The room claim
    // throttles the room's own messages only, so an unrelated item in the room still speaks.
    const now = Date.now();
    this.prune(this.spokenMessages);
    // A payload without an id claims nothing: the reads pair by the id an item or an ask carries, and an undefined key would be one
    // shared bucket for all of them.
    if (message.message_id) this.spokenMessages.set(message.message_id, now);
    this.roomClaimed.set(room.id, now);
    if (watching) return;
    // The burst limits the sound only: the note below still shows, so the OS note carries the newest message of the burst, not the first.
    if (!burst && !this.muted) this.play();
    if (!nativeMode && (!this.available || Notification.permission !== 'granted' || !document.hidden)) return;
    const project = projects.get(room.project_id)?.name;
    // An addressed message always replaces the standing note, and an unaddressed one replaces only an unaddressed note, so "A message
    // for you" is not overwritten by later chatter. The addressed-ness is recorded when the note is asked for, not only after it
    // posts: while the text is still being fetched, a plain message inside the burst must neither take the note's place nor bump the
    // order that would drop the addressed read when it arrives.
    if (burst && !addressed && this.noteAddressed.get(room.id) === true) return;
    const seq = (this.noteSeq.get(room.id) || 0) + 1; this.noteSeq.set(room.id, seq);
    this.noteAddressed.set(room.id, addressed);
    const show = text => {
      // The text took a moment to arrive: the person may have come back to the tab, or taken the permission away, meanwhile, and an older
      // read may resolve after a newer one.
      if (this.noteSeq.get(room.id) !== seq) return;
      const body = `${project ? `${project} · ` : ''}${this.showText && text || (addressed ? 'A message for you' : 'New message')}`.slice(0, 180);
      if (nativeMode) { postNative('notify', { title: `aimebu · ${room.title || 'a room'}`, body, room: room.id, msg_id: message.message_id, tag: `aimebu-room-${room.id}` }); return; }
      if (!document.hidden || !this.available || Notification.permission !== 'granted') return;
      try {
        const note = new Notification(`aimebu · ${room.title || 'a room'}`, {
          body,
          icon: '/icons/icon-192.png',
          tag: `aimebu-room-${room.id}`,
          silent: true,
        });
        note.onclick = () => { window.focus(); this.onOpenRoom?.(room, message.message_id); note.close(); };
      } catch { /* Permission may have changed between the check and display. */ }
    };
    // The text is asked for only now, when a note is really about to show, and only with the setting on; any failure shows the plain note.
    if (this.showText) this.snippetOf(room.id, message.message_id).then(show); else show('');
  }
}
