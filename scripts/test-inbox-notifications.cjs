// What the notifier does with an inbox item or a chat message: sound and desktop notification by the room's level and mute, the global mute,
// the open room, own and system messages, and the window in which an item and its message speak once. Runs the module source in a vm with
// stand-ins for the audio element, the Notification API and the clock.
'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

// The browser modules are concatenated into one classic script: entity-refs.js is the import-free registry (its
// `export` keywords stripped), room-refs-text.js is its wrapper (stripped of its import and `export`), then the two
// notifier modules. Registering a kind inside entity-refs.js must not add an import, or this vm composition would break.
const read = name => fs.readFileSync(path.join(__dirname, '..', 'web', 'js', name), 'utf8');
const source = read('entity-refs.js').replace(/^export /gm, '') + '\n' +
  read('room-refs-text.js').replace(/^import .*$/gm, '').replace(/^export /gm, '') + '\n' +
  read('room-notify.js').replace(/^export /gm, '') + '\n' +
  read('inbox-notifications.js').replace(/^import .*$/gm, '').replace(/^export /gm, '') +
  '\nglobalThis.api = { InboxNotifications, notificationSnippet, roomRefsText };';

function setup({ muted = false, permission = 'granted', hidden = true, native = false } = {}) {
  const log = { plays: 0, notes: [], noteObjects: [], posts: [] };
  let clock = Date.parse('2026-10-21T12:00:00Z');
  class FakeDate extends Date { static now() { return clock; } }
  class FakeAudio {
    constructor() { this.listeners = {}; this.attrs = {}; }
    addEventListener(name, fn) { this.listeners[name] = fn; }
    getAttribute(name) { return this.attrs[name] ?? null; }
    set src(value) { this.attrs.src = value; }
    pause() {} play() { log.plays++; return Promise.resolve(); }
  }
  class FakeNotification {
    constructor(title, options) { log.notes.push({ title, ...options }); log.noteObjects.push(this); }
    close() {}
    static permission = permission;
    static async requestPermission() { log.asked = (log.asked || 0) + 1; return 'granted'; }
  }
  const storage = new Map(muted ? [['aimebu2:inbox-muted:me', '1']] : []);
  const context = {
    Date: FakeDate, Audio: FakeAudio, Notification: FakeNotification, Map, Array, Number, Math, Promise, String,
    document: { addEventListener() {}, hidden },
    window: { isSecureContext: true, Notification: FakeNotification, focus() {} },
    localStorage: { getItem: key => storage.get(key) ?? null, setItem: (key, value) => storage.set(key, value), removeItem: key => storage.delete(key) },
    currentUser: 'me', savePreference() {}, nativeMode: native, postNative(name, body) { log.posts.push([name, body]); return true; },
  };
  context.window.Notification = FakeNotification;
  vm.createContext(context);
  vm.runInContext(`var currentUser = 'me'; var savePreference = () => {};` + source, context);
  const opened = [];
  const notifier = new context.api.InboxNotifications(item => opened.push(['item', item.id]), (room, id) => opened.push(['room', room.id, id]));
  const projects = new Map([['p1', { name: 'Project' }]]);
  return { notifier, api: context.api, log, opened, projects, advance: ms => { clock += ms; }, setHidden: value => { context.document.hidden = value; } };
}

const room = (extra = {}) => ({ id: 'r1', project_id: 'p1', title: 'general', notify: 'default', ...extra });
const mention = { message_id: 'm1', author_kind: 'agent', author_id: 'agt_1', targets: ['me'] };
const plain = { message_id: 'm2', author_kind: 'agent', author_id: 'agt_1', targets: [] };
const item = { id: 'i1', room_id: 'r1', project_id: 'p1', question: 'Approve?', message_id: 'm1' };

