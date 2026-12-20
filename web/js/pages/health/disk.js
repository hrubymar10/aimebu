import { html, batch, signal, useLayoutEffect, useRef } from '../../ui.js';
import { request } from '../../api.js';
import { confirmDialog, promptDialog } from '../../dialogs.js';
import { ACTION_LABELS, STATE_LABELS, formatBytes, previewSummary, removedLine, retentionDays } from './model.js';
import { formatDateTime, formatDate } from '../../time.js';

export class DiskUsage {
  constructor({ send = request } = {}) {
    this.send = send;
    this.report = signal(null);
    this.plan = signal(null);
    this.alive = true;
    this.ticket = 0;
  }

  async refresh() {
    if (!this.alive) return;
    const ticket = ++this.ticket;
    let report;
    try { report = await this.send('/api/disk'); }
    catch { if (this.alive && ticket === this.ticket) this.report.value = null; return; }
    if (this.alive && ticket === this.ticket) this.report.value = report;
  }

  show(message) { if (this.report.peek()) this.plan.value = { error: message }; }

  async save(fields) {
    if (!this.alive) return;
    try { await this.send('/api/cleanup/settings', { method: 'PUT', body: fields }); } catch (failure) { if (this.alive) this.show(failure.message); }
  }

  // Clean now: ask what would be removed, show it, and only a second press removes it.
  async preview() {
    if (!this.alive) return;
    this.plan.value = { checking: true };
    let result;
    try { result = await this.send('/api/cleanup', { method: 'POST', body: { dry_run: true } }); }
    catch (failure) { if (this.alive) this.show(failure.message); return; }
    if (this.alive) this.plan.value = { result };
  }

  async run() {
    if (!this.alive) return;
    this.plan.value = { cleaning: true };
    try {
      const result = await this.send('/api/cleanup', { method: 'POST', body: { dry_run: false } });
      if (!this.alive) return;
      this.plan.value = { done: removedLine(result.items, result.bytes) };
      await this.refresh();
    } catch (failure) { if (this.alive) this.show(failure.message); }
  }

  // Remove the worktree of a second writer (a room's own is removed from its room's settings). A clean, merged one goes; one that holds work is kept
  // and says why, and only a typed confirmation removes that. The branch is kept either way.
  async removeAgentWorktree(tree) {
    if (!this.alive || !tree.agent_id) return;
    const path = `/api/agents/${encodeURIComponent(tree.agent_id)}/worktree`;
    try {
      if (!(await confirmDialog(`Remove the worktree of ${tree.agent} in ${tree.room.split(' · ')[0]}? Its branch is kept.`, { title: 'Remove worktree', confirm: 'Remove', danger: true }))) return;
      let result = await this.send(path, { method: 'DELETE', body: {} });
      if (result.state === 'preserved') {
        const name = result.name, typed = await promptDialog(`It was kept: ${result.reason}. To remove it anyway, type REMOVE ${name}.`, { title: 'Remove anyway', label: 'Confirmation', required: true, confirm: 'Remove' });
        if (typed?.trim() !== `REMOVE ${name}`) return;
        result = await this.send(path, { method: 'DELETE', body: { force: true, confirm: typed.trim() } });
      }
      if (this.alive) await this.refresh();
    } catch (failure) { if (this.alive) this.show(failure.message); }
  }

  // Remove an unowned worktree folder. The same keep rules apply: a clean merged one goes, one that holds work is kept and says why, and only a typed
  // confirmation removes that. The server and supervisor re-check ownership and active work before removing anything.
  async removeOrphan(orphan) {
    if (!this.alive || !orphan.project_id || !orphan.name) return;
    const path = `/api/projects/${encodeURIComponent(orphan.project_id)}/orphan-worktrees`;
    const body = { machine_id: orphan.machine_id, name: orphan.name };
    try {
      if (!(await confirmDialog(`Remove orphan worktree ${orphan.name}? Its branch is kept.`, { title: 'Remove orphan worktree', confirm: 'Remove', danger: true }))) return;
      let result = await this.send(path, { method: 'DELETE', body });
      if (result.state === 'preserved') {
        const name = result.name, typed = await promptDialog(`It was kept: ${result.reason}. To remove it anyway, type REMOVE ${name}.`, { title: 'Remove anyway', label: 'Confirmation', required: true, confirm: 'Remove' });
        if (typed?.trim() !== `REMOVE ${name}`) return;
        result = await this.send(path, { method: 'DELETE', body: { ...body, force: true, confirm: typed.trim() } });
      }
      if (this.alive) await this.refresh();
    } catch (failure) { if (this.alive) this.show(failure.message); }
  }

