import { html } from '../../ui.js';
import { mountPreactPage } from '../mount-page.js';
import { MembersList } from './members-list.js';
import { MembersStore } from './store.js';

// The Members section of the room dialog: who is in the room (people with their project role, agents with their role emoji and label) and who
// holds each singleton role. Both the status line and the list are Preact: the status is its own component reading the store's signal, so it
// redraws itself; the body mounts the list.
function StatusLine({ store }) {
  return html`<p class="room-members-status" role="status">${store.status.value}</p>`;
}

export class RoomMembers {
  constructor(root) {
    this.root = root;
    this.body = root.querySelector('.room-members-body');
    this.store = new MembersStore();
    this.statusPage = mountPreactPage(root.querySelector('.room-members-status-host'), () => html`<${StatusLine} store=${this.store} />`);
    this.page = mountPreactPage(this.body, () => html`<${MembersList} store=${this.store} />`);
  }
  reset() { this.store.reset(); }
  load(roomID) { return this.store.load(roomID); }
  render(members) { this.store.show(members); }
  // The status line's host is left mounted: its last text stays after destroy, as the static <p> the list replaced did, and the dead store
  // means nothing redraws it.
  destroy() { this.store.destroy(); this.page.destroy(); }
}
