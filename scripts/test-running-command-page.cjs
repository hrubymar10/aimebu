// The room badge when a long command (run_command) counts as work, in Chromium with every request held until the test answers
// it. web/ is served as is with its import map and markup, without app.js; no Go server. It follows scripts/test-sidebar-page.cjs
// (the same fixture page and held fetch) and covers only the badge: "Running: <label>" with the command and its test-queue place
// on hover, and back to Idle when the command ends.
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
const MODULE = fs.existsSync(path.join(root, 'js', 'pages', 'sidebar', 'page.js')) ? '/js/pages/sidebar/page.js' : '/js/sidebar.js';
const fixture = fs.readFileSync(path.join(root, 'index.html'), 'utf8').replace(/<script type="module" src="\/js\/app\.js[^"]*"><\/script>/, '');
const types = { '.js': 'text/javascript', '.mjs': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml', '.png': 'image/png' };
const server = http.createServer((req, res) => {
  const url = new URL(req.url, 'http://x');
  if (url.pathname === '/fixture.html') { res.writeHead(200, { 'Content-Type': 'text/html' }); res.end(fixture); return; }
  const file = path.join(root, url.pathname);
  if (!file.startsWith(root) || !fs.existsSync(file) || fs.statSync(file).isDirectory()) { res.writeHead(404); res.end(); return; }
  res.writeHead(200, { 'Content-Type': types[path.extname(file)] || 'application/octet-stream' }); res.end(fs.readFileSync(file));
});

const at = '2026-01-01T10:00:00Z';
const project = { id: 'prj_a', name: 'Alpha', role: 'owner', archived_at: '' };
const room = patch => ({ id: 'rm_build', project_id: 'prj_a', title: 'build', kind: 'task', purpose: 'task', parent_id: 'rm_home', lifecycle: 'open', unread_count: 0, hidden: false, notify: 'default', muted_until: '', member_count: 2, last_activity_at: at, agent_chat: false, lifecycle_rev: 1, ...patch });
const command = queue => ({ id: 'j1', agent_id: 'agt_a', label: 'red store test', cmd: 'go test ./internal/store', started_at: at, ...(queue ? { queue } : {}) });
const rooms = running => [room({ id: 'rm_home', kind: 'home', parent_id: '' }), room(running ? { working: true, working_agents: 1, running_commands: [command(running)] } : {})];

// fetch is held unless a rule answers it: a rule is a body, or { status, body }.
function installFetch(auto) {
  window.__requests = []; window.__auto = auto;
  window.fetch = (input, options = {}) => new Promise((resolve, reject) => {
    const request = { path: String(input), method: options.method || 'GET', answered: false, aborted: false };
    request.answer = (status, body) => { request.answered = true; resolve(new Response(status === 204 ? null : JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })); };
    options.signal?.addEventListener('abort', () => { request.aborted = true; reject(new DOMException('aborted', 'AbortError')); });
    window.__requests.push(request);
    const rule = window.__auto[`${request.method} ${request.path}`];
    if (rule) request.answer(rule.status || 200, rule.status ? rule.body : rule);
  });
  window.__answer = (index, status, body) => window.__requests[index].answer(status, body);
}

