// The brand is one button (#brand-toggle). At the widths where the version always shows (a desktop window, a touch tablet from 744px up) the button is
// disabled and reads as the plain brand. On a phone, where the bar has no room for the version, a tap on the brand toggles a compact state: a smaller
// wordmark with the version on a second line under it (components-extra.css, the .brand-compact rules), and a second tap hides it again. The state is
// remembered in localStorage; with storage off it lasts the page.

const KEY = 'aimebu2.brand-version';
const PHONE = '(max-width: 700px)';

export class BrandVersion {
  constructor({ button = document.querySelector('#brand-toggle'), storage = localStorage, query = matchMedia(PHONE) } = {}) {
    if (!button) return;
    this.button = button;
    this.storage = storage;
    this.query = query;
    let stored = false;
    try { stored = storage.getItem(KEY) === '1'; } catch { /* storage is off: the compact state starts hidden */ }
    this.open = stored;
    this.onClick = () => { this.open = !this.open; try { this.storage.setItem(KEY, this.open ? '1' : '0'); } catch { /* private mode: the state lasts the page */ } this.apply(); };
    this.onQuery = () => this.apply();
    button.addEventListener('click', this.onClick);
    query.addEventListener?.('change', this.onQuery);
    this.apply();
  }

  // Disabled (and so out of the tab order) wherever the version is never hidden; the compact class only has rules on a phone, so the state kept for a
  // phone does nothing once the window grows past one.
  apply() {
    if (!this.button) return;
    const phone = this.query.matches;
    this.button.disabled = !phone;
    this.button.classList.toggle('brand-compact', phone && this.open);
    this.button.setAttribute('aria-expanded', String(phone && this.open));
    if (phone) {
      const label = this.open ? 'Hide version' : 'Show version';
      this.button.setAttribute('aria-label', label);
      this.button.title = label;
    } else {
      this.button.removeAttribute('aria-label');
      this.button.removeAttribute('title');
    }
  }

  destroy() {
    if (!this.button) return;
    this.button.removeEventListener('click', this.onClick);
    this.query.removeEventListener?.('change', this.onQuery);
  }
}
