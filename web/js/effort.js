// Reasoning effort in the UI: the choices a model offers and the honest words for what is stored. No DOM, so a test can run it in a vm.
//
// A non-null level is what the supervisor selected and passed on, never proof of what the provider honored; `effort_source` says how
// the value came to be, and `unknown` is shown as "unknown" rather than guessed from tokens or reasoning text.

import { effortSummary, EFFORT_NAMES, effortEnabled, setEffortEnabled } from './message-usage-format.js';

// The one switch every effort control and display checks: off (the v2.0 default) hides the Spawn and Switch selects, the role pool select,
// the card tooltip's words, the profile rows and the usage line's snapshot. The value lives in message-usage-format.js so that file stays import-free.
export { effortEnabled, setEffortEnabled };

export const HARNESS_DEFAULT = 'Harness default';
const NO_CONTROL = 'No effort control';

const LEVELS = Object.keys(EFFORT_NAMES);

export const effortName = level => EFFORT_NAMES[level] || level || '';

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

// The preference on an agent card or profile: what the next turn will ask for.
export const preferenceText = preference => (preference ? `${effortName(preference)} (requested)` : HARNESS_DEFAULT);

// The snapshot of one turn ({effort_requested, effort_effective, effort_source, effort_provider_value}) in words. A source that is missing or
// not one of the three is unknown, and unknown never shows a level.
export const snapshotText = effortSummary;

// The model tooltip's effort words (the card's harness icon reads "… · effort: <these words>"): the latest turn's snapshot when the
// card's latest usage carries one, else the saved preference marked explicit, else the harness default. Lowercase, after the model's
// name; the same honesty rule as everywhere: unknown never shows a level.
export function effortTooltip(agent) {
  const latest = agent?.latest_usage;
  const words = latest?.effort_source ? snapshotText(latest)
    : agent?.effort_preference ? `${effortName(agent.effort_preference)} (explicit)`
    : HARNESS_DEFAULT;
  return words.replace(/^./, letter => letter.toLowerCase());
}
