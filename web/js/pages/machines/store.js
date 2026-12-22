import { batch, signal } from '../../ui.js';
import { request, rights } from '../../api.js';
import { confirmDialog } from '../../dialogs.js';
import { approveWarning, writeOffWarning } from './model.js';
import { DAYS } from './quiet-hours.js';
import { formatDateTime } from '../../time.js';

const COPIED_MS = 2000;

export class MachinesStore {
  constructor() {
    this.machines = signal(undefined);
    this.instances = signal({});
    this.owner = signal(false);
    this.remoteEnabled = signal(undefined); // unknown until the machines list answers
    this.addHidden = signal(false);
    this.addDisabled = signal(null);
    this.error = signal('');
    this.note = signal('');
    this.pairOpen = signal(false);
    this.name = signal('');
    this.pairing = signal(null);
    this.pairError = signal('');
    this.pairBusy = signal(false);
    this.copied = signal(false);
    this.scopeMachine = signal('');
    this.scopeProjects = signal([]);
    this.scopeAll = signal(true);
    this.scopeSelected = signal([]);
    this.scopeDisabled = signal(false);
    this.scopeBusy = signal(false);
    this.quietMachine = signal(null);
    this.quietSchedules = signal([]);
    this.quietZone = signal('');
    this.quietBusy = signal(false);
    this.quietError = signal('');
    this.now = signal(new Date());
    this.diskSettings = signal(null);
    this.diskOverrides = signal([]);
    this.diskDrafts = signal({});
    this.diskEditMachine = signal('');
    this.diskVolumeInfo = signal({});
    this.diskBusy = signal(false);
    this.diskError = signal('');
    this.diskSaveErrors = signal({});
    this.diskLoaded = false;
    this.clock = setInterval(() => { if (this.alive) this.now.value = new Date(); }, 60000);
    this.alive = true;
    this.generation = 0;
    this.copiedTimer = 0;
  }

  async load() {
    if (!this.alive) return;
    const generation = ++this.generation;
    this.machines.value = null;
    try {
      const result = await request('/api/machines');
      if (!this.alive || generation !== this.generation) return;
      batch(() => {
        this.error.value = ''; this.owner.value = rights.owner;
        // Remote machines are disabled in v2.0 unless the server force-enables them: no pairing is offered, and an
        // already-paired remote machine keeps its card with a "disabled in v2.0" warning instead.
        this.remoteEnabled.value = result.remote_machines_enabled !== false;
        this.addDisabled.value = !rights.owner;
        this.addHidden.value = !this.remoteEnabled.value;
        this.machines.value = result.machines || [];
      });
      await this.loadInstances(result.machines || [], generation);
      // The thresholds belong to the owner and the admins, so nobody else asks the server for them.
      if (!this.diskLoaded && (rights.owner || rights.admin)) await this.loadDiskSettings(generation);
    } catch (failure) {
      if (!this.alive || generation !== this.generation) return;
      // The mode stays unknown after a failed read, so the page neither shows the experimental banner nor offers
      // pairing until the list answers; the 403 (no machines for this person) hides pairing as before.
      batch(() => { this.error.value = failure.status === 403 ? 'Machines are for the owner and the admins.' : failure.message; this.addHidden.value = failure.status === 403 ? true : undefined; });
    }
  }

  // The disk thresholds: the global defaults are fixed built-ins, so the only thing to load is the
  // override list that prefills every machine's rows. The owner and the admins read them once per page
  // life; the disk report rides along afterwards, best effort, and contributes the free/total figures a
  // row shows beside its volume.
  async loadDiskSettings(generation) {
    if (!this.alive || generation !== this.generation) return;
    try {
      const settings = await request('/api/disk/settings');
      if (!this.alive || generation !== this.generation) return;
      this.diskLoaded = true;
      this.applyDiskSettings(settings);
    } catch (failure) {
      if (this.alive && generation === this.generation && failure.status !== 403) this.diskError.value = failure.message;
      return;
    }
    try {
      const report = await request('/api/disk');
      if (!this.alive || generation !== this.generation) return;
      const sizes = {};
      for (const volume of report?.volumes || []) sizes[`${volume.machine_id}\u0000${volume.volume}`] = volume;
      this.diskVolumeInfo.value = sizes;
    } catch { /* the rows render without the free/total figures */ }
  }

