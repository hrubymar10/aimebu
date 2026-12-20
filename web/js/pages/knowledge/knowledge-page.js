import { html, useState, useLayoutEffect, useRef, useMemo } from '../../ui.js';
import { IconButton } from '../../components/icon-button.js';
import { absoluteTime, formatDate } from '../../time.js';
import { Markdown } from '../../markdown-leaf.js';
import { GLOBAL_SCOPES, VIEW_LABELS, VIEW_OPTIONS, authorLabel, awaitsApproval, emptyText, offNotice, recordKey, recordMeta, recordScope, usageCount, usageLevel, usageRows, usageShare } from './model.js';
import { reviewDiff, splitReviewDiff } from './review-model.js';

// One record, as v1 draws it: a card that leads with the scope's badge and the key, then the grey line (version, author, date), the text, and Save, Delete.
// A switched-off global record also has its activation button (v2 only), a text button like the others.
function Record({ store, item, mode, names }) {
  const scope = recordScope(item, mode), [edited, setEdited] = useState(false), box = useRef(null);
  // The field is as tall as its text (up to a limit, then it scrolls): a record was cut off after three lines with the rest behind a nested scroll.
  // The height is the component's state, drawn through Preact, and so is the unconstrained pass a measurement needs (the box must have no height
  // for scrollHeight to shrink with the text): `measuring` draws the field without one, a layout effect reads it and sets the height and ends the
  // pass in one update, so the height is drawn again even when the measurement equals the one before.
  const [height, setHeight] = useState(null), [measuring, setMeasuring] = useState(true);
  useLayoutEffect(() => setMeasuring(true), [item.body, item._edit]);
  useLayoutEffect(() => {
    const field = box.current;
    if (!measuring || !field) return;
    setHeight(`${Math.min(field.scrollHeight + 2, 360)}px`);
    setMeasuring(false);
  }, [measuring]);
  const when = item.updated_at ? formatDate(item.updated_at) : 'never';
  return html`<div class="memory-row knowledge-record" data-id=${item.id}>
    <div class="memory-row-header"><span class="memory-scope-badge">${VIEW_LABELS[scope]}</span><code>${recordKey(item, mode, names)}</code><span class="memory-meta" data-time-tip=${absoluteTime(item.updated_at) || null}>${recordMeta(item, { mode, when })}</span></div>
    <textarea class="memory-textarea" ref=${box} rows="3" maxlength="2000" aria-label=${`Record ${item.id}`} readOnly=${!item._edit} style=${height && !measuring ? { height } : undefined} defaultValue=${item.body} onInput=${event => { setEdited(event.currentTarget.value !== item.body); setMeasuring(true); }}></textarea>
    ${(item._edit || item.can_review || item.can_history) && html`<div class="memory-row-actions">${item._edit && html`<button type="button" class=${edited ? 'btn btn-sm btn-primary knowledge-save' : 'btn btn-sm knowledge-save'} disabled=${!edited} onClick=${event => store.save(item, event.currentTarget.closest('.knowledge-record').querySelector('textarea').value)}>Save</button>
      <button type="button" class="btn btn-sm btn-danger knowledge-delete" onClick=${() => store.remove(item)}>Delete</button>`}
      ${item.can_history && html`<button type="button" class="btn btn-sm knowledge-history" onClick=${() => store.openHistory(item)}>History</button>`}
      ${GLOBAL_SCOPES.includes(scope) && (item.pending_action ? html`<button type="button" class="btn btn-sm btn-primary knowledge-review" onClick=${() => store.openReview(item)}>Review ${item.pending_action}</button>` : item._edit ? html`<button type="button" class="btn btn-sm knowledge-activation" onClick=${() => store.activate(item, !item.active)}>${item.active ? 'Deactivate' : awaitsApproval(item, scope) ? 'Approve for agents' : 'Activate for agents'}</button>` : '')}</div>`}</div>`;
}

