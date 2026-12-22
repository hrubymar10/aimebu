import { html } from '../../ui.js';
import { confirmDialog } from '../../dialogs.js';
import { IconButton } from '../../components/icon-button.js';
import { Icon } from '../shell/icons.js';
import { cardView, instanceView } from './model.js';
import { absoluteTime } from '../../time.js';
import { activeQuietSchedule, quietActiveUntil, quietScheduleLabel, quietScheduleSummaries } from './quiet-hours.js';

const updateHelp = 'Update: install the server\'s version on this machine and start `aimebu supervisor` again (or restart its service); the old instance retires.';
const sideBySide = 'https://github.com/hrubymar10/aimebu/blob/master/docs/supervisor.md#side-by-side';

function BuildBadge({ build, server, className }) {
  return html`<span class=${`machine-build-badge ${className}`} title=${`Supervisor ${build}; server ${server}. ${updateHelp}`}>older build than the server</span> <a class="machine-build-help" href=${sideBySide} target="_blank" rel="noopener noreferrer">Side by side</a>`;
}

const disabledTip = 'Remote machines are disabled in v2.0 (they are experimental and come back in v2.1). Agents cannot be started, switched, resumed or continued onto this machine.';

function MachineCard({ store, machine }) {
  const view = cardView(machine, store.owner.value);
  const activeQuiet = activeQuietSchedule(machine, store.now.value);
  const quietLabel = activeQuiet && `Quiet hours active: ${quietScheduleLabel(activeQuiet)}`;
  const instances = store.instances.value[machine.id] || [];
  const current = instances.filter(instance => instance.state !== 'gone');
  const past = instances.filter(instance => instance.state === 'gone').sort((a, b) => (b.gone_at || b.last_seen_at).localeCompare(a.gone_at || a.last_seen_at));
  const visiblePast = past.filter((instance, index) => index < 3 || instance.owned_turns || instance.owned_commands || instance.owns_journal);
  const renderInstance = instance => {
    const row = instanceView(instance, machine);
    return html`<li class="machine-instance" data-journal-id=${instance.journal_id}><span class="machine-instance-title">${row.title}</span>${instance.older_build && html`<${BuildBadge} build=${instance.build} server=${instance.server_version} className="machine-instance-older-build" />`}<small data-time-tip=${absoluteTime(instance.connected || instance.state === 'gone' ? '' : instance.last_seen_at) || null}>${row.detail}</small>
      ${row.canWriteOff && html`<${IconButton} name="trash" label="Mark instance as gone" danger className="machine-instance-gone" onClick=${() => store.writeOff(machine, instance)} />`}</li>`;
  };
  const lock = view.locked ? label => ({ disabled: true, title: `Only the owner can ${label.toLowerCase()} machines` }) : () => ({});
  // Approving a pending remote machine is refused by the server while remote machines are disabled: the button is
  // off with that reason, like the other locked actions.
  if (store.remoteEnabled.value === false && !machine.is_host && view.approve) {
    view.approve = false;
  }
  return html`<article class="machine-card" data-machine-id=${machine.id} data-remote-disabled=${store.remoteEnabled.value === false && !machine.is_host ? 'true' : null}>
    <strong>${view.title}</strong><span class="machine-status">${view.status}</span>${store.remoteEnabled.value === false && !machine.is_host && html`<span class="icon-mask icon-mask-ban machine-remote-disabled" role="img" aria-label="Remote machine disabled in v2.0" title=${disabledTip}></span>`}${machine.older_build && html`<${BuildBadge} build=${machine.supervisor_version} server=${machine.server_version} className="machine-older-build" />`}<small data-time-tip=${absoluteTime(machine.last_seen) || null}>${view.detail}</small>
    <div class="machine-card-actions">
      ${view.approve && html`<${IconButton} name="check" label="Approve" ...${lock('Approve')} onClick=${() => store.change(machine, 'approve')} /><span class="machine-action-label">Approve</span>`}
      ${view.revoke && html`<${IconButton} name="key-off" label="Revoke" ...${lock('Revoke')} onClick=${() => store.change(machine, 'revoke')} /><span class="machine-action-label">Revoke</span>`}
      ${view.stop && html`<button type="button" class="btn-icon btn-danger machine-stop-all" title="Stop all agents on this machine" onClick=${() => store.stopAgents(machine)}><span class="icon-mask icon-mask-stop" aria-hidden="true"></span><span>Stop all agents</span></button>`}
      ${view.restart && html`<button type="button" class="btn btn-danger" onClick=${() => store.restartSupervisor(machine)}>Restart now</button>`}
    </div>
    <p class="settings-desc">${machine.scope_mode === 'listed' ? `Allowed projects: ${machine.allowed_project_ids?.length || 0}` : 'Allowed projects: All'}</p>
    <p class="settings-desc">Resource retries (1h): ${machine.resource_retries_last_hour || 0}</p>
    ${activeQuiet && html`<p class="machine-quiet-now"><span class="machine-quiet-active" title=${quietLabel} aria-label=${quietLabel}><svg viewBox="0 0 24 24" width="18" height="18" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true"><circle cx="12" cy="12" r="9"/><path d="M12 7v5l3 2"/></svg><span>${quietActiveUntil(machine)}</span></span></p>`}
    ${!machine.revoked_at && html`<button type="button" class="machine-section-toggle machine-quiet-edit" aria-expanded=${store.quietMachine.value?.id === machine.id} onClick=${() => store.openQuiet(machine)}><span>Quiet hours</span><${Icon} name="chevron" size=${14} className="machine-section-chevron" /></button>`}
    ${!machine.revoked_at && quietScheduleSummaries(machine).map(summary => html`<p class="settings-desc machine-quiet-summary">${summary}</p>`)}
    ${(machine.quiet_window_override || machine.quiet_zone_override) && html`<p class="settings-desc machine-quiet-override">Quiet hours setting overridden by supervisor environment.</p>`}
    ${!machine.revoked_at && html`<button type="button" class="machine-section-toggle machine-scope-edit" aria-expanded=${store.scopeMachine.value === machine.id} onClick=${() => store.openScope(machine)}><span>Projects & availability</span><${Icon} name="chevron" size=${14} className="machine-section-chevron" /></button>`}
    ${store.scopeMachine.value === machine.id && html`<div class="settings-group machine-scope-editor" role="group" aria-label=${`Projects allowed on ${machine.name}`}>
      <label class="machine-scope-option"><input type="checkbox" class="machine-scope-all" checked=${store.scopeAll.value} onChange=${event => store.scopeAll.value = event.currentTarget.checked} />All projects</label>
      <div class="machine-scope-projects" hidden=${store.scopeAll.value}>${store.scopeProjects.value.map(project => html`<label class="machine-scope-option" key=${project.id}><input type="checkbox" class="machine-scope-project" value=${project.id} checked=${store.scopeSelected.value.includes(project.id)} onChange=${event => store.toggleProject(project.id, event.currentTarget.checked)} />${project.name}</label>`)}</div>
      ${machine.is_host && html`<div class="machine-scope-disabled-block"><label class="machine-scope-option"><input type="checkbox" class="machine-scope-disabled" checked=${store.scopeDisabled.value} onChange=${event => store.scopeDisabled.value = event.currentTarget.checked} />Disabled</label><p class="settings-desc">Disabled stops the local supervisor and prevents agents from running here. Stop or move active agents before removing their project or disabling this machine.</p></div>`}
      <button type="button" class="btn btn-primary machine-scope-save" disabled=${store.scopeBusy.value} onClick=${() => store.saveScope(machine)}>Save machine</button>
    </div>`}
    ${!machine.revoked_at && store.diskSettings.value && (machine.disk_volumes?.length || store.diskOverrides.value.some(item => item.machine_id === machine.id)) && html`<button type="button" class="machine-section-toggle machine-disk-edit" aria-expanded=${store.diskEditMachine.value === machine.id} onClick=${() => { store.diskEditMachine.value = store.diskEditMachine.value === machine.id ? '' : machine.id; }}><span>Disk thresholds per volume</span><${Icon} name="chevron" size=${14} className="machine-section-chevron" /></button>`}
    ${!machine.revoked_at && store.diskSettings.value && store.diskEditMachine.value === machine.id && html`<div class="settings-group machine-disk-overrides" role="group" aria-label=${`Disk thresholds on ${machine.name}`}>
      <${MachineDiskRows} store=${store} machine=${machine} />
    </div>`}
    ${current.length > 0 && html`<ul class="machine-instances" aria-label="Supervisor instances">${current.map(renderInstance)}</ul>`}
    ${visiblePast.length > 0 && html`<details class="machine-past-instances"><summary>Past instances (${visiblePast.length})</summary><ul class="machine-instances" aria-label="Past supervisor instances">${visiblePast.map(renderInstance)}</ul></details>`}
    </article>`;
}

const diskUnits = [
  ['percent_used', '% used'],
  ['gib_free', 'GiB free'],
];

const gib = bytes => {
  const value = bytes / (1024 * 1024 * 1024);
  return `${value >= 100 ? Math.round(value) : Math.round(value * 10) / 10} GiB`;
};

// One aligned row per reported volume: the full mount path (never clipped, with the free/total figures
// when the disk report brought them), then Notice and Refusal as value and unit, prefilled with the
// effective levels. A row still on the built-in defaults carries a small "default" marker; a customised
// row carries a reset icon, and a row whose volume stopped reporting keeps its place with a delete icon.
function MachineDiskRow({ store, machine, row }) {
  const draft = store.diskOverrideDraft(machine, row.volume);
  if (!draft) return null;
  const info = store.diskVolumeInfo.value[store.diskOverrideKey(machine.id, row.volume)];
  const customised = !store.diskRowIsDefault(draft);
  const error = store.diskRowError(draft);
  const cell = (which, name) => {
    const unit = which === 'notice' ? draft.noticeUnit : draft.refusalUnit;
    const value = which === 'notice' ? draft.noticeValue : draft.refusalValue;
    return html`<span class="machine-disk-cell" data-volume=${row.volume}>
      <input type="number" class=${`machine-disk-override-${which}-value settings-text-input`} aria-label=${`${name} value for ${row.volume}`} min=${unit === 'percent_used' ? 1 : 0} max=${unit === 'percent_used' ? 99 : undefined} step=${unit === 'percent_used' ? 1 : 'any'} value=${value} onInput=${event => store.setDiskOverrideValue(machine, row.volume, which, event.currentTarget.value)} />
      <select class=${`machine-disk-override-${which}-unit settings-select`} aria-label=${`${name} unit for ${row.volume}`} value=${unit} onChange=${event => store.setDiskOverrideUnit(machine, row.volume, which, event.currentTarget.value)}>
        ${diskUnits.map(([id, label]) => html`<option key=${id} value=${id}>${label}</option>`)}
      </select>
    </span>`;
  };
  const label = html`<span class="machine-disk-cell machine-disk-override-label" data-volume=${row.volume} data-reporting=${row.reporting ? 'true' : 'false'}>
    <span class="machine-disk-override-path">${row.volume}</span>${info && info.total_bytes > 0 && html`<small class="machine-disk-override-size">${gib(info.free_bytes)} of ${gib(info.total_bytes)} free</small>`}
    ${!row.reporting && html`<span class="machine-disk-override-missing">not reporting</span>`}
    ${!customised && html`<span class="machine-disk-override-default">default</span>`}
  </span>`;
  return [label,
    cell('notice', 'Notice'),
    cell('refusal', 'Refusal'),
    html`<span class="machine-disk-cell machine-disk-override-actions" data-volume=${row.volume}>
      ${customised && row.reporting && html`<${IconButton} name="rotate-ccw" label=${`Reset ${row.volume} to the defaults`} className="machine-disk-override-reset" onClick=${() => store.resetDiskOverride(machine, row.volume)} />`}
      ${!row.reporting && html`<${IconButton} name="trash" label=${`Delete override for ${row.volume}`} danger className="machine-disk-override-delete" onClick=${() => store.deleteDiskOverride(machine, row.volume)} />`}
    </span>`,
    error && html`<p class="machine-disk-override-error error" role="alert" data-volume=${row.volume}>${error}</p>`];
}

function MachineDiskRows({ store, machine }) {
  const rows = store.diskOverrideRows(machine);
  const saveError = store.diskSaveErrors.value[machine.id] || '';
  return html`<div class="machine-disk-override-grid">
    <span class="machine-disk-override-head">Volume</span>
    <span class="machine-disk-override-head">Notice</span>
    <span class="machine-disk-override-head">Refusal</span>
    <span class="machine-disk-override-head"></span>
    ${rows.map(row => html`<${MachineDiskRow} key=${row.volume} store=${store} machine=${machine} row=${row} />`)}
  </div>
  <p class="settings-desc">Per-volume levels override the built-in defaults for this machine; a row left on the defaults stores nothing.</p>
  <p class="error" role="alert">${saveError}</p>
  <button type="button" class="btn btn-primary machine-disk-save" disabled=${store.diskBusy.value || !store.machineDiskDirty(machine)} onClick=${() => store.saveMachineDisk(machine)}>Save thresholds</button>`;
}

export function MachinesPage({ store }) {
  const machines = store.machines.value;
  // Revoked machines collapse into their own closed section, the same disclosure the "Past instances" section uses: they are kept
  // for their retained work, but nobody will reconnect them, so they stay out of the way until they are looked for.
  const live = machines === undefined || machines === null ? [] : machines.filter(machine => !machine.revoked_at);
  const revoked = Array.isArray(machines) ? machines.filter(machine => machine.revoked_at) : [];
  return html`
    <p class="settings-intro">Pair a supervisor, approve it, and map project folders before spawning there. The coding tools on a machine are set up under Harnesses & models.</p>
    <div class="machine-actions">
      <button id="machine-add" type="button" class="btn btn-primary" hidden=${store.addHidden.value || store.remoteEnabled.value === undefined} disabled=${!!store.addDisabled.value} title=${store.addDisabled.value === null ? undefined : store.addDisabled.value ? 'Only the owner can pair machines' : ''} onClick=${() => store.openPairing()}>Add machine</button>
      <${IconButton} id="machine-refresh" name="refresh" label="Refresh" onClick=${() => store.load()} />
    </div>
    ${store.addDisabled.value && store.remoteEnabled.value === true && html`<p id="machines-add-note" class="settings-intro">Only the owner can add machines, approve them or revoke them.</p>`}
    ${store.remoteEnabled.value === true && html`<p id="machines-experimental" class="settings-intro machine-remote-banner" role="note">Remote machines are experimental in v2.0 (force-enabled with <code>AIMEBU_FORCE_ENABLE_REMOTE_MACHINES=1</code>); they are reworked in v2.1.</p>`}
    <p id="machines-error" class="error" role="alert">${store.error.value}</p>
    <p id="machines-note" class="settings-intro" role="status">${store.note.value}</p>
    ${store.diskSettings.value && html`<p id="machines-disk-defaults" class="settings-intro machine-disk-defaults">New volumes start at notice ${store.diskSettings.value.notice.unit === 'percent_used' ? `${store.diskSettings.value.notice.value} % used` : `${store.diskSettings.value.notice.value} GiB free`} and refusal ${store.diskSettings.value.refusal.unit === 'gib_free' ? `${store.diskSettings.value.refusal.value} GiB free` : `${store.diskSettings.value.refusal.value} % used`}; a volume is tuned in its own machine's section below.</p>`}
    ${store.diskError.value && html`<p id="machines-disk-error" class="error" role="alert">${store.diskError.value}</p>`}
    <div id="machines-list">${machines === undefined ? '' : machines === null ? 'Loading machines…' : live.length ? live.map(machine => html`<${MachineCard} key=${machine.id} store=${store} machine=${machine} />`) : html`<p class="settings-intro">No machines yet.</p>`}</div>
    ${revoked.length > 0 && html`<details class="machine-past-instances machine-revoked" id="machines-revoked"><summary>Revoked (${revoked.length})</summary><ul class="machine-instances" aria-label="Revoked machines">${revoked.map(machine => html`<li class="machine-revoked-machine" key=${machine.id}><${MachineCard} store=${store} machine=${machine} /></li>`)}</ul></details>`}`;
}
