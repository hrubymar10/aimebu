import { batch, signal } from '../../ui.js';
import { request } from '../../api.js';
import { confirmDialog } from '../../dialogs.js';
import { agentLabel } from '../../sender-identity.js';
import { outputFailure, outputStatus, reconcile } from './model.js';

const PROFILE_MAX_AGE_MS = 30000;
// The card does not hide a compaction result on its own clock. The server sends the milliseconds left in the window
// as compact.expires_in_ms, measured on the server clock, so a browser clock that differs from the server's cannot
// move the re-read; the store re-reads the room's agents once that long passes and renders what the server sends.
// A new state replaces this one timer, a refresh that still carries the result arms again from its new value, and a
// tiny remaining delay is floored so rapid re-reads cannot spin.
const COMPACT_REFRESH_MIN_DELAY_MS = 1000;

// The agents of the room on show, the people next to them and the open profile. Every read carries the generation of the room it was
// asked in; a room change, a reset or destroy() ends it, so an answer for a view that is gone draws nothing.
export class AgentsStore {
  constructor({ source, onError, onChange, onCards, onSync }) {
    this.source = source; this.onError = onError; this.onChange = onChange; this.onCards = onCards; this.onSync = onSync;
    this.agents = signal(new Map());
    this.humans = signal([]);
    this.loaded = signal(false);
    this.state = signal('loading');
    this.profileId = signal(null);
    this.profileData = signal(null);
    this.output = signal(null);
    this.now = signal(Date.now());
    this.roomInfo = signal({ kind: '', lifecycle: 'open' });
    this.available = signal(source.available !== false);
    // Whether the members panel is open as the phone's Agents tab: the panel's title follows it (a tab is not "Members").
    this.mobileOpen = signal(false);
    this.remoteEnabled = signal(true); // whether the server force-enables remote machines; the card warns about an agent on a disabled one
    this.room = null; this.cardsRoomID = null; this.generation = 0; this.profileLoadedAt = 0; this.outputToken = 0; this.listTicket = 0; this.humansTicket = 0; this.profileTicket = 0; this.remoteFor = '';
    // The last accepted roster of every room this session has shown, and the one destination read started before its room opened.
    this.cache = new Map(); this.prefetched = null;
    this.alive = true; this.compactRefreshTimer = 0;
    this.tick = setInterval(() => { this.now.value = Date.now(); }, 1000);
  }

  clear() {
    this.clearCompactRefresh();
    batch(() => { this.agents.value = new Map(); this.humans.value = []; this.loaded.value = false; this.state.value = 'loading'; this.profileId.value = null; this.profileData.value = null; this.output.value = null; });
    this.outputToken++;
  }

  roster() {
    return { roomID: this.room?.id || this.cardsRoomID || '', state: this.state.peek(), agents: [...this.agents.peek().values()] };
  }

  publish() { this.onChange?.(this.roster()); }

  clearCompactRefresh() {
    if (this.compactRefreshTimer) { clearTimeout(this.compactRefreshTimer); this.compactRefreshTimer = 0; }
  }

  // One timer for the earliest compaction result due to expire. Every fresh state clears the old timer first, so two
  // results (or a result followed by a pending or removed card) never stack timers.
  scheduleCompactRefresh() {
    this.clearCompactRefresh();
    if (!this.alive) return;
    let due = null;
    for (const agent of this.agents.peek().values()) {
      const compact = agent.compact;
      if (!compact || (compact.status !== 'done' && compact.status !== 'failed')) continue;
      const expires = compact.expires_in_ms;
      if (!Number.isFinite(expires)) continue;
      if (due === null || expires < due) due = expires;
    }
    if (due === null) return;
    this.compactRefreshTimer = setTimeout(() => {
      this.compactRefreshTimer = 0;
      if (this.alive) void this.refresh({ humans: false }).catch(() => {});
    }, Math.max(due, COMPACT_REFRESH_MIN_DELAY_MS));
  }

