// The mention highlighter: a TreeWalker pass over a rendered Markdown body that wraps live
// mentions in <span class="mention">. It stays raw DOM on purpose (the allowlist names this file):
// the pass rewrites text nodes the Markdown renderer produced, which no component owns.
const TOKEN = /@([a-z][a-z0-9_-]*(?:@[a-z0-9_.-]+)?)/gi;

const SKIP = 'code, pre, a, .mention, .md-escaped, .raw-codeblock';
function unwrap(root) {
  for (const span of root.querySelectorAll('.mention')) span.replaceWith(document.createTextNode(span.textContent));
  root.normalize();
}
// Wraps live mentions in <span class="mention">; idempotent, and never touches code or links.
export function highlightMentions(root, index) {
  unwrap(root);
  if (!index) return;
  const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT, { acceptNode: node => node.parentElement?.closest(SKIP) ? NodeFilter.FILTER_REJECT : NodeFilter.FILTER_ACCEPT });
  const nodes = [];
  for (let node; (node = walker.nextNode());) if (node.nodeValue.includes('@')) nodes.push(node);
  for (const node of nodes) {
    const value = node.nodeValue, fragment = document.createDocumentFragment();
    let last = 0;
    TOKEN.lastIndex = 0;
    for (let match; (match = TOKEN.exec(value)) !== null;) {
      const raw = match[1].replace(/[-_]+$/, ''), kind = index.resolve(raw.toLowerCase());
      if (!kind) continue;
      if (match.index > last) fragment.append(document.createTextNode(value.slice(last, match.index)));
      const span = document.createElement('span');
      const token = raw.toLowerCase();
      span.className = kind === 'group' ? 'mention mention-group' : index.isSelf(token) ? 'mention mention-self' : 'mention'; span.textContent = `@${raw}`;
      // A mention of an agent opens its profile; it is a button for the keyboard too.
      if (kind === 'mention' && index.opensProfile(token)) { span.tabIndex = 0; span.setAttribute('role', 'button'); span.title = 'Open profile'; }
      else if (index.isSelf(token)) span.title = 'You';
      fragment.append(span); last = match.index + 1 + raw.length;
    }
    if (!last) continue;
    if (last < value.length) fragment.append(document.createTextNode(value.slice(last)));
    node.replaceWith(fragment);
  }
}
