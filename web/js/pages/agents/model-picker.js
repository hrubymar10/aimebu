import { html, useState, useRef, useEffect } from '../../ui.js';
import { effortOptions } from '../../effort.js';

const textOf = model => model.text || model.label || model.value;
const matching = (models, needle) => needle ? models.filter(model => [model.text, model.label, model.value, model.note].some(text => String(text || '').toLocaleLowerCase().includes(needle))) : models;
// The next enabled row from `from` in `step` direction, or -1 when there is none; a disabled (unavailable) model is shown but never reached.
const reach = (rows, from, step) => { for (let i = from; i >= 0 && i < rows.length; i += step) if (!rows[i].unavailable) return i; return -1; };

// One searchable model combobox for the Spawn and Switch dialogs and the team wizard. The text field shows the chosen model; focusing it opens the list,
// typing filters it (name, label, id and note), ArrowDown/ArrowUp move, Home/End jump, Enter picks, Escape closes the list (and not the dialog), Tab leaves.
// The chosen model stays what it was until a row is picked, so filtering never silently changes a spawn or switch. A visually hidden native select carries
// the value as form field "model", with every model as an option (an unavailable one disabled), so the form reads it as it always did.
export function ModelPicker({ models, value, onChange, prefix }) {
  const [query, setQuery] = useState(null), [open, setOpen] = useState(false), [active, setActive] = useState(-1);
  const field = useRef(null), list = useRef(null);
  const selected = models.find(model => model.value === value);
  const needle = (query || '').trim().toLocaleLowerCase();
  const rows = matching(models, needle);
  const id = `${prefix}-model`, rowID = index => `${id}-option-${index}`;
  const empty = !models.length;
  useEffect(() => { if (open) list.current?.scrollIntoView?.({ block: 'nearest' }); }, [open, rows.length]);
  useEffect(() => { if (open && active >= 0) list.current?.querySelector(`#${rowID(active)}`)?.scrollIntoView?.({ block: 'nearest' }); }, [open, active]);
  const show = (next, start) => { setQuery(next); setOpen(true); setActive(start); };
  const close = () => { setOpen(false); setQuery(null); setActive(-1); };
  const pick = index => { const row = rows[index]; if (!row || row.unavailable) return; onChange(row.value); close(); };
  const openAt = () => { const at = rows.findIndex(row => row.value === value && !row.unavailable); show(query, at >= 0 ? at : reach(rows, 0, 1)); };
  const keys = event => {
    const key = event.key;
    if (key === 'Escape') { if (open) { event.preventDefault(); event.stopPropagation(); close(); } return; }
    if (key === 'Tab') { close(); return; }
    if (key === 'ArrowDown' || key === 'ArrowUp') {
      event.preventDefault();
      if (!open) { openAt(); return; }
      const next = reach(rows, key === 'ArrowDown' ? active + 1 : active - 1, key === 'ArrowDown' ? 1 : -1);
      if (next >= 0) setActive(next);
    } else if ((key === 'Home' || key === 'End') && open) {
      event.preventDefault();
      setActive(key === 'Home' ? reach(rows, 0, 1) : reach(rows, rows.length - 1, -1));
    } else if (key === 'Enter' && open) { event.preventDefault(); pick(active); }
  };
  const type = event => { const text = event.currentTarget.value, rest = matching(models, text.trim().toLocaleLowerCase()); show(text, reach(rest, 0, 1)); };
  return html`<div class="model-picker model-combobox" onFocusOut=${event => { if (!event.currentTarget.contains(event.relatedTarget)) close(); }}>
    <label for=${`${id}-combobox`}>Model</label>
    <div class="model-combobox-field">
      <input id=${`${id}-combobox`} ref=${field} type="text" role="combobox" aria-autocomplete="list" aria-expanded=${String(open)} aria-controls=${`${id}-listbox`} aria-activedescendant=${open && active >= 0 ? rowID(active) : null} aria-label="Model" placeholder=${empty ? 'No models' : 'Search models…'} autocomplete="off" autocapitalize="none" spellcheck="false" disabled=${empty} value=${query ?? (selected ? textOf(selected) : '')} onFocus=${event => { event.currentTarget.select(); }} onClick=${() => { if (!open) openAt(); }} onInput=${type} onKeyDown=${keys} />
      <ul id=${`${id}-listbox`} ref=${list} class="model-combobox-list" role="listbox" aria-label="Models" hidden=${!open || !rows.length}>${rows.map((model, index) => html`<li key=${model.value} id=${rowID(index)} role="option" class=${`model-combobox-option${index === active ? ' active' : ''}`} aria-selected=${String(model.value === value)} aria-disabled=${model.unavailable ? 'true' : null} title=${model.title || model.note || null} onMouseDown=${event => event.preventDefault()} onMouseMove=${() => { if (!model.unavailable && index !== active) setActive(index); }} onClick=${() => pick(index)}>${textOf(model)}</li>`)}</ul>
    </div>
    <select id=${id} class="sr-only model-combobox-native" name="model" tabindex="-1" aria-hidden="true" aria-label="Model" hidden value=${value} onChange=${event => onChange(event.currentTarget.value)}>${models.map(model => html`<option key=${model.value} value=${model.value} disabled=${!!model.unavailable} title=${model.title || model.note || ""}>${textOf(model)}</option>`)}</select>
    <span class="model-picker-count" role="status" hidden=${!needle}>${rows.length ? `${rows.length} matching model${rows.length === 1 ? '' : 's'}` : 'No matching models'}</span>
  </div>`;
}

// The reasoning effort of the model picked above: "Harness default" (nothing sent) and the levels that model offers. A model with no effort
// control gets one disabled option saying so. The note keeps the wording honest: the level is what the supervisor asks for.
export function EffortSelect({ levels, value, onChange, prefix }) {
  const { disabled, options } = effortOptions(levels, value || null);
  return html`<div class="effort-select">
    <label for=${`${prefix}-effort`}>Reasoning effort</label>
    <select id=${`${prefix}-effort`} name="effort" aria-describedby=${`${prefix}-effort-note`} disabled=${disabled} value=${value || ''} onChange=${event => onChange(event.currentTarget.value)}>${options.map(option => html`<option key=${option.value} value=${option.value}>${option.label}</option>`)}</select>
    <small id=${`${prefix}-effort-note`} class="effort-note">${disabled ? '' : 'What the supervisor asks the harness for; not proof of what the provider used.'}</small>
  </div>`;
}
