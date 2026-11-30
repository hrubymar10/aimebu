// Catalog slugs carry a provider when one is configured. Plain slugs use the harness's built-in provider.
const providers = { claude: 'anthropic', codex: 'openai', pi: 'ollama-cloud', opencode: 'opencode', vibe: 'mistral' };

export function modelChoice(slug, label, tool = '', note = '') {
  const id = String(slug || '');
  const family = String(tool || '').toLocaleLowerCase().split(/[\s(]/)[0];
  const text = id.includes('/') ? id : `${providers[family] || family || 'unknown'}/${id}`;
  return { text, title: [label || id, note].filter(Boolean).join(' · ') };
}

export function modelChoiceForMachine(slug, label, tool, note, machineName, machineCount) {
  const choice = modelChoice(slug, label, tool, note);
  return { text: `${choice.text}${machineCount > 1 ? ` — ${machineName}` : ''}`, title: [choice.title, machineName].filter(Boolean).join(' · ') };
}
