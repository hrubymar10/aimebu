// Quick reactions and the picker's two leading sections in the real app, on a scratch server: the toolbar's three emoji (defaults, one click reacts, the next removes,
// tooltip and name), Settings -> Chat choosing them with the picker (kept on the server), the picker's section order (Frequently used is hidden while empty, then
// Getting work done in its fixed order, then the categories, the two new tabs with an SVG icon) and the phone menu. Part of `make test-ui`.
const { gotoPage } = require('./page-goto.cjs');
const { settleViewport } = require('./settle-viewport.cjs');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { execFileSync } = require('node:child_process');
const { giveLinuxHeadlessAMouse } = require('./chromium-path.cjs');
giveLinuxHeadlessAMouse(); // the hover rules sit behind (hover: hover), which headless Chromium on Linux does not report
const { scratch, OWNER } = require('./scratch-server.cjs');

async function main() {
  const server = await scratch();
  try {
    const page = await server.open({ width: 1280, height: 900, context: await server.context() });
    await gotoPage(page, server.origin);
    await page.waitForSelector('#login-view:not([hidden])');
    await page.type('#login-form [name=login]', OWNER.login); await page.type('#login-form [name=password]', OWNER.password);
    await page.$eval('#login-form', form => form.requestSubmit());
    await page.waitForFunction(() => document.querySelector('#welcome-continue') || !document.querySelector('#app-view').hidden);
    if (await page.$('#welcome-continue')) { await page.waitForSelector('#welcome-continue:not([inert])'); await page.click('#welcome-continue'); }
    await page.waitForSelector('#app-view:not([hidden])');
    const folder = fs.mkdtempSync(path.join(fs.realpathSync(os.tmpdir()), 'aimebu-quick-'));
    execFileSync('git', ['init', '-q'], { cwd: folder });
    const call = (url, method, payload) => page.evaluate(async (url, method, payload) => {
      const csrf = (await (await fetch('/api/me')).json()).csrf_token;
      const response = await fetch(url, { method, headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': csrf }, body: payload ? JSON.stringify(payload) : undefined });
      const text = await response.text(); return { status: response.status, body: text ? JSON.parse(text) : null };
    }, url, method, payload);
    const project = (await call('/api/projects', 'POST', { name: 'Quick', folder })).body;
    const flow = (await call(`/api/projects/${project.id}/team-flow`, 'GET')).body;
    assert.equal((await call(`/api/projects/${project.id}/team-flow`, 'PUT', { key: 'custom', rev: flow.rev })).status, 200);
    const home = (await call(`/api/projects/${project.id}/rooms`, 'GET')).body.find(room => room.kind === 'home');
    assert.equal((await call(`/api/rooms/${home.id}/messages`, 'POST', { body: 'a message to react to' })).status, 201);
    // A server with no harness offers the first-run harness card as a modal over the app: that is skipped, as the person's own stored choice.
    assert.equal((await call('/api/me/preferences', 'PUT', { preferences: { harness_setup_skipped: '1' } })).status, 200);
    await page.reload(); await page.waitForSelector('#app-view:not([hidden])');
    await page.waitForSelector(`[data-room-id="${home.id}"] .room-item-name`);
    await page.evaluate(id => document.querySelector(`[data-room-id="${id}"] .room-item-name`).click(), home.id);
    await page.waitForFunction(() => document.querySelector('#room-title')?.textContent === 'Quick' && document.querySelector('#emoji-button'));


    const WORK = ['✅', '👀', '🙌', '🙏', '📝', '👏', '💡', '🎯', '👋', '👍', '🎉', '1️⃣', '2️⃣', '3️⃣', '📣', '⚪', '🔵', '🔴', '🆒', '🆗', '🆘', '🚨', '🚀', '🔥', '❤️', '💯'];
    const openPicker = async anchor => { await page.click(anchor); await page.waitForSelector('.emoji-picker .emoji-cell'); };
    const closePicker = async () => { await page.keyboard.press('Escape'); await page.waitForFunction(() => !document.querySelector('.emoji-picker')); };
    const tabs = () => page.$$eval('.emoji-tab', nodes => nodes.map(node => ({ label: node.getAttribute('aria-label'), hidden: node.hidden, svg: !!node.querySelector('svg'), text: node.textContent })));
    const headings = () => page.$$eval('.emoji-heading', nodes => nodes.map(node => node.textContent));

    // The picker before any emoji was used: Frequently used is hidden (no tab, no heading); Getting work done leads, in its fixed order, then the categories.
    await openPicker('#emoji-button');
    const first = await tabs();
    assert.deepEqual(first.slice(0, 3).map(tab => [tab.label, tab.hidden, tab.svg]), [['Frequently used', true, true], ['Getting work done', false, true], ['People', false, false]], 'the section tabs come first, with SVG icons, the empty one hidden');
    assert.deepEqual(first.slice(0, 2).map(tab => tab.text), ['', ''], 'the section tabs hold no text');
    assert.equal((await headings())[0], 'Getting work done', 'an empty Frequently used has no section');
    assert.ok(!(await headings()).includes('Frequently used'));
    assert.deepEqual(await page.$$eval('.emoji-cell span', nodes => nodes.slice(0, 26).map(node => node.textContent)), WORK, 'Getting work done lists its emoji in the given order');
    await closePicker();

    // The toolbar: three quick reactions before the other buttons, with a tooltip and a name; one click adds, the next removes.
    const MSG = '.chat-msg:not(.chat-msg-system)';
    await page.waitForSelector(MSG);
    await page.hover(MSG);
    await page.waitForSelector('.message-actions .message-quick', { timeout: 5000 }).catch(async error => { console.log(await page.evaluate(() => [...document.querySelectorAll('.chat-msg')].map(m => m.className + ' :: ' + (m.querySelector('.message-actions')?.outerHTML || 'no bar').slice(0, 600)).join('\n'))); throw error; });
    const bar = await page.$$eval('.message-actions > *', nodes => nodes.map(node => ({ cls: node.className, title: node.title, name: node.getAttribute('aria-label'), glyph: node.dataset.emoji || '' })));
    assert.deepEqual(bar.slice(0, 3).map(item => [item.glyph, item.title, item.name]), [['👍', 'React 👍', 'React 👍'], ['🆗', 'React 🆗', 'React 🆗'], ['✅', 'React ✅', 'React ✅']], 'the defaults 👍 🆗 ✅, each with a tooltip and a name');
    assert.ok(bar[3].cls.includes('message-find'), 'the reaction picker follows the quick reactions');
    assert.equal(await page.$('.message-react'), null, 'the toolbar has no "+" button: it was replaced by the picker button and the quick reactions');
    assert.equal(await page.$('.message-reaction-row'), null, 'the six-emoji popover row the "+" opened is gone with it');
    const pill = () => page.$$eval('.chat-msg .reaction-pill', nodes => nodes.map(node => node.dataset.emoji));
    await page.click('.message-quick[data-emoji="👍"]');
    await page.waitForFunction(() => document.querySelector('.chat-msg .reaction-pill[data-emoji="👍"]'));
    assert.deepEqual(await pill(), ['👍']);
    await page.hover(MSG); await page.click('.message-quick[data-emoji="👍"]');
    await page.waitForFunction(() => !document.querySelector('.chat-msg .reaction-pill'));

    // The reaction was counted on the server: the picker now has Frequently used first, with the 👍.
    assert.deepEqual((await call('/api/me/emoji-usage', 'GET')).body, { emoji: ['👍'] });
    await openPicker('#emoji-button');
    assert.deepEqual((await tabs()).slice(0, 2).map(tab => [tab.label, tab.hidden]), [['Frequently used', false], ['Getting work done', false]]);
    assert.deepEqual((await headings()).slice(0, 2), ['Frequently used', 'Getting work done']);
    assert.equal(await page.$eval('.emoji-cell span', node => node.textContent), '👍');
    await closePicker();

    // Settings -> Chat: the three slots, each chosen with the picker, saved on the server.
    await page.click('#settings-toggle'); await page.waitForSelector('#settings-chat-tab'); await page.click('#settings-chat-tab');
    await page.waitForSelector('#pref-quick-reaction-1');
    assert.deepEqual(await page.$$eval('.quick-reaction-slot', nodes => nodes.map(node => node.textContent)), ['👍', '🆗', '✅'], 'the slots show the defaults');
    await page.click('#pref-quick-reaction-3'); await page.waitForSelector('.emoji-picker .emoji-cell');
    await page.keyboard.type('rocket'); await page.waitForFunction(() => document.querySelector('.emoji-picker .emoji-cell')?.getAttribute('aria-label') === 'rocket');
    await page.keyboard.press('Enter');
    await page.waitForFunction(() => document.querySelector('#pref-quick-reaction-3')?.textContent === '🚀');
    assert.deepEqual((await call('/api/me/quick-reactions', 'GET')).body.emoji, ['👍', '🆗', '🚀'], 'the choice is stored on the server');
    // Choosing an emoji another slot holds swaps the two (a slot holds a different emoji each).
    await page.click('#pref-quick-reaction-1'); await page.waitForSelector('.emoji-picker .emoji-cell');
    await page.keyboard.type('rocket'); await page.waitForFunction(() => document.querySelector('.emoji-picker .emoji-cell')?.getAttribute('aria-label') === 'rocket');
    await page.keyboard.press('Enter');
    await page.waitForFunction(() => document.querySelector('#pref-quick-reaction-1')?.textContent === '🚀');
    assert.deepEqual((await call('/api/me/quick-reactions', 'GET')).body.emoji, ['🚀', '🆗', '👍']);
    await gotoPage(page, server.origin); await page.waitForSelector('#app-view:not([hidden])'); // a fresh address: Settings has one of its own, a reload would reopen it
    await page.waitForSelector(`[data-room-id="${home.id}"] .room-item-name`);
    // A fresh address restores the room last open (home). Clicking that already active room opens it again: the click waits for its project refresh
    // before it clears the rows, so a wait for MSG can match the restored message that the click then replaces under the hover. Mark the restored
    // rows, click the room and wait for the click's own open to draw a fresh row (the room title and emoji button alone can already match the restored open).
    await page.evaluate(id => {
      for (const row of document.querySelectorAll('.chat-msg:not(.chat-msg-system)')) row.dataset.beforeRoomClick = '1';
      document.querySelector(`[data-room-id="${id}"] .room-item-name`).click();
    }, home.id);
    await page.waitForFunction(() => {
      const rows = [...document.querySelectorAll('.chat-msg:not(.chat-msg-system)')];
      return document.querySelector('#room-title')?.textContent === 'Quick' && document.querySelector('#emoji-button') && rows.length > 0 && rows.every(row => !row.dataset.beforeRoomClick);
    });
    await page.mouse.move(2, 2); await page.hover(MSG);
    await page.waitForSelector('.message-actions .message-quick', { timeout: 8000 }).catch(async error => { console.log(await page.evaluate(() => `${location.hash} dialog=${document.querySelector('#settings-dialog').open} ` + [...document.querySelectorAll('.chat-msg')].map(m => m.className + ' :: ' + (m.querySelector('.message-actions')?.outerHTML || 'no bar').slice(0, 400)).join('\n'))); throw error; });
    assert.deepEqual(await page.$$eval('.message-quick', nodes => nodes.map(node => node.dataset.emoji)), ['🚀', '🆗', '👍'], 'after a reload the toolbar shows the stored choice');

    // On a phone the toolbar hides them and the message's menu has them first.
    await settleViewport(page, { width: 400, height: 800 }); // the resize closes an open menu: let it land before opening the message menu
    assert.equal(await page.$eval('.message-quick', node => getComputedStyle(node).display), 'none', 'the toolbar does not carry them on a phone');
    await page.hover(MSG);
    await page.click(`${MSG} .message-more`);
    const messageMenu = '.context-menu[aria-label^="Actions for message #"]';
    await page.waitForFunction(selector => document.querySelector(`${selector} [data-action="quick-0"]`), {}, messageMenu);
    const menu = await page.$$eval(`${messageMenu} [role=menuitem]`, nodes => nodes.map(node => node.textContent.trim()));
    assert.deepEqual(menu.filter(text => /React [^\s…]/u.test(text)), ['🚀React 🚀', '🆗React 🆗', '👍React 👍'], `the menu opens with the quick reactions: ${JSON.stringify(menu)}`);
    assert.deepEqual(server.errors, [], `the page reported errors: ${server.errors.join(' | ')}`);
    console.log('quick reactions page: ok');
  } finally {
    await server.stop();
  }
}

main().catch(error => { console.error(error); process.exit(1); });
