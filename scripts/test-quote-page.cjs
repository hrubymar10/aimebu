// Quote reply in the page (web/js/quote-popover.js, the toolbar's Quote button in message-actions.js): the popover a
// selection inside one message opens, its dismissal, the quote into a reply to its message, and the rules around it —
// a selection across two messages is no quote, a code block quotes its plain text escaped, a typed blockquote still
// resolves while the quote action's #N and #room_ references stay literal and bare entity ids still resolve, a thread
// entry quotes its own row, a restricted room and a system message offer no quote, touch quotes through the toolbar's
// button. Fixture page, real modules, real Chromium; part of `make test-ui`.
'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const http = require('node:http');
const path = require('node:path');
const { gotoPage, rootedEvaluate } = require('./page-goto.cjs');
const { chromiumPath } = require('./chromium-path.cjs');
let puppeteer;
try { puppeteer = require('puppeteer-core'); } catch { puppeteer = require('/usr/local/lib/node_modules/puppeteer-core'); }

const root = path.join(__dirname, '..', 'web');
const indexHtml = fs.readFileSync(path.join(root, 'index.html'), 'utf8');
const importMap = /<script type="importmap">.*?<\/script>/s.exec(indexHtml)[0];
// Four rows: two quotable messages (the first carries a marked span to select, a code block and a live mention), a
// thread entry of the first message (a thread root has a row in both lists), and a system notice, which offers no
// quote. The first row's .message-actions bar is filled by the test (drawMessageActions).
const row = (id, body) => `<article class="chat-msg" data-message-id="${id}" data-no="${id.slice(1)}"><div class="message-actions" role="toolbar"></div><div class="chat-msg-bubble"><div class="chat-msg-body">${body}</div></div></article>`;
const rows = [
  row('m1', 'Before <span id="sel1">quoted text here</span> after <pre><code id="code1">@scout and ```fenced```</code></pre> <span id="mention1">@ada</span>').replace('<div class="message-actions" role="toolbar"></div>', '<div class="message-actions" role="toolbar" data-built="1"></div>'),
  row('m2', 'Second <span id="sel2">message body</span>'),
  `<article class="chat-msg thread-entry" data-message-id="m1" data-no="1"><div class="chat-msg-bubble"><div class="chat-msg-body"><span id="selThread">thread copy text</span></div></div></article>`,
  `<article class="chat-msg chat-msg-system" data-message-id="m3" data-no="3"><div class="chat-msg-bubble"><div class="chat-msg-body"><span id="sel3">system note text</span></div></div></article>`,
];
// The first row's toolbar sits above its row, so the fixture starts with room for it: a spacer keeps the toolbar of
// the first row on-screen, where a hover (the real page reveals the toolbar the same way) can reach it.
const fixture = `<!doctype html><html><head><meta charset="utf-8"><link rel="stylesheet" href="/css/layers.css"><link rel="stylesheet" href="/css/reset.css"><link rel="stylesheet" href="/css/tokens.css"><link rel="stylesheet" href="/css/base.css"><link rel="stylesheet" href="/css/layout.css"><link rel="stylesheet" href="/css/components-v1.css"><link rel="stylesheet" href="/css/components-app.css"><link rel="stylesheet" href="/css/components-extra.css"><link rel="stylesheet" href="/css/winter-mode.css"><link rel="stylesheet" href="/css/themes.css"><link rel="stylesheet" href="/css/utilities.css">${importMap}</head><body><main class="app"><section class="chat"><div id="messages" class="messages"><div style="height:80px"></div>${rows.join('\n')}</div></section></main></body></html>`;
const types = { '.css': 'text/css', '.js': 'text/javascript', '.mjs': 'text/javascript' };
const server = http.createServer((req, res) => {
  const url = new URL(req.url, 'http://x');
  if (url.pathname === '/fixture.html') { res.writeHead(200, { 'Content-Type': 'text/html' }); res.end(fixture); return; }
  const file = path.join(root, url.pathname);
  if (!file.startsWith(root) || !fs.existsSync(file) || fs.statSync(file).isDirectory()) { res.writeHead(404); res.end(); return; }
  res.writeHead(200, { 'Content-Type': types[path.extname(file)] || 'application/octet-stream' });
  res.end(fs.readFileSync(file));
});

const settle = () => new Promise(resolve => setTimeout(resolve, 80));

// The center of an element in viewport pixels, for the mouse to press at.
const centerOf = (page, selector) => page.evaluate(selector => {
  const box = document.querySelector(selector).getBoundingClientRect();
  return { x: box.left + box.width / 2, y: box.top + box.height / 2, left: box.left, right: box.right, top: box.top, bottom: box.bottom, width: box.width, height: box.height };
}, selector);

