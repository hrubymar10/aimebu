// Swipe gestures on a phone in Chromium: a horizontal swipe that starts within 20px of the left edge and moves right opens the rooms panel, one that
// starts within 20px of the right edge and moves left opens the agents panel (the safe-area insets move the zones inward), and the opposite swipe
// closes an open panel from anywhere. A swipe from the middle of the chat, a vertical scroll, a short or diagonal drag, a swipe over a dialog, a
// focused field, a sideways-scrolling element or a busy long press does nothing. On a touch screen wider than a phone a middle swipe closes an open
// column and an edge swipe acts on its own side's column only (at 701-900px a coarse pointer keeps one side panel open at a time, so an edge swipe
// that opens a closed column closes the other one exactly like the header toggles); web/ is served as is with synthetic
// touch events; no Go server. Part of `make test-ui`.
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
  const mount = async (width = 390, { touch = false } = {}) => {
    // touch: a coarse-pointer touch screen (an iPad), so the wide-touch media queries apply the way they do on a tablet; headless Chromium
    // on Linux reports `(pointer: fine)` otherwise, which is the mouse desktop the gate excludes.
    const context = touch ? await browser.createBrowserContext() : null;
    const page = context ? await context.newPage() : await browser.newPage();
    if (touch) {
      await page.setViewport({ width, height: 800, isMobile: true, hasTouch: true });
      const session = await page.createCDPSession();
      await session.send('Emulation.setTouchEmulationEnabled', { enabled: true, maxTouchPoints: 5 });
    }
    page.on('pageerror', error => errors.push(error.message));
    page.on('console', message => { if (message.type() === 'error' && !/Failed to load resource/.test(message.text())) errors.push(message.text()); });
    if (!touch) await page.setViewport({ width, height: 800 }); // the touch viewport is already set above; resetting it here would fall back to the 800px default and un-phone the page
    await gotoPage(page, `${origin}/fixture.html`);
    await rootedEvaluate(page, async () => {
      document.querySelector('#app-view').hidden = false;
      const app = document.querySelector('#app-view'), panel = document.querySelector('#agents-panel');
      const mod = await import('/js/swipe-panels.js');
      // A module namespace object is not extensible, so the test's reinstall helper lives on a plain wrapper around it (the exports it spreads stay usable).
      window.__swipe = { ...mod, reinstall: opts => { delete document.__swipePanels; mod.installSwipePanels(opts); } };
      window.__installDefaults = () => mod.installSwipePanels({
        phone: () => matchMedia('(max-width: 700px)').matches,
        roomsOpen: () => app.classList.contains('rooms-open'), agentsOpen: () => panel.classList.contains('mobile-open'),
        setRoomsOpen: open => app.classList.toggle('rooms-open', open), setAgentsOpen: open => panel.classList.toggle('mobile-open', open),
      });
      window.__installDefaults();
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

  // The wide layout above 900px on a touch screen: the same edge swipes drive the desktop column toggles, and an edge swipe acts only on
  // its own side's column, so a person can open the second column with the first one still open and the columns stay open together (the
  // tablet widths at 701-900px follow the one-panel rule instead; they have their own block below). The phone path stays untouched: a
  // swipe on a phone still closes the opposite open drawer.
  {
    const wide = await mount(1000, { touch: true });
    await wide.evaluate(() => window.__swipe.reinstall({ phone: () => false, touchWide: () => true, roomsOpen: () => document.querySelector('#app-view').classList.contains('rooms-collapsed') === false, agentsOpen: () => document.querySelector('.chat').classList.contains('agents-collapsed') === false, setRoomsOpen: open => document.querySelector('#app-view').classList.toggle('rooms-collapsed', !open), setAgentsOpen: open => document.querySelector('.chat').classList.toggle('agents-collapsed', !open) }));
    const wideState = page => page.evaluate(() => [document.querySelector('#app-view').classList.contains('rooms-collapsed') === false, document.querySelector('.chat').classList.contains('agents-collapsed') === false]);
    await wide.evaluate(() => { document.querySelector('#app-view').classList.remove('rooms-collapsed'); document.querySelector('.chat').classList.add('agents-collapsed'); });
    assert.deepEqual(await wideState(wide), [true, false], 'wide fixture starts with rooms open and agents closed');
    await swipe(wide, [10, 300], [250, 300]);
    assert.deepEqual(await wideState(wide), [true, false], 'a left-edge swipe right with rooms already open does not close agents');
    await swipe(wide, [990, 300], [150, 300]);
    assert.deepEqual(await wideState(wide), [true, true], 'a right-edge swipe left opens agents while rooms stays open');
    await swipe(wide, [10, 300], [250, 300]);
    assert.deepEqual(await wideState(wide), [true, true], 'a left-edge swipe right never closes agents (both open, both stay)');
    await wide.evaluate(() => { document.querySelector('#app-view').classList.add('rooms-collapsed'); document.querySelector('.chat').classList.add('agents-collapsed'); });
    await swipe(wide, [10, 300], [250, 300]);
    assert.deepEqual(await wideState(wide), [true, false], 'a left-edge swipe right opens rooms from closed');
    await swipe(wide, [990, 300], [150, 300]);
    assert.deepEqual(await wideState(wide), [true, true], 'a right-edge swipe left opens agents while rooms is open');
    await wide.evaluate(() => { document.querySelector('#app-view').classList.add('rooms-collapsed'); document.querySelector('.chat').classList.remove('agents-collapsed'); });
    await swipe(wide, [990, 300], [150, 300]);
    assert.deepEqual(await wideState(wide), [false, true], 'a right-edge swipe left with agents already open leaves rooms closed');
    await swipe(wide, [10, 300], [250, 300]);
    assert.deepEqual(await wideState(wide), [true, true], 'a left-edge swipe right opens rooms while agents stays open');
    await wide.close();
  }

  // A swipe on a wide, non-touch window still does nothing: the gate takes touchWide only beside phone, so a mouse desktop is untouched.
  {
    const wide = await mount(1000);
    await wide.evaluate(() => window.__swipe.reinstall({ phone: () => false, touchWide: () => false, roomsOpen: () => false, agentsOpen: () => false, setRoomsOpen: () => {}, setAgentsOpen: () => {} }));
    await swipe(wide, [10, 300], [250, 300]);
    await swipe(wide, [990, 300], [150, 300]);
    assert.deepEqual(await state(wide), [false, false], 'a wide non-touch window is unchanged');
    await wide.close();
  }

  // The real wiring (web/js/swipe-wiring.js) drives the desktop column toggles on the wide layout and the phone drawers otherwise.
  {
    const wired = await mount(1000, { touch: true });
    await rootedEvaluate(wired, async () => {
      const appView = document.querySelector('#app-view'), chat = document.querySelector('.chat'), panel = document.querySelector('#agents-panel');
      const { swipePanelOpts } = await import('/js/swipe-wiring.js');
      const inbox = { hide: () => { window.__inboxHidden = (window.__inboxHidden || 0) + 1; } };
      const agents = { panel, setMobileOpen: open => panel.classList.toggle('mobile-open', open), setDesktopOpen: open => chat.classList.toggle('agents-collapsed', !open) };
      window.__wiredSetRoomsOpen = open => appView.classList.toggle('rooms-open', open);
      window.__wiredSetRoomsCollapsed = collapsed => appView.classList.toggle('rooms-collapsed', collapsed);
      window.__swipe.reinstall(swipePanelOpts({ appView, agents, inbox, setRoomsOpen: window.__wiredSetRoomsOpen, setRoomsCollapsed: window.__wiredSetRoomsCollapsed }));
    });
    const wiredState = page => page.evaluate(() => [!document.querySelector('#app-view').classList.contains('rooms-collapsed'), !document.querySelector('.chat').classList.contains('agents-collapsed')]);
    await wired.evaluate(() => { document.querySelector('#app-view').classList.remove('rooms-open'); document.querySelector('#app-view').classList.add('rooms-collapsed'); document.querySelector('.chat').classList.add('agents-collapsed'); });
    await swipe(wired, [10, 300], [250, 300]);
    assert.deepEqual(await wiredState(wired), [true, false], 'the real wiring opens the rooms column on a wide touch window');
    assert.equal(await wired.evaluate(() => window.__inboxHidden || 0), 1, 'a wide rooms swipe dismisses the Inbox view, as the rooms toggle does');
    await swipe(wired, [990, 300], [150, 300]);
    assert.deepEqual(await wiredState(wired), [true, true], 'the real wiring opens the agents column while rooms stays open');
    await wired.close();
    const phoneWired = await mount(390, { touch: true });
    await rootedEvaluate(phoneWired, async () => {
      const appView = document.querySelector('#app-view'), panel = document.querySelector('#agents-panel');
      const { swipePanelOpts } = await import('/js/swipe-wiring.js');
      const agents = { panel, setMobileOpen: open => panel.classList.toggle('mobile-open', open), setDesktopOpen: open => document.querySelector('.chat').classList.toggle('agents-collapsed', !open) };
      window.__swipe.reinstall(swipePanelOpts({ appView, agents, inbox: { hide: () => {} }, setRoomsOpen: open => appView.classList.toggle('rooms-open', open), setRoomsCollapsed: collapsed => appView.classList.toggle('rooms-collapsed', collapsed) }));
    });
    await swipe(phoneWired, [10, 300], [250, 300]);
    assert.deepEqual(await state(phoneWired), [true, false], 'the real wiring still opens the phone drawer');
    await swipe(phoneWired, [200, 300], [60, 300]);
    assert.deepEqual(await state(phoneWired), [false, false], 'the real wiring still closes the phone drawer from the middle');
    await phoneWired.close();
  }

  // The wide close-anywhere chain and the edge no-ops (the plan's required cases): a middle swipe keeps the phone's close-anywhere chain
  // (with both columns open it closes the one its direction names), an edge swipe on an already-open column is a no-op, and the phone
  // exclusions and thresholds still apply in wide mode.
  {
    const wide = await mount(1000, { touch: true });
    await wide.evaluate(() => window.__swipe.reinstall({ phone: () => false, touchWide: () => true, roomsOpen: () => document.querySelector('#app-view').classList.contains('rooms-collapsed') === false, agentsOpen: () => document.querySelector('.chat').classList.contains('agents-collapsed') === false, setRoomsOpen: open => document.querySelector('#app-view').classList.toggle('rooms-collapsed', !open), setAgentsOpen: open => document.querySelector('.chat').classList.toggle('agents-collapsed', !open) }));
    const wideState = page => page.evaluate(() => [document.querySelector('#app-view').classList.contains('rooms-collapsed') === false, document.querySelector('.chat').classList.contains('agents-collapsed') === false]);
    const bothOpen = () => wide.evaluate(() => { document.querySelector('#app-view').classList.remove('rooms-collapsed'); document.querySelector('.chat').classList.remove('agents-collapsed'); });
    // (a) with both columns open, a middle swipe right closes Members and a middle swipe left closes Rooms — the close-anywhere chain survives in wide.
    await bothOpen();
    await swipe(wide, [500, 300], [650, 300]);
    assert.deepEqual(await wideState(wide), [true, false], 'a wide middle swipe right closes Members with both columns open');
    await bothOpen();
    await swipe(wide, [500, 300], [350, 300]);
    assert.deepEqual(await wideState(wide), [false, true], 'a wide middle swipe left closes Rooms with both columns open');
    // (b) a wide middle swipe with one column open closes it, and with none open it does nothing.
    await bothOpen();
    await wide.evaluate(() => document.querySelector('.chat').classList.add('agents-collapsed'));
    await swipe(wide, [500, 300], [350, 300]);
    assert.deepEqual(await wideState(wide), [false, false], 'a wide middle swipe left closes the only open column (rooms)');
    await bothOpen();
    await wide.evaluate(() => document.querySelector('#app-view').classList.add('rooms-collapsed'));
    await swipe(wide, [500, 300], [650, 300]);
    assert.deepEqual(await wideState(wide), [false, false], 'a wide middle swipe right closes the only open column (members)');
    await bothOpen();
    await wide.evaluate(() => { document.querySelector('#app-view').classList.add('rooms-collapsed'); document.querySelector('.chat').classList.add('agents-collapsed'); });
    await swipe(wide, [500, 300], [650, 300]);
    await swipe(wide, [500, 300], [350, 300]);
    assert.deepEqual(await wideState(wide), [false, false], 'a wide middle swipe opens nothing when both columns are closed');
    // (c) an edge swipe on an already-open column is a no-op (the setter is not called at all).
    await wide.evaluate(() => {
      window.__roomsSet = 0; window.__agentsSet = 0;
      window.__swipe.reinstall({ phone: () => false, touchWide: () => true, roomsOpen: () => document.querySelector('#app-view').classList.contains('rooms-collapsed') === false, agentsOpen: () => document.querySelector('.chat').classList.contains('agents-collapsed') === false, setRoomsOpen: open => { window.__roomsSet++; document.querySelector('#app-view').classList.toggle('rooms-collapsed', !open); }, setAgentsOpen: open => { window.__agentsSet++; document.querySelector('.chat').classList.toggle('agents-collapsed', !open); } });
    });
    await bothOpen();
    await swipe(wide, [10, 300], [250, 300]);
    await swipe(wide, [990, 300], [150, 300]);
    assert.deepEqual(await wideState(wide), [true, true], 'edge swipes on already-open columns change nothing');
    assert.deepEqual(await wide.evaluate(() => [window.__roomsSet, window.__agentsSet]), [0, 0], 'an edge swipe on an already-open column calls neither setter');
    await wide.close();
  }

  // The real wiring above 900px: an edge swipe on an already-open Rooms column never touches the Inbox view (no inbox.hide call) and
  // nothing collapses, because the wide layout keeps the columns open together (the tablet widths are covered in their own block below).
  {
    const wired = await mount(1000, { touch: true });
    await rootedEvaluate(wired, async () => {
      const appView = document.querySelector('#app-view'), chat = document.querySelector('.chat'), panel = document.querySelector('#agents-panel');
      const { swipePanelOpts } = await import('/js/swipe-wiring.js');
      const inbox = { hide: () => { window.__inboxHidden = (window.__inboxHidden || 0) + 1; } };
      const agents = { panel, setMobileOpen: open => panel.classList.toggle('mobile-open', open), setDesktopOpen: open => chat.classList.toggle('agents-collapsed', !open) };
      window.__wiredSetRoomsOpen = open => appView.classList.toggle('rooms-open', open);
      window.__wiredSetRoomsCollapsed = collapsed => appView.classList.toggle('rooms-collapsed', collapsed);
      window.__swipe.reinstall(swipePanelOpts({ appView, agents, inbox, setRoomsOpen: window.__wiredSetRoomsOpen, setRoomsCollapsed: window.__wiredSetRoomsCollapsed }));
    });
    const wiredState = page => page.evaluate(() => [!document.querySelector('#app-view').classList.contains('rooms-collapsed'), !document.querySelector('.chat').classList.contains('agents-collapsed')]);
    await wired.evaluate(() => { document.querySelector('#app-view').classList.remove('rooms-open'); document.querySelector('#app-view').classList.remove('rooms-collapsed'); document.querySelector('.chat').classList.add('agents-collapsed'); window.__inboxHidden = 0; });
    assert.deepEqual(await wiredState(wired), [true, false], 'the wired fixture starts with rooms open and agents closed');
    await swipe(wired, [10, 300], [250, 300]);
    assert.deepEqual(await wiredState(wired), [true, false], 'a wired left-edge swipe on already-open rooms changes nothing');
    assert.equal(await wired.evaluate(() => window.__inboxHidden), 0, 'a wired rooms edge swipe on already-open rooms never dismisses the Inbox view');
    await wired.close();
  }

  // At 701-900px on a coarse pointer (TABLET, web/js/app.js) the desktop toggles keep one side panel open at a time: the wiring's
  // setRoomsOpen becomes setRoomsCollapsed (web/js/app.js), which dispatches `side-panel-open` detail rooms when it opens, and
  // agents.setDesktopOpen (web/js/pages/agents/page.js) dispatches detail agents; each listener closes the other column. The block
  // mirrors that handler chain exactly and asserts the mirrored source lines, so the mirror cannot drift silently, and drives it
  // through the real swipePanelOpts wiring. It is a characterization test: the parent already behaves this way (the first-round
  // engine change made an edge swipe act only on its own column; the one-panel rule comes from the toggles themselves).
  assert.match(fs.readFileSync(path.join(root, 'js', 'app.js'), 'utf8'), /const TABLET = matchMedia\('\(min-width: 701px\) and \(max-width: 900px\) and \(pointer: coarse\)'\)/, 'app.js still narrows TABLET to 701-900px coarse pointers');
  assert.match(fs.readFileSync(path.join(root, 'js', 'app.js'), 'utf8'), /if \(!collapsed && TABLET\.matches\) document\.dispatchEvent\(new CustomEvent\('side-panel-open', \{ detail: 'rooms' \}\)\)/, 'app.js setRoomsCollapsed still dispatches side-panel-open detail rooms on a tablet');
  assert.match(fs.readFileSync(path.join(root, 'js', 'app.js'), 'utf8'), /event\.detail === 'agents' && TABLET\.matches\) setRoomsCollapsed\(true, false\)/, 'app.js still collapses rooms on a tablet side-panel-open detail agents');
  assert.match(fs.readFileSync(path.join(root, 'js', 'pages', 'agents', 'page.js'), 'utf8'), /setDesktopOpen\(open, remember = !TABLET\.matches\)/, 'agents page setDesktopOpen still keeps its tablet remember default');
  assert.match(fs.readFileSync(path.join(root, 'js', 'pages', 'agents', 'page.js'), 'utf8'), /if \(open && TABLET\.matches\) document\.dispatchEvent\(new CustomEvent\('side-panel-open', \{ detail: 'agents' \}\)\)/, 'agents page setDesktopOpen still dispatches side-panel-open detail agents on a tablet');
  assert.match(fs.readFileSync(path.join(root, 'js', 'pages', 'agents', 'page.js'), 'utf8'), /event\.detail === 'rooms' && TABLET\.matches\) this\.setDesktopOpen\(false, false\)/, 'agents page still closes agents on a tablet side-panel-open detail rooms');
  assert.match(fs.readFileSync(path.join(root, 'js', 'app.js'), 'utf8'), /else \{ setRoomsCollapsed\(!appView\.classList\.contains\('rooms-collapsed'\)\); \} \}/, 'app.js rooms toggle still passes setRoomsCollapsed the negated rooms-collapsed state');
  assert.match(fs.readFileSync(path.join(root, 'js', 'pages', 'agents', 'page.js'), 'utf8'), /return this\.setDesktopOpen\(document\.querySelector\('\.chat'\)\.classList\.contains\('agents-collapsed'\)\);/, 'agents page toggle still passes setDesktopOpen the raw agents-collapsed state');
  {
    const tablet = await mount(800, { touch: true });
    await rootedEvaluate(tablet, async () => {
      const appView = document.querySelector('#app-view'), chat = document.querySelector('.chat'), panel = document.querySelector('#agents-panel');
      const { swipePanelOpts } = await import('/js/swipe-wiring.js');
      const inbox = { hide: () => { window.__inboxHidden = (window.__inboxHidden || 0) + 1; } };
      window.__tabletSet = 0;
      // The TABLET handler chain, mirrored from web/js/app.js (setRoomsCollapsed and its side-panel-open listener) and
      // web/js/pages/agents/page.js (setDesktopOpen and its listener); the source assertions above hold it to the real lines.
      const TABLET = matchMedia('(min-width: 701px) and (max-width: 900px) and (pointer: coarse)');
      const setRoomsCollapsed = (collapsed, remember = true) => {
        window.__tabletSet++;
        appView.classList.toggle('rooms-collapsed', collapsed);
        document.querySelector('#rooms-toggle').setAttribute('aria-expanded', String(!collapsed));
        if (remember) localStorage.setItem('aimebu_left_collapsed', String(collapsed));
        if (!collapsed && TABLET.matches) document.dispatchEvent(new CustomEvent('side-panel-open', { detail: 'rooms' }));
      };
      document.addEventListener('side-panel-open', event => { if (event.detail === 'agents' && TABLET.matches) setRoomsCollapsed(true, false); });
      const setDesktopOpen = (open, remember = !TABLET.matches) => {
        window.__tabletSet++;
        chat.classList.toggle('agents-collapsed', !open);
        document.querySelector('#agents-toggle').setAttribute('aria-expanded', String(open));
        if (remember) localStorage.setItem('aimebu_right_collapsed', String(!open));
        if (open && TABLET.matches) document.dispatchEvent(new CustomEvent('side-panel-open', { detail: 'agents' }));
      };
      document.addEventListener('side-panel-open', event => { if (event.detail === 'rooms' && TABLET.matches) setDesktopOpen(false, false); });
      const agents = { panel, setMobileOpen: open => panel.classList.toggle('mobile-open', open), setDesktopOpen };
      window.__swipe.reinstall(swipePanelOpts({ appView, agents, inbox, setRoomsOpen: open => { if (open) appView.classList.remove('rooms-open'); setRoomsCollapsed(!open); }, setRoomsCollapsed }));
      window.__tabletToggleRooms = () => { inbox.hide(); setRoomsCollapsed(!appView.classList.contains('rooms-collapsed')); };
      window.__tabletToggleAgents = () => setDesktopOpen(chat.classList.contains('agents-collapsed'));
    });
    const tabletState = page => page.evaluate(() => [!document.querySelector('#app-view').classList.contains('rooms-collapsed'), !document.querySelector('.chat').classList.contains('agents-collapsed')]);
    const tabletReset = async (rooms, agents) => tablet.evaluate(([r, a]) => { document.querySelector('#app-view').classList.toggle('rooms-collapsed', !r); document.querySelector('.chat').classList.toggle('agents-collapsed', !a); window.__tabletSet = 0; window.__inboxHidden = 0; }, [rooms, agents]);
    // (a) rooms open, agents closed: a right-edge swipe left opens Members and closes Rooms, exactly as the Members header toggle does.
    await tabletReset(true, false);
    await swipe(tablet, [790, 300], [600, 300]);
    assert.deepEqual(await tabletState(tablet), [false, true], 'a tablet right-edge swipe left opens Members and closes Rooms');
    await tabletReset(true, false);
    await tablet.evaluate(() => window.__tabletToggleAgents());
    assert.deepEqual(await tabletState(tablet), [false, true], 'the Members header toggle yields the same one-panel state as the swipe');
    // (b) rooms closed, agents open: a left-edge swipe right opens Rooms and closes Members, exactly as the Rooms header toggle does,
    // and it dismisses the Inbox view the way the toggle's setRoomsCollapsed(false) path does.
    await tabletReset(false, true);
    await swipe(tablet, [10, 300], [250, 300]);
    assert.deepEqual(await tabletState(tablet), [true, false], 'a tablet left-edge swipe right opens Rooms and closes Members');
    assert.equal(await tablet.evaluate(() => window.__inboxHidden), 1, 'a tablet swipe that opens Rooms dismisses the Inbox view once, as the toggle does');
    await tabletReset(false, true);
    await tablet.evaluate(() => window.__tabletToggleRooms());
    assert.deepEqual(await tabletState(tablet), [true, false], 'the Rooms header toggle yields the same one-panel state as the swipe');
    // (c) an edge swipe on an already-open column calls neither setter and changes nothing.
    await tabletReset(true, true);
    await swipe(tablet, [10, 300], [250, 300]);
    await swipe(tablet, [790, 300], [600, 300]);
    assert.deepEqual(await tabletState(tablet), [true, true], 'tablet edge swipes on already-open columns change nothing');
    assert.deepEqual(await tablet.evaluate(() => [window.__tabletSet, window.__inboxHidden]), [0, 0], 'a tablet edge swipe on an already-open column calls neither setter nor inbox.hide');
    await tablet.close();
  }

  // The 900px-boundary control for the tablet block above, in the same run: above 900px the same mirrored chain keeps both columns
  // open (TABLET does not match, nothing dispatches or collapses), so the tablet assertions are not vacuously true.
  {
    const wide = await mount(1000, { touch: true });
    await rootedEvaluate(wide, async () => {
      const appView = document.querySelector('#app-view'), chat = document.querySelector('.chat'), panel = document.querySelector('#agents-panel');
      const { swipePanelOpts } = await import('/js/swipe-wiring.js');
      const inbox = { hide: () => { window.__inboxHidden = (window.__inboxHidden || 0) + 1; } };
      const TABLET = matchMedia('(min-width: 701px) and (max-width: 900px) and (pointer: coarse)');
      const setRoomsCollapsed = (collapsed, remember = true) => { appView.classList.toggle('rooms-collapsed', collapsed); if (!collapsed && TABLET.matches) document.dispatchEvent(new CustomEvent('side-panel-open', { detail: 'rooms' })); };
      document.addEventListener('side-panel-open', event => { if (event.detail === 'agents' && TABLET.matches) setRoomsCollapsed(true, false); });
      const setDesktopOpen = (open, remember = !TABLET.matches) => { chat.classList.toggle('agents-collapsed', !open); if (open && TABLET.matches) document.dispatchEvent(new CustomEvent('side-panel-open', { detail: 'agents' })); };
      document.addEventListener('side-panel-open', event => { if (event.detail === 'rooms' && TABLET.matches) setDesktopOpen(false, false); });
      const agents = { panel, setMobileOpen: open => panel.classList.toggle('mobile-open', open), setDesktopOpen };
      window.__swipe.reinstall(swipePanelOpts({ appView, agents, inbox, setRoomsOpen: open => { if (open) appView.classList.remove('rooms-open'); setRoomsCollapsed(!open); }, setRoomsCollapsed }));
    });
    const wideState = page => page.evaluate(() => [!document.querySelector('#app-view').classList.contains('rooms-collapsed'), !document.querySelector('.chat').classList.contains('agents-collapsed')]);
    await wide.evaluate(() => { document.querySelector('#app-view').classList.add('rooms-collapsed'); document.querySelector('.chat').classList.remove('agents-collapsed'); });
    assert.deepEqual(await wideState(wide), [false, true], 'the 1000px control starts with rooms closed and agents open');
    await swipe(wide, [10, 300], [250, 300]);
    assert.deepEqual(await wideState(wide), [true, true], 'above 900px a left-edge swipe right opens Rooms and keeps Members open');
    await swipe(wide, [990, 300], [700, 300]);
    assert.deepEqual(await wideState(wide), [true, true], 'above 900px a right-edge swipe on already-open Members changes nothing');
    await wide.close();
  }

  // The phone exclusions and thresholds hold in wide mode too: a dialog, a focused field, a sideways scroller and a busy long press keep
  // their touches on a wide touch screen, and the 20px / 60px / ratio thresholds are re-asserted there.
  {
    const wide = await mount(1000, { touch: true });
    await wide.evaluate(() => {
      window.__swipe.reinstall({ phone: () => false, touchWide: () => true, roomsOpen: () => document.querySelector('#app-view').classList.contains('rooms-collapsed') === false, agentsOpen: () => document.querySelector('.chat').classList.contains('agents-collapsed') === false, setRoomsOpen: open => document.querySelector('#app-view').classList.toggle('rooms-collapsed', !open), setAgentsOpen: open => document.querySelector('.chat').classList.toggle('agents-collapsed', !open) });
      document.querySelector('#app-view').classList.add('rooms-collapsed'); document.querySelector('.chat').classList.add('agents-collapsed');
      const strip = document.createElement('div'); strip.id = 'wstrip'; strip.style.cssText = 'position:fixed;top:0;left:0;z-index:9;overflow-x:auto;width:200px;height:40px'; strip.innerHTML = '<div style="width:900px;height:20px">wide</div>';
      document.body.append(strip);
    });
    const wideState = page => page.evaluate(() => [document.querySelector('#app-view').classList.contains('rooms-collapsed') === false, document.querySelector('.chat').classList.contains('agents-collapsed') === false]);
    await wide.evaluate(() => { document.querySelector('#spawn-dialog').showModal(); });
    await swipe(wide, [10, 300], [250, 300]);
    assert.deepEqual(await wideState(wide), [false, false], 'no wide swipe while a dialog is open');
    await wide.evaluate(() => { document.querySelector('#spawn-dialog').close(); const box = document.createElement('textarea'); box.id = 'wbox'; document.body.append(box); box.focus(); });
    await swipe(wide, [10, 300], [250, 300]);
    assert.deepEqual(await wideState(wide), [false, false], 'no wide swipe while the composer is focused');
    await wide.evaluate(() => { document.querySelector('#wbox').blur(); window.__swipe.setTouchGestureBusy(true); });
    await swipe(wide, [10, 300], [250, 300]);
    assert.deepEqual(await wideState(wide), [false, false], 'no wide swipe while a long press holds the touch');
    await wide.evaluate(() => window.__swipe.setTouchGestureBusy(false));
    await swipe(wide, [10, 300], [250, 300], '#wstrip');
    assert.deepEqual(await wideState(wide), [false, false], 'a sideways-scrolling element keeps its wide touch');
    await swipe(wide, [21, 300], [250, 300]);
    assert.deepEqual(await wideState(wide), [false, false], 'a wide swipe starting 21px in does not open');
    await swipe(wide, [10, 300], [69, 300]);
    assert.deepEqual(await wideState(wide), [false, false], 'a wide drag under 60px does not open');
    await swipe(wide, [10, 300], [90, 240]);
    assert.deepEqual(await wideState(wide), [false, false], 'a wide diagonal drag (dx under twice dy) does not open');
    await wide.evaluate(() => { document.documentElement.style.setProperty('--swipe-inset-left', '44px'); document.documentElement.style.setProperty('--swipe-inset-right', '34px'); });
    await swipe(wide, [70, 300], [250, 300]);
    assert.deepEqual(await wideState(wide), [false, false], 'a wide start 70px in is outside the rooms zone of a 44px left inset');
    await swipe(wide, [60, 300], [250, 300]);
    assert.deepEqual(await wideState(wide), [true, false], 'a wide start 60px in is inside the rooms zone of a 44px left inset');
    await swipe(wide, [500, 300], [300, 300]);
    assert.deepEqual(await wideState(wide), [false, false], 'a wide middle swipe left closes the open rooms column');
    await swipe(wide, [945, 300], [700, 300]);
    assert.deepEqual(await wideState(wide), [false, false], 'a wide start 55px from the right edge is outside the agents zone of a 34px right inset');
    await swipe(wide, [946, 300], [700, 300]);
    assert.deepEqual(await wideState(wide), [false, true], 'a wide start at the agents zone edge of a 34px right inset opens agents');
    await wide.close();
  }

  // The app wires the real option object: app.js installs the engine through swipePanelOpts (the plan's source assertion).
  assert.match(fs.readFileSync(path.join(root, 'js', 'app.js'), 'utf8'), /installSwipePanels\(swipePanelOpts\(/, 'app.js still installs the swipe engine through swipePanelOpts');

  await browser.close();
  assert.deepEqual(errors, []);
}
main().then(() => { server.close(); console.log('ok: swipe panels page'); }, error => { console.error(error); server.close(); process.exit(1); });
