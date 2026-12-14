import { html, useState, batch } from '../../ui.js';
import { IconButton } from '../../components/icon-button.js';

// The project's own guards, one settings section: commit-guard patterns (one regular expression per line) and command-guard patterns (one anchored
// glob per line over the whole bash command), `#` comments allowed in both. The server refuses a line it cannot parse and names its number, and the
// text on screen stays for the person to fix. Only the project's owner and operators can change them; an agent cannot. The two fields are written out
// separately with their literal ids: the room registry's structural test asserts every settings anchor names an id the source draws
// (scripts/test-room-registry.cjs), which an id derived from a shared template hides.
async function save(store, signal, field, text) {
  const id = store.projectID.peek(), generation = store.generation, previous = store[signal].peek();
  batch(() => { store.error.value = ''; store[signal].value = { ...previous, disabled: true }; });
  try {
    const settings = await store.source.update(id, { [field]: text });
    if (store.alive && generation === store.generation) store[signal].value = { saved: settings[field] ?? text, disabled: false };
  } catch (failure) {
    if (store.alive && generation === store.generation) batch(() => { store[signal].value = { ...previous, disabled: false }; store.error.value = failure.message; });
  }
}

function CommitGuardField({ store, saved, canEdit, busy }) {
  const [draft, setDraft] = useState(saved);
  return html`<div class="settings-row settings-row-stack"><div class="settings-row-info"><label class="settings-label" for="project-commit-guard">Commit guard</label><span class="settings-desc" id="project-commit-guard-desc">Patterns an agent's commit may not contain, in its message or in the lines it adds: one regular expression per line, case-insensitive, # starts a comment. Checked on top of the server-wide list.</span></div>
    <textarea class="settings-text-input settings-textarea" id="project-commit-guard" rows="5" spellcheck="false" aria-describedby="project-commit-guard-desc" value=${draft} disabled=${!canEdit || busy} onInput=${event => setDraft(event.currentTarget.value)}></textarea>
    <div class="settings-control"><${IconButton} id="project-commit-guard-save" name="check" label="Save Commit guard patterns" disabled=${!canEdit || busy || draft === saved} onClick=${() => save(store, 'commitGuard', 'commit_guard_patterns', draft)} /></div></div>`;
}

function CommandGuardField({ store, saved, canEdit, busy }) {
  const [draft, setDraft] = useState(saved);
  return html`<div class="settings-row settings-row-stack"><div class="settings-row-info"><label class="settings-label" for="project-command-guard">Command guard</label><span class="settings-desc" id="project-command-guard-desc">Bash commands an agent may not run inline, one per line, # starts a comment. A pattern matches the whole command: * matches anything, the rest is literal, no regex. A matching command is refused in the bash tool and has to run through run_command. A slip guard, not a security boundary.</span></div>
    <textarea class="settings-text-input settings-textarea" id="project-command-guard" rows="5" spellcheck="false" aria-describedby="project-command-guard-desc" value=${draft} disabled=${!canEdit || busy} onInput=${event => setDraft(event.currentTarget.value)}></textarea>
    <div class="settings-control"><${IconButton} id="project-command-guard-save" name="check" label="Save Command guard patterns" disabled=${!canEdit || busy || draft === saved} onClick=${() => save(store, 'commandGuard', 'command_guard_patterns', draft)} /></div></div>`;
}

export function CommitGuard({ store }) {
  const canEdit = ['owner', 'operator'].includes(store.project.value?.role);
  const commit = store.commitGuard.value, command = store.commandGuard.value;
  return html`<div id="project-commit-guard-section" class="settings-subsection"><h3>Guards</h3><div class="settings-group" role="group" aria-label="Guards">
    <${CommitGuardField} key=${`project-commit-guard:${store.projectID.value}:${store.revision.value}:${commit.saved}`} store=${store} saved=${commit.saved} canEdit=${canEdit} busy=${commit.disabled} />
    <${CommandGuardField} key=${`project-command-guard:${store.projectID.value}:${store.revision.value}:${command.saved}`} store=${store} saved=${command.saved} canEdit=${canEdit} busy=${command.disabled} /></div></div>`;
}
