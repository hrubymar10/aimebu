import { html, render } from './ui.js';

const HOLD_MS = 500, SHOW_MS = 2500;
let host, touchTimer = 0, hideTimer = 0;
const targetOf = event => event.target instanceof Element ? event.target.closest('[data-time-tip]') : null;

function mount(doc) { if (!host) host = doc.querySelector('#time-tip-host'); }
function hide() {
  clearTimeout(touchTimer); clearTimeout(hideTimer);
  if (host) render(null, host);
}
function show(anchor) {
  hide();
  mount(anchor.ownerDocument);
  if (!host) return;
  const tip = (style = {}) => html`<span class="project-status-tooltip time-tip" role="tooltip" style=${style}>${anchor.getAttribute('data-time-tip')}</span>`;
  render(tip(), host);
  const rect = anchor.getBoundingClientRect(), bubble = host.querySelector('.time-tip'), box = bubble.getBoundingClientRect();
  render(tip({ left: `${Math.max(6, Math.min(rect.left, window.innerWidth - box.width - 6))}px`, top: `${rect.bottom + box.height + 6 <= window.innerHeight ? rect.bottom + 4 : Math.max(6, rect.top - box.height - 4)}px` }), host);
}

export function installTimeTips(doc = document) {
  if (doc.__timeTips) return;
  doc.__timeTips = true;
  doc.addEventListener('mouseover', event => { const anchor = targetOf(event); if (anchor) show(anchor); });
  doc.addEventListener('mouseout', event => { if (targetOf(event)) hide(); });
  doc.addEventListener('focusin', event => { const anchor = targetOf(event); if (anchor) show(anchor); });
  doc.addEventListener('focusout', event => { if (targetOf(event)) hide(); });
  doc.addEventListener('touchstart', event => {
    const anchor = targetOf(event);
    if (!anchor) { hide(); return; }
    clearTimeout(touchTimer);
    touchTimer = setTimeout(() => { show(anchor); hideTimer = setTimeout(hide, SHOW_MS); }, HOLD_MS);
  }, { passive: true });
  for (const name of ['touchend', 'touchcancel', 'touchmove']) doc.addEventListener(name, () => clearTimeout(touchTimer), { passive: true });
  doc.addEventListener('scroll', hide, true);
}
installTimeTips();
