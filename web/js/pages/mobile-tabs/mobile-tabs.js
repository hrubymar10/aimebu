import { html } from '../../ui.js';
import { TABS } from './store.js';

export function MobileTabs({ store }) {
  const current = store.current.value;
  // Each tab keeps its button across tab-view moves, so keyboard focus stays on the tab that was activated (a key that named
  // the view replaced every button on each move and dropped focus to the body). The Inbox has no active tab, so its keys
  // differ from the tab views': entering or leaving the Inbox remounts the buttons, clearing a stale highlight a browser
  // left behind outside the render (Safari kept Chat's class and aria-current with the Inbox open, the beta.4 review's
  // C15). A class mutation that does not move the view redraws nothing, so a tap on a tab lands on the same button.
  const inbox = !current;
  return TABS.map(([name, label]) => html`<button type="button" key=${`${name}:${inbox}`} class=${name === current ? 'row-btn mobile-tab active' : 'row-btn mobile-tab'} data-tab=${name} aria-current=${name === current ? 'page' : null} onClick=${() => store.show(name)}>${label}</button>`);
}
