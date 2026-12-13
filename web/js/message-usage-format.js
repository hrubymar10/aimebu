// What a message's usage popover and tooltip say. No DOM, no network: a test runs it in a vm.
//
// `usage` is what the server sends with a message an agent wrote: the figures of the turn that wrote it ({turn_id, index, count,
// tokens_in?, tokens_out?, tokens_cache_read?, tokens_cache_write?, cost?, model?, partial?}). A figure the harness did not report is
// absent, and is shown as an em dash, never as zero.

export const DASH = '—';

export function formatTokens(value) {
  return Number.isFinite(value) && value >= 0 ? new Intl.NumberFormat('en-US').format(value) : DASH;
}

// Cost to two decimals, four when under a cent (the agent card's rule); it is an estimate, so the callers say so.
export function formatCost(value) {
  return Number.isFinite(value) && value >= 0 ? `$${value.toFixed(value > 0 && value < 0.01 ? 4 : 2)}` : DASH;
}

export function inputTotal(usage) {
  const parts = [usage?.tokens_in, usage?.tokens_cache_read, usage?.tokens_cache_write].filter(Number.isFinite);
  return parts.length ? parts.reduce((sum, value) => sum + value, 0) : undefined;
}

function inputSummary(usage) {
  const total = inputTotal(usage);
  return formatTokens(total);
}

export function inputTooltip(usage) {
  const total = inputTotal(usage);
  if (!Number.isFinite(total)) return 'Input unknown';
  const split = [];
  if (Number.isFinite(usage?.tokens_in)) split.push(`${formatTokens(usage.tokens_in)} uncached`);
  if (Number.isFinite(usage?.tokens_cache_read)) split.push(`${formatTokens(usage.tokens_cache_read)} cache read`);
  if (Number.isFinite(usage?.tokens_cache_write)) split.push(`${formatTokens(usage.tokens_cache_write)} cache write`);
  return `${formatTokens(total)} in (${split.join(', ')})`;
}

// The server's effort switch (AIMEBU_EFFORT / server.effort_enabled), off by default in v2.0. app.js sets it from /api/session before
// any page draws; with it off no effort row or note is drawn, whatever a turn's usage carries. Tests set it on the vm's globalThis too;
// the file stays import-free for the vm test.
export const effortEnabled = () => globalThis.__aimebuEffortEnabled === true;
export const setEffortEnabled = value => { globalThis.__aimebuEffortEnabled = value === true; };

// The snapshot in words, with a source of its own: unknown never shows a level. (effort.js words the same thing; this file stays import-free.)
export const EFFORT_NAMES = { off: 'Off', minimal: 'Minimal', low: 'Low', medium: 'Medium', high: 'High', xhigh: 'Extra high', max: 'Max', ultra: 'Ultra' };
const EFFORT_SOURCES = { launch_explicit: 'chosen at launch', harness_default: 'harness default' };
export function effortSummary(usage) {
  const source = Object.hasOwn(EFFORT_SOURCES, usage?.effort_source) ? usage.effort_source : 'unknown';
  if (source === 'unknown') return 'unknown';
  const level = usage.effort_effective || usage.effort_requested;
  const name = level ? (EFFORT_NAMES[level] || level) : '';
  if (source === 'harness_default') return name ? `${name} (harness default)` : 'Harness default';
  return name ? `${name} (${EFFORT_SOURCES[source]})` : EFFORT_SOURCES[source];
}

// What a stored level means: selected and passed on, not proof of what the provider honored; the provider's own spelling when recorded.
export const effortNote = usage => `The supervisor passed this level to the harness; it does not prove what the provider honored.${usage?.effort_provider_value ? ` Sent to the provider as "${usage.effort_provider_value}".` : ''}`;

// The rows of the popover, as [label, value].
export function usageRows(usage) {
  const rows = [
    ['Model', usage?.model || DASH],
    ['Input', inputSummary(usage)],
    ['Output', formatTokens(usage?.tokens_out)],
    ['Cache read', formatTokens(usage?.tokens_cache_read)],
    ['Cache written', formatTokens(usage?.tokens_cache_write)],
    [usage?.cost_source === 'estimated' ? 'Cost (price estimate)' : 'Cost (estimate)', formatCost(usage?.cost)],
  ];
  // The turn's effort snapshot, immutable once the turn started. A usage with no effort fields (an older server) shows no row.
  if (effortEnabled() && usage && 'effort_source' in usage) rows.splice(1, 0, ['Effort', effortSummary(usage)]);
  return rows;
}

