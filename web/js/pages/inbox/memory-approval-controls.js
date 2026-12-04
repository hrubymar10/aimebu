import { html } from '../../ui.js';

export function MemoryApprovalControls({ item, store, pending }) {
  if (!item.can_decide) return html`<p class="inbox-evidence">An owner or admin must decide this note.</p>`;
  return html`<div class="inbox-decisions"><button type="button" class="btn btn-primary" disabled=${pending} onClick=${() => store.openMemoryReview?.(item.note_id)}>Review</button><button type="button" class="btn btn-danger" disabled=${pending} onClick=${() => store.decide(item, 'deny')}>Reject</button></div>`;
}