// A real drag across part of one element: a selection the browser itself made, and the pointerup that ends it.
async function dragAcross(page, selector) {
  const box = await centerOf(page, selector);
  await page.mouse.move(Math.round(box.left + box.width * 0.2), Math.round(box.y));
  await page.mouse.down();
  await page.mouse.move(Math.round(box.left + box.width * 0.8), Math.round(box.y), { steps: 6 });
  await page.mouse.up();
}

// An exact selection over one element (a Range over the whole of it), ended by a mouse pointerup on it: the module
// reads the live selection, so the excerpt is exact. The synthetic pointer is the same event a real drag ends with.
const selectExact = (page, selector) => page.evaluate(selector => {
  const target = document.querySelector(selector);
  const range = document.createRange();
  range.selectNodeContents(target);
  const selection = getSelection();
  selection.removeAllRanges();
  selection.addRange(range);
  target.dispatchEvent(new PointerEvent('pointerup', { bubbles: true, pointerType: 'mouse', button: 0 }));
}, selector);

// The same selection without the pointerup: for the toolbar's button, which stashes the selection on its press.
const selectOnly = (page, selector) => page.evaluate(selector => {
  const target = document.querySelector(selector);
  const range = document.createRange();
  range.selectNodeContents(target);
  const selection = getSelection();
  selection.removeAllRanges();
  selection.addRange(range);
}, selector);

