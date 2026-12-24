// The inbox card flash's timing (web/js/pages/inbox/store.js `flash`): each flash sets a timer of its
// own and the previous one is left running, so a second flash within FLASH_MS ends at the FIRST
// timer's deadline — the behaviour the hand-patched code in app.js had (class off, reflow, class on,
// a timer that removed the class, never clearing the previous one). FLASH_MS is the shared duration
// (web/js/flash-ms.js, 3 s since the jump-highlight pin), not a fixed 1.5 s. Fixture page, real
// store, real timers; a page test, one of the commands scripts/ui-tests.list gives `make test-ui`.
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
// The same constant the store timers run (web/js/flash-ms.js): the module has no imports, so its
// export is read out of the source here and the test follows the shared duration, not a private 1.5 s.
const FLASH_MS = fs.readFileSync(path.join(root, 'js', 'flash-ms.js'), 'utf8').match(/FLASH_MS = (\d+)/)[1] * 1;

const importMap = /<script type="importmap">.*?<\/script>/s.exec(fs.readFileSync(path.join(root, 'index.html'), 'utf8'))[0];
const fixture = `<!doctype html><html><head><meta charset="utf-8">${importMap}</head><body></body></html>`;
const types = { '.js': 'text/javascript', '.mjs': 'text/javascript' };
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
  try {
    const page = await browser.newPage();
    const errors = [];
    page.on('pageerror', error => errors.push(error.message));
    await gotoPage(page, `${origin}/fixture.html`);
    await rootedEvaluate(page, async () => {
      const { InboxStore } = await import('/js/pages/inbox/store.js');
      window.__store = new InboxStore({ source: { list: async () => [], subscribe: () => () => {} }, projects: { get: () => null, values: () => [] }, rooms: { get: () => null, values: () => [] }, notifications: {}, onItems: () => {} });
    });
    const flashID = () => page.evaluate(() => window.__store.flashID.value);

    // Two flashes of the same card 1.0 s apart: the second restarts the animation (the frame without
    // the class) and must NOT push the clearing later — the first timer's deadline (t=FLASH_MS) wins.
    await page.evaluate(() => window.__store.flash('q1'));
    await new Promise(resolve => setTimeout(resolve, 1000));
    assert.equal(await flashID(), 'q1', 'the card is still flashing at t=1.0 s');
    await page.evaluate(() => window.__store.flash('q1'));
    // Still flashing just past the second flash's own would-be deadline if the first timer had been
    // replaced (t = 1.0 + FLASH_MS would clear it): at t = FLASH_MS + 50 the FIRST timer has fired.
    await new Promise(resolve => setTimeout(resolve, FLASH_MS - 1000 + 50)); // t = FLASH_MS + 50 ms
    assert.equal(await flashID(), '', `a second flash within FLASH_MS ends at the first timer's deadline (t=${FLASH_MS} ms), not FLASH_MS after the second: ${await flashID()}`);

    // A different card flashing while another is live replaces it, and the newer timer clears its own id.
    await page.evaluate(() => window.__store.flash('q2'));
    assert.equal(await flashID(), 'q2', 'a different card takes the flash over');
    await new Promise(resolve => setTimeout(resolve, FLASH_MS + 100));
    assert.equal(await flashID(), '', 'the flash ends at its own timer');

    assert.deepEqual(errors, [], 'no page errors');
    console.log('inbox flash timing tests passed');
  } finally {
    await browser?.close().catch(() => {});
    await new Promise(resolve => server.close(resolve));
  }
}
main().then(() => process.exit(0), error => { console.error(error); process.exit(1); });
