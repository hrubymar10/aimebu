// The Usages -> Insights pure rules (web/js/pages/usages/insights-model.js), run in a vm.
'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const source = fs.readFileSync(path.join(__dirname, '..', 'web', 'js', 'pages', 'usages', 'insights-model.js'), 'utf8');
// The model imports percentText and time.js's formatDate (the one formatter's zone-named call, the quota chart's day
// keys); the vm loads the import-free percent-text.js and time.js first and drops the import lines.
const percentSource = fs.readFileSync(path.join(__dirname, '..', 'web', 'js', 'percent-text.js'), 'utf8');
const timeSource = fs.readFileSync(path.join(__dirname, '..', 'web', 'js', 'time.js'), 'utf8');
const context = vm.createContext({});
vm.runInContext(percentSource.replace(/^export /gm, '') + '\n' + timeSource.replace(/^export /gm, '') + '\n' + source.replace(/^import .*\n/gm, '').replace(/^export /gm, '') + '\nglobalThis.api = { RANGES, DEFAULT_RANGE, METRICS, DEFAULT_METRIC, metricKey, readMetric, saveMetric, METRIC_KEYS, METRIC_RULES, UNKNOWN, insightsPath, formatCount, formatTokens, formatValue, formatPercent, formatShare, normalizeInsights, isEmpty, chartSeries, dailyChart, hoursChart, dailyMetricChart, hoursMetricChart, metricColumns, metricFormat, switchesChart, quotaChart, NIGHT_HOURS, zoneDayProbe: value => { const at = value instanceof Date ? value : new Date(value); return at.toLocaleDateString; } };', context);
const plain = value => JSON.parse(JSON.stringify(value));
const m = Object.fromEntries(Object.entries(context.api).map(([name, value]) => [name, typeof value === 'function' ? (...args) => plain(value(...args)) : plain(value)]));

// The range choices and the request path: the browser zone rides as tz, an unknown range falls back to 30 days.
assert.deepEqual(m.RANGES.map(([key]) => key), ['7d', '30d', '90d']);
assert.equal(m.DEFAULT_RANGE, '30d');
assert.equal(m.insightsPath('7d', 'Europe/Prague'), '/api/usages/insights?range=7d&tz=Europe%2FPrague');
assert.equal(m.insightsPath('nonsense', ''), '/api/usages/insights?range=30d&tz=');

// A missing figure is unknown, a reported zero is zero.
assert.deepEqual([m.formatTokens(null), m.formatTokens(undefined), m.formatTokens(0), m.formatTokens(1234)], ['unknown', 'unknown', '0', '1,234']);
assert.deepEqual([m.formatCount(null), m.formatCount(0)], ['unknown', '0']);
assert.deepEqual([m.formatValue(null), m.formatValue(0), m.formatValue(1.5), m.formatValue(0.002)], ['unknown', '$0.00', '$1.50', '$0.0020']);
assert.deepEqual([m.formatValue(4638.66), m.formatValue(1234567.89)], ['$4,638.66', '$1,234,567.89'], 'a large value groups its thousands');
assert.deepEqual([m.formatPercent(null), m.formatPercent(42.04), m.formatPercent(99.96), m.formatPercent(100)], ['unknown', '42%', '99.9%', '100%']);
assert.deepEqual([m.formatShare(null), m.formatShare(0.5), m.formatShare(50)], ['unknown', '50.0%', '50.0%']);

