// The text form of the room references a plain-text surface shows (a desktop
// notification's snippet): the same rules the chat's highlighter applies,
// without the links — a room the reader may see becomes `#<title>`, one the
// entity carries without a name `#private-room`, and an id no entity names
// (unknown or deleted) `#unknown-room`.
const TOKEN = /#(room_[a-z0-9]+)/gi;

export function roomRefsText(body, entities) {
  const list = Array.isArray(entities) ? entities : [];
  if (!list.length || !String(body || '').includes('#')) return String(body || '');
  return body.replace(TOKEN, (whole, id) => {
    const entity = list.find(item => item?.kind === 'room' && String(item.id || '').toLowerCase() === id.toLowerCase());
    if (entity?.name) return `#${entity.name}`;
    return entity ? '#private-room' : '#unknown-room';
  });
}
