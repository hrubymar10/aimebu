import { html } from '../../ui.js';
import { lazyComponent } from '../../lazy.js';
import { clockTime, shortDate } from '../../time.js';
import {
  UNKNOWN, formatCount, formatPercent, formatShare, formatTokens, formatValue,
  METRICS, DEFAULT_METRIC,
  dailyMetricChart, hoursMetricChart, metricColumns, metricFormat, NIGHT_HOURS, quotaChart, switchesChart,
} from './insights-model.js';

// The Insights tab: KPI tiles, charts and their table alternatives, the per-harness tables and the gaps box. Every
// chart is the app's own Chart (web/js/chart.js, lazily fetched as its existing chunk), so it keeps the tooltip per
// bar segment and the aria label; each chart is followed by the same figures as a table, inside a <details>.
const ChartSlot = lazyComponent(() => import('../../chart.js').then(module => module.Chart), 'chart');

const value = number => number === null || number === undefined ? UNKNOWN : number;
const count = number => number === null || number === undefined ? UNKNOWN : formatCount(number);
const money = number => number === null || number === undefined ? UNKNOWN : formatValue(number);
const percent = number => number === null || number === undefined ? UNKNOWN : formatPercent(number);
const share = number => number === null || number === undefined ? UNKNOWN : formatShare(number);
const seconds = number => number === null || number === undefined ? UNKNOWN : `${new Intl.NumberFormat('en-US').format(Math.round(number))}s`;

// The metric switch: Cost, Tokens, Turns, Agent time. The choice lives above the charts and redraws the tab from
// the answer already on the page; it never refetches.
function MetricButtons({ metric, onMetric }) {
  return html`<span class="insights-metric" role="group" aria-label="Metric">
    ${METRICS.map(([key, label]) => html`<button type="button" class=${`btn insights-metric-button${metric === key ? ' is-active' : ''}`} aria-pressed=${String(metric === key)} onClick=${() => onMetric(key)}>${label}</button>`)}
  </span>`;
}

function Table({ caption, columns, rows }) {
  if (!rows.length) return null;
  return html`<div class="insights-table-wrap"><table class="insights-table">
    <caption>${caption}</caption>
    <thead><tr>${columns.map(column => html`<th scope="col">${column}</th>`)}</tr></thead>
    <tbody>${rows.map(row => html`<tr>${row.map(cell => html`<td>${cell}</td>`)}</tr>`)}</tbody>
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
    ${data ? html`<${ChartSlot} data=${data} highlight=${highlight} reference=${reference} />` : null}
    ${rows.length ? html`<details class="insights-table-alt"><summary>Table: ${title}</summary><${Table} caption=${title} columns=${columns} rows=${rows} /></details>` : null}
  <//>`;
}

function Kpi({ label, children }) {
  return html`<div class="insights-kpi"><dt>${label}</dt><dd>${children}</dd></div>`;
}

