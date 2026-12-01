// The no-room card's line and action. The card itself (its visibility, the
// `.no-room` class on #app-view) stays app.js's; this draws the two children
// the boot used to patch by hand, from whether the person has a project yet,
// and forwards the button to the two actions app.js passes in.
import { html, render, signal } from '../../ui.js';

const EmptyState = ({ first, onFirst, onRooms }) => html`
  <p id="chat-empty-text">${first.value ? 'Create a project to give your agents a place to work.' : 'Pick a room from the list to read it and talk to its agents.'}</p>
  <button type="button" id="chat-empty-action" class="btn btn-primary" onClick=${() => (first.value ? onFirst() : onRooms())}>${first.value ? 'Create your first project' : 'Show rooms'}</button>`;

export function mountEmptyState(host, { onFirst, onRooms }) {
  const first = signal(false);
  render(html`<${EmptyState} first=${first} onFirst=${onFirst} onRooms=${onRooms} />`, host);
  return { set(hasNoProjects) { first.value = hasNoProjects; } };
}
