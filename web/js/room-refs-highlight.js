// The room-ref highlighter: a TreeWalker pass over a rendered Markdown body that turns each
// `#room_<id>` the reader may see into its `#<title>` link. It stays raw DOM on purpose (the
// allowlist names this file): the pass rewrites text nodes the Markdown renderer produced, which
// no component owns. What a reader may see comes from the message's entities table, and the
// ordinals (per view, first appearance keeps the plain title) disambiguate a shared title.
const TOKEN = /#(room_[a-z0-9]+)/gi;

const SKIP = 'code, pre, a, .msg-ref, .room-ref, .md-escaped, .raw-codeblock';
// How a referenced room is shown in one body: the entities entry says what the reader may see, and the
// ordinals (per view, first appearance keeps the plain title) disambiguate a shared title.
export function renderRoomRefs(root, entities, ordinals) {
  const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT, { acceptNode: node => node.parentElement?.closest(SKIP) ? NodeFilter.FILTER_REJECT : NodeFilter.FILTER_ACCEPT });
  const nodes = [];
  for (let node; (node = walker.nextNode());) if (node.nodeValue.includes('#')) nodes.push(node);
  for (const node of nodes) {
    const value = node.nodeValue, fragment = document.createDocumentFragment();
    let last = 0;
    TOKEN.lastIndex = 0;
    for (let match; (match = TOKEN.exec(value)) !== null;) {
      const entity = (entities || []).find(item => item?.kind === 'room' && String(item.id || '').toLowerCase() === match[1].toLowerCase());
      const span = document.createElement(entity?.name ? 'a' : 'span');
      if (entity?.name) {
        const n = ordinals?.get(entity.id) || 0;
        span.className = 'room-ref';
        span.href = `#${entity.id}`;
        span.textContent = `#${entity.name}${n > 1 ? `-${n}` : ''}`;
        span.title = `Open ${entity.name}`;
      } else {
        span.className = 'room-ref room-ref-plain';
        span.textContent = entity ? '#private-room' : '#unknown-room';
      }
      if (match.index > last) fragment.append(document.createTextNode(value.slice(last, match.index)));
      fragment.append(span);
      last = match.index + match[0].length;
    }
    if (!last) continue;
    if (last < value.length) fragment.append(document.createTextNode(value.slice(last)));
    node.replaceWith(fragment);
  }
}
