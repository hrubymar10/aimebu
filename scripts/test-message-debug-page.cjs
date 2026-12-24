// The message inspector's Preact body, navigation, copy and stale-load guard.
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
const fixture = `<!doctype html><html><head>${importMap}<link rel="stylesheet" href="/css/layers.css"><link rel="stylesheet" href="/css/components-app.css"></head><body><span id="message-debug-host" style="display:contents"></span></body></html>`;
const server = http.createServer((req, res) => {
  const file = path.join(root, new URL(req.url, 'http://x').pathname);
  if (req.url === '/fixture.html') { res.writeHead(200, { 'Content-Type': 'text/html' }); res.end(fixture); return; }
  if (!file.startsWith(root) || !fs.existsSync(file) || fs.statSync(file).isDirectory()) { res.writeHead(404); res.end(); return; }
  res.writeHead(200, { 'Content-Type': file.endsWith('.css') ? 'text/css' : 'text/javascript' }); res.end(fs.readFileSync(file));
});
async function main() {
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  const browser = await puppeteer.launch({ executablePath: chromiumPath(), headless: true, args: ['--no-sandbox', '--disable-setuid-sandbox', '--disable-dev-shm-usage'] });
  const page = await browser.newPage(), errors = [];
  page.on('pageerror', error => errors.push(error.message));
  try {
    await gotoPage(page, `http://127.0.0.1:${server.address().port}/fixture.html`);
    await rootedEvaluate(page, async () => {
      const messages = [{ id: 'm1', no: 1, body: 'first' }, { id: 'm2', no: 2, body: 'second' }];
      window.__pending = {};
      window.fetch = input => new Promise(resolve => { window.__pending[String(input).split('/').at(-2)] = resolve; });
      (await import('/js/api.js')).setSession({ csrf_token: 'token', id: 'u1' });
      const { MessageDebug } = await import('/js/message-debug.js');
      window.__debug = new MessageDebug(); window.__copies = [];
      window.__debug.setContext({ messages: () => messages, thread: message => window.__thread = message.id, copy: value => window.__copies.push(value) });
      window.__messages = messages;
      window.__answer = (id, body = {}) => window.__pending[id](new Response(JSON.stringify({ message: { id, no: id === 'm1' ? 1 : 2, author_kind: 'user', author_id: 'u1', body: '<img src=x onerror=alert(1)>' }, addressed_to: ['u1'], notes: [], events: [], addressing: { mentions: [{ token: 'ghost', outcome: 'missing', kind: 'agent', reason: '<img src=x onerror=alert(1)>' }] }, ...body }), { status: 200, headers: { 'Content-Type': 'application/json' } }));
      window.__debug.open(messages[0]);
    });
    assert.equal(await page.$eval('.message-debug-status', node => node.textContent), 'Loading…');
    await page.evaluate(() => window.__answer('m1'));
    await page.waitForSelector('.message-debug-mention');
    assert.deepEqual(await page.evaluate(() => [document.querySelector('#message-debug-title').textContent, document.querySelector('.message-debug-position').textContent, document.querySelectorAll('#message-debug-dialog img').length]), ['Message #1', '1 / 2', 0]);
    await page.click('button[aria-label="Next message"]');
    await page.evaluate(() => window.__answer('m2'));
    await page.waitForFunction(() => document.querySelector('#message-debug-title').textContent === 'Message #2' && !document.querySelector('.message-debug-status').textContent);
    await page.evaluate(() => document.querySelectorAll('.message-debug-action')[1].click());
    assert.deepEqual(await page.evaluate(() => window.__copies), ['second']);
    await page.click('#message-debug-close');
    assert.equal(await page.$eval('#message-debug-dialog', node => node.open), false);
    await page.evaluate(() => { window.__debug.open(window.__messages[0]); window.__debug.open(window.__messages[1]); window.__answer('m2'); window.__answer('m1', { addressed_to: ['stale'] }); });
    await page.waitForFunction(() => document.querySelector('#message-debug-title').textContent === 'Message #2');
    assert.equal(await page.$eval('.message-debug-body', node => node.textContent.includes('stale')), false, 'late record cannot replace the current one');
    await page.evaluate(() => { window.__debug.dialog.close(); window.__debug.dialog.remove(); window.__debug.open(window.__messages[0]); window.__answer('m1'); });
    await page.waitForFunction(() => document.querySelector('#message-debug-dialog')?.isConnected && document.querySelector('#message-debug-dialog').open && document.querySelector('#message-debug-title').textContent === 'Message #1');
    assert.deepEqual(errors, []);
    console.log('message debug page tests passed');
  } finally { await browser.close(); await new Promise(resolve => server.close(resolve)); }
}
main().catch(error => { console.error(error); process.exitCode = 1; server.close(); });
