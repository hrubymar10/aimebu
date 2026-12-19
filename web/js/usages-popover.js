import { focusPopover, returnFocus } from './popover-focus.js';
import { claimPopover, closePopover, releasePopover } from './popover-owner.js';
import { createPortal, html, render, signal } from './ui.js';
import { maskName } from './usage-privacy.js';
import { UsagesStore } from './pages/usages/store.js';
import { lazyComponent } from './lazy.js';

// A glanceable overview of every configured provider and profile, so usage can be checked
// without opening Settings. Like v1's panel it is view-only apart from Refresh and switching the active profile: management stays in Settings → Usages.
// It draws the Usages page's own view (read-only) from a store of the panel's own. The whole panel — the toggle, the popover with its header
// toolbar, the status note and the body — is Preact: the toggle renders into its static host span, the popover is a portal into the chat
// column (a direct child, where the members column stands); its open state is the popover's own hidden attribute, which the
// layout CSS reads with :has().

// The panel's heavy half (the view and the group button) is a lazily fetched chunk shared with the Settings dialog: the slots draw
// nothing until it has arrived, and the body waits for its load anyway.
const GroupSlot = lazyComponent(() => import('./usages-panel.js').then(module => module.GroupButton), 'usages-panel');
const BodySlot = lazyComponent(() => import('./usages-panel.js').then(module => module.BodyView), 'usages-panel');

function ToggleButton({ owner }) {
  return html`<button id="usages-toggle" class="btn-icon" type="button" title="Usages" aria-label="Usages" aria-haspopup="dialog" aria-expanded=${String(owner.shown.value)} onClick=${event => { event.stopPropagation(); owner.shown.peek() ? owner.close() : owner.open(); }}><svg width="17" height="17" viewBox="0 0 24 24" fill="none" aria-hidden="true"><path d="M4 19V5" stroke="currentColor" stroke-width="2" stroke-linecap="round"/><path d="M9 19V9" stroke="currentColor" stroke-width="2" stroke-linecap="round"/><path d="M14 19V3" stroke="currentColor" stroke-width="2" stroke-linecap="round"/><path d="M19 19v-7" stroke="currentColor" stroke-width="2" stroke-linecap="round"/></svg></button>`;
}

function PopoverView({ owner }) {
  const open = owner.shown.value, status = owner.status.value, allowed = owner.refreshAllowed.value, bodyError = owner.bodyError.value;
  // The popover is a portal into the chat column (a direct child, where the members column stands), while its vnodes stay in the tree
  // this module renders: Preact owns it, and the chat keeps its own children.
  return createPortal(html`<div id="usages-popover" class="usages-popover popover-panel popover-panel-sheet" role="dialog" aria-label="Usages overview" hidden=${!open}>
    <header><button class="usages-popover-close usages-tool btn-icon quiet" type="button" aria-label="Close usages" title="Close usages" onClick=${() => { owner.close(); owner.toggle.focus(); }}><span class="icon-mask icon-mask-close" aria-hidden="true"></span></button><button class="usages-popover-refresh usages-tool btn-icon quiet" type="button" aria-label="Refresh usages" title=${allowed ? 'Refresh usages' : 'Only the owner can refresh usages'} disabled=${!allowed} onClick=${() => owner.refresh()}><span class="usages-refresh-glyph" aria-hidden="true"></span></button><${GroupSlot} /><strong>Usages</strong></header>
    <p class="usages-popover-note usages-popover-status" role="status" hidden=${!status}>${status}</p>
    <div class="usages-popover-body usages-popover-alt">${bodyError ? html`<p class="usages-popover-note">${bodyError}</p>` : html`<${BodySlot} store=${owner.store} openSettings=${() => { owner.close(); owner.openSettings(); }} />`}</div>
  </div>`, owner.chat);
}