  cancel() { this.plan.value = null; }

  destroy() { this.alive = false; this.ticket++; }
}

// One threshold is one unit: percent used, or a free-space floor.
const thresholdLabel = (action, threshold) => !threshold ? '' : threshold.unit === 'percent_used'
  ? `${action} at ${threshold.value}% used`
  : `${action} under ${formatBytes(threshold.value * 1024 ** 3)} free`;

function Schedule({ disk, settings }) {
  const days = settings?.attachment_days ?? 90;
  const changeDays = event => {
    const input = event.currentTarget, value = retentionDays(input.value);
    if (value === null) { input.value = String(days); disk.show('Enter a number of days from 0 to 3650.'); return; }
    input.value = String(value); disk.save({ attachment_days: value });
  };
  return html`<div class="health-disk-settings"><div class="health-disk-schedule">
      <input type="checkbox" id="cleanup-enabled" checked=${!!settings?.enabled} onChange=${event => disk.save({ enabled: event.currentTarget.checked })} />
      <label for="cleanup-enabled">Clean up automatically every day at </label>
      <select id="cleanup-hour" aria-label="Hour of the daily cleanup" value=${String(settings?.hour ?? 3)} onChange=${event => disk.save({ hour: Number(event.currentTarget.value) })}>
        ${Array.from({ length: 24 }, (_, hour) => html`<option value=${String(hour)}>${`${String(hour).padStart(2, '0')}:00`}</option>`)}</select></div>
    <div class="health-disk-retention"><label for="cleanup-attachment-days">Delete attachments older than </label>
      <input type="number" id="cleanup-attachment-days" min="0" max="3650" step="1" aria-describedby="cleanup-attachment-hint" defaultValue=${String(days)} onChange=${changeDays} />
      <span class="health-disk-hint" id="cleanup-attachment-hint"> days (0 keeps them). The message stays and says the attachment was removed.</span></div></div>`;
}

function Preview({ disk, plan }) {
  const result = plan.result, removable = result.items.filter(item => item.action === 'would_remove'), focus = useRef(null);
  useLayoutEffect(() => { focus.current?.focus(); }, []);
  return html`<p class="health-disk-summary">${previewSummary(result.items, result.bytes)}</p>
    <ul class="health-disk-items">${result.items.map(item => html`<li data-action=${item.action} title=${item.target}><span class="health-disk-action">${ACTION_LABELS[item.action] || item.action}</span><span class="health-disk-target">${item.target.split('/').slice(-2).join('/')}</span><span class="health-disk-size">${formatBytes(item.bytes)}</span><span class="health-disk-reason">${item.reason}</span></li>`)}</ul>
    <div class="health-disk-actions"><button type="button" class="btn btn-primary" disabled=${!removable.length} ref=${removable.length ? focus : null} onClick=${() => disk.run()}>${`Remove ${formatBytes(result.bytes)}`}</button>
      <button type="button" class="btn" ref=${removable.length ? null : focus} onClick=${() => disk.cancel()}>${removable.length ? 'Cancel' : 'Close'}</button></div>`;
}

function Plan({ disk, plan }) {
  return html`<div class="health-disk-plan" role="region" aria-label="Cleanup preview" hidden=${!plan}>${plan && (plan.error ? html`<p class="error">${plan.error}</p>` : plan.checking ? html`<p>Checking what can be removed…</p>` : plan.cleaning ? html`<p>Cleaning up…</p>`
    : plan.done ? html`<p class="health-disk-summary">${plan.done}</p>` : html`<${Preview} disk=${disk} plan=${plan} />`)}</div>`;
}

