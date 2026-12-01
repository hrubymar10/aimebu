import { mountPreactPage } from '../mount-page.js';
import { mountHost } from '../mount-host.js';
import { AccountPage } from './account-page.js';

// Settings -> Personal -> Account: the person's own password and sessions. Drawn when the section is selected and taken out of the page when
// Settings closes, like the other sections.
export class AccountSettings {
  constructor(dialog) {
    this.section = mountHost({ tag: 'section', id: 'settings-account', className: 'settings-section', attrs: { hidden: '' }, parent: dialog.querySelector('.settings-body') || dialog }).node;
    this.page = mountPreactPage(this.section, AccountPage);
  }

  open() { this.page.open(); }
  clear() { this.page.clear(); }
  hasUnsavedChanges() { return this.page.hasUnsavedChanges(); }
  destroy() { this.page.destroy(); }
}
