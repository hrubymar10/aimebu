import { request, currentUser } from './api.js';
import { OutputShare } from './agent-output-share.js';

// What stands between an agent's id and a stream in the shared reader's key (an id has no space in it).
const STREAM_KEY = ' ';
import { uuid } from './uuid.js';
import { formatClock } from './time.js';

export class MockAgentSource {
  constructor(seed = false) { this.seed = seed; this.available = seed; this.agents = new Map(); this.listeners = new Set(); this.seeded = false; this.switchTimers = new Map(); }
  async list(roomID) {
    if (this.seed && !this.seeded) {
      this.seeded = true;
      this.agents.set('agt_mock_worker', { id: 'agt_mock_worker', room_id: roomID, name: 'Ada', slug: 'ada', role: 'worker', role_key: 'worker', tool: 'codex', model: 'fake-model', desired: 'active', observed: 'in_turn', activity: 'tool inspect', activity_at: new Date(Date.now() - 12000).toISOString(), recovery_block: false, health_flags: [{ code: 'stuck' }],
        latest_usage: { tokens_in: 5000, tokens_out: 1200, context_used: 150000, context_window: 200000, compaction_threshold: 160000, compaction_threshold_source: 'compaction_threshold', cost_so_far: 0.35 } });
      this.agents.set('agt_mock_reviewer', { id: 'agt_mock_reviewer', room_id: roomID, name: 'Bert', slug: 'bert', role: 'reviewer', role_key: 'reviewer', tool: 'fake', model: 'fake-model', desired: 'active', observed: 'idle', activity: 'Waiting', recovery_block: true, recovery_state: 'people', recovery_inbox_id: 'mock_approval', health_flags: [{ code: 'recovery_waiting' }, ...(new URLSearchParams(location.search).has('mock_held') ? [{ code: 'held_answer', inbox_id: 'mock_held' }] : [])], last_exit_evidence: 'Process exited with code 17.\nCheckout is not mounted.' });
    }
    return [...this.agents.values()].filter(agent => agent.room_id === roomID).map(agent => ({ ...agent }));
  }
  async output() { throw Object.assign(new Error('no output has been captured for this agent'), { status: 404, code: 'no_output' }); }
  readOutput(roomID, agentID, lines, options = {}) { return this.output(roomID, agentID, lines, options.stream); }
  async catalog() { return { tools: [
    { tool: 'fake', variant: 'test', label: 'Fake', cli_version: 'fixture-1', models: [{ id: 'test', label: 'Test' }, { id: 'fake-reviewer', label: 'Fake reviewer' }], available: true },
    { tool: 'claude', variant: 'native', label: 'Claude Code', cli_version: '', models: [{ id: 'haiku', label: 'Haiku' }], available: false, unavailable_reason: 'not offered by a connected machine' },
    { tool: 'codex', variant: 'native', label: 'Codex', cli_version: 'mock-1', models: [{ id: 'gpt-6-luna', label: 'GPT-6 Luna' }], available: true },
  ] }; }
  async roles() { return [{ id: 'role_worker', role_key: 'worker', label: 'Worker' }, { id: 'role_reviewer', role_key: 'reviewer', label: 'Reviewer' }, { id: 'role_leader', role_key: 'leader', label: 'Leader', cap_is_lead: true }]; }
  // The mock projects keep today's behaviour: every role may be spawned into the home room.
  async homeLeadOnly() { return false; }
  async reviewerAgentsEnabled() { return true; }
  async teamFlow() { return null; }
  // The mock's pool of names, like the server's: the next free one, in a fixed order so a test can tell two asks apart.
  takenNames() { return new Set([...this.agents.values()].flatMap(agent => [agent.slug, agent.name].filter(Boolean).map(name => name.toLowerCase()))); }
  async suggestName(roomID, exclude = '') {
    const taken = this.takenNames(); if (exclude) taken.add(exclude.toLowerCase());
    const free = ['nova-one', 'mira', 'orbit', 'quill', 'tango', 'ember'].filter(name => !taken.has(name));
    this.nameAsks = (this.nameAsks || 0) + 1;
    return free.length ? free[(this.nameAsks - 1) % free.length] : `agent${taken.size + 1}`;
  }
  async spawn(roomID, params) {
    if (!this.available) throw new Error('Agent controls are not available yet');
    if (params.name && this.takenNames().has(params.name)) {
      throw Object.assign(new Error('this project already has an agent, person or role with that name'), { status: 409, code: 'name_in_use' });
    }
    const id = `agt_mock_${uuid()}`;
    const agent = { id, room_id: roomID, name: params.name || `Agent ${this.agents.size + 1}`, ...(params.name ? { slug: params.name } : {}), role: params.role, tool: params.tool, model: params.model, desired: 'active', observed: 'idle', activity: 'Waiting', recovery_block: false };
    this.agents.set(id, agent); this.notify(); return { ...agent };
  }
  async switch(id, params) {
    const agent = this.agents.get(id); if (!agent) throw new Error('Agent not found');
    agent.switch = { state: agent.observed === 'in_turn' ? 'draining' : 'starting', handoff_status: agent.observed === 'in_turn' ? 'waiting' : 'ready', ...params };
    agent.desired_rev = (agent.desired_rev || 0) + 1;
    this.notify();
    this.switchTimers.set(id, setTimeout(() => {
      this.switchTimers.delete(id);
      Object.assign(agent, { tool: params.tool, variant: params.variant, model: params.model, generation: (agent.generation || 0) + 1, observed: 'idle' });
      agent.latest_usage = agent.latest_usage?.cost_so_far == null ? undefined : { cost_so_far: agent.latest_usage.cost_so_far };
      delete agent.switch;
      this.notify();
    }, 1000));
    return { ...agent };
  }
  async switchPreview(id, params) { return { room_id: params.room_id, handoff_status: 'available', history_window: 40, handbook_included: this.agents.get(id)?.role_key === 'leader', can_cancel: true, can_retry: true, can_continue: true, target: params }; }
  async switchProgress(id) { const agent = this.agents.get(id); return { switch: agent?.switch || null, desired_rev: agent?.desired_rev || 0 }; }
  async switchAction(id, action) { const agent = this.agents.get(id); if (!agent) throw new Error('Agent not found'); if (action === 'cancel') { clearTimeout(this.switchTimers.get(id)); this.switchTimers.delete(id); delete agent.switch; } else if (action === 'force-handoff') { if (agent.switch) { agent.switch.force_handoff = true; agent.switch.can_force_handoff = false; } } else if (agent.switch) agent.switch.handoff_status = action === 'retry-handoff' ? 'pending' : 'automatic'; this.notify(); return { ...agent }; }
  async remove(id) {
    if (!this.agents.has(id)) throw new Error('Agent not found');
    this.agents.delete(id); this.notify();
  }
  async clearContext(id) { const agent = this.agents.get(id); if (!agent) throw new Error('Agent not found'); agent.generation = (agent.generation || 0) + 1; agent.desired_rev = (agent.desired_rev || 0) + 1; this.notify(); return { ...agent }; }
  async compact(id) { const agent = this.agents.get(id); if (!agent) throw new Error('Agent not found'); agent.compact = { status: 'pending' }; this.notify(); return { ...agent }; }
  async control(id, action) {
    if (!this.available) throw new Error('Agent controls are not available yet');
    const agent = this.agents.get(id); if (!agent) throw new Error('Agent not found');
    if (action === 'stop') { agent.desired = 'stopped'; agent.observed = agent.observed === 'in_turn' ? 'interrupting' : 'stopped'; agent.activity = agent.observed === 'interrupting' ? 'Waiting for current work to stop' : 'Stopped'; }
    else if (action === 'pause') { agent.desired = 'not_accepting'; }
    else if (action === 'reactivate') { agent.desired = 'active'; if (agent.observed === 'stopped' || agent.observed === 'interrupting') agent.observed = 'idle'; agent.activity = 'Waiting'; }
    this.notify(); return { ...agent };
  }
  onEvent(event) {
    const agent = this.agents.get(event.agent_id); if (!agent) return;
    if (event.kind === 'agent_activity') { let payload = {}; try { payload = JSON.parse(event.payload_json); } catch {} agent.activity = payload.summary || agent.activity; if (payload.observed) agent.observed = payload.observed; this.notify(); }
  }
  subscribe(listener) { this.listeners.add(listener); return () => this.listeners.delete(listener); }
  notify() { for (const listener of this.listeners) listener(); }
}

