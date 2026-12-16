// The agent card's state age is a pure function in a browser module, so this runs it in a vm.
'use strict';
const assert = require('node:assert/strict');
process.env.TZ = 'America/New_York';
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const source = fs.readFileSync(path.join(__dirname, '..', 'web', 'js', 'time.js'), 'utf8');
const context = {};
vm.createContext(context);
vm.runInContext(source.replace(/^export /gm, '') + '\nglobalThis.api = { stateAge, absoluteTime, absoluteTimes, applyTimeSettings, timeSettings, formatDateTime, formatClock, formatDate, detectedZone, shortDate };', context);
const { stateAge, absoluteTime, absoluteTimes, applyTimeSettings, timeSettings, formatDateTime, formatClock, formatDate, detectedZone, shortDate } = context.api;

assert.equal(stateAge(0), '0:00');
assert.equal(stateAge(44), '0:44');
assert.equal(stateAge(61), '1:01');
assert.equal(stateAge(3599), '59:59');
// From an hour on whole hours, from a day on whole days: never a clock that grows wider than the card.
assert.equal(stateAge(3600), '1h');
assert.equal(stateAge(3 * 3600 + 1800), '3h');
assert.equal(stateAge(86399), '23h');
assert.equal(stateAge(86400), '1d');
assert.equal(stateAge(4 * 86400 + 5), '4d');
// The case that overflowed: 104 hours 40 minutes.
assert.equal(stateAge(104 * 3600 + 40 * 60 + 5), '4d');
assert.equal(stateAge(-5), '0:00');
// The absolute date behind a relative time: date and time to the second in the person's zone, with the zone's abbreviation (fixed TZ, fixed instant).
const stamp = absoluteTime('2026-03-05T14:07:09Z');
assert.match(stamp, /2026/);
assert.match(stamp, /9:07:09/, `the local time to the second in America/New_York: ${stamp}`);
assert.match(stamp, /EST/, `the zone abbreviation: ${stamp}`);
assert.match(absoluteTime('2026-07-05T14:07:09Z'), /EDT/, 'daylight time gets its own abbreviation');
assert.equal(absoluteTime(''), '');
assert.equal(absoluteTime('not a time'), '');
assert.equal(absoluteTimes('a', '', undefined, 'b'), 'a · b');

// The person's settings: one fixed instant read in a fixed zone, in the Czech
// and the US format, with a 12/24-hour override winning over the locale. The
// settings persist between calls; the test puts them back at the end.
const at = '2026-03-05T14:07:09Z';
assert.equal(formatDateTime(''), '');
assert.equal(formatClock('not a time'), '');
assert.equal(formatDate(null), '');
assert.ok(detectedZone() === 'America/New_York', `the browser's zone is detected: ${detectedZone()}`);
applyTimeSettings({ zone: 'Europe/Prague', locale: 'cs-CZ', hour12: '' });
assert.deepEqual({ ...timeSettings() }, { zone: 'Europe/Prague', locale: 'cs-CZ', hour12: '' });
assert.match(formatDateTime(at), /2026/);
assert.match(formatDateTime(at), /15:07:09/, `Prague is an hour ahead of New York, in 24 hours by the Czech format: ${formatDateTime(at)}`);
assert.match(formatDate(at), /2026/);
assert.doesNotMatch(formatDate(at), /15:07/, `the date alone carries no time: ${formatDate(at)}`);
assert.match(formatClock(at), /15:07/, `the clock reads in the chosen zone, not the browser's: ${formatClock(at)}`);
applyTimeSettings({ zone: 'Europe/Prague', locale: 'en-US', hour12: '' });
assert.match(formatDateTime(at), /3:07:09\s*PM/, `the US format keeps its 12-hour clock: ${formatDateTime(at)}`);
applyTimeSettings({ zone: 'Europe/Prague', locale: 'en-US', hour12: '24' });
assert.match(formatDateTime(at), /15:07:09/, `the 24-hour override wins over the locale: ${formatDateTime(at)}`);
for (const locale of ['ca-ES-valencia', 'de-DE-u-nu-latn']) {
  applyTimeSettings({ zone: 'Europe/Prague', locale, hour12: '24' });
  assert.match(formatDateTime(at), /15:07:09/, `a variant or extension locale tag renders: ${locale}: ${formatDateTime(at)}`);
}
applyTimeSettings({ zone: '', locale: '', hour12: '24' });
assert.match(formatDateTime(at), /9:07:09/, `with no zone the browser's own zone is kept: ${formatDateTime(at)}`);
// The caller's own options hold when the setting does not name them: the agent card's keep-alive clock stays 24-hour by default.
assert.match(formatClock(at, { hour12: false }), /09:07/, `a caller's explicit hour choice holds when no setting overrides it: ${formatClock(at, { hour12: false })}`);
applyTimeSettings({ zone: '', locale: '', hour12: '' });
assert.match(formatDateTime(at), /9:07:09/, `empty settings fall back to the browser's zone and format: ${formatDateTime(at)}`);
assert.match(absoluteTime(at), /9:07:09/, `the tooltip reads the same way with empty settings: ${absoluteTime(at)}`);
// A stored value this browser's Intl rejects never breaks rendering: Local and an invalid positional locale tag both fall back.
applyTimeSettings({ zone: 'Local', locale: 'en-US-Latn', hour12: '24' });
assert.match(formatDateTime(at), /9:07:09/, `a rejected stored zone and locale fall back to the browser's: ${formatDateTime(at)}`);
assert.match(formatClock(at), /9:07/, `the clock still renders: ${formatClock(at)}`);
assert.match(formatDate(at), /2026/, `the date still renders: ${formatDate(at)}`);
assert.match(absoluteTime(at), /EST/, `the tooltip still renders: ${absoluteTime(at)}`);
// A date-only key is a calendar day: it reads the same in a zone west of the browser's (where a local midnight would fall the day before).
applyTimeSettings({ zone: 'America/Los_Angeles', locale: 'en-US', hour12: '' });
assert.equal(shortDate('2026-12-01'), 'Dec 1', `the date-only key moved to ${shortDate('2026-12-01')}`);
assert.equal(shortDate('2026-01-31'), 'Jan 31', `the date-only key moved to ${shortDate('2026-01-31')}`);
applyTimeSettings({ zone: '', locale: '', hour12: '' });
console.log('time test passed');
