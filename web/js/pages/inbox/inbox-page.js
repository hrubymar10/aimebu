import { html, useRef, useState } from '../../ui.js';
import { rights } from '../../api.js';
import { relativeTime, absoluteTime, clockTime } from '../../time.js';
import { IconButton } from '../../components/icon-button.js';
import { AnswerControls } from '../../components/answer-controls.js';
import { InlineMarkdown, Markdown } from '../../markdown-leaf.js';
import { renderEntityRefs } from '../../entity-refs.js';
import { WindowRow } from '../usages/usages-view.js';
import { staleAge } from '../../usage-alerts.js';
import { confirmDialog } from '../../dialogs.js';
import { lazyComponent } from '../../lazy.js';
import { KIND_LABELS, POOL_CHOICES, abandonConfirm, boundaryText, bulkLabel, cardKey, decisionOptions, evidenceText, groupItems, poolGroups, questionParts, readablePreview, retryableItems, retryCauseKey, retryConfirm, retryGroups, recoveryView, resolvedItems, retryWarning } from './model.js';

const MemoryApprovalControls = lazyComponent(() => import('./memory-approval-controls.js').then(module => module.MemoryApprovalControls), 'memory-approval-controls');

// The answer controls are the chat's component too; the wrapper takes no space of its own, and every control is off while the item is being answered.
function AnswerIsland({ item, store, pending }) {
  const latest = useRef(item);
  latest.current = item;
  return html`<div class="inbox-answer-host"><${AnswerControls} key=${item.id} item=${item} submit=${value => store.answer(latest.current, value)} freeAnswer disabled=${pending} /></div>`;
}

// The rest of a long question, rendered like a chat message's Markdown (lists, code, links) under the one-line heading.
function QuestionBody({ source, context }) {
  return html`<${Markdown} source=${source} className="inbox-question-body md-rendered" onFill=${node => renderEntityRefs(node, context)} />`;
}

function Raw({ item, pending }) {
  const [open, setOpen] = useState(false);
  return html`<div class="inbox-raw-holder"><button type="button" class="btn-icon quiet-glyph chat-msg-debug-toggle inbox-raw-toggle" title="Open debug inspector" aria-label="Show the raw record of this item" aria-expanded=${String(open)} disabled=${pending} onClick=${() => setOpen(!open)}><span class="icon-mask icon-mask-bug" aria-hidden="true"></span></button>
    <pre class="inbox-raw" hidden=${!open}>${JSON.stringify(item, null, 2)}</pre></div>`;
}

// The alerted window's chart: the Usages panel's own block, from the usage snapshot the page already reads. No snapshot, or none for this
// provider, profile and window, draws nothing.
function UsageChart({ item, store }) {
  const usage = store.usages.value;
  const profile = (usage?.providers || []).find(provider => provider.provider_name === item.provider)?.profiles?.find(entry => entry.profile_name === item.profile);
  const window = profile?.windows?.find(entry => entry.key === item.window);
  if (!window) return null;
  const refreshSec = usage?.settings?.refresh_interval_sec;
  const stale = !!staleAge(profile.last_refresh_at, refreshSec);
  return html`<div class=${`inbox-usage-chart usages-b${stale ? ' is-stale' : ''}`} data-provider=${item.provider}><small class="inbox-usage-now">Now (the headline above is from when the alert was sent)</small><${WindowRow} window=${window} usedDisplay=${usage?.settings?.percent_display === 'used'} fetchedAt=${profile.last_refresh_at} stale=${stale} /></div>`;
}

