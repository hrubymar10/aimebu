import { Fragment, html, useLayoutEffect, useRef } from '../../ui.js';
import { IconButton } from '../../components/icon-button.js';
import { copyText } from '../../markdown.js';
import { canLeave, facts, lifecycleControl, notesView, removeControl, scratchView } from './model.js';

export function RenameForm({ store }) {
  const input = useRef(null), status = store.renameStatus.value, epoch = store.renameEpoch.value;
  useLayoutEffect(() => { const room = store.room.peek(); if (input.current && room) input.current.value = room.title; }, [epoch]);
  return html`<label for="room-rename-title">Title</label><div class="room-rename-row"><input id="room-rename-title" name="title" maxlength="80" autocomplete="off" required aria-describedby="room-rename-status" ref=${input} onInput=${() => store.clearRenameStatus()} /><${IconButton} id="room-rename-save" type="submit" name="check" label="Save title" disabled=${store.renameBusy.value} /></div><p id="room-rename-status" class=${status.error ? 'room-rename-status error' : 'room-rename-status'} role="status">${status.text}</p>`;
}

// The room's status beside the member count in the header ("Archived", "Project archived"): there only while there is one to say.
export function MembersStatus({ status }) { return status ? html`<span class="room-header-status">${status}</span>` : null; }

// The path beside the title (project › room › …): buttons to those rooms, each with the whole path as its tooltip. On a narrow header the style
// sheet shrinks all but the last crumb to an ellipsis.
export function Crumbs({ path, roomTitle, onOpen }) {
  if (!path || path.length === 0) return null;
  const tip = path.map(item => item.label).concat(roomTitle).join(' › ');
  return path.map((crumb, index) => html`<${Fragment} key=${crumb.roomID || `crumb-${index}`}>
    <button type="button" class="room-crumb" title=${tip} disabled=${!crumb.roomID} onClick=${() => onOpen?.(crumb.roomID)}>${crumb.label}</button>
    <span class="room-crumb-sep" aria-hidden="true">›</span>
  <//>`);
}

// The link from a home room's usage to the project's (a task room has no project settings of its own).
export function RoomUsageLink({ hidden, onNavigate }) {
  return html`<div id="room-usage-link" class="room-usage-link" hidden=${hidden}>
    <${IconButton} name="chart-column" label="Project usage" className="room-usage-project" id="room-usage-project" onClick=${onNavigate} />
  </div>`;
}

export function RoomFacts({ store }) {
  store.version.value;
  const room = store.room.value;
  if (!room) return null;
  return facts(room, store.renamable.value).map(fact => html`<dt class=${fact.debug ? 'room-fact-debug' : undefined}>${fact.label}</dt><dd class=${[fact.debug && 'room-fact-debug', fact.copy && 'room-fact-copyable'].filter(Boolean).join(' ')}><span>${fact.value}</span>${fact.copy && html`<${IconButton} name="copy" label=${`Copy ${fact.label}`} onClick=${() => copyText(fact.value).catch(() => {})} />`}</dd>`);
}

export function ViewActions({ store }) {
  return html`<button id="room-hide" class="btn-icon room-hide-btn" type="button" title="Shown in your list. Hide this room from your list; it stays for everyone else." aria-label="Hide room" data-state="shown" disabled=${store.busy.value.hide} onClick=${() => store.hide()}><span class="icon-mask icon-mask-eye-off" aria-hidden="true"></span></button>`;
}

export function RoomActions({ store }) {
  store.version.value;
  const room = store.room.value, busy = store.busy.value;
  const life = room ? lifecycleControl(room) : { hidden: true, disabled: false, glyph: 'archive', label: 'Archive room' };
  const remove = room ? removeControl(room, store.host.role(room.project_id)) : { hidden: true, disabled: true, title: '' };
  const leaveDesc = room?.agent_chat ? 'Leave this chat between agents.' : 'Hide this chat from your list. The other person keeps it, and opening it again restores it.';
  return html`<div class="settings-group" role="group" aria-label="Leave and remove">
    <${RoomActionRow} id="room-lifecycle" glyph=${life.glyph} label=${life.label} desc=${life.label === 'Reopen room' ? 'Let this room accept changes again.' : 'Make this room read-only while keeping its history.'} hidden=${life.hidden} disabled=${life.disabled || busy.lifecycle} onClick=${() => store.changeLifecycle()} />
    <${RoomActionRow} id="room-leave" glyph="left" label="Leave chat" desc=${leaveDesc} hidden=${!room || !canLeave(room)} disabled=${busy.leave} onClick=${() => store.leave()} />
    <${RoomActionRow} id="room-remove" glyph="trash" label="Delete room" desc="Remove this room and its history for everyone, for good." danger hidden=${remove.hidden} disabled=${remove.disabled || busy.remove} onClick=${() => store.remove()} />
  </div>`;
}

