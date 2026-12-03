import { html, Fragment } from '../../ui.js';
import { SettingsGroup, SettingsRow } from '../../components/settings-row.js';
import { SlotCard } from './slot-card.js';
import { usePrompts } from './use-prompts.js';
import { previewText } from './model.js';

export function PromptsPage({ openToken, projectContext, onDirty = () => {} }) {
  const { state, chooseScope, setDraft, save, reset, saveInline } = usePrompts({ openToken, projectContext });
  const scope = state.scope.value, view = state.view.value, drafts = state.drafts.value, busy = state.busy.value;
  // Rows drawn for another scope than the selected one (its read is pending or failed) cannot write.
  const locked = !view?.can_edit || busy || view.scope !== scope;

  return html`
    <${Fragment}>
      <p class="settings-intro">The wording an agent gets around its role instructions. A project override wins over a global one, which wins over the shipped text. The response format stays fixed, so a wording change cannot stop answers from being read.</p>
      <${SettingsGroup} label="Prompt scope">
        <${SettingsRow} label="Scope" desc="Whose prompts you are looking at. Global applies to every project that has no override of its own." id="prompt-scope">
          <select class="settings-select" value=${scope} disabled=${busy} onChange=${event => chooseScope(event.currentTarget.value)}>
            ${state.options.value.map(([id, label]) => html`<option value=${id} key=${id}>${label}</option>`)}
          </select>
        <//>
      <//>
      <${SettingsGroup} label="Inline plans (all projects)">
        <${SettingsRow} label="Inline plans" desc='Whether the lead is told to always attach the full plan as a collapsed "Full plan" block under a visual plan, or leave it to the lead. This is one setting for every project, whatever scope is selected above.' id="prompt-inline-plan">
          <select class="settings-select" value=${state.inline.value} disabled=${!view?.can_edit_global || busy || state.inlineSaving.value} onChange=${event => saveInline(event.currentTarget.value)}>
            <option value="optional">Optional</option>
            <option value="always">Always</option>
          </select>
        <//>
      <//>
      <p class="settings-intro" role="status">${state.status.value}</p>
      <p class="error" role="alert">${state.error.value}</p>
      <div id="prompt-list" aria-busy=${busy || undefined} data-scope=${view?.scope} data-locked=${String(locked)}>
        ${view?.slots.map(slot => html`<${SlotCard}
          key=${slot.key} slot=${slot} scope=${view.scope} max=${view.max} draft=${drafts.get(slot.key)} locked=${locked}
          onDraft=${setDraft} onSave=${save} onReset=${reset} onDirty=${onDirty}
        />`)}
      </div>
      <h3>Preview</h3>
      <p class="settings-intro">The prompt as an agent would get it in this scope, with your unsaved edits. Bracketed parts are the locked ones.</p>
      <pre class="prompt-preview" id="prompt-preview">${view ? previewText(view.slots, drafts) : ''}</pre>
    <//>
  `;
}
