import { request } from './api.js';
import { html, render } from './ui.js';
import { IconButton } from './components/icon-button.js';

const pretty = value => JSON.stringify(value, null, 2);
const section = (title, children) => html`<section class="message-debug-section"><h3>${title}</h3>${children}</section>`;
const rows = fields => html`<dl class="message-debug-fields">${fields.map(([key, value]) => html`<dt>${key}</dt><dd><code>${value !== null && typeof value === 'object' ? JSON.stringify(value) : value === null || value === undefined || value === '' ? '—' : String(value)}</code></dd>`)}</dl>`;

function Addressing({ trace }) {
  if (!trace) return section('Addressing trace', html`<p class="message-debug-empty">No trace available.</p>`);
  return section('Addressing trace', html`<div class="message-debug-trace">
    ${!trace.mentions?.length && html`<p class="message-debug-empty">The message has no @mentions.</p>`}
    ${(trace.mentions || []).map(entry => html`<div class=${`message-debug-mention outcome-${entry.outcome}`} data-token=${entry.token} data-outcome=${entry.outcome}>
      <div class="message-debug-mention-head"><code>@${entry.token}</code><span class="message-debug-outcome">${entry.outcome.replace('_', ' ')}</span><span class="message-debug-kind">${entry.kind.replace('_', ' ')}</span></div>
      <p class="message-debug-reason">${entry.reason}</p>
      ${entry.would_reach?.length > 0 && html`<p class="message-debug-reached">Would have reached: ${entry.would_reach.map(person => person.name || person.id).join(', ')}</p>`}
      ${entry.reached?.length > 0 && html`<p class="message-debug-reached">${entry.outcome === 'ambiguous' ? 'Candidates' : 'Reaches'}: ${entry.reached.map(person => person.name || person.id).join(', ')}</p>`}
    </div>`)}
    ${(trace.sources || []).map(source => html`<p class="message-debug-source">${source}</p>`)}
    ${trace.drift && html`<p class="message-debug-skip">Heads up: re-reading the body against the room as it is now addresses someone the recorded targets do not include, so membership has changed since this was sent.</p>`}
  </div>`);
}

function DebugBody({ debug, json }) {
  const m = debug.message || {}, addressed = debug.addressed_to || [];
  const notWoken = (debug.events || []).filter(event => event.kind === 'message_not_woken');
  const delivery = (debug.notes || []).map(note => html`<div class="message-debug-note" data-state=${note.state}>
    ${rows([['agent', note.agent_name ? `${note.agent_name} (${note.agent_id})` : note.agent_id], ['note state', note.state], ['wake reason', note.wake_reason], ['queued', note.created_at]])}
    ${(note.turns || []).map(turn => html`<h4>Turn ${turn.id}</h4>${rows([['mode', turn.mode], ['attempt', turn.attempt], ['exec', turn.exec], ['outcome', turn.outcome], ['settle', turn.settle]])}${(turn.receipts || []).map(receipt => html`<pre class="message-debug-receipt">${pretty(receipt)}</pre>`)}`)}
  </div>`);
  const events = (debug.events || []).map(event => html`<div class="message-debug-event">${`${event.seq} · ${event.kind}${event.agent_id ? ` · ${event.agent_id}` : ''} · ${event.payload_json}`}</div>`);
  return html`
    ${section('Record', rows([['id', m.id], ['number', m.no], ['seq', m.seq], ['room', m.room_id], ['from', `${m.author_kind}: ${m.author_id}`], ['created', m.created_at], ['reply_to', m.reply_to], ['thread_root', m.thread_root], ['needs_attention', String(!!m.needs_attention)], ['ask', m.ask], ['proposed_answers', m.proposed_answers], ['open_questions', m.open_questions]]))}
    ${section('Addressed to', addressed.length ? rows(addressed.map((target, index) => [String(index + 1), target])) : html`<p class="message-debug-empty">Nobody in particular (a room-wide message).</p>`)}
    <${Addressing} trace=${debug.addressing} />
    ${section('Wake and delivery', html`${delivery.length ? delivery : html`<p class="message-debug-empty">No agent was woken by this message.</p>`}${notWoken.map(event => { let payload = {}; try { payload = JSON.parse(event.payload_json || '{}'); } catch {} return html`<p class="message-debug-skip">${`Not woken: ${event.agent_id || 'agent'} (${payload.reason || 'unknown reason'})`}</p>`; })}`)}
    ${section('Events', events.length ? events : html`<p class="message-debug-empty">No related events.</p>`)}
    <details class="message-debug-raw"><summary>Raw JSON</summary><pre>${json}</pre></details>`;
}

