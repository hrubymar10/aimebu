import { html, useState } from '../../ui.js';

// The project's live agents limit (1 to 100), a chunk of its own: it is saved through the project settings when the field changes, not on each key.
export function LiveAgents({ store }) {
  const state = store.maxLiveAgents.value, [shown, redraw] = useState(0); // a new key draws the field again from the saved value
  const save = async value => {
    const id = store.projectID.peek(), generation = store.generation, previous = store.maxLiveAgents.peek(), agents = Number(value);
    if (!Number.isInteger(agents) || agents < 1 || agents > 100) { store.error.value = 'Max live agents must be 1 to 100.'; redraw(count => count + 1); return; }
    store.maxLiveAgents.value = { value: agents, disabled: true };
    try {
      const settings = await store.source.update(id, { max_live_agents: agents });
      if (store.alive && generation === store.generation) store.maxLiveAgents.value = { value: settings.max_live_agents, disabled: false };
    } catch (failure) {
      if (store.alive && generation === store.generation) { store.maxLiveAgents.value = previous; redraw(count => count + 1); store.error.value = failure.message; }
    }
  };
  return html`<div class="settings-row"><div class="settings-row-info"><label class="settings-label" for="project-max-live-agents">Up to N agents</label><span class="settings-desc" id="project-max-live-agents-desc">Maximum number of live agents allowed in the project (1 to 100).</span></div>
    <div class="settings-control"><input key=${shown} class="settings-text-input" id="project-max-live-agents" type="number" min="1" max="100" aria-describedby="project-max-live-agents-desc" value=${state.value} disabled=${state.disabled || !['owner', 'operator'].includes(store.project.value?.role)} onChange=${event => save(event.currentTarget.value)} /></div></div>`;
}

// Workers per dispatcher: the live non-core agents one dispatcher's track may hold, 0 for unlimited (0 to 100), saved when the field changes.
export function DispatcherQuota({ store }) {
  const state = store.dispatcherWorkerQuota.value, [shown, redraw] = useState(0);
  const save = async value => {
    const id = store.projectID.peek(), generation = store.generation, previous = store.dispatcherWorkerQuota.peek(), quota = Number(value);
    if (!Number.isInteger(quota) || quota < 0 || quota > 100) { store.error.value = 'Workers per dispatcher must be 0 to 100.'; redraw(count => count + 1); return; }
    store.dispatcherWorkerQuota.value = { value: quota, disabled: true };
    try {
      const settings = await store.source.update(id, { dispatcher_worker_quota: quota });
      if (store.alive && generation === store.generation) store.dispatcherWorkerQuota.value = { value: settings.dispatcher_worker_quota, disabled: false };
    } catch (failure) {
      if (store.alive && generation === store.generation) { store.dispatcherWorkerQuota.value = previous; redraw(count => count + 1); store.error.value = failure.message; }
    }
  };
  return html`<div class="settings-row"><div class="settings-row-info"><label class="settings-label" for="project-dispatcher-worker-quota">Workers per dispatcher</label><span class="settings-desc" id="project-dispatcher-worker-quota-desc">Maximum live workers and reviewers on one dispatcher's track (0 to 100; 0 means unlimited).</span></div>
    <div class="settings-control"><input key=${shown} class="settings-text-input" id="project-dispatcher-worker-quota" type="number" min="0" max="100" aria-describedby="project-dispatcher-worker-quota-desc" value=${state.value} disabled=${state.disabled || !['owner', 'operator'].includes(store.project.value?.role)} onChange=${event => save(event.currentTarget.value)} /></div></div>`;
}
