import { savePreference } from './preferences.js';
// Formatting for the message composer: a rich-text editor (ProseMirror, loaded on first use) with a Slack-like toolbar in its own
// row above the composer. The textarea stays the source of truth and the message goes out as the Markdown in it. The
// "Aa" button turns formatting off for a plain textarea (no toolbar, no editor); the choice is kept in this browser and shared by
// the message and thread composers.
//
// The class is the layout owner: it builds the composer's frame (field, box) and the display:contents mount hosts the toolbar, the
// "Aa" button and the link row render into, and it moves those hosts between the form's rows as the breakpoints change (a moved
// host keeps the focus, a re-mounted tree would not). The controls themselves are Preact components below; nothing writes into a
// node Preact rendered. composer-editor.js stays the ProseMirror island (frontend-preact.md:298): its host element and the paste
// listener are this class's side of the island contract.
import { loadProseMirror, ComposerEditor, EditorBridge, safeHref } from './composer-editor.js';
import { ComposerInput } from './composer-input.js';
import { html, render, useRef, useState } from './ui.js';
import { IconButton } from './components/icon-button.js';

// The layout: the toolbar is a row across the full width over the input, with attach and emoji as its first items (left of the format
// buttons); the bottom row is the input and send. A small screen (up to 900px, where the chat column shares the window with the side panels) has no room for attach and emoji in the toolbar row, and a phone held
// sideways has no toolbar at all.
const compact = window.matchMedia('(max-width: 900px), (max-height: 520px)');
// A phone held sideways hides the toolbar; "Aa" then moves into the field's corner so it can still be reached.
const short = window.matchMedia('(max-height: 520px)');
// A phone (or a touch screen up to 900px wide, held upright): the composer is one row with attach, emoji and "Aa" in it, and the format row is opened by "Aa"
// (a view state of each composer, not stored). Held sideways it has no room for the row, and "Aa" keeps its old job in the field's corner.
const phoneQuery = window.matchMedia('(max-width: 520px), (max-width: 900px) and (pointer: coarse)');
const phoneLayout = () => phoneQuery.matches && !short.matches;

const PREF = 'aimebu2.composer.formatting';
const readPref = () => { try { return localStorage.getItem(PREF) !== 'off'; } catch { return true; } };
const writePref = on => { try { localStorage.setItem(PREF, on ? 'on' : 'off'); } catch { /* Private browsing may deny storage. */ } savePreference('composer_formatting', on ? 'on' : 'off'); };
const composers = new Set();

const mac = /Mac|iPhone|iPad/i.test(navigator.platform || navigator.userAgent || '');
const MOD = mac ? '⌘' : 'Ctrl+';
const SHIFT = mac ? '⇧' : 'Shift+';
// The toolbar's glyphs, also drawn by a message's context menu (pages/chat/message-menu.js). Static strings the page ships itself.
const ICON = body => `<svg aria-hidden="true" width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round">${body}</svg>`;
const ICONS = {
  link: ICON('<path d="M10 14a4 4 0 0 0 5.7 0l3-3a4 4 0 0 0-5.7-5.7l-1 1"/><path d="M14 10a4 4 0 0 0-5.7 0l-3 3a4 4 0 0 0 5.7 5.7l1-1"/>'),
  ol: ICON('<path d="M10 6h11M10 12h11M10 18h11"/><path d="M3 5l1.5-1v4M3 13.5c0-1 1.5-1 1.5 0S3 15 3 16h2M3 18.5h2l-1 1.2c.6 0 1.2.3 1.2.9 0 1-1.6 1-2.2.4" stroke-width="1.4"/>'),
  ul: ICON('<path d="M9 6h12M9 12h12M9 18h12"/><circle cx="4" cy="6" r="1" fill="currentColor"/><circle cx="4" cy="12" r="1" fill="currentColor"/><circle cx="4" cy="18" r="1" fill="currentColor"/>'),
  quote: ICON('<path d="M5 6v12"/><path d="M10 8h10M10 12h10M10 16h6"/>'),
  code: ICON('<path d="M8 8l-4 4 4 4M16 8l4 4-4 4"/>'),
  codeblock: ICON('<rect x="3" y="4" width="18" height="16" rx="2"/><path d="M9.5 9.5L7 12l2.5 2.5M14.5 9.5L17 12l-2.5 2.5"/>'),
};
const AA_ICON = '<svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M21 14h-5"/><path d="M16 16v-3.5a2.5 2.5 0 0 1 5 0V16"/><path d="M4.5 13h6"/><path d="m3 16 4.5-9 4.5 9"/></svg>';