function Card({ item, store, rooms, onJump, openUsages }) {
  const pending = store.pending.value.has(item.id), kind = item.kind, closed = ['closed', 'closing'].includes(item.room_lifecycle), question = questionParts(item.question);
  // A recovery card whose decision row offers Retry joins the bulk run: the checkbox on its header row selects it, and the header
  // row keeps the kind label and the meta where they were. Provider-limit cards also offer a Retry, but their Retry means the
  // paused turns continue, so they never join a bulk run of failed work.
  const selectable = (kind === 'recovery' || kind === 'delivery_failed') && item.can_decide !== false && decisionOptions(item).some(([, choice]) => choice === 'retry');
  const checked = selectable && store.selected.value.has(item.id);
  // Abandon and Abandon and stop withdraw queued notes, so they ask first and say how many (the counts the server put on the item).
  const decide = async choice => {
    const ask = abandonConfirm(item, choice);
    if (ask && !await confirmDialog(ask.message, { title: ask.title, confirm: ask.confirm, danger: true })) return;
    store.decide(item, choice);
  };
  const button = (label, onClick, classes = 'btn', extra = {}) => html`<button type="button" class=${classes} disabled=${pending} onClick=${onClick} ...${extra}>${label}</button>`;
  // The card's header names the room once (the group eyebrow used to repeat the project for a room named after it), who asked, and when.
  const roomTitle = rooms.get(item.room_id)?.title || 'Room';
  // The Inbox card holds only the store's fields (store.InboxEntry has no entities, mentions or running_commands): what the
  // card can resolve from is the sidebar room cards it already gets, so nothing else is invented here; an id it cannot
  // resolve stays the raw #room_ token so the reader can still use it.
  const refContext = { rooms, keepUnresolved: true };
  const meta = html`<p class="inbox-card-meta">${roomTitle}${item.requester_name ? ` · ${item.requester_name}` : ''}${item.created_at ? html` · <time dateTime=${item.created_at} data-time-tip=${absoluteTime(item.created_at)}>${relativeTime(item.created_at)}</time>` : ''}</p>`;
  const head = html`<div class="inbox-card-top">${selectable && html`<label class="inbox-select"><input type="checkbox" checked=${checked} aria-label="Select for Retry all" onChange=${event => store.toggleSelect(item.id, event.currentTarget.checked)} /></label>`}${meta}<small class=${kind === 'delivery_failed' && 'inbox-kind-error'}>${KIND_LABELS[kind] || kind}</small>
    ${(kind === 'recovery' || kind === 'delivery_failed') && closed && html`<small class="inbox-archived">${item.room_lifecycle === 'closing' ? 'Room is being archived' : 'In archived room'}</small>`}</div>
    <${Raw} item=${item} pending=${pending} /><${InlineMarkdown} source=${question.title} fillKey=${item.rev} onFill=${node => renderEntityRefs(node, refContext)} />${question.body && html`<${QuestionBody} source=${question.body} context=${refContext} />`}`;
  const wrap = body => html`<article class=${`inbox-card${store.flashID.value === item.id ? ' message-flash' : ''}`} data-inbox-id=${item.id} data-rev=${item.rev} data-question=${item.question || ''} data-room-lifecycle=${item.room_lifecycle || ''} data-pending=${pending || undefined}>${head}${body}</article>`;
  if (kind === 'usage_alert') {
    return wrap(html`${item.window && html`<${UsageChart} item=${item} store=${store} />`}${rights.owner && openUsages && button('Open Usages', () => openUsages(item), 'btn btn-primary')}${button('Dismiss', () => store.dismiss(item), 'btn', { 'aria-label': 'Dismiss usage alert', title: 'Dismiss usage alert' })}`);
  }
  // A global memory proposal opens the review pane before approval; rejection is available directly from the card.
  if (item.note_id) {
    return wrap(html`<${MemoryApprovalControls} item=${item} store=${store} pending=${pending} />`);
  }
  if (item.boundary_pending) {
    return wrap(html`<p class="inbox-evidence">${boundaryText(item)}</p>${item.can_decide ? html`<div class="inbox-decisions">${[['Approve', 'approve'], ['Deny', 'deny']].map(([label, choice]) => button(label, () => store.decide(item, choice)))}</div>` : html`<p class="inbox-evidence">The project owner must decide this request.</p>`}`);
  }
  // The way into the room is a labelled button, not a lone icon.
  const jump = rooms.has(item.room_id) && html`<button type="button" class="btn inbox-jump" disabled=${pending} title="Open the room this item came from" onClick=${() => onJump(item)}>Open in room</button>`;
  const evidence = kind === 'delivery_failed' && html`<p class="inbox-evidence">${evidenceText(item)}</p>
    ${item.candidate_preview && html`<p class="inbox-evidence inbox-preview">${readablePreview(item.candidate_preview)}</p>`}`;
  // System alerts are server-written and read-only: the text is the whole card and the server clears it when the condition does.
  if (kind === 'system_alert') {
    const note = item.subtype === 'disk_space_low' ? 'Read only. This alert clears on its own when disk space recovers.' : 'Read only. This alert clears on its own when the condition does.';
    return wrap(html`${jump}<p class="inbox-evidence" data-subtype=${item.subtype || ''}>${note}</p>`);
  }
  if (kind === 'recovery') {
    // The summary and the decision come first and fit on a screen; whatever the harness left behind is folded under Details.
    const view = recoveryView(item), warning = item.can_decide === false ? '' : retryWarning(item);
    const details = view.details.length > 0 && html`<details class="inbox-details"><summary>Details</summary>${view.details.map(detail => html`<div class="inbox-detail inbox-diagnostic" key=${detail.label}><small>${detail.label}</small><pre>${detail.text}</pre></div>`)}</details>`;
    const summary = html`<p class="inbox-evidence inbox-summary">${view.summary}</p>`;
    if (item.can_decide === false) return wrap(html`${jump}${summary}<p class="inbox-evidence">A project owner or operator must decide this recovery item.</p>${details}`);
    return wrap(html`${jump}${summary}<div class="inbox-decisions">${decisionOptions(item).map(([label, choice]) => button(label, () => decide(choice), choice.startsWith('abandon') ? 'btn btn-danger' : 'btn', { 'data-choice': choice }))}</div>${warning && html`<small class="inbox-retry-warning">${warning}</small>`}${details}`);
  }
  if (kind === 'pool_change') {
    const groups = poolGroups(item.pool_agents);
    return wrap(html`${jump}<div class="inbox-pool-list"><small>Switching will affect:</small><ul>${groups.map(group => html`<li key=${group.room}>${group.room}: ${group.text}</li>`)}</ul>${(item.pool_agents || []).filter(agent => agent.respawn_error).map(agent => html`<p class="inbox-evidence pool-failed" key=${agent.slug}>${agent.slug}: ${agent.respawn_error}</p>`)}</div>
      ${item.can_decide ? html`<div class="inbox-decisions">${POOL_CHOICES.map(([label, choice, icon, classes]) => html`<button type="button" class=${classes} data-choice=${choice} title=${label} disabled=${pending} onClick=${() => store.decide(item, choice)}><span class=${`icon-mask icon-mask-${icon}`} aria-hidden="true"></span> ${label}</button>`)}</div>` : html`<p class="inbox-evidence">The project owner or an admin must decide this.</p>`}`);
  }
  if (kind === 'usage_limit' || kind === 'usage_info') {
    // A provider-limit card also says its paused turns continue on their own when the limit lifts, naming the reset the payload
    // carries in the viewer's zone (the clock time, with the full moment as the tooltip); without a reset time in the payload the sentence says so without one.
    const at = kind === 'usage_info' && item.provider_limit_agents && item.provider_limit_reset_at;
    const continuation = at && html`<p class="inbox-evidence">${item.provider_limit_agents === 1 ? 'It continues' : 'They continue'} on their own at <time dateTime=${at} data-time-tip=${absoluteTime(at)}>${clockTime(at)}</time>.</p>`;
    const warning = retryWarning(item);
    return wrap(html`${jump}${continuation}<div class="inbox-decisions">${decisionOptions(item).map(([label, choice]) => button(label, () => decide(choice), choice.startsWith('abandon') ? 'btn btn-danger' : 'btn btn-primary', { 'data-choice': choice }))}</div>${warning && html`<small class="inbox-retry-warning">${warning}</small>`}`);
  }
  if (kind === 'delivery_failed' && item.recovery_phase === 'answer_held' && item.can_decide) return wrap(html`${jump}${evidence}<div class="inbox-decisions">${decisionOptions(item).map(([label, choice]) => button(label, () => decide(choice), choice.startsWith('abandon') ? 'btn btn-danger' : 'btn', { 'data-choice': choice }))}</div>`);
  if (kind === 'delivery_failed') return wrap(html`${jump}${evidence}${item.can_decide && html`<${IconButton} name="close" label="Dismiss" disabled=${pending} onClick=${() => store.dismiss(item)} />`}`);
  if (item.can_decide === false) return wrap(html`${jump}Read only`);
  // Every ask draws the chat's own answer controls (docs/design/answers.md, rule 2): its options, and "Own answer…" when free text is allowed.
  if (item.proposed_answers?.length || item.open_questions?.length || item.options?.length || item.free_text) return wrap(html`<div class="inbox-actions">${jump}<${AnswerIsland} item=${item} store=${store} pending=${pending} />${button('Dismiss', () => store.dismiss(item), 'btn inbox-dismiss')}</div>`);
  return wrap(html`<div class="inbox-actions">${jump}${(kind === 'question' || kind === 'approval') && button('Dismiss', () => store.dismiss(item), 'btn inbox-dismiss')}</div>`);
}

