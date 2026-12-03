import { html } from '../../ui.js';
import { mountPreactPage } from '../mount-page.js';
import { ScopeControl, ScopeStore } from '../../components/scope-control.js';
import { UsageSummary, UsageSummaryStore } from '../../components/usage-summary.js';

export class RoomScopeControl {
  constructor(section) {
    this.store = new ScopeStore('room');
    // The desired state is the bridge's own attribute: the wrapper div is Preact-owned, so the tests read it there instead of off the static section.
    this.page = mountPreactPage(section, () => html`<div class="scope-control-bridge" data-desired=${this.store.state.value?.desired || ''}><h3>Agents homed in this room</h3><${ScopeControl} store=${this.store} /></div>`);
  }

  load(id) { return this.store.load(id); }
  reset() { this.store.reset(); }
  destroy() { this.store.destroy(); this.page.destroy(); }
}

export class RoomUsage {
  constructor(section) {
    this.store = new UsageSummaryStore(id => `/api/rooms/${id}/usage`);
    this.page = mountPreactPage(section, () => html`<${UsageSummary} store=${this.store} title="This room's usage" />`);
  }

  load(id) { return this.store.load(id); }
  destroy() { this.store.destroy(); this.page.destroy(); }
}
