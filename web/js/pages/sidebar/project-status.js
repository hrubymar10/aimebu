import { createPortal, html, useLayoutEffect, useRef, useState } from '../../ui.js';

// The reason a room stands behind its count, in words: a room that needs you is
// either waiting on an answer (an open attention item) or holds an agent's
// unseen finish; a held room is paused; a working room is working.
const REASONS = {
  needs: room => (room.attention_open || 0) > 0 ? 'needs an answer' : 'finished',
  waiting: () => 'paused',
  working: () => 'working',
};
const KIND_LABEL = { needs: 'Needs you', waiting: 'Waiting', working: 'Working' };
const CAP = 5;
const kindOf = counts => counts.needs ? 'needs' : counts.waiting ? 'waiting' : 'working';

// The rooms the pill stands for: the highest-priority count's rooms, first the one a click opens.
export const statusFocus = counts => counts.rooms[kindOf(counts)][0] || null;

// The rooms line of the tooltip and accessible name: the rooms behind the shown status, each with its reason in words, at most five named then "and N more".
export const statusRoomsLine = counts => {
  const kind = kindOf(counts), list = counts.rooms[kind];
  const named = list.slice(0, CAP).map(room => `${room.title} (${REASONS[kind](room)})`);
  const more = list.length - named.length;
  return `${KIND_LABEL[kind]}: ${named.join(', ')}${more > 0 ? ` and ${more} more` : ''}`;
};

// The overview under the rooms line: every count, in the pill's own words.
export const statusSummary = ({ needs, waiting, workingAgents }) => `${needs} need you, ${waiting} waiting, ${workingAgents} working`;

function Mark({ kind, size = 11 }) {
  const shape = kind === 'needs' ? html`<path d="M6 1 11 11H1Z" />`
    : kind === 'waiting' ? html`<rect x="2" y="2" width="8" height="8" rx="1" />`
      : html`<circle cx="6" cy="6" r="4" />`;
  return html`<svg class=${`project-status-mark project-status-${kind}`} width=${size} height=${size} viewBox="0 0 12 12" fill="currentColor" aria-hidden="true">${shape}</svg>`;
}

function VariantA({ counts }) {
  const kind = kindOf(counts);
  const label = kind === 'needs' ? counts.needs === 1 ? 'Needs you' : `${counts.needs} need you`
    : kind === 'waiting' ? `${counts.waiting} waiting` : `${counts.workingAgents} working`;
  return html`<span class=${`project-status-a project-status-${kind}`}><${Mark} kind=${kind} />${label}</span>`;
}

export function ProjectStatus({ counts, id, projectName, folded, onOpen }) {
  if (!counts || !(counts.needs + counts.waiting + counts.working)) return null;
  const rooms = statusRoomsLine(counts), summary = statusSummary(counts);
  const working = kindOf(counts) === 'working';
  const label = working ? `Open ${projectName} room — ${counts.workingAgents} ${counts.workingAgents === 1 ? 'agent' : 'agents'} working`
    : folded ? `Expand ${projectName}: ${rooms}.` : `${projectName}: ${rooms}. Click to open.`;
  const pillRef = useRef(null), tooltipRef = useRef(null), [shown, setShown] = useState(false), [place, setPlace] = useState(null);
  // Opening a room re-renders the list and can slide the pill under a still pointer, which delivers a
  // mouseenter the pointer never made (and Safari fires no mouseleave when the element moves, not the
  // pointer). A click disarms hover until a real pointermove over the pill.
  const armed = useRef(true), lastActive = useRef(undefined), pointerAt = useRef(0), shownAt = useRef(0);
  const show = () => { shownAt.current = performance.now(); setShown(true); };
  // The tooltip's coordinates are the component's state, drawn through Preact; the layout effect only measures and stores them.
  useLayoutEffect(() => {
    if (!shown) return undefined;
    const place = () => {
      const pill = pillRef.current?.getBoundingClientRect(), tooltip = tooltipRef.current;
      if (!pill || !tooltip) return;
      const tip = tooltip.getBoundingClientRect();
      setPlace({
        left: Math.max(6, Math.min(pill.right - tip.width, window.innerWidth - tip.width - 6)),
        top: pill.bottom + tip.height + 6 <= window.innerHeight ? pill.bottom + 4 : Math.max(6, pill.top - tip.height - 4),
      });
    };
    place();
    const hide = () => setShown(false);
    const check = () => { const pill = pillRef.current; if (pill && !pill.matches(':hover') && document.activeElement !== pill) setShown(false); };
    // A scroll just after the tooltip appears is the reveal scroll of a hover or a focus, not a person scrolling it away.
    const onScroll = () => { if (performance.now() - shownAt.current > 250) setShown(false); };
    const watched = pillRef.current?.closest('#projects') || pillRef.current;
    const observer = typeof ResizeObserver === 'function' && watched ? new ResizeObserver(check) : null;
    observer?.observe(watched);
    window.addEventListener('resize', hide);
    window.addEventListener('scroll', onScroll, true);
    window.addEventListener('popstate', hide);
    window.addEventListener('hashchange', hide);
    return () => {
      observer?.disconnect();
      window.removeEventListener('resize', hide);
      window.removeEventListener('scroll', onScroll, true);
      window.removeEventListener('popstate', hide);
      window.removeEventListener('hashchange', hide);
    };
  }, [shown, rooms, label]);
  // Walking to another room rewrites the list, and a moved pill may no longer be under the pointer; hide then.
  useLayoutEffect(() => {
    if (!shown) { lastActive.current = undefined; return; }
    const active = document.querySelector('.room-item.active')?.closest('[data-room-id]')?.dataset.roomId || null;
    if (lastActive.current === undefined) lastActive.current = active;
    else if (lastActive.current !== active) { setShown(false); return; }
    const pill = pillRef.current;
    if (pill && !pill.matches(':hover') && document.activeElement !== pill) setShown(false);
  });
  return html`<span class="project-status-wrap"><button ref=${pillRef} type="button" class="row-btn project-status" aria-label=${label} aria-describedby=${id} onClick=${() => { armed.current = false; setShown(false); onOpen?.(statusFocus(counts)); }} onPointerDown=${() => { pointerAt.current = Date.now(); }} onPointerMove=${event => { if (event.pointerType === 'touch') return; armed.current = true; show(); }} onMouseEnter=${() => { if (armed.current) show(); }} onMouseLeave=${() => setShown(false)} onFocus=${event => { if (event.target.matches(':focus-visible') || Date.now() - pointerAt.current > 250) show(); }} onBlur=${() => setShown(false)}><${VariantA} counts=${counts} /></button><span class="sr-only" id=${id}>${summary}</span>${shown && createPortal(html`<span ref=${tooltipRef} class="project-status-tooltip" role="tooltip" style=${place ? { left: `${place.left}px`, top: `${place.top}px` } : undefined}><span class="project-status-tooltip-rooms">${working ? label : rooms}</span><span class="project-status-tooltip-summary">${summary}</span></span>`, document.body)}</span>`;
}
