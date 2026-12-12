import { request } from './api.js';
import { levelsOf } from './effort.js';
import { modelChoiceForMachine } from './model-choice.js';

// The harness and model choices a default agent can name, across the machines of the project (or all of them).
// Remote machines are left out while the server disables them (v2.0), so a saved default never names one.
export async function loadSpawnOptions(projectID = '') {
  const query = projectID ? `?project_id=${encodeURIComponent(projectID)}` : '';
  const answer = await request(`/api/machines${query}`);
  const enabled = answer.remote_machines_enabled !== false;
  const machines = (answer.machines || []).filter(machine => enabled || machine.is_host);
  const rows = await Promise.all(machines.map(async machine => {
    try {
      const catalog = await request(`/api/spawn-catalog?machine_id=${encodeURIComponent(machine.id)}`);
      return (catalog.tools || []).flatMap(tool => (tool.models || []).filter(model => tool.launcher_id && model.id).map(model => ({
        launcher_id: tool.launcher_id, model: model.id, effort_levels: levelsOf(model),
        label: `${tool.label} · ${modelChoiceForMachine(model.id, model.label, tool.tool || tool.label, model.note, machine.name, machines.length).text}`,
        title: modelChoiceForMachine(model.id, model.label, tool.tool || tool.label, model.note, machine.name, machines.length).title,
        // The caption the default-agent picker groups this harness's models under (pool-choices.js); two machines' launchers are told apart.
        group: `${tool.label}${machines.length > 1 ? ` — ${machine.name}` : ''}`,
      })));
    } catch { return []; }
  }));
  return rows.flat();
}
