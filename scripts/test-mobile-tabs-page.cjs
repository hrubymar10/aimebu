// The phone's bottom tab bar in Chromium: the tab for the open view is marked, a tab drives the drawers through their own buttons, and the bar follows
// the page when something else opens a drawer. web/ is served as is with its import map and markup, without app.js; no Go server. It runs unchanged
// against the page that replaced the hand-written bar. Part of `make test-ui`.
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
const REPLACED = fs.existsSync(path.join(root, 'js', 'pages', 'mobile-tabs', 'page.js'));
const MODULE = REPLACED ? '/js/pages/mobile-tabs/page.js' : '/js/mobile-tabs.js';
const fixture = fs.readFileSync(path.join(root, 'index.html'), 'utf8').replace(/<script type="module" src="\/js\/app\.js[^"]*"><\/script>/, '');
const types = { '.js': 'text/javascript', '.mjs': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml', '.png': 'image/png' };
const server = http.createServer((req, res) => {
  const url = new URL(req.url, 'http://x');
  if (url.pathname === '/fixture.html') { res.writeHead(200, { 'Content-Type': 'text/html' }); res.end(fixture); return; }
  const file = path.join(root, url.pathname);
  if (!file.startsWith(root) || !fs.existsSync(file) || fs.statSync(file).isDirectory()) { res.writeHead(404); res.end(); return; }
  res.writeHead(200, { 'Content-Type': types[path.extname(file)] || 'application/octet-stream' }); res.end(fs.readFileSync(file));
});

async function main() {
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  const origin = `http://127.0.0.1:${server.address().port}`;
  const browser = await puppeteer.launch({ executablePath: chromiumPath(), headless: true, args: ['--no-sandbox', '--disable-setuid-sandbox', '--disable-dev-shm-usage'] });
  const errors = [];
  // The drawer buttons do what app.js makes them do to the page's classes; the test records which of them a tab pressed.
  const mount = async (width = 390, { chatOpen = true, noRoom = false } = {}) => {
    const page = await browser.newPage();
    page.on('pageerror', error => errors.push(error.message));
    page.on('console', message => { if (message.type() === 'error' && !/Failed to load resource/.test(message.text())) errors.push(message.text()); });
    await page.setViewport({ width, height: 800 });
    await gotoPage(page, `${origin}/fixture.html`);
    await rootedEvaluate(page, async (module, { chatOpen, noRoom }) => {
      document.querySelector('#app-view').hidden = false;
      window.__clicks = [];
      const app = document.querySelector('#app-view'), panel = document.querySelector('#agents-panel');
      app.classList.toggle('chat-open', chatOpen);
      app.classList.toggle('no-room', noRoom);
      const on = (id, action) => document.querySelector(id).addEventListener('click', () => { window.__clicks.push(id.slice(1)); action(); });
      on('#rooms-toggle', () => app.classList.add('rooms-open'));
      on('#back', () => app.classList.remove('rooms-open'));
      on('#agents-toggle', () => panel.classList.add('mobile-open'));
      on('#agents-close', () => panel.classList.remove('mobile-open'));
      on('#inbox-toggle', () => { const view = document.querySelector('#inbox-view'); view.hidden = !view.hidden; app.classList.toggle('inbox-open', !view.hidden); });
      const { initMobileTabs } = await import(module);
      window.__tabs = initMobileTabs();
      const { swipePanelOpts } = await import('/js/swipe-wiring.js');
      const { installSwipePanels } = await import('/js/swipe-panels.js');
      const agents = {
        panel,
        setMobileOpen: open => { panel.classList.toggle('mobile-open', open); document.querySelector('.chat').classList.toggle('agents-open', open); document.querySelector('#agents-toggle').setAttribute('aria-expanded', String(open)); },
        setDesktopOpen: () => {},
      };
      const inbox = { hide: () => { const view = document.querySelector('#inbox-view'); view.hidden = true; app.classList.remove('inbox-open'); } };
      window.__swipeOpts = swipePanelOpts({ appView: app, agents, inbox, setRoomsOpen: open => app.classList.toggle('rooms-open', open), setRoomsCollapsed: () => {} });
      installSwipePanels(window.__swipeOpts);
    }, MODULE, { chatOpen, noRoom });
    return page;
  };
  const settle = page => rootedEvaluate(page, () => new Promise(resolve => setTimeout(resolve, 60)));
  const marks = page => page.evaluate(() => [...document.querySelectorAll('#mobile-tabs .mobile-tab')].map(tab => [tab.dataset.tab, tab.textContent, tab.className, tab.getAttribute('aria-current')]));
  const active = async page => (await marks(page)).filter(tab => tab[3] === 'page' || / active\b/.test(tab[2])).map(tab => tab[0]);
  const press = async (page, name) => { await page.evaluate(() => { window.__clicks.length = 0; }); await page.$eval(`.mobile-tab[data-tab=${name}]`, node => node.click()); await settle(page); return page.evaluate(() => window.__clicks.slice()); };
  const set = (page, selector, name, on) => page.evaluate((selector, name, on) => document.querySelector(selector).classList.toggle(name, on), selector, name, on);
  const swipe = (page, from, to, selector = '#app-view') => page.evaluate((from, to, selector) => {
    const target = document.querySelector(selector);
    const touch = (x, y) => new Touch({ identifier: 1, target, clientX: x, clientY: y });
    const fire = (type, x, y, live) => target.dispatchEvent(new TouchEvent(type, { bubbles: true, cancelable: true, touches: live ? [touch(x, y)] : [], changedTouches: [touch(x, y)] }));
    fire('touchstart', from[0], from[1], true); fire('touchmove', (from[0] + to[0]) / 2, (from[1] + to[1]) / 2, true); fire('touchend', to[0], to[1], false);
  }, from, to, selector);

  // The bar has the three tabs in order; with a room open the chat tab is marked at first, with aria-current on it alone.
  {
    const page = await mount();
    assert.deepEqual(await marks(page), [['rooms', 'Rooms', 'row-btn mobile-tab', null], ['chat', 'Chat', 'row-btn mobile-tab active', 'page'], ['agents', 'Agents', 'row-btn mobile-tab', null]]);
    assert.equal(await page.$eval('#mobile-tabs', node => [node.tagName, node.getAttribute('aria-label')].join()), 'NAV,Sections');
    await page.close();
  }

  // Clean phone startup with no room: the room list is the pane on screen, so Rooms is current, not Chat.
  {
    const page = await mount(390, { chatOpen: false, noRoom: true });
    assert.deepEqual(await active(page), ['rooms'], 'a clean no-room start marks Rooms');
    assert.deepEqual(await marks(page), [['rooms', 'Rooms', 'row-btn mobile-tab active', 'page'], ['chat', 'Chat', 'row-btn mobile-tab', null], ['agents', 'Agents', 'row-btn mobile-tab', null]]);
    const panes = await page.evaluate(() => ({ sidebar: getComputedStyle(document.querySelector('.sidebar')).display, chat: getComputedStyle(document.querySelector('.chat')).display }));
    assert.notEqual(panes.sidebar, 'none', 'the room list is on screen');
    assert.equal(panes.chat, 'none', 'the chat pane is hidden');
    await page.close();
  }

  // After a logout/sign-in without a room the reset drawers and chat state still mark Rooms; a stale chat-open with no room
  // cannot make the bar claim Chat or Agents either.
  {
    const page = await mount();
    await press(page, 'rooms'); await press(page, 'agents');
    await page.evaluate(() => {
      const app = document.querySelector('#app-view');
      document.querySelector('#inbox-view').hidden = true;
      app.classList.remove('rooms-open', 'mobile-open', 'inbox-open', 'chat-open');
      app.classList.add('no-room');
    });
    await settle(page);
    assert.deepEqual(await active(page), ['rooms'], 'a sign-in without a room marks Rooms after the app reset');
    await set(page, '#app-view', 'chat-open', true); await settle(page);
    assert.deepEqual(await active(page), ['rooms'], 'no-room keeps Rooms current even when chat-open lingers');
    await page.close();
  }

  // With no room selected Agents (and Chat) are not on screen: their tabs and a right-edge swipe must not arm a hidden drawer.
  {
    const page = await mount(390, { chatOpen: false, noRoom: true });
    assert.deepEqual([await press(page, 'agents'), await active(page)], [[], ['rooms']], 'the Agents tab does nothing with no room selected');
    assert.deepEqual([await press(page, 'chat'), await active(page)], [[], ['rooms']], 'the Chat tab does nothing with no room selected');
    await swipe(page, [380, 300], [240, 300]); await settle(page);
    assert.deepEqual(await page.evaluate(() => ({ agents: document.querySelector('#agents-panel').classList.contains('mobile-open'), rooms: document.querySelector('#app-view').classList.contains('rooms-open'), active: [...document.querySelectorAll('.mobile-tab.active')].map(tab => tab.dataset.tab) })), { agents: false, rooms: false, active: ['rooms'] }, 'a right-edge swipe arms no drawer with no room selected');
    await set(page, '#agents-panel', 'mobile-open', true); await settle(page);
    assert.deepEqual(await active(page), ['rooms'], 'a stale members drawer does not take the highlight');
    await page.close();
    const lingering = await mount(390, { chatOpen: true, noRoom: true });
    assert.deepEqual([await press(lingering, 'agents'), await active(lingering)], [[], ['rooms']], 'Agents stays unavailable while no-room lingers with chat-open');
    await swipe(lingering, [380, 300], [240, 300]); await settle(lingering);
    assert.equal(await lingering.evaluate(() => document.querySelector('#agents-panel').classList.contains('mobile-open')), false, 'and the swipe guard follows no-room');
    await lingering.close();
  }

  // A tab opens its view through the drawer's own buttons, closing the one that is open first; the marked tab follows.
  {
    const page = await mount();
    assert.deepEqual([await press(page, 'rooms'), await active(page)], [['rooms-toggle'], ['rooms']]);
    assert.deepEqual([await press(page, 'rooms'), await active(page)], [[], ['rooms']], 'the open view\'s tab does nothing');
    assert.deepEqual([await press(page, 'agents'), await active(page)], [['back', 'agents-toggle'], ['agents']]);
    assert.deepEqual([await press(page, 'rooms'), await active(page)], [['agents-close', 'rooms-toggle'], ['rooms']]);
    assert.deepEqual([await press(page, 'chat'), await active(page)], [['back'], ['chat']]);
    assert.deepEqual([await press(page, 'chat'), await active(page)], [[], ['chat']]);
    assert.deepEqual([await press(page, 'agents'), await active(page)], [['agents-toggle'], ['agents']]);
    assert.deepEqual([await press(page, 'agents'), await active(page)], [[], ['agents']]);
    assert.deepEqual([await press(page, 'chat'), await active(page)], [['agents-close'], ['chat']]);
    assert.equal((await marks(page)).filter(tab => tab[3] === 'page').length, 1);
    await page.close();
  }

  // The bar follows the page when something else opens or closes a drawer, and no tab is marked while the Inbox is open.
  {
    const page = await mount();
    await set(page, '#app-view', 'rooms-open', true); await settle(page);
    assert.deepEqual(await active(page), ['rooms']);
    await set(page, '#agents-panel', 'mobile-open', true); await settle(page);
    assert.deepEqual(await active(page), ['rooms'], 'the rooms drawer wins over the agents panel');
    await set(page, '#app-view', 'rooms-open', false); await settle(page);
    assert.deepEqual(await active(page), ['agents']);
    await set(page, '#agents-panel', 'mobile-open', false); await settle(page);
    assert.deepEqual(await active(page), ['chat']);
    await set(page, '#app-view', 'inbox-open', true); await settle(page);
    assert.deepEqual([await active(page), (await marks(page)).map(tab => tab[3])], [[], [null, null, null]]);
    // The Inbox really open (its view shown), then the stale render Safari kept (the beta.4 review's C15): the Agents tab still
    // highlighted and marked although no tab owns the Inbox screen.
    await page.$eval('#inbox-view', view => { view.hidden = false; }); await settle(page);
    await page.evaluate(() => { const tab = document.querySelector('.mobile-tab[data-tab=agents]'); tab.classList.add('active'); tab.setAttribute('aria-current', 'page'); });
    // Closing the Inbox alone (the view hides; the app's class write may land in another task) does not redraw the bar: no view moved,
    // so the buttons stand and a tap on one still lands. The stale mark is cleared by the next move of the owning view, when the bar
    // redraws whole (the key changes): Chat becomes the real current tab and the Agents mark is gone.
    const staleBefore = await page.$eval('.mobile-tab[data-tab=agents]', tab => tab.dataset.tab);
    await page.$eval('#inbox-view', view => { view.hidden = true; }); await settle(page);
    assert.equal(await page.$eval('.mobile-tab[data-tab=agents]', tab => tab.dataset.tab), staleBefore, 'closing the Inbox alone redraws nothing: the same Agents button stands (its stale mark waits for a view move)');
    await set(page, '#app-view', 'inbox-open', false); await set(page, '#agents-panel', 'mobile-open', false); await settle(page);
    assert.deepEqual(await active(page), ['chat']);
    assert.deepEqual(await marks(page), [['rooms', 'Rooms', 'row-btn mobile-tab', null], ['chat', 'Chat', 'row-btn mobile-tab active', 'page'], ['agents', 'Agents', 'row-btn mobile-tab', null]], 'the view move redraws the bar whole and the stale mark is gone (C15)');
    await page.close();
  }

  // On a phone an Inbox swipe leaves no drawer armed behind the Inbox view; a left-edge swipe closes the Inbox and opens
  // the rooms drawer visibly.
  {
    const page = await mount();
    await page.evaluate(() => { const view = document.querySelector('#inbox-view'); view.hidden = false; document.querySelector('#app-view').classList.add('inbox-open'); });
    await settle(page);
    assert.deepEqual(await active(page), [], 'no tab owns the open Inbox');
    await swipe(page, [380, 300], [240, 300]); await settle(page);
    assert.deepEqual(await page.evaluate(() => ({ agents: document.querySelector('#agents-panel').classList.contains('mobile-open'), rooms: document.querySelector('#app-view').classList.contains('rooms-open'), inboxHidden: document.querySelector('#inbox-view').hidden })), { agents: false, rooms: false, inboxHidden: false }, 'a right-edge swipe on the Inbox arms no hidden drawer and leaves the Inbox in place');
    await swipe(page, [10, 300], [240, 300]); await settle(page);
    assert.deepEqual(await page.evaluate(() => ({ agents: document.querySelector('#agents-panel').classList.contains('mobile-open'), rooms: document.querySelector('#app-view').classList.contains('rooms-open'), inboxHidden: document.querySelector('#inbox-view').hidden })), { agents: false, rooms: true, inboxHidden: true }, 'a left-edge swipe still closes the Inbox and opens the rooms drawer');
    await page.close();
  }

  // Activating a tab from the keyboard keeps focus on that tab instead of replacing the button under the press.
  {
    const page = await mount();
    await page.focus('.mobile-tab[data-tab="agents"]');
    await page.keyboard.press('Enter'); await settle(page);
    assert.deepEqual(await page.evaluate(() => [document.activeElement?.dataset.tab, document.activeElement?.getAttribute('aria-current')]), ['agents', 'page'], 'Enter on the Agents tab opens it and keeps focus on the same tab');
    assert.deepEqual(await active(page), ['agents']);
    await page.focus('.mobile-tab[data-tab="chat"]');
    await page.keyboard.press('Enter'); await settle(page);
    assert.deepEqual(await page.evaluate(() => [document.activeElement?.dataset.tab, document.activeElement?.getAttribute('aria-current')]), ['chat', 'page'], 'focus survives the move back to Chat');
    await page.close();
  }

  // With the Inbox open a tab closes it first (the Inbox button), then opens its view.
  {
    const page = await mount();
    await page.$eval('#inbox-toggle', node => node.click());
    assert.deepEqual(await active(page), []);
    assert.deepEqual([await press(page, 'rooms'), await active(page)], [['inbox-toggle', 'rooms-toggle'], ['rooms']]);
    await page.$eval('#inbox-toggle', node => node.click());
    assert.deepEqual([await press(page, 'chat'), await active(page)], [['inbox-toggle', 'back'], ['chat']], 'the chat tab closes the Inbox, then the drawer that was open');
    await page.close();
  }

  // The bar belongs to the phone: on a wide window a tab press drives nothing (the bar is not shown there), yet the marks still follow the page.
  {
    const page = await mount(1280);
    assert.equal(await page.$eval('#mobile-tabs', node => getComputedStyle(node).display), 'none');
    assert.deepEqual(await press(page, 'rooms'), []);
    await set(page, '#app-view', 'rooms-open', true); await settle(page);
    assert.deepEqual(await active(page), ['rooms']);
    await page.close();
  }

  // A destroyed bar is gone and no longer follows the page.
  if (REPLACED) {
    const page = await mount();
    await page.evaluate(() => window.__tabs.destroy());
    assert.equal(await page.$$eval('#mobile-tabs .mobile-tab', nodes => nodes.length), 0);
    await set(page, '#app-view', 'rooms-open', true); await settle(page);
    assert.equal(await page.$$eval('#mobile-tabs .mobile-tab', nodes => nodes.length), 0, 'a drawer opening redraws nothing');
    assert.equal(await page.evaluate(() => window.__tabs.store.current.value), 'chat', 'nor does it follow the page any more');
    await page.close();
  }

  // A class mutation that does not move the view redraws nothing: the same button element keeps the tap (a keyed remount on every
  // observed change would replace it under a tap, the way a click can lose its target mid-press).
  {
    const page = await mount();
    const before = await page.evaluate(() => [...document.querySelectorAll('#mobile-tabs .mobile-tab')].map(tab => tab.dataset.tab + ':' + getComputedStyle(tab).display));
    await set(page, '#app-view', 'some-unused-class', true); await settle(page);
    await set(page, '#agents-panel', 'some-unused-class', true); await settle(page);
    assert.deepEqual(await page.evaluate(() => [...document.querySelectorAll('#mobile-tabs .mobile-tab')].map(tab => tab.dataset.tab)),
      ['rooms', 'chat', 'agents'], 'the same three buttons stand after a class mutation that changes no view');
    assert.deepEqual(await page.evaluate(() => [...document.querySelectorAll('#mobile-tabs .mobile-tab')].map(tab => tab.dataset.tab + ':' + getComputedStyle(tab).display)), before,
      'and they are the same elements, not a redraw batch (the class before is a marker the render would have reset)');
    await page.close();
  }

  await browser.close(); server.close();
  assert.deepEqual(errors, []);
  console.log('mobile tabs page: ok');
}
main().catch(error => { console.error(error); process.exit(1); });
