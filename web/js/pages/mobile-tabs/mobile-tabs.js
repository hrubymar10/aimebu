import { html } from '../../ui.js';
import { TABS } from './store.js';

export function MobileTabs({ store }) {
  const current = store.current.value;
  const epoch = store.epoch.value; // subscribe: every observed change redraws the tabs whole, so a browser's stale highlight cannot survive
  // The tabs are keyed on the view and the epoch, so every observed change replaces the buttons whole: a browser that kept a stale
  // highlight (Safari held Chat's class and aria-current with the Inbox open, the beta.4 review's C15) cannot keep it through a render,
  // because a same-valued className diff would never be written over the stale DOM.
  return TABS.map(([name, label]) => html`<button type="button" key=${`${name}:${current}:${epoch}`} class=${name === current ? 'row-btn mobile-tab active' : 'row-btn mobile-tab'} data-tab=${name} aria-current=${name === current ? 'page' : null} onClick=${() => store.show(name)}>${label}</button>`);
}
