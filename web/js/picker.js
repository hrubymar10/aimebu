import { html, render } from './ui.js';

// One list box for the composer's pickers ("@" mentions, "<" macros, "/" commands). It owns the popup, the single
// active row (hover moves the keyboard selection, so two rows are never highlighted), aria-activedescendant on the
// draft, scrolling the active row into view, and the keys. The callers decide which items to offer and what a pick does.
//
// The popup is a Preact component (the popup itself is built here, so no other code may write into it): the class keeps
// its state and paints it, and the mount host (display:contents, like the controls in components/chat-controls.js) takes
// no part in the layout, so the popup is the one box the page's styles see. A row's rich key is the item's `keyView`
// (a rendered piece, as emoji-suggest passes); plain text stays `key`.
let counter = 0;

export class Picker {
  constructor(draft, className, onPick) {
    this.draft = draft; this.onPick = onPick; this.items = []; this.active = 0; this.emptyText = '';
    this.className = className; this.id = `picker-${++counter}`;
    // The mount host: the one element this class builds. It takes no part in the layout, so the popup inside it is the box the page's styles see.
    this.host = document.createElement('div'); this.host.style.display = 'contents';
    // The popup is positioned against the form (not the draft's wrapper), so the composer's toolbar and layer do not move it.
    (draft.closest('form') || draft.parentNode).append(this.host);
    this.paint();
  }
  get open() { return !this.popup.hidden; }
  // items: [{ key, id?, keyView?, preview, className? }] (id, when two rows can show the same text, is the row's identity); the first row is active. Empty text can keep the popup open while a list loads or has no matches.
  show(items, emptyText = '') {
    this.items = items; this.active = 0; this.emptyText = emptyText;
    // The draft is the page's textarea (this module renders none of the page's own elements): the list names itself on it, as the ARIA combobox pattern asks.
    this.draft.setAttribute('aria-controls', this.id); this.draft.setAttribute('aria-expanded', 'true');
    if (!items.length) this.draft.removeAttribute('aria-activedescendant');
    this.paint();
    if (items.length) this.highlight();
  }
  setActive(index) { if (index !== this.active) { this.active = index; this.highlight(); } }
  highlight() {
    this.paint();
    // The draft is the page's textarea (see show): the active row is named on it, not on a node this module builds.
    this.draft.setAttribute('aria-activedescendant', `${this.id}-${this.active}`);
    this.popup.children[this.active]?.scrollIntoView({ block: 'nearest' });
  }
  close() {
    this.items = []; this.active = 0; this.emptyText = '';
    // Several lists share the one draft, and every list closes itself on every keystroke it does not match. Only the list that the draft
    // currently names may clear that naming, or the list that is open would be reported as closed.
    const named = this.draft.getAttribute('aria-controls');
    if (!named || named === this.id) {
      this.draft.removeAttribute('aria-activedescendant'); this.draft.setAttribute('aria-expanded', 'false');
    }
    this.paint();
  }
  paint() {
    const picker = this, open = picker.items.length > 0 || !!picker.emptyText;
    render(html`<div class=${['quick-commands', picker.className].filter(Boolean).join(' ')} id=${picker.id} role="listbox" hidden=${!open}>
      ${picker.items.map((item, index) => html`<div key=${item.id ?? item.key} class=${`quick-command${item.className ? ` ${item.className}` : ''}`} role="option" id=${`${picker.id}-${index}`} aria-selected=${String(index === picker.active)} onMouseDown=${event => { event.preventDefault(); picker.onPick(index); }} onMouseMove=${() => picker.setActive(index)}><strong>${item.keyView ?? item.key}</strong><span>${item.preview || ''}</span></div>`)}
      ${picker.emptyText && html`<span class="reply-in-status" role="status">${picker.emptyText}</span>`}
    </div>`, this.host);
    this.popup = this.host.firstElementChild;
  }
  // Returns true when the key was for the list.
  keydown(event) {
    if (!this.open || event.isComposing) return false;
    if (!this.items.length) {
      if (event.key === 'Enter') { event.preventDefault(); return true; }
      if (event.key !== 'Escape') return false;
    }
    if (event.key === 'ArrowDown') { event.preventDefault(); this.setActive((this.active + 1) % this.items.length); }
    else if (event.key === 'ArrowUp') { event.preventDefault(); this.setActive((this.active - 1 + this.items.length) % this.items.length); }
    else if (event.key === 'Enter' || event.key === 'Tab') { event.preventDefault(); this.onPick(this.active); }
    else if (event.key === 'Escape') { event.preventDefault(); event.stopPropagation(); this.close(); }
    else return false;
    return true;
  }
}
