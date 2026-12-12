// The choices a role's default-agent rows offer, and the words for one entry: the picker a row opens is grouped by the harness the choice
// comes from and, inside a group, sorted with compareModelNames, while the pool's own entries keep the person's order (the order they picked).
// Pure (two rules it shares with the rest of the model UI), so scripts/test-pool-choices.cjs runs it in a vm.

import { compareModelNames } from './model-order.js';
import { modelChoice } from './model-choice.js';

// One pool entry's identity: a launcher and a model. A model id can repeat across launchers, so the launcher is part of it.
export const choiceKey = item => `${item.launcher_id}:${item.model}`;

// The full words of a choice ("Pi · cloud/flash", "Claude · acme/strong — Box"), or the launcher and model it names.
export const choiceText = choice => choice.text || choice.label || `${choice.launcher_id} · ${modelChoice(choice.model, choice.model, choice.tool).text}`;

// The harness a choice belongs to: the caption its models are listed under.
export const choiceGroup = choice => choice.group || choice.tool_label || choice.launcher_id;

// Whether a choice matches what the person typed into Filter models: the words it shows, its title, its model id and its launcher.
export const matchesChoice = (choice, needle) => !needle || [choiceText(choice), choice.title, choice.model, choice.launcher_id]
  .some(text => String(text || '').toLocaleLowerCase().includes(needle));

// What a row shows for a model the catalog no longer offers: the launcher and model it holds, named as unavailable.
export const entryLabel = (item, choices) => {
  const choice = (choices || []).find(value => choiceKey(value) === choiceKey(item));
  return choice ? choiceText(choice) : `${item.launcher_id} · ${modelChoice(item.model, item.model).text} (unavailable)`;
};

// The models one row's picker lists, in the order it lists them: groups in the catalog's order, each group's models by compareModelNames, and
// every model carrying the caption of its group. The row's own choice stays listed while Filter models hides it, so a row can always show (and
// keep) what it holds; a model the catalog no longer offers is listed first, unavailable, for the same reason.
export function rowChoices(choices, item, needle = '') {
  const all = choices || [];
  const shown = all.filter(choice => matchesChoice(choice, needle));
  const own = item ? all.find(choice => choiceKey(choice) === choiceKey(item)) : null;
  if (own && !shown.includes(own)) shown.push(own);
  const groups = new Map();
  for (const choice of shown) {
    const label = choiceGroup(choice);
    if (!groups.has(label)) groups.set(label, []);
    groups.get(label).push(choice);
  }
  const rows = [...groups].flatMap(([group, models]) => [...models]
    .sort((one, other) => compareModelNames(one.model, other.model) || compareModelNames(one.launcher_id, other.launcher_id))
    .map(choice => ({ ...choice, value: choiceKey(choice), text: choiceText(choice), group })));
  if (!item || rows.some(row => row.value === choiceKey(item))) return rows;
  return [{ launcher_id: item.launcher_id, model: item.model, value: choiceKey(item), text: entryLabel(item, all), title: 'No longer offered by this harness',
    group: '', unavailable: true, effort_levels: [] }, ...rows];
}

// The choice behind a pool entry, or null when the catalog no longer offers it.
export const choiceOf = (choices, item) => (choices || []).find(choice => choiceKey(choice) === choiceKey(item)) || null;
