// Settings -> General in Chromium (appearance, chat switches, message expiry, settings backup): what a person's saved choices show, what
// choosing writes (the page, the browser's storage, the server) and the order of answers, which the test chooses by holding requests.
// web/ is served as is with its import map; no Go server. Part of `make test-ui`.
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
const fixture = `<!doctype html><html><head><meta charset="utf-8"><link rel="stylesheet" href="/css/layers.css"><link rel="stylesheet" href="/css/reset.css"><link rel="stylesheet" href="/css/tokens.css"><link rel="stylesheet" href="/css/base.css"><link rel="stylesheet" href="/css/layout.css"><link rel="stylesheet" href="/css/components-v1.css"><link rel="stylesheet" href="/css/components-app.css"><link rel="stylesheet" href="/css/components-extra.css"><link rel="stylesheet" href="/css/themes.css"><link rel="stylesheet" href="/css/utilities.css">${importMap}</head>
<body><button id="system-events-toggle" hidden>bell</button><dialog id="settings-dialog" open><section id="settings-general" class="settings-section active"></section></dialog></body></html>`;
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
  // `stored` is what the browser already holds for the person; the server answers every preference request.
  const mount = async (stored = {}, { auto = {}, rights = { owner: true, admin: true }, query = '' } = {}) => {
    const page = await browser.newPage();
    page.on('pageerror', error => errors.push(error.message));
    page.on('console', message => { if (message.type() === 'error') errors.push(message.text()); });
    await gotoPage(page, `${origin}/fixture.html${query}`);
    await rootedEvaluate(page, async (stored, auto, rights) => {
      localStorage.clear();
      for (const [key, value] of Object.entries(stored)) localStorage.setItem(key, value);
      window.__puts = []; window.__previews = 0;
      // A preference save is answered at once; any other request waits for __answer(index, status, body) unless an `auto` rule
      // answers it. A rule of 'network' rejects the way a real fetch does when the link is down (request() marks it isNetworkError).
      window.__requests = []; window.__auto = auto;
      window.fetch = (input, options = {}) => new Promise((resolve, reject) => {
        const request = { path: String(input), method: options.method || 'GET', body: options.body ? JSON.parse(options.body) : undefined, answered: false };
        request.answer = (status, body) => { request.answered = true; resolve(new Response(status === 204 ? null : JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })); };
        if (request.path === '/api/me/preferences' && request.method === 'PUT') { window.__puts.push(request.body); request.answer(200, { preferences: {} }); return; }
        window.__requests.push(request);
        const rule = window.__auto[`${request.method} ${request.path}`];
        if (rule === 'network') { request.answered = true; reject(new TypeError('Failed to fetch')); return; }
        if (rule) request.answer(200, rule);
      });
      window.__answer = (index, status, body) => window.__requests[index].answer(status, body);
      document.addEventListener('aimebu:sidebar-preview', () => { window.__previews++; });
      // The fixture's static bell stands in for the live one (SystemEvents renders its own hidden from the signal); the
      // chat-preferences event bridges to it here, in the fixture, where the static controls live.
      const { chatPreferenceState } = await import('/js/chat-preferences.js');
      document.addEventListener('chat-preferences-change', () => {
        document.querySelector('#system-events-toggle')?.toggleAttribute('hidden', !chatPreferenceState.value.showSystemEvents);
        if (!chatPreferenceState.value.showSystemEvents) document.querySelector('#system-events-popover')?.setAttribute('hidden', '');
      });
      (await import('/js/api.js')).setSession({ csrf_token: 'token', id: 'u1' });
      await (await import('/js/preferences.js')).loadPreferences('u1', { send: async () => ({ preferences: {} }) });
      const { GeneralSettings } = await import('/js/pages/general/page.js');
      window.__general = new GeneralSettings();
      window.__general.setRights(rights);
    }, stored, auto, rights);
    await page.waitForFunction(() => !!document.querySelector('#settings-appearance > h3'));
    return page;
  };
  const view = page => page.evaluate(() => ({ theme: document.querySelector('#theme-select').value, attribute: document.documentElement.dataset.theme ?? null, preview: document.querySelector('#sidebar-preview').checked,
    stored: [localStorage.getItem('aimebu2.ui.theme.u1'), localStorage.getItem('aimebu2.ui.sidebar_preview.u1')], puts: window.__puts, previews: window.__previews }));
  const settle = page => rootedEvaluate(page, () => new Promise(resolve => setTimeout(resolve, 60)));
  try {
    // The block is built at once, as settings rows named and described, with every theme on offer.
    {
      const page = await mount();
      assert.deepEqual(await page.evaluate(() => ({ heading: document.querySelector('#settings-appearance > h3').textContent, group: document.querySelector('#settings-appearance .settings-group').getAttribute('aria-label'),
        options: [...document.querySelectorAll('#theme-select option')].map(option => option.value).join('|'), label: document.querySelector('#theme-select').labels[0].textContent, desc: document.querySelector('#theme-select').getAttribute('aria-describedby'),
        previewLabel: document.querySelector('#sidebar-preview').labels[0].textContent, previewDesc: document.querySelector('#sidebar-preview').getAttribute('aria-describedby'), toggle: document.querySelector('#sidebar-preview').closest('.settings-row').classList.contains('settings-row-toggle') })),
        { heading: 'Appearance', group: 'Appearance', options: 'dark|light|red-dark|red-light|blue-dark|blue-light|green-dark|green-light|high-contrast-dark|high-contrast-light', label: 'Theme', desc: 'theme-select-desc', previewLabel: 'Show the last message under every room', previewDesc: 'sidebar-preview-desc', toggle: true });
      assert.deepEqual(await page.$eval('#long-code-lines', el => [el.value, [...el.options].map(option => [option.value, option.textContent]), el.labels[0].textContent, el.getAttribute('aria-describedby')]),
        ['scroll', [['scroll', 'Scroll sideways'], ['wrap', 'Wrap']], 'Long code lines', 'long-code-lines-desc']);
      assert.deepEqual(await view(page).then(({ theme, preview }) => ({ theme, preview })), { theme: 'dark', preview: false }, 'dark and off until someone is known');
      await page.close();
    }
    // Signing in shows what that person chose in this browser and applies the theme; a theme that is no longer offered falls back to dark.
    {
      const page = await mount({ 'aimebu2.ui.theme.u1': 'high-contrast-light', 'aimebu2.ui.sidebar_preview.u1': '1' });
      await page.evaluate(() => window.__general.setUser('u1'));
      await settle(page);
      assert.deepEqual(await view(page).then(({ theme, attribute, preview }) => ({ theme, attribute, preview })), { theme: 'high-contrast-light', attribute: 'high-contrast-light', preview: true });
      assert.equal(await page.evaluate(() => localStorage.getItem('aimebu2.ui.last-user')), 'u1');
      await page.close();
      const gone = await mount({ 'aimebu2.ui.theme.u1': 'retired' });
      await gone.evaluate(() => window.__general.setUser('u1'));
      await settle(gone);
      assert.deepEqual(await view(gone).then(({ theme, attribute, preview }) => ({ theme, attribute, preview })), { theme: 'dark', attribute: null, preview: false });
      await gone.close();
    }
    // Choosing a theme applies it, keeps it in the browser for this person and saves it to the account; dark is no attribute.
    {
      const page = await mount();
      await page.evaluate(() => window.__general.setUser('u1'));
      await page.select('#theme-select', 'green-light');
      await settle(page);
      assert.deepEqual(await view(page).then(({ theme, attribute, stored, puts }) => ({ theme, attribute, stored, puts })), { theme: 'green-light', attribute: 'green-light', stored: ['green-light', null], puts: [{ preferences: { theme: 'green-light' } }] });
      await page.select('#theme-select', 'dark');
      await settle(page);
      assert.deepEqual(await view(page).then(({ attribute, stored, puts }) => ({ attribute, stored, puts: puts.length })), { attribute: null, stored: ['dark', null], puts: 2 });
      await page.close();
    }
    // The room-preview switch is kept the same way and tells the room list once per change.
    {
      const page = await mount();
      await page.evaluate(() => window.__general.setUser('u1'));
      await page.select('#long-code-lines', 'wrap');
      await settle(page);
      assert.deepEqual(await page.evaluate(() => [document.documentElement.dataset.longCodeLines, localStorage.getItem('aimebu2.ui.long-code-lines.u1'), window.__puts]),
        ['wrap', 'wrap', [{ preferences: { long_code_lines: 'wrap' } }]]);
      const measure = () => page.evaluate(() => {
        const code = document.querySelector('.inbox-question-body .md-codeblock pre');
        return [code.scrollWidth, code.clientWidth, getComputedStyle(code.querySelector('code')).whiteSpace, !!code.closest('.md-codeblock').querySelector('.md-copy-btn')];
      });
      await rootedEvaluate(page, async () => {
        Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText: async text => { window.__copied = text; } } });
        const host = document.createElement('div'); host.className = 'inbox-question-body'; host.style.width = '180px';
        host.append((await import('/js/markdown.js')).renderMarkdown('```\n' + 'x'.repeat(160) + '\n```'));
        document.body.append(host);
      });
      const wrapped = await measure();
      assert.equal(wrapped[0], wrapped[1], 'wrap keeps code within the pre');
      assert.deepEqual(wrapped.slice(2), ['pre-wrap', true], 'copy button remains with wrapped code');
      await page.$eval('.inbox-question-body .md-copy-btn', button => button.click());
      await page.waitForFunction(() => window.__copied === 'x'.repeat(160));
      await page.select('#long-code-lines', 'scroll');
      await settle(page);
      assert.deepEqual(await page.evaluate(() => [document.documentElement.dataset.longCodeLines ?? null, localStorage.getItem('aimebu2.ui.long-code-lines.u1'), window.__puts.length]),
        [null, 'scroll', 2]);
      const scrolled = await measure();
      assert.ok(scrolled[0] > scrolled[1], 'scroll mode keeps a horizontal scroll range');
      assert.deepEqual(scrolled.slice(2), ['pre', true], 'copy button remains with scrollable code');
      await page.evaluate(() => { window.__copied = ''; document.querySelector('.inbox-question-body .md-copy-btn').click(); });
      await page.waitForFunction(() => window.__copied === 'x'.repeat(160));
      await page.close();
      const saved = await mount({ 'aimebu2.ui.long-code-lines.u1': 'wrap' });
      await saved.evaluate(() => window.__general.setUser('u1'));
      assert.deepEqual(await saved.evaluate(() => [document.querySelector('#long-code-lines').value, document.documentElement.dataset.longCodeLines]), ['wrap', 'wrap']);
      await saved.close();
    }
    // The room-preview switch is kept the same way and tells the room list once per change.
    {
      const page = await mount();
      await page.evaluate(() => window.__general.setUser('u1'));
      await page.$eval('#sidebar-preview', el => el.click());
      await settle(page);
      assert.deepEqual(await view(page).then(({ preview, stored, puts, previews }) => ({ preview, stored, puts, previews })), { preview: true, stored: [null, '1'], puts: [{ preferences: { sidebar_preview: '1' } }], previews: 1 });
      await page.$eval('#sidebar-preview', el => el.click());
      await settle(page);
      assert.deepEqual(await view(page).then(({ preview, stored, previews }) => ({ preview, stored, previews })), { preview: false, stored: [null, '0'], previews: 2 });
      await page.close();
    }
    // The room list has one layout: no selector, whatever a stale address or stored value says.
    {
      const page = await mount({ 'aimebu2.ui.sidebar_layout.u1': 'b' }, { query: '?sidebar=c' });
      await page.evaluate(() => window.__general.setUser('u1'));
      await settle(page);
      assert.equal(await page.$('#sidebar-layout'), null, 'General offers no sidebar layout row');
      assert.equal(await page.evaluate(() => window.__puts.length), 0, 'opening General saves no sidebar layout');
      await page.close();
    }
    // Before anyone is known nothing is written to the browser's storage under a person's name, and destroying the block empties it.
    {
      const page = await mount();
      await page.select('#theme-select', 'blue-dark');
      await settle(page);
      assert.deepEqual(await page.evaluate(() => [Object.keys(localStorage).filter(key => key.startsWith('aimebu2.ui.theme.') || key.startsWith('aimebu2.ui.sidebar_preview.')), document.documentElement.dataset.theme]), [[], 'blue-dark']);
      await page.evaluate(() => window.__general.destroy());
      assert.equal(await page.evaluate(() => document.querySelector('#settings-general').childElementCount), 0);
      await page.close();
    }
    // The warm window: an owner types minutes and it is saved when the field is left (one PUT with only that field); a bad value is not sent; anyone
    // else sees the field disabled, with the reason. It reads 5 until the owner saves another (the server's default), and a saved 0 reads 0 (off).
    {
      const page = await mount({}, { auto: { 'GET /api/agent-isolation': { docker_only: false, can_edit: true, warm_idle_minutes: 5, warm_idle_saved: false, can_edit_warm: true } } });
      await page.evaluate(() => window.__general.open());
      await page.waitForFunction(() => !document.querySelector('#agent-warm-idle').disabled);
      assert.equal(await page.$eval('#agent-warm-idle', el => el.value), '5', 'five minutes by default');
      await page.$eval('#agent-warm-idle', el => { el.focus(); el.value = '9999'; el.dispatchEvent(new Event('input', { bubbles: true })); });
      await rootedEvaluate(page, () => new Promise(resolve => setTimeout(resolve, 50))); // the draft is state: the blur must see the render that follows the typing
      await page.$eval('#agent-warm-idle', el => el.blur());
      await page.waitForFunction(() => /whole number of minutes/.test(document.querySelector('#agent-warm-idle-error').textContent));
      assert.equal(await page.evaluate(() => window.__requests.filter(request => request.method === 'PUT').length), 0, 'a value out of range is not sent');
      await page.$eval('#agent-warm-idle', el => { el.focus(); el.value = '10'; el.dispatchEvent(new Event('input', { bubbles: true })); });
      await rootedEvaluate(page, () => new Promise(resolve => setTimeout(resolve, 50)));
      await page.$eval('#agent-warm-idle', el => el.blur());
      await page.waitForFunction(() => window.__requests.some(request => request.method === 'PUT' && request.path === '/api/agent-isolation' && !request.answered));
      const put = await page.evaluate(() => window.__requests.findIndex(request => request.method === 'PUT' && request.path === '/api/agent-isolation'));
      assert.deepEqual(await page.evaluate(index => window.__requests[index].body, put), { warm_idle_minutes: 10 });
      await page.evaluate(index => window.__answer(index, 200, { docker_only: false, can_edit: true, warm_idle_minutes: 10, warm_idle_saved: true, can_edit_warm: true }), put);
      await page.waitForFunction(() => document.querySelector('#agent-warm-idle').value === '10' && !document.querySelector('#agent-warm-idle').disabled);
      assert.equal(await page.$eval('#agent-warm-idle-error', el => el.textContent), '');
      await page.close();
      const off = await mount({}, { auto: { 'GET /api/agent-isolation': { docker_only: false, can_edit: true, warm_idle_minutes: 0, warm_idle_saved: true, can_edit_warm: true } } });
      await off.evaluate(() => window.__general.open());
      await off.waitForFunction(() => document.querySelector('#agent-warm-idle').value === '0');
      await off.close();
      const admin = await mount({}, { auto: { 'GET /api/agent-isolation': { docker_only: false, can_edit: true, warm_idle_minutes: 5, can_edit_warm: false } } });
      await admin.evaluate(() => window.__general.open());
      await admin.waitForFunction(() => document.querySelector('#agent-warm-idle').value === '5');
      assert.deepEqual(await admin.evaluate(() => [document.querySelector('#agent-warm-idle').disabled, document.querySelector('#agent-warm-idle').title]), [true, 'Only the owner can change this.']);
      // An admin may change the switches, so the page shows no read-only banner; the warm window alone stays off, greyed with the reason.
      assert.deepEqual(await admin.evaluate(() => [!!document.querySelector('#agent-isolation .settings-readonly'), document.querySelector('#agent-reviewer-enabled').disabled, document.querySelector('#agent-docker-only').disabled, getComputedStyle(document.querySelector('#agent-warm-idle')).cursor]), [false, false, false, 'not-allowed'], 'an admin changes the switches; only the warm window stays off');
      await admin.close();
    }
    // A viewer who may change nothing here sees the read-only banner at the top of the page, and every off control greyed with a not-allowed cursor.
    {
      const page = await mount({}, { auto: { 'GET /api/agent-isolation': { docker_only: false, can_edit: false, warm_idle_minutes: 5, can_edit_warm: false } } });
      await page.evaluate(() => window.__general.open());
      await page.waitForFunction(() => !!document.querySelector('#agent-isolation .settings-readonly'));
      assert.deepEqual(await page.evaluate(() => {
        const section = document.querySelector('#agent-isolation'), banner = section.querySelector('.settings-readonly');
        const controls = [...section.querySelectorAll('input')].map(el => [el.disabled, getComputedStyle(el).cursor, Number(getComputedStyle(el).opacity) < 1]);
        return [section.firstElementChild.className, banner.textContent, banner.getAttribute('role'), document.querySelector('label[for="agent-docker-only"]').textContent, ...controls.flat()];
      }), ['settings-readonly', 'Only the owner or an admin can change this.', 'note', 'Only run agents in Docker',
        [true, 'not-allowed', true], [true, 'not-allowed', true], [true, 'not-allowed', true],
        [true, 'not-allowed', true], [true, 'not-allowed', true], [true, 'not-allowed', true], [true, 'not-allowed', true]].flat(), 'the banner opens the page and the off controls say so in their look');
      await rootedEvaluate(page, () => new Promise(resolve => setTimeout(resolve, 100))); // the blocked block decides at mount: give the effects a tick
      assert.equal(await page.evaluate(() => window.__requests.some(request => request.path === '/api/compaction-settings')), false, 'a person without the admin gate makes no compaction-settings request the server would refuse');
      await page.close();
    }
    // Saved model overrides are described rows; removing one deletes that model and refreshes the list. The model
    // row's array children also carry its description, including through OverrideFields.
    {
      const global = { scope: 'global', key: '', percent: 80, cap_tokens: 730000 };
      const model = { scope: 'model', key: 'corp-llm/fast', percent: 60, cap_tokens: 730000 };
      const page = await mount({}, { auto: {
        'GET /api/agent-isolation': { docker_only: false, can_edit: true, warm_idle_minutes: 5, warm_idle_saved: false, can_edit_warm: true },
        'GET /api/compaction-settings': [global, model],
      } });
      await page.evaluate(() => window.__general.open());
      await page.waitForFunction(() => [...document.querySelectorAll('#settings-general .settings-row')].some(row => row.querySelector('.settings-label')?.textContent.startsWith('corp-llm/fast:')));
      const saved = await page.evaluate(() => {
        const row = [...document.querySelectorAll('#settings-general .settings-row')].find(row => row.querySelector('.settings-label')?.textContent.startsWith('corp-llm/fast:'));
        const desc = row.querySelector('.settings-desc'), button = row.querySelector('button');
        return { label: row.querySelector('.settings-label')?.textContent, desc: desc?.textContent, descID: desc?.id,
          button: button?.textContent, describedBy: button?.getAttribute('aria-describedby'), disabled: button?.disabled };
      });
      assert.equal(saved.label, 'corp-llm/fast: 60%');
      assert.match(saved.desc, /Saved model override.*Remove it to inherit/);
      assert.ok(saved.descID);
      assert.equal(saved.button, 'Remove');
      assert.equal(saved.describedBy, saved.descID, 'the remove action is described by the saved override explanation');
      assert.equal(saved.disabled, false);
      assert.deepEqual(await page.evaluate(() => [
        document.querySelector('#compaction-model').getAttribute('aria-describedby'),
        document.querySelector('#compaction-model-value').getAttribute('aria-describedby'),
        document.querySelector('#settings-general .compaction-choice select').getAttribute('aria-describedby'),
      ]), ['compaction-model-desc', 'compaction-model-desc', 'compaction-model-desc'], 'the model override controls share the row description');
      await page.evaluate(() => { window.__auto['GET /api/compaction-settings'] = [window.__auto['GET /api/compaction-settings'][0]]; });
      await page.evaluate(() => [...document.querySelectorAll('#settings-general .settings-row')].find(row => row.querySelector('.settings-label')?.textContent.startsWith('corp-llm/fast:')).querySelector('button').click());
      await page.waitForFunction(() => window.__requests.some(request => request.method === 'DELETE' && request.path === '/api/compaction-settings' && !request.answered));
      const remove = await page.evaluate(() => {
        const index = window.__requests.findIndex(request => request.method === 'DELETE' && request.path === '/api/compaction-settings');
        return { index, body: window.__requests[index].body };
      });
      assert.deepEqual(remove.body, { scope: 'model', key: 'corp-llm/fast' });
      await page.evaluate(index => window.__answer(index, 200, {}), remove.index);
      await page.waitForFunction(() => ![...document.querySelectorAll('#settings-general .settings-row')].some(row => row.querySelector('.settings-label')?.textContent.startsWith('corp-llm/fast:')));
      await page.close();
    }
    // The compaction ceiling cannot save over values it never loaded: until the read answers, every control is off;
    // a load that got no answer says so in plain words with a Retry, and a successful retry fills the stored values
    // and opens the form.
    {
      const page = await mount({}, { auto: { 'GET /api/agent-isolation': { docker_only: false, can_edit: true, warm_idle_minutes: 5, can_edit_warm: true }, 'GET /api/compaction-settings': 'network' } });
      await page.evaluate(() => window.__general.open());
      await page.waitForSelector('#compaction-global-percent'); await settle(page);
      const state = () => page.evaluate(() => {
        // AgentIsolation renders its own (empty) .error paragraphs before the compaction group, so the error
        // is read inside the group labelled Compaction ceiling.
        const group = [...document.querySelectorAll('#agent-isolation .settings-group')].find(group => group.getAttribute('aria-label') === 'Compaction ceiling');
        return {
          error: group?.querySelector('.error')?.textContent || '',
          retry: !!group?.querySelector('.compaction-retry'),
          percent: [document.querySelector('#compaction-global-percent').disabled, document.querySelector('#compaction-global-percent').value],
          cap: [document.querySelector('#compaction-global-cap').disabled, document.querySelector('#compaction-global-cap').value],
          saveDefault: [...document.querySelectorAll('#agent-isolation button')].find(button => button.textContent === 'Save default')?.disabled,
        };
      });
      assert.deepEqual(await state(), { error: 'The compaction settings could not be loaded. Check the connection and try again.', retry: true,
        percent: [true, '80'], cap: [true, '730000'], saveDefault: true }, 'a failed load says so in plain words, offers Retry and keeps the form off');
      await page.evaluate(() => { window.__auto['GET /api/compaction-settings'] = [{ scope: 'global', key: '', percent: 65, cap_tokens: 500000 }]; });
      await page.$eval('#agent-isolation .compaction-retry', node => node.click());
      await page.waitForFunction(() => !document.querySelector('#compaction-global-percent').disabled);
      assert.deepEqual(await state(), { error: '', retry: false, percent: [false, '65'], cap: [false, '500000'], saveDefault: false }, 'a successful retry shows the stored values and opens the form');
      await page.close();
    }
    // One checkbox style: every checkbox of the page takes the theme accent (accent-color), whatever block draws it.
    {
      const page = await mount();
      await page.evaluate(() => window.__general.open());
      await page.waitForFunction(() => !!document.querySelector('#pref-system-events'));
      assert.equal(await page.evaluate(() => {
        const probe = document.createElement('i'); probe.style.accentColor = 'var(--accent)'; document.body.append(probe);
        const accent = getComputedStyle(probe).accentColor; probe.remove();
        const boxes = [...document.querySelectorAll('#settings-general input[type="checkbox"]')];
        return boxes.length >= 4 && boxes.every(box => getComputedStyle(box).accentColor === accent);
      }), true, 'every checkbox of the General page takes the theme accent');
      await page.close();
    }
    // The retired replacement setting is absent from the Agents page.
    {
      const page = await mount({}, { auto: { 'GET /api/agent-isolation': { docker_only: false, can_edit: true, warm_idle_minutes: 5, can_edit_warm: true } } });
      await page.evaluate(() => window.__general.open());
      await page.waitForFunction(() => !!document.querySelector('#agent-warm-idle'));
      assert.equal(await page.$('#agent-drain-grace'), null);
      assert.equal(await page.$('#agent-codex-warm'), null, 'the removed Codex warm switch is gone; Codex warms within the shared window');
      await page.close();
    }
    // The prompt cache keep-alive: on by default; the owner changes one field at a time (one PUT with only that field in keep_alive), a bad value is not
    // sent, and anyone else sees it all disabled with the reason.
    {
      const page = await mount({}, { auto: { 'GET /api/agent-isolation': { docker_only: false, can_edit: true, warm_idle_minutes: 0, can_edit_warm: true, keep_alive: { enabled: true, claude_minutes: 50, codex_minutes: 10, stop_after_hours: 24 } } } });
      await page.evaluate(() => window.__general.open());
      await page.waitForFunction(() => !document.querySelector('#agent-keepalive-enabled').disabled);
      assert.deepEqual(await page.evaluate(() => [document.querySelector('#agent-keepalive-enabled').checked, document.querySelector('#agent-keepalive-claude-minutes').value, document.querySelector('#agent-keepalive-codex-minutes').value, document.querySelector('#agent-keepalive-stop-after-hours').value]), [true, '50', '10', '24'], 'on by default, with the defaults');
      // Every settings input carries the same border: the bare number inputs took the browser's 2px inset edge beside the 1px fields.
      assert.equal(await page.evaluate(() => {
        const border = el => { const s = getComputedStyle(el); return `${s.borderTopWidth} ${s.borderTopStyle}`; };
        return new Set([border(document.querySelector('#agent-keepalive-claude-minutes')), border(document.querySelector('#agent-warm-idle')), border(document.querySelector('#message-expiry-amount'))]).size;
      }), 1, 'the number fields share one border weight with the text fields');
      const last = () => page.evaluate(() => window.__requests.findLastIndex(request => request.method === 'PUT' && request.path === '/api/agent-isolation'));
      await page.$eval('#agent-keepalive-enabled', el => el.click());
      await page.waitForFunction(() => window.__requests.some(request => request.method === 'PUT' && request.path === '/api/agent-isolation' && !request.answered));
      let put = await last();
      assert.deepEqual(await page.evaluate(index => window.__requests[index].body, put), { keep_alive: { enabled: false } });
      await page.evaluate(index => window.__answer(index, 200, { docker_only: false, can_edit: true, warm_idle_minutes: 0, can_edit_warm: true, keep_alive: { enabled: false, claude_minutes: 50, codex_minutes: 10, stop_after_hours: 24 } }), put);
      await page.waitForFunction(() => !document.querySelector('#agent-keepalive-enabled').checked && !document.querySelector('#agent-keepalive-enabled').disabled);
      await page.$eval('#agent-keepalive-claude-minutes', el => { el.focus(); el.value = '99999'; el.dispatchEvent(new Event('input', { bubbles: true })); });
      await rootedEvaluate(page, () => new Promise(resolve => setTimeout(resolve, 50)));
      await page.$eval('#agent-keepalive-claude-minutes', el => el.blur());
      await page.waitForFunction(() => /whole number from 0 to 55/.test(document.querySelector('#agent-keepalive-error').textContent));
      const sent = await page.evaluate(() => window.__requests.filter(request => request.method === 'PUT').length);
      assert.equal(sent, 1, 'a value out of range is not sent');
      await page.$eval('#agent-keepalive-claude-minutes', el => { el.focus(); el.value = '30'; el.dispatchEvent(new Event('input', { bubbles: true })); });
      await rootedEvaluate(page, () => new Promise(resolve => setTimeout(resolve, 50)));
      await page.$eval('#agent-keepalive-claude-minutes', el => el.blur());
      await page.waitForFunction(() => window.__requests.filter(request => request.method === 'PUT').length === 2);
      put = await last();
      assert.deepEqual(await page.evaluate(index => window.__requests[index].body, put), { keep_alive: { claude_minutes: 30 } });
      await page.close();
      const admin = await mount({}, { auto: { 'GET /api/agent-isolation': { docker_only: false, can_edit: true, warm_idle_minutes: 0, can_edit_warm: false, keep_alive: { enabled: true, claude_minutes: 50, codex_minutes: 10, stop_after_hours: 24 } } } });
      await admin.evaluate(() => window.__general.open());
      await admin.waitForFunction(() => document.querySelector('#agent-keepalive-claude-minutes').value === '50');
      assert.deepEqual(await admin.evaluate(() => ['#agent-keepalive-enabled', '#agent-keepalive-claude-minutes', '#agent-keepalive-codex-minutes', '#agent-keepalive-stop-after-hours'].map(id => document.querySelector(id).disabled)), [true, true, true, true]);
      await admin.close();
    }
    // The sections come in the order they have always had, each with the ids the page and its styles know. The HTTPS block carries no heading
    // of its own (SettingsGroup labels it by aria-label), so it is named by its id here.
    {
      const page = await mount();
      assert.deepEqual(await page.evaluate(() => [...document.querySelectorAll('#settings-general > div')].map(div => `${div.id}:${div.querySelector('h3')?.textContent || 'HTTPS'}`)),
        ['settings-appearance:Appearance', 'chat-preferences:Chat', 'message-retention:Messages', 'agent-isolation:Agents', 'tls-settings:HTTPS', 'prompt-cache:Prompt cache', 'settings-backup:Settings backup', 'full-backups:Full backups']);
      // The HTTPS block adds a row whose control is a download link, not a form control: rows without one are named by nothing and skipped here.
      assert.deepEqual(await page.evaluate(() => [...document.querySelectorAll('#settings-general .settings-row')].filter(row => !row.hidden).map(row => row.querySelector('input, select, button')).filter(Boolean).map(node => node.id)),
        ['theme-select', 'long-code-lines', 'sidebar-preview', 'winter-mode', 'pref-system-events', 'pref-debug-inspector', 'pref-join-agent-chats', 'pref-quick-reaction-1', 'message-expiry-amount', 'agent-reviewer-enabled', 'agent-docker-only', 'agent-warm-idle', 'compaction-global-percent', 'compaction-global-cap', 'compaction-model', 'tls-redirect-other-machines', 'agent-keepalive-enabled', 'agent-keepalive-claude-minutes', 'agent-keepalive-codex-minutes', 'agent-keepalive-stop-after-hours', 'settings-backup-export', 'settings-backup-file', 'full-backup-create']);
      await page.close();
    }
    // The chat switches show what this person has and change the page at once: the bell and the debug button follow them.
    {
      const page = await mount({ 'aimebu2.ui.show-system-events.u1': '0', 'aimebu2.ui.debug-inspector.u1': '1' });
      await page.evaluate(() => window.__general.setUser('u1'));
      await settle(page);
      assert.deepEqual(await page.evaluate(() => [document.querySelector('#pref-system-events').checked, document.querySelector('#pref-debug-inspector').checked]), [false, true]);
      await page.$eval('#pref-system-events', el => el.click());
      await settle(page);
      assert.deepEqual(await page.evaluate(() => [document.querySelector('#system-events-toggle').hidden, localStorage.getItem('aimebu2.ui.show-system-events.u1'), window.__puts.at(-1), document.documentElement.dataset.debugInspector]), [false, '1', { preferences: { system_events: '1' } }, 'on']);
      await page.$eval('#pref-debug-inspector', el => el.click());
      await settle(page);
      assert.deepEqual(await page.evaluate(() => [document.documentElement.dataset.debugInspector, window.__puts.at(-1)]), ['off', { preferences: { debug_inspector: '0' } }]);
      await page.evaluate(() => { localStorage.setItem('aimebu2.ui.debug-inspector.u1', '1'); window.__general.open(); });
      await settle(page);
      assert.equal(await page.$eval('#pref-debug-inspector', el => el.checked), true, 'showing General again reads the switches');
      await page.close();
    }
    // Joining agent chats automatically is off until chosen, says that turning it off leaves chats already joined, and is saved to the account.
    {
      const page = await mount();
      await page.evaluate(() => window.__general.setUser('u1'));
      await settle(page);
      assert.deepEqual(await page.evaluate(() => ({ on: document.querySelector('#pref-join-agent-chats').checked, label: document.querySelector('#pref-join-agent-chats').labels[0].textContent,
        desc: document.querySelector('#pref-join-agent-chats-desc').textContent })), { on: false, label: 'Join agent chats automatically', desc: 'Joins you to every chat between agents you may join, now and as new ones start, so \u201cAgent chats you can join\u201d stays empty. Turning it off keeps the chats you already joined; you can leave any of them.' });
      await page.$eval('#pref-join-agent-chats', el => el.click());
      await settle(page);
      assert.deepEqual(await page.evaluate(() => [document.querySelector('#pref-join-agent-chats').checked, localStorage.getItem('aimebu2.ui.join_agent_chats.u1'), window.__puts.at(-1)]), [true, '1', { preferences: { join_agent_chats: '1' } }]);
      await page.$eval('#pref-join-agent-chats', el => el.click());
      await settle(page);
      assert.deepEqual(await page.evaluate(() => [document.querySelector('#pref-join-agent-chats').checked, window.__puts.at(-1)]), [false, { preferences: { join_agent_chats: '0' } }]);
      await page.close();
    }
    // Message expiry: the window is read each time General is shown; what is typed is kept apart until Save; a bad value is refused before
    // anything is sent; one save at a time; a failed save keeps what was typed; a person who may not edit sees it disabled and told so.
    {
      const read = { messages_considered_expired_after_seconds: 21600, can_edit: true };
      const page = await mount({}, { auto: { 'GET /api/retention': read } });
      await page.evaluate(() => window.__general.open());
      // The window is stored in seconds but shown as an amount and a unit: 21600 is "6 hours".
      const shown = target => target.evaluate(() => [document.querySelector('#message-expiry-amount').value, document.querySelector('#message-expiry-unit').value]);
      await page.waitForFunction(() => document.querySelector('#message-expiry-amount').value === '6' && document.querySelector('#message-expiry-unit').value === 'hours');
      await page.setViewport({ width: 390, height: 844 });
      assert.ok(await page.$eval('#message-expiry-unit', node => node.getBoundingClientRect().width >= 80), 'on a phone the expiry unit select keeps room for its word');
      await page.setViewport({ width: 1280, height: 800 });
      assert.deepEqual(await page.$$eval('#message-expiry-unit option', options => options.map(option => option.value)), ['seconds', 'minutes', 'hours', 'days']);
      const type = (amount, unit = 'seconds') => page.evaluate((amount, unit) => { const select = document.querySelector('#message-expiry-unit'), el = document.querySelector('#message-expiry-amount'); select.value = unit; select.dispatchEvent(new Event('change', { bubbles: true })); el.value = amount; el.dispatchEvent(new Event('input', { bubbles: true })); }, amount, unit);
      await type('5');
      await page.$eval('#message-expiry-save', el => el.click());
      await page.waitForFunction(() => /60/.test(document.querySelector('#message-expiry-error').textContent));
      assert.equal(await page.evaluate(() => window.__requests.filter(request => request.method === 'PUT').length), 0, 'a refused value sends nothing');
      await page.evaluate(() => window.__general.open());
      await settle(page);
      assert.deepEqual(await shown(page), ['5', 'seconds'], 'reading the window again leaves what is typed');
      await type('1', 'hours');
      await page.evaluate(() => { delete window.__auto['GET /api/retention']; document.querySelector('#message-expiry-save').click(); document.querySelector('#message-expiry-save').click(); });
      await page.waitForFunction(() => window.__requests.some(request => request.method === 'PUT' && !request.answered));
      const put = await page.evaluate(() => window.__requests.findIndex(request => request.method === 'PUT'));
      assert.deepEqual(await page.evaluate(() => [window.__requests.filter(request => request.method === 'PUT').length, document.querySelector('#message-expiry-save').disabled, window.__requests.find(request => request.method === 'PUT').body]), [1, true, { messages_considered_expired_after_seconds: 3600 }]);
      await page.evaluate(index => window.__answer(index, 400, { message: 'Not now' }), put);
      await page.waitForFunction(() => document.querySelector('#message-expiry-error').textContent === 'Not now');
      assert.deepEqual(await page.evaluate(() => [document.querySelector('#message-expiry-amount').value, document.querySelector('#message-expiry-unit').value, document.querySelector('#message-expiry-save').disabled]), ['1', 'hours', false], 'a failed save keeps what was typed');
      await page.$eval('#message-expiry-save', el => el.click());
      const again = await page.evaluate(() => window.__requests.findLastIndex(request => request.method === 'PUT'));
      await page.evaluate(index => window.__answer(index, 200, { messages_considered_expired_after_seconds: 3600, can_edit: true }), again);
      await page.waitForFunction(() => document.querySelector('#message-retention [role=status]').textContent === 'Saved.');
      assert.deepEqual(await page.evaluate(() => [document.querySelector('#message-expiry-amount').value, document.querySelector('#message-expiry-unit').value, document.querySelector('#message-expiry-error').textContent]), ['1', 'hours', '']);
      await page.close();
      // A fractional amount is rounded to whole seconds before it is sent: 1.1 hours is 3960.
      const fractional = await mount({}, { auto: { 'GET /api/retention': read } });
      await fractional.evaluate(() => window.__general.open());
      await fractional.waitForFunction(() => document.querySelector('#message-expiry-amount').value === '6');
      await fractional.evaluate(() => { const select = document.querySelector('#message-expiry-unit'), el = document.querySelector('#message-expiry-amount'); select.value = 'hours'; select.dispatchEvent(new Event('change', { bubbles: true })); el.value = '1.1'; el.dispatchEvent(new Event('input', { bubbles: true })); });
      await fractional.evaluate(() => { delete window.__auto['GET /api/retention']; document.querySelector('#message-expiry-save').click(); });
      await fractional.waitForFunction(() => window.__requests.some(request => request.method === 'PUT'));
      assert.deepEqual(await fractional.evaluate(() => window.__requests.find(request => request.method === 'PUT').body), { messages_considered_expired_after_seconds: 3960 }, 'a fractional amount is sent as whole seconds');
      await fractional.close();
      const viewer = await mount({}, { auto: { 'GET /api/retention': { messages_considered_expired_after_seconds: 600, can_edit: false } } });
      await viewer.evaluate(() => window.__general.open());
      await viewer.waitForFunction(() => document.querySelector('#message-expiry-amount').value === '10' && document.querySelector('#message-expiry-unit').value === 'minutes');
      assert.deepEqual(await viewer.evaluate(() => [document.querySelector('#message-expiry-amount').disabled && document.querySelector('#message-expiry-unit').disabled, document.querySelector('#message-expiry-save').disabled, document.querySelector('#message-retention [role=status]').textContent]), [true, true, 'Only the owner or an admin can change this.']);
      await viewer.close();
      const gone = await mount({}, { auto: { 'GET /api/retention': read } });
      await gone.evaluate(() => window.__general.open());
      await gone.waitForFunction(() => document.querySelector('#message-expiry-amount').value === '6');
      await gone.evaluate(() => { delete window.__auto['GET /api/retention']; document.querySelector('#message-expiry-save').click(); });
      const held = await gone.evaluate(() => window.__requests.findIndex(request => request.method === 'PUT'));
      await gone.evaluate(() => window.__general.destroy());
      await gone.evaluate(index => window.__answer(index, 200, { messages_considered_expired_after_seconds: 21600, can_edit: true }), held);
      await settle(gone);
      assert.equal(await gone.evaluate(() => document.querySelector('#settings-general').childElementCount), 0, 'a save answered after destroy draws nothing');
      await gone.close();
    }
    // Only run agents in docker: read when General is shown; an admin changes it with one click, saved at once; a refused save puts the switch back and says
    // why; a person who may not edit sees it disabled and told so.
    {
      const page = await mount({}, { auto: { 'GET /api/agent-isolation': { docker_only: false, can_edit: true } } });
      await page.evaluate(() => window.__general.open());
      await page.waitForFunction(() => !document.querySelector('#agent-docker-only').disabled);
      assert.equal(await page.$eval('#agent-docker-only', el => el.checked), false, 'off by default');
      await page.$eval('#agent-docker-only', el => el.click());
      await page.waitForFunction(() => window.__requests.some(request => request.method === 'PUT' && request.path === '/api/agent-isolation' && !request.answered));
      const put = await page.evaluate(() => window.__requests.findIndex(request => request.method === 'PUT' && request.path === '/api/agent-isolation'));
      assert.deepEqual(await page.evaluate(index => [window.__requests[index].body, document.querySelector('#agent-docker-only').disabled], put), [{ docker_only: true }, true], 'one request, and the switch waits for it');
      await page.evaluate(index => window.__answer(index, 400, { message: 'Not now' }), put);
      await page.waitForFunction(() => document.querySelector('#agent-docker-only-error').textContent === 'Not now');
      assert.equal(await page.$eval('#agent-docker-only', el => el.checked), false, 'a refused save puts the switch back');
      await page.$eval('#agent-docker-only', el => el.click());
      const again = await page.evaluate(() => window.__requests.findLastIndex(request => request.method === 'PUT' && request.path === '/api/agent-isolation'));
      await page.evaluate(index => window.__answer(index, 200, { docker_only: true, can_edit: true }), again);
      await page.waitForFunction(() => document.querySelector('#agent-docker-only').checked && !document.querySelector('#agent-docker-only').disabled);
      assert.equal(await page.$eval('#agent-docker-only-error', el => el.textContent), '');
      await page.close();
      const viewer = await mount({}, { auto: { 'GET /api/agent-isolation': { docker_only: true, can_edit: false } } });
      await viewer.evaluate(() => window.__general.open());
      await viewer.waitForFunction(() => document.querySelector('#agent-docker-only').checked);
      assert.deepEqual(await viewer.evaluate(() => [document.querySelector('#agent-docker-only').disabled, document.querySelector('#agent-isolation [role=note]').textContent]), [true, 'Only the owner or an admin can change this.'], 'the read-only banner at the top of the page says who may change it');
      await viewer.close();
    }
    // Reviewer agents default on; an admin can turn new reviewer spawning off for projects that inherit it.
    {
      const page = await mount({}, { auto: { 'GET /api/agent-isolation': { reviewer_agents_enabled: true, can_edit: true } } });
      await page.evaluate(() => window.__general.open());
      await page.waitForFunction(() => !document.querySelector('#agent-reviewer-enabled').disabled);
      assert.equal(await page.$eval('#agent-reviewer-enabled', el => el.checked), true);
      await page.$eval('#agent-reviewer-enabled', el => el.click());
      await page.waitForFunction(() => window.__requests.some(request => request.method === 'PUT' && request.path === '/api/agent-isolation' && !request.answered));
      const put = await page.evaluate(() => window.__requests.findLastIndex(request => request.method === 'PUT' && request.path === '/api/agent-isolation'));
      assert.deepEqual(await page.evaluate(index => window.__requests[index].body, put), { reviewer_agents_enabled: false });
      await page.evaluate(index => window.__answer(index, 200, { reviewer_agents_enabled: false, can_edit: true }), put);
      await page.waitForFunction(() => !document.querySelector('#agent-reviewer-enabled').checked && !document.querySelector('#agent-reviewer-enabled').disabled);
      await page.close();
    }
    // Full backups: the owner sees all three parts, an admin the note only, and no archive is offered for download.
    {
      const listing = { running: false, dir: '/data/backups', archives: [
        { name: 'aimebu-v2.1.0-20261201T100000.000000000Z.tar.gz', path: '/data/backups/aimebu-v2.1.0-20261201T100000.000000000Z.tar.gz', size: 2048, created_at: '2026-12-01T10:00:00Z', version: 'v2.1.0', restore_command: 'aimebu restore /data/backups/aimebu-v2.1.0-20261201T100000.000000000Z.tar.gz' }] };
      const owner = await mount({}, { auto: { 'GET /api/backups': listing } });
      await owner.waitForFunction(() => document.querySelectorAll('#full-backup-archives .backup-archive').length === 1);
      assert.deepEqual(await owner.evaluate(() => [!!document.querySelector('#full-backup-create'), document.querySelectorAll('#full-backup-restore code').length, document.querySelector('#full-backup-restore code').textContent, document.querySelector('#full-backup-restore-intro a').href.endsWith('docs/backup.md'), !!document.querySelector('#full-backup-owner-note'), !!document.querySelector('#full-backups a[download]')]),
        [true, 1, listing.archives[0].restore_command, true, false, false]);
      await owner.$eval('#full-backup-create', el => el.click());
      await owner.waitForFunction(() => window.__requests.some(request => request.method === 'POST' && request.path === '/api/backups'));
      await owner.close();
      const admin = await mount({}, { rights: { owner: false, admin: true } });
      assert.deepEqual(await admin.evaluate(() => [!document.querySelector('#full-backups').hidden, document.querySelector('#full-backup-owner-note').textContent, document.querySelectorAll('#full-backups button, #full-backups code, #full-backup-create').length, window.__requests.some(request => request.path === '/api/backups')]),
        [true, "Full backups are the owner's.", 0, false]);
      await admin.close();
      const member = await mount({}, { rights: { owner: false, admin: false } });
      assert.equal(await member.$eval('#full-backups', el => el.hidden), true);
      await member.close();
    }
    // Settings backup: who sees it, export, and the two-step import with the order of answers chosen.
    {
      const sections = [{ section: 'macros', new: 1, overwrite: 0, unchanged: 0 }, { section: 'roles', new: 0, overwrite: 0, unchanged: 2 }, { section: 'ui_prefs', new: 0, overwrite: 1, unchanged: 0 }];
      const preview = { digest: 'd1', sections, ignored: ['spawn_models', 'mystery'] };
      const file = (name, body) => { const target = path.join(os.tmpdir(), `${process.pid}-${name}.json`); fs.writeFileSync(target, JSON.stringify(body)); return target; };
      const visible = page => page.evaluate(() => {
        const rows = [...document.querySelectorAll('#settings-backup .settings-row')];
        const picker = rows.find(row => row.querySelector('#settings-backup-file')), note = rows.find(row => row.textContent.includes('Only the owner can import settings'));
        const shown = !document.querySelector('#settings-backup').hidden;
        return [shown, !!picker && !picker.hidden, document.querySelector('#settings-backup-export-desc').textContent.includes('quota switcher'),
          shown && !!note && !note.hidden && note.textContent.includes('Only the owner can import settings')];
      });
      for (const [rights, expected] of [[{ owner: true, admin: true }, [true, true, true, false]], [{ owner: false, admin: true }, [true, false, false, true]], [{ owner: false, admin: false }, [false, false, false, false]]]) {
        const page = await mount({}, { rights });
        assert.deepEqual(await visible(page), expected, JSON.stringify(rights));
        await page.close();
      }
      const page = await mount({}, { auto: { 'GET /api/settings-backup': { schema: 'aimebu-settings-backup', version: 1 } } });
      await page.$eval('#settings-backup-export', el => el.click());
      await page.waitForFunction(() => document.querySelector('#settings-backup-status').textContent === 'Settings exported.');
      // Two files chosen in a row: only the second one's preview is drawn, whichever answers first.
      const first = file('one', { schema: 'x', macros: { a: '1' } }), second = file('two', { schema: 'x', macros: { b: '2' } });
      await (await page.$('#settings-backup-file')).uploadFile(first);
      await page.waitForFunction(() => window.__requests.some(request => request.path === '/api/settings-backup/preview'));
      await (await page.$('#settings-backup-file')).uploadFile(second);
      await page.waitForFunction(() => window.__requests.filter(request => request.path === '/api/settings-backup/preview').length === 2);
      await page.evaluate((preview, other) => { const ids = window.__requests.flatMap((request, index) => request.path === '/api/settings-backup/preview' ? [index] : []); window.__answer(ids[1], 200, preview); window.__answer(ids[0], 200, other); }, preview, { ...preview, digest: 'older', sections: [] });
      await page.waitForFunction(() => !document.querySelector('#settings-backup-plan').hidden);
      await settle(page);
      assert.deepEqual(await page.evaluate(() => ({ boxes: [...document.querySelectorAll('#settings-backup-plan .backup-section input')].map(box => `${box.value}:${box.checked}:${box.disabled}`), text: [...document.querySelectorAll('#settings-backup-plan .backup-section span')].map(span => span.textContent),
        notes: [...document.querySelectorAll('#settings-backup-plan > p')].map(p => p.textContent), apply: document.querySelector('#settings-backup-apply').disabled })),
        { boxes: ['macros:true:false', 'roles:false:true', 'ui_prefs:true:false'], text: ['Macros: 1 new', 'Roles: 2 already the same', 'Interface preferences: 1 to overwrite'], notes: ['Model lists are per harness now (Settings → Harnesses & models), so the model catalog in this file is not imported.', 'Not understood by this version and ignored: mystery.'], apply: false });
      // Untick everything: Apply says so and sends nothing. Then tick macros and apply; the answer is shown and the page is told.
      await page.$$eval('#settings-backup-plan .backup-section input:not(:disabled)', boxes => boxes.forEach(box => box.click()));
      await page.$eval('#settings-backup-apply', el => el.click());
      assert.equal(await page.$eval('#settings-backup-error', el => el.textContent), 'Tick at least one section.');
      assert.equal(await page.evaluate(() => window.__requests.filter(request => request.path === '/api/settings-backup/apply').length), 0);
      await page.evaluate(() => { window.__imported = 0; document.addEventListener('aimebu:settings-imported', () => { window.__imported++; }); });
      await page.$eval('#settings-backup-plan input[value=macros]', el => el.click());
      await page.$eval('#settings-backup-apply', el => el.click());
      await page.waitForFunction(() => window.__requests.some(request => request.path === '/api/settings-backup/apply'));
      assert.deepEqual(await page.evaluate(() => [window.__requests.find(request => request.path === '/api/settings-backup/apply').body.sections, window.__requests.find(request => request.path === '/api/settings-backup/apply').body.digest, document.querySelector('#settings-backup-apply').disabled]), [['macros'], 'd1', true], 'Apply sends the ticked sections once and waits');
      const apply = await page.evaluate(() => window.__requests.findIndex(request => request.path === '/api/settings-backup/apply'));
      await page.evaluate(index => window.__answer(index, 409, { error: 'preview_stale', message: 'stale' }), apply);
      await page.waitForFunction(() => document.querySelector('#settings-backup-error').textContent.startsWith('The settings changed since the preview'));
      assert.deepEqual(await page.evaluate(() => [document.querySelector('#settings-backup-plan').hidden, document.querySelector('#settings-backup-file').value]), [true, ''], 'a stale preview is dropped and the file cleared');
      await page.close();
    }
    assert.deepEqual(errors, [], 'no page errors');
    console.log('general page tests passed');
  } finally {
    await browser.close();
    server.close();
  }
}

main().catch(error => { console.error(error); process.exit(1); });
