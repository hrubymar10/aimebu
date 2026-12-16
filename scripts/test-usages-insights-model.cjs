// The Usages -> Insights pure rules (web/js/pages/usages/insights-model.js), run in a vm.
'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const source = fs.readFileSync(path.join(__dirname, '..', 'web', 'js', 'pages', 'usages', 'insights-model.js'), 'utf8');
// The model imports percentText; the vm loads the import-free percent-text.js first and drops the import line.
const percentSource = fs.readFileSync(path.join(__dirname, '..', 'web', 'js', 'percent-text.js'), 'utf8');
const context = vm.createContext({});
vm.runInContext(percentSource.replace(/^export /gm, '') + '\n' + source.replace(/^import .*\n/m, '').replace(/^export /gm, '') + '\nglobalThis.api = { RANGES, DEFAULT_RANGE, UNKNOWN, insightsPath, formatCount, formatTokens, formatValue, formatPercent, formatShare, normalizeInsights, isEmpty, chartSeries, dailyChart, hoursChart, switchesChart, quotaChart, NIGHT_HOURS };', context);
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
assert.deepEqual([m.formatPercent(null), m.formatPercent(42.04), m.formatPercent(99.96), m.formatPercent(100)], ['unknown', '42%', '99.9%', '100%']);
assert.deepEqual([m.formatShare(null), m.formatShare(0.5), m.formatShare(50)], ['unknown', '50.0%', '50.0%']);

// The API's documented shape (grace3, room note 84469): one row per day per model, lists never null.
const fixture = {
  range: '30d', tz: 'Europe/Prague', since: '2026-11-14T00:00:00Z', until: '2026-12-14T00:00:00Z',
  kpi: {
    cost: 123.45, cost_coverage: 'estimated', turns: 120, responses: 400,
    agents_at_once: { typical: 4, peak: 9, slot_minutes: 10, slots: 4320, active_slots: 55, leaders: { typical: 1, peak: 2 }, workers: { typical: 3, peak: 7 } },
    switches: { manual: null, automatic: 5, limit_stops: 1 },
    peak_weekly_quota: [{ tool: 'claude', account: 'a@example.test', percent: 87.5, observed: '2026-12-01T10:00:00Z' }],
    sessions: { worker: 12, reviewer: 2 }, partial: true, accounts_seen: 2, projects: 3,
  },
  daily_by_model: [
    { day: '2026-12-01', model: 'alpha', responses: 3, tokens_in: 100, tokens_out: 50, tokens_cache_read: 300, tokens_cache_write: 20, cost: 1.2 },
    { day: '2026-12-02', model: 'alpha', responses: 1, tokens_in: 40, tokens_out: 20, tokens_cache_read: 100, tokens_cache_write: null, cost: null },
    { day: '2026-12-01', model: 'beta', responses: 1, tokens_in: 10, tokens_out: 5, tokens_cache_read: 10, tokens_cache_write: null, cost: 0.5 },
  ],
  by_model: [
    { model: 'alpha', turns: 3, responses: 4, tokens_in: 100, tokens_out: 50, tokens_cache_read: 300, tokens_cache_write: 20, cost: 2, cost_estimated: false, cache_read_share: 0.75 },
    { model: 'beta', turns: 1, responses: 1, tokens_in: null, tokens_out: null, tokens_cache_read: null, tokens_cache_write: null, cost: 0.5, cost_estimated: true, cache_read_share: null },
  ],
  time_of_day: {
    hours: [{ hour: 0, cost: 0.2, responses: 1 }, { hour: 19, cost: 1.1, responses: 2 }],
    weekends: { cost: 1, responses: 5, share: 0.1 },
    weekday_evenings_nights: { cost: 5.5, responses: 20, share: 0.55 },
    weekday_working: { cost: 3.5, responses: 10, share: 0.35 },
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
  cost: 123.45, costCoverage: 'estimated', turns: 120, responses: 400, partial: true, accountsSeen: 2, projects: 3,
  agents: { typical: 4, peak: 9, slotMinutes: 10, slots: 4320, activeSlots: 55, leaders: { typical: 1, peak: 2 }, workers: { typical: 3, peak: 7 } },
  switches: { manual: null, automatic: 5, limitStops: 1 },
  peakWeeklyQuota: [{ tool: 'claude', account: 'a@example.test', percent: 87.5, observed: '2026-12-01T10:00:00Z' }],
  sessions: { worker: 12, reviewer: 2 },
}, 'the KPI tiles keep the figures the API sent');
assert.deepEqual(model.daily.days, ['2026-12-01', '2026-12-02'], 'the days come from the daily rows');
assert.deepEqual(model.daily.series.map(row => [row.model, row.values]), [['alpha', [1.2, 0]], ['beta', [0.5, 0]]], 'a missing chart cell is 0 so the stacked bar has no hole');
assert.equal(model.daily.table[1].input, null, 'a null token count stays null in the table');
assert.equal(model.daily.table[2], undefined);
assert.deepEqual([model.timeOfDay.hours[0], model.timeOfDay.hours[19], model.timeOfDay.hours[5]], [0.2, 1.1, null]);
assert.deepEqual(model.timeOfDay.split, {
  weekend: { cost: 1, responses: 5, share: 0.1 },
  evening: { cost: 5.5, responses: 20, share: 0.55 },
  working: { cost: 3.5, responses: 10, share: 0.35 },
});
assert.deepEqual(model.switches.days, ['2026-12-01', '2026-12-02']);
assert.deepEqual(model.switches.series.map(row => [row.name, row.values]), [['Automatic switch', [2, null]], ['Stop on limit', [0, 1]]], 'an all-null series (manual logins, hidden by design) is not drawn');
assert.deepEqual(model.byWork.chart.labels, ['codex', 'pi']);
assert.deepEqual(model.byWork.chart.series.map(row => [row.name, row.values]), [['leader', [2, 0]], ['worker', [4, 3]]]);
assert.deepEqual(model.quota.windows.map(window => window.sessionPeak), [92, null], 'a window without a session peak is kept for the table but not charted');
assert.deepEqual(model.harnesses.piOpenCode.map(row => [row.harness, row.model, row.provider, row.tokens, row.shareWithoutTokens]), [['pi', 'glm', 'vendor', null, 0.25]]);
assert.equal(model.harnesses.codex[0].accounts, null, 'null accounts stay unknown, not 0');
assert.deepEqual(model.gaps, [{ key: 'turns_without_tokens', label: 'Turns without token counts', count: 3 }], 'a gap line without a label is dropped');