// The bulk Retry row: the ticked cards' run when there is one, else one button per cause that at least two open retryable items
// share. Either way the run asks first, naming the agents it would send the work to.
function BulkRetry({ store, onRun }) {
  const selected = [...store.selected.value];
  const groups = retryGroups(store.items.value);
  if (!selected.length && !groups.length) return null;
  return html`<div class="inbox-bulk">
    ${selected.length > 0 && html`<button type="button" class="btn btn-primary" disabled=${store.bulkBusy.value} onClick=${() => onRun(selected)}>Retry all (${String(selected.length)})</button>
      <button type="button" class="btn" disabled=${store.bulkBusy.value} onClick=${() => store.clearSelected()}>Clear selection</button>`}
    ${selected.length === 0 && groups.map(group => html`<button type="button" class="btn" key=${group.key} disabled=${store.bulkBusy.value} onClick=${() => onRun(group.items.map(item => item.id))}>Retry all with the same failure (${String(group.items.length)})</button>`)}
  </div>`;
}

export function InboxPage({ store, onJump }) {
  const openUsages = store.openUsages.value, items = store.items.value, resolved = resolvedItems(items).length;
  const runBulk = async ids => {
    const chosen = (store.items.value || []).filter(item => ids.includes(item.id));
    const ask = retryConfirm(chosen);
    if (!await confirmDialog(ask.message, { title: ask.title, confirm: ask.confirm })) return;
    store.retrySelected(ids);
  };
  return html`<header><div><h1>Inbox</h1><p>Questions, approvals, and agent recovery</p></div>
    <button type="button" class="btn-icon inbox-dismiss-resolved" hidden=${!resolved} disabled=${store.bulkBusy.value} aria-label=${bulkLabel(resolved)} title=${`${bulkLabel(resolved)}: the delivery failures of archived rooms`} onClick=${() => store.dismissResolved()}><span class="icon-mask icon-mask-archive" aria-hidden="true"></span><span class="inbox-dismiss-count">${String(resolved)}</span></button></header>
    <${BulkRetry} store=${store} onRun=${runBulk} />
    <div id="inbox-list" class="inbox-list">${items && (items.length ? groupItems(items).map(group => html`<section class="inbox-group" key=${group.key}>
      ${group.items.map(item => html`<${Card} key=${cardKey(item)} item=${item} store=${store} rooms=${store.rooms} onJump=${onJump} openUsages=${openUsages} />`)}</section>`) : html`<div class="inbox-empty"><span class="icon-mask icon-mask-inbox" aria-hidden="true"></span><p>All caught up. When an agent needs you, its question, approval or recovery item lands here.</p></div>`)}</div>
    <p id="inbox-error" class="error" role="alert">${store.error.value}</p>`;
}
