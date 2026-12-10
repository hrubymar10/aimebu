// The "Worker output" links: stop notices and recovery notes name an agent's output as /api/rooms/{room}/agents/{agent}/output — as a
// system row's anchor (summary_link) or as a Markdown link in a message body or an Inbox item — and following one used to navigate the whole
// window to the raw API page, which on aimebu-app-mac (no back button) traps the person. One delegated listener covers every place such a link
// is drawn, present and future: a click opens the in-app agent log dialog instead and never moves the window. The href stays on the element,
// so copy-link and right-click still work. The path is what the server writes into the notes (internal/store/stop_notice.go, recovery.go).

// Intercepts every click (and middle click) on an agent-output link and hands { roomID, agentID, opener } to `open`; the opener is the anchor
// itself, for the focus to come back to. Modifier clicks are intercepted too: ctrl/cmd/shift would open a new tab or window, which traps the
// app window just the same. Only a same-origin link of that exact path counts. The listener runs in the capture phase, so nothing inside can
// stop it from keeping the window still. Returns the remover.
export function watchAgentOutputLinks(open) {
  const follow = event => {
    if (event.defaultPrevented || event.button > 1) return;
    const anchor = event.target?.closest?.('a[href]');
    if (!anchor) return;
    let url; try { url = new URL(anchor.getAttribute('href'), location.href); } catch { return; }
    const match = url.origin === location.origin && /^\/api\/rooms\/([^/]+)\/agents\/([^/]+)\/output$/.exec(url.pathname);
    if (!match) return;
    event.preventDefault();
    open({ roomID: match[1], agentID: match[2], opener: anchor });
  };
  document.addEventListener('click', follow, true);
  document.addEventListener('auxclick', follow, true);
  return () => { document.removeEventListener('click', follow, true); document.removeEventListener('auxclick', follow, true); };
}