// The API's documented shape (grace3, room note 84469): one row per day per model, lists never null.
const fixture = {
  range: '30d', tz: 'Europe/Prague', since: '2026-11-14T00:00:00Z', until: '2026-12-14T00:00:00Z',
  kpi: {
    cost: 123.45, tokens: 98765, tokens_cache_read: 40000, tokens_cache_write: 500, agent_seconds: 72000, cost_coverage: 'estimated', turns: 120, responses: 400,
    agents_at_once: { typical: 4, peak: 9, slot_minutes: 10, slots: 4320, active_slots: 55, leaders: { typical: 1, peak: 2 }, workers: { typical: 3, peak: 7 } },
    switches: { manual: null, automatic: 5, limit_stops: 1 },
    peak_weekly_quota: [{ tool: 'claude', account: 'a@example.test', percent: 87.5, observed: '2026-12-01T10:00:00Z' }],
    sessions: { worker: 12, reviewer: 2 }, partial: true, accounts_seen: 2, projects: 3,
  },
  daily_by_model: [
    { day: '2026-12-01', model: 'alpha', responses: 3, turns: 2, tokens: 150, tokens_in: 100, tokens_out: 50, tokens_cache_read: 300, tokens_cache_write: 20, cost: 1.2, agent_seconds: 1200 },
    { day: '2026-12-02', model: 'alpha', responses: 1, turns: 1, tokens: null, tokens_in: 40, tokens_out: 20, tokens_cache_read: 100, tokens_cache_write: null, cost: null, agent_seconds: null },
    { day: '2026-12-01', model: 'beta', responses: 1, turns: 1, tokens: 15, tokens_in: 10, tokens_out: 5, tokens_cache_read: 10, tokens_cache_write: null, cost: 0.5, agent_seconds: 60 },
  ],
  by_model: [
    { model: 'alpha', turns: 3, responses: 4, tokens: 150, tokens_in: 100, tokens_out: 50, tokens_cache_read: 300, tokens_cache_write: 20, cost: 2, cost_estimated: false, cache_read_share: 0.75, agent_seconds: 1260 },
    { model: 'beta', turns: 1, responses: 1, tokens: null, tokens_in: null, tokens_out: null, tokens_cache_read: null, tokens_cache_write: null, cost: 0.5, cost_estimated: true, cache_read_share: null, agent_seconds: null },
  ],
  time_of_day: {
    hours: [{ hour: 0, cost: 0.2, responses: 1, turns: 1, tokens: 20, agent_seconds: 60 }, { hour: 19, cost: 1.1, responses: 2, turns: 2, tokens: 100, agent_seconds: 300 }],
    weekends: { cost: 1, responses: 5, turns: 2, tokens: 30, agent_seconds: 120, share: 0.1 },
    weekday_evenings_nights: { cost: 5.5, responses: 20, turns: 4, tokens: 400, agent_seconds: 900, share: 0.55 },
    weekday_working: { cost: 3.5, responses: 10, turns: 3, tokens: 250, agent_seconds: 600, share: 0.35 },
  },
  switches_by_day: [
    { day: '2026-12-01', automatic: 2, manual: null, limit_stops: 0 },
    { day: '2026-12-02', automatic: null, manual: null, limit_stops: 1 },
  ],
  cost_by_account: [{ account: 'a@example.test', cost: 10 }],
  by_work: {
    by_project: [{ id: 'p1', label: 'proj', turns: 4, responses: 9, cost: 9 }],
    top_rooms: [{ id: 'r1', label: 'room', project_id: 'p1', turns: 2, responses: 4, cost: 4 }],
    by_role: [{ role: 'worker', responses: 6, sessions: 3, cost: 6, share: 0.6 }],
    sessions_by_role_harness: [{ role: 'leader', harness: 'codex', sessions: 2 }, { role: 'worker', harness: 'pi', sessions: 3 }, { role: 'worker', harness: 'codex', sessions: 4 }],
    table: [{ role: 'worker', harness: 'pi', sessions: 3, agents: 2, workers: null, cost: 6 }],
  },
  quota: {
    available: true, samples: 3,
    windows: [{ tool: 'claude', account: 'a@example.test', start: '2026-12-01T10:00:00Z', end: '2026-12-01T15:00:00Z', session_peak: 92, weekly_peak: 91.2, over_ninety_percent: true },
      { tool: 'claude', account: 'b@example.test', start: '2026-12-01T15:00:00Z', end: '2026-12-01T20:00:00Z', session_peak: null, weekly_peak: 40, over_ninety_percent: false }],
    weekly_peak: [{ tool: 'claude', account: 'a@example.test', percent: 91.2, observed: '2026-12-01T10:00:00Z' }],
    windows_at_or_above_90_percent: 1,
  },
  by_harness: {
    codex: [{ model: 'gpt', sessions: 1, tokens_in: 10, tokens_cache_read: 5, tokens_out: 2, cost: 0.4, accounts: null }],
    pi_opencode: [{ harness: 'pi', model: 'glm', provider: 'vendor', sessions: 2, responses: 4, tokens: null, share_turns_without_tokens: 0.25 }],
  },
  gaps: [{ key: 'turns_without_tokens', label: 'Turns without token counts', count: 3 }, { key: 'other', label: '', count: 1 }],
};