  applyDiskSettings(settings) {
    this.diskSettings.value = settings;
    this.diskOverrides.value = settings.overrides || [];
    this.diskDrafts.value = {};
  }

  // A save answers with the stored overrides; the drafts that now agree with
  // what is stored are dropped and the ones still pending elsewhere survive.
  applySavedOverrides(settings) {
    this.diskSettings.value = settings;
    this.diskOverrides.value = settings.overrides || [];
    const next = {};
    for (const [key, draft] of Object.entries(this.diskDrafts.value)) {
      const at = key.indexOf('\u0000');
      const saved = this.savedDiskOverride(key.slice(0, at), key.slice(at + 1));
      if (!saved && this.diskRowIsDefault(draft)) continue;
      if (saved && saved.notice.unit === draft.noticeUnit && saved.notice.value === Number(draft.noticeValue) &&
        saved.refusal.unit === draft.refusalUnit && saved.refusal.value === Number(draft.refusalValue)) continue;
      next[key] = draft;
    }
    this.diskDrafts.value = next;
  }

  diskDefaults() {
    const settings = this.diskSettings.value;
    if (!settings) return null;
    return { noticeUnit: settings.notice.unit, noticeValue: String(settings.notice.value), refusalUnit: settings.refusal.unit, refusalValue: String(settings.refusal.value) };
  }

  diskOverrideKey(machineID, volume) { return `${machineID}\u0000${volume}`; }

  savedDiskOverride(machineID, volume) {
    return this.diskOverrides.value.find(item => item.machine_id === machineID && item.volume === volume) || null;
  }

  diskOverrideDraft(machine, volume) {
    const key = this.diskOverrideKey(machine.id, volume);
    if (this.diskDrafts.value[key]) return this.diskDrafts.value[key];
    const saved = this.savedDiskOverride(machine.id, volume);
    if (saved) return { noticeUnit: saved.notice.unit, noticeValue: String(saved.notice.value), refusalUnit: saved.refusal.unit, refusalValue: String(saved.refusal.value) };
    return this.diskDefaults();
  }

  setDiskDraft(machine, volume, patch) {
    const key = this.diskOverrideKey(machine.id, volume);
    this.diskDrafts.value = { ...this.diskDrafts.value, [key]: { ...this.diskOverrideDraft(machine, volume), ...patch } };
  }

  setDiskOverrideUnit(machine, volume, which, unit) {
    // A number means something else in the other unit, so switching clears the value.
    if (which === 'notice') this.setDiskDraft(machine, volume, { noticeUnit: unit, noticeValue: '' });
    else this.setDiskDraft(machine, volume, { refusalUnit: unit, refusalValue: '' });
  }

  setDiskOverrideValue(machine, volume, which, value) {
    if (which === 'notice') this.setDiskDraft(machine, volume, { noticeValue: value });
    else this.setDiskDraft(machine, volume, { refusalValue: value });
  }

  // Reset and delete both put the row back on the built-in defaults; a row on
  // the defaults is left out of the save, so a stored override is gone after it.
  resetDiskOverride(machine, volume) {
    this.setDiskDraft(machine, volume, this.diskDefaults());
  }

  deleteDiskOverride(machine, volume) {
    this.resetDiskOverride(machine, volume);
  }

  diskRowIsDefault(draft) {
    const defaults = this.diskDefaults();
    if (!defaults) return false;
    return draft.noticeUnit === defaults.noticeUnit && Number(draft.noticeValue) === Number(defaults.noticeValue) &&
      draft.refusalUnit === defaults.refusalUnit && Number(draft.refusalValue) === Number(defaults.refusalValue);
  }

  diskOverrideIsDefault(item) {
    const settings = this.diskSettings.value;
    if (!settings) return false;
    return item.notice.unit === settings.notice.unit && item.notice.value === settings.notice.value &&
      item.refusal.unit === settings.refusal.unit && item.refusal.value === settings.refusal.value;
  }