// Default and Mentions speak for what addresses you, and say so; All speaks for everything from others; Nothing never does.
for (const [notify, message, plays] of [['default', mention, 1], ['default', plain, 0], ['mentions', mention, 1], ['mentions', plain, 0], ['all', plain, 1], ['none', mention, 0]]) {
  const t = setup();
  t.notifier.message(message, room({ notify }), t.projects, 'me', false);
  assert.equal(t.log.plays, plays, `${notify} ${message.message_id} sound`);
  assert.equal(t.log.notes.length, plays, `${notify} ${message.message_id} desktop note while the tab is hidden`);
}
{ // The desktop note names the room and project, says whether it is for you, and opens the room on the message.
  const t = setup();
  t.notifier.message(mention, room(), t.projects, 'me', false);
  assert.deepEqual([t.log.notes[0].title, t.log.notes[0].body, t.log.notes[0].tag], ['aimebu · general', 'Project · A message for you', 'aimebu-room-r1']);
  const noteless = setup(); noteless.notifier.message(plain, room({ notify: 'all' }), noteless.projects, 'me', false);
  assert.equal(noteless.log.notes[0].body, 'Project · New message');
}
{ // No desktop note while the tab is visible, none without permission; the sound still plays.
  const visible = setup({ hidden: false }); visible.notifier.message(mention, room(), visible.projects, 'me', false);
  assert.deepEqual([visible.log.plays, visible.log.notes.length], [1, 0]);
  const denied = setup({ permission: 'denied' }); denied.notifier.message(mention, room(), denied.projects, 'me', false);
  assert.deepEqual([denied.log.plays, denied.log.notes.length], [1, 0]);
}
{ // The global mute silences every sound and keeps the desktop note; a mute on the room silences both, until it ends.
  const muted = setup({ muted: true }); muted.notifier.message(mention, room(), muted.projects, 'me', false);
  assert.deepEqual([muted.log.plays, muted.log.notes.length], [0, 1]);
  const t = setup();
  const until = new Date(Date.parse('2026-10-21T13:00:00Z')).toISOString();
  t.notifier.message(mention, room({ muted_until: until }), t.projects, 'me', false);
  assert.deepEqual([t.log.plays, t.log.notes.length], [0, 0], 'a running mute');
  t.advance(2 * 3600 * 1000);
  t.notifier.message(mention, room({ muted_until: until }), t.projects, 'me', false);
  assert.deepEqual([t.log.plays, t.log.notes.length], [1, 1], 'the mute has ended');
}
{ // One's own messages and the system's never speak.
  const t = setup();
  t.notifier.message({ ...mention, author_kind: 'user', author_id: 'me' }, room({ notify: 'all' }), t.projects, 'me', false);
  t.notifier.message({ ...mention, author_kind: 'system', author_id: 'system' }, room({ notify: 'all' }), t.projects, 'me', false);
  assert.equal(t.log.plays, 0);
}
{ // A burst in one room is one sound; another room is its own; a few seconds later it speaks again.
  const t = setup();
  t.notifier.message(plain, room({ notify: 'all' }), t.projects, 'me', false);
  t.notifier.message(plain, room({ notify: 'all' }), t.projects, 'me', false);
  t.notifier.message(plain, room({ id: 'r2', notify: 'all' }), t.projects, 'me', false);
  assert.equal(t.log.plays, 2);
  t.advance(3500);
  t.notifier.message(plain, room({ notify: 'all' }), t.projects, 'me', false);
  assert.equal(t.log.plays, 3);
}
{ // A burst keeps one sound, but the note still follows the newest message: an addressed message replaces the standing note, an unaddressed
  // one replaces only an unaddressed note, and the tap opens the room at that message.
  const t = setup();
  t.notifier.message(plain, room({ notify: 'all' }), t.projects, 'me', false);
  t.advance(1000);
  t.notifier.message(mention, room({ notify: 'all' }), t.projects, 'me', false);
  assert.deepEqual([t.log.plays, t.log.notes.length], [1, 2], 'one sound for the burst, the note follows the newest message');
  assert.deepEqual([t.log.notes[1].body, t.log.notes[1].tag], ['Project · A message for you', 'aimebu-room-r1']);
  t.log.noteObjects[1].onclick();
  assert.deepEqual(t.opened.at(-1), ['room', 'r1', 'm1'], 'the tap opens the room at the newest message');
  const back = setup();
  back.notifier.message(mention, room({ notify: 'all' }), back.projects, 'me', false);
  back.advance(1000);
  back.notifier.message(plain, room({ notify: 'all' }), back.projects, 'me', false);
  assert.deepEqual([back.log.plays, back.log.notes.map(note => note.body)], [1, ['Project · A message for you']], 'chatter does not overwrite a note that was for you');
}
{ // An inbox item and the message it came from speak once, in either order; a room set to Nothing keeps its items quiet.
  const rooms = new Map([['r1', room()]]);
  const first = setup();
  first.notifier.message(mention, room(), first.projects, 'me', false);
  first.notifier.arrived([item], first.projects, rooms);
  assert.deepEqual([first.log.plays, first.log.notes.length], [1, 1], 'message then item');
  const second = setup();
  second.notifier.arrived([item], second.projects, rooms);
  second.notifier.message(mention, room(), second.projects, 'me', false);
  assert.deepEqual([second.log.plays, second.log.notes.length], [1, 1], 'item then message');
  const quiet = setup();
  quiet.notifier.arrived([item], quiet.projects, new Map([['r1', room({ notify: 'none' })]]));
  assert.deepEqual([quiet.log.plays, quiet.log.notes.length], [0, 0], 'Nothing silences the room\'s items');
  const away = setup();
  away.notifier.arrived([item], away.projects, rooms);
  assert.deepEqual([away.log.plays, away.log.notes.length], [1, 1], 'an item alone still chimes');
}
{ // The window pairs an item with the message it came from, not with whatever else the room said: a message and an unrelated item in one
  // room each speak, in either order, and a burst of messages in one room is still one sound.
  const rooms = new Map([['r1', room()]]);
  const stray = { id: 'i2', room_id: 'r1', project_id: 'p1', question: 'Approve?', message_id: 'm9' };
  const first = setup();
  first.notifier.message(mention, room(), first.projects, 'me', false);
  first.advance(1000);
  first.notifier.arrived([stray], first.projects, rooms);
  assert.deepEqual([first.log.plays, first.log.notes.length], [2, 2], 'a message does not silence an unrelated item in its room');
  const second = setup();
  second.notifier.arrived([stray], second.projects, rooms);
  second.advance(1000);
  second.notifier.message(mention, room(), second.projects, 'me', false);
  assert.deepEqual([second.log.plays, second.log.notes.length], [2, 2], 'an item does not silence an unrelated message in its room');
  const burst = setup();
  burst.notifier.message(mention, room(), burst.projects, 'me', false);
  burst.advance(1000);
  burst.notifier.message({ ...mention, message_id: 'm3' }, room(), burst.projects, 'me', false);
  assert.deepEqual([burst.log.plays, burst.log.notes.length], [1, 2], 'a burst of messages in one room is still one sound; the note follows the newest message');
}

