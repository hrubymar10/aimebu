// Catalog slugs carry a provider when one is configured. A harness with no provider control shows its plain slugs: claude and codex have
// exactly one provider each, so a prefix beside their models is noise the value sent never carried. An unknown harness keeps the unknown/
// fallback the pool rows' unavailable entries show.
const providers = { pi: 'ollama-cloud', opencode: 'opencode', vibe: 'mistral' };
const plainSlugs = new Set(['claude', 'codex']);

export function modelChoice(slug, label, tool = '', note = '') {
  const id = String(slug || '');
  const family = String(tool || '').toLocaleLowerCase().split(/[\s(]/)[0];
  const text = id.includes('/') || plainSlugs.has(family) ? id : `${providers[family] || family || 'unknown'}/${id}`;
  return { text, title: [label || id, note].filter(Boolean).join(' · ') };
}

export function modelChoiceForMachine(slug, label, tool, note, machineName, machineCount) {
  const choice = modelChoice(slug, label, tool, note);
  return { text: `${choice.text}${machineCount > 1 ? ` — ${machineName}` : ''}`, title: [choice.title, machineName].filter(Boolean).join(' · ') };
}
