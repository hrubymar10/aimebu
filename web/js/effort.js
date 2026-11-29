// Reasoning effort in the UI: the choices a model offers and the honest words for what is stored. No DOM, so a test can run it in a vm.
//
// A non-null level is what the supervisor selected and passed on, never proof of what the provider honored; `effort_source` says how
// the value came to be, and `unknown` is shown as "unknown" rather than guessed from tokens or reasoning text.

import { effortSummary } from './message-usage-format.js';

export const HARNESS_DEFAULT = 'Harness default';
export const NO_CONTROL = 'No effort control';

const LEVELS = ['off', 'minimal', 'low', 'medium', 'high', 'xhigh', 'max', 'ultra'];
const NAMES = { off: 'Off', minimal: 'Minimal', low: 'Low', medium: 'Medium', high: 'High', xhigh: 'Extra high', max: 'Max', ultra: 'Ultra' };

export const effortName = level => NAMES[level] || (typeof level === 'string' && level ? level : '');

// The levels a catalog model offers, in the order the server lists them, without anything outside the vocabulary.
export const levelsOf = model => (Array.isArray(model?.effort_levels) ? model.effort_levels : []).filter(level => LEVELS.includes(level));

// The select's options for a list of levels: "Harness default" (null, the empty value) first. A model with no levels has one disabled
// option that says there is no control. `current` that the model no longer offers stays visible, flagged, so a save never drops it unseen.
export function effortOptions(levels, current = null) {
  if (!levels.length && !current) return { disabled: true, options: [{ value: '', label: NO_CONTROL }] };
  const options = [{ value: '', label: HARNESS_DEFAULT }, ...levels.map(level => ({ value: level, label: effortName(level) }))];
  if (current && !levels.includes(current)) options.push({ value: current, label: `${effortName(current)} (not offered)` });
  return { disabled: !levels.length && !current, options };
}

// The value to keep after the model changed: the same level when the new model offers it, else null (the harness default).
export const keepEffort = (levels, current) => (current && levels.includes(current) ? current : null);

// One entry of a role's pool as the API takes it: `effort` is sent only when set, so an entry without one stays as it was.
export const poolItem = item => ({ launcher_id: item.launcher_id, model: item.model, ...(item.effort ? { effort: item.effort } : {}) });

// The spawn body field for the dialog's choice.
export const spawnEffort = value => (value ? { effort: value } : {});

// The preference on an agent card or profile: what the next turn will ask for.
export const preferenceText = preference => (preference ? `${effortName(preference)} (asked of the harness)` : HARNESS_DEFAULT);

// The snapshot of one turn ({effort_requested, effort_effective, effort_source, effort_provider_value}) in words. A source that is missing or
// not one of the three is unknown, and unknown never shows a level.
export const snapshotText = effortSummary;

// The tooltip line: what the figure means, and the provider's own spelling when the supervisor recorded one.
export function snapshotNote(snapshot) {
  const raw = snapshot?.effort_provider_value ? ` Sent to the provider as "${snapshot.effort_provider_value}".` : '';
  return `The level the supervisor selected and passed to the harness; it does not prove what the provider honored.${raw}`;
}

// The agent card line: the latest turn's snapshot when the card's latest usage carries one, else the saved preference.
export function cardEffortText(agent) {
  const latest = agent?.latest_usage;
  if (latest?.effort_source) return `Effort: ${snapshotText(latest)}`;
  if (agent?.effort_preference === undefined) return '';
  return `Effort: ${agent.effort_preference ? `${effortName(agent.effort_preference)} (preference)` : HARNESS_DEFAULT}`;
}
