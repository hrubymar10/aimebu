import { html } from '../../ui.js';
import { GUARD_TOOLS, guardHealthRow } from '../../limit-guard-format.js';
import { DiskSection } from './disk.js';
import { healthExplanation, healthSentence } from './model.js';
import { updateBannerSummary } from '../banners/model.js';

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
  const entries = (rows || []).flatMap(row => row.flags.map(flag => {
    const item = html`<button type="button" class="row-btn health-item" data-health-agent=${row.id} data-code=${flag.code} onClick=${() => onEntry(row, flag)}>
      <span class="health-item-title">${healthSentence(row.name, flag)}</span><span class="health-item-hint">${healthExplanation(flag)}</span></button>`;
    if (flag.code !== 'recovery_orphaned') return item;
    return html`<div class="health-item-group">${item}<button type="button" class="btn health-clear" data-health-agent=${row.id} onClick=${() => store.clearBlock(row.id)}>Clear block</button></div>`;
  }));
  // A title, then what matters first: the verdict line (it was the last line, under the disk and the limits), the disk, the limits, and the agents
  // that need a look. The verdict names both halves, so a server warning is never read as "all fine" while its banner is up: the agents and the
  // server are counted apart ("Agents: all fine · Server: 1 warning"), and the server's own warnings are listed with the agents' flags.
  const binary = store.binaryState?.value || '';
  const httpsOff = store.httpsOff?.value || '';
  const serverWarnings = [store.supervisorUpgradeRequired?.value, store.supervisorRestartPending?.value, binary, httpsOff].filter(Boolean).length;
  const verdict = `Agents: ${entries.length ? `${entries.length} need a look` : 'all fine'}${serverWarnings ? ` · Server: ${serverWarnings} warning${serverWarnings === 1 ? '' : 's'}` : ''}`;
  return html`<header class="health-title"><strong>Health</strong></header>${store.supervisorUpgradeRequired?.value && html`<p class="health-warning">Restart the server to finish the local supervisor upgrade.</p>`}${store.supervisorRestartPending?.value && html`<p class="health-warning">Local supervisor restart pending; running work will finish first.</p>`}${httpsOff && html`<p class="health-warning">${httpsOff}</p>`}${binary && html`<p class="health-warning">${updateBannerSummary({ state: store.binaryState?.value })}</p>`}${html`<p class="health-ok">${verdict}</p>`}${disk && html`<${DiskSection} disk=${disk} />`}<${LimitRows} guard=${store.guard.value} />${entries}${store.clearError?.value && html`<p class="health-clear-error" role="alert">${store.clearError.value}</p>`}`;
}
