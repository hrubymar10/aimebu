import { signal } from './ui.js';
import { request } from './api.js';

// A person's three quick reactions: the emoji in the message toolbar (and in a message's menu on a phone), chosen in Settings -> Chat. They are kept on
// the server per user, so every device shows the same; until they are read, and when they cannot be, the defaults stand.
export const DEFAULT_QUICK_REACTIONS = ['👍', '🆗', '✅'];
export const quickReactions = signal(DEFAULT_QUICK_REACTIONS);

const valid = value => Array.isArray(value) && value.length === 3 && value.every(item => typeof item === 'string' && item);
let sessionGeneration = 0;
let loaded = false;
let loading = null;

export function loadQuickReactions() {
  if (loading) return loading;
  const generation = sessionGeneration;
  loading = (async () => {
    try {
      const stored = await request('/api/me/quick-reactions');
      if (generation === sessionGeneration) quickReactions.value = valid(stored?.emoji) ? stored.emoji : DEFAULT_QUICK_REACTIONS;
    } catch { /* the defaults stand */ }
    finally {
      if (generation === sessionGeneration) { loaded = true; loading = null; }
    }
  })();
  return loading;
}

// Sets slot `index` (0-2) to `emoji`; an emoji already in another slot swaps places with it, since a slot holds a different emoji each. Answers
// whether the server kept it (the shown row goes back to what the server holds when it did not).
export async function chooseQuickReaction(index, emoji) {
  const generation = sessionGeneration;
  if (!loaded) {
    if (!loading) return false;
    await loading;
    if (generation !== sessionGeneration || !loaded) return false;
  }
  const current = quickReactions.value, next = [...current], other = current.indexOf(emoji);
  if (other === index) return true;
  if (other >= 0) next[other] = current[index];
  next[index] = emoji;
  quickReactions.value = next;
  try {
    const saved = await request('/api/me/quick-reactions', { method: 'PUT', body: { emoji: next } });
    if (generation !== sessionGeneration) return false;
    if (valid(saved?.emoji)) quickReactions.value = saved.emoji;
    return true;
  } catch {
    if (generation === sessionGeneration) await loadQuickReactions();
    return false;
  }
}

export function resetQuickReactions() { sessionGeneration++; loaded = false; loading = null; quickReactions.value = DEFAULT_QUICK_REACTIONS; }