  // Room facts change before the chat and the agent list finish loading. A new room draws its last accepted cards at once, marked stale,
  // while a room this session has not shown starts loading; people, profiles and output never carry over.
  setRoomFacts(room) {
    const changed = this.cardsRoomID !== room.id;
    this.room = room;
    if (changed) {
      this.generation++; this.cardsRoomID = room.id; this.humansWanted = false;
      if (this.prefetched && this.prefetched.roomID !== room.id) this.prefetched = null;
      this.clearCompactRefresh();
      const cached = this.cache.get(room.id);
      batch(() => {
        this.agents.value = cached ? reconcile(new Map(), cached) : new Map(); this.humans.value = [];
        this.loaded.value = false; this.state.value = cached ? 'stale' : 'loading';
        this.profileId.value = null; this.profileData.value = null; this.output.value = null;
        this.available.value = this.source.available !== false;
      });
      this.outputToken++;
      this.onCards();
      this.publish();
    }
    const info = { kind: room.kind || '', lifecycle: room.lifecycle || 'open' }, held = this.roomInfo.peek();
    if (info.kind !== held.kind || info.lifecycle !== held.lifecycle) this.roomInfo.value = info;
    return changed;
  }

  // Whether the server disables remote machines (v2.0): read once per project from the machines list the machine pickers
  // use, so an agent card can warn when its machine is a disabled remote one. A failure lets the next room ask again.
  loadRemoteMachines(roomID) {
    const projectID = this.room?.project_id;
    if (!projectID || this.remoteFor === projectID) return;
    this.remoteFor = projectID;
    request(`/api/machines?project_id=${encodeURIComponent(projectID)}`).then(result => {
      // An answer for a room the user has left is dropped; keep the project unmarked, so the room it is answered in
      // (the next room of the same project) asks again instead of trusting the discarded read.
      if (this.alive && this.room?.id === roomID) this.remoteEnabled.value = result.remote_machines_enabled !== false;
      else if (this.remoteFor === projectID) this.remoteFor = '';
    }).catch(() => { if (this.remoteFor === projectID) this.remoteFor = ''; });
  }

  reset() {
    this.generation++; this.room = null; this.cardsRoomID = null; this.humansWanted = false; this.remoteFor = '';
    this.cache.clear(); this.prefetched = null;
    this.clear();
    this.available.value = this.source.available !== false;
  }

  // The source reset for an access loss: its epoch already makes late answers unusable, and the last accepted cards of any room
  // belong to the old access too.
  forgetCache() { this.cache.clear(); this.prefetched = null; }

  // The first list read of the room about to open starts with the room switch, beside the project list, so it does not wait for that round trip.
  prefetch(room) {
    if (!this.alive || !room?.id) return;
    const roomID = room.id, promise = this.source.list(roomID, { staged: true });
    promise.catch(() => {});
    this.prefetched = { roomID, epoch: this.source.epoch, promise, at: Date.now() };
  }

  takePrefetched(roomID) {
    const held = this.prefetched;
    if (!held || held.roomID !== roomID) return null;
    this.prefetched = null;
    return held.epoch === this.source.epoch && Date.now() - held.at < PROFILE_MAX_AGE_MS ? held.promise : null;
  }

  // A selection of this room failed or was superseded before its reads
  // settled: they can no longer draw or commit source records. A newer
  // destination is left untouched.
  abandonRoom(roomID) {
    if (!roomID) return;
    if (this.prefetched?.roomID === roomID) this.prefetched = null;
    if (this.cardsRoomID !== roomID) return;
    this.listTicket++; this.humansTicket++;
  }

