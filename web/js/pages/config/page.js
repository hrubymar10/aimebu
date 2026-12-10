import { mountPreactPage } from '../mount-page.js';
import { mountHost } from '../mount-host.js';
import { ConfigPage } from './config-page.js';

// Settings -> Config file: the owner's config.toml, one row per file-backed
// setting with its effective value and source. Drawn when the section is
// selected and taken out of the page when Settings closes (unless it holds an
// unsaved change), like the other sections.
export class ConfigSettings {
  constructor(dialog) {
    this.section = mountHost({ tag: 'section', id: 'settings-config', className: 'settings-section', attrs: { hidden: '' }, parent: dialog.querySelector('.settings-body') || dialog }).node;
    this.page = mountPreactPage(this.section, ConfigPage);
  }

  open() { this.page.open(); }
  clear() { this.page.clear(); }
  hasUnsavedChanges() { return this.page.hasUnsavedChanges(); }
  destroy() { this.page.destroy(); }
}