// The rows of the per-project bars. The projects alone rarely add up to the total (the database, sounds and logs belong to none), so the rest is a row of its
// own, "Other", and the parts then sum to the total shown above. A bar is drawn from 4% of its track, so a tiny share is still visible, and not at all for nothing.
export function projectRows(report, peak) {
  const rows = (report.projects || []).map(project => ({ id: project.project_id, name: project.name || project.project_id, bytes: project.bytes, volume: project.volume || '', label: project.label || '',
    title: `Attachments ${formatBytes(project.attachments)} · Worktrees ${formatBytes(project.worktrees)}`, share: 0 }));
  const rest = (report.total_bytes || 0) - rows.reduce((sum, row) => sum + row.bytes, 0);
  if (rest > 0) rows.push({ id: '', name: 'Other', bytes: rest, title: 'Database, sounds, logs and anything that belongs to no project', share: 0 });
  const top = Math.max(peak, rest, 1);
  for (const row of rows) row.share = row.bytes > 0 ? Math.max(4, Math.round(row.bytes / top * 100)) : 0;
  return rows;
}

function volumeName(volume) {
  if (volume.label && volume.label !== volume.volume) return volume.volume ? `${volume.label} (${volume.volume})` : volume.label;
  return volume.label || volume.volume || '';
}

function volumeWarnings(report) {
  return (report.volumes || []).filter(volume => volume.stale || volume.refusing || volume.notice).map(volume => {
    const name = volume.machine_name || volume.machine_id || 'This server';
    const reason = volume.stale ? 'stale reading, not used for refusals' : volume.refusing ? 'at or above the refusal level' : 'at or above the notice level';
    return `${name} · ${volumeName(volume)}: ${formatBytes(volume.free_bytes)} free of ${formatBytes(volume.total_bytes)} — ${reason}.`;
  });
}

function groupedRows(rows) {
  if (!rows.some(row => row.volume)) return [{ key: '', label: '', volume: '', rows }];
  const groups = new Map();
  for (const row of rows) {
    const key = row.volume || '';
    if (!groups.has(key)) groups.set(key, { key, label: row.label || '', volume: row.volume || '', rows: [] });
    groups.get(key).rows.push(row);
  }
  return [...groups.values()];
}

