// Usages -> Insights: the pure rules behind the tab, run in a vm by scripts/test-usages-insights-model.cjs.
// No DOM, no network. Every figure the server did not report stays null here and is drawn as "unknown", never as 0;
// zero is a figure the server reported and is kept apart from a missing one. Costs on the charts use 0 for an
// absent day segment, because a stacked bar cannot leave a hole; the tables show the same field as unknown.

import { percentText } from '../../percent-text.js';
import { formatDate } from '../../time.js';

export const RANGES = [['7d', 'Last 7 days'], ['30d', 'Last 30 days'], ['90d', 'Last 90 days']];
export const DEFAULT_RANGE = '30d';
export const UNKNOWN = 'unknown';

// The metric switch: cost, tokens (input plus output, with the cached reads beside it), turns and agent time
// (the summed turn duration). Every per-series figure the answer carries is drawn under the active one, and the
// choice is remembered per person in the browser like the theme is.
export const METRICS = [['cost', 'Cost'], ['tokens', 'Tokens'], ['turns', 'Turns'], ['agent_time', 'Agent time']];
export const DEFAULT_METRIC = 'tokens';
export const METRIC_KEYS = new Set(METRICS.map(([key]) => key));
export const metricKey = userID => `aimebu2.ui.insights_metric.${userID || 'anon'}`;
export const readMetric = userID => {
  try { const stored = localStorage.getItem(metricKey(userID)); return METRIC_KEYS.has(stored) ? stored : DEFAULT_METRIC; } catch { return DEFAULT_METRIC; }
};
export const saveMetric = (userID, metric) => {
  if (!METRIC_KEYS.has(metric)) return;
  try { localStorage.setItem(metricKey(userID), metric); } catch { /* storage is off: the choice stands for this visit */ }
};

// How each metric reads: the label, the chart unit, the value of a record and the formatter the tables use.
export const METRIC_RULES = {
  cost: { unit: '$', y_label: 'Cost', pick: source => num(source.cost), format: formatValue },
  tokens: { unit: '', y_label: 'Tokens', pick: source => num(source.tokens), format: formatTokens },
  turns: { unit: '', y_label: 'Turns', pick: source => num(source.turns), format: formatCount },
  agent_time: { unit: 's', y_label: 'Agent time (s)', pick: source => num(source.agent_seconds), format: seconds },
};

const object = value => value !== null && typeof value === 'object' && !Array.isArray(value);
// The same test, answering the value (or an empty record): the tables read a field of a row that may be missing.
const record = value => object(value) ? value : {};
const list = value => Array.isArray(value) ? value : [];
const num = value => typeof value === 'number' && Number.isFinite(value) ? value : null;
const text = (value, fallback) => typeof value === 'string' && value.trim() ? value.trim() : fallback;
const sum = values => values.reduce((total, value) => total + (Number.isFinite(value) ? value : 0), 0);
const unique = values => values.filter((value, index) => value && values.indexOf(value) === index);

export function insightsPath(range, tz) {
  const chosen = RANGES.some(([key]) => key === range) ? range : DEFAULT_RANGE;
  const zone = typeof tz === 'string' ? tz.trim() : '';
  return `/api/usages/insights?range=${encodeURIComponent(chosen)}&tz=${encodeURIComponent(zone)}`;
}

export function formatCount(value) {
  return Number.isFinite(value) && value >= 0 ? new Intl.NumberFormat('en-US').format(Math.round(value)) : UNKNOWN;
}

export function formatTokens(value) {
  return Number.isFinite(value) && value >= 0 ? new Intl.NumberFormat('en-US').format(value) : UNKNOWN;
}

export function formatValue(value) {
  if (!Number.isFinite(value) || value < 0) return UNKNOWN;
  // Thousands separators like every other whole figure (formatTokens), so $4,638.66 does not read as a jumble;
  // a fraction of a cent keeps its four decimals and stays ungrouped.
  if (value > 0 && value < 0.01) return `$${value.toFixed(4)}`;
  return `$${new Intl.NumberFormat('en-US', { minimumFractionDigits: 2, maximumFractionDigits: 2 }).format(value)}`;
}

// The same rule as every other usage percentage (percent-text.js): a whole value shows no decimal, and a value under
// 100 never reads 100%, because 100% means the limit is reached.
export function formatPercent(value) {
  return Number.isFinite(value) ? percentText(value) : UNKNOWN;
}

