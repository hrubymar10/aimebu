import { html, useLayoutEffect, useState } from '../../ui.js';
import { IconButton } from '../../components/icon-button.js';
import { updateBannerSummary } from './model.js';

// The bars' contents. Each bar's element (its class, role, label and hidden state) is the adapter's (page.js); these draw only what is inside it.
// The listeners a bar needs are added by a layout effect, which runs inside the adapter's synchronous render, and removed when it unmounts.

// On a phone a banner collapses to one line — a short summary and a "Details" switch — and the full text and its actions open under it.
// Two banners up at once would take almost half the screen (the beta.4 review's C16), so the adapter also shows one at a time there.
const PHONE = '(max-width: 700px)';
const isPhone = () => matchMedia(PHONE).matches;

const Glyph = ({ name }) => html`<span class=${`icon-mask icon-mask-${name}`} aria-hidden="true"></span>`;

// The "Details" switch of a phone banner. It owns its open state, so the bar's body component stays hook-free: a hook here would let
// Preact skip the body's re-render when only the model changed (an Enable click must grey its button at once).
const Details = ({ children }) => {
  const [open, setOpen] = useState(false);
  return html`<${DetailsBody} open=${open} onToggle=${() => setOpen(!open)}>${children}</${DetailsBody}>`;
};

const DetailsBody = ({ open, onToggle, children }) => html`<button type="button" class="btn btn-sm banner-details" aria-expanded=${String(open)} onClick=${onToggle}>Details</button>${open && html`<div class="banner-details-body">${children}</div>`}`;

export function UpdateBarBody({ model }) {
  useLayoutEffect(() => model.watch(), [model]);
  if (model.kind === 'stale') {
    return html`<span>A new version is ready, reload to continue.</span><${IconButton} name="refresh" label="Reload" className="update-bar-reload" onClick=${() => model.reload()} />`;
  }
  return html`<span>aimebu was updated. Reload to use the new version.</span><button type="button" class="btn btn-primary" onClick=${() => model.reload()}>Reload</button>`;
}

const part = item => (typeof item === 'string' ? item : item[0] === 'code' ? html`<code>${item[1]}</code>` : html`<strong>${item[1]}</strong>`);

export function UpdateBannerBody({ model }) {
  useLayoutEffect(() => () => model.stop(), [model]);
  if (!isPhone()) {
    return html`<${Glyph} name="health" /><span class="update-banner-text">${model.text.map(part)}</span>
      <${IconButton} name="copy" label="Copy the update command" className="update-banner-copy" onClick=${() => void model.copy()} />
      <${IconButton} name="bell" label="Remind me again in 24 hours" className="update-banner-remind" onClick=${() => void model.answer('remind')} />
      <${IconButton} name="close" label="Skip this version and state" className="update-banner-skip" onClick=${() => void model.answer('skip')} />`;
  }
  return html`<${Glyph} name="health" /><span class="update-banner-text">${updateBannerSummary(model.status)}</span><${Details}>
      <span class="update-banner-text">${model.text.map(part)}</span>
      <${IconButton} name="copy" label="Copy the update command" className="update-banner-copy" onClick=${() => void model.copy()} />
      <${IconButton} name="bell" label="Remind me again in 24 hours" className="update-banner-remind" onClick=${() => void model.answer('remind')} />
      <${IconButton} name="close" label="Skip this version and state" className="update-banner-skip" onClick=${() => void model.answer('skip')} /></${Details}>`;
}

export function NotificationBannerBody({ model, doc, permissions }) {
  useLayoutEffect(() => model.watch(doc, permissions), [model]);
  if (!isPhone()) {
    return html`<${Glyph} name="bell" /><span class="notification-banner-text">Get a browser notification when something needs you.</span>
      <${IconButton} name="bell" label="Enable browser notifications" className="notification-banner-enable" disabled=${model.enabling} onClick=${() => void model.ask()} />
      <${IconButton} name="close" label="Dismiss this and do not ask again" className="notification-banner-dismiss" onClick=${() => model.close(true)} />`;
  }
  return html`<${Glyph} name="bell" /><span class="notification-banner-text">Get a browser notification when something needs you.</span><${Details}>
      <${IconButton} name="bell" label="Enable browser notifications" className="notification-banner-enable" disabled=${model.enabling} onClick=${() => void model.ask()} />
      <${IconButton} name="close" label="Dismiss this and do not ask again" className="notification-banner-dismiss" onClick=${() => model.close(true)} /></${Details}>`;
}
