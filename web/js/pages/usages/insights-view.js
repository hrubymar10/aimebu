import { html } from '../../ui.js';
import { lazyComponent } from '../../lazy.js';
import { absoluteTime, shortDate } from '../../time.js';
import {
  UNKNOWN, formatCount, formatPercent, formatShare, formatTokens, formatValue,
  METRICS, DEFAULT_METRIC,
  dailyMetricChart, hoursMetricChart, metricColumns, metricFormat, NIGHT_HOURS, quotaChart, switchesChart,
} from './insights-model.js';

// The Insights tab: KPI tiles, charts and their table alternatives, the per-harness tables and the gaps box. Every
// chart is the app's own Chart (web/js/chart.js, lazily fetched as its existing chunk), so it keeps the tooltip per
// bar segment and the aria label; each chart is followed by the same figures as a table, inside a <details>.
const ChartSlot = lazyComponent(() => import('../../chart.js').then(module => module.Chart), 'chart');

// The Insights charts draw with categorical colours only, so no series reads as disabled text in any theme; the chat
// plan's charts pass no palette and keep the shared default list, which still carries the two text colours.
const INSIGHTS_PALETTE = ['var(--accent)', 'var(--green-text)', 'var(--orange)', 'var(--purple)', 'var(--red)', 'var(--accent-hover)'];
const InsightsChart = props => html`<${ChartSlot} ...${props} palette=${INSIGHTS_PALETTE} />`;

const compactNumber = new Intl.NumberFormat('en-US', { notation: 'compact', maximumFractionDigits: 1 });
const fullCount = new Intl.NumberFormat('en-US');
const value = number => number === null || number === undefined ? UNKNOWN : number;
const count = number => number === null || number === undefined ? UNKNOWN : formatCount(number);
const money = number => number === null || number === undefined ? UNKNOWN : formatValue(number);
const percent = number => number === null || number === undefined ? UNKNOWN : formatPercent(number);
const share = number => number === null || number === undefined ? UNKNOWN : formatShare(number);
const seconds = number => number === null || number === undefined ? UNKNOWN : `${new Intl.NumberFormat('en-US').format(Math.round(number))}s`;

const numericCell = (number, format) => {
  if (number === null || number === undefined || !Number.isFinite(number) || number < 0) return UNKNOWN;
  if (number >= 1000) return { text: compactNumber.format(number), title: format(number) };
  return { text: fullCount.format(number) };
};
const countCell = number => numericCell(number, formatCount);
const tokenCell = number => numericCell(number, formatTokens);
const metricCell = (metric, number) => {
  if (metric === 'tokens') return tokenCell(number);
  if (metric === 'turns') return countCell(number);
  return metricFormat(metric, number);
};
const pairCell = (left, right) => ({
  text: `${numericCell(left, formatCount)?.text ?? numericCell(left, formatCount)} / ${numericCell(right, formatCount)?.text ?? numericCell(right, formatCount)}`,
  title: `${numericCell(left, formatCount)?.title ?? formatCount(left)} / ${numericCell(right, formatCount)?.title ?? formatCount(right)}`,
});

// The metric switch: Cost, Tokens, Turns, Agent time. The choice lives above the charts and redraws the tab from
// the answer already on the page; it never refetches.
function MetricButtons({ metric, onMetric }) {
  return html`<span class="insights-metric" role="group" aria-label="Metric">
    ${METRICS.map(([key, label]) => html`<button type="button" class=${`btn insights-metric-button${metric === key ? ' is-active' : ''}`} aria-pressed=${String(metric === key)} onClick=${() => onMetric(key)}>${label}</button>`)}
  </span>`;
}

function columnSpec(column) {
  return typeof column === 'string' ? { label: column } : column;
}

function cellValue(cell) {
  return cell !== null && typeof cell === 'object' && !Array.isArray(cell) ? cell : { text: cell };
}

