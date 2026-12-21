import { signal } from '../../ui.js';

// v1's phone navigation: a bottom bar with Rooms, Chat and Agents. It drives the drawers the phone layout already has (the rooms drawer, the members
// drawer, the Inbox view) through their own buttons, which stay in the page but are not shown on a phone, so there is one way to open each and no
// second state to keep in step.
const PHONE = '(max-width: 700px)';
export const TABS = [['rooms', 'Rooms'], ['chat', 'Chat'], ['agents', 'Agents']];

export class MobileTabsStore {
  constructor({ app, agentsPanel, inboxView }) {
    this.app = app; this.agentsPanel = agentsPanel;
    this.current = signal('');
    this.sync();
    this.observer = new MutationObserver(() => this.sync());
    this.observer.observe(app, { attributes: true, attributeFilter: ['class'] });
    this.observer.observe(agentsPanel, { attributes: true, attributeFilter: ['class'] });
    // The Inbox view's own hidden changes with the class the app carries; watching both means the tabs clear however one browser
    // batches the two writes (Safari kept Chat highlighted with the Inbox open, the beta.4 review's C15).
    inboxView && this.observer.observe(inboxView, { attributes: true, attributeFilter: ['hidden'] });
  }

  // Without a selected room a phone shows the room list (or the empty no-room card), never a chat or members pane:
  // the chat only slides over the list once a room has opened (web/css/layout.css), and Agents is hidden while no room is open
  // (web/css/components-app.css). The tabs and drawers therefore only name Chat or Agents when that pane is actually on screen.
  on(name) { return this.app.classList.contains(name); }
  ok() { return this.on('chat-open') && !this.on('no-room'); }
  view() { return this.on('rooms-open') || !this.ok() ? 'rooms' : this.agentsPanel.classList.contains('mobile-open') ? 'agents' : 'chat'; }
  sync() { this.current.value = this.on('inbox-open') ? '' : this.view(); }

  show(name) {
    if (!matchMedia(PHONE).matches) return;
    if (name !== 'rooms' && !this.ok()) return;
    const click = selector => document.querySelector(selector).click();
    if (!document.querySelector('#inbox-view').hidden) click('#inbox-toggle');
    const now = this.view();
    if (name === 'rooms' && now !== 'rooms') { if (now === 'agents') click('#agents-close'); click('#rooms-toggle'); }
    else if (name === 'chat' && now !== 'chat') { if (now === 'rooms') click('#back'); if (now === 'agents') click('#agents-close'); }
    else if (name === 'agents' && now !== 'agents') { if (now === 'rooms') click('#back'); click('#agents-toggle'); }
  }

  destroy() { this.observer.disconnect(); }
}
