// The Workspace folder field, one component for every place that has one (New project, project settings, the first-run project step, the import wizard's Projects page). The field
// is empty until the person asks for their home folder: a house button sits at the left edge of the field (the text is inset to make room, only while it shows),
// and a click fills the home folder (a trailing slash, the caret after it, the focus kept). The home button stays hidden when no home is known.
// While the suggestion list is open, Tab accepts the highlighted or first suggestion. Enter accepts a highlighted suggestion.
// `/` accepts a highlighted suggestion or an exact directory name, then continues at the next level. Escape closes the list.
import { Fragment, html, render } from './ui.js';
import { request, rights } from './api.js';
import { mountHost } from './pages/mount-host.js';
import { fillFolderStart, folderStart, watchTypedOverStart } from './workspace-folder.js';

const SIDE = 6; // the button's distance from the field's edge, in px

export function attachFolderField(input, getHome = () => rights.hostHome, getMachine = () => '') {
  if (!input || input.dataset.folderField) return;
  input.dataset.folderField = 'true';
  const field = input.parentElement;
  field.classList.add('folder-field'); // the caller's own field wrapper carries the class; this island adds the button and the list beside the input
  const arm = watchTypedOverStart(input);
  input.setAttribute('autocomplete', 'off');
  input.setAttribute('aria-autocomplete', 'list');
  input.setAttribute('aria-expanded', 'false');
  const listID = `folder-suggestions-${Math.random().toString(36).slice(2)}`;
  input.setAttribute('aria-controls', listID);
  // The island's two fixed pieces are mount hosts (pages/mount-host.js) at the places the field always had them: the list right after the input
  // (page tests reach it as `input + .folder-suggestions`) and the button beside it. Everything inside them is drawn by Preact below.
  const button = mountHost({ tag: 'button', className: 'folder-home-btn', attrs: { type: 'button', title: 'Use my home folder', 'aria-label': 'Use my home folder', hidden: '' }, after: input }).node;
  const list = mountHost({ id: listID, className: 'folder-suggestions', attrs: { role: 'listbox', hidden: '' }, after: input }).node;
  let names = [], selected = -1, serial = 0, timer, hovered = false; // hovered: the highlight is the pointer's, so it goes when the pointer leaves the list

  const Option = ({ name, index }) => html`<div role="option" id=${`${listID}-${index}`} aria-selected=${String(index === selected)}
    onPointerDown=${event => { event.preventDefault(); choose(index); }}
    onPointerOver=${() => { if (selected !== index) { highlight(index); hovered = true; } }}>${name}/</div>`;

  // A synchronous render on every change, so the list and its highlight are on the page when the keys that asked for them are answered.
  const drawList = () => render(html`<${Fragment}>${names.map((name, index) => html`<${Option} key=${name} name=${name} index=${index} />`)}<//>`, list);
  const drawButton = () => render(html`<span class="icon-mask icon-mask-house" aria-hidden="true"></span>`, button);

  const positionSuggestions = () => {
    if (list.hidden) return;
    const box = input.getBoundingClientRect(), edge = 8, gap = 4;
    const below = Math.max(0, window.innerHeight - edge - box.bottom - gap);
    const above = Math.max(0, box.top - edge - gap);
    const flip = below < Math.min(420, list.scrollHeight) && above > below;
    list.style.maxHeight = `${Math.min(420, flip ? above : below)}px`;
    list.style.width = `${Math.min(box.width, window.innerWidth - edge * 2)}px`;
    list.style.left = `${Math.max(edge, Math.min(box.left, window.innerWidth - edge - list.offsetWidth))}px`;
    list.style.top = `${flip ? box.top - gap - list.offsetHeight : box.bottom + gap}px`;
  };
  const close = () => {
    list.hidden = true;
    document.removeEventListener('scroll', positionSuggestions, true);
    window.removeEventListener('resize', positionSuggestions);
    input.setAttribute('aria-expanded', 'false'); names = []; selected = -1; hovered = false; input.removeAttribute('aria-activedescendant');
    drawList();
  };
  const choose = index => {
    if (index < 0 || index >= names.length) return false;
    const slash = input.value.lastIndexOf('/');
    const completed = input.value.slice(0, slash + 1) + names[index] + '/';
    if (completed === input.value) return false;
    input.value = completed;
    input.dispatchEvent(new Event('input', { bubbles: true }));
    input.setSelectionRange(input.value.length, input.value.length);
    input.focus();
    return true;
  };
  const highlight = index => {
    selected = index; hovered = false;
    if (index >= 0) input.setAttribute('aria-activedescendant', `${listID}-${index}`);
    else input.removeAttribute('aria-activedescendant');
    drawList();
    if (index >= 0) list.children[index]?.scrollIntoView({ block: 'nearest' });
  };
  const search = async () => {
    const value = input.value, slash = value.lastIndexOf('/'), current = ++serial;
    close();
    if (!value.startsWith('/') || slash < 0 || !input.isConnected || input.disabled) return;
    const parent = value.slice(0, slash + 1), prefix = value.slice(slash + 1);
    const machine = typeof getMachine === 'function' ? getMachine() : getMachine;
    const params = new URLSearchParams({ path: parent, prefix });
    if (machine) params.set('machine_id', machine);
    try {
      const result = await request(`/api/machines/directories?${params}`);
      if (current !== serial || document.activeElement !== input || input.value !== value) return;
      names = result.directories || [];
      list.hidden = names.length === 0;
      input.setAttribute('aria-expanded', String(names.length > 0));
      drawList();
      if (names.length) {
        positionSuggestions();
        document.addEventListener('scroll', positionSuggestions, true);
        window.addEventListener('resize', positionSuggestions);
      }
    } catch { close(); }
  };
  list.addEventListener('pointerleave', () => { if (hovered) highlight(-1); });
  const schedule = () => { ++serial; clearTimeout(timer); close(); timer = setTimeout(search, 100); };
  input.addEventListener('input', schedule);
  input.addEventListener('focus', schedule);
  input.addEventListener('blur', () => { ++serial; clearTimeout(timer); close(); });
  input.addEventListener('keydown', event => {
    if (list.hidden) return;
    if (event.key === 'Escape') { event.preventDefault(); event.stopPropagation(); ++serial; clearTimeout(timer); close(); return; }
    if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
      event.preventDefault();
      highlight(selected < 0 ? (event.key === 'ArrowDown' ? 0 : names.length - 1) :
        (selected + (event.key === 'ArrowDown' ? 1 : -1) + names.length) % names.length);
    } else if ((event.key === 'Enter' || event.key === 'Tab' || event.key === '/') && !event.shiftKey && !event.ctrlKey && !event.metaKey && !event.altKey) {
      const exact = names.indexOf(input.value.slice(input.value.lastIndexOf('/') + 1));
      const index = selected >= 0 ? selected : event.key === 'Tab' ? 0 : event.key === '/' ? exact : -1;
      if (index >= 0 && choose(index)) event.preventDefault();
    }
  });
  const start = () => folderStart(typeof getHome === 'function' ? getHome() : getHome);
  const fill = () => { fillFolderStart(input, start(), arm); input.focus(); sync(); };
  const place = () => {
    button.style.top = `${input.offsetTop + (input.offsetHeight - button.offsetHeight) / 2}px`;
    button.style.left = `${input.offsetLeft + SIDE}px`;
  };
  const sync = () => {
    const offer = start() !== '' && input.value === '';
    button.hidden = !offer;
    if (offer) field.dataset.homeButton = 'true'; else delete field.dataset.homeButton;
    place();
    positionSuggestions();
  };
  button.addEventListener('click', fill);
  input.addEventListener('input', sync);
  input.addEventListener('focus', sync);
  input.form?.addEventListener('reset', () => setTimeout(sync));
  // The field may be drawn before the person is known, and a dialog's field has no size until it opens: both are read again when its size changes.
  if (typeof ResizeObserver === 'function') new ResizeObserver(sync).observe(input);
  drawButton();
  sync();
}
