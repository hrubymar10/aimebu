import { html } from '../../ui.js';
import { TABS } from './store.js';

export function MobileTabs({ store }) {
  const current = store.current.value;
  // The tabs are keyed on the owning view, so they are replaced whole only when the view moves (to '' with the Inbox open among
  // the moves): a browser that kept a stale highlight (Safari held Chat's class and aria-current with the Inbox open, the beta.4
  // review's C15) cannot keep it through that render, because a same-valued className diff would never be written over the stale
  // DOM. A class mutation that does not move the view redraws nothing, so a tap on a tab lands on the same button.
  return TABS.map(([name, label]) => html`<button type="button" key=${`${name}:${current}`} class=${name === current ? 'row-btn mobile-tab active' : 'row-btn mobile-tab'} data-tab=${name} aria-current=${name === current ? 'page' : null} onClick=${() => store.show(name)}>${label}</button>`);
}
