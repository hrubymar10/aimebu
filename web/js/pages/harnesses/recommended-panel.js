import { html, useEffect, useState } from '../../ui.js';
import { request } from '../../api.js';

// The recommended-models list Auto-decide fills empty role pools from: one group per set of roles, each an ordered list of name
// patterns matched case-insensitively against the models the harness detection found. The instance owner or an admin edits a copy of
// the shipped list here; Reset to built-in drops the copy.
export function RecommendedPanel() {
  const [state, setState] = useState('loading');
  const [groups, setGroups] = useState([]);
  const [builtIn, setBuiltIn] = useState(true);
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);

  const load = async () => {
    setState('loading');
    try {
      const answer = await request('/api/recommended-models');
      setGroups(answer.groups || []); setBuiltIn(!!answer.built_in); setState('ready');
    } catch (problem) { setError(problem.message || 'Could not load the recommended models.'); setState('error'); }
  };
  useEffect(() => { void load(); }, []);

  const save = async next => {
    setBusy(true); setError('');
    try {
      const answer = await request('/api/recommended-models', { method: 'PUT', body: { groups: next } });
      setGroups(answer.groups || []); setBuiltIn(!!answer.built_in);
    } catch (problem) { setError(problem.message || 'Could not save the recommended models.'); }
    setBusy(false);
  };

  const setGroup = (index, patch) => setGroups(groups.map((group, at) => at === index ? { ...group, ...patch } : group));
  const roleText = group => group.roles.join(', ');
  const readRoles = text => text.split(',').map(role => role.trim()).filter(Boolean);

  return html`<section class="harness-recommended" aria-label="Recommended models">
    <h4>Recommended models</h4>
    <p class="settings-desc">What Auto-decide fills an empty role pool with: the first pattern that names one of the models the harness detection found, tried in order. <code>*</code> stands for every role no group above names.</p>
    ${state === 'loading' && html`<p class="settings-intro">Loading…</p>`}
    ${state === 'error' && html`<p class="error" role="alert">${error}</p>`}
    ${state === 'ready' && html`<div class="harness-recommended-list">
      ${groups.map((group, index) => html`<div class="harness-recommended-group" key=${index}>
        <label class="settings-label">Roles<input class="settings-input" aria-label="Roles of group ${index + 1}" value=${roleText(group)} onChange=${event => setGroup(index, { roles: readRoles(event.currentTarget.value) })} /></label>
        <label class="settings-label">Patterns, first match wins<input class="settings-input" aria-label="Patterns of group ${index + 1}" value=${group.patterns.join(', ')} onChange=${event => setGroup(index, { patterns: event.currentTarget.value.split(',').map(pattern => pattern.trim()).filter(Boolean) })} /></label>
        <button type="button" class="btn btn-icon btn-danger harness-recommended-remove" disabled=${busy} title="Remove this group" aria-label="Remove this group" onClick=${() => save(groups.filter((_, at) => at !== index))}><span class="icon-mask icon-mask-trash" aria-hidden="true"></span></button>
      </div>`)}
      <div class="harness-recommended-actions">
        <button type="button" class="btn" disabled=${busy} onClick=${() => save([...groups, { roles: ['worker'], patterns: ['sonnet'] }])}>Add a group</button>
        <button type="button" class="btn btn-primary" id="recommended-models-save" disabled=${busy} onClick=${() => save(groups)}>Save recommended models</button>
        ${!builtIn && html`<button type="button" class="btn" id="recommended-models-reset" disabled=${busy} onClick=${() => save([])}>Reset to built-in</button>`}
      </div>
      ${error && html`<p class="error" role="alert">${error}</p>`}
      ${builtIn && html`<p class="settings-desc">The shipped list stands; saving an edit replaces it.</p>`}
    </div>`}
  </section>`;
}
