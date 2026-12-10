import { batch, signal } from '../../ui.js';
import { request } from '../../api.js';
import { loadSpawnOptions } from '../../spawn-options.js';

// The empty-pool popup: the roles whose effective pool is empty while their project requires them, listed per project. A person who
// may edit pools (the instance owner, an admin, or the project's owner or operator) gets a picker per role and Auto-decide; anyone
// else gets a notice pointing at the people who can fix it. It opens from the login-time check and from the server's
// pool_gap_detected event (a room started using a role with an empty pool).
export class PoolGapsStore {
  constructor({ mayEdit = () => false, blocked = () => false } = {}) {
    this.mayEdit = mayEdit;
    this.blocked = blocked;
    this.open = signal(false);
    this.projects = signal([]);
    this.options = {};
    this.drafts = {};
    this.report = signal({});
    this.busy = signal(false);
    this.error = signal('');
    this.ticket = 0;
  }

  // Asks the server and opens the popup when any project of the person has an empty required pool.
  async check() {
    const ticket = ++this.ticket;
    let answer;
    try { answer = await request('/api/pool-gaps'); } catch { return; }
    if (ticket !== this.ticket) return;
    const projects = Array.isArray(answer) ? answer : [];
    batch(() => {
      this.projects.value = projects;
      this.report.value = {};
      this.error.value = '';
      // The first-run onboarding covers the viewport; its own steps ask for the pools, so the popup waits.
      this.open.value = projects.length > 0 && !this.blocked();
    });
    if (!projects.length) return;
    await Promise.all(projects.map(async project => {
      try { this.options[project.project_id] = await loadSpawnOptions(project.project_id); } catch { this.options[project.project_id] = []; }
      if (ticket === this.ticket) this.projects.value = [...this.projects.peek()];
    }));
  }

  mayEditProject(projectID) { return this.mayEdit(projectID); }

  // The picker's draft for one role: the pool entries the person is assembling, saved as a project override.
  draft(projectID, roleKey) {
    return this.drafts[`${projectID}:${roleKey}`] || { items: [], mode: 'in_turn' };
  }

  setDraft(projectID, roleKey, next) {
    this.drafts[`${projectID}:${roleKey}`] = next;
    this.projects.value = [...this.projects.peek()];
  }

  // Saves one role's draft as the project's override pool.
  async saveDraft(projectID, roleKey) {
    const draft = this.draft(projectID, roleKey);
    if (!draft.items.length) return;
    this.busy.value = true; this.error.value = '';
    try {
      await request(`/api/projects/${encodeURIComponent(projectID)}/role-spawn-defaults/${encodeURIComponent(roleKey)}`,
        { method: 'PUT', body: { inherit: false, default_agents: draft.items.map(item => ({ launcher_id: item.launcher_id, model: item.model, ...(item.effort ? { effort: item.effort } : {}) })), pick_mode: draft.mode } });
      this.dropDraft(projectID, roleKey);
      await this.check();
    } catch (problem) {
      this.error.value = problem.message || 'Could not save the pool.';
    }
    this.busy.value = false;
  }

  dropDraft(projectID, roleKey) {
    const key = `${projectID}:${roleKey}`;
    if (this.drafts[key]) { delete this.drafts[key]; this.projects.value = [...this.projects.peek()]; }
  }

  // Auto-decide: the server fills the empty pools from the recommended-models list and answers what it picked.
  async decide(projectID) {
    this.busy.value = true; this.error.value = '';
    try {
      const answer = await request('/api/pool-gaps/auto-decide', { method: 'POST', body: { project_id: projectID } });
      if (Array.isArray(answer.gaps)) {
        batch(() => {
          this.projects.value = this.projects.peek().map(project => project.project_id === projectID ? { ...project, gaps: answer.gaps } : project);
          if (!answer.gaps.length) this.dropDraftAll(projectID);
        });
      }
      await this.check();
      // The report lands after the check: check() clears the reports, and a decide that could not fill everything leaves the project's card
      // up with its remaining gaps — the report is what says why.
      batch(() => { this.report.value = { ...this.report.peek(), [projectID]: answer.report || [] }; });
      this.open.value = this.projects.peek().length > 0;
    } catch (problem) {
      this.error.value = problem.message || 'Auto-decide failed.';
    }
    this.busy.value = false;
  }

  dropDraftAll(projectID) {
    for (const key of Object.keys(this.drafts)) if (key.startsWith(`${projectID}:`)) delete this.drafts[key];
    this.projects.value = [...this.projects.peek()];
  }

  close() { batch(() => { this.open.value = false; this.error.value = ''; }); }

  // Closes the popup while something that covers the viewport (the first-run onboarding) is up; the next check or event reopens it.
  yield() { if (this.open.value && this.blocked()) this.open.value = false; }
}
