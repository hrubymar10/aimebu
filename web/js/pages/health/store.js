import { batch, signal } from '../../ui.js';
import { request, currentUser, rights } from '../../api.js';
import { heldTools } from '../../limit-guard-format.js';

// The limit guard is read on its own slow rhythm, not on every rebuild of the agent list: usage moves without any agent event.
// It is the owner's: once the server says this person is not the owner, it is not asked again for that sign-in.
export class HealthStore {
  constructor({ sidebar, agents, limitGuard, binaryState }) {
    this.sidebar = sidebar;
    this.agents = agents;
    this.limitGuard = limitGuard;
    this.rows = signal(null);
    this.supervisorRestartPending = signal(false);
    this.supervisorUpgradeRequired = signal(false);
    this.httpsOff = signal('');
    // What the server's own update check concluded (the state the update banner shows): a binary warning counts here too, so the popover and
    // the badge never say "all fine" while the banner is up. The signal is the app's, written by the banner's adapter.
    this.binaryState = binaryState || signal('');
    this.clearError = signal('');
    this.guard = signal(null);
    this.guardUser = null;
    this.guardGone = false;
    this.ticket = 0;
    this.limitTicket = 0;
    this.alive = true;
  }

  badge() { return (this.rows.value?.length || 0) + heldTools(this.guard.value) + (this.supervisorRestartPending.value || this.supervisorUpgradeRequired.value ? 1 : 0) + (this.binaryState.value ? 1 : 0); }

  async refresh() {
    if (!this.alive) return;
    const ticket = ++this.ticket;
    let rows, restartPending = false, upgradeRequired = false, httpsOff = '';
    try {
      if (new URLSearchParams(location.search).has('mock_agents')) {
        rows = [...this.agents.cards.values()].map(card => ({ id: card.id, name: card.name, room_ids: [card.room_id], flags: card.health_flags || [] }));
      } else { const result = await request('/api/health'); rows = result.agents || []; restartPending = !!result.supervisor_restart_pending; upgradeRequired = !!result.supervisor_upgrade_required; httpsOff = result.https_off || ''; }
    } catch { return; }
    if (!this.alive || ticket !== this.ticket || document.querySelector('#app-view').hidden) return;
    const affected = rows.filter(row => row.flags?.length);
    // The first rebuild of a sign-in reads the limit guard once; later ones draw what the timer last read.
    if (this.guardUser !== currentUser) { this.guard.value = null; this.guardGone = false; this.guardUser = currentUser; this.limitTicket++; await this.refreshLimits(); if (!this.alive || ticket !== this.ticket) return; }
    this.sidebar.setHealth(affected);
    this.rows.value = affected;
    this.supervisorRestartPending.value = restartPending;
    this.supervisorUpgradeRequired.value = upgradeRequired;
    this.httpsOff.value = httpsOff;
  }

  async clearBlock(agentID) {
    if (!this.alive) return;
    this.clearError.value = '';
    try { await request(`/api/agents/${encodeURIComponent(agentID)}/recovery/clear`, { method: 'POST' }); }
    catch (failure) {
      if (!this.alive) return;
      this.clearError.value = failure?.message || 'Could not clear the recovery block.';
      return;
    }
    if (!this.alive) return;
    await this.refresh();
    this.agents?.refresh?.();
  }

  async refreshLimits() {
    if (!this.alive || this.guardGone || document.querySelector('#app-view').hidden) return;
    const ticket = ++this.limitTicket;
    if (!rights.owner) { batch(() => { this.guard.value = null; this.guardGone = true; }); } // no request that can only answer 403
    else {
      let guard = null, gone = false;
      try { guard = await this.limitGuard.load(); }
      catch (failure) { gone = failure.status === 403 || failure.status === 404; } // not the owner, or not served: do not ask again
      if (!this.alive || ticket !== this.limitTicket) return;
      if (gone) this.guardGone = true;
      this.guard.value = guard;
    }
  }

  destroy() { this.alive = false; this.ticket++; this.limitTicket++; }
}
