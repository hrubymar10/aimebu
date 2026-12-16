import { html, useState, useLayoutEffect, useEffect, useRef } from '../../ui.js';
import { lazyComponent } from '../../lazy.js';
import { UsageSummary, UsageSummaryStore } from '../../components/usage-summary.js';
import { useAlive } from '../../hooks/use-alive.js';
import { rights } from '../../api.js';
import { formatTokens, inputTooltip } from '../../message-usage-format.js';

// The Insights tab is its own chunk: it is fetched the first time the tab is selected, so the entry keeps only the tab list.
const InsightsSlot = lazyComponent(() => import('../usages/insights-page.js').then(module => module.InsightsPanel), 'usages-insights');
const TABS = [['usage', 'Usage'], ['insights', 'Insights']];

// The tab list moves the selection with the keys the app's other tab lists answer (Left, Right, Home, End): the
// arrows walk the tabs round, Home and End jump to the ends, and focus follows the selection (roving tabindex).
function tabKeys(event, key, count, move) {
  const index = TABS.findIndex(([id]) => id === key);
  const to = { ArrowRight: (index + 1) % count, ArrowLeft: (index + count - 1) % count, Home: 0, End: count - 1 }[event.key];
  if (to === undefined || to === index) return;
  event.preventDefault();
  move(TABS[to][0], to);
}

// Settings → Server → Usage: what every project's turns spent instance-wide (GET /api/usage, the owner's and the admins'). The totals, the
// range select and the breakdown rows are the usage summary the room and project views use; under them the recent windows hold the uncached
// input per model, the figures the provider's per-key limit counts. The Insights view (the per-account and per-model
// charts over GET /api/usages/insights) moved here from the Accounts section.
export function UsagePage({ page }) {
  const alive = useAlive();
  const [store] = useState(() => new UsageSummaryStore(() => '/api/usage'));
  const [forbidden, setForbidden] = useState(false);
  const [tab, setTab] = useState('usage');
  const list = useRef(null);
  const moveTab = (key, to) => {
    setTab(key);
    list.current?.querySelectorAll('[role=tab]')[to]?.focus();
  };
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
  return html`<div class="usages-page" style="display: contents">
    <div class="usages-tabs" role="tablist" aria-label="Usage views" ref=${list}>
      ${TABS.map(([key, label]) => html`<button type="button" role="tab" id=${`usage-tab-${key}`} aria-selected=${String(tab === key)} aria-controls=${`usage-panel-${key}`} tabindex=${tab === key ? 0 : -1} class=${`usages-tab${tab === key ? ' is-active' : ''}`} onClick=${() => setTab(key)} onKeyDown=${event => tabKeys(event, key, TABS.length, moveTab)}>${label}</button>`)}
    </div>
    <div id="usage-panel-usage" role="tabpanel" aria-labelledby="usage-tab-usage" hidden=${tab !== 'usage'}>
    <section class="usage-summary settings-subsection" aria-label="Instance usage">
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
    </section>
    </div>
    ${tab === 'insights' && html`<div id="usage-panel-insights" role="tabpanel" aria-labelledby="usage-tab-insights"><${InsightsSlot} user=${page?.userID || ''} /></div>`}
  </div>`;
}
