import { html } from '../../ui.js';

// The home room header's Project handbook button: the one the handbook view draws when the app has not made it yet. The same shape sits in
// place before this page's chunk arrives (lazy-panels.js, owned by the top-bar package); a later step unifies the two on this component.
export function HandbookButton({ hidden = false, onOpen }) {
  return html`<button type="button" id="room-handbook" class="btn-icon quiet" title="Project handbook" aria-label="Project handbook" hidden=${hidden} onClick=${onOpen}><span class="icon-mask icon-mask-book-open" aria-hidden="true"></span></button>`;
}