export function DiskSection({ disk }) {
  const report = disk.report.value, plan = disk.plan.value;
  if (!report) return html`<section class="health-disk" id="health-disk" aria-label="Disk usage" hidden></section>`;
  const peak = Math.max(...(report.projects || []).map(project => project.bytes), 1);
  const warnings = volumeWarnings(report);
  const projectList = group => html`<ul class="health-disk-projects" aria-label="Disk used by project">${group.rows.map(row => html`<li data-project=${row.id} data-volume=${row.volume || null} title=${row.title}>
      <span class="health-disk-name">${row.name}</span><span class="health-disk-bar" style=${`--share:${row.share}%`}></span><span class="health-disk-size">${formatBytes(row.bytes)}</span></li>`)}</ul>`;
  const worktreeList = group => html`<ul class="health-disk-worktrees">${group.rows.map(tree => html`<li data-state=${tree.state} data-volume=${tree.volume || null} title=${`${tree.path}${tree.last_activity ? ` · last change ${formatDate(tree.last_activity)}` : ''}`}>
        <span>${tree.room || tree.room_id}</span><span class="health-disk-state" title=${tree.error || ''}>${tree.error || `${STATE_LABELS[tree.state] || tree.state}${tree.dirty_files ? ` (${tree.dirty_files} files)` : ''}`}</span><span class="health-disk-size">${formatBytes(tree.bytes)}</span>${tree.agent_id && html`<button type="button" class="btn health-worktree-remove" disabled=${tree.state === 'active'} title=${tree.state === 'active' ? 'An agent still works here: stop it first' : `Remove the worktree of ${tree.agent}`} onClick=${() => disk.removeAgentWorktree(tree)}>Remove</button>`}</li>`)}</ul>`;
  const last = report.last_cleanup ? `Last cleanup ${formatDateTime(report.last_cleanup.created_at)}: ${report.last_cleanup.reason}` : 'No cleanup has removed anything yet.';
  return html`<section class="health-disk" id="health-disk" aria-label="Disk usage">
    <div class="health-disk-head"><strong>Disk</strong><span class="health-disk-total">${formatBytes(report.total_bytes)}</span><button type="button" class="btn health-disk-clean" title="Show what would be removed from disk; nothing goes until you confirm" onClick=${() => disk.preview()}>Clean up old data</button></div>
    ${warnings.length ? warnings.map(warning => html`<p class="health-disk-warning health-disk-volume-warning">${warning}</p>`) : report.low_disk && html`<p class="health-disk-warning">${`Only ${formatBytes(report.free_bytes)} free on this disk.`}</p>`}
    ${(report.warnings || []).map(warning => html`<p class="health-disk-warning">${warning}</p>`)}
    ${report.volumes?.length ? html`<div class="health-disk-volumes" aria-label="Disk space on machines">
      <h4>Machine volumes</h4>
      ${report.thresholds && html`<p class="health-disk-thresholds">${`${thresholdLabel('Notice', report.thresholds.notice)}; ${thresholdLabel('refuse new work', report.thresholds.refusal)}.`}</p>`}
      <ul class="health-disk-machine-volumes">${report.volumes.map(volume => html`<li data-machine=${volume.machine_id} data-volume=${volume.volume} data-stale=${volume.stale ? 'true' : null}>
        <span>${volume.machine_name || volume.machine_id || 'This server'} · ${volumeName(volume)}</span><span class="health-disk-state">${volume.stale ? 'Stale reading, not used for refusals' : volume.refusing ? 'Refuses new work' : volume.notice ? 'Low space' : 'OK'}</span><span class="health-disk-size">${formatBytes(volume.free_bytes)} free of ${formatBytes(volume.total_bytes)}</span>${volume.notice_threshold && volume.refusal_threshold && html`<span class="health-disk-volume-thresholds">${`${thresholdLabel('Notice', volume.notice_threshold)}; ${thresholdLabel('refuse new work', volume.refusal_threshold)}.`}</span>`}</li>`)}</ul>
    </div>` : null}
    ${report.projects?.length ? groupedRows(projectRows(report, peak)).map(group => group.volume
      ? html`<div class="health-disk-volume-group" data-volume=${group.volume}><h5>${volumeName(group)}</h5>${projectList(group)}</div>`
      : projectList(group)) : null}
    <details class="health-disk-details"><summary>Breakdown</summary>
      <ul class="health-disk-kinds">${(report.categories || []).map(category => html`<li><span>${category.label}</span><span class="health-disk-size">${formatBytes(category.bytes)}</span></li>`)}</ul>
      ${report.machines?.length ? html`<h4>Agent logs on other machines</h4><ul class="health-disk-machines" aria-label="Agent logs on other machines">${report.machines.map(machine => html`<li data-machine=${machine.machine_id}><span>${machine.name || machine.machine_id}</span>
        <span class="health-disk-state">${machine.error || `${machine.agent_log_agents || 0} agent${machine.agent_log_agents === 1 ? '' : 's'}`}</span><span class="health-disk-size">${formatBytes(machine.agent_log_bytes)}</span></li>`)}</ul>` : null}
      ${report.worktrees?.length ? html`<h4>Worktrees</h4>${groupedRows(report.worktrees).map(group => group.volume
        ? html`<div class="health-disk-volume-group" data-volume=${group.volume}><h5>${volumeName(group)}</h5>${worktreeList(group)}</div>`
        : worktreeList(group))}` : null}
      ${report.orphans?.length ? html`<h4>Orphan worktrees</h4><ul class="health-disk-orphans" aria-label="Orphan worktrees">${report.orphans.map(orphan => html`<li data-project=${orphan.project_id} data-machine=${orphan.machine_id} title=${orphan.path}>
        <span>${orphan.name}</span><span class="health-disk-state" title=${orphan.error || ''}>${orphan.error || `${orphan.git_status}${orphan.dirty_files ? ` (${orphan.dirty_files} files)` : ''}${orphan.branch ? ` · ${orphan.branch}` : ''}`}</span><span class="health-disk-size">${formatBytes(orphan.bytes)}</span><button type="button" class="btn health-orphan-remove" title=${`Remove orphan worktree ${orphan.name}`} onClick=${() => disk.removeOrphan(orphan)}>Remove</button></li>`)}</ul>` : null}
      <p class="health-disk-foot">${`${formatBytes(report.free_bytes)} free of ${formatBytes(report.volume_bytes)}. ${last}`}</p>
      <${Schedule} disk=${disk} settings=${report.settings} /></details>
    <${Plan} disk=${disk} plan=${plan} /></section>`;
}