function Inspector({ owner }) {
  const message = owner.current, list = owner.context?.messages?.() || [];
  const index = list.findIndex(item => item.id === message?.id);
  return html`<header><h2 id="message-debug-title">${message ? `Message #${message.no ?? ''}`.trim() : 'Message'}</h2>
    <span class="message-debug-position" aria-live="polite">${index >= 0 ? `${index + 1} / ${list.length}` : ''}</span>
    <button class="row-btn message-debug-nav" type="button" title="Previous message" aria-label="Previous message" disabled=${index <= 0} onClick=${() => owner.step(-1)}><span class="icon-mask icon-mask-left" aria-hidden="true"></span></button>
    <button class="row-btn message-debug-nav" type="button" title="Next message" aria-label="Next message" disabled=${index < 0 || index >= list.length - 1} onClick=${() => owner.step(1)}><span class="icon-mask icon-mask-right" aria-hidden="true"></span></button>
    <button class="btn message-debug-action" type="button" hidden=${!owner.context?.thread} onClick=${() => { if (owner.current) { owner.dialog.close(); owner.context?.thread?.(owner.current); } }}>Reply in thread</button>
    <button class="btn message-debug-action" type="button" onClick=${() => owner.copyAction('text')}>${owner.copyLabels.text}</button>
    <button class="btn message-debug-action" type="button" onClick=${() => owner.copyAction('link')}>${owner.copyLabels.link}</button>
    <button class="btn" type="button" onClick=${() => owner.copyAction('json')}>${owner.copyLabels.json}</button>
    <${IconButton} name="close" label="Close message inspector" id="message-debug-close" onClick=${() => owner.dialog.close()} />
  </header><p class="message-debug-status" role="status">${owner.status}</p><div class="message-debug-body">${owner.debug && html`<${DebugBody} debug=${owner.debug} json=${owner.json} />`}</div>`;
}

// The dialog is a stable mount host; Preact owns every child and redraws only
// after the current request's ticket confirms it still belongs to this view.
export class MessageDebug {
  constructor() {
    this.host = document.querySelector('#message-debug-host');
    this.dialog = null;
    this.ticket = 0; this.current = null; this.status = ''; this.debug = null; this.json = '';
    this.copyLabels = { text: 'Copy text', link: 'Copy link', json: 'Copy JSON' };
    this.draw();
  }
  draw() {
    if (this.dialog && !this.dialog.isConnected) render(null, this.host);
    render(html`<dialog id="message-debug-dialog" class="message-debug-dialog" aria-labelledby="message-debug-title"><${Inspector} owner=${this} revision=${(this.revision = (this.revision || 0) + 1)} /></dialog>`, this.host);
    this.dialog = this.host.querySelector('#message-debug-dialog');
  }
  reset() { this.ticket++; this.current = null; this.debug = null; for (const timer of Object.values(this.copyTimers || {})) clearTimeout(timer); this.copyLabels = { text: 'Copy text', link: 'Copy link', json: 'Copy JSON' }; if (this.dialog.open) this.dialog.close(); this.draw(); }
  setContext(context) { this.context = context; this.draw(); }
  step(direction) {
    const list = this.context?.messages?.() || [], index = list.findIndex(item => item.id === this.current?.id), next = list[index + direction];
    if (next) this.open(next);
  }
  syncNavigation() { this.draw(); }
  async copyAction(kind) {
    const ticket = this.ticket;
    const value = kind === 'text' ? this.current?.body || '' : kind === 'link' ? this.current ? `#${this.current.no}` : '' : this.json || '';
    try { if (kind === 'json') await navigator.clipboard.writeText(value); else await this.context?.copy?.(value); if (ticket !== this.ticket) return; this.copyLabels[kind] = 'Copied'; }
    catch { if (ticket !== this.ticket) return; this.copyLabels[kind] = 'Copy failed'; }
    this.draw();
    clearTimeout(this.copyTimers?.[kind]);
    (this.copyTimers ||= {})[kind] = setTimeout(() => { if (ticket !== this.ticket) return; this.copyLabels[kind] = kind === 'json' ? 'Copy JSON' : kind === 'link' ? 'Copy link' : 'Copy text'; this.draw(); }, 1500);
  }
  async open(message) {
    const ticket = ++this.ticket;
    this.current = message; this.status = 'Loading…'; this.debug = null; this.json = ''; this.draw();
    if (!this.dialog.open) this.dialog.showModal();
    try {
      const debug = await request(`/api/messages/${encodeURIComponent(message.id)}/debug`);
      if (ticket !== this.ticket) return;
      this.status = ''; this.json = pretty(debug); this.debug = debug; this.draw();
    } catch (error) { if (ticket === this.ticket) { this.status = error.message || 'Could not load the message record'; this.draw(); } }
  }
  render(debug) { this.debug = debug; this.json = pretty(debug); this.draw(); }
}
