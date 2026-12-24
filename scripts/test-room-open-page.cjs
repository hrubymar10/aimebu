// Opening a room in Chromium against the real server, with the messages and agent list held: the agent list starts while messages are
// still loading, the readable chat never waits for the roster, and a roster 403, 404 or 500 does not close the room or take its messages
// away. Part of `make test-ui`.
'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { spawnSync } = require('node:child_process');
const { gotoPage, rootedEvaluate } = require('./page-goto.cjs');
const { start } = require('./ui-smoke-lib.cjs');

async function main() {
  const ctx = await start();
  const { tmp, origin, browser, login, appReady, domClick } = ctx;
  const errors = [];
  try {
    const repo = path.join(tmp, 'room-open-repo'); fs.mkdirSync(repo);
    for (const args of [['init', '-q'], ['config', 'user.name', 'UI Test'], ['config', 'user.email', 'ui@example.invalid']]) {
      const result = spawnSync('git', args, { cwd: repo });
      if (result.status !== 0) throw new Error(`git ${args[0]} failed`);
    }
    fs.writeFileSync(path.join(repo, 'README.md'), 'open\n');
    for (const args of [['add', 'README.md'], ['commit', '-qm', 'base']]) {
      const result = spawnSync('git', args, { cwd: repo });
      if (result.status !== 0) throw new Error(`git ${args[0]} failed`);
    }
    const context = await browser.createBrowserContext();
    const page = await context.newPage(); await page.setViewport({ width: 1100, height: 720 });
    page.on('pageerror', error => errors.push(error.message));
    page.on('console', message => { if (message.type() === 'error' && !/Failed to load resource/.test(message.text())) errors.push(message.text()); });
    await login(page);
    const ids = await page.evaluate(async ({ folder, name }) => {
      const { csrf_token } = await (await fetch('/api/me')).json();
      const headers = { 'Content-Type': 'application/json', 'X-CSRF-Token': csrf_token };
      const api = async (method, url, body) => {
        const response = await fetch(url, { method, headers, body: body === undefined ? undefined : JSON.stringify(body) });
        if (!response.ok) throw new Error(`${method} ${url}: ${response.status} ${await response.text()}`);
        return response.status === 204 ? null : response.json();
      };
      const project = await api('POST', '/api/projects', { name, folder });
      const rooms = await api('GET', `/api/projects/${project.id}/rooms`);
      const home = rooms.find(room => room.kind === 'home');
      const target = await api('POST', `/api/projects/${project.id}/rooms`, { title: 'Open target', parent_id: home.id, worktree: { enabled: false, base_ref: '' } });
      const other = await api('POST', `/api/projects/${project.id}/rooms`, { title: 'Open other', parent_id: home.id, worktree: { enabled: false, base_ref: '' } });
      await api('POST', `/api/rooms/${target.id}/messages`, { body: 'Readable while roster waits' });
      return { project: project.id, target: target.id, other: other.id };
    }, { folder: repo, name: 'Open room project' });
    await gotoPage(page, origin); await appReady(page);
    await page.waitForFunction(id => !!document.querySelector(`[data-room-id="${id}"] .room-item-name`), {}, ids.other);
    await page.evaluate(({ project, target }) => {
      const original = window.fetch.bind(window);
      const card = { id: 'agt_cache_1', room_id: target, slug: 'ada', name: 'ada', role: 'worker', role_key: 'worker', tool: 'codex', model: 'gpt-test', desired: 'active', observed: 'idle', desired_rev: 1, generation: 1 };
      window.__openHold = { holdMessages: false, holdAgents: false, holdRooms: false, rosterMode: 'server', messages: null, agents: null, rooms: null, agentCalls: 0 };
      window.fetch = (input, options = {}) => {
        const url = new URL(String(input), location.href), method = options.method || 'GET';
        if (method === 'GET' && url.pathname === `/api/projects/${project}/rooms` && window.__openHold.holdRooms) return new Promise((resolve, reject) => {
          const holder = { input, options, resolve, reject };
          window.__openHold.rooms = holder;
          options.signal?.addEventListener('abort', () => reject(new DOMException('aborted', 'AbortError')));
        });
        if (method === 'GET' && url.pathname === `/api/rooms/${target}/agents`) {
          window.__openHold.agentCalls++;
          if (window.__openHold.holdAgents) return new Promise((resolve, reject) => {
            const holder = { input, options, resolve, reject };
            window.__openHold.agents = holder;
            options.signal?.addEventListener('abort', () => reject(new DOMException('aborted', 'AbortError')));
          });
          if (window.__openHold.rosterMode === 'card') return Promise.resolve(new Response(JSON.stringify([card]), { headers: { 'Content-Type': 'application/json' } }));
          if (window.__openHold.rosterMode === 'empty') return Promise.resolve(new Response('[]', { headers: { 'Content-Type': 'application/json' } }));
        }
        if (method === 'GET' && url.pathname === `/api/rooms/${target}/messages` && !url.searchParams.has('after') && window.__openHold.holdMessages) {
          return new Promise((resolve, reject) => {
            const holder = { input, options, resolve, reject };
            window.__openHold.messages = holder;
            options.signal?.addEventListener('abort', () => reject(new DOMException('aborted', 'AbortError')));
          });
        }
        return original(input, options);
      };
      window.__holdMessages = yes => { window.__openHold.holdMessages = yes; };
      window.__holdAgents = yes => { window.__openHold.holdAgents = yes; };
      window.__holdRooms = yes => { window.__openHold.holdRooms = yes; };
      window.__releaseRooms = () => {
        const holder = window.__openHold.rooms; window.__openHold.rooms = null; window.__openHold.holdRooms = false;
        original(holder.input, holder.options).then(holder.resolve, holder.reject);
      };
      window.__releaseMessages = () => {
        const holder = window.__openHold.messages; window.__openHold.messages = null;
        original(holder.input, holder.options).then(holder.resolve, holder.reject);
      };
      window.__releaseAgents = status => {
        const holder = window.__openHold.agents; window.__openHold.agents = null; window.__openHold.holdAgents = false;
        if (!status && window.__openHold.rosterMode === 'card') holder.resolve(new Response(JSON.stringify([card]), { headers: { 'Content-Type': 'application/json' } }));
        else if (!status) original(holder.input, holder.options).then(holder.resolve, holder.reject);
        else holder.resolve(new Response(JSON.stringify({ error: 'fault', message: 'faked roster' }), { status, headers: { 'Content-Type': 'application/json' } }));
      };
    }, ids);
    const settle = () => rootedEvaluate(page, () => new Promise(resolve => setTimeout(resolve, 100)));
    const messageShown = () => page.evaluate(() => [...document.querySelectorAll('.chat-msg-body')].some(node => node.textContent === 'Readable while roster waits'));
    const roomState = () => page.evaluate(({ target, other }) => ({
      hash: decodeURIComponent(location.hash.slice(1)), title: document.querySelector('#room-title')?.textContent,
      message: [...document.querySelectorAll('.chat-msg-body')].some(node => node.textContent === 'Readable while roster waits'),
      toast: document.querySelector('#app-toast')?.hidden === false ? document.querySelector('#app-toast').textContent : '',
      agentsHeld: !!window.__openHold.agents, agentsStatus: window.__openHold.holdAgents,
      targetRow: document.querySelector(`.room-group[data-room-id="${target}"] > .room-item`)?.classList.contains('active') === true,
      otherRow: document.querySelector(`.room-group[data-room-id="${other}"] > .room-item`)?.classList.contains('active') === true,
    }), ids);
    const openTargetWithHeldRequests = async status => {
      await page.evaluate(() => { window.__openHold.agentCalls = 0; window.__openHold.rosterMode = 'server'; window.__holdRooms(true); window.__holdMessages(true); window.__holdAgents(true); });
      await domClick(page, `[data-room-id="${ids.target}"] .room-item-name`);
      await page.waitForFunction(() => !!window.__openHold.agents, { timeout: 5000 });
      assert.equal(await page.evaluate(() => window.__openHold.agentCalls), 1, 'opening the room starts its roster read once before the project list answers');
      assert.equal(await page.evaluate(() => !!window.__openHold.rooms), true, 'the roster read starts alongside the project list, not after it');
      await page.evaluate(() => window.__releaseRooms());
      await page.waitForFunction(() => !!window.__openHold.messages, { timeout: 5000 });
      assert.equal(await page.evaluate(() => window.__openHold.agentCalls), 1, 'the roster read started before the project list is the one the room uses');
      await page.evaluate(() => window.__releaseMessages());
      await page.waitForFunction(() => [...document.querySelectorAll('.chat-msg-body')].some(node => node.textContent === 'Readable while roster waits'), { timeout: 5000 });
      assert.deepEqual(await roomState(), { hash: ids.target, title: 'Open target', message: true, toast: '', agentsHeld: true, agentsStatus: true, targetRow: true, otherRow: false }, 'chat is readable while the agent list is still held');
      assert.deepEqual(await page.evaluate(() => ({ cards: document.querySelectorAll('#agents-list .agent-card').length, stale: !!document.querySelector('.agents-stale') })), { cards: 0, stale: false }, `a never-opened room draws no cards while its roster is held (${status})`);
      await page.evaluate(status => window.__releaseAgents(status), status); await settle();
      assert.deepEqual(await roomState(), { hash: ids.target, title: 'Open target', message: true, toast: '', agentsHeld: false, agentsStatus: false, targetRow: true, otherRow: false }, `a roster ${status} leaves the readable chat open`);
    };
    await openTargetWithHeldRequests(500);
    for (const status of [403, 404]) {
      await domClick(page, `[data-room-id="${ids.other}"] .room-item-name`);
      await page.waitForFunction(id => decodeURIComponent(location.hash.slice(1)) === id && document.querySelector('#room-title')?.textContent === 'Open other', {}, ids.other);
      await page.evaluate(() => { window.__openHold.agentCalls = 0; });
      await openTargetWithHeldRequests(status);
    }
    assert.equal(await messageShown(), true, 'the message remains on show after all roster failures');
    // A room opened before keeps its last accepted roster: switching back draws its cards at once, marked stale, while the fresh read is held,
    // and the marker clears once that read is accepted; a never-opened destination draws no cards while its read is held.
    await page.evaluate(() => { window.__openHold.rosterMode = 'card'; });
    await domClick(page, `[data-room-id="${ids.target}"] .room-item-name`);
    await page.waitForSelector('#agents-list .agent-card[data-agent-id="agt_cache_1"]');
    await page.waitForFunction(() => !document.querySelector('.agents-stale'));
    await domClick(page, `[data-room-id="${ids.other}"] .room-item-name`);
    await page.waitForFunction(id => decodeURIComponent(location.hash.slice(1)) === id && document.querySelector('#room-title')?.textContent === 'Open other', {}, ids.other);
    await page.evaluate(() => { window.__openHold.agentCalls = 0; window.__openHold.rosterMode = 'hold'; window.__holdAgents(true); });
    await domClick(page, `[data-room-id="${ids.target}"] .room-item-name`);
    await page.waitForFunction(id => !!window.__openHold.agents && decodeURIComponent(location.hash.slice(1)) === id && document.querySelector('#agents-list .agent-card[data-agent-id="agt_cache_1"]')?.getAttribute('data-stale') === 'true', { timeout: 5000 }, ids.target);
    assert.deepEqual(await page.evaluate(() => ({
      card: document.querySelector('#agents-list .agent-card[data-agent-id="agt_cache_1"]')?.getAttribute('data-stale') || '',
      stale: document.querySelector('.agents-stale')?.textContent || '',
      spawn: document.querySelector('#spawn-open').disabled,
    })), { card: 'true', stale: 'Showing the last known roster; refreshing…', spawn: true }, 'the destination\'s last known card is drawn at once, marked stale, with controls off');
    await page.evaluate(() => { window.__openHold.rosterMode = 'card'; window.__releaseAgents(); });
    await page.waitForFunction(() => !document.querySelector('.agents-stale') && document.querySelector('#agents-list .agent-card[data-agent-id="agt_cache_1"]')?.getAttribute('data-stale') === null);
    assert.equal(await page.evaluate(() => document.querySelector('#spawn-open').disabled), false, 'the accepted fresh list restores controls');
    assert.deepEqual(errors, [], 'no page errors during room opening');
    await context.close();
    console.log('room open page: ok');
  } finally { await ctx.close(); }
}
main().catch(error => { console.error(error); process.exit(1); });