const model = m.normalizeInsights(fixture);
assert.equal(m.isEmpty(model), false);
assert.deepEqual(model.kpis, {
  cost: 123.45, tokens: 98765, cacheRead: 40000, cacheWrite: 500, agentSeconds: 72000, costCoverage: 'estimated', turns: 120, responses: 400, partial: true, accountsSeen: 2, projects: 3,
  agents: { typical: 4, peak: 9, slotMinutes: 10, slots: 4320, activeSlots: 55, leaders: { typical: 1, peak: 2 }, workers: { typical: 3, peak: 7 } },
  switches: { manual: null, automatic: 5, limitStops: 1 },
  peakWeeklyQuota: [{ tool: 'claude', account: 'a@example.test', percent: 87.5, observed: '2026-12-01T10:00:00Z' }],
  sessions: { worker: 12, reviewer: 2 },
}, 'the KPI tiles keep the figures the API sent');
assert.deepEqual(model.daily.days, ['2026-12-01', '2026-12-02'], 'the days come from the daily rows');
assert.deepEqual(model.daily.series.map(row => [row.model, row.values]), [['alpha', [1.2, 0]], ['beta', [0.5, 0]]], 'a missing chart cell is 0 so the stacked bar has no hole');
assert.equal(model.daily.table[1].input, null, 'a null token count stays null in the table');
assert.equal(model.daily.table[2], undefined);
assert.deepEqual(model.timeOfDay.hours[0], { cost: 0.2, tokens: 20, turns: 1, agent_seconds: 60 }, 'an hour keeps every metric it was sent');
assert.equal(model.timeOfDay.hours[19].tokens, 100);
assert.equal(model.timeOfDay.hours[5], null);
assert.deepEqual(model.timeOfDay.split, {
  weekend: { cost: 1, responses: 5, turns: 2, tokens: 30, agent_seconds: 120, share: 0.1 },
  evening: { cost: 5.5, responses: 20, turns: 4, tokens: 400, agent_seconds: 900, share: 0.55 },
  working: { cost: 3.5, responses: 10, turns: 3, tokens: 250, agent_seconds: 600, share: 0.35 },
});
assert.deepEqual(model.switches.days, ['2026-12-01', '2026-12-02']);
assert.deepEqual(model.switches.series.map(row => [row.name, row.values]), [['Automatic switch', [2, null]], ['Stop on limit', [0, 1]]], 'an all-null series (manual logins, hidden by design) is not drawn');
assert.deepEqual(model.byWork.chart.labels, ['codex', 'pi']);
assert.deepEqual(model.byWork.chart.series.map(row => [row.name, row.values]), [['worker', [4, 3]], ['leader', [2, 0]]], 'the sessions chart orders its roles by their session total, biggest first');
// A role without a session would only draw a hairline sliver in a late, pale colour, so the chart folds it out; the
// tables beside the chart keep every role.
const sparse = m.normalizeInsights({ by_work: { sessions_by_role_harness: [
  { role: 'worker', harness: 'pi', sessions: 1 },
  { role: 'reviewer', harness: 'pi', sessions: 9 },
  { role: 'idle', harness: 'pi', sessions: 0 },
] } });
assert.deepEqual(sparse.byWork.chart.series.map(row => [row.name, row.values]), [['reviewer', [9]], ['worker', [1]]], 'the sessions chart drops the roles without a session and orders the rest by size');
// A role whose whole total is a sliver of the biggest one's folds into one "Other" series: a hairline beside full
// bars reads as a rendering mistake; the tables keep its name and figures.
const slivered = m.normalizeInsights({ by_work: { sessions_by_role_harness: [
  { role: 'worker', harness: 'pi', sessions: 500 },
  { role: 'leader', harness: 'pi', sessions: 100 },
  { role: 'reviewer', harness: 'pi', sessions: 8 },
] } });
assert.deepEqual(slivered.byWork.chart.series.map(row => [row.name, row.values]), [['worker', [500]], ['leader', [100]], ['Other', [8]]], 'a sliver role folds into Other, and the main roles keep their order');
const evenRoles = m.normalizeInsights({ by_work: { sessions_by_role_harness: [
  { role: 'worker', harness: 'pi', sessions: 100 }, { role: 'reviewer', harness: 'pi', sessions: 90 },
  { role: 'leader', harness: 'pi', sessions: 80 }, { role: 'auditor', harness: 'pi', sessions: 70 },
  { role: 'observer', harness: 'pi', sessions: 60 }, { role: 'helper', harness: 'pi', sessions: 50 },
] } });
assert.deepEqual(evenRoles.byWork.chart.series.map(row => row.name), ['worker', 'reviewer', 'leader', 'auditor', 'observer', 'helper'], 'roles within a twentieth of the biggest are not folded');
assert.deepEqual(model.quota.windows.map(window => window.sessionPeak), [92, null], 'a window without a session peak is kept for the table but not charted');
assert.deepEqual(model.harnesses.piOpenCode.map(row => [row.harness, row.model, row.provider, row.tokens, row.shareWithoutTokens]), [['pi', 'glm', 'vendor', null, 0.25]]);
assert.equal(model.harnesses.codex[0].accounts, null, 'null accounts stay unknown, not 0');
assert.deepEqual(model.gaps, [{ key: 'turns_without_tokens', label: 'Turns without token counts', count: 3 }], 'a gap line without a label is dropped');