// A record's read-only snapshots. Revision N shows its own text and the diff from the nearest lower recorded snapshot;
// the first revision has no diff, a gap says so, and a deleted record still shows its earlier snapshots.
function RecordHistory({ store, onClose }) {
  const state = store.history.value, item = state?.item, previous = state?.previous;
  const lines = useMemo(() => item && previous && item.rev > 1 ? reviewDiff(previous.body || '', item.deleted ? '' : item.body || '') : [], [item, previous]);
  const layout = store.historyLayout.value;
  const projectName = store.projects.value.find(project => project.id === store.projectID.value)?.name || 'this project';
  const names = { projectName, taskTitle: store.room?.title || '' };
  const key = item ? recordKey(item, item.scope, names) : '';
  return html`<div class="settings-pane memory-viewer-pane memory-history-pane" data-state=${state?.loading ? 'loading' : item ? 'ready' : 'blocked'}><div class="settings-body">
    <header class="settings-body-header"><span class="settings-section-title" id="knowledge-title">Memory history</span><${IconButton} id="knowledge-close" className="settings-close-btn" name="close" label="Close memory" onClick=${onClose} /></header>
    <div class="settings-section active"><button type="button" class="btn btn-sm knowledge-history-back" onClick=${() => store.closeHistory()}>Back to current</button>
      ${state?.loading ? html`<p>Loading history…</p>` : item && html`<div class="memory-history-content" data-rev=${item.rev}>
        <div class="memory-row-header"><span class="memory-scope-badge">${VIEW_LABELS[item.scope] || item.scope}</span><code>${key}</code><span class="memory-meta" data-time-tip=${absoluteTime(item.created_at) || null}>v${item.rev} · ${authorLabel(item)} · ${item.created_at ? formatDate(item.created_at) : 'unknown'}</span></div>
        <div class="memory-history-body"><h3>Revision ${item.rev}</h3>${item.deleted ? html`<p class="memory-meta">This record was deleted in this revision.</p>` : item.body ? html`<${Markdown} source=${item.body} className="md-rendered" />` : html`<p class="memory-meta">No text</p>`}</div>
        ${item.rev > 1 && !previous && html`<p class="memory-meta memory-history-missing">No earlier version recorded.</p>`}
        ${item.rev > 1 && previous && html`<div class="memory-review-layout" role="group" aria-label="Compare layout"><button type="button" class="btn btn-sm" aria-pressed=${String(layout === 'unified')} onClick=${() => { store.historyLayout.value = 'unified'; }}>Unified</button><button type="button" class="btn btn-sm" aria-pressed=${String(layout === 'split')} onClick=${() => { store.historyLayout.value = 'split'; }}>Split</button></div>
        ${layout === 'unified' ? html`<div class="memory-review-diff" aria-label="Unified text comparison">${lines.map(line => html`<div class=${`memory-review-line is-${line.kind}`}><span>${line.kind === 'add' ? '+' : line.kind === 'remove' ? '−' : ' '}</span><code>${line.after ?? line.before}</code></div>`)}</div>` : html`<div class="memory-review-diff" aria-label="Split text comparison">${splitReviewDiff(lines).map(row => html`<div class="memory-review-split-row"><div class=${`memory-review-line is-${row.before?.kind || 'empty'}`}><span>${row.before?.kind === 'remove' ? '−' : ' '}</span><code>${row.before?.before ?? ''}</code></div><div class=${`memory-review-line is-${row.after?.kind || 'empty'}`}><span>${row.after?.kind === 'add' ? '+' : ' '}</span><code>${row.after?.after ?? ''}</code></div></div>`)}</div>`}`}
      </div>`}
      <p id="knowledge-error" class="error" role="alert">${state?.error || ''}</p>
    </div></div></div>`;
}