  diskRowError(draft) {
    for (const [unit, value] of [[draft.noticeUnit, draft.noticeValue], [draft.refusalUnit, draft.refusalValue]]) {
      const number = Number(value);
      const bad = unit === 'percent_used' ? !Number.isInteger(number) || number < 1 || number > 99 : !Number.isFinite(number) || number <= 0;
      if (bad) return 'Enter a used percentage from 1 to 99 or free space in GiB above zero.';
    }
    if (draft.noticeUnit === draft.refusalUnit) {
      const notice = Number(draft.noticeValue);
      const refusal = Number(draft.refusalValue);
      const stricter = draft.noticeUnit === 'percent_used' ? refusal > notice : refusal < notice;
      if (!stricter) return 'With the same unit the refusal must be stricter than the notice: a higher used percentage or less free GiB.';
    }
    return '';
  }

  diskOverrideRows(machine) {
    const rows = (machine.disk_volumes || []).map(volume => ({ volume: volume.volume, label: volume.label || volume.volume, reporting: true }));
    for (const item of this.diskOverrides.value) {
      if (item.machine_id !== machine.id || rows.some(row => row.volume === item.volume)) continue;
      rows.push({ volume: item.volume, label: item.volume, reporting: false });
    }
    return rows;
  }

  // The override list a save sends: every stored row, minus the rows that sit
  // on the built-in defaults (there is nothing to store for them), with each
  // edited row of the machines in scope replaced by its draft.
  diskOverridesPayload(onlyMachineID = null) {
    const rows = new Map();
    for (const item of this.diskOverrides.value) {
      if (this.diskOverrideIsDefault(item)) continue;
      rows.set(this.diskOverrideKey(item.machine_id, item.volume), { machine_id: item.machine_id, volume: item.volume, notice: item.notice, refusal: item.refusal });
    }
    for (const machine of this.machines.value || []) {
      if (onlyMachineID && machine.id !== onlyMachineID) continue;
      for (const row of this.diskOverrideRows(machine)) {
        const key = this.diskOverrideKey(machine.id, row.volume);
        const draft = this.diskDrafts.value[key];
        if (!draft) continue;
        if (this.diskRowIsDefault(draft)) { rows.delete(key); continue; }
        rows.set(key, {
          machine_id: machine.id, volume: row.volume,
          notice: { unit: draft.noticeUnit, value: Number(draft.noticeValue) },
          refusal: { unit: draft.refusalUnit, value: Number(draft.refusalValue) },
        });
      }
    }
    return [...rows.values()].sort((a, b) => a.machine_id.localeCompare(b.machine_id) || a.volume.localeCompare(b.volume));
  }

  machineDiskDirty(machine) {
    if (!this.diskSettings.value) return false;
    const saved = this.diskOverrides.value.filter(item => item.machine_id === machine.id);
    const payload = this.diskOverridesPayload(machine.id).filter(item => item.machine_id === machine.id);
    if (payload.length !== saved.length) return true;
    return payload.some((item, index) => {
      const old = saved[index];
      return !old || old.volume !== item.volume || old.notice.unit !== item.notice.unit || old.notice.value !== item.notice.value ||
        old.refusal.unit !== item.refusal.unit || old.refusal.value !== item.refusal.value;
    });
  }

  async saveMachineDisk(machine) {
    if (!this.alive || this.diskBusy.value) return;
    for (const row of this.diskOverrideRows(machine)) {
      const draft = this.diskDrafts.value[this.diskOverrideKey(machine.id, row.volume)];
      if (draft && this.diskRowError(draft)) return; // the row shows its own inline error
    }
    this.diskBusy.value = true;
    this.diskSaveErrors.value = { ...this.diskSaveErrors.value, [machine.id]: '' };
    try {
      const result = await request('/api/disk/settings', { method: 'PUT', body: { overrides: this.diskOverridesPayload(machine.id) } });
      if (!this.alive) return;
      this.applySavedOverrides(result);
      this.note.value = 'Disk thresholds saved.';
    } catch (failure) {
      if (this.alive) this.diskSaveErrors.value = { ...this.diskSaveErrors.value, [machine.id]: failure.message };
    } finally { if (this.alive) this.diskBusy.value = false;
    }
  }

  async openScope(machine) {
    if (this.scopeMachine.value === machine.id) { this.scopeMachine.value = ''; return; }
    this.scopeMachine.value = machine.id;
    this.scopeAll.value = machine.scope_mode !== 'listed';
    this.scopeSelected.value = machine.allowed_project_ids || [];
    this.scopeDisabled.value = !!machine.disabled;
    this.error.value = '';
    try {
      const users = await request('/api/users');
      if (this.alive && this.scopeMachine.value === machine.id) this.scopeProjects.value = users.projects || [];
    } catch (failure) { if (this.alive) this.error.value = failure.message; }
  }

