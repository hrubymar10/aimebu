import { mountPreactPage } from '../mount-page.js';
import { mountHost } from '../mount-host.js';
import { MacrosPage } from './macros-page.js';

export class MacroSettings {
  constructor(dialog) {
    this.section = mountHost({ tag: 'section', id: 'settings-macros', className: 'settings-section', attrs: { hidden: '' }, parent: dialog.querySelector('.settings-body') || dialog }).node;
    this.page = mountPreactPage(this.section, MacrosPage);
  }

  open() { this.page.open(); }
  clear() { this.page.clear(); }
  hasUnsavedChanges() { return this.page.hasUnsavedChanges(); }
  destroy() { this.page.destroy(); }
}