// The toolbar's commands, in order. `keys` is only the label of the shortcut; the editor's keymap owns the shortcuts themselves.
const COMMANDS = [
  { id: 'bold', label: 'Bold', glyph: 'B', keys: 'Mod+B' },
  { id: 'italic', label: 'Italic', glyph: 'I', keys: 'Mod+I' },
  { id: 'underline', label: 'Underline', glyph: 'U', keys: 'Mod+U' },
  { id: 'strike', label: 'Strikethrough', glyph: 'S', keys: 'Mod+Shift+X' },
  { id: 'link', label: 'Link', icon: 'link', keys: 'Mod+K' },
  { id: 'ol', label: 'Numbered list', icon: 'ol', keys: 'Mod+Shift+7' },
  { id: 'ul', label: 'Bulleted list', icon: 'ul', keys: 'Mod+Shift+8' },
  { id: 'quote', label: 'Quote', icon: 'quote', keys: 'Mod+Shift+9' },
  { id: 'code', label: 'Code', icon: 'code', keys: 'Mod+Shift+C' },
  { id: 'codeblock', label: 'Code block', icon: 'codeblock', keys: 'Mod+Alt+Shift+C' },
];

const shortcutLabel = keys => keys.replace('Mod+', MOD).replace('Shift+', SHIFT).replace('Alt+', mac ? '⌥' : 'Alt+');

// The strip of format buttons, with a roving Tab stop (the arrows, Home and End move between them) and each button showing
// whether its mark or block is on at the selection (`pressed`). mousedown is prevented so pressing a button does not move the
// focus (and the selection's visibility) out of the editor before the click.
function Tools({ pressed, onCommand }) {
  const box = useRef(null);
  const [focusable, setFocusable] = useState(0);
  const keys = event => {
    const buttons = [...(box.current?.querySelectorAll('.composer-format') || [])];
    const index = buttons.indexOf(document.activeElement);
    if (index < 0) return;
    const move = { ArrowRight: 1, ArrowLeft: -1 }[event.key];
    const target = event.key === 'Home' ? 0 : event.key === 'End' ? buttons.length - 1 : move ? (index + move + buttons.length) % buttons.length : -1;
    if (target < 0) return;
    event.preventDefault();
    setFocusable(target);
    buttons[target].focus();
  };
  return html`<div class="composer-tools" ref=${box} onKeyDown=${keys}>
    ${COMMANDS.map((command, index) => html`<button type="button" key=${command.id} class=${`btn-icon composer-format${command.icon ? '' : ` composer-glyph-${command.id}`}`} data-format=${command.id} aria-label=${command.label} title=${`${command.label} (${shortcutLabel(command.keys)})`} aria-pressed=${String(!!pressed[command.id])} tabIndex=${index === focusable ? 0 : -1} onMouseDown=${event => event.preventDefault()} onClick=${() => onCommand(command)}>${command.icon ? html`<span aria-hidden="true" dangerouslySetInnerHTML=${{ __html: ICONS[command.icon] }} />` : command.glyph}</button>`)}
  </div>`;
}

// Slack's "Aa": formatting on or off; on a phone it opens and closes the format row instead, and its label says what a press does.
function AaButton({ pressed, label, title, onClick }) {
  return html`<button type="button" class="btn-icon composer-aa" aria-pressed=${String(pressed)} aria-label=${label} title=${title} onMouseDown=${event => event.preventDefault()} onClick=${onClick} dangerouslySetInnerHTML=${{ __html: AA_ICON }} />`;
}

