// Winter mode's account choice and motion behavior in Chromium.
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
const fixture = `<!doctype html><html><head><link rel="stylesheet" href="/css/layers.css"><link rel="stylesheet" href="/css/winter-mode.css">${importMap}</head><body><section id="settings-general"></section><span id="winter-mode-host" style="display:contents"></span></body></html>`;
const server = http.createServer((req, res) => {
  const file = path.join(root, new URL(req.url, 'http://x').pathname);
  if (req.url === '/fixture.html') { res.writeHead(200, { 'Content-Type': 'text/html' }); res.end(fixture); return; }
  if (!file.startsWith(root) || !fs.existsSync(file) || fs.statSync(file).isDirectory()) { res.writeHead(404); res.end(); return; }
  res.writeHead(200, { 'Content-Type': file.endsWith('.css') ? 'text/css' : 'text/javascript' }); res.end(fs.readFileSync(file));
});
async function main() {
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  const browser = await puppeteer.launch({ executablePath: chromiumPath(), headless: true, args: ['--no-sandbox', '--disable-setuid-sandbox', '--disable-dev-shm-usage'] });
  const page = await browser.newPage();
  const errors = [];
  page.on('pageerror', error => errors.push(error.message));
  const start = async () => {
    await gotoPage(page, `http://127.0.0.1:${server.address().port}/fixture.html`);
    await rootedEvaluate(page, async () => {
      window.__puts = [];
      window.fetch = async (input, options = {}) => {
        if (String(input) === '/api/me/preferences' && options.method === 'PUT') window.__puts.push(JSON.parse(options.body));
        return new Response(JSON.stringify({ preferences: {} }), { status: 200, headers: { 'Content-Type': 'application/json' } });
      };
      (await import('/js/api.js')).setSession({ csrf_token: 'token', id: 'u1' });
      await (await import('/js/preferences.js')).loadPreferences('u1', { send: async () => ({ preferences: {} }) });
      window.__general = new (await import('/js/pages/general/page.js')).GeneralSettings();
      window.__general.setUser('u1');
    });
    await page.waitForSelector('#winter-mode');
  };
  try {
    await start();
    assert.equal(await page.$('.winter-overlay'), null, 'off by default');
    assert.equal(await page.$eval('#winter-mode', el => el.checked), false);
    assert.match(await page.$eval('#winter-mode-desc', el => el.textContent), /reduced/);
    await page.click('#winter-mode');
    await page.waitForSelector('.winter-overlay');
    assert.deepEqual(await page.evaluate(() => [document.querySelectorAll('.winter-flake svg').length, getComputedStyle(document.querySelector('.winter-overlay')).pointerEvents]), [12, 'none']);
    assert.equal(await page.evaluate(() => localStorage.getItem('aimebu2.ui.winter_mode.u1')), '1');
    assert.deepEqual(await page.evaluate(() => window.__puts), [{ preferences: { winter_mode: '1' } }]);
    await page.reload();
    await start();
    assert.equal(await page.$eval('#winter-mode', el => el.checked), true, 'choice survives reload');
    assert.ok(await page.$('.winter-overlay'));
    await page.emulateMediaFeatures([{ name: 'prefers-reduced-motion', value: 'reduce' }]);
    await page.waitForFunction(() => !document.querySelector('.winter-overlay'));
    assert.equal(await page.$('.winter-flake'), null, 'reduced motion creates no animation');
    await page.emulateMediaFeatures([{ name: 'prefers-reduced-motion', value: 'no-preference' }]);
    await page.waitForSelector('.winter-overlay');
    await page.click('#winter-mode');
    await page.waitForFunction(() => !document.querySelector('.winter-overlay'));
    assert.equal(await page.evaluate(() => localStorage.getItem('aimebu2.ui.winter_mode.u1')), '0');
    assert.deepEqual(errors, []);
    console.log('winter page: ok');
  } finally { await browser.close(); await new Promise(resolve => server.close(resolve)); }
}
main().catch(error => { console.error(error); process.exitCode = 1; server.close(); });
