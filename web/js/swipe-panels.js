// A horizontal swipe on a phone (max-width 700px) opens and closes the side panels. A swipe that starts within EDGE_PX of the left edge and moves
// right opens the rooms panel; one that starts within EDGE_PX of the right edge and moves left opens the agents panel. The opposite swipe on an
// open panel closes it from anywhere, so the edge only counts for opening. The module only reads touch events and calls the two setters it is
// given; the panels draw themselves. Nothing here writes to the DOM.
//
// The edge zones are measured from the viewport and move inward by the safe-area insets (a notch in landscape): the --swipe-inset-left and
// --swipe-inset-right custom properties (web/css/base.css) hold env(safe-area-inset-left/right), read through getComputedStyle.
//
// A touch is ignored (the browser's own gesture wins) when it starts inside a horizontally scrollable element, starts while a dialog is open or
// a field has the focus, uses more than one finger, or ends with text selected. A swipe counts when it is at least MIN_PX long and dx is above
// RATIO times dy, so a vertical scroll is never one. Once the vertical movement is larger than the horizontal one, the gesture is cancelled.
//
// The long press hook: a feature that owns a touch for a while (a long press on a proposed answer) calls setTouchGestureBusy(true) when its press
// starts and setTouchGestureBusy(false) when it ends. While it is set, touchGestureBusy() is true, a touch that starts is not tracked and a touch
// already tracked does not finish as a swipe. This is the one point the long press needs; the swipe code knows nothing else about it.
const EDGE_PX = 20, MIN_PX = 60, RATIO = 2;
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
// The safe-area inset of one side in CSS px; 0 when the property is missing or not a length.
const inset = (doc, name) => parseFloat(getComputedStyle(doc.documentElement).getPropertyValue(name)) || 0;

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
    if (scrollsSideways(event.target, doc.documentElement)) return;
    const width = doc.defaultView.innerWidth;
    // The edge a swipe may open from: a start in the left zone can open rooms, one in the right zone can open agents.
    const leftEdge = touch.clientX <= EDGE_PX + inset(doc, '--swipe-inset-left');
    const rightEdge = touch.clientX >= width - EDGE_PX - inset(doc, '--swipe-inset-right');
    start = { x: touch.clientX, y: touch.clientY, leftEdge, rightEdge };
  }, { passive: true });
  doc.addEventListener('touchmove', event => {
    if (!start) return;
    const touch = event.touches[0];
    if (event.touches.length > 1 || !touch || Math.abs(touch.clientY - start.y) > Math.abs(touch.clientX - start.x)) start = null;
  }, { passive: true });
  doc.addEventListener('touchcancel', () => { start = null; }, { passive: true });
  doc.addEventListener('touchend', event => {
    const from = start;
    start = null;
    const touch = event.changedTouches[0];
    if (!from || !touch || touchGestureBusy() || !doc.defaultView.getSelection().isCollapsed) return;
    const dx = touch.clientX - from.x, dy = Math.abs(touch.clientY - from.y);
    if (Math.abs(dx) < MIN_PX || Math.abs(dx) <= RATIO * dy) return;
    if (dx > 0) {
      if (opts.agentsOpen()) opts.setAgentsOpen(false);
      else if (!opts.roomsOpen() && from.leftEdge) opts.setRoomsOpen(true);
    } else if (opts.roomsOpen()) opts.setRoomsOpen(false);
    else if (!opts.agentsOpen() && from.rightEdge) opts.setAgentsOpen(true);
  }, { passive: true });
}
