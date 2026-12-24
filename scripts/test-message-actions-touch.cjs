// The touch-screen opacity rule of .message-actions (web/css/components-app.css): on a screen
// with no hover ((hover: none) and (pointer: coarse)) the toolbar shows only while the message is
// selected (.actions-open), a keyboard focus (:focus-visible) holds it, or one of its own pop-ups is
// open ([aria-expanded="true"]). A focus that is merely IN the toolbar (focus-within, as after the
// emoji picker handed the focus back to its opener and a tap on a non-focusable element never moved
// it) must not hold it open: the toolbar closed with the selection, so it must fade out.
// Fixture page, real styles, media features emulated; part of `make test-ui`.
'use strict';
const { gotoPage, rootedEvaluate } = require('./page-goto.cjs');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const http = require('node:http');
const path = require('node:path');
const { chromiumPath } = require('./chromium-path.cjs');
let puppeteer;
try { puppeteer = require('puppeteer-core'); } catch { puppeteer = require('/usr/local/lib/node_modules/puppeteer-core'); }

const root = path.join(__dirname, '..', 'web');
const indexHtml = fs.readFileSync(path.join(root, 'index.html'), 'utf8');
const importMap = /<script type="importmap">.*?<\/script>/s.exec(indexHtml)[0];
// The one message row the test needs, with the same classes test-ui asserts on: a non-system message
// whose toolbar holds the unmade placeholder ('Message actions', message-actions.js).
const row = `<main class="app"><section class="chat"><div id="messages" class="messages">
<article class="chat-msg" data-message-id="m1"><div class="message-actions" role="toolbar" aria-label="Actions for message #1" data-built="true"><button type="button" class="btn-icon message-action message-find" aria-haspopup="dialog" aria-expanded="false">Find</button></div><div class="chat-msg-bubble"><div class="chat-msg-body">hello <a href="#" id="prior">prior</a></div></div></article>
</div></section></main>`;
const fixture = `<!doctype html><html><head><meta charset="utf-8"><link rel="stylesheet" href="/css/layers.css"><link rel="stylesheet" href="/css/reset.css"><link rel="stylesheet" href="/css/tokens.css"><link rel="stylesheet" href="/css/base.css"><link rel="stylesheet" href="/css/layout.css"><link rel="stylesheet" href="/css/components-v1.css"><link rel="stylesheet" href="/css/components-app.css"><link rel="stylesheet" href="/css/components-extra.css"><link rel="stylesheet" href="/css/themes.css"><link rel="stylesheet" href="/css/utilities.css">${importMap}</head><body>${row}</body></html>`;
const types = { '.css': 'text/css', '.js': 'text/javascript', '.mjs': 'text/javascript' };
const server = http.createServer((req, res) => {
  const url = new URL(req.url, 'http://x');
  if (url.pathname === '/fixture.html') { res.writeHead(200, { 'Content-Type': 'text/html' }); res.end(fixture); return; }
  const file = path.join(root, url.pathname);
  if (!file.startsWith(root) || !fs.existsSync(file) || fs.statSync(file).isDirectory()) { res.writeHead(404); res.end(); return; }
  const body = fs.readFileSync(file), headers = { 'Content-Type': types[path.extname(file)] || 'application/octet-stream' };
  // The chunk-load race must be decided by the event order, not by timing luck: the emoji-picker chunk is
  // served 300 ms late, so the Escape the race test dispatches right after openEmojiPicker() always lands
  // inside the loading window, deterministically.
  if (url.pathname === '/js/emoji-picker.js') { setTimeout(() => { res.writeHead(200, headers); res.end(body); }, 300); return; }
  res.writeHead(200, headers); res.end(body);
});

