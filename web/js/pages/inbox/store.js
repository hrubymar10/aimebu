import { batch, signal } from '../../ui.js';
import { uuid } from '../../uuid.js';
import { FLASH_MS } from '../../flash-ms.js';
import { resolvedItems, usageAlertSeenKey, storedUsageAlertIDs, nextUsageAlertIDs } from './model.js';
import { currentUser } from '../../api.js';

// `source` stays the one place requests and mutations go through.
export class InboxStore {
  constructor({ source, projects, rooms, notifications, onItems }) {
    this.source = source; this.projects = projects; this.rooms = rooms; this.notifications = notifications; this.onItems = onItems;
    this.items = signal(undefined);
    this.error = signal('');
    this.pending = signal(new Set());
    this.bulkBusy = signal(false);
    // The recovery cards the person ticked for a bulk Retry; pruned on every refresh, so a resolved item never stays selected.
    this.selected = signal(new Set());
    this.openUsages = signal(null);
    // The usage snapshot a usage alert card draws its window from; `usageList` (set by the app) reads it, and it is read only while a usage alert is open.
    this.usages = signal(null);
    // The id of the card a jump asked to highlight, or '' (the row reads it for its `message-flash` class).
    this.flashID = signal('');
    this.usageList = null; this.usageSeq = 0;
    this.keys = new Map();
    this.requestSeq = 0;
    this.generation = 0;
    this.alive = true;
  }

  // A mutation belongs to the view as it was when it began: a reset or a destroy ends it.
  owns(generation) { return this.alive && generation === this.generation; }

  setError(message) { this.error.value = message; }

  setPending(id, on) { const next = new Set(this.pending.peek()); if (on) next.add(id); else next.delete(id); this.pending.value = next; }

  async refresh({ notify = true } = {}) {
    if (!this.alive) return;
    const ticket = ++this.requestSeq;
    const entries = await this.source.list();
    if (!this.alive || ticket !== this.requestSeq) return;
    // The Inbox is the open rows (its list and its badge count); a superseded ask is not over, so it leaves the Inbox and keeps its answer
    // controls in the chat, which is why every row goes on to the page that draws them. An attention item outside the home room (inbox_hidden) is
    // the same: counted and listed nowhere in the Inbox, answerable in its chat.
    const items = entries.filter(item => item.state === 'open' && !item.inbox_hidden);
    const previous = this.items.peek() && new Set(this.items.peek().map(item => item.id));
    // Usage alerts are deduplicated by their stable server ID in memory for this page session, independent of the bounded persisted
    // history: a guard can hide open alerts and release them later, more than 100 unchanged open alerts must not overflow the cache,
    // and a silent read learns IDs already on screen. The persisted list (newest 100 per user and server) only spans reloads; another
    // tab, user or server starts fresh, and a new ID (escalation, reset cycle or account) speaks. Identity is never display text.
    const usageKey = usageAlertSeenKey(currentUser, globalThis.location?.origin || '');
    const usageSeen = this.loadUsageAlertSeen(usageKey);
    const freshUsage = items.filter(item => item.kind === 'usage_alert' && !usageSeen.all.has(item.id));
    const freshUsageIDs = new Set(freshUsage.map(item => item.id));
    batch(() => {
      this.items.value = items;
      const ids = new Set(entries.map(item => item.id));
      const stale = [...this.pending.peek()].filter(id => !ids.has(id));
      if (stale.length) { const next = new Set(this.pending.peek()); for (const id of stale) { next.delete(id); this.keys.delete(id); } this.pending.value = next; }
      // Selection follows the list: an item that is gone (resolved, changed hands) loses its tick.
      const openIDs = new Set(items.map(item => item.id));
      const selected = this.selected.peek();
      const gone = [...selected].filter(id => !openIDs.has(id));
      if (gone.length) this.selected.value = new Set([...selected].filter(id => openIDs.has(id)));
    });
    this.onItems?.(entries);
    void this.loadUsages(items);
    if (freshUsage.length) {
      const freshIDs = freshUsage.map(item => item.id);
      for (const id of freshIDs) usageSeen.all.add(id);
      const next = nextUsageAlertIDs(usageSeen.ids, freshIDs);
      usageSeen.ids = next;
      try { globalThis.sessionStorage?.setItem(usageKey, JSON.stringify(next)); } catch { /* private mode or full storage: keep the in-memory set */ }
    }
    if (notify) {
      const arrived = items.filter(item => item.kind === 'usage_alert' ? freshUsageIDs.has(item.id) : previous && !previous.has(item.id));
      if (previous || arrived.length) this.notifications?.arrived?.(arrived, this.projects, this.rooms);
    }
    // A `notice` row (a usage window reset) is good news, not a task: never in the Inbox, it is shown once as a toast when it first appears.
    // The first read only learns what is already there, so a reload does not repeat an old notice. A silent read after the first (a
    // reconnect resync, a snapshot_required one) leaves what was learned alone, so a notice it had not shown is not consumed unseen: the
    // next notifying read still shows it. Only the silent snapshot refresh is silent about Inbox items, not about notices.
    const notices = entries.filter(item => item.state === 'notice');
    if (notify && this.noticed) for (const item of notices) if (!this.noticed.has(item.id)) this.notifications?.notice?.(item);
    if (notify || !this.noticed) this.noticed = new Set([...(this.noticed || []), ...notices.map(item => item.id)]);
  }

