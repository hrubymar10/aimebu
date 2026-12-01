import { html } from '../../ui.js';
import { mountPreactPage } from '../mount-page.js';
import { mountHost } from '../mount-host.js';
import { HandbookStore } from './handbook-store.js';
import { HandbookPage } from './handbook-page.js';
import { HandbookButton } from './handbook-button.js';

// The project handbook is content, so it has its own page beside the home
// room's Settings button rather than living among configuration controls.
export class HandbookView {
  constructor(projectName, button = null) {
    this.projectName = projectName;
    this.room = null;
    this.store = new HandbookStore();
    // The app may have made the button already (it is there before this page's chunk is fetched, see lazy-panels.js); otherwise the shared
    // HandbookButton component draws it here, in a host that takes no box of its own.
    this.buttonPage = null;
    if (button) {
      this.button = button;
      this.button.onclick = () => this.open();
    } else {
      this.buttonHost = mountHost({ after: document.querySelector('#room-info'), attrs: { style: 'display: contents' } });
      this.buttonPage = mountPreactPage(this.buttonHost.node, () => html`<${HandbookButton} hidden=${!this.home} onOpen=${() => this.open()} />`);
      this.button = this.buttonHost.node.firstElementChild;
    }
    this.dialogHost = mountHost({ tag: 'dialog', id: 'handbook-dialog', className: 'handbook-dialog', labelledBy: 'project-handbook-title' });
    this.dialog = this.dialogHost.node;
    this.page = mountPreactPage(this.dialog, () => html`<${HandbookPage} store=${this.store} projectName=${this.projectName(this.room?.project_id) || 'Project'} onClose=${() => this.dialog.close()} />`);
    this.dialog.addEventListener('close', () => { if (!this.dialog.open) this.store.reset(); });
  }

  get home() { return this.room?.kind === 'home'; }

  setRoom(room) {
    if (this.room?.id !== room?.id && this.dialog.open) this.dialog.close();
    this.room = room?.kind === 'home' ? room : null;
    if (this.buttonPage) this.buttonPage.update({ hidden: !this.home });
    else this.button.hidden = !this.home;
  }

  open() {
    if (!this.home || this.dialog.open) return;
    this.dialog.showModal();
    void this.store.load(this.room.project_id);
  }

  destroy() {
    if (this.dialog.open) this.dialog.close();
    this.store.destroy(); this.page.destroy(); this.dialogHost.destroy();
    if (this.buttonPage) { this.buttonPage.destroy(); this.buttonHost.destroy(); } else this.button.remove();
  }
}