function Kpis({ kpis, metric }) {
  const rule = metricColumns(metric);
  const agents = kpis.agents;
  const coverage = kpis.costCoverage ? `list prices, ${kpis.costCoverage}` : 'list prices';
  const metricTile = {
    cost: html`<${Kpi} label=${`${rule.y_label} at list prices`}>${money(kpis.cost)}<br /><span class="insights-sub">${coverage}</span></${Kpi}>`,
    tokens: html`<${Kpi} label="Tokens (in + out)">${formatTokens(kpis.tokens)}<br /><span class="insights-sub">cached reads ${formatTokens(kpis.cacheRead)} · cached writes ${formatTokens(kpis.cacheWrite)}</span></${Kpi}>`,
    turns: html`<${Kpi} label="Turns">${count(kpis.turns)}<br /><span class="insights-sub">responses ${count(kpis.responses)}</span></${Kpi}>`,
    agent_time: html`<${Kpi} label="Agent time">${seconds(kpis.agentSeconds)}<br /><span class="insights-sub">summed turn duration; an open turn adds none</span></${Kpi}>`,
  }[metric] || null;
  return html`<section class="insights-kpis" aria-label="Key figures">
    ${metricTile}
    <${Kpi} label="Turns / responses">${count(kpis.turns)} / ${count(kpis.responses)}<br /><span class="insights-sub">accounts ${count(kpis.accountsSeen)} · projects ${count(kpis.projects)}</span></${Kpi}>
    <${Kpi} label="Agents at once (typical / peak)">
      ${value(agents.typical)} / ${value(agents.peak)}<br /><span class="insights-sub">leaders ${value(agents.leaders.typical)} / ${value(agents.leaders.peak)} · workers ${value(agents.workers.typical)} / ${value(agents.workers.peak)}</span>
    </${Kpi}>
    <${Kpi} label="Account switches (manual / automatic)">${value(kpis.switches.manual)} / ${value(kpis.switches.automatic)} · limit stops ${value(kpis.switches.limitStops)}</${Kpi}>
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
  const columns = ['Model', 'Turns / responses', 'Input', 'Cache writes', 'Cache reads', 'Output', `${rule.y_label}`, 'Cache-read share'];
  const rows = daily.table.map(row => [
    row.model, `${count(row.turns)} / ${count(row.responses)}`, formatTokens(row.input), formatTokens(row.cacheWrite),
    formatTokens(row.cacheRead), formatTokens(row.output), metricFormat(metric, rule.pick(row)), share(row.cacheReadShare),
  ]);
  const chart = dailyMetricChart(daily, metric);
  const title = chart ? chart.title : 'Daily cost by model';
  return html`<${ChartWithTable} id="daily" title=${title} data=${dayLabels(chart)} columns=${columns} rows=${rows} />`;
}

function TimeOfDay({ timeOfDay, metric }) {
  const rule = metricColumns(metric);
  const split = timeOfDay.split;
  const columns = ['Period', rule.y_label, 'Responses', 'Share'];
  const rows = [
    ['Weekends', split.weekend],
    ['Weekday evenings and nights', split.evening],
    ['Weekday working hours', split.working],
  ].map(([label, part]) => [label, metricFormat(metric, rule.pick(part)), count(part.responses), share(part.share)]);
  if (rows.every(row => row[1] === UNKNOWN && row[3] === UNKNOWN)) return html`<${Section} title="Time of day" empty=${true} />`;
  const chart = hoursMetricChart(timeOfDay, metric);
  return html`<section class="insights-section" id="insights-time" aria-labelledby="insights-time-title">
    <h4 id="insights-time-title">Time of day</h4>
    ${chart ? html`<${ChartSlot} data=${chart} highlight=${NIGHT_HOURS} />` : html`<p class="insights-empty" role="note">No hourly ${rule.y_label.toLowerCase()} in this range.</p>`}
    <p class="settings-desc">19:00–07:00 is shaded.</p>
    <details class="insights-table-alt"><summary>Table: ${rule.y_label.toLowerCase()} by period</summary><${Table} caption=${`${rule.y_label} by period`} columns=${columns} rows=${rows} /></details>
  </section>`;
}

function SwitchCosts({ switches }) {
  const chart = dayLabels(switchesChart(switches));
  const empty = !chart && !switches.accounts.length;
  const dayColumns = ['Day', ...switches.series.map(row => row.name)];
  const dayRows = switches.days.map((day, index) => [shortDate(day) || day, ...switches.series.map(row => count(row.values[index]))]);
  return html`<${Section} id="switches" title="Switches and limit stops per day" empty=${empty}>
    ${chart ? html`<${ChartSlot} data=${chart} />` : null}
    ${dayRows.length ? html`<details class="insights-table-alt"><summary>Table: switches and limit stops per day</summary><${Table} caption="Switches and limit stops per day" columns=${dayColumns} rows=${dayRows} /></details>` : null}
    <${Table} caption="Cost per account" columns=${['Account', 'Value']} rows=${switches.accounts.map(row => [row.account, money(row.value)])} />
  <//>`;
}

function ByWork({ byWork, metric }) {
  const rule = metricColumns(metric);
  const harnessNames = [...new Set(byWork.links.map(link => link.harness))];
  const roleNames = [...new Set(byWork.links.map(link => link.role))];
  const sessionsRows = roleNames.map(role => [role, ...harnessNames.map(harness => count(byWork.links.filter(link => link.role === role && link.harness === harness).reduce((total, link) => total + (link.sessions ?? 0), 0)))]);
  return html`<section class="insights-section" id="insights-kind" aria-labelledby="insights-kind-title">
    <h4 id="insights-kind-title">By kind of work</h4>
    ${byWork.chart ? html`<${ChartSlot} data=${byWork.chart} />` : null}
    ${byWork.chart ? html`<details class="insights-table-alt"><summary>Table: sessions by role and harness</summary><${Table} caption="Sessions by role and harness" columns=${['Role', ...harnessNames]} rows=${sessionsRows} /></details>` : null}
    <${Table} caption=${`${rule.y_label} by project`} columns=${['Project', 'Turns', 'Responses', rule.y_label]} rows=${byWork.projects.map(row => [row.label, count(row.turns), count(row.responses), metricFormat(metric, rule.pick(row))])} />
    <${Table} caption=${`Top rooms by ${rule.y_label.toLowerCase()}`} columns=${['Room', 'Project', 'Turns', 'Responses', rule.y_label]} rows=${byWork.rooms.map(row => [row.label, row.project || UNKNOWN, count(row.turns), count(row.responses), metricFormat(metric, rule.pick(row))])} />
    <${Table} caption=${`${rule.y_label} share by role`} columns=${['Role', 'Responses', 'Sessions', rule.y_label, 'Share']} rows=${byWork.byRole.map(row => [row.role, count(row.responses), count(row.sessions), metricFormat(metric, rule.pick(row)), share(row.share)])} />
    <${Table} caption="Sessions, agents and work by role and harness" columns=${['Role', 'Harness', 'Sessions', 'Agents', 'Workers', rule.y_label]} rows=${byWork.roleTable.map(row => [row.role, row.harness, count(row.sessions), count(row.agents), count(row.workers), metricFormat(metric, rule.pick(row))])} />
  </section>`;
}

