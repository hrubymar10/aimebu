// Swipe gestures on a phone in Chromium: a horizontal swipe that starts within 20px of the left edge and moves right opens the rooms panel, one that
// starts within 20px of the right edge and moves left opens the agents panel (the safe-area insets move the zones inward), and the opposite swipe
// closes an open panel from anywhere. A swipe from the middle of the chat, a vertical scroll, a short or diagonal drag, a swipe over a dialog, a
// focused field, a sideways-scrolling element or a busy long press, and any swipe on a wide window, do nothing. web/ is served as is with synthetic
// touch events; no Go server. Part of `make test-ui`.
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

  // A swipe from the left edge opens the rooms panel; from the right edge it opens the agents panel; the opposite swipe closes either one from anywhere.
  {
    const page = await mount();
    assert.deepEqual(await state(page), [false, false]);
    await swipe(page, [100, 300], [250, 300]);
    assert.deepEqual(await state(page), [false, false], 'a swipe from the middle of the chat does not open the rooms panel');
    await swipe(page, [300, 300], [150, 300]);
    assert.deepEqual(await state(page), [false, false], 'a swipe from the middle of the chat does not open the agents panel');
    await swipe(page, [10, 300], [220, 310]);
    assert.deepEqual(await state(page), [true, false], 'a swipe from the left edge to the right opens the rooms panel');
    await swipe(page, [300, 300], [150, 305]);
    assert.deepEqual(await state(page), [false, false], 'a swipe from the middle to the left closes it');
    await swipe(page, [380, 300], [240, 300]);
    assert.deepEqual(await state(page), [false, true], 'a swipe from the right edge to the left opens the agents panel');
    await swipe(page, [100, 300], [240, 300]);
    assert.deepEqual(await state(page), [false, false], 'a swipe from the middle to the right closes it');
    await page.close();
  }

  // The zone edges: 20px counts, 21px does not (a 390px window with no inset).
  {
    const page = await mount();
    await swipe(page, [20, 300], [150, 300]);
    assert.deepEqual(await state(page), [true, false], 'a swipe starting 20px from the left edge counts');
    await page.close();
    const right = await mount();
    await swipe(right, [370, 300], [220, 300]);
    assert.deepEqual(await state(right), [false, true], 'a swipe starting 20px from the right edge counts');
    await right.close();
  }

  // What does not open a panel.
  {
    const page = await mount();
    const none = async (why, action) => { await action(); assert.deepEqual(await state(page), [false, false], why); };
    await none('a swipe from the middle of the chat does not open the rooms panel', () => swipe(page, [100, 300], [250, 300]));
    await none('a swipe from the middle of the chat does not open the agents panel', () => swipe(page, [300, 300], [150, 300]));
    await none('a swipe starting 21px from the left edge does not open', () => swipe(page, [21, 300], [200, 300]));
    await none('a swipe starting 369px into a 390px window does not open agents', () => swipe(page, [369, 300], [200, 300]));
    await none('a mostly vertical swipe from the left edge does not open', () => swipe(page, [10, 100], [70, 260]));
    await none('a vertical scroll in the middle is not a swipe', () => swipe(page, [200, 200], [260, 500]));
    await none('a diagonal drag from the edge (dx under twice dy) does not open', () => swipe(page, [10, 300], [90, 240]));
    await none('a drag under 60px from the edge does not open', () => swipe(page, [10, 300], [50, 300]));
    await none('a drag under 60px from the right edge does not open', () => swipe(page, [385, 300], [335, 300]));
    await none('a sideways-scrolling element keeps its touch', () => swipe(page, [10, 300], [250, 300], '#strip'));
    await page.evaluate(() => { document.querySelector('#spawn-dialog').showModal(); });
    await none('no swipe while a dialog is open', () => swipe(page, [10, 300], [250, 300]));
    await page.evaluate(() => { document.querySelector('#spawn-dialog').close(); const box = document.createElement('textarea'); box.id = 'box'; document.body.append(box); box.focus(); });
    await none('no swipe while the composer is focused', () => swipe(page, [10, 300], [250, 300]));
    await page.evaluate(() => { document.querySelector('#box').blur(); window.__swipe.setTouchGestureBusy(true); });
    await none('no swipe while a long press holds the touch', () => swipe(page, [10, 300], [250, 300]));
    await page.evaluate(() => window.__swipe.setTouchGestureBusy(false));
    await swipe(page, [10, 300], [250, 300]);
    assert.deepEqual(await state(page), [true, false], 'the same edge swipe works once the long press is over');
    await page.close();
  }

  // The closing swipe works from anywhere on the open panel, including the middle of the screen.
  {
    const page = await mount();
    await swipe(page, [10, 300], [220, 310]);
    assert.deepEqual(await state(page), [true, false], 'rooms open');
    await swipe(page, [200, 500], [60, 505]);
    assert.deepEqual(await state(page), [false, false], 'a swipe to the left closes the rooms panel from the middle of the screen');
    await page.close();
  }

  // The safe-area insets move the zones inward: the rooms zone is 20px + the left inset, the agents zone 20px + the right inset. The property
  // resolves to 0px with no inset, and a test sets it to emulate a notch.
  {
    const page = await mount();
    assert.equal(await page.evaluate(() => getComputedStyle(document.documentElement).getPropertyValue('--swipe-inset-left').trim()), '0px', 'the left inset resolves to 0px without a notch');
    await page.evaluate(() => { document.documentElement.style.setProperty('--swipe-inset-left', '44px'); document.documentElement.style.setProperty('--swipe-inset-right', '34px'); });
    await swipe(page, [70, 300], [200, 300]);
    assert.deepEqual(await state(page), [false, false], 'a start 70px in is outside the rooms zone of a 44px left inset');
    await swipe(page, [60, 300], [200, 300]);
    assert.deepEqual(await state(page), [true, false], 'a start 60px in is inside the rooms zone of a 44px left inset');
    await swipe(page, [200, 300], [100, 300]);
    assert.deepEqual(await state(page), [false, false], 'a right-to-left swipe closes the rooms panel');
    await swipe(page, [330, 300], [200, 300]);
    assert.deepEqual(await state(page), [false, false], 'a start 60px from the right edge is outside the agents zone of a 34px right inset');
    await swipe(page, [340, 300], [200, 300]);
    assert.deepEqual(await state(page), [false, true], 'a start 50px from the right edge is inside the agents zone of a 34px right inset');
    await page.close();
  }

  // Any swipe on a wide window does nothing, from either edge.
  {
    const wide = await mount(1000);
    await swipe(wide, [10, 300], [250, 300]);
    await swipe(wide, [990, 300], [150, 300]);
    assert.deepEqual(await state(wide), [false, false], 'a wide window is unchanged');
    await wide.close();
  }

  await browser.close();
  assert.deepEqual(errors, []);
}
main().then(() => { server.close(); console.log('ok: swipe panels page'); }, error => { console.error(error); server.close(); process.exit(1); });
