import { html, useEffect } from '../../ui.js';
import { SpawnDefaults } from '../../components/spawn-defaults.js';

// The empty-pool popup. Each project with gaps gets a card: a notice for a viewer, or (for someone who may edit pools) a picker per
// empty role with a save button and the Auto-decide action, which the spec marks as the recommended choice.
export function PoolGapsPage({ store }) {
  const projects = store.projects.value, open = store.open.value;
  useEffect(() => {
    if (!open) return;
    const onKey = event => { if (event.key === 'Escape') store.close(); };
    document.addEventListener('keydown', onKey);
    return () => document.removeEventListener('keydown', onKey);
  }, [open]);
  if (!open) return null;
  return html`<div class="pool-gaps-overlay" role="dialog" aria-modal="true" aria-labelledby="pool-gaps-title">
    <div class="pool-gaps-card dialog-card dialog-card-primary">
      <h2 id="pool-gaps-title">Roles with no models</h2>
      <p class="settings-intro">A spawn needs its role's pool, and these pools are empty. There is no default model to fall back on: pick the models yourself, or let Auto-decide choose from the recommended list.</p>
      ${projects.map(project => html`<${ProjectCard} key=${project.project_id} store=${store} project=${project} />`)}
      ${store.error.value && html`<p class="error" role="alert" id="pool-gaps-error">${store.error.value}</p>`}
      <div class="pool-gaps-actions"><button type="button" class="btn" onClick=${() => store.close()}>Later</button></div>
    </div>
  </div>`;
}

function ProjectCard({ store, project }) {
  const mayEdit = store.mayEditProject(project.project_id);
  const report = store.report.value[project.project_id];
  const gaps = project.gaps || [];
  return html`<section class="pool-gaps-project" data-project-id=${project.project_id}>
    <h3>${project.project_name}</h3>
    ${!mayEdit && html`<p class="settings-desc" data-role="viewer-notice">The roles ${gaps.map(gap => gap.role_label).join(', ')} have no models, so agents of them cannot start. Ask a person with the rights to edit pools to set them under Settings → Agents → Harnesses & models, or the project's Settings → Agents → Default agents per role.</p>`}
    ${mayEdit && gaps.map(gap => html`<${GapRow} key=${gap.role_key} store=${store} project=${project} gap=${gap} />`)}
    ${mayEdit && gaps.length > 0 && html`<button type="button" class="btn btn-primary" id="pool-gaps-auto-decide" disabled=${store.busy.value} onClick=${() => void store.decide(project.project_id)}>Auto-decide (recommended)</button>`}
    ${mayEdit && !gaps.length && report && report.length > 0 && html`<ul class="pool-gaps-report">${report.map(line => html`<li key=${line}>${line}</li>`)}</ul>`}
  </section>`;
}

function GapRow({ store, project, gap }) {
  const draft = store.draft(project.project_id, gap.role_key);
  const options = store.options[project.project_id] || [];
  return html`<div class="pool-gaps-role" data-role-key=${gap.role_key}>
    <div class="pool-gaps-role-head"><strong>${gap.role_label}</strong>${gap.override && html`<span class="settings-desc">project override is empty</span>`}</div>
    <${SpawnDefaults} items=${draft.items} mode=${draft.mode} options=${options} onChange=${next => store.setDraft(project.project_id, gap.role_key, next)} />
    <button type="button" class="btn" disabled=${store.busy.value || !draft.items.length} onClick=${() => void store.saveDraft(project.project_id, gap.role_key)}>Save ${gap.role_label} pool</button>
  </div>`;
}
