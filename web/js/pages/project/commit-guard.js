import { html, useState, batch } from '../../ui.js';
import { IconButton } from '../../components/icon-button.js';

// The project's own commit-guard patterns, a chunk of its own: one regular expression per line, `#` comments allowed. The server refuses a line that
// does not compile and names its number, and the text on screen stays for the person to fix. Only the project's owner and operators can change it.
async function save(store, text) {
  const id = store.projectID.peek(), generation = store.generation, previous = store.commitGuard.peek();
  batch(() => { store.error.value = ''; store.commitGuard.value = { ...previous, disabled: true }; });
  try {
    const settings = await store.source.update(id, { commit_guard_patterns: text });
    if (store.alive && generation === store.generation) store.commitGuard.value = { saved: settings.commit_guard_patterns ?? text, disabled: false };
  } catch (failure) {
    if (store.alive && generation === store.generation) batch(() => { store.commitGuard.value = { ...previous, disabled: false }; store.error.value = failure.message; });
  }
}

function Field({ store, saved, canEdit, busy }) {
  const [draft, setDraft] = useState(saved);
  return html`<div class="settings-row settings-row-stack"><div class="settings-row-info"><label class="settings-label" for="project-commit-guard">Commit guard</label><span class="settings-desc" id="project-commit-guard-desc">Patterns an agent's commit may not contain, in its message or in the lines it adds: one regular expression per line, case-insensitive, # starts a comment. Checked on top of the server-wide list.</span></div>
    <textarea class="settings-text-input settings-textarea" id="project-commit-guard" rows="5" spellcheck="false" aria-describedby="project-commit-guard-desc" value=${draft} disabled=${!canEdit || busy} onInput=${event => setDraft(event.currentTarget.value)}></textarea>
    <div class="settings-control"><${IconButton} id="project-commit-guard-save" name="check" label="Save commit guard patterns" disabled=${!canEdit || busy || draft === saved} onClick=${() => save(store, draft)} /></div></div>`;
}

export function CommitGuard({ store }) {
  const state = store.commitGuard.value, canEdit = ['owner', 'operator'].includes(store.project.value?.role);
  return html`<div id="project-commit-guard-section" class="settings-subsection"><h3>Commit guard</h3><div class="settings-group" role="group" aria-label="Commit guard">
    <${Field} key=${`${store.projectID.value}:${store.revision.value}:${state.saved}`} store=${store} saved=${state.saved} canEdit=${canEdit} busy=${state.disabled} /></div></div>`;
}
