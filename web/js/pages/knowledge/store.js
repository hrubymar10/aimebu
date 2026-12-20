import { batch, signal } from '../../ui.js';
import { request, currentUser } from '../../api.js';
import { confirmDialog } from '../../dialogs.js';
import { GLOBAL_SCOPES, SCOPE_TITLES, editable, eventTouches, recordScope, scopePath } from './model.js';

export class KnowledgeStore {
  constructor({ projectContext, roomContext, dialog }) {
    this.projectContext = projectContext;
    this.roomContext = roomContext;
    this.dialog = dialog;
    this.mode = signal('');
    this.projects = signal([]);
    this.projectID = signal('');
    this.title = signal('Memory');
    this.data = signal(null);
    this.status = signal('');
    this.error = signal('');
    this.scopeKey = signal('');
    this.review = signal(null);
    this.reviewLayout = signal('unified');
    this.reviewReason = signal('');
    this.history = signal(null);
    this.historyLayout = signal('unified');
    this.saving = signal(false);
    this.cleaning = signal(false);
    this.seq = signal(0);
    this.blocked = signal(false);
    this.room = null;
    this.shownPath = null;
    this.ticket = 0;
    this.view = 0;
    this.enabledTurn = 0;
    this.cleanTurn = 0;
    this.alive = true;
  }

  path(scope = this.mode.peek()) { return scopePath(scope, { projectID: this.projectID.peek(), roomID: this.room?.id }); }

  recordPath(item) { return `${this.path(recordScope(item, this.mode.peek()))}/${encodeURIComponent(item.id)}`; }

  deleteRecord(item) { return request(`${this.recordPath(item)}?rev=${item.rev}&scope_key=${encodeURIComponent(item.scope_id)}`, { method: 'DELETE' }); }

  viewKey() { return this.mode.peek() === 'all' ? `all:${this.projectID.peek()}` : this.path(); }

  async openProject(scope = 'all', projectID = '') {
    if (!this.alive) return;
    this.leave();
    const { projects, selectedProjectID } = this.projectContext();
    batch(() => {
      this.mode.value = scope; this.room = null; this.title.value = 'Memory';
      this.projects.value = projects;
      this.projectID.value = projects.find(project => project.id === (projectID || selectedProjectID))?.id || projects[0]?.id || '';
    });
    if (!this.dialog.open) this.dialog.showModal();
    await this.load();
  }

  async openTask(targetRoom) {
    const room = targetRoom || this.roomContext();
    if (!this.alive || !room || room.kind !== 'task') return;
    this.leave();
    this.room = room;
    batch(() => { this.mode.value = 'task'; this.title.value = `Notes · ${room.title}`; });
    if (!this.dialog.open) this.dialog.showModal();
    await this.load();
  }

  selectScope(scope) {
    this.leave();
    batch(() => { this.mode.value = scope; this.title.value = 'Memory'; });
    return this.load();
  }

  selectProject(id) { this.leave(); this.projectID.value = id; return this.load(); }

  // A new view: what was begun on the old one no longer owns the memory switch.
  leave() { this.view++; this.enabledTurn++; this.cleanTurn++; batch(() => { this.saving.value = false; this.cleaning.value = false; this.review.value = null; this.history.value = null; }); }

  async openReview(item) {
    const scope = recordScope(item, this.mode.peek());
    if (!GLOBAL_SCOPES.includes(scope)) return;
    const view = this.view, key = item.scope_id, id = item.id;
    const path = `/api/global-memory/${scope}/${encodeURIComponent(id)}/review?scope_key=${encodeURIComponent(key)}`;
    this.review.value = { open: true, loading: true, busy: false, error: '', item: null, path };
    this.reviewReason.value = '';
    try {
      const current = await request(path);
      if (this.alive && view === this.view && this.dialog.open) this.review.value = { open: true, loading: false, busy: false, error: '', item: current, path };
    } catch (failure) {
      if (this.alive && view === this.view && this.dialog.open) this.review.value = { open: true, loading: false, busy: false, error: failure.message || 'Could not load review', item: null, path };
    }
  }

  closeReview() { this.review.value = null; this.reviewReason.value = ''; }

