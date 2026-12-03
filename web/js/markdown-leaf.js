import { html, useLayoutEffect, useRef } from './ui.js';
import { renderMarkdown } from './markdown.js';

// The Markdown leaf a page renders instead of filling a host itself: the renderer's DOM (markdown.js, the raw-DOM module) placed by
// Preact, so a page carries none of the fill. A change of source replaces the children in a layout effect, before the paint.
export function Markdown({ source, className = '' }) {
  const host = useRef(null);
  useLayoutEffect(() => { host.current.replaceChildren(renderMarkdown(source)); }, [source]);
  return html`<div class=${className} ref=${host}></div>`;
}
