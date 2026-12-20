import { createPortal, html, useLayoutEffect } from '../../ui.js';

function Item({ store, item, index }) {
  return html`<button type="button" class="row-btn more-item" role="menuitem" hidden=${item.hidden} onClick=${() => store.activate(index)}><span>${item.label}</span>${item.badge && html`<span class="badge" hidden=${item.badge.hidden}>${item.badge.text}</span>`}</button>`;
}

// The count sits on the overflow button like the Inbox and Health pills, and only while the menu hides a badge. It portals out of the menu tree
// into the button, so the menu's own items keep their badges and the adapter never builds an element by hand.
function MoreBadge({ store, toggle }) {
  const total = store.total.value;
  return total ? createPortal(html`<span id="more-count" class="badge">${total}</span>`, toggle) : null;
}

// The version row is not a control: it shows the build version where the brand is hidden (a phone at most 360px wide) and takes no click or focus,
// so the arrow keys skip it like any static text.
export function VersionItem({ store }) {
  const version = store.version.value;
  return html`<span class="more-item-version" role="note" hidden=${version.hidden}>${version.text}</span>`;
}

export function MoreItems({ store, root, toggle }) {
  const focus = store.focus.value;
  useLayoutEffect(() => { if (focus.index >= 0) root.querySelectorAll('[role=menuitem]')[focus.index]?.focus(); }, [focus.n]);
  return html`<${MoreBadge} store=${store} toggle=${toggle} /><${VersionItem} store=${store} />${store.items.value.map((item, index) => html`<${Item} key=${item.label} store=${store} item=${item} index=${index} />`)}`;
}
