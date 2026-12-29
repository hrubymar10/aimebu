// The Agents panel (cards, the people of the room, actions, live updates) in Chromium with every request held until the test answers it or
// answered by rule. web/ is served as is with its import map and markup, without app.js; no Go server. It runs unchanged against the page
// that replaced the hand-written panel. Part of `make test-ui`.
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
const REPLACED = fs.existsSync(path.join(root, 'js', 'pages', 'agents', 'page.js'));
const PANEL = REPLACED ? '/js/pages/agents/page.js' : '/js/agents.js';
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
const agent = (id, slug, patch = {}) => ({ id, room_id: 'r1', slug, role_key: 'worker', tool: 'codex', variant: 'native', model: 'gpt-6-sol', desired: 'active', observed: 'idle', desired_rev: 1, generation: 1,
  health_flags: [], last_activity_at: at, ...patch });
const people = { humans: [{ id: 'usr_me', login: 'me', role: 'owner' }, { id: 'usr_bob', login: 'bob', role: 'viewer' }] };

// fetch is held unless a rule answers it: a rule is a body, { status, body }, or 'network',
// which rejects the way a real fetch does when the link is down (request() marks it isNetworkError).
function installFetch(auto) {
  window.__requests = []; window.__auto = auto;
  window.fetch = (input, options = {}) => new Promise((resolve, reject) => {
    const request = { path: String(input), method: options.method || 'GET', body: options.body ? JSON.parse(options.body) : undefined, headers: options.headers || {}, answered: false };
    request.answer = (status, body, headers = {}) => { request.answered = true; resolve(new Response(status === 204 ? null : JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json', ...headers } })); };
    window.__requests.push(request);
    const rule = window.__auto[`${request.method} ${request.path}`];
    if (rule === 'network') { request.answered = true; reject(new TypeError('Failed to fetch')); return; }
    if (rule) request.answer(rule.status || 200, rule.status ? rule.body : rule);
  });
  window.__answer = (index, status, body, headers) => window.__requests[index].answer(status, body, headers);
}

async function main() {
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  const origin = `http://127.0.0.1:${server.address().port}`;
  const browser = await puppeteer.launch({ executablePath: chromiumPath(), headless: true, args: ['--no-sandbox', '--disable-setuid-sandbox', '--disable-dev-shm-usage'] });
  const errors = [];
  const mount = async ({ auto = {}, owner = true, role = 'owner', effort = true } = {}) => {
    const page = await browser.newPage();
    page.on('pageerror', error => errors.push(error.message));
    page.on('console', message => { if (message.type() === 'error' && !/Failed to load resource/.test(message.text())) errors.push(message.text()); });
    await gotoPage(page, `${origin}/fixture.html`);
    await page.evaluate(installFetch, auto);
    await page.evaluate(() => { document.querySelector('#app-view').hidden = false; });
    await page.evaluate(effort => { globalThis.__aimebuEffortEnabled = effort; }, effort);
    // The boot promise is rooted in the page on purpose: the inspector awaits an evaluate's promise through a weak handle
    // (V8's ProtocolPromiseHandler arms it as weak immediately), and once the async boot has finished nothing in the page
    // holds the promise any more, so a renderer GC between fulfillment and the delivery of the CDP response collects it and
    // fails the pending evaluate with "Promise was collected" even though the boot completed. Storing the promise on window
    // keeps it reachable until the second evaluate reads it, which makes the boot immune to that GC.
    await page.evaluate(({ module, owner, role }) => {
      window.__mount = (async ({ module, owner, role }) => {
        (await import('/js/api.js')).setSession({ csrf_token: 'token', id: 'usr_me', owner, admin: owner });
        const { AgentsPanel } = await import(module);
        const { HttpAgentSource } = await import('/js/agent-source.js');
        window.__calls = []; window.__rosters = [];
        window.__panel = new AgentsPanel(new HttpAgentSource(), agent => window.__calls.push(['recovery', agent.id]), roster => {
          window.__rosters.push({ roomID: roster.roomID, state: roster.state, ids: (roster.agents || []).map(item => item.id), available: window.__panel?.store.available.peek() });
          window.__calls.push(['change', (roster.agents || []).map(item => item.id).join(',')]);
        }, agent => window.__calls.push(['private', agent.id]), human => window.__calls.push(['human', human.id]));
        window.__panel.projectRole = () => role;
      })({ module, owner, role });
      window.__mount.catch(() => {}); // a failed boot is reported by the evaluate below, not as an unhandled rejection
    }, { module: PANEL, owner, role });
    await page.evaluate(() => window.__mount);
    return page;
  };
  const room = (id, patch = {}) => ({ id, project_id: 'p1', kind: 'task', title: id, lifecycle: 'open', ...patch });
  const waitRequest = async (page, method, requestPath, timeout) => {
    await page.waitForFunction((method, requestPath) => window.__requests.some(request => !request.answered && request.method === method && request.path === requestPath), timeout ? { timeout } : {}, method, requestPath);
    return page.evaluate((method, requestPath) => window.__requests.findIndex(request => !request.answered && request.method === method && request.path === requestPath), method, requestPath);
  };
  const answer = (page, index, status, body, headers) => page.evaluate((index, status, body, headers) => window.__answer(index, status, body, headers), index, status, body, headers);
  const count = (page, method, requestPath) => page.evaluate((method, requestPath) => window.__requests.filter(request => request.method === method && request.path === requestPath).length, method, requestPath);
  const settle = page => rootedEvaluate(page, () => new Promise(resolve => setTimeout(resolve, 80)));
  const cards = page => page.$$eval('#agents-list .agent-card', nodes => nodes.map(node => [node.dataset.agentId, node.querySelector('.agent-name').textContent, node.querySelector('.agent-state-label').textContent]));
  const humans = page => page.$$eval('#agents-humans .human-card', nodes => nodes.map(node => [node.dataset.humanId, node.querySelector('.human-name').textContent, node.querySelector('.human-role').textContent, node.classList.contains('is-you'), !!node.querySelector('.human-dm')]));
  const calls = page => page.evaluate(() => window.__calls.splice(0));
  // Sets the room the panel shows and answers its first reads (agents and members).
  const show = async (page, id, list, members = people) => {
    await page.evaluate(room => { window.__shown = window.__panel.setRoom(room); }, room(id));
    await answer(page, await waitRequest(page, 'GET', `/api/rooms/${id}/agents`), 200, list.map(item => ({ ...item, room_id: id })));
    await answer(page, await waitRequest(page, 'GET', `/api/rooms/${id}/members`), 200, members);
    await page.evaluate(() => window.__shown); await settle(page);
  };
  const refresh = async (page, id, list, members = people) => {
    const before = await page.evaluate(() => window.__requests.length);
    await page.evaluate(() => { window.__refreshing = window.__panel.refresh(); });
    await page.waitForFunction(before => window.__requests.slice(before).some(request => request.path.endsWith('/agents') && !request.answered), {}, before);
    const index = await page.evaluate(before => window.__requests.findIndex((request, position) => position >= before && request.path.endsWith('/agents') && !request.answered), before);
    await answer(page, index, 200, list.map(item => ({ ...item, room_id: id })));
    await answer(page, await waitRequest(page, 'GET', `/api/rooms/${id}/members`), 200, members);
    await page.evaluate(() => window.__refreshing); await settle(page);
  };

  // The cards are drawn in the order the server sends them, with their state and actions, and the people of the room follow with a private-message
  // button for everyone but the person themselves.
  {
    const page = await mount();
    await show(page, 'r1', [agent('a1', 'ada', { observed: 'in_turn', latest_usage: { context_used: 14, context_window: 100 } }), agent('a2', 'bert', { desired: 'stopped', observed: 'stopped' }), agent('a3', 'cleo', { desired: 'not_accepting' })]);
    assert.deepEqual(await cards(page), [['a1', 'ada', 'working'], ['a2', 'bert', 'stopped'], ['a3', 'cleo', 'paused']]);
    assert.deepEqual(await humans(page), [['usr_me', 'me', 'owner', true, false], ['usr_bob', 'bob', 'viewer', false, true]]);
    // The role label ends at the same right edge on every person's card, yours (no private-chat button) and another's (with one).
    const edges = await page.$$eval('#agents-humans .human-card .human-role', nodes => nodes.map(node => Math.round(node.getBoundingClientRect().right * 10) / 10));
    assert.ok(edges.length === 2 && edges[0] === edges[1], `role labels share a right edge: ${edges}`);
    // A person's status dot is the same size as an agent's, so the dots of the members panel line up.
    const dotBox = selector => page.$eval(selector, node => { const box = node.getBoundingClientRect(); return [Math.round(box.width * 10) / 10, Math.round(box.height * 10) / 10, Math.round((box.left + box.width / 2) * 10) / 10]; });
    const human = await dotBox('#agents-humans .human-card .agent-online-dot'), agentDot = await dotBox('[data-agent-id=a1] .agent-online-dot');
    assert.deepEqual([human[0], human[1], agentDot[0], agentDot[1]], [8, 8, 8, 8], `a person's dot and an agent's are both 8px: ${human} / ${agentDot}`);
    assert.equal(human[2], agentDot[2], 'and they are centred on the same line');
    const row = id => page.$eval(`[data-agent-id=${id}]`, node => ({ activity: node.querySelector('.agent-activity').textContent, dot: node.querySelector('.agent-dot').dataset.state,
      pause: [node.querySelector('.agent-act-pause').disabled, node.querySelector('.agent-act-pause').title], stop: node.querySelector('.agent-act-stop').disabled, reactivate: node.querySelector('.agent-reactivate').disabled,
      hints: node.querySelectorAll('.agent-action-hint').length, actionRows: new Set([...node.querySelectorAll('.agent-actions button')].map(button => Math.round(button.getBoundingClientRect().top))).size }));
    const working = await row('a1'), stopped = await row('a2'), paused = await row('a3');
    assert.equal(working.activity, 'Working…'); assert.equal(working.dot, 'working'); assert.deepEqual(working.pause, [false, 'Pause: finish the current turn, then accept no new work']);
    assert.deepEqual([stopped.pause[0], stopped.stop, stopped.reactivate], [true, true, false]);
    assert.equal(stopped.hints, 0, 'disabled reasons live in tooltips instead of loose paragraphs');
    assert.equal(stopped.actionRows, 1, 'profile actions stay in one row');
    assert.equal(paused.pause[1], 'Pause is unavailable: it is already paused');
    // A stopped agent's dot is grey, not red (the beta.4 review's Q7); the phone shows the harness name beside its glyph.
    assert.equal(await page.$eval('[data-agent-id=a2] .agent-dot', node => node.dataset.dot), 'stopped', 'the stopped card carries the grey dot, not the red one');
    assert.notEqual(await page.$eval('[data-agent-id=a2] .agent-dot', node => getComputedStyle(node).backgroundColor), 'rgb(248, 81, 73)', 'the stopped dot is not the red');
    assert.deepEqual(await page.$eval('[data-agent-id=a2] .agent-harness-label', node => [node.textContent, getComputedStyle(node).display]), ['codex', 'none'], 'the harness name hides at a desktop width');
    assert.deepEqual(await page.$eval('#agents-humans .human-card.is-you', node => [getComputedStyle(node).boxShadow.includes('inset'), node.querySelector('.human-you')?.textContent]), [false, '(you)'], 'your own card says "(you)" instead of a ring that reads as focus (the beta.4 review Q8)');
    await page.evaluate(() => { document.documentElement.dataset.theme = 'high-contrast-light'; });
    assert.equal(await page.$eval('[data-agent-id=a2] .agent-act-pause', node => getComputedStyle(node).borderStyle), 'dashed', 'disabled agent actions remain distinct in high contrast');
    await page.$eval('[data-agent-id=a1] .agent-expand', node => node.click());
    assert.deepEqual(await page.$eval('[data-agent-id=a1] .agent-context-track', node => [getComputedStyle(node).backgroundColor === getComputedStyle(node.querySelector('.agent-context-fill')).backgroundColor, Math.round(node.querySelector('.agent-context-fill').getBoundingClientRect().width / node.getBoundingClientRect().width * 100)]), [false, 14], 'high contrast memory track distinguishes 14% fill from the rest');
    await page.evaluate(() => { document.documentElement.removeAttribute('data-theme'); });
    assert.deepEqual((await calls(page)).filter(call => call[0] === 'change'), [['change', ''], ['change', 'a1,a2,a3']]);
    await page.close();
  }

  // Compact now is a card action for a person the server authorizes, including a room member whose project role is viewer.
  // It queues the next-boundary operation, shows its status on the card, and explains an older supervisor's refusal.
  {
    const page = await mount({ owner: false, role: 'viewer' });
    const compactable = agent('a1', 'ada', { tool: 'pi', can_compact: true });
    await show(page, 'r1', [compactable, agent('a2', 'bert', { tool: 'pi', can_compact: false })]);
    // The store arms its compact refresh as a setTimeout, so run the long timers on a controllable clock: the
    // assertions advance to the due instant and read the armed state instead of sleeping, which a loaded page can
    // overrun past a timer. Short timers (settle) stay real.
    await page.evaluate(() => {
      const realSetTimeout = window.setTimeout.bind(window), realClearTimeout = window.clearTimeout.bind(window);
      let now = 0, next = 1;
      const timers = new Map();
      window.setTimeout = (callback, delay = 0, ...args) => {
        const ms = Number(delay) || 0;
        if (ms < 1000) return realSetTimeout(callback, ms, ...args);
        const id = `compact-${next++}`;
        timers.set(id, { callback, args, delay: ms, due: now + ms });
        return id;
      };
      window.clearTimeout = id => { if (!timers.delete(id)) realClearTimeout(id); };
      window.__compactTimers = {
        pending: () => [...timers.values()].sort((left, right) => left.due - right.due).map(timer => [timer.delay, timer.due - now]),
        advance: ms => {
          const end = now + ms;
          for (;;) {
            let dueID = '', due = null;
            for (const [id, timer] of timers) if (timer.due <= end && (!due || timer.due < due.due)) { dueID = id; due = timer; }
            if (!due) break;
            timers.delete(dueID);
            now = due.due;
            due.callback(...due.args);
          }
          now = end;
        },
        restore: () => { window.setTimeout = realSetTimeout; window.clearTimeout = realClearTimeout; delete window.__compactTimers; },
      };
    });
    const pendingTimers = () => page.evaluate(() => window.__compactTimers.pending());
    const waitTimers = expected => page.waitForFunction(expected => JSON.stringify(window.__compactTimers.pending()) === JSON.stringify(expected), {}, expected);
    const advanceTimers = ms => page.evaluate(ms => window.__compactTimers.advance(ms), ms);
    assert.equal(await page.$('[data-agent-id=a2] .agent-compact'), null, 'the outsider has no compact action');
    assert.deepEqual(await page.$eval('[data-agent-id=a1] .agent-compact', node => [node.title, node.querySelector('svg')?.tagName.toLowerCase(), node.disabled]),
      ['Compact now: queue native-session compaction before the next turn', 'svg', false]);
    await page.$eval('[data-agent-id=a1] .agent-compact', node => node.click());
    const requestIndex = await waitRequest(page, 'POST', '/api/agents/a1/compact');
    assert.deepEqual(await page.evaluate(index => window.__requests[index].body, requestIndex), { rev: 1 });
    await answer(page, requestIndex, 200, compactable);
    await answer(page, await waitRequest(page, 'GET', '/api/rooms/r1/agents'), 200, [{ ...compactable, compact: { status: 'pending', requested_by_id: 'usr_me' } }, agent('a2', 'bert', { tool: 'pi', can_compact: false })]);
    await answer(page, await waitRequest(page, 'GET', '/api/rooms/r1/agents'), 200, [{ ...compactable, compact: { status: 'pending', requested_by_id: 'usr_me' } }, agent('a2', 'bert', { tool: 'pi', can_compact: false })]);
    await answer(page, await waitRequest(page, 'GET', '/api/rooms/r1/members'), 200, people);
    await page.waitForFunction(() => document.querySelector('[data-agent-id=a1] .agent-compact-status')?.textContent.includes('queued'));
    assert.equal(await page.$eval('[data-agent-id=a1] .agent-compact', node => node.disabled), true, 'a pending request cannot be queued twice');
    await refresh(page, 'r1', [{ ...compactable, compact: { status: 'failed', requested_by_id: 'usr_me', error: 'compact failed', expires_in_ms: 90000 } }]);
    assert.equal(await page.$eval('[data-agent-id=a1] .agent-compact-status', node => node.textContent), 'Manual compaction failed: compact failed');
    await refresh(page, 'r1', [{ ...compactable, compact: { status: 'done', requested_by_id: 'usr_me', expires_in_ms: 90000 } }]);
    assert.equal(await page.$eval('[data-agent-id=a1] .agent-compact-status', node => node.textContent), 'Manual compaction completed');
    // The card does not time the result line itself: even with its clock far past the server's window, only a refresh that
    // no longer carries compact removes it.
    await page.evaluate(() => { clearInterval(window.__panel.store.tick); window.__panel.store.now.value = Date.now() + 10 * 60 * 1000; });
    await settle(page);
    assert.equal(await page.$eval('[data-agent-id=a1] .agent-compact-status', node => node.textContent), 'Manual compaction completed', 'the compact result line does not hide on the card clock');
    // The server sends the time left in the window; a browser clock skewed +10 or -10 minutes from the server's still re-reads
    // once expires_in_ms passes, with no read before the delay and exactly one read that lets the line go.
    const skewClock = ms => page.evaluate(ms => {
      window.__realDateNow ??= Date.now.bind(Date);
      Date.now = () => window.__realDateNow() + ms;
      window.__panel.store.now.value = Date.now();
    }, ms);
    for (const [direction, skew] of [['ahead', 10 * 60 * 1000], ['behind', -10 * 60 * 1000]]) {
      await skewClock(skew);
      await refresh(page, 'r1', [{ ...compactable, compact: { status: 'done', requested_by_id: 'usr_me', expires_in_ms: 1800 } }]);
      await waitTimers([[1800, 1800]]);
      assert.deepEqual(await pendingTimers(), [[1800, 1800]], `${direction}: the timer is armed from expires_in_ms`);
      const beforeTimer = await count(page, 'GET', '/api/rooms/r1/agents');
      await advanceTimers(1799);
      assert.equal(await count(page, 'GET', '/api/rooms/r1/agents'), beforeTimer, `${direction}: no re-fetch before expires_in_ms passes`);
      await advanceTimers(1);
      const expiredIndex = await waitRequest(page, 'GET', '/api/rooms/r1/agents', 4000);
      assert.equal(await count(page, 'GET', '/api/rooms/r1/agents'), beforeTimer + 1, `${direction}: the due result triggers one re-fetch`);
      await answer(page, expiredIndex, 200, [compactable]);
      await settle(page);
      assert.equal(await page.$('[data-agent-id=a1] .agent-compact-status'), null, `${direction}: the line goes when the timed re-fetch answers without compact`);
    }
    await page.evaluate(() => { if (window.__realDateNow) Date.now = window.__realDateNow; window.__panel.store.now.value = Date.now(); });
    // A refresh that still answers with the line arms again from its new server-relative value.
    await refresh(page, 'r1', [{ ...compactable, compact: { status: 'done', requested_by_id: 'usr_me', expires_in_ms: 1200 } }]);
    await waitTimers([[1200, 1200]]);
    await advanceTimers(1200);
    const firstRearm = await waitRequest(page, 'GET', '/api/rooms/r1/agents', 4000);
    await answer(page, firstRearm, 200, [{ ...compactable, compact: { status: 'done', requested_by_id: 'usr_me', expires_in_ms: 1400 } }]);
    await settle(page);
    await waitTimers([[1400, 1400]]);
    assert.deepEqual(await pendingTimers(), [[1400, 1400]], 'the re-armed timer uses the new expires_in_ms');
    const afterRearm = await count(page, 'GET', '/api/rooms/r1/agents');
    await advanceTimers(1399);
    assert.equal(await count(page, 'GET', '/api/rooms/r1/agents'), afterRearm, 'the re-armed timer waits for the new expires_in_ms');
    await advanceTimers(1);
    const secondRearm = await waitRequest(page, 'GET', '/api/rooms/r1/agents', 4000);
    assert.equal(await count(page, 'GET', '/api/rooms/r1/agents'), afterRearm + 1, 'the line re-arms one timer until it expires');
    await answer(page, secondRearm, 200, [compactable]);
    await settle(page);
    assert.equal(await page.$('[data-agent-id=a1] .agent-compact-status'), null, 'the re-armed refresh lets the line go');
    // A second state replaces the timer rather than stacking another one.
    await refresh(page, 'r1', [{ ...compactable, compact: { status: 'failed', requested_by_id: 'usr_me', error: 'first', expires_in_ms: 1200 } }]);
    await waitTimers([[1200, 1200]]);
    await refresh(page, 'r1', [{ ...compactable, compact: { status: 'done', requested_by_id: 'usr_me', expires_in_ms: 3000 } }]);
    await waitTimers([[3000, 3000]]);
    assert.deepEqual(await pendingTimers(), [[3000, 3000]], 'the earlier result timer was replaced, not stacked');
    const afterSecond = await count(page, 'GET', '/api/rooms/r1/agents');
    await advanceTimers(2999);
    assert.equal(await count(page, 'GET', '/api/rooms/r1/agents'), afterSecond, 'the earlier result timer was replaced, not stacked');
    await advanceTimers(1);
    const replacedIndex = await waitRequest(page, 'GET', '/api/rooms/r1/agents', 3000);
    assert.equal(await count(page, 'GET', '/api/rooms/r1/agents'), afterSecond + 1, 'one timer for the later result');
    await answer(page, replacedIndex, 200, [compactable]);
    await settle(page);
    assert.equal(await page.$('[data-agent-id=a1] .agent-compact-status'), null, 'the replaced timer re-fetches at the later result time');
    // A pending state and a missing result both clear the timer too.
    for (const next of [{ ...compactable, compact: { status: 'pending', requested_by_id: 'usr_me' } }, compactable]) {
      await refresh(page, 'r1', [{ ...compactable, compact: { status: 'failed', requested_by_id: 'usr_me', error: 'first', expires_in_ms: 1200 } }]);
      await waitTimers([[1200, 1200]]);
      await refresh(page, 'r1', [next]);
      await waitTimers([]);
      assert.deepEqual(await pendingTimers(), [], 'a newer state clears the result timer');
      const beforeCancel = await count(page, 'GET', '/api/rooms/r1/agents');
      await advanceTimers(1500);
      assert.equal(await count(page, 'GET', '/api/rooms/r1/agents'), beforeCancel, 'a newer state clears the result timer');
    }
    // clear() and destroy() cancel the timer.
    await refresh(page, 'r1', [{ ...compactable, compact: { status: 'done', requested_by_id: 'usr_me', expires_in_ms: 1200 } }]);
    await waitTimers([[1200, 1200]]);
    await page.evaluate(() => window.__panel.store.clear());
    await waitTimers([]);
    const afterClear = await count(page, 'GET', '/api/rooms/r1/agents');
    await advanceTimers(1500);
    assert.equal(await count(page, 'GET', '/api/rooms/r1/agents'), afterClear, 'clear() cancels the result timer');
    await refresh(page, 'r1', [{ ...compactable, compact: { status: 'done', requested_by_id: 'usr_me', expires_in_ms: 1200 } }]);
    await waitTimers([[1200, 1200]]);
    await page.evaluate(() => window.__panel.store.destroy());
    await waitTimers([]);
    const afterDestroy = await count(page, 'GET', '/api/rooms/r1/agents');
    await advanceTimers(1500);
    assert.equal(await count(page, 'GET', '/api/rooms/r1/agents'), afterDestroy, 'destroy() cancels the result timer');
    await page.evaluate(() => window.__compactTimers.restore());
    await page.close();
  }

  // A collapsed agent and both people occupy one aligned row in every theme. Headless Chromium reports hover: none, where agent
  // actions deliberately take a second line; the two person cards still share a height and their names stay centered.
  {
    const page = await mount();
    await show(page, 'r1', [agent('a1', 'ada')]);
    for (const theme of ['dark', 'light', 'high-contrast-dark', 'high-contrast-light']) {
      await page.evaluate(value => { document.documentElement.dataset.theme = value; }, theme);
      const { boxes, hover } = await page.evaluate(() => ({ hover: matchMedia('(hover: hover)').matches,
        boxes: [...document.querySelectorAll('#agents-list .agent-card, #agents-humans .human-card')].map(node => {
        const card = node.getBoundingClientRect(), name = node.querySelector('.agent-name').getBoundingClientRect();
        return { height: card.height, offset: (name.top + name.bottom - card.top - card.bottom) / 2 };
      }) }));
      assert.equal(boxes.length, 3, `${theme}: one agent and two person cards`);
      const aligned = hover ? boxes : boxes.slice(0, 2);
      assert.ok(Math.max(...aligned.map(box => box.height)) - Math.min(...aligned.map(box => box.height)) <= 1,
        `${theme}: member cards have equal heights: ${JSON.stringify(boxes)}`);
      assert.ok(aligned.every(box => Math.abs(box.offset) <= 2), `${theme}: names are vertically centered: ${JSON.stringify(boxes)}`);
    }
    await page.close();
  }

  // The memory bar is out of the size the harness compacts at, not the model's window, and its tooltip says which threshold it is.
  // The bar row draws on an expanded card only (components-app.css: .agent-card .agent-context { display: none }), so the card is opened first.
  {
    const page = await mount();
    await show(page, 'r1', [
      agent('a1', 'ada', { observed: 'in_turn', latest_usage: { context_used: 380, context_window: 1000, compaction_threshold: 400, compaction_threshold_source: 'compaction_threshold' } }),
      agent('a2', 'bert', { observed: 'in_turn', latest_usage: { context_used: 38, context_window: 100, compaction_threshold: 100, compaction_threshold_source: 'model_window' } }),
    ]);
    await page.$eval('[data-agent-id=a1] .agent-expand', node => node.click());
    await settle(page);
    assert.equal(await page.$eval('[data-agent-id=a1] .agent-context', node => node.title), 'Context 380 / 400 tokens (compaction threshold) · Input — · Output — · Cost so far —', 'the tooltip names the compaction threshold');
    assert.equal(await page.$eval('[data-agent-id=a1] .agent-context-fill', node => Math.round(node.getBoundingClientRect().width / node.parentElement.getBoundingClientRect().width * 100)), 95, 'the bar divides by the compaction threshold');
    await page.$eval('#agent-profile-close', node => node.click()); await settle(page);
    await page.$eval('[data-agent-id=a2] .agent-expand', node => node.click());
    await settle(page);
    assert.equal(await page.$eval('[data-agent-id=a2] .agent-context', node => node.title), 'Context 38 / 100 tokens (compaction point not known yet) · Input — · Output — · Cost so far —', 'a default-only install says the compaction point is not known yet, not that the window is it');
    await page.close();
  }

  // A draining handoff exposes Force handoff only when the server permits it, posts the person's
  // force-handoff action, and swaps the button for a static non-clickable indicator once forced.
  {
    const page = await mount();
    const waiting = agent('a1', 'ada', { observed: 'in_turn', desired_rev: 7, switch: { state: 'draining', tool: 'claude', model: 'opus', handoff_status: 'waiting', can_cancel: true, can_continue: true, can_retry: false, can_force_handoff: true, force_handoff: false } });
    const notAllowed = agent('a2', 'bert', { observed: 'in_turn', switch: { state: 'draining', tool: 'claude', model: 'opus', handoff_status: 'waiting', can_cancel: true, can_continue: true, can_retry: false, can_force_handoff: false, force_handoff: false } });
    await show(page, 'r1', [waiting, notAllowed]);
    await page.$eval('[data-agent-id=a1] .agent-expand', node => node.click());
    await answer(page, await waitRequest(page, 'GET', '/api/rooms/r1/agents/a1/profile'), 200, {});
    const forceButton = await page.evaluate(() => {
      const force = document.querySelector('[data-agent-id=a1] .agent-switch-force');
      return [force?.tagName, force?.getAttribute('aria-label'), force?.title, !!force?.querySelector('.icon-mask-switch'), document.querySelector('[data-agent-id=a1] .agent-switch-forced')];
    });
    assert.deepEqual(forceButton, ['BUTTON', 'Force handoff', 'Force handoff: lets the dedicated handoff turn skip the host tool hold and an ordinary provider-limit hold. It is one-shot, does not interrupt the current turn, and does not bypass safety holds, dispatch gates, recovery blocks, or other switch gates.', true, null], 'a permitted handoff offers the force button with its real one-shot scope');
    assert.ok(!forceButton[2].includes('hand off the current turn now'), 'the force tooltip must not promise interrupting the outgoing turn');
    const limited = await mount();
    await show(limited, 'r1', [notAllowed]);
    await limited.$eval('[data-agent-id=a2] .agent-expand', node => node.click());
    await answer(limited, await waitRequest(limited, 'GET', '/api/rooms/r1/agents/a2/profile'), 200, {});
    assert.equal(await limited.$('[data-agent-id=a2] .agent-switch-force'), null, 'a handoff the server does not permit shows no force button');
    assert.equal(await limited.$('[data-agent-id=a2] .agent-switch-forced'), null, 'and no forced indicator');
    await limited.close();
    await page.$eval('[data-agent-id=a1] .agent-switch-force', node => node.click());
    const forceRequest = await waitRequest(page, 'POST', '/api/agents/a1/switch/force-handoff');
    const sent = await page.evaluate(index => ({ body: window.__requests[index].body, key: window.__requests[index].headers['Idempotency-Key'] }), forceRequest);
    assert.equal(sent.body.rev, 7, 'force sends the current revision');
    assert.ok(sent.key, 'force sends an idempotency key');
    const forced = { ...waiting, switch: { ...waiting.switch, force_handoff: true, can_force_handoff: false } };
    await answer(page, forceRequest, 200, forced);
    await answer(page, await waitRequest(page, 'GET', '/api/rooms/r1/agents'), 200, [forced, notAllowed]);
    await answer(page, await waitRequest(page, 'GET', '/api/rooms/r1/agents'), 200, [forced, notAllowed]);
    await answer(page, await waitRequest(page, 'GET', '/api/rooms/r1/members'), 200, people);
    await settle(page);
    assert.deepEqual(await page.evaluate(() => {
      const forced = document.querySelector('[data-agent-id=a1] .agent-switch-forced');
      return [document.querySelector('[data-agent-id=a1] .agent-switch-force'), forced?.tagName, forced?.textContent.trim(), forced?.title.includes('without authorizing a second turn'), !!forced?.querySelector('.icon-mask-switch'), forced?.onclick];
    }), [null, 'SPAN', 'Handoff forced', true, true, null], 'a forced handoff is a static indicator, never a clickable refused button');
    await page.close();
  }

  // A finished switch says "New session started" for two minutes from the completion time the server recorded, and then the line goes on a
  // card that stays open, with no reload and no new read. The clock the timed card texts read is the store's, one tick a second; the test
  // owns it here, so the card's own timer decides, not the test's waiting.
  {
    const page = await mount();
    const completedAt = '2026-01-01T10:00:00Z';
    await show(page, 'r1', [agent('a1', 'ada', { switch: { state: 'started', tool: 'claude', model: 'opus', completed_at: completedAt } })]);
    await page.evaluate(() => clearInterval(window.__panel.store.tick));
    const clock = at => page.evaluate(value => { window.__panel.store.now.value = value; }, at);
    const line = () => page.$eval('[data-agent-id=a1] .agent-switch-status', node => [node.hidden, node.textContent]);
    const before = await page.evaluate(() => window.__requests.length);
    const start = Date.parse(completedAt);
    await clock(start + 119000); await settle(page);
    assert.deepEqual(await line(), [false, 'New session started: claude-code · opus'], 'the line is there inside the two minutes');
    await clock(start + 121000); await settle(page);
    assert.deepEqual(await line(), [true, ''], 'past the two minutes the open card hides the line');
    assert.equal(await page.evaluate(() => window.__requests.length), before, 'no read brought that about: the card times the line from the completion');
    await page.close();
  }

  // A person's presence: the card's dot is green only while the server says the person is online (real activity in the last ten minutes), and
  // a `human_presence_changed` event re-reads the members so the dot switches live, without a reload.
  {
    const page = await mount();
    const present = { humans: [{ id: 'usr_me', login: 'me', role: 'owner', online: true }, { id: 'usr_bob', login: 'bob', role: 'viewer', online: false }] };
    await show(page, 'r1', [agent('a1', 'ada')], present);
    const dots = page => page.$$eval('#agents-humans .human-card', nodes => nodes.map(node => node.querySelector('.agent-online-dot').className));
    assert.deepEqual(await dots(page), ['agent-online-dot active', 'agent-online-dot offline'], 'the dot says who is online');
    // The event asks for the members again; the answer flips both, so both dots switch without a reload.
    const before = await page.evaluate(() => window.__requests.length);
    await page.evaluate(() => window.__panel.refreshPresence());
    await answer(page, await waitRequest(page, 'GET', '/api/rooms/r1/members'), 200, { humans: [{ id: 'usr_me', login: 'me', role: 'owner', online: false }, { id: 'usr_bob', login: 'bob', role: 'viewer', online: true }] });
    await settle(page);
    assert.deepEqual(await dots(page), ['agent-online-dot offline', 'agent-online-dot active'], 'the dot follows the new answer');
    assert.equal(await page.evaluate(before => window.__requests.slice(before).length, before), 1, 'a presence event costs one members read, no reload');
    // app.js calls these methods on the panel from its event handler; a missing one is a TypeError that closes the stream, so every `agents.x(` it calls must exist.
    const called = [...new Set([...fs.readFileSync(path.join(root, 'js', 'app.js'), 'utf8').matchAll(/\bagents\.(\w+)\(/g)].map(match => match[1]))];
    const missing = await page.evaluate(names => names.filter(name => typeof window.__panel[name] !== 'function'), called);
    assert.deepEqual(missing, [], 'every method app.js calls on the agents panel exists');
    // An agent event reads the agents and leaves the members alone: who is in the room has events of its own (presence, join, leave).
    const membersBefore = await count(page, 'GET', '/api/rooms/r1/members');
    await page.evaluate(() => { void window.__panel.source.changed({ kind: 'turn_finished', agent_id: 'a1', room_id: 'r1', payload_json: '{}' }); });
    await answer(page, await waitRequest(page, 'GET', '/api/rooms/r1/agents'), 200, [agent('a1', 'ada')]);
    await settle(page); await rootedEvaluate(page, () => new Promise(resolve => setTimeout(resolve, 700)));
    assert.equal(await count(page, 'GET', '/api/rooms/r1/members'), membersBefore, 'an agent event does not read the members');
    await page.close();
  }

  // An agent event that arrives while a room is still loading supersedes the first list read; the members of the room are still read.
  {
    const page = await mount();
    await page.evaluate(room => { window.__loading = window.__panel.setRoom(room); }, room('r1'));
    const first = await waitRequest(page, 'GET', '/api/rooms/r1/agents');
    await page.evaluate(() => { void window.__panel.source.changed({ kind: 'turn_finished', agent_id: 'a1', room_id: 'r1', payload_json: '{}' }); });
    await page.waitForFunction(() => window.__requests.filter(request => request.path === '/api/rooms/r1/agents').length === 2);
    await answer(page, first, 200, [agent('a1', 'ada')]);
    await answer(page, await waitRequest(page, 'GET', '/api/rooms/r1/agents'), 200, [agent('a1', 'ada')]);
    await page.evaluate(() => window.__loading);
    await answer(page, await waitRequest(page, 'GET', '/api/rooms/r1/members'), 200, people);
    await settle(page);
    assert.deepEqual((await humans(page)).map(human => human[0]), ['usr_me', 'usr_bob'], 'the members are read although an agent event superseded the room load');
    await page.close();
  }

  // Legacy writer metadata does not disable Start.
  {
    const page = await mount();
    await show(page, 'r1', [agent('a2', 'bert', { desired: 'stopped', observed: 'stopped', writer_blocked_by: { holder: 'ada@test' } })]);
    assert.equal(await page.$eval('[data-agent-id=a2] .agent-reactivate', node => node.disabled), false);
    await page.close();
  }

  // An idle agent that will not start does not look idle: one that needs a decision and one the limit guard holds show an orange dot, a state
  // that says which, and the reason on the card; an ordinary idle agent stays green.
  {
    const page = await mount();
    const hold = { code: 'limit_guard', text: 'claude session 95%', detail: 'The limit guard is holding new claude turns: the session limit of the active account is 95% full.' };
    await show(page, 'r1', [agent('a1', 'ada'), agent('a2', 'bert', { recovery_block: true, recovery_state: 'people', last_exit_evidence: 'Failed to authenticate' }), agent('a3', 'cleo', { hold })]);
    const look = id => page.$eval(`[data-agent-id=${id}]`, node => ({ label: node.querySelector('.agent-state-label').textContent, dot: node.querySelector('.agent-dot').dataset.state, state: node.querySelector('.agent-state').dataset.state,
      activity: node.querySelector('.agent-activity').textContent, color: getComputedStyle(node.querySelector('.agent-dot')).backgroundColor, stateColor: getComputedStyle(node.querySelector('.agent-state-badge')).color }));
    const [ordinary, decision, held] = [await look('a1'), await look('a2'), await look('a3')];
    assert.deepEqual([ordinary.label, ordinary.dot, ordinary.activity], ['idle', 'idle', '']);
    await show(page, 'r1', [agent('a1', 'ada', { finished_unseen: true })]);
    const unseen = await page.$eval('[data-agent-id=a1]', node => ({ label: node.querySelector('.agent-state-label').textContent, dot: node.querySelector('.agent-dot').dataset.state, unseen: node.querySelector('.agent-state').dataset.unseen, title: node.querySelector('.agent-state').title }));
    assert.deepEqual([unseen.label, unseen.dot, unseen.unseen], ['finished', 'idle', 'true'], 'an idle agent with a message the person has not seen reads finished, still on the idle dot');
    assert.match(unseen.title, /not seen yet/);
    await show(page, 'r1', [agent('a1', 'ada'), agent('a2', 'bert', { recovery_block: true, recovery_state: 'people', last_exit_evidence: 'Failed to authenticate' }), agent('a3', 'cleo', { hold })]);
    assert.deepEqual([decision.label, decision.dot, decision.state], ['needs decision', 'attention', 'attention']);
    assert.match(decision.activity, /^Needs your decision: .*decide what to do in Inbox\.$/);
    assert.deepEqual([held.label, held.dot, held.state, held.activity], ['held: claude session 95%', 'attention', 'attention', hold.detail]);
    assert.equal(decision.color, held.color, 'both uncertain states share one dot colour');
    // v1 centres the hover buttons on their containing block; a collapsed card can have more than one line (the recovery card has its button and a second line),
    // so the name row is that block while the card is closed, and the card itself once it is open (the buttons sit at its top).
    const box = id => page.$eval(`[data-agent-id=${id}]`, card => ({ row: getComputedStyle(card.querySelector('.agent-id')).position, actions: getComputedStyle(card.querySelector('.agent-card-actions')).position, tall: card.getBoundingClientRect().height > card.querySelector('.agent-id').getBoundingClientRect().height + 20 }));
    const closed = await box('a2');
    assert.equal(closed.tall, true, 'a card with a recovery decision has more than its name row');
    assert.equal(closed.row, 'relative', 'a collapsed card centres its hover buttons on the name row, not on the whole card');
    await page.$eval('[data-agent-id=a2] .agent-expand', button => button.click()); await settle(page);
    assert.equal((await box('a2')).row, 'static', 'an open card keeps the card as their box');
    await page.$eval('#agent-profile-close', button => button.click()); await settle(page);
    assert.notEqual(decision.color, ordinary.color, 'and it is not the green of an idle agent');
    assert.notEqual(decision.stateColor, ordinary.stateColor, 'the state text is not green either');
    await page.close();
  }

  // An empty room says so, and the line goes when the first agent arrives.
  {
    const page = await mount();
    await show(page, 'r1', []);
    assert.equal(await page.$eval('#agents-list .agents-empty', node => node.textContent), 'No agents in this room');
    await refresh(page, 'r1', [agent('a1', 'ada')]);
    assert.equal(await page.$('#agents-list .agents-empty'), null);
    await refresh(page, 'r1', []);
    assert.deepEqual(await cards(page), []);
    assert.equal(await page.$eval('#agents-list .agents-empty', node => node.textContent), 'No agents in this room');
    await page.close();
  }

  // Effort: the collapsed card carries no effort line in any state (harness default, explicit, unknown, or a server without the field);
  // the model tooltip (the harness icon's title) carries "… · effort: <words>"; the expanded card keeps the profile's effort rows.
  {
    const off = await mount({ effort: false, auto: { 'GET /api/rooms/r1/agents/a1/profile': { turns_today: 1, effort_preference: 'high' } } });
    await show(off, 'r1', [agent('a1', 'ada', { tool: 'claude', model: 'claude-opus-5-5', effort_preference: 'high' })]);
    assert.equal(await off.$eval('#agents-list .agent-card .agent-harness-icon', node => node.title), 'claude-opus-5-5 · Claude Code', 'the switch off keeps effort out of the tooltip');
    await off.close();
    const page = await mount({ auto: { 'GET /api/rooms/r1/agents/a1/profile': { turns_today: 1, effort_preference: 'high' } } });
    const snap = (effort_source, effort_requested, effort_effective, effort_provider_value = null) => ({ latest_usage: { context_used: 1, context_window: 100, effort_source, effort_requested, effort_effective, effort_provider_value } });
    await show(page, 'r1', [agent('a1', 'ada', { tool: 'claude', model: 'claude-opus-5-5', effort_preference: 'high' }), agent('a2', 'bert', { tool: 'claude', model: 'claude-opus-5-5', effort_preference: null, assigner_slug: 'dispa' }), agent('a3', 'cleo', { tool: 'claude', model: 'claude-opus-5-5', effort_preference: 'high', ...snap('launch_explicit', 'high', 'high', 'budget=8000') }),
      agent('a4', 'dina', { tool: 'claude', model: 'claude-opus-5-5', effort_preference: null, ...snap('harness_default', null, null) }), agent('a5', 'eli', { tool: 'claude', model: 'claude-opus-5-5', effort_preference: 'high', ...snap('unknown', 'high', 'high') }), agent('a6', 'fay', { tool: 'claude', model: 'claude-opus-5-5' })]);
    assert.deepEqual(await page.$$eval('#agents-list .agent-card .agent-effort', () => []), [], 'no collapsed card has an effort line');
    const tips = await page.$$eval('#agents-list .agent-card', nodes => nodes.map(node => node.querySelector('.agent-harness-icon')?.title));
    assert.deepEqual(tips, [
      'claude-opus-5-5 · Claude Code · effort: high (explicit)',
      'claude-opus-5-5 · Claude Code · effort: harness default',
      'claude-opus-5-5 · Claude Code · effort: high (chosen at launch)',
      'claude-opus-5-5 · Claude Code · effort: harness default',
      'claude-opus-5-5 · Claude Code · effort: unknown',
      'claude-opus-5-5 · Claude Code · effort: harness default',
    ], 'the model tooltip carries the effort words in every state');
    // The collapsed second line has a gap under the title row: the status pill (which a touch screen wraps onto the second line) never sits
    // against the card's next line with nothing between them.
    const gap = await page.$eval('[data-agent-id=a1]', card => getComputedStyle(card.querySelector('.agent-id')).marginBottom);
    assert.equal(gap, '6px', 'a gap under the collapsed title row');
    // The expanded card keeps the effort rows (preference, and the latest snapshot when one is carried).
    await page.$eval('[data-agent-id=a1] .agent-expand', node => node.click());
    await page.waitForFunction(() => document.querySelector('[data-agent-id=a1] .profile-facts-list')?.textContent.includes('Last 24 h'));
    const facts = () => page.$eval('[data-agent-id=a1] .profile-facts-list', node => [...node.querySelectorAll('.profile-fact')].map(fact => [fact.querySelector('.profile-fact-label').textContent, fact.querySelector('.profile-fact-value, strong').textContent]));
    assert.deepEqual((await facts()).filter(row => /effort/i.test(row[0])), [['Effort preference', 'High (requested)']]);
    const runtimeTip = await page.$eval('[data-agent-id=a1] .profile-facts-list .profile-fact', fact => fact.querySelector('.profile-fact-value')?.getAttribute('data-time-tip'));
    assert.match(runtimeTip, /^effort: high \(explicit\)$/, 'the profile model row tooltip carries the effort words');
    await page.$eval('[data-agent-id=a5] .agent-expand', node => node.click());
    await page.waitForFunction(() => document.querySelector('[data-agent-id=a5] .profile-facts-list'));
    assert.deepEqual(await page.$eval('[data-agent-id=a5] .profile-facts-list', node => [...node.querySelectorAll('.profile-fact')].map(fact => [fact.querySelector('.profile-fact-label').textContent, fact.querySelector('.profile-fact-value, strong').textContent]).filter(row => /effort/i.test(row[0]))), [['Effort preference', 'High (requested)'], ['Latest effort', 'unknown']]);
    await page.$eval('[data-agent-id=a2] .agent-expand', node => node.click());
    await page.waitForFunction(() => document.querySelector('[data-agent-id=a2] .profile-facts-list'));
    assert.deepEqual((await page.$eval('[data-agent-id=a2] .profile-facts-list', node => [...node.querySelectorAll('.profile-fact')].map(fact => [fact.querySelector('.profile-fact-label').textContent, fact.querySelector('.profile-fact-value, strong').textContent]))).filter(row => row[0] === 'Owner dispatcher'), [['Owner dispatcher', 'dispa']], 'an agent card shows the owner dispatcher when one owns it');
    await page.close();
  }
  // A refresh changes a card in place: the same element stays, with its focus, its text selection and the open Output section of the profile,
  // whether the refresh was asked for or came from the event stream.
  for (const source of ['refresh', 'event']) {
    const page = await mount({ auto: { 'GET /api/rooms/r1/agents/a1/profile': { turns_today: 2 }, 'GET /api/rooms/r1/agents/a1/output?lines=200': { text: 'stderr line', truncated: false } } });
    await show(page, 'r1', [agent('a1', 'ada', { observed: 'in_turn' }), agent('a2', 'bert')]);
    await page.evaluate(() => { window.__node = document.querySelector('[data-agent-id=a1]'); window.__other = document.querySelector('[data-agent-id=a2]'); });
    await page.$eval('[data-agent-id=a1] .agent-expand', node => node.click());
    await page.waitForSelector('[data-agent-id=a1] .profile-output');
    await page.$eval('[data-agent-id=a1] .profile-output summary', node => node.click());
    await page.waitForFunction(() => document.querySelector('[data-agent-id=a1] .profile-output-text')?.textContent === 'stderr line');
    await page.evaluate(() => {
      window.__output = document.querySelector('[data-agent-id=a1] .profile-output');
      const name = document.querySelector('[data-agent-id=a1] .agent-name'); const range = document.createRange(); range.selectNodeContents(name); const selection = getSelection(); selection.removeAllRanges(); selection.addRange(range);
      document.querySelector('[data-agent-id=a1] .agent-act-pause').focus();
    });
    const next = [agent('a1', 'ada', { observed: 'idle', activity: 'Waiting', desired_rev: 2 }), agent('a2', 'bert', { desired: 'not_accepting', desired_rev: 2 })];
    if (source === 'refresh') await refresh(page, 'r1', next);
    else {
      await page.evaluate(() => { window.__event = window.__panel.source.onEvent({ agent_id: 'a1', kind: 'agent_activity', payload_json: JSON.stringify({ summary: 'event summary' }), created_at: '2026-01-01T10:05:00Z' }); });
      await answer(page, await waitRequest(page, 'GET', '/api/rooms/r1/agents'), 200, next.map(item => ({ ...item, room_id: 'r1' })));
      await page.evaluate(() => window.__event); await settle(page);
      assert.equal(await count(page, 'GET', '/api/rooms/r1/members'), 1, 'an agent event reads no members (only the first load did)');
    }
    assert.deepEqual(await cards(page), [['a1', 'ada', 'idle'], ['a2', 'bert', 'paused']], source);
    const kept = await page.evaluate(() => ({ same: document.querySelector('[data-agent-id=a1]') === window.__node && document.querySelector('[data-agent-id=a2]') === window.__other,
      output: document.querySelector('[data-agent-id=a1] .profile-output') === window.__output && window.__output.open, text: document.querySelector('[data-agent-id=a1] .profile-output-text').textContent,
      focus: document.activeElement === document.querySelector('[data-agent-id=a1] .agent-act-pause'), selected: getSelection().toString(), activity: document.querySelector('[data-agent-id=a1] .agent-activity').textContent }));
    assert.deepEqual([kept.same, kept.output, kept.text, kept.focus], [true, true, 'stderr line', true], `${source}: ${JSON.stringify(kept)}`);
    // The hand-written panel rewrote the text of a card on every refresh, which collapsed a selection in it, and re-attached the Output section,
    // which dropped the focus inside it; the page that replaced it touches only what changed.
    if (REPLACED) assert.equal(kept.selected, 'ada', `${source}: the selection in the name stays`);
    if (source === 'event') assert.equal(kept.activity, 'event summary');
    await page.close();
  }

  // A refresh with the same data changes nothing: the page keeps the record it holds for each agent, so no card renders and nothing in the list is
  // written (the clock's own text apart); one that changed renders that card alone. The hand-written panel rewrote every card on every refresh.
  if (REPLACED) {
    const page = await mount();
    await show(page, 'r1', [agent('a1', 'ada', { observed: 'in_turn' }), agent('a2', 'bert')]);
    await page.evaluate(() => {
      window.__heldMap = window.__panel.cards; window.__held = new Map(window.__heldMap); window.__written = [];
      new MutationObserver(records => { for (const record of records) { const node = record.target.nodeType === 1 ? record.target : record.target.parentElement; if (!node.closest('.agent-state-age, .agent-live-chip')) window.__written.push(`${record.type}:${node.className}`); } })
        .observe(document.querySelector('#agents-list'), { subtree: true, childList: true, characterData: true, attributes: true });
    });
    await refresh(page, 'r1', [agent('a1', 'ada', { observed: 'in_turn' }), agent('a2', 'bert')]);
    assert.deepEqual(await page.evaluate(() => [window.__panel.cards === window.__heldMap ? 'same map' : 'new map', window.__written]), ['same map', []], 'unchanged data is not written');
    await refresh(page, 'r1', [agent('a1', 'ada', { observed: 'in_turn' }), agent('a2', 'bert', { desired: 'not_accepting' })]);
    const kept = await page.evaluate(() => ({ a1: window.__panel.cards.get('a1') === window.__held.get('a1'), a2: window.__panel.cards.get('a2') === window.__held.get('a2'), written: [...new Set(window.__written)] }));
    assert.deepEqual([kept.a1, kept.a2], [true, false], 'the record of the unchanged agent is kept');
    assert.equal(kept.written.length > 0 && kept.written.every(entry => entry.length > 0), true);
    assert.equal(await page.$$eval('[data-agent-id=a1] *', nodes => nodes.length > 0), true);
    await page.close();
  }

  // A card keeps its place when another one goes and a new one arrives, and the one that went takes its node with it.
  {
    const page = await mount();
    await show(page, 'r1', [agent('a1', 'ada'), agent('a2', 'bert')]);
    await page.evaluate(() => { window.__node = document.querySelector('[data-agent-id=a2]'); });
    await refresh(page, 'r1', [agent('a2', 'bert'), agent('a3', 'cleo')]);
    assert.deepEqual((await cards(page)).map(card => card[0]), ['a2', 'a3']);
    assert.equal(await page.evaluate(() => document.querySelector('[data-agent-id=a2]') === window.__node), true);
    await page.close();
  }

  // The phone's members drawer stays open when the same room is selected again (a late second selection, a refresh) and closes when the person
  // moves to another room, or the session is reset.
  {
    const page = await mount();
    const drawer = () => page.evaluate(() => [document.querySelector('#agents-panel').classList.contains('mobile-open'), document.querySelector('.chat').classList.contains('agents-open'), document.querySelector('#agents-toggle').getAttribute('aria-expanded')]);
    await show(page, 'r1', [agent('a1', 'ada')]);
    await page.evaluate(() => window.__panel.setMobileOpen(true));
    assert.deepEqual(await drawer(), [true, true, 'true'], 'the drawer is open');
    await show(page, 'r1', [agent('a1', 'ada')]); // the same room again
    assert.deepEqual(await drawer(), [true, true, 'true'], 'selecting the same room again leaves the drawer open');
    await refresh(page, 'r1', [agent('a1', 'ada')]);
    assert.deepEqual(await drawer(), [true, true, 'true'], 'a refresh leaves it open');
    await show(page, 'r2', [agent('b1', 'bea', { room_id: 'r2' })]);
    assert.deepEqual(await drawer(), [false, false, 'false'], 'another room closes it');
    await page.evaluate(() => window.__panel.setMobileOpen(true));
    await show(page, 'r2', []);
    assert.deepEqual((await drawer())[0], true, 'open again, and the same room still leaves it');
    await show(page, 'r1', [agent('a1', 'ada')]);
    assert.deepEqual((await drawer())[0], false, 'going back to the first room is a move too');
    await page.evaluate(() => window.__panel.setMobileOpen(true)); await page.evaluate(() => window.__panel.reset());
    assert.deepEqual((await drawer())[0], false, 'a reset closes it');
    await show(page, 'r1', [agent('a1', 'ada')]); await page.evaluate(() => window.__panel.setMobileOpen(true)); await show(page, 'r1', [agent('a1', 'ada')]);
    assert.deepEqual((await drawer())[0], true, 'after a reset the room is new to the panel: the first selection closes it, the next one leaves it');
    await page.close();
  }

  // An open profile has one way out: the back arrow, first in the panel's header. The edge arrow and the phone's close button wait until it is closed, and
  // the card has no button of its own; a path or an id is cut at its separators and has the whole width; the phone's Agents tab opens the members, not the
  // profile left open from before.
  {
    const page = await mount();
    await page.setViewport({ width: 1280, height: 800 });
    await show(page, 'r1', [agent('a1', 'ada', { observed: 'in_turn' }), agent('a2', 'bert')]);
    const controls = () => page.evaluate(() => {
      const visible = el => !!el && !el.hidden && getComputedStyle(el).display !== 'none';
      const header = [...document.querySelectorAll('#agents-panel > header > *')].filter(visible).map(el => el.id || el.tagName.toLowerCase());
      const card = document.querySelector('[data-agent-id=a1]');
      const back = document.querySelector('#agent-profile-close'), frame = back.getBoundingClientRect();
      return { header, back: [back.getAttribute('aria-label'), !!back.querySelector('.icon-mask-left'), Math.abs(frame.width - frame.height) <= 1], cardButton: !!card.querySelector('.agent-expand'), closeLooking: [...document.querySelectorAll('#agents-panel button')].filter(visible).filter(button => /close|hide|back/i.test(button.getAttribute('aria-label') || '')).map(button => button.id || button.getAttribute('aria-label')) };
    });
    assert.deepEqual((await controls()).header.slice(0, 1), ['edge-agents'], 'with the members list shown the edge arrow hides the panel');
    await page.$eval('[data-agent-id=a1] .agent-expand', node => node.click());
    const profile = await waitRequest(page, 'GET', '/api/rooms/r1/agents/a1/profile');
    await answer(page, profile, 200, { native_session_id: '2c081365-8e68-4ebb-9d7f-a083a581d530', cwd: '/Users/someone/work/some-project/tmp', machine_name: 'Host' }); await settle(page);
    assert.equal(await page.$('[data-agent-id=a1] .profile-copy-resume'), null, 'a session without a confirmed resume command has no copy button');
    const open = await controls();
    assert.deepEqual([open.header[0], open.header.includes('edge-agents'), open.header.includes('agents-close'), open.back, open.cardButton, open.closeLooking], ['agent-profile-close', false, false, ['Back to members', true, true], false, ['agent-profile-close']], `one way out of a profile, first in the header, a square button: ${JSON.stringify(open)}`);
    // The path and the id: cut after / - _ . only, whole width under the label, text unchanged.
    const facts = await page.$$eval('[data-agent-id=a1] .profile-fact-mono', rows => rows.map(row => {
      const label = row.querySelector('.profile-fact-label').getBoundingClientRect(), value = row.querySelector('.profile-fact-value');
      const box = value.getBoundingClientRect(), panel = document.querySelector('#agents-panel').getBoundingClientRect();
      return { label: row.querySelector('.profile-fact-label').textContent, text: value.textContent, breaks: value.querySelectorAll('wbr').length, below: box.top >= label.bottom - 1, left: Math.round(box.left - label.left), fits: box.right <= panel.right + 1,
        after: [...value.querySelectorAll('wbr')].every(mark => /[/\-_.]$/.test(mark.previousSibling?.textContent || '')) };
    }));
    const by = name => facts.find(fact => fact.label === name);
    assert.deepEqual([by('CWD').text, by('CWD').breaks, by('CWD').after], ['/Users/someone/work/some-project/tmp', 6, true], 'the path can break after each slash and hyphen, and the text is the same');
    assert.deepEqual([by('Session').text, by('Session').after, by('Agent ID').text, by('Agent ID').after], ['2c081365-8e68-4ebb-9d7f-a083a581d530', true, 'a1', true]);
    for (const fact of facts) assert.deepEqual([fact.below, fact.left, fact.fits], [true, 0, true], `${fact.label} has the width under its label`);
    // No line of the path ends in the middle of a name: every line starts after a separator.
    const lines = await page.evaluate(() => {
      const value = [...document.querySelectorAll('[data-agent-id=a1] .profile-fact-mono')].find(row => row.querySelector('.profile-fact-label').textContent === 'CWD').querySelector('.profile-fact-value');
      const range = document.createRange(), text = value.firstChild, rows = new Map();
      for (let node of value.childNodes) { if (node.nodeType !== 3) continue; for (let i = 0; i < node.length; i++) { range.setStart(node, i); range.setEnd(node, i + 1); const rect = range.getBoundingClientRect(); const top = Math.round(rect.top); if (!rows.has(top)) rows.set(top, ''); rows.set(top, rows.get(top) + node.data[i]); } }
      return [...rows.values()];
    });
    assert.ok(lines.slice(0, -1).every(line => /[/\-_.]$/.test(line)), `a line of the path ends inside a name: ${JSON.stringify(lines)}`);
    // The back arrow closes it and the focus goes back to the card's open button.
    await page.$eval('#agent-profile-close', node => node.click()); await settle(page);
    // (the product puts the focus back a frame after the card is drawn closed, so the test waits for it instead of reading it at once)
    await page.waitForFunction(() => document.activeElement === document.querySelector('[data-agent-id=a1] .agent-expand')).catch(() => {});
    assert.equal(await page.evaluate(() => document.activeElement === document.querySelector('[data-agent-id=a1] .agent-expand')), true, 'the focus is back on the card');
    // A phone: the Agents tab opens the members list even when a profile was left open.
    await page.setViewport({ width: 390, height: 800 });
    await page.evaluate(() => document.querySelector('.app').classList.add('chat-open'));
    await page.$eval('[data-agent-id=a1] .agent-expand', node => node.click()); await settle(page);
    assert.equal(await page.evaluate(() => document.querySelector('#agents-panel').classList.contains('profile-open')), true);
    await page.$eval('#agents-toggle', node => node.click()); // opens the drawer
    await settle(page);
    assert.deepEqual(await page.evaluate(() => [document.querySelector('#agents-panel').classList.contains('mobile-open'), document.querySelector('#agents-panel').classList.contains('profile-open'), document.querySelector('#agents-panel header h2').textContent, getComputedStyle(document.querySelector('#agents-close')).display]), [true, false, 'Agents', 'none'], 'the Agents tab shows the members, titled like the tab, with no close button of its own');
    // On a phone the harness name shows beside its glyph (the beta.4 review's Q7).
    assert.deepEqual(await page.$eval('[data-agent-id=a1] .agent-harness-label', node => [node.textContent, getComputedStyle(node).display]), ['codex', 'block'], 'the harness name is small text on a phone (a flex item blockifies inline)');
    // A tap on a member in the drawer opens its profile, which has the back arrow, and the drawer stays open.
    await page.$eval('[data-agent-id=a2] .agent-expand', node => node.click()); await settle(page);
    assert.deepEqual(await page.evaluate(() => [document.querySelector('#agents-panel').classList.contains('mobile-open'), document.querySelector('#agents-panel').classList.contains('profile-open'), getComputedStyle(document.querySelector('#agent-profile-close')).display !== 'none']), [true, true, true]);
    await page.waitForFunction(() => document.querySelector('#agents-panel').getBoundingClientRect().left <= 1);
    assert.deepEqual(await page.$eval('#agents-panel', node => [Math.round(node.getBoundingClientRect().left) <= 1, Math.round(node.getBoundingClientRect().right)]), [true, 390], 'the phone profile covers the full screen width');
    await page.close();
  }

  // A load of the override form that got no answer (the network error behind the phone report) must not leave a
  // form that looks empty and saves anyway: until the stored setting has loaded the fields and both buttons are off,
  // the row says in plain words that the setting could not be loaded and offers Retry, and a successful retry shows
  // the stored value and opens the form. A save that got no answer keeps what was typed and says so plainly too.
  {
    const page = await mount();
    await show(page, 'r1', [agent('a1', 'ada')]);
    const key = 'GET /api/compaction-settings?scope=agent&key=a1';
    await page.evaluate(rule => { window.__auto[rule] = 'network'; }, key);
    await page.$eval('[data-agent-id=a1] .agent-expand', node => node.click());
    await page.waitForSelector('[data-agent-id=a1] .compaction-choice select'); await settle(page);
    const state = () => page.evaluate(() => {
      const card = document.querySelector('[data-agent-id=a1]');
      const button = name => [...card.querySelectorAll('button')].find(button => button.textContent === name);
      return { error: card.querySelector('.error')?.textContent || '', retry: !!card.querySelector('.compaction-retry'),
        save: button('Save override')?.disabled, clear: button('Clear override')?.disabled,
        select: card.querySelector('.compaction-choice select')?.disabled, input: card.querySelector('.compaction-choice input')?.disabled,
        mode: card.querySelector('.compaction-choice select')?.value, value: card.querySelector('.compaction-choice input')?.value };
    });
    assert.deepEqual(await state(), { error: 'The compaction setting could not be loaded. Check the connection and try again.', retry: true,
      save: true, clear: true, select: true, input: true, mode: 'percent', value: '' }, 'a failed load says so in plain words, offers Retry and keeps the form off');
    await page.evaluate((rule, stored) => { window.__auto[rule] = stored; }, key, [{ scope: 'agent', key: 'a1', percent: 70 }]);
    await page.$eval('[data-agent-id=a1] .compaction-retry', node => node.click());
    await page.waitForFunction(() => !document.querySelector('[data-agent-id=a1] .compaction-choice select')?.disabled);
    assert.deepEqual(await state(), { error: '', retry: false, save: false, clear: false, select: false, input: false,
      mode: 'percent', value: '70' }, 'a successful retry shows the stored override and opens the form');
    // A save that got no answer keeps the typed value and words the network error plainly.
    await page.evaluate(() => { window.__auto['PUT /api/compaction-settings'] = 'network'; });
    await page.$eval('[data-agent-id=a1] .compaction-choice input', el => { el.focus(); el.value = '90'; el.dispatchEvent(new Event('input', { bubbles: true })); });
    await settle(page);
    await page.evaluate(() => [...document.querySelectorAll('[data-agent-id=a1] button')].find(button => button.textContent === 'Save override').click()); await settle(page);
    assert.deepEqual(await state(), { error: 'Saving the change failed: the connection is down. Your edit is kept.', retry: false,
      save: false, clear: false, select: false, input: false, mode: 'percent', value: '90' }, 'a failed save keeps the typed value and says the connection is down');
    await page.close();
  }

  // The expanded card's Compaction override form keeps its controls laid out at every width:
  // the choice pair sits side by side, the unit select shows its whole option text (a clipped
  // select passed a width-only check), the value input keeps a minimum width, the save/clear
  // buttons wrap below the pair, nothing of the form leaves the card, and no painted element
  // covers the row's description.
  {
    const page = await mount();
    for (const width of [1280, 390]) {
      await page.setViewport({ width, height: 800 });
      if (width <= 700) await page.evaluate(() => { document.querySelector('.app').classList.add('chat-open'); window.__panel.setMobileOpen(true); });
      await show(page, 'r1', [agent('a1', 'ada')]);
      await page.$eval('[data-agent-id=a1] .agent-expand', node => node.click());
      await page.waitForSelector('[data-agent-id=a1] .compaction-choice select');
      const layout = await page.evaluate(() => {
        const card = document.querySelector('[data-agent-id=a1]');
        const panel = document.querySelector('#agents-panel').getBoundingClientRect();
        const choice = card.querySelector('.compaction-choice');
        const select = card.querySelector('.compaction-choice select');
        const input = card.querySelector('.compaction-choice input');
        // The description is covered by nothing painted. A closed <details>'s children keep would-be
        // boxes of the layout Chromium skipped, so they are skipped here too: they never paint.
        const desc = card.querySelector('.settings-desc');
        const inClosedDetails = el => { for (let node = el; node && node !== card; node = node.parentElement) if (node.tagName === 'DETAILS' && !node.open) return true; return false; };
        const overlaps = [];
        if (desc) {
          const dr = desc.getBoundingClientRect();
          for (const el of card.querySelectorAll('*')) {
            if (el === desc || el.contains(desc) || desc.contains(el) || inClosedDetails(el)) continue;
            const r = el.getBoundingClientRect();
            if (!r.width || !r.height) continue;
            const x = Math.max(0, Math.min(r.right, dr.right) - Math.max(r.x, dr.x));
            const y = Math.max(0, Math.min(r.bottom, dr.bottom) - Math.max(r.y, dr.y));
            if (x > 2 && y > 2) overlaps.push(`${el.tagName.toLowerCase()}.${el.className}`);
          }
        }
        return {
          choiceDisplay: choice ? getComputedStyle(choice).display : null,
          pairSideBySide: !!select && !!input && input.getBoundingClientRect().left >= select.getBoundingClientRect().right - 2,
          selectReadable: !!select && select.scrollWidth <= select.clientWidth,
          selectWide: !!select && select.getBoundingClientRect().width > 40,
          inputWideEnough: !!input && input.getBoundingClientRect().width >= 44,
          buttonsBelowPair: ['Save override', 'Clear override'].every(name => {
            const button = [...card.querySelectorAll('button')].find(button => button.textContent === name);
            return !!button && button.getBoundingClientRect().top >= choice.getBoundingClientRect().bottom - 1;
          }),
          insideCard: [choice, card.querySelector('.settings-control')].every(el => !el || el.getBoundingClientRect().right <= panel.right + 1),
          descPresent: !!desc,
          overlaps,
        };
      });
      assert.deepEqual(layout, { choiceDisplay: 'flex', pairSideBySide: true, selectReadable: true, selectWide: true, inputWideEnough: true, buttonsBelowPair: true, insideCard: true, descPresent: true, overlaps: [] }, `${width}px keeps the override form laid out: ${JSON.stringify(layout)}`);
      await page.evaluate(() => window.__panel.store.closeProfile()); await settle(page);
      await page.evaluate(() => { document.querySelector('.app').classList.remove('chat-open'); window.__panel.setMobileOpen(false); });
    }
    await page.close();
  }

  // Answers for a room the panel has left draw nothing: the agents, the people of the room, and everything after reset().
  {
    const page = await mount();
    await page.evaluate(room => { window.__first = window.__panel.setRoom(room); }, room('r1'));
    const stale = await waitRequest(page, 'GET', '/api/rooms/r1/agents');
    await page.evaluate(room => { window.__second = window.__panel.setRoom(room); }, room('r2'));
    await answer(page, await waitRequest(page, 'GET', '/api/rooms/r2/agents'), 200, [agent('b1', 'bea', { room_id: 'r2' })]);
    await answer(page, stale, 200, [agent('a1', 'ada')]);
    await page.evaluate(() => Promise.all([window.__first, window.__second]));
    await answer(page, await waitRequest(page, 'GET', '/api/rooms/r2/members'), 200, { humans: [{ id: 'usr_bob', login: 'bob', role: 'viewer' }] });
    await settle(page);
    assert.deepEqual((await cards(page)).map(card => card[0]), ['b1']);
    assert.deepEqual((await humans(page)).map(human => human[0]), ['usr_bob']);
    assert.equal((await page.evaluate(() => [...window.__panel.cards.keys()])).join(), 'b1');
    // The people of room r2 arrive after the panel moved to r3.
    await page.evaluate(room => { window.__third = window.__panel.setRoom(room); }, room('r3'));
    await answer(page, await waitRequest(page, 'GET', '/api/rooms/r3/agents'), 200, []);
    await page.evaluate(() => window.__third); await settle(page);
    assert.deepEqual(await humans(page), [], 'the people of the previous room are gone');
    await answer(page, await waitRequest(page, 'GET', '/api/rooms/r3/members'), 200, { humans: [{ id: 'usr_me', login: 'me', role: 'owner' }] });
    await settle(page);
    assert.deepEqual((await humans(page)).map(human => human[0]), ['usr_me']);
    // After reset() a held read draws nothing.
    await page.evaluate(() => { window.__again = window.__panel.refresh(); });
    const held = await page.evaluate(() => window.__requests.findLastIndex(request => request.path === '/api/rooms/r3/agents'));
    await page.evaluate(() => window.__panel.reset());
    await answer(page, held, 200, [agent('c1', 'cy', { room_id: 'r3' })]);
    await page.evaluate(() => window.__again); await settle(page);
    assert.equal(await page.$('[data-agent-id=c1]'), null);
    assert.equal(await count(page, 'GET', '/api/rooms/r3/members'), 1, 'a read that was dropped does not go on to read the members');
    await page.close();
  }

  // A list answer is staged until its ticket is accepted: a superseded read cannot write source records, availability or cards, while an
  // accepted read reconciles revisions so an older list does not undo a newer control response. A selection polls switches only after its own
  // accepted read is still the current destination.
  {
    const page = await mount();
    await show(page, 'r1', [agent('a1', 'ada', { desired: 'active', desired_rev: 1, generation: 1 })]);
    await page.evaluate(() => { window.__oldRead = window.__panel.refresh(); });
    const oldList = await waitRequest(page, 'GET', '/api/rooms/r1/agents');
    await page.evaluate(() => { window.__newRead = window.__panel.refresh(); });
    const newList = await page.evaluate(() => window.__requests.findLastIndex(request => request.path === '/api/rooms/r1/agents' && !request.answered));
    await answer(page, newList, 200, [agent('a1', 'ada', { desired: 'active', desired_rev: 1, generation: 1 })]);
    await answer(page, await waitRequest(page, 'GET', '/api/rooms/r1/members'), 200, people);
    await page.evaluate(() => window.__newRead); await settle(page);
    await answer(page, oldList, 404, { message: 'gone' });
    await page.evaluate(() => window.__oldRead); await settle(page);
    assert.deepEqual(await page.evaluate(() => ({
      available: window.__panel.source.available,
      state: window.__panel.store.state.peek(),
      ids: [...window.__panel.source.agents.keys()],
      cards: [...window.__panel.cards.keys()],
      humans: window.__panel.store.humans.peek().length,
    })), { available: true, state: 'ready', ids: ['a1'], cards: ['a1'], humans: 2 }, 'a superseded list answer leaves source records, availability and cards untouched');
    await page.evaluate(() => {
      const source = window.__panel.source;
      source.agents.set('a1', { ...source.agents.get('a1'), desired: 'stopped', observed: 'stopped', desired_rev: 2, generation: 2 });
      window.__olderList = window.__panel.refresh();
    });
    await answer(page, await waitRequest(page, 'GET', '/api/rooms/r1/agents'), 200, [agent('a1', 'ada', { desired: 'active', observed: 'idle', desired_rev: 1, generation: 1 })]);
    await answer(page, await waitRequest(page, 'GET', '/api/rooms/r1/members'), 200, people);
    await page.evaluate(() => window.__olderList); await settle(page);
    assert.deepEqual(await page.evaluate(() => {
      const source = window.__panel.source.agents.get('a1'), card = window.__panel.cards.get('a1');
      return { source: [source.desired, source.observed, source.desired_rev, source.generation], card: [card.desired, card.desired_rev] };
    }), { source: ['stopped', 'stopped', 2, 2], card: ['stopped', 2] }, 'an accepted older list keeps the newer control revision in source and on the card');
    await page.close();
  }
  {
    const page = await mount();
    await page.evaluate(() => { window.__polls = []; window.__panel.pollSwitches = async function () { window.__polls.push(this.room?.id || ''); }; });
    await page.evaluate(room => { window.__failed = window.__panel.setRoom(room); }, room('r1'));
    await answer(page, await waitRequest(page, 'GET', '/api/rooms/r1/agents'), 500, { message: 'failed' });
    await page.evaluate(() => window.__failed); await settle(page);
    assert.deepEqual(await page.evaluate(() => window.__polls), [], 'a failed roster read does not start switch polling');
    await page.evaluate(room => { window.__first = window.__panel.setRoom(room); }, room('r2'));
    const staleList = await waitRequest(page, 'GET', '/api/rooms/r2/agents');
    await page.evaluate(room => { window.__second = window.__panel.setRoom(room); }, room('r3'));
    await answer(page, await waitRequest(page, 'GET', '/api/rooms/r3/agents'), 200, [agent('a1', 'ada', { room_id: 'r3', switch: { state: 'starting' } })]);
    await answer(page, await waitRequest(page, 'GET', '/api/rooms/r3/members'), 200, people);
    await page.evaluate(() => window.__second); await settle(page);
    assert.deepEqual(await page.evaluate(() => window.__polls), ['r3'], 'only the current accepted destination polls switches');
    await answer(page, staleList, 200, [agent('a1', 'ada', { room_id: 'r2' })]);
    await page.evaluate(() => window.__first); await settle(page);
    assert.deepEqual(await page.evaluate(() => window.__polls), ['r3'], 'a stale read settling later cannot poll');
    assert.equal(await count(page, 'GET', '/api/rooms/r2/agents'), 1, 'each selection requests its roster once');
    assert.equal(await count(page, 'GET', '/api/rooms/r3/agents'), 1, 'the destination requests its roster once');
    await page.close();
  }

  // waitForCard answers true when the card is there or arrives for the same room, and false when the time is up or the room is another one.
  {
    const page = await mount();
    await page.evaluate(room => { window.__shown = window.__panel.setRoom(room); }, room('r1'));
    const found = await page.evaluate(() => { window.__wait = window.__panel.waitForCard('a1', 'r1', 3000); return 'pending'; });
    assert.equal(found, 'pending');
    await answer(page, await waitRequest(page, 'GET', '/api/rooms/r1/agents'), 200, [agent('a1', 'ada')]);
    assert.equal(await page.evaluate(() => window.__wait), true);
    assert.equal(await rootedEvaluate(page, () => window.__panel['waitFor' + 'Card']('a1', 'r1')), true, 'a card that is already there answers at once');
    assert.equal(await rootedEvaluate(page, () => window.__panel['waitFor' + 'Card']('a1', 'r2', 100)), false, 'another room');
    assert.equal(await rootedEvaluate(page, () => window.__panel['waitFor' + 'Card']('nobody', 'r1', 100)), false, 'no such agent');
    await page.close();
  }

  // The buttons of a card do what they say: control calls carry the revision the card was drawn from and the list is read again afterwards; a
  // refusal is shown and the card stays; the card's other buttons hand the agent to the page.
  {
    const page = await mount();
    await show(page, 'r1', [agent('a1', 'ada', { recovery_block: true, recovery_state: 'people', desired_rev: 4 })]);
    await page.$eval('[data-agent-id=a1] .agent-act-pause', node => node.click());
    const control = await waitRequest(page, 'POST', '/api/agents/a1/control');
    assert.deepEqual(await page.evaluate(index => window.__requests[index].body, control), { desired: 'not_accepting', rev: 4 });
    await answer(page, control, 200, agent('a1', 'ada', { desired: 'not_accepting', desired_rev: 5 }));
    // The control's answer is an agent event (a read of the agents, no members), then the control's own read follows (agents, then members).
    const changed = [agent('a1', 'ada', { desired: 'not_accepting', desired_rev: 5, recovery_block: true, recovery_state: 'people' })];
    await answer(page, await waitRequest(page, 'GET', '/api/rooms/r1/agents'), 200, changed);
    await answer(page, await waitRequest(page, 'GET', '/api/rooms/r1/agents'), 200, changed);
    await answer(page, await waitRequest(page, 'GET', '/api/rooms/r1/members'), 200, people);
    await settle(page);
    assert.deepEqual(await cards(page), [['a1', 'ada', 'paused']]);
    await page.$eval('[data-agent-id=a1] .agent-act-stop', node => node.click());
    await answer(page, await page.evaluate(() => window.__requests.findLastIndex(request => request.path === '/api/agents/a1/control')), 409, { message: 'The agent changed; read it again', error: 'stale' });
    await settle(page);
    assert.equal(await page.$eval('#agents-error', node => node.textContent), 'The agent changed; read it again');
    assert.deepEqual(await cards(page), [['a1', 'ada', 'paused']]);
    await calls(page);
    await page.$eval('[data-agent-id=a1] .agent-message', node => node.click());
    await page.$eval('[data-agent-id=a1] .agent-private', node => node.click());
    await page.$eval('[data-agent-id=a1] .agent-recovery', node => node.click());
    await page.$eval('[data-human-id=usr_bob] .human-dm', node => node.click());
    assert.deepEqual(await calls(page), [['private', 'a1'], ['private', 'a1'], ['recovery', 'a1'], ['human', 'usr_bob']]);
    await page.close();
  }

  // A stop of an agent with open run_command jobs is refused (agent_has_running_commands): the panel shows the refusal's
  // message (it names the jobs) in a confirmation and, on confirm, repeats the stop with cancel_commands; the card follows the answer.
  {
    const page = await mount();
    await show(page, 'r1', [agent('a1', 'ada', { desired_rev: 2 })]);
    await page.$eval('[data-agent-id=a1] .agent-act-stop', node => node.click());
    const control = await waitRequest(page, 'POST', '/api/agents/a1/control');
    assert.deepEqual(await page.evaluate(index => window.__requests[index].body, control), { desired: 'stopped', rev: 2 });
    await answer(page, control, 409, { message: 'agent still has open run_command jobs: cmd-1 (build, running), cmd-2 (serve, queued). Repeat the stop with cancel_commands to end them too.', error: 'agent_has_running_commands' });
    await settle(page);
    const dialog = () => page.$eval('#app-dialog', node => ({ open: node.open, title: node.querySelector('#app-dialog-title')?.textContent, body: node.querySelector('.app-dialog-message')?.textContent, confirm: node.querySelector('.app-dialog-ok')?.textContent }));
    assert.deepEqual([(await dialog()).open, (await dialog()).title, (await dialog()).confirm], [true, 'Please confirm', 'Stop and cancel']);
    assert.match((await dialog()).body, /cmd-1 \(build, running\), cmd-2 \(serve, queued\)/);
    await page.$eval('#app-dialog .app-dialog-ok', node => node.click());
    const retry = await waitRequest(page, 'POST', '/api/agents/a1/control');
    assert.deepEqual(await page.evaluate(index => window.__requests[index].body, retry), { desired: 'stopped', rev: 2, cancel_commands: true });
    await answer(page, retry, 200, agent('a1', 'ada', { desired: 'stopped', observed: 'stopped', desired_rev: 3 }));
    const stopped = [agent('a1', 'ada', { desired: 'stopped', observed: 'stopped', desired_rev: 3 })];
    await answer(page, await waitRequest(page, 'GET', '/api/rooms/r1/agents'), 200, stopped);
    await answer(page, await waitRequest(page, 'GET', '/api/rooms/r1/agents'), 200, stopped);
    await answer(page, await waitRequest(page, 'GET', '/api/rooms/r1/members'), 200, people);
    await settle(page);
    assert.deepEqual(await cards(page), [['a1', 'ada', 'stopped']]);
    await page.close();
  }

  // A decline of the confirmation sends no second stop and the card stays as it was.
  {
    const page = await mount();
    await show(page, 'r1', [agent('a1', 'ada', { desired_rev: 2 })]);
    await page.$eval('[data-agent-id=a1] .agent-act-stop', node => node.click());
    const control = await waitRequest(page, 'POST', '/api/agents/a1/control');
    await answer(page, control, 409, { message: 'agent still has open run_command jobs: cmd-1 (build, running). Repeat the stop with cancel_commands to end them too.', error: 'agent_has_running_commands' });
    await settle(page);
    await page.$eval('#app-dialog .app-dialog-cancel', node => node.click());
    await settle(page);
    assert.equal(await count(page, 'POST', '/api/agents/a1/control'), 1, 'a decline sends no second stop');
    assert.deepEqual(await cards(page), [['a1', 'ada', 'idle']]);
    await page.close();
  }

  // A viewer or a closed room cannot spawn; the button follows the room the panel shows.
  {
    const page = await mount({ role: 'viewer' });
    await show(page, 'r1', []);
    assert.deepEqual(await page.$eval('#spawn-open', node => [node.disabled, node.title]), [true, 'Viewers cannot spawn agents']);
    await page.close();
    const open = await mount();
    await show(open, 'r1', []);
    assert.equal(await open.$eval('#spawn-open', node => node.disabled), false);
    await open.evaluate(room => window.__panel.setRoomFacts(room), room('r1', { lifecycle: 'archived' }));
    assert.equal(await open.$eval('#spawn-open', node => node.disabled), true);
    await open.evaluate(room => window.__panel.setRoomFacts(room), room('r1', { kind: 'dm' }));
    assert.equal(await open.$eval('#spawn-open', node => node.disabled), true);
    await open.close();
  }

  // The profile replaces the list of members in place: the title, the close button, the expanded card and its facts, first from the card and then
  // with what the profile read adds; the close button, the same button again, Escape and the agent leaving all bring the list back, and Escape
  // leaves an open dialog alone.
  {
    const page = await mount();
    await show(page, 'r1', [agent('a1', 'ada', { observed: 'in_turn', role_emoji: '🔧', role_label: 'Craft lead' }), agent('a2', 'bert', { role_emoji: '✦' })]);
    assert.equal(await page.$eval('[data-agent-id=a1] .agent-emoji', node => node.title), 'Craft lead', 'hovering the role emoji names the role');
    const alignment = () => page.$eval('[data-agent-id=a1]', card => {
      const center = selector => { const box = card.querySelector(selector).getBoundingClientRect(); return box.top + box.height / 2; };
      return Math.abs(center('.agent-emoji') - center('.agent-name'));
    });
    assert.ok(await alignment() <= 1, 'the role emoji is vertically centered with the name in the card');
    assert.ok(await page.$eval('[data-agent-id=a2]', card => {
      const center = selector => { const box = card.querySelector(selector).getBoundingClientRect(); return box.top + box.height / 2; };
      return Math.abs(center('.agent-emoji') - center('.agent-name'));
    }) <= 1, 'a text role glyph is centered with the name too');
    const state = () => page.evaluate(() => ({ title: document.querySelector('#agents-panel header h2').textContent, closeHidden: document.querySelector('#agent-profile-close').hidden, open: document.querySelector('#agents-panel').classList.contains('profile-open'),
      expanded: [...document.querySelectorAll('[data-agent-id]')].map(card => [card.dataset.agentId, card.classList.contains('expanded'), card.querySelector('.agent-expand')?.getAttribute('aria-expanded') ?? null, card.querySelector('.agent-expand')?.getAttribute('aria-label') ?? null]),
      facts: [...document.querySelectorAll('[data-agent-id=a1] .profile-fact')].map(row => [row.querySelector('.profile-fact-label').textContent, row.querySelector('.profile-fact-value').textContent]) }));
    const closed = await state();
    assert.deepEqual([closed.title, closed.closeHidden, closed.open], ['Members', true, false]);
    assert.deepEqual(closed.facts, []);
    await page.$eval('[data-agent-id=a1] .agent-expand', node => node.click());
    assert.ok(await alignment() <= 1, 'the role emoji remains centered in the expanded profile header');
    const profile = await waitRequest(page, 'GET', '/api/rooms/r1/agents/a1/profile');
    const opened = await state();
    assert.deepEqual([opened.title, opened.closeHidden, opened.open], ['Agent profile', false, true]);
    assert.deepEqual(opened.expanded, [['a1', true, null, null], ['a2', false, 'false', 'Open agent profile']], 'an open card has no button of its own: the panel\'s back arrow is the one way out');
    const labels = opened.facts.map(fact => fact[0]);
    assert.deepEqual(labels, ['Runtime', 'Agent ID'], 'the card alone gives these until the profile is read');
    assert.equal(opened.facts.some(fact => fact[0] === 'Role'), false, 'the role is on the card, not repeated in the facts');
    await answer(page, profile, 200, { native_session_id: 'sess-1', resume_command: 'codex resume sess-1', cwd: '/work', branch: 'main', machine_name: 'Host', project_name: 'Alpha', spawned_by: 'owner', turns_today: 3, cost_today: 0.42 });
    await settle(page);
    const full = await state();
    assert.deepEqual(full.facts.map(fact => fact[0]), ['Runtime', 'Session', 'Resume', 'CWD', 'Branch', 'Machine', 'Project', 'Spawned', 'Last 24 h', 'Agent ID']);
    assert.deepEqual(full.facts.find(fact => fact[0] === 'Last 24 h'), ['Last 24 h', '3 turns · $0.42']);
    assert.deepEqual(await page.$eval('[data-agent-id=a1] .profile-copy-resume', node => [node.getAttribute('aria-label'), node.title, !!node.querySelector('.icon-mask-copy')]), ['Copy resume command', 'Copy resume command', true], 'the resume command has a labelled copy icon');
    await page.evaluate(() => { window.__copiedResume = ''; Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText: async value => { window.__copiedResume = value; } } }); });
    await page.$eval('[data-agent-id=a1] .profile-copy-resume', button => button.click());
    await page.waitForFunction(() => window.__copiedResume === 'codex resume sess-1');
    await page.$eval('#agent-profile-close', node => node.click());
    assert.deepEqual((await state()).title, 'Members');
    await page.waitForFunction(() => document.activeElement === document.querySelector('[data-agent-id=a1] .agent-expand')).catch(() => {}); // the focus goes back a frame after the card is drawn closed
    assert.equal(await page.evaluate(() => document.activeElement === document.querySelector('[data-agent-id=a1] .agent-expand')), true, 'closing returns the focus to the card');
    // The back arrow closes it again; a click on the card outside its buttons opens it.
    await page.$eval('[data-agent-id=a2]', node => node.click());
    assert.equal((await state()).open, true);
    await page.$eval('#agent-profile-close', node => node.click());
    assert.equal((await state()).open, false);
    // Escape closes it, unless a dialog is open.
    await page.$eval('[data-agent-id=a1] .agent-expand', node => node.click());
    await page.evaluate(() => document.querySelector('#spawn-dialog').showModal());
    await page.keyboard.press('Escape'); await page.evaluate(() => document.querySelector('#spawn-dialog').close());
    assert.equal((await state()).open, true, 'Escape belongs to the dialog');
    await page.keyboard.press('Escape');
    assert.equal((await state()).open, false);
    // The agent leaving the room closes it.
    await page.$eval('[data-agent-id=a2] .agent-expand', node => node.click());
    await refresh(page, 'r1', [agent('a1', 'ada')]);
    assert.deepEqual([(await state()).title, (await state()).open], ['Members', false]);
    await page.close();
  }

  // Answers of a profile that is not the open one any more draw nothing: after it was closed, after another agent was opened, after the room changed
  // and after reset().
  {
    const page = await mount();
    await show(page, 'r1', [agent('a1', 'ada'), agent('a2', 'bert')]);
    const facts = id => page.$$eval(`[data-agent-id=${id}] .profile-fact-label`, nodes => nodes.map(node => node.textContent));
    await page.$eval('[data-agent-id=a1] .agent-expand', node => node.click());
    const first = await waitRequest(page, 'GET', '/api/rooms/r1/agents/a1/profile');
    await page.$eval('[data-agent-id=a2] .agent-expand', node => node.click());
    const second = await waitRequest(page, 'GET', '/api/rooms/r1/agents/a2/profile');
    await answer(page, first, 200, { cwd: '/first' }); await settle(page);
    assert.deepEqual([(await facts('a1')).includes('CWD'), (await facts('a2')).includes('CWD')], [false, false], 'the profile of the agent that was left for another draws nothing');
    await answer(page, second, 200, { cwd: '/second' }); await settle(page);
    assert.equal((await facts('a2')).includes('CWD'), true);
    await page.$eval('#agent-profile-close', node => node.click());
    await page.$eval('[data-agent-id=a1] .agent-expand', node => node.click());
    await waitRequest(page, 'GET', '/api/rooms/r1/agents/a1/profile');
    const held = await page.evaluate(() => window.__requests.findLastIndex(request => request.path === '/api/rooms/r1/agents/a1/profile'));
    await page.$eval('#agent-profile-close', node => node.click());
    const beforeLate = await facts('a1');
    await answer(page, held, 200, { cwd: '/late' }); await settle(page);
    assert.deepEqual(await facts('a1'), beforeLate, 'the answer for a profile that was closed adds nothing');
    assert.equal(beforeLate.includes('CWD'), false);
    // A room change and a reset drop the read of a profile that is still open.
    await page.$eval('[data-agent-id=a1] .agent-expand', node => node.click());
    const open = await page.evaluate(() => window.__requests.findLastIndex(request => request.path === '/api/rooms/r1/agents/a1/profile'));
    await page.evaluate(room => window.__panel.setRoomFacts(room), room('r2'));
    await answer(page, open, 200, { cwd: '/other-room' }); await settle(page);
    assert.deepEqual([(await page.$$('.profile-fact')).length, await page.$eval('#agents-panel header h2', node => node.textContent)], [0, 'Members']);
    await page.close();
  }

  // The Output section is for the project's owner or an admin: collapsed until opened, read from the machine on opening and on request, with the
  // end of the output, a note when nothing was captured, the server's own words when it fails, and a read for a profile that was closed drawn nowhere.
  {
    const viewer = await mount({ owner: false, role: 'viewer' });
    await show(viewer, 'r1', [agent('a1', 'ada')]);
    await viewer.$eval('[data-agent-id=a1] .agent-expand', node => node.click());
    assert.equal(await viewer.$('[data-agent-id=a1] .profile-output'), null, 'a viewer has no Output section');
    await viewer.close();
    const page = await mount({ owner: false, role: 'owner' });
    await show(page, 'r1', [agent('a1', 'ada'), agent('a2', 'bert')]);
    const output = () => page.$eval('[data-agent-id=a1] .profile-output', node => ({ open: node.open, text: node.querySelector('.profile-output-text').textContent, hidden: node.querySelector('.profile-output-text').hidden, status: node.querySelector('.profile-output-status').textContent,
      refresh: node.querySelector('.profile-output-refresh').disabled, download: node.querySelector('.profile-output-download').disabled }));
    await page.$eval('[data-agent-id=a1] .agent-expand', node => node.click());
    assert.deepEqual(await output(), { open: false, text: '', hidden: true, status: '', refresh: false, download: true });
    assert.equal(await count(page, 'GET', '/api/rooms/r1/agents/a1/output?lines=200'), 0, 'nothing is read before the section is opened');
    await page.$eval('[data-agent-id=a1] .profile-output summary', node => node.click());
    const read = await waitRequest(page, 'GET', '/api/rooms/r1/agents/a1/output?lines=200');
    assert.deepEqual([(await output()).status, (await output()).refresh], ['Loading…', true]);
    await answer(page, read, 200, { text: 'line one\nline two\n', truncated: true }); await settle(page);
    assert.deepEqual(await output(), { open: true, text: 'line one\nline two\n', hidden: false, status: 'Earlier output is not shown.', refresh: false, download: false });
    await page.$eval('[data-agent-id=a1] .profile-output-refresh', node => node.click());
    await answer(page, await page.evaluate(() => window.__requests.findLastIndex(request => request.path.includes('/output'))), 200, { text: '', truncated: false }); await settle(page);
    assert.deepEqual([(await output()).status, (await output()).hidden, (await output()).download], ['No output has been captured for this agent yet.', true, true]);
    await page.$eval('[data-agent-id=a1] .profile-output-refresh', node => node.click());
    await answer(page, await page.evaluate(() => window.__requests.findLastIndex(request => request.path.includes('/output'))), 404, { message: 'No output', error: 'no_output' }); await settle(page);
    assert.equal((await output()).status, 'No output has been captured for this agent yet.');
    await page.$eval('[data-agent-id=a1] .profile-output-refresh', node => node.click());
    await answer(page, await page.evaluate(() => window.__requests.findLastIndex(request => request.path.includes('/output'))), 502, { message: 'The machine is offline' }); await settle(page);
    assert.equal((await output()).status, 'The machine is offline');
    // A read that is still held when the profile closes, and opens again, writes into the new section only.
    await page.$eval('[data-agent-id=a1] .profile-output-refresh', node => node.click());
    const stale = await page.evaluate(() => window.__requests.findLastIndex(request => request.path.includes('/output')));
    await page.$eval('#agent-profile-close', node => node.click());
    await page.$eval('[data-agent-id=a1] .agent-expand', node => node.click());
    await answer(page, stale, 200, { text: 'old read', truncated: false }); await settle(page);
    assert.deepEqual([(await output()).open, (await output()).text], [false, ''], 'a new section starts closed and empty');
    await page.close();
  }

  // Show agent's logs: an icon button on an open profile, for the project's owner or an admin only. It opens a popup over the same output: the last
  // 200 lines with ANSI codes taken out, a lines field that reads again, a highlight that marks literal text (never HTML, never a pattern) and steps
  // through it with Enter and Shift+Enter, Follow that reads on the agent's events at most every 4 s and backs off on a 429, and Escape that closes
  // it and gives the focus back to the button.
  {
    const viewer = await mount({ owner: false, role: 'viewer' });
    await show(viewer, 'r1', [agent('a1', 'ada')]);
    await viewer.$eval('[data-agent-id=a1] .agent-expand', node => node.click());
    assert.equal(await viewer.$('[data-agent-id=a1] .agent-logs'), null, 'a viewer has no logs button');
    await viewer.close();
    const page = await mount({ owner: false, role: 'owner' });
    await show(page, 'r1', [agent('a1', 'ada', { observed: 'in_turn' }), agent('a2', 'bert')]);
    assert.equal(await page.$('[data-agent-id=a1] .agent-logs'), null, 'a closed card has no logs button');
    await page.$eval('[data-agent-id=a1] .agent-expand', node => node.click());
    const button = await page.$eval('[data-agent-id=a1] .agent-logs', node => ({ label: node.getAttribute('aria-label'), title: node.title, text: node.textContent.trim(), icon: !!node.querySelector('.icon-mask-scroll-text'), mask: getComputedStyle(node.querySelector('.icon-mask')).maskImage || getComputedStyle(node.querySelector('.icon-mask')).webkitMaskImage }));
    assert.deepEqual([button.label, button.title, button.text, button.icon], ["Show agent's logs", "Show agent's logs", '', true], 'an icon button with a tooltip, no text');
    assert.match(button.mask, /scroll-text\.svg/);
    await page.$eval('[data-agent-id=a1] .agent-logs', node => { node.focus(); node.click(); });
    const first = await waitRequest(page, 'GET', '/api/rooms/r1/agents/a1/output?lines=200&stream=conversation');
    assert.equal(await count(page, 'GET', '/api/rooms/r1/agents/a1/output?lines=200'), 0, 'the popup opens on the conversation, not on stderr');
    await page.waitForSelector('#agent-log-dialog .agent-log-text'); // the dialog's content is drawn on the store's signal after the click; under load the $eval read before it
    const dialog = () => page.$eval('#agent-log-dialog', node => ({ open: node.open, title: node.querySelector('h2')?.textContent, text: node.querySelector('.agent-log-text')?.textContent, marks: [...node.querySelectorAll('mark')].map(mark => mark.textContent),
      current: node.querySelector('mark.current')?.textContent || '', count: node.querySelector('.agent-log-count')?.textContent, status: node.querySelector('.agent-log-status')?.textContent, focus: node.contains(document.activeElement), lines: node.querySelector('.agent-log-lines input')?.value,
      inputmode: node.querySelector('.agent-log-lines input')?.getAttribute('inputmode'), html: node.querySelector('.agent-log-text')?.innerHTML }));
    assert.deepEqual([(await dialog()).open, (await dialog()).title, (await dialog()).focus, (await dialog()).lines, (await dialog()).inputmode], [true, 'Logs · ada', true, '200', 'numeric']);
    // The stream switch: Conversation first and chosen, Stderr second. A conversation is drawn a record a line, each with its time and a label
    // for its kind in front of its text: the server's line for a withheld turn, an adapter's unknown event and the cut marker among them. The
    // labels are this page's elements; whatever the log holds is text.
    const streams = () => page.$eval('#agent-log-dialog .agent-log-stream-select', node => ({ value: node.value, options: [...node.options].map(option => [option.value, option.textContent]), label: node.getAttribute('aria-label'), shown: !node.closest('[hidden]') }));
    assert.deepEqual(await streams(), { value: 'conversation', options: [['conversation', 'Conversation'], ['stderr', 'Stderr']], label: 'Which log', shown: true });
    await page.$eval('#agent-log-dialog .agent-log-text', node => { node.style.flex = '0 0 10px'; node.style.minHeight = '10px'; node.style.maxHeight = '10px'; node.style.overflow = 'auto'; });
    const atEnd = () => page.$eval('#agent-log-dialog .agent-log-text', node => node.scrollTop > 0 && node.scrollHeight - node.scrollTop - node.clientHeight <= 8);
    await answer(page, first, 200, { withheld: 1, truncated: true, text: ['... earlier part cut', '\tthe end of a long record', '2026-11-23T10:00:00Z turn_start turn t1 gen 0 normal claude/native m', '2026-11-23T10:00:01Z prompt [{"body":"go"}]',
      '2026-11-23T10:00:02Z assistant I will <b>look</b>.', '\tThen answer.', '2026-11-23T10:00:03Z tool_call Bash {"command":"ls"}', '2026-11-23T10:00:04Z tool_result Bash', '\t2026-11-23T10:00:04Z turn_end forged', '2026-11-23T10:00:05Z event hologram.frame',
      '2026-11-23T10:00:06Z withheld private chat turn: content withheld', '2026-11-23T10:00:07Z turn_end answered, exit 0'].join('\n') + '\n' }); await settle(page);
    assert.equal(await atEnd(), true, 'the first log answer opens at its end with Follow off');
    const records = () => page.$$eval('#agent-log-dialog .agent-log-record', nodes => nodes.map(node => [node.dataset.kind, node.querySelector('.agent-log-time')?.textContent || '', node.querySelector('.agent-log-kind')?.textContent || '']));
    assert.deepEqual(await records(), [['cut', '', 'Cut'], ['turn_start', '10:00:00', 'Turn'], ['prompt', '10:00:01', 'Prompt'], ['assistant', '10:00:02', 'Assistant'], ['tool_call', '10:00:03', 'Tool call'], ['tool_result', '10:00:04', 'Tool result'],
      ['event', '10:00:05', 'Event'], ['withheld', '10:00:06', 'Withheld'], ['turn_end', '10:00:07', 'Turn end']]);
    assert.equal((await dialog()).text, ['Cut the beginning of this record is not shown', 'the end of a long record', '10:00:00 Turn turn t1 gen 0 normal claude/native m', '10:00:01 Prompt [{"body":"go"}]', '10:00:02 Assistant I will <b>look</b>.', 'Then answer.',
      '10:00:03 Tool call Bash {"command":"ls"}', '10:00:04 Tool result Bash', '2026-11-23T10:00:04Z turn_end forged', '10:00:05 Event hologram.frame', '10:00:06 Withheld private chat turn: content withheld', '10:00:07 Turn end answered, exit 0'].join('\n') + '\n');
    assert.equal(await page.$('#agent-log-dialog .agent-log-text b'), null, 'no element comes from the conversation');
    assert.equal((await dialog()).status, 'Earlier output is not shown. 1 turn is withheld: a private chat you are not in, a restricted room you cannot read, or a turn the server cannot place in a room.');
    assert.match(await page.$eval('#agent-log-dialog .agent-log-note', node => node.textContent), /asked, what it said and the tools it ran/);
    // The highlight runs over the records' text, across records, and not over the labels.
    await page.type('#agent-log-dialog .agent-log-query', 'turn'); await rootedEvaluate(page, () => new Promise(resolve => setTimeout(resolve, 250)));
    assert.deepEqual([(await dialog()).marks, (await dialog()).count], [['turn', 'turn', 'turn'], '3 matches'], 'the Turn and Turn end labels are not matches');
    await page.keyboard.press('Enter'); await page.keyboard.press('Enter'); await settle(page);
    assert.deepEqual([(await dialog()).count, await page.$eval('#agent-log-dialog mark.current', node => node.closest('.agent-log-record').dataset.kind)], ['2 of 3', 'tool_result']);
    await page.$eval('#agent-log-dialog .agent-log-query', node => { node.select(); }); await page.keyboard.press('Backspace'); await rootedEvaluate(page, () => new Promise(resolve => setTimeout(resolve, 250)));
    // Stderr is the second choice: it is read at once, what was shown goes, and it is drawn as the plain text it is.
    await page.select('#agent-log-dialog .agent-log-stream-select', 'stderr');
    const second = await waitRequest(page, 'GET', '/api/rooms/r1/agents/a1/output?lines=200');
    assert.deepEqual([(await dialog()).text, (await streams()).value, await page.$eval('#agent-log-dialog .agent-log-text', node => node.dataset.stream)], ['', 'stderr', 'stderr']);
    assert.match(await page.$eval('#agent-log-dialog .agent-log-note', node => node.textContent), /printed to stderr/);
    await answer(page, second, 200, { text: '\u001b[31mError\u001b[0m: <b>bold</b> one\nok\nERROR again\n', truncated: false }); await settle(page);
    assert.equal(await atEnd(), true, 'switching streams opens the new answer at its end with Follow off');
    assert.equal(await page.$('#agent-log-dialog .agent-log-record'), null, 'stderr has no records');
    assert.equal((await dialog()).text, 'Error: <b>bold</b> one\nok\nERROR again\n', 'ANSI codes are stripped and markup is text');
    assert.equal(await page.$('#agent-log-dialog .agent-log-text b'), null, 'no element comes from the log');
    // Download saves the server's text as it came: ANSI codes and all, not the drawing.
    await page.evaluate(() => { window.__saved = []; const make = URL.createObjectURL.bind(URL); URL.createObjectURL = blob => { window.__saved.push(blob.text()); return make(blob); }; HTMLAnchorElement.prototype.click = function () { window.__savedName = this.download; }; });
    await page.$eval('#agent-log-dialog .agent-log-download', node => node.click());
    assert.deepEqual(await page.evaluate(async () => [await Promise.all(window.__saved), window.__savedName]), [['\u001b[31mError\u001b[0m: <b>bold</b> one\nok\nERROR again\n'], 'ada-logs.txt']);
    // The summary over the text: the state chip, a last activity that ticks with the panel's clock, and the health flags of the card.
    const summary = () => page.$eval('#agent-log-dialog .agent-summary', node => ({ state: node.dataset.state, chip: node.querySelector('.agent-summary-chip').textContent, activity: node.querySelector('.agent-summary-activity').textContent, turn: node.querySelector('.agent-summary-turn')?.textContent || '' }));
    const shown = await summary();
    assert.deepEqual([shown.state, shown.chip, shown.turn], ['working', 'Working', 'In a turn'], JSON.stringify(shown));
    assert.match(shown.activity, /^Last activity .+ ago$/);
    await page.$eval('#agent-log-dialog .agent-log-text', node => { window.__logText = node.firstChild; });
    // The store's own one-second tick would put the real time back between the write and the read: it is stopped for this check.
    await page.evaluate(() => { clearInterval(window.__panel.store.tick); window.__panel.store.now.value = Date.parse('2026-01-01T10:03:12Z'); }); await settle(page);
    assert.equal((await summary()).activity, 'Last activity 3m 12s ago', 'the last activity follows the clock');
    assert.equal(await page.$eval('#agent-log-dialog .agent-log-text', node => !!window.__logText && node.firstChild === window.__logText), true, 'a tick leaves the log text alone');
    // A turn acknowledged while the page is open has a start, and the turn line counts from it; its end forgets it.
    const turnStart = await page.evaluate(() => { const source = window.__panel.source; void source.onEvent({ kind: 'turn_ack_started', agent_id: 'a1', turn_id: 't9', created_at: '2026-01-01T09:22:00Z', payload_json: '{}' });
      const started = source.normalize({ id: 'a1' }).turn_started_at; void source.onEvent({ kind: 'turn_ack_progress', agent_id: 'a1', turn_id: 't9', created_at: '2026-01-01T09:30:00Z', payload_json: '{}' });
      const kept = source.normalize({ id: 'a1' }).turn_started_at; void source.onEvent({ kind: 'turn_finished', agent_id: 'a1', turn_id: 't9', created_at: '2026-01-01T09:40:00Z', payload_json: '{}' }); return [started, kept, source.normalize({ id: 'a1' }).turn_started_at]; });
    assert.deepEqual(turnStart, ['2026-01-01T09:22:00Z', '2026-01-01T09:22:00Z', '']);
    // Highlight: literal and case-insensitive; a pattern's characters are text.
    await page.type('#agent-log-dialog .agent-log-query', 'error'); await rootedEvaluate(page, () => new Promise(resolve => setTimeout(resolve, 250)));
    assert.deepEqual([(await dialog()).marks, (await dialog()).count], [['Error', 'ERROR'], '2 matches']);
    await page.keyboard.press('Enter'); await settle(page);
    assert.deepEqual([(await dialog()).current, (await dialog()).count], ['Error', '1 of 2']);
    await page.keyboard.press('Enter'); await settle(page); assert.equal((await dialog()).current, 'ERROR');
    await page.keyboard.down('Shift'); await page.keyboard.press('Enter'); await page.keyboard.up('Shift'); await settle(page); assert.equal((await dialog()).current, 'Error', 'Shift+Enter goes back');
    await page.$eval('#agent-log-dialog .agent-log-query', node => { node.select(); });
    await page.type('#agent-log-dialog .agent-log-query', '<b>'); await rootedEvaluate(page, () => new Promise(resolve => setTimeout(resolve, 250)));
    assert.deepEqual([(await dialog()).marks, (await dialog()).count], [['<b>'], '1 match']);
    assert.match((await dialog()).html, /<mark class="agent-log-mark">&lt;b&gt;<\/mark>/, 'the match is a <mark> around text');
    await page.$eval('#agent-log-dialog .agent-log-query', node => { node.select(); });
    await page.type('#agent-log-dialog .agent-log-query', '.*'); await rootedEvaluate(page, () => new Promise(resolve => setTimeout(resolve, 250)));
    assert.deepEqual([(await dialog()).marks, (await dialog()).count], [[], 'No matches'], 'a pattern is not a pattern');
    // Lines: a new number reads again; out-of-range numbers are brought into 50..2000.
    await page.$eval('#agent-log-dialog .agent-log-lines input', node => { node.value = '5000'; node.dispatchEvent(new Event('input', { bubbles: true })); node.dispatchEvent(new Event('change', { bubbles: true })); });
    await answer(page, await waitRequest(page, 'GET', '/api/rooms/r1/agents/a1/output?lines=2000'), 200, { text: 'many\n', truncated: true }); await settle(page);
    assert.equal(await atEnd(), true, 'changing line count opens the new answer at its end with Follow off');
    assert.deepEqual([(await dialog()).lines, (await dialog()).text, (await dialog()).status], ['2000', 'many\n', 'Earlier output is not shown.']);
    // Follow: an event of this agent reads again, 4 s after the last read at the earliest; another agent's event does not.
    const reads = () => count(page, 'GET', '/api/rooms/r1/agents/a1/output?lines=2000');
    await page.$eval('#agent-log-dialog .agent-log-follow input', node => node.click());
    await page.evaluate(() => { window.__panel.logs.lastReadAt = 0; window.__panel.logs.timers.clearTimeout(window.__panel.logs.timer); window.__panel.logs.timer = 0; });
    const before = await reads();
    await page.evaluate(() => { void window.__panel.source.changed({ kind: 'supervisor_activity', agent_id: 'a2', room_id: 'r1', payload_json: '{}' }); });
    await page.evaluate(() => { void window.__panel.source.changed({ kind: 'supervisor_activity', agent_id: 'a1', room_id: 'r1', payload_json: '{}' }); });
    await page.waitForFunction(() => window.__requests.some(request => !request.answered && request.path === '/api/rooms/r1/agents/a1/output?lines=2000'));
    assert.equal(await reads(), before + 1, 'one read for the agent\'s event');
    const lines = Array.from({ length: 300 }, (_, index) => `line ${index}`).join('\n');
    await answer(page, await waitRequest(page, 'GET', '/api/rooms/r1/agents/a1/output?lines=2000'), 200, { text: lines, truncated: false }); await settle(page);
    assert.equal(await page.$eval('#agent-log-dialog .agent-log-text', node => node.scrollHeight - node.scrollTop - node.clientHeight <= 8), true, 'Follow sticks to the end');
    // Scrolling up pauses the stick: the next read leaves the view where it is.
    await page.$eval('#agent-log-dialog .agent-log-text', node => { node.scrollTop = 0; node.dispatchEvent(new Event('scroll')); }); await settle(page);
    assert.match((await dialog()).status, /Scrolled up/);
    // A 429 keeps the text and waits for Retry-After before the next read.
    await page.evaluate(() => { window.__panel.logs.lastReadAt = 0; });
    await page.evaluate(() => { void window.__panel.source.changed({ kind: 'turn_finished', agent_id: 'a1', room_id: 'r1', payload_json: '{}' }); });
    await answer(page, await waitRequest(page, 'GET', '/api/rooms/r1/agents/a1/output?lines=2000'), 429, { error: 'rate_limited', message: 'agent output was read too often' }, { 'Retry-After': '60' }); await settle(page);
    assert.equal(await page.$eval('#agent-log-dialog .agent-log-text', node => node.scrollTop), 0, 'the view stayed where the person left it');
    assert.match((await dialog()).status, /Logs were read too often; trying again in (59|60)s\./);
    assert.ok((await dialog()).text.startsWith('line 0'), 'the text stays on a 429');
    const blocked = await reads();
    await page.evaluate(() => { void window.__panel.source.changed({ kind: 'turn_finished', agent_id: 'a1', room_id: 'r1', payload_json: '{}' }); }); await rootedEvaluate(page, () => new Promise(resolve => setTimeout(resolve, 300)));
    assert.equal(await reads(), blocked, 'no read while the 429 waits');
    assert.ok(await page.evaluate(() => window.__panel.logs.blockedUntil - Date.now() > 55000), 'the wait is the Retry-After');
    // Escape closes the popup, stops Follow and gives the focus back to the button; the profile stays open.
    await page.focus('#agent-log-dialog .agent-log-query');
    await page.keyboard.press('Escape'); await settle(page);
    assert.deepEqual([(await dialog()).open, await page.evaluate(() => document.activeElement?.classList.contains('agent-logs')), await page.evaluate(() => window.__panel.logs.state.value), await page.evaluate(() => window.__panel.store.profileId.value)], [false, true, null, 'a1']);
    // Opened again while the 429's wait runs, it says so and reads once the wait is over.
    await page.$eval('[data-agent-id=a1] .agent-logs', node => node.click()); await settle(page);
    await page.waitForSelector('#agent-log-dialog .agent-log-text'); // the dialog's content is drawn on the store's signal after the click; under load the read ran before it
    assert.deepEqual([(await dialog()).open, (await streams()).value, await count(page, 'GET', '/api/rooms/r1/agents/a1/output?lines=200&stream=conversation')], [true, 'conversation', 1], 'a popup opened again is on the conversation, and reads nothing while it waits');
    assert.match((await dialog()).status, /trying again in \d+s/);
    await page.evaluate(() => { const logs = window.__panel.logs; logs.blockedUntil = Date.now() + 200; logs.timers.clearTimeout(logs.timer); logs.timer = 0; void logs.read(); });
    // A refusal is shown in the popup in the server's words, or as the owner-or-admin rule for a 403.
    await answer(page, await waitRequest(page, 'GET', '/api/rooms/r1/agents/a1/output?lines=200&stream=conversation'), 403, { error: 'forbidden', message: 'forbidden' }); await settle(page);
    assert.deepEqual([(await dialog()).open, (await dialog()).text, (await dialog()).status], [true, '', "Only the project owner or an admin can read an agent's logs."]);
    // Moving to another room closes the popup.
    await page.evaluate(room => { window.__panel.setRoomFacts(room); }, room('r2')); await settle(page);
    assert.equal((await dialog()).open, false);
    await page.close();
  }

  // Reopening the same agent's log opens at its end again: closing the popup clears the first-open scroll state, so a second open with
  // Follow off scrolls to the end too, not only the first one.
  {
    const page = await mount({ owner: false, role: 'owner' });
    await show(page, 'r1', [agent('a1', 'ada', { observed: 'in_turn' })]);
    await page.$eval('[data-agent-id=a1] .agent-expand', node => node.click());
    await page.$eval('[data-agent-id=a1] .agent-logs', node => { node.focus(); node.click(); });
    const lines = Array.from({ length: 300 }, (_, index) => `line ${index}`).join('\n');
    await answer(page, await waitRequest(page, 'GET', '/api/rooms/r1/agents/a1/output?lines=200&stream=conversation'), 200, { text: lines, truncated: false }); await settle(page);
    await page.waitForSelector('#agent-log-dialog .agent-log-text'); // the dialog's content is drawn on the store's signal after the answer; under load the measure ran before it
    const reopenEnd = () => page.$eval('#agent-log-dialog .agent-log-text', node => node.scrollTop > 0 && node.scrollHeight - node.scrollTop - node.clientHeight <= 8);
    assert.equal(await reopenEnd(), true, 'the first open is at its end');
    await page.keyboard.press('Escape'); await settle(page);
    assert.equal(await page.$eval('#agent-log-dialog', node => node.open), false, 'Escape closed the popup');
    await page.$eval('[data-agent-id=a1] .agent-logs', node => node.click());
    await answer(page, await waitRequest(page, 'GET', '/api/rooms/r1/agents/a1/output?lines=200&stream=conversation'), 200, { text: 'second\n' + lines, truncated: false }); await settle(page);
    await page.waitForSelector('#agent-log-dialog .agent-log-text'); // the dialog's content is drawn on the store's signal after the answer; under load the measure ran before it
    assert.equal(await reopenEnd(), true, 'the reopen is at its end too');
    await page.close();
  }

  // Shared reads belong to the person they were read for: account A starts a conversation read, B signs in on the same page before it ends, and
  // B neither joins A's read nor takes its answer (not as a fresh follow answer, not over the channel the tabs share); B's own read goes out.
  {
    const page = await mount({ owner: true });
    await show(page, 'r1', [agent('a1', 'ada')]);
    await page.evaluate(() => {
      window.__heard = []; window.__tab = new BroadcastChannel('aimebu-agent-output'); window.__tab.onmessage = event => window.__heard.push(event.data);
      window.__a = window.__panel.source.readOutput('r1', 'a1', 200, { stream: 'conversation' });
    });
    const forA = await waitRequest(page, 'GET', '/api/rooms/r1/agents/a1/output?lines=200&stream=conversation');
    await rootedEvaluate(page, async () => { (await import('/js/api.js')).setSession({ csrf_token: 'token-b', id: 'usr_b', owner: true, admin: true }); });
    await page.evaluate(() => { window.__b = window.__panel.source.readOutput('r1', 'a1', 200, { stream: 'conversation' }).then(view => view.text); });
    await page.waitForFunction(() => window.__requests.filter(request => request.path === '/api/rooms/r1/agents/a1/output?lines=200&stream=conversation').length === 2);
    const forB = await page.evaluate(() => window.__requests.findLastIndex(request => request.path === '/api/rooms/r1/agents/a1/output?lines=200&stream=conversation'));
    assert.notEqual(forB, forA, "B's read is its own request, not A's pending one");
    await answer(page, forA, 200, { text: 'private to A\n', truncated: false }); await settle(page);
    assert.equal(await page.evaluate(() => window.__a.then(view => view.text)), 'private to A\n', "A's read still answers A");
    // A follow read of B right after A's answer does not take it as fresh.
    await page.evaluate(() => { window.__follow = window.__panel.source.readOutput('r1', 'a1', 200, { stream: 'conversation', fresh: 60000 }).then(view => view.text); });
    await answer(page, forB, 200, { text: 'for B\n', truncated: false }); await settle(page);
    assert.deepEqual(await page.evaluate(async () => [await window.__b, await window.__follow]), ['for B\n', 'for B\n'], 'B only ever sees its own answer');
    const heard = await page.evaluate(() => window.__heard.map(message => [message.type, message.user, message.view?.text || '']));
    assert.equal(heard.some(([, user, text]) => user === 'usr_b' && text.includes('private to A')), false, `A's answer is never told as B's: ${JSON.stringify(heard)}`);
    assert.ok(heard.some(([type, user, text]) => type === 'result' && user === 'usr_me' && text === 'private to A\n'), 'it is told under A, the person it was read for');
    // A message another tab sends for A is not taken by B.
    await page.evaluate(() => { window.__tab.postMessage({ type: 'result', agentID: 'a2', lines: 200, view: { text: 'A elsewhere\n' }, user: 'usr_me' }); });
    await settle(page);
    assert.equal(await page.evaluate(() => window.__panel.source.outputShare.recent.has('a2')), false, "another person's broadcast is ignored");
    // Sign-out drops what B had.
    assert.equal(await page.evaluate(() => window.__panel.source.outputShare.recent.size > 0), true);
    await page.evaluate(() => window.__panel.reset());
    assert.deepEqual(await page.evaluate(() => { const share = window.__panel.source.outputShare; return [share.recent.size, share.inflight.size, share.remote.size]; }), [0, 0, 0], 'a reset drops every shared read');
    await page.evaluate(() => window.__tab.close());
    await page.close();
  }

  // Phone: the popup is the whole screen and its controls wrap.
  {
    const page = await mount({ owner: true });
    await page.setViewport({ width: 390, height: 780 });
    await show(page, 'r1', [agent('a1', 'ada')]);
    await page.$eval('[data-agent-id=a1] .agent-expand', node => node.click());
    await page.$eval('[data-agent-id=a1] .agent-logs', node => node.click());
    await answer(page, await waitRequest(page, 'GET', '/api/rooms/r1/agents/a1/output?lines=200&stream=conversation'), 200, { text: '2026-11-23T10:00:00Z assistant x\n', truncated: false }); await settle(page);
    await page.waitForSelector('#agent-log-dialog .agent-log-head'); // the dialog's head is drawn after the answer settles; under load the measure ran before it
    const box = await page.$eval('#agent-log-dialog', node => { const rect = node.getBoundingClientRect(), head = node.querySelector('.agent-log-head'); const tops = new Set([...head.querySelectorAll('input, button')].map(item => Math.round(item.getBoundingClientRect().top)));
      return { left: Math.round(rect.left), top: Math.round(rect.top), width: Math.round(rect.width), height: Math.round(rect.height), rows: tops.size, sideways: node.scrollWidth > node.clientWidth + 1 }; });
    assert.deepEqual([box.left, box.top, box.width, box.height, box.sideways], [0, 0, 390, 780, false], `full screen: ${JSON.stringify(box)}`);
    assert.ok(box.rows >= 2, `the controls wrap: ${box.rows} rows`);
    await page.close();
  }

  // A control call that is still out when the panel moves to another room or is reset changes nothing there: no read of the new room, no error
  // in its panel, the cards it shows stay as they are.
  for (const [how, status] of [['room', 200], ['reset', 200], ['room', 409], ['reset', 409]]) {
    const page = await mount();
    await show(page, 'r1', [agent('a1', 'ada')]);
    await page.$eval('[data-agent-id=a1] .agent-act-pause', node => node.click());
    const held = await waitRequest(page, 'POST', '/api/agents/a1/control');
    if (how === 'room') await page.evaluate(room => window.__panel.setRoomFacts(room), room('r2')); else await page.evaluate(() => window.__panel.reset());
    const reads = () => page.evaluate(() => window.__requests.filter(request => request.method === 'GET').map(request => request.path));
    const before = await reads();
    await answer(page, held, status, status === 200 ? agent('a1', 'ada', { desired: 'not_accepting', desired_rev: 2 }) : { message: 'The agent changed', error: 'stale' });
    await settle(page);
    const after = await page.evaluate(() => ({ error: document.querySelector('#agents-error').textContent, cards: document.querySelectorAll('[data-agent-id]').length }));
    assert.deepEqual(after, { error: '', cards: 0 }, `${how} ${status}: a call of the room that was left shows nothing`);
    const added = (await reads()).slice(before.length);
    assert.equal(added.some(path => path.startsWith('/api/rooms/r1/')), false, `${how} ${status}: the room that was left is not read again`);
    // The source tells the panel to refresh when a control call ends, so the room the panel has moved to may be read once; nothing else is.
    assert.equal(added.every(path => path === '/api/rooms/r2/agents') && added.length <= 1, true, `${how} ${status}: at most one read of the room on show, got ${added}`);
    await page.close();
  }

  // Two reads for the same room can finish in either order: the older one answered last must not replace what the newer one drew, neither the
  // cards nor the people.
  {
    const page = await mount();
    await show(page, 'r1', [agent('a1', 'ada')], { humans: [{ id: 'usr_me', login: 'me', role: 'owner' }] });
    const last = (path) => page.evaluate(path => window.__requests.findLastIndex(request => request.path === path && !request.answered), path);
    // The agent list: the first read is held, the second is answered with newer data, then the first is released with the older.
    await page.evaluate(() => { window.__first = window.__panel.refresh(); });
    const first = await waitRequest(page, 'GET', '/api/rooms/r1/agents');
    await page.evaluate(() => { window.__second = window.__panel.refresh(); });
    await page.waitForFunction(() => window.__requests.filter(request => request.path === '/api/rooms/r1/agents' && !request.answered).length === 2);
    const second = await last('/api/rooms/r1/agents');
    assert.notEqual(first, second);
    await answer(page, second, 200, [agent('a1', 'ada', { desired: 'not_accepting', desired_rev: 2 })]);
    await answer(page, first, 200, [agent('a1', 'ada'), agent('a2', 'old')]);
    await page.evaluate(() => Promise.all([window.__first, window.__second])); await settle(page);
    assert.deepEqual(await cards(page), [['a1', 'ada', 'paused']], 'the older list does not replace the newer');
    assert.equal(await count(page, 'GET', '/api/rooms/r1/members'), 2, 'the older list starts no read of the people');
    for (const index of await page.evaluate(() => window.__requests.map((request, position) => (request.path === '/api/rooms/r1/members' && !request.answered ? position : -1)).filter(position => position >= 0))) await answer(page, index, 200, { humans: [{ id: 'usr_me', login: 'me', role: 'owner' }] });
    await settle(page);
    // The people: the first read of the people is held, the second is answered with newer data, then the first is released.
    await page.evaluate(() => { window.__one = window.__panel.refresh(); });
    await answer(page, await waitRequest(page, 'GET', '/api/rooms/r1/agents'), 200, [agent('a1', 'ada')]);
    const olderPeople = await waitRequest(page, 'GET', '/api/rooms/r1/members');
    await page.evaluate(() => { window.__two = window.__panel.refresh(); });
    await page.waitForFunction(() => window.__requests.filter(request => request.path === '/api/rooms/r1/agents' && !request.answered).length === 1);
    await answer(page, await last('/api/rooms/r1/agents'), 200, [agent('a1', 'ada')]);
    await page.waitForFunction(() => window.__requests.filter(request => request.path === '/api/rooms/r1/members' && !request.answered).length === 2);
    const newerPeople = await last('/api/rooms/r1/members');
    assert.notEqual(olderPeople, newerPeople);
    await answer(page, newerPeople, 200, { humans: [{ id: 'usr_bob', login: 'bob', role: 'viewer' }] });
    await answer(page, olderPeople, 200, { humans: [{ id: 'usr_old', login: 'old', role: 'viewer' }] });
    await page.evaluate(() => Promise.all([window.__one, window.__two])); await settle(page);
    assert.deepEqual((await humans(page)).map(human => human[0]), ['usr_bob'], 'the older answer for the people does not replace the newer');
    await page.close();
  }

  // The profile belongs to one opening: an answer for an earlier opening of the same agent, or for an earlier reload, does not fill the one that
  // replaced it.
  {
    const page = await mount({ auto: { 'GET /api/rooms/r1/agents/a1/profile': undefined } });
    await show(page, 'r1', [agent('a1', 'ada')]);
    const cwd = () => page.$$eval('[data-agent-id=a1] .profile-fact', rows => rows.filter(row => row.querySelector('.profile-fact-label').textContent === 'CWD').map(row => row.querySelector('.profile-fact-value').textContent));
    const pending = () => page.evaluate(() => window.__requests.map((request, position) => (request.path === '/api/rooms/r1/agents/a1/profile' && !request.answered ? position : -1)).filter(position => position >= 0));
    await page.$eval('[data-agent-id=a1] .agent-expand', node => node.click());
    const old = await waitRequest(page, 'GET', '/api/rooms/r1/agents/a1/profile');
    await page.$eval('#agent-profile-close', node => node.click());
    await page.$eval('[data-agent-id=a1] .agent-expand', node => node.click());
    await page.waitForFunction(() => window.__requests.filter(request => request.path === '/api/rooms/r1/agents/a1/profile' && !request.answered).length === 2);
    const fresh = (await pending()).find(index => index !== old);
    await answer(page, fresh, 200, { cwd: '/new' });
    await answer(page, old, 200, { cwd: '/old' }); await settle(page);
    assert.deepEqual(await cwd(), ['/new'], 'the answer of the earlier opening does not fill the reopened profile');
    // Two reloads of an open profile that are out together: the newer answers first, and the older one then changes nothing.
    await page.evaluate(() => { window.__panel.store.profileLoadedAt = 0; });
    await page.evaluate(() => { window.__one = window.__panel.refresh(); });
    await answer(page, await waitRequest(page, 'GET', '/api/rooms/r1/agents'), 200, [agent('a1', 'ada')]);
    await answer(page, await waitRequest(page, 'GET', '/api/rooms/r1/members'), 200, people);
    const olderReload = await waitRequest(page, 'GET', '/api/rooms/r1/agents/a1/profile');
    await page.evaluate(() => { window.__panel.store.profileLoadedAt = 0; window.__two = window.__panel.refresh(); });
    await answer(page, await waitRequest(page, 'GET', '/api/rooms/r1/agents'), 200, [agent('a1', 'ada')]);
    await answer(page, await waitRequest(page, 'GET', '/api/rooms/r1/members'), 200, people);
    await page.waitForFunction(() => window.__requests.filter(request => request.path === '/api/rooms/r1/agents/a1/profile' && !request.answered).length === 2);
    const newerReload = (await pending()).find(index => index !== olderReload);
    await answer(page, newerReload, 200, { cwd: '/newer' });
    await answer(page, olderReload, 200, { cwd: '/older' }); await settle(page);
    assert.deepEqual(await cwd(), ['/newer'], 'an older reload does not replace the newer');
    await page.close();
  }

  // A panel that is destroyed while a read or a call is out takes the answer and does nothing with it: no card, no person, no profile or output,
  // no read that would follow, no error in the panel, and nothing is drawn into the emptied lists.
  {
    const reads = page => page.evaluate(() => window.__requests.filter(request => request.method === 'GET').length);
    const empty = page => page.evaluate(() => [document.querySelectorAll('#agents-list *').length, document.querySelectorAll('#agents-humans *').length, document.querySelector('#agents-error').textContent]);
    // The agent read.
    let page = await mount();
    await page.evaluate(room => { window.__shown = window.__panel.setRoom(room); }, room('r1'));
    const list = await waitRequest(page, 'GET', '/api/rooms/r1/agents');
    await calls(page);
    await page.evaluate(() => window.__panel.destroy());
    await answer(page, list, 200, [agent('a1', 'ada')]); await page.evaluate(() => window.__shown); await settle(page);
    assert.deepEqual([await empty(page), await count(page, 'GET', '/api/rooms/r1/members'), await calls(page)], [[0, 0, ''], 0, []], 'a destroyed panel draws no card, tells nobody and reads no members');
    await page.close();
    // The members read.
    page = await mount();
    await page.evaluate(room => { window.__shown = window.__panel.setRoom(room); }, room('r1'));
    await answer(page, await waitRequest(page, 'GET', '/api/rooms/r1/agents'), 200, [agent('a1', 'ada')]);
    const members = await waitRequest(page, 'GET', '/api/rooms/r1/members');
    await page.evaluate(() => window.__panel.destroy());
    await answer(page, members, 200, people); await settle(page);
    assert.deepEqual([await empty(page), await page.evaluate(() => window.__panel.store.humans.value.length)], [[0, 0, ''], 0], 'a destroyed panel keeps and draws no person');
    await page.close();
    // The profile and the Output reads.
    page = await mount({ owner: true, auto: { 'GET /api/rooms/r1/agents/a1/profile': undefined, 'GET /api/rooms/r1/agents/a1/output?lines=200': undefined } });
    await show(page, 'r1', [agent('a1', 'ada')]);
    await page.$eval('[data-agent-id=a1] .agent-expand', node => node.click());
    const profile = await waitRequest(page, 'GET', '/api/rooms/r1/agents/a1/profile');
    await page.$eval('[data-agent-id=a1] .profile-output summary', node => node.click());
    const output = await waitRequest(page, 'GET', '/api/rooms/r1/agents/a1/output?lines=200');
    const before = await reads(page);
    await page.evaluate(() => window.__panel.destroy());
    await answer(page, profile, 200, { cwd: '/late' }); await answer(page, output, 200, { text: 'late', truncated: false }); await settle(page);
    assert.deepEqual([await empty(page), await reads(page), await page.evaluate(() => [window.__panel.store.profileData.value, window.__panel.store.output.value?.text])], [[0, 0, ''], before, [null, '']], 'a destroyed panel keeps neither the profile nor the output and reads nothing more');
    await page.close();
    // A control call.
    page = await mount();
    await show(page, 'r1', [agent('a1', 'ada')]);
    await page.$eval('[data-agent-id=a1] .agent-act-pause', node => node.click());
    const control = await waitRequest(page, 'POST', '/api/agents/a1/control');
    const total = await page.evaluate(() => window.__requests.length);
    await page.evaluate(() => window.__panel.destroy());
    await answer(page, control, 409, { message: 'The agent changed', error: 'stale' }); await settle(page);
    assert.deepEqual([await empty(page), await page.evaluate(() => window.__requests.length)], [[0, 0, ''], total], 'a destroyed panel shows no refusal and reads nothing');
    await page.close();
    // A storm of agent events does not become a storm of reads: events of other rooms' agents read nothing, and a burst about this room is one read at once and
    // one more after it, however many events there are (each used to start its own agents and members reads).
    page = await mount();
    await show(page, 'r1', [agent('a1', 'ada')]);
    await page.evaluate((list, members) => { window.__auto['GET /api/rooms/r1/agents'] = list; window.__auto['GET /api/rooms/r1/members'] = members; }, [agent('a1', 'ada')], people); // (later reads are answered at once)
    const roomReads = () => page.evaluate(() => window.__requests.filter(request => request.method === 'GET' && /\/api\/rooms\/r1\/(agents|members)$/.test(request.path)).length);
    const readsBefore = await roomReads();
    await page.evaluate(async () => { const source = window.__panel.source; for (let i = 0; i < 40; i++) await source.onEvent({ agent_id: 'other', room_id: 'r2', kind: 'turn_recorded', payload_json: '{}', created_at: '2026-01-01T10:05:00Z' }); });
    await settle(page);
    assert.equal(await roomReads(), readsBefore, 'events about another room\'s agents read nothing');
    await rootedEvaluate(page, async () => { const source = window.__panel.source; const events = []; for (let i = 0; i < 60; i++) events.push(source.onEvent({ agent_id: 'a1', room_id: 'r1', kind: 'turn_recorded', payload_json: '{}', created_at: '2026-01-01T10:05:00Z' })); await Promise.all(events); await new Promise(resolve => setTimeout(resolve, 900)); });
    const burst = (await roomReads()) - readsBefore;
    assert.ok(burst >= 2 && burst <= 4, `60 events about this room read the agents once, and once more after: ${burst} reads`);
    await page.close();
    // The hover buttons follow the agent's state: an active one has Pause and Stop; one being stopped (stop asked, or the harness interrupting) has only a Stop that is
    // already in effect (it cannot be started yet); a stopped one has Start (reactivate) instead of both; a paused one has Resume (the same action) in place of its disabled Pause, and Stop. One word per action: Start for a stopped agent, Resume for a paused one, never "Reactivate".
    page = await mount();
    await show(page, 'r1', [agent('act', 'active'), agent('stopping', 'stopping', { desired: 'stopped', observed: 'in_turn' }), agent('interrupting', 'interrupting', { desired: 'active', observed: 'interrupting' }),
      agent('stopped', 'stopped', { desired: 'stopped', observed: 'stopped' }), agent('paused', 'paused', { desired: 'not_accepting' }),
      agent('quota', 'quota', { desired: 'active', health_flags: [{ code: 'out_of_quota' }] })]);
    const quick = await page.evaluate(() => Object.fromEntries([...document.querySelectorAll('#agents-list .agent-card')].map(card => [card.dataset.agentId, [...card.querySelectorAll('.agent-quick button')].map(button => [button.getAttribute('aria-label'), button.disabled, button.querySelector('svg') ? 'svg' : 'no icon']).filter(([label]) => !/privately|Open agent profile/.test(label))])));
    assert.deepEqual(quick, {
      act: [['Pause', false, 'svg'], ['Stop', false, 'svg']],
      stopping: [['Stop', true, 'svg']],
      interrupting: [['Stop', false, 'svg']],
      stopped: [['Start', false, 'svg'], ['Start fresh', false, 'no icon']],
      paused: [['Resume', false, 'svg'], ['Stop', false, 'svg']],
      quota: [['Pause', false, 'svg'], ['Start', false, 'svg'], ['Stop', false, 'svg']],
    }, 'the hover buttons follow the state');
    assert.deepEqual(await page.evaluate(() => Object.fromEntries(['stopped', 'paused'].map(id => [id, document.querySelector(`[data-agent-id=${id}] .agent-reactivate`)]).map(([id, button]) => [id, [button.getAttribute('aria-label'), button.title]]))), { stopped: ['Start', 'Start: run this agent again and accept new work'], paused: ['Resume', 'Resume: accept new work again'] }, 'the profile action is named for the state too');
    // What a person reads: visible text, tooltips and accessible names. (Class names and ids such as agent-reactivate are the action's own name in the code.)
    assert.equal(await page.evaluate(() => [...document.querySelectorAll('#agents-list, #agents-list *')].some(node => /Reactivate/i.test([node.childNodes.length === 1 && node.firstChild.nodeType === 3 ? node.textContent : '', node.getAttribute('title'), node.getAttribute('aria-label')].join(' ')))), false, 'no Reactivate in what the cards show');
    assert.equal(await page.$eval('[data-agent-id=stopped] .agent-start-fresh', button => button.getAttribute('aria-label')), 'Start fresh');
    assert.equal(await page.$eval('[data-agent-id=stopped] .agent-start-fresh .icon-mask', icon => icon.classList.contains('icon-mask-refresh')), true, 'the quick Start fresh button uses refresh');
    assert.equal(await page.$eval('[data-agent-id=stopped] .agent-actions .agent-start-fresh .icon-mask', icon => icon.classList.contains('icon-mask-refresh')), true, 'the profile Start fresh action uses refresh');
    await page.$eval('[data-agent-id=stopped] .agent-start', button => button.click());
    const startRequest = await waitRequest(page, 'POST', '/api/agents/stopped/control');
    assert.equal(await page.evaluate(index => window.__requests[index].body.desired, startRequest), 'active', 'Start asks for the agent to be active again');
    await page.close();
    page = await mount();
    await show(page, 'r1', [agent('stopped', 'stopped', { desired: 'stopped', observed: 'stopped' })]);
    await page.$eval('[data-agent-id=stopped] .agent-start-fresh', button => button.click());
    const freshRequest = await waitRequest(page, 'POST', '/api/agents/stopped/control');
    assert.equal(await page.evaluate(index => window.__requests[index].body.start_fresh, freshRequest), true, 'Start fresh requests a new native session');
    await page.close();
    page = await mount();
    await show(page, 'r1', [agent('stopped', 'stopped', { desired: 'stopped', observed: 'stopped' })]);
    assert.equal(await page.$eval('[data-agent-id=stopped] .agent-state-pill', pill => pill.textContent.trim()), 'stopped', 'a collapsed stopped card has no elapsed time');
    await page.$eval('[data-agent-id=stopped] .agent-expand', button => button.click());
    assert.equal(await page.$eval('[data-agent-id=stopped] .agent-state-pill', pill => pill.textContent.trim()), 'stopped', 'an expanded stopped card has no elapsed time');
    assert.equal(await page.$('[data-agent-id=stopped] .agent-state-age'), null, 'a stopped card does not render an age');
    const actionRows = () => page.$$eval('[data-agent-id=stopped] .agent-actions button', buttons => [...new Set(buttons.map(button => Math.round(button.getBoundingClientRect().top)))]);
    assert.equal((await actionRows()).length, 1, 'expanded actions fit one row in the desktop members panel');
    await page.setViewport({ width: 390, height: 800 });
    await page.evaluate(() => window.__panel.setMobileOpen(true));
    assert.equal((await actionRows()).length, 1, 'expanded actions fit one row in the phone members panel');
    await page.setViewport({ width: 1280, height: 800 });
    await page.evaluate(() => document.documentElement.style.setProperty('--agents-w', '220px'));
    assert.deepEqual(await page.$eval('[data-agent-id=stopped] .agent-actions', row => {
      const remove = row.querySelector('.agent-remove').getBoundingClientRect(), edge = row.getBoundingClientRect();
      return { wrapped: remove.top > row.querySelector('button').getBoundingClientRect().top, rightAligned: Math.abs(remove.right - edge.right) < 2 };
    }), { wrapped: false, rightAligned: false }, 'when space is tight the actions stay on one scrollable row');
    await page.close();
    // An event that reaches a destroyed panel through the source starts no read.
    page = await mount();
    await show(page, 'r1', [agent('a1', 'ada')]);
    const base = await page.evaluate(() => window.__requests.length);
    await page.evaluate(() => { const panel = window.__panel; panel.destroy(); panel.source.changed(); });
    await settle(page);
    assert.equal(await page.evaluate(() => window.__requests.length), base, 'a destroyed panel does not read again');
    await page.close();
  }

  // The members column keeps its header row (the collapse button, the title, Spawn) where it is: only the people and the cards under it scroll.
  {
    const page = await mount();
    await page.setViewport({ width: 1280, height: 600 });
    await show(page, 'r1', Array.from({ length: 24 }, (_, i) => agent(`a${i}`, `agent${i}`)));
    const geometry = () => page.evaluate(() => {
      const panel = document.querySelector('#agents-panel'), scroller = document.querySelector('.agents-scroll'), top = selector => Math.round(document.querySelector(selector).getBoundingClientRect().top);
      return { header: top('#agents-panel > header'), spawn: top('#spawn-open'), scroller: top('.agents-scroll'), scrolls: scroller.scrollHeight > scroller.clientHeight + 1, panelScrolls: panel.scrollHeight > panel.clientHeight + 1, scrollTop: scroller.scrollTop, overflow: getComputedStyle(panel).overflowY };
    });
    const before = await geometry();
    assert.deepEqual([before.scrolls, before.panelScrolls, before.overflow], [true, false, 'hidden'], 'the cards are taller than the column and are what scrolls');
    await page.$eval('.agents-scroll', node => { node.scrollTop = 500; }); await settle(page);
    const after = await geometry();
    assert.ok(after.scrollTop > 200, `the list scrolled: ${after.scrollTop}`);
    assert.deepEqual([after.header, after.spawn, after.scroller, after.panelScrolls], [before.header, before.spawn, before.scroller, false], 'the header row stayed where it was while the list scrolled');
    assert.equal(await page.$eval('#agents-panel header h2', node => node.textContent), 'Members', 'the column is titled Members');
    await page.close();
  }

  // Clear context asks before it queues a fresh session; cancelling sends no request.
  {
    const page = await mount();
    await show(page, 'r1', [agent('a1', 'ada', { desired_rev: 4 })]);
    const selector = '[data-agent-id=a1] .agent-clear-context';
    assert.equal(await page.$eval(selector, button => [button.getAttribute('aria-label'), button.querySelector('.icon-mask').classList.contains('icon-mask-clear-context')].join('|')), 'Clear context|true');
    await page.$eval(selector, button => button.click());
    await page.waitForFunction(() => document.querySelector('#app-dialog')?.open);
    assert.equal(await page.$eval('.app-dialog-message', node => node.textContent), 'The agent starts a fresh session; it keeps its role, rooms, handbook and memory, but loses the current conversation.');
    await page.$eval('.app-dialog-cancel', button => button.click()); await settle(page);
    assert.equal(await count(page, 'POST', '/api/agents/a1/clear-context'), 0);
    await page.$eval(selector, button => button.click());
    await page.waitForFunction(() => document.querySelector('#app-dialog')?.open);
    await page.$eval('.app-dialog-ok', button => button.click());
    const request = await waitRequest(page, 'POST', '/api/agents/a1/clear-context');
    assert.equal(await page.evaluate(index => window.__requests[index].body.rev, request), 4);
    await page.close();
    const viewer = await mount({ owner: false, role: 'viewer' });
    await show(viewer, 'r1', [agent('a1', 'ada')]);
    assert.equal(await viewer.$('[data-agent-id=a1] .agent-clear-context'), null, 'viewers have no clear-context action');
    await viewer.close();
  }

  // Remove: only a stopped agent can be removed (the button says why otherwise), it asks first, naming the agent, and a refused removal stays on the
  // panel; a removed agent leaves the list once the room is read again.
  {
    const page = await mount();
    await show(page, 'r1', [agent('a1', 'ada'), agent('a2', 'bert', { desired: 'stopped', observed: 'stopped' }), agent('a3', 'cleo', { desired: 'stopped', observed: 'stopped' })]);
    const remove = id => page.$eval(`[data-agent-id=${id}] .agent-remove`, node => ({ disabled: node.disabled, title: node.title, label: node.getAttribute('aria-label'), glyph: node.querySelector('.icon-mask').className }));
    assert.deepEqual(await remove('a1'), { disabled: true, title: 'Remove is unavailable: stop it first', label: 'Remove is unavailable: stop it first', glyph: 'icon-mask icon-mask-trash' });
    assert.equal((await remove('a2')).disabled, false, 'a stopped agent can be removed');
    const ask = async id => {
      await page.$eval(`[data-agent-id=${id}] .agent-remove`, node => node.click());
      await page.waitForFunction(() => document.querySelector('#app-dialog')?.open);
      return page.evaluate(() => ({ title: document.querySelector('#app-dialog-title').textContent, message: document.querySelector('.app-dialog-message').textContent, ok: document.querySelector('.app-dialog-ok').textContent }));
    };
    // Cancelling sends nothing.
    assert.deepEqual(await ask('a2'), { title: 'Remove agent', message: "Remove bert? Its messages stay; it can't be started again.", ok: 'Remove' });
    await page.$eval('.app-dialog-cancel', node => node.click()); await settle(page);
    assert.equal(await count(page, 'DELETE', '/api/agents/a2'), 0);
    // Confirming removes it, and the room is read again.
    await ask('a2');
    await page.$eval('.app-dialog-ok', node => node.click());
    await answer(page, await waitRequest(page, 'DELETE', '/api/agents/a2'), 200, { agent_id: 'a2', slug: 'bert', worktree: {} });
    const left = [agent('a1', 'ada'), agent('a3', 'cleo', { desired: 'stopped', observed: 'stopped' })].map(item => ({ ...item, room_id: 'r1' }));
    await answer(page, await waitRequest(page, 'GET', '/api/rooms/r1/agents'), 200, left); // the removal's event reads the agents
    await answer(page, await waitRequest(page, 'GET', '/api/rooms/r1/agents'), 200, left); // then the panel's own read, which reads the members too
    await answer(page, await waitRequest(page, 'GET', '/api/rooms/r1/members'), 200, people); await settle(page);
    assert.deepEqual((await cards(page)).map(row => row[0]), ['a1', 'a3']);
    // A refusal is said on the panel and the card stays.
    await ask('a3');
    await page.$eval('.app-dialog-ok', node => node.click());
    await answer(page, await waitRequest(page, 'DELETE', '/api/agents/a3'), 409, { error: 'agent_not_stopped', message: 'stop cleo first: only a stopped agent can be removed' }); await settle(page);
    assert.equal(await page.$eval('#agents-error', node => node.textContent), 'stop cleo first: only a stopped agent can be removed');
    assert.deepEqual((await cards(page)).map(row => row[0]), ['a1', 'a3']);
    await page.close();
  }

  // On a collapsed card the state pill of an idle agent says just "idle" (how long is detail for the open card); a working agent keeps its time, and an open card shows it too.
  {
    const page = await mount();
    await show(page, 'r1', [agent('t1', 'idle1', { last_activity_at: new Date(Date.now() - 31 * 60000).toISOString() }), agent('t2', 'busy1', { observed: 'in_turn', activity_at: new Date(Date.now() - 90000).toISOString() })]);
    const pill = id => page.$eval(`[data-agent-id=${id}] .agent-state-pill`, node => node.textContent.replace(/\s+/g, ' ').trim());
    assert.deepEqual([await pill('t1'), /^working \d/.test(await pill('t2'))], ['idle', true], 'a collapsed idle card says no time, a working one does');
    await page.$eval('[data-agent-id=t1] .agent-name', node => node.click()); await settle(page);
    assert.match(await pill('t1'), /^idle \d/, 'an open idle card shows how long');
    await page.$eval('[data-agent-id=t1] .agent-name', node => node.click()); await settle(page);
    assert.equal(await pill('t1'), 'idle', 'and a collapsed one again says just idle');
    await page.close();
  }

  // An agent's one status dot says online or offline and warm. Green is online and cold, green with a ring that pulses is online and warm (v1's presence dot),
  // red is offline, orange is a state not known (a paused or waiting agent, a warm state the supervisor did not tell). No icon and no second dot, in every theme.
  {
    const page = await mount();
    const soon = new Date(Date.now() + 4 * 60000 + 30000).toISOString();
    await show(page, 'r1', [agent('f1', 'warm1', { tool: 'claude', warm: { state: 'warm', sleeps_at: soon } }), agent('f2', 'cold1', { tool: 'claude', warm: { state: 'sleeping' } }),
      agent('f3', 'work1', { tool: 'claude', observed: 'in_turn' }), agent('f4', 'unk1', { tool: 'claude', warm: { state: 'unknown' } }), agent('f5', 'off1', { tool: 'claude', desired: 'stopped', observed: 'stopped' }),
      agent('f6', 'pause1', { tool: 'claude', desired: 'not_accepting' }), agent('f7', 'plain1', { tool: 'codex', warm: { state: 'na' } }), agent('f8', 'pending1', { tool: 'claude' })]);
    const read = id => page.$eval(`[data-agent-id=${id}]`, node => {
      const dot = node.querySelector('.agent-dot'), style = getComputedStyle(dot), words = node.querySelector('.dot-words'), sr = node.querySelector('.dot-sr');
      return { kind: dot.dataset.dot, background: style.backgroundColor, ring: style.boxShadow !== 'none', animation: style.animationName, size: [Math.round(dot.getBoundingClientRect().width), Math.round(dot.getBoundingClientRect().height)],
        tooltip: words.title, spoken: sr.textContent, hiddenVisually: sr.getBoundingClientRect().width <= 1,
        icons: [...node.querySelectorAll('.warm-badge, .warm-sr, .icon-mask-warm, .icon-mask-cold')].length, dots: node.querySelectorAll('.agent-online-dot').length };
    });
    const colours = () => page.evaluate(() => {
      const root = getComputedStyle(document.documentElement), probe = value => { const el = document.createElement('i'); el.style.color = value; document.body.append(el); const c = getComputedStyle(el).color; el.remove(); return c; };
      return { green: probe(root.getPropertyValue('--green-text')), orange: probe(root.getPropertyValue('--orange')), red: probe(root.getPropertyValue('--red')), muted: probe(root.getPropertyValue('--text-muted')) };
    });
    for (const theme of ['dark', 'light', 'high-contrast-dark', 'high-contrast-light']) {
      await page.evaluate(theme => { document.documentElement.dataset.theme = theme; }, theme);
      const want = await colours();
      const states = Object.fromEntries(await Promise.all(['f1', 'f2', 'f3', 'f4', 'f5', 'f6', 'f7', 'f8'].map(async id => [id, await read(id)])));
      assert.deepEqual(['f1', 'f2', 'f3', 'f4', 'f5', 'f6', 'f7', 'f8'].map(id => states[id].kind), ['warm', 'cold', 'working', 'unknown', 'stopped', 'unknown', 'na', 'cold'], `${theme}: what each card's dot says`);
      assert.deepEqual(['f1', 'f2', 'f3', 'f4', 'f5', 'f6', 'f7', 'f8'].map(id => states[id].background), [want.green, want.green, want.green, want.orange, want.muted, want.orange, want.muted, want.green], `${theme}: online, unknown, offline, stopped and warm n/a colours follow the theme (a stopped agent is grey, the beta.4 review Q7)`);
      assert.deepEqual(['f1', 'f2', 'f3', 'f4', 'f5', 'f6', 'f7', 'f8'].map(id => states[id].ring), [true, false, false, false, false, false, false, false], `${theme}: only a warm dot has the ring`);
      assert.equal(states.f1.animation, 'presence-pulse', `${theme}: and it pulses`);
      assert.deepEqual(['f2', 'f3', 'f4', 'f5'].map(id => states[id].animation), Array(4).fill('none'), `${theme}: nothing else moves`);
      assert.deepEqual(['f1', 'f2', 'f5'].map(id => states[id].size.join('x')), Array(3).fill('8x8'), `${theme}: every dot is the same size, so nothing shifts when a card turns warm`);
      assert.deepEqual([Object.values(states).map(item => item.icons), Object.values(states).map(item => item.dots)], [Array(8).fill(0), Array(8).fill(1)], `${theme}: no icon, one dot and no other warm words`);
    }
    await page.evaluate(() => { document.documentElement.removeAttribute('data-theme'); });
    const f1 = await read('f1');
    assert.match(f1.tooltip, /^Online \u00b7 warm, the next answer skips the start \(\u2248[45] min left\)$/, 'the warm dot says so in its tooltip');
    assert.deepEqual([f1.spoken === f1.tooltip, f1.hiddenVisually], [true, true], 'and in words for a screen reader, hidden visually');
    assert.equal((await read('f2')).tooltip, 'Online \u00b7 cold, the next answer starts the agent');
    assert.equal((await read('f7')).tooltip, "Online \u00b7 warm n/a: this harness doesn't keep its process warm");
    assert.equal(await page.$eval('[data-agent-id=f7] .agent-activity', node => node.textContent), '', 'secondary process detail does not compete with the primary status');
    assert.match((await read('f3')).tooltip, /^Online \u00b7 working/);
    assert.match((await read('f4')).tooltip, /^State unknown/, 'an unknown warm state says so');
    assert.match((await read('f5')).tooltip, /^Stopped/, 'a stopped agent says so, not Offline (the beta.4 review Q7)');
    assert.equal((await read('f6')).tooltip, 'Paused; no new work is accepted.', 'a paused agent is orange and says it is paused');
    // Reduced motion: the ring stays, nothing moves.
    await page.emulateMediaFeatures([{ name: 'prefers-reduced-motion', value: 'reduce' }]);
    let reduced = await read('f1');
    assert.deepEqual([reduced.ring, reduced.animation], [true, 'none'], 'under reduced motion the warm ring stays and does not pulse');
    await page.emulateMediaFeatures([{ name: 'prefers-reduced-motion', value: 'no-preference' }]);
    reduced = await read('f1');
    assert.deepEqual([reduced.ring, reduced.animation], [true, 'presence-pulse'], 'and pulses again when motion is allowed');
    // The minutes in the tooltip follow the clock, with no request of its own. The store's own one-second tick would
    // put the real time back between the write and the read: it is stopped for this check.
    const before = await count(page, 'GET', '/api/rooms/r1/agents');
    await page.evaluate(() => { clearInterval(window.__panel.store.tick); window.__panel.store.now.value = Date.now() + 3 * 60000; });
    await settle(page);
    assert.match((await read('f1')).tooltip, /\u2248[12] min left\)$/, 'three minutes later the tooltip counts fewer minutes');
    assert.equal(await count(page, 'GET', '/api/rooms/r1/agents'), before, 'no new request for it');
    await show(page, 'r1', [agent('c1', 'codexwarm', { tool: 'codex', warm: { state: 'warm', sleeps_at: soon } }),
      agent('c2', 'codexsleep', { tool: 'codex', warm: { state: 'sleeping', reason: 'Codex host config key "features" changes turn behavior' } })]);
    assert.match((await read('c2')).tooltip, /last warm attempt: Codex host config key "features" changes turn behavior/);
    assert.equal((await read('c1')).kind, 'warm', 'a Codex process gets the warm ring');
    assert.equal((await read('c2')).kind, 'cold', 'a sleeping Codex process gets the cold dot');
    assert.match((await read('c1')).tooltip, /^Online \u00b7 warm, the next answer skips the start/);
    assert.equal(await page.$eval('[data-agent-id=c2] .agent-activity', node => node.textContent), '');
    await page.close();
  }

  // A very long running command reads as "working" on the pill, with the command in the tooltip, and stays inside its card at the
  // panel's width: the row takes the badge's width back and any too-long text ellipsizes. This puppeteer runs with (hover: none), where
  // the badge may wrap onto its own line and never overflowed; the desktop row is the same row with nowrap, so the test forces nowrap to
  // see what a desktop window sees.
  {
    const page = await mount();
    await page.setViewport({ width: 900, height: 700 });
    const forceDesktopRow = () => page.evaluate(() => { document.querySelector('[data-agent-id=a1] .agent-id').style.flexWrap = 'nowrap'; });
    const longLabel = 'sync master + watch CI TestStorePruneKeepsTheOldestTurnsBehindTheCursorUntilTheRoomClosesAndThenSomeMore';
    const command = { id: 'j1', agent_id: 'a1', label: longLabel, cmd: `go test ./... # ${longLabel}`, started_at: at };
    await show(page, 'r1', [agent('a1', 'builder', { running_commands: [command] }), agent('a2', 'idleone')]);
    await forceDesktopRow();
    const state = await page.$eval('[data-agent-id=a1]', card => {
      const pill = card.querySelector('.agent-state-pill'), label = card.querySelector('.agent-state-label'), row = card.querySelector('.agent-id');
      const cardBox = card.getBoundingClientRect(), pillBox = pill.getBoundingClientRect();
      const pillStyle = getComputedStyle(pill), rowItem = getComputedStyle(card.querySelector('.agent-state'));
      return { text: label.textContent, title: card.querySelector('.agent-state').title, inside: pillBox.right <= cardBox.right + 0.5, ellipsized: label.scrollWidth > label.clientWidth + 1,
        shrink: rowItem.flexShrink, rowMin: rowItem.minWidth, pillMin: pillStyle.minWidth, pillClip: pillStyle.overflow, pillCap: pillStyle.maxWidth };
    });
    assert.equal(state.text, 'working', 'the pill says "working"; the command label is not on the card');
    assert.match(state.title, /^go test \.\/\.\.\. # /, 'the tooltip carries the full command');
    assert.ok(state.inside, `the badge ends inside the card: ${JSON.stringify(state)}`);
    assert.ok(state.ellipsized, `a too-long label ellipsizes instead of spilling: ${JSON.stringify(state)}`);
    assert.deepEqual([state.shrink, state.rowMin, state.pillMin, state.pillClip, state.pillCap], ['1', '0px', '0px', 'hidden', '100%'],
      'the state shrinks, the row and the pill take a shrunk width, and the pill clips');
    // A narrow window just over the phone breakpoint does not overflow either.
    await page.setViewport({ width: 704, height: 700 });
    await settle(page);
    await forceDesktopRow();
    const narrow = await page.$eval('[data-agent-id=a1] .agent-state-pill', (pill, cardId) => {
      const card = document.querySelector(`[data-agent-id=${cardId}]`);
      return pill.getBoundingClientRect().right <= card.getBoundingClientRect().right + 0.5;
    }, 'a1');
    assert.ok(narrow, 'the badge stays inside the card on a narrow window too');
    await page.close();
  }

  // A "Worker output" link (agent-output-link.js) opens the log dialog for the room and agent it names, wherever the link is drawn, and
  // never moves the window. The panel's own room does not win — a stop notice in the lead's room names the worker's — and a person who may
  // not read the output still gets the dialog and sees the read's refusal in it.
  {
    const page = await mount();
    await show(page, 'r1', [agent('a1', 'ada')]);
    await page.evaluate(() => { window.__locationBefore = location.href; });
    // The test draws a stand-in anchor; in the app a system row, a Markdown body or an Inbox item carries the link.
    await page.evaluate(() => {
      const link = document.createElement('a'); link.href = '/api/rooms/r9/agents/a9/output'; link.textContent = 'Worker output'; document.body.append(link);
      link.click(); link.remove();
    });
    const cross = await waitRequest(page, 'GET', '/api/rooms/r9/agents/a9/output?lines=200&stream=conversation');
    assert.deepEqual(await page.evaluate(() => [location.href === window.__locationBefore, document.querySelector('#agent-log-dialog').open, window.__panel.logRoom]), [true, true, 'r9'], 'a link to another room\'s agent opens the dialog on that room without navigating');
    await answer(page, cross, 200, { text: '2026-11-23T10:00:00Z assistant from room r9\n' }); await settle(page);
    await page.waitForFunction(() => document.querySelector('#agent-log-title')?.textContent, {}, undefined);
    assert.deepEqual(await page.evaluate(() => [document.querySelector('#agent-log-title').textContent, document.querySelector('#agent-log-dialog .agent-log-text').textContent.includes('from room r9')]),
      ['Logs · a9', true], 'the dialog names the agent the link pointed at and shows its log');
    await page.$eval('#agent-log-dialog .agent-log-close', node => node.click()); await settle(page);
    assert.equal(await page.evaluate(() => window.__panel.logRoom), null, 'closing the dialog drops the linked room again');
    // The panel's own agent, through a link that names the room it shows.
    await page.evaluate(() => {
      const link = document.createElement('a'); link.href = '/api/rooms/r1/agents/a1/output'; link.textContent = 'Worker output'; document.body.append(link);
      link.click(); link.remove();
    });
    const own = await waitRequest(page, 'GET', '/api/rooms/r1/agents/a1/output?lines=200&stream=conversation');
    await answer(page, own, 200, { text: 'own log\n' }); await settle(page);
    assert.deepEqual(await page.evaluate(() => [document.querySelector('#agent-log-dialog').open, document.querySelector('#agent-log-title').textContent]), [true, 'Logs · ada'], 'a link to an agent of the shown room opens the dialog as the logs button does');
    await page.close();
    // A person who may not read the output still gets the dialog, and sees the read's refusal in it.
    const viewer = await mount({ owner: false, role: 'viewer' });
    await show(viewer, 'r1', [agent('a1', 'ada')]);
    await viewer.evaluate(() => {
      const link = document.createElement('a'); link.href = '/api/rooms/r1/agents/a1/output'; link.textContent = 'Worker output'; document.body.append(link);
      link.click(); link.remove();
    });
    const refused = await waitRequest(viewer, 'GET', '/api/rooms/r1/agents/a1/output?lines=200&stream=conversation');
    await answer(viewer, refused, 403, { error: 'forbidden', message: 'only an owner or admin may read output' }); await settle(viewer);
    await viewer.waitForFunction(() => document.querySelector('#agent-log-title')?.textContent, {}, undefined);
    assert.deepEqual(await viewer.evaluate(() => [document.querySelector('#agent-log-dialog').open, document.querySelector('#agent-log-dialog .agent-log-status').textContent]),
      [true, 'Only the project owner or an admin can read an agent\'s logs.'], 'a viewer sees the dialog\'s refusal, not a navigation');
    await viewer.close();
  }

  // Recovery ownership on the card: people get the exact Inbox action, a block held by a live turn or provider limit says recovery is in
  // progress with no action, and manager-owned and orphaned blocks say who is responsible or that there is no open item.
  {
    const page = await mount();
    await show(page, 'r1', [
      agent('p1', 'pia', { recovery_block: true, recovery_state: 'people', recovery_inbox_id: 'inb_p1' }),
      agent('m1', 'milo', { recovery_block: true, recovery_state: 'manager', recovery_manager_id: 'agt_lead', recovery_manager_slug: 'lead' }),
      agent('o1', 'ora', { recovery_block: true, recovery_state: 'orphaned' }),
      agent('h1', 'hugo', { recovery_block: true })
    ]);
    assert.deepEqual(await cards(page), [['p1', 'pia', 'needs decision'], ['m1', 'milo', 'recovery with @lead'], ['o1', 'ora', 'recovery blocked'], ['h1', 'hugo', 'recovery in progress']]);
    assert.deepEqual(await page.evaluate(() => {
      const card = id => document.querySelector(`[data-agent-id=${id}]`);
      const hold = card('h1').querySelector('.agent-recovery');
      return {
        people: [card('p1').querySelector('button.agent-recovery')?.textContent.trim(), card('p1').querySelector('.agent-recovery')?.tagName],
        manager: [card('m1').querySelector('.agent-recovery')?.textContent.trim(), card('m1').querySelector('.agent-recovery')?.tagName, card('m1').querySelector('button.agent-recovery')],
        orphan: [card('o1').querySelector('.agent-recovery')?.textContent.trim(), card('o1').querySelector('.agent-recovery')?.tagName, card('o1').querySelector('button.agent-recovery')],
        orphanTitle: card('o1').querySelector('.agent-recovery')?.title,
        hold: [hold?.textContent.trim(), hold?.tagName, hold?.className, card('h1').querySelector('button.agent-recovery'), card('h1').querySelector('.agent-activity')?.textContent],
        titles: [card('m1').querySelector('.agent-state').title, card('o1').querySelector('.agent-state').title, card('h1').querySelector('.agent-state').title],
        switchTitles: [card('m1').querySelector('.agent-switch').title, card('o1').querySelector('.agent-switch').title, card('h1').querySelector('.agent-switch').title]
      };
    }), {
      people: ['Review in Inbox', 'BUTTON'],
      manager: ['Recovery with @lead', 'P', null],
      orphan: ['Recovery blocked: no open item', 'P', null],
      orphanTitle: 'This agent is blocked for recovery, but no open recovery item exists. The block stays visible until it is cleared or repaired; use Clear block in Health.',
      hold: ['Recovery in progress', 'P', 'agent-recovery', null, 'Recovery in progress: a pending or running turn, an unresolved lost turn or a provider-limit hold is still holding it, so nothing new starts until it finishes.'],
      titles: ['Waiting for @lead: its last turn did not finish cleanly, so nothing new starts until the manager decides.', 'Recovery blocked: its last turn did not finish cleanly, but no open recovery item exists. It stays blocked until it is cleared or repaired; use Clear block in Health.', 'Recovery in progress: a pending or running turn, an unresolved lost turn or a provider-limit hold is still holding it, so nothing new starts until it finishes.'],
      switchTitles: ['Switch is unavailable: wait for @lead to decide the recovery', 'Switch is unavailable: clear or repair the recovery block with no open item first', 'Switch is unavailable: wait for the recovery in progress to finish']
    });
    await page.close();
  }

  // Pin C: roster state distinguishes loading, ready and unavailable; destination changes clear immediately, a 404 or failed read is not departure,
  // retry returns to loading, and reset returns source, maps, availability and output sharing to their defaults without stale completions reviving them.
  {
    const page = await mount();
    await show(page, 'r1', [agent('a1', 'ada')]);
    assert.deepEqual(await page.evaluate(() => {
      const store = window.__panel.store;
      return { state: store.state.peek(), ids: [...store.agents.peek().keys()], available: store.available.peek(), humans: store.humans.peek().length, last: window.__rosters.at(-1) };
    }), { state: 'ready', ids: ['a1'], available: true, humans: 2, last: { roomID: 'r1', state: 'ready', ids: ['a1'], available: true } }, 'a successful list confirms readiness and publishes the room, state and cards');
    // A room change retires the old cards and people at once and publishes the new room as loading, before its list arrives.
    await page.evaluate(room => { window.__shown = window.__panel.setRoom(room); }, room('r2'));
    assert.deepEqual(await page.evaluate(() => {
      const store = window.__panel.store;
      return { state: store.state.peek(), ids: [...store.agents.peek().keys()], humans: store.humans.peek().length, cards: document.querySelectorAll('#agents-list .agent-card').length, last: window.__rosters.at(-1).state === 'loading' && window.__rosters.at(-1).roomID === 'r2' && window.__rosters.at(-1).ids.length === 0 };
    }), { state: 'loading', ids: [], humans: 0, cards: 0, last: true }, 'a destination change clears live cards and people while the new list is loading');
    // 404 is unavailable, not a departed-agent confirmation: it confirms nothing, leaves the source unavailable and returns to loading on retry.
    const list404 = await waitRequest(page, 'GET', '/api/rooms/r2/agents');
    await answer(page, list404, 404, { message: 'not found' });
    await page.evaluate(() => window.__shown); await settle(page);
    assert.deepEqual(await page.evaluate(() => ({ state: window.__panel.store.state.peek(), available: window.__panel.store.available.peek(), ids: [...window.__panel.store.agents.peek().keys()], last: window.__rosters.at(-1) })), { state: 'unavailable', available: false, ids: [], last: { roomID: 'r2', state: 'unavailable', ids: [], available: false } }, '404 marks the roster unavailable and publishes no departure');
    const retry = await rootedEvaluate(page, () => { window.__again = window.__panel.refresh(); return new Promise(resolve => setTimeout(() => resolve({ state: window.__panel.store.state.peek(), last: window.__rosters.at(-1).state }), 20)); });
    const retryIndex = await waitRequest(page, 'GET', '/api/rooms/r2/agents');
    assert.deepEqual({ retry, pending: retryIndex >= 0 }, { retry: { state: 'loading', last: 'loading' }, pending: true }, 'a retry returns to loading immediately');
    await answer(page, retryIndex, 500, { message: 'failed' }); await page.evaluate(() => window.__again); await settle(page);
    assert.equal(await page.evaluate(() => window.__panel.store.state.peek()), 'unavailable', 'a failed refresh cannot establish departure');
    await page.evaluate(() => { window.__again = window.__panel.refresh(); });
    const emptyIndex = await waitRequest(page, 'GET', '/api/rooms/r2/agents');
    await answer(page, emptyIndex, 200, []); await page.evaluate(() => window.__again); await settle(page);
    assert.deepEqual(await page.evaluate(() => ({ state: window.__panel.store.state.peek(), available: window.__panel.store.available.peek(), ids: [...window.__panel.store.agents.peek().keys()], cards: document.querySelectorAll('#agents-list .agent-card').length })), { state: 'ready', available: true, ids: [], cards: 0 }, 'an accepted empty list is ready and confirms no live agents');
    // A pending list and a pending control across reset leave the source maps, availability and cards empty; the default availability returns and output sharing resets.
    const held = await page.evaluate(() => {
      const panel = window.__panel, source = panel.source;
      let outputResets = 0; const original = source.outputShare.reset.bind(source.outputShare); source.outputShare.reset = () => { outputResets++; original(); };
      let changed = 0; const unsubscribe = source.subscribe(() => changed++);
      source.agents.set('old', { id: 'old', room_id: 'r2' }); source.activity.set('old', { summary: 'old' }); source.turns.set('old', { turnID: 't' }); source.available = false;
      window.__heldList = source.list('r2');
      window.__heldControl = source.control('old', 'stop').catch(error => ({ error: error.message }));
      panel.reset();
      return { agents: source.agents.size, activity: source.activity.size, turns: source.turns.size, available: source.available, cards: panel.cards.size, storeState: panel.store.state.peek(), storeAvailable: panel.store.available.peek(), outputResets, changed };
    });
    const heldListIndex = await waitRequest(page, 'GET', '/api/rooms/r2/agents');
    const heldControlIndex = await waitRequest(page, 'POST', '/api/agents/old/control');
    assert.deepEqual(held, { agents: 0, activity: 0, turns: 0, available: true, cards: 0, storeState: 'loading', storeAvailable: true, outputResets: 1, changed: 0 }, 'reset clears all source maps, restores default availability, resets output sharing and keeps listeners without firing them');
    await answer(page, heldListIndex, 200, [agent('old', 'ghost')]);
    await answer(page, heldControlIndex, 200, agent('old', 'ghost', { desired: 'stopped' }));
    await page.evaluate(() => Promise.all([window.__heldList, window.__heldControl])); await settle(page);
    assert.deepEqual(await page.evaluate(() => ({ agents: window.__panel.source.agents.size, activity: window.__panel.source.activity.size, turns: window.__panel.source.turns.size, available: window.__panel.source.available, cards: window.__panel.cards.size, storeState: window.__panel.store.state.peek() })), { agents: 0, activity: 0, turns: 0, available: true, cards: 0, storeState: 'loading' }, 'late list and control completions from the old epoch cannot repopulate records or cards');
    await page.close();
  }
  // C3: switching rooms draws the destination's last accepted roster at once, marked stale, with controls off until the fresh list is
  // accepted; a room not seen this session stays loading, and a read started before the room opens is used once by its own refresh.
  {
    const page = await mount();
    await show(page, 'r1', [agent('a1', 'ada')]);
    await show(page, 'r2', [agent('b1', 'bea', { room_id: 'r2' })]);
    await page.evaluate(room => { window.__shown = window.__panel.setRoom(room); }, room('r1'));
    await waitRequest(page, 'GET', '/api/rooms/r1/agents');
    assert.deepEqual(await page.evaluate(() => ({
      state: window.__panel.store.state.peek(), ids: [...window.__panel.store.agents.peek().keys()],
      card: document.querySelector('#agents-list .agent-card[data-agent-id="a1"]')?.getAttribute('data-stale') || '',
      stale: document.querySelector('.agents-stale')?.textContent || '', spawn: document.querySelector('#spawn-open').disabled,
      action: document.querySelector('[data-agent-id="a1"] .agent-stop')?.disabled,
    })), { state: 'stale', ids: ['a1'], card: 'true', stale: 'Showing the last known roster; refreshing…', spawn: true, action: true }, 'switching back draws the cached room cards marked stale with controls off until the fresh list is accepted');
    await answer(page, await waitRequest(page, 'GET', '/api/rooms/r1/agents'), 200, [agent('a1', 'ada', { observed: 'in_turn' })]);
    await answer(page, await waitRequest(page, 'GET', '/api/rooms/r1/members'), 200, people);
    await page.evaluate(() => window.__shown); await settle(page);
    assert.deepEqual(await page.evaluate(() => ({
      state: window.__panel.store.state.peek(), stale: !!document.querySelector('.agents-stale'),
      card: document.querySelector('#agents-list .agent-card[data-agent-id="a1"]')?.getAttribute('data-stale'), spawn: document.querySelector('#spawn-open').disabled,
      label: document.querySelector('[data-agent-id="a1"] .agent-state-label')?.textContent,
    })), { state: 'ready', stale: false, card: null, spawn: false, label: 'working' }, 'the accepted fresh list replaces the marked cards and restores controls');
    const before = await page.evaluate(() => window.__requests.length);
    await page.evaluate(room => { window.__panel.prefetch(room); }, room('r3'));
    await page.waitForFunction(before => window.__requests.slice(before).filter(request => request.path === '/api/rooms/r3/agents').length === 1, {}, before);
    await page.evaluate(room => { window.__shown = window.__panel.setRoom(room); }, room('r3'));
    const firstAgentRead = await waitRequest(page, 'GET', '/api/rooms/r3/agents');
    assert.equal(await count(page, 'GET', '/api/rooms/r3/agents'), 1, 'the prefetched roster read is the one the room uses');
    assert.deepEqual(await page.evaluate(() => ({ state: window.__panel.store.state.peek(), cards: document.querySelectorAll('#agents-list .agent-card').length, stale: !!document.querySelector('.agents-stale') })), { state: 'loading', cards: 0, stale: false }, 'a never-seen room draws no cards until its roster arrives');
    await answer(page, firstAgentRead, 200, [agent('c1', 'cleo', { room_id: 'r3' })]);
    await answer(page, await waitRequest(page, 'GET', '/api/rooms/r3/members'), 200, people);
    await page.evaluate(() => window.__shown); await settle(page);
    assert.equal(await page.evaluate(() => document.querySelector('#agents-list .agent-card[data-agent-id="c1"]')?.getAttribute('data-stale')), null, 'a fresh room draws its cards without a stale mark');
    await page.close();
  }
  // The keep-alive warning is one short line on a collapsed card, dismissable per ping on that device; the tooltip carries the full text.
  {
    const page = await mount();
    const pingA = new Date(Date.now() - 36e5).toISOString(), pingB = new Date(Date.now() - 18e5).toISOString();
    const pingC = new Date(Date.now() - 9e5).toISOString(), pingD = new Date(Date.now() - 3e5).toISOString();
    const warmKeep = ping => ({ warm: { state: 'warm', sleeps_at: '2026-01-01T10:05:00Z' }, keep_alive: { interval_minutes: 50, pings_per_stretch: 28, last_at: ping, last_ping_at: ping, stretch_active: true, last_ok: true, missed: true } });
    const line = page => page.$eval('[data-agent-id=a1] .agent-keepalive', node => ({ text: node.textContent, hidden: node.hidden, title: node.title }));
    const rows = page => page.$eval('[data-agent-id=a1] .agent-keepalive', node => { const text = node.querySelector('.agent-keepalive-text').getBoundingClientRect(), button = node.querySelector('.agent-keepalive-dismiss').getBoundingClientRect(); return { oneRow: node.getBoundingClientRect().height < 20, sameRow: button.top < text.bottom + 1 }; });
    await show(page, 'r1', [agent('a1', 'ada', warmKeep(pingA))]);
    const shown = await line(page);
    assert.equal(shown.hidden, false, 'the warning shows on the collapsed card');
    assert.match(shown.text, /^Cache miss at \d\d:\d\d · rewritten$/, 'the collapsed card names the miss shortly, with no warm-process line');
    assert.match(shown.title, /did not find the cache/, 'the tooltip carries the full explanation');
    assert.deepEqual(await rows(page), { oneRow: true, sameRow: true }, 'the text and the dismiss button share one row at the default panel width');
    await page.click('[data-agent-id=a1] .agent-keepalive-dismiss');
    await settle(page);
    assert.deepEqual(await line(page), { text: '', hidden: true, title: '' }, 'dismissing hides the whole collapsed line: the warm-process line is gone, so nothing is left to show');
    assert.deepEqual(await page.evaluate(() => JSON.parse(localStorage.getItem('aimebu2.keepAliveDismissed'))), { a1: pingA }, 'one entry per agent, keyed on the dismissed ping');
    // A fresh page is the same device, so the dismissal survives a reload and the remount that follows it.
    const again = await mount();
    await show(again, 'r1', [agent('a1', 'ada', warmKeep(pingA))]);
    assert.equal((await line(again)).hidden, true, 'the dismissal survives a reload');
    // A new last_ping_at is a new ping: the warning shows again.
    await refresh(again, 'r1', [agent('a1', 'ada', warmKeep(pingB))]);
    assert.match((await line(again)).text, /^Cache miss at \d\d:\d\d · rewritten$/, 'a new last_ping_at warns again');
    // The sleeping wording is longer: it ellipsizes on the one row instead of wrapping.
    await refresh(again, 'r1', [agent('a1', 'ada', { warm: { state: 'sleeping', sleeps_at: '2026-01-01T10:05:00Z' }, keep_alive: { interval_minutes: 50, pings_per_stretch: 28, last_at: pingB, last_ping_at: pingB, stretch_active: true, last_ok: true, missed: true } })]);
    assert.match((await line(again)).text, /^Cache miss at \d\d:\d\d · rewritten$/, 'the sleeping card names the miss shortly, with no warm-process line');
    assert.deepEqual(await rows(again), { oneRow: true, sameRow: true }, 'the longer sleeping wording stays on the one row with the button');
    // A write prunes entries older than a day: a warning only shows while its stretch of pings is running.
    await again.evaluate(old => { const map = JSON.parse(localStorage.getItem('aimebu2.keepAliveDismissed')); map.gone = old; localStorage.setItem('aimebu2.keepAliveDismissed', JSON.stringify(map)); }, new Date(Date.now() - 1728e5).toISOString());
    await again.click('[data-agent-id=a1] .agent-keepalive-dismiss');
    await settle(again);
    assert.deepEqual(await again.evaluate(() => Object.keys(JSON.parse(localStorage.getItem('aimebu2.keepAliveDismissed')))), ['a1'], 'a write drops entries older than a day');
    // A stored non-object must not break the dismiss: the read falls back to an empty map.
    await again.evaluate(() => localStorage.setItem('aimebu2.keepAliveDismissed', '5'));
    await refresh(again, 'r1', [agent('a1', 'ada', warmKeep(pingC))]);
    await again.click('[data-agent-id=a1] .agent-keepalive-dismiss');
    await settle(again);
    assert.deepEqual(await again.evaluate(() => JSON.parse(localStorage.getItem('aimebu2.keepAliveDismissed'))), { a1: pingC }, 'a stored non-object reads as an empty map and the dismiss still lands');
    // An unparsable ping time is kept on write, so the dismissal for it sticks; day-old entries still go.
    await again.evaluate(() => { const map = JSON.parse(localStorage.getItem('aimebu2.keepAliveDismissed')); map.odd = 'not-a-date'; localStorage.setItem('aimebu2.keepAliveDismissed', JSON.stringify(map)); });
    await refresh(again, 'r1', [agent('a1', 'ada', warmKeep(pingD))]);
    await again.click('[data-agent-id=a1] .agent-keepalive-dismiss');
    await settle(again);
    assert.deepEqual(await again.evaluate(() => JSON.parse(localStorage.getItem('aimebu2.keepAliveDismissed'))), { a1: pingD, odd: 'not-a-date' }, 'a write keeps an unparsable entry while dropping day-old ones');
    // The expanded card keeps its regular Cache line either way, and its tooltip still spells the miss out.
    await again.$eval('[data-agent-id=a1] .agent-expand', node => node.click());
    await settle(again);
    const expanded = await again.$eval('[data-agent-id=a1] .agent-keepalive', node => ({ text: node.textContent, title: node.title }));
    assert.match(expanded.text, /^Warm process: kept alive · Cache: kept warm every 50 min/, 'the expanded card spells the warm state in plain words beside its regular Cache line');
    assert.doesNotMatch(expanded.text, /Process: /, 'the raw Process line is gone from the expanded card too');
    assert.doesNotMatch(expanded.text, /Cache miss/, 'the expanded card shows no dismissed warning');
    assert.match(expanded.title, /did not find the cache/, 'the tooltip still carries the full explanation');
    // The expanded card's regular Cache line wraps instead of clipping: with the cost estimate at the end, a clipped line would hide what the pings cost.
    const pricedKeep = ping => ({ warm: { state: 'sleeping', sleeps_at: '2026-01-01T10:05:00Z' }, keep_alive: { interval_minutes: 50, pings_per_stretch: 28, last_at: ping, last_ping_at: ping, stretch_active: true, last_ok: true, missed: true, estimate_usd: 0.42 } });
    await refresh(again, 'r1', [agent('a1', 'ada', warmKeep(pingD)), agent('b1', 'ben', pricedKeep(pingD))]);
    await again.$eval('[data-agent-id=b1] .agent-expand', node => node.click());
    await settle(again);
    const priced = await again.$eval('[data-agent-id=b1] .agent-keepalive', node => { const text = node.querySelector('.agent-keepalive-text'); return { text: node.textContent, clip: text.scrollWidth > text.clientWidth, lines: Math.round(text.getBoundingClientRect().height / 16) }; });
    assert.match(priced.text, /^Warm process: none, next turn starts cold · Cache: kept warm every 50 min, up to 28 pings after its last turn ≈ \$0\.42$/, 'the expanded card spells the whole regular Cache line including the cost estimate');
    assert.equal(priced.clip, false, 'the expanded Cache line is not clipped');
    assert.ok(priced.lines >= 2, 'the expanded Cache line wraps instead of holding one row');
    await page.close(); await again.close();
  }
  // The collapsed card carries no warm-process line in any warm state; the expanded card says warm and sleeping in plain words, and says nothing for
  // na and unknown (the dot's tooltip and the activity line already cover them, as before this change).
  {
    const page = await mount();
    const read = id => page.$eval(`[data-agent-id=${id}] .agent-keepalive`, node => ({ text: node.textContent, hidden: node.hidden }));
    const cases = [['w1', 'warm', 'Warm process: kept alive'], ['w2', 'sleeping', 'Warm process: none, next turn starts cold'], ['w3', 'na', ''], ['w4', 'unknown', '']];
    await show(page, 'r1', [agent('w1', 'card-warm', { warm: { state: 'warm' } })]);
    for (const [id, state, words] of cases) {
      await refresh(page, 'r1', [agent(id, `card-${state}`, { warm: { state } })]);
      if (state !== 'unknown') assert.equal((await read(id)).hidden, true, `${state}: the collapsed card shows no warm-process line`);
      await page.$eval(`[data-agent-id=${id}] .agent-expand`, node => node.click());
      await settle(page);
      const expanded = await read(id);
      assert.equal(expanded.hidden, !expanded.text, `${state}: the expanded card's keepalive row shows the words or stays out`);
      assert.equal(expanded.text, words, `${state}: the expanded card says the warm state in plain words`);
    }
    await page.close();
  }
  // A stale event callback captured before reset is dropped before it can write activity or turns.
  {
    const page = await mount();
    const result = await page.evaluate(async () => {
      const source = window.__panel.source;
      let changed = 0; source.subscribe(() => changed++);
      const oldEpoch = source.epoch;
      source.reset();
      await source.onEvent({ agent_id: 'a1', kind: 'turn_ack_1', turn_id: 't1', created_at: '2026-01-01T10:05:00Z', payload_json: '{}' }, oldEpoch);
      const stale = { activity: source.activity.size, turns: source.turns.size, changed };
      await source.onEvent({ agent_id: 'a1', kind: 'turn_ack_1', turn_id: 't1', created_at: '2026-01-01T10:05:00Z', payload_json: '{}' });
      return { stale, fresh: { activity: source.activity.size, turns: source.turns.size, changed } };
    });
    assert.deepEqual(result, { stale: { activity: 0, turns: 0, changed: 0 }, fresh: { activity: 1, turns: 1, changed: 1 } }, 'an old-epoch event is rejected before writing maps; the current epoch is accepted');
    await page.close();
  }

  await browser.close(); server.close();
  assert.deepEqual(errors, []);
  console.log('agents page: ok');
}
main().catch(error => { console.error(error); process.exit(1); });