  openQuiet(machine) {
    this.quietMachine.value = machine;
    this.quietSchedules.value = (machine.quiet_hours?.schedules || []).map(row => ({ ...row, days: [...(row.days || [])] }));
    this.quietZone.value = machine.quiet_hours?.time_zone || Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC';
    this.quietError.value = '';
  }

  closeQuiet() { this.quietMachine.value = null; }

  addQuiet() { this.quietSchedules.value = [...this.quietSchedules.value, { days: [...DAYS], window: '22:00-09:00', cores: 2 }]; }
  removeQuiet(index) { this.quietSchedules.value = this.quietSchedules.value.filter((_, at) => at !== index); }
  updateQuiet(index, changes) { this.quietSchedules.value = this.quietSchedules.value.map((row, at) => at === index ? { ...row, ...changes } : row); }
  updateQuietTime(index, part, value) {
    const row = this.quietSchedules.value[index];
    const window = row.window.split('-');
    window[part] = value;
    this.updateQuiet(index, { window: window.join('-') });
  }
  toggleQuietDay(index, day, checked) {
    const row = this.quietSchedules.value[index];
    this.updateQuiet(index, { days: checked ? [...row.days, day] : row.days.filter(item => item !== day) });
  }

  async saveQuiet() {
    const machine = this.quietMachine.value;
    if (!machine) return;
    this.quietBusy.value = true;
    this.quietError.value = '';
    try {
      await request(`/api/machines/${encodeURIComponent(machine.id)}/quiet-hours`, { method: 'PUT', body: { schedules: this.quietSchedules.value, time_zone: this.quietZone.value } });
      if (this.alive) { this.closeQuiet(); await this.load(); this.note.value = 'Quiet hours saved.'; }
    } catch (failure) { if (this.alive) this.quietError.value = failure.message; }
    finally { if (this.alive) this.quietBusy.value = false; }
  }

  toggleProject(id, checked) {
    const selected = new Set(this.scopeSelected.value);
    if (checked) selected.add(id); else selected.delete(id);
    this.scopeSelected.value = [...selected];
  }

  async saveScope(machine) {
    this.scopeBusy.value = true;
    this.error.value = '';
    try {
      await request(`/api/machines/${encodeURIComponent(machine.id)}/scope`, { method: 'PUT', body: { scope_mode: this.scopeAll.value ? 'all' : 'listed', allowed_project_ids: this.scopeAll.value ? [] : this.scopeSelected.value, disabled: machine.is_host && this.scopeDisabled.value } });
      if (this.alive) { this.scopeMachine.value = ''; await this.load(); this.note.value = 'Machine settings saved.'; }
    } catch (failure) { if (this.alive) this.error.value = failure.message; }
    finally { if (this.alive) this.scopeBusy.value = false; }
  }

  // A machine's supervisor instances sit next to its card; a machine that cannot answer simply shows none. A revoked machine keeps
  // its list: its instances may still own open work, and a write-off is the one action nobody will ever preempt by reconnecting.
  async loadInstances(machines, generation) {
    const approved = machines.filter(machine => machine.approved);
    const results = await Promise.all(approved.map(machine => request(`/api/machines/${encodeURIComponent(machine.id)}/instances`).then(result => [machine.id, result.instances || []], () => [machine.id, []])));
    if (this.alive && generation === this.generation) this.instances.value = Object.fromEntries(results);
  }

  async writeOff(machine, instance) {
    if (!this.alive) return;
    if (!await confirmDialog(writeOffWarning(machine, instance), { title: 'Mark instance as gone', confirm: 'Mark as gone', danger: true })) return;
    if (!this.alive) return;
    batch(() => { this.error.value = ''; this.note.value = ''; });
    try {
      const result = await request(`/api/machines/${encodeURIComponent(machine.id)}/instances/${encodeURIComponent(instance.journal_id)}/gone`, { method: 'POST' });
      if (!this.alive) return;
      this.note.value = result.already_gone ? 'That instance was already gone.' : `Instance marked as gone: ${result.turns_lost} turn${result.turns_lost === 1 ? '' : 's'} lost, ${result.commands_ended} command${result.commands_ended === 1 ? '' : 's'} ended.`;
      await this.load();
    } catch (failure) { if (this.alive) this.error.value = failure.message; }
  }