// An empty answer (or nothing at all) is the tab's empty state.
assert.equal(m.isEmpty(m.normalizeInsights(null)), true);
assert.equal(m.isEmpty(m.normalizeInsights({ kpi: { turns: 0, responses: 0, cost: 0 }, daily_by_model: [], by_model: [] })), true);
assert.equal(m.isEmpty(m.normalizeInsights({ kpi: { turns: 1, responses: 1, cost: null } })), false, 'activity with an unknown cost is not empty');
// first_record rides the whole document: it is the projects' earliest record, whatever range the read asks for, and
// empty when there is none.
assert.equal(m.normalizeInsights({ first_record: '2026-05-01T08:00:00.000000000Z' }).firstRecord, '2026-05-01T08:00:00.000000000Z');
assert.equal(m.normalizeInsights({}).firstRecord, '', 'a missing first_record stays empty');

// Charts: daily stacked bars, at most eight series (the top seven and Other), and null labels when there is nothing to draw.
const daily = m.dailyChart(model.daily);
assert.equal(daily.kind, 'stacked_bar');
assert.deepEqual(daily.labels, ['2026-12-01', '2026-12-02']);
assert.deepEqual(daily.series.map(row => row.name), ['alpha', 'beta']);
const many = { days: ['d1'], series: Array.from({ length: 10 }, (_, index) => ({ model: `m${index}`, values: [index + 1] })) };
const capped = m.dailyChart({ ...many, table: [] });
assert.equal(capped.series.length, 8);
assert.equal(capped.series[7].name, 'Other');
assert.equal(capped.series[7].values[0], 3 + 2 + 1, 'the three smallest models are summed into Other');
assert.equal(m.dailyChart({ days: [], series: [], table: [] }), null);
assert.equal(m.hoursChart({ hours: Array.from({ length: 24 }, () => null), split: {} }), null);
const hourly = m.hoursMetricChart(model.timeOfDay, 'cost');
assert.deepEqual([hourly.kind, hourly.labels[0], hourly.labels[23], hourly.series[0].values[19]], ['bar', '00', '23', 1.1]);
assert.equal(hourly.title, 'Cost by hour of day (Europe/Prague)', 'the hour chart names the zone its hours are counted in');
assert.equal(hourly.x_label, 'Hour (Europe/Prague, 24h)', 'the hour axis names the zone and the 24-hour clock');
assert.deepEqual(m.NIGHT_HOURS, [0, 1, 2, 3, 4, 5, 6, 19, 20, 21, 22, 23], '19:00-07:00 is the shaded half of the day');
const switching = m.switchesChart(model.switches);
assert.deepEqual([switching.kind, switching.series.length], ['stacked_bar', 2]);
assert.deepEqual(switching.labels.length, 31, 'the switches axis is the whole range, not only the days with events');
assert.deepEqual(switching.series.map(row => row.values.at(-1)), [null, null], 'a day without an event is an empty slot on the axis, never a 0');
// The range's edges need not line up with an event day: the axis starts at the range's first day whatever the events do.
const sparseSwitches = m.normalizeInsights({ since: '2026-11-30T00:00:00Z', until: '2026-12-03T00:00:00Z', switches_by_day: [{ day: '2026-12-02', automatic: 2, manual: null, limit_stops: 0 }] });
const sparseChart = m.switchesChart(sparseSwitches.switches);
assert.deepEqual(sparseChart.labels, ['2026-11-30', '2026-12-01', '2026-12-02', '2026-12-03'], 'the switches axis starts at the range, even when no event names its first day');
assert.deepEqual(sparseChart.series.map(row => row.values), [[null, null, 2, null], [null, null, 0, null]], 'the event day keeps its figures — a reported zero included — and the days without one stay empty slots');
assert.match(sparseChart.title, /, peak /, 'the peak day is named in the title');
assert.deepEqual(m.switchesChart({ days: [], series: [], since: '', until: '' }), null, 'no events and no range draw no switches chart');
const quota = m.quotaChart(model.quota, { tz: 'Europe/Prague', since: '2026-12-01T00:00:00Z', until: '2026-12-02T00:00:00Z' });
assert.deepEqual([quota.kind, quota.labels, quota.series.map(row => [row.name, row.values]), quota.unit],
  ['bar', ['2026-12-01', '2026-12-02'], [['a@example.test', [92, null]]], '%'], 'the quota chart is one series per account over the whole range, every day of it on the axis');
