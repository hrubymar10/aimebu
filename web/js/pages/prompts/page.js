import { mountPreactPage } from '../mount-page.js';
import { mountHost } from '../mount-host.js';
import { PromptsPage } from './prompts-page.js';

export class PromptSettings {
  constructor(dialog, projectContext) {
    this.section = mountHost({ tag: 'section', id: 'settings-prompts', className: 'settings-section', attrs: { hidden: '' }, parent: dialog.querySelector('.settings-body') || dialog }).node;
    this.page = mountPreactPage(this.section, PromptsPage);
    this.page.update({ projectContext });
  }

  open() { this.page.open(); }
  clear() { this.page.clear(); }
  hasUnsavedChanges() { return this.page.hasUnsavedChanges(); }
  destroy() { this.page.destroy(); }
}
