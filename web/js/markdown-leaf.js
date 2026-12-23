import { html, useLayoutEffect, useRef } from './ui.js';
import { renderMarkdown, renderInlineMarkdown } from './markdown.js';
import { renderEntityRefs } from './entity-refs.js';

// The Markdown leaf a page renders instead of filling a host itself: the renderer's DOM (markdown.js, the raw-DOM module) placed by
// Preact, so a page carries none of the fill. A change of source replaces the children in a layout effect, before the paint. The fill
// defaults to the entity-reference registry with keepUnresolved, so every Markdown host with no entity context (knowledge,
// handbook, previews) gets #N links and the rest of the reference kinds without wiring its own and keeps an unresolved #room_
// token verbatim; a caller that holds a context passes onFill to resolve names against it.
const keepUnresolvedFill = node => renderEntityRefs(node, { keepUnresolved: true });
export function Markdown({ source, className = '', inline = false, as = 'div', onFill = keepUnresolvedFill, fillKey }) {
  const host = useRef(null), fill = useRef(onFill);
  fill.current = onFill;
  useLayoutEffect(() => { const node = host.current; node.replaceChildren(inline ? renderInlineMarkdown(source) : renderMarkdown(source)); fill.current?.(node); }, [source, inline, fillKey]);
  return html`<${as} class=${className} ref=${host}></${as}>`;
}

export const InlineMarkdown = ({ source, onFill, fillKey }) => html`<${Markdown} source=${source} inline as="h3" onFill=${onFill} fillKey=${fillKey} />`;
