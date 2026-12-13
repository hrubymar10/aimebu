import { html, useState, batch } from '../../ui.js';
import { IconButton } from '../../components/icon-button.js';

// The project's "Reclaimable build dirs" setting: directory names whose ignored contents the close sweep deletes with a closed room's
// worktree. Any other ignored file keeps the worktree, so a person's scratch files are not lost. The server validates the names and the
// text on screen stays for the person to fix. Only the project's owner and operators can change it; an agent cannot.
async function save(store, text) {
  const id = store.projectID.peek(), generation = store.generation, previous = store.reclaimableBuildDirs.peek();
  batch(() => { store.error.value = ''; store.reclaimableBuildDirs.value = { ...previous, disabled: true }; });
  try {
    const settings = await store.source.update(id, { reclaimable_build_dirs: text });
    if (store.alive && generation === store.generation) store.reclaimableBuildDirs.value = { saved: settings.reclaimable_build_dirs ?? text, disabled: false };
  } catch (failure) {
    if (store.alive && generation === store.generation) batch(() => { store.reclaimableBuildDirs.value = { ...previous, disabled: false }; store.error.value = failure.message; });
  }
}

function Field({ store, saved, canEdit, busy }) {
  const [draft, setDraft] = useState(saved);
  return html`<div class="settings-row settings-row-stack"><div class="settings-row-info"><label class="settings-label" for="project-reclaimable-build-dirs">Reclaimable build dirs</label><span class="settings-desc" id="project-reclaimable-build-dirs-desc">Directory names, comma separated. When a task room closes, ignored build output in a folder with one of these names is deleted with the room's worktree; any other ignored file keeps the worktree, so scratch files are not lost. A nested <code>node_modules</code> counts.</span></div>
    <textarea class="settings-text-input settings-textarea" id="project-reclaimable-build-dirs" rows="2" spellcheck="false" aria-describedby="project-reclaimable-build-dirs-desc" value=${draft} disabled=${!canEdit || busy} onInput=${event => setDraft(event.currentTarget.value)}></textarea>
    <div class="settings-control"><${IconButton} id="project-reclaimable-build-dirs-save" name="check" label="Save reclaimable build dirs" disabled=${!canEdit || busy || draft === saved} onClick=${() => save(store, draft)} /></div></div>`;
}

export function ReclaimableBuildDirs({ store }) {
  const state = store.reclaimableBuildDirs.value, canEdit = ['owner', 'operator'].includes(store.project.value?.role);
  return html`<div id="project-reclaimable-build-dirs-section" class="settings-subsection"><h3>Reclaimable build dirs</h3><div class="settings-group" role="group" aria-label="Reclaimable build dirs">
    <${Field} key=${`${store.projectID.value}:${store.revision.value}:${state.saved}`} store=${store} saved=${state.saved} canEdit=${canEdit} busy=${state.disabled} /></div></div>`;
}
