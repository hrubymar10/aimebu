import { html, Fragment } from '../ui.js';
import { entityRefSegments } from '../entity-refs.js';

// A plain-text surface's entity references, drawn as the registry's links and name chips: one Preact leaf for the notice,
// toast, sidebar preview and Inbox headings, so none of them carries a pattern of its own.
export function EntityText({ text, context }) {
  const segments = entityRefSegments(text, context);
  if (!segments) return String(text ?? '');
  return html`<${Fragment}>${segments.map((segment, i) => segment.tag === 'a'
    ? html`<a key=${i} class=${segment.className} href=${segment.href} title=${segment.title} data-no=${segment.no} role=${segment.role || undefined} tabIndex=${segment.tabIndex} data-entity-ref="">${segment.text}</a>`
    : segment.kind
      ? html`<span key=${i} class=${segment.className} title=${segment.title || undefined} role=${segment.role || undefined} tabIndex=${segment.tabIndex} data-entity-ref="">${segment.text}</span>`
      : segment.text)}</${Fragment}>`;
}