// A share is reported as a fraction (0..1); a value already written as a percentage (above 1) is left as it is.
// Agent seconds as a compact whole-seconds count (an hour reads 3600s).
function seconds(value) {
  return Number.isFinite(value) && value >= 0 ? `${new Intl.NumberFormat('en-US').format(Math.round(value))}s` : UNKNOWN;
}

export function formatShare(value) {
  if (!Number.isFinite(value)) return UNKNOWN;
  const percent = value <= 1 ? value * 100 : value;
  if (percent > 0 && percent < 0.1) return '<0.1%';
  return `${percent.toFixed(1)}%`;
}

// The API lists one row per day per model. The chart needs the days as labels and one series per model, so pivot the
// list here; the table beside it keeps the server's by_model rows. A missing day/model cell is 0 for the chart only.
function daily(rows) {
  const days = [];
  const models = [];
  const cells = new Map();
  const cell = (model, day) => {
    const key = `${model}\u0000${day}`;
    let value = cells.get(key);
    if (!value) { value = {}; cells.set(key, value); }
    return value;
  };
  for (const row of list(rows)) {
    const source = record(row);
    const day = text(source.day, '');
    const model = text(source.model, 'Unknown model');
    if (!day) continue;
    if (!days.includes(day)) days.push(day);
    if (!models.includes(model)) models.push(model);
    cell(model, day).cost = num(source.cost);
    cell(model, day).tokens = num(source.tokens);
    cell(model, day).turns = num(source.turns);
    cell(model, day).agent_seconds = num(source.agent_seconds);
  }
  const series = models.map(model => ({
    model,
    values: days.map(day => num(cells.get(`${model}\u0000${day}`)?.cost) ?? 0),
    cells: days.map(day => cells.get(`${model}\u0000${day}`) || {}),
  }));
  return { days, series };
}

function modelTable(rows) {
  return list(rows).map(row => {
    const source = record(row);
    return {
      model: text(source.model, 'Unknown model'),
      turns: num(source.turns),
      responses: num(source.responses),
      tokens: num(source.tokens),
      input: num(source.tokens_in),
      cacheWrite: num(source.tokens_cache_write),
      cacheRead: num(source.tokens_cache_read),
      output: num(source.tokens_out),
      value: num(source.cost),
      agent_seconds: num(source.agent_seconds),
      cacheReadShare: num(source.cache_read_share),
    };
  });
}

function hours(raw) {
  const source = record(raw);
  const metrics = source => ({
    cost: num(source.cost), tokens: num(source.tokens), turns: num(source.turns), agent_seconds: num(source.agent_seconds),
  });
  const values = Array.from({ length: 24 }, () => null);
  for (const entry of list(source.hours)) {
    const hour = Number(record(entry).hour);
    if (Number.isInteger(hour) && hour >= 0 && hour < 24) values[hour] = metrics(record(entry));
  }
  const period = key => {
    const part = record(source[key]);
    return { ...metrics(part), responses: num(part.responses), share: num(part.share) };
  };
  return {
    hours: values,
    split: { weekend: period('weekends'), evening: period('weekday_evenings_nights'), working: period('weekday_working') },
  };
}

function switches(raw) {
  const rows = list(raw);
  const days = rows.map(row => text(record(row).day, '')).filter(Boolean);
  const column = (key, name) => ({
    name,
    values: rows.map(row => num(record(row)[key])),
  });
  const allNull = values => values.every(value => value === null);
  const candidates = [column('manual', 'Manual login'), column('automatic', 'Automatic switch'), column('limit_stops', 'Stop on limit')];
  return { days, series: candidates.filter(row => row.values.length && !allNull(row.values)) };
}

// Every calendar day from `from` to `to` (Y-M-D day keys in the tab's zone), earliest to latest, falling back to the
// sorted days the rows themselves name when the range is missing or wider than a chart can carry. Shared by the
// switches and the quota chart, which must draw the same axis the range names.
function rangeDays(from, to, fallback) {
  if (!/^\d{4}-\d{2}-\d{2}$/.test(from || '') || !/^\d{4}-\d{2}-\d{2}$/.test(to || '')) return [...new Set(fallback)].sort();
  const start = Date.UTC(Number(from.slice(0, 4)), Number(from.slice(5, 7)) - 1, Number(from.slice(8, 10)));
  const end = Date.UTC(Number(to.slice(0, 4)), Number(to.slice(5, 7)) - 1, Number(to.slice(8, 10)));
  if (end < start || end - start > 100 * 86400000) return [...new Set(fallback)].sort();
  const days = [];
  for (let at = start; at <= end; at += 86400000) days.push(new Date(at).toISOString().slice(0, 10));
  return days;
}