export class UsagesPopover {
  // canChange says whether this person may change usages (the owner): an admin reads them, and the refresh, which asks the providers again, is the owner's.
  // `options` (tests only) names the chat column and the toggle's host, when the page they live in is not the app's own.
  constructor(source, openSettings, canChange = () => true, options = null) {
    this.source = source; this.openSettings = openSettings; this.canChange = canChange;
    this.shown = signal(false); this.status = signal(''); this.refreshAllowed = signal(true); this.bodyError = signal('');
    // The panel is a column of the chat, not a floating popover: it sits where the members column is.
    // In the real page these are the app's own; the panels a test makes can hand theirs in.
    this.chat = options?.chat || document.querySelector('.chat');
    this.toggleHost = options?.toggleHost || document.querySelector('#usages-toggle-host');
    this.ticket = 0;
    const owner = this;
    this.handle = {
      get anchor() { return owner.toggle; },
      contains: node => !!owner.popover?.contains(node),
      close: restoreFocus => { owner.closeFromOwner(restoreFocus); },
    };
    // A switcher that cannot be read (no switcher, a 503) counts as none, so the figures still show.
    const altSource = Object.create(source); altSource.switcher = () => Promise.resolve(source.switcher?.()).catch(() => null);
    // The store first: the views read it on their first draw. The body element exists only once the popover has rendered,
    // so the store's section is pointed at it right after (the store reads its section at call time, not capture time).
    this.store = new UsagesStore({ source: altSource, section: null, isOpen: () => this.shown.peek(), isShown: () => this.shown.peek() });
    render(html`<${ToggleButton} owner=${this} />`, this.toggleHost);
    render(html`<${PopoverView} owner=${this} />`, this.chat);
    this.store.section = this.body;
    document.addEventListener('keydown', event => { if (event.key === 'Escape' && this.shown.peek()) { this.close(); this.toggle.focus(); } });
  }
  get popover() { return this.chat.querySelector('#usages-popover'); }
  get body() { return this.chat.querySelector('.usages-popover-body'); }
  get toggle() { return this.toggleHost.querySelector('#usages-toggle'); }
  // The header's refresh button (its state is the view's; the tests and the refresh flow read the element).
  get refreshButton() { return this.chat.querySelector('.usages-popover-refresh'); }
  syncRefresh() { this.refreshAllowed.value = !!this.canChange(); }
  // Nothing of what was drawn stays after a sign-out: the tiles, the cached usage, switcher state and credential tokens.
  reset() { this.store.forget(); this.bodyError.value = ''; this.status.value = ''; this.ticket++; }
  open() {
    claimPopover(this.handle);
    this.syncRefresh(); this.status.value = ''; this.bodyError.value = ''; this.shown.value = true;
    // The portal draws the popover after the signal change (next microtask/frame); focus it once it exists.
    const load = this.load();
    requestAnimationFrame(() => { if (this.shown.peek()) focusPopover(this.popover); });
    return load;
  }
  // Open the panel unless it already is (a second call must not toggle it shut); the load is refreshed either way.
  // With a target ({provider, profile}: what a usage alert names) it then scrolls to that profile's row and focuses it.
  async show(target) {
    await (this.shown.peek() ? this.load() : this.open());
    const ticket = this.ticket;
    if (target && this.shown.peek()) await this.focusProfile(target, ticket);
  }
  // The view draws a frame after the load, so wait for the row (up to about a second) rather than assume it is there.
  async focusProfile({ provider, profile }, ticket = this.ticket) {
    for (let attempt = 0; attempt < 60; attempt++) {
      if (!this.shown.peek() || ticket !== this.ticket) return;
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
  close(restoreFocus = true) { closePopover(this.handle, restoreFocus); }
  closeFromOwner(restoreFocus) {
    if (!this.shown.peek()) { releasePopover(this.handle); return; }
    this.ticket++;
    if (restoreFocus) returnFocus(this.popover, this.toggle);
    this.shown.value = false;
    releasePopover(this.handle);
  }
  // Ask the server to fetch fresh snapshots (rate limited to one forced refresh per cooldown
  // window, shared with Settings), then re-read the overview the usual way.
  async refresh() {
    if (this.refreshButton.disabled) return;
    const ticket = this.ticket;
    this.refreshAllowed.value = false; this.status.value = '';
    try {
      try { await this.source.refresh(); }
      catch (error) {
        if (ticket !== this.ticket) return;
        this.status.value = error.status === 429 && error.retryAfter ? `Refreshed moments ago; try again in ${error.retryAfter}s` : error.message || 'Refresh failed';
      }
      if (ticket !== this.ticket) return;
      await this.load();
    }
    finally { if (this.shown.peek()) this.syncRefresh(); }
  }
  // Live push from the event stream: re-read in place while the popover is open. A closed
  // popover loads fresh on its next open, so there is nothing to keep current.
  // The store holds a push while an input has focus, instead of redrawing it.
  changed() {
    if (!this.shown.peek()) return;
    this.store.owner.value = !!this.canChange(); this.store.changed();
  }
  async load() {
    const ticket = ++this.ticket;
    this.store.owner.value = !!this.canChange();
    try {
      await this.store.load();
      if (ticket !== this.ticket) return;
      this.store.setError('');
      this.bodyError.value = '';
    } catch (error) {
      if (ticket === this.ticket) this.bodyError.value = error.status === 403 ? 'Usage details are limited to the instance owner.' : error.message || 'Could not load usage snapshots';
    }
  }
}