async function main() {
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  const origin = `http://127.0.0.1:${server.address().port}`;
  const browser = await puppeteer.launch({ executablePath: chromiumPath(), headless: true, args: ['--no-sandbox', '--disable-setuid-sandbox', '--disable-dev-shm-usage'] });
  const errors = [];
  // The project's room list is not in the rules: the test answers each read itself, first with the running list, then with the idle one.
  const answerAll = () => ({ 'GET /api/agent-dms': { project_id: '', rooms: [], joinable: [] }, 'GET /api/projects': [project] });
  try {
    const page = await browser.newPage();
    page.on('pageerror', error => errors.push(error.message));
    page.on('console', message => { if (message.type() === 'error' && !/Failed to load resource/.test(message.text())) errors.push(message.text()); });
    await gotoPage(page, `${origin}/fixture.html`);
    await page.evaluate(installFetch, answerAll());
    await page.evaluate(list => { window.__idleList = list; }, rooms(0));
    await page.evaluate(list => { window.__runningList = list; }, rooms(2));
    await page.evaluate(() => { document.querySelector('#app-view').hidden = false; });
    await rootedEvaluate(page, async () => {
      (await import('/js/api.js')).setSession({ csrf_token: 'token', id: 'usr_me', owner: true, admin: true });
      await (await import('/js/preferences.js')).loadPreferences('usr_me', { send: async () => ({ preferences: {} }) });
      const { Sidebar } = await import('/js/pages/sidebar/page.js');
      const sidebar = window.__sidebar = new Sidebar(document.querySelector('#projects'), () => {});
      sidebar.bindSort(document.querySelector('#rooms-sort')); sidebar.bindCollapseAll(document.querySelector('#rooms-fold'));
      sidebar.watchPreview(); sidebar.shownSeq = () => 0;
      const loadList = sidebar.load.bind(sidebar);
      sidebar.load = async () => { const result = await loadList(); sidebar.releaseFolds(); return result; };
    });
    await page.evaluate(() => { window.__loading = window.__sidebar.load(); });
    await page.evaluate(() => { const pending = window.__requests.filter(request => request.path === '/api/projects/prj_a/rooms' && !request.answered); pending.forEach(request => request.answer(200, window.__runningList)); });
    await page.evaluate(() => window.__loading);
    await page.evaluate(() => window.__sidebar.releaseFolds()); // no room was activated: the fold release the app does once startup answers
    await page.evaluate(() => window.__sidebar.store.toggleCollapsed('rm_home')); // the fixture starts folded: unfold it
    const badge = () => page.$eval('[data-room-id=rm_build] .room-status', node => ({ text: node.textContent, title: node.title || node.getAttribute('title') || '' }));
    let status = await badge();
    assert.equal(status.text, 'working', 'the badge says "working" like any working room');
    assert.match(status.title, /^go test \.\/internal\/store\nrunning for \d+[:hd]\nTest queue #2$/, 'the hover names the command, its age and its place in the test queue');

    // A long label stays in the tooltip and never covers the room name: a very long room name truncates with an ellipsis before the pill,
    // and the name's box and the pill's box do not overlap (the pill never leaves the sidebar either).
    await page.evaluate(list => { window.__longList = [window.__idleList[0], { ...window.__idleList[1], title: 'a very long room name that must truncate with an ellipsis before the status pill never overlaps it', working: true, working_agents: 1, running_commands: [{ id: 'j2', label: 'sync master + watch CI TestStorePruneKeepsTheOldestTurnsBehindTheCursorUntilTheRoomCloses', cmd: 'go test ./...', started_at: '2026-01-01T10:00:00Z' }] }]; }, 0);
    await page.evaluate(() => window.__sidebar.scheduleRefresh('prj_a'));
    await page.waitForFunction(() => window.__requests.some(request => !request.answered && request.path === '/api/projects/prj_a/rooms'), { timeout: 20000 });
    await page.evaluate(() => {
      const pending = window.__requests.filter(request => request.path === '/api/projects/prj_a/rooms' && !request.answered);
      pending.forEach(request => request.answer(200, window.__longList));
    });
    await page.evaluate(() => window.__sidebar.releaseFolds());
    // The refresh draw re-folds the fixture's project row (the refreshed list is a fresh tree), so the unfold happens right before the
    // measuring, after the redraw has landed, where nothing re-folds after it.
    await rootedEvaluate(page, () => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(() => setTimeout(resolve, 80))))); // the redraw lands
    await page.evaluate(() => { const s = window.__sidebar.store; s.collapsedRooms.delete('rm_home'); s.version.value++; });
    await page.waitForFunction(() => { const row = document.querySelector('[data-room-id=rm_build]'); return row && row.getBoundingClientRect().width > 0; }, { timeout: 10000 });
    await rootedEvaluate(page, () => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
    const long = await page.$eval('[data-room-id=rm_build]', row => {
      const name = row.querySelector('.room-item-name'), pill = row.querySelector('.room-status'), top = row.querySelector('.room-item-top'), sidebar = row.closest('.sidebar');
      const nameBox = name.getBoundingClientRect(), pillBox = pill.getBoundingClientRect(), topBox = top.getBoundingClientRect();
      const nameStyle = getComputedStyle(name);
      return { text: pill.textContent, title: pill.title, nameEnds: nameBox.right, pillStarts: pillBox.left, gap: pillBox.left - nameBox.right,
        nameEllipsized: nameStyle.textOverflow === 'ellipsis' && name.scrollWidth > name.clientWidth, rowInside: topBox.right <= sidebar.getBoundingClientRect().right + 1 };
    });
    assert.equal(long.text, 'working', 'the pill with a long label still reads "working"');
    assert.match(long.title, /^go test \.\/\.\.\./, 'the tooltip carries the command');
    assert.ok(long.nameEllipsized, 'a long room name truncates with an ellipsis before the pill');
    assert.ok(long.gap >= -1, `the name ends before the pill starts (gap ${long.gap.toFixed(1)}px)`);
    assert.ok(long.rowInside, 'the row stays inside the sidebar');

    // The command ends: the page re-asks for the list (a scheduleRefresh the turn events trigger) and the same row falls back to Idle.
    // The room list is held, not auto-answered, so each read is answered by hand: first the running list, then the idle one.
    await page.evaluate(() => window.__sidebar.scheduleRefresh('prj_a'));
    await page.waitForFunction(() => window.__requests.some(request => !request.answered && request.path === '/api/projects/prj_a/rooms'), { timeout: 20000 });
    await page.evaluate(() => {
      const pending = window.__requests.filter(request => request.path === '/api/projects/prj_a/rooms' && !request.answered);
      pending.forEach(request => request.answer(200, window.__idleList));
    });
    status = await badge();
    assert.equal(status.text, 'Idle', 'when the command ends the room is idle again');
    assert.deepEqual(errors, [], 'no page errors');
    console.log('running command page tests passed');
  } finally {
    await browser.close();
    server.close();
  }
}

main().catch(error => { console.error(error); process.exitCode = 1; });