assert.equal(m.quotaChart({ windows: [{ sessionPeak: null }] }), null, 'no window has a peak to draw');
assert.deepEqual(m.quotaChart({ windows: [{ tool: 'claude', account: 'a@example.test', start: '2026-12-01T10:00:00Z', sessionPeak: 92 }] },
  { tz: 'Europe/Prague', since: '2026-12-02T00:00:00Z', until: '2026-12-05T00:00:00Z' }).labels,
  ['2026-12-02', '2026-12-03', '2026-12-04', '2026-12-05'], 'the axis is the range, not the days a window read');
// The day keys are the person's zone, not UTC's: an instant near midnight moves a day, and the key stays YYYY-MM-DD
// whatever the browser's locale names it (two locales here, and the key is read from the formatted numbers, not
// their order).
const midnight = m.quotaChart({ windows: [{ tool: 'claude', account: 'a@example.test', start: '2026-12-01T23:30:00Z', sessionPeak: 90 }] },
  { tz: 'Europe/Prague', since: '2026-12-01T00:00:00Z', until: '2026-12-02T00:00:00Z' });
assert.deepEqual(midnight.series[0].values, [null, 90], '23:30Z is December 2 in Prague: the key is the zone\'s calendar day, not the UTC one');
const otherLocales = new Set();
for (const locale of ['de-DE', 'ko', 'th']) {
  const at = new Date('2026-12-01T23:30:00Z');
  const year = at.toLocaleDateString(locale, { timeZone: 'Europe/Prague', year: 'numeric', calendar: 'gregory', numberingSystem: 'latn' });
  const month = at.toLocaleDateString(locale, { timeZone: 'Europe/Prague', month: '2-digit', calendar: 'gregory', numberingSystem: 'latn' });
  const day = at.toLocaleDateString(locale, { timeZone: 'Europe/Prague', day: '2-digit', calendar: 'gregory', numberingSystem: 'latn' });
  const pick = text => (text.match(/\d+/) || [''])[0];
  otherLocales.add(`${pick(year)}-${pick(month).padStart(2, '0')}-${pick(day).padStart(2, '0')}`);
}
assert.deepEqual([...otherLocales], ['2026-12-02'], 'the key reads the same numbers out of every locale the formatter names');
// More windows than the old first-60 cut: the chart covers every day, one series per account, with a gap left null.
const long = { windows: [] };
for (let day = 0; day < 70; day++) {
  const start = new Date(Date.UTC(2026, 11, 1 + day)).toISOString();
  long.windows.push({ tool: 'claude', account: 'a@example.test', start, sessionPeak: 10 + day + 1 });
  if (day % 2 === 1) long.windows.push({ tool: 'claude', account: 'b@example.test', start: start.replace('T00:00:00Z', 'T05:00:00Z'), sessionPeak: 20 });
}
const spread = m.quotaChart(long, { tz: 'UTC', since: '2026-12-01T00:00:00Z', until: '2027-02-08T00:00:00Z' });
assert.equal(spread.labels.length, 70, 'the chart covers the whole range, not the first 60 windows');
assert.equal(spread.series.length, 2, 'one series per account');
assert.deepEqual(spread.series.map(row => row.name), ['a@example.test', 'b@example.test']);
assert.equal(spread.series[0].values[69], 80, 'the last day is drawn');
assert.equal(spread.series[1].values[0], null, 'a day without a reading is a hole, never 0');
assert.equal(spread.series[0].values.filter(value => value !== null).length, 70, 'every day of the single-account series is drawn');
assert.deepEqual(spread.series[1].values.filter(value => value !== null).length, 35, 'the even days carry the second account');
// Over the answer validator's caps the chart says what it cut instead of silently dropping windows: many windows over many
// days and several accounts, so days × accounts passes the 200-label cap.
const huge = { windows: Array.from({ length: 300 }, (_, index) => ({ tool: 'claude', account: `acct-${index % 9}`, start: new Date(Date.UTC(2026, 11, 1 + Math.floor(index / 9))).toISOString(), sessionPeak: index })) };
const quotaCapped = m.quotaChart(huge);
assert.ok(quotaCapped.labels.length * quotaCapped.series.length <= 200, 'the chart stays under the validator caps');
const quotaCapped2 = m.quotaChart(huge, { tz: 'UTC', since: '2026-12-01T00:00:00Z', until: '2027-01-03T00:00:00Z' });
assert.match(quotaCapped2.title, /last \d+ of \d+ days/, 'a cut is named, and the latest days are the ones kept');

