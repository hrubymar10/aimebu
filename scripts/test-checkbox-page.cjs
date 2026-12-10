// The shared checkbox style (the accent-coloured one of the Settings pages, web/css/components-app.css) draws a check mark inside a checked
// box: checked carries the two gradient strips, unchecked none, a disabled checked box the muted check, an indeterminate one a dash; the
// check colour (--on-accent) is computed from the page and must clear 3:1 over the accent fill in every theme. Runs the app stylesheet in
// Chromium; no server. Part of `make test-ui`.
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
const fixture = `<!doctype html><html><head><meta charset="utf-8"><link rel="stylesheet" href="/css/layers.css"><link rel="stylesheet" href="/css/reset.css"><link rel="stylesheet" href="/css/tokens.css"><link rel="stylesheet" href="/css/base.css"><link rel="stylesheet" href="/css/layout.css"><link rel="stylesheet" href="/css/components-v1.css"><link rel="stylesheet" href="/css/components-app.css"><link rel="stylesheet" href="/css/components-extra.css"><link rel="stylesheet" href="/css/themes.css"><link rel="stylesheet" href="/css/utilities.css"></head>
<body><div id="settings-dialog"><label><input id="on" type="checkbox" checked> On</label>
<label><input id="off" type="checkbox"> Off</label>
<label><input id="off-disabled" type="checkbox" disabled> Off, off</label>
<label><input id="on-disabled" type="checkbox" checked disabled> On, off</label>
<label><input id="mixed" type="checkbox"> Mixed</label></div></body></html>`;
const types = { '.css': 'text/css' };
const server = http.createServer((req, res) => {
  const url = new URL(req.url, 'http://x');
  if (url.pathname === '/fixture.html') { res.writeHead(200, { 'Content-Type': 'text/html' }); res.end(fixture); return; }
  const file = path.join(root, url.pathname);
  if (!file.startsWith(root) || !fs.existsSync(file) || fs.statSync(file).isDirectory()) { res.writeHead(404); res.end(); return; }
  res.writeHead(200, { 'Content-Type': types[path.extname(file)] || 'application/octet-stream' }); res.end(fs.readFileSync(file));
});

// getComputedStyle normalizes colours (a hex token comes back rgb), so the muted-check comparison reads both forms as their rgb channels.
const channels = colour => {
  const hex = /^#[0-9a-f]{6}$/i.exec(colour.trim());
  if (hex) return [1, 3, 5].map(at => parseInt(colour.slice(at, at + 2), 16));
  return colour.match(/\d+/g).slice(0, 3).map(Number);
};
const sameColour = (one, other) => { const [a, b] = [channels(one), channels(other)]; return a.length === 3 && b.length === 3 && a.every((value, at) => value === b[at]); };

const THEMES = ['', 'light', 'red-dark', 'red-light', 'blue-dark', 'blue-light', 'green-dark', 'green-light', 'high-contrast-dark', 'high-contrast-light'];

async function main() {
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  const browser = await puppeteer.launch({ executablePath: chromiumPath(), headless: true, args: ['--no-sandbox', '--disable-setuid-sandbox', '--disable-dev-shm-usage'] });
  const errors = [];
  try {
    const page = await browser.newPage();
    page.on('pageerror', error => errors.push(error.message));
    await page.setViewport({ width: 700, height: 500 });
    await gotoPage(page, `http://127.0.0.1:${server.address().port}/fixture.html`);
    await page.evaluate(() => { document.getElementById('mixed').indeterminate = true; });
    const read = () => page.evaluate(() => {
      const parse = colour => { const [r, g, b] = colour.match(/\d+/g).map(Number); const channel = value => { value /= 255; return value <= 0.03928 ? value/12.92 : Math.pow((value + 0.055)/1.055, 2.4); }; return 0.2126*channel(r) + 0.7152*channel(g) + 0.0722*channel(b); };
      const contrast = (one, other) => { const [hi, lo] = [parse(one), parse(other)].sort((a, b) => b - a); return (hi + 0.05)/(lo + 0.05); };
      const report = id => {
        const node = document.getElementById(id), style = getComputedStyle(node);
        const layers = style.backgroundImage === 'none' ? [] : style.backgroundImage.split('linear-gradient').slice(1);
        const colours = layers.map(layer => (layer.match(/rgba?\([^)]*\)/g) || []).filter(colour => !colour.startsWith('rgba(0, 0, 0, 0)')).at(-1));
        return { appearance: style.appearance, layers: layers.length, colours, fill: style.backgroundColor, muted: style.getPropertyValue('--text-muted').trim(),
          contrast: colours[0] ? contrast(colours[0], style.backgroundColor) : null };
      };
      return { on: report('on'), off: report('off'), onDisabled: report('on-disabled'), mixed: report('mixed') };
    });

    for (const theme of THEMES) {
      await page.evaluate(name => { document.documentElement.dataset.theme = name; }, theme);
      const state = await read();
      assert.equal(state.on.appearance, 'none', `${theme || 'default'}: the checkbox draws itself`);
      assert.equal(state.on.layers, 2, `${theme}: a checked box carries the two check strips`);
      assert.equal(state.on.contrast >= 3, true, `${theme}: the check clears 3:1 over the accent fill (${state.on.contrast && state.on.contrast.toFixed(2)})`);
      assert.equal(state.onDisabled.layers, 2, `${theme}: a disabled checked box keeps its check`);
      assert.equal(sameColour(state.onDisabled.colours[0], state.onDisabled.muted), true, `${theme}: a disabled checked box shows the muted check`);
      assert.equal(state.mixed.layers, 1, `${theme}: an indeterminate box shows one dash`);
      assert.equal(state.off.layers, 0, `${theme}: an unchecked box draws no check`);
    }
    assert.deepEqual(errors, [], 'no page errors');
    console.log('checkbox page tests passed');
  } finally { await browser.close(); server.close(); }
}
main().catch(error => { console.error(error); process.exitCode = 1; server.close(); });
