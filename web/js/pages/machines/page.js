import { html } from '../../ui.js';
import { mountPreactPage } from '../mount-page.js';
import { mountHost } from '../mount-host.js';
import { MachinesPage } from './machines-page.js';
import { PairDialog } from './pair-dialog.js';
import { QuietHoursDialog } from './quiet-hours.js';
import { MachinesStore } from './store.js';

export class MachinesSettings {
  constructor(section, dialog) {
    this.store = new MachinesStore();
    this.page = mountPreactPage(section, () => html`<${MachinesPage} store=${this.store} />`);
    this.pairing = mountPreactPage(dialog, () => html`<${PairDialog} store=${this.store} dialog=${dialog} />`);
    this.quietDialogHost = mountHost({ tag: 'dialog', className: 'dialog-card', labelledBy: 'machine-quiet-title' });
    this.quietDialog = this.quietDialogHost.node;
    this.quietPage = mountPreactPage(this.quietDialog, () => html`<${QuietHoursDialog} store=${this.store} dialog=${this.quietDialog} />`);
  }

  open() { return this.store.load(); }
  clear() {}
  hasUnsavedChanges() { return false; }
  destroy() { this.store.destroy(); this.page.destroy(); this.pairing.destroy(); this.quietPage.destroy(); this.quietDialogHost.destroy(); }
}
