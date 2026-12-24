// Settings -> Personal -> Account in Chromium, with every request held until the test answers it, so the order of answers is chosen.
// web/ is served as is with its import map; no Go server (the API's own behaviour is tested in internal/server/me_sessions_test.go).
// Part of `make test-ui`.
'use strict';
const { gotoPage, rootedEvaluate } = require('./page-goto.cjs');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const http = require('node:http');
const os = require('node:os');
const path = require('node:path');
const { chromiumPath } = require('./chromium-path.cjs');
let puppeteer;
try { puppeteer = require('puppeteer-core'); } catch { puppeteer = require('/usr/local/lib/node_modules/puppeteer-core'); }

const root = path.join(__dirname, '..', 'web');
const importMap = /<script type="importmap">.*?<\/script>/s.exec(fs.readFileSync(path.join(root, 'index.html'), 'utf8'))[0];
const fixture = `<!doctype html><html><head><meta charset="utf-8"><link rel="stylesheet" href="/v1.css"><link rel="stylesheet" href="/style.css"><link rel="stylesheet" href="/theme-v1.css"><link rel="stylesheet" href="/v2-only.css">${importMap}</head>
<body><dialog id="settings-dialog" open><div class="settings-body"></div></dialog></body></html>`;
const types = { '.js': 'text/javascript', '.mjs': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml', '.png': 'image/png' };
const server = http.createServer((req, res) => {
  const url = new URL(req.url, 'http://x');
  if (url.pathname === '/fixture.html') { res.writeHead(200, { 'Content-Type': 'text/html' }); res.end(fixture); return; }
  const file = path.join(root, url.pathname);
  if (!file.startsWith(root) || !fs.existsSync(file) || fs.statSync(file).isDirectory()) { res.writeHead(404); res.end(); return; }
  res.writeHead(200, { 'Content-Type': types[path.extname(file)] || 'application/octet-stream' }); res.end(fs.readFileSync(file));
});


const mac = { id: 'ses_2', created_at: '2026-11-27T10:00:00.000000000Z', last_seen_at: '2026-11-28T09:00:00.000000000Z', device: 'Chrome on macOS', ip: '203.0.113.7', current: false };
const here = { id: 'ses_1', created_at: '2026-11-28T08:00:00.000000000Z', last_seen_at: '2026-11-28T09:30:00.000000000Z', device: 'Firefox on Windows', ip: '198.51.100.2', current: true };
const LIST = 'GET /api/me/sessions';

function installFetch(auto) {
  window.__requests = []; window.__auto = auto;
  window.fetch = (input, options = {}) => new Promise(resolve => {
    const request = { path: String(input), method: options.method || 'GET', body: options.body ? JSON.parse(options.body) : null, answered: false };
    request.answer = (status, body) => { request.answered = true; resolve(new Response(status === 204 ? null : JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })); };
    window.__requests.push(request);
    const rule = window.__auto[`${request.method} ${request.path}`];
    if (rule) request.answer(200, rule);
  });
  window.__answer = (index, status, body) => window.__requests[index].answer(status, body);
}

