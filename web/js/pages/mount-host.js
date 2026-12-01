// The one raw-DOM helper a page adapter may use: it makes, places, clears or moves the host element a page or a panel mounts into, so an adapter never
// builds elements by hand (docs/design/frontend-preact.md, "Hosts"; the static DOM rule planned there allowlists exactly this file and download-anchor.js).

// Makes the host (a `tag` element carrying its identity attributes) and places it: after `after`, before `before`, or last in `parent` — document.body
// when nothing is given, detached when `parent` is null. Answers { node, place, destroy }.
export function mountHost({ tag = 'div', id = '', className = '', label = '', labelledBy = '', attrs = {}, parent, before, after } = {}) {
  const node = document.createElement(tag);
  if (id) node.id = id;
  if (className) node.className = className;
  if (label) node.setAttribute('aria-label', label);
  if (labelledBy) node.setAttribute('aria-labelledby', labelledBy);
  for (const [name, value] of Object.entries(attrs)) {
    if (value === null || value === undefined || value === false) continue;
    node.setAttribute(name, value === true ? '' : value);
  }
  const place = ({ parent: to = document.body, before: beforeNode = null, after: afterNode = null } = {}) => {
    if (beforeNode) beforeNode.before(node);
    else if (afterNode) afterNode.after(node);
    else if (to) to.append(node);
  };
  place({ parent, before, after });
  return { node, place, destroy: () => node.remove() };
}

// Empties a static container before a page is mounted into it: the page's tree replaces whatever an earlier session left there.
export function clearHost(node) { node.replaceChildren(); }

// Moves an existing element between its places: a page body two dialogs share, a header button a form borrows and gives back.
export function moveHost(node, { parent = document.body, before = null, after = null } = {}) {
  if (before) before.before(node);
  else if (after) after.after(node);
  else parent.append(node);
}
