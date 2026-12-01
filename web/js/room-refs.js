import { MentionAutocomplete } from './mentions.js';
// Room references: a body stores `#room_<id>` (the room's full id, as agents write it); a person may type
// `#<title>` and the composer resolves it to the id on send — an exact, case-insensitive title match against
// the rooms the person can see, a bare `#<number>` (a message reference) and an id typed directly left alone.
// How a referenced room is shown in a rendered body is the highlighter's (room-refs-highlight.js).
const TYPED = /(^|\s)#([a-z0-9][a-z0-9_.+\-/]*)/gi;
// The room-ref autocomplete is the mention autocomplete over a RoomRefIndex: the base class's refresh reads
// this.index.candidates(prefix), which the index provides; only the token differs.
export class RoomRefAutocomplete extends MentionAutocomplete {
  match() {
    const before = this.draft.value.slice(0, this.draft.selectionStart);
    const match = /(^|\s)#([a-z0-9]*)$/i.exec(before);
    return match ? { start: before.length - match[2].length - 1, prefix: match[2].toLowerCase() } : null;
  }
}

export class RoomRefIndex {
  constructor(rooms = []) {
    this.rooms = rooms.filter(room => room?.id && room?.title);
    // The rooms the person can see, keyed by their lower-cased title.
    this.byTitle = new Map();
    for (const room of this.rooms) {
      const key = String(room.title).toLowerCase();
      const held = this.byTitle.get(key) || [];
      held.push(room);
      this.byTitle.set(key, held);
    }
  }
  // The room id a typed `#<token>` names: one visible room whose title equals the token; nothing for a bare
  // number (a message reference), an id typed directly, or a title two or more visible rooms share.
  resolve(token) {
    const lower = String(token || '').toLowerCase();
    if (!lower || /^room_[a-z0-9]+$/.test(lower) || /^[0-9]+$/.test(lower)) return null;
    const held = this.byTitle.get(lower);
    return held && held.length === 1 ? held[0].id : null;
  }
  // The draft with every typed title that names exactly one visible room replaced by the room's id.
  rewrite(text) {
    return String(text || '').replace(TYPED, (whole, lead, token) => {
      const id = this.resolve(token);
      return id ? `${lead}#${id}` : whole;
    });
  }
  // The picker's candidates: the visible rooms whose title starts with what was typed. The row shows `#<title>`
  // as the key and the room's id as the hint, while the insert stays the canonical `#room_<id>` reference.
  candidates(prefix) {
    const match = room => !prefix || String(room.title).toLowerCase().startsWith(prefix);
    return this.rooms.filter(match).map(room => ({ insertText: `#${room.id}`, label: `#${room.title}`, hint: room.id }));
  }
}

// The ordinals of one view: the rooms its messages name, in order of first appearance; a title two rooms
// share shows the later ones as `#<title>-2`, `#<title>-3`, ... Returns the map (room id → ordinal, absent
// or 1 when plain) and a signature that changes whenever the naming does.
export function roomOrdinals(messages) {
  const seen = new Map(); // lower title → [room ids in appearance order]
  for (const message of messages) {
    for (const entity of message?.entities || []) {
      if (entity?.kind !== 'room' || !entity.id || !entity.name) continue;
      const key = String(entity.name).toLowerCase();
      const held = seen.get(key) || [];
      if (!held.includes(entity.id)) { held.push(entity.id); seen.set(key, held); }
    }
  }
  const ordinals = new Map();
  let signature = '';
  for (const held of seen.values()) {
    for (let index = 1; index < held.length; index++) { ordinals.set(held[index], index + 1); signature += `${held[index]}:${index + 1},`; }
  }
  return { ordinals, signature };
}