  // The read-only history of one record: the exact snapshot named by a link, or the newest snapshot when opened from a card.
  // A revision link also loads the nearest lower recorded snapshot for the diff; a gap in the record's history is left visible.
  async openHistory(item, rev = null) {
    if (!this.alive) return;
    const scope = recordScope(item, this.mode.peek());
    const entry = { ...item, scope };
    const base = `${this.recordPath(entry)}/history`;
    const query = GLOBAL_SCOPES.includes(scope) ? `?scope_key=${encodeURIComponent(item.scope_id || (scope === 'user_profile' ? item.scope_id : 'global'))}` : '';
    const requestedRev = rev == null ? null : Number(rev);
    const view = this.view;
    this.error.value = '';
    this.review.value = null;
    this.history.value = { open: true, loading: true, error: '', item: null, previous: null, requestedRev, scope, id: item.id, revisions: [] };
    if (!this.dialog.open) this.dialog.showModal();
    try {
      if (requestedRev) {
        const [history, exact] = await Promise.all([request(`${base}${query}`), request(`${base}/${encodeURIComponent(requestedRev)}${query}`)]);
        if (!this.alive || view !== this.view || !this.dialog.open || !this.history.peek()?.open) return;
        const previous = (history.revisions || []).find(candidate => candidate.rev < requestedRev) || null;
        this.history.value = { ...this.history.peek(), loading: false, error: '', item: exact, previous, requestedRev, revisions: history.revisions || [] };
      } else {
        const history = await request(`${base}${query}`);
        if (!this.alive || view !== this.view || !this.dialog.open || !this.history.peek()?.open) return;
        const revisions = history.revisions || [];
        if (!revisions.length) { this.history.value = { ...this.history.peek(), loading: false, error: 'Unavailable', revisions: [] }; return; }
        this.history.value = { ...this.history.peek(), loading: false, error: '', item: revisions[0], previous: revisions[1] || null, requestedRev: revisions[0].rev, revisions };
      }
    } catch (failure) {
      if (!this.alive || view !== this.view || !this.dialog.open) return;
      const unavailable = failure?.status === 404 || failure?.status === 403;
      this.history.value = { ...this.history.peek(), loading: false, item: null, error: unavailable ? 'Unavailable' : (failure.message || 'Could not load history') };
    }
  }

  closeHistory() { this.history.value = null; }

  async decideReview(action) {
    const review = this.review.peek();
    if (!review?.item || review.busy) return;
    const view = this.view;
    this.review.value = { ...review, busy: true, error: '' };
    try {
      await request(review.path, { method: 'POST', body: { action, rev: review.item.rev, reason: action === 'reject' ? this.reviewReason.peek().trim() : '' } });
      if (!this.alive || view !== this.view || !this.dialog.open) return;
      this.closeReview();
      await this.load();
    } catch (failure) {
      if (!this.alive || view !== this.view || !this.dialog.open) return;
      this.review.value = { ...review, busy: false, error: failure.code === 'stale_rev' ? 'This proposal changed. Close and reopen Review to see the latest version.' : failure.message || 'Could not decide proposal' };
    }
  }

  async load() {
    if (!this.alive) return;
    const ticket = ++this.ticket, mode = this.mode.peek();
    this.error.value = '';
    const needsProject = mode === 'project' || mode === 'all';
    const path = needsProject && !this.projectID.peek() ? null : this.viewKey();
    // Refreshing what is already on screen (a mutation's echo, an event) keeps the records: blanking them would shrink the centered modal
    // and move the controls under a pointer that already targeted them.
    if (path === null || path !== this.shownPath) { this.shownPath = null; batch(() => { this.data.value = null; this.status.value = 'Loading…'; }); }
    if (!mode || (needsProject && !this.projectID.peek())) { batch(() => { this.status.value = 'Choose a project.'; this.data.value = null; this.blocked.value = true; }); return; }
    try {
      const data = await this.fetchData(mode);
      if (!this.alive || ticket !== this.ticket || !this.dialog.open) return;
      this.shownPath = path;
      batch(() => { this.data.value = data; this.blocked.value = false; this.seq.value++; });
    } catch (failure) {
      if (this.alive && ticket === this.ticket) batch(() => { this.status.value = ''; this.blocked.value = true; this.error.value = failure.message || 'Could not load memory'; });
    }
  }

