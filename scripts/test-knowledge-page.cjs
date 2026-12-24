// The Memory viewer (project facts, user profiles, shared notes, task notes) in Chromium with every request held until the test answers it
// or answered by rule. web/ is served as is with its import map; no Go server. It runs unchanged against the page that replaced the
// hand-written viewer. Part of `make test-ui`.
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
const KNOWLEDGE = fs.existsSync(path.join(root, 'js', 'pages', 'knowledge', 'page.js')) ? '/js/pages/knowledge/page.js' : '/js/knowledge.js';
const indexHtml = fs.readFileSync(path.join(root, 'index.html'), 'utf8');
const importMap = /<script type="importmap">.*?<\/script>/s.exec(indexHtml)[0];
const dialog = /<dialog id="knowledge-dialog".*?<\/dialog>/s.exec(indexHtml)[0];
const fixture = `<!doctype html><html><head><meta charset="utf-8"><link rel="stylesheet" href="/css/layers.css"><link rel="stylesheet" href="/css/reset.css"><link rel="stylesheet" href="/css/tokens.css"><link rel="stylesheet" href="/css/base.css"><link rel="stylesheet" href="/css/layout.css"><link rel="stylesheet" href="/css/components-v1.css"><link rel="stylesheet" href="/css/components-app.css"><link rel="stylesheet" href="/css/components-extra.css"><link rel="stylesheet" href="/css/themes.css"><link rel="stylesheet" href="/css/utilities.css">${importMap}</head>
<body><button id="knowledge-toggle" type="button">Memory</button><button id="task-notes-toggle" type="button" hidden>Notes</button>${dialog}</body></html>`;
const types = { '.js': 'text/javascript', '.mjs': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml', '.png': 'image/png' };
const server = http.createServer((req, res) => {
  const url = new URL(req.url, 'http://x');
  if (url.pathname === '/fixture.html') { res.writeHead(200, { 'Content-Type': 'text/html' }); res.end(fixture); return; }
  const file = path.join(root, url.pathname);
  if (!file.startsWith(root) || !fs.existsSync(file) || fs.statSync(file).isDirectory()) { res.writeHead(404); res.end(); return; }
  res.writeHead(200, { 'Content-Type': types[path.extname(file)] || 'application/octet-stream' }); res.end(fs.readFileSync(file));
});

const record = (id, body, extra = {}) => ({ id, body, rev: 2, scope_id: 'p1', author_kind: 'user', author_id: 'usr_1', author_name: 'owner', updated_at: '2020-01-01T00:00:00Z', active: true, ...extra });
const revision = (id, rev, body, extra = {}) => ({ id, scope: 'project', scope_id: 'p1', rev, body, approved_body: '', pending_action: '', active: true, deleted: false, author_kind: 'user', author_id: 'usr_1', author_name: 'owner', created_at: '2020-01-01T00:00:00Z', ...extra });
const history = (id, scope, scopeID, revisions, complete = true) => ({ id, scope, scope_id: scopeID, complete, revisions });
const PROJECT = '/api/projects/p1/memory', OTHER = '/api/projects/p2/memory', PROFILE = '/api/global-memory/user_profile', SHARED = '/api/global-memory/agent_shared_notes';
const base = () => ({
  [`GET ${PROJECT}`]: { records: [record('k1', 'Deploy with ops/deploy.sh'), record('k2', 'Small commits')], enabled: true, can_edit: true, cap_bytes: 4096 },
  [`GET ${OTHER}`]: { records: [], enabled: false, can_edit: true, cap_bytes: 4096 },
  [`GET ${PROFILE}`]: { records: [record('g1', 'Answers in Czech', { scope_id: 'usr_1', scope_label: 'owner' })], can_edit: true, cap_bytes: 2048 },
  [`GET ${SHARED}`]: { records: [record('g2', 'Use the staging bucket', { scope_id: 'global', active: false })], can_edit: false, cap_bytes: 2048 },
});

function installFetch(auto) {
  window.__requests = []; window.__auto = auto;
  window.fetch = (input, options = {}) => new Promise(resolve => {
    const request = { path: String(input), method: options.method || 'GET', body: options.body ? JSON.parse(options.body) : undefined, answered: false };
    request.answer = (status, body) => { request.answered = true; resolve(new Response(status === 204 ? null : JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })); };
    window.__requests.push(request);
    const rule = window.__auto[`${request.method} ${request.path.split('?')[0]}`];
    if (rule) request.answer(rule.status || 200, rule.status ? rule.body : rule);
  });
  window.__answer = (index, status, body) => window.__requests[index].answer(status, body);
}

