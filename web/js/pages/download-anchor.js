// The one raw-DOM helper a download may use: the browser starts a download only from a real link, so the anchor is made, clicked and dropped at once
// (docs/design/frontend-preact.md, "Hosts"; the static DOM rule planned there allowlists exactly this file and mount-host.js).
export function downloadAnchor(url, name) {
  const link = document.createElement('a');
  link.href = url;
  link.download = name;
  document.body.append(link);
  link.click();
  link.remove();
}
