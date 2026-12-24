// The native app bridge in Chromium. `?native=ios|ipados|macos` marks the body and routes the inbox's notification and sound to
// webkit.messageHandlers instead of the Notification API and an audio element; without it nothing changes; a missing handler throws nothing.
// web/ is served as is with its import map; no Go server. Part of `make test-ui`.
'use strict';
const { rootedEvaluate } = require('./page-goto.cjs');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const http = require('node:http');
const path = require('node:path');
const { chromiumPath } = require('./chromium-path.cjs');
let puppeteer;
try { puppeteer = require('puppeteer-core'); } catch { puppeteer = require('/usr/local/lib/node_modules/puppeteer-core'); }

const root = path.join(__dirname, '..', 'web');
const importMap = /<script type="importmap">.*?<\/script>/s.exec(fs.readFileSync(path.join(root, 'index.html'), 'utf8'))[0];
// The page's own stylesheets, in the order index.html links them.
const sheets = [...fs.readFileSync(path.join(root, 'index.html'), 'utf8').matchAll(/<link rel="stylesheet" href="([^"]+)">/g)].map(match => `<link rel="stylesheet" href="${match[1]}">`).join('');
const fixture = `<!doctype html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">${sheets}${importMap}</head><body><dialog id="settings-dialog"></dialog><dialog id="knowledge-dialog"></dialog></body></html>`;
// The page's own markup and stylesheets without app.js: the app view alone, as it is on screen.
const appFixture = fs.readFileSync(path.join(root, 'index.html'), 'utf8').replace(/<script type="module" src="\/js\/app\.js[^"]*"><\/script>/, '');
const types = { '.js': 'text/javascript', '.mjs': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml', '.png': 'image/png', '.wav': 'audio/wav' };
const server = http.createServer((req, res) => {
  const url = new URL(req.url, 'http://x');
  if (url.pathname === '/app.html') { res.writeHead(200, { 'Content-Type': 'text/html' }); res.end(appFixture); return; }
  if (url.pathname === '/fixture.html') { res.writeHead(200, { 'Content-Type': 'text/html' }); res.end(fixture); return; }
  const file = path.join(root, url.pathname);
  if (!file.startsWith(root) || !fs.existsSync(file) || fs.statSync(file).isDirectory()) { res.writeHead(404); res.end(); return; }
  res.writeHead(200, { 'Content-Type': types[path.extname(file)] || 'application/octet-stream' }); res.end(fs.readFileSync(file));
});

// Before the page's own scripts: a Notification that records every use, a hidden tab, and (with `handlers`) a WebKit-style bridge.
function install({ handlers, hidden }) {
  window.__notificationUse = [];
  window.Notification = class { constructor(title) { window.__notificationUse.push(`new ${title}`); } static get permission() { window.__notificationUse.push('permission'); return 'granted'; } static async requestPermission() { window.__notificationUse.push('request'); return 'granted'; } };
  Object.defineProperty(document, 'hidden', { get: () => hidden });
  Object.defineProperty(window, 'isSecureContext', { get: () => true });
  window.__posts = [];
  if (handlers) window.webkit = { messageHandlers: Object.fromEntries(handlers.map(name => [name, { postMessage: body => window.__posts.push([name, body]) }])) };
  window.__plays = 0;
  HTMLMediaElement.prototype.play = function () { window.__plays++; return Promise.resolve(); };
}

async function main() {
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  const origin = `http://127.0.0.1:${server.address().port}`;
  const browser = await puppeteer.launch({ executablePath: chromiumPath(), headless: true, args: ['--no-sandbox', '--disable-setuid-sandbox', '--disable-dev-shm-usage'] });
  const errors = [];
  try {
  const mount = async ({ query = '', handlers = ['notify', 'sound'], hidden = true, width = 800 } = {}) => {
    const page = await browser.newPage();
    await page.setViewport({ width, height: 844 });
    page.on('pageerror', error => errors.push(error.message));
    page.on('console', message => { if (message.type() === 'error') errors.push(message.text()); });
    await page.evaluateOnNewDocument(install, { handlers, hidden });
    await page.goto(`${origin}/fixture.html${query}`);
    await rootedEvaluate(page, async () => {
      await import('/js/native-bridge.js');
      const { InboxNotifications } = await import('/js/inbox-notifications.js');
      window.__store = new InboxNotifications(() => {}, () => {});
      window.__store.snippetOf = async () => '';
    });
    return page;
  };
  const room = { id: 'room_1', title: 'Build', notify: 'all', project_id: 'prj_1' };
  const fire = page => rootedEvaluate(page, room => {
    window.__store.message({ message_id: 'msg_1', author_id: 'agent', targets: ['me'] }, room, new Map(), 'me', false);
    window.__store.arrived([{ id: 'item_1', room_id: 'room_2', project_id: 'prj_1', question: 'Approve?' }], new Map(), new Map([['room_2', { title: 'Deploy' }]]));
    window.__store.notice({ id: 'note_1', room_id: 'room_3', question: 'Window reset' });
    return new Promise(resolve => setTimeout(resolve, 50));
  }, room);
  const state = page => page.evaluate(() => ({ posts: window.__posts, use: window.__notificationUse, plays: window.__plays, classes: [...document.body.classList].sort(), viewport: document.querySelector('meta[name=viewport]').content }));

  // Native mode: the body is marked; notify and sound go to the handlers; the Notification API is never touched, even with the tab in front.
  for (const platform of ['ios', 'ipados', 'macos']) {
    const page = await mount({ query: `?native=${platform}`, hidden: false });
    await fire(page);
    const seen = await state(page);
    assert.deepEqual(seen.classes, ['native', `native-${platform}`], `body marked for ${platform}`);
    assert.deepEqual(seen.use, [], 'the Notification API is not touched in native mode');
    assert.equal(seen.plays, 0, 'no audio element plays in native mode');
    const notifies = seen.posts.filter(([name]) => name === 'notify').map(([, body]) => body);
    assert.deepEqual(notifies.map(body => body.title), ['aimebu · Build', 'aimebu · Deploy', 'aimebu · Usages'], 'a notify per event, shown with the tab in front');
    assert.deepEqual([notifies[0].room, notifies[0].msg_id], ['room_1', 'msg_1']);
    assert.deepEqual(notifies.map(body => body.room), ['room_1', 'room_2', 'room_3'], 'every native notification carries its room');
    assert.equal(seen.viewport.includes('viewport-fit=cover'), platform !== 'macos', 'only native mobile adds viewport-fit');
    assert.ok(seen.posts.some(([name, body]) => name === 'sound' && body.sound_id === 'builtin:chime' && body.volume === 70), 'sound carries the chosen sound and volume');
    const target = await page.evaluate(() => { window.aimebuNativeOpenRoom('room_2', 'msg_9'); return window.aimebuNativePendingRoom; });
    assert.deepEqual(target, { roomID: 'room_2', messageID: 'msg_9' }, 'tap target waits until the web app is ready');
    // An Inbox-item notification carries the item itself, so the tap can open the Inbox on it: a pool_change item has no card in its
    // room to land on, and a usage alert has no room at all.
    await rootedEvaluate(page, () => {
      window.__store.arrived([
        { id: 'inb_pool_1', kind: 'pool_change', room_id: 'room_9', project_id: 'prj_1', question: 'The pool changed' },
        { id: 'usage_alert_0123456789abcdef01234567', kind: 'usage_alert', room_id: '', project_id: 'prj_1', question: 'Near the limit' },
      ], new Map(), new Map());
      return new Promise(resolve => setTimeout(resolve, 50));
    });
    const later = (await state(page)).posts.filter(([name]) => name === 'notify').map(([, body]) => body);
    assert.deepEqual([later[3].room, later[3].inbox, later[3].tag], ['room_9', 'inb_pool_1', 'aimebu-inbox-inb_pool_1'], 'a pool_change notification carries its Inbox item');
    assert.deepEqual([later[4].title, later[4].room, later[4].inbox, later[4].tag], ['aimebu · Usages', '', 'usage_alert_0123456789abcdef01234567', 'aimebu-inbox-usage_alert_0123456789abcdef01234567'], 'a usage alert carries its real item ID next to its empty room');
    const tap = await page.evaluate(() => {
      let fired = 0;
      document.addEventListener('aimebu:native-open-inbox', () => { fired++; }, { once: true });
      window.aimebuNativeOpenInboxItem('inb_pool_1');
      return [window.aimebuNativePendingInbox, fired];
    });
    assert.deepEqual(tap, [{ itemID: 'inb_pool_1' }, 1], 'an Inbox-item tap target waits until the web app is ready');
    assert.deepEqual(await page.evaluate(() => { window.aimebuNativeOpenInboxItem(''); return window.aimebuNativePendingInbox; }), { itemID: 'inb_pool_1' }, 'an empty item id changes nothing');
    assert.deepEqual(await page.evaluate(() => { window.aimebuNativeOpenInboxItem('usage_alert_0123456789abcdef01234567'); return window.aimebuNativePendingInbox; }), { itemID: 'usage_alert_0123456789abcdef01234567' }, 'a real usage-alert ID reaches the Inbox hook intact');
    await page.close();
  }
  // Simulated insets exercise the actual responsive CSS without a device. The browser's layout and viewport stay unchanged.
  for (const query of ['?native=ios', '?native=ipados', '']) {
    const page = await mount({ query, width: 390 });
    const layout = await page.evaluate(() => {
      document.body.style.setProperty('--native-safe-top', '32px');
      document.body.style.setProperty('--native-safe-left', '12px');
      document.body.style.setProperty('--native-safe-right', '8px');
      const app = document.createElement('div'); app.className = 'app';
      app.innerHTML = '<header class="topbar"></header><aside class="sidebar"></aside><section class="chat"></section><nav class="mobile-tabs"></nav>';
      document.body.append(app);
      const css = selector => getComputedStyle(app.querySelector(selector));
      return { bar: css('.topbar').height, top: css('.topbar').paddingTop, left: css('.topbar').paddingLeft,
        sidebar: css('.sidebar').paddingLeft, tabsLeft: css('.mobile-tabs').paddingLeft,
        viewport: document.querySelector('meta[name=viewport]').content };
    });
    if (query) {
      assert.equal(layout.bar, '81px', 'phone bar includes 32px top inset');
      assert.equal(layout.top, '32px');
      assert.equal(layout.left, '28px');
      assert.equal(layout.sidebar, '32px');
      assert.equal(layout.tabsLeft, '12px');
      assert.match(layout.viewport, /viewport-fit=cover/);
    } else {
      assert.equal(layout.bar, '49px');
      assert.equal(layout.top, '0px');
      assert.equal(layout.viewport, 'width=device-width, initial-scale=1');
    }
    await page.close();
  }
  // A missing handler (the bridge absent, or only some of it) fails without a JS error.
  for (const handlers of [null, [], ['sound']]) {
    const page = await mount({ query: '?native=ios', handlers });
    await fire(page);
    const seen = await state(page);
    assert.deepEqual(seen.use, [], 'still no Notification API when a handler is missing');
    assert.equal(seen.posts.filter(([name]) => name === 'notify').length, 0);
    await page.close();
  }
  // An unknown platform, or none: browser behaviour, unchanged.
  for (const query of ['', '?native=android', '?native=']) {
    const page = await mount({ query });
    await fire(page);
    const seen = await state(page);
    assert.deepEqual(seen.classes, [], `no body class for "${query}"`);
    assert.deepEqual(seen.posts, [], 'nothing is posted without native mode');
    assert.ok(seen.use.includes('new aimebu · Build') && seen.use.includes('new aimebu · Deploy') && seen.use.includes('new aimebu · Usages'), 'the Notification API shows the notes');
    assert.ok(seen.plays >= 2, 'the audio element plays');
    assert.equal(seen.viewport, 'width=device-width, initial-scale=1', 'the viewport is untouched');
    await page.close();
  }
  // The modal close, and the shortcuts the page leaves to settings.js and app.js.
  {
    const page = await mount({ query: '?native=macos' });
    const opened = await page.evaluate(() => {
      let events = 0; document.addEventListener('aimebu:open-settings', () => { events++; });
      document.dispatchEvent(new KeyboardEvent('keydown', { key: ',', metaKey: true, bubbles: true, cancelable: true }));
      return { events, hook: typeof window.aimebuNativeOpenSettings };
    });
    assert.deepEqual(opened, { events: 0, hook: 'undefined' }, 'the bridge opens no Settings itself (settings.js owns Cmd+, and app.js the hook, both with a session)');
    assert.equal(await page.evaluate(() => window.aimebuNativeCloseModal()), false, 'nothing open: nothing closed');
    assert.equal(await page.evaluate(() => { const dialog = document.querySelector('#settings-dialog'); dialog.showModal(); const closed = window.aimebuNativeCloseModal(); return [closed, dialog.open]; }).then(JSON.stringify), JSON.stringify([true, false]), 'the open dialog closes');
    // Two open dialogs: the one later in the document was opened first, the earlier one on top of it. Cmd+W closes the one on top, then the other.
    const order = await page.evaluate(() => {
      const knowledge = document.querySelector('#knowledge-dialog'); const settings = document.querySelector('#settings-dialog');
      knowledge.showModal(); settings.showModal();
      const first = window.aimebuNativeCloseModal(); const afterFirst = [settings.open, knowledge.open];
      const second = window.aimebuNativeCloseModal(); const afterSecond = [settings.open, knowledge.open];
      return { first, afterFirst, second, afterSecond };
    });
    assert.deepEqual(order, { first: true, afterFirst: [false, true], second: true, afterSecond: [false, false] }, 'the dialog on top closes first');
    const key = await page.evaluate(() => {
      const knowledge = document.querySelector('#knowledge-dialog'); const settings = document.querySelector('#settings-dialog');
      knowledge.showModal(); settings.showModal();
      const event = new KeyboardEvent('keydown', { key: 'w', metaKey: true, bubbles: true, cancelable: true });
      document.dispatchEvent(event);
      return [event.defaultPrevented, settings.open, knowledge.open];
    });
    assert.deepEqual(key, [true, false, true], 'Cmd+W on the page closes the dialog on top');
    await page.close();
    const plain = await mount();
    assert.equal(await plain.evaluate(() => typeof window.aimebuNativeCloseModal), 'undefined', 'no native hooks in a browser');
    assert.equal(await plain.evaluate(() => typeof window.aimebuNativeOpenRoom), 'undefined', 'no native room hook in a browser');
    assert.equal(await plain.evaluate(() => typeof window.aimebuNativeOpenInboxItem), 'undefined', 'no native Inbox hook in a browser');
    assert.equal(await plain.evaluate(() => HTMLDialogElement.prototype.showModal.toString().includes('native code')), true, 'showModal is untouched in a browser');
    await plain.close();
  }
  // A full-screen Settings dialog on a phone starts under the status bar: its header control sits below the top inset in the app, and the page
  // is unchanged in a browser. A headless browser has no safe area, so the inset is set on the body.
  for (const [query, inset] of [['?native=ios', 32], ['?native=ipados', 32], ['', 0]]) {
    const page = await mount({ query, width: 390 });
    const seen = await page.evaluate(() => {
      document.body.style.setProperty('--native-safe-top', '32px');
      const dialog = document.createElement('dialog'); dialog.id = 'phone-settings'; dialog.className = 'settings-modal';
      dialog.innerHTML = '<div class="settings-pane"><nav class="settings-nav"><button type="button" class="settings-nav-item">General</button></nav><div class="settings-body"><header class="settings-body-header"><button type="button" class="settings-close-btn">Close</button></header></div></div>';
      document.body.append(dialog); dialog.showModal();
      const top = selector => dialog.querySelector(selector).getBoundingClientRect().top;
      return { close: top('.settings-close-btn'), nav: top('.settings-nav-item') };
    });
    if (inset) {
      assert.ok(seen.close >= inset, `the dialog's header control (${seen.close}px) is below the ${inset}px inset for "${query}"`);
      assert.ok(seen.nav >= inset, `the dialog's list (${seen.nav}px) is below the ${inset}px inset for "${query}"`);
    } else assert.ok(seen.close < 32 && seen.nav < 32, 'a browser keeps the dialog as it was');
    await page.close();
  }
  // The document never scrolls or bounces in the app, at phone, tablet and desktop sizes: it does not overflow, it clips what would, the wheel moves nothing but
  // the panes inside it, and those still scroll. In a browser nothing changes (the root keeps its scrolling).
  {
    const size = async (query, width, height) => {
      const page = await browser.newPage();
      await page.setViewport({ width, height });
      await page.evaluateOnNewDocument(install, { handlers: ['notify', 'sound'], hidden: false });
      await page.goto(`${origin}/app.html${query}`);
      await rootedEvaluate(page, async () => {
        await import('/js/native-bridge.js');
        for (const node of document.querySelectorAll('body > :not(script):not(dialog)')) node.hidden = true;
        document.querySelector('#app-view').hidden = false;
        document.querySelector('#app-view').classList.add('chat-open'); // on a phone the chat is a view of its own
        await new Promise(resolve => setTimeout(resolve, 80));
      });
      return page;
    };
    const wheel = async (page, x, y, deltaX, deltaY) => { await page.mouse.move(x, y); await page.mouse.wheel({ deltaX, deltaY }); await new Promise(resolve => setTimeout(resolve, 120)); };
    for (const query of ['?native=ios', '?native=ipados', '?native=macos']) {
      for (const [width, height] of [[390, 844], [820, 1180], [1280, 800], [1920, 1080]]) {
        const page = await size(query, width, height);
        const seen = await page.evaluate(() => {
          const root = document.scrollingElement; const style = node => getComputedStyle(node);
          return { fits: root.scrollWidth <= root.clientWidth && root.scrollHeight <= root.clientHeight, rootStyle: [style(document.documentElement).overflowY, style(document.documentElement).overscrollBehaviorY, style(document.body).overflowY, style(document.body).overscrollBehaviorX] };
        });
        assert.equal(seen.fits, true, `the document does not overflow at ${width}x${height} for "${query}"`);
        assert.deepEqual(seen.rootStyle, ['hidden', 'none', 'hidden', 'none'], `the root and body clip and do not bounce for "${query}"`);
        // Something taller and wider than the window (what makes a page drift): the wheel still moves nothing.
        await page.evaluate(() => { const big = document.createElement('div'); big.id = 'big'; big.style.cssText = 'position:absolute;top:0;left:0;width:5000px;height:5000px;pointer-events:none'; document.body.append(big); });
        await wheel(page, Math.floor(width / 2), Math.floor(height / 2), 300, 400);
        assert.deepEqual(await page.evaluate(() => [window.scrollX, window.scrollY]), [0, 0], `a wheel does not move the document at ${width}x${height} for "${query}"`);
        await page.evaluate(() => document.querySelector('#big').remove());
        // The panes inside still scroll.
        const pane = await page.evaluate(() => {
          const messages = document.querySelector('.messages'); const filler = document.createElement('div'); filler.style.cssText = 'height:4000px;flex:none'; messages.append(filler);
          const box = messages.getBoundingClientRect();
          return { scrollable: messages.scrollHeight > messages.clientHeight, x: Math.floor(box.left + box.width / 2), y: Math.floor(box.top + Math.min(box.height, innerHeight - box.top) / 2) };
        });
        assert.equal(pane.scrollable, true, 'the message pane has more to show than fits');
        await wheel(page, pane.x, pane.y, 0, 300);
        assert.ok(await page.evaluate(() => document.querySelector('.messages').scrollTop > 0), `the message pane still scrolls at ${width}x${height} for "${query}"`);
        await page.close();
      }
    }
    // A form taller than the window is a scroller of its own: the document is locked, so the view itself scrolls to the last field, and its top stays reachable.
    for (const query of ['?native=ios', '?native=ipados', '?native=macos']) {
      for (const [width, height] of [[360, 560], [820, 400]]) {
        const page = await size(query, width, height);
        await page.evaluate(() => {
          const view = document.createElement('main'); view.id = 'tall-login'; view.className = 'login';
          view.innerHTML = '<form style="height:1200px;width:min(100%,360px)"><input id="first"><div style="height:1000px"></div><input id="last"></form>';
          for (const node of document.querySelectorAll('body > :not(script):not(dialog)')) node.hidden = true;
          document.body.append(view);
        });
        const start = await page.evaluate(() => ({ top: document.querySelector('#first').getBoundingClientRect().top, scrollable: document.querySelector('#tall-login').scrollHeight > document.querySelector('#tall-login').clientHeight }));
        assert.ok(start.top >= 0 && start.scrollable, `the tall view starts with its first field in reach and has more below at ${width}x${height} for "${query}"`);
        await wheel(page, Math.floor(width / 2), Math.floor(height / 2), 0, 3000);
        const end = await page.evaluate(() => { const view = document.querySelector('#tall-login'); return { scrolled: view.scrollTop, last: document.querySelector('#last').getBoundingClientRect().bottom, height: innerHeight, doc: window.scrollY }; });
        assert.ok(end.scrolled > 0 && end.last <= end.height + 1 && end.doc === 0, `the view scrolls to its last field at ${width}x${height} for "${query}": ${JSON.stringify(end)}`);
        await page.close();
      }
    }
    // In a browser the document keeps its normal scrolling.
    const plain = await size('', 1280, 800);
    assert.deepEqual(await plain.evaluate(() => [getComputedStyle(document.documentElement).overscrollBehaviorY, document.documentElement.classList.contains('native')]), ['auto', false], 'a browser keeps its overscroll behaviour');
    await plain.close();
  }
  // Every other full-screen dialog and view clears the status bar too: in the app its top padding is the browser's plus the 32px inset.
  {
    const cases = [
      ['handbook', '<dialog class="handbook-dialog"><header class="handbook-header"><button type="button">Close</button></header></dialog>', '.handbook-header'],
      ['team-flow', '<dialog class="team-flow-modal"><header class="team-flow-modal-header"><button type="button">Back</button></header></dialog>', '.team-flow-modal-header'],
      ['team-flow diagram', '<dialog class="team-flow-lightbox"><button type="button">Close diagram</button></dialog>', '.team-flow-lightbox'],
      ['open questions', '<dialog id="open-questions-dialog" class="open-questions-dialog"><form><button type="button">Close</button></form></dialog>', 'form'],
      ['agent log', '<dialog id="agent-log-dialog"><header class="agent-log-head"><button type="button">Close</button></header></dialog>', '.agent-log-head'],
      ['sign-in view', '<main class="login"><button type="button">Sign in</button></main>', '.login'],
    ];
    const measure = async query => {
      const page = await mount({ query, width: 390 });
      const out = await page.evaluate(cases => {
        document.body.style.setProperty('--native-safe-top', '32px');
        return cases.map(([name, markup, selector]) => {
          const host = document.createElement('div'); host.innerHTML = markup; const root = host.firstElementChild; document.body.append(root);
          if (root.tagName === 'DIALOG') root.showModal();
          const padding = parseFloat(getComputedStyle(selector === root.tagName.toLowerCase() || root.matches(selector) ? root : root.querySelector(selector)).paddingTop);
          root.remove();
          return [name, padding];
        });
      }, cases);
      await page.close();
      return Object.fromEntries(out);
    };
    const browser = await measure('');
    for (const query of ['?native=ios', '?native=ipados']) {
      const native = await measure(query);
      for (const [name] of cases) assert.equal(native[name] - browser[name], 32, `the ${name} clears the 32px inset for "${query}" (${browser[name]}px in a browser, ${native[name]}px in the app)`);
    }
  }
  // Settings → Notifications in the app says that the app shows the notes, with no browser permission to ask; a browser is unchanged.
  for (const [query, native] of [['?native=ios', true], ['', false]]) {
    const page = await mount({ query });
    const seen = await rootedEvaluate(page, async () => {
      const { render, html } = await import('/js/ui.js');
      const { NotificationsPage } = await import('/js/pages/notifications/notifications-page.js');
      const host = document.createElement('div'); document.body.append(host);
      render(html`<${NotificationsPage} openToken=${0} notifications=${window.__store} />`, host);
      await new Promise(resolve => setTimeout(resolve, 50));
      const status = host.querySelector('#notification-status');
      return { label: host.querySelector('#notification-permission').textContent, hidden: status.hidden, text: status.textContent };
    });
    if (native) assert.deepEqual(seen, { label: 'Shown by the app', hidden: false, text: 'Notifications are shown by the aimebu app while it runs.' });
    else assert.deepEqual(seen, { label: 'Enabled', hidden: false, text: 'Browser permission: allowed. Notifications appear only while this tab is hidden.' }, 'a browser shows its own permission state');
    await page.close();
  }
  // The bar that offers browser notifications is never shown in the app (the shell shows the notes itself); in a browser it still is,
  // while the permission has not been asked yet.
  for (const [query, shown] of [['?native=ios', false], ['?native=macos', false], ['', true]]) {
    const page = await mount({ query, hidden: false });
    const seen = await rootedEvaluate(page, async () => {
      const { NotificationBannerModel } = await import('/js/pages/banners/model.js');
      const model = new NotificationBannerModel({ notifications: window.__store, saveDismissed() {}, permission: () => 'default', isHidden: () => false });
      model.attention();
      return { hidden: model.hidden, available: window.__store.available };
    });
    assert.equal(!seen.hidden, shown, `the notification bar ${shown ? 'is' : 'is not'} shown for "${query}"`);
    assert.equal(seen.available, shown, `browser notifications ${shown ? 'are' : 'are not'} offered for "${query}"`);
    await page.close();
  }
  assert.deepEqual(errors, [], 'no page errors');
  console.log('native bridge page tests passed');
  } finally {
    await browser.close();
    server.close();
  }
}

main().catch(error => { console.error(error); process.exit(1); });