function RoomActionRow({ id, glyph, label, desc, danger, hidden, disabled, onClick }) {
  return html`<div class="settings-row" hidden=${hidden}><div class="settings-row-info"><label class="settings-label" for=${id}>${label}</label><span class="settings-desc" id=${`${id}-desc`}>${desc}</span></div><div class="settings-control"><button type="button" id=${id} class=${`btn-icon room-action-btn${danger ? ' btn-danger' : ''}`} title=${label} aria-label=${label} disabled=${disabled} aria-describedby=${`${id}-desc`} onClick=${onClick}><span class=${`icon-mask icon-mask-${glyph}`} aria-hidden="true"></span><span class="room-action-text">${label}</span></button></div></div>`;
}

export const InfoError = ({ store }) => store.infoError.value;

export function DispatcherSection({ store }) {
  store.version.value;
  const state = store.dispatcher.value, room = store.room.value;
  if (!room || state.hidden) return null;
  const role = store.host.role(room.project_id);
  const options = [...state.options];
  if (state.ownerID && !options.some(item => item.id === state.ownerID)) options.unshift({ id: state.ownerID, slug: state.ownerSlug || state.ownerID, track: '' });
  return html`<h3 id="room-dispatcher-title">Dispatcher</h3><label for="room-dispatcher-select">Owner of this room's track</label><select id="room-dispatcher-select" value=${state.ownerID} disabled=${state.busy || !['owner', 'operator'].includes(role)} onChange=${event => store.saveDispatcher(event.currentTarget.value)}>
    ${!options.length && html`<option value="" disabled>No live dispatcher</option>`}
    ${options.map(item => html`<option key=${item.id} value=${item.id}>${item.slug}${item.track ? ` · ${item.track}` : ''}</option>`)}
  </select><p class=${state.error ? 'room-dispatcher-status error' : 'room-dispatcher-status'} role=${state.error ? 'alert' : 'status'}>${state.status}</p>`;
}

export function WorktreeSection({ store }) {
  const state = store.worktree.value, view = state.view, scratch = scratchView(state.scratch);
  const group = (key, title) => {
    const item = scratch[key];
    if (!item.total) return null;
    return html`<details class="room-worktree-scratch-group"><summary>${title} (${item.total})</summary>
      ${item.truncated && html`<p>Showing the first ${item.paths.length} of ${item.total}; the list is too long to discard here.</p>`}
      <ul>${item.paths.map(path => html`<li>${path}</li>`)}</ul>
      <button type="button" class="btn btn-danger" disabled=${!item.canDiscard || state.scratchBusy} onClick=${() => store.discardScratch(key)}>Discard ${key === 'ignored' ? 'ignored' : 'untracked'} files</button>
    </details>`;
  };
  return html`<h3>Git worktree</h3><p role="status">${state.status}</p><button type="button" class="btn btn-primary" hidden=${state.home || !view || view.createHidden} onClick=${() => store.createWorktree()}>${view?.createLabel || 'Create worktree'}</button><button type="button" class="btn btn-danger" hidden=${state.home || !view || view.removeHidden} onClick=${() => store.removeWorktree()}>${view?.removeLabel || 'Remove worktree'}</button>${!state.home && view?.scratchAvailable && html`<button type="button" class="btn" disabled=${state.scratchBusy} onClick=${() => store.loadScratch()}>${state.scratch ? 'Reload scratch files' : 'Scratch files'}</button>`}${scratch && html`<div class="room-worktree-scratch">
    ${scratch.tracked > 0 && html`<p>Tracked changes: ${scratch.tracked}. Scratch discard is refused while tracked changes exist.</p>`}
    ${group('untracked', 'Untracked files')}${group('ignored', 'Ignored files')}
    ${!scratch.untracked.total && !scratch.ignored.total && html`<p>No scratch files.</p>`}
  </div>`}${state.scratchStatus && html`<p role="status" class="room-worktree-scratch-status">${state.scratchStatus}</p>`}`;
}

export function MemorySection({ store }) {
  const memory = store.memory.value;
  return html`<h3>Room memory</h3><label>Message memory <select value=${memory.value} disabled=${memory.disabled} onChange=${event => store.changeMemory(event.currentTarget.value)}><option value="inherit">Use project setting</option><option value="off">Off in this room</option></select></label><p role="status">${memory.status}</p><p>Turning this off prevents this room’s messages from feeding memory or recall. It does not erase saved memory.</p>`;
}

export function NotesSection({ store, onOpen }) {
  store.version.value;
  const room = store.room.value;
  if (!room) return null;
  const view = notesView(room);
  return html`<h3 id="room-notes-title">${view.heading}</h3><p class="settings-intro">${view.text}</p><button type="button" class="btn" onClick=${onOpen}>${view.button}</button>`;
}
