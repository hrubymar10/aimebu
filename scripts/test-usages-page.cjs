// Settings -> Usages (the usages view and the account switcher) in Chromium. The source is the app's own mock of the usages API, with
// every method that reads or writes recorded and, where a test asks, held until the test lets it go, so the order of answers is chosen.
// web/ is served as is with its import map; no Go server. Part of `make test-ui`.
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
const fixture = `<!doctype html><html><head><meta charset="utf-8"><link rel="stylesheet" href="/css/layers.css"><link rel="stylesheet" href="/css/reset.css"><link rel="stylesheet" href="/css/tokens.css"><link rel="stylesheet" href="/css/base.css"><link rel="stylesheet" href="/css/layout.css"><link rel="stylesheet" href="/css/components-v1.css"><link rel="stylesheet" href="/css/components-app.css"><link rel="stylesheet" href="/css/components-extra.css"><link rel="stylesheet" href="/css/themes.css"><link rel="stylesheet" href="/css/utilities.css">${importMap}</head>
<body><dialog id="settings-dialog" class="settings-modal" aria-label="Settings" open><div class="settings-pane"><nav class="settings-nav" aria-label="Settings sections"></nav><div class="settings-body"><header class="settings-body-header"></header><section id="settings-usages" class="settings-section active"></section></div></div></dialog></body></html>`;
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
  // `held` lists the source methods to hold: a held call waits for window.__release(name) (the oldest first).
  const mount = async ({ held = [], owner = true, load = true, holdQuota = false } = {}) => {
    const page = await browser.newPage();
    page.on('pageerror', error => errors.push(error.message));
    page.on('console', message => { if (message.type() === 'error') errors.push(message.text()); });
    await gotoPage(page, `${origin}/fixture.html`);
    await rootedEvaluate(page, async (held, owner, load, holdQuota) => {
      const { MockUsagesSource } = await import('/js/usages-source.js');
      const { UsagesSettings } = await import('/js/pages/usages/page.js');
      const source = new MockUsagesSource();
      window.__source = source; window.__calls = []; window.__waiting = {}; window.__synced = 0;
      for (const name of ['list', 'switcher', 'settings', 'refresh', 'provider', 'use', 'add', 'import', 'rename', 'remove', 'enable', 'mistral', 'ollama', 'copilotStart', 'copilotPoll', 'copilotLogout']) {
        if (!source[name]) continue; // the mock leaves out the writes a test does not need
        const original = source[name].bind(source);
        source[name] = (...args) => {
          window.__calls.push([name, ...args]);
          if (!held.includes(name)) return original(...args);
          return new Promise((resolve, reject) => { (window.__waiting[name] ||= []).push(() => original(...args).then(resolve, reject)); });
        };
      }
      window.__release = name => { (window.__waiting[name] || []).shift()?.(); };
      if (!owner) { const switcher = source.switcher.bind(source); source.switcher = async () => ({ ...(await switcher()), owner: false }); }
      const section = document.querySelector('#settings-usages'), dialog = document.querySelector('#settings-dialog');
      const absent = { load: async () => { const error = new Error('not served'); error.status = 404; window.__synced++; throw error; } };
      window.__reads = { quota: 0, guard: 0, fetch: 0 };
      const realFetch = window.fetch.bind(window);
      window.fetch = (...args) => { window.__reads.fetch++; return realFetch(...args); };
      const quotaSource = !holdQuota ? absent : { load: () => { window.__reads.quota++; return new Promise(resolve => { window.__quotaRelease = () => resolve({ tools: {} }); }); } };
      const guardSource = { load: async () => { window.__reads.guard++; return absent.load(); } };
      window.__usages = new UsagesSettings({ source, quotaSource, guardSource, dialog, section });
      window.__usages.setOwner(owner); // the owner has the switcher and its blocks; an admin reads the limits alone
      if (load) await window.__usages.load();
    }, held, owner, load, holdQuota);
    return page;
  };
  const calls = (page, name) => page.evaluate(name => window.__calls.filter(call => call[0] === name).length, name);
  const settle = page => rootedEvaluate(page, () => new Promise(resolve => setTimeout(resolve, 80)));
  const click = (page, selector) => page.$eval(selector, el => el.click());
  const dialog = page => page.waitForFunction(() => document.querySelector('#app-dialog')?.open);
  // Opens a tile's management panel (the gear), unless it is open already.
  const manage = (page, key) => page.evaluate(selector => { const tile = document.querySelector(selector); if (!tile.querySelector('.usages-b-manage-panel')) tile.querySelector('.usages-b-manage').click(); }, cardOf(key));
  const cardOf = key => `#usages-list .usages-b-tile[data-provider="${key}"]`;
  try {
    // The owner's page: the switcher and its forms above, the providers in order below, each with its profiles and their limit windows.
    {
      const page = await mount();
      assert.deepEqual(await page.evaluate(() => ({
        controls: [...document.querySelector('#usages-switcher').children].map(node => node.className || node.tagName.toLowerCase()),
        toggle: document.querySelector('#usage-switcher-disable').textContent,
        providers: [...document.querySelectorAll('#usages-list .usages-b-tile')].map(card => [card.dataset.provider, card.querySelector('.usages-provider-name').textContent, card.querySelector('.usages-provider-updated').textContent.replace(/^Updated .*/, 'Updated'), card.querySelectorAll('.usages-b-profile').length]),
        settings: ['#usage-refresh-interval', '#usage-percent-display', '#usage-alert-warning', '#usage-alert-critical'].map(selector => document.querySelector(selector).value),
        synced: window.__synced })),
      { controls: ['usage-config-controls', 'settings-actions usage-switcher-danger'], toggle: 'Disable account switcher', providers: [['codex', 'Codex', 'Updated', 2], ['claude-code', 'Claude Code', 'ok', 1], ['github-copilot', 'GitHub Copilot', 'Not configured', 0], ['mistral', 'Mistral', 'Not configured', 0], ['ollama-cloud', 'Ollama Cloud', 'Not configured', 0]],
        settings: ['120', 'left', '20', '10'], synced: 1 });
      assert.deepEqual(await page.evaluate(() => {
        const card = document.querySelector('#usages-list [data-provider=codex] .usages-b-profile');
        const window = card.querySelector('.usages-window-row');
        return { name: card.querySelector('.switcher-tile-name').textContent, active: !!card.querySelector('.switcher-tile-active'), windows: card.querySelectorAll('.usages-window-row').length, label: window.querySelector('.usages-progress').getAttribute('aria-label'), now: window.querySelector('.usages-progress').getAttribute('aria-valuenow'),
          marker: !!window.querySelector('.usages-pace-tick'), spark: !!window.querySelector('svg.usages-b-spark polyline'), pace: window.querySelector('.usages-pace-text').textContent, credits: card.querySelector('.usages-credits-row').textContent, switchHidden: !card.querySelector('.usages-b-switch') };
      }), { name: 'main', active: true, windows: 3, label: 'Session left', now: '58', marker: true, spark: true, pace: '13% in reserve·Lasts until reset', credits: 'Credits: 12.50', switchHidden: true });
      await click(page, `${cardOf('codex')} .usages-b-manage`);
      assert.equal(await page.$eval(`${cardOf('codex')} .usage-affected`, el => el.textContent), 'Switch affects 3 agents in 3 projects', 'the gear opens the tile\'s management panel with the collapsed count');
      await click(page, `${cardOf('codex')} .usage-affected-toggle`);
      assert.deepEqual(await page.$$eval(`${cardOf('codex')} .usage-affected-groups li`, els => els.map(el => el.textContent)),
        ['Mock project milo@Mock project', 'Other project ada@Other project (running)', 'Not visible to you 1 agent in 1 project'], 'expanded, the agents show as slug@project grouped by project, the hidden ones counted only');
      assert.doesNotMatch(await page.$eval(`${cardOf('codex')} .usage-affected`, el => el.textContent), /agt_/, 'no raw agent id anywhere in the card');
      await rootedEvaluate(page, async () => { const { currentProjectID } = await import('/js/pages/usages/context.js'); currentProjectID.value = 'prj_other'; });
      await page.waitForFunction(() => document.querySelector('#usages-list .usages-b-tile[data-provider="codex"] .usage-affected-groups li strong')?.textContent === 'Other project', { polling: 20 });
      await rootedEvaluate(page, async () => { const { currentProjectID } = await import('/js/pages/usages/context.js'); currentProjectID.value = ''; });
      assert.ok(/expected pace/.test(await page.$eval('#usages-list .usages-legend', el => el.textContent)) && /In reserve/.test(await page.$eval('#usages-list .usages-legend', el => el.textContent)), 'the marks on a card are explained');
      assert.equal(await page.$eval(`${cardOf('claude-code')} .usages-b-profile .usages-b-login`, el => el.textContent), 'Login: file', 'the profile row says where its login lives');
      assert.equal(await rootedEvaluate(page, async () => { const { profileStatusLine } = await import('/js/pages/usages/model.js'); return profileStatusLine({ status: 'auth_missing', error: 'keychain: access denied. macOS refused reading the Claude Code-credentials item; allow it once (Always Allow on the prompt, or in Keychain Access), then restart the server.' }); }), 'keychain: access denied', 'a refused Keychain read is its own state');
      await page.close();
    }
    // An admin who is not the owner reads the limits: the cards, with no controls and no switcher, the quota and limit-guard blocks gone, and a line that says
    // only the owner changes Usages. The switcher is never asked for (it is the owner's, and a 403 would be shown as an error).
    {
      const page = await mount({ owner: false });
      assert.deepEqual(await page.evaluate(() => ({
        note: document.querySelector('#usages-readonly')?.textContent, switcherBox: document.querySelector('#usages-switcher'), quota: !!document.querySelector('.quota-settings'), guard: !!document.querySelector('.limit-guard-settings'),
        cards: document.querySelectorAll('#usages-list .usages-b-tile').length > 0, actions: document.querySelectorAll('#usages-list .usages-b-tile-actions button').length, rename: document.querySelectorAll('#usages-list .usages-b-rename').length,
        remove: document.querySelectorAll('#usages-list .usages-b-remove').length, switchButtons: document.querySelectorAll('#usages-list .usages-b-switch').length, asked: window.__calls.filter(call => call[0] === 'switcher').length, error: document.querySelector('#usages-error').textContent })),
        { note: 'Only the owner can change Usages. You can see the limits here.', switcherBox: null, quota: false, guard: false, cards: true, actions: 0, rename: 0, remove: 0, switchButtons: 0, asked: 0, error: '' });
      await page.close();
      const owner = await mount();
      assert.deepEqual(await owner.evaluate(() => [!!document.querySelector('#usages-readonly'), !!document.querySelector('#usages-switcher')]), [false, true], 'the owner has no read-only note, and has the switcher');
      await owner.close();
    }
    // Switching asks first and names who is affected; the switch, then a read, follows. A failure says why.
    {
      const page = await mount();
      // Switch is a framed rectangular button, not the rounded status pill that ACTIVE is, and a bar track has no border, as in v1.
      assert.deepEqual(await page.evaluate(card => { const button = document.querySelector(`${card} .usages-b-profile[data-profile=backup] .usages-b-switch`), style = getComputedStyle(button), active = document.querySelector(`${card} .switcher-tile-active, ${card} .switcher-tile-active`), track = getComputedStyle(document.querySelector('.usages-progress'));
        return { radius: style.borderTopLeftRadius, border: style.borderTopWidth, upper: style.textTransform, activeUpper: active ? getComputedStyle(active).textTransform : 'none', track: track.borderTopWidth }; }, cardOf('codex')),
        { radius: '6px', border: '1px', upper: 'none', activeUpper: 'uppercase', track: '0px' }, 'Switch is a real button, the status pill is a different shape, and the track has no border (v1)');
      assert.deepEqual(await page.evaluate(card => { const [first, second] = [...document.querySelectorAll(`${card} .usages-b-profile`)]; const say = node => { const label = node.querySelector('.switcher-tile-active, .usages-b-inactive'); return label?.textContent; }; return [say(first), say(second)]; }, cardOf('codex')),
        ['Active', 'Inactive'], 'an account says in words whether it is the active one');
      await click(page, `${cardOf('codex')} .usages-b-profile[data-profile=backup] .usages-b-switch`);
      await dialog(page);
      assert.deepEqual(await page.$eval('#app-dialog .app-dialog-message', el => ({ intro: el.querySelector('p:first-child').textContent, items: [...el.querySelectorAll('li')].map(item => item.textContent), question: el.querySelector('p:last-child').textContent })),
        { intro: 'Switching will affect:', items: ['Example room: 1 worker', 'Second room: 1 worker', 'and 1 agent in 1 project not visible to you'], question: 'Switch to backup?' });
      await click(page, '#app-dialog .app-dialog-cancel');
      await settle(page);
      assert.equal(await calls(page, 'use'), 0, 'declining switches nothing');
      const reads = await calls(page, 'list');
      await click(page, `${cardOf('codex')} .usages-b-profile[data-profile=backup] .usages-b-switch`);
      await dialog(page);
      await click(page, '#app-dialog .app-dialog-ok');
      await page.waitForFunction(() => window.__calls.some(call => call[0] === 'use'));
      await page.waitForFunction(reads => window.__calls.filter(call => call[0] === 'list').length > reads, {}, reads);
      assert.deepEqual(await page.evaluate(() => window.__calls.find(call => call[0] === 'use')), ['use', 'codex', 'backup']);
      await page.evaluate(() => { window.__source.use = async () => { throw new Error('The switch was refused'); }; });
      await manage(page, 'claude-code');
      await click(page, `${cardOf('claude-code')} .usages-b-rename`);
      await dialog(page);
      await page.$eval('#app-dialog input', el => { el.value = 'renamed'; el.dispatchEvent(new Event('input', { bubbles: true })); });
      await click(page, '#app-dialog .app-dialog-ok');
      await page.waitForFunction(() => window.__calls.some(call => call[0] === 'rename'));
      assert.deepEqual(await page.evaluate(() => window.__calls.find(call => call[0] === 'rename')), ['rename', 'claude', 'local', 'renamed']);
      await page.evaluate(() => { window.__source.enable = async () => { throw new Error('Cannot switch now'); }; });
      await click(page, '#usage-switcher-disable'); await dialog(page); await click(page, '#app-dialog .app-dialog-ok');
      await page.waitForFunction(() => document.querySelector('#usages-error').textContent === 'Cannot switch now');
      await page.close();
    }
    // The confirmation counts each agent once in its own room, even if it belongs to other rooms.
    {
      const page = await mount({ load: false });
      await page.evaluate(() => {
        const original = window.__source.switcherState.bind(window.__source);
        window.__source.switcherState = () => ({ ...original(), affected_agents: { codex: [
          { id: 'agt_lead', role: 'lead', room: { id: 'room_one', name: 'Alpha' }, rooms: [{ id: 'room_two', name: 'Beta' }] },
          { id: 'agt_dispatch', role: 'dispatcher', room: { id: 'room_one', name: 'Alpha' } },
          { id: 'agt_worker_one', role: 'worker', room: { id: 'room_two', name: 'Beta' } },
          { id: 'agt_worker_two', role: 'worker', room: { id: 'room_two', name: 'Beta' } },
          { id: 'agt_worker_three', role: 'worker', room: { id: 'room_two', name: 'Beta' } },
          { id: 'agt_researcher', role: 'researcher', room: { id: 'room_unnamed', name: '' } },
          { id: 'agt_unassigned', role: 'worker', room: null },
        ], claude: [{ id: 'agt_other_tool', role: 'worker', room: { id: 'room_other', name: 'Other tool' } }] }, affected_hidden: { codex: { agents: 0, projects: 0 }, claude: { agents: 0, projects: 0 } } });
        window.__usages.load();
      });
      await page.waitForSelector(`${cardOf('codex')} .usages-b-switch`);
      await click(page, `${cardOf('codex')} .usages-b-profile[data-profile=backup] .usages-b-switch`);
      await dialog(page);
      const message = await page.$eval('#app-dialog .app-dialog-message', el => ({ intro: el.querySelector('p:first-child').textContent, items: [...el.querySelectorAll('li')].map(item => item.textContent), question: el.querySelector('p:last-child').textContent, text: el.textContent }));
      assert.deepEqual(message.items, ['Agents without a room: 1 worker', 'Alpha: leader, 1 dispatcher', 'Beta: 3 workers', 'Unnamed room: 1 researcher']);
      assert.equal(message.items.length, 4);
      assert.equal(message.items.reduce((total, item) => total + [...item.matchAll(/(\d+) (?:workers?|dispatchers?|researchers?)/g)].reduce((count, match) => count + Number(match[1]), item.includes('leader') ? 1 : 0), 0), 7, 'room counts equal the seven affected agents');
      assert.equal(message.intro, 'Switching will affect:');
      assert.equal(message.question, 'Switch to backup?');
      assert.doesNotMatch(message.text, /agt_|Other tool/);
      await page.close();
    }
    // Only hidden agents: the dialog still asks with the hidden tally alone, not the 'No affected agents.' line, and no names.
    {
      const page = await mount({ load: false });
      await page.evaluate(() => {
        const original = window.__source.switcherState.bind(window.__source);
        window.__source.switcherState = () => ({ ...original(), affected_agents: { codex: [], claude: [] }, affected_hidden: { codex: { agents: 2, projects: 1 }, claude: { agents: 0, projects: 0 } } });
        window.__usages.load();
      });
      await page.waitForSelector(`${cardOf('codex')} .usages-b-switch`);
      await click(page, `${cardOf('codex')} .usages-b-profile[data-profile=backup] .usages-b-switch`);
      await dialog(page);
      const message = await page.$eval('#app-dialog .app-dialog-message', el => ({ intro: el.querySelector('p:first-child').textContent, items: [...el.querySelectorAll('li')].map(item => item.textContent), text: el.textContent }));
      assert.deepEqual(message.items, ['2 agents in 1 project not visible to you'], 'only hidden agents: the dialog names their tally alone');
      assert.equal(message.intro, 'Switching will affect:');
      assert.doesNotMatch(message.text, /No affected agents|agt_/);
      await click(page, '#app-dialog .app-dialog-cancel');
      await page.close();
    }
    // A stored account that needs a new login offers an explicit install path: the server's needs_login
    // judgement (parked accounts and expired access tokens with no refresh possible), or a parked alert.
    for (const scenario of [
      { name: 'needs_login field', alerts: [], needsLogin: true },
      { name: 'reauth_required alert', alerts: [{ kind: 'reauth_required', tool: 'codex', profile: 'backup', role: 'store', message: 'Sign in again' }] },
      { name: 'needs_relogin_soon alert', alerts: [{ kind: 'needs_relogin_soon', tool: 'codex', profile: 'backup', role: 'store', message: 'Log in again before it expires' }] },
    ]) {
      const page = await mount({ load: false });
      await page.evaluate(async scenario => {
        const list = window.__source.list.bind(window.__source);
        window.__source.list = async () => {
          const out = await list();
          if (scenario.needsLogin) {
            const backup = out.providers.find(item => item.provider_name === 'codex').profiles.find(item => item.profile_name === 'backup');
            backup.status = 'token_expired'; backup.error_kind = 'token_expired'; backup.needs_login = true;
          }
          return { ...out, credential_alerts: scenario.alerts };
        };
        await window.__usages.load();
      }, scenario);
      const selector = `${cardOf('codex')} .usages-b-profile[data-profile=backup] .usages-b-install-anyway`;
      assert.match(await page.$eval(selector, el => el.title), /^Install anyway:/, `${scenario.name} offers Install anyway`);
      await click(page, selector);
      await dialog(page);
      assert.match(await page.$eval('#app-dialog .app-dialog-message', el => el.textContent), /Switching will affect Example room: 1 worker; Second room: 1 worker, and 1 agent in 1 project not visible to you\. Install backup's stored credentials without refreshing/);
      await click(page, '#app-dialog .app-dialog-ok');
      await page.waitForFunction(() => window.__calls.some(call => call[0] === 'use'));
      assert.deepEqual(await page.evaluate(() => window.__calls.find(call => call[0] === 'use')), ['use', 'codex', 'backup', true]);
      // The install made backup the active profile; put the fixture back so the card's switch is there again.
      await page.evaluate(async () => { delete window.__source.activeProfile; await window.__usages.load(); });
      // The card's ⇄ offers the same way through inline: its tooltip says what the click does, cancelling
      // changes nothing, and confirming sends the same forced install the key-off icon sends.
      const forced = await calls(page, 'use');
      const cardSwitch = `${cardOf('codex')} .usages-b-profile[data-profile=backup] .usages-b-switch`;
      if (process.env.USAGES_SHOTS && scenario.needsLogin) {
        fs.mkdirSync(process.env.USAGES_SHOTS, { recursive: true });
        await click(page, cardSwitch); await dialog(page);
        await settle(page);
        await page.screenshot({ path: path.join(process.env.USAGES_SHOTS, 'usages-s3-settings-needs-login.png') });
        await click(page, '#app-dialog .app-dialog-cancel'); await settle(page);
      }
      assert.match(await page.$eval(cardSwitch, el => el.title), /^Install anyway:/, `${scenario.name}: the card's switch says it installs`);
      await click(page, cardSwitch);
      await dialog(page);
      assert.match(await page.$eval('#app-dialog .app-dialog-message', el => el.textContent), /Install backup's stored credentials without refreshing/, `${scenario.name}: the card's switch opens the install confirm`);
      assert.doesNotMatch(await page.$eval('#app-dialog .app-dialog-message', el => el.textContent), /Switch to backup/, `${scenario.name}: the card's switch does not open the ordinary switch confirm`);
      await click(page, '#app-dialog .app-dialog-cancel');
      await settle(page);
      assert.equal(await calls(page, 'use'), forced, `${scenario.name}: declining the card's switch installs nothing`);
      await click(page, cardSwitch);
      await dialog(page);
      await click(page, '#app-dialog .app-dialog-ok');
      await page.waitForFunction(n => window.__calls.filter(call => call[0] === 'use').length > n, {}, forced);
      assert.deepEqual(await page.evaluate(() => window.__calls.filter(call => call[0] === 'use').map(call => call[3])), [true, true], `${scenario.name}: both installs go out forced`);
      await page.close();
    }
    // A disabled switch keeps its disabled reason, not the install wording: a needs_login profile on a tool
    // that is not eligible shows why it cannot switch and installs nothing.
    {
      const page = await mount({ load: false });
      await page.evaluate(async () => {
        const list = window.__source.list.bind(window.__source);
        window.__source.list = async () => {
          const out = await list();
          const backup = out.providers.find(item => item.provider_name === 'codex').profiles.find(item => item.profile_name === 'backup');
          backup.status = 'token_expired'; backup.error_kind = 'token_expired'; backup.needs_login = true;
          return out;
        };
        const switcher = window.__source.switcher.bind(window.__source);
        window.__source.switcher = async () => ({ ...(await switcher()), eligibility: [{ tool: 'codex', eligible: false, reason: 'Waiting for a free seat' }, { tool: 'claude', eligible: true }] });
        await window.__usages.load();
      });
      const disabledSwitch = `${cardOf('codex')} .usages-b-profile[data-profile=backup] .usages-b-switch`;
      assert.equal(await page.$eval(disabledSwitch, el => el.disabled), true, 'the ineligible switch is disabled');
      assert.equal(await page.$eval(disabledSwitch, el => el.title), 'Waiting for a free seat', 'a disabled switch keeps the disabled reason as its label');
      await click(page, disabledSwitch);
      await settle(page);
      assert.equal(await calls(page, 'use'), 0, 'a disabled switch sends nothing');
      assert.equal(await page.$('#app-dialog'), null, 'a disabled switch opens no dialog');
      await page.close();
    }
    // An expired access token alone does not offer Install anyway: a usable refresh token keeps the ordinary
    // switch, refresh_failed keeps it too, and expiring/expired warnings are not a login need.
    for (const scenario of [
      { name: 'expired access token with a usable refresh token', expired: true, alerts: [] },
      { name: 'refresh_failed with an expired access token', expired: true, alerts: [{ kind: 'refresh_failed', tool: 'codex', profile: 'backup', role: 'store', message: 'Refreshing keeps failing' }] },
      { name: 'expiring and plain expired warnings', expired: false, alerts: [
        { kind: 'expiring', tool: 'codex', profile: 'main', role: 'store', message: 'Expires soon' },
        { kind: 'expired', tool: 'claude', profile: 'local', role: 'store', message: 'Expired' },
      ] },
    ]) {
      const page = await mount({ load: false });
      await page.evaluate(async scenario => {
        const list = window.__source.list.bind(window.__source);
        window.__source.list = async () => {
          const out = await list();
          if (scenario.expired) {
            const backup = out.providers.find(item => item.provider_name === 'codex').profiles.find(item => item.profile_name === 'backup');
            backup.status = 'token_expired'; backup.error_kind = 'token_expired'; backup.needs_login = false;
          }
          return { ...out, credential_alerts: scenario.alerts };
        };
        await window.__usages.load();
      }, scenario);
      assert.equal(await page.$(`${cardOf('codex')} .usages-b-install-anyway`), null, `${scenario.name} does not offer Install anyway`);
      await page.close();
    }
    // Settings refetches both the usage cards and switcher list after its own
    // removal, and after the live event for a CLI removal in another process.
    for (const external of [false, true]) {
      const page = await mount();
      await page.evaluate(() => {
        let removed = false;
        const list = window.__source.list.bind(window.__source);
        const switcher = window.__source.switcher.bind(window.__source);
        window.__source.list = async () => {
          const out = await list();
          if (removed) out.providers.find(item => item.provider_name === 'codex').profiles = out.providers.find(item => item.provider_name === 'codex').profiles.filter(item => item.profile_name !== 'backup');
          return out;
        };
        window.__source.switcher = async () => {
          const out = await switcher();
          if (removed) out.profiles = out.profiles.filter(item => item.tool !== 'codex' || item.name !== 'backup');
          return out;
        };
        window.__source.remove = async (tool, name) => { window.__calls.push(['remove', tool, name]); removed = true; };
        window.__removeOutsidePage = () => { removed = true; window.__usages.changed(); };
      });
      if (external) await page.evaluate(() => window.__removeOutsidePage());
      else {
        await manage(page, 'codex');
        await click(page, `${cardOf('codex')} .usages-b-profile[data-profile=backup] .usages-b-remove`);
        await dialog(page);
        await click(page, '#app-dialog .app-dialog-ok');
      }
      await page.waitForFunction(() => ![...document.querySelectorAll('[data-provider="codex"] .switcher-tile-name')].some(node => node.textContent === 'backup'));
      assert.equal(await page.evaluate(() => window.__usages.store.switcher.value.profiles.some(item => item.tool === 'codex' && item.name === 'backup')), false);
      if (!external) assert.deepEqual(await page.evaluate(() => window.__calls.find(call => call[0] === 'remove')), ['remove', 'codex', 'backup']);
      await page.close();
    }

    // A removal the server refuses shows its reason on that profile's row (a banner that stays), not only in the page's small error line; the
    // profile stays listed, and the next try clears the banner.
    {
      const page = await mount();
      await page.evaluate(() => {
        window.__refuse = true;
        window.__source.remove = async (tool, name) => { window.__calls.push(['remove', tool, name]); if (window.__refuse) { const error = new Error('background token refresh in progress'); error.status = 409; throw error; } };
      });
      await manage(page, 'codex');
      const row = `${cardOf('codex')} .usages-b-profile[data-profile=backup]`;
      assert.deepEqual(await page.$eval(`${row} .usages-b-remove`, node => [node.getAttribute('aria-label'), node.title, node.className.includes('btn-danger'), node.querySelector('.icon-mask').className]), ['Delete profile', 'Delete profile', true, 'icon-mask icon-mask-trash'], 'the card keeps its labelled Delete');
      await click(page, `${row} .usages-b-remove`);
      await dialog(page);
      await click(page, '#app-dialog .app-dialog-ok');
      await page.waitForSelector(`${row} .usages-b-status`);
      assert.equal(await page.$eval(`${row} .usages-b-status`, node => node.textContent), 'Could not delete: background token refresh in progress');
      await page.evaluate(() => { window.__refuse = false; });
      await click(page, `${row} .usages-b-remove`);
      await dialog(page);
      await click(page, '#app-dialog .app-dialog-ok');
      await page.waitForFunction(() => !document.body.textContent.includes('Could not delete'));
      await page.close();
    }

    // Two reads answered out of order: the later request's answer is the one drawn.
    {
      const page = await mount({ held: ['list'] , load: false });
      await page.evaluate(() => { window.__usages.load(); window.__usages.load(); });
      await page.waitForFunction(() => window.__waiting.list?.length === 2);
      await page.evaluate(() => { window.__source.preferences.percent_display = 'used'; window.__release('list'); }); // the first read
      await settle(page);
      assert.equal(await page.evaluate(() => document.querySelectorAll('#usages-list .usages-b-tile').length), 0, 'a read superseded by a later one draws nothing, even answered first');
      await page.evaluate(() => window.__release('list'));
      await page.waitForFunction(() => document.querySelectorAll('#usages-list .usages-b-tile').length === 5);
      await page.close();
    }
    // A push from the event stream: applied at once, held while a field has focus (and applied when focus leaves), and held while a read runs.
    {
      const page = await mount();
      const reads = () => calls(page, 'list');
      let before = await reads();
      await page.evaluate(() => { window.__section = document.querySelector('#settings-usages'); window.__usages.store.isShown = () => true; window.__usages.changed(); });
      await page.waitForFunction(before => window.__calls.filter(call => call[0] === 'list').length > before, {}, before);
      before = await reads();
      await page.focus('#usage-refresh-interval');
      await page.evaluate(() => window.__usages.changed());
      await settle(page);
      assert.equal(await reads(), before, 'a push while a field has focus waits');
      await page.evaluate(() => document.activeElement.blur());
      await page.waitForFunction(before => window.__calls.filter(call => call[0] === 'list').length > before, {}, before);
      await page.close();
      const slow = await mount({ held: ['list'], load: false });
      await slow.evaluate(() => { window.__usages.store.isShown = () => true; window.__usages.changed(); });
      await slow.waitForFunction(() => window.__waiting.list?.length === 1);
      await slow.evaluate(() => { window.__usages.changed(); window.__usages.changed(); });
      await settle(slow);
      assert.equal(await calls(slow, 'list'), 1, 'pushes during a read are not read again one by one');
      await slow.evaluate(() => window.__release('list'));
      await slow.waitForFunction(() => window.__calls.filter(call => call[0] === 'list').length === 2);
      await slow.close();
      const hidden = await mount();
      await hidden.evaluate(() => { window.__usages.store.isShown = () => false; });
      const seen = await calls(hidden, 'list');
      await hidden.evaluate(() => window.__usages.changed());
      await settle(hidden);
      assert.equal(await calls(hidden, 'list'), seen, 'a push while the section is not shown reads nothing');
      await hidden.close();
    }
    // The settings form saves what is typed; a refresh answered "too soon" says when to try again.
    {
      const page = await mount();
      await page.$eval('#usage-refresh-interval', el => { el.value = '90'; });
      await page.select('#usage-percent-display', 'used');
      await click(page, '.usage-config-controls .settings-actions .btn-primary');
      await page.waitForFunction(() => window.__calls.some(call => call[0] === 'settings'));
      assert.deepEqual(await page.evaluate(() => window.__calls.find(call => call[0] === 'settings')[1]), { refresh_interval_sec: 90, percent_display: 'used', alert_warning_remaining: 20, alert_critical_remaining: 10 });
      await page.waitForFunction(() => document.querySelector('#usage-percent-display').value === 'used');
      await page.evaluate(() => { window.__source.refresh = async () => { const error = new Error('x'); error.status = 429; error.retryAfter = 30; throw error; }; });
      await click(page, '.usage-config-controls .settings-actions .btn:not(.btn-primary)');
      await page.waitForFunction(() => document.querySelector('#usages-error').textContent === 'Refreshed moments ago; try again in 30s');
      await page.close();
    }
    // Token auto-refresh and warm-up: the switch reads again until the server has converted the logins; warm-up shows its schedule only when scheduled.
    {
      const page = await mount();
      assert.deepEqual(await page.evaluate(() => [document.querySelector('#usage-token-auto-refresh').checked, [...document.querySelectorAll('.usage-token-state')].map(node => node.textContent), document.querySelector('#usage-warmup-schedule')]), [false, ['Claude: off', 'Codex: off'], null]);
      await page.evaluate(() => {
        const settings = window.__source.settings.bind(window.__source);
        window.__source.settings = async body => { await settings(body); if ('token_auto_refresh' in body) window.__pending = 2; return window.__source.list(); };
        const list = window.__source.list.bind(window.__source);
        window.__source.list = async () => { const answer = await list(); if (window.__pending > 0 && answer.settings.token_auto_refresh) { window.__pending--; answer.settings.token_auto_refresh_state = { claude: { status: 'pending' }, codex: { status: 'pending' } }; } return answer; };
      });
      await page.$eval('#usage-token-auto-refresh', el => el.click());
      await page.waitForFunction(() => [...document.querySelectorAll('.usage-token-state')].map(node => node.textContent).join() === 'Claude: pending,Codex: pending');
      await page.waitForFunction(() => [...document.querySelectorAll('.usage-token-state')].map(node => node.textContent).join() === 'Claude: migrated,Codex: waiting: codex is running', { timeout: 20000 }).catch(async () => { throw new Error(`not settled: ${await page.$$eval('.usage-token-state', nodes => nodes.map(node => node.textContent))}`); });
      await page.select('#usage-warmup-mode', 'scheduled');
      await page.waitForFunction(() => document.querySelector('#usage-warmup-schedule'));
      assert.deepEqual(await page.evaluate(() => window.__calls.filter(call => call[0] === 'settings').at(-1)[1]), { warmup_mode: 'scheduled', warmup_schedule: '0 9 * * *' });
      await page.close();
    }
    // GitHub sign-in: the code and link show while it waits, a pending answer polls again, success clears it, and destroy stops the polling.
    {
      const page = await mount();
      await page.evaluate(() => {
        window.__polls = 0;
        window.__source.copilotPoll = async () => { window.__polls++; return window.__polls < 2 ? { status: 'pending', interval: 1 } : { status: 'success' }; };
      });
      await manage(page, 'github-copilot');
      await page.$eval(`${cardOf('github-copilot')} input[type=url]`, node => { node.value = 'https://github.example.test'; node.dispatchEvent(new Event('input', { bubbles: true })); });
      await click(page, `${cardOf('github-copilot')} .btn-primary`);
      await page.waitForFunction(() => document.querySelector('.usage-copilot-flow span'));
      assert.deepEqual(await page.evaluate(() => [window.__usages.store.drafts.copilotHost, document.querySelector('[data-provider=github-copilot] input[type=url]').value]),
        ['https://github.example.test', 'https://github.example.test'], 'sign-in keeps the host draft while polling');
      assert.deepEqual(await page.evaluate(() => [document.querySelector('.usage-copilot-flow span').textContent, document.querySelector('.usage-copilot-flow a').href, document.querySelector('.usage-copilot-flow a').rel]), ['Code: ABCD-1234 · pending', 'https://github.com/login/device', 'noopener noreferrer']);
      await page.waitForFunction(() => !document.querySelector('.usage-copilot-flow span'), { timeout: 8000 });
      assert.equal(await page.evaluate(() => window.__polls), 2);
      assert.equal(await page.evaluate(() => window.__usages.store.drafts.copilotHost), undefined, 'success clears the host draft');
      await page.evaluate(() => { window.__polls = 0; window.__source.copilotPoll = async () => { window.__polls++; return { status: 'pending', interval: 1 }; }; });
      await manage(page, 'github-copilot');
      await click(page, `${cardOf('github-copilot')} .btn-primary`);
      await page.waitForFunction(() => window.__polls === 1);
      await page.evaluate(() => window.__usages.destroy());
      await rootedEvaluate(page, () => new Promise(resolve => setTimeout(resolve, 1500)));
      assert.equal(await page.evaluate(() => window.__polls), 1, 'a destroyed page stops polling');
      await page.close();
    }
    // Signing out clears a saved Copilot host draft after the request succeeds.
    {
      const page = await mount();
      await page.evaluate(async () => { window.__source.flags['github-copilot'].token_configured = true; await window.__usages.load(); });
      await manage(page, 'github-copilot');
      await page.$eval(`${cardOf('github-copilot')} input[type=url]`, node => { node.value = 'https://github.example.test'; node.dispatchEvent(new Event('input', { bubbles: true })); });
      await click(page, `${cardOf('github-copilot')} .usage-provider-actions button:not(.btn-primary)`);
      await page.waitForFunction(() => window.__calls.some(call => call[0] === 'copilotLogout') && window.__usages.store.drafts.copilotHost === undefined);
      assert.equal(await page.evaluate(() => window.__usages.store.drafts.copilotHost), undefined, 'sign-out clears the host draft');
      await page.close();
    }
    // A verification address that is not https is shown as no link at all.
    for (const address of ['javascript:alert(1)', 'http://github.com/login/device', 'https://user:pw@github.com/login/device']) {
      const page = await mount();
      await page.evaluate(uri => {
        window.__source.copilotStart = async () => ({ flow_id: 'mock-flow', user_code: 'ABCD-1234', verification_uri: uri, interval: 60, expires_at: new Date(Date.now() + 600000).toISOString() });
        window.__source.copilotPoll = async () => ({ status: 'pending', interval: 60 });
      }, address);
      await manage(page, 'github-copilot');
      await click(page, `${cardOf('github-copilot')} .btn-primary`);
      await page.waitForFunction(() => document.querySelector('.usage-copilot-flow span'));
      assert.equal(await page.evaluate(() => document.querySelector('.usage-copilot-flow a')), null, `${address} became a link`);
      await page.close();
    }
    // GitHub sign-in started and the page destroyed before the start is answered: nothing is drawn and no poll is sent.
    {
      const page = await mount({ held: ['copilotStart'] });
      await manage(page, 'github-copilot');
      await click(page, `${cardOf('github-copilot')} .btn-primary`);
      await page.waitForFunction(() => window.__waiting.copilotStart?.length === 1);
      await page.evaluate(() => window.__usages.destroy());
      const reads = await calls(page, 'list');
      await page.evaluate(() => window.__release('copilotStart'));
      await rootedEvaluate(page, () => new Promise(resolve => setTimeout(resolve, 300)));
      assert.deepEqual(await page.evaluate(() => [window.__calls.filter(call => call[0] === 'copilotPoll').length, document.querySelector('.usage-copilot-flow')?.children.length ?? 0]), [0, 0], 'a start answered after destroy sends no poll and draws no code');
      assert.equal(await calls(page, 'list'), reads, 'and reads nothing');
      await page.close();
    }
    // Any write answered after the page is destroyed is not followed by a read (the page's own reads are counted: the mock's own answer
    // to a save is a read of its own), and the token auto-refresh switch sends nothing more.
    {
      const counted = page => page.evaluate(() => { const store = window.__usages.store, load = store.load.bind(store); window.__loads = 0; store.load = () => { window.__loads++; return load(); }; });
      const page = await mount({ held: ['settings'] });
      await counted(page);
      await click(page, '.usage-config-controls .settings-actions .btn-primary');
      await page.waitForFunction(() => window.__waiting.settings?.length === 1);
      await page.evaluate(() => { window.__usages.destroy(); window.__release('settings'); });
      await rootedEvaluate(page, () => new Promise(resolve => setTimeout(resolve, 300)));
      assert.equal(await page.evaluate(() => window.__loads), 0, 'a save answered after destroy reads nothing');
      await page.close();
      const token = await mount({ held: ['settings'] });
      await counted(token);
      await token.$eval('#usage-token-auto-refresh', el => el.click());
      await token.waitForFunction(() => window.__waiting.settings?.length === 1);
      await token.evaluate(() => { window.__usages.destroy(); window.__release('settings'); });
      await rootedEvaluate(token, () => new Promise(resolve => setTimeout(resolve, 300)));
      assert.equal(await token.evaluate(() => window.__loads), 0, 'a token auto-refresh save answered after destroy reads nothing');
      await token.close();
    }
    // Credential alerts: the owner sees the server's sentences (one line each, the kind only as a class), others see none.
    {
      const page = await mount();
      assert.equal(await page.evaluate(() => document.querySelectorAll('.usage-credential-alerts').length), 0, 'no alert while the server has none');
      await page.evaluate(async () => { window.__source.preferences.token_auto_refresh = true; await window.__usages.load(); });
      assert.deepEqual(await page.evaluate(() => { const box = document.querySelector('.usage-credential-alerts'); return [box.getAttribute('role'), [...box.children].map(p => [p.className, p.textContent])]; }),
        ['alert', [['usage-credential-alert usage-credential-alert-expiring', 'claude live: the access token expires in 4 min.']]]);
      // Refresher conflicts of several tools are one alert in plain words with the paths folded under Details, in a neutral style (an error is red; this is information).
      await page.evaluate(async () => {
        const list = window.__source.list.bind(window.__source);
        window.__source.list = async () => { const out = await list(); out.credential_alerts = [...(out.credential_alerts || []),
          { kind: 'refresher_conflict', message: 'claude: another token refresher may own the same live credentials: /h/.aimebu/switcher; this tool will not refresh' },
          { kind: 'refresher_conflict', message: 'codex: another token refresher may own the same live credentials: /h/.aimebu/switcher; this tool will not refresh' }]; return out; };
        await window.__usages.load();
      });
      assert.deepEqual(await page.evaluate(() => { const box = document.querySelector('.usage-credential-alerts'), conflict = box.querySelector('.usage-credential-alert-refresher_conflict');
        return { alerts: box.children.length, text: conflict.querySelector(':scope > p').textContent.slice(0, 60), details: conflict.querySelector('details > summary').textContent, lines: conflict.querySelectorAll('details p').length, pathInSentence: /\/h\/\.aimebu/.test(conflict.querySelector(':scope > p').textContent),
          neutral: getComputedStyle(conflict).color === getComputedStyle(document.querySelector('.usage-credential-alert-expiring')).color ? 'same as an error' : 'differs from an error', bar: getComputedStyle(conflict).borderLeftColor !== getComputedStyle(document.querySelector('.usage-credential-alert-expiring')).borderLeftColor }; }),
        { alerts: 2, text: 'Token refresh is paused for claude, codex: another aimebu (v', details: 'Details', lines: 2, pathInSentence: false, neutral: 'differs from an error', bar: true });
      await page.close();
      const other = await mount({ owner: false });
      await other.evaluate(async () => { window.__source.preferences.token_auto_refresh = true; await window.__usages.load(); });
      assert.equal(await other.evaluate(() => document.querySelectorAll('.usage-credential-alerts').length), 0);
      await other.close();
    }
    // The owner signs out and an admin signs in on the same tab: nothing of the owner's snapshot (e-mails, alerts, profiles, the switcher and its blocks) is left in the page,
    // even when the admin's own read fails with something other than a 403.
    {
      const page = await mount();
      await page.evaluate(async () => { window.__source.preferences.token_auto_refresh = true; await window.__usages.load(); });
      assert.deepEqual(await page.evaluate(() => ({ visible: document.querySelector('.usages-page').textContent.includes('main@example.test'), tooltip: document.querySelector('.usages-b-profile[data-profile=main] .switcher-tile-plan').title })),
        { visible: false, tooltip: 'Pro · main@example.test' }, 'the owner sees the e-mail only in the plan tooltip');
      await page.evaluate(() => { window.__source.list = async () => { throw new Error('boom'); }; window.__usages.setOwner(false); window.__usages.forget(); });
      await settle(page);
      assert.deepEqual(await page.evaluate(() => { const text = document.querySelector('.usages-page').textContent; return { email: text.includes('main@example.test'), alerts: document.querySelectorAll('.usage-credential-alert').length, cards: document.querySelectorAll('#usages-list .usages-b-tile').length, switcher: !!document.querySelector('#usages-switcher'), plans: /Pro\b/.test(text) }; }),
        { email: false, alerts: 0, cards: 0, switcher: false, plans: false });
      await page.close();
    }
    // A read of the default daily limits that is still out when the page forgets its data (a sign-out) draws nothing when it answers, and nor does a save.
    {
      const page = await mount();
      const result = await rootedEvaluate(page, async () => {
        const { LimitDefaultStore } = await import('/js/pages/usages/limit-default.js');
        let release; const held = new Promise(resolve => { release = resolve; });
        const store = new LimitDefaultStore({ send: async (path, options) => { await held; return { daily_cost_cap: 5, daily_turn_cap: null, can_edit: true, ...(options?.body || {}) }; } });
        const read = store.sync(), write = store.save({ daily_cost_cap: 9, daily_turn_cap: 1 });
        store.forget();
        release(); await read; await write.catch(() => {});
        return [store.state.value, store.saved.value];
      });
      assert.deepEqual(result, [null, ''], 'an answer that arrives after the page forgot its data draws nothing');
      await page.close();
    }
    // Data older than twice the refresh interval is drawn grey and says how old it is, with a Refresh for the owner (an admin has none); fresh data does neither.
    {
      for (const owner of [true, false]) {
        const page = await mount({ owner });
        await page.evaluate(async () => {
          const list = window.__source.list.bind(window.__source);
          window.__source.list = async () => { const out = await list(); out.providers[0].profiles[0].last_refresh_at = new Date(Date.now() - 2 * 86400000).toISOString(); return out; };
          await window.__usages.load();
        });
        const view = await page.evaluate(() => ({ stale: document.querySelectorAll('.usages-b-profile.is-stale').length, fresh: document.querySelectorAll('.usages-b-profile:not(.is-stale)').length > 0, text: document.querySelector('.usages-stale-line')?.textContent.replace(/\s+/g, ' ').trim(),
          refresh: !!document.querySelector('.usages-stale-line .usages-b-refresh'), color: getComputedStyle(document.querySelector('.usages-b-profile.is-stale .usages-progress span')).backgroundColor }));
        assert.deepEqual([view.stale, view.fresh, view.text, view.refresh], [1, true, owner ? 'Stale, last update 2d ago' : 'Stale, last update 2d ago', owner], `${owner ? 'owner' : 'admin'}: ${JSON.stringify(view)}`);
        const look = await page.evaluate(() => {
          const color = value => { const probe = document.createElement('i'); probe.style.color = value; document.body.append(probe); const out = getComputedStyle(probe).color; probe.remove(); return out; };
          const card = document.querySelector('.usages-b-profile.is-stale'), fresh = document.querySelector('.usages-b-profile:not(.is-stale)');
          return { fill: getComputedStyle(card.querySelector('.usages-progress span')).backgroundColor, muted: color(getComputedStyle(document.documentElement).getPropertyValue('--text-muted').trim()), freshFill: getComputedStyle(fresh.querySelector('.usages-progress span')).backgroundColor,
            pace: card.querySelectorAll('.usages-pace-text, .usages-pace-tick').length, reset: [...card.querySelectorAll('.usages-window-meta span')].map(node => node.textContent) };
        });
        assert.equal(look.fill, look.muted, `a stale card's bars are the muted grey: ${JSON.stringify(look)}`);
        assert.notEqual(look.freshFill, look.muted, 'a fresh card keeps its colour');
        assert.equal(look.pace, 0, 'a stale card claims no pace');
        assert.ok(look.reset.every(text => /^(Reset passed|Resets .+)$/.test(text) && !/ in /.test(text)), `a stale card's reset is a fact, not a countdown: ${JSON.stringify(look.reset)}`);
        if (owner) {
          const before = await calls(page, 'refresh');
          await click(page, '.usages-stale-line .usages-b-refresh'); await settle(page);
          assert.equal(await calls(page, 'refresh'), before + 1, 'the stale card refreshes its provider');
        }
        await page.close();
      }
    }
    // A stale profile says why it is not refreshing: a backoff names the retry time (local), a failed fetch has the error in the tooltip, an admin has no error text.
    {
      const cases = [
        { name: 'backoff', patch: { status: 'backing_off', error_kind: 'rate_limited', retry_at: '2026-05-01T16:06:00Z', error: 'Usage endpoint failed; retrying after 16:06 UTC (Claude usage endpoint returned HTTP 429.)' }, owner: /^Stale, last update 2d ago · Rate limited by the provider, retrying at \d{1,2}:\d{2}/, admin: /^Stale, last update 2d ago · Rate limited by the provider, retrying at \d{1,2}:\d{2}/ },
        { name: 'http 429', patch: { status: 'fetch_error', error_kind: 'rate_limited', error: 'Claude usage endpoint returned HTTP 429.' }, owner: /· Rate limited by the provider$/, admin: /^Stale, last update 2d ago · Rate limited by the provider$/ },
        { name: 'http 429 detail', patch: { status: 'backing_off', error_kind: 'rate_limited', error_detail: { fields: { 'claude.http_status': 'http_429' } } }, owner: /· Rate limited by the provider \(HTTP 429\)$/, admin: /^Stale, last update 2d ago · Rate limited by the provider \(HTTP 429\)$/ },
        { name: 'fetch_error', patch: { status: 'fetch_error', error_kind: 'fetch_failed', error: 'connection reset' }, owner: /· Last fetch failed$/, admin: /· Last fetch failed$/ },
        { name: 'token_expired', patch: { status: 'token_expired', error_kind: 'token_expired' }, owner: /^Stale, last update 2d ago$/, admin: /^Stale, last update 2d ago$/ },
      ];
      for (const owner of [true, false]) for (const c of cases) {
        const page = await mount({ owner });
        await page.evaluate(async ({ patch, owner }) => {
          const list = window.__source.list.bind(window.__source);
          window.__source.list = async () => {
            const out = await list(); const profile = out.providers[0].profiles[0];
            profile.last_refresh_at = new Date(Date.now() - 2 * 86400000).toISOString(); Object.assign(profile, patch);
            if (!owner) delete profile.error;
            return out;
          };
          await window.__usages.load();
        }, { patch: c.patch, owner });
        const view = await page.evaluate(() => { const node = document.querySelector('.usages-stale-line'); return { text: node?.textContent.replace(/\s+/g, ' ').trim(), title: node?.title }; });
        assert.match(view.text, owner ? c.owner : c.admin, `${c.name} ${owner ? 'owner' : 'admin'}: ${JSON.stringify(view)}`);
        if (owner && c.name === 'fetch_error') assert.equal(view.title, 'connection reset', 'the error is the tooltip');
        if (!owner) assert.equal(view.title, '', `${c.name}: an admin has no error text`);
        await page.close();
      }
    }
    // The backing-off label names its cause even while the last snapshot is young enough that the stale line is hidden: the status line carries
    // the cause, the HTTP status the provider reported and the next try.
    {
      const page = await mount();
      await page.evaluate(async () => {
        const list = window.__source.list.bind(window.__source);
        window.__source.list = async () => {
          const out = await list(); const profile = out.providers[0].profiles[0];
          profile.last_refresh_at = new Date(Date.now() - 30 * 1000).toISOString();
          Object.assign(profile, { status: 'backing_off', stale: true, error_kind: 'fetch_failed', retry_at: new Date(Date.now() + 120000).toISOString(), error_detail: { fields: { 'claude.http_status': 'http_503' } } });
          return out;
        };
        await window.__usages.load();
      });
      const view = await page.evaluate(() => ({ status: document.querySelector('.usages-error-line')?.textContent.replace(/\s+/g, ' ').trim(), stale: document.querySelector('.usages-stale-line')?.textContent.replace(/\s+/g, ' ').trim() }));
      assert.match(view.status, /^backing off: Last fetch failed \(HTTP 503\), retrying at \d{1,2}:\d{2}/, `the backing-off label names the cause: ${JSON.stringify(view)}`);
      assert.ok(!/HTTP 503/.test(view.stale || ''), `the stale line stays hidden while the snapshot is young: ${JSON.stringify(view)}`);
      await page.close();
    }
    // Disabling the account switcher is a danger button at the bottom of the page behind a confirm, and Enable is the one primary button at the top of a disabled one.
    {
      const page = await mount();
      assert.deepEqual(await page.evaluate(() => ({ last: document.querySelector('#usages-switcher').lastElementChild.className, danger: document.querySelector('#usage-switcher-disable').classList.contains('btn-danger'),
        primaries: [...document.querySelectorAll('#usages-switcher .btn-primary')].map(node => node.textContent) })), { last: 'settings-actions usage-switcher-danger', danger: true, primaries: ['Save usage settings'] });
      await click(page, '#usage-switcher-disable');
      await dialog(page);
      await click(page, '#app-dialog .app-dialog-cancel'); await settle(page);
      assert.equal(await calls(page, 'enable'), 0, 'declining the confirm disables nothing');
      await click(page, '#usage-switcher-disable');
      await dialog(page);
      await click(page, '#app-dialog .app-dialog-ok'); await settle(page);
      assert.equal(await calls(page, 'enable'), 1, 'confirming disables it');
      assert.deepEqual(await page.evaluate(() => ({ enable: document.querySelector('#usage-switcher-enable')?.classList.contains('btn-primary'), disable: !!document.querySelector('#usage-switcher-disable') })), { enable: true, disable: false });
      await page.close();
    }
    // Mistral and Ollama credentials: what is typed is sent, and clearing appears once something is stored.
    {
      const page = await mount();
      await manage(page, 'mistral');
      await page.$eval(`${cardOf('mistral')} textarea`, el => { el.value = 'cookie=1'; });
      await click(page, `${cardOf('mistral')} .btn-primary`);
      await page.waitForFunction(() => window.__calls.some(call => call[0] === 'mistral'));
      assert.deepEqual(await page.evaluate(() => window.__calls.find(call => call[0] === 'mistral')), ['mistral', 'cookie=1']);
      await page.waitForFunction(() => [...document.querySelectorAll('[data-provider=mistral] button')].some(button => button.textContent === 'Clear cookie'));
      await manage(page, 'ollama-cloud');
      await page.select(`${cardOf('ollama-cloud')} select`, 'api_key');
      // A refresh of the panel between choosing and saving (a live push, another provider's save) rebuilds the form, and the rebuilt form
      // keeps the mode the person chose instead of the stored one.
      const reads = await calls(page, 'list');
      await page.evaluate(() => window.__usages.load());
      await page.waitForFunction(reads => window.__calls.filter(call => call[0] === 'list').length > reads, {}, reads);
      assert.equal(await page.$eval(`${cardOf('ollama-cloud')} select`, el => el.value), 'api_key', 'a refresh put the stored mode back over the chosen one');
      await page.$eval(`${cardOf('ollama-cloud')} input[type=password]`, el => { el.value = 'sk-1'; });
      await click(page, `${cardOf('ollama-cloud')} .btn-primary`);
      await page.waitForFunction(() => window.__calls.some(call => call[0] === 'ollama'));
      assert.deepEqual(await page.evaluate(() => window.__calls.find(call => call[0] === 'ollama')[1]), { auth_mode: 'api_key', api_key: 'sk-1' });
      await page.close();
    }
    // Moving a provider in the order redraws the list in place: the moved card stays where it was pressed (the section scrolls only by the
    // move, never to the top), the card stays on screen, and the pressed button keeps working, so the order can be walked click by click.
    {
      const page = await mount();
      const under = (direction, offset) => page.evaluate((direction, offset) => {
        const section = document.querySelector('#settings-usages'), scroller = section.closest('.settings-body'), card = section.querySelector('[data-provider="claude-code"]'); // the dialog body scrolls the section
        scroller.scrollTop += card.getBoundingClientRect().top - scroller.getBoundingClientRect().top - offset;
        const button = [...card.querySelectorAll('.usages-b-manage-row button')].find(node => (node.getAttribute('aria-label') || '').endsWith(direction));
        const box = button.getBoundingClientRect();
        return { x: box.x + box.width / 2, y: box.y + box.height / 2 };
      }, direction, offset);
      const drawn = () => page.evaluate(() => {
        const section = document.querySelector('#settings-usages'), scroller = section.closest('.settings-body'), card = section.querySelector('[data-provider="claude-code"]');
        const box = card.getBoundingClientRect(), frame = scroller.getBoundingClientRect();
        return { order: [...section.querySelectorAll('.usages-b-tile')].map(item => item.dataset.provider), top: Math.round(box.top - frame.top), scrollTop: scroller.scrollTop, inView: box.top >= frame.top && box.bottom <= frame.bottom, focus: document.activeElement?.getAttribute('aria-label') || document.activeElement?.tagName };
      });
      await manage(page, 'claude-code');
      const at = await under('up', 40);
      const before = await drawn();
      await page.mouse.click(at.x, at.y);
      await page.waitForFunction(() => document.querySelector('#usages-list .usages-b-tile')?.dataset.provider === 'claude-code');
      await settle(page);
      assert.deepEqual(await page.evaluate(() => window.__calls.find(call => call[0] === 'settings')), ['settings', { provider_order: ['claude-code', 'codex', 'github-copilot', 'mistral', 'ollama-cloud'] }]);
      const after = await drawn();
      assert.deepEqual(after.order, ['claude-code', 'codex', 'github-copilot', 'mistral', 'ollama-cloud']);
      assert.equal(after.inView, true, 'the moved card is still on screen ' + JSON.stringify([before, after]));
      assert.ok(Math.abs(after.top - before.top) <= 2, `the moved card stays where it was pressed, the scroll never jumps to the top (top ${before.top} -> ${after.top}, scrollTop ${before.scrollTop} -> ${after.scrollTop})`);
      // Moving it back: the same gesture keeps working, and focus stays on the pressed button.
      const back = await under('down', 40);
      await page.mouse.click(back.x, back.y);
      await page.waitForFunction(() => document.querySelector('#usages-list .usages-b-tile')?.dataset.provider === 'codex');
      await settle(page);
      const restored = await drawn();
      assert.deepEqual(restored.order, ['codex', 'claude-code', 'github-copilot', 'mistral', 'ollama-cloud']);
      assert.equal(restored.focus, 'Move Claude Code down', 'focus stays on the pressed button, so repeated clicks keep working');
      await page.close();
    }
    // An answer arriving after the page is destroyed draws nothing and starts nothing.
    {
      const page = await mount({ held: ['list'], load: false });
      await page.evaluate(() => { window.__usages.load(); });
      await page.waitForFunction(() => window.__waiting.list?.length === 1);
      await page.evaluate(() => window.__usages.destroy());
      await page.evaluate(() => window.__release('list'));
      await settle(page);
      assert.deepEqual(await page.evaluate(() => [document.querySelectorAll('#usages-list *').length, window.__synced]), [0, 0]);
      await page.close();
    }
    // Destroyed while the automatic-switching read is held: releasing it starts no limit-guard read, and the default limits are not read.
    {
      const page = await mount({ load: false, holdQuota: true });
      await page.evaluate(() => { window.__usages.load(); });
      await page.waitForFunction(() => window.__reads.quota === 1);
      await page.evaluate(() => window.__usages.destroy());
      await page.evaluate(() => { window.__quotaRelease(); window.__reads.fetch = 0; window.__usages.syncDefault(); window.__usages.load(); });
      await settle(page);
      assert.deepEqual(await page.evaluate(() => [window.__reads.guard, window.__reads.quota, window.__reads.fetch, window.__calls.filter(call => call[0] === 'list').length]), [0, 1, 0, 1], 'a destroyed page sends no further reads');
      await page.close();
    }
    assert.deepEqual(errors, [], 'no page errors');
    console.log('usages page tests passed');
  } finally {
    await browser.close();
    server.close();
  }
}

main().catch(error => { console.error(error); process.exit(1); });
