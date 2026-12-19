// The usage popover of one message: opened from the chart icon next to the message number, closed by Escape or a click elsewhere, and
// it hands focus back to the icon. The wording is in message-usage-format.js.
//
// The popover is a Preact component drawn into a root element of its own at the end of <body> (see `host` below);
// the row's usage button reads `usageOpenID` for its aria-expanded, so no code writes into a row the rows own.
import { usageRows, usageNotes, inputTooltip } from './message-usage-format.js';
import { focusPopover } from './popover-focus.js';
import { claimPopover, closePopover, releasePopover } from './popover-owner.js';
import { html, render, Fragment, useLayoutEffect, useRef, useState, signal } from './ui.js';

// Which message's usage popover is open ('' when none): rows.js compares it to the message id for aria-expanded.
export const usageOpenID = signal('');

let state = null; // { id, usage, button, at, host } — at is the button's viewport rect at open time; host is the popover's own root element
// The popover renders into a host of its own, appended to <body>: a render into <body> itself would adopt the other hosts already there (the room menu's)
// as its own DOM and remove them when it closes.

export function closeMessageUsage(restoreFocus = true) {
  if (state) closePopover(state.handle, restoreFocus);
}

function closeUsageFromOwner(handle, restoreFocus = false) {
  if (!state || state.handle !== handle) { releasePopover(handle); return; }
  const { button, host, onKey, onPointer } = state;
  state = null;
  usageOpenID.value = '';
  document.removeEventListener('keydown', onKey, true);
  document.removeEventListener('pointerdown', onPointer, true);
  render(null, host); host.remove();
  if (restoreFocus && button.isConnected) button.focus({ preventScroll: true });
  releasePopover(handle);
}

function UsagePopover({ id, usage }) {
  const box = useRef(null);
  const [at, setAt] = useState(null);
  // Below the icon, kept inside the window. Measured in a layout effect and applied at once, so nothing paints at the staging position.
  useLayoutEffect(() => {
    const node = box.current, rect = state.at, width = node.offsetWidth, height = node.offsetHeight;
    const left = Math.max(8, Math.min(rect.left, window.innerWidth - width - 8));
    const below = rect.bottom + 6 + height <= window.innerHeight - 8;
    setAt({ left: left + window.scrollX, top: (below ? rect.bottom + 6 : Math.max(8, rect.top - height - 6)) + window.scrollY });
  }, [id]);
  useLayoutEffect(() => { if (at) focusPopover(box.current); }, [!!at]); // visible first: a hidden element takes no focus
  return html`<div class="usage-popover" role="dialog" aria-label="Usage of this message" ref=${box} style=${at ? `left:${at.left}px;top:${at.top}px` : 'left:0;top:0;visibility:hidden'}>
    <dl class="usage-popover-rows">${usageRows(usage).map(([label, value]) => html`<${Fragment} key=${label}><dt>${label}</dt><dd title=${label === 'Input' ? inputTooltip(usage) : undefined}>${value}</dd><//>`)}</dl>
    ${usageNotes(usage).map(note => html`<p class="usage-popover-note" key=${note}>${note}</p>`)}
  </div>`;
}

export function toggleMessageUsage(button, message) {
  const usage = message?.usage;
  const same = state?.button === button;
  if (same) { closeMessageUsage(true); return; }
  closeMessageUsage(false);
  if (!usage) return;
  const host = document.createElement('div'); host.style.display = 'contents'; document.body.append(host);
  const handle = {
    anchor: button,
    contains: node => !!document.querySelector('.usage-popover')?.contains(node),
    close: restoreFocus => closeUsageFromOwner(handle, restoreFocus),
  };
  const onKey = event => {
    if (!state || state.handle !== handle) return;
    if (event.key === 'Escape') { event.preventDefault(); closePopover(handle, true); }
  };
  const onPointer = event => {
    if (!state || state.handle !== handle) return;
    const popover = host.querySelector('.usage-popover');
    if (popover && !popover.contains(event.target) && !button.contains(event.target)) closePopover(handle, false);
  };
  claimPopover(handle);
  state = { id: `${button.closest('.thread-entry') ? 'thread' : 'main'}:${message.id}`, usage, button, at: button.getBoundingClientRect(), host, handle, onKey, onPointer };
  usageOpenID.value = state.id;
  document.addEventListener('keydown', onKey, true);
  document.addEventListener('pointerdown', onPointer, true);
  render(html`<${UsagePopover} key=${state.id} id=${state.id} usage=${usage} />`, host);
}