function Table({ caption, captionId, columns, rows }) {
  if (!rows.length) return null;
  const specs = columns.map(columnSpec);
  const identity = specs.findIndex(column => column.identity);
  const primary = specs.findIndex(column => column.primary);
  const identityIndex = identity >= 0 ? identity : 0;
  const primaryIndex = primary >= 0 ? primary : (specs.length > 1 ? 1 : -1);
  const cellClass = (spec, index) => [
    spec.numeric ? 'is-num' : '',
    spec.wrap ? 'is-wrap' : '',
    index === identityIndex ? 'is-identity' : '',
    index === primaryIndex ? 'is-primary' : '',
  ].filter(Boolean).join(' ');
  return html`<div class="insights-table-wrap"><table class="insights-table">
    ${caption ? html`<caption id=${captionId}>${caption}</caption>` : null}
    <thead><tr>${specs.map(spec => html`<th scope="col" class=${spec.numeric ? 'is-num' : null}>${spec.label}</th>`)}</tr></thead>
    <tbody>${rows.map(row => html`<tr>${row.map((cell, index) => {
      const spec = specs[index] || { label: '' };
      const item = cellValue(cell);
      const classes = cellClass(spec, index);
      return html`<td class=${classes || null} data-label=${spec.label} title=${item.title || null}>${item.text ?? ''}</td>`;
    })}</tr>`)}</tbody>
  </table></div>`;
}

function Section({ id, title, empty, note, children }) {
  return html`<section class="insights-section" id=${`insights-${id}`} aria-labelledby=${`insights-${id}-title`}>
    <h4 id=${`insights-${id}-title`}>${title}</h4>
    ${empty ? html`<p class="insights-empty" role="note">No data for this range.</p>` : children}
    ${note ? html`<p class="settings-desc">${note}</p>` : null}
  </section>`;
}

function ChartWithTable({ id, title, data, highlight = null, reference = null, columns, rows }) {
  const empty = !data && !rows.length;
  return html`<${Section} id=${id} title=${title} empty=${empty}>
    ${data ? html`<${InsightsChart} data=${data} highlight=${highlight} reference=${reference} caption=${false} />` : null}
    ${rows.length ? html`<details class="insights-table-alt"><summary>Table: ${title}</summary><${Table} columns=${columns} rows=${rows} /></details>` : null}
  <//>`;
}

function Kpi({ label, children }) {
  return html`<div class="insights-kpi"><dt>${label}</dt><dd>${children}</dd></div>`;
}

function Kpis({ kpis, metric, gaps }) {
  const rule = metricColumns(metric);
  const agents = kpis.agents;
  const gapCount = key => {
    const gap = gaps.find(entry => entry.key === key);
    return gap && gap.count !== null && gap.count !== undefined ? gap.count : null;
  };
  const coverage = (() => {
    const base = `list prices${kpis.costCoverage ? `, ${kpis.costCoverage}` : ''}`;
    if (kpis.costCoverage !== 'partial') return base;
    const missing = [];
    const responses = gapCount('responses_without_cost');
    if (responses > 0) missing.push(`${formatCount(responses)} ${responses === 1 ? 'response' : 'responses'} unpriced`);
    const models = gapCount('models_without_price');
    if (models > 0) missing.push(`${formatCount(models)} ${models === 1 ? 'model' : 'models'} without a price`);
    return missing.length ? `${base}: ${missing.join(', ')}` : base;
  })();
  const metricTile = {
    cost: html`<${Kpi} label=${`${rule.y_label} at list prices`}>${money(kpis.cost)}<br /><span class="insights-sub">${coverage}</span></${Kpi}>`,
    tokens: html`<${Kpi} label="Tokens (in + out)">${formatTokens(kpis.tokens)}<br /><span class="insights-sub">cached reads ${formatTokens(kpis.cacheRead)} · cached writes ${formatTokens(kpis.cacheWrite)}</span></${Kpi}>`,
    turns: html`<${Kpi} label="Turns">${count(kpis.turns)}<br /><span class="insights-sub">responses ${count(kpis.responses)}</span></${Kpi}>`,
    agent_time: html`<${Kpi} label="Agent time">${seconds(kpis.agentSeconds)}<br /><span class="insights-sub">summed turn duration; an open turn adds none</span></${Kpi}>`,
  }[metric] || null;
  return html`<section class="insights-kpis" aria-label="Key figures">
    ${metricTile}
    <${Kpi} label="Turns / responses">${count(kpis.turns)} / ${count(kpis.responses)}<br /><span class="insights-sub">accounts with a weekly quota reading ${count(kpis.accountsSeen)} · projects with usage ${count(kpis.projects)}</span></${Kpi}>
    <${Kpi} label="Agents at once (median / peak)">
      ${value(agents.typical)} / ${value(agents.peak)}<br /><span class="insights-sub">median over busy 10-minute slots · leaders ${value(agents.leaders.typical)} / ${value(agents.leaders.peak)} · non-leaders ${value(agents.workers.typical)} / ${value(agents.workers.peak)}</span>
    </${Kpi}>
    <${Kpi} label="Automatic account switches">${value(kpis.switches.automatic)} · limit stops ${value(kpis.switches.limitStops)}<br /><span class="insights-sub">manual switches are not recorded</span></${Kpi}>
    <${Kpi} label="Peak weekly quota per account">
      ${kpis.peakWeeklyQuota.length ? kpis.peakWeeklyQuota.map(row => html`<span class="insights-inline">${[row.tool, row.account].filter(Boolean).join(' · ') || UNKNOWN}: ${percent(row.percent)}</span>`) : UNKNOWN}
    </${Kpi}>
    <${Kpi} label="Worker / reviewer sessions">${value(kpis.sessions.worker)} / ${value(kpis.sessions.reviewer)}</${Kpi}>
    ${kpis.partial ? html`<p class="insights-sub">Some figures are partial for this range.</p>` : null}
  </section>`;
}

