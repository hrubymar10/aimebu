// One popover owner across the real components in Chromium: the runtime overlay
// inventory (every menu/popover root, registered and visible one at a time) and
// the cross-owner handoffs at desktop and phone widths, opened by pointer and by
// keyboard. web/ is served as is; no Go server. Part of `make test-ui`.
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
const fixture = fs.readFileSync(path.join(root, 'index.html'), 'utf8').replace(/<script type="module" src="\/js\/app\.js[^"]*"><\/script>/, '');
const types = { '.js': 'text/javascript', '.mjs': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml', '.png': 'image/png' };
const server = http.createServer((req, res) => {
  const url = new URL(req.url, 'http://x');
  if (url.pathname === '/fixture.html') { res.writeHead(200, { 'Content-Type': 'text/html' }); res.end(fixture); return; }
  const file = path.join(root, url.pathname);
  if (!file.startsWith(root) || !fs.existsSync(file) || fs.statSync(file).isDirectory()) { res.writeHead(404); res.end(); return; }
  res.writeHead(200, { 'Content-Type': types[path.extname(file)] || 'application/octet-stream' }); res.end(fs.readFileSync(file));
});

const sleep = ms => new Promise(resolve => setTimeout(resolve, ms));

async function main() {
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  const origin = `http://127.0.0.1:${server.address().port}`;
  const browser = await puppeteer.launch({ executablePath: chromiumPath(), headless: true, args: ['--no-sandbox', '--disable-setuid-sandbox', '--disable-dev-shm-usage'] });
  const errors = [];
  const newPage = async width => {
    const page = await browser.newPage();
    page.on('pageerror', error => errors.push(error.message));
    page.on('console', message => { if (message.type() === 'error' && !/Failed to load resource/.test(message.text())) errors.push(message.text()); });
    await page.setViewport({ width, height: 800 });
    await gotoPage(page, `${origin}/fixture.html`);
    await page.evaluate(() => {
      const nativeFetch = window.fetch.bind(window);
      window.fetch = (input, options) => {
        const url = typeof input === 'string' ? input : input.url;
        if (url === '/api/me/emoji-usage') return Promise.resolve(new Response('{"emoji":[]}', { status: 200, headers: { 'Content-Type': 'application/json' } }));
        return nativeFetch(input, options);
      };
      document.querySelector('#app-view').hidden = false;
      const style = document.createElement('style');
      style.textContent = '.test-anchor { position: fixed !important; z-index: 2147483647 !important; display: block !important; } .topbar { position: relative; z-index: 2147483646; }';
      document.head.append(style);
    });
    return page;
  };

  // Mounts the light harness used by the cross-owner handoffs: system events,
  // a project menu, a message usage button and an emoji opener.
  const mountCross = async page => rootedEvaluate(page, async () => {
    const { html, render } = await import('/js/ui.js');
    const { SystemEvents } = await import('/js/system-events.js');
    window.__events = new SystemEvents({ agentName: () => 'Agent', roomTitle: () => 'Room' });
    const se = document.querySelector('#system-events-toggle');
    se.style.setProperty('position', 'relative', 'important'); se.style.setProperty('z-index', '2147483647', 'important');

    const { ProjectMenu } = await import('/js/pages/sidebar/sidebar-list.js');
    const projectHost = document.createElement('div');
    projectHost.id = 'test-project'; projectHost.className = 'room-item test-anchor';
    projectHost.style.cssText = 'left:20px; top:140px; width:56px; height:40px;';
    document.body.append(projectHost);
    render(html`<${ProjectMenu} project=${{ id: 'prj_test', name: 'Test' }} room=${{ kind: 'home', title: 'Test' }} controls=${{ first: false, last: false }} manual=${true} store=${{ moveProject() {}, dragging: null }} onAdd=${() => {}} disabled=${false} />`, projectHost);

    const { toggleMessageUsage } = await import('/js/message-usage.js');
    const usage = document.createElement('button'); usage.type = 'button'; usage.id = 'test-usage-anchor'; usage.className = 'test-anchor'; usage.textContent = 'usage'; usage.style.cssText = 'left:220px; top:140px;'; usage.addEventListener('click', () => toggleMessageUsage(usage, { id: 'm1', usage: { model: 'test', tokens_in: 12, tokens_out: 3 } })); document.body.append(usage);

    const { openEmojiPicker } = await import('/js/emoji-picker-lazy.js');
    const emoji = document.createElement('button'); emoji.type = 'button'; emoji.id = 'test-emoji-anchor'; emoji.className = 'test-anchor'; emoji.textContent = 'emoji'; emoji.style.cssText = 'left:360px; top:140px;'; emoji.addEventListener('click', () => { openEmojiPicker({ anchor: emoji, onPick() {} }); }); document.body.append(emoji);
  });

  const scan = page => rootedEvaluate(page, async () => {
    const selectors = ['.project-menu-list', '.emoji-picker', '.system-events-popover', '.usage-popover', '.popover-panel', '[role="menu"]'];
    const roots = [...new Set(selectors.flatMap(selector => [...document.querySelectorAll(selector)]))];
    const visible = roots.filter(el => el.getClientRects().length > 0 && getComputedStyle(el).visibility !== 'hidden' && getComputedStyle(el).display !== 'none' && !el.hidden);
    const { currentPopover } = await import('/js/popover-owner.js');
    const owner = currentPopover();
    return {
      visible: visible.map(el => `${el.tagName.toLowerCase()}${el.id ? `#${el.id}` : ''}.${String(el.className).split(' ').slice(0, 2).join('.')}`),
      owned: !!owner && visible.length === 1 && (!!owner.contains?.(visible[0]) || owner.anchor === visible[0]),
    };
  });
  const visible = (page, selector) => page.evaluate(sel => {
    const el = document.querySelector(sel);
    return !!el && !el.hidden && el.getClientRects().length > 0 && getComputedStyle(el).visibility !== 'hidden' && getComputedStyle(el).display !== 'none';
  }, selector);
  const waitVisible = (page, selector) => page.waitForFunction(sel => {
    const el = document.querySelector(sel);
    return !!el && !el.hidden && el.getClientRects().length > 0 && getComputedStyle(el).visibility !== 'hidden' && getComputedStyle(el).display !== 'none';
  }, { timeout: 5000 }, selector);
  const waitOwnerGone = async page => {
    for (let attempt = 0; attempt < 40; attempt++) {
      const state = await scan(page);
      if (!state.visible.length && !await rootedEvaluate(page, async () => !!(await import('/js/popover-owner.js')).currentPopover())) return;
      await sleep(25);
    }
    assert.fail(`overlays did not close: ${JSON.stringify(await scan(page))}`);
  };
  const closeAll = async page => {
    await rootedEvaluate(page, async () => { const { closePopover, currentPopover } = await import('/js/popover-owner.js'); const owner = currentPopover(); if (owner) closePopover(owner, false); });
    await rootedEvaluate(page, () => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
    await sleep(40);
    await waitOwnerGone(page);
  };
  const activate = async (page, anchor, mode) => {
    if (mode === 'pointer') await page.click(anchor);
    else { await page.focus(anchor); await page.keyboard.press('Enter'); }
  };

  const overlays = {
    system: { anchor: '#system-events-toggle', selector: '#system-events-popover' },
    project: { anchor: '#test-project .project-menu-btn', selector: '.project-menu-list' },
    emoji: { anchor: '#test-emoji-anchor', selector: '.emoji-picker' },
    usage: { anchor: '#test-usage-anchor', selector: '.usage-popover' },
  };
  const pairs = [['system', 'project'], ['system', 'emoji'], ['usage', 'project'], ['usage', 'emoji'], ['system', 'usage']];

  try {
    // Every overlay opens alone, registers itself as the one owner, and closes
    // through the registry. The inventory includes generic popover/menu roots,
    // so a converted overlay that forgets the registry fails here.
    {
      const page = await newPage(390);
      await mountCross(page);
      await rootedEvaluate(page, async () => {
        const { html, render } = await import('/js/ui.js');
        const chat = document.querySelector('.chat'); if (chat) chat.style.display = 'flex';

        const { ContinueMenu } = await import('/js/pages/agents/spawn-dialog.js');
        const continueHost = document.createElement('div'); continueHost.className = 'test-anchor'; continueHost.style.cssText = 'left:20px; top:200px;'; document.body.append(continueHost);
        render(html`<${ContinueMenu} enabled=${true} onContinue=${() => {}} />`, continueHost);

        const { Sidebar } = await import('/js/pages/sidebar/page.js');
        window.__sidebar = new Sidebar(document.querySelector('#projects'), () => {});
        window.__sidebar.bindSort(document.querySelector('#rooms-sort'));

        const { RoomMenu } = await import('/js/pages/room-menu/page.js');
        window.__roomMenu = new RoomMenu();

        const { Health } = await import('/js/pages/health/page.js');
        window.__health = new Health({ rooms: new Map(), health: null, setHealth() {} }, { cards: new Map(), room: null }, () => {}, async () => false);

        const { MockUsagesSource } = await import('/js/usages-source.js');
        const { UsagesPopover } = await import('/js/usages-popover.js');
        window.__usages = new UsagesPopover(new MockUsagesSource(), () => {}, () => true);

        const { TopbarMenu } = await import('/js/pages/topbar/page.js');
        const topHost = document.createElement('div'); topHost.className = 'test-anchor'; topHost.style.cssText = 'left:180px; top:200px;'; document.body.append(topHost);
        const toggle = document.createElement('button'); toggle.type = 'button'; toggle.id = 'test-more-toggle'; toggle.textContent = 'more'; topHost.append(toggle);
        const menu = document.createElement('div'); menu.id = 'test-more-menu'; menu.className = 'more-menu popover-panel'; menu.setAttribute('role', 'menu'); menu.hidden = true; topHost.append(menu);
        const target = document.createElement('button'); target.type = 'button'; target.textContent = 'target'; topHost.append(target);
        new TopbarMenu({ toggle, menu, sources: [{ target, label: 'One' }], health: target });
      });
      const cases = [
        { name: 'system', open: () => page.click('#system-events-toggle'), selector: '#system-events-popover' },
        { name: 'project', open: () => page.click('#test-project .project-menu-btn'), selector: '.project-menu-list' },
        { name: 'emoji', open: () => page.click('#test-emoji-anchor'), selector: '.emoji-picker' },
        { name: 'usage', open: () => page.click('#test-usage-anchor'), selector: '.usage-popover' },
        { name: 'continue', open: () => page.click('#spawn-sessions-menu'), selector: '.spawn-continue-list' },
        { name: 'sort', open: () => page.evaluate(() => window.__sidebar.openSortMenu()), selector: '#rooms-sort-menu' },
        { name: 'room', open: () => page.evaluate(() => window.__roomMenu.store.show()), selector: '#room-menu' },
        { name: 'topbar', open: () => page.click('#test-more-toggle'), selector: '#test-more-menu' },
        { name: 'health', open: () => page.evaluate(() => window.__health.setOpen(true)), selector: '#health-popover' },
        { name: 'usages', open: () => page.evaluate(() => window.__usages.open()), selector: '#usages-popover' },
        { name: 'context', open: () => rootedEvaluate(page, async () => { const { openContextMenu } = await import('/js/components/context-menu.js'); openContextMenu({ point: { x: 200, y: 200 }, label: 'Test menu', items: [{ id: 'one', label: 'One' }] }); }), selector: '.context-menu' },
      ];
      for (const item of cases) {
        await closeAll(page);
        await item.open();
        await waitVisible(page, item.selector);
        const state = await scan(page);
        assert.equal(state.visible.length, 1, `${item.name}: one visible overlay: ${JSON.stringify(state)}`);
        assert.ok(state.owned, `${item.name}: the visible overlay is the registry owner: ${JSON.stringify(state)}`);
        await closeAll(page);
        assert.equal((await scan(page)).visible.length, 0, `${item.name}: closed leaves nothing visible`);
      }
      await page.close();
    }

    // Cross-owner handoffs: opening B while A is open closes A without focus
    // bouncing to A's anchor, leaves one visible overlay, and makes B the owner.
    for (const width of [1200, 390]) {
      const page = await newPage(width);
      await mountCross(page);
      for (const [aName, bName] of pairs) {
        const a = overlays[aName], b = overlays[bName];
        for (const mode of ['pointer', 'keyboard']) {
          for (const direction of ['forward', 'reverse']) {
            const first = direction === 'forward' ? a : b;
            const second = direction === 'forward' ? b : a;
            const firstName = direction === 'forward' ? aName : bName;
            const secondName = direction === 'forward' ? bName : aName;
            await closeAll(page);
            await activate(page, first.anchor, mode);
            await waitVisible(page, first.selector);
            assert.ok((await scan(page)).owned, `${width} ${firstName} opens through the registry`);
            await activate(page, second.anchor, mode);
            await waitVisible(page, second.selector);
            await page.waitForFunction((sel, anchor) => {
              const el = document.querySelector(sel), old = document.querySelector(anchor);
              return !!el && el.contains(document.activeElement) && !!old && !old.contains(document.activeElement);
            }, { timeout: 3000 }, second.selector, first.anchor);
            const label = `${width}px ${mode} ${firstName} → ${secondName}`;
            const state = await scan(page);
            assert.equal(state.visible.length, 1, `${label}: only the new overlay remains: ${JSON.stringify(state)}`);
            assert.ok(state.owned, `${label}: new overlay owns the registry: ${JSON.stringify(state)}`);
            assert.equal(await visible(page, first.selector), false, `${label}: old overlay is hidden`);
            assert.equal(await visible(page, second.selector), true, `${label}: new overlay is visible`);
            const active = await page.evaluate((oldAnchor, newSel) => {
              const old = document.querySelector(oldAnchor), current = document.querySelector(newSel);
              return { oldFocused: document.activeElement === old, oldInside: !!old && old.contains(document.activeElement), newInside: !!current && current.contains(document.activeElement) };
            }, first.anchor, second.selector);
            assert.deepEqual([active.oldFocused, active.oldInside, active.newInside], [false, false, true], `${label}: focus rests in the new overlay, not the old anchor`);
          }
        }
      }
      await page.close();
    }
    assert.deepEqual(errors, [], `no page errors: ${errors.join('\n')}`);
    console.log('popover owner page: ok');
  } finally {
    await browser.close();
    server.close();
  }
}

main().catch(error => { console.error(error); server.close(); process.exit(1); });
