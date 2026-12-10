import { html, render } from '../../ui.js';

// The chat frame: what surrounds the two message lists and the two composer forms. The forms stay the static island hosts
// composer.js builds and moves (docs/design/frontend-preact.md, "Islands the rule allows"); the frame draws the reply chip, the
// two error lines, the two pending-attachment strips, the thread panel's header and root pin, the room controls chat owns
// (message number, raw toggle) and the lightbox's contents. The static hosts are index.html elements the frame renders into;
// chat.js keeps the state and calls `paint`, a synchronous render, so a caller can read the nodes back (the same shape as
// `Control` in components/chat-controls.js).

// The two SVGs the raw toggle carried in index.html: the stylesheet shows one of them by aria-pressed.
const RAW_ICONS = html`<svg class="icon-rendered" width="16" height="16" viewBox="0 0 24 24" fill="none" aria-hidden="true"><path d="M1 12s4-7 11-7 11 7 11 7-4 7-11 7S1 12 1 12z" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"/><circle cx="12" cy="12" r="3" stroke="currentColor" stroke-width="2"/></svg><svg class="icon-raw" width="16" height="16" viewBox="0 0 24 24" fill="none" aria-hidden="true"><path d="M16 18l6-6-6-6" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"/><path d="M8 6l-6 6 6 6" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"/></svg>`;
const JUMP_ICON = html`<svg width="16" height="16" viewBox="0 0 24 24" fill="none" aria-hidden="true"><path d="M4 9h16" stroke="currentColor" stroke-width="2" stroke-linecap="round"/><path d="M4 15h16" stroke="currentColor" stroke-width="2" stroke-linecap="round"/><path d="M10 3L8 21" stroke="currentColor" stroke-width="2" stroke-linecap="round"/><path d="M16 3l-2 18" stroke="currentColor" stroke-width="2" stroke-linecap="round"/></svg>`;

// In answer mode the chip says "Answer:" first: sending the draft closes the question it answers (docs/design/answers.md, rule 2); any other reply is a clarification and does not.
export function ReplyChip({ reply, text, answer = false, onJump, onCancel }) {
  return html`<div id="reply-chip" class="reply-pending" data-answer-mode=${answer ? 'true' : undefined} hidden=${!reply}>
    ${answer && html`<strong class="reply-pending-label">Answer:</strong>`}<button type="button" id="reply-chip-jump" class="reply-pending-link" title=${answer ? 'Go to the question you are answering' : 'Go to the message you are replying to'} onClick=${onJump}>${text}</button>
    <button type="button" id="cancel-reply" class="reply-pending-clear" aria-label=${answer ? 'Cancel answer' : 'Cancel reply'} title=${answer ? 'Cancel answer' : 'Cancel reply'} onClick=${onCancel}><span class="icon-mask icon-mask-close" aria-hidden="true"></span></button>
  </div>`;
}

// The children of a pending-attachment strip: the host (index.html's `.attachment-pending-list`) is static.
export function PendingStrip({ attachments = [], uploads = 0, onRemove }) {
  return [
    attachments.map(attachment => html`<div class="attachment-pending-item ready" key=${attachment.id}>${attachment.mime.startsWith('image/')
      ? html`<img class="attachment-pending-thumb" src=${attachment.url} alt="Pending image" />` : html`<span class="attachment-pending-thumb" aria-hidden="true"></span>`}<div class="attachment-pending-meta"><div class="attachment-pending-name">${attachment.name || 'Attachment'}</div></div><button type="button" class="attachment-remove-btn" title="Remove file" aria-label="Remove file" onClick=${() => onRemove(attachment)}>×</button></div>`),
    uploads ? html`<div class="attachment-pending-item uploading"><span class="attachment-pending-thumb" aria-hidden="true"></span><div class="attachment-pending-meta"><div class="attachment-pending-status">${`Uploading ${uploads}…`}</div></div></div>` : null,
  ];
}

// The thread panel's header children: the title and the close button.
export function ThreadHeader({ title, onClose }) {
  return html`<h2>${title}</h2><button id="close-thread" class="btn-icon" aria-label="Close thread" title="Close thread" onClick=${onClose}><span class="icon-mask icon-mask-close" aria-hidden="true"></span></button>`;
}

export function ThreadRootPin({ pin }) {
  return html`<button type="button" id="thread-root-pin" class="thread-root-pin" title="Back to the first message" hidden=${pin.hidden} style=${pin.top == null ? undefined : `top:${pin.top}px`} onClick=${pin.onClick}>${pin.text}</button>`;
}

// The room controls the chat owns: go to a message number, and the raw-Markdown toggle (the room menu mirrors it by observing its attributes).
export function RoomControls({ raw, disabled, onJump, onRaw }) {
  const label = raw ? 'Show rendered Markdown' : 'Show raw Markdown';
  return html`<button id="room-jump" class="btn-icon quiet" type="button" title="Go to message #" aria-label="Go to message number" disabled=${disabled} onClick=${onJump}>${JUMP_ICON}</button><button id="room-raw" class="btn-icon quiet" type="button" title=${label} aria-label=${label} aria-pressed=${String(raw)} disabled=${disabled} onClick=${onRaw}>${RAW_ICONS}</button>`;
}

export function ReplyIn({ visible, open, onToggle }) {
  if (!visible) return null;
  return html`<span class="reply-in-control"><button type="button" class="btn-icon" title="Reply in…" aria-label="Reply in…" aria-haspopup="listbox" aria-expanded=${String(open)} onClick=${onToggle}><svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M4 5h16v12H9l-5 4V5z"/><path d="M8 9h8M8 13h5"/></svg></button></span>`;
}

export function LightboxBody({ url, onClose }) {
  return html`<button id="image-lightbox-close" type="button" aria-label="Close image" class="btn-icon" title="Close image" onClick=${onClose}><span class="icon-mask icon-mask-close" aria-hidden="true"></span></button><img alt="Attached image" src=${url || undefined} />`;
}

export class Frame {
  // `hosts` maps each piece to its static host element (index.html).
  constructor(hosts) { this.hosts = hosts; }
  // `view` is the frame's whole state, built by chat.js.
  paint(view) {
    const { hosts } = this;
    if (!hosts) return;
    render(html`<${ReplyChip} ...${view.chip} />`, hosts.chip);
    render(view.error, hosts.error);
    render(view.threadError, hosts.threadError);
    render(html`<${PendingStrip} ...${view.pending} />`, hosts.pending);
    render(html`<${PendingStrip} ...${view.threadPending} />`, hosts.threadPending);
    render(html`<${ThreadHeader} ...${view.threadHeader} />`, hosts.threadHeader);
    render(html`<${ThreadRootPin} pin=${view.threadPin} />`, hosts.threadPin);
    render(html`<${RoomControls} ...${view.controls} />`, hosts.controls);
    render(html`<${ReplyIn} ...${view.replyIn} />`, hosts.replyIn);
    render(html`<${LightboxBody} ...${view.lightbox} />`, hosts.lightbox);
  }
  destroy() {
    for (const host of Object.values(this.hosts || {})) render(null, host);
    this.hosts = null;
  }
}