{ // The room that is open in a focused tab needs no alert, and the Inbox item its message opens does not chime for what is on screen.
  const t = setup();
  t.notifier.message(mention, room(), t.projects, 'me', true);
  t.notifier.arrived([item], t.projects, new Map([['r1', room()]]));
  assert.deepEqual([t.log.plays, t.log.notes.length], [0, 0]);
  const unaddressed = setup();
  unaddressed.notifier.message(plain, room(), unaddressed.projects, 'me', true);
  unaddressed.notifier.arrived([item], unaddressed.projects, new Map([['r1', room()]]));
  assert.equal(unaddressed.log.plays, 1, 'a message that did not address you claims nothing, so a later item still chimes');
}

{ // Whatever needs the person's attention tells the app (it may then offer browser notifications), whether or not it makes a sound: an
  // item, or a message that addresses them. A room that is quiet for them, a message that does not address them, and their own messages do not.
  const attention = [];
  const t = setup({ muted: true }); t.notifier.onAttention = () => attention.push('x');
  t.notifier.arrived([item], t.projects, new Map([['r1', room()]]));
  assert.equal(attention.length, 1, 'an item');
  t.advance(10000); t.notifier.message(mention, room(), t.projects, 'me', false);
  assert.equal(attention.length, 2, 'a message that addresses them');
  t.advance(10000); t.notifier.message(mention, room(), t.projects, 'me', true);
  assert.equal(attention.length, 3, 'also while they are looking at that room');
  t.advance(10000); t.notifier.message(plain, room({ notify: 'all' }), t.projects, 'me', false);
  assert.equal(attention.length, 3, 'an unaddressed message in an All-messages room is not attention');
  t.advance(10000);
  t.notifier.arrived([item], t.projects, new Map([['r1', room({ notify: 'none' })]]));
  t.notifier.message(plain, room(), t.projects, 'me', false);
  t.notifier.message({ ...mention, author_kind: 'user', author_id: 'me' }, room({ notify: 'all' }), t.projects, 'me', false);
  assert.equal(attention.length, 3, 'a quiet room, an unaddressed message and their own message are not attention');
}

