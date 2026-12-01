import { focusPopover, returnFocus } from './popover-focus.js';
import { html, render, effect } from './ui.js';
import { maskName } from './usage-privacy.js';
import { UsagesStore } from './pages/usages/store.js';
import { UsagesView, usagesGroup, toggleUsagesGroup } from './pages/usages/usages-view.js';

// A glanceable overview of every configured provider and profile, so usage can be checked
// without opening Settings. Like v1's panel it is view-only apart from Refresh and switching the active profile: management stays in Settings → Usages.
// It draws the Usages page's own view (read-only) from a store of the panel's own.

// What a failed action says goes above the view, as on the Usages page.
function PanelView({ store, openSettings }) {
  return html`<p class="error usages-popover-error" role="alert">${store.error.value}</p><${UsagesView} store=${store} readOnly openSettings=${openSettings} />`;
}

export class UsagesPopover {
  // canChange says whether this person may change usages (the owner): an admin reads them, and the refresh, which asks the providers again, is the owner's.
  constructor(source, openSettings, canChange = () => true) {
    this.source = source; this.openSettings = openSettings; this.canChange = canChange;
    this.toggle = document.querySelector('#usages-toggle');
    this.popover = document.querySelector('#usages-popover');
    // The panel is a column of the chat, not a floating popover: it sits where the members column is.
    this.chat = document.querySelector('.chat'); this.chat.append(this.popover);
    this.body = this.popover.querySelector('.usages-popover-body'); this.body.classList.add('usages-popover-alt');
    this.ticket = 0;
    // A switcher that cannot be read (no switcher, a 503) counts as none, so the figures still show.
    const altSource = Object.create(source); altSource.switcher = () => Promise.resolve(source.switcher?.()).catch(() => null);
    this.store = new UsagesStore({ source: altSource, section: this.body, isOpen: () => !this.popover.hidden, isShown: () => !this.popover.hidden });
    this.toggle.setAttribute('aria-haspopup', 'dialog'); this.toggle.setAttribute('aria-expanded', 'false');
    this.toggle.onclick = event => { event.stopPropagation(); if (this.popover.hidden) this.open(); else this.close(); };
    this.refreshButton = this.popover.querySelector('.usages-popover-refresh');
    this.refreshButton.onclick = () => this.refresh();
    // Cooldown and failure hints from Refresh live outside the body, which a reload replaces.
    this.statusHost = this.popover.querySelector('#usages-popover-status-host');
    this.statusText = ''; this.drawStatus();
    // The header's group button drives the view's one shared group-by choice.
    this.groupButton = this.popover.querySelector('.usages-popover-group');
    effect(() => this.syncGroupButton(usagesGroup.value));
    this.groupButton.onclick = () => toggleUsagesGroup();
    this.popover.querySelector('.usages-popover-close').onclick = () => { this.close(); this.toggle.focus(); };
    document.addEventListener('keydown', event => { if (event.key === 'Escape' && !this.popover.hidden) { this.close(); this.toggle.focus(); } });
  }
  // Nothing of what was drawn stays after a sign-out: the tiles, the cached usage, switcher state and credential tokens.
  drawStatus() { render(html`<p class="usages-popover-note usages-popover-status" role="status" hidden=${!this.statusText}>${this.statusText}</p>`, this.statusHost); this.status = this.statusHost.querySelector('.usages-popover-status'); }
  reset() { this.store.forget(); render(null, this.body); this.ticket++; this.statusText = ''; this.drawStatus(); }
  open() { this.syncRefresh(); this.statusText = ''; this.drawStatus(); this.popover.hidden = false; this.chat.classList.add('usages-open'); this.toggle.setAttribute('aria-expanded', 'true'); focusPopover(this.popover); return this.load(); }
  // Open the panel unless it already is (a second call must not toggle it shut); the load is refreshed either way.
  // With a target ({provider, profile}: what a usage alert names) it then scrolls to that profile's row and focuses it.
  async show(target) {
    await (this.popover.hidden ? this.open() : this.load());
    const ticket = this.ticket;
    if (target && !this.popover.hidden) await this.focusProfile(target, ticket);
  }
  // The view draws a frame after the load, so wait for the row (up to about a second) rather than assume it is there.
  async focusProfile({ provider, profile }, ticket = this.ticket) {
    for (let attempt = 0; attempt < 60; attempt++) {
      if (this.popover.hidden || ticket !== this.ticket) return;
      const tile = [...this.body.querySelectorAll('[data-provider]')].find(node => node.dataset.provider === provider);
      const row = tile && [...tile.querySelectorAll('[data-profile]')].find(node => node.dataset.profile === maskName(profile || 'local'));
      if (row) {
        row.tabIndex = -1; row.scrollIntoView?.({ block: 'center' }); row.focus({ preventScroll: true });
        await new Promise(resolve => requestAnimationFrame(resolve));
        // A redraw that replaced the row takes the focus with it: look again until it stays.
        if (document.activeElement === row && row.isConnected) return;
        continue;
      }
      await new Promise(resolve => requestAnimationFrame(resolve));
    }
  }
  close() { this.ticket++; returnFocus(this.popover, this.toggle); this.popover.hidden = true; this.chat.classList.remove('usages-open'); this.toggle.setAttribute('aria-expanded', 'false'); }
  // Ask the server to fetch fresh snapshots (rate limited to one forced refresh per cooldown
  // window, shared with Settings), then re-read the overview the usual way.
  syncRefresh() { const allowed = !!this.canChange(); this.refreshButton.disabled = !allowed; this.refreshButton.title = allowed ? 'Refresh usages' : 'Only the owner can refresh usages'; }
  async refresh() {
    if (this.refreshButton.disabled) return;
    const ticket = this.ticket;
    this.refreshButton.disabled = true; this.statusText = ''; this.drawStatus();
    try {
      try { await this.source.refresh(); }
      catch (error) {
        if (ticket !== this.ticket) return;
        this.statusText = error.status === 429 && error.retryAfter ? `Refreshed moments ago; try again in ${error.retryAfter}s` : error.message || 'Refresh failed';
        this.drawStatus();
      }
      if (ticket !== this.ticket) return;
      await this.load();
    }
    finally { if (!this.popover.hidden) this.syncRefresh(); }
  }
  // Live push from the event stream: re-read in place while the popover is open. A closed
  // popover loads fresh on its next open, so there is nothing to keep current.
  // The store holds a push while an input has focus, instead of redrawing it.
  changed() {
    if (this.popover.hidden) return;
    this.store.owner.value = !!this.canChange(); this.store.changed();
  }
  async load() {
    const ticket = ++this.ticket;
    this.store.owner.value = !!this.canChange();
    try {
      await this.store.load();
      if (ticket !== this.ticket) return;
      this.store.setError('');
      render(html`<${PanelView} store=${this.store} openSettings=${() => { this.close(); this.openSettings(); }} />`, this.body);
    } catch (error) {
      if (ticket === this.ticket) { render(html`<p class="usages-popover-note">${error.status === 403 ? 'Usage details are limited to the instance owner.' : error.message || 'Could not load usage snapshots'}</p>`, this.body); }
    }
  }
  syncGroupButton(group) {
    const activeFirst = group === 'active', label = activeFirst ? 'Group usages by provider' : 'Show active profiles first';
    this.groupButton.classList.toggle('active', activeFirst); this.groupButton.setAttribute('aria-pressed', String(activeFirst)); this.groupButton.setAttribute('aria-label', label); this.groupButton.title = label;
  }
}
