import { html, useLayoutEffect } from '../../ui.js';

function Item({ store, item, index }) {
  return html`<button type="button" class="row-btn more-item" role="menuitem" hidden=${item.hidden} onClick=${() => store.activate(index)}><span>${item.label}</span>${item.badge && html`<span class="badge" hidden=${item.badge.hidden}>${item.badge.text}</span>`}</button>`;
}

// The version row is not a control: it shows the build version where the brand is hidden (a phone at most 360px wide) and takes no click or focus,
// so the arrow keys skip it like any static text.
export function VersionItem({ store }) {
  const version = store.version.value;
  return html`<span class="more-item-version" role="note" hidden=${version.hidden}>${version.text}</span>`;
}

export function MoreItems({ store, root }) {
  const focus = store.focus.value;
  useLayoutEffect(() => { if (focus.index >= 0) root.querySelectorAll('[role=menuitem]')[focus.index]?.focus(); }, [focus.n]);
  return html`<${VersionItem} store=${store} />${store.items.value.map((item, index) => html`<${Item} key=${item.label} store=${store} item=${item} index=${index} />`)}`;
}