// The metric switch: the choice keys per person like the theme does, and every chart and table reads the active metric.
assert.deepEqual(m.METRICS, [['cost', 'Cost'], ['tokens', 'Tokens'], ['turns', 'Turns'], ['agent_time', 'Agent time']]);
assert.equal(m.DEFAULT_METRIC, 'tokens', 'Tokens is the default metric');
assert.equal(m.metricKey('u1'), 'aimebu2.ui.insights_metric.u1');
const tokensChart = m.dailyMetricChart(model.daily, 'tokens');
assert.deepEqual([tokensChart.title, tokensChart.y_label, tokensChart.series.map(row => row.values)],
  ['Daily tokens by model', 'Tokens', [[150, 0], [15, 0]]], 'the tokens chart pivots the same cells the cost chart does');
assert.deepEqual(m.dailyMetricChart(model.daily, 'cost').series.map(row => row.values), [[1.2, 0], [0.5, 0]], 'the cost chart keeps the figures the old chart drew');
assert.deepEqual(m.dailyMetricChart(model.daily, 'turns').series.map(row => row.values), [[2, 1], [1, 0]], 'a null metric on a reported day draws 0 in the chart');
const agentChart = m.dailyMetricChart(model.daily, 'agent_time');
assert.deepEqual([agentChart.y_label, agentChart.unit, agentChart.series.map(row => row.values)],
  ['Agent time (s)', 's', [[1200, 0], [60, 0]]], 'agent time pivots the summed turn seconds');
