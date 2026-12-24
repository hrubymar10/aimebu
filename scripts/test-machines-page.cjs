// Settings -> Machines and its pairing dialog in Chromium, with every request held until the test answers it (or answered by a rule).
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
<body><dialog id="settings-dialog" open><section id="settings-machines" class="settings-section active"></section></dialog>
<dialog id="machine-pair-dialog" class="dialog-card" aria-labelledby="machine-pair-title"></dialog></body></html>`;
const types = { '.js': 'text/javascript', '.mjs': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml', '.png': 'image/png' };
const server = http.createServer((req, res) => {
  const url = new URL(req.url, 'http://x');
  if (url.pathname === '/fixture.html') { res.writeHead(200, { 'Content-Type': 'text/html' }); res.end(fixture); return; }
  const file = path.join(root, url.pathname);
  if (!file.startsWith(root) || !fs.existsSync(file) || fs.statSync(file).isDirectory()) { res.writeHead(404); res.end(); return; }
  res.writeHead(200, { 'Content-Type': types[path.extname(file)] || 'application/octet-stream' }); res.end(fs.readFileSync(file));
});

const host = { id: 'mch_host', name: 'This computer', is_host: true, approved: true, connected: true, supervisor_version: '1.2' };
const pending = { id: 'mch_new', name: 'Laptop', approved: false, redeemed_from: '203.0.113.7:51515', key_fingerprint: 'a1b2c3d4e5f60718' };
const away = { id: 'mch_away', name: 'Box', approved: true, connected: false, last_seen: '2026-02-03T04:05:06Z' };
const old = { id: 'mch_old', name: 'Old', approved: true, revoked_at: '2026-01-01T00:00:00Z' };
const MACHINES = 'GET /api/machines';

// fetch is held unless a rule answers it: a rule is a body, or { status, body }.
function installFetch(auto) {
  window.__requests = []; window.__auto = auto;
  window.fetch = (input, options = {}) => new Promise(resolve => {
    const request = { path: String(input), method: options.method || 'GET', body: options.body ? JSON.parse(options.body) : undefined, answered: false };
    request.answer = (status, body) => { request.answered = true; resolve(new Response(status === 204 ? null : JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })); };
    window.__requests.push(request);
    const rule = window.__auto[`${request.method} ${request.path}`];
    if (rule) request.answer(rule.status || 200, rule.status ? rule.body : rule);
    else if (request.method === 'GET' && request.path === '/api/machines/mch_host/instances') request.answer(200, { instances: [] });
    else if (request.method === 'GET' && request.path === '/api/disk/settings') request.answer(200, { notice: { unit: 'percent_used', value: 85 }, refusal: { unit: 'gib_free', value: 3 } });
  });
  window.__answer = (index, status, body) => window.__requests[index].answer(status, body);
}

async function main() {
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  const origin = `http://127.0.0.1:${server.address().port}`;
  const browser = await puppeteer.launch({ executablePath: chromiumPath(), headless: true, args: ['--no-sandbox', '--disable-setuid-sandbox', '--disable-dev-shm-usage'] });
  const errors = [];
  const mount = async ({ auto = { [MACHINES]: { machines: [host, pending, away, old] } }, owner = true, open = true, width = 0, height = 0 } = {}) => {
    const page = await browser.newPage();
    if (width) await page.setViewport({ width, height });
    page.on('pageerror', error => errors.push(error.message));
    page.on('console', message => { if (message.type() === 'error') errors.push(message.text()); });
    await gotoPage(page, `${origin}/fixture.html`);
    await page.evaluate(installFetch, auto);
    await rootedEvaluate(page, async ({ owner, open }) => {
      (await import('/js/api.js')).setSession({ csrf_token: 'token', id: 'usr_1', owner, admin: true });
      const { MachinesSettings } = await import('/js/pages/machines/page.js');
      window.__page = new MachinesSettings(document.querySelector('#settings-machines'), document.querySelector('#machine-pair-dialog'));
      if (open) window.__page.open();
    }, { owner, open });
    return page;
  };
  const cards = page => page.waitForSelector('#machines-list .machine-card');
  const calls = (page, method) => page.evaluate(method => window.__requests.filter(request => request.method === method).map(request => [request.path, request.body]), method);
  const settle = page => rootedEvaluate(page, () => new Promise(resolve => setTimeout(resolve, 60)));
  const waitRequest = async (page, method, requestPath) => {
    await page.waitForFunction((method, requestPath) => window.__requests.some(request => !request.answered && request.method === method && request.path === requestPath), {}, method, requestPath);
    return page.evaluate((method, requestPath) => window.__requests.findIndex(request => !request.answered && request.method === method && request.path === requestPath), method, requestPath);
  };
  const answer = (page, index, status, body) => page.evaluate((index, status, body) => window.__answer(index, status, body), index, status, body);
  const confirmOk = async page => { await page.waitForFunction(() => document.querySelector('#app-dialog')?.open); await page.$eval('#app-dialog .app-dialog-ok', el => el.click()); };
  const copyWith = (page, writeText) => rootedEvaluate(page, async writeText => {
    Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText: new Function(`return ${writeText}`)() } });
    document.querySelector('#machine-pair-copy').click();
    await new Promise(resolve => setTimeout(resolve, 0));
  }, writeText);
  try {
    // The blocks in order; "Loading machines…" until the list answers; each card with its status and its icon actions.
    {
      const page = await mount({ auto: {} });
      assert.deepEqual(await page.evaluate(() => [...document.querySelector('#settings-machines').children].map(node => `${node.tagName.toLowerCase()}${node.id ? `#${node.id}` : ''}`)),
        ['p', 'div', 'p#machines-error', 'p#machines-note', 'div#machines-list'], 'the page starts with its own text: no banner and no Pair button until the machines list says the mode');
      assert.deepEqual(await page.evaluate(() => [document.querySelector('#machines-list').textContent, document.querySelector('#machine-add').hidden, document.querySelector('#machine-add').disabled, document.querySelector('#machines-error').getAttribute('role'), document.querySelector('#machines-note').getAttribute('role')]),
        ['Loading machines…', true, false, 'alert', 'status']);
      await answer(page, await waitRequest(page, 'GET', '/api/machines'), 200, { machines: [host, pending, away, old] });
      await cards(page);
      const read = page.$$eval('#machines-list .machine-card', cards => cards.map(card => ({ id: card.dataset.machineId, title: card.querySelector('strong').textContent, status: card.querySelector('.machine-status').textContent, detail: card.querySelector('small').textContent.replace(/Last seen .+/, 'Last seen X'),
        actions: [...card.querySelectorAll('.machine-card-actions button')].map(b => [b.getAttribute('aria-label'), b.title, b.disabled, b.className, b.querySelector('.icon-mask')?.className.replace('icon-mask ', ''), b.textContent]) })));
      const icon = (label, glyph, cls = 'btn-icon') => [label, label, false, cls, `icon-mask-${glyph}`, ''];
      // The one labelled button: its name is its words, its title says the scope.
      const stopAll = [null, 'Stop all agents on this machine', false, 'btn-icon btn-danger machine-stop-all', 'icon-mask-stop', 'Stop all agents'];
      assert.deepEqual(await read, [
        { id: 'mch_host', title: 'This computer · Host', status: 'Connected', detail: 'Supervisor 1.2', actions: [stopAll] },
        { id: 'mch_new', title: 'Laptop', status: 'Pending approval', detail: '', actions: [icon('Approve', 'check'), icon('Revoke', 'key-off')] },
        { id: 'mch_away', title: 'Box', status: 'Offline', detail: 'Last seen X', actions: [icon('Revoke', 'key-off'), stopAll] }], 'revoked machines are not in the live list (they sit in the Revoked section below)');
      assert.deepEqual(await page.$eval('#machine-refresh', el => [el.getAttribute('aria-label'), el.title, !!el.querySelector('.icon-mask-refresh'), el.textContent]), ['Refresh', 'Refresh', true, '']);
      await page.close();
      const none = await mount({ auto: { [MACHINES]: { machines: [] } } });
      await none.waitForFunction(() => document.querySelector('#machines-list').textContent === 'No machines yet.');
      await none.close();
    }
    // Remote machines are disabled in v2.0 unless the server force-enables them: no pairing is offered, an
    // already-paired remote machine keeps its card with a "disabled in v2.0" warning icon, and the host is unaffected.
    {
      const page = await mount({ auto: { [MACHINES]: { machines: [host, away], remote_machines_enabled: false } } });
      await cards(page);
      assert.deepEqual(await page.evaluate(() => [document.querySelector('#machine-add').hidden, !!document.querySelector('#machines-experimental')]), [true, false], 'no Pair button and no banner while remote machines are disabled');
      const warn = await page.$eval('.machine-card[data-machine-id="mch_away"] .machine-remote-disabled', el => [el.getAttribute('aria-label'), el.title, el.classList.contains('icon-mask-ban')]);
      assert.equal(warn[0], 'Remote machine disabled in v2.0');
      assert.match(warn[1], /disabled in v2\.0/);
      assert.equal(warn[2], true);
      assert.equal(await page.$$('.machine-card[data-machine-id="mch_host"] .machine-remote-disabled').then(rows => rows.length), 0, 'the host is not marked');
      assert.equal(await page.$eval('.machine-card[data-machine-id="mch_away"] .machine-status', el => el.textContent), 'Offline', 'the disabled mode adds no status word of its own');
      // Approving a pending remote machine is refused by the server while the mode is off: the icon is gone.
      const pendingRemote = await mount({ auto: { [MACHINES]: { machines: [host, pending], remote_machines_enabled: false } } });
      await cards(pendingRemote);
      assert.deepEqual(await pendingRemote.evaluate(() => [...document.querySelectorAll('.machine-card[data-machine-id="mch_new"] .machine-card-actions button')].map(b => b.getAttribute('aria-label'))), ['Revoke'], 'no Approve on a pending remote machine while remote machines are disabled (Revoke stays)');
      await pendingRemote.close();
      await page.close();
    }
    // With the force-enable switch set, pairing is offered again and the page shows the experimental banner.
    {
      const page = await mount({ auto: { [MACHINES]: { machines: [host, away], remote_machines_enabled: true } } });
      await cards(page);
      assert.deepEqual(await page.evaluate(() => [document.querySelector('#machine-add').hidden, document.querySelector('#machines-experimental').textContent.includes('AIMEBU_FORCE_ENABLE_REMOTE_MACHINES=1'), document.querySelector('#machines-experimental').getAttribute('role')]), [false, true, 'note']);
      assert.equal(await page.$$('.machine-remote-disabled').then(rows => rows.length), 0, 'no warning icons while remote machines are enabled');
      await page.close();
    }
    // Revoked machines collapse into a closed "Revoked (N)" section: hidden until it is opened, the count is right,
    // and the section is absent when nothing is revoked.
    {
      const page = await mount({ auto: { [MACHINES]: { machines: [host, away, old] } } });
      await cards(page);
      assert.deepEqual(await page.evaluate(() => [...document.querySelectorAll('#machines-list .machine-card')].map(card => card.dataset.machineId)), ['mch_host', 'mch_away'], 'a revoked machine is not listed with the live ones');
      assert.deepEqual(await page.evaluate(() => { const section = document.querySelector('#machines-revoked'); return section ? [section.tagName.toLowerCase(), section.open, section.querySelector('summary').textContent, [...section.querySelectorAll('.machine-card')].map(card => card.dataset.machineId)] : null; }), ['details', false, 'Revoked (1)', ['mch_old']], 'the section starts closed and counts right');
      await page.$eval('#machines-revoked summary', el => el.click());
      await page.waitForFunction(() => document.querySelector('#machines-revoked').open);
      assert.deepEqual(await page.evaluate(() => [...document.querySelectorAll('#machines-revoked .machine-card')].map(card => card.dataset.machineId)), ['mch_old'], 'opening the section reveals the revoked machine');
      await page.close();
      const none = await mount({ auto: { [MACHINES]: { machines: [host, away] } } });
      await cards(none);
      assert.equal(await none.$('#machines-revoked'), null, 'no revoked section when nothing is revoked');
      await none.close();
    }
    // A pending local replacement is visible and only its owner can interrupt the drain.
    {
      const draining = { ...host, restart_pending: true };
      const page = await mount({ auto: { [MACHINES]: { machines: [draining] }, 'POST /api/machines/mch_host/supervisor/restart': { status: 202, body: { restart_pending: true } } } });
      await cards(page);
      assert.equal(await page.$eval('.machine-status', el => el.textContent), 'Supervisor restart pending');
      await page.$eval('.machine-card-actions button:last-child', el => el.click());
      await page.waitForFunction(() => document.querySelector('#app-dialog')?.open);
      assert.match(await page.$eval('#app-dialog', el => el.textContent), /Running turns will be interrupted/);
      await page.$eval('#app-dialog .app-dialog-cancel', el => el.click());
      assert.equal((await calls(page, 'POST')).length, 0, 'cancelled restart sends no request');
      await page.$eval('.machine-card-actions button:last-child', el => el.click());
      await confirmOk(page);
      await page.waitForFunction(() => window.__requests.some(request => request.path === '/api/machines/mch_host/supervisor/restart'));
      await page.close();
      const admin = await mount({ auto: { [MACHINES]: { machines: [draining] } }, owner: false });
      await cards(admin);
      assert.equal(await admin.$eval('.machine-card-actions', el => el.textContent.includes('Restart now')), false);
      await admin.close();
    }
    // Current instances stay visible; past instances start closed and retain an older row when records still name it.
    {
      const gone = index => ({ journal_id: `past-${index}`, state: 'gone', connected: false, gone_at: `2026-01-0${index + 1}T00:00:00Z`, turns: 0, commands: 0 });
      const old = Array.from({ length: 6 }, (_, index) => gone(index));
      old[0].owned_turns = 2;
      old[0].owned_commands = 1;
      old[0].owns_journal = true;
      const live = { journal_id: 'current', state: 'active', connected: true, turns: 0, commands: 0 };
      const page = await mount({ auto: { [MACHINES]: { machines: [host] }, 'GET /api/machines/mch_host/instances': { instances: [...old, live] } } });
      await page.waitForSelector('.machine-past-instances');
      assert.deepEqual(await page.$$eval('.machine-card > .machine-instances .machine-instance', rows => rows.map(row => row.dataset.journalId)), ['current']);
      assert.equal(await page.$eval('.machine-past-instances', el => el.open), false);
      assert.equal(await page.$eval('.machine-past-instances summary', el => el.textContent), 'Past instances (4)');
      await page.$eval('.machine-past-instances summary', el => el.click());
      assert.deepEqual(await page.$$eval('.machine-past-instances .machine-instance', rows => rows.map(row => row.dataset.journalId)), ['past-5', 'past-4', 'past-3', 'past-0']);
      assert.match(await page.$eval('.machine-past-instances .machine-instance:last-child small', el => el.textContent), /kept for 2 turns, 1 command, current journal/);
      await page.close();
    }
    // A remote machine lists its supervisor instances; only one that is not connected and not gone has the write-off icon, and its dialog says what is lost.
    {
      const lost = { journal_id: 'journal-lost-0123456789', build: '1.0', state: 'active', connected: false, last_seen_at: '2026-02-03T04:05:06Z', turns: 2, commands: 1, agents: [{ id: 'agt_1', slug: 'vince' }, { id: 'agt_2', slug: 'nora' }] };
      const live = { journal_id: 'journal-live-0123456789', build: '2.0', state: 'active', connected: true, last_seen_at: '2026-02-03T04:05:06Z', turns: 1, commands: 0, agents: [{ id: 'agt_3', slug: 'ida' }] };
      const gone = { journal_id: 'journal-done-0123456789', build: '0.9', state: 'gone', connected: false, last_seen_at: '2026-01-03T04:05:06Z', gone_at: '2026-01-04T00:00:00Z', turns: 0, commands: 0, agents: [] };
      const gonePath = 'POST /api/machines/mch_away/instances/journal-lost-0123456789/gone';
      const auto = { [MACHINES]: { machines: [host, away] }, 'GET /api/machines/mch_away/instances': { instances: [lost, live, gone] }, [gonePath]: { journal_id: lost.journal_id, already_gone: false, turns_lost: 2, commands_ended: 1 } };
      const page = await mount({ auto });
      await page.waitForSelector('.machine-instance');
      assert.equal(await page.$eval('.machine-past-instances', el => el.open), false, 'past instances start collapsed');
      await page.$eval('.machine-past-instances summary', el => el.click());
      assert.deepEqual(await page.$$eval('.machine-card[data-machine-id="mch_away"] .machine-instance', rows => rows.map(row => [row.querySelector('.machine-instance-title').textContent, row.querySelector('small').textContent.replace(/last seen .+? ·/, 'last seen X ·').replace(/last seen [^·]+$/, 'last seen X'), [...row.querySelectorAll('button')].map(b => [b.title, b.getAttribute('aria-label'), b.className, b.querySelector('.icon-mask')?.className.replace('icon-mask ', ''), b.textContent])])),
        [['Instance journal-lost…', 'Build 1.0 · Not connected, last seen X · owns 2 turns and 1 command', [['Mark instance as gone', 'Mark instance as gone', 'btn-icon btn-danger machine-instance-gone', 'icon-mask-trash', '']]],
          ['Instance journal-live…', 'Build 2.0 · Connected · owns 1 turn and 0 commands', []],
          ['Instance journal-done…', 'Build 0.9 · Gone', []]], 'one icon, on the instance that is neither connected nor gone');
      assert.equal(await page.$eval('.machine-card[data-machine-id="mch_host"]', card => card.querySelectorAll('.machine-instance').length), 0, 'the host lists none');
      // Cancel sends nothing; the dialog names what is lost, whose it is and that it is irreversible.
      await page.$eval('.machine-instance-gone', el => el.click());
      await page.waitForFunction(() => document.querySelector('#app-dialog')?.open);
      const text = await page.$eval('#app-dialog', el => el.textContent);
      for (const part of ['Mark instance as gone', 'journal-lost-0123456789', 'Box', '2 open turns', '1 running command', 'vince, nora', 'held for recovery', 'irreversible']) assert.ok(text.includes(part), `the dialog says ${part}: ${text}`);
      assert.equal(await page.$eval('#app-dialog .app-dialog-ok', el => [el.textContent, el.classList.contains('btn-danger')].join()), 'Mark as gone,true');
      await page.$eval('#app-dialog .app-dialog-cancel', el => el.click());
      await settle(page);
      assert.equal((await calls(page, 'POST')).length, 0, 'cancel sends no request');
      // Confirm writes it off and says what happened.
      await page.$eval('.machine-instance-gone', el => el.click());
      await confirmOk(page);
      await page.waitForFunction(() => document.querySelector('#machines-note').textContent.startsWith('Instance marked as gone'));
      assert.equal(await page.$eval('#machines-note', el => el.textContent), 'Instance marked as gone: 2 turns lost, 1 command ended.');
      assert.deepEqual(await calls(page, 'POST'), [['/api/machines/mch_away/instances/journal-lost-0123456789/gone', null]]);
      await page.close();
      // A refusal (the instance connected meanwhile) shows its reason.
      const refused = await mount({ auto: { ...auto, [gonePath]: { status: 409, body: { error: 'instance_connected', message: 'this instance is connected, so it is not lost' } } } });
      await refused.waitForSelector('.machine-instance-gone');
      await refused.$eval('.machine-instance-gone', el => el.click());
      await confirmOk(refused);
      await refused.waitForFunction(() => document.querySelector('#machines-error').textContent.includes('is connected'));
      await refused.close();
    }
    // A revoked machine keeps its instance list and the write-off control (F007): nobody will reconnect it, so its open work is what a
    // write-off exists for.
    {
      const revoked = { id: 'mch_revoked', name: 'Gone box', approved: true, revoked_at: '2026-01-01T00:00:00Z' };
      const lost = { journal_id: 'journal-lost-0123456789', build: '1.0', state: 'active', connected: false, last_seen_at: '2026-02-03T04:05:06Z', turns: 1, commands: 0, agents: [{ id: 'agt_1', slug: 'vince' }] };
      const page = await mount({ auto: { [MACHINES]: { machines: [revoked] }, 'GET /api/machines/mch_revoked/instances': { instances: [lost] } } });
      await page.waitForSelector('.machine-instance');
      assert.equal(await page.$eval('.machine-card[data-machine-id="mch_revoked"] .machine-instance-gone', el => el.title), 'Mark instance as gone', 'a revoked machine still offers the write-off');
      await page.close();
    }
    // An admin who is not the owner sees the machines with pairing, approving and revoking off and the reason on each; stopping stays on.
    {
      const page = await mount({ owner: false });
      await cards(page);
      assert.deepEqual(await page.evaluate(() => ({ add: [document.querySelector('#machine-add').hidden, document.querySelector('#machine-add').disabled, document.querySelector('#machine-add').title],
        locked: [...document.querySelectorAll('.machine-card-actions button:not(.machine-stop-all)')].map(b => [b.disabled, b.title]), stop: [...document.querySelectorAll('.machine-stop-all')].every(b => !b.disabled) })),
        { add: [false, true, 'Only the owner can pair machines'], locked: [[true, 'Only the owner can approve machines'], [true, 'Only the owner can revoke machines'], [true, 'Only the owner can revoke machines']], stop: true });
      assert.equal(await page.$eval('#machines-add-note', el => el.textContent), 'Only the owner can add machines, approve them or revoke them.', 'an admin is told why Add machine is off');
      // "Stop all agents" is a labelled danger button: its words are in it, it is wider than an icon, and it is the danger colour (not a bare square).
      assert.deepEqual(await page.$$eval('.machine-stop-all', nodes => nodes.map(node => [node.textContent.trim(), node.classList.contains('btn-danger'), node.getBoundingClientRect().width > 80, node.title])).then(list => list[0]), ['Stop all agents', true, true, 'Stop all agents on this machine'], 'Stop all agents says what it does inside a danger button');
      await page.close();
      const forbidden = await mount({ auto: { [MACHINES]: { status: 403, body: { message: 'forbidden' } } }, owner: false });
      await forbidden.waitForFunction(() => document.querySelector('#machines-error').textContent === 'Machines are for the owner and the admins.');
      assert.deepEqual(await forbidden.evaluate(() => [document.querySelector('#machine-add').hidden, document.querySelector('#machines-list').textContent]), [true, 'Loading machines…']);
      await forbidden.close();
      const failed = await mount({ auto: { [MACHINES]: { status: 500, body: { message: 'The disk is full' } } } });
      await failed.waitForFunction(() => document.querySelector('#machines-error').textContent === 'The disk is full');
      assert.equal(await failed.$eval('#machine-add', el => el.hidden), true, 'a failed read leaves the mode unknown, so pairing stays hidden until the list answers');
      await failed.close();
    }
    // Approve writes and reads again; revoke asks first and a cancel sends nothing; stopping says how it went.
    {
      const page = await mount({ auto: { [MACHINES]: { machines: [host, pending, away] }, 'POST /api/machines/mch_new/approve': {}, 'POST /api/machines/mch_away/revoke': {},
        'POST /api/machines/mch_host/agents/stop': { stopped: ['a'], already_stopped: 2, forbidden: 1, failed: [{ error: 'busy' }] } } });
      await cards(page);
      const reads = async () => (await calls(page, 'GET')).length;
      let before = await reads();
      await page.$eval('[data-machine-id=mch_new] [aria-label=Approve]', el => el.click());
      await page.waitForFunction(() => document.querySelector('#app-dialog')?.open);
      const approveDialog = await page.$eval('#app-dialog', el => el.textContent);
      assert.ok(approveDialog.includes('Approve Laptop?'), 'the approve dialog asks first');
      assert.ok(approveDialog.includes('redeemed from 203.0.113.7:51515') && approveDialog.includes('a1b2c3d4e5f60718'), 'the approve dialog shows the redeem origin and the key fingerprint');
      await confirmOk(page);
      await page.waitForFunction(() => window.__requests.some(request => request.path === '/api/machines/mch_new/approve'));
      await page.waitForFunction(before => window.__requests.filter(request => request.method === 'GET').length > before, {}, before);
      await page.$eval('[data-machine-id=mch_away] [aria-label=Revoke]', el => el.click());
      await page.waitForFunction(() => document.querySelector('#app-dialog')?.open);
      await page.$eval('#app-dialog .app-dialog-cancel', el => el.click());
      await settle(page);
      assert.equal((await calls(page, 'POST')).filter(([path]) => path.endsWith('/revoke')).length, 0, 'a cancelled revoke sends nothing');
      await page.$eval('[data-machine-id=mch_away] [aria-label=Revoke]', el => el.click());
      assert.ok((await page.$eval('#app-dialog', el => el.textContent)).includes('Revoke Box?'));
      await confirmOk(page);
      await page.waitForFunction(() => window.__requests.some(request => request.path === '/api/machines/mch_away/revoke'));
      await page.$eval('.machine-card:first-child .machine-stop-all', el => el.click());
      await confirmOk(page);
      await page.waitForFunction(() => document.querySelector('#machines-note').textContent.length > 0);
      assert.equal(await page.$eval('#machines-note', el => el.textContent), 'Stopped 1 agent, 2 already stopped, 1 left running (not yours to stop), 1 could not be stopped: busy.');
      await page.close();
      const refused = await mount({ auto: { [MACHINES]: { machines: [host, pending] }, 'POST /api/machines/mch_new/approve': { status: 403, body: { message: 'Only the owner' } } } });
      await cards(refused);
      await refused.$eval('[data-machine-id=mch_new] [aria-label=Approve]', el => el.click());
      await confirmOk(refused);
      await refused.waitForFunction(() => document.querySelector('#machines-error').textContent === 'Only the owner');
      await refused.close();
    }
    // A server reached over plain http on another machine says so in the dialog: the warning is shown and the command carries --insecure.
    {
      const warning = 'This server is reached over plain http, so the pairing token would cross the network unencrypted.';
      const page = await mount({ auto: { [MACHINES]: { machines: [host] }, 'POST /api/machine-pairings': { command: "aimebu supervisor --insecure --pair 'http://10.0.0.5:9897' 'amp_x'", warning, insecure_transport: true, expires_at: '2026-02-03T04:05:06Z' } } });
      await cards(page);
      await page.$eval('#machine-add', el => el.click());
      await page.waitForFunction(() => document.querySelector('#machine-pair-dialog').open);
      await page.type('[name=name]', 'Remote');
      await page.$eval('#machine-pair-form button[type=submit]', el => el.click());
      await page.waitForFunction(() => !document.querySelector('#machine-pair-result').hidden);
      assert.deepEqual(await page.evaluate(() => { const note = document.querySelector('#machine-pair-warning'); return [note.hidden, note.textContent, note.getAttribute('role'), document.querySelector('#machine-pair-command').textContent.startsWith('aimebu supervisor --insecure --pair')]; }),
        [false, warning, 'alert', true], 'a plain-http origin is warned about where the command is shown');
      await page.close();
    }
    // Pairing: the dialog opens empty and focused, makes the command, copies it, and a copy that settles last decides what is shown.
    {
      const page = await mount({ auto: { [MACHINES]: { machines: [host] }, 'POST /api/machine-pairings': { command: "aimebu supervisor --pair 'amp_x'", expires_at: '2026-02-03T04:05:06Z' } } });
      await cards(page);
      await page.$eval('#machine-add', el => el.click());
      await page.waitForFunction(() => document.querySelector('#machine-pair-dialog').open);
      assert.deepEqual(await page.evaluate(() => [document.activeElement?.name, document.querySelector('#machine-pair-form').hidden, document.querySelector('#machine-pair-result').hidden, document.querySelector('[name=name]').value, document.querySelector('#machine-pair-error').textContent]), ['name', false, true, '', '']);
      await page.type('[name=name]', ' Remote ');
      await page.$eval('#machine-pair-form button[type=submit]', el => el.click());
      await page.waitForFunction(() => !document.querySelector('#machine-pair-result').hidden);
      assert.deepEqual((await calls(page, 'POST'))[0], ['/api/machine-pairings', { name: 'Remote' }], 'the name is trimmed');
      assert.deepEqual(await page.evaluate(() => [document.querySelector('#machine-pair-form').hidden, document.querySelector('#machine-pair-command').textContent, document.querySelector('#machine-pair-expiry').textContent.replace(/Expires .+?\. /, 'Expires X. '),
        document.querySelector('#machine-pair-copy').title, !!document.querySelector('#machine-pair-copy .icon-mask-copy')]), [true, "aimebu supervisor --pair 'amp_x'", 'Expires X. The token can be used once.', 'Copy command', true]);
      await copyWith(page, 'async () => {}');
      assert.deepEqual(await page.evaluate(() => [document.querySelector('#machine-pair-copy').title, !!document.querySelector('#machine-pair-copy .icon-mask-check')]), ['Copied', true]);
      await page.waitForFunction(() => document.querySelector('#machine-pair-copy').title === 'Copy command', { timeout: 8000 });
      await copyWith(page, 'async () => {}');
      await copyWith(page, "async () => { throw new Error('denied') }");
      assert.deepEqual(await page.evaluate(() => [document.querySelector('#machine-pair-copy').title, document.querySelector('#machine-pair-error').textContent]), ['Copy command', 'Copy failed. Select the command and copy it manually.'], 'a failed copy resets the button');
      await copyWith(page, 'async () => {}');
      assert.equal(await page.$eval('#machine-pair-error', el => el.textContent), '', 'a copy that works clears the failure');
      assert.deepEqual(await page.evaluate(() => [document.querySelector('#machine-pair-warning').hidden, document.querySelector('#machine-pair-warning').textContent]), [true, ''], 'an https or local server gets no warning');
      await page.$eval('#machine-pair-done', el => el.click());
      await page.waitForFunction(() => !document.querySelector('#machine-pair-dialog').open);
      await page.$eval('#machine-add', el => el.click());
      await page.waitForFunction(() => document.querySelector('#machine-pair-dialog').open);
      assert.deepEqual(await page.evaluate(() => [document.querySelector('#machine-pair-form').hidden, document.querySelector('#machine-pair-result').hidden, document.querySelector('[name=name]').value]), [false, true, ''], 'it opens fresh each time');
      await page.keyboard.press('Escape');
      await page.waitForFunction(() => !document.querySelector('#machine-pair-dialog').open && !window.__page.store.pairOpen.value);
      await page.$eval('#machine-add', el => el.click());
      await page.waitForFunction(() => document.querySelector('#machine-pair-dialog').open);
      await page.$eval('#machine-pair-cancel', el => el.click());
      await page.waitForFunction(() => !document.querySelector('#machine-pair-dialog').open);
      await page.close();
      const refused = await mount({ auto: { [MACHINES]: { machines: [host] }, 'POST /api/machine-pairings': { status: 403, body: { message: 'Only the owner can pair' } } } });
      await cards(refused);
      await refused.$eval('#machine-add', el => el.click());
      await refused.type('[name=name]', 'Box');
      await refused.$eval('#machine-pair-form button[type=submit]', el => el.click());
      await refused.waitForFunction(() => document.querySelector('#machine-pair-error').textContent === 'Only the owner can pair');
      assert.deepEqual(await refused.evaluate(() => [document.querySelector('#machine-pair-form').hidden, document.querySelector('#machine-pair-form button[type=submit]').disabled]), [false, false]);
      await refused.close();
    }
    // The owner can list projects and disable the host; an active-agent refusal names the blocker.
    {
      const scoped = { ...host, scope_mode: 'all', allowed_project_ids: [], disabled: false };
      const page = await mount({ auto: { [MACHINES]: { machines: [scoped] }, 'GET /api/users': { projects: [{ id: 'p1', name: 'Alpha' }, { id: 'p2', name: 'Beta' }] } } });
      await cards(page);
      assert.equal(await page.$eval('.machine-scope-edit', el => el.textContent.trim()), 'Projects & availability', 'the section heading renders one ampersand');
      await page.$eval('.machine-scope-edit', el => el.click());
      await page.waitForSelector('.machine-scope-editor');
      await page.$eval('.machine-scope-all', el => el.click());
      await page.$eval('.machine-scope-project[value=p1]', el => el.click());
      await page.$eval('.machine-scope-disabled', el => el.click());
      await page.$eval('.machine-scope-save', el => el.click());
      const pending = await waitRequest(page, 'PUT', '/api/machines/mch_host/scope');
      assert.deepEqual(await page.evaluate(index => window.__requests[index].body, pending), { scope_mode: 'listed', allowed_project_ids: ['p1'], disabled: true });
      await answer(page, pending, 409, { code: 'machine_scope_active', message: 'stop or move these active agents first: iris (Beta)' });
      await page.waitForFunction(() => document.querySelector('#machines-error').textContent.includes('iris (Beta)'));
      await page.close();
    }
    // The scope editor is styled like the other editors on the page (disk thresholds): its option rows share the settings font,
    // keep a fixed checkbox-label gap and the group's inner padding, the project list indents under "All projects", the
    // "Disabled" description sits under its own checkbox and only the host draws that block, and Save keeps its natural width.
    {
      const page = await mount({ auto: { [MACHINES]: { machines: [{ ...host, disabled: false }] }, 'GET /api/users': { projects: [{ id: 'p1', name: 'Alpha' }] } } });
      await cards(page);
      await page.$eval('.machine-scope-edit', el => el.click());
      await page.waitForSelector('.machine-scope-editor');
      // The class hooks exist before anything is measured: without them the styling rules below have nothing to attach to.
      const hooks = await page.evaluate(() => {
        const group = document.querySelector('.machine-scope-editor');
        return {
          allRow: !!group.querySelector(':scope > .machine-scope-option'),
          list: !!group.querySelector(':scope > .machine-scope-projects'),
          projectRow: !!group.querySelector('.machine-scope-projects > .machine-scope-option'),
          disabledRow: !!group.querySelector('.machine-scope-disabled-block .machine-scope-option'),
        };
      });
      assert.equal(hooks.allRow, true, 'the All projects row carries the machine-scope-option hook');
      assert.equal(hooks.list, true, 'the project list carries the machine-scope-projects hook');
      assert.equal(hooks.projectRow, true, 'each project row carries the machine-scope-option hook');
      assert.equal(hooks.disabledRow, true, 'the Disabled row carries the machine-scope-option hook');
      // The project list starts hidden under "All projects" (its default): uncheck it so the list is laid out and measurable.
      await page.$eval('.machine-scope-all', el => { if (el.checked) el.click(); });
      await page.waitForFunction(() => {
        const list = document.querySelector('.machine-scope-projects');
        return !!list && !list.hidden;
      });
      await settle(page);
      const scope = await page.evaluate(() => {
        const bodySize = getComputedStyle(document.body).fontSize;
        const group = document.querySelector('.machine-scope-editor');
        const rowInfo = row => {
          const style = getComputedStyle(row);
          const box = row.querySelector('input[type=checkbox]');
          const text = row.childNodes[row.childNodes.length - 1];
          const range = document.createRange();
          range.selectNodeContents(text);
          return {
            fontSize: style.fontSize,
            fontWeight: style.fontWeight,
            display: style.display,
            alignItems: style.alignItems,
            gap: parseFloat(style.columnGap),
            textLeft: range.getBoundingClientRect().left,
            boxRight: box.getBoundingClientRect().right,
            left: row.getBoundingClientRect().left,
          };
        };
        const groupStyle = getComputedStyle(group), groupBox = group.getBoundingClientRect();
        const projects = group.querySelector('.machine-scope-projects');
        const allLabel = document.querySelector('.machine-scope-all').closest('.machine-scope-option').getBoundingClientRect();
        const disabled = document.querySelector('.machine-scope-disabled');
        const disabledBlock = disabled.closest('.machine-scope-disabled-block');
        const desc = disabledBlock.querySelector('.settings-desc');
        const descBox = desc.getBoundingClientRect(), labelBox = disabled.closest('.machine-scope-option').getBoundingClientRect();
        const save = group.querySelector('.machine-scope-save');
        const contentWidth = groupBox.width - parseFloat(groupStyle.paddingLeft) - parseFloat(groupStyle.paddingRight) - parseFloat(groupStyle.borderLeftWidth) - parseFloat(groupStyle.borderRightWidth);
        return {
          bodySize,
          all: rowInfo(group.querySelector(':scope > .machine-scope-option')),
          project: rowInfo(projects.querySelector(':scope > .machine-scope-option')),
          padding: [groupStyle.paddingTop, groupStyle.paddingRight, groupStyle.paddingBottom, groupStyle.paddingLeft].map(parseFloat),
          background: groupStyle.backgroundColor,
          projectsPaddingLeft: parseFloat(getComputedStyle(projects).paddingLeft),
          allLabelLeft: allLabel.left,
          disabledHidden: getComputedStyle(disabledBlock).display === 'none',
          labelBottom: labelBox.bottom,
          descTop: descBox.top,
          saveWidth: save.getBoundingClientRect().width,
          contentWidth,
        };
      });
      assert.equal(scope.bodySize, '14px', 'the machine card draws its body text at 14px here');
      for (const [name, row] of [['All projects row', scope.all], ['project row', scope.project]]) {
        assert.equal(row.fontSize, '12px', `the ${name} takes the settings font size (got ${row.fontSize})`);
        assert.equal(row.fontWeight, '400', `the ${name} is not bolder than the card text`);
        assert.equal(row.display, 'flex', `the ${name} lays the box and the text out as one row`);
        assert.equal(row.alignItems, 'center', `the ${name} aligns the box and the text on one line`);
        assert.equal(row.gap, 7, `the ${name} keeps the 7px gap the harness card uses`);
        assert.ok(row.textLeft >= row.boxRight + 6, `the ${name} box does not touch its label (box right ${row.boxRight}, text left ${row.textLeft})`);
      }
      assert.ok(scope.padding.every(value => value > 0), `the group has inner padding (${scope.padding.join(', ')})`);
      assert.equal(scope.padding[0], 13, 'the group is padded like the machine card');
      assert.notEqual(scope.background, 'rgba(0, 0, 0, 0)', 'the group carries the editors\' surface');
      assert.equal(scope.projectsPaddingLeft, 12, 'the project list indents under "All projects"');
      assert.ok(scope.project.left >= scope.allLabelLeft + 6, `the project list indents past the "All projects" label (list ${scope.project.left}, all ${scope.allLabelLeft})`);
      assert.equal(scope.disabledHidden, false, 'the host keeps its Disabled block');
      assert.ok(scope.descTop >= scope.labelBottom, 'the Disabled description sits under its own checkbox, not under the group');
      assert.ok(scope.saveWidth < scope.contentWidth * 0.6, `the save button is not full width (${scope.saveWidth} of ${scope.contentWidth})`);
      // A non-host machine has no Disabled control and no description at all.
      const remote = await mount({ auto: { [MACHINES]: { machines: [away] }, 'GET /api/users': { projects: [{ id: 'p1', name: 'Alpha' }] } } });
      await cards(remote);
      await remote.$eval('.machine-scope-edit', el => el.click());
      await remote.waitForSelector('.machine-scope-editor');
      assert.equal(await remote.$eval('.machine-scope-editor', editor => !!editor.querySelector('.machine-scope-disabled')), false, 'a non-host machine draws no Disabled control');
      assert.equal(await remote.$eval('.machine-scope-editor', editor => editor.textContent.includes('Disabled stops the local supervisor')), false, 'a non-host machine draws no Disabled description');
      // The section toggle reads as a separator in every theme: a square top edge, no sides, no bottom.
      const remoteToggle = await remote.$eval('.machine-section-toggle.machine-scope-edit', toggle => {
        const style = getComputedStyle(toggle);
        return { radius: style.borderRadius, top: style.borderTopStyle, right: style.borderRightStyle, bottom: style.borderBottomStyle, left: style.borderLeftStyle };
      });
      assert.equal(remoteToggle.radius, '0px', 'the section toggle keeps no rounded button border in any theme');
      assert.equal(remoteToggle.top, 'solid', 'the section toggle keeps its top separator');
      assert.deepEqual([remoteToggle.right, remoteToggle.bottom, remoteToggle.left], ['none', 'none', 'none'], 'the section toggle has no side or bottom edge to round');
      await remote.close();
      await page.close();
    }
    // A connected older supervisor is labelled on its machine and only its
    // older instance; the badge gives both builds and the manual update step.
    {
      const older = { ...away, connected: true, supervisor_version: 'v2.0.0-alpha.15', server_version: 'v2.0.0-alpha.17', older_build: true };
      const page = await mount({ auto: { [MACHINES]: { machines: [older] },
        'GET /api/machines/mch_away/instances': { instances: [
          { journal_id: 'old-journal', build: 'v2.0.0-alpha.15', server_version: 'v2.0.0-alpha.17', older_build: true, state: 'retiring', connected: true, turns: 1, commands: 0, agents: [{ slug: 'worker' }] },
          { journal_id: 'new-journal', build: 'v2.0.0-alpha.17', server_version: 'v2.0.0-alpha.17', older_build: false, state: 'active', connected: true, turns: 0, commands: 0, agents: [] },
        ] },
      } });
      await cards(page);
      await page.waitForSelector('.machine-instances');
      assert.equal(await page.$eval('.machine-older-build', el => el.textContent), 'older build than the server');
      assert.match(await page.$eval('.machine-older-build', el => el.title), /alpha\.15.*alpha\.17.*install.*aimebu supervisor/s);
      assert.equal(await page.$$eval('.machine-instance-older-build', nodes => nodes.length), 1);
      await page.close();
    }
    // Two reads answered out of order: only the newer one draws.
    {
      const page = await mount({ auto: {}, open: false });
      await page.evaluate(() => { window.__page.open(); window.__page.open(); });
      await page.waitForFunction(() => window.__requests.filter(request => request.path === '/api/machines').length === 2);
      await answer(page, 1, 200, { machines: [host] });
      await answer(page, 0, 200, { machines: [host, away] });
      await settle(page);
      assert.equal(await page.$$eval('#machines-list .machine-card', cards => cards.length), 1);
      await page.close();
    }
    // A page destroyed while a read, a pairing or a stop is held sends nothing more and draws nothing.
    {
      const page = await mount({ auto: {} });
      const read = await waitRequest(page, 'GET', '/api/machines');
      await page.evaluate(() => window.__page.destroy());
      await answer(page, read, 200, { machines: [host] });
      await settle(page);
      assert.deepEqual(await page.evaluate(() => [window.__requests.length, document.querySelectorAll('#machines-list *').length, document.querySelector('#settings-machines').children.length]), [1, 0, 0], 'a read answered after destroy draws nothing');
      await page.close();
      const pairing = await mount({ auto: { [MACHINES]: { machines: [host] } } });
      await cards(pairing);
      await pairing.$eval('#machine-add', el => el.click());
      await pairing.type('[name=name]', 'Box');
      await pairing.$eval('#machine-pair-form button[type=submit]', el => el.click());
      const post = await waitRequest(pairing, 'POST', '/api/machine-pairings');
      await pairing.evaluate(() => window.__page.destroy());
      const total = await pairing.evaluate(() => window.__requests.length);
      await answer(pairing, post, 200, { command: 'late', expires_at: '2026-02-03T04:05:06Z' });
      await settle(pairing);
      assert.deepEqual(await pairing.evaluate(() => [window.__requests.length, window.__page.store.pairing.value]), [total, null], 'a pairing answered after destroy sets nothing and reads nothing');
      await pairing.close();
      const stopping = await mount({ auto: { [MACHINES]: { machines: [host] } } });
      await cards(stopping);
      await stopping.$eval('.machine-stop-all', el => el.click());
      await confirmOk(stopping);
      const stop = await waitRequest(stopping, 'POST', '/api/machines/mch_host/agents/stop');
      await stopping.evaluate(() => window.__page.destroy());
      await answer(stopping, stop, 200, { stopped: ['a'] });
      await settle(stopping);
      assert.equal(await stopping.evaluate(() => window.__page.store.note.value), '', 'a stop answered after destroy says nothing');
      await stopping.close();
      const gone = await mount({ auto: { [MACHINES]: { machines: [host] }, 'POST /api/machine-pairings': { command: 'late', expires_at: '2026-02-03T04:05:06Z' }, 'POST /api/machines/mch_host/approve': {} } });
      await cards(gone);
      const clipboard = await gone.evaluate(async () => {
        let writes = 0;
        Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText: async () => { writes++; } } });
        const { store } = window.__page;
        store.pairing.value = { command: 'x', expires: '' };
        const sent = window.__requests.length;
        window.__page.destroy();
        await store.createPairing(); await store.copyCommand(); await store.change({ id: 'mch_host', name: 'This computer' }, 'approve');
        await store.stopAgents({ id: 'mch_host', name: 'This computer' }); await store.restartSupervisor({ id: 'mch_host', name: 'This computer' });
        await store.writeOff({ id: 'mch_away', name: 'Box' }, { journal_id: 'journal-x', agents: [], turns: 0, commands: 0 });
        await store.load();
        return { writes, extra: window.__requests.length - sent };
      });
      assert.deepEqual(clipboard, { writes: 0, extra: 0 }, 'a destroyed store sends no pairing, approve, stop, restart, write-off or read and copies nothing');
      await gone.close();
    }
    // The disk defaults are fixed: one muted line says them, no editor card, and a settings read failure shows here.
    {
      const saved = { notice: { unit: 'percent_used', value: 85 }, refusal: { unit: 'gib_free', value: 3 }, overrides: [] };
      const page = await mount({ auto: { [MACHINES]: { machines: [host] }, 'GET /api/disk/settings': saved, 'GET /api/disk': { volumes: [] } } });
      await cards(page);
      await page.waitForSelector('#machines-disk-defaults');
      assert.equal(await page.$eval('#machines-disk-defaults', el => el.textContent),
        'New volumes start at notice 85 % used and refusal 3 GiB free; a volume is tuned in its own machine\'s section below.',
        'the muted line states the built-in defaults and where a volume is tuned');
      assert.equal(await page.$('#machines-disk-settings'), null, 'the global editor card is gone');
      assert.deepEqual(await page.$$eval('.machine-disk-save', rows => rows.length), 0, 'no global save button');
      await page.close();
      const failed = await mount({ auto: { [MACHINES]: { machines: [host] }, 'GET /api/disk/settings': { status: 500, body: { message: 'The disk is full' } } } });
      await cards(failed);
      await failed.waitForFunction(() => document.querySelector('#machines-disk-error')?.textContent === 'The disk is full');
      await failed.close();
    }
    // Per-volume rows: every reported volume gets one aligned grid row prefilled with the effective levels, a row
    // still on the defaults carries the small default marker, a customised row carries a reset icon, a stale
    // override keeps its row marked not reporting with a delete icon, validation shows inline on the row, and
    // the section's own Save button sends the overrides alone and stores nothing for default rows.
    {
      const hostWithVolume = { ...host, disk_volumes: [{ volume: '/Volumes/Ext', label: 'Ext' }, { volume: '/', label: '/' }] };
      const oldOverride = { machine_id: 'mch_host', volume: '/Volumes/Old', notice: { unit: 'percent_used', value: 55 }, refusal: { unit: 'percent_used', value: 70 } };
      const saved = { notice: { unit: 'percent_used', value: 85 }, refusal: { unit: 'gib_free', value: 3 }, overrides: [oldOverride] };
      const report = { volumes: [{ machine_id: 'mch_host', volume: '/Volumes/Ext', free_bytes: 12884901888, total_bytes: 107374182400 }, { machine_id: 'mch_host', volume: '/', free_bytes: 42949672960, total_bytes: 107374182400 }] };
      const page = await mount({ auto: { [MACHINES]: { machines: [hostWithVolume] }, 'GET /api/disk/settings': saved, 'GET /api/disk': report } });
      await cards(page);
      await page.waitForSelector('.machine-disk-edit');
      assert.match(await page.$eval('.machine-disk-edit', el => el.textContent), /Disk thresholds per volume/);
      await page.$eval('.machine-disk-edit', el => el.click());
      await page.waitForSelector('.machine-disk-override-grid');
      // The grid rows: full mount path labels (never clipped), the free/total figures from the report, the
      // effective values prefilled, and the default marker on rows still at the built-ins.
      assert.deepEqual(await page.$$eval('.machine-disk-override-label', cells => cells.map(cell => [cell.dataset.volume, cell.dataset.reporting, cell.querySelector('.machine-disk-override-path').textContent, cell.querySelector('.machine-disk-override-size')?.textContent || null, cell.querySelector('.machine-disk-override-missing')?.textContent || null, cell.querySelector('.machine-disk-override-default')?.textContent || null])),
        [['/Volumes/Ext', 'true', '/Volumes/Ext', '12 GiB of 100 GiB free', null, 'default'],
          ['/', 'true', '/', '40 GiB of 100 GiB free', null, 'default'],
          ['/Volumes/Old', 'false', '/Volumes/Old', null, 'not reporting', null]], 'the reporting rows show their size and the default marker, the stale row not reporting');
      assert.deepEqual(await page.$$eval('.machine-disk-override-notice-value', inputs => inputs.map(input => input.value)), ['85', '85', '55'], 'each row is prefilled with its effective notice value');
      assert.deepEqual(await page.$$eval('.machine-disk-override-refusal-value', inputs => inputs.map(input => input.value)), ['3', '3', '70'], 'each row is prefilled with its effective refusal value');
      assert.deepEqual(await page.$$eval('.machine-disk-override-mode', rows => rows.length), 0, 'the Inherit-default mode select is gone');
      assert.equal(await page.$eval('.machine-disk-override-grid', grid => getComputedStyle(grid).display), 'grid', 'the rows share one aligned grid');
      // Alignment: the notice inputs of the three rows share one left edge, and so do the refusal ones.
      const aligned = await page.evaluate(() => {
        const lefts = selector => [...document.querySelectorAll(selector)].map(input => input.getBoundingClientRect().left);
        const notice = lefts('.machine-disk-override-notice-value');
        const refusal = lefts('.machine-disk-override-refusal-value');
        const same = values => Math.max(...values) - Math.min(...values) <= 1;
        return { notice: same(notice), refusal: same(refusal) };
      });
      assert.deepEqual(aligned, { notice: true, refusal: true }, 'the value columns align across the rows');
      assert.equal(await page.$eval('.machine-disk-override-path', el => el.getBoundingClientRect().width < el.parentElement.getBoundingClientRect().width), true, 'the mount path fits its cell instead of being clipped');
      // Only a customised reporting row carries the reset icon; the stale override keeps its delete icon.
      assert.deepEqual(await page.$$eval('.machine-disk-override-reset', rows => rows.length), 0, 'a row on the defaults carries no reset icon');
      assert.deepEqual(await page.$eval('.machine-disk-override-delete', el => [el.getAttribute('aria-label'), el.title, !!el.querySelector('.icon-mask'), el.textContent]), ['Delete override for /Volumes/Old', 'Delete override for /Volumes/Old', true, ''], 'the delete control is an SVG icon button with a tooltip');
      // Saving without a change sends nothing: the section's Save is off until something changes.
      assert.equal(await page.$eval('.machine-disk-save', el => el.disabled), true, 'Save is off while nothing changed');
      assert.deepEqual(await calls(page, 'PUT'), [], 'no PUT while nothing changed');
      // An inline validation error sits on the row it belongs to and keeps the request off the wire.
      await page.$eval('.machine-disk-override-notice-value', el => { el.value = '70.5'; el.dispatchEvent(new Event('input', { bubbles: true })); });
      await page.waitForFunction(() => document.querySelector('.machine-disk-save').disabled === false);
      await page.$eval('.machine-disk-save', el => el.click());
      await settle(page);
      assert.deepEqual(await calls(page, 'PUT'), [], 'an invalid row keeps the request off the wire');
      const errorRow = await page.$eval('.machine-disk-override-error', el => [el.dataset.volume, el.getAttribute('role'), el.textContent]);
      assert.equal(errorRow[0], '/Volumes/Ext', 'the error sits on the row it belongs to');
      assert.equal(errorRow[1], 'alert');
      assert.match(errorRow[2], /1 to 99/);
      // The same-unit ordering rule shows inline too: with both units on % used a
      // refusal softer than the notice is refused, matching the server check.
      await page.$eval('.machine-disk-override-notice-value', el => { el.value = '50'; el.dispatchEvent(new Event('input', { bubbles: true })); });
      await page.$eval('.machine-disk-cell[data-volume="/Volumes/Ext"] .machine-disk-override-refusal-unit', el => { el.value = 'percent_used'; el.dispatchEvent(new Event('change', { bubbles: true })); });
      await page.$eval('.machine-disk-cell[data-volume="/Volumes/Ext"] .machine-disk-override-refusal-value', el => { el.value = '40'; el.dispatchEvent(new Event('input', { bubbles: true })); });
      await page.waitForFunction(() => {
        const row = document.querySelector('.machine-disk-override-error');
        return row && row.textContent.includes('stricter');
      }, undefined, 'a refusal softer than the notice shows the ordering error inline');
      assert.equal(await page.$eval('.machine-disk-override-error', el => el.dataset.volume), '/Volumes/Ext', 'the ordering error sits on its row too');
      // Fix the value, then reset the row with the icon: it goes back to the defaults and Save turns off again.
      await page.$eval('.machine-disk-override-notice-value', el => { el.value = '60'; el.dispatchEvent(new Event('input', { bubbles: true })); });
      await page.$eval('.machine-disk-override-refusal-value', el => { el.value = '75'; el.dispatchEvent(new Event('input', { bubbles: true })); });
      await page.waitForFunction(() => !document.querySelector('.machine-disk-override-error'));
      assert.deepEqual(await page.$eval('.machine-disk-override-reset', el => [el.getAttribute('aria-label'), el.title, !!el.querySelector('.icon-mask-rotate-ccw'), el.textContent]),
        ['Reset /Volumes/Ext to the defaults', 'Reset /Volumes/Ext to the defaults', true, ''], 'the reset control is an SVG icon button with a tooltip');
      await page.$eval('.machine-disk-override-reset', el => el.click());
      await page.waitForFunction(() => document.querySelector('.machine-disk-save').disabled === true, undefined, 'resetting the customised row turns Save off again');
      assert.deepEqual(await page.$$eval('.machine-disk-override-default', rows => rows.length), 2, 'the reset row and the inherited row read as default; the stale one stays custom until deleted');
      // A customised row saves as an override; the PUT carries the overrides alone, and a stale row whose
      // delete was clicked stores nothing.
      await page.$eval('.machine-disk-override-notice-value', el => { el.value = '60'; el.dispatchEvent(new Event('input', { bubbles: true })); });
      await page.$eval('.machine-disk-cell[data-volume="/Volumes/Ext"] .machine-disk-override-refusal-value', el => { el.value = '75'; el.dispatchEvent(new Event('input', { bubbles: true })); });
      await page.waitForFunction(() => document.querySelector('.machine-disk-save').disabled === false);
      await page.$eval('.machine-disk-save', el => el.click());
      const index = await waitRequest(page, 'PUT', '/api/disk/settings');
      assert.deepEqual(await page.evaluate(index => window.__requests[index].body, index), {
        overrides: [
          { machine_id: 'mch_host', volume: '/Volumes/Ext', notice: { unit: 'percent_used', value: 60 }, refusal: { unit: 'gib_free', value: 75 } },
          { machine_id: 'mch_host', volume: '/Volumes/Old', notice: { unit: 'percent_used', value: 55 }, refusal: { unit: 'percent_used', value: 70 } },
        ],
      }, 'the PUT carries only the overrides, with the stale one kept until its delete is saved');
      await answer(page, index, 200, { notice: saved.notice, refusal: saved.refusal, overrides: [{ machine_id: 'mch_host', volume: '/Volumes/Ext', notice: { unit: 'percent_used', value: 60 }, refusal: { unit: 'gib_free', value: 75 } }, oldOverride] });
      await page.waitForFunction(() => document.querySelector('#machines-note').textContent === 'Disk thresholds saved.');
      assert.equal(await page.$eval('.machine-disk-save', el => el.disabled), true, 'Save is off once the saved overrides are back');
      // Deleting the stale override and saving stores nothing for it; a row edited back onto the defaults
      // drops its override instead of storing a copy.
      await page.$eval('.machine-disk-override-delete', el => el.click());
      await page.waitForFunction(() => document.querySelector('.machine-disk-save').disabled === false);
      await page.$eval('.machine-disk-override-notice-value', el => { el.value = '85'; el.dispatchEvent(new Event('input', { bubbles: true })); });
      await page.$eval('.machine-disk-cell[data-volume="/Volumes/Ext"] .machine-disk-override-refusal-value', el => { el.value = '3'; el.dispatchEvent(new Event('input', { bubbles: true })); });
      await page.waitForFunction(() => document.querySelector('.machine-disk-save').disabled === false, undefined, 'editing the row back onto the defaults still counts as a change until it is saved');
      await page.$eval('.machine-disk-save', el => el.click());
      const dropIndex = await waitRequest(page, 'PUT', '/api/disk/settings');
      assert.deepEqual(await page.evaluate(index => window.__requests[index].body.overrides, dropIndex), [], 'a row back on the defaults and a deleted stale row store nothing');
      await answer(page, dropIndex, 200, { notice: saved.notice, refusal: saved.refusal, overrides: [] });
      await settle(page);
      await page.waitForFunction(() => document.querySelectorAll('.machine-disk-override-default').length === 2 && !document.querySelector('.machine-disk-override-label[data-volume="/Volumes/Old"]'), undefined, 'the deleted stale row is gone and the two reporting rows read as default');
      // The help text no longer points at another card.
      const help = await page.$eval('.machine-disk-overrides .settings-desc', el => el.textContent);
      assert.ok(!/above|disk thresholds button/i.test(help), `the help text points nowhere else: ${help}`);
      // A server refusal lands on the section that sent the save.
      const refused = await mount({ auto: { [MACHINES]: { machines: [hostWithVolume] }, 'GET /api/disk/settings': saved, 'GET /api/disk': report } });
      await cards(refused);
      await refused.$eval('.machine-disk-edit', el => el.click());
      await refused.waitForSelector('.machine-disk-override-grid');
      await refused.$eval('.machine-disk-override-notice-value', el => { el.value = '60'; el.dispatchEvent(new Event('input', { bubbles: true })); });
      await refused.$eval('.machine-disk-cell[data-volume="/Volumes/Ext"] .machine-disk-override-refusal-value', el => { el.value = '40'; el.dispatchEvent(new Event('input', { bubbles: true })); });
      await refused.waitForFunction(() => document.querySelector('.machine-disk-save').disabled === false);
      await refused.$eval('.machine-disk-save', el => el.click());
      const refusedIndex = await waitRequest(refused, 'PUT', '/api/disk/settings');
      await answer(refused, refusedIndex, 400, { error: 'invalid_request', message: 'override for /Volumes/Ext on mch_host must be a valid notice and refusal pair' });
      await refused.waitForFunction(() => document.querySelector('.machine-disk-overrides .error')?.textContent.includes('valid notice and refusal pair'));
      await refused.close();
      await page.close();
    }

    // Quiet hours are editable from a labelled modal and active hours use an icon with a tooltip.
    {
      const now = new Date();
      const hhmm = offset => { const minute = (now.getUTCHours() * 60 + now.getUTCMinutes() + offset + 1440) % 1440; return `${String(Math.floor(minute / 60)).padStart(2, '0')}:${String(minute % 60).padStart(2, '0')}`; };
      const row = { days: ['Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat', 'Sun'], window: `${hhmm(-1)}-${hhmm(2)}`, cores: 4 };
      const quiet = { schedules: [row], time_zone: 'UTC' };
      const page = await mount({ auto: { [MACHINES]: { machines: [{ ...host, quiet_hours: quiet, effective_quiet_hours: quiet, quiet_window_override: true, quiet_window_value: `${row.window}/4` }] } } });
      await cards(page);
      assert.equal(await page.$eval('.machine-card .machine-quiet-summary', el => el.textContent), `${row.window} · 0.05 h · every day · 4 cores`);
      assert.deepEqual(await page.$eval('.machine-quiet-active', el => [el.getAttribute('aria-label'), el.title, !!el.querySelector('svg'), el.textContent]), [`Quiet hours active: Every day ${row.window}, 4 cores`, `Quiet hours active: Every day ${row.window}, 4 cores`, true, `Quiet hours active until ${row.window.split('-')[1]}`], 'the active quiet window is the clock icon with its end in visible text and the full schedule in the tooltip');
      assert.deepEqual(await page.$eval('.machine-quiet-edit', el => [el.className, el.getAttribute('aria-expanded'), el.textContent.trim()]), ['machine-section-toggle machine-quiet-edit', 'false', 'Quiet hours'], 'the Quiet hours editor opens from a section header with a chevron, not a full-width button');
      await page.$eval('.machine-quiet-edit', el => el.click());
      await page.waitForFunction(() => document.querySelector('#machine-quiet-title')?.closest('dialog')?.open);
      assert.equal(await page.$eval('.machine-quiet-row .machine-quiet-summary', el => el.textContent), `${row.window} · 0.05 h · every day · 4 cores`);
      assert.match(await page.$eval('#machine-quiet-title + form .machine-quiet-override', el => el.textContent), /supervisor's environment overrides the schedules/);
      assert.match(await page.$eval('.machine-quiet-next', el => el.textContent), /Current window ends/);
      await page.$eval('.machine-quiet-add', el => el.click());
      assert.equal(await page.$$eval('.machine-quiet-row', rows => rows.length), 2);
      await page.$eval('.machine-quiet-row:last-child .machine-quiet-days label:last-child input', el => el.click());
      await page.$eval('.machine-quiet-row:last-child input[type=number]', el => { el.value = '3'; el.dispatchEvent(new Event('input', { bubbles: true })); });
      await page.$eval('.machine-quiet-row:first-child .machine-quiet-remove', el => el.click());
      assert.equal(await page.$$eval('.machine-quiet-row', rows => rows.length), 1);
      await page.$eval('#machine-quiet-title + form button[type=submit]', el => el.click());
      const index = await waitRequest(page, 'PUT', '/api/machines/mch_host/quiet-hours');
      assert.deepEqual(await calls(page, 'PUT'), [['/api/machines/mch_host/quiet-hours', { schedules: [{ days: ['Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat'], window: '22:00-09:00', cores: 3 }], time_zone: 'UTC' }]]);
      await answer(page, index, 200, quiet);
      await page.close();
    }
    assert.deepEqual(errors, [], 'no page errors');
    console.log('machines page tests passed');
  } finally {
    await browser.close();
    server.close();
  }
}

main().catch(error => { console.error(error); process.exit(1); });
