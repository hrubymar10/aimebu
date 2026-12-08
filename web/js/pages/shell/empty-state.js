// The no-room card's line and action. The card itself (its visibility, the
// `.no-room` class on #app-view) stays app.js's; this draws the two children
// the boot used to patch by hand, from whether the person has a project yet,
// and forwards the button to the two actions app.js passes in. The button is
// only for reaching a room list that is not already on screen: with the list
// visible (the desktop column open, or the phone's drawer) it would offer to
// show what is showing, so it drops out and the line stands alone.
import { html, render, signal } from '../../ui.js';

const EmptyState = ({ first, rooms, onFirst, onRooms }) => html`
  <p id="chat-empty-text">${first.value ? 'Create a project to give your agents a place to work.' : 'Pick a room from the list to read it and talk to its agents.'}</p>
  ${(first.value || !rooms.value) && html`<button type="button" id="chat-empty-action" class="btn btn-primary" onClick=${() => (first.value ? onFirst() : onRooms())}>${first.value ? 'Create your first project' : 'Show rooms'}</button>`}`;

export function mountEmptyState(host, { onFirst, onRooms }) {
  const first = signal(false), rooms = signal(true);
  render(html`<${EmptyState} first=${first} rooms=${rooms} onFirst=${onFirst} onRooms=${onRooms} />`, host);
  return { set(hasNoProjects, roomsVisible = true) { first.value = hasNoProjects; rooms.value = roomsVisible !== false; } };
}
