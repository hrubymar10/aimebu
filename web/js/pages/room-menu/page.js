import { html } from '../../ui.js';
import { mountPreactPage } from '../mount-page.js';
import { mountHost } from '../mount-host.js';
import { RoomMenu as RoomMenuList, RoomMenuToggle } from './room-menu.js';
import { RoomMenuStore } from './store.js';

// The overflow button sits after the header's controls and the menu on the body (it is positioned against the window); both are Preact roots in
// hosts that take no box of their own, so the header lays out as before.
export class RoomMenu {
  constructor() {
    const controls = document.querySelector('.room-controls');
    this.store = new RoomMenuStore({ controls, settings: document.querySelector('#room-info') }); // beside the member count in the title; on a phone its place is this menu
    this.toggleHost = mountHost({ attrs: { style: 'display: contents' }, after: controls }); // the hosts take no box of their own
    this.menuHost = mountHost({ attrs: { style: 'display: contents' } });
    this.toggle = mountPreactPage(this.toggleHost.node, () => html`<${RoomMenuToggle} store=${this.store} />`);
    this.menu = mountPreactPage(this.menuHost.node, () => html`<${RoomMenuList} store=${this.store} />`);
  }

  destroy() { this.store.destroy(); this.toggle.destroy(); this.menu.destroy(); this.toggleHost.destroy(); this.menuHost.destroy(); }
}
