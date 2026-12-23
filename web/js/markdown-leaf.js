import { html, useLayoutEffect, useRef } from './ui.js';
import { renderMarkdown, renderInlineMarkdown } from './markdown.js';

// The Markdown leaf a page renders instead of filling a host itself: the renderer's DOM (markdown.js, the raw-DOM module) placed by
// Preact, so a page carries none of the fill. A change of source replaces the children in a layout effect, before the paint.
export function Markdown({ source, className = '', inline = false, as = 'div', onFill, fillKey }) {
  const host = useRef(null), fill = useRef(onFill);
  fill.current = onFill;
  useLayoutEffect(() => { const node = host.current; node.replaceChildren(inline ? renderInlineMarkdown(source) : renderMarkdown(source)); fill.current?.(node); }, [source, inline, fillKey]);
  return html`<${as} class=${className} ref=${host}></${as}>`;
}

export const InlineMarkdown = ({ source, onFill, fillKey }) => html`<${Markdown} source=${source} inline as="h3" onFill=${onFill} fillKey=${fillKey} />`;