async function main() {
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  const origin = `http://127.0.0.1:${server.address().port}`;
  const browser = await puppeteer.launch({ executablePath: chromiumPath(), headless: true, args: ['--no-sandbox', '--disable-setuid-sandbox', '--disable-dev-shm-usage'] });
  const errors = [];
  const mount = async ({ auto = { [LIST]: { sessions: [here, mac] } } } = {}) => {
    const page = await browser.newPage();
    page.on('pageerror', error => errors.push(error.message));
    page.on('console', message => { if (message.type() === 'error' && !/status of (4|5)\d\d/.test(message.text())) errors.push(message.text()); });
    await gotoPage(page, `${origin}/fixture.html`);
    await page.evaluate(installFetch, auto);
    await rootedEvaluate(page, async () => {
      (await import('/js/api.js')).setSession({ csrf_token: 'token', id: 'usr_1' });
      const { AccountSettings } = await import('/js/pages/account/page.js');
      window.__page = new AccountSettings(document.querySelector('#settings-dialog'));
      window.__page.section.hidden = false; window.__page.section.classList.add('active');
      window.__page.open();
    });
    return page;
  };
  const pending = async (page, method, requestPath) => {
    await page.waitForFunction((method, requestPath) => window.__requests.some(request => !request.answered && request.method === method && request.path.startsWith(requestPath)), {}, method, requestPath);
    return page.evaluate((method, requestPath) => window.__requests.findIndex(request => !request.answered && request.method === method && request.path.startsWith(requestPath)), method, requestPath);
  };
  const answer = (page, index, status, body) => page.evaluate((index, status, body) => window.__answer(index, status, body), index, status, body);
  const type = async (page, id, text) => { await page.click(id); await page.keyboard.type(text); };
  const fill = async (page, current, next, confirm) => { await type(page, '#account-current-password', current); await type(page, '#account-new-password', next); await type(page, '#account-confirm-password', confirm); };
  const text = (page, selector) => page.$eval(selector, node => node.textContent);
  try {
    // The sessions are listed with this device first and marked, and it has no sign-out button of its own.
    {
      const page = await mount({ auto: { [LIST]: { sessions: [mac, here] } } });
      await page.waitForSelector('.account-session');
      assert.deepEqual(await page.$$eval('.account-session', rows => rows.map(row => [row.dataset.sessionId, row.querySelector('.account-session-device').textContent.trim(), !!row.querySelector('button')])),
        [['ses_1', 'Firefox on Windows This device', false], ['ses_2', 'Chrome on macOS', true]]);
      assert.ok((await text(page, '.account-session[data-session-id="ses_2"] .settings-desc')).includes('203.0.113.7'), 'the address is shown');
      assert.deepEqual(await page.evaluate(() => [...document.querySelectorAll('#settings-account input[type=password]')].map(input => [input.id, document.querySelector(`label[for=${input.id}]`)?.textContent, input.getAttribute('aria-describedby') === `${input.id}-desc`, input.autocomplete])),
        [['account-current-password', 'Current password', true, 'current-password'], ['account-new-password', 'New password', true, 'new-password'], ['account-confirm-password', 'Confirm new password', true, 'new-password']]);
      assert.deepEqual(await page.$eval('#account-revoke-others', button => [document.querySelector('label[for="account-revoke-others"]')?.textContent, button.getAttribute('aria-describedby'), document.querySelector(`#${button.getAttribute('aria-describedby')}`)?.textContent.length > 0]),
        ['Where you are signed in', 'account-sessions-desc', true], 'the sign-out row labels and describes its control');
      assert.deepEqual(await page.$eval('#account-password-form', form => [form.classList.contains('settings-group'), form.getAttribute('role'), form.getAttribute('aria-label'), [...form.querySelectorAll('.settings-row')].every(row => row.parentElement === form)]),
        [true, 'group', 'Password', true], 'password rows are direct children of their labelled settings group');
      // The confirm input is a row of its own (it used to share one with the button, narrower and shifted), and the submit has a row after it.
      assert.deepEqual(await page.evaluate(() => {
        const form = document.querySelector('#account-password-form'), rows = [...form.querySelectorAll('.settings-row')];
        const confirm = rows.findIndex(row => row.querySelector('#account-confirm-password')), save = rows.findIndex(row => row.querySelector('#account-password-save'));
        return [!!document.querySelector('#account-password-form .settings-inline-control'), confirm, save, save === confirm + 1, rows[save].querySelector('.settings-control').firstElementChild.id];
      }), [false, 2, 3, true, 'account-password-save'], 'the confirm input has its own row and the button the next one');
      await page.close();
    }
    // The form is checked before anything is sent; a wrong current password (403) says so and keeps what was typed.
    {
      const page = await mount();
      await page.waitForSelector('.account-session');
      await fill(page, 'current one', 'short', 'short');
      await page.click('#account-password-save');
      assert.equal(await text(page, '#account-password-error'), 'The new password must have at least 12 characters.');
      assert.equal(await page.evaluate(() => window.__requests.filter(request => request.method === 'POST').length), 0, 'nothing sent');
      await page.$eval('#account-new-password', el => { el.value = ''; el.dispatchEvent(new Event('input', { bubbles: true })); });
      await page.$eval('#account-confirm-password', el => { el.value = ''; el.dispatchEvent(new Event('input', { bubbles: true })); });
      await type(page, '#account-new-password', 'a long enough one');
      await type(page, '#account-confirm-password', 'a long enough one');
      await page.click('#account-password-save');
      const post = await pending(page, 'POST', '/api/me/password');
      assert.deepEqual(await page.evaluate(index => window.__requests[index].body, post), { current_password: 'current one', new_password: 'a long enough one' });
      assert.equal(await page.$eval('#account-password-save', el => el.disabled), true, 'one change at a time');
      await answer(page, post, 403, { error: 'invalid_credentials', message: 'the current password is wrong' });
      await page.waitForFunction(() => document.querySelector('#account-password-error').textContent === 'the current password is wrong');
      assert.equal(await page.$eval('#account-current-password', el => el.value), 'current one', 'what was typed is kept');
      await page.click('#account-password-save');
      const stale = await pending(page, 'POST', '/api/me/password');
      await answer(page, stale, 409, { error: 'stale_credential', message: 'the password was changed elsewhere' });
      await page.waitForFunction(() => document.querySelector('#account-password-error').textContent === 'Your password was changed elsewhere; sign in again.');
      await page.close();
    }
    // A change that works clears the form, says how many sessions were signed out and reads the list again.
    {
      const page = await mount();
      await page.waitForSelector('.account-session');
      await fill(page, 'current one', 'a long enough one', 'a long enough one');
      await page.click('#account-password-save');
      const post = await pending(page, 'POST', '/api/me/password');
      await answer(page, post, 200, { revoked_sessions: 1 });
      await page.waitForFunction(() => document.querySelector('#account-password-status').textContent.startsWith('Password changed.'));
      assert.equal(await text(page, '#account-password-status'), 'Password changed. 1 other session was signed out.');
      assert.deepEqual(await page.$$eval('#settings-account input[type=password]', inputs => inputs.map(input => input.value)), ['', '', '']);
      await page.waitForFunction(() => window.__requests.filter(request => request.method === 'GET' && request.path === '/api/me/sessions').length === 2);
      await page.close();
    }
    // Signing one session out calls its id, says so and reads the list; Sign out everywhere else is off with nothing else signed in.
    {
      const page = await mount();
      await page.waitForSelector('.account-session');
      await page.click('.account-session[data-session-id="ses_2"] button');
      const del = await pending(page, 'DELETE', '/api/me/sessions/ses_2');
      await answer(page, del, 204, null);
      await page.waitForFunction(() => document.querySelector('#account-sessions-status').textContent === 'Signed out that session.');
      await page.close();
      const lone = await mount({ auto: { [LIST]: { sessions: [here] } } });
      await lone.waitForSelector('.account-session');
      assert.equal(await lone.$eval('#account-revoke-others', el => el.disabled), true);
      await lone.close();
    }
    {
      const page = await mount();
      await page.waitForSelector('.account-session');
      await page.click('#account-revoke-others');
      const post = await pending(page, 'POST', '/api/me/sessions/revoke-others');
      await answer(page, post, 200, { revoked: 1 });
      await page.waitForFunction(() => document.querySelector('#account-sessions-status').textContent === 'Signed out 1 other session.');
      await page.close();
    }
    // A failed sign-out says why and leaves the list as drawn.
    {
      const page = await mount();
      await page.waitForSelector('.account-session');
      await page.click('.account-session[data-session-id="ses_2"] button');
      const del = await pending(page, 'DELETE', '/api/me/sessions/ses_2');
      await answer(page, del, 404, { error: 'not_found', message: 'no such session' });
      await page.waitForFunction(() => document.querySelector('#account-sessions-error').textContent === 'no such session');
      assert.equal(await page.$$eval('.account-session', rows => rows.length), 2);
      await page.close();
    }
    assert.deepEqual(errors, [], 'no page errors');
    console.log('account page tests passed');
  } finally {
    await browser.close();
    server.close();
  }
}

main().catch(error => { console.error(error); process.exit(1); });
