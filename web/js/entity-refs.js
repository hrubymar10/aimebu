// The one entity-reference registry every text surface uses: each kind is one entry with its pattern, resolver and renderer
// descriptor; adding a kind is one KINDS entry (registerEntityRefKind adds it at run time for tests). Resolution reads only
// what the client already holds (a message's entities/mentions, the sidebar's room cards, live agents, the chat store and
// the composer's mention index): no fetches, no name for anything the reader may not see, and an id that cannot be resolved
// stays as it was written. The module is pure apart from renderEntityRefs, which rewrites text nodes the Markdown renderer
// produced (the allowlist names this file) and never throws.
function matchGroup(match, name) { return match.groups?.[name] || ''; }
function describe(entry, resolved) {
  let render = null;
  try { render = typeof entry.render === 'function' ? entry.render(resolved) : entry.render; } catch { return null; }
  if (!render || (render.tag !== 'a' && render.tag !== 'span')) return null;
  const out = { kind: entry.name, tag: render.tag, className: render.className || '', text: resolved.text };
  if (render.href !== undefined) out.href = render.href;
  if (render.title !== undefined) out.title = render.title;
  if (render.no !== undefined) out.no = String(render.no);
  if (render.role !== undefined) out.role = render.role;
  if (render.tabIndex !== undefined) out.tabIndex = render.tabIndex;
  return out;
}

const KINDS = [
  {
    name: 'room',
    pattern: /#(?<hashRoom>room_[A-Za-z0-9]+)/i,
    resolve(match, context, ctx) {
      const id = matchGroup(match, 'hashRoom'), room = findRoom(id, context, true);
      if (room?.name) {
        const n = context.ordinals?.get?.(id) || 0;
        return { text: `#${room.name}${n > 1 ? `-${n}` : ''}`, href: `#${id}`, title: `Open ${room.name}` };
      }
      if (ctx.keepUnresolved) return null;
      return { text: room ? '#private-room' : '#unknown-room', plain: true };
    },
    render: resolved => resolved.plain
      ? { tag: 'span', className: 'room-ref room-ref-plain' }
      : { tag: 'a', className: 'room-ref', href: resolved.href, title: resolved.title },
  },
  {
    name: 'room',
    pattern: /\b(?<wtRoom>room_[A-Za-z0-9]+)-(?<suffix>[A-Za-z0-9][A-Za-z0-9_-]*)/i,
    resolve(match, context) {
      const roomPart = matchGroup(match, 'wtRoom'), suffix = matchGroup(match, 'suffix');
      const room = findRoom(roomPart, context, false);
      if (!room?.name) return null;
      return { text: suffix ? `${room.name} · ${suffix}` : room.name, href: `#${roomPart}`, title: `Open ${room.name}`, worktree: !!suffix };
    },
    render: resolved => ({ tag: 'a', className: resolved.worktree ? 'room-ref room-ref-worktree' : 'room-ref', href: resolved.href, title: resolved.title }),
  },
  {
    name: 'room',
    pattern: /\b(?<room>room_[A-Za-z0-9]+)\b/i,
    resolve(match, context) {
      const id = matchGroup(match, 'room'), room = findRoom(id, context, false);
      if (!room?.name) return null;
      return { text: room.name, href: `#${id}`, title: `Open ${room.name}` };
    },
    render: resolved => ({ tag: 'a', className: 'room-ref', href: resolved.href, title: resolved.title }),
  },
  {
    name: 'number',
    pattern: /#(?<number>[1-9]\d{0,17})\b/,
    resolve(match) {
      const no = matchGroup(match, 'number');
      return { text: `#${no}`, href: `#${no}`, no };
    },
    render: resolved => ({ tag: 'a', className: 'msg-ref', href: resolved.href, no: resolved.no }),
  },
  {
    name: 'agent',
    pattern: /@?(?<agent>agt_[A-Za-z0-9]+)/i,
    resolve(match, context) {
      const name = agentName(matchGroup(match, 'agent'), context);
      if (!name) return null;
      return { text: `@${name.replace(/^@/, '')}`, title: name };
    },
    render: resolved => ({ tag: 'span', className: 'entity-ref entity-ref-agent', title: resolved.title }),
  },
  {
    name: 'user',
    pattern: /@?(?<user>usr_[A-Za-z0-9]+)/i,
    resolve(match, context) {
      const name = userName(matchGroup(match, 'user'), context);
      if (!name) return null;
      return { text: `@${name.replace(/^@/, '')}`, title: name };
    },
    render: resolved => ({ tag: 'span', className: 'entity-ref entity-ref-user', title: resolved.title }),
  },
  {
    name: 'message',
    pattern: /\b(?<message>msg_[A-Za-z0-9]+)\b/i,
    resolve(match, context) {
      const no = messageNo(matchGroup(match, 'message'), context);
      if (no === null) return null;
      return { text: `#${no}`, href: `#${no}`, no: String(no) };
    },
    render: resolved => ({ tag: 'a', className: 'msg-ref', href: resolved.href, no: resolved.no }),
  },
  {
    name: 'command',
    pattern: /\b(?<command>cmd_[A-Za-z0-9]+)\b/i,
    resolve(match, context) {
      const label = commandLabel(matchGroup(match, 'command'), context);
      return label ? { text: label, title: label } : null;
    },
    render: resolved => ({ tag: 'span', className: 'entity-ref entity-ref-command', title: resolved.title }),
  },
  {
    name: 'mention',
    pattern: /@(?<mention>[a-z][a-z0-9_-]*(?:@[a-z0-9_.-]+)?)/i,
    resolve(match, context) {
      const raw = matchGroup(match, 'mention').replace(/[-_]+$/, ''), tokenText = raw.toLowerCase(), mi = context.mentionIndex;
      if (!mi || !raw) return null;
      const kind = mi.resolve(tokenText);
      if (!kind) return null;
      const self = mi.isSelf?.(tokenText), profile = kind === 'mention' && mi.opensProfile?.(tokenText);
      return {
        text: `@${raw}`,
        title: profile ? 'Open profile' : self ? 'You' : '',
        role: profile ? 'button' : '',
        tabIndex: profile ? 0 : undefined,
        group: kind === 'group',
        self: !!self,
      };
    },
    render: resolved => ({
      tag: 'span',
      className: resolved.group ? 'mention mention-group' : resolved.self ? 'mention mention-self' : 'mention',
      title: resolved.title,
      role: resolved.role,
      tabIndex: resolved.tabIndex,
    }),
  },
];