{ // In the app the note goes to the shell, and it carries the item itself so the tap can open the Inbox on the item: a pool_change item
  // has no card in its room to land on, and a usage alert has no room at all. The browser's onclick path stays `onOpen(item)`.
  const t = setup({ native: true });
  t.notifier.arrived([{ id: 'inb_pool_1', kind: 'pool_change', room_id: 'r9', project_id: 'p1', question: 'The pool changed' }], t.projects, new Map([['r9', room()]]));
  const note = t.log.posts.find(([name]) => name === 'notify')[1];
  assert.deepEqual([note.title, note.room, note.inbox, note.tag], ['aimebu · general', 'r9', 'inb_pool_1', 'aimebu-inbox-inb_pool_1']);
  const alertID = 'usage_alert_0123456789abcdef01234567';
  const alert = setup({ native: true });
  alert.notifier.arrived([{ id: alertID, kind: 'usage_alert', room_id: '', project_id: 'p1', question: 'Near the limit' }], alert.projects, new Map());
  const posted = alert.log.posts.find(([name]) => name === 'notify')[1];
  assert.deepEqual([posted.title, posted.room, posted.inbox, posted.tag], ['aimebu · Usages', '', alertID, `aimebu-inbox-${alertID}`]);
  // A message notification keeps carrying only its room and message.
  const message = setup({ native: true });
  message.notifier.message(mention, room(), message.projects, 'me', false);
  const said = message.log.posts.find(([name]) => name === 'notify')[1];
  assert.deepEqual([said.room, said.msg_id, said.inbox], ['r1', 'm1', undefined]);
}

