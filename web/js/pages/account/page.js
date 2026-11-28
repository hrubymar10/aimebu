import { mountPreactPage } from '../mount-page.js';
import { AccountPage } from './account-page.js';

// Settings -> Personal -> Account: the person's own password and sessions. Drawn when the section is selected and taken out of the page when
// Settings closes, like the other sections.
export class AccountSettings {
  constructor(dialog) {
    this.section = document.createElement('section');
    this.section.className = 'settings-section';
    this.section.id = 'settings-account';
    this.section.hidden = true;
    (dialog.querySelector('.settings-body') || dialog).append(this.section);
    this.page = mountPreactPage(this.section, AccountPage);
  }

  open() { this.page.open(); }
  clear() { this.page.clear(); }
  hasUnsavedChanges() { return this.page.hasUnsavedChanges(); }
  destroy() { this.page.destroy(); }
}
