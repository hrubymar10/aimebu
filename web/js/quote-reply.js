// Quoting a message (or a selection in one) into a reply: the pure rules, import-free so `make test-web` runs them in a vm.
// The excerpt is a bounded Markdown blockquote the composer receives as ordinary draft text, so the reply is an ordinary
// reply (the composer's reply chip names the source message; the send carries its `reply_to` like any reply's).

// The excerpt's bound, in the characters it occupies in the draft (after escaping, so a long selection of `@`s cannot
// grow past it either). Small enough to keep a quoted sentence a quote and not a message of its own.
export const QUOTE_EXCERPT_MAX = 400;

// The selection's plain text as a quoted excerpt: every line carries the `> ` prefix, so the quote can never end
// inside the excerpt and let what follows the draft's own words read as the quoted author's. What could go live
// inside the quote is escaped with the one escape the chat's Markdown has (a backslash before the character):
// a backslash first, so the escapes that follow stand, then a backtick, a tilde, `@` and `#`, so no fence can open
// inside the quote and swallow the rest of the draft and no mention or reference named in the quoted text is live
// (the server reads `\@` as escaped prose, the renderer shows it as `@`, and markdown.js consumes these escapes
// inside URLs, autolinks and link destinations before building a link, so a quoted link keeps its shape). Inline
// code spans stay as written, so a quoted code span stays a `code` element with its `#` and `@` inside code rather than
// escaped text. Everything else keeps the text as the person selected it and renders through the same rules as any
// draft: inside the quote a heading, a list or a link is the quoted text's own shape, never a way out of it; a bare
// entity id still resolves to its chip or link.
function codeRanges(source) {
  const code = new Uint8Array(source.length);
  for (let i = 0; i < source.length;) {
    const character = source[i];
    if (character === '\\' && i + 1 < source.length) { i += 2; continue; }
    if (character === '`') {
      const run = source.slice(i).match(/^`+/)[0];
      const end = run.length <= 2 ? source.indexOf(run, i + run.length) : -1;
      if (end >= 0) { code.fill(1, i, end + run.length); i = end + run.length; continue; }
      i += run.length; continue;
    }
    i++;
  }
  return code;
}
const EXCERPT_ESCAPES = '\\`~@#';
function escapeExcerpt(source, code, preserveCode) {
  let escaped = '';
  for (let i = 0; i < source.length; i++) {
    const character = source[i];
    if (preserveCode && code[i]) escaped += character;
    else if (EXCERPT_ESCAPES.includes(character)) escaped += `\\${character}`;
    else escaped += character;
  }
  return escaped;
}
const quoteLines = escaped => escaped.split('\n').map(line => (line.trim() ? `> ${line}` : '>')).join('\n');
export function quoteExcerpt(text) {
  const clean = String(text ?? '').replace(/\r\n?/g, '\n').trim();
  if (!clean) return '';
  const code = codeRanges(clean);
  let quoted = quoteLines(escapeExcerpt(clean, code, true));
  if (quoted.length <= QUOTE_EXCERPT_MAX) return quoted;
  // A cut through a preserved code span would expose its raw text: escape every span when the bound bites.
  quoted = quoteLines(escapeExcerpt(clean, code, false));
  if (quoted.length <= QUOTE_EXCERPT_MAX) return quoted;
  // Cut short of the bound, drop an escape that lost the character it escaped, and say the text was cut.
  const cut = quoted.slice(0, QUOTE_EXCERPT_MAX - 2).replace(/\\+$/, '').replace(/\s+$/, '');
  return `${cut} …`;
}

// Where the popover goes for a selection's viewport rectangle, given the popover's own size and the viewport's:
// over the selection when there is room for it there, under it when there is not, and inside the viewport either
// way (half the selection's width out on either side at the narrowest). Whole pixels, so the fixed-position
// popover does not blur.
export function quotePlacement(rect, { width, height, viewport }) {
  const MARGIN = 8, GAP = 6;
  const left = Math.min(Math.max(MARGIN, (rect.left + rect.right) / 2 - width / 2), Math.max(MARGIN, viewport.width - MARGIN - width));
  const above = rect.top - GAP - height >= MARGIN;
  const top = above ? rect.top - GAP - height : Math.min(rect.bottom + GAP, Math.max(MARGIN, viewport.height - MARGIN - height));
  return { left: Math.round(left), top: Math.round(top) };
}

// The draft text around the caret (start..end) gains the excerpt: a line of its own where the caret ended a line
// already, and after it a line's end, or — at the draft's very end — a blank line, so the reply's own words start
// below the quote. Answers the new text and where the caret goes (after the excerpt's last line).
export function insertQuote(text, start, end, excerpt) {
  const before = String(text).slice(0, start), after = String(text).slice(end);
  const lead = before && !before.endsWith('\n') ? '\n' : '';
  const tail = after ? (after.startsWith('\n') ? '' : '\n') : '\n\n';
  const body = lead + excerpt + tail;
  return { text: before + body + after, caret: start + body.length };
}