assert.equal(m.dailyMetricChart({ days: [], series: [], table: [] }, 'tokens'), null);
const hourlyTokens = m.hoursMetricChart(model.timeOfDay, 'tokens');
assert.deepEqual([hourlyTokens.title, hourlyTokens.series[0].values[19]], ['Tokens by hour of day (Europe/Prague)', 100]);
assert.equal(m.hoursMetricChart({ hours: Array.from({ length: 24 }, () => null), split: {} }, 'tokens'), null);
const metricRule = m.metricColumns('tokens');
assert.equal(metricRule.y_label, 'Tokens');
assert.equal(m.metricFormat('tokens', 1234), '1,234');
assert.equal(m.metricFormat('agent_time', 1259.6), '1,260s');
assert.equal(m.metricColumns('nonsense').y_label, m.metricColumns('tokens').y_label, 'an unknown metric falls back to the default');
assert.deepEqual(m.normalizeInsights({}).kpis.tokens, null, 'a missing token figure normalizes to null, never 0');

// Missing sections normalize to empty ones instead of throwing.
const blank = m.normalizeInsights({});
assert.deepEqual([blank.daily.days, blank.switches.accounts, blank.byWork.projects, blank.quota.windows, blank.harnesses.codex], [[], [], [], [], []]);
assert.equal(blank.quota.available, false, 'quota is hidden unless the API says it is available');
assert.equal(blank.gaps.length, 0);
assert.deepEqual(
  [m.formatShare(0.0004), m.formatShare(0.00099), m.formatShare(0), m.formatShare(0.001), m.formatShare(0.5), m.formatShare(null)],
  ['<0.1%', '<0.1%', '0.0%', '0.1%', '50.0%', 'unknown'],
  'a tiny positive share reads <0.1%, while zero stays 0.0%');
assert.equal(m.normalizeInsights({ by_harness: { codex: [{ model: 'gpt', responses: 5 }] } }).harnesses.codex[0].responses, 5, 'codex rows keep their responses count');
assert.equal(m.normalizeInsights({ kpi: { accounts_seen: null } }).kpis.accountsSeen, null, 'a null accounts_seen stays unknown, never 0');
console.log('test-usages-insights-model: ok');

// The model hands the quota section the tab's zone and range, so the view buckets windows in that zone over the whole range's axis.
{
  const zoned = m.normalizeInsights({ tz: 'Europe/Prague', since: '2026-12-01T00:00:00Z', until: '2026-12-04T00:00:00Z', quota: { available: true, windows: [] } });
  assert.deepEqual([zoned.quota.tz, zoned.quota.since, zoned.quota.until], ['Europe/Prague', '2026-12-01T00:00:00Z', '2026-12-04T00:00:00Z'], 'the quota section carries the tab zone and range');
}
