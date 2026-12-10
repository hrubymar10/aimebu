import { html, useState, useRef, useLayoutEffect } from '../ui.js';
import { IconButton } from './icon-button.js';
import { effortOptions, keepEffort, poolItem } from '../effort.js';
import { modelChoice } from '../model-choice.js';
import { compareModelNames } from '../model-order.js';

let counter = 0;
const keyOf = item => `${item.launcher_id}:${item.model}`;

// The ordered default agents of a role: pick order (when there is more than one), one harness and model per entry, and add.
export function SpawnDefaults({ items, mode, options, onChange }) {
  const [id] = useState(() => `spawn-defaults-${++counter}`);
  const [query, setQuery] = useState('');
  // The choices in the shared model order (web/js/model-order.js), by the label the row shows (harness first, then the model name).
  const ordered = [...options].sort((one, other) => compareModelNames(one.label, other.label));
  const needle = query.trim().toLocaleLowerCase();
  const matches = needle ? ordered.filter(choice => [choice.label, choice.title, choice.model].some(text => String(text || '').toLocaleLowerCase().includes(needle))) : ordered;
  const root = useRef(null);
  const focusAt = useRef(null);
  useLayoutEffect(() => {
    const target = focusAt.current;
    focusAt.current = null;
    if (target === null) return;
    const selects = root.current.querySelectorAll('.spawn-default-controls > select:first-child');
    (target === 'add' ? root.current.querySelector('[aria-label="Add default agent"]') : selects[target])?.focus();
  });
  const change = (next, focus) => { focusAt.current = focus; onChange(next); };
  const replace = (index, item) => change({ items: items.map((old, at) => (at === index ? item : old)), mode }, index);
  const move = (index, by) => {
    const next = [...items];
    const [item] = next.splice(index, 1);
    next.splice(index + by, 0, item);
    change({ items: next, mode }, index + by);
  };
  const row = (name, description, control, index, extra = []) => html`
    <div class=${`settings-row${extra.length ? ' spawn-default-row' : ''}`} key=${index}>
      <div class="settings-row-info">
        <label class="settings-label" for=${`${id}-${index}`}>${name}</label>
        <span class="settings-desc" id=${`${id}-${index}-desc`}>${description}</span>
      </div>
      ${control}${extra.length > 0 && html`<div class="spawn-default-actions">${extra}</div>`}
    </div>`;
  return html`<section class="settings-subsection spawn-defaults" ref=${root}>
    <h4>Default agents</h4>
    <p class="settings-desc">Used when spawning this role. An empty list leaves the harness and model to the person or lead.</p>
    <div class="settings-group spawn-default-list">
      ${row('Filter models', 'Narrow the harness and model choices.', html`<div class="settings-control"><input class="settings-search-input" id=${`${id}-filter`} type="search" aria-label="Filter default agent models" aria-describedby=${`${id}-filter-desc`} placeholder="Filter models…" value=${query} onInput=${event => setQuery(event.currentTarget.value)} /></div>`, 'filter')}
      ${items.length > 1 && row('Pick order', 'Choose in turn or randomly from available agents.', html`
        <select class="settings-select" id=${`${id}-mode`} aria-describedby=${`${id}-mode-desc`} aria-label="Default agent selection mode" value=${mode} onChange=${event => onChange({ items, mode: event.currentTarget.value })}>
          <option value="in_turn">In turn</option><option value="randomly">Randomly</option>
        </select>`, 'mode')}
      ${items.map((item, index) => { const levels = ordered.find(choice => keyOf(choice) === keyOf(item))?.effort_levels || [], effort = effortOptions(levels, item.effort || null); return row(`Default agent ${index + 1}`, 'Harness, model and effort for this choice. Effort is what the supervisor asks for, not proof of what the provider used.', html`
        <div class="spawn-default-controls">
        <select class="settings-select" id=${`${id}-${index}`} aria-describedby=${`${id}-${index}-desc`} aria-label=${`Default agent ${index + 1} harness and model`} value=${keyOf(item)} onChange=${event => {
          const choice = ordered.find(value => keyOf(value) === event.currentTarget.value);
          if (choice) replace(index, poolItem({ launcher_id: choice.launcher_id, model: choice.model, effort: keepEffort(choice.effort_levels || [], item.effort) }));
        }}>
          ${!ordered.some(choice => keyOf(choice) === keyOf(item)) && html`<option value=${keyOf(item)}>${`${item.launcher_id} · ${modelChoice(item.model, item.model).text} (unavailable)`}</option>`}
          ${ordered.filter(choice => !needle || matches.includes(choice) || keyOf(choice) === keyOf(item)).map(choice => html`<option value=${keyOf(choice)} key=${keyOf(choice)} title=${choice.title || ''}>${choice.label}</option>`)}
        </select>
        <select class="settings-select spawn-default-effort" id=${`${id}-${index}-effort`} aria-describedby=${`${id}-${index}-desc`} aria-label=${`Default agent ${index + 1} reasoning effort`} disabled=${effort.disabled} value=${item.effort || ''} onChange=${event => replace(index, poolItem({ ...item, effort: event.currentTarget.value || null }))}>
          ${effort.options.map(choice => html`<option value=${choice.value} key=${choice.value}>${choice.label}</option>`)}
        </select></div>`, index, [
        html`<${IconButton} name="arrow-up" label=${`Move default agent ${index + 1} up`} disabled=${index === 0} onClick=${() => move(index, -1)} />`,
        html`<${IconButton} name="arrow-down" label=${`Move default agent ${index + 1} down`} disabled=${index === items.length - 1} onClick=${() => move(index, 1)} />`,
        html`<${IconButton} name="trash" label=${`Remove default agent ${index + 1}`} danger onClick=${() => {
          const next = items.filter((_, at) => at !== index);
          change({ items: next, mode }, next.length ? Math.min(index, next.length - 1) : 'add');
        }} />`]); })}
    </div>
    <${IconButton} name="plus" label="Add default agent" disabled=${!(needle ? matches.length : ordered.length) || items.length >= 32} onClick=${() => {
      const choice = (needle ? matches : ordered)[0];
      if (choice) change({ items: [...items, { launcher_id: choice.launcher_id, model: choice.model }], mode }, items.length);
    }} />
  </section>`;
}
