// The swipe panels' option object for the real app layout: the same gesture engine (web/js/swipe-panels.js) driven by the phone drawer or, on
// a touch screen wider than a phone, by the desktop column toggles. A left-edge swipe right opens Rooms, a right-edge swipe left opens
// Members; on the wide layout an edge swipe acts only on that side's own column, so an edge swipe on an already-open column calls neither
// setter, while a middle swipe closes an open column (the phone's close-anywhere chain). Above 900px the columns stay open together; at
// 701-900px on a coarse pointer the toggles themselves keep one side panel open at a time (the TABLET side-panel-open chain in
// web/js/app.js and web/js/pages/agents/page.js), so a swipe that opens a closed column closes the other one exactly like the header
// toggles. The phone path keeps the close-anywhere behaviour.
// touchWide says whether the touch gesture should drive the desktop columns: a touch screen wider than a phone (the engine's own edge zones
// and exclusions already say "touch"; this only splits phone from wide), so a mouse-driven desktop window still does not swipe.
const wideTouch = () => matchMedia('(min-width: 701px) and (pointer: coarse)').matches;

export function swipePanelOpts(refs) {
  const { appView, agents, inbox, setRoomsOpen, setRoomsCollapsed } = refs;
  const phone = () => matchMedia('(max-width: 700px)').matches;
  const has = name => appView.classList.contains(name);
  // On a phone the members drawer lives inside the chat pane, which only exists once chat-open is set and is hidden with no
  // room selected (web/css/layout.css, web/css/components-app.css). While the Inbox is open its own view covers the app, so a
  // right-edge swipe must not leave the members drawer armed behind it; the Inbox is closed by its button, a tab or the full app reset.
  const members = () => phone() && has('chat-open') && !has('no-room') && !has('inbox-open');
  return {
    phone,
    touchWide: wideTouch,
    roomsOpen: () => phone() ? has('rooms-open') : !has('rooms-collapsed'),
    agentsOpen: () => members() ? agents.panel.classList.contains('mobile-open') : !phone() && !document.querySelector('.chat').classList.contains('agents-collapsed'),
    setRoomsOpen: open => { if (open) inbox.hide(); if (phone()) setRoomsOpen(open); else setRoomsCollapsed(!open); },
    setAgentsOpen: open => { if (phone()) { if (open && !members()) return; agents.setMobileOpen(open); } else agents.setDesktopOpen(open); },
  };
}
