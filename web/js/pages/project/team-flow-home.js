import { html, signal } from '../../ui.js';
import { mountPreactPage } from '../mount-page.js';
import { mountHost } from '../mount-host.js';
import { TeamFlowStore } from './team-flow-store.js';
import { lazyComponent } from '../../lazy.js';

// The setup page is a lazily fetched chunk (it is drawn only for a project whose team flow is not set up).
const TeamSetupPage = lazyComponent(() => import('./team-setup-page.js').then(module => module.TeamSetupPage), 'team-setup');

export class TeamFlowHome {
  constructor({ canEdit, onApplied, onSetupChange = () => {}, projectForID = () => null }) {
    this.canEdit = canEdit;
    this.projectForID = projectForID;
    this.onSetupChange = onSetupChange;
    this.loadGeneration = 0;
    this.shown = signal(false); // the host section stays put; the Preact-rendered view carries hidden (the CSS keys on it, see components-extra.css)
    this.flow = new TeamFlowStore({ onApplied: async (projectID, result) => {
      this.onSetupChange(false);
      await onApplied?.(projectID, result);
    }, canPreview: canEdit });
    this.hostHandle = mountHost({ id: 'team-flow-home', before: document.querySelector('#messages') });
    this.host = this.hostHandle.node;
    this.page = mountPreactPage(this.host, () => html`<div class="team-flow-home-view" hidden=${!this.shown.value}><${TeamSetupPage} flow=${this.flow} canEditProject=${this.canEdit} projectForID=${this.projectForID} onRetry=${() => this.load(this.flow.projectID)} /></div>`);
  }

  setRoom(room) {
    if (room?.kind !== 'home') { this.reset(); return; }
    this.flow.roomID = room.id;
    this.shown.value = true;
    this.onSetupChange(true);
    void this.load(room.project_id);
  }

  refreshIfProject(projectID) {
    if (this.flow.projectID === projectID) void this.load(projectID);
  }

  async load(projectID) {
    const generation = ++this.loadGeneration;
    await this.flow.load(projectID);
    if (this.loadGeneration === generation && this.flow.projectID === projectID) {
      const state = this.flow.state.peek();
      const loadFailed = !state && !!this.flow.error.peek();
      this.onSetupChange(!loadFailed && (!state || !state.key || !!state.review_pending));
    }
  }

  reset() { this.loadGeneration++; this.shown.value = false; this.flow.reset(); this.onSetupChange(false); }

  destroy() { this.flow.destroy(); this.page.destroy(); this.hostHandle.destroy(); }
}