  // `humans: false` leaves the members read out: an agent event says nothing about who is in the room (a person joining, leaving or coming online has
  // its own event, see refreshPresence), and the members list was most of the server's polling reads.
  // A read that a newer one supersedes (an agent event during a room's first load) hands its wish for the members to the newer one: `humansWanted`.
  async refresh({ humans = true } = {}) {
    if (!this.alive || !this.room) return false;
    if (humans) this.humansWanted = true;
    const generation = this.generation, roomID = this.room.id, ticket = ++this.listTicket;
    const sourceEpoch = this.source.epoch;
    if (this.state.peek() === 'unavailable') {
      this.state.value = this.cache.has(roomID) ? 'stale' : 'loading';
      this.publish();
    }
    let list = null, failed = false, staged = null;
    try {
      const result = await (this.takePrefetched(roomID) || this.source.list(roomID, { staged: true }));
      if (result && result.staged) staged = result; else list = result;
    } catch { failed = true; }
    // Two reads for the same room can finish in either order: only the newest may draw or commit source records.
    if (!this.alive || generation !== this.generation || this.room?.id !== roomID || ticket !== this.listTicket
      || (this.source.epoch !== undefined && this.source.epoch !== sourceEpoch)) return false;
    if (!failed && staged) {
      list = typeof this.source.acceptList === 'function' ? this.source.acceptList(staged) : null;
      if (list == null) return false;
    }
    if (failed || list == null || this.source.available === false) {
      batch(() => { this.loaded.value = false; this.state.value = 'unavailable'; this.available.value = this.source.available !== false; });
      this.onCards();
      this.onSync();
      this.publish();
      return false;
    }
    const next = reconcile(this.agents.peek(), list);
    this.cache.set(roomID, [...next.values()]);
    batch(() => {
      this.agents.value = next; this.loaded.value = true; this.state.value = 'ready';
      this.available.value = true;
    });
    this.scheduleCompactRefresh();
    this.onCards();
    this.onSync();
    this.loadRemoteMachines(roomID);
    const id = this.profileId.peek();
    if (id && !this.agents.peek().has(id)) this.closeProfile();
    else if (id && Date.now() - this.profileLoadedAt > PROFILE_MAX_AGE_MS) this.loadProfile(id);
    this.publish();
    if (this.humansWanted) { this.humansWanted = false; this.refreshHumans(roomID, generation); }
    return true;
  }

  // The people in the room come from the members list (the agents already come from the agent source).
  async refreshHumans(roomID, generation) {
    const ticket = ++this.humansTicket;
    let members;
    try { members = await request(`/api/rooms/${encodeURIComponent(roomID)}/members`); } catch { return; }
    if (!this.alive || generation !== this.generation || this.room?.id !== roomID || ticket !== this.humansTicket) return;
    this.humans.value = members?.humans || [];
  }

  // A person came online or went offline (a `human_presence_changed` event): the members of the room on show are read again, so their
  // cards switch without a reload. A room change or reset between the event and the read drops the answer, as refreshHumans always has.
  refreshPresence() {
    if (!this.alive || !this.room) return;
    void this.refreshHumans(this.room.id, this.generation);
  }

  toggleProfile(id) { if (this.profileId.peek() === id) this.closeProfile(); else this.openProfile(id); }

  openProfile(id) {
    if (!this.alive || !this.agents.peek().has(id)) return false;
    this.outputToken++; this.profileLoadedAt = 0;
    batch(() => { this.profileId.value = id; this.profileData.value = null; this.output.value = { agentID: id, open: false, loading: false, text: '', status: '', loaded: false }; });
    this.loadProfile(id);
    return true;
  }

  closeProfile() {
    const id = this.profileId.peek();
    if (!id) return null;
    this.outputToken++;
    batch(() => { this.profileId.value = null; this.profileData.value = null; this.output.value = null; });
    return id;
  }

