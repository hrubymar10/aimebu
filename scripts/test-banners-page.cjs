// The three bars (web/js/pages/banners/) in Chromium: each bar's element, where it is put, its role and label, its icon buttons, and that a
// call draws at once. Their rules are in scripts/test-update-banner.cjs and scripts/test-notification-banner.cjs (vm); the update bar's reload
// rules in scripts/test-events-page.cjs. web/ is served as is with its import map; no Go server. Part of `make test-ui`.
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
const importMap = /<script type="importmap">.*?<\/script>/s.exec(fs.readFileSync(path.join(root, 'index.html'), 'utf8'))[0];
const fixture = `<!doctype html><html><head><meta charset="utf-8"><link rel="stylesheet" href="/css/layers.css"><link rel="stylesheet" href="/css/reset.css"><link rel="stylesheet" href="/css/tokens.css"><link rel="stylesheet" href="/css/base.css"><link rel="stylesheet" href="/css/layout.css"><link rel="stylesheet" href="/css/components-v1.css"><link rel="stylesheet" href="/css/components-app.css"><link rel="stylesheet" href="/css/themes.css"><link rel="stylesheet" href="/css/utilities.css">${importMap}</head>
<body><main id="first"></main><div class="chat"><header>Room</header><div id="messages"></div></div></body></html>`;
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
  try {
    const page = await browser.newPage();
    page.on('pageerror', error => errors.push(error.message));
    page.on('console', message => { if (message.type() === 'error') errors.push(message.text()); });
    await gotoPage(page, `${origin}/fixture.html`);

    // The notification banner sits right after the room header and the update banner right after it (app.js anchors it on `.bar`, which exists as
    // soon as the banner is constructed); both hidden, labelled regions with icon buttons (a tooltip and a name each, no text).
    const placed = await rootedEvaluate(page, async () => {
      const { NotificationBanner, UpdateBanner } = await import('/js/pages/banners/page.js');
      window.__asks = [];
      window.__notify = new NotificationBanner({ notifications: { available: true, requestPermission: () => new Promise(resolve => window.__asks.push(resolve)) }, saveDismissed: () => { window.__saved = (window.__saved || 0) + 1; }, permission: () => 'default' });
      const anchored = !!window.__notify.bar;
      window.__acks = [];
      window.__update = new UpdateBanner({ getStatus: async () => window.__status, ack: async kind => { window.__acks.push(kind); if (window.__refuse) throw new Error('refused'); }, anchor: window.__notify.bar });
      const header = document.querySelector('.chat > header');
      const bar = node => ({ hidden: node.hidden, role: node.getAttribute('role'), label: node.getAttribute('aria-label'), glyph: node.firstElementChild?.className, glyphHidden: node.firstElementChild?.getAttribute('aria-hidden'),
        buttons: [...node.querySelectorAll('button')].map(button => ({ cls: button.className, title: button.title, named: button.getAttribute('aria-label') === button.title, text: button.textContent, type: button.type })) });
      return { anchored, order: [header.nextElementSibling === window.__notify.bar, window.__notify.bar.nextElementSibling === window.__update.bar], notify: bar(window.__notify.bar), update: bar(window.__update.bar),
        texts: [window.__notify.bar.querySelector('.notification-banner-text')?.textContent, window.__notify.bar.className, window.__update.bar.className] };
    });
    assert.equal(placed.anchored, true, 'the notification banner has its element at once');
    assert.deepEqual(placed.order, [true, true], 'right after the header, then the update banner right after it');
    assert.deepEqual(placed.texts, ['Get a browser notification when something needs you.', 'notification-banner', 'update-banner']);
    assert.deepEqual([placed.notify.hidden, placed.notify.role, placed.notify.label, placed.notify.glyph, placed.notify.glyphHidden], [true, 'region', 'Browser notifications', 'icon-mask icon-mask-bell', 'true']);
    assert.deepEqual([placed.update.hidden, placed.update.role, placed.update.label, placed.update.glyph, placed.update.glyphHidden], [true, 'region', 'aimebu update', 'icon-mask icon-mask-health', 'true']);
    assert.deepEqual(placed.notify.buttons.map(button => button.cls), ['btn-icon notification-banner-enable', 'btn-icon notification-banner-dismiss']);
    assert.deepEqual(placed.update.buttons.map(button => button.cls), ['btn-icon update-banner-copy', 'btn-icon update-banner-remind', 'btn-icon update-banner-skip']);
    for (const button of [...placed.notify.buttons, ...placed.update.buttons]) assert.ok(button.title && button.named && button.text === '' && button.type === 'button', `icon button: ${JSON.stringify(button)}`);

    // A call draws at once: attention shows the bar, Enable is off while the browser asks, and the bar closes once it answered; Dismiss is saved.
    const notified = await rootedEvaluate(page, async () => {
      const out = {}; const bar = window.__notify.bar, enable = () => bar.querySelector('.notification-banner-enable');
      window.__notify.attention(); out.shown = !bar.hidden;
      enable().click(); out.asking = [enable().disabled, window.__asks.length];
      window.__asks[0](); await new Promise(resolve => setTimeout(resolve, 0)); out.answered = [bar.hidden, enable().disabled];
      window.__notify.reset(false); window.__notify.attention(); bar.querySelector('.notification-banner-dismiss').click(); out.dismissed = [bar.hidden, window.__saved, window.__notify.dismissed];
      return out;
    });
    assert.deepEqual(notified, { shown: true, asking: [true, 1], answered: [true, false], dismissed: [true, 1, true] });

    // The update banner says what the server found, with the version in bold and the command as code; a refused answer is in the bar's tooltip.
    const updated = await rootedEvaluate(page, async () => {
      const bar = window.__update.bar, out = {};
      window.__status = { checked: true, state: 'available', version: 'v2.1.0' };
      await window.__update.setAccount({ admin: true, owner: false });
      out.shown = [bar.hidden, bar.querySelector('.update-banner-text').innerHTML];
      window.__refuse = true; bar.querySelector('.update-banner-remind').click(); await new Promise(resolve => setTimeout(resolve, 0));
      out.refused = [bar.hidden, bar.title, window.__acks.slice()];
      window.__refuse = false; bar.querySelector('.update-banner-skip').click(); await new Promise(resolve => setTimeout(resolve, 0));
      out.skipped = [bar.hidden, bar.title, window.__acks.slice()];
      window.__status = { checked: true, state: 'unbuilt', version: 'v2.2.0' };
      await window.__update.refresh(); out.unbuilt = bar.querySelector('.update-banner-text').innerHTML;
      window.__status = { checked: true, state: 'available', version: 'v2.2.0', install_method: 'homebrew' };
      await window.__update.refresh(); out.homebrew = bar.querySelector('.update-banner-text').innerHTML;
      return out;
    });
    assert.deepEqual(updated.shown, [false, '<strong>v2.1.0</strong> is available on this channel — run <code>aimebu update</code> on the server host.']);
    assert.deepEqual(updated.refused, [false, 'Could not save your answer: refused', ['remind']]);
    assert.deepEqual(updated.skipped, [true, '', ['remind', 'skip']]);
    assert.equal(updated.unbuilt, '<strong>v2.2.0</strong> is checked out but the built binary is older — delete the cached binary in the clone (<code>aimebu-&lt;os&gt;-&lt;arch&gt;</code>), run <code>aimebu version</code> once to rebuild it, then restart the server.');
    assert.equal(updated.homebrew, '<strong>v2.2.0</strong> is available on this channel — run <code>brew upgrade aimebu</code> on the server host.');

    // On a phone each banner collapses to one line with a "Details" switch, and only one banner shows at a time: the update banner first,
    // the notification offer once it is answered. A desktop width keeps both banners open with all their controls.
    await page.setViewport({ width: 390, height: 844 });
    const compact = await rootedEvaluate(page, async () => {
      const out = {}; const notify = window.__notify.bar, update = window.__update.bar;
      await window.__update.refresh(); // redrawn at the phone's width, so the banner draws its compact line and takes the slot
      out.updateCompact = [!update.hidden, [...update.querySelectorAll(':scope > button')].map(button => button.className), update.querySelector('.update-banner-text').textContent];
      out.notifyHeld = notify.hidden;
      update.querySelector('.banner-details').click();
      await new Promise(resolve => setTimeout(resolve, 0));
      out.updateOpen = [...update.querySelectorAll('button')].map(button => button.className);
      window.__notify.reset(false); window.__notify.attention(); // the notification offer draws while the update banner holds the slot
      out.notifyHiddenWhileHeld = notify.hidden;
      window.__status = { checked: true, state: '', version: '' };
      await window.__update.refresh(); // the update notice cleared: the slot is free, the notification offer shows
      const short = notify.querySelector('.notification-banner-text');
      out.notifyShown = [!notify.hidden, [...notify.querySelectorAll(':scope > button')].map(button => button.className), short.textContent,
        short.scrollWidth <= short.clientWidth];
      notify.querySelector('.banner-details').click();
      await new Promise(resolve => setTimeout(resolve, 0));
      out.notifyOpen = [...notify.querySelectorAll('button')].map(button => button.className);
      return out;
    });
    assert.deepEqual(compact.updateCompact, [true, ['btn btn-sm banner-details'], 'Update available'], 'the update banner is one summary line with Details');
    assert.equal(compact.notifyHeld, true, 'the notification offer waits while the update banner holds the phone slot');
    assert.deepEqual(compact.updateOpen, ['btn btn-sm banner-details', 'btn-icon update-banner-copy', 'btn-icon update-banner-remind', 'btn-icon update-banner-skip'], 'Details opens the full text and its controls');
    assert.equal(compact.notifyHiddenWhileHeld, true, 'and the offer stays hidden until the slot is free');
    assert.deepEqual(compact.notifyShown, [true, ['btn btn-sm banner-details'], 'Turn on browser notifications', true], 'the offer fits on one line at 390 px with Details');
    if (process.env.AIMEBU_SHOT_DIR) {
      await page.evaluate(() => window.__notify.bar.querySelector('.banner-details').click());
      await page.screenshot({ path: path.join(process.env.AIMEBU_SHOT_DIR, 'after-banner.png') });
    }
    assert.deepEqual(compact.notifyOpen, ['btn btn-sm banner-details', 'btn-icon notification-banner-enable', 'btn-icon notification-banner-dismiss'], 'and its controls open under Details');
    await page.setViewport({ width: 1280, height: 900 });
    const wideAgain = await page.evaluate(async () => {
      window.__status = { checked: true, state: 'available', version: 'v2.1.0' }; // the compact block cleared the notice; restore a live one
      window.__notify.reset(false); window.__notify.attention();
      await window.__update.refresh();
      const notify = window.__notify.bar, update = window.__update.bar;
      return { notify: [...notify.querySelectorAll('button')].map(button => button.className), update: [...update.querySelectorAll('button')].map(button => button.className), both: [!notify.hidden, !update.hidden] };
    });
    assert.deepEqual(wideAgain.both, [true, true], 'a desktop shows both banners');
    assert.deepEqual(wideAgain.notify, ['btn-icon notification-banner-enable', 'btn-icon notification-banner-dismiss'], 'no Details switch at a desktop width');
    assert.deepEqual(wideAgain.update, ['btn-icon update-banner-copy', 'btn-icon update-banner-remind', 'btn-icon update-banner-skip'], 'the update banner keeps its three controls');

    // The update bar is made on its first call and put first in the body: stale() keeps it up while a draft would be lost, with a reload icon
    // button; a later show() keeps what it says.
    const stale = await rootedEvaluate(page, async () => {
      const { UpdateBar } = await import('/js/pages/banners/page.js');
      let reloads = 0; const bar = new UpdateBar({ reload: () => { reloads++; }, hasDraft: () => true });
      const before = [bar.bar, document.querySelector('#update-bar')];
      const answer = bar.stale(); bar.show();
      const node = document.querySelector('#update-bar');
      const out = { before, answer, first: document.body.firstElementChild === node && bar.bar === node, cls: node.className, role: node.getAttribute('role'), text: node.querySelector('span').textContent,
        button: [node.querySelector('button').className, node.querySelector('button').getAttribute('aria-label'), node.querySelector('button').title, node.querySelector('button .icon-mask-refresh') !== null] };
      node.querySelector('button').click(); out.reloads = reloads; node.remove();
      return out;
    });
    assert.deepEqual(stale, { before: [null, null], answer: 'bar', first: true, cls: 'update-bar', role: 'alert', text: 'A new version is ready, reload to continue.', button: ['btn-icon update-bar-reload', 'Reload', 'Reload', true], reloads: 1 });

    // The banner spans the chat panel's full width in every state: with no room selected the members column is not there (the stored
    // open state is kept for when a room is selected again), and with a room open the banner gives the column its room back.
    // Back to the block's own width (701-1279: the docked-thread --col rule applies here, not at 1280).
    await page.setViewport({ width: 800, height: 600 });
    const app = await rootedEvaluate(page, async () => {
      const main = document.createElement('main'); main.className = 'app'; main.id = 'app-view';
      main.innerHTML = `<header class="topbar"></header><aside class="sidebar"></aside><section class="chat"><header>Room</header><div class="chat-empty"></div></section>`;
      document.body.append(main);
      const build = () => {
        const bar = document.createElement('div'); bar.className = 'notification-banner'; bar.setAttribute('role', 'region');
        bar.innerHTML = '<span class="notification-banner-text">Get a browser notification when something needs you.</span>';
        main.querySelector('.chat').insertBefore(bar, main.querySelector('.chat > header').nextSibling);
        return bar;
      };
      // A state change that turns :has() on or off is applied on a throttled style recalc, which a loaded machine delays further:
      // poll until --col reads the same twice, 100ms apart (at most a second).
      const measure = async () => {
        const chat = main.querySelector('.chat'), bar = chat.querySelector('.notification-banner');
        let col = getComputedStyle(chat).getPropertyValue('--col').trim();
        for (let waited = 0; waited < 1000; waited += 100) {
          await new Promise(resolve => setTimeout(resolve, 100));
          const next = getComputedStyle(chat).getPropertyValue('--col').trim();
          if (next === col) break;
          col = next;
        }
        const first = chat.firstElementChild === chat.querySelector('header') ? chat.querySelector('header').nextElementSibling : chat.firstElementChild;
        return { hasBar: !!bar, col, chatRight: chat && Math.round(chat.getBoundingClientRect().right), barRight: bar ? Math.round(bar.getBoundingClientRect().right) : null,
          stripRight: first ? Math.round(first.getBoundingClientRect().right) : null, stripMargin: first ? getComputedStyle(first).marginRight : null };
      };
      const states = {};
      const bar = build();
      // no room, members column "open" (the stored state): nothing may reserve the column
      main.classList.add('no-room');
      main.querySelector('.chat').classList.remove('agents-collapsed');
      states.noRoomOpen = await measure();
      // no room, members column collapsed (the stored state says collapsed): the same, no reservation either way
      main.querySelector('.chat').classList.add('agents-collapsed');
      states.noRoomCollapsed = await measure();
      // a room open, the column as it was stored (open): the banner gives the column its room back
      main.classList.remove('no-room');
      main.querySelector('.chat').classList.remove('agents-collapsed');
      states.roomOpen = await measure();
      // a room open, the column collapsed
      main.querySelector('.chat').classList.add('agents-collapsed');
      states.roomCollapsed = await measure();
      // the thread panel open beside the members column (>= 1280px puts the thread at the chat's right, the members column beside it)
      main.querySelector('.chat').classList.remove('agents-collapsed');
      const thread = document.createElement('aside'); thread.className = 'thread-panel'; thread.id = 'x-thread';
      main.querySelector('.chat').append(thread);
      states.threadOpen = await measure();
      // the sidebar collapsed (the chat keeps the members column's reservation: only the members column matters here)
      thread.remove();
      main.classList.add('rooms-collapsed');
      states.sidebarCollapsed = await measure();
      main.classList.remove('rooms-collapsed');
      // no room with the Usages overview open: the overview stands in for the members column and keeps its room (at every width).
      // The overview is the panel's own render now: mount the real popover (its portal lands in the chat) and open it, then close it.
      main.classList.add('no-room');
      // The banners fixture builds its own main (no topbar host spans), so the toggle has no host: hand the panel one.
      const host = document.createElement('span'); host.id = 'usages-toggle-host'; host.style.display = 'contents';
      main.querySelector('.topbar').append(host);
      const { UsagesPopover } = await import('/js/usages-popover.js');
      window.__bannersUsages = new UsagesPopover({ list: async () => ({ providers: [] }) }, () => {}, () => true, { chat: main.querySelector('.chat'), toggleHost: main.querySelector('.topbar #usages-toggle-host') });
      await window.__bannersUsages.open();
      states.noRoomUsages = await measure();
      window.__bannersUsages.close();
      main.classList.remove('no-room');
      return states;
    });
    // The thread panel beside the members column at the wide layout (1280px): the banner keeps the members column's room and stops
    // short of the thread panel, as the fixed calc() margins did before this change; with the members column collapsed the banner
    // reaches the panel edge (the thread is beside it). The thread-open banner has no rule of its own — it follows --col, which is
    // the members column's reservation at this width (the pre-existing --col: 0 rule for a docked thread is in the 701-1279 block).
    await page.setViewport({ width: 1280, height: 900 });
    const wide = await rootedEvaluate(page, async () => {
      const main = document.querySelector('#app-view'), chat = main.querySelector('.chat'), bar = chat.querySelector('.notification-banner');
      let thread = chat.querySelector('.thread-panel');
      if (!thread) { thread = document.createElement('aside'); thread.className = 'thread-panel'; thread.id = 'x-thread'; chat.append(thread); }
      let members = chat.querySelector('.agents-panel');
      if (!members) { members = document.createElement('aside'); members.className = 'agents-panel'; members.id = 'x-agents'; members.innerHTML = '<header><h2>Members</h2></header>'; chat.append(members); }
      const measure = async () => {
        await new Promise(resolve => setTimeout(resolve, 150));
        const header = chat.querySelector(':scope > header'), members = chat.querySelector('.agents-panel');
        const box = el => { const r = el.getBoundingClientRect(); return { left: Math.round(r.left), right: Math.round(r.right) }; };
        return { col: getComputedStyle(chat).getPropertyValue('--col').trim(), header: box(header), banner: box(bar), members: box(members), thread: box(thread), chat: box(chat) };
      };
      const states = {};
      states.threadWide = await measure();
      chat.classList.add('agents-collapsed');
      states.threadWideCollapsed = await measure();
      chat.classList.remove('agents-collapsed');
      members.remove();
      return states;
    });
    await page.setViewport({ width: 800, height: 600 });
    // A phone: the drawer takes no width.
    await page.setViewport({ width: 390, height: 844 });
    const phone = await page.evaluate(() => {
      const main = document.querySelector('#app-view');
      const chat = main.querySelector('.chat');
      // The team-flow home panel's reservation is --col too: on a phone (drawer layout) it reserves nothing, with a room open.
      const flow = document.createElement('div'); flow.id = 'team-flow-home';
      chat.insertBefore(flow, chat.querySelector('header').nextSibling);
      const flowMargin = getComputedStyle(flow).marginRight;
      const col = getComputedStyle(chat).getPropertyValue('--col').trim();
      flow.remove();
      return { flowMargin, col,
        mainExists: !!main, chatExists: !!chat, bars: chat ? chat.querySelectorAll('.notification-banner').length : -1,
        chatHTML: chat ? chat.innerHTML.slice(0, 300) : null,
        chatRight: chat ? Math.round(chat.getBoundingClientRect().right) : null,
        barRight: chat && chat.querySelector('.notification-banner') ? Math.round(chat.querySelector('.notification-banner').getBoundingClientRect().right) : null };
    });
    await page.setViewport({ width: 2400, height: 900 });
    const app2 = { ...app, phone };

    assert.equal(app.noRoomOpen.col, '0px', 'no room: the members column reserves nothing');
    assert.equal(app.noRoomOpen.barRight, app.noRoomOpen.chatRight, `no room, column open: the banner reaches the panel's right edge (${JSON.stringify(app.noRoomOpen)})`);
    assert.equal(app.noRoomCollapsed.col, '0px', 'no room with the column collapsed: still nothing reserved');
    assert.equal(app.noRoomCollapsed.barRight, app.noRoomCollapsed.chatRight, 'no room, column collapsed: the banner reaches the panel edge');
    assert.notEqual(app.roomOpen.col, '0px', 'a room open: the members column reserves its room again');
    assert.ok(app.roomOpen.barRight < app.roomOpen.chatRight, 'a room open with the column open: the banner leaves the members column its room');
    assert.equal(app.roomCollapsed.col, '0px', 'a room open with the column collapsed: nothing reserved');
    assert.equal(app.roomCollapsed.barRight, app.roomCollapsed.chatRight, 'a room open with the column collapsed: the banner reaches the panel edge');
    // The thread panel open: below 1280px the thread takes the members column's place (the banner reaches the panel's right edge,
    // the thread strip is beside it); at 1280px and up the thread sits beside the members column and the banner leaves both their room.
    assert.equal(app.threadOpen.col, '0px', 'the thread open at 900px takes the column\'s place');
    assert.equal(app.threadOpen.barRight, app.threadOpen.chatRight, 'the thread open at 900px: the banner reaches the panel edge, the thread strip beside it');
    assert.notEqual(app.sidebarCollapsed.col, '0px', 'the sidebar collapsed leaves the members column (open from the thread state) its room');
    assert.ok(app.sidebarCollapsed.barRight < app.sidebarCollapsed.chatRight, 'the sidebar collapsed changes nothing for the members column');
    assert.equal(app2.phone.barRight, app2.phone.chatRight, 'on a phone the banner spans the panel');
    // No room with the Usages overview open: the overview keeps the members column's room, so the banner stays clear of it.
    assert.notEqual(app.noRoomUsages.col, '0px', `no room with Usages open: the overview keeps its room (${JSON.stringify(app.noRoomUsages)})`);
    assert.ok(app.noRoomUsages.barRight < app.noRoomUsages.chatRight, 'no room with Usages open: the banner stays clear of the overview');
    // The team-flow home panel's reservation is --col too: on a phone it resolves to 0, not the members column's fallback width.
    assert.equal(app2.phone.col, '0px', `on a phone the chat reserves nothing for the members column (${app2.phone.col})`);
    assert.equal(app2.phone.flowMargin, '0px', `the team-flow home panel reserves nothing on a phone (${app2.phone.flowMargin})`);
    // The thread panel beside the members column at 1280px: the banner keeps the members column's room (its right edge stops at the
    // members column's left edge minus the gap) and the header stops at the thread panel's left edge — the layout the fixed calc()
    // margins gave before this change, asserted so a later change of --col cannot silently cover the members column's top.
    assert.equal(wide.threadWide.col, 'calc(260px + 6px)', `a thread open at 1280px keeps the members column's reservation (${wide.threadWide.col})`);
    assert.ok(Math.abs(wide.threadWide.banner.right - (wide.threadWide.members.left - 6)) <= 1, `the banner stops short of the members column beside the thread (${JSON.stringify(wide.threadWide.banner)} vs ${JSON.stringify(wide.threadWide.members)})`);
    assert.ok(Math.abs(wide.threadWide.header.right - wide.threadWide.thread.left) <= 1, `the header stops at the thread panel (${JSON.stringify(wide.threadWide.header)} vs ${JSON.stringify(wide.threadWide.thread)})`);
    assert.equal(wide.threadWideCollapsed.col, '0px', `the thread with the members column collapsed reserves nothing (${wide.threadWideCollapsed.col})`);
    assert.equal(wide.threadWideCollapsed.banner.right, wide.threadWideCollapsed.chat.right, 'the thread with the members column collapsed: the banner reaches the panel edge');
    await page.evaluate(() => document.querySelector('#app-view')?.remove());

    assert.deepEqual(errors, [], 'no page errors');
    console.log('banners page tests passed');
  } finally {
    await browser.close();
    server.close();
  }
}

main().catch(error => { console.error(error); process.exit(1); });
