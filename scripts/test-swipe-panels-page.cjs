// Swipe gestures on a phone in Chromium: a horizontal swipe on the chat opens the rooms panel (left to right) or the agents panel (right to left), the
// opposite swipe closes an open panel, and a swipe from the left edge, a vertical scroll, a short drag, a swipe over a dialog, a focused field, a
// sideways-scrolling element or a busy long press, and any swipe on a wide window, do nothing. web/ is served as is with synthetic touch events;
// no Go server. Part of `make test-ui`.
'use strict';
const { gotoPage } = require('./page-goto.cjs');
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
  const mount = async (width = 390) => {
    const page = await browser.newPage();
    page.on('pageerror', error => errors.push(error.message));
    page.on('console', message => { if (message.type() === 'error' && !/Failed to load resource/.test(message.text())) errors.push(message.text()); });
    await page.setViewport({ width, height: 800 });
    await gotoPage(page, `${origin}/fixture.html`);
    await page.evaluate(async () => {
      document.querySelector('#app-view').hidden = false;
      const app = document.querySelector('#app-view'), panel = document.querySelector('#agents-panel');
      const mod = await import('/js/swipe-panels.js');
      window.__swipe = mod;
      mod.installSwipePanels({
        phone: () => matchMedia('(max-width: 700px)').matches,
        roomsOpen: () => app.classList.contains('rooms-open'), agentsOpen: () => panel.classList.contains('mobile-open'),
        setRoomsOpen: open => app.classList.toggle('rooms-open', open), setAgentsOpen: open => panel.classList.toggle('mobile-open', open),
      });
      const strip = document.createElement('div'); // a sideways-scrolling element inside the chat
      strip.id = 'strip'; strip.style.cssText = 'position:fixed;top:0;left:0;z-index:9;overflow-x:auto;width:200px;height:40px'; strip.innerHTML = '<div style="width:900px;height:20px">wide</div>';
      document.body.append(strip);
    });
    return page;
  };
  // One finger from (x0, y0) to (x1, y1) on the element the selector names.
  const swipe = (page, from, to, selector = '#messages') => page.evaluate((from, to, selector) => {
    const target = document.querySelector(selector);
    const touch = (x, y) => new Touch({ identifier: 1, target, clientX: x, clientY: y });
    const fire = (type, x, y, live) => target.dispatchEvent(new TouchEvent(type, { bubbles: true, cancelable: true, touches: live ? [touch(x, y)] : [], changedTouches: [touch(x, y)] }));
    fire('touchstart', from[0], from[1], true); fire('touchmove', (from[0] + to[0]) / 2, (from[1] + to[1]) / 2, true); fire('touchend', to[0], to[1], false);
  }, from, to, selector);
  const state = page => page.evaluate(() => [document.querySelector('#app-view').classList.contains('rooms-open'), document.querySelector('#agents-panel').classList.contains('mobile-open')]);

  // Left to right opens the rooms panel and right to left closes it; right to left opens the agents panel and left to right closes it.
  {
    const page = await mount();
    assert.deepEqual(await state(page), [false, false]);
    await swipe(page, [100, 300], [220, 310]);
    assert.deepEqual(await state(page), [true, false], 'left to right opens the rooms panel');
    await swipe(page, [300, 300], [150, 305]);
    assert.deepEqual(await state(page), [false, false], 'right to left closes it');
    await swipe(page, [300, 300], [150, 305]);
    assert.deepEqual(await state(page), [false, true], 'right to left opens the agents panel');
    await swipe(page, [100, 300], [240, 300]);
    assert.deepEqual(await state(page), [false, false], 'left to right closes it');
    await page.close();
  }

  // What is not a swipe.
  {
    const page = await mount();
    const none = async (why, action) => { await action(); assert.deepEqual(await state(page), [false, false], why); };
    await none('a swipe from the left edge is the browser\'s Back', () => swipe(page, [10, 300], [200, 300]));
    await none('a swipe just inside the edge zone from 23px is still ignored', () => swipe(page, [23, 300], [200, 300]));
    await none('a vertical scroll is not a swipe', () => swipe(page, [200, 200], [260, 500]));
    await none('a diagonal drag (dx under twice dy) is not a swipe', () => swipe(page, [100, 300], [190, 240]));
    await none('a drag under 60px is not a swipe', () => swipe(page, [100, 300], [150, 300]));
    await none('a sideways-scrolling element keeps its touch', () => swipe(page, [100, 300], [250, 300], '#strip'));
    await page.evaluate(() => { document.querySelector('#spawn-dialog').showModal(); });
    await none('no swipe while a dialog is open', () => swipe(page, [100, 300], [250, 300]));
    await page.evaluate(() => { document.querySelector('#spawn-dialog').close(); const box = document.createElement('textarea'); box.id = 'box'; document.body.append(box); box.focus(); });
    await none('no swipe while the composer is focused', () => swipe(page, [100, 300], [250, 300]));
    await page.evaluate(() => { document.querySelector('#box').blur(); window.__swipe.setTouchGestureBusy(true); });
    await none('no swipe while a long press holds the touch', () => swipe(page, [100, 300], [250, 300]));
    await page.evaluate(() => window.__swipe.setTouchGestureBusy(false));
    await swipe(page, [100, 300], [250, 300]);
    assert.deepEqual(await state(page), [true, false], 'the same swipe works once the long press is over');
    await page.close();
  }

  // A swipe 24px or more from the edge counts; a wide window does not change.
  {
    const page = await mount();
    await swipe(page, [24, 300], [150, 300]);
    assert.deepEqual(await state(page), [true, false], 'a swipe from 24px counts');
    await page.close();
    const wide = await mount(1000);
    await swipe(wide, [100, 300], [250, 300]);
    await swipe(wide, [300, 300], [150, 300]);
    assert.deepEqual(await state(wide), [false, false], 'a wide window is unchanged');
    await wide.close();
  }

  await browser.close();
  assert.deepEqual(errors, []);
}
main().then(() => { server.close(); console.log('ok: swipe panels page'); }, error => { console.error(error); server.close(); process.exit(1); });
