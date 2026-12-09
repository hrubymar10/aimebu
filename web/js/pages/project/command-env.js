import { html, useState, batch } from '../../ui.js';
import { IconButton } from '../../components/icon-button.js';

// The project's "Environment passed to commands" setting: the variable names an agent's run_command job is additionally given from the
// supervisor's own environment, comma separated. The server refuses a name that is not a plain identifier, a duplicate, or one that says it
// holds a secret, and the text on screen stays for the person to fix. Only the project's owner and operators can change it; an agent cannot.
async function save(store, text) {
  const id = store.projectID.peek(), generation = store.generation, previous = store.commandEnv.peek();
  batch(() => { store.error.value = ''; store.commandEnv.value = { ...previous, disabled: true }; });
  try {
    const settings = await store.source.update(id, { command_env_names: text });
    if (store.alive && generation === store.generation) store.commandEnv.value = { saved: settings.command_env_names ?? text, disabled: false };
  } catch (failure) {
    if (store.alive && generation === store.generation) batch(() => { store.commandEnv.value = { ...previous, disabled: false }; store.error.value = failure.message; });
  }
}

function Field({ store, saved, canEdit, busy }) {
  const [draft, setDraft] = useState(saved);
  return html`<div class="settings-row settings-row-stack"><div class="settings-row-info"><label class="settings-label" for="project-command-env">Environment passed to commands</label><span class="settings-desc" id="project-command-env-desc">Variable names, comma separated, that a native command an agent starts also receives from the supervisor's own environment, on top of the basic list and the machine-wide pass variable. Plain names only, no duplicates, and a name that says it holds a secret is refused.</span></div>
    <textarea class="settings-text-input settings-textarea" id="project-command-env" rows="2" spellcheck="false" aria-describedby="project-command-env-desc" value=${draft} disabled=${!canEdit || busy} onInput=${event => setDraft(event.currentTarget.value)}></textarea>
    <div class="settings-control"><${IconButton} id="project-command-env-save" name="check" label="Save environment names" disabled=${!canEdit || busy || draft === saved} onClick=${() => save(store, draft)} /></div></div>`;
}

export function CommandEnv({ store }) {
  const state = store.commandEnv.value, canEdit = ['owner', 'operator'].includes(store.project.value?.role);
  return html`<div id="project-command-env-section" class="settings-subsection"><h3>Environment passed to commands</h3><div class="settings-group" role="group" aria-label="Environment passed to commands">
    <${Field} key=${`${store.projectID.value}:${store.revision.value}:${state.saved}`} store=${store} saved=${state.saved} canEdit=${canEdit} busy=${state.disabled} /></div></div>`;
}