async function main() {
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  const origin = `http://127.0.0.1:${server.address().port}`;
  const browser = await puppeteer.launch({ executablePath: chromiumPath(), headless: true, args: ['--no-sandbox', '--disable-setuid-sandbox', '--disable-dev-shm-usage'] });
  try {
    const page = await browser.newPage();
    await page.setViewport({ width: 1000, height: 800 });
    await gotoPage(page, `${origin}/fixture.html`);
    // The stub chat records what the popover and the toolbar quote, the way Chat.quoteInto would receive it, and
    // answers the calls the message toolbar's other buttons would make.
    await rootedEvaluate(page, async () => {
      const { initQuoteReply, quoteMessage } = await import('/js/quote-popover.js');
      const messages = {
        m1: { id: 'm1', no: 1, author_kind: 'user', body: 'Before quoted text here after @scout and ```fenced``` @ada' },
        m2: { id: 'm2', no: 2, author_kind: 'user', body: 'Second message body' },
        m3: { id: 'm3', no: 3, author_kind: 'system', body: 'system note text' },
      };
      window.__quotes = [];
      window.__messages = messages;
      window.__quoteMessage = quoteMessage;
      window.__chat = {
        room: { restricted: false },
        draft: { disabled: false },
        entryMessage: id => messages[id],
        quoteInto: (message, excerpt) => { window.__quotes.push({ id: message.id, excerpt }); return true; },
        toggleReaction: () => {},
        setReply: () => {},
        openConversation: () => {},
        threadLabel: () => 'Replies',
      };
      initQuoteReply(window.__chat);
    });

    // A real drag over one message's text opens the popover over the selection, with its one button.
    await dragAcross(page, '#sel1');
    await settle();
    const sel1 = await centerOf(page, '#sel1');
    const shown = await page.evaluate(() => {
      const popover = document.querySelector('.quote-popover');
      if (!popover) return null;
      const place = popover.getBoundingClientRect();
      const style = getComputedStyle(popover);
      return { text: popover.textContent.trim(), left: place.left, top: place.top, right: place.right, bottom: place.bottom, position: style.position };
    });
    assert.ok(shown, 'a selection inside one message opens the popover');
    const buttonShape = await page.evaluate(() => {
      const button = document.querySelector('.quote-popover .quote-popover-btn');
      if (!button) return null;
      return { text: button.textContent.trim(), glyph: !!button.querySelector('svg'), title: button.title, label: button.getAttribute('aria-label'), classes: button.className };
    });
    assert.ok(buttonShape, 'the popover holds its one button');
    assert.deepEqual([buttonShape.text, buttonShape.glyph, buttonShape.title, buttonShape.label], ['', true, 'Quote the selected text in a reply', 'Quote the selected text in a reply'], 'the popover\u2019s button is an icon with a tooltip and an aria-label, no text');
    assert.match(buttonShape.classes, /quiet-glyph/, 'the button is quiet, the accent on hover and focus');
    assert.equal(shown.position, 'fixed', 'the popover is fixed to the viewport');
    assert.ok(shown.left >= 0 && shown.top >= 0 && shown.right <= 1000 && shown.bottom <= 800, `the popover sits inside the viewport: ${JSON.stringify(shown)}`);
    assert.ok(shown.bottom <= sel1.top || shown.top >= sel1.bottom, `the popover does not cover the selection: ${JSON.stringify({ shown, sel1 })}`);

    // The button quotes the selection into a reply to its message; the popover and the highlight go with it.
    const button = await centerOf(page, '.quote-popover .quote-popover-btn');
    await page.mouse.click(button.x, button.y);
    await settle();
    let quotes = await page.evaluate(() => window.__quotes);
    assert.equal(quotes.length, 1, 'the button quotes once');
    assert.equal(quotes[0].id, 'm1');
    assert.ok(quotes[0].excerpt.startsWith('> ') && quotes[0].excerpt.length > 2, `the excerpt is a blockquote of the selection: ${JSON.stringify(quotes[0])}`);
    assert.equal(await page.evaluate(() => !!document.querySelector('.quote-popover')), false, 'the popover closes with the quote');
    assert.equal(await page.evaluate(() => String(getSelection())), '', 'the highlight goes with the popover');

    // The exact selection quotes exactly: the marked span, escaped into a blockquote.
    await selectExact(page, '#sel1');
    await settle();
    await page.mouse.click((await centerOf(page, '.quote-popover .quote-popover-btn')).x, (await centerOf(page, '.quote-popover .quote-popover-btn')).y);
    await settle();
    quotes = await page.evaluate(() => window.__quotes);
    assert.equal(quotes.length, 2);
    assert.equal(quotes[1].excerpt, '> quoted text here');

    // A selection across two messages is no quote of one message: no popover.
    await page.evaluate(() => {
      const range = document.createRange();
      range.setStartBefore(document.querySelector('#sel1'));
      range.setEndAfter(document.querySelector('#sel2'));
      const selection = getSelection();
      selection.removeAllRanges();
      selection.addRange(range);
      document.querySelector('#sel2').dispatchEvent(new PointerEvent('pointerup', { bubbles: true, pointerType: 'mouse', button: 0 }));
    });
    await settle();
    assert.equal(await page.evaluate(() => !!document.querySelector('.quote-popover')), false, 'a selection across two messages opens no popover');
    assert.equal((await page.evaluate(() => window.__quotes)).length, 2, 'and quotes nothing');

    // A selection inside a code block quotes its plain text, escaped: no fence can open in the quote, no mention is live.
    await selectExact(page, '#code1');
    await settle();
    await page.mouse.click((await centerOf(page, '.quote-popover .quote-popover-btn')).x, (await centerOf(page, '.quote-popover .quote-popover-btn')).y);
    await settle();
    quotes = await page.evaluate(() => window.__quotes);
    assert.equal(quotes.length, 3);
    assert.equal(quotes[2].excerpt, '> \\@scout and \\`\\`\\`fenced\\`\\`\\`', 'the code block\u2019s plain text is quoted, fence and mention escaped');

    // A live mention in ordinary text is escaped too: the quote reads as prose, not as a ping.
    await selectExact(page, '#mention1');
    await settle();
    await page.mouse.click((await centerOf(page, '.quote-popover .quote-popover-btn')).x, (await centerOf(page, '.quote-popover .quote-popover-btn')).y);
    await settle();
    quotes = await page.evaluate(() => window.__quotes);
    assert.equal(quotes.length, 4);
    assert.equal(quotes[3].excerpt, '> \\@ada');

    // Escape, a press outside the popover, and a scroll each dismiss it without quoting. The scroll waits out the
    // grace that keeps a popover over the drag that opened it.
    for (const [name, act] of [
      ['Escape', () => page.keyboard.press('Escape')],
      ['a press outside', () => page.mouse.click(990, 790)],
      ['a scroll', () => page.evaluate(() => document.querySelector('#messages').dispatchEvent(new Event('scroll')))],
    ]) {
      await selectExact(page, '#sel2');
      await settle();
      assert.ok(await page.evaluate(() => !!document.querySelector('.quote-popover')), `${name}: the popover is open before the dismissal`);
      if (name === 'a scroll') await new Promise(resolve => setTimeout(resolve, 250));
      await act();
      await settle();
      assert.equal(await page.evaluate(() => !!document.querySelector('.quote-popover')), false, `${name} dismisses the popover`);
      assert.equal((await page.evaluate(() => window.__quotes)).length, 4, `${name} quotes nothing`);
    }

    // A touch pointerup never opens the popover (the platform's own selection menu competes with it): the message
    // toolbar's Quote action is the touch path.
    await page.evaluate(() => {
      const target = document.querySelector('#sel2');
      const range = document.createRange();
      range.selectNodeContents(target);
      const selection = getSelection();
      selection.removeAllRanges();
      selection.addRange(range);
      target.dispatchEvent(new PointerEvent('pointerup', { bubbles: true, pointerType: 'touch', button: 0 }));
    });
    await settle();
    assert.equal(await page.evaluate(() => !!document.querySelector('.quote-popover')), false, 'a touch pointerup opens no popover');
    assert.equal((await page.evaluate(() => window.__quotes)).length, 4);

    // A system message offers no quote.
    await selectExact(page, '#sel3');
    await settle();
    assert.equal(await page.evaluate(() => !!document.querySelector('.quote-popover')), false, 'a system message opens no popover');

    // The message toolbar's Quote button (message-actions.js): the real toolbar, drawn into the fixture's bar.
    await rootedEvaluate(page, async () => {
      const { drawMessageActions, wakeMessageActions } = await import('/js/message-actions.js');
      const bar = document.querySelector('[data-message-id="m1"] .message-actions');
      drawMessageActions(bar, { chat: window.__chat, message: window.__chat.entryMessage('m1'), label: 'Replies', thread: false });
      // The row is reached: the placeholder gives way to the real buttons, the way Chat.wakeActions does.
      wakeMessageActions(window.__chat, bar, window.__chat.entryMessage('m1'));
    });
    const toolbar = await page.evaluate(() => ({
      quote: !!document.querySelector('[data-message-id="m1"] .message-quote'),
      label: document.querySelector('[data-message-id="m1"] .message-quote')?.getAttribute('aria-label'),
      reply: !!document.querySelector('[data-message-id="m1"] .message-reply'),
    }));
    assert.ok(toolbar.quote, 'the toolbar holds a Quote button');
    assert.equal(toolbar.label, 'Quote #1 in reply');
    assert.ok(toolbar.reply, 'the reply button is still there');

    // A pointerup that lands on one of the row's own controls never opens the popover over it.
    await page.evaluate(() => document.querySelector('[data-message-id="m1"] .message-quote')
      .dispatchEvent(new PointerEvent('pointerup', { bubbles: true, pointerType: 'mouse', button: 0 })));
    await settle();
    assert.equal(await page.evaluate(() => !!document.querySelector('.quote-popover')), false, 'a pointerup on the toolbar\u2019s own button opens no popover');

    // A press on the button keeps the selection (the press's default is prevented): the click quotes what was
    // selected, not the whole message.
    // A press on the button stashes the selection (a browser may clear the selection between the press and the
    // click): the press, the selection gone, and the click still quote what was selected, not the whole message.
    await page.evaluate(() => {
      const target = document.querySelector('#sel1');
      const range = document.createRange();
      range.selectNodeContents(target);
      const selection = getSelection();
      selection.removeAllRanges();
      selection.addRange(range);
      const button = document.querySelector('[data-message-id="m1"] .message-quote');
      button.dispatchEvent(new MouseEvent('mousedown', { bubbles: true, cancelable: true })); // the press stashes
      selection.removeAllRanges(); // what a browser's default press would do to the selection
      button.click();
    });
    await settle();
    quotes = await page.evaluate(() => window.__quotes);
    assert.equal(quotes.length, 5);
    assert.equal(quotes[4].excerpt, '> quoted text here', 'the toolbar quotes the selection the press kept');

    // The keyboard path: the focused button quotes the whole message when there is no selection.
    await page.evaluate(() => { getSelection().removeAllRanges(); document.querySelector('[data-message-id="m1"] .message-quote').focus(); });
    await page.keyboard.press('Enter');
    await settle();
    quotes = await page.evaluate(() => window.__quotes);
    assert.equal(quotes.length, 6);
    assert.equal(quotes[5].excerpt, '> Before quoted text here after \\@scout and \\`\\`\\`fenced\\`\\`\\` \\@ada', 'without a selection the toolbar quotes the whole message, escaped');
    assert.equal(await page.evaluate(() => !!document.querySelector('.quote-popover')), false, 'the toolbar path opens no popover');

    // A thread root has a row in the room list and another in the thread panel: a selection in the thread entry quotes
    // that row's selection, not the first matching article in the document.
    await selectExact(page, '#selThread');
    await settle();
    assert.ok(await page.evaluate(() => !!document.querySelector('.quote-popover')), 'a selection in the thread entry opens the popover');
    await page.mouse.click((await centerOf(page, '.quote-popover .quote-popover-btn')).x, (await centerOf(page, '.quote-popover .quote-popover-btn')).y);
    await settle();
    quotes = await page.evaluate(() => window.__quotes);
    assert.equal(quotes.length, 7);
    assert.equal(quotes[6].id, 'm1');
    assert.equal(quotes[6].excerpt, '> thread copy text', 'the selection in the thread entry quotes into its message');

    // A blockquote a person types is ordinary Markdown: its references still resolve. The quote action's blockquote
    // keeps #N and #room_ literal through the quote excerpt's escapes, while bare entity ids still resolve as chips or
    // links and the escaped mention stays prose.
    const references = await rootedEvaluate(page, async () => {
      const { quoteExcerpt } = await import('/js/quote-reply.js');
      const { renderMarkdown } = await import('/js/markdown.js');
      const { renderEntityRefs } = await import('/js/entity-refs.js');
      const room = 'room_01MAT4HZXPN166XBX2G1VZ993Y';
      const cmd = 'cmd_01COMMAND0000000000000000';
      const agent = 'agt_01ADA00000000000000000000';
      const user = 'usr_01WREN000000000000000000';
      const source = `refs #12 #${room} ${room} ${agent} ${user} ${cmd} msg_01MESSAGE00000000000000000 @ada`;
      const ctx = {
        entities: [
          { id: room, name: 'P2 room', kind: 'room' },
          { id: agent, name: 'ada', kind: 'agent' },
          { id: user, name: 'wren', kind: 'user' },
        ],
        agents: [{ id: agent, slug: 'ada' }],
        users: [{ id: user, login: 'wren' }],
        commands: [{ id: cmd, label: 'build' }],
        messages: new Map([['msg_01MESSAGE00000000000000000', { id: 'msg_01MESSAGE00000000000000000', no: 77 }]]),
        mentionIndex: { resolve: token => token === 'ada' ? 'mention' : null, isSelf: () => false, opensProfile: () => false },
      };
      const typed = document.createElement('div');
      typed.append(renderMarkdown('> see #12'));
      renderEntityRefs(typed, ctx);
      const quoted = document.createElement('div');
      quoted.append(renderMarkdown(quoteExcerpt(source)));
      renderEntityRefs(quoted, ctx);
      const plain = document.createElement('div');
      plain.append(renderMarkdown(source));
      renderEntityRefs(plain, ctx);
      const urls = document.createElement('div');
      urls.append(renderMarkdown(quoteExcerpt('see https://x/y#12 now <https://x/y#12> [page](https://x/y#12)')));
      renderEntityRefs(urls, ctx);
      const atUrls = document.createElement('div');
      atUrls.append(renderMarkdown(quoteExcerpt('see https://x.test/@ada now <https://x.test/@ada> <mailto:a@b.test> [page](https://x.test/@ada) [see @ada](https://x.test/@ada)')));
      renderEntityRefs(atUrls, ctx);
      const atUrlLabel = [...atUrls.querySelectorAll('blockquote a')].find(link => link.textContent === 'see @ada');
      const tildeUrls = document.createElement('div');
      tildeUrls.append(renderMarkdown(quoteExcerpt('see https://example.test/~user/y now <https://example.test/~user/y> [page](https://example.test/~user/y)')));
      renderEntityRefs(tildeUrls, ctx);
      const emphasisUrls = document.createElement('div');
      emphasisUrls.append(renderMarkdown(quoteExcerpt('**https://x.test/~user/a#12** *https://x.test/@ada* _https://x.test/b#9_ <u>https://x.test/~c</u>')));
      renderEntityRefs(emphasisUrls, ctx);
      const relative = document.createElement('div');
      relative.append(renderMarkdown(quoteExcerpt('[#12](/relative#12) [@ada](/relative) [@agt_01ADA00000000000000000000](/relative) [page](ftp://x.test/a#12)')));
      renderEntityRefs(relative, ctx);
      const cutRef = document.createElement('div');
      const cutRefExcerpt = quoteExcerpt('x'.repeat(390) + ' [#12](https://x/y#12) tail');
      cutRef.append(renderMarkdown(cutRefExcerpt));
      renderEntityRefs(cutRef, ctx);
      const cutAt = document.createElement('div');
      const cutAtExcerpt = quoteExcerpt('x'.repeat(380) + ' [@ada #12](https://x/y#12) tail');
      cutAt.append(renderMarkdown(cutAtExcerpt));
      renderEntityRefs(cutAt, ctx);
      const atIds = document.createElement('div');
      atIds.append(renderMarkdown(quoteExcerpt(`@${agent} @${user}`)));
      renderEntityRefs(atIds, ctx);
      const codeSpan = document.createElement('div');
      codeSpan.append(renderMarkdown(quoteExcerpt('code `a #12 b` span')));
      renderEntityRefs(codeSpan, ctx);
      return {
        typedBlockquote: !!typed.querySelector('blockquote'),
        typedText: typed.textContent,
        typedRefs: [...typed.querySelectorAll('blockquote a')].map(link => [link.className, link.getAttribute('href'), link.textContent]),
        blockquote: !!quoted.querySelector('blockquote'),
        quotedText: quoted.textContent,
        escaped: [...quoted.querySelectorAll('blockquote .md-escaped')].map(span => span.textContent),
        quotedLinks: [...quoted.querySelectorAll('blockquote a')].map(link => [link.className, link.getAttribute('href'), link.textContent]),
        quotedChips: [...quoted.querySelectorAll('blockquote .entity-ref')].map(chip => chip.textContent),
        quotedMentions: quoted.querySelectorAll('blockquote .mention').length,
        plainRefs: plain.querySelectorAll('a.msg-ref, a.room-ref, .entity-ref, .mention').length,
        plainText: plain.textContent,
        urlText: urls.textContent,
        urlLinks: [...urls.querySelectorAll('blockquote a')].map(link => [link.getAttribute('href'), link.textContent]),
        atUrlText: atUrls.textContent,
        atUrlLinks: [...atUrls.querySelectorAll('blockquote a')].map(link => [link.getAttribute('href'), link.textContent]),
        atUrlLabel: [atUrlLabel?.getAttribute('href') ?? null, [...(atUrlLabel?.querySelectorAll('.md-escaped') ?? [])].map(span => span.textContent)],
        tildeText: tildeUrls.textContent,
        tildeLinks: [...tildeUrls.querySelectorAll('blockquote a')].map(link => [link.getAttribute('href'), link.textContent]),
        emphasisText: emphasisUrls.textContent,
        emphasisLinks: [...emphasisUrls.querySelectorAll('blockquote a')].map(link => [link.getAttribute('href'), link.textContent]),
        relativeText: relative.textContent,
        relativeLinkCount: relative.querySelectorAll('blockquote a').length,
        relativeNoteCount: relative.querySelectorAll('blockquote .entity-ref, blockquote .mention').length,
        relativeEscaped: [...relative.querySelectorAll('blockquote .md-escaped')].map(span => span.textContent),
        cutRefExcerpt,
        cutRefText: cutRef.textContent,
        cutRefNoteCount: cutRef.querySelectorAll('blockquote a, blockquote .entity-ref, blockquote .mention').length,
        cutRefEscaped: [...cutRef.querySelectorAll('blockquote .md-escaped')].map(span => span.textContent),
        cutAtExcerpt,
        cutAtText: cutAt.textContent,
        cutAtNoteCount: cutAt.querySelectorAll('blockquote a, blockquote .entity-ref, blockquote .mention').length,
        cutAtEscaped: [...cutAt.querySelectorAll('blockquote .md-escaped')].map(span => span.textContent),
        atIdText: atIds.textContent,
        atIdChips: atIds.querySelectorAll('blockquote .entity-ref, blockquote .mention').length,
        atIdEscaped: [...atIds.querySelectorAll('blockquote .md-escaped')].map(span => span.textContent),
        codeContent: codeSpan.querySelector('blockquote code')?.textContent ?? null,
        codeText: codeSpan.textContent,
        codeRefs: codeSpan.querySelectorAll('blockquote a').length,
        codeEscaped: codeSpan.querySelectorAll('blockquote .md-escaped').length,
      };
    });
    assert.deepEqual([references.typedBlockquote, references.typedText, references.typedRefs], [true, 'see #12', [['msg-ref', '#12', '#12']]], 'a typed blockquote still resolves its #N link');
    assert.equal(references.blockquote, true, 'the excerpt renders as a blockquote');
    assert.equal(references.quotedText, 'refs #12 #room_01MAT4HZXPN166XBX2G1VZ993Y P2 room @ada @wren build #77 @ada', 'the escaped #N and #room_ stay as written while bare entity ids resolve as chips or links');
    assert.deepEqual(references.escaped, ['#', '#', '@'], 'the excerpt escapes both # characters and the mention');
    assert.deepEqual(references.quotedLinks, [['room-ref', '#room_01MAT4HZXPN166XBX2G1VZ993Y', 'P2 room'], ['msg-ref', '#77', '#77']], 'the bare room id and bare message id resolve; the #N and #room_ links are dead');
    assert.deepEqual(references.quotedChips, ['@ada', '@wren', 'build'], 'bare agent, user and command ids still resolve to chips inside the quote');
    assert.equal(references.quotedMentions, 0, 'the escaped @ mention is not a mention');
    assert.equal(references.plainRefs, 8, 'the same references outside a blockquote still resolve');
    assert.equal(references.plainText, 'refs #12 #P2 room P2 room @ada @wren build #77 @ada', 'and outside the quote #N and #room_ read as links');
    assert.equal(references.urlText, 'see https://x/y#12 now https://x/y#12 page', 'quoted URLs, autolinks and links keep their # fragment text');
    assert.deepEqual(references.urlLinks, [
      ['https://x/y#12', 'https://x/y#12'],
      ['https://x/y#12', 'https://x/y#12'],
      ['https://x/y#12', 'page'],
    ], 'quoted URLs, autolinks and links keep their # fragment href without a stray backslash or slash');
    assert.equal(references.atUrlText, 'see https://x.test/@ada now https://x.test/@ada mailto:a@b.test page see @ada', 'quoted URLs, autolinks and link destinations keep their @ text while a link label keeps its @ prose');
    assert.deepEqual(references.atUrlLinks, [
      ['https://x.test/@ada', 'https://x.test/@ada'],
      ['https://x.test/@ada', 'https://x.test/@ada'],
      ['mailto:a@b.test', 'mailto:a@b.test'],
      ['https://x.test/@ada', 'page'],
      ['https://x.test/@ada', 'see @ada'],
    ], 'quoted URLs, autolinks, mailto and link destinations keep their @ href without a stray backslash or slash');
    assert.deepEqual(references.atUrlLabel, ['https://x.test/@ada', ['@']], 'a quoted link label keeps its @ escaped prose while its destination keeps @ in the href');
    assert.equal(references.tildeText, 'see https://example.test/~user/y now https://example.test/~user/y page', 'quoted URLs, autolinks and link destinations keep their ~ text');
    assert.deepEqual(references.tildeLinks, [
      ['https://example.test/~user/y', 'https://example.test/~user/y'],
      ['https://example.test/~user/y', 'https://example.test/~user/y'],
      ['https://example.test/~user/y', 'page'],
    ], 'quoted URLs, autolinks and link destinations keep their ~ href without a stray backslash or slash');
    assert.equal(references.emphasisText, 'https://x.test/~user/a#12 https://x.test/@ada https://x.test/b#9 https://x.test/~c', 'quoted URLs inside emphasis and <u> keep their text');
    assert.deepEqual(references.emphasisLinks, [
      ['https://x.test/~user/a#12', 'https://x.test/~user/a#12'],
      ['https://x.test/@ada', 'https://x.test/@ada'],
      ['https://x.test/b#9', 'https://x.test/b#9'],
      ['https://x.test/~c', 'https://x.test/~c'],
    ], 'quoted URLs inside emphasis and <u> are links with their hrefs and text intact');
    assert.equal(references.relativeText, '#12 @ada @agt_01ADA00000000000000000000 page', 'a quoted relative or unsupported link keeps only its label text');
    assert.deepEqual([references.relativeLinkCount, references.relativeNoteCount], [0, 0], 'a quoted relative or unsupported link label turns into no link, ref, chip or mention');
    assert.deepEqual(references.relativeEscaped, ['#', '@', '@'], 'the escaped # and @ in a relative link label render as escaped prose');
    assert.ok(references.cutRefExcerpt.length <= 400 && references.cutRefExcerpt.endsWith('…') && references.cutRefExcerpt.includes('\\#12'), 'an over-long cut inside a link stays bounded, marked and leaves the label # escaped');
    assert.ok(references.cutRefExcerpt.includes('\\#12'), 'an over-long cut leaves the link label # escaped');
    assert.ok(!/(^|[^\\])#12/.test(references.cutRefExcerpt), 'an over-long cut leaves no unescaped #12');
    assert.equal(references.cutRefNoteCount, 0, 'an over-long cut inside a link leaves no live reference');
    assert.ok(!references.cutRefText.includes('\\') && references.cutRefEscaped.includes('#'), 'the cut link label renders its escaped # without a stray backslash');
    assert.ok(references.cutAtExcerpt.length <= 400 && references.cutAtExcerpt.endsWith('…') && references.cutAtExcerpt.includes('\\@') && references.cutAtExcerpt.includes('\\#'), 'an over-long cut inside an @ link stays bounded, marked and leaves the label @ and # escaped');
    assert.ok(references.cutAtExcerpt.includes('\\@') && references.cutAtExcerpt.includes('\\#'), 'an over-long cut leaves the link label @ and # escaped');
    assert.ok(references.cutAtExcerpt.includes('\\#'), 'an over-long cut leaves the link label # escaped');
    assert.ok(!/(^|[^\\])@ada/.test(references.cutAtExcerpt) && !/(^|[^\\])#12/.test(references.cutAtExcerpt), 'an over-long cut leaves no unescaped @ada or #12');
    assert.ok(!/(^|[^\\])#12/.test(references.cutAtExcerpt), 'an over-long cut leaves no unescaped #12');
    assert.equal(references.cutAtNoteCount, 0, 'an over-long cut inside an @ link leaves no live mention or chip');
    assert.ok(!references.cutAtText.includes('\\') && references.cutAtEscaped.includes('@') && references.cutAtEscaped.includes('#'), 'the cut mention label renders its escaped @ and # without a stray backslash');
    assert.equal(references.atIdText, '@agt_01ADA00000000000000000000 @usr_01WREN000000000000000000', 'quoted entity ids with their @ render once with a single @');
    assert.equal(references.atIdChips, 0, 'a quoted @ entity id does not resolve to a chip that adds another @');
    assert.deepEqual(references.atIdEscaped, ['@', '@'], 'the excerpt escapes the leading @ of each id');
    assert.equal(references.codeContent, 'a #12 b', 'a quoted code span stays a code span with its # intact');
    assert.equal(references.codeText, 'code a #12 b span', 'the quoted code span reads as the typed message does');
    assert.equal(references.codeRefs, 0, 'a # inside a quoted code span does not become a reference');
    assert.equal(references.codeEscaped, 0, 'no escaped span is rendered inside the quoted code span');

    // A restricted room offers no quote: no popover, no toolbar button, and quoteMessage refuses. The toolbar button
    // comes back when the room allows quoting, and a disabled draft (a viewer, an archived project) offers none either.
    await page.evaluate(() => { window.__chat.room = { restricted: true }; });
    await selectExact(page, '#sel2');
    await settle();
    assert.equal(await page.evaluate(() => !!document.querySelector('.quote-popover')), false, 'a restricted room opens no popover');
    await rootedEvaluate(page, async () => { (await import('/js/message-actions.js')).refreshQuoteActions(); });
    await settle();
    assert.deepEqual(await page.evaluate(() => ({
      quote: !!document.querySelector('[data-message-id="m1"] .message-quote'),
      reply: !!document.querySelector('[data-message-id="m1"] .message-reply'),
    })), { quote: false, reply: true }, 'a restricted room removes the toolbar Quote button');
    assert.equal(await page.evaluate(() => window.__quoteMessage(window.__chat, window.__messages.m1)), false, 'quoteMessage refuses in a restricted room');
    assert.equal((await page.evaluate(() => window.__quotes)).length, 7, 'nothing is quoted in a restricted room');
    await page.evaluate(() => { window.__chat.room = { restricted: false }; window.__chat.draft.disabled = true; });
    await rootedEvaluate(page, async () => { (await import('/js/message-actions.js')).refreshQuoteActions(); });
    await selectExact(page, '#sel2');
    await settle();
    assert.equal(await page.evaluate(() => !!document.querySelector('.quote-popover')), false, 'a disabled draft opens no popover');
    assert.equal(await page.evaluate(() => !!document.querySelector('[data-message-id="m1"] .message-quote')), false, 'a disabled draft has no toolbar Quote button');
    await page.evaluate(() => { window.__chat.draft.disabled = false; });
    await rootedEvaluate(page, async () => { (await import('/js/message-actions.js')).refreshQuoteActions(); });
    await settle();
    assert.equal(await page.evaluate(() => !!document.querySelector('[data-message-id="m1"] .message-quote')), true, 'Quote returns when the room and draft allow it');

    // The toolbar's eighth button fits a narrow column and a phone viewport: on a phone the quick reactions leave the
    // toolbar (they lead the message menu), leaving find, reply, quote, thread and more, all inside the viewport.
    const toolbarLayout = async width => {
      await page.setViewport({ width, height: 800 }); await settle(page);
      return page.evaluate(() => {
        const bar = document.querySelector('[data-message-id="m1"] .message-actions');
        const box = bar.getBoundingClientRect();
        const shown = [...bar.querySelectorAll(':scope > button')].filter(button => getComputedStyle(button).display !== 'none').map(button => {
          const rect = button.getBoundingClientRect();
          return { label: button.getAttribute('aria-label'), left: rect.left, right: rect.right, width: rect.width, height: rect.height };
        });
        return { total: bar.querySelectorAll(':scope > button').length, shown, left: box.left, right: box.right, viewport: innerWidth };
      });
    };
    const wide = await toolbarLayout(1000);
    assert.equal(wide.total, 8, 'the desktop toolbar holds all eight buttons');
    assert.equal(wide.shown.length, 8, 'and shows all eight');
    assert.ok(wide.left >= 0 && wide.right <= wide.viewport, `the desktop toolbar stays inside the viewport: ${JSON.stringify(wide)}`);
    assert.ok(wide.shown.some(button => button.label === 'Quote #1 in reply' && button.width > 0 && button.height > 0), 'the Quote button has a visible box on the desktop toolbar');
    const phone = await toolbarLayout(390);
    assert.equal(phone.total, 8, 'the phone toolbar still carries the Quote action');
    assert.deepEqual(phone.shown.map(button => button.label), ['Find another reaction', 'Reply to #1', 'Quote #1 in reply', 'Replies', 'More actions'], 'on a phone the quick reactions leave the toolbar, leaving find, reply, quote, thread and more');
    assert.ok(phone.left >= 0 && phone.right <= phone.viewport && phone.shown.every(button => button.left >= 0 && button.right <= phone.viewport), `the phone toolbar and its buttons stay inside the viewport: ${JSON.stringify(phone)}`);

    console.log('quote reply page tests passed');
  } finally {
    await browser?.close().catch(() => {});
    await new Promise(resolve => server.close(resolve));
  }
}
main().then(() => process.exit(0), error => { console.error(error); process.exit(1); });