{ // The snippet is one line and short: whitespace flattened, cut with an ellipsis, nothing for nothing.
  const { notificationSnippet } = setup().api;
  assert.equal(notificationSnippet('  a\n\n b\t c '), 'a b c');
  assert.equal(notificationSnippet(''), '');
  assert.equal(notificationSnippet(undefined), '');
  assert.equal(notificationSnippet('x'.repeat(140)), 'x'.repeat(140), 'exactly the limit stays whole');
  assert.equal(notificationSnippet('x'.repeat(141)), 'x'.repeat(139) + '…');
}
{ // The snippet's room references read the way the chat draws them: a room the reader may see by its title, one they may not as
  // #private-room, an unknown id as #unknown-room — also when the body carries no entities at all, unknown-only — and a
  // snippet without references comes back as it was. Only live prose counts: a `#` glued to a word or URL fragment, a token
  // in inline code and one in a fenced code block stay literal.
  const { roomRefsText } = setup().api;
  const entities = [{ id: 'room_seen', name: 'Second room', kind: 'room' }, { id: 'room_hidden', kind: 'room' }];
  assert.equal(roomRefsText('see #room_seen and #room_hidden and #room_gone', entities), 'see #Second room and #private-room and #unknown-room');
  assert.equal(roomRefsText('See #ROOM_SEEN here', entities), 'See #Second room here', 'the case of the token does not matter');
  assert.equal(roomRefsText('plain words, no reference', entities), 'plain words, no reference');
  assert.equal(roomRefsText('see #room_gone', undefined), 'see #unknown-room', 'no entities renders an unknown id as #unknown-room');
  assert.equal(roomRefsText('see #room_gone', []), 'see #unknown-room', 'an empty entity list renders an unknown id as #unknown-room');
  assert.equal(roomRefsText('plain words, no reference', undefined), 'plain words, no reference', 'no entities and no token leaves the body as it is');
  assert.equal(roomRefsText('foo#room_seen and page/#room_seen', entities), 'foo#room_seen and page/#room_seen', 'a # glued to a word or a URL fragment stays literal');
  assert.equal(roomRefsText('(#room_seen) and `#room_seen` stay or go', entities), '(#Second room) and `#room_seen` stay or go', 'a bracketed reference converts and one in inline code stays literal');
  assert.equal(roomRefsText('````\n#room_seen\n````\nbut #room_seen shows', entities), '````\n#room_seen\n````\nbut #Second room shows', 'a reference in a fenced code block stays literal');
  assert.equal(roomRefsText('text with `ticks` and #room_seen', entities), 'text with `ticks` and #Second room', 'a closed inline span leaves the rest live');
  assert.equal(roomRefsText('~~~\n#room_seen\n~~~', entities), '~~~\n#room_seen\n~~~', 'a tilde fence stays literal too');
  assert.equal(roomRefsText('```js\n#room_seen\n```\n#room_gone', entities), '```js\n#room_seen\n```\n#unknown-room', 'an info fence hides only its own block');
  assert.equal(roomRefsText('    #room_seen', entities), '    #room_seen', 'an indented code block line stays literal');
  assert.equal(roomRefsText('text\n\n    #room_seen\n\t#room_seen\n#room_seen shows', entities), 'text\n\n    #room_seen\n\t#room_seen\n#Second room shows', 'an indented code block after a blank line stays literal');
  assert.equal(roomRefsText('text\n    #room_seen', entities), 'text\n    #Second room', 'an indented line inside a paragraph is prose');
}
{ // The text of a message in the desktop note is the person's choice, off by default; a failed read falls back to the plain note.
  const off = setup(); assert.equal(off.notifier.showText, false);
  let asked = 0; off.notifier.snippetOf = async () => { asked++; return 'secret'; };
  off.notifier.message(mention, room(), off.projects, 'me', false);
  assert.deepEqual([off.log.notes[0].body, asked], ['Project · A message for you', 0], 'off: no text, and the message is not even fetched');
}
(async () => {
  const on = setup(); on.notifier.showText = true;
  assert.equal(on.notifier.showText, true);
  on.notifier.snippetOf = async (roomID, messageID) => { on.asked = [roomID, messageID]; return 'Can you review the branch?'; };
  on.notifier.message(mention, room(), on.projects, 'me', false);
  await new Promise(resolve => setImmediate(resolve));
  assert.deepEqual(on.asked, ['r1', 'm1']);
  assert.equal(on.log.notes[0].body, 'Project · Can you review the branch?', 'on: the text rides in the note');
  const failed = setup(); failed.notifier.showText = true; failed.notifier.snippetOf = async () => '';
  failed.notifier.message(plain, room({ notify: 'all' }), failed.projects, 'me', false);
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(failed.log.notes[0].body, 'Project · New message', 'an empty or failed read shows the plain note');
  // A reply that is not a list (an error body) gives nothing, and the person coming back to the tab or switching the text off while the text
  // is on its way shows no note, or the plain one.
  assert.equal(await setup().notifier.snippetOf('r1', 'm1', async () => ({ messages: [{ id: 'm1', body: 'x' }] })), '', 'only the list the server really sends counts');
  const gone = setup(); gone.notifier.showText = true; let release;
  gone.notifier.snippetOf = () => new Promise(resolve => { release = resolve; });
  gone.notifier.message(mention, room(), gone.projects, 'me', false);
  gone.setHidden(false);
  release('late text'); await new Promise(resolve => setImmediate(resolve));
  assert.equal(gone.log.notes.length, 0, 'the tab came back while the text was on its way: no note');
  const off = setup(); off.notifier.showText = true; let letgo;
  off.notifier.snippetOf = () => new Promise(resolve => { letgo = resolve; });
  off.notifier.message(mention, room(), off.projects, 'me', false);
  off.notifier.showText = false; letgo('secret text'); await new Promise(resolve => setImmediate(resolve));
  assert.equal(off.log.notes[0].body, 'Project · A message for you', 'switched off meanwhile: the plain note');
  const visible = setup({ hidden: false }); visible.notifier.showText = true; let fetched = 0; visible.notifier.snippetOf = async () => { fetched++; return 'x'; };
  visible.notifier.message(mention, room(), visible.projects, 'me', false);
  assert.equal(fetched, 0, 'a visible tab shows no note, so nothing is fetched');
  // snippetOf reads the room's own list, picks the message by id and cuts it.
  const reader = setup(); let url = '';
  const text = await reader.notifier.snippetOf('r 1', 'm9', async path => { url = path; return [{ id: 'm8', body: 'other' }, { id: 'm9', body: '  long  '.repeat(60) }]; });
  assert.equal(url, '/api/rooms/r%201/messages?around=m9&limit=3');
  assert.ok(text.length <= 140 && text.endsWith('…') && !/\s{2}/.test(text), text);
  assert.equal(await reader.notifier.snippetOf('r1', 'm1', async () => { throw new Error('403'); }), '', 'no access: nothing');
  assert.equal(await reader.notifier.snippetOf('r1', 'm1', async () => [{ id: 'zzz', body: 'x' }]), '', 'not in the answer: nothing');
})().catch(error => { console.error(error); process.exit(1); });