// A Y-M-D day key as a short label through the one formatter, read at noon UTC so a zone edge cannot move the day.
function shortDay(key) {
  const at = new Date(`${key}T12:00:00Z`);
  return Number.isNaN(at.getTime()) ? key : formatDate(at, { timeZone: 'UTC', month: 'short', day: 'numeric' });
}

function roles(work) {
  const byRoleTable = list(work.table).map(row => {
    const source = record(row);
    return {
      role: text(source.role, 'No role'),
      harness: text(source.harness, 'Unknown harness'),
      sessions: num(source.sessions),
      agents: num(source.agents),
      workers: num(source.workers),
      turns: num(source.turns),
      tokens: num(source.tokens),
      value: num(source.cost),
      agent_seconds: num(source.agent_seconds),
    };
  });
  const links = list(work.sessions_by_role_harness).map(row => ({
    role: text(record(row).role, 'No role'),
    harness: text(record(row).harness, 'Unknown harness'),
    sessions: num(record(row).sessions),
  }));
  const harnesses = unique(links.map(row => row.harness));
  const roleNames = unique(links.map(row => row.role));
  const sessionTotals = role => harnesses.map(harness => sum(links.filter(row => row.role === role && row.harness === harness).map(row => row.sessions)));
  // The chart's series are the roles that actually have sessions, biggest first: a role without a session would only
  // draw a hairline (the draw never leaves a fully empty slot invisible otherwise) and a pale late colour, so it is
  // folded out here — the tables beside the chart keep every role. A role whose whole total is a sliver of the
  // biggest one's (under a twentieth of it) folds into one "Other" series at the end: a hairline beside full bars
  // reads as a rendering mistake, and the tables keep its name and figures. The chat plan charts are untouched.
  const chartRoles = roleNames
    .map(role => ({ role, values: sessionTotals(role) }))
    .filter(row => row.values.some(value => value > 0))
    .sort((a, b) => sum(b.values) - sum(a.values));
  const biggest = chartRoles.length ? sum(chartRoles[0].values) : 0;
  const series = chartRoles.filter(row => sum(row.values) * 20 >= biggest);
  const slivers = chartRoles.filter(row => sum(row.values) * 20 < biggest);
  const chartSeries = series.map(row => ({ name: row.role, values: row.values }));
  if (slivers.length) chartSeries.push({ name: 'Other', values: harnesses.map((_, index) => sum(slivers.map(row => row.values[index] || 0))) });
  return {
    projects: list(work.by_project).map(row => {
      const source = record(row);
      return { label: text(source.label, 'Unnamed project'), turns: num(source.turns), tokens: num(source.tokens), responses: num(source.responses), value: num(source.cost), agent_seconds: num(source.agent_seconds) };
    }),
    rooms: list(work.top_rooms).map(row => {
      const source = record(row);
      return { label: text(source.label, 'Unnamed room'), project: text(source.project_id, ''), turns: num(source.turns), tokens: num(source.tokens), responses: num(source.responses), value: num(source.cost), agent_seconds: num(source.agent_seconds) };
    }),
    byRole: list(work.by_role).map(row => {
      const source = record(row);
      return { role: text(source.role, 'No role'), responses: num(source.responses), turns: num(source.turns), tokens: num(source.tokens), sessions: num(source.sessions), value: num(source.cost), agent_seconds: num(source.agent_seconds), share: num(source.share) };
    }),
    chart: harnesses.length && chartSeries.length
      ? { kind: 'stacked_bar', title: 'Sessions by role and harness', x_label: 'Harness', y_label: 'Sessions', labels: harnesses, series: chartSeries }
      : null,
    links,
    roleTable: byRoleTable,
  };
}

function quota(raw) {
  const source = record(raw);
  const windows = list(source.windows).map(row => {
    const window = record(row);
    return {
      tool: text(window.tool, ''),
      account: text(window.account, ''),
      start: text(window.start, ''),
      end: text(window.end, ''),
      sessionPeak: num(window.session_peak),
      weeklyPeak: num(window.weekly_peak),
      over90: window.over_ninety_percent === true,
    };
  });
  return {
    available: source.available === true,
    samples: num(source.samples),
    windows,
    weeklyPeak: list(source.weekly_peak).map(row => {
      const peak = record(row);
      return { tool: text(peak.tool, ''), account: text(peak.account, ''), percent: num(peak.percent), observed: text(peak.observed, '') };
    }),
    atOrAbove90: num(source.windows_at_or_above_90_percent),
  };
}

