// The text form of the room references a plain-text surface shows (a desktop
// notification's snippet, a room list's last-message preview): the same rules
// the chat's highlighter applies, without the links — a room the reader may
// see becomes `#<title>`, one the entity carries without a name
// `#private-room`, and an id no entity names (unknown or deleted, including a
// body that carries no entities at all) `#unknown-room`.
const TOKEN = /#(room_[a-z0-9]+)/gi;

// The pieces of a text that carries room tokens, each token split out so a
// caller renders them its own way: a named room becomes its `#<title>` with
// its href and tooltip (the per-view ordinals, first appearance keeps the
// plain title, disambiguate a shared title — the ordinals argument applies
// only where the caller's view supplies them, the chat's popup preview; a
// plain-text surface without a view, the sidebar preview and the OS
// notification snippet, carries the plain title), an entity without a name
// and an id no entity names become the plain `#private-room` /
// `#unknown-room` piece (marked `plain`); the text between the tokens is
// passed through. Null when the source carries no room token, so the caller
// renders the source as it is.
export function roomRefSegments(body, entities, ordinals) {
  const list = Array.isArray(entities) ? entities : [];
  const source = String(body || '');
  if (!source.includes('#')) return null;
  const segments = [];
  let last = 0;
  TOKEN.lastIndex = 0;
  for (let match; (match = TOKEN.exec(source)) !== null;) {
    const entity = list.find(item => item?.kind === 'room' && String(item.id || '').toLowerCase() === match[1].toLowerCase());
    if (match.index > last) segments.push({ text: source.slice(last, match.index) });
    if (entity?.name) {
      const n = ordinals?.get(entity.id) || 0;
      segments.push({ text: `#${entity.name}${n > 1 ? `-${n}` : ''}`, href: `#${entity.id}`, title: `Open ${entity.name}` });
    } else {
      segments.push({ text: entity ? '#private-room' : '#unknown-room', plain: true });
    }
    last = match.index + match[0].length;
  }
  if (!segments.length) return null;
  if (last < source.length) segments.push({ text: source.slice(last) });
  return segments;
}

export function roomRefsText(body, entities) {
  const segments = roomRefSegments(body, entities);
  return segments ? segments.map(segment => segment.text).join('') : String(body || '');
}
