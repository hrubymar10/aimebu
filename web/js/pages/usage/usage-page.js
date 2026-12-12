import { html, useState, useLayoutEffect, useEffect } from '../../ui.js';
import { UsageSummary, UsageSummaryStore } from '../../components/usage-summary.js';
import { useAlive } from '../../hooks/use-alive.js';
import { rights } from '../../api.js';
import { formatTokens, inputTooltip } from '../../message-usage-format.js';

// Settings → Server → Usage: what every project's turns spent instance-wide (GET /api/usage, the owner's and the admins'). The totals, the
// range select and the breakdown rows are the usage summary the room and project views use; under them the recent windows hold the uncached
// input per model, the figures the provider's per-key limit counts.
export function UsagePage() {
  const alive = useAlive();
  const [store] = useState(() => new UsageSummaryStore(() => '/api/usage'));
  const [forbidden, setForbidden] = useState(false);
  // Read when Settings first opens, not when the page loads: this page is mounted before sign-in, and a signed-out request would be a 401.
  // Someone who is neither the owner nor an admin is not asked at all (it would be a 403).
  useLayoutEffect(() => {
    const dialog = document.querySelector('#settings-dialog');
    let observer = null;
    const load = () => {
      if (!alive()) return;
      if (!rights.owner && !rights.admin) { setForbidden(true); return; }
      void store.load('instance');
    };
    if (dialog?.open) load();
    else if (dialog) { observer = new MutationObserver(() => { if (dialog.open) load(); }); observer.observe(dialog, { attributes: true, attributeFilter: ['open'] }); }
    return () => observer?.disconnect();
  }, []);
  useEffect(() => () => store.destroy(), []);
  const totals = store.totals.value;
  const recent = (totals?.recent_input || []).filter(window => window.models.length);
  return html`<section class="usage-summary settings-subsection" aria-label="Instance usage">
    ${forbidden && html`<p class="settings-intro">Instance usage is the owner's and the admins' view.</p>`}
    ${!forbidden && html`<${UsageSummary} store=${store} title="Instance usage" extraGroups=${[
      { title: 'By project', groups: totals?.by_project },
      { title: 'By harness', groups: totals?.by_harness },
      { title: 'Top agents', groups: totals?.top_agents },
    ]} />`}
    ${!forbidden && recent.map(window => html`<div key=${window.minutes}>
      <h4>Uncached input, last ${window.minutes} minutes</h4>
      <ul class="usage-summary-groups" aria-label=${`Uncached input, last ${window.minutes} minutes`}>
        ${window.models.map(model => html`<li key=${model.key}><span class="usage-summary-group-name">${model.label || model.key}</span> <span class="usage-summary-group-figures" title=${inputTooltip(model)}>${formatTokens(model.tokens_in)}</span></li>`)}
      </ul>
      <p class="usage-popover-note">The input tokens the provider's per-key limit counts; a window with no reported input is absent.</p>
    </div>`)}
  </section>`;
}
