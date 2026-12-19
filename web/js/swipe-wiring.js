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
  return {
    phone: () => matchMedia('(max-width: 700px)').matches,
    touchWide: wideTouch,
    roomsOpen: () => matchMedia('(max-width: 700px)').matches ? appView.classList.contains('rooms-open') : !appView.classList.contains('rooms-collapsed'),
    agentsOpen: () => matchMedia('(max-width: 700px)').matches ? agents.panel.classList.contains('mobile-open') : !document.querySelector('.chat').classList.contains('agents-collapsed'),
    setRoomsOpen: open => { if (open) inbox.hide(); if (matchMedia('(max-width: 700px)').matches) setRoomsOpen(open); else setRoomsCollapsed(!open); },
    setAgentsOpen: open => { if (matchMedia('(max-width: 700px)').matches) agents.setMobileOpen(open); else agents.setDesktopOpen(open); },
  };
}