// The link address, asked for in a small row under the toolbar (inside the frame) rather than in a browser prompt. The input is
// uncontrolled and read when the row is applied; `nonce` re-makes it on every open, so it starts from https:// again. Enter applies
// and Escape cancels; both are stopped here, since the row sits inside the composer's own form and neither key may reach the page's
// own Enter and Escape handling.
function LinkForm({ open, error, nonce, apply, close, linkRef }) {
  const keys = event => {
    if (event.key === 'Escape') { event.preventDefault(); event.stopPropagation(); close(); }
    else if (event.key === 'Enter') { event.preventDefault(); event.stopPropagation(); apply(); }
    else if (error) apply({ clearError: true });
  };
  return html`<div class="composer-link" role="group" aria-label="Link" hidden=${!open}>
    <input type="text" key=${nonce} class="composer-link-input" placeholder="https://" aria-label="Link address" autocomplete="off" spellcheck=${false} defaultValue="https://" ref=${node => { linkRef.current = node; }} onKeyDown=${keys} />
    <${IconButton} name="link" label="Add link" className="composer-link-apply" onClick=${() => apply()} />
    <${IconButton} name="close" label="Cancel link" className="composer-link-cancel" onClick=${() => close()} />
    <span class="composer-link-error error" role="alert">${error}</span>
  </div>`;
}