// An empty answer (or nothing at all) is the tab's empty state.
assert.equal(m.isEmpty(m.normalizeInsights(null)), true);
assert.equal(m.isEmpty(m.normalizeInsights({ kpi: { turns: 0, responses: 0, cost: 0 }, daily_by_model: [], by_model: [] })), true);
assert.equal(m.isEmpty(m.normalizeInsights({ kpi: { turns: 1, responses: 1, cost: null } })), false, 'activity with an unknown cost is not empty');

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
const hourly = m.hoursChart(model.timeOfDay);
assert.deepEqual([hourly.kind, hourly.labels[0], hourly.labels[23], hourly.series[0].values[19]], ['bar', '00', '23', 1.1]);
assert.deepEqual(m.NIGHT_HOURS, [0, 1, 2, 3, 4, 5, 6, 19, 20, 21, 22, 23], '19:00-07:00 is the shaded half of the day');
const switching = m.switchesChart(model.switches);
assert.deepEqual([switching.kind, switching.series.length], ['stacked_bar', 2]);
const quota = m.quotaChart(model.quota);
assert.deepEqual([quota.kind, quota.labels, quota.series.map(row => [row.name, row.values]), quota.unit],
  ['bar', ['2026-12-01'], [['a@example.test', [92]]], '%'], 'the quota chart is one series per account over the whole range');
assert.equal(m.quotaChart({ windows: [{ sessionPeak: null }] }), null, 'no window has a peak to draw');
// More windows than the old first-60 cut: the chart covers every day, one series per account, with a gap left null.
const long = { windows: [] };
for (let day = 1; day <= 70; day++) {
  long.windows.push({ tool: 'claude', account: 'a@example.test', start: `2026-12-${String(day).padStart(2, '0')}T00:00:00Z`, sessionPeak: 10 + day });
  if (day % 2 === 0) long.windows.push({ tool: 'claude', account: 'b@example.test', start: `2026-12-${String(day).padStart(2, '0')}T05:00:00Z`, sessionPeak: 20 });
}
const spread = m.quotaChart(long);
assert.equal(spread.labels.length, 70, 'the chart covers the whole range, not the first 60 windows');
assert.equal(spread.series.length, 2, 'one series per account');
assert.deepEqual(spread.series.map(row => row.name), ['a@example.test', 'b@example.test']);
assert.equal(spread.series[0].values[69], 80, 'the last day is drawn');
assert.equal(spread.series[1].values[0], null, 'a day without a reading is a hole, never 0');
assert.equal(spread.series[0].values.filter(value => value !== null).length, 70, 'every day of the single-account series is drawn');
// Over the answer validator's caps the chart says what it cut instead of silently dropping windows: many windows over many
// days and several accounts, so days × accounts passes the 200-label cap.
const huge = { windows: Array.from({ length: 300 }, (_, index) => ({ tool: 'claude', account: `acct-${index % 9}`, start: `2026-12-${String(1 + Math.floor(index / 9)).padStart(2, '0')}T00:00:00Z`, sessionPeak: index })) };
const quotaCapped = m.quotaChart(huge);
assert.ok(quotaCapped.labels.length * quotaCapped.series.length <= 200, 'the chart stays under the validator caps');
assert.match(quotaCapped.title, /first \d+ of \d+ days/, 'a cut is named, never silent');

// Missing sections normalize to empty ones instead of throwing.
const blank = m.normalizeInsights({});
assert.deepEqual([blank.daily.days, blank.switches.accounts, blank.byWork.projects, blank.quota.windows, blank.harnesses.codex], [[], [], [], [], []]);
assert.equal(blank.quota.available, false, 'quota is hidden unless the API says it is available');
assert.equal(blank.gaps.length, 0);
console.log('test-usages-insights-model: ok');
