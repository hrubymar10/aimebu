import { html } from '../../ui.js';
import { mountPreactPage } from '../mount-page.js';
import { KnowledgePage } from './knowledge-page.js';
import { KnowledgeStore } from './store.js';

// The toolbar's two buttons stay in index.html: this adapter is the only writer of the room button's hidden, title and label.
export class KnowledgePanel {
  constructor(projectContext, roomContext, onOpenSource) {
    this.dialog = document.querySelector('#knowledge-dialog');
    this.store = new KnowledgeStore({ projectContext, roomContext, dialog: this.dialog });
    this.taskButton = document.querySelector('#task-notes-toggle');
    this.page = mountPreactPage(this.dialog, () => html`<${KnowledgePage} store=${this.store} onClose=${() => this.dialog.close()} onOpenSource=${(roomID, messageID) => { this.dialog.close(); onOpenSource?.(roomID, messageID); }} />`);
    document.querySelector('#knowledge-toggle').onclick = () => this.openProject();
    this.taskButton.onclick = () => { const room = roomContext(); if (room?.kind === 'home') this.openProject('project', room.project_id); else this.openTask(); };
    this.dialog.addEventListener('close', () => this.store.closed());
  }

  setRoom(room) {
    const home = room?.kind === 'home';
    this.taskButton.hidden = room?.kind !== 'task' && !home;
    const label = home ? 'Project memory' : 'Task notes';
    this.taskButton.title = label; this.taskButton.ariaLabel = label;
  }

  openProject(scope, projectID) { return this.store.openProject(scope, projectID); }
  openTask() { return this.store.openTask(); }
  async openRecord(scope, scopeID, id, room, rev) {
    if (scope === 'review') return this.openReviewByID(id);
    if (scope === 'task') await this.store.openTask(room); else await this.store.openProject(scope, scope === 'project' ? scopeID : '');
    const item = this.store.data.peek()?.records?.find(record => record.id === id);
    if (rev) {
      if (item && item.can_history === false) { this.store.error.value = 'Unavailable'; return; }
      await this.store.openHistory(item || { id, scope, scope_id: scopeID }, rev);
      return;
    }
    if (item?.pending_action) { await this.store.openReview(item); return; }
    requestAnimationFrame(() => {
      const row = this.dialog.querySelector(`[data-id="${id}"]`);
      if (row) row.scrollIntoView(); else this.store.error.value = 'Unavailable';
    });
  }
  async openReviewByID(id) {
    const parts = await Promise.all(['user_profile', 'agent_shared_notes'].map(scope => this.store.fetchData(scope)));
    const item = parts.flatMap(part => part.records || []).find(record => record.id === id);
    if (!item) { await this.store.openProject('user_profile'); this.store.error.value = 'Memory proposal is no longer available'; return; }
    await this.store.openProject(item.scope);
    await this.store.openReview(item);
  }
  onEvent(event) { this.store.onEvent(event); }
  destroy() { this.store.destroy(); this.page.destroy(); }
}
