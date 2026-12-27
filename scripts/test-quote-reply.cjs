'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

// The pure rules of quote reply (web/js/quote-reply.js): the escaped, bounded blockquote excerpt, where the popover
// sits for a selection's rectangle, and how the excerpt joins the draft at the caret.
const source = fs.readFileSync(path.join(__dirname, '..', 'web/js/quote-reply.js'), 'utf8')
  .replace(/^import .*;\n/gm, '').replace(/^export /gm, '');
const context = vm.createContext({});
vm.runInContext(source + '\nglobalThis.model = { QUOTE_EXCERPT_MAX, quoteExcerpt, quotePlacement, insertQuote };', context);
const { QUOTE_EXCERPT_MAX, quoteExcerpt, quotePlacement, insertQuote } = context.model;

async function main() {
  // The excerpt: one line, trimmed.
  assert.equal(quoteExcerpt('  hello  '), '> hello');
  // Several lines keep their breaks; an empty line stays an empty quote line, so the quote holds to the end.
  assert.equal(quoteExcerpt('one\n\nthree'), '> one\n>\n> three');
  assert.equal(quoteExcerpt('one\n   \nthree'), '> one\n>\n> three');
  // Windows line endings read like the draft's.
  assert.equal(quoteExcerpt('one\r\n\rtwo'), '> one\n>\n> two');
  // Nothing to quote: no excerpt, no reply.
  assert.equal(quoteExcerpt(''), '');
  assert.equal(quoteExcerpt('   \n  '), '');
  assert.equal(quoteExcerpt(null), '');

  // Escaping: a backslash first, so the escapes that follow stand.
  assert.equal(quoteExcerpt('a\\@b'), '> a\\\\\\@b');
  // A mention in the quoted text is never live: the server reads \\@ as escaped prose.
  assert.equal(quoteExcerpt('ping @ada and @everyone now'), '> ping \\@ada and \\@everyone now');
  // A message or room reference in the quoted text is never live either: its # is escaped.
  assert.equal(quoteExcerpt('see #12 and #room_01MAT4HZXPN166XBX2G1VZ993Y'), '> see \\#12 and \\#room_01MAT4HZXPN166XBX2G1VZ993Y');
  // A # inside a URL, an autolink or a Markdown link is escaped too; markdown.js consumes it inside the link.
  assert.equal(quoteExcerpt('see https://x/y#12 now'), '> see https://x/y\\#12 now');
  assert.equal(quoteExcerpt('see <https://x/y#12> now'), '> see <https://x/y\\#12> now');
  assert.equal(quoteExcerpt('see [page](https://x/y#12) now'), '> see [page](https://x/y\\#12) now');
  // @ and ~ inside a URL, an autolink or a Markdown link destination are escaped the same way as its #.
  assert.equal(quoteExcerpt('see https://x.test/@ada#12 now'), '> see https://x.test/\\@ada\\#12 now');
  assert.equal(quoteExcerpt('see <https://x.test/@ada#12> now'), '> see <https://x.test/\\@ada\\#12> now');
  assert.equal(quoteExcerpt('see <mailto:a@b.test> and https://x/y#12 now'), '> see <mailto:a\\@b.test> and https://x/y\\#12 now');
  assert.equal(quoteExcerpt('see [page](https://x.test/@ada#12) now'), '> see [page](https://x.test/\\@ada\\#12) now');
  assert.equal(quoteExcerpt('see https://example.test/~user/y#12 now'), '> see https://example.test/\\~user/y\\#12 now');
  assert.equal(quoteExcerpt('see <https://example.test/~user/y#12> now'), '> see <https://example.test/\\~user/y\\#12> now');
  assert.equal(quoteExcerpt('see [page](https://example.test/~user/y#12) now'), '> see [page](https://example.test/\\~user/y\\#12) now');
  // A link label's @, and an unsupported link's label and destination, are escaped prose too.
  assert.equal(quoteExcerpt('[see @ada #12](https://x.test/@ada#12)'), '> [see \\@ada \\#12](https://x.test/\\@ada\\#12)');
  assert.equal(quoteExcerpt('[#12](/relative#12) [@ada](/relative)'), '> [\\#12](/relative\\#12) [\\@ada](/relative)');
  // A URL inside emphasis or <u> is escaped the same way and parsed as a link by markdown.js.
  assert.equal(quoteExcerpt('**see https://x/y#12**'), '> **see https://x/y\\#12**');
  assert.equal(quoteExcerpt('*see https://x/y#12*'), '> *see https://x/y\\#12*');
  assert.equal(quoteExcerpt('_see https://x/y#12_'), '> _see https://x/y\\#12_');
  assert.equal(quoteExcerpt('<u>see https://x/y#12</u>'), '> <u>see https://x/y\\#12</u>');
  // An inline code span stays a code span, its # and @ inside code: not escaped, not a reference or mention.
  assert.equal(quoteExcerpt('code `x` here'), '> code `x` here');
  assert.equal(quoteExcerpt('code `a #12 b` span'), '> code `a #12 b` span');
  assert.equal(quoteExcerpt('code ``a #12 b`` span'), '> code ``a #12 b`` span');
  // No fence can open inside the quote and swallow the rest of the draft: fenced backticks and tildes stay escaped.
  assert.equal(quoteExcerpt('```\n@scout\n```'), '> \\`\\`\\`\n> \\@scout\n> \\`\\`\\`');
  assert.equal(quoteExcerpt('~~~\ntext\n~~~'), '> \\~\\~\\~\n> text\n> \\~\\~\\~');
  // A quoted line that starts with > only nests the quote; it cannot end it.
  assert.equal(quoteExcerpt('> deeper'), '> > deeper');

  // The bound: the excerpt is capped in its own characters, the cut is clean (no dangling escape, no trailing spaces) and says it was cut.
  assert.equal(QUOTE_EXCERPT_MAX, 400);
  const long = 'word '.repeat(200);
  const cut = quoteExcerpt(long);
  assert.ok(cut.length <= QUOTE_EXCERPT_MAX, `the excerpt is bounded: ${cut.length}`);
  assert.ok(cut.endsWith('…'), 'a cut excerpt says so');
  assert.ok(!cut.endsWith('\\ …'), 'no escape is left without its character');
  assert.ok(!/\s$/.test(cut.slice(0, -2)), 'the cut does not leave trailing spaces');
  // A selection of only @s cannot escape the bound by escaping.
  const ats = quoteExcerpt('@'.repeat(500));
  assert.ok(ats.length <= QUOTE_EXCERPT_MAX, `@s stay bounded: ${ats.length}`);
  // An over-long cut inside a link leaves its escaped # and @ literal, never live.
  const cutLink = quoteExcerpt('x'.repeat(390) + ' [#12](https://x/y#12) tail');
  assert.ok(cutLink.length <= QUOTE_EXCERPT_MAX && cutLink.endsWith('…') && cutLink.includes('\\#12'), 'the cut link excerpt is bounded, marked and keeps its # escaped');
  assert.ok(!/(^|[^\\])#12/.test(cutLink), 'the cut link leaves no unescaped #12');
  const cutMention = quoteExcerpt('x'.repeat(380) + ' [@ada #12](https://x/y#12) tail');
  assert.ok(cutMention.length <= QUOTE_EXCERPT_MAX && cutMention.endsWith('…') && cutMention.includes('\\@') && cutMention.includes('\\#'), 'the cut mention excerpt is bounded, marked and keeps its @ and # escaped');
  assert.ok(!/(^|[^\\])@ada/.test(cutMention) && !/(^|[^\\])#12/.test(cutMention), 'the cut mention leaves no unescaped @ada or #12');

  // Placement: over the selection when there is room, under it when there is not, clamped inside the viewport.
  const viewport = { width: 1000, height: 800 };
  const size = { width: 120, height: 30 };
  // The module runs in a vm, so its answers' prototypes are the vm's: compared through JSON.
  const plain = value => JSON.parse(JSON.stringify(value));
  assert.deepEqual(plain(quotePlacement({ left: 500, right: 600, top: 200, bottom: 220 }, { ...size, viewport })), { left: 490, top: 164 });
  assert.deepEqual(plain(quotePlacement({ left: 500, right: 600, top: 20, bottom: 40 }, { ...size, viewport })), { left: 490, top: 46 }, 'no room above: under the selection');
  assert.deepEqual(plain(quotePlacement({ left: -50, right: 60, top: 200, bottom: 220 }, { ...size, viewport })), { left: 8, top: 164 }, 'clamped to the viewport at the left');
  assert.deepEqual(plain(quotePlacement({ left: 950, right: 1050, top: 200, bottom: 220 }, { ...size, viewport })), { left: 872, top: 164 }, 'clamped to the viewport at the right');
  assert.deepEqual(plain(quotePlacement({ left: 500, right: 600, top: 20, bottom: 790 }, { ...size, viewport })), { left: 490, top: 762 }, 'no room above or below: inside the viewport');
  assert.ok(Number.isInteger(quotePlacement({ left: 500.4, right: 600.6, top: 200, bottom: 220 }, { ...size, viewport }).left), 'whole pixels');

  // The draft gains the excerpt at the caret.
  assert.deepEqual(plain(insertQuote('', 0, 0, '> quoted')), { text: '> quoted\n\n', caret: 10 }, 'an empty draft: the quote, a blank line, the caret below');
  assert.deepEqual(plain(insertQuote('before', 6, 6, '> quoted')), { text: 'before\n> quoted\n\n', caret: 17 }, 'at the end of a line: the quote starts on its own line');
  assert.deepEqual(plain(insertQuote('a\nb', 1, 1, '> quoted')), { text: 'a\n> quoted\nb', caret: 10 }, 'mid-text: one line ends the quote, the draft continues');
  assert.deepEqual(plain(insertQuote('a\nb', 3, 3, '> quoted')), { text: 'a\nb\n> quoted\n\n', caret: 14 }, 'at the end after a newline: no extra leading break');
  assert.deepEqual(plain(insertQuote('head tail', 4, 5, '> quoted')), { text: 'head\n> quoted\ntail', caret: 14 }, 'a selected range is replaced, the quote takes its place');

  console.log('quote reply rules: ok');
}

main().catch(error => { console.error(error); process.exitCode = 1; });
