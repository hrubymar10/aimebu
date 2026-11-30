import { html } from '../../ui.js';
import { SORTS } from './model.js';

// The sort button in the ROOMS header opens the orders and the direct-message section choice.
export function SortMenu({ store, onPick, onToggle }) {
  const current = store.sort.value;
  const split = store.splitDMs.value;
  return html`${SORTS.map(([key, label]) => html`<button type="button" key=${key} class=${key === current ? 'row-btn sort-item is-selected' : 'row-btn sort-item'} data-sort=${key} role="menuitemradio" aria-checked=${String(key === current)} onClick=${() => onPick(key)}><span class="icon-mask icon-mask-check" aria-hidden="true"></span>${label}</button>`)}
    <div class="sort-separator" role="separator"></div>
    <button type="button" class=${split ? 'row-btn sort-item is-selected' : 'row-btn sort-item'} data-dm-section role="menuitemcheckbox" aria-checked=${String(split)} title="Off: direct messages are listed among projects and sorted the same way." onClick=${onToggle}><span class="icon-mask icon-mask-check" aria-hidden="true"></span>Direct messages in their own section</button>`;
}
