import { html, effect } from '../../ui.js';
import { mountPreactPage } from '../mount-page.js';
import { mountHost } from '../mount-host.js';
import { SettingsHeader, SettingsNav, CategoryHead } from './settings-shell.js';
import { ShellStore } from './store.js';

// `store` holds the options of the ShellStore (registry, hidden, title, prefix: see store.js; the global Settings uses the defaults) and `onCategory(category)` is
// called whenever the shown category changes (a dialog whose categories are blocks of one page shows and hides them there). `sections` maps a page name to the element its page fills; only its visibility follows the selection. The category head is made here, between the top bar
// and the pages.
export class SettingsShell {
  constructor(dialog, sections, { users, store = {}, onCategory, onSelect, onClose, onResult, onBack = () => this.store.showList(), onSubBack = () => this.store.showCategory() }) {
    this.store = new ShellStore({ users, ...store });
    onResult = onResult || (result => onSelect(this.store.registry.categoryPath(result.category)));
    const body = dialog.querySelector('.settings-body');
    this.head = body.querySelector('.settings-cat-host') || mountHost({ className: 'settings-cat-host', before: dialog.querySelector('header').nextSibling }).node;
    this.header = mountPreactPage(dialog.querySelector('header'), () => html`<${SettingsHeader} store=${this.store} onClose=${onClose} onBack=${onBack} />`);
    this.nav = mountPreactPage(dialog.querySelector('nav'), () => html`<${SettingsNav} store=${this.store} onNavigate=${onSelect} onClose=${onClose} onResult=${onResult} onBack=${onSubBack} />`);
    this.catHead = mountPreactPage(this.head, () => html`<${CategoryHead} store=${this.store} onNavigate=${onSelect} />`);
    this.stop = effect(() => {
      const current = this.store.section.value;
      dialog.dataset.section = current;
      dialog.dataset.category = this.store.category.value;
      dialog.dataset.sub = this.store.active.value;
      onCategory?.(this.store.registry.categoryById(this.store.category.value), this.store);
      dialog.dataset.view = this.store.view.value; // a phone shows the list of categories or one category (see components-extra.css)
      for (const [key, element] of Object.entries(sections)) {
        element.hidden = key !== current; element.classList.toggle('active', key === current);
        if (key === 'general') element.dataset.cat = this.store.category.value; // the General page's blocks are shared by several categories
      }
    });
  }

  destroy() { this.stop(); this.header.destroy(); this.nav.destroy(); this.catHead.destroy(); this.head.remove(); }
}
