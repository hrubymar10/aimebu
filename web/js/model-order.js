// The order every model list shows (the Spawn and Switch pickers, the role pools' default-agent choices, Settings → Harnesses & models):
// by name a-z, with a run of digits read as one number and larger numbers first — so claude-sonnet-5-5 sorts before claude-sonnet-5,
// claude-sonnet-4-5 and claude-sonnet-3-6, and gpt-6-sol before gpt-5.6-luna. A name the other continues (claude-sonnet-5 against
// claude-sonnet-5-5) sorts after it: the more specific version first. One comparator for every list, so the same model sits in the same
// place everywhere (scripts/test-model-order.cjs holds the examples).
const words = new Intl.Collator(undefined, { sensitivity: 'base' });
const runs = name => String(name).match(/\d+|\D+/g) || [];

export const compareModelNames = (one, other) => {
  const left = runs(one), right = runs(other);
  for (let at = 0; at < left.length || at < right.length; at++) {
    const a = left[at], b = right[at];
    if (a === undefined) return 1;
    if (b === undefined) return -1;
    if (/^\d/.test(a) && /^\d/.test(b)) {
      const byNumber = Number(b) - Number(a); // larger numbers first
      if (byNumber) return byNumber;
    } else {
      const byName = words.compare(a, b);
      if (byName) return byName;
    }
  }
  return 0;
};