function harnessCodes(rows) {
  return list(rows).map(row => {
    const source = record(row);
    return {
      model: text(source.model, 'Unknown model'),
      sessions: num(source.sessions),
      responses: num(source.responses),
      input: num(source.tokens_in),
      cached: num(source.tokens_cache_read),
      output: num(source.tokens_out),
      value: num(source.cost),
      accounts: num(source.accounts),
    };
  });
}

function harnessPiOpenCode(rows) {
  return list(rows).map(row => {
    const source = record(row);
    return {
      harness: text(source.harness, ''),
      model: text(source.model, 'Unknown model'),
      provider: text(source.provider, ''),
      sessions: num(source.sessions),
      responses: num(source.responses),
      tokens: num(source.tokens),
      shareWithoutTokens: num(source.share_turns_without_tokens),
    };
  });
}

export function normalizeInsights(raw) {
  const source = object(raw) ? raw : {};
  const kpis = record(source.kpi);
  const agents = record(kpis.agents_at_once);
  const leaders = record(agents.leaders);
  const workers = record(agents.workers);
  const switchesKpi = record(kpis.switches);
  const sessions = record(kpis.sessions);
  const work = record(source.by_work);
  const harnesses = record(source.by_harness);
  return {
    range: text(source.range, ''),
    since: text(source.since, ''),
    until: text(source.until, ''),
    firstRecord: text(source.first_record, ''),
    kpis: {
      cost: num(kpis.cost),
      tokens: num(kpis.tokens),
      cacheRead: num(kpis.tokens_cache_read),
      cacheWrite: num(kpis.tokens_cache_write),
      agentSeconds: num(kpis.agent_seconds),
      costCoverage: text(kpis.cost_coverage, ''),
      turns: num(kpis.turns),
      responses: num(kpis.responses),
      partial: kpis.partial === true,
      accountsSeen: num(kpis.accounts_seen),
      projects: num(kpis.projects),
      agents: {
        typical: num(agents.typical),
        peak: num(agents.peak),
        slotMinutes: num(agents.slot_minutes),
        slots: num(agents.slots),
        activeSlots: num(agents.active_slots),
        leaders: { typical: num(leaders.typical), peak: num(leaders.peak) },
        workers: { typical: num(workers.typical), peak: num(workers.peak) },
      },
      switches: { manual: num(switchesKpi.manual), automatic: num(switchesKpi.automatic), limitStops: num(switchesKpi.limit_stops) },
      peakWeeklyQuota: list(kpis.peak_weekly_quota).map(row => {
        const peak = record(row);
        return { tool: text(peak.tool, ''), account: text(peak.account, ''), percent: num(peak.percent), observed: text(peak.observed, '') };
      }),
      sessions: { worker: num(sessions.worker), reviewer: num(sessions.reviewer) },
    },
    daily: { ...daily(source.daily_by_model), table: modelTable(source.by_model) },
    timeOfDay: { ...hours(source.time_of_day), tz: text(source.tz, '') },
    switches: {
      ...switches(source.switches_by_day),
      since: text(source.since, ''),
      until: text(source.until, ''),
      tz: text(source.tz, ''),
      accounts: list(source.cost_by_account).map(row => {
        const account = record(row);
        return { account: text(account.account, 'Unknown account'), value: num(account.cost) };
      }),
    },
    byWork: roles(work),
    quota: { ...quota(source.quota), tz: text(source.tz, ''), since: text(source.since, ''), until: text(source.until, '') },
    harnesses: {
      codex: harnessCodes(harnesses.codex),
      piOpenCode: harnessPiOpenCode(harnesses.pi_opencode),
    },
    gaps: list(source.gaps).map(gap => {
      const source = record(gap);
      return { key: text(source.key, ''), label: text(source.label, ''), count: num(source.count) };
    }).filter(gap => gap.label),
  };
}

