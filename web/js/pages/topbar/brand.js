// The brand is one button (#brand-toggle). At the widths where the version always shows (a desktop window, a touch tablet from 744px up) the button is
// disabled and reads as the plain brand. On a phone, where the bar has no room for the version, a tap on the brand toggles a compact state: a smaller
// wordmark with the version on a second line under it (components-extra.css, the .brand-compact rules), and a second tap hides it again. The state is
// remembered in localStorage; with storage off it lasts the page.
//
// The button is drawn by Preact into the static host span, its disabled, aria and compact-class state included; the version span inside it stays
// build-version.js's to write (a leader-approved root write into the page).

import { html, render, signal } from '../../ui.js';

const KEY = 'aimebu2.brand-version';
const PHONE = '(max-width: 700px)';

// What the view draws: the media query's answer and the compact state.
const view = signal({ phone: false, open: false });

function BrandButton({ onClick }) {
  const { phone, open } = view.value;
  const label = phone ? (open ? 'Hide version' : 'Show version') : null;
  return html`<button id="brand-toggle" class=${`brand-toggle btn${phone && open ? ' brand-compact' : ''}`} type="button" disabled=${!phone} aria-expanded=${String(phone && open)} aria-label=${label || undefined} title=${label || undefined} onClick=${onClick}><img class="logo-mark brand-logo brand-logo-light" src="/icons/logo-light.png" alt="" width="25" height="25" /><img class="logo-mark brand-logo brand-logo-dark" src="/icons/logo-dark.png" alt="" width="25" height="25" /><span class="logo">aimebu</span><span id="build-version" class="build-version" title="Version">v2</span></button>`;
}

export class BrandVersion {
  constructor({ storage = localStorage, query = matchMedia(PHONE) } = {}) {
    this.storage = storage;
    this.query = query;
    this.host = document.querySelector('#brand-host');
    if (!this.host) return;
    let stored = false;
    try { stored = storage.getItem(KEY) === '1'; } catch { /* storage is off: the compact state starts hidden */ }
    this.open = stored;
    this.onClick = () => { this.open = !this.open; try { this.storage.setItem(KEY, this.open ? '1' : '0'); } catch { /* private mode: the state lasts the page */ } this.apply(); };
    this.onQuery = () => this.apply();
    query.addEventListener?.('change', this.onQuery);
    this.apply();
  }

  // Disabled (and so out of the tab order) wherever the version is never hidden; the compact class only has rules on a phone, so the state kept for a
  // phone does nothing once the window grows past one.
  apply() {
    if (!this.host) return;
    view.value = { phone: this.query.matches, open: this.open };
    render(html`<${BrandButton} onClick=${this.onClick} />`, this.host);
  }

  destroy() {
    if (!this.host) return;
    this.query.removeEventListener?.('change', this.onQuery);
    render(null, this.host);
  }
}
