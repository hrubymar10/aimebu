import { html, useState, useRef, useLayoutEffect } from '../ui.js';
import { IconButton } from './icon-button.js';
import { effortEnabled, effortOptions, keepEffort, poolItem } from '../effort.js';
import { ModelPicker } from '../pages/agents/model-picker.js';
import { choiceKey, choiceOf, rowChoices } from '../pool-choices.js';
import { PICK_MODES } from '../role-defaults-logic.js';

let counter = 0;

// The ordered default agents of a role: pick order (when there is more than one), one harness and model per entry, and add. Each row shows its
// whole choice as text and opens the Spawn and Switch dialogs' model picker on it (grouped by harness, sorted by compareModelNames, searchable);
// the rows themselves keep the person's order, and what a row's choice means is said once above the list instead of once per row.
export function SpawnDefaults({ items, mode, options, onChange }) {
  const [id] = useState(() => `spawn-defaults-${++counter}`);
  const [query, setQuery] = useState('');
  const needle = query.trim().toLocaleLowerCase();
  // The Add button offers the first choice Filter models leaves; the rows' order above is the pool's, never the picker's.
  const offered = rowChoices(options, null, needle);
  const root = useRef(null), focusAt = useRef(null);
  useLayoutEffect(() => {
    const target = focusAt.current;
    focusAt.current = null;
    if (target === null) return;
    if (target === 'add') root.current.querySelector('[aria-label="Add default agent"]')?.focus();
    else root.current.querySelectorAll('.spawn-default-row')[target]?.querySelector('[role="combobox"], .model-combobox-value')?.focus();
  });
  const change = (next, focus) => { focusAt.current = focus; onChange(next); };
  const replace = (index, item) => change({ items: items.map((old, at) => (at === index ? item : old)), mode }, index);
  const move = (index, by) => {
    const next = [...items];
    const [item] = next.splice(index, 1);
    next.splice(index + by, 0, item);
    change({ items: next, mode }, index + by);
  };
  const labelRow = (name, description, control, key) => html`
    <div class="settings-row" key=${key}>
      <div class="settings-row-info">
        <label class="settings-label" for=${`${id}-${key}`}>${name}</label>
        <span class="settings-desc" id=${`${id}-${key}-desc`}>${description}</span>
      </div>
      ${control}
    </div>`;
  // A pool entry: the number it holds (and the choice opens the picker beside it), then its effort and its order controls.
  const choiceRow = (name, control, index, extra) => html`
    <div class="settings-row spawn-default-row" key=${index}>
      <div class="settings-row-info"><span class="settings-label">${name}</span></div>
      ${control}<div class="spawn-default-actions">${extra}</div>
    </div>`;
  return html`<section class="settings-subsection spawn-defaults" ref=${root}>
    <h4>Default agents</h4>
    <p class="settings-desc">Used when spawning this role. An empty list leaves the harness and model to the person or lead.</p>
    <p class="settings-desc" id=${`${id}-list-desc`}>${effortEnabled() ? 'Harness, model and effort per choice. Pick a choice to open the model list. Effort is what the supervisor asks for, not proof of what the provider used.' : 'Harness and model per choice. Pick a choice to open the model list.'}</p>
    <div class="settings-group spawn-default-list">
      ${labelRow('Filter models', 'Narrow the harness and model choices.', html`<div class="settings-control"><input class="settings-search-input" id=${`${id}-filter`} type="search" aria-label="Filter default agent models" aria-describedby=${`${id}-filter-desc`} placeholder="Filter models…" value=${query} onInput=${event => setQuery(event.currentTarget.value)} /></div>`, 'filter')}
      ${items.length > 1 && labelRow('Pick order', 'Choose in turn, randomly, or by priority: priority starts at the first agent that is available.', html`<div class="settings-control"><select class="settings-select" id=${`${id}-mode`} aria-describedby=${`${id}-mode-desc`} aria-label="Default agent selection mode" value=${mode} onChange=${event => onChange({ items, mode: event.currentTarget.value })}>
        ${PICK_MODES.map(([value, label]) => html`<option value=${value} key=${value}>${label}</option>`)}
      </select></div>`, 'mode')}
      ${items.map((item, index) => { const levels = choiceOf(options, item)?.effort_levels || [], effort = effortOptions(levels, item.effort || null); return choiceRow(`Default agent ${index + 1}`, html`
        <div class="spawn-default-controls">
        <${ModelPicker} prefix=${`${id}-${index}`} label=${`Default agent ${index + 1} harness and model`} name=${null} hideLabel trigger="button"
          models=${rowChoices(options, item, needle)} value=${choiceKey(item)} onChange=${value => {
            const choice = rowChoices(options, item, needle).find(row => row.value === value);
            if (choice) replace(index, poolItem({ launcher_id: choice.launcher_id, model: choice.model, effort: keepEffort(choice.effort_levels || [], item.effort) }));
          }} />
        ${effortEnabled() && html`<select class="settings-select spawn-default-effort" id=${`${id}-${index}-effort`} aria-describedby=${`${id}-list-desc`} aria-label=${`Default agent ${index + 1} reasoning effort`} disabled=${effort.disabled} value=${item.effort || ''} onChange=${event => replace(index, poolItem({ ...item, effort: event.currentTarget.value || null }))}>
          ${effort.options.map(choice => html`<option value=${choice.value} key=${choice.value}>${choice.label}</option>`)}
        </select>`}</div>`, index, [
        html`<${IconButton} name="arrow-up" label=${`Move default agent ${index + 1} up`} disabled=${index === 0} onClick=${() => move(index, -1)} />`,
        html`<${IconButton} name="arrow-down" label=${`Move default agent ${index + 1} down`} disabled=${index === items.length - 1} onClick=${() => move(index, 1)} />`,
        html`<${IconButton} name="trash" label=${`Remove default agent ${index + 1}`} danger onClick=${() => {
          const next = items.filter((_, at) => at !== index);
          change({ items: next, mode }, next.length ? Math.min(index, next.length - 1) : 'add');
        }} />`]); })}
    </div>
    <${IconButton} name="plus" label="Add default agent" disabled=${!offered.length || items.length >= 32} onClick=${() => {
      const choice = offered[0];
      if (choice) change({ items: [...items, { launcher_id: choice.launcher_id, model: choice.model }], mode }, items.length);
    }} />
  </section>`;
}