(async () => { // Two burst messages with the text setting on: the older read arriving late does not overwrite the newer note.
  const t = setup(); t.notifier.showText = true;
  const reads = [];
  t.notifier.snippetOf = () => new Promise(resolve => { reads.push(resolve); });
  t.notifier.message(plain, room({ notify: 'all' }), t.projects, 'me', false);
  t.advance(1000);
  t.notifier.message(mention, room({ notify: 'all' }), t.projects, 'me', false);
  reads[1]('newest text'); await new Promise(resolve => setImmediate(resolve));
  reads[0]('oldest text'); await new Promise(resolve => setImmediate(resolve));
  assert.equal(t.log.notes.at(-1).body, 'Project · newest text', 'the older read resolving later does not overwrite the newer note');
})().catch(error => { console.error(error); process.exit(1); });

(async () => { // The other direction: an addressed note whose text is still on its way keeps its turn — a plain message inside the burst
  // neither takes the note's place nor bumps the order that would drop the addressed read when it arrives.
  const t = setup(); t.notifier.showText = true;
  const reads = [];
  t.notifier.snippetOf = () => new Promise(resolve => { reads.push(resolve); });
  t.notifier.message(mention, room(), t.projects, 'me', false);
  t.advance(1000);
  t.notifier.message(plain, room({ notify: 'all' }), t.projects, 'me', false);
  reads[0]('for you text'); await new Promise(resolve => setImmediate(resolve));
  assert.deepEqual(t.log.notes.map(note => note.body), ['Project · for you text'], 'the addressed note still shows after plain chatter inside the burst');
  assert.equal(t.log.plays, 1, 'the burst stays one sound');
})().catch(error => { console.error(error); process.exit(1); });

{ // A notice (a usage window reset) is good news, not a task: a toast, and a desktop note only while the tab is hidden; never a sound, never
  // a call for attention, whatever the mute.
  const notice = { id: 'usage_alert_0123456789abcdef01234568', kind: 'usage_notice', state: 'notice', question: 'Codex · work · session: the window reset; a fresh allowance is available.' };
  const t = setup(); const toasts = [], attention = [];
  t.notifier.onToast = text => toasts.push(text); t.notifier.onAttention = () => attention.push('x');
  t.notifier.notice(notice);
  assert.deepEqual(toasts, [notice.question]);
  assert.deepEqual([t.log.plays, attention.length, t.log.notes.length, t.log.notes[0].title, t.log.notes[0].tag], [0, 0, 1, 'aimebu · Usages', `aimebu-notice-${notice.id}`]);
  const shown = setup({ hidden: false }); const seen = []; shown.notifier.onToast = text => seen.push(text);
  shown.notifier.notice(notice);
  assert.deepEqual([seen.length, shown.log.notes.length, shown.log.plays], [1, 0, 0], 'a visible tab gets the toast only');
}

(async () => { // Asking for the permission (the Settings button) tells whoever offers notifications, so the bar can re-read the answer; nothing when it
  // was asked before or notifications are unavailable.
  const t = setup({ permission: 'default' }); let told = 0; t.notifier.onPermission = () => { told++; };
  await t.notifier.requestPermission();
  assert.deepEqual([t.log.asked, told], [1, 1]);
  const asked = setup({ permission: 'granted' }); asked.notifier.onPermission = () => { told++; };
  await asked.notifier.requestPermission();
  assert.deepEqual([asked.log.asked || 0, told], [0, 1], 'already answered: no prompt, nobody told');
  console.log('inbox notifications test passed');
})().catch(error => { console.error(error); process.exit(1); });