export class HttpAgentSource {
  constructor() {
    this.epoch = 0; this.defaultAvailable = true; this.available = this.defaultAvailable;
    this.agents = new Map(); this.activity = new Map(); this.turns = new Map(); this.listeners = new Set();
    let channel = null; try { channel = typeof BroadcastChannel === 'function' ? new BroadcastChannel('aimebu-agent-output') : null; } catch { channel = null; }
    this.outputShare = new OutputShare({ fetch: (roomID, key, lines) => { const [agentID, stream] = String(key).split(STREAM_KEY); return this.output(roomID, agentID, lines, stream || 'stderr'); }, channel, user: () => currentUser || '' });
  }
  // turn_started_at is when the turn running now was first acknowledged, known only for a turn that started while this page was open.
  normalize(agent) { const activity = this.activity.get(agent.id), turn = this.turns.get(agent.id); return { ...agent, name: agent.slug, role: agent.role_key, activity: activity?.summary || '', activity_at: activity?.at || agent.last_activity_at || '', turn_started_at: turn?.at || '' }; }
  catalog(machineID) { return request('/api/spawn-catalog' + (machineID ? `?machine_id=${encodeURIComponent(machineID)}` : '')); }
  roles() { return request('/api/roles'); }
  teamFlow(projectID) { return request(`/api/projects/${encodeURIComponent(projectID)}/team-flow`); }
  // Whether the project's home room takes only lead roles (Home room: lead only, on unless the project turned it off).
  async homeLeadOnly(projectID) { return (await request(`/api/projects/${encodeURIComponent(projectID)}/settings`)).home_lead_only !== false; }
  async reviewerAgentsEnabled(projectID) { return (await request(`/api/projects/${encodeURIComponent(projectID)}/settings`)).reviewer_agents_enabled !== false; }
  // The end of what an agent's harness wrote to stderr, for a project's owner or an admin (the server refuses anyone else).
  // `stream` is 'stderr' (the default, and what the request says when it names none) or 'conversation': the agent's conversation log.
  async output(roomID, agentID, lines = 200, stream = 'stderr') {
    return request(`/api/rooms/${encodeURIComponent(roomID)}/agents/${encodeURIComponent(agentID)}/output?lines=${encodeURIComponent(lines)}${stream === 'conversation' ? '&stream=conversation' : ''}`);
  }
  // The same read, shared with a read already out in this tab or another (agent-output-share.js); `fresh` lets a follow read take an answer that recent.
  // The two streams of an agent are shared apart: the reader's key is the agent for stderr (as a tab of an older build names it) and the agent
  // with the stream for a conversation, so an answer for one never stands in for the other.
  readOutput(roomID, agentID, lines, { stream = 'stderr', ...options } = {}) {
    return this.outputShare.read(roomID, stream === 'conversation' ? `${agentID}${STREAM_KEY}conversation` : agentID, lines, options);
  }
  // Sign-out (or the session ending): every shared read and answer of the person who was signed in goes.
  resetOutput() { this.outputShare.reset(); }
  reset() {
    this.epoch += 1;
    this.agents.clear(); this.activity.clear(); this.turns.clear();
    this.available = this.defaultAvailable;
    this.outputShare.reset();
  }
  async list(roomID, { staged = false } = {}) {
    const epoch = this.epoch;
    try {
      const cards = await request(`/api/rooms/${roomID}/agents`);
      if (epoch !== this.epoch) return staged ? null : [];
      if (staged) return { staged: true, epoch, cards, available: true };
      return this.acceptList({ staged: true, epoch, cards, available: true });
    } catch (error) {
      if (epoch !== this.epoch) return staged ? null : [];
      if (error.status === 404) {
        if (staged) return { staged: true, epoch, cards: [], available: false };
        this.available = false; return [];
      }
      throw error;
    }
  }
  // The store decides whether a staged list still belongs to the room on
  // show before source records, availability and revisions are updated. An
  // older room read can finish after a control response, so keep the newer
  // revision and never let Stop/Reactivate visually run backward.
  acceptList(staged) {
    if (!staged?.staged || staged.epoch !== this.epoch) return null;
    if (!staged.available) { this.available = false; return []; }
    this.available = true;
    const current = staged.cards.map(card => {
      const prior = this.agents.get(card.id);
      const older = prior && ((card.generation ?? 0) < (prior.generation ?? 0)
        || (card.desired_rev ?? 0) < (prior.desired_rev ?? 0));
      const accepted = older ? { ...prior, room_id: card.room_id } : card;
      this.agents.set(card.id, accepted);
      return accepted;
    });
    return current.map(card => this.normalize(card));
  }
  // The Claude Code sessions of the project's folder on a machine, or one session by id wherever it worked.
  claudeSessions(projectID, { machineID = '', launcherID = '', sessionID = '' } = {}) {
    const query = new URLSearchParams();
    if (machineID) query.set('machine_id', machineID);
    if (launcherID) query.set('launcher_id', launcherID);
    if (sessionID) query.set('session_id', sessionID);
    const text = query.toString();
    return request(`/api/projects/${encodeURIComponent(projectID)}/claude-sessions${text ? `?${text}` : ''}`);
  }
  // A free name for the next agent of the room's project (nothing is reserved; the spawn decides if it is still free).
  async suggestName(roomID, exclude = '') { return (await request(`/api/rooms/${roomID}/agent-name${exclude ? `?exclude=${encodeURIComponent(exclude)}` : ''}`)).name; }
  async spawn(roomID, params) {
    const epoch = this.epoch;
    const card = await request(`/api/rooms/${roomID}/agents`, {
      method: 'POST', headers: { 'Idempotency-Key': uuid() },
      body: { role_key: params.role, tool: params.tool, variant: params.variant, model: params.model, ...(params.effort ? { effort: params.effort } : {}), ...(params.name ? { name: params.name } : {}), ...(params.launcher_id ? { launcher_id: params.launcher_id } : {}), ...(params.provider ? { provider: params.provider } : {}), ...(params.machine_id ? { machine_id: params.machine_id } : {}), ...(params.resume_legacy ? { resume_legacy: params.resume_legacy, ...(params.resume_mode ? { resume_mode: params.resume_mode } : {}), confirm_v1_idle: !!params.confirm_v1_idle } : {}), ...(params.resume_session ? { resume_session: params.resume_session, ...(params.resume_mode ? { resume_mode: params.resume_mode } : {}), confirm_session_closed: !!params.confirm_session_closed, ...(params.new_room ? { new_room: true } : {}) } : {}),
        ...(params.work_on_copy ? { work_on_copy: true } : {}),
        // The dialog's worktree choice reaches the server; it used to be dropped here, so the checkbox did nothing.
        ...(params.worktree ? { worktree: true, ...(params.base_ref ? { base_ref: params.base_ref } : {}) } : {}) },
    });
    if (epoch !== this.epoch) return null;
    this.agents.set(card.id, card); await this.changed(); return this.normalize(card);
  }
  async switch(id, params) {
    const current = this.agents.get(id);
    if (!current) throw new Error('Agent not found');
    const epoch = this.epoch;
    const card = await request(`/api/agents/${id}/switch`, {
      method: 'POST', headers: { 'Idempotency-Key': uuid() },
      body: { room_id: params.room_id, tool: params.tool, variant: params.variant, ...(params.launcher_id ? { launcher_id: params.launcher_id } : {}), model: params.model, effort: params.effort || '', ...(params.session_plan ? { session_plan: params.session_plan } : {}), machine_id: params.machine_id, rev: current.desired_rev },
    });
    if (epoch !== this.epoch) return null;
    this.agents.set(card.id, card); await this.changed(); return this.normalize(card);
  }
  async switchPreview(id, params) {
    const current = this.agents.get(id);
    if (!current) throw new Error('Agent not found');
    return request(`/api/agents/${encodeURIComponent(id)}/switch/preview`, { method: 'POST', body: { ...params, session_plan: params.session_plan || '', rev: current.desired_rev } });
  }
  async switchProgress(id) {
    const epoch = this.epoch;
    const progress = await request(`/api/agents/${encodeURIComponent(id)}/switch`);
    if (epoch !== this.epoch) return null;
    const current = this.agents.get(id);
    if (current && progress.desired_rev >= current.desired_rev && JSON.stringify(current.switch || null) !== JSON.stringify(progress.switch || null)) {
      this.agents.set(id, { ...current, switch: progress.switch, desired_rev: progress.desired_rev });
      await this.changed();
    }
    return progress;
  }
  async switchAction(id, action) {
    const current = this.agents.get(id);
    if (!current) throw new Error('Agent not found');
    const epoch = this.epoch;
    const card = await request(`/api/agents/${encodeURIComponent(id)}/switch/${action}`, { method: 'POST', headers: { 'Idempotency-Key': uuid() }, body: { rev: current.desired_rev } });
    if (epoch !== this.epoch) return null;
    this.agents.set(card.id, card); await this.changed(); return this.normalize(card);
  }
  // The server answers for the whole removal (the agent leaves its rooms, its worktree goes); the room's list is read again afterwards.
  async remove(id) {
    const epoch = this.epoch;
    await request(`/api/agents/${id}`, { method: 'DELETE', body: {} });
    if (epoch !== this.epoch) return;
    this.agents.delete(id); await this.changed();
  }
  async clearContext(id) {
    const current = this.agents.get(id);
    if (!current) throw new Error('Agent not found');
    const epoch = this.epoch;
    const card = await request(`/api/agents/${encodeURIComponent(id)}/clear-context`, { method: 'POST', body: { rev: current.desired_rev } });
    if (epoch !== this.epoch) return null;
    this.agents.set(id, card); await this.changed(); return this.normalize(card);
  }
  async compact(id) {
    const current = this.agents.get(id);
    if (!current) throw new Error('Agent not found');
    const epoch = this.epoch;
    const card = await request(`/api/agents/${encodeURIComponent(id)}/compact`, { method: 'POST', body: { rev: current.desired_rev } });
    if (epoch !== this.epoch) return null;
    this.agents.set(id, card); await this.changed(); return this.normalize(card);
  }
  async control(id, action, { cancelCommands } = {}) {
    const current = this.agents.get(id);
    if (!current) throw new Error('Agent not found');
    const epoch = this.epoch;
    const desired = { stop: 'stopped', pause: 'not_accepting', reactivate: 'active', 'start-fresh': 'active' }[action];
    const card = await request(`/api/agents/${id}/control`, { method: 'POST', body: { desired, rev: current.desired_rev, ...(action === 'start-fresh' ? { start_fresh: true } : {}), cancel_commands: cancelCommands } });
    if (epoch !== this.epoch) return null;
    this.agents.set(id, card); await this.changed(); return this.normalize(card);
  }
  async onEvent(event, epoch = this.epoch) {
    if (epoch !== this.epoch) return;
    if (event.agent_id) {
      let payload = {}; try { payload = JSON.parse(event.payload_json); } catch {}
      const labels = { turn_recorded: 'Queued', turn_dispatch_requested: 'Starting', answer_committed: 'Replied', answer_held: 'Reply held', turn_process_exit: 'Finished', turn_finished: 'Finished', turn_lost: 'Needs recovery', turn_never_started: 'Never started', command_started: 'Started a command', command_finished: 'Finished a command' };
      const label = labels[event.kind] || (event.kind.startsWith('turn_ack_') ? 'Working' : '');
      const previous = this.activity.get(event.agent_id);
      if (event.kind.startsWith('turn_ack_') && event.turn_id && this.turns.get(event.agent_id)?.turnID !== event.turn_id) this.turns.set(event.agent_id, { turnID: event.turn_id, at: event.created_at });
      else if (['turn_finished', 'turn_process_exit', 'turn_lost', 'turn_never_started'].includes(event.kind) && this.turns.get(event.agent_id)?.turnID === event.turn_id) this.turns.delete(event.agent_id);
      if (payload.summary) this.activity.set(event.agent_id, { summary: payload.summary, turnID: event.turn_id, kind: event.kind, at: event.created_at });
      else if (label && !((event.kind === 'turn_process_exit' || event.kind === 'turn_finished') && previous?.turnID === event.turn_id && previous.kind === 'answer_committed')) {
        const when = formatClock(event.created_at);
        this.activity.set(event.agent_id, { summary: `${label} ${when}`, turnID: event.turn_id, kind: event.kind, at: event.created_at });
      }
      if (event.kind.startsWith('agent_') || event.kind.startsWith('turn_') || event.kind.startsWith('answer_') || event.kind.startsWith('supervisor_') || event.kind.startsWith('provider_') || event.kind.startsWith('command_') || event.kind === 'activity' || event.kind === 'warm_process_ended') await this.changed(event);
    }
  }
  subscribe(listener) { this.listeners.add(listener); return () => this.listeners.delete(listener); }
  // `event` is the stream event that changed an agent (the listeners decide whether it concerns what they show); none for a change made here.
  changed(event) { return Promise.all([...this.listeners].map(listener => listener(event))); }
}

export function createAgentSource() { return new URLSearchParams(location.search).has('mock_agents') ? new MockAgentSource(true) : new HttpAgentSource(); }
