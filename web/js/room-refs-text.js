// The text form of the room references a plain-text surface shows (a desktop
// notification's snippet, a room list's last-message preview): the same rules
// the chat's highlighter applies, without the links — a room the reader may
// see becomes `#<title>`, one the entity carries without a name
// `#private-room`, and an id no entity names (unknown or deleted, including a
// body that carries no entities at all) `#unknown-room`. Only live prose
// counts: a `#` glued to a preceding word character or URL fragment
// (`foo#room_x`, `page#room_x`) is part of that word, and a token inside
// inline code (`#room_x`), a fenced code block or an indented code block at a
// block boundary stays literal — the same guard and code skipping the chat's
// renderer applies.
const TOKEN = /#(room_[a-z0-9]+)/gi;

// The characters that glue a `#` to what precedes it: a word character, or
// the punctuation of a URL fragment, an entity escape or another reference.
const GLUE = /[\w&=/#]/;

// blanksCode returns source with every inline code span, fenced code block and
// indented code block replaced by spaces of the same length, so a token match found in the
// blanked text maps back onto the span of source it hides. An unclosed fence
// is shown as typed, so its opening line stays prose, as the chat renders it.
function blanksCode(source) {
  const lines = source.split('\n');
  const masked = [];
  let i = 0;
  while (i < lines.length) {
    const open = lines[i].match(/^ {0,3}(`{3,}|~{3,})(.*)$/);
    if (open && (open[1][0] === '~' || !open[2].includes('`'))) {
      let close = i + 1;
      while (close < lines.length) {
        const end = lines[close].match(/^ {0,3}(`+|~+)[ \t]*$/);
        if (end && end[1][0] === open[1][0] && end[1].length >= open[1].length) break;
        close++;
      }
      if (close < lines.length) {
        for (let j = i; j <= close; j++) masked.push(' '.repeat(lines[j].length));
        i = close + 1;
        continue;
      }
    }
    if (/^(\t| {4})/.test(lines[i]) && lines[i].trim() !== '' && (i === 0 || !lines[i - 1].trim())) {
      while (i < lines.length && /^(\t| {4})/.test(lines[i]) && lines[i].trim() !== '') {
        masked.push(' '.repeat(lines[i].length));
        i++;
      }
      continue;
    }
    masked.push(blanksInlineCode(lines[i]));
    i++;
  }
  return masked.join('\n');
}

// blanksInlineCode blanks a line's inline code spans: a backtick run hides
// itself and the text up to the matching same-length run, as the chat's
// inline parser reads it; an unpaired run and the prose around the spans
// stay as they are.
function blanksInlineCode(line) {
  let out = '';
  let i = 0;
  while (i < line.length) {
    if (line[i] === '`') {
      const run = line.slice(i).match(/^`+/)[0];
      const end = line.indexOf(run, i + run.length);
      if (end >= 0) {
        out += ' '.repeat(end + run.length - i);
        i = end + run.length;
        continue;
      }
    }
    out += line[i];
    i++;
  }
  return out;
}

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
  const masked = blanksCode(source);
  const segments = [];
  let last = 0;
  TOKEN.lastIndex = 0;
  for (let match; (match = TOKEN.exec(masked)) !== null;) {
    if (match.index > 0 && GLUE.test(source[match.index - 1])) continue;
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
