import { html } from '../../ui.js';
import { mountPreactPage } from '../mount-page.js';
import { MachinesPage } from './machines-page.js';
import { PairDialog } from './pair-dialog.js';
import { QuietHoursDialog } from './quiet-hours.js';
import { MachinesStore } from './store.js';

export class MachinesSettings {
  constructor(section, dialog) {
    this.store = new MachinesStore();
    this.page = mountPreactPage(section, () => html`<${MachinesPage} store=${this.store} />`);
    this.pairing = mountPreactPage(dialog, () => html`<${PairDialog} store=${this.store} dialog=${dialog} />`);
    this.quietDialog = document.createElement('dialog');
    this.quietDialog.className = 'dialog-card';
    this.quietDialog.setAttribute('aria-labelledby', 'machine-quiet-title');
    document.body.append(this.quietDialog);
    this.quietPage = mountPreactPage(this.quietDialog, () => html`<${QuietHoursDialog} store=${this.store} dialog=${this.quietDialog} />`);
  }

  open() { return this.store.load(); }
  clear() {}
  hasUnsavedChanges() { return false; }
  destroy() { this.store.destroy(); this.page.destroy(); this.pairing.destroy(); this.quietPage.destroy(); this.quietDialog.remove(); }
}
