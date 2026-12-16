import { html } from '../../ui.js';
import { mountPreactPage } from '../mount-page.js';
import { mountHost } from '../mount-host.js';
import { UsagePage } from './usage-page.js';

// Settings → Server → Usage: the owner's and the admins' view of what every project's turns spent, with the Insights
// view under it. Drawn when the section is selected and taken out of the page when Settings closes (like the others).
export class UsageSettings {
  constructor(dialog) {
    this.section = mountHost({ tag: 'section', id: 'settings-usage', className: 'settings-section', attrs: { hidden: '' }, parent: dialog.querySelector('.settings-body') || dialog }).node;
    this.page = mountPreactPage(this.section, ({ onDirty }) => html`<${UsagePage} page=${this} onDirty=${onDirty} />`);
  }

  // The person this browser is signed in as: the Insights metric switch keys its saved choice per person.
  setUser(userID) {
    this.userID = userID;
  }

  open() { this.page.open(); }
  clear() { this.page.clear(); }
  hasUnsavedChanges() { return this.page.hasUnsavedChanges(); }
  destroy() { this.page.destroy(); }
}
