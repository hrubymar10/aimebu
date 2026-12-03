import { html } from './ui.js';
import { UsagesView, usagesGroup, toggleUsagesGroup } from './pages/usages/usages-view.js';

// The Usages panel's heavy half, a lazily fetched chunk shared with the Settings dialog (which imports the same view): the header's
// group-by button and the read-only view itself. usages-popover.js draws the shell and the orchestration; this module fills them in
// once its chunk has arrived (lazyComponent draws nothing until then, and the body waits for its load anyway).

export function GroupButton() {
  const activeFirst = usagesGroup.value === 'active', label = activeFirst ? 'Group usages by provider' : 'Show active profiles first';
  return html`<button type="button" class=${`usages-popover-group usages-tool btn-icon quiet${activeFirst ? ' active' : ''}`} aria-pressed=${String(activeFirst)} aria-label=${label} title=${label} onClick=${() => toggleUsagesGroup()}><svg width="16" height="16" viewBox="0 0 16 16" fill="currentColor" aria-hidden="true"><path fill-rule="evenodd" clip-rule="evenodd" d="M1.5 1h2v1H2v12h1.5v1h-2l-.5-.5v-13l.5-.5zm6 6h-2L5 6.5v-2l.5-.5h2l.5.5v2l-.5.5zM6 6h1V5H6v1zm7.5 1h-3l-.5-.5v-3l.5-.5h3l.5.5v3l-.5.5zM11 6h2V4h-2v2zm-3.5 6h-2l-.5-.5v-2l.5-.5h2l.5.5v2l-.5.5zM6 11h1v-1H6v1zm7.5 2h-3l-.5-.5v-3l.5-.5h3l.5.5v3l-.5.5zM11 12h2v-2h-2v2zm-1-2H8v1h2v-1zm0-5H8v1h2V5z"/></svg></button>`;
}

// What a failed action says goes above the view, as on the Usages page.
function PanelView({ store, openSettings }) {
  return html`${store.error.value ? html`<p class="error usages-popover-error" role="alert">${store.error.value}</p>` : null}<${UsagesView} store=${store} readOnly openSettings=${openSettings} />`;
}

export function BodyView({ store, openSettings }) {
  return html`<${PanelView} store=${store} openSettings=${openSettings} />`;
}