function ReviewPage({ store, onClose, onOpenSource }) {
  const review = store.review.value, item = review.item;
  const accepted = item?.approved_body || '';
  const proposed = item?.pending_action === 'remove' ? '' : item?.body || '';
  const lines = useMemo(() => item ? reviewDiff(accepted, proposed) : [], [accepted, proposed]);
  const layout = store.reviewLayout.value;
  return html`<div class="settings-pane memory-viewer-pane memory-review-pane" data-state=${review.loading ? 'loading' : item ? 'ready' : 'blocked'}><div class="settings-body">
    <header class="settings-body-header"><span class="settings-section-title" id="knowledge-title">Review memory change</span><${IconButton} id="knowledge-close" className="settings-close-btn" name="close" label="Close memory" onClick=${onClose} /></header>
    <div class="settings-section active"><button type="button" class="btn btn-sm" onClick=${() => store.closeReview()}>Back to memory</button>
      ${review.loading ? html`<p>Loading review…</p>` : item && html`<div class="memory-review-content">
        <p><strong>${item.pending_action === 'add' ? 'Add' : item.pending_action === 'remove' ? 'Remove' : 'Update'}</strong> · ${VIEW_LABELS[item.scope]} · ${item.scope_label || item.scope_id}</p>
        <p class="memory-meta">Proposed by ${item.author_name || item.author_id || 'an agent'} · version ${item.rev}</p>
        ${item.calling_room_id && html`<button type="button" class="btn btn-sm" onClick=${() => onOpenSource(item.calling_room_id, item.source_message_id)}>Open ${item.calling_room_title || 'calling room'}${item.source_message_id ? ' at source message' : ''}</button>`}
        ${item.source_message_id && html`<p class="memory-meta">Source message: <code>${item.source_message_id}</code></p>`}
        <div class="memory-review-versions"><section><h3>Accepted text</h3>${accepted ? html`<${Markdown} source=${accepted} className="md-rendered" />` : html`<p class="memory-meta">No accepted text</p>`}</section>
          <section><h3>${item.pending_action === 'remove' ? 'Proposed removal' : 'Proposed text'}</h3>${proposed ? html`<${Markdown} source=${proposed} className="md-rendered" />` : html`<p class="memory-meta">${item.pending_action === 'remove' ? 'This note will be removed.' : 'No proposed text'}</p>`}</section></div>
        <div class="memory-review-layout" role="group" aria-label="Compare layout"><button type="button" class="btn btn-sm" aria-pressed=${String(layout === 'unified')} onClick=${() => { store.reviewLayout.value = 'unified'; }}>Unified</button><button type="button" class="btn btn-sm" aria-pressed=${String(layout === 'split')} onClick=${() => { store.reviewLayout.value = 'split'; }}>Split</button></div>
        ${layout === 'unified' ? html`<div class="memory-review-diff" aria-label="Unified text comparison">${lines.map(line => html`<div class=${`memory-review-line is-${line.kind}`}><span>${line.kind === 'add' ? '+' : line.kind === 'remove' ? '−' : ' '}</span><code>${line.after ?? line.before}</code></div>`)}</div>` : html`<div class="memory-review-diff" aria-label="Split text comparison">${splitReviewDiff(lines).map(row => html`<div class="memory-review-split-row"><div class=${`memory-review-line is-${row.before?.kind || 'empty'}`}><span>${row.before?.kind === 'remove' ? '−' : ' '}</span><code>${row.before?.before ?? ''}</code></div><div class=${`memory-review-line is-${row.after?.kind || 'empty'}`}><span>${row.after?.kind === 'add' ? '+' : ' '}</span><code>${row.after?.after ?? ''}</code></div></div>`)}</div>`}
        <label class="memory-review-reason">Rejection reason (optional)<textarea rows="2" maxlength="1000" value=${store.reviewReason.value} onInput=${event => { store.reviewReason.value = event.currentTarget.value; }}></textarea></label>
        <div class="memory-row-actions"><button type="button" class="btn btn-primary" disabled=${review.busy} onClick=${() => store.decideReview('approve')}>Approve</button><button type="button" class="btn btn-danger" disabled=${review.busy} onClick=${() => store.decideReview('reject')}>Reject</button></div>
      </div>`}
      <p class="error" role="alert">${review.error}</p>
    </div></div></div>`;
}