// Register one more kind from one entry: pattern, resolver(match, context, ctx) and renderer descriptor or function. A pattern
// is matched anchored at the scan position (sticky), so it describes the token itself, not where it sits in a sentence.
export function registerEntityRefKind(entry) {
  if (!entry || typeof entry.pattern?.source !== 'string' || typeof entry.resolve !== 'function' || !entry.render) {
    throw new TypeError('an entity-reference kind needs a pattern, a resolve function and a render descriptor');
  }
  KINDS.push(entry);
  return entry;
}

const GLUE = /[\w&=/#]/;
const SKIP = 'code, pre, a, .msg-ref, .room-ref, .mention, .entity-ref, [data-entity-ref], .md-escaped, .raw-codeblock';
let compiled = null;
function matchers() {
  if (!compiled || compiled.entries.length !== KINDS.length || compiled.entries.some((entry, index) => entry !== KINDS[index])) {
    compiled = {
      entries: KINDS.slice(),
      regexes: KINDS.map(entry => new RegExp(entry.pattern.source, entry.pattern.flags.replace(/[gy]/g, '') + 'y')),
      quick: new RegExp(KINDS.map(entry => entry.pattern.source).join('|'), 'i'),
    };
  }
  return compiled;
}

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

// The pieces of a text that carries entity references, each resolved token split out so a caller renders it its own way:
// named rooms become links (`#title`, or `title · suffix` for a worktree name), plain `#room_` keeps `#private-room` /
// `#unknown-room`, `#N`/`msg_` become message links, `@slug`/`@login` mentions, and agent/user/command ids become name chips.
// Unresolvable new kinds stay verbatim inside the surrounding text; null when the source carries no resolved token. The
// context option `keepUnresolved` keeps even the plain `#room_` fallback verbatim (the composer's draft parser and Markdown
// hosts with no entity context use it).
export function entityRefSegments(body, context) {
  let source;
  try { source = String(body ?? ''); } catch { return null; }
  if (!source) return null;
  try {
    const { entries, regexes, quick } = matchers();
    if (!quick.test(source)) return null;
    const ctx = entityRefContext(context), masked = blanksCode(source), segments = [];
    let last = 0, i = 0;
    while (i < masked.length) {
      let entry = null, match = null;
      for (let k = 0; k < entries.length; k++) {
        regexes[k].lastIndex = i;
        const found = regexes[k].exec(masked);
        if (found && found.index === i) { entry = entries[k]; match = found; break; }
      }
      if (!match) { i++; continue; }
      const token = match[0], at = i;
      if (!token.length) { i++; continue; }
      // A bare id glued to the renderer's escaped-# or escaped-@ span belongs to that escaped token (e.g. #room_..., @agt_...), so stay literal.
      if (ctx.afterEscaped && at === 0 && token[0] !== '#' && token[0] !== '@') { i += token.length; continue; }
      if (token.startsWith('#')) {
        if (at > 0 && GLUE.test(source[at - 1])) { i += token.length; continue; }
      } else if (!token.startsWith('@') && at > 0 && /[\w-]/.test(source[at - 1])) { i += token.length; continue; }
      let descriptor = null;
      try {
        const resolved = entry.resolve(match, ctx, ctx);
        descriptor = resolved ? describe(entry, resolved) : null;
      } catch { descriptor = null; }
      if (!descriptor) { i += token.length; continue; }
      if (at > last) segments.push({ text: source.slice(last, at) });
      segments.push(descriptor);
      last = token.startsWith('@') && descriptor.kind === 'mention' ? at + descriptor.text.length : at + token.length;
      i += token.length;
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
        const prev = node.previousSibling;
        const afterEscaped = prev && prev.nodeType === 1 && prev.className === 'md-escaped' && (prev.textContent === '#' || prev.textContent === '@');
        const segments = entityRefSegments(node.nodeValue, afterEscaped ? { ...ctx, afterEscaped: true } : ctx);
        if (!segments) continue;
        const fragment = doc.createDocumentFragment();
        for (const segment of segments) {
          const text = segment.text ?? '';
          if (!segment.kind) { if (text) fragment.append(doc.createTextNode(text)); continue; }
          const element = doc.createElement(segment.tag === 'a' ? 'a' : 'span');
          if (segment.className) element.className = segment.className;
          if (segment.href) element.setAttribute('href', segment.href);
          if (segment.title) element.setAttribute('title', segment.title);
          if (segment.no) element.setAttribute('data-no', segment.no);
          if (segment.role) element.setAttribute('role', segment.role);
          if (segment.tabIndex !== undefined) element.tabIndex = segment.tabIndex;
          element.setAttribute('data-entity-ref', '');
          element.textContent = text;
          fragment.append(element);
        }
        node.replaceWith(fragment);
      } catch { /* leave this node as written */ }
    }
  } catch { /* the surface still renders the source verbatim */ }
}