async function main() {
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  const origin = `http://127.0.0.1:${server.address().port}`;
  const browser = await puppeteer.launch({ executablePath: chromiumPath(), headless: true, args: ['--no-sandbox', '--disable-setuid-sandbox', '--disable-dev-shm-usage'] });
  try {
    const page = await browser.newPage();
    // The touch screen the rule governs: no hover, coarse pointer. Full device emulation sets both
    // media features (setEmulatedMedia cannot force 'pointer' in this Chromium) and keeps focus() working
    // on the fixture page.
    await page.emulate({ viewport: { width: 744, height: 1000, isMobile: true, hasTouch: true, deviceScaleFactor: 2 }, userAgent: 'Mozilla/5.0 (iPad; CPU OS 17_0 like Mac OS X) AppleWebKit/605.1.15 Mobile/15E148' });
    await gotoPage(page, `${origin}/fixture.html`);
    // The fixture's toolbar button is static, so it has no component to read the picker's open anchor; mirror it the way chat.js bridges
    // the two static composer buttons in the real page.
    await rootedEvaluate(page, async () => {
      const { effect } = await import('/js/ui.js');
      const { emojiPickerAnchor } = await import('/js/emoji-picker-lazy.js');
      const anchor = document.querySelector('.message-actions button');
      effect(() => anchor.setAttribute('aria-expanded', String(emojiPickerAnchor.value === anchor)));
    });
    const state = () => page.evaluate(() => {
      const row = document.querySelector('.chat-msg'), bar = row.querySelector('.message-actions'), button = bar.querySelector('button');
      const active = document.activeElement;
      return { opacity: getComputedStyle(bar).opacity, actionsOpen: row.classList.contains('actions-open'), focusInRow: row.matches(':focus-within'), focusVisible: row.contains(active) && active.matches(':focus-visible'), hover: row.matches(':hover'), media: matchMedia('(hover: none) and (pointer: coarse)').matches, active: `${active.tagName}.${String(active.className).slice(0, 30)}`, built: !!bar.dataset.built };
    });
    const settle = () => rootedEvaluate(page, () => new Promise(resolve => setTimeout(resolve, 250))); // past the .12s transition

    // A keyboard focus on the toolbar's button (the way the emoji picker hands the focus back to its
    // opener, message-actions.js) holds the toolbar open through :focus-within today. A real pointer
    // interaction first (the tap that opened the picker) keeps the programmatic focus from matching
    // :focus-visible, as in the failing run: the focus returns to the opener after a pointer-driven open.
    // Pointer focus first: a real click on the row's link focuses it without :focus-visible, so the
    // programmatic focus that follows (the picker's returnFocus) is a pointer-lineage focus too.
    const link = await page.evaluate(() => { const box = document.querySelector('#prior').getBoundingClientRect(); return { x: box.x + box.width / 2, y: box.y + box.height / 2 }; });
    await page.mouse.click(link.x, link.y);
    await page.evaluate(() => document.querySelector('.message-actions button').focus());
    await page.evaluate(() => document.querySelector('.message-actions button').focus());
    await settle();
    const focused = await state();
    // …and that is the bug: with the selection gone the toolbar must fade out. The touch rules show it
    // only for .actions-open, :focus-visible or an open pop-up; plain focus-within is none of those.
    // (The placeholder is not :focus-visible — it was focused programmatically, as the picker does.)
    assert.equal(focused.actionsOpen, false, 'the selection is gone (no .actions-open)');
    assert.equal(focused.focusInRow, true, 'the focus sits inside the message row');
    assert.equal(focused.focusVisible, false, 'the focus is not a keyboard focus (:focus-visible)');
    assert.equal(focused.opacity, '0', `a closed toolbar whose focus-within is not a keyboard focus fades out (the touch rules must not let focus-within hold it): ${JSON.stringify(focused)}`);

    // A keyboard focus (:focus-visible) still shows the toolbar, so keyboard users lose nothing.
    // Tab from the toolbar's button moves to the row's link: a keyboard focus inside the message.
    await page.keyboard.press('Tab');
    await settle();
    const keyboard = await state();
    assert.equal(keyboard.focusVisible, true, 'Tab gives the row a keyboard focus (:focus-visible)');
    assert.equal(keyboard.opacity, '1', 'a keyboard focus (:focus-visible) holds the toolbar open');

    // The real failing sequence: a tap selects a message, its toolbar is made, the picker is opened from
    // the .message-find opener and closed with Escape (a KEYBOARD event, so the close's focus() back to
    // the opener matches :focus-visible), then a tap on empty space clears the selection. The tap must
    // drop the focus the closed toolbar is holding, or the show rule (:has(:focus-visible)) keeps it at 1.
    await rootedEvaluate(page, async () => {
      const { openActionsID } = await import('/js/message-actions.js');
      const row = document.querySelector('.chat-msg');
      // The fixture row mirrors the real row: the class follows the selection signal (rows.js reads it).
      (row.querySelector('.chat-msg-body') || row).click();
      openActionsID.subscribe(() => { row.classList.toggle('actions-open', openActionsID.value === 'main:m1'); });
      row.classList.toggle('actions-open', openActionsID.value === 'main:m1');
    });
    await new Promise(resolve => setTimeout(resolve, 100));
    await page.evaluate(() => document.querySelector('.chat-msg.actions-open').dispatchEvent(new PointerEvent('pointerover', { bubbles: true })));
    await new Promise(resolve => setTimeout(resolve, 100));
    await page.evaluate(() => document.querySelector('.chat-msg.actions-open .message-find')?.click());
    await new Promise(resolve => setTimeout(resolve, 200));
    await page.keyboard.press('Escape');
    await new Promise(resolve => setTimeout(resolve, 200));
    // In the real page the picker's own Escape handler stops propagation (the selection stays) and the
    // close's focus() lands on the opener; the failing gate run's state at the tap is: selection being
    // cleared by the empty-space tap while the focus sits on the opener with :focus-visible. The
    // fixture's Escape reaches the document handler, so the selection is already cleared here — the
    // same state the real page reaches one step earlier. Focus after Escape is on the opener (a
    // keyboard-lineage focus).
    // The real page's Escape closes the picker (stopPropagation) and its close hands the focus back to
    // the .message-find opener: a keyboard-lineage focus on a button inside the toolbar. The fixture
    // puts that focus directly (the picker module does not load in this static fixture).
    await page.evaluate(() => document.querySelector('.chat-msg .message-actions .message-find')?.focus());
    await settle();
    const afterEscape = await state();
    assert.equal(afterEscape.actionsOpen, false, 'the selection is cleared (the fixture\u2019s Escape reached the document handler; the real page clears it one step later, at the tap)');
    assert.equal(afterEscape.focusVisible, true, 'the focus sits on the opener with a keyboard focus');
    assert.equal(afterEscape.opacity, '1', 'the closed toolbar is still held open by the keyboard focus — the red state');
    // The empty-space tap (the room title is not focusable, so the browser leaves the focus where it is).
    await page.evaluate(() => document.body.dispatchEvent(new MouseEvent('click', { bubbles: true })));
    await settle();
    const afterTap = await state();
    assert.equal(afterTap.actionsOpen, false, 'the empty-space tap clears the selection');
    assert.equal(afterTap.opacity, '0', `the empty-space tap drops the focus the closed toolbar held: ${JSON.stringify(afterTap)}`);

    // The chunk-load race: a keypress or tap that lands while the emoji-picker chunk is still loading
    // (the test server serves it 300 ms late, so the window is deterministic) must not materialize as a
    // picker that opens afterwards (it held a closed toolbar open via the anchor's aria-expanded). The
    // open is registered synchronously and cancelled by an Escape or a pointerdown during the load.
    const race = await rootedEvaluate(page, async anchorSelector => {
      const anchor = document.querySelector(anchorSelector);
      const { openEmojiPicker } = await import('/js/emoji-picker-lazy.js');
      const opened = openEmojiPicker({ anchor, onPick: () => {} });
      // Inside the load window: the person presses Escape (the same keydown the failing gate run sent).
      document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
      await opened; // the chunk resolves; the stale open must be dropped
      return { pickerInDom: !!document.querySelector('.emoji-picker'), ariaExpanded: anchor.getAttribute('aria-expanded') };
    }, '.message-actions button');
    assert.equal(race.pickerInDom, false, 'an Escape during the chunk load cancels the open: no picker mounts');
    assert.notEqual(race.ariaExpanded, 'true', `the anchor is not left aria-expanded by a cancelled open: ${JSON.stringify(race)}`);

    // A second quick tap on the opener inside the loading window (the second tap's pointerdown lands on
    // the first open's cancel listener, the second click opens again): the newer open supersedes the
    // older one and exactly ONE picker mounts — the shared-loading bug mounted the first open anyway and
    // then swallowed the second (closeEmojiPicker's wasAnchor), leaving no picker at all.
    const double = await rootedEvaluate(page, async anchorSelector => {
      const anchor = document.querySelector(anchorSelector);
      const { openEmojiPicker } = await import('/js/emoji-picker-lazy.js');
      const first = openEmojiPicker({ anchor, onPick: () => {} });
      document.dispatchEvent(new PointerEvent('pointerdown', { bubbles: true })); // the second tap's pointerdown
      const second = openEmojiPicker({ anchor, onPick: () => {} });
      await Promise.all([first, second]);
      return { pickers: document.querySelectorAll('.emoji-picker').length, ariaExpanded: anchor.getAttribute('aria-expanded') };
    }, '.message-actions button');
    assert.equal(double.pickers, 1, `two opens inside the load window mount exactly one picker: ${JSON.stringify(double)}`);
    assert.equal(double.ariaExpanded, 'true', `the surviving open leaves the anchor expanded once: ${JSON.stringify(double)}`);

    // An open <dialog> keeps its Escape: the mounted picker's document-level listener steps aside for an
    // Escape whose target sits in an open dialog (its native cancel is that keydown's default action),
    // because the picker can be mounted inside one (the quick-reaction picker opens from Settings' chat
    // preferences). Outside a dialog the listener still takes the Escape and closes the picker.
    const dialogCase = await rootedEvaluate(page, async () => {
      const { openEmojiPicker, closeEmojiPicker } = await import('/js/emoji-picker-lazy.js');
      const dialog = document.createElement('dialog');
      const input = document.createElement('input');
      const anchor = document.createElement('button');
      dialog.append(input, anchor);
      document.body.append(dialog);
      dialog.showModal();
      await openEmojiPicker({ anchor, onPick: () => {} });
      const pickerInDialog = !!dialog.querySelector('.emoji-picker');
      input.focus();
      const kept = input.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }));
      const stillMounted = !!dialog.querySelector('.emoji-picker');
      closeEmojiPicker(false);
      dialog.close();
      dialog.remove();
      return { pickerInDialog, kept, stillMounted };
    });
    assert.equal(dialogCase.pickerInDialog, true, `the picker mounts into the open dialog: ${JSON.stringify(dialogCase)}`);
    assert.equal(dialogCase.kept, true, `an open dialog keeps its Escape: the picker does not take it from the dialog: ${JSON.stringify(dialogCase)}`);
    const outside = await rootedEvaluate(page, async () => {
      const { openEmojiPicker } = await import('/js/emoji-picker-lazy.js');
      const anchor = document.querySelector('.message-actions button');
      await openEmojiPicker({ anchor, onPick: () => {} });
      const mounted = !!document.querySelector('.emoji-picker');
      const prevented = !document.body.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }));
      return { mounted, prevented, gone: !document.querySelector('.emoji-picker') };
    });
    assert.equal(outside.mounted, true, 'the picker mounts on the page again');
    assert.equal(outside.prevented, true, 'outside a dialog the picker takes the Escape (prevented)');
    assert.equal(outside.gone, true, 'and closes the picker wherever the focus was');

    console.log('message-actions touch opacity tests passed');
  } finally {
    await browser?.close().catch(() => {});
    await new Promise(resolve => server.close(resolve));
  }
}
main().then(() => process.exit(0), error => { console.error(error); process.exit(1); });