  async loadProfile(id) {
    const roomID = this.room?.id, generation = this.generation;
    if (!roomID) return;
    // Opening, closing and every reload take a ticket, so an answer of an earlier one cannot fill a profile that was reopened since.
    const ticket = ++this.profileTicket;
    let profile = null;
    try { profile = await request(`/api/rooms/${encodeURIComponent(roomID)}/agents/${encodeURIComponent(id)}/profile`); } catch { profile = null; }
    if (!this.alive || this.profileId.peek() !== id || generation !== this.generation || this.room?.id !== roomID || ticket !== this.profileTicket) return;
    batch(() => { this.profileData.value = profile; });
    this.profileLoadedAt = Date.now();
  }

  patchOutput(token, patch) { if (token === this.outputToken && this.output.peek()) this.output.value = { ...this.output.peek(), ...patch }; }

  setOutputOpen(open) {
    const state = this.output.peek();
    if (!state) return;
    this.patchOutput(this.outputToken, { open });
    if (open && !state.loaded && !state.loading) this.loadOutput(state.agentID);
  }

  async loadOutput(agentID) {
    const state = this.output.peek(), roomID = this.room?.id, token = this.outputToken;
    if (!this.alive || !state || state.agentID !== agentID || !roomID) return;
    this.patchOutput(token, { loading: true });
    try {
      const view = await this.source.output(roomID, agentID, 200);
      this.patchOutput(token, { text: view.text || '', loaded: true, status: outputStatus(view) });
    } catch (error) {
      this.patchOutput(token, { text: '', loaded: error.code === 'no_output', status: outputFailure(error) });
    } finally { this.patchOutput(token, { loading: false }); }
  }

  // A call belongs to the room it was made in: its refusal, and the read after it, are dropped once the panel moved on. A stop the
  // server refused with agent_has_running_commands — its message names the open jobs — is confirmed and repeated with cancel_commands.
  async control(id, action, { cancelCommands } = {}) {
    const generation = this.generation;
    this.onError('');
    try {
      await this.source.control(id, action, { cancelCommands });
      if (this.alive && generation === this.generation) await this.refresh();
    } catch (error) {
      if (!this.alive || generation !== this.generation) return;
      // A stop the guard refused asks once more (a retry that is refused again — new jobs went off in between — asks again); any
      // other failure, and a decline, shows the error.
      if (error.code === 'agent_has_running_commands' &&
          await confirmDialog(error.message, { confirm: 'Stop and cancel', danger: true }))
        return this.control(id, action, { cancelCommands: true });
      this.onError(error.message);
    }
  }

  async clearContext(agent) {
    const generation = this.generation;
    const sure = await confirmDialog('The agent starts a fresh session; it keeps its role, rooms, handbook and memory, but loses the current conversation.', { title: `Clear ${agentLabel(agent) || agent.id}'s context?`, confirm: 'Clear context', danger: true });
    if (!sure || !this.alive || generation !== this.generation) return;
    this.onError('');
    try { await this.source.clearContext(agent.id); if (this.alive && generation === this.generation) await this.refresh(); }
    catch (error) { if (this.alive && generation === this.generation) this.onError(error.message); }
  }

  async compact(agent) {
    const generation = this.generation;
    this.onError('');
    try { await this.source.compact(agent.id); if (this.alive && generation === this.generation) await this.refresh(); }
    catch (error) { if (this.alive && generation === this.generation) this.onError(error.message); }
  }

  // Removing an agent is for good (its messages stay, it cannot be started again), so it asks first, naming the agent as the rest of the page does.
  async remove(agent) {
    const generation = this.generation;
    this.onError('');
    const sure = await confirmDialog(`Remove ${agentLabel(agent) || agent.id}? Its messages stay; it can't be started again.`, { title: 'Remove agent', confirm: 'Remove', danger: true });
    if (!sure || !this.alive || generation !== this.generation) return;
    try {
      await this.source.remove(agent.id);
      if (this.alive && generation === this.generation) await this.refresh();
    } catch (error) { if (this.alive && generation === this.generation) this.onError(error.message); }
  }

  destroy() { this.alive = false; this.generation++; this.outputToken++; this.profileTicket++; this.clearCompactRefresh(); clearInterval(this.tick); }
}