  async change(machine, action) {
    if (!this.alive) return;
    if (action === 'approve' && !await confirmDialog(approveWarning(machine), { title: 'Approve machine', confirm: 'Approve' })) return;
    if (action === 'revoke' && !await confirmDialog(`Revoke ${machine.name}? Its supervisor will disconnect and cannot reconnect with this key.`, { title: 'Revoke machine', confirm: 'Revoke', danger: true })) return;
    if (!this.alive) return;
    this.error.value = '';
    try { await request(`/api/machines/${encodeURIComponent(machine.id)}/${action}`, { method: 'POST' }); await this.load(); }
    catch (failure) { if (this.alive) this.error.value = failure.message; }
  }

  async stopAgents(machine) {
    if (!this.alive) return;
    if (!await confirmDialog(`Stop every agent on ${machine.name}? Their current work will be stopped. Each agent can be started again from its card.`, { title: 'Stop all agents on this machine', confirm: 'Stop agents', danger: true })) return;
    if (!this.alive) return;
    batch(() => { this.error.value = ''; this.note.value = ''; });
    try {
      const result = await request(`/api/machines/${encodeURIComponent(machine.id)}/agents/stop`, { method: 'POST' });
      if (!this.alive) return;
      const parts = [`Stopped ${result.stopped.length} agent${result.stopped.length === 1 ? '' : 's'}`];
      if (result.already_stopped) parts.push(`${result.already_stopped} already stopped`);
      if (result.forbidden) parts.push(`${result.forbidden} left running (not yours to stop)`);
      if (result.failed?.length) parts.push(`${result.failed.length} could not be stopped: ${result.failed.map(item => item.error).join('; ')}`);
      this.note.value = `${parts.join(', ')}.`;
    } catch (failure) { if (this.alive) this.error.value = failure.message; }
  }

  async restartSupervisor(machine) {
    if (!this.alive) return;
    if (!await confirmDialog('Restart the local supervisor now? Running turns will be interrupted and continued once.', { title: 'Restart supervisor', confirm: 'Restart now', danger: true })) return;
    if (!this.alive) return;
    this.error.value = '';
    try { await request(`/api/machines/${encodeURIComponent(machine.id)}/supervisor/restart`, { method: 'POST' }); await this.load(); }
    catch (failure) { if (this.alive) this.error.value = failure.message; }
  }

  openPairing() {
    clearTimeout(this.copiedTimer);
    batch(() => { this.name.value = ''; this.pairing.value = null; this.pairError.value = ''; this.copied.value = false; this.pairOpen.value = true; });
  }

  closePairing() { this.pairOpen.value = false; }

  async createPairing() {
    if (!this.alive) return;
    this.pairError.value = '';
    this.pairBusy.value = true;
    try {
      const result = await request('/api/machine-pairings', { method: 'POST', body: { name: this.name.value.trim() } });
      if (!this.alive) return;
      this.pairing.value = { command: result.command, warning: result.warning || '', expires: `Expires ${formatDateTime(result.expires_at)}. The token can be used once.` };
      await this.load();
    } catch (failure) { if (this.alive) this.pairError.value = failure.message; }
    finally { if (this.alive) this.pairBusy.value = false; }
  }

  // One timer for the button: every outcome clears it first, so a copy that settles after another can neither restore the label early
  // nor leave "Copied" next to "Copy failed".
  async copyCommand() {
    if (!this.alive) return;
    this.pairError.value = '';
    try {
      await navigator.clipboard.writeText(this.pairing.value.command);
      if (!this.alive) return;
      clearTimeout(this.copiedTimer);
      batch(() => { this.pairError.value = ''; this.copied.value = true; });
      this.copiedTimer = setTimeout(() => { this.copied.value = false; }, COPIED_MS);
    } catch {
      if (!this.alive) return;
      clearTimeout(this.copiedTimer);
      batch(() => { this.copied.value = false; this.pairError.value = 'Copy failed. Select the command and copy it manually.'; });
    }
  }

  destroy() { this.alive = false; this.generation++; clearTimeout(this.copiedTimer); clearInterval(this.clock); }
}