  async fetchData(mode) {
    if (mode !== 'all') {
      const data = await request(this.path(mode));
      for (const item of data.records || []) { item._edit = editable(mode, data); item._cap = data.cap_bytes; }
      return data;
    }
    const scopes = ['project', ...GLOBAL_SCOPES];
    const parts = await Promise.all(scopes.map(scope => request(this.path(scope))));
    const records = parts.flatMap((part, index) => (part.records || []).map(item => ({ ...item, scope: scopes[index], _cap: part.cap_bytes, _edit: editable(scopes[index], part) })));
    return { records, enabled: parts[0].enabled, can_edit: parts.some(part => part.can_edit), cap_bytes: parts[0].cap_bytes };
  }

  // A write that is about what was on screen when it began: its refusal is not shown once the viewer has moved on. The list is read again after it worked.
  async write(send, failed) {
    if (!this.alive) return false;
    const view = this.view;
    this.error.value = '';
    try { await send(); } catch (failure) { if (this.alive && view === this.view) this.error.value = failure.message || failed; return false; }
    if (!this.alive || view !== this.view || !this.dialog.open) return false;
    await this.load();
    return true;
  }

  async changeEnabled(enabled) {
    if (!this.alive) return;
    const view = this.view, project = this.projectID.peek(), turn = ++this.enabledTurn;
    this.saving.value = true; this.error.value = '';
    try {
      await request(`/api/projects/${encodeURIComponent(project)}/memory-enabled`, { method: 'PUT', body: { enabled } });
      if (!this.alive || turn !== this.enabledTurn || view !== this.view || !this.dialog.open) return;
      this.saving.value = false;
      await this.load();
    } catch (failure) {
      if (!this.alive || turn !== this.enabledTurn) return;
      this.saving.value = false;
      if (view === this.view) { this.seq.value++; this.error.value = failure.message || 'Could not change memory setting'; }
    }
  }

  add(body) {
    const mode = this.mode.peek();
    const payload = { body };
    if (mode === 'user_profile') payload.scope_key = this.scopeKey.peek().trim() || currentUser;
    if (mode === 'agent_shared_notes') payload.scope_key = 'global';
    const path = this.path();
    return this.write(() => request(path, { method: 'POST', body: payload }), 'Could not add record');
  }

  save(item, body) {
    return this.write(() => request(this.recordPath(item), { method: 'PUT', body: { body, rev: item.rev, scope_key: item.scope_id } }), 'Could not save record');
  }

  async remove(item) {
    if (!this.alive) return;
    const view = this.view;
    if (!await confirmDialog('Delete this record?', { title: 'Delete record', confirm: 'Delete', danger: true })) return;
    if (!this.alive || view !== this.view) return;
    await this.write(() => this.deleteRecord(item), 'Could not save record');
  }

  activate(item, active) {
    return this.write(() => request(`${this.recordPath(item)}/activation`, { method: 'PUT', body: { scope_key: item.scope_id, rev: item.rev, active } }), 'Could not change activation');
  }

  // Deletes every editable record in the view, one request each so the server's per-record revision check still applies.
  async clean() {
    if (!this.alive) return;
    const view = this.view, mode = this.mode.peek();
    const targets = (this.data.peek()?.records || []).filter(item => item._edit);
    if (!targets.length) return;
    const what = mode === 'all' ? 'all visible memory records' : 'the records in this view';
    if (!await confirmDialog(`Delete ${targets.length} of ${what}? This cannot be undone.`, { title: 'Delete records', confirm: 'Delete', danger: true })) return;
    if (!this.alive || view !== this.view) return;
    const turn = ++this.cleanTurn;
    batch(() => { this.error.value = ''; this.cleaning.value = true; });
    let removed = 0, message = '';
    try {
      for (const item of targets) {
        if (!this.alive || view !== this.view) break;
        await this.deleteRecord(item);
        removed += 1;
      }
    } catch (failure) { message = `Deleted ${removed} of ${targets.length}: ${failure.message || 'could not delete record'}`; }
    if (!this.alive) return;
    if (turn === this.cleanTurn) this.cleaning.value = false;
    if (view === this.view && this.dialog.open) await this.load();
    // The read clears the error, so the account of a partial clear is set after it.
    if (message && this.alive && view === this.view) this.error.value = message;
  }

  onEvent(event) {
    if (!this.alive || !this.dialog.open) return;
    if (eventTouches(event, { mode: this.mode.peek(), projectID: this.projectID.peek(), roomID: this.room?.id })) this.load();
  }

  closed() { this.shownPath = null; if (!this.dialog.open) this.history.value = null; }

  destroy() { this.alive = false; this.ticket++; this.view++; }
}
