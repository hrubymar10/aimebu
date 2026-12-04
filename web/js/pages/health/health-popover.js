import { html } from '../../ui.js';
import { GUARD_TOOLS, guardHealthRow } from '../../limit-guard-format.js';
import { DiskSection } from './disk.js';
import { healthExplanation, healthSentence } from './model.js';

export function LimitRows({ guard }) {
  const rows = GUARD_TOOLS.map(([tool, label]) => guard?.tools?.[tool] && guardHealthRow(tool, label, guard.tools[tool], guard.percent_display)).filter(Boolean);
  if (!rows.length) return null;
  // The bar follows the owner's used or left display choice.
  const clamp = value => Math.max(0, Math.min(100, value)), left = row => row.display === 'left', place = (row, value) => clamp(left(row) ? 100 - value : value);
  return html`<div class="health-limits" role="group" aria-label="Usage limits">${rows.map(row => html`<div class="health-limit" data-tool=${row.tool} data-state=${row.state}>
    <p class="health-limit-text">${row.text}</p><div class="health-limit-bar" aria-hidden="true" title=${`New turns are held at ${row.limit}% used.`}><div class="health-limit-fill" style=${`width:${place(row, row.percent)}%`}></div><div class="health-limit-tick health-limit-tick-hard" data-mark="limit" style=${`left:${place(row, row.limit)}%`}></div></div></div>`)}<p class="health-limit-legend">The mark shows the active profile’s limit. A running turn finishes.</p></div>`;
}

export function HealthPopover({ store, disk, onEntry }) {
  const rows = store.rows.value;
  const entries = (rows || []).flatMap(row => row.flags.map(flag => html`<button type="button" class="row-btn health-item" data-health-agent=${row.id} data-code=${flag.code} onClick=${() => onEntry(row, flag)}>
    <span class="health-item-title">${healthSentence(row.name, flag)}</span><span class="health-item-hint">${healthExplanation(flag)}</span></button>`));
  // A title, then what matters first: the verdict on the agents (it was the last line, under the disk and the limits), the disk, the limits, and the agents that need a look. "No agent needs
  // attention" says what the list is; it does not claim the agents are running (a stopped agent is not flagged).
  return html`<header class="health-title"><strong>Health</strong></header>${store.supervisorUpgradeRequired?.value && html`<p class="health-warning">Restart the server to finish the local supervisor upgrade.</p>`}${store.supervisorRestartPending?.value && html`<p class="health-warning">Local supervisor restart pending; running work will finish first.</p>`}${!entries.length && html`<p class="health-ok">No agent needs attention</p>`}${disk && html`<${DiskSection} disk=${disk} />`}<${LimitRows} guard=${store.guard.value} />${entries}`;
}