// The day keys come from the API; the chart (and the table's caption) show them through the app's time formatter,
// the same one the rest of the app uses, so the labels follow the browser's zone and locale.
const dayLabels = chart => chart && { ...chart, labels: chart.labels.map(day => shortDate(day) || day) };

function DailyCost({ daily, metric }) {
  const rule = metricColumns(metric);
  const columns = [
    { label: 'Model', identity: true, wrap: true },
    { label: 'Turns / responses' },
    { label: 'Input', numeric: true },
    { label: 'Cache writes', numeric: true },
    { label: 'Cache reads', numeric: true },
    { label: 'Output', numeric: true },
    { label: rule.y_label, numeric: true, primary: true },
    { label: 'Cache-read share', numeric: true },
  ];
  const rows = daily.table.map(row => [
    row.model, pairCell(row.turns, row.responses), tokenCell(row.input), tokenCell(row.cacheWrite),
    tokenCell(row.cacheRead), tokenCell(row.output), metricCell(metric, rule.pick(row)), share(row.cacheReadShare),
  ]);
  const chart = dailyMetricChart(daily, metric);
  const title = chart ? chart.title : 'Daily cost by model';
  return html`<${ChartWithTable} id="daily" title=${title} data=${dayLabels(chart)} columns=${columns} rows=${rows} />`;
}

function TimeOfDay({ timeOfDay, metric }) {
  const rule = metricColumns(metric);
  const split = timeOfDay.split;
  const periods = [
    ['Weekends', split.weekend],
    ['Weekday evenings and nights', split.evening],
    ['Weekday working hours', split.working],
  ];
  const columns = [
    { label: 'Period', identity: true, wrap: true },
    { label: rule.y_label, numeric: true, primary: true },
    { label: 'Responses', numeric: true },
    { label: 'Share', numeric: true },
  ];
  const rows = periods.map(([label, part]) => [label, metricCell(metric, rule.pick(part)), countCell(part.responses), share(part.share)]);
  if (periods.every(([, part]) => rule.pick(part) === null) && periods.every(([, part]) => part.share === null)) return html`<${Section} title="Time of day" empty=${true} />`;
  const chart = hoursMetricChart(timeOfDay, metric);
  return html`<section class="insights-section" id="insights-time" aria-labelledby="insights-time-title">
    <h4 id="insights-time-title">Time of day</h4>
    ${chart ? html`<${InsightsChart} data=${chart} highlight=${NIGHT_HOURS} />` : html`<p class="insights-empty" role="note">No hourly ${rule.y_label.toLowerCase()} in this range.</p>`}
    <p class="settings-desc">19:00–07:00 is shaded.</p>
    <details class="insights-table-alt"><summary>Table: ${rule.y_label.toLowerCase()} by period</summary><${Table} columns=${columns} rows=${rows} /></details>
  </section>`;
}

function SwitchCosts({ switches }) {
  const chart = dayLabels(switchesChart(switches));
  const empty = !chart && !switches.accounts.length;
  const dayColumns = [
    { label: 'Day', identity: true },
    ...switches.series.map((row, index) => ({ label: row.name, numeric: true, ...(index === 0 ? { primary: true } : {}) })),
  ];
  const dayRows = switches.days.map((day, index) => [shortDate(day) || day, ...switches.series.map(row => countCell(row.values[index]))]);
  return html`<${Section} id="switches" title="Switches and limit stops per day" empty=${empty}>
    ${chart ? html`<${InsightsChart} data=${chart} />` : null}
    ${dayRows.length ? html`<details class="insights-table-alt"><summary>Table: switches and limit stops per day</summary><${Table} columns=${dayColumns} rows=${dayRows} /></details>` : null}
    <${Table} caption="Cost per account" columns=${[{ label: 'Account', identity: true, wrap: true }, { label: 'Value', numeric: true, primary: true }]} rows=${switches.accounts.map(row => [row.account, money(row.value)])} />
  <//>`;
}