// Said under the rows: where this message sits among the turn's, and when the figures are only part of the turn.
export function usageNotes(usage) {
  const notes = [];
  const count = Number(usage?.count) || 1, index = Number(usage?.index) || 1;
  notes.push(count > 1
    ? `These are the figures of the whole turn, which wrote ${count} messages; this is ${index} of ${count}. They are not added up per message.`
    : 'These are the figures of the turn that wrote this message.');
  if (usage?.partial) notes.push('The turn ended before it reported its totals, so these figures are a floor.');
  if (usage?.cost_source === 'estimated') notes.push('Cost uses the dated model price list, not a price reported by the harness.');
  if (effortEnabled() && usage && usage.effort_source && usage.effort_source !== 'unknown') notes.push(effortNote(usage));
  return notes;
}

// One line for the button's tooltip.
export function usageTooltip(usage) {
  const parts = [];
  // The same breakdown appears on each input tooltip in the usage views.
  if (Number.isFinite(inputTotal(usage))) parts.push(inputTooltip(usage));
  if (Number.isFinite(usage?.tokens_out)) parts.push(`${formatTokens(usage.tokens_out)} out`);
  if (Number.isFinite(usage?.cost)) parts.push(formatCost(usage.cost) + (usage?.cost_source === 'estimated' ? ' estimated' : ''));
  const count = Number(usage?.count) || 1;
  const turn = count > 1 ? ` (turn of ${count} messages)` : '';
  return `Usage${parts.length ? `: ${parts.join(' · ')}` : ''}${usage?.partial ? ' (partial)' : ''}${turn}`;
}

// The rows of a room's or project's totals, as [label, value]. The figures are sums over turns, each turn once.
export function totalsRows(totals) {
  return [
    ['Turns', String(Number(totals?.turns) || 0)],
    ['Input', inputSummary(totals)],
    ['Output', formatTokens(totals?.tokens_out)],
    ['Cache read', formatTokens(totals?.tokens_cache_read)],
    ['Cache written', formatTokens(totals?.tokens_cache_write)],
    ['Cost (estimate)', formatCost(totals?.cost)],
  ];
}

// Said under the totals: how much of the cost is known, and when part of the spend was not seen.
export function totalsNotes(totals) {
  const notes = [];
  const turns = Number(totals?.turns) || 0, priced = Number(totals?.turns_with_cost) || 0;
  if (!turns) notes.push('Nothing was spent in this range.');
  else if (totals?.cost_coverage === 'partial') notes.push(`The cost is ${Number(totals?.turns_with_estimated_cost) > 0 ? 'available' : 'known'} for ${priced} of ${turns} turns; the others have no cost, so the total is a floor.`);
  else if (totals?.cost_coverage === 'unknown') notes.push('No turn in this range reported a cost.');
  if (Number(totals?.turns_with_estimated_cost) > 0) notes.push(`${totals.turns_with_estimated_cost} ${Number(totals.turns_with_estimated_cost) === 1 ? 'turn uses' : 'turns use'} the dated model price list; that cost is estimated.`);
  if (totals?.partial) notes.push('Some turns ended before they reported their totals, so those figures are a floor.');
  return notes;
}

// One line of a breakdown by agent or model.
export function groupLine(group) {
  const parts = [];
  if (Number.isFinite(group?.agents)) parts.push(`${group.agents} ${group.agents === 1 ? 'agent' : 'agents'}`);
  parts.push(`${Number(group?.turns) || 0} ${Number(group?.turns) === 1 ? 'turn' : 'turns'}`);
  if (Number.isFinite(inputTotal(group)) || Number.isFinite(group?.tokens_out)) parts.push(`${inputSummary(group)} in / ${formatTokens(group?.tokens_out)} out`);
  parts.push(formatCost(group?.cost) + (group?.cost_estimated ? ' estimated' : ''));
  return parts.join(' \u00b7 ');
}