  // The seen usage-alert IDs for one user and server: every ID seen in this page session stays in `all`, while `ids` is the
  // bounded list persisted to sessionStorage (newest 100) and reloaded by a new page. Other tabs have their own storage.
  loadUsageAlertSeen(key) {
    if (this.usageSeen?.key === key) return this.usageSeen;
    let ids = [];
    try { ids = storedUsageAlertIDs(globalThis.sessionStorage?.getItem(key)); } catch { ids = []; }
    this.usageSeen = { key, ids, all: new Set(ids) };
    return this.usageSeen;
  }

  // The chart in a usage alert card follows the usage data: read it while such a card is open, and again when the live push says it changed.
  // A failed read (no data, no rights) leaves no snapshot, and the card draws no chart. The no-alert early return bumps the read's
  // ticket too, so a read that began while an alert was still up cannot write its snapshot back after the alert is gone — the next
  // alert would draw that stale snapshot as the state now.
  async loadUsages(items = this.items.peek()) {
    if (!this.alive || !this.usageList) return;
    if (!items?.some(item => item.kind === 'usage_alert' && item.window)) { this.usageSeq++; if (this.usages.peek()) this.usages.value = null; return; }
    const ticket = ++this.usageSeq, generation = this.generation;
    try {
      const snapshot = await this.usageList();
      if (this.owns(generation) && ticket === this.usageSeq) this.usages.value = snapshot;
    } catch { if (this.owns(generation) && ticket === this.usageSeq) this.usages.value = null; }
  }

  reset() {
    this.requestSeq++; this.generation++;
    batch(() => { this.items.value = undefined; this.pending.value = new Set(); this.bulkBusy.value = false; this.error.value = ''; this.selected.value = new Set(); });
    this.keys.clear(); this.noticed = undefined; this.usageSeen = undefined; this.usageSeq++; this.usages.value = null;
    this.onItems?.([]);
  }

  // One tick per card, moved by the checkbox on the card's header row.
  toggleSelect(id, on) { const next = new Set(this.selected.peek()); if (on) next.add(id); else next.delete(id); this.selected.value = next; }

  clearSelected() { this.selected.value = new Set(); }

  // One Retry after another over the chosen items, each with its own idempotency key and revision, then one refresh. The first
  // failure is shown; the items before it stay decided, and the rest of the run still goes out, so a mid-run refusal does not
  // silently drop the remainder. A stale revision drops the failed item's cached key, so the next run sends a fresh one over the
  // refreshed revision (a reused key is refused).
  async retrySelected(ids) {
    const chosen = (this.items.peek() || []).filter(item => ids.includes(item.id));
    if (!this.alive || !chosen.length || this.bulkBusy.peek()) return;
    const generation = this.generation;
    batch(() => { this.setError(''); this.bulkBusy.value = true; });
    let failure = null;
    try {
      for (const item of chosen) {
        if (!this.owns(generation)) return;
        const key = this.attempt(item.id, 'retry');
        try { await this.source.decision(item.id, 'retry', key, item.rev); this.keys.delete(item.id); }
        catch (caught) { failure ||= caught; if (caught.code === 'stale_rev') this.keys.delete(item.id); }
      }
    } finally { if (this.alive) this.bulkBusy.value = false; }
    if (!this.owns(generation)) return;
    if (failure) this.setError(failure.code === 'stale_rev' ? 'This item changed, reload item.' : failure.message);
    this.clearSelected();
    await this.refresh({ notify: false });
  }