function ByWork({ byWork, metric }) {
  const rule = metricColumns(metric);
  const harnessNames = [...new Set(byWork.links.map(link => link.harness))];
  const roleNames = [...new Set(byWork.links.map(link => link.role))];
  const sessionsRows = roleNames.map(role => [role, ...harnessNames.map(harness => countCell(byWork.links.filter(link => link.role === role && link.harness === harness).reduce((total, link) => total + (link.sessions ?? 0), 0)))]);
  const sessionsColumns = [
    { label: 'Role', identity: true },
    ...harnessNames.map((harness, index) => ({ label: harness, numeric: true, ...(index === 0 ? { primary: true } : {}) })),
  ];
  return html`<section class="insights-section" id="insights-kind" aria-labelledby="insights-kind-title">
    <h4 id="insights-kind-title">By kind of work</h4>
    ${byWork.chart ? html`<${InsightsChart} data=${byWork.chart} />` : null}
    ${byWork.chart ? html`<details class="insights-table-alt"><summary>Table: sessions by role and harness</summary><${Table} columns=${sessionsColumns} rows=${sessionsRows} /></details>` : null}
    <${Table} caption=${`${rule.y_label} by project`} columns=${[{ label: 'Project', identity: true, wrap: true }, { label: 'Turns', numeric: true }, { label: 'Responses', numeric: true }, { label: rule.y_label, numeric: true, primary: true }]} rows=${byWork.projects.map(row => [row.label, countCell(row.turns), countCell(row.responses), metricCell(metric, rule.pick(row))])} />
    <${Table} caption=${`Top rooms by ${rule.y_label.toLowerCase()}`} columns=${[{ label: 'Room', identity: true, wrap: true }, { label: rule.y_label, numeric: true, primary: true }, { label: 'Turns', numeric: true }, { label: 'Responses', numeric: true }]} rows=${byWork.rooms.map(row => [row.label, metricCell(metric, rule.pick(row)), countCell(row.turns), countCell(row.responses)])} />
    <${Table} caption=${`${rule.y_label} share by role`} columns=${[{ label: 'Role', identity: true }, { label: 'Responses', numeric: true }, { label: 'Sessions', numeric: true }, { label: rule.y_label, numeric: true, primary: true }, { label: 'Share', numeric: true }]} rows=${byWork.byRole.map(row => [row.role, countCell(row.responses), countCell(row.sessions), metricCell(metric, rule.pick(row)), share(row.share)])} />
    <${Table} caption="Sessions, agents and work by role and harness" columns=${[{ label: 'Role', identity: true }, { label: 'Harness' }, { label: 'Sessions', numeric: true }, { label: 'Agents', numeric: true }, { label: rule.y_label, numeric: true, primary: true }]} rows=${byWork.roleTable.map(row => [row.role, row.harness, countCell(row.sessions), countCell(row.agents), metricCell(metric, rule.pick(row))])} />
  </section>`;
}

function Quota({ quota }) {
  if (!quota.available) return null;
  const chart = dayLabels(quotaChart(quota, { tz: quota.tz || 'UTC', since: quota.since, until: quota.until }));
  const weeklyColumns = [
    { label: 'Tool', identity: true },
    { label: 'Account', wrap: true },
    { label: 'Weekly peak', numeric: true, primary: true },
    { label: 'Observed' },
  ];
  const weeklyRows = quota.weeklyPeak.map(row => [row.tool || UNKNOWN, row.account || UNKNOWN, percent(row.percent), row.observed ? absoluteTime(row.observed) || row.observed : UNKNOWN]);
  const windowColumns = [
    { label: 'Tool', identity: true },
    { label: 'Account', wrap: true },
    { label: 'Start' },
    { label: 'End' },
    { label: 'Session peak', numeric: true, primary: true },
    { label: 'Weekly peak', numeric: true },
    { label: 'At or above 90%', numeric: true },
  ];
  // The window bounds carry their date too: a five-hour window can start on one calendar day and end on the next,
  // so a bare clock time reads as the same day and can even print the end before the start. absoluteTime is the one
  // absolute formatter, the person's zone and 24-hour choice included.
  const windowRows = quota.windows.map(row => [row.tool || UNKNOWN, row.account || UNKNOWN, absoluteTime(row.start) || UNKNOWN, absoluteTime(row.end) || UNKNOWN, percent(row.sessionPeak), percent(row.weeklyPeak), row.over90 ? 'yes' : 'no']);
  const empty = !chart && !weeklyRows.length && !windowRows.length;
  return html`<${Section} id="quota" title="Quota peak by day" empty=${empty} note=${`Windows at or above 90%: ${count(quota.atOrAbove90)}`}>
    ${chart ? html`<${InsightsChart} data=${chart} reference=${{ value: 100, label: '100%' }} />` : null}
    <details class="insights-table-alt"><summary>Table: quota windows</summary><${Table} columns=${windowColumns} rows=${windowRows} /></details>
    <${Table} caption="Weekly quota peaks" columns=${weeklyColumns} rows=${weeklyRows} />
  <//>`;
}

