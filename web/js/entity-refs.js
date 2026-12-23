// The one entity-reference registry every text surface uses: a kind names its pattern, resolver and renderer. Resolution
// reads only what the client already holds (a message's entities/mentions, the sidebar's room cards, live agents, the chat
// store and the composer's mention index): no fetches, no name for anything the reader may not see, and an id that cannot be
// resolved stays exactly as it was written. The module is pure apart from renderEntityRefs, which rewrites text nodes the
// Markdown renderer produced (the allowlist names this file) and never throws.
const KINDS = [
  /#(?<hashRoom>room_[A-Za-z0-9]+)/i,
  /\b(?<wtRoom>room_[A-Za-z0-9]+)-(?<suffix>[A-Za-z0-9][A-Za-z0-9_-]*)/i,
  /\b(?<room>room_[A-Za-z0-9]+)\b/i,
  /#(?<number>[1-9]\d{0,17})\b/,
  /@?(?<agent>agt_[A-Za-z0-9]+)/i,
  /@?(?<user>usr_[A-Za-z0-9]+)/i,
  /\b(?<message>msg_[A-Za-z0-9]+)\b/i,
  /\b(?<command>cmd_[A-Za-z0-9]+)\b/i,
  /@(?<mention>[a-z][a-z0-9_-]*(?:@[a-z0-9_.-]+)?)/i,
];
const TOKEN = new RegExp(KINDS.map(re => re.source).join('|'), 'gi');
const GLUE = /[\w&=/#]/;
const SKIP = 'code, pre, a, .msg-ref, .room-ref, .mention, .entity-ref, .md-escaped, .raw-codeblock';

function list(value) {
  if (!value) return [];
  if (Array.isArray(value)) return value;
  if (typeof value.get === 'function' && typeof value.values === 'function' && typeof value.entries === 'function') return [...value.values()];
  if (typeof value[Symbol.iterator] === 'function') return [...value];
  return Object.values(value);
}
const same = (a, b) => String(a || '').toLowerCase() === String(b || '').toLowerCase();

function blanksInlineCode(line) {
  let out = '', i = 0;
  while (i < line.length) {
    if (line[i] === '`') {
      const run = line.slice(i).match(/^`+/)[0], end = line.indexOf(run, i + run.length);
      if (end >= 0) { out += ' '.repeat(end + run.length - i); i = end + run.length; continue; }
    }
    out += line[i++];
  }
  return out;
}

// Masks inline code, fenced blocks and indented blocks so a token inside them stays literal, exactly as the Markdown renderer reads them.
function blanksCode(source) {
  const lines = source.split('\n'), masked = [];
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
        i = close + 1; continue;
      }
    }
    if (/^(\t| {4})/.test(lines[i]) && lines[i].trim() !== '' && (i === 0 || !lines[i - 1].trim())) {
      while (i < lines.length && /^(\t| {4})/.test(lines[i]) && lines[i].trim() !== '') { masked.push(' '.repeat(lines[i].length)); i++; }
      continue;
    }
    masked.push(blanksInlineCode(lines[i])); i++;
  }
  return masked.join('\n');
}

function entityName(entries, id, kinds) {
  for (const item of entries) if (item && kinds.includes(String(item.kind || '').toLowerCase()) && same(item.id, id) && item.name) return String(item.name);
  return '';
}
function findRoom(id, context, entitiesOnly) {
  const entities = list(context.entities);
  const hit = entities.find(item => item?.kind === 'room' && same(item.id, id));
  if (hit) return { name: hit.name ? String(hit.name) : '', entity: true };
  if (entitiesOnly) return null;
  for (const item of [...list(context.mentions), ...list(context.rooms)]) {
    if (item && same(item.id, id) && (item.title || item.name)) return { name: String(item.title || item.name), entity: true };
  }
  return null;
}
function agentName(id, context) {
  const named = entityName([...list(context.entities), ...list(context.mentions)], id, ['agent']);
  if (named) return named;
  for (const card of list(context.agents)) if (card && same(card.id, id) && (card.slug || card.name)) return String(card.slug || card.name);
  return '';
}
function userName(id, context) {
  const named = entityName([...list(context.entities), ...list(context.mentions)], id, ['user']);
  if (named) return named;
  for (const user of list(context.users)) if (user && same(user.id, id) && (user.login || user.name)) return String(user.login || user.name);
  return '';
}
function messageNo(id, context) {
  for (const message of list(context.messages)) if (message && same(message.id, id) && Number.isInteger(message.no)) return message.no;
  return null;
}
function commandLabel(id, context) {
  const pool = [...list(context.commands)];
  for (const card of list(context.agents)) if (card) pool.push(...list(card.running_commands));
  for (const job of pool) if (job && same(job.id, id) && job.label) return String(job.label);
  return '';
}
function entityRefContext(extra) { return extra && typeof extra === 'object' ? extra : {}; }

function resolveMatch(match, source, context) {
  const token = match[0], lower = token.toLowerCase(), groups = match.groups || {};
  const lib = k => groups[k] || '';
  try {
    if (lower.startsWith('#room_')) {
      const id = lib('hashRoom'), room = findRoom(id, context, true);
      if (room?.name) {
        const n = context.ordinals?.get?.(id) || 0;
        return { kind: 'room', className: 'room-ref', text: `#${room.name}${n > 1 ? `-${n}` : ''}`, href: `#${id}`, title: `Open ${room.name}` };
      }
      return { kind: 'room', className: 'room-ref room-ref-plain', text: room ? '#private-room' : '#unknown-room', plain: true };
    }
    if (lower.startsWith('room_')) {
      const roomPart = lib('wtRoom') || lib('room'), suffix = lib('suffix');
      const room = findRoom(roomPart, context, false);
      if (!room?.name) return null;
      const text = suffix ? `${room.name} · ${suffix}` : room.name;
      return { kind: 'room', className: suffix ? 'room-ref room-ref-worktree' : 'room-ref', text, href: `#${roomPart}`, title: suffix ? `Open ${room.name}` : `Open ${room.name}` };
    }
    if (/^#[1-9]/.test(token)) { const no = lib('number'); return { kind: 'number', className: 'msg-ref', text: `#${no}`, href: `#${no}`, no }; }
    if (/^@?agt_/i.test(token)) {
      const id = lib('agent'), name = agentName(id, context);
      if (!name) return null;
      return { kind: 'agent', className: 'entity-ref entity-ref-agent', text: `@${name.replace(/^@/, '')}`, title: name };
    }
    if (/^@?usr_/i.test(token)) {
      const id = lib('user'), name = userName(id, context);
      if (!name) return null;
      return { kind: 'user', className: 'entity-ref entity-ref-user', text: `@${name.replace(/^@/, '')}`, title: name };
    }
    if (/^msg_/i.test(token)) {
      const id = lib('message'), no = messageNo(id, context);
      if (no === null) return null;
      return { kind: 'message', className: 'msg-ref', text: `#${no}`, href: `#${no}`, no: String(no) };
    }
    if (/^cmd_/i.test(token)) {
      const id = lib('command'), label = commandLabel(id, context);
      return label ? { kind: 'command', className: 'entity-ref entity-ref-command', text: label, title: label } : null;
    }
    const raw = lib('mention').replace(/[-_]+$/, ''), tokenText = raw.toLowerCase(), mi = context.mentionIndex;
    if (!mi || !raw) return null;
    const kind = mi.resolve(tokenText);
    if (!kind) return null;
    const self = mi.isSelf?.(tokenText), profile = kind === 'mention' && mi.opensProfile?.(tokenText);
    return { kind: 'mention', className: kind === 'group' ? 'mention mention-group' : self ? 'mention mention-self' : 'mention', text: `@${raw}`, title: profile ? 'Open profile' : self ? 'You' : '', role: profile ? 'button' : '', tabIndex: profile ? 0 : undefined };
  } catch { return null; }
}

// The pieces of a text that carries entity references, each resolved token split out so a caller renders it its own way:
// named rooms become links (`#title`, or `title · suffix` for a worktree name), plain `#room_` keeps `#private-room` /
// `#unknown-room`, `#N`/`msg_` become message links, `@slug`/`@login` mentions, and agent/user/command ids become name chips.
// Unresolvable new kinds stay verbatim inside the surrounding text; null when the source carries no resolved token.
export function entityRefSegments(body, context) {
  let source;
  try { source = String(body ?? ''); } catch { return null; }
  if (!source || !/[#@]|(?:room|agt|usr|msg|cmd)_/i.test(source)) return null;
  try {
    const ctx = entityRefContext(context), masked = blanksCode(source), segments = [];
    let last = 0;
    TOKEN.lastIndex = 0;
    for (let match; (match = TOKEN.exec(masked)) !== null;) {
      const token = match[0], at = match.index;
      if (token.startsWith('#')) { if (at > 0 && GLUE.test(source[at - 1])) continue; }
      else if (!token.startsWith('@') && at > 0 && /[\w-]/.test(source[at - 1])) continue;
      let descriptor = null;
      try { descriptor = resolveMatch(match, source, ctx); } catch { descriptor = null; }
      if (!descriptor) continue;
      if (at > last) segments.push({ text: source.slice(last, at) });
      segments.push(descriptor);
      last = token.startsWith('@') && descriptor.kind === 'mention' ? at + descriptor.text.length : at + token.length;
    }
    if (!segments.length) return null;
    if (last < source.length) segments.push({ text: source.slice(last) });
    return segments;
  } catch { return null; }
}

export function entityRefsText(body, context) {
  try {
    const segments = entityRefSegments(body, context);
    return segments ? segments.map(segment => segment.text ?? '').join('') : String(body ?? '');
  } catch { return ''; }
}

function unwrapMentions(root) {
  for (const span of root.querySelectorAll('.mention')) span.replaceWith(root.ownerDocument.createTextNode(span.textContent));
  root.normalize();
}

// The DOM pass over rendered Markdown: unwraps old mention spans (an index change re-highlights them), then rewrites text
// nodes outside code, links and existing references. Every step is guarded, so a bad record renders the text as written.
export function renderEntityRefs(root, context) {
  try {
    if (!root || (root.nodeType !== 1 && root.nodeType !== 11)) return;
    const doc = root.ownerDocument || globalThis.document;
    if (!doc || typeof doc.createTreeWalker !== 'function') return;
    if (root.nodeType === 1) unwrapMentions(root);
    const ctx = entityRefContext(context);
    const walker = doc.createTreeWalker(root, 4, { acceptNode: node => node.parentElement?.closest(SKIP) ? 2 : 1 });
    const nodes = [];
    for (let node; (node = walker.nextNode());) nodes.push(node);
    for (const node of nodes) {
      try {
        const segments = entityRefSegments(node.nodeValue, ctx);
        if (!segments) continue;
        const fragment = doc.createDocumentFragment();
        for (const segment of segments) {
          const text = segment.text ?? '';
          if (!segment.kind) { if (text) fragment.append(doc.createTextNode(text)); continue; }
          const element = doc.createElement(segment.href ? 'a' : 'span');
          if (segment.className) element.className = segment.className;
          if (segment.href) element.setAttribute('href', segment.href);
          if (segment.title) element.setAttribute('title', segment.title);
          if (segment.no) element.setAttribute('data-no', segment.no);
          if (segment.role) element.setAttribute('role', segment.role);
          if (segment.tabIndex !== undefined) element.tabIndex = segment.tabIndex;
          element.textContent = text;
          fragment.append(element);
        }
        node.replaceWith(fragment);
      } catch { /* leave this node as written */ }
    }
  } catch { /* the surface still renders the source verbatim */ }
}
