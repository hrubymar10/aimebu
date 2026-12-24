// The room panel's Dispatcher select in Chromium with requests answered by rule: a task room of a flow with a dispatcher shows its
// current owner and the live healthy dispatchers with their tracks; a move sends {dispatcher} with an idempotency key, a refusal shows
// the server's text (including the 429 worker quota sentence), and a flow without a dispatcher shows no select. Part of `make test-ui`.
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
const fixture = fs.readFileSync(path.join(root, 'index.html'), 'utf8').replace(/<script type="module" src="\/js\/app\.js[^"]*"><\/script>/, '');
const types = { '.js': 'text/javascript', '.mjs': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml', '.png': 'image/png' };
const server = http.createServer((req, res) => {
  const url = new URL(req.url, 'http://x');
  if (url.pathname === '/fixture.html') { res.writeHead(200, { 'Content-Type': 'text/html' }); res.end(fixture); return; }
  const file = path.join(root, url.pathname);
  if (!file.startsWith(root) || !fs.existsSync(file) || fs.statSync(file).isDirectory()) { res.writeHead(404); res.end(); return; }
  res.writeHead(200, { 'Content-Type': types[path.extname(file)] || 'application/octet-stream' }); res.end(fs.readFileSync(file));
});

function installFetch(auto) {
  window.__requests = []; window.__auto = auto;
  window.fetch = (input, options = {}) => new Promise(resolve => {
    const request = { path: String(input), method: options.method || 'GET', body: options.body ? JSON.parse(options.body) : undefined, headers: options.headers || {}, answered: false };
    request.answer = (status, body) => { request.answered = true; resolve(new Response(status === 204 ? null : JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })); };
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
  const page = await browser.newPage();
  page.on('pageerror', error => errors.push(error.message));
  page.on('console', message => { if (message.type() === 'error' && !/Failed to load resource/.test(message.text())) errors.push(message.text()); });
  try {
    await gotoPage(page, `${origin}/fixture.html`);
    const room = (id, patch = {}) => ({ id, project_id: 'p1', kind: 'task', title: id, lifecycle: 'open', purpose: 'task', team_flow_room_key: '', restricted: false, member_count: 2, lifecycle_rev: 1, created_at: '2026-01-01T10:00:00Z', ...patch });
    await page.evaluate(installFetch, {
      'GET /api/rooms/t1': { ...room('t1'), assigner_agent_id: 'agt_a', assigner_slug: 'ada', has_dispatcher: true, dispatchers: [{ id: 'agt_a', slug: 'ada', track: 'routing' }, { id: 'agt_b', slug: 'bert', track: 'routing-2' }] },
      'GET /api/rooms/t2': { ...room('t2'), has_dispatcher: false, dispatchers: [] },
    });
    await rootedEvaluate(page, async () => {
      (await import('/js/api.js')).setSession({ csrf_token: 'token', id: 'usr_me', owner: true, admin: true });
      const { RoomPanel } = await import('/js/pages/room-panel/page.js');
      const chat = {
        projectRole: () => 'owner', canArchiveRoom: () => false, roomPath: { room: () => null, project: () => null, home: () => null }, setRoomFacts: () => {}, onRoomMutation: () => {}, onChatLeft: () => {}, onRoomRemoved: () => {},
        setRoomPreference: () => {}, roomView: () => null, say: () => {}, openCrumb: () => {}, projectArchived: () => false,
        projectSettings: null, room: null, openProjectMemory: () => {}, openTaskNotes: () => {},
      };
      window.__panel = new RoomPanel(chat);
      window.__panel.setRoom({ id: 't1', project_id: 'p1', kind: 'task', title: 't1', lifecycle: 'open', purpose: 'task', team_flow_room_key: '', restricted: false, member_count: 2, lifecycle_rev: 1, created_at: '2026-01-01T10:00:00Z', assigner_agent_id: 'agt_a', assigner_slug: 'ada' });
      window.__panel.store.loadDispatchers();
    });
    await page.waitForFunction(() => document.querySelector('#room-dispatcher-select')?.options.length === 2);
    assert.equal(await page.$eval('#room-dispatcher-title', node => node.textContent), 'Dispatcher');
    assert.equal(await page.$eval('label[for="room-dispatcher-select"]', node => node.textContent), "Owner of this room's track");
    assert.deepEqual(await page.$eval('#room-dispatcher-select', select => [select.value, [...select.options].map(option => [option.value, option.textContent])]),
      ['agt_a', [['agt_a', 'ada · routing'], ['agt_b', 'bert · routing-2']]], 'the select shows the current owner and the live healthy dispatchers with their tracks');
    assert.equal(await page.$eval('#room-dispatcher-select', select => select.disabled), false, 'an owner may move the room');
    const settle = () => rootedEvaluate(page, () => new Promise(resolve => setTimeout(resolve, 60)));
    const waitRequest = async () => {
      await page.waitForFunction(() => window.__requests.some(request => !request.answered && request.method === 'POST' && request.path === '/api/rooms/t1/reassign'));
      return page.evaluate(() => window.__requests.findIndex(request => !request.answered && request.method === 'POST' && request.path === '/api/rooms/t1/reassign'));
    };
    const answer = (index, status, body) => page.evaluate((index, status, body) => window.__answer(index, status, body), index, status, body);
    const choose = async value => page.$eval('#room-dispatcher-select', (select, value) => { select.value = value; select.dispatchEvent(new Event('change', { bubbles: true })); }, value);
    // A 429 quota refusal shows the server's quota sentence and the select goes back to the current owner.
    await choose('agt_b');
    let index = await waitRequest();
    let sent = await page.evaluate(index => window.__requests[index], index);
    assert.deepEqual([sent.body, typeof sent.headers['Idempotency-Key'], sent.headers['Idempotency-Key'].length > 0], [{ dispatcher: 'agt_b' }, 'string', true], 'the move sends the dispatcher and an idempotency key');
    const quota = "moving this track would exceed dispatcher bert's worker quota (2 live workers after the move, quota 1); raise dispatcher_worker_quota in the project settings or move a worker to another track";
    await answer(index, 429, { error: 'spawn_limit', message: quota });
    await page.waitForFunction(() => document.querySelector('#room-dispatcher .room-dispatcher-status.error')?.textContent.includes('worker quota'));
    assert.equal(await page.$eval('#room-dispatcher .room-dispatcher-status', node => node.textContent), quota, 'the 429 shows the quota sentence');
    assert.equal(await page.$eval('#room-dispatcher-select', select => select.value), 'agt_a', 'a refused move keeps the current owner selected');
    // Another refusal shows the server's text too.
    await choose('agt_b');
    index = await waitRequest();
    await answer(index, 409, { error: 'team_flow_rule', message: 'the target dispatcher is not active and healthy; failover has to settle the track first' });
    await page.waitForFunction(() => document.querySelector('#room-dispatcher .room-dispatcher-status.error')?.textContent.includes('failover has to settle the track first'));
    assert.equal(await page.$eval('#room-dispatcher-select', select => select.value), 'agt_a');
    // A successful move updates the owner and says the room moved.
    await choose('agt_b');
    index = await waitRequest();
    await answer(index, 200, { moved: 2 });
    await page.waitForFunction(() => document.querySelector('#room-dispatcher .room-dispatcher-status')?.textContent === 'Room moved.');
    assert.equal(await page.$eval('#room-dispatcher-select', select => select.value), 'agt_b');
    assert.equal(await page.evaluate(() => window.__panel.store.room.peek().assigner_slug), 'bert');
    // A flow without a dispatcher, and a flow room such as a routing track room, show no select.
    await page.evaluate(() => { window.__panel.setRoom({ id: 't2', project_id: 'p1', kind: 'task', title: 't2', lifecycle: 'open', purpose: 'task', team_flow_room_key: '', restricted: false, member_count: 2, lifecycle_rev: 1, created_at: '2026-01-01T10:00:00Z' }); window.__panel.store.loadDispatchers(); });
    await page.waitForFunction(() => !document.querySelector('#room-dispatcher-select'));
    const beforeRouting = await page.evaluate(() => window.__requests.length);
    await page.evaluate(() => { window.__panel.setRoom({ id: 't3', project_id: 'p1', kind: 'task', title: 'routing', lifecycle: 'open', purpose: 'general', team_flow_room_key: 'routing', restricted: true, member_count: 2, lifecycle_rev: 1, created_at: '2026-01-01T10:00:00Z' }); window.__panel.store.loadDispatchers(); });
    await page.waitForFunction(() => !document.querySelector('#room-dispatcher-select'));
    await settle();
    assert.equal(await page.evaluate(() => window.__requests.length), beforeRouting, 'a flow room does not fetch the dispatcher list');
    await page.evaluate(() => window.__panel.destroy());
    assert.deepEqual(errors, [], 'no page errors');
    console.log('room panel dispatcher select tests passed');
  } finally {
    await browser.close();
    server.close();
  }
}

main().catch(error => { console.error(error); process.exit(1); });