function HarnessTable({ id, title, columns, rows }) {
  // The table's caption is the section's one heading, and the accessible name points at it; an empty harness keeps
  // the plain heading so its empty note still has one above it.
  if (!rows.length) return html`<section class="insights-section" id=${`insights-${id}`} aria-labelledby=${`insights-${id}-title`}>
    <h4 id=${`insights-${id}-title`}>${title}</h4>
    <p class="insights-empty" role="note">No data for this range.</p>
  </section>`;
  return html`<section class="insights-section" id=${`insights-${id}`} aria-labelledby=${`insights-${id}-title`}>
    <${Table} caption=${title} captionId=${`insights-${id}-title`} columns=${columns} rows=${rows} />
  </section>`;
}

function Harnesses({ harnesses }) {
  const codexColumns = [
    { label: 'Model', identity: true, wrap: true },
    { label: 'Sessions', numeric: true },
    { label: 'Responses', numeric: true },
    { label: 'Input', numeric: true },
    { label: 'Cached', numeric: true },
    { label: 'Output', numeric: true },
    { label: 'Value', numeric: true, primary: true },
  ];
  const piColumns = [
    { label: 'Harness', identity: true },
    { label: 'Model', wrap: true },
    { label: 'Sessions', numeric: true },
    { label: 'Responses', numeric: true },
    { label: 'Tokens (incl. cached)', numeric: true, primary: true },
    { label: 'Turns without tokens', numeric: true },
  ];
  return html`<div class="insights-harnesses">
    <${HarnessTable} id="codex" title="Codex" columns=${codexColumns}
      rows=${harnesses.codex.map(row => [row.model, countCell(row.sessions), countCell(row.responses), tokenCell(row.input), tokenCell(row.cached), tokenCell(row.output), row.value === null || row.value === undefined ? 'no price' : money(row.value)])} />
    <${HarnessTable} id="pi-opencode" title="pi and opencode" columns=${piColumns}
      rows=${harnesses.piOpenCode.map(row => [row.harness || UNKNOWN, row.model, countCell(row.sessions), countCell(row.responses), tokenCell(row.tokens), share(row.shareWithoutTokens)])} />
  </div>`;
}

function Gaps({ gaps }) {
  if (!gaps.length) return null;
  return html`<section class="insights-gaps" id="insights-gaps" aria-labelledby="insights-gaps-title">
    <h4 id="insights-gaps-title">What the data can't answer</h4>
    <p class="settings-desc">A number in brackets is how many rows in the range the gap counts; a gap without one is a hole in the data model.</p>
    <ul>${gaps.map(gap => html`<li>${gap.label}${gap.count === null ? '' : ` (${formatCount(gap.count)})`}</li>`)}</ul>
  </section>`;
}

export function InsightsView({ model, metric = DEFAULT_METRIC, onMetric = () => {} }) {
  return html`<div class="insights">
    <div class="insights-metric-row"><${MetricButtons} metric=${metric} onMetric=${onMetric} /></div>
    <${Kpis} kpis=${model.kpis} metric=${metric} gaps=${model.gaps} />
    <${DailyCost} daily=${model.daily} metric=${metric} />
    <${TimeOfDay} timeOfDay=${model.timeOfDay} metric=${metric} />
    <${SwitchCosts} switches=${model.switches} />
    <${ByWork} byWork=${model.byWork} metric=${metric} />
    <${Quota} quota=${model.quota} />
    <${Harnesses} harnesses=${model.harnesses} />
    <${Gaps} gaps=${model.gaps} />
  </div>`;
}