function Quota({ quota }) {
  if (!quota.available) return null;
  const chart = quotaChart(quota);
  const weeklyColumns = ['Tool', 'Account', 'Weekly peak', 'Observed'];
  const weeklyRows = quota.weeklyPeak.map(row => [row.tool || UNKNOWN, row.account || UNKNOWN, percent(row.percent), row.observed ? clockTime(row.observed) || row.observed : UNKNOWN]);
  const windowColumns = ['Tool', 'Account', 'Start', 'End', 'Session peak', 'Weekly peak', 'At or above 90%'];
  const windowRows = quota.windows.map(row => [row.tool || UNKNOWN, row.account || UNKNOWN, clockTime(row.start) || UNKNOWN, clockTime(row.end) || UNKNOWN, percent(row.sessionPeak), percent(row.weeklyPeak), row.over90 ? 'yes' : 'no']);
  const empty = !chart && !weeklyRows.length && !windowRows.length;
  return html`<${Section} id="quota" title="Quota peak by day" empty=${empty} note=${`Windows at or above 90%: ${count(quota.atOrAbove90)}`}>
    ${chart ? html`<${ChartSlot} data=${chart} reference=${{ value: 100, label: '100%' }} />` : null}
    <details class="insights-table-alt"><summary>Table: quota windows</summary><${Table} caption="Quota windows" columns=${windowColumns} rows=${windowRows} /></details>
    <${Table} caption="Weekly quota peaks" columns=${weeklyColumns} rows=${weeklyRows} />
  <//>`;
}

function HarnessTable({ id, title, columns, rows }) {
  return html`<${Section} id=${id} title=${title} empty=${!rows.length}>
    <${Table} caption=${title} columns=${columns} rows=${rows} />
  <//>`;
}

function Harnesses({ harnesses }) {
  return html`<div class="insights-harnesses">
    <${HarnessTable} id="codex" title="Codex" columns=${['Model', 'Sessions', 'Input', 'Cached', 'Output', 'Value', 'Accounts']}
      rows=${harnesses.codex.map(row => [row.model, count(row.sessions), formatTokens(row.input), formatTokens(row.cached), formatTokens(row.output), money(row.value), count(row.accounts)])} />
    <${HarnessTable} id="pi-opencode" title="pi and opencode" columns=${['Harness', 'Model', 'Provider', 'Sessions', 'Responses', 'Tokens', 'Turns without tokens']}
      rows=${harnesses.piOpenCode.map(row => [row.harness || UNKNOWN, row.model, row.provider || UNKNOWN, count(row.sessions), count(row.responses), formatTokens(row.tokens), share(row.shareWithoutTokens)])} />
  </div>`;
}

function Gaps({ gaps }) {
  if (!gaps.length) return null;
  return html`<section class="insights-gaps" id="insights-gaps" aria-labelledby="insights-gaps-title">
    <h4 id="insights-gaps-title">What the data can't answer</h4>
    <ul>${gaps.map(gap => html`<li>${gap.label}${gap.count === null ? '' : ` (${formatCount(gap.count)})`}</li>`)}</ul>
  </section>`;
}

export function InsightsView({ model, metric = DEFAULT_METRIC, onMetric = () => {} }) {
  return html`<div class="insights">
    <div class="insights-metric-row"><${MetricButtons} metric=${metric} onMetric=${onMetric} /></div>
    <${Kpis} kpis=${model.kpis} metric=${metric} />
    <${DailyCost} daily=${model.daily} metric=${metric} />
    <${TimeOfDay} timeOfDay=${model.timeOfDay} metric=${metric} />
    <${SwitchCosts} switches=${model.switches} />
    <${ByWork} byWork=${model.byWork} metric=${metric} />
    <${Quota} quota=${model.quota} />
    <${Harnesses} harnesses=${model.harnesses} />
    <${Gaps} gaps=${model.gaps} />
  </div>`;
}