  // One attempt per item and value: the same answer sent again keeps its idempotency key.
  attempt(id, value) {
    let attempt = this.keys.get(id);
    if (!attempt || attempt.value !== value) { attempt = { value, key: uuid() }; this.keys.set(id, attempt); }
    return attempt.key;
  }

  async answer(item, value) {
    // Every refusal below answers false, never undefined: the controls treat only true as sent, so a refused send
    // clears their local pending and keeps the draft instead of leaving them locked (the already-pending guard stays).
    if (!this.alive || !value) return false;
    this.setError('');
    if (this.pending.peek().has(item.id)) return false;
    this.setPending(item.id, true);
    const key = this.attempt(item.id, value), generation = this.generation;
    try { await this.source.answer(item.id, value, key, item.rev); }
    catch (failure) { if (this.owns(generation)) { this.setError(failure.message); this.setPending(item.id, false); } return false; }
    if (!this.owns(generation)) return false;
    this.keys.delete(item.id);
    // A failed post-mutation refresh must not leave the item pending: the release runs whichever way the refresh ends.
    try { await this.refresh(); } finally { this.setPending(item.id, false); }
    return true;
  }

  async decide(item, choice) {
    if (!this.alive) return;
    this.setError('');
    if (this.pending.peek().has(item.id)) return;
    this.setPending(item.id, true);
    const key = this.attempt(item.id, choice), generation = this.generation;
    try { await this.source.decision(item.id, choice, key, item.rev); }
    catch (failure) {
      if (!this.owns(generation)) return;
      this.setError(failure.code === 'stale_rev' ? 'This item changed, reload item.' : failure.message);
      this.setPending(item.id, false);
      if (failure.code === 'stale_rev') { this.keys.delete(item.id); await this.refresh(); }
      return;
    }
    if (!this.owns(generation)) return;
    this.keys.delete(item.id);
    await this.refresh();
  }

  async dismiss(item) {
    if (!this.alive) return;
    this.setError('');
    if (this.pending.peek().has(item.id)) return;
    this.setPending(item.id, true);
    const generation = this.generation;
    try { await this.source.dismiss(item.id, item.rev); }
    catch (failure) { if (this.owns(generation)) { this.setError(failure.message); this.setPending(item.id, false); } return; }
    // The dismissal is done: release the item's pending flag and its cached idempotency key (a stale key of a failed
    // answer must not survive the item) before the refresh, so a failed or lost refresh cannot leave the row locked.
    if (this.owns(generation)) { this.setPending(item.id, false); this.keys.delete(item.id); await this.refresh(); }
  }

  async dismissResolved() {
    const items = resolvedItems(this.items.peek());
    if (!this.alive || !items.length || this.bulkBusy.peek()) return;
    const generation = this.generation;
    batch(() => { this.setError(''); this.bulkBusy.value = true; });
    try { for (const item of items) { if (!this.owns(generation)) return; await this.source.dismiss(item.id, item.rev); } }
    catch (failure) { if (this.owns(generation)) this.setError(failure.message); }
    if (!this.owns(generation)) { if (this.alive) this.bulkBusy.value = false; return; }
    this.bulkBusy.value = false;
    await this.refresh({ notify: false });
  }

  // Highlights one card for the flash animation's length; a repeat on the same card restarts the animation (a frame without the class first).
  // Per call a timer of its own, the previous one left running: the second of two flashes within FLASH_MS ends at the FIRST
  // timer's deadline, as the hand-patched code did (app.js removed the class, forced a reflow, re-added it and set a
  // timer that removed it, never clearing the previous one). The restart frame stays.
  flash(id) {
    if (this.flashID.peek() === id) { this.flashID.value = ''; requestAnimationFrame(() => { if (this.alive) this.flashID.value = id; }); }
    else this.flashID.value = id;
    setTimeout(() => { if (this.flashID.peek() === id) this.flashID.value = ''; }, FLASH_MS);
  }

  destroy() { this.alive = false; this.requestSeq++; this.generation++; }
}
