import { html, render } from './ui.js';
import { IconButton } from './components/icon-button.js';
import { Lazy, bridgeClick, whenIdle, lazySession, reportChunkFailure } from './lazy.js';
import { request } from './api.js';

// What app.js holds in place of the screens that are lazily fetched chunks: Knowledge, the project handbook, Health, and Onboarding. (The sign-in page is in the entry: a signed-out page must always be able to draw.)
// Each keeps the few things that must be there at once (a button, its visibility, a flag the app reads) and queues the calls made before the chunk
// arrives, replaying them when the object is made (see lazy.js). Each chunk is fetched when the browser is idle after the first paint, or at once when
// the screen is used, whichever comes first.

export class LazyKnowledge {
  constructor(projectContext, roomContext, onOpenSource) {
    this.lazy = new Lazy(() => import('./pages/knowledge/page.js').then(module => new module.KnowledgePanel(projectContext, roomContext, onOpenSource)), 'knowledge');
    this.taskButton = document.querySelector('#task-notes-toggle');
    bridgeClick(document.querySelector('#knowledge-toggle'), this.lazy);
    bridgeClick(this.taskButton, this.lazy);
    this.setRoom(null);
  }
  // The task-notes button follows the room at once (the panel does the same once it is there).
  setRoom(room) {
    const home = room?.kind === 'home';
    this.taskButton.hidden = room?.kind !== 'task' && !home;
    const label = home ? 'Project memory' : 'Task notes';
    this.taskButton.title = label; this.taskButton.ariaLabel = label;
    this.lazy.run(panel => panel.setRoom(room), { key: 'room', load: false });
  }
  openProject(...args) { return this.lazy.run(panel => panel.openProject(...args)); }
  openTask() { return this.lazy.run(panel => panel.openTask()); }
  openRecord(...args) { return this.lazy.run(panel => panel.openRecord(...args)); }
  // An event only matters to a panel that is showing something, and one that is not loaded shows nothing.
  onEvent(event) { this.lazy.instance?.onEvent(event); }
}

export class LazyHandbook {
  constructor(projectName) {
    this.lazy = new Lazy(() => import('./pages/project/handbook-view.js').then(module => new module.HandbookView(projectName, this.button)), 'handbook');
    this.host = document.querySelector('#room-handbook-host');
    this.renderButton(false);
    this.button = this.host.querySelector('#room-handbook');
  }
  // The click opens through the lazy (loading the chunk when needed, replaying the queued setRoom first, so the view knows its room); the
  // button's hidden state is this render, and the view never writes on the button.
  open() { void this.lazy.load().then(view => view.open()).catch(error => reportChunkFailure(error, 'handbook')); }
  renderButton(visible) { render(html`<${IconButton} name="book-open" label="Project handbook" id="room-handbook" className="quiet" hidden=${!visible} onClick=${() => this.open()} />`, this.host); }
  setRoom(room) {
    this.renderButton(room?.kind === 'home');
    this.lazy.run(view => view.setRoom(room), { key: 'room', load: false });
  }
}

export class LazyHealth {
  constructor(make) {
    this.lazy = new Lazy(make, 'health');
    this.ticketValue = 0;
    bridgeClick(document.querySelector('#health-toggle'), this.lazy);
  }
  get ticket() { return this.lazy.instance ? this.lazy.instance.ticket : this.ticketValue; }
  set ticket(value) { this.ticketValue = value; if (this.lazy.instance) this.lazy.instance.ticket = value; }
  // The refreshes are the app's own (a timer, a stream event, sign-in): a chunk that cannot be fetched is not told to the person, only the toggle is.
  refresh() { return this.lazy.run(health => health.refresh(), { key: 'refresh', background: true }); }
  refreshLimits() { return this.lazy.run(health => health.refreshLimits(), { key: 'limits', background: true }); }
  schedule() { this.lazy.run(health => health.schedule(), { key: 'schedule', background: true }); }
  // Closing what was never opened is nothing to do.
  setOpen(open) { if (this.lazy.instance) this.lazy.instance.setOpen(open); }
}

// The empty-pool popup (pages/pool-gaps/): a body-level Preact root opened by the login-time check and the pool_gap_detected event. The
// login-time check asks the server first and imports the panel only when there is something to show, so a sign-in on a server with no gap
// fetches no pool-gaps chunk.
export class LazyPoolGaps {
  checkTicket = 0;
  constructor(mayEdit, blocked) { this.lazy = new Lazy(() => import('./pages/pool-gaps/page.js').then(module => new module.PoolGaps({ mayEdit, blocked })), 'pool-gaps'); }
  async check() {
    const ticket = ++this.checkTicket;
    let gaps = 0;
    try { gaps = ((await request('/api/pool-gaps')) || []).length; } catch { return; }
    if (ticket !== this.checkTicket || !gaps) return;
    this.lazy.run(panel => panel.check());
  }
  // Closing what was never opened is nothing to do: the offer's card only ever needs to put an open popup off, so the chunk is not
  // fetched for a yield alone.
  yield() { if (this.lazy.instance) this.lazy.run(panel => panel.yield()); }
  preload() { void this.lazy.load().catch(() => {}); }
}

export class LazyOnboarding {
  constructor(options) {
    this.lazy = new Lazy(() => import('./pages/onboarding/page.js').then(module => new module.Onboarding(options)), 'onboarding');
  }
  get open() { return !!this.lazy.instance?.open; }
  show() { this.lazy.run(onboarding => onboarding.show()); }
  // Starts fetching the chunk for an offer that is about to be made (the harness setup asks the server first): the card then appears as soon as it did when
  // it was part of the page, and not a fetch later. A failure is the offer's own to report, when it is made.
  preload() { void this.lazy.load().catch(() => {}); }
  // Closing also drops an open that was queued: the card must not appear for a session that ended.
  close() { this.lazy.pending.clear(); this.lazy.instance?.close(); }
  showHarnesses(mode) { const session = lazySession(); return this.lazy.load().then(onboarding => (session === lazySession() ? onboarding.showHarnesses(mode) : undefined)); }
}

// Fetches the chunks a signed-in session is likely to open, one after the other, when the browser is idle (Settings, and the screens of the toolbar).
// window.__prefetchChainDone is set once the last importer has started: the bundle-page test counts the scripts the page fetched and must not
// race this chain (a page script of the test's own reading nothing is all it needs to know).
export function prefetchWhenIdle(importers) {
  const next = () => { const importer = importers.shift(); if (importer) { void importer().catch(() => {}).finally(() => { if (!importers.length) globalThis.__prefetchChainDone = true; whenIdle(next); }); } else { globalThis.__prefetchChainDone = true; } };
  whenIdle(next);
}