async function main() {
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  const origin = `http://127.0.0.1:${server.address().port}`;
  const browser = await puppeteer.launch({ executablePath: chromiumPath(), headless: true, args: ['--no-sandbox', '--disable-setuid-sandbox', '--disable-dev-shm-usage'] });
  const errors = [];
  const mount = async ({ auto = base(), projects = [{ id: 'p1', name: 'Alpha' }, { id: 'p2', name: 'Beta' }], room = { id: 'r1', kind: 'task', title: 'Fix login', project_id: 'p1' }, selected = 'p1' } = {}) => {
    const page = await browser.newPage();
    page.on('pageerror', error => errors.push(error.message));
    page.on('console', message => { if (message.type() === 'error') errors.push(message.text()); });
    await gotoPage(page, `${origin}/fixture.html`);
    await page.evaluate(installFetch, auto);
    // The boot promise is rooted in the page on purpose: the inspector awaits an evaluate's promise through a weak handle
    // (V8's ProtocolPromiseHandler arms it as weak immediately), and once the async boot has finished nothing in the page
    // holds the promise any more, so a renderer GC between fulfillment and the delivery of the CDP response collects it and
    // fails the pending evaluate with "Promise was collected" even though the boot completed. Storing the promise on window
    // keeps it reachable until the second evaluate reads it, which makes the boot immune to that GC.
    await page.evaluate(({ projects, room, selected, module }) => {
      window.__mount = (async ({ projects, room, selected, module }) => {
        (await import('/js/api.js')).setSession({ csrf_token: 'token', id: 'usr_1', owner: true, admin: true });
        const { KnowledgePanel } = await import(module);
        window.__room = room; window.__dialogs = [];
        window.__knowledge = new KnowledgePanel(() => ({ projects, selectedProjectID: selected }), () => window.__room);
        window.__knowledge.setRoom(room);
      })({ projects, room, selected, module });
      window.__mount.catch(() => {}); // a failed boot is reported by the evaluate below, not as an unhandled rejection
    }, { projects, room, selected, module: KNOWLEDGE });
    await page.evaluate(() => window.__mount);
    return page;
  };
  const view = page => page.evaluate(() => {
    const d = document.querySelector('#knowledge-dialog'), q = s => d.querySelector(s), pane = q('.memory-viewer-pane');
    return { open: d.open, title: q('#knowledge-title').textContent, state: pane?.dataset.state, scope: [!q('#knowledge-scope'), q('#knowledge-scope')?.value ?? null], project: [!q('#knowledge-project'), q('#knowledge-project')?.getAttribute('aria-label') ?? '', q('#knowledge-project')?.value ?? ''],
      enabled: [q('#knowledge-enabled-label').hidden, q('#knowledge-enabled').checked, q('#knowledge-enabled').disabled], off: [!q('#knowledge-off').hidden, q('#knowledge-off').textContent], status: q('#knowledge-status')?.textContent ?? '', add: [q('#knowledge-add').hidden, q('.memory-add-row').hidden],
      clean: [q('.memory-clean-row').hidden, q('#knowledge-clean')?.textContent, q('#knowledge-clean')?.disabled], error: q('#knowledge-error').textContent,
      records: [...d.querySelectorAll('.knowledge-record')].map(card => [card.querySelector('.memory-scope-badge').textContent, card.querySelector('.memory-row-header code').textContent, card.querySelector('.memory-meta').textContent.replace(/ · [^·]*$/, ''), card.querySelector('textarea').value, card.querySelector('textarea').readOnly, [...card.querySelectorAll('.memory-row-actions button')].map(b => b.textContent)]),
      empty: q('#knowledge-records .empty-state:not(#knowledge-status)')?.textContent ?? null, usage: [...d.querySelectorAll('.memory-usage-row')].map(row => [[...row.querySelector('.memory-usage-meta').children].map(c => c.textContent).filter(Boolean).join(' '), row.querySelector('[role=progressbar]').getAttribute('aria-valuenow'), row.querySelector('[role=progressbar] span').style.width]) };
  });
  const ready = () => document.querySelector('#knowledge-dialog .memory-viewer-pane')?.dataset.state === 'ready';
  const settle = page => rootedEvaluate(page, () => new Promise(resolve => setTimeout(resolve, 80)));
  const calls = (page, method) => page.evaluate(method => window.__requests.filter(request => request.method === method).map(request => [request.path, request.body]), method);
  const waitRequest = async (page, method, requestPath) => {
    await page.waitForFunction((method, requestPath) => window.__requests.some(request => !request.answered && request.method === method && request.path.split('?')[0] === requestPath), {}, method, requestPath);
    return page.evaluate((method, requestPath) => window.__requests.findIndex(request => !request.answered && request.method === method && request.path.split('?')[0] === requestPath), method, requestPath);
  };
  const answer = (page, index, status, body) => page.evaluate((index, status, body) => window.__answer(index, status, body), index, status, body);
  const opened = async (page, scope) => { await page.$eval('#knowledge-toggle', el => el.click()); await page.waitForFunction(() => document.querySelector('#knowledge-dialog').open && document.querySelector('#knowledge-dialog .memory-viewer-pane')?.dataset.state === 'ready'); if (scope) { await page.select('#knowledge-scope', scope); await page.waitForFunction(() => document.querySelector('#knowledge-dialog .memory-viewer-pane')?.dataset.state === 'ready'); await settle(page); } };
  const confirmOk = async page => { await page.waitForFunction(() => document.querySelector('#app-dialog')?.open); await page.$eval('#app-dialog .app-dialog-ok', el => el.click()); };
  try {
    // The viewer opens on everything visible: one read per scope, the status line, usage per scope, records read-only where the person cannot edit.
    {
      const page = await mount();
      await opened(page);
      const all = await view(page);
      assert.deepEqual(all, {
        open: true, title: 'Memory', state: 'ready', scope: [false, 'all'], project: [false, 'Project facts from', 'p1'], enabled: [true, true, false], off: [false, "Memory is off for Alpha: agents do not get its project facts, and saved records stay available."], status: '', add: [true, true], clean: [false, 'Clear all', false],
        error: '', empty: null,
        records: [['Project facts', 'Alpha', 'v2 · owner', 'Deploy with ops/deploy.sh', false, ['Save', 'Delete']], ['Project facts', 'Alpha', 'v2 · owner', 'Small commits', false, ['Save', 'Delete']],
          ['User profile', 'owner', 'v2 · owner', 'Answers in Czech', false, ['Save', 'Delete', 'Deactivate']], ['Shared notes', 'global', 'Inactive · v2 · owner', 'Use the staging bucket', true, []]],
        usage: [['Project facts Alpha 38/4096 · 2 records', '38', '1%'], ['User profile owner 16/2048 · 1 record', '16', '1%'], ['Shared notes 22/2048 · 1 record', '22', '1%']] });
      assert.deepEqual((await calls(page, 'GET')).map(([p]) => p).sort(), [PROJECT, PROFILE, SHARED].sort());
      assert.deepEqual(await page.$$eval('#knowledge-project option', options => options.map(o => [o.value, o.textContent])), [['p1', 'Alpha'], ['p2', 'Beta']]);
      await page.$eval('#knowledge-close', el => el.click());
      assert.equal(await page.$eval('#knowledge-dialog', el => el.open), false);
      await page.close();
    }
    // The scopes: project facts (with the memory switch), user profiles (with the user box) and shared notes; each reads its own path.
    {
      const page = await mount({ auto: { ...base(), [`PUT ${PROJECT}-enabled`]: {}, 'PUT /api/projects/p1/memory-enabled': {} } });
      await opened(page, 'project');
      const project = await view(page);
      assert.deepEqual([project.title, project.scope, project.project, project.enabled, project.status, project.add, project.clean], ['Memory', [false, 'project'], [false, 'Project', 'p1'], [false, true, false], '', [false, true], [false, 'Clear filtered', false]]);
      await page.$eval('#knowledge-enabled', el => el.click());
      await page.waitForFunction(() => window.__requests.some(request => request.method === 'PUT'));
      assert.deepEqual((await calls(page, 'PUT'))[0], ['/api/projects/p1/memory-enabled', { enabled: false }]);
      await page.select('#knowledge-scope', 'user_profile');
      await page.waitForFunction(() => document.querySelector('#knowledge-scope').value === 'user_profile' && document.querySelector('.memory-viewer-pane')?.dataset.state === 'ready');
      await settle(page);
      const profile = await view(page);
      assert.deepEqual([profile.project[0], profile.enabled[0], profile.add, profile.status], [true, true, [false, false], '']);
      assert.deepEqual(profile.records[0].slice(0, 3), ['User profile', 'owner', 'v2 · owner']);
      assert.deepEqual(profile.usage, [['User profile owner 16/2048 · 1 record', '16', '1%']]);
      await page.select('#knowledge-scope', 'agent_shared_notes');
      await page.waitForFunction(() => document.querySelector('#knowledge-scope').value === 'agent_shared_notes' && document.querySelector('.memory-viewer-pane')?.dataset.state === 'ready');
      await settle(page);
      assert.deepEqual(await page.evaluate(() => [document.querySelector('#knowledge-add').hidden, [...document.querySelectorAll('.memory-usage-row')].map(row => row.querySelector('.memory-usage-meta').textContent)]), [true, ['Shared notes22/2048 · 1 record']]);
      await page.close();
    }
    // Records: add, save, delete (asked first, with the revision), the activation of a global one, and clearing the view one request each.
    {
      const page = await mount({ auto: { ...base(), [`POST ${PROJECT}`]: {}, [`PUT ${PROJECT}/k1`]: {}, [`DELETE ${PROJECT}/k2`]: {}, [`PUT ${PROFILE}/g1/activation`]: {}, [`DELETE ${PROFILE}/g1`]: {} } });
      await opened(page, 'project');
      await page.evaluate(() => { const form = document.querySelector('#knowledge-add'); form.elements.body.value = 'A new fact'; form.requestSubmit(); });
      await page.waitForFunction(() => window.__requests.some(request => request.method === 'POST'));
      assert.deepEqual((await calls(page, 'POST'))[0], [PROJECT, { body: 'A new fact' }]);
      await page.waitForFunction(() => document.querySelector('#knowledge-add').elements.body.value === '');
      assert.equal(await page.$eval('.knowledge-record:first-child .knowledge-save', el => el.disabled), true, 'Save waits for an edit');
      await page.$eval('.knowledge-record:first-child textarea', el => { el.value = 'Edited'; el.dispatchEvent(new Event('input', { bubbles: true })); });
      await page.waitForFunction(() => !document.querySelector('.knowledge-record:first-child .knowledge-save').disabled);
      // A keystroke that leaves the measured height as it was must not leave the field at height:auto (the reset the measurement needs is drawn
      // away again: the state did not change, so nothing redrew it).
      assert.match(await page.$eval('.knowledge-record:first-child textarea', el => new Promise(resolve => requestAnimationFrame(() => resolve(el.style.height)))), /^\d+(\.\d+)?px$/, 'the field keeps its measured height after an edit that does not change it');
      // Hierarchy: Save is the primary button once there is something to save, and the plain buttons (Refresh, Deactivate) are the theme's, not a browser-light fill.
      assert.deepEqual(await page.evaluate(() => { const first = document.querySelector('.knowledge-record:first-child'), plain = first.querySelector('.knowledge-activation') || document.querySelector('#knowledge-refresh'); return [first.querySelector('.knowledge-save').classList.contains('btn-primary'), getComputedStyle(plain).backgroundColor !== 'rgb(239, 239, 239)']; }), [true, true], 'Save leads when enabled, and the plain buttons are not white');
      // A long record is shown whole (up to a limit), not cut after three lines behind a nested scroll.
      assert.equal(await page.$eval('.knowledge-record:first-child textarea', el => { el.value = 'line\n'.repeat(12); el.dispatchEvent(new Event('input', { bubbles: true })); return new Promise(resolve => requestAnimationFrame(() => resolve(el.clientHeight >= el.scrollHeight - 2))); }), true, 'the record field grows with its text');
      await page.$eval('.knowledge-record:first-child textarea', el => { el.value = 'Edited'; el.dispatchEvent(new Event('input', { bubbles: true })); });
      await page.$eval('.knowledge-record:first-child .knowledge-save', el => el.click());
      await page.waitForFunction(() => window.__requests.some(request => request.method === 'PUT'));
      assert.deepEqual((await calls(page, 'PUT'))[0], [`${PROJECT}/k1`, { body: 'Edited', rev: 2, scope_key: 'p1' }]);
      await page.$eval('.knowledge-record:nth-child(2) .knowledge-delete', el => el.click());
      assert.ok((await page.$eval('#app-dialog', el => el.textContent)).includes('Delete this record?'));
      await confirmOk(page);
      await page.waitForFunction(() => window.__requests.some(request => request.method === 'DELETE'));
      assert.deepEqual((await calls(page, 'DELETE'))[0], [`${PROJECT}/k2?rev=2&scope_key=p1`, null]);
      await page.select('#knowledge-scope', 'user_profile');
      await page.waitForFunction(() => document.querySelector('#knowledge-scope').value === 'user_profile' && document.querySelector('.knowledge-record'));
      await page.evaluate(() => [...document.querySelectorAll('.knowledge-record .memory-row-actions button')].find(b => b.textContent === 'Deactivate').click());
      await page.waitForFunction(() => window.__requests.some(request => request.path.endsWith('/activation')));
      assert.deepEqual((await calls(page, 'PUT')).at(-1), [`${PROFILE}/g1/activation`, { scope_key: 'usr_1', rev: 2, active: false }]);
      await page.$eval('#knowledge-clean', el => el.click());
      assert.ok((await page.$eval('#app-dialog', el => el.textContent)).includes('Delete 1 of the records in this view? This cannot be undone.'));
      await confirmOk(page);
      await page.waitForFunction(() => window.__requests.filter(request => request.method === 'DELETE').length === 2);
      assert.equal((await calls(page, 'DELETE')).at(-1)[0], `${PROFILE}/g1?rev=2&scope_key=usr_1`);
      await page.close();
      const failing = await mount({ auto: { ...base(), [`DELETE ${PROJECT}/k1`]: {}, [`DELETE ${PROJECT}/k2`]: { status: 409, body: { message: 'It changed' } }, [`PUT ${PROJECT}/k1`]: { status: 409, body: { message: 'Revision is stale' } }, [`POST ${PROJECT}`]: { status: 400, body: { message: 'Too long' } } } });
      await opened(failing, 'project');
      await failing.evaluate(() => { const form = document.querySelector('#knowledge-add'); form.elements.body.value = 'x'; form.requestSubmit(); });
      await failing.waitForFunction(() => document.querySelector('#knowledge-error').textContent === 'Too long');
      await failing.$eval('.knowledge-record:first-child textarea', el => { el.value = 'changed'; el.dispatchEvent(new Event('input', { bubbles: true })); });
      await failing.waitForFunction(() => !document.querySelector('.knowledge-record:first-child .knowledge-save').disabled);
      await failing.$eval('.knowledge-record:first-child .knowledge-save', el => el.click());
      await failing.waitForFunction(() => document.querySelector('#knowledge-error').textContent === 'Revision is stale');
      await failing.$eval('#knowledge-clean', el => el.click());
      await confirmOk(failing);
      await failing.waitForFunction(() => window.__requests.filter(request => request.method === 'DELETE').length === 2);
      await settle(failing);
      assert.deepEqual((await calls(failing, 'DELETE')).map(([p]) => p), [`${PROJECT}/k1?rev=2&scope_key=p1`, `${PROJECT}/k2?rev=2&scope_key=p1`], 'each record is one request, and a refusal does not stop the list being read again');
      assert.equal(await failing.$eval('#knowledge-error', el => el.textContent), 'Deleted 1 of 2: It changed', 'the account of a partial clear stays on screen after the list is read again');
      await failing.close();
    }
    // A read that is answered late: the newer view wins and the late answer draws nothing.
    {
      const page = await mount({ auto: {} });
      await page.$eval('#knowledge-toggle', el => el.click());
      await page.waitForFunction(() => window.__requests.length === 3);
      await page.evaluate(() => { document.querySelector('#knowledge-scope').value = 'project'; document.querySelector('#knowledge-scope').dispatchEvent(new Event('change', { bubbles: true })); });
      await page.waitForFunction(() => window.__requests.length === 4);
      await answer(page, 3, 200, base()[`GET ${PROJECT}`]);
      await page.waitForFunction(() => /38\/4096/.test(document.querySelector('.memory-usage-meta')?.textContent || ''));
      assert.equal(await page.$eval('.memory-usage-bar', el => el.dataset.level), 'ok', 'a scope far from its cap carries no near-full mark');
      await answer(page, 0, 200, { records: [record('old', 'Late answer')], enabled: true, can_edit: true, cap_bytes: 4096 });
      await answer(page, 1, 200, base()[`GET ${PROFILE}`]); await answer(page, 2, 200, base()[`GET ${SHARED}`]);
      await settle(page);
      assert.deepEqual(await page.evaluate(() => [document.querySelector('#knowledge-scope').value, [...document.querySelectorAll('.knowledge-record textarea')].map(t => t.value)]), ['project', ['Deploy with ops/deploy.sh', 'Small commits']], 'a view the person left does not draw');
      await page.evaluate(other => { window.__auto['GET /api/projects/p2/memory'] = other; }, base()[`GET ${OTHER}`]);
      await page.select('#knowledge-project', 'p2');
      await page.waitForFunction(() => !document.querySelector('#knowledge-off').hidden && /Beta/.test(document.querySelector('#knowledge-off').textContent));
      assert.equal(await page.$eval('#knowledge-off', el => el.textContent), 'Memory is off for Beta: agents do not get its project facts, and saved records stay available.');
      assert.equal(await page.$eval('#knowledge-records .empty-state', el => el.textContent), 'No project facts saved.');
      await page.close();
    }
    // An event for what is on screen reads it again and keeps the records; an event for something else, or with the viewer closed, does nothing.
    {
      const page = await mount();
      await opened(page, 'project');
      const before = (await calls(page, 'GET')).length;
      await page.evaluate(() => { const k = window.__knowledge; k.onEvent({ kind: 'knowledge_created', project_id: 'p2' }); k.onEvent({ kind: 'message_created', project_id: 'p1' }); k.onEvent({ kind: 'global_knowledge_created' }); });
      await settle(page);
      assert.equal((await calls(page, 'GET')).length, before, 'events about other things send no read');
      await page.evaluate(() => { window.__auto[`GET /api/projects/p1/memory`] = { records: [{ id: 'k9', body: 'Fresh', rev: 1, scope_id: 'p1', author_kind: 'user', author_id: 'u', updated_at: '2020-01-01T00:00:00Z' }], enabled: true, can_edit: true, cap_bytes: 4096 }; window.__knowledge.onEvent({ kind: 'knowledge_created', project_id: 'p1' }); });
      await page.waitForFunction(() => document.querySelector('.knowledge-record textarea')?.value === 'Fresh');
      await page.$eval('#knowledge-close', el => el.click());
      const closed = (await calls(page, 'GET')).length;
      await page.evaluate(() => window.__knowledge.onEvent({ kind: 'knowledge_created', project_id: 'p1' }));
      await settle(page);
      assert.equal((await calls(page, 'GET')).length, closed, 'a closed viewer reads nothing');
      await page.close();
    }
    // Task notes and the project's own facts open from the room's button; a room that is neither has no button; no project says so.
    {
      const page = await mount();
      await page.evaluate(() => window.__knowledge.openRecord('user_profile', 'usr_2', 'g2'));
      await page.waitForFunction(() => document.querySelector('#knowledge-error').textContent === 'Unavailable');
      assert.equal((await view(page)).records.some(item => item[3] === 'Answers in Czech'), true, 'the visible profile still loads');
      await page.close();
    }
    {
      const page = await mount({ auto: { ...base(), 'GET /api/rooms/r1/task-notes': { records: [record('t1', 'Check the redirect', { scope_id: 'r1' })], can_edit: true, cap_bytes: 1000 } } });
      assert.deepEqual(await page.evaluate(() => { const b = document.querySelector('#task-notes-toggle'); return [b.hidden, b.title, b.getAttribute('aria-label')]; }), [false, 'Task notes', 'Task notes']);
      await page.$eval('#task-notes-toggle', el => el.click());
      await page.waitForFunction(() => document.querySelector('.knowledge-record'));
      const task = await view(page);
      assert.deepEqual([task.title, task.scope[0], task.project[0], task.enabled[0], task.status, task.add[0], task.records.map(r => r[3]), task.records[0].slice(0, 3), task.usage], ['Notes · Fix login', true, true, true, '', false, ['Check the redirect'], ['Task notes', 'Fix login', 'v2 · owner'], [['Task notes 18/1000 · 1 record', '18', '2%']]]);
      await page.$eval('#knowledge-close', el => el.click());
      await page.evaluate(() => { window.__room = { id: 'h', kind: 'home', project_id: 'p1' }; window.__knowledge.setRoom(window.__room); });
      assert.deepEqual(await page.evaluate(() => { const b = document.querySelector('#task-notes-toggle'); return [b.hidden, b.title]; }), [false, 'Project memory']);
      await page.$eval('#task-notes-toggle', el => el.click());
      await page.waitForFunction(() => document.querySelector('#knowledge-scope')?.value === 'project' && document.querySelector('.knowledge-record'));
      await page.$eval('#knowledge-close', el => el.click());
      await page.evaluate(() => { window.__knowledge.setRoom({ id: 'd', kind: 'dm' }); });
      assert.equal(await page.$eval('#task-notes-toggle', el => el.hidden), true);
      await page.close();
      const none = await mount({ projects: [], selected: '' });
      await none.$eval('#knowledge-toggle', el => el.click());
      await none.waitForFunction(() => document.querySelector('#knowledge-status')?.textContent === 'Choose a project.');
      assert.equal(await none.$eval('#knowledge-add', el => el.hidden), true);
      await none.close();
    }
    // A read that fails says why and hides the form.
    {
      const page = await mount({ auto: { ...base(), [`GET ${PROJECT}`]: { status: 500, body: { message: 'The store is down' } } } });
      await opened(page, 'project').catch(() => {});
      await page.waitForFunction(() => document.querySelector('#knowledge-error').textContent === 'The store is down');
      assert.deepEqual(await page.evaluate(() => [document.querySelector('#knowledge-status')?.textContent ?? '', document.querySelector('#knowledge-add').hidden]), ['', true]);
      await page.close();
    }
    // What was begun on a view the person has left does not touch the view they are on; a destroyed viewer sends and draws nothing.
    {
      const page = await mount();
      await opened(page, 'project');
      await page.$eval('#knowledge-enabled', el => el.click());
      const toggle = await waitRequest(page, 'PUT', '/api/projects/p1/memory-enabled');
      await page.select('#knowledge-project', 'p2');
      await page.waitForFunction(() => !document.querySelector('#knowledge-off').hidden);
      const reads = (await calls(page, 'GET')).length;
      await answer(page, toggle, 500, { message: 'Could not save' });
      await settle(page);
      assert.deepEqual(await page.evaluate(() => [document.querySelector('#knowledge-error').textContent, document.querySelector('#knowledge-project').value]), ['', 'p2'], 'a refusal for the project that was left is not shown on the new one');
      assert.equal((await calls(page, 'GET')).length, reads, 'and nothing is read again for it');
      await page.close();
      const clearing = await mount({ auto: { ...base(), [`DELETE ${PROJECT}/k2`]: {} } });
      await opened(clearing, 'project');
      await clearing.$eval('#knowledge-clean', el => el.click());
      await confirmOk(clearing);
      const first = await waitRequest(clearing, 'DELETE', `${PROJECT}/k1`);
      await clearing.select('#knowledge-scope', 'user_profile');
      await answer(clearing, first, 200, {});
      await settle(clearing);
      assert.deepEqual((await calls(clearing, 'DELETE')).map(([p]) => p.split('?')[0]), [`${PROJECT}/k1`], 'clearing stops once the person has left the view');
      await clearing.close();
      const asking = await mount();
      await opened(asking, 'project');
      await asking.$eval('.knowledge-record:first-child .knowledge-delete', el => el.click());
      await asking.waitForFunction(() => document.querySelector('#app-dialog')?.open);
      await asking.evaluate(() => { document.querySelector('#knowledge-scope').value = 'user_profile'; document.querySelector('#knowledge-scope').dispatchEvent(new Event('change', { bubbles: true })); });
      await asking.$eval('#app-dialog .app-dialog-ok', el => el.click());
      await settle(asking);
      assert.equal((await calls(asking, 'DELETE')).length, 0, 'a deletion confirmed after the view changed sends nothing');
      await asking.close();
      const adding = await mount({ auto: { ...base() } });
      await opened(adding, 'project');
      await adding.evaluate(() => { const form = document.querySelector('#knowledge-add'); form.elements.body.value = 'Old draft'; form.requestSubmit(); });
      const post = await waitRequest(adding, 'POST', PROJECT);
      await adding.select('#knowledge-scope', 'user_profile');
      await adding.waitForFunction(() => document.querySelector('#knowledge-scope').value === 'user_profile' && document.querySelector('.knowledge-record'));
      await adding.evaluate(() => { document.querySelector('#knowledge-add').elements.body.value = 'New draft'; });
      const readsBefore = (await calls(adding, 'GET')).length;
      await answer(adding, post, 200, {});
      await settle(adding);
      assert.deepEqual(await adding.evaluate(() => document.querySelector('#knowledge-add').elements.body.value), 'New draft', 'an add answered after the view changed does not clear the new view\'s draft');
      assert.equal((await calls(adding, 'GET')).length, readsBefore, 'and reads nothing for it');
      await adding.close();
      const sweeping = await mount({ auto: { ...base() } });
      await opened(sweeping, 'project');
      await sweeping.$eval('#knowledge-clean', el => el.click());
      await confirmOk(sweeping);
      const del = await waitRequest(sweeping, 'DELETE', `${PROJECT}/k1`);
      await sweeping.select('#knowledge-scope', 'user_profile');
      await sweeping.waitForFunction(() => document.querySelector('#knowledge-scope').value === 'user_profile' && document.querySelector('.knowledge-record'));
      const sweepReads = (await calls(sweeping, 'GET')).length;
      await answer(sweeping, del, 200, {});
      await settle(sweeping);
      assert.equal((await calls(sweeping, 'GET')).length, sweepReads, 'a clear finishing after the view changed reads nothing for the new view');
      assert.equal(await sweeping.$eval('#knowledge-clean', el => el.disabled), false, 'and does not leave the new view locked');
      await sweeping.close();
      const toggles = await mount();
      await opened(toggles, 'project');
      await toggles.$eval('#knowledge-enabled', el => el.click());
      const older = await waitRequest(toggles, 'PUT', '/api/projects/p1/memory-enabled');
      await toggles.select('#knowledge-project', 'p2');
      await toggles.waitForFunction(() => !document.querySelector('#knowledge-off').hidden);
      await toggles.evaluate(() => { document.querySelector('#knowledge-enabled').disabled = false; });
      await toggles.$eval('#knowledge-enabled', el => el.click());
      const newer = await waitRequest(toggles, 'PUT', '/api/projects/p2/memory-enabled');
      await answer(toggles, older, 200, {});
      await settle(toggles);
      assert.equal(await toggles.$eval('#knowledge-enabled', el => el.disabled), true, 'the older toggle finishing does not unlock the newer one');
      await answer(toggles, newer, 200, {});
      await toggles.waitForFunction(() => !document.querySelector('#knowledge-enabled').disabled);
      await toggles.close();
      const closing = await mount();
      await opened(closing, 'project');
      await closing.$eval('#knowledge-enabled', el => el.click());
      const held = await waitRequest(closing, 'PUT', '/api/projects/p1/memory-enabled');
      await closing.$eval('#knowledge-close', el => el.click());
      const closedReads = (await calls(closing, 'GET')).length;
      await answer(closing, held, 200, {});
      await settle(closing);
      assert.equal((await calls(closing, 'GET')).length, closedReads, 'a memory switch answered after the viewer was closed reads nothing');
      await closing.close();
      const gone = await mount({ auto: {} });
      await gone.$eval('#knowledge-toggle', el => el.click());
      await gone.waitForFunction(() => window.__requests.length === 3);
      await gone.evaluate(() => window.__knowledge.destroy());
      await answer(gone, 0, 200, base()[`GET ${PROJECT}`]); await answer(gone, 1, 200, base()[`GET ${PROFILE}`]); await answer(gone, 2, 200, base()[`GET ${SHARED}`]);
      await settle(gone);
      assert.deepEqual(await gone.evaluate(() => [document.querySelectorAll('.knowledge-record').length, window.__requests.length]), [0, 3], 'a read answered after destroy draws nothing');
      await gone.evaluate(async () => { const k = window.__knowledge; k.onEvent({ kind: 'knowledge_created', project_id: 'p1' }); await k.openProject(); await k.openTask(); await k.store.add('x'); await k.store.save({ id: 'k', rev: 1, scope_id: 'p1' }, 'y'); await k.store.changeEnabled(true); await k.store.clean(); });
      assert.equal(await gone.evaluate(() => window.__requests.length), 3, 'a destroyed viewer sends nothing');
      await gone.close();
    }
    // A memory link without a revision keeps its old routes (a pending record opens the review); a link naming a revision opens the
    // read-only history at that exact snapshot with the nearest lower snapshot's diff, never redirecting into a pending review.
    // The history button, Back to current, first-revision, gap, deleted and unavailable states, and diff screenshots are covered.
    {
      const pending = record('g1', 'Suggested text', { scope: 'user_profile', scope_id: 'usr_1', approved_body: 'Accepted text', pending_action: 'update', can_review: true, can_history: true, rev: 3 });
      const rev3 = revision('g1', 3, 'New **line**\nkeep', { scope: 'user_profile', scope_id: 'usr_1', scope_label: 'owner', pending_action: 'update', approved_body: 'Old **line**\nkeep' });
      const rev2 = revision('g1', 2, 'Old **line**\nkeep', { scope: 'user_profile', scope_id: 'usr_1', scope_label: 'owner' });
      const rev1 = revision('g1', 1, 'First **body**', { scope: 'user_profile', scope_id: 'usr_1', scope_label: 'owner' });
      const revisions = history('g1', 'user_profile', 'usr_1', [rev3, rev2, rev1]);
      const page = await mount({ auto: { ...base(),
        [`GET ${PROFILE}`]: { records: [pending], can_edit: true, cap_bytes: 2048 },
        [`GET ${PROFILE}/g1/review`]: pending,
        [`GET ${PROFILE}/g1/history`]: revisions,
        [`GET ${PROFILE}/g1/history/3`]: rev3,
        [`GET ${PROFILE}/g1/history/2`]: rev2,
        [`GET ${PROFILE}/g1/history/1`]: rev1,
        [`GET ${PROFILE}/missing/history`]: { status: 404, body: { error: 'not_found', message: 'memory record or revision not found' } },
        [`GET ${PROFILE}/missing/history/1`]: { status: 404, body: { error: 'not_found', message: 'memory record or revision not found' } },
      } });
      await page.evaluate(() => window.__knowledge.openRecord('user_profile', 'usr_1', 'g1'));
      await page.waitForSelector('.memory-review-content');
      await page.$eval('#knowledge-close', el => el.click());
      await page.evaluate(() => window.__knowledge.openRecord('user_profile', 'usr_1', 'g1', undefined, 3));
      await page.waitForSelector('.memory-history-content[data-rev="3"]');
      assert.equal(await page.$('.memory-review-content'), null, 'a revision link does not redirect into a pending review');
      assert.deepEqual(await page.evaluate(() => document.querySelector('.memory-history-content .memory-history-body strong')?.textContent), 'line', 'the exact snapshot body renders Markdown');
      assert.deepEqual(await page.$$eval('.memory-history-pane .memory-review-line', nodes => nodes.map(node => [node.className, node.querySelector('code').textContent])), [
        ['memory-review-line is-remove', 'Old **line**'], ['memory-review-line is-add', 'New **line**'], ['memory-review-line is-same', 'keep']], 'revision 3 diffs against the nearest lower revision 2');
      assert.deepEqual((await calls(page, 'GET')).filter(([p]) => p.includes('/history')).map(([p]) => p), [`${PROFILE}/g1/history?scope_key=usr_1`, `${PROFILE}/g1/history/3?scope_key=usr_1`], 'the exact revision and its history list are read');
      await page.$eval('.knowledge-history-back', el => el.click());
      await page.waitForSelector('.knowledge-record[data-id="g1"]');
      assert.equal(await page.$('.memory-history-content'), null, 'Back to current returns to the scope list');
      await page.$eval('.knowledge-record[data-id="g1"] .knowledge-history', el => el.click());
      await page.waitForSelector('.memory-history-content[data-rev="3"]');
      assert.deepEqual((await calls(page, 'GET')).filter(([p]) => p.endsWith('/g1/history?scope_key=usr_1')).length, 2, 'the card History button opens the newest snapshot through the same history list');
      await page.evaluate(() => window.__knowledge.openRecord('user_profile', 'usr_1', 'g1', undefined, 2));
      await page.waitForSelector('.memory-history-content[data-rev="2"]');
      await page.$eval('.memory-history-pane .memory-review-layout button:last-child', button => button.click());
      assert.equal(await page.$$eval('.memory-history-pane .memory-review-split-row', rows => rows.length), 2);
      await page.evaluate(() => window.__knowledge.openRecord('user_profile', 'usr_1', 'g1', undefined, 1));
      await page.waitForSelector('.memory-history-content[data-rev="1"]');
      assert.equal(await page.$('.memory-history-pane .memory-review-diff'), null, 'revision 1 shows its body with no diff');
      assert.deepEqual(await page.evaluate(() => document.querySelector('.memory-history-body strong')?.textContent), 'body', 'revision 1 shows the first body');
      assert.equal(await page.$('.memory-history-missing'), null);
      // Light, dark, both high-contrast themes and a phone width render the revision diff without horizontal overflow.
      const shots = path.join(__dirname, '..', '.aimebu', 'memory-history-shots');
      fs.mkdirSync(shots, { recursive: true });
      await page.evaluate(() => window.__knowledge.openRecord('user_profile', 'usr_1', 'g1', undefined, 3));
      await page.waitForSelector('.memory-history-content[data-rev="3"]');
      for (const [name, theme, viewport] of [['desktop-light', 'light', { width: 1280, height: 900 }], ['desktop-dark', '', { width: 1280, height: 900 }], ['desktop-hc-dark', 'high-contrast-dark', { width: 1280, height: 900 }], ['desktop-hc-light', 'high-contrast-light', { width: 1280, height: 900 }], ['phone-light', 'light', { width: 390, height: 844 }]]) {
        await page.setViewport(viewport);
        await page.evaluate(theme => { if (theme) document.documentElement.dataset.theme = theme; else document.documentElement.removeAttribute('data-theme'); }, theme);
        await settle(page);
        assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1), true, `${name}: the history diff fits the viewport`);
        const colors = await page.evaluate(() => ['.memory-review-line.is-add', '.memory-review-line.is-remove'].map(selector => getComputedStyle(document.querySelector(`.memory-history-pane ${selector}`)).backgroundColor));
        assert.ok(colors.every(color => color && color !== 'rgba(0, 0, 0, 0)'), `${name}: added and removed lines carry a visible diff background: ${colors}`);
        await page.screenshot({ path: path.join(shots, `${name}.png`) });
      }
      await page.evaluate(() => document.documentElement.removeAttribute('data-theme'));
      await page.setViewport({ width: 1280, height: 900 });
      await page.evaluate(() => window.__knowledge.openRecord('user_profile', 'usr_1', 'missing', undefined, 1));
      await page.waitForFunction(() => document.querySelector('#knowledge-error')?.textContent === 'Unavailable');
      assert.equal(await page.$('.memory-history-content'), null, 'an unknown record or revision shows an unavailable state');
      await page.close();
    }
    // A knowledge history body has no entity context, so an unresolved #room_ token stays verbatim instead of #unknown-room.
    {
      const rawRoom = '#room_01MISSING000000000000000000';
      const rev = revision('raw1', 1, `Room ${rawRoom} stays`, { scope: 'project', scope_id: 'p1' });
      const page = await mount({ auto: { ...base(),
        [`GET ${PROJECT}`]: { records: [record('raw1', `Room ${rawRoom} stays`, { rev: 1, can_history: true })], enabled: true, can_edit: true, cap_bytes: 4096 },
        [`GET ${PROJECT}/raw1/history`]: history('raw1', 'project', 'p1', [rev]),
        [`GET ${PROJECT}/raw1/history/1`]: rev,
      } });
      await opened(page, 'project');
      await page.evaluate(() => window.__knowledge.openRecord('project', 'p1', 'raw1', undefined, 1));
      await page.waitForSelector('.memory-history-content[data-rev="1"]');
      assert.deepEqual(await page.$eval('.memory-history-body .md-rendered', node => ({ text: node.textContent, roomRefs: node.querySelectorAll('.room-ref').length })),
        { text: `Room ${rawRoom} stays`, roomRefs: 0 }, 'a knowledge history body keeps an unresolved #room_ token verbatim');
      await page.close();
    }
    // A gap in the snapshots says no earlier version was recorded; a tombstone revision is still viewable and diffs its removal.
    {
      const rev5 = revision('p1r', 5, 'Fifth text', { scope: 'project', scope_id: 'p1' });
      const deleted = revision('p1r', 4, '', { scope: 'project', scope_id: 'p1', deleted: true, active: false, author_kind: 'user', author_id: 'usr_1' });
      const rev3 = revision('p1r', 3, 'Old text', { scope: 'project', scope_id: 'p1' });
      const page = await mount({ auto: { ...base(),
        [`GET ${PROJECT}`]: { records: [record('p1r', 'Fifth text', { rev: 5, can_history: true })], enabled: true, can_edit: true, cap_bytes: 4096 },
        [`GET ${PROJECT}/p1r/history`]: history('p1r', 'project', 'p1', [rev5, deleted, rev3], false),
        [`GET ${PROJECT}/p1r/history/5`]: rev5,
        [`GET ${PROJECT}/p1r/history/4`]: deleted,
      } });
      await opened(page, 'project');
      await page.evaluate(() => window.__knowledge.openRecord('project', 'p1', 'p1r', undefined, 5));
      await page.waitForSelector('.memory-history-content[data-rev="5"]');
      // Revision 5's nearest lower recorded revision is 3, so the tombstone at 4 is not chosen for it.
      assert.ok((await page.$eval('.memory-history-body', node => node.textContent)).includes('Fifth text'));
      assert.equal(await page.$('.memory-history-missing'), null);
      await page.evaluate(() => window.__knowledge.openRecord('project', 'p1', 'p1r', undefined, 4));
      await page.waitForSelector('.memory-history-content[data-rev="4"]');
      assert.ok((await page.$eval('.memory-history-body', node => node.textContent)).includes('This record was deleted in this revision.'));
      assert.deepEqual(await page.$$eval('.memory-history-pane .memory-review-line', nodes => nodes.map(node => [node.className, node.querySelector('code').textContent])), [['memory-review-line is-remove', 'Old text']], 'a tombstone diffs against the previous body');
      await page.close();
      // A record whose rev 4 is the only snapshot has a missing earlier revision.
      const gap = revision('gap', 4, 'Only snapshot', { scope: 'project', scope_id: 'p1' });
      const gapPage = await mount({ auto: { ...base(),
        [`GET ${PROJECT}`]: { records: [record('gap', 'Only snapshot', { rev: 4, can_history: true })], enabled: true, can_edit: true, cap_bytes: 4096 },
        [`GET ${PROJECT}/gap/history`]: history('gap', 'project', 'p1', [gap], false),
        [`GET ${PROJECT}/gap/history/4`]: gap,
      } });
      await opened(gapPage, 'project');
      await gapPage.evaluate(() => window.__knowledge.openRecord('project', 'p1', 'gap', undefined, 4));
      await gapPage.waitForSelector('.memory-history-content[data-rev="4"]');
      assert.equal(await gapPage.$eval('.memory-history-missing', node => node.textContent), 'No earlier version recorded.');
      assert.equal(await gapPage.$('.memory-review-diff'), null);
      await gapPage.close();
    }
    // Profile history is hidden for peers: the card offers no History button, and a direct revision link shows unavailable without reading history.
    {
      const peerRecord = record('g1', 'Peer visible profile', { scope_id: 'usr_2', scope_label: 'peer', can_history: false, rev: 2, pending_action: 'update', approved_body: 'Peer visible profile' });
      const page = await mount({ auto: { ...base(), [`GET ${PROFILE}`]: { records: [peerRecord], can_edit: false, cap_bytes: 2048 }, [`GET ${PROFILE}/g1/history`]: history('g1', 'user_profile', 'usr_2', [revision('g1', 2, 'Peer visible profile', { scope: 'user_profile', scope_id: 'usr_2', scope_label: 'peer' })]) } });
      await opened(page, 'user_profile');
      assert.equal(await page.$('.knowledge-history'), null, 'a peer profile card has no History button');
      await page.evaluate(() => window.__knowledge.openRecord('user_profile', 'usr_2', 'g1', undefined, 2));
      await page.waitForFunction(() => document.querySelector('#knowledge-error')?.textContent === 'Unavailable');
      assert.equal((await calls(page, 'GET')).some(([p]) => p.includes('/g1/history')), false, 'a peer revision link does not read the profile history');
      await page.close();
    }
    // Task note history uses the task note path and Back to current returns to the task list.
    {
      const note = record('t1', 'Check the redirect', { scope_id: 'r1', can_history: true, rev: 2 });
      const rev2 = revision('t1', 2, 'Check the redirect', { scope: 'task', scope_id: 'r1' });
      const rev1 = revision('t1', 1, 'Old task note', { scope: 'task', scope_id: 'r1' });
      const page = await mount({ auto: { ...base(),
        'GET /api/rooms/r1/task-notes': { records: [note], can_edit: true, cap_bytes: 1000 },
        'GET /api/rooms/r1/task-notes/t1/history': history('t1', 'task', 'r1', [rev2, rev1]),
      } });
      await page.$eval('#task-notes-toggle', el => el.click());
      await page.waitForSelector('.knowledge-record[data-id="t1"] .knowledge-history');
      await page.$eval('.knowledge-record[data-id="t1"] .knowledge-history', el => el.click());
      await page.waitForSelector('.memory-history-content[data-rev="2"]');
      assert.ok((await calls(page, 'GET')).some(([p]) => p === '/api/rooms/r1/task-notes/t1/history'));
      await page.$eval('.knowledge-history-back', el => el.click());
      await page.waitForSelector('.knowledge-record[data-id="t1"]');
      await page.close();
    }
    // A waiting edit opens the same review from Settings and from a room's memory link.
    // The accepted version renders Markdown, the proposed version shows its raw text (an unclosed marker must not swallow the rest),
    // both diff layouts, and the decision payload stay visible and guarded by the revision.
    {
      const pending = record('g1', 'AIMEBU_API *routes\nkeep', { scope: 'user_profile', scope_id: 'usr_1', scope_label: 'owner', approved_body: 'Old **line**\nkeep', pending_action: 'update', author_kind: 'agent', author_id: 'agt_1', author_name: 'zoe', calling_room_id: 'r1', calling_room_title: 'Fix login', source_message_id: 'msg_1', rev: 3 });
      const route = `${PROFILE}/g1/review`;
      const page = await mount({ auto: { ...base(), [`GET ${PROFILE}`]: { records: [pending], can_edit: true, cap_bytes: 2048 }, [`GET ${route}`]: pending, [`POST ${route}`]: {} } });
      await opened(page, 'user_profile');
      assert.equal(await page.$eval('.knowledge-review', button => button.textContent), 'Review update');
      await page.click('.knowledge-review');
      await page.waitForSelector('.memory-review-content');
      assert.deepEqual(await page.$$eval('.memory-review-versions section:first-child strong', nodes => nodes.map(node => node.textContent)), ['line'], 'the accepted version renders Markdown');
      assert.equal(await page.$eval('.memory-review-versions section:last-child .memory-review-raw', node => node.textContent), 'AIMEBU_API *routes\nkeep', 'the proposed version shows its raw text, markers included');
      assert.deepEqual(await page.$$eval('.memory-review-line', nodes => nodes.map(node => [node.className, node.querySelector('code').textContent])), [
        ['memory-review-line is-remove', 'Old **line**'], ['memory-review-line is-add', 'AIMEBU_API *routes'], ['memory-review-line is-same', 'keep']]);
      await page.$eval('.memory-review-layout button:last-child', button => button.click());
      assert.equal(await page.$$eval('.memory-review-split-row', rows => rows.length), 2);
      await page.$eval('.memory-review-reason textarea', field => { field.value = 'Use the accepted wording'; field.dispatchEvent(new Event('input', { bubbles: true })); });
      await page.$eval('.memory-review-content .btn-danger', button => button.click());
      await page.waitForFunction(() => !document.querySelector('.memory-review-content'));
      assert.deepEqual((await calls(page, 'POST'))[0], [`${route}?scope_key=usr_1`, { action: 'reject', rev: 3, reason: 'Use the accepted wording' }]);
      await page.evaluate(() => window.__knowledge.openRecord('user_profile', 'usr_1', 'g1'));
      await page.waitForSelector('.memory-review-content');
      await page.$eval('.memory-review-content .btn-primary', button => button.click());
      await page.waitForFunction(() => !document.querySelector('.memory-review-content'));
      assert.deepEqual((await calls(page, 'POST'))[1], [`${route}?scope_key=usr_1`, { action: 'approve', rev: 3, reason: '' }]);
      const diff = await rootedEvaluate(page, async () => {
        const { reviewDiff, splitReviewDiff } = await import('/js/pages/knowledge/review-model.js');
        return [reviewDiff('', 'new').map(line => line.kind), reviewDiff('old', '').map(line => line.kind), splitReviewDiff(reviewDiff('old', 'new')).map(row => [row.before?.kind, row.after?.kind])];
      });
      assert.deepEqual(diff, [['add'], ['remove'], [['remove', 'add']]], 'add and removal compare against an empty version');
      await page.close();
    }
    // A profile owner without global edit rights can review their pending note,
    // while the same card offers no direct edit or activation control.
    {
      const pending = record('g1', 'Suggested text', { scope: 'user_profile', scope_id: 'usr_1', approved_body: 'Accepted text', pending_action: 'update', can_review: true });
      const route = `${PROFILE}/g1/review`;
      const page = await mount({ auto: { ...base(), [`GET ${PROFILE}`]: { records: [pending], can_edit: false, cap_bytes: 2048 }, [`GET ${route}`]: pending } });
      await opened(page, 'user_profile');
      assert.equal(await page.$eval('.knowledge-review', button => button.textContent), 'Review update');
      assert.equal(await page.$$('.knowledge-save').then(rows => rows.length), 0);
      assert.equal(await page.$$('.knowledge-delete').then(rows => rows.length), 0);
      await page.click('.knowledge-review');
      await page.waitForSelector('.memory-review-content');
      await page.close();
    }
    assert.deepEqual(errors, [], 'no page errors');
    console.log('knowledge page tests passed');
  } finally {
    await browser.close();
    server.close();
  }
}

main().catch(error => { console.error(error); process.exit(1); });
