// The reload bar's place in the page's layout (web/js/pages/banners/page.js): the bar stands in the body above the app shell, and while it
// shows the shell gives up its height, so bar + shell stay one viewport, nothing is pushed below the fold, and with the bar gone the shell
// is full height again. The two banners that live inside the chat (the admins' update banner and the notification offer) are checked to keep
// fitting: the chat is a bounded column, so a banner there shrinks the messages, not the page. web/ is served as is with its import map and
// markup, without app.js; no Go server. Part of `make test-ui`.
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

async function main() {
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  const origin = `http://127.0.0.1:${server.address().port}`;
  const browser = await puppeteer.launch({ executablePath: chromiumPath(), headless: true, args: ['--no-sandbox', '--disable-setuid-sandbox', '--disable-dev-shm-usage'] });
  const errors = [];
  try {
    // The app shell is drawn as the app leaves it: no room selected on a desktop, and the chat column open on a phone, where the shell shows
    // one view at a time and the composer only exists with the chat open.
    const mount = async (width, height, phone) => {
      const page = await browser.newPage();
      page.on('pageerror', error => errors.push(`pageerror: ${error.message}`));
      page.on('console', message => { if (message.type() === 'error' && !/Failed to load resource/.test(message.text())) errors.push(`console: ${message.text()}`); });
      await page.setViewport({ width, height });
      await gotoPage(page, `${origin}/fixture.html`);
      await page.evaluate(phone => {
        const app = document.querySelector('#app-view');
        app.hidden = false;
        // app.js hides the boot and sign-in views once it knows which one to show; the fixture draws the shell alone.
        for (const view of document.querySelectorAll('main')) if (view !== app) view.hidden = true;
        if (phone) app.classList.add('chat-open');
      }, phone);
      return page;
    };
    const shape = page => page.evaluate(() => {
      const bar = document.querySelector('#update-bar');
      const app = document.querySelector('#app-view').getBoundingClientRect();
      const composer = document.querySelector('#composer').getBoundingClientRect();
      return {
        scroll: document.scrollingElement.scrollHeight, inner: window.innerHeight,
        appHeight: app.height, barHeight: bar ? bar.getBoundingClientRect().height : 0,
        composerBottom: composer.bottom,
      };
    });
    const fits = (seen, what) => {
      assert.ok(seen.scroll <= seen.inner, `${what}: the page does not scroll (scrollHeight ${seen.scroll} > innerHeight ${seen.inner})`);
      assert.ok(seen.composerBottom <= seen.inner, `${what}: the composer's bottom edge is inside the viewport (${seen.composerBottom} > ${seen.inner})`);
    };
    const splits = (seen, what) => assert.ok(Math.abs(seen.appHeight + seen.barHeight - seen.inner) <= 1,
      `${what}: shell ${seen.appHeight.toFixed(1)} + bar ${seen.barHeight.toFixed(1)} = viewport ${seen.inner} within 1px`);

    for (const [width, height, phone, what] of [[1280, 800, false, 'desktop'], [390, 844, true, 'phone']]) {
      // Without the bar the shell is the whole viewport.
      {
        const page = await mount(width, height, phone);
        const before = await shape(page);
        assert.ok(Math.abs(before.appHeight - before.inner) <= 1, `${what}, no bar: the shell is the viewport's height`);
        fits(before, `${what}, no bar`);
        // The bar shows: the shell shrinks to what is left, so bar + shell fill the viewport exactly and nothing spills below the fold.
        await rootedEvaluate(page, async () => {
          const { UpdateBar } = await import('/js/pages/banners/page.js');
          window.__reloadBar = new UpdateBar({ reload: () => {} });
          window.__reloadBar.show();
        });
        await page.waitForSelector('#update-bar');
        const withBar = await shape(page);
        assert.match(await page.$eval('#update-bar', node => node.textContent), /aimebu was updated/, `${what}: the bar is the reload ask`);
        fits(withBar, `${what}, bar shown`);
        splits(withBar, `${what}, bar shown`);
        // The bar answered (a reload): with it gone the shell is the whole viewport again.
        await page.evaluate(() => document.querySelector('#update-bar').remove());
        const after = await shape(page);
        assert.ok(Math.abs(after.appHeight - after.inner) <= 1, `${what}, bar gone: the shell is the viewport's height again`);
        fits(after, `${what}, bar gone`);
        await page.close();
      }
      // The two banners that live inside the chat do not push the page about: showing both, the shell still fits.
      {
        const page = await mount(width, height, phone);
        await rootedEvaluate(page, async () => {
          const { NotificationBanner, UpdateBanner } = await import('/js/pages/banners/page.js');
          window.__notify = new NotificationBanner({ notifications: { available: true, requestPermission: () => {} }, saveDismissed: () => {}, permission: () => 'default' });
          window.__update = new UpdateBanner({ getStatus: async () => ({ checked: true, state: 'available', version: 'v9' }), ack: async () => {}, anchor: window.__notify.bar });
          window.__notify.bar.hidden = false;
          window.__update.bar.hidden = false;
        });
        const both = await shape(page);
        fits(both, `${what}, both in-chat banners shown`);
        await page.close();
      }
    }
  } finally {
    await browser.close();
    server.close();
  }
  if (errors.length) { console.error(errors.join('\n')); process.exit(1); }
  console.log('test-update-bar-layout-page: ok');
}

main().catch(error => { console.error(error); process.exit(1); });