export function isEmpty(model) {
  if (!model) return true;
  const { kpis, daily, timeOfDay, switches, byWork, quota: quotaData, harnesses } = model;
  return (kpis.cost === null || kpis.cost === 0) && !kpis.turns && !kpis.responses &&
    !daily.days.length && !daily.table.length && !timeOfDay.hours.some(value => value !== null) &&
    !switches.days.length && !switches.accounts.length && !byWork.projects.length && !byWork.rooms.length &&
    !byWork.byRole.length && !byWork.roleTable.length && !quotaData.windows.length && !quotaData.weeklyPeak.length &&
    !harnesses.codex.length && !harnesses.piOpenCode.length;
}

// The top models as chart series, with the rest summed into "Other": the chart draws at most eight series.
export function chartSeries(series, limit = 7) {
  const total = row => sum(row.values);
  const ranked = [...list(series)].sort((a, b) => total(b) - total(a));
  const kept = ranked.slice(0, limit);
  const rest = ranked.slice(limit);
  if (!rest.length) return kept;
  const length = Math.max(0, ...kept.map(row => row.values.length), ...rest.map(row => row.values.length));
  return [...kept, { model: 'Other', values: Array.from({ length }, (_, index) => sum(rest.map(row => row.values[index]))) }];
}

export function dailyChart(model) {
  if (!model.days.length || !model.series.length) return null;
  const series = chartSeries(model.series);
  if (!series.some(row => row.values.some(value => value !== 0))) return null;
  return { kind: 'stacked_bar', title: 'Daily cost by model', x_label: 'Day', y_label: 'Value', unit: '$', labels: model.days, series: series.map(row => ({ name: row.model, values: model.days.map((_, index) => num(row.values[index]) ?? 0) })) };
}

// The metric switch: the same pivot, cells and chart for the metric the tab shows. A stacked bar cannot leave a hole,
// so a day segment the server did not report draws as 0 and the table beside it keeps showing unknown.
export function dailyMetricChart(model, metric) {
  const rule = METRIC_RULES[metric] || METRIC_RULES[DEFAULT_METRIC];
  if (!model.days.length || !model.series.length) return null;
  const series = chartSeries(model.series.map(row => ({ model: row.model, values: row.cells.map(cell => rule.pick(cell) ?? 0) })));
  if (!series.some(row => row.values.some(value => value !== 0))) return null;
  return { kind: 'stacked_bar', title: `Daily ${rule.y_label.toLowerCase()} by model`, x_label: 'Day', y_label: rule.y_label, unit: rule.unit, labels: model.days, series: series.map(row => ({ name: row.model, values: model.days.map((_, index) => num(row.values[index]) ?? 0) })) };
}

export const NIGHT_HOURS = [...Array.from({ length: 7 }, (_, hour) => hour), 19, 20, 21, 22, 23];

// The tables read the same rule: the label, unit and formatter a table or chart shows for the active metric.
export function metricColumns(metric) {
  const rule = METRIC_RULES[metric] || METRIC_RULES[DEFAULT_METRIC];
  return rule;
}

// One figure under the active metric, formatted the way its table column shows it.
export function metricFormat(metric, value) {
  return metricColumns(metric).format(value);
}

export function hoursChart(model) {
  if (!model.hours.some(value => value !== null)) return null;
  return {
    kind: 'bar', title: hourTitle('Cost by hour of day', model.tz), x_label: hourZone('Hour', model.tz), y_label: 'Cost', unit: '$',
    labels: model.hours.map((_, hour) => String(hour).padStart(2, '0')),
    series: [{ name: 'Cost', values: model.hours.map(value => num(value) ?? 0) }],
  };
}

// The hourly chart under the active metric: one bar per hour of the values the answer carries for it, an hour without
// a reading a gap (drawn as 0), and null when no hour in the range has the metric at all.
export function hoursMetricChart(model, metric) {
  const rule = METRIC_RULES[metric] || METRIC_RULES[DEFAULT_METRIC];
  if (!model.hours.some(value => value !== null && rule.pick(value) !== null)) return null;
  return {
    kind: 'bar', title: hourTitle(`${rule.y_label} by hour of day`, model.tz), x_label: hourZone('Hour', model.tz), y_label: rule.y_label, unit: rule.unit,
    labels: model.hours.map((_, hour) => String(hour).padStart(2, '0')),
    series: [{ name: rule.y_label, values: model.hours.map(value => (value ? rule.pick(value) : null) ?? 0) }],
  };
}

