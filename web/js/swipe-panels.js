// A horizontal swipe on a phone (max-width 700px) opens and closes the side panels: left to right opens the rooms panel, right to left opens
// the agents panel, and the opposite swipe on an open panel closes it. The module only reads touch events and calls the two setters it is given;
// the panels draw themselves. Nothing here writes to the DOM.
//
// A touch is ignored (the browser's own gesture wins) when it starts within EDGE_PX of the left edge (Safari's Back), starts inside a
// horizontally scrollable element, starts while a dialog is open or a field has the focus, uses more than one finger, or ends with text selected.
// A swipe counts when it is at least MIN_PX long and dx is above RATIO times dy, so a vertical scroll is never one.
//
// The long press hook: a feature that owns a touch for a while (a long press on a proposed answer) calls setTouchGestureBusy(true) when its press
// starts and setTouchGestureBusy(false) when it ends. While it is set, touchGestureBusy() is true, a touch that starts is not tracked and a touch
// already tracked does not finish as a swipe. This is the one point the long press needs; the swipe code knows nothing else about it.
const EDGE_PX = 24, MIN_PX = 60, RATIO = 2;
let busy = false;
export const setTouchGestureBusy = value => { busy = !!value; };
export const touchGestureBusy = () => busy;

const scrollsSideways = (node, boundary) => {
  for (let el = node instanceof Element ? node : node?.parentElement; el && el !== boundary; el = el.parentElement) {
    if (el.scrollWidth <= el.clientWidth) continue;
    const overflow = getComputedStyle(el).overflowX;
    if (overflow === 'auto' || overflow === 'scroll') return true;
  }
  return false;
};
const editing = doc => {
  const el = doc.activeElement;
  return !!el && (el.isContentEditable || /^(INPUT|TEXTAREA|SELECT)$/.test(el.tagName));
};

// opts: phone() says whether the narrow layout is on; roomsOpen() and agentsOpen() say which panel is open; setRoomsOpen(open) and
// setAgentsOpen(open) change it.
export function installSwipePanels(opts, doc = document) {
  if (doc.__swipePanels) return;
  doc.__swipePanels = true;
  let start = null;
  doc.addEventListener('touchstart', event => {
    start = null;
    if (event.touches.length !== 1 || touchGestureBusy() || !opts.phone() || doc.querySelector('dialog[open]') || editing(doc)) return;
    const touch = event.touches[0];
    if (touch.clientX < EDGE_PX || scrollsSideways(event.target, doc.documentElement)) return;
    start = { x: touch.clientX, y: touch.clientY };
  }, { passive: true });
  doc.addEventListener('touchmove', event => { if (event.touches.length > 1) start = null; }, { passive: true });
  doc.addEventListener('touchcancel', () => { start = null; }, { passive: true });
  doc.addEventListener('touchend', event => {
    const from = start;
    start = null;
    const touch = event.changedTouches[0];
    if (!from || !touch || touchGestureBusy() || !doc.defaultView.getSelection().isCollapsed) return;
    const dx = touch.clientX - from.x, dy = Math.abs(touch.clientY - from.y);
    if (Math.abs(dx) < MIN_PX || Math.abs(dx) <= RATIO * dy) return;
    if (dx > 0) { if (opts.agentsOpen()) opts.setAgentsOpen(false); else if (!opts.roomsOpen()) opts.setRoomsOpen(true); }
    else if (opts.roomsOpen()) opts.setRoomsOpen(false);
    else if (!opts.agentsOpen()) opts.setAgentsOpen(true);
  }, { passive: true });
}
