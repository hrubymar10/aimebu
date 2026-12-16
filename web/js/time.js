// The person's date and time settings, applied by every formatter here. The account page stores them per person on the
// server (they follow the person across browsers), calls applyTimeSettings when they load and when they change, and every
// absolute date and time in the app renders through this module's helpers, so a change takes effect on the views' next
// render with no reload. An empty field means the browser's own zone, locale or hour choice.
let timePrefs = { zone: '', locale: '', hour12: '' };

// The browser's IANA zone, as the settings form's "Browser" default names it and as the app reports it for the agents.
export function detectedZone() {
  try { return Intl.DateTimeFormat().resolvedOptions().timeZone || ''; } catch { return ''; }
}

export function applyTimeSettings(next = {}) {
  timePrefs = { zone: next.zone || '', locale: next.locale || '', hour12: next.hour12 || '' };
}

export function timeSettings() {
  return { ...timePrefs };
}

// Options for one formatting call: the caller's own options first, then the person's zone and 12/24 choice over them
// where set. The locale travels separately, as toLocaleString's first argument.
function optionsFor(extra = {}) {
  const options = { ...extra };
  // A caller that names its own zone keeps it (a date-only calendar day is read in UTC, see shortDate); the person's zone applies otherwise.
  if (timePrefs.zone && options.timeZone === undefined) options.timeZone = timePrefs.zone;
  if (timePrefs.hour12 === '12' || timePrefs.hour12 === '24') options.hour12 = timePrefs.hour12 === '12';
  return { locale: timePrefs.locale || undefined, options };
}

const asDate = value => (value instanceof Date ? value : new Date(value));

// A stored setting from an older save or the raw API may be one this browser's Intl rejects (Local, an unusual locale
// tag): fall back to the browser's own locale and zone instead of throwing on every render.
function formatWith(call, locale, options) {
  try { return call(locale, options); }
  catch (error) {
    if (!(error instanceof RangeError)) throw error;
    const rest = { ...options };
    try { return call(undefined, rest); }
    catch (retry) {
      if (!(retry instanceof RangeError)) throw retry;
      delete rest.timeZone;
      delete rest.hour12;
      return call(undefined, rest);
    }
  }
}

// The absolute date and time ("13. 12. 2026, 23:51:14" in cs-CZ): the shared formatter every absolute render goes through.
export function formatDateTime(value, extra = {}) {
  const at = asDate(value);
  if (!value || Number.isNaN(at.getTime())) return '';
  const { locale, options } = optionsFor(extra);
  return formatWith((loc, opts) => at.toLocaleString(loc, opts), locale, options);
}

// The clock time ("23:51" or "11:51 PM" by the setting).
export function formatClock(value, extra = {}) {
  const at = asDate(value);
  if (!value || Number.isNaN(at.getTime())) return '';
  const { locale, options } = optionsFor({ hour: 'numeric', minute: '2-digit', ...extra });
  return formatWith((loc, opts) => at.toLocaleTimeString(loc, opts), locale, options);
}

// The date without a time ("13. 12. 2026" in cs-CZ).
export function formatDate(value, extra = {}) {
  const at = asDate(value);
  if (!value || Number.isNaN(at.getTime())) return '';
  const { locale, options } = optionsFor(extra);
  return formatWith((loc, opts) => at.toLocaleDateString(loc, opts), locale, options);
}

// Relative timestamps, ported from v1 relativeTime: seconds/minutes/hours/days,
// then a locale date once a message is older than 30 days.
export function relativeTime(isoString) {
  if (!isoString) return 'never';
  const then = new Date(isoString).getTime();
  const diff = Date.now() - then;
  if (diff < 0) return 'just now';
  const seconds = Math.floor(diff / 1000);
  if (seconds < 5) return 'just now';
  if (seconds < 60) return `${seconds}s ago`;
  const minutes = Math.floor(seconds / 60);
  if (minutes < 60) return `${minutes}m ago`;
  const hours = Math.floor(minutes / 60);
  if (hours < 24) return `${hours}h ago`;
  const days = Math.floor(hours / 24);
  if (days < 30) return `${days}d ago`;
  return formatDate(isoString);
}

// How long an agent has been in its state, kept short enough for the card: M:SS under an hour ("0:44", "59:59"), whole
// hours under a day ("3h"), then whole days ("4d"). v1 ran the clock on as H:MM:SS, which at 100+ hours overflowed the card.
export function stateAge(seconds) {
  const total = Math.max(0, Math.floor(seconds));
  if (total < 3600) return `${Math.floor(total / 60)}:${String(total % 60).padStart(2, '0')}`;
  if (total < 86400) return `${Math.floor(total / 3600)}h`;
  return `${Math.floor(total / 86400)}d`;
}

// The clock time a moment falls at ("18:05"), for a deadline shown on a card; empty for no or an invalid time.
export function clockTime(value) {
  return formatClock(value);
}

// The absolute date and time a relative time stands for, in the person's own zone and format: date and time to the second, with the zone
// abbreviation. Empty for no or an invalid time. This is the one place that formats it; the tooltip (time-tip.js) shows what it returns.
export function absoluteTime(value) {
  return formatDateTime(value, { year: 'numeric', month: 'short', day: 'numeric', hour: 'numeric', minute: '2-digit', second: '2-digit', timeZoneName: 'short' });
}

// A tooltip for several times at once ("Last agent event: …"): the lines joined, the empty ones left out.
export const absoluteTimes = (...lines) => lines.filter(Boolean).join(' · ');

// The day a date-only key falls on ("Dec 3"), read in the person's own zone: a key without a time (2026-12-03) is a
// calendar day and is not shifted by the zone, but it is still the one formatter the pages use. Empty for no or invalid value.
export function shortDate(value) {
  if (!value) return '';
  const dateOnly = typeof value === 'string' && /^\d{4}-\d{2}-\d{2}$/.test(value);
  if (dateOnly) {
    // The calendar day is the same in every zone, so it is formatted in UTC; a local-midnight Date would move a zone west of the browser back a day.
    const day = new Date(Date.UTC(Number(value.slice(0, 4)), Number(value.slice(5, 7)) - 1, Number(value.slice(8, 10))));
    if (Number.isNaN(day.getTime())) return '';
    return formatDate(day, { month: 'short', day: 'numeric', timeZone: 'UTC' });
  }
  const at = value instanceof Date ? value : new Date(value);
  if (Number.isNaN(at.getTime())) return '';
  return formatDate(at, { month: 'short', day: 'numeric' });
}

// Fill a <time> element: relative text, absolute date as tooltip (data-time-tip, shown by time-tip.js), ISO kept for refresh.
export function stampTime(node, isoString) {
  node.dateTime = isoString;
  node.dataset.relative = '1';
  node.dataset.timeTip = absoluteTime(isoString);
  node.textContent = relativeTime(isoString);
  return node;
}

export function refreshRelativeTimes(root) {
  for (const node of root.querySelectorAll('time[data-relative]')) node.textContent = relativeTime(node.dateTime);
}