export class ComposerFormatting {
  // options.onFiles receives image files pasted into the editor (the textarea's own paste handler is not reached there).
  constructor(textarea, options = {}) {
    this.textarea = textarea;
    this.onFiles = options.onFiles;
    this.rich = readPref();
    this.formatOpen = false; // phone layout: the format row is shown under the row of buttons
    this.editor = null;
    this.pressed = {}; this.shown = false; this.aaPressed = false; this.aaLabel = ''; this.aaTitle = '';
    this.linkOpen = false; this.linkError = ''; this.linkNonce = 0;
    this.linkBox = { current: null }; // the link input's node, read (never written) when the row is applied
    // What the pickers (mentions, macros, commands, emoji) read the draft through: this textarea, or the editor while it is on.
    this.input = new ComposerInput(textarea);
    // The rest of the app treats this textarea as the draft: it clears it after a send, sets it when the room changes, and a picker
    // can write into it. Those all go through `textarea.value = ...`, which would leave the editor showing the old text. So the
    // `value` property is wrapped on this one element: a write still lands in the textarea (through the prototype's own setter,
    // `setNative`), and also reloads the editor unless the write came from the editor itself (`syncing`).
    const native = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, 'value');
    this.setNative = value => native.set.call(textarea, value);
    Object.defineProperty(textarea, 'value', { configurable: true, get() { return native.get.call(this); }, set: value => { native.set.call(textarea, value); if (this.editor && !this.syncing) this.editor.setText(value); } });
    const focus = textarea.focus.bind(textarea);
    textarea.focus = options => (this.editor ? this.editor.focus() : focus(options));
    // The composer's frame: the field is this class's layout host (it carries the page's textarea and the composer's own
    // composer-rich/composer-editing state classes; nothing renders into it), the box holds the textarea and the editor island.
    this.field = document.createElement('div'); this.field.className = 'composer-field';
    this.box = document.createElement('div'); this.box.className = 'composer-box';
    textarea.before(this.field);
    this.box.append(textarea);
    // Mount hosts (display:contents, like the controls in components/chat-controls.js): the toolbar and the link row are placed in
    // the form by place(), the "Aa" host moves between the toolbar, the form's row and the field's corner.
    this.toolbarHost = document.createElement('div'); this.toolbarHost.style.display = 'contents';
    this.linkHost = document.createElement('div'); this.linkHost.style.display = 'contents';
    this.aaHost = document.createElement('div'); this.aaHost.className = 'composer-aa-host'; this.aaHost.style.display = 'contents';
    this.field.append(this.box);
    this.paintAll();
    // Where the toolbar and the link row go depends on the layout (see place()). The attach and emoji buttons of the message
    // composer are the form's own children, which the layouts move and put back.
    this.form = textarea.form || null;
    this.slots = this.form ? [...this.form.querySelectorAll(':scope > .attachment-picker-btn, :scope > #emoji-button')] : [];
    composers.add(this);
    this.apply();
  }
  // The choice is one setting for every composer on the page, and for other tabs through the storage event.
  static setRich(on) { writePref(on); for (const composer of composers) { composer.rich = on; composer.apply(); } }
  // The toolbar and the link row go in the composer's form (a full row above everything in it; the form wraps). Attach and emoji move
  // into the toolbar, as its first items, while the toolbar shows and are put back in the bottom row otherwise (a small screen).
  place() {
    (this.form || this.field).prepend(this.toolbarHost, this.linkHost);
    // "Aa" is the toolbar's last item while the toolbar shows, and sits in the field's corner when formatting is off or the toolbar is hidden.
    // On a phone it is in the row of buttons instead (after attach and emoji, before the input), whatever the state of the toolbar.
    const phone = phoneLayout() && !!this.form;
    const home = phone ? this.form : this.rich && !short.matches ? this.toolbarBox : this.field;
    if (this.aaHost.parentNode !== home) { const focused = this.aaNode() === document.activeElement; home.append(this.aaHost); if (focused) this.aaNode()?.focus(); }
    if (!this.slots.length) { if (phone) this.form.insertBefore(this.aaHost, this.field); return; }
    // Moving a node in the DOM drops its focus (to <body>): a key press or a closing picker that has just put focus on attach or emoji would lose it
    // to a layout change (a rotated phone, a resized window) that moves the buttons between the toolbar and the bottom row.
    const held = this.slots.find(slot => slot === document.activeElement);
    if (this.rich && !compact.matches) this.toolbarBox?.prepend(...this.slots);
    else { for (const slot of this.slots) this.form.insertBefore(slot, this.field); }
    if (phone) { const focused = this.aaNode() === document.activeElement; this.form.insertBefore(this.aaHost, this.field); if (focused) this.aaNode()?.focus(); }
    if (held && document.activeElement !== held) held.focus({ preventScroll: true });
  }
  aaNode() { return this.aaHost.firstElementChild; }
  paintAll() {
    render(html`<div class="composer-toolbar" role="toolbar" aria-label="Formatting" hidden=${!this.shown} ref=${node => { this.toolbarBox = node; }}>
      <${Tools} pressed=${this.pressed} onCommand=${command => this.run(command)} />
    </div>`, this.toolbarHost);
    render(html`<${AaButton} pressed=${this.aaPressed} label=${this.aaLabel} title=${this.aaTitle} onClick=${() => this.aa()} />`, this.aaHost);
    render(html`<${LinkForm} open=${this.linkOpen} error=${this.linkError} nonce=${this.linkNonce} apply=${patch => this.applyLink(patch)} close=${() => this.closeLink()} linkRef=${this.linkBox} />`, this.linkHost);
  }
  apply() {
    this.place();
    this.field.classList.toggle('composer-rich', this.rich);
    const phone = phoneLayout() && !!this.form, shown = this.rich && (!phone || this.formatOpen);
    this.shown = shown;
    if (!shown) this.closeLink(false);
    if (phone) {
      // "Aa" opens and closes the format row; its label says what a press does.
      this.aaPressed = shown; this.aaLabel = shown ? 'Hide formatting' : 'Show formatting';
    } else {
      this.aaPressed = this.rich;
      this.aaLabel = this.rich ? 'Formatting is on' : 'Formatting is off';
      this.aaTitle = this.rich ? 'Hide formatting (plain text)' : 'Show formatting';
    }
    this.aaTitle = phone ? this.aaLabel : this.aaTitle;
    if (this.rich) this.startEditor(); else this.stopEditor();
    this.refreshState();
  }
  aa() {
    if (!phoneLayout()) { ComposerFormatting.setRich(!this.rich); return; }
    // On a phone "Aa" shows or hides the format row; with formatting off it turns formatting on (and shows the row).
    if (this.rich) { this.formatOpen = !this.formatOpen; this.apply(); } else { this.formatOpen = true; ComposerFormatting.setRich(true); }
  }
  // For a history walk (chat.js): the draft as it is now, to put back exactly (the editor's document, so bold, lists and links survive), and a message's Markdown
  // loaded as formatting. Without the editor (plain text) both are the textarea's text.
  saveDraft() { return { text: this.textarea.value, doc: this.editor ? this.editor.getDoc() : null }; }
  restoreDraft(saved) {
    if (this.editor && saved.doc) { this.setNative(saved.text); this.editor.setDoc(saved.doc); } else this.textarea.value = saved.text;
  }
  loadMarkdown(text) {
    if (this.editor) { this.setNative(text); this.editor.setMarkdown(text); } else this.textarea.value = text;
  }
  setPlaceholder(text) { this.editor?.setPlaceholder(text); }
  async startEditor() {
    if (this.editor || this.starting) return;
    this.starting = true;
    try {
      const PM = await loadProseMirror();
      if (!this.rich || this.editor) return;
      // The editor island's host: composer-editor.js mounts ProseMirror into it (frontend-preact.md:298).
      this.host = document.createElement('div'); this.host.className = 'composer-editor';
      this.box.append(this.host);
      this.editor = new ComposerEditor(PM, this.host, {
        placeholder: this.textarea.placeholder,
        onChange: markdown => { this.edited = true; this.syncing = true; this.setNative(markdown); this.syncing = false; },
        onState: () => this.refreshState(),
        onSend: () => this.textarea.form?.requestSubmit(),
        onLink: () => this.link(),
      });
      this.edited = false;
      this.host.addEventListener('paste', event => {
        const files = [...(event.clipboardData?.files || [])];
        if (files.length && this.onFiles) { event.preventDefault(); event.stopPropagation(); this.onFiles(files); }
      }, true);
      this.editor.setText(this.textarea.value);
      this.input.attach(new EditorBridge(this.editor));
      this.field.classList.add('composer-editing');
      if (document.activeElement === this.textarea) this.editor.focus();
      this.refreshState();
    } finally { this.starting = false; }
  }
  stopEditor() {
    if (!this.editor) return;
    const markdown = this.editor.markdown(), hadFocus = this.host.contains(document.activeElement);
    this.input.detach();
    this.editor.destroy(); this.host.remove(); this.editor = null; this.host = null;
    this.field.classList.remove('composer-editing');
    // Leaving the editor writes nothing back unless something was edited in it: the draft stays exactly as it was.
    if (this.edited) this.setNative(markdown);
    if (hadFocus) this.textarea.focus();
  }
  // Each toolbar button shows whether its mark or block is on at the selection (a prop of the Tools component, painted here).
  refreshState() {
    const pressed = {};
    for (const command of COMMANDS) pressed[command.id] = !!this.editor && this.editor.isActive(command.id);
    this.pressed = pressed;
    this.paintAll();
  }
  // The link button, or Mod+K: on a link it takes the link off, otherwise it opens the address row.
  link() {
    if (!this.editor) return;
    if (this.editor.isActive('link')) { this.editor.removeLink(); return; }
    this.linkOpen = true; this.linkError = ''; this.linkNonce++;
    this.paintAll();
    // The paint commits synchronously, so the fresh input is here: focus and select it at once, as the row always did.
    this.linkBox.current?.focus();
    this.linkBox.current?.select();
  }
  // `patch.clearError` is the typing path: any other key in the address clears a shown error.
  applyLink(patch = {}) {
    if (patch.clearError) { if (this.linkError) { this.linkError = ''; this.paintAll(); } return; }
    const href = (this.linkBox.current?.value || '').trim();
    if (!safeHref(href)) { this.linkError = 'Use an http, https or mailto address.'; this.paintAll(); this.linkBox.current?.focus(); return; }
    this.closeLink();
    this.editor?.link(href);
  }
  closeLink(refocus = true) {
    if (!this.linkOpen) return;
    this.linkOpen = false; this.linkError = '';
    this.paintAll();
    if (refocus) this.editor?.focus();
  }
  run(command) {
    if (!this.editor) return;
    if (command.id === 'link') this.link(); else this.editor.run(command.id);
  }
}

const replaceAll = () => { for (const composer of composers) composer.apply(); };
compact.addEventListener('change', replaceAll);
short.addEventListener('change', replaceAll);
phoneQuery.addEventListener('change', replaceAll);

window.addEventListener('storage', event => {
  if (event.key !== PREF) return;
  const on = readPref();
  for (const composer of composers) { composer.rich = on; composer.apply(); }
});