// The hours are a 24-hour clock (the labels stay 00–23 whatever the locale's clock would write), so the zone they
// are counted in has to be named beside them: the title carries it, and the axis says what the numbers are.
const hourTitle = (base, zone) => zone ? `${base} (${zone})` : base;
const hourZone = (base, zone) => zone ? `${base} (${zone}, 24h)` : `${base} (24h)`;

export function switchesChart(model) {
  if (!model.series.length) return null;
  // The axis is the whole range the answer names, bucketed into the tab's zone like every other day key, earliest
  // to latest, whether or not a day had an event: a day without one is an empty slot (null), never 0 — an
  // unreported day is kept apart from a reported zero. Without a usable range the days the events name are the
  // axis, as before.
  const keyOf = dayKeyIn(model.tz);
  const axis = rangeDays(keyOf(model.since), keyOf(model.until), model.days);
  if (!axis.length) return null;
  const position = new Map(model.days.map((day, index) => [day, index]));
  const series = model.series.map(row => ({ name: row.name, values: axis.map(day => {
    const at = position.get(day);
    return at === undefined ? null : row.values[at];
  }) }));
  const totals = axis.map((_, index) => sum(series.map(row => row.values[index] === null ? 0 : row.values[index])));
  const peak = totals.reduce((best, value, index) => value > totals[best] ? index : best, 0);
  return {
    kind: 'stacked_bar', title: `Switches and limit stops per day, peak ${shortDay(axis[peak])}`,
    x_label: 'Day', y_label: 'Count', labels: axis, series,
  };
}

// The zone's calendar day for one instant, as a stable Y-M-D key: three formatDate calls with the caller-named
// zone (the one formatter keeps a zone the caller names, see optionsFor), the numeric parts picked out of the
// formatted strings so the person's locale cannot move the order, and latin digits forced so a locale whose
// calendar names the year differently (Buddhist Era) still gives the plain number. The quota and the switches
// chart bucket with the same key, so their axes name the same days the tab's other day keys name.
function dayKeyIn(zone) {
  const options = { timeZone: zone || 'UTC', calendar: 'gregory', numberingSystem: 'latn' };
  return value => {
    const year = (formatDate(value, { ...options, year: 'numeric' }).match(/\d{4}/) || [''])[0];
    const month = (formatDate(value, { ...options, month: '2-digit' }).match(/\d{1,2}/) || [''])[0];
    const day = (formatDate(value, { ...options, day: '2-digit' }).match(/\d{1,2}/) || [''])[0];
    return year && month && day ? `${year}-${month.padStart(2, '0')}-${day.padStart(2, '0')}` : '';
  };
}

// The day a quota window falls in, in the zone the tab's other day keys use (the same bucketing as daily_by_model,
// not the window's raw UTC date), and the whole axis the range names: every day from `since` to `until` is on it,
// with a day without a reading a hole (null), never 0.
export function quotaChart(model, { tz = 'UTC', since = '', until = '' } = {}) {
  const dayKey = dayKeyIn(tz);
  const days = [], accounts = [], cells = new Map();
  for (const window of model.windows) {
    if (window.sessionPeak === null || !window.start) continue;
    const day = dayKey(window.start) || String(window.start).slice(0, 10);
    const account = window.account || window.tool || 'unknown';
    if (!cells.has(day)) { cells.set(day, new Map()); days.push(day); }
    const row = cells.get(day);
    row.set(account, Math.max(row.get(account) ?? 0, Number(window.sessionPeak) || 0));
    if (!accounts.includes(account)) accounts.push(account);
  }
  if (!days.length) return null;
  // The axis covers every day of the range, earliest to latest, whether or not a window read it: the range's own
  // day keys in the same zone, walked as calendar days so a DST move neither doubles nor skips a day.
  const axis = rangeDays(dayKey(since), dayKey(until), days);
  // The answer validator caps labels x series at 200, so cut whole days off the START and say so instead of dropping
  // windows silently: the latest days are the ones a person switches ranges to see.
  const keep = Math.min(axis.length, Math.max(1, Math.floor(200 / Math.max(1, accounts.length))));
  const kept = axis.slice(axis.length - keep);
  return {
    kind: 'bar', title: keep < axis.length ? `Quota peak by day, last ${keep} of ${axis.length} days` : 'Quota peak by day',
    x_label: 'Day', y_label: 'Used', unit: '%', labels: kept,
    series: accounts.map(account => ({ name: account, values: kept.map(day => cells.get(day)?.get(account) ?? null) })),
  };
}