// One parser for what the "Go to message" dialog accepts: a plain message number, with or without the `#` the app
// writes in a reference and copies ("Copy link to #N" in the message menu), and with whitespace around the number; and
// a pasted link that carries such a `#N` reference in its fragment (message bodies render `#N` as a link to `#N`, so a
// copied address holds the number there, with or without a host, a query string or a trailing path). Anything else — an
// empty input, words, zero, a negative number, a link without a message number — is not a message number.
// Returns the number, or 0 when the input is none.
export const parseMessageJump = text => {
  const value = String(text ?? '').trim();
  const plain = /^#?\s*([1-9]\d*)$/.exec(value);
  if (plain) return Number(plain[1]);
  // A pasted link: the address form the app produces puts the reference in the fragment, so read it there. A relative
  // link (no host) is resolved against a placeholder base; only the fragment is read.
  if (!/^[a-z][a-z0-9+.-]*:/i.test(value) && !value.startsWith('/')) return 0;
  try {
    const reference = /^#([1-9]\d*)\b/.exec(new URL(value, 'https://aimebu.invalid/').hash);
    return reference ? Number(reference[1]) : 0;
  } catch { return 0; }
};
