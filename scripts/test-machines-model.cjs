// The Machines page's pure rules (web/js/pages/machines/model.js), run in a vm.
'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const source = fs.readFileSync(path.join(__dirname, '..', 'web', 'js', 'pages', 'machines', 'model.js'), 'utf8');
const context = vm.createContext({ Date });
vm.runInContext(source.replace(/^export /gm, '') + '\nglobalThis.api = { cardView, instanceView, warmLine, approveWarning };', context);
const view = (machine, owner = true) => JSON.parse(JSON.stringify(context.api.cardView(machine, owner)));

const host = { name: 'This computer', is_host: true, approved: true, connected: true, supervisor_version: '1.2' };
assert.deepEqual(view(host), { title: 'This computer · Host', status: 'Connected', detail: 'Supervisor 1.2', approve: false, revoke: false, stop: true, locked: false }, 'the host cannot be revoked');
assert.deepEqual(view({ name: 'Box', approved: false }), { title: 'Box', status: 'Pending approval', detail: '', approve: true, revoke: true, stop: false, locked: false }, 'a pending machine is approved, not stopped');
assert.deepEqual(view({ name: 'Box', approved: true, connected: false }), { title: 'Box', status: 'Offline', detail: '', approve: false, revoke: true, stop: true, locked: false });
assert.deepEqual(view({ name: 'Old', approved: true, revoked_at: '2026-01-01T00:00:00Z' }), { title: 'Old', status: 'Revoked', detail: '', approve: false, revoke: false, stop: false, locked: false }, 'a revoked machine offers nothing');
assert.equal(view(host, false).locked, true, 'an admin who is not the owner gets the pairing controls off');
assert.deepEqual([view({ ...host, restart_pending: true }).status, view({ ...host, restart_pending: true }).restart, view({ ...host, restart_pending: true }, false).restart],
  ['Supervisor restart pending', true, false], 'only the owner can interrupt a pending local drain');
assert.equal(view({ ...host, disabled: true, restart_pending: true }).restart, false, 'a disabled host offers no restart');
const disconnected = { journal_id: 'journal-test', state: 'retiring', connected: false, turns: 0, commands: 0 };
assert.equal(context.api.instanceView(disconnected, host).canWriteOff, false, 'a host instance cannot be written off');
assert.equal(context.api.instanceView(disconnected, { is_host: false }).canWriteOff, true, 'a disconnected remote instance can be written off');
assert.deepEqual([view({ ...host, upgrade_required: true }).status, view({ ...host, upgrade_required: true }).restart],
  ['Restart server to finish upgrade', undefined], 'a newer supervisor continues work until the server is upgraded');
assert.match(view({ name: 'Box', approved: true, supervisor_version: '2.0', last_seen: '2026-02-03T04:05:06Z' }).detail, /^Supervisor 2\.0 · Last seen \d+d ago$/, 'last seen is relative, as elsewhere');
assert.match(view({ name: 'Box', approved: true, last_seen: new Date(Date.now() - 120000).toISOString() }).detail, /^Last seen 2m ago$/);
console.log('machines model tests passed');

// Warm agents: the card says how many have a live process and what the machine's processes use, with the memory labelled as not per agent.
const warmView = warm => view({ ...host, warm }).detail;
assert.equal(warmView(undefined), 'Supervisor 1.2', 'a machine that keeps nothing warm says nothing');
assert.equal(warmView({ idle: 2, busy: 0, started: 3, reused: 4, rss_bytes: 0, container_wide_bytes: 0 }), 'Supervisor 1.2 · Warm agents: 2');
assert.equal(warmView({ idle: 1, busy: 1, started: 3, reused: 4, rss_bytes: 480 << 20, container_wide_bytes: 3 * (1 << 30) }),
  'Supervisor 1.2 · Warm agents: 1, 1 working · 480 MB in warm processes · 3.0 GB container memory, all containers');
assert.equal(warmView({ idle: 1, busy: 0, started: 1, reused: 0, rss_bytes: 0, container_wide_bytes: 0, unconfirmed_ping_ends: 2 }), 'Supervisor 1.2 · Warm agents: 1 · 2 unconfirmed ping ends');
console.log('machines model: warm ok');

// The approve warning names what a hijacked pairing hides: where the token was redeemed from and the key's fingerprint, which the
// redeemer's supervisor prints too; only the fingerprint tells the real redeemer from whoever got the token first.
assert.equal(context.api.approveWarning({ name: 'Box', redeemed_from: '203.0.113.7:51515', key_fingerprint: 'a1b2c3d4e5f60718' }),
  'Approve Box? It was redeemed from 203.0.113.7:51515. Its key fingerprint is a1b2c3d4e5f60718. Approve only when the person who ran the pairing command quotes the same fingerprint.',
  'the approve warning shows the redeem origin and the fingerprint');
assert.equal(context.api.approveWarning({ name: 'Box' }),
  'Approve Box? Approve only when the person who ran the pairing command quotes the same fingerprint.',
  'a machine without a recorded origin still asks before approving');
assert.equal(context.api.approveWarning({ name: 'Box', key_fingerprint: 'a1b2c3d4e5f60718' }),
  'Approve Box? Its key fingerprint is a1b2c3d4e5f60718. Approve only when the person who ran the pairing command quotes the same fingerprint.',
  'a fingerprint is shown even without a recorded redeem origin');
console.log('machines model: approve warning ok');

// The row summary uses an unambiguous 24-hour clock for every saved schedule.
const quietSource = fs.readFileSync(path.join(__dirname, '..', 'web', 'js', 'pages', 'machines', 'quiet-hours.js'), 'utf8');
const quietContext = vm.createContext({ Date, Intl, Map });
vm.runInContext(quietSource.replace(/^import .*;\n/gm, '').replace(/^export /gm, '') + '\nglobalThis.summary = quietScheduleSummary; globalThis.summaries = quietScheduleSummaries;', quietContext);
const summary = row => quietContext.summary(row);
assert.equal(summary({ days: ['Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat', 'Sun'], window: '00:00-09:00', cores: 2 }), '00:00-09:00 · 9 h · every day · 2 cores');
assert.equal(summary({ days: ['Mon', 'Tue', 'Wed', 'Thu', 'Fri'], window: '22:00-09:00', cores: 4 }), '22:00-09:00 · 11 h · Mon-Fri · 4 cores');
assert.equal(summary({ days: ['Mon', 'Wed'], window: '09:30-12:00', cores: 3 }), '09:30-12:00 · 2.5 h · Mon, Wed · 3 cores');
const rows = [
  { days: ['Mon'], window: '22:00-09:00', cores: 3 },
  { days: ['Tue'], window: '12:00-14:00', cores: 2 },
];
assert.deepEqual(Array.from(quietContext.summaries({ quiet_hours: { schedules: rows } })), rows.map(summary));
console.log('machines model: quiet summaries ok');
