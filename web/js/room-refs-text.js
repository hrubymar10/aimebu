// The plain-text form of the entity references a surface shows (a desktop notification's snippet, a room list's preview,
// a system preview): the same registry rules as the chat's renderer, without links. A named room becomes `#<title>` (or
// `<title> · suffix` for a worktree), a `#room_` entity without a name `#private-room`, an unnamed one `#unknown-room`;
// other kinds render as their resolved name or stay verbatim when they cannot be resolved. Code spans and blocks stay literal.
import { entityRefSegments } from './entity-refs.js';

export function roomRefSegments(body, entities, ordinals, extra) {
  return entityRefSegments(body, { ...(extra && typeof extra === 'object' ? extra : {}), entities: Array.isArray(entities) ? entities : [], ordinals });
}

export function roomRefsText(body, entities, context) {
  const segments = roomRefSegments(body, entities, context?.ordinals, context);
  return segments ? segments.map(segment => segment.text ?? '').join('') : String(body || '');
}