// The memory viewer in v1's layout: the pane of v1's Settings, a filter row (what to show, which project, Refresh), the clear buttons at the top right, one usage bar per scope,
// the cards, and the add form under them. What v2 added sits in v1's form: the project select takes the place of v1's key box, the switch for a project's memory is a
// row under the filter, and a project whose memory is off gets v1's notice.
export function KnowledgePage({ store, onClose, onOpenSource }) {
  if (store.history.value?.open) return html`<${RecordHistory} store=${store} onClose=${onClose} />`;
  if (store.review.value?.open) return html`<${ReviewPage} store=${store} onClose=${onClose} onOpenSource=${onOpenSource} />`;
  const mode = store.mode.value, data = store.data.value, all = mode === 'all', project = mode === 'project', task = mode === 'task', profiles = mode === 'user_profile';
  const projectName = store.projects.value.find(item => item.id === store.projectID.value)?.name || 'this project';
  const writable = !!data && !all && data.can_edit && (!project || data.enabled);
  const records = data?.records || [], clearable = records.filter(item => item._edit);
  const usage = data ? usageRows(records, mode, projectName) : [];
  const names = { projectName, taskTitle: store.room?.title || '' };
  const state = store.blocked.value ? 'blocked' : data ? 'ready' : 'loading';
  const message = data && !store.blocked.value ? '' : store.status.value;
  return html`<div class="settings-pane memory-viewer-pane" data-state=${state}><div class="settings-body">
    <header class="settings-body-header"><span class="settings-section-title" id="knowledge-title">${store.title.value}</span><${IconButton} id="knowledge-close" className="settings-close-btn" name="close" label="Close memory" onClick=${onClose} /></header>
    <div class="settings-section active">
      <div class="memory-disabled-banner" id="knowledge-off" hidden=${!(data && (project || all) && !data.enabled)}>${offNotice(projectName)}</div>
      <div class="memory-toolbar">
        ${task ? html`<span></span>` : html`<select id="knowledge-scope" class="settings-select" aria-label="Show" value=${mode} onChange=${event => store.selectScope(event.currentTarget.value)}>${VIEW_OPTIONS.map(([value, label]) => html`<option value=${value}>${label}</option>`)}</select>`}
        ${project || all ? html`<select id="knowledge-project" class="settings-select memory-scope-key-input" aria-label=${all ? 'Project facts from' : 'Project'} title=${all ? 'The project whose facts are shown' : 'The project'} value=${store.projectID.value} onChange=${event => store.selectProject(event.currentTarget.value)}>${store.projects.value.map(item => html`<option value=${item.id}>${item.name}</option>`)}</select>` : html`<span></span>`}
        <button type="button" class="btn btn-sm" id="knowledge-refresh" onClick=${() => store.load()}>Refresh</button>
      </div>
      <label id="knowledge-enabled-label" class="memory-enabled-row" hidden=${!project}><input id="knowledge-enabled" type="checkbox" checked=${!!data?.enabled} disabled=${!data?.can_edit || store.saving.value} onChange=${event => store.changeEnabled(event.currentTarget.checked)} /> Enable memory for ${projectName}</label>
      <div class="memory-usage-list knowledge-usage" aria-label="Memory usage by scope" hidden=${!records.length}>${usage.map(row => html`<div class="memory-usage-row knowledge-usage-row"><div class="memory-usage-meta"><span>${VIEW_LABELS[row.scope]}</span><code>${row.key}</code><span>${usageCount(row)}</span></div>
        <div class="memory-usage-bar" data-level=${usageLevel(row)} role="progressbar" aria-label=${`${VIEW_LABELS[row.scope]} memory used`} aria-valuemin="0" aria-valuemax=${String(row.cap)} aria-valuenow=${String(row.used)}><span style=${`width:${usageShare(row)}`}></span></div></div>`)}</div>
      <div id="knowledge-records" class="memory-list knowledge-records">${message ? html`<div id="knowledge-status" class="empty-state">${message}</div>` : !records.length ? html`<div class="empty-state">${emptyText(mode)}</div>` : ''}${records.map(item => html`<${Record} key=${`${store.seq.value}:${item.id}`} store=${store} item=${item} mode=${mode} names=${names} />`)}</div>
      <div class="memory-clean-row knowledge-clear" hidden=${!clearable.length}><button type="button" class="btn btn-sm btn-danger" id="knowledge-clean" disabled=${!clearable.length || store.cleaning.value} onClick=${() => store.clean()}>${all ? 'Clear all' : 'Clear filtered'}</button></div>
      <form id="knowledge-add" class="memory-add-form" hidden=${store.blocked.value || (data ? !writable : false)} onSubmit=${async event => { event.preventDefault(); const form = event.currentTarget; if (await store.add(form.elements.body.value)) form.elements.body.value = ''; }}>
        <div class="memory-add-row" hidden=${!profiles}><input id="knowledge-scope-key" name="scope_key" class="settings-text-input memory-scope-key-input" type="text" aria-label="User ID" placeholder="User ID (the current user by default)" autocomplete="off" spellcheck="false" value=${store.scopeKey.value} onInput=${event => { store.scopeKey.value = event.currentTarget.value; }} /></div>
        <textarea class="memory-textarea" name="body" rows="3" maxlength="2000" required placeholder="Add a durable memory record..." aria-label="New record"></textarea>
        <button type="submit" class="btn btn-sm btn-primary">Add memory</button></form>
      <p id="knowledge-error" class="error" role="alert">${store.error.value}</p>
    </div></div></div>`;
}
