// The chat (message list, history window, live refresh, thread panel, composer sends, reactions) in Chromium with every request held until the test
// answers it or answered by a small in-page server. web/ is served as is with its import map and markup, without app.js; no Go server. It runs
// unchanged against the page that replaced the hand-written chat. Part of `make test-ui`.
'use strict';
const { gotoPage, rootedEvaluate } = require('./page-goto.cjs');
const { settleColour } = require('./settle-colour.cjs');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const http = require('node:http');
const path = require('node:path');
const { chromiumPath, giveLinuxHeadlessAMouse } = require('./chromium-path.cjs');
giveLinuxHeadlessAMouse(); // the hover rules sit behind (hover: hover), which headless Chromium on Linux does not report
let puppeteer;
try { puppeteer = require('puppeteer-core'); } catch { puppeteer = require('/usr/local/lib/node_modules/puppeteer-core'); }

const root = path.join(__dirname, '..', 'web');
// Chromium 158 serializes the flex keywords of justify-content and align-* by writing mode ('flex-end' reads 'flow-end'); compare their meaning.
const flexEdge = value => ({ start: 'flex-start', 'flow-start': 'flex-start', end: 'flex-end', 'flow-end': 'flex-end' })[value] ?? value;
const REPLACED = fs.existsSync(path.join(root, 'js', 'pages', 'chat', 'page.js'));
const MODULE = REPLACED ? '/js/pages/chat/page.js' : '/js/chat.js';
const PANEL = fs.existsSync(path.join(root, 'js', 'pages', 'room-panel', 'page.js'));
const STORE = fs.existsSync(path.join(root, 'js', 'pages', 'chat', 'store.js'));
const ROWS = fs.existsSync(path.join(root, 'js', 'pages', 'chat', 'rows.js'));
const fixture = fs.readFileSync(path.join(root, 'index.html'), 'utf8').replace(/<script type="module" src="\/js\/app\.js[^"]*"><\/script>/, '');
const types = { '.js': 'text/javascript', '.mjs': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml', '.png': 'image/png' };
const server = http.createServer((req, res) => {
  const url = new URL(req.url, 'http://x');
  if (url.pathname === '/fixture.html') { res.writeHead(200, { 'Content-Type': 'text/html' }); res.end(fixture); return; }
  const file = path.join(root, url.pathname);
  if (!file.startsWith(root) || !fs.existsSync(file) || fs.statSync(file).isDirectory()) { res.writeHead(404); res.end(); return; }
  res.writeHead(200, { 'Content-Type': types[path.extname(file)] || 'application/octet-stream' }); res.end(fs.readFileSync(file));
});

// The page's side of the server: rooms hold their messages in window.__data; a request is answered here unless a hold matches it, and a held one
// waits until the test answers it. A held request that is aborted rejects like fetch does.
function installServer() {
  window.__requests = []; window.__holds = []; window.__data = { rooms: {}, reactions: {} }; window.__posted = [];
  const respond = (method, path, body) => {
    const url = new URL(path, 'http://x'), parts = url.pathname.split('/').filter(Boolean), q = url.searchParams;
    const ok = value => ({ status: 200, body: value });
    if (method === 'GET' && parts[1] === 'rooms' && parts[3] === 'messages') {
      const room = window.__data.rooms[parts[2]]; if (!room) return { status: 404, body: { message: 'no room' } };
      const thread = q.get('thread_root'), limit = Number(q.get('limit') || 200);
      let list = room.messages.filter(message => thread ? message.thread_root === thread : true);
      if (q.get('after')) list = (thread ? list : room.messages).filter(message => message.seq > Number(q.get('after'))).slice(0, limit);
      else if (q.get('before')) list = list.filter(message => message.seq < Number(q.get('before'))).slice(-limit);
      else if (q.get('around')) {
        const key = q.get('around'), index = list.findIndex(message => message.id === key);
        const start = Math.max(0, Math.min(list.length - limit, (index < 0 ? list.length : index) - Math.floor(limit / 2)));
        list = list.slice(start, start + limit);
      } else list = list.slice(-limit);
      return ok(list.map(message => ({ ...message })));
    }
    if (method === 'POST' && parts[1] === 'rooms' && parts[3] === 'messages') {
      const room = window.__data.rooms[parts[2]]; const seq = room.messages.length + 1;
      const message = { id: `${parts[2]}_m${seq}`, seq, no: seq, room_id: parts[2], author_kind: 'user', author_id: 'usr_me', author_name: 'me', body: body.body, created_at: new Date().toISOString(), reply_to: body.reply_to || '', thread_root: '' };
      // as the server derives it: a reply belongs to its parent's conversation (the parent's root, or the parent itself)
      const parent = body.reply_to && room.messages.find(item => item.id === body.reply_to); if (parent) message.thread_root = parent.thread_root || parent.id;
      if (window.__mentionResponse && body.body.includes('@harbor')) message.body = body.body.replace('@harbor', '@agt_harbor').replace('@ivy', '@usr_ivy');
      room.messages.push(message); window.__posted.push(body);
      return ok(window.__mentionResponse ? { ...message, body: body.body } : message);
    }
    if (method === 'POST' && parts[1] === 'rooms' && parts[3] === 'attachments') { window.__uploads = (window.__uploads || 0) + 1; return ok({ id: `att_${window.__uploads}`, name: `file${window.__uploads}.txt`, mime: 'text/plain', url: `/files/${window.__uploads}`, size: 5 }); }
    if (method === 'DELETE' && parts[1] === 'rooms' && parts[3] === 'attachments') return { status: 204, body: null };
    if (parts[1] === 'messages' && parts[3] === 'reactions') {
      const id = parts[2], all = Object.values(window.__data.rooms).flatMap(room => room.messages);
      const list = window.__data.reactions[id] ||= (all.find(message => message.id === id)?.reactions || []).map(entry => ({ ...entry }));
      if (method === 'PUT') { const emoji = decodeURIComponent(parts[4]); if (!list.some(entry => entry.emoji === emoji && entry.member_id === 'usr_me')) list.push({ emoji, member_kind: 'user', member_id: 'usr_me', member_name: 'me' }); return { status: 204, body: null }; }
      if (method === 'DELETE') { const emoji = decodeURIComponent(parts[4]); window.__data.reactions[id] = list.filter(entry => !(entry.emoji === emoji && entry.member_id === 'usr_me')); return { status: 204, body: null }; }
      return ok(list);
    }
    if (method === 'POST' && parts[1] === 'messages' && ['standing-approval', 'revoke-approval'].includes(parts[3])) {
      const message = Object.values(window.__data.rooms).flatMap(room => room.messages).find(item => item.id === parts[2]);
      if (!message) return { status: 404, body: { message: 'message not found' } };
      if (message.approval_revoked_at || parts[3] === 'revoke-approval' && message.approval_scope !== 'standing') return { status: 409, body: { message: 'post a new message to renew it' } };
      message.approval_scope = 'standing';
      if (parts[3] === 'revoke-approval') message.approval_revoked_at = '2026-01-10T12:00:00Z';
      return ok({ message_id: message.id, approval_scope: message.approval_scope, approval_revoked_at: message.approval_revoked_at || '' });
    }
    if (method === 'GET' && parts[1] === 'message-numbers') {
      for (const [id, room] of Object.entries(window.__data.rooms)) { const found = room.messages.find(message => message.no === Number(parts[2])); if (found) return ok({ id: found.id, room_id: id, no: found.no }); }
      return { status: 404, body: { message: 'not found' } };
    }
    if (parts[1] === 'rooms' && parts[3] === 'worktree') return method === 'GET' ? ok({ enabled: true, state: 'ready', path: '/w/x', relative_path: 'x' }) : ok({ state: 'removed' });
    if (method === 'GET' && parts[1] === 'projects' && parts[3] === 'memory') return ok({ enabled: true, can_edit: true });
    if (method === 'PUT' && parts[1] === 'rooms' && parts[3] === 'memory-enabled') return ok({ memory_enabled: body.enabled });
    if (method === 'PATCH' && parts[1] === 'rooms' && parts.length === 3) return ok({ id: parts[2], title: body.title });
    if (method === 'POST' && parts[1] === 'rooms' && (parts[3] === 'close' || parts[3] === 'reopen')) return ok({ id: parts[2], project_id: 'prj_a', title: parts[2], kind: 'task', lifecycle: parts[3] === 'close' ? 'closing' : 'open', member_count: 2 });
    if (method === 'POST' && parts[1] === 'rooms' && parts[3] === 'leave') return { status: 204, body: null };
    if (method === 'DELETE' && parts[1] === 'rooms' && parts.length === 3) return { status: 204, body: null };
    if (method === 'GET' && parts[1] === 'rooms' && parts[3] === 'export') return ok({ messages: [] });
    if (method === 'GET' && parts[1] === 'macros') return ok(window.__macros || {});
    if (method === 'GET' && parts[1] === 'rooms' && ['read-receipts', 'agents', 'mention-users'].includes(parts[3])) return ok([]);
    if (method === 'GET' && parts[1] === 'rooms' && parts[3] === 'members') return ok({ humans: [], agents: [], singletons: [] });
    if (method === 'GET' && parts[1] === 'rooms' && parts[3] === 'reply-in') return ok({ rooms: window.__replyInRooms ?? [{ id: 'room_shared', title: 'Shared room' }, { id: 'room_other', title: 'Other room' }] });
    return { status: 404, body: { message: `unexpected ${method} ${path}` } };
  };
  window.__respond = respond;
  window.fetch = (input, options = {}) => new Promise((resolve, reject) => {
    const request = { path: String(input), method: options.method || 'GET', body: typeof options.body === 'string' ? JSON.parse(options.body) : undefined, answered: false, aborted: false };
    request.answer = (status, body) => { request.answered = true; resolve(new Response(status === 204 ? null : JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })); };
    options.signal?.addEventListener('abort', () => { request.aborted = true; reject(new DOMException('aborted', 'AbortError')); });
    window.__requests.push(request);
    if (window.__holds.some(hold => hold.method === request.method && new RegExp(hold.re).test(request.path))) return;
    const answer = respond(request.method, request.path, request.body); request.answer(answer.status, answer.body);
  });
  window.__answer = (index, status, body) => window.__requests[index].answer(status, body);
  window.__seed = (roomID, count, extra = () => ({})) => {
    const base = Date.parse('2026-01-10T09:00:00Z');
    window.__data.rooms[roomID] = { messages: Array.from({ length: count }, (_, i) => ({ id: `${roomID}_m${i + 1}`, seq: i + 1, no: i + 1, room_id: roomID, author_kind: 'user', author_id: 'usr_ann', author_name: 'ann', body: `${roomID} message ${i + 1}`, created_at: new Date(base + i * 60000).toISOString(), reply_to: '', thread_root: '', ...extra(i + 1) })) };
  };
}

async function main() {
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  const origin = `http://127.0.0.1:${server.address().port}`;
  const browser = await puppeteer.launch({ executablePath: chromiumPath(), headless: true, args: ['--no-sandbox', '--disable-setuid-sandbox', '--disable-dev-shm-usage'] });
  const errors = [];
  const room = (id, extra = {}) => ({ id, project_id: 'prj_a', title: id, kind: 'task', lifecycle: 'open', member_count: 2, ...extra });
  // `openPage` is the size of the page a room opens on: the tests below were written for 100 messages, and one block checks the default.
  const mount = async ({ rooms = { rm_a: 130, rm_b: 5 }, setup = '', plain = false, openPage = 100, viewport = { width: 1280, height: 900 } } = {}) => {
    const page = await browser.newPage();
    page.on('pageerror', error => { errors.push(error.message); if (process.env.DEBUG_ERRORS) console.error('PAGEERROR', error.message, error.stack?.split('\n').slice(0, 4).join(' | ')); });
    page.on('console', message => { if (message.type() === 'error' && !/Failed to load resource/.test(message.text())) { errors.push(message.text()); if (process.env.DEBUG_ERRORS) console.error('CONSOLE', message.text().slice(0, 400)); } });
    await page.setViewport(viewport);
    await page.evaluateOnNewDocument((plain, openPage) => { try { localStorage.clear(); if (plain) localStorage.setItem('aimebu2.composer.formatting', 'off'); } catch {} if (openPage) window.__openPageSize = openPage; }, plain, openPage);
    await gotoPage(page, `${origin}/fixture.html`);
    await page.evaluate(installServer);
    await page.evaluate(() => { document.querySelector('#app-view').hidden = false; });
    await page.evaluate((rooms) => { for (const [id, count] of Object.entries(rooms)) window.__seed(id, count); }, rooms);
    // The boot promise is rooted in the page on purpose: the inspector awaits an evaluate's promise through a weak handle
    // (V8's ProtocolPromiseHandler arms it as weak immediately), and once the async boot has finished nothing in the page
    // holds the promise any more, so a renderer GC between fulfillment and the delivery of the CDP response collects it and
    // fails the pending evaluate with "Promise was collected" even though the boot completed. Storing the promise on window
    // keeps it reachable until the second evaluate reads it, which makes the boot immune to that GC.
    await page.evaluate(module => {
      window.__mount = (async module => {
        (await import('/js/api.js')).setSession({ csrf_token: 'token', id: 'usr_me', login: 'me', owner: true, admin: true });
        const { Chat } = await import(module);
        window.__calls = [];
        const chat = window.__chat = new Chat(() => {});
        chat.projectRole = () => 'owner';
        chat.onLatest = room => window.__calls.push(['latest', room.id]);
        chat.onOpenMessage = found => window.__calls.push(['openMessage', found.id]);
        chat.setInbox({ answer: async () => true });
      })(module);
      window.__mount.catch(() => {}); // a failed boot is reported by the evaluate below, not as an unhandled rejection
    }, MODULE);
    await page.evaluate(() => window.__mount);
    if (setup) await page.evaluate(setup);
    return page;
  };
  const settle = page => rootedEvaluate(page, () => new Promise(resolve => setTimeout(resolve, 100)));
  // Hovers an element once it is really there: in the document, with a box, scrolled into view. The row a test hovers is drawn after a request the test answered, and on a loaded
  // machine the hover came first ("Node is either not clickable or not an Element"). A row that is drawn again between finding it and moving to it (the node is gone) is looked for again,
  // but only a bounded number of times: the script arms no outer timeout, so an unbounded retry would spin forever.
  const HOVER_ATTEMPTS = 25;
  const hover = async (page, selector) => {
    let lastError;
    for (let attempt = 1; attempt <= HOVER_ATTEMPTS; attempt++) {
      await page.waitForFunction(selector => {
        const node = document.querySelector(selector);
        if (!node) return false;
        node.scrollIntoView({ block: 'center' });
        const box = node.getBoundingClientRect();
        return box.width > 0 && box.height > 0;
      }, {}, selector);
      try { await page.hover(selector); return; } catch (error) {
        if (!/not clickable|not an Element|detached|No node|Node is/i.test(String(error && error.message))) throw error;
        lastError = error;
        if (attempt < HOVER_ATTEMPTS) await rootedEvaluate(page, () => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
      }
    }
    throw new Error(`hover(${selector}): still not clickable after ${HOVER_ATTEMPTS} attempts: ${lastError && lastError.message}`);
  };
  const answer = (page, index, status, body) => page.evaluate((index, status, body) => window.__answer(index, status, body), index, status, body);
  const hold = (page, method, re) => page.evaluate((method, re) => window.__holds.push({ method, re }), method, re);
  const release = (page, re) => page.evaluate(re => { window.__holds = window.__holds.filter(hold => hold.re !== re); }, re);
  const find = (page, method, re) => page.evaluate((method, re) => window.__requests.findLastIndex(request => request.method === method && !request.answered && !request.aborted && new RegExp(re).test(request.path)), method, re);
  const waitRequest = async (page, method, re) => {
    await page.waitForFunction((method, re) => window.__requests.some(request => request.method === method && !request.answered && !request.aborted && new RegExp(re).test(request.path)), {}, method, re);
    return find(page, method, re);
  };
  // Answer a held request with what the in-page server would have said.
  const serve = (page, index) => page.evaluate(index => { const request = window.__requests[index]; const answer = window.__respond(request.method, request.path, request.body); request.answer(answer.status, answer.body); }, index);
  const count = (page, method, re) => page.evaluate((method, re) => window.__requests.filter(request => request.method === method && new RegExp(re).test(request.path)).length, method, re);
  const calls = page => page.evaluate(() => window.__calls.splice(0));
  const ids = page => page.$$eval('#messages > article.chat-msg[data-message-id]', nodes => nodes.map(node => node.dataset.messageId));
  const openRoom = (page, id, extra = {}) => page.evaluate((room, id) => { window.__opening = window.__chat.open(room); return null; }, { id, project_id: 'prj_a', title: id, kind: 'task', lifecycle: 'open', member_count: 2, ...extra }, id);
  const opened = page => page.evaluate(() => window.__opening);

  // Clipboard text inside a code block keeps its terminal layout, even when the clipboard also offers HTML.
  {
    const page = await mount({ rooms: { rm_a: 0 } });
    await openRoom(page, 'rm_a'); await opened(page);
    await page.waitForSelector('#composer .ProseMirror');
    const snippet = 'status command\nExclude masking: 2 paths hidden\n   PROJECT               VERSION    SESSIONS LAST_HEARTBEAT  \n*  example-project       abc123     1        14s   \n-  second row  \n#  header text\n1. numbered row';
    for (const html of ['', '<div><span>status command</span><br><span>Exclude masking: 2 paths hidden</span></div>', `<pre><code>${snippet}</code></pre>`, snippet.split('\n').map(line => `<p>${line}</p>`).join('')]) {
      await page.evaluate(() => { window.__chat.formatting.input.value = ''; });
      await page.focus('#composer .ProseMirror');
      await page.keyboard.type('```');
      const before = await page.evaluate(() => window.__chat.formatting.editor.view.state.doc.toJSON());
      assert.equal(before.content[0].type, 'code_block', `three backticks open a code block: ${JSON.stringify(before)}`);
      assert.equal(before.content[0].content?.[0]?.text || '', '', 'the typed fence marker is removed');
      const handled = await page.evaluate((text, html) => {
        const editor = window.__chat.formatting.editor;
        return editor.pasteMarkdownOverPlainHtml(editor.view, { clipboardData: { getData: type => type === 'text/plain' ? text : type === 'text/html' ? html : '' } });
      }, snippet, html);
      assert.equal(handled, true, 'code paste is handled as literal clipboard text');
      const pasted = await page.evaluate(() => ({ value: document.querySelector('#composer textarea[name=body]').value, doc: window.__chat.formatting.editor.view.state.doc.toJSON() }));
      assert.equal(pasted.value, `\`\`\`\n${snippet}\n\`\`\``, `code paste keeps every line and space in one fence: ${JSON.stringify(pasted.doc)}`);
      assert.deepEqual(await page.$$eval('#composer .ProseMirror > *', nodes => nodes.map(node => node.tagName)), ['PRE'], 'the paste stays one code block');
      await page.evaluate(() => { window.__sending = window.__chat.send(); });
      await page.evaluate(() => window.__sending);
      assert.equal((await page.evaluate(() => window.__requests.filter(request => request.method === 'POST' && /\/messages$/.test(request.path)).at(-1)?.body.body)), `\`\`\`\n${snippet}\n\`\`\``, 'the sent body is one fence');
    }
    await page.focus('#composer .ProseMirror');
    await page.evaluate(() => {
      const data = new DataTransfer(); data.setData('text/plain', '- one\n- two');
      document.querySelector('#composer .ProseMirror').dispatchEvent(new ClipboardEvent('paste', { bubbles: true, cancelable: true, clipboardData: data }));
    });
    assert.deepEqual(await page.$$eval('#composer .ProseMirror li', nodes => nodes.map(node => node.textContent)), ['one', 'two'], 'outside code, Markdown paste still makes a list');
    await page.close();
  }

  // Opening a room draws its newest page (100 messages) oldest first, scrolled to the bottom, marks it read once, asks for what came after it and
  // knows there is more behind it.
  {
    const page = await mount();
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    assert.ok(await page.$('.chat-msg-debug-toggle'), 'an owner sees the debug button');
    await page.evaluate(() => { window.__chat.projectRole = () => 'viewer'; window.__chat.setRoomFacts(window.__chat.room); window.__chat.listUpdate(); });
    await settle(page);
    assert.equal(await page.$('.chat-msg-debug-toggle'), null, 'a project viewer sees no debug button');
    await page.evaluate(() => { window.__chat.projectRole = () => 'owner'; window.__chat.setRoomFacts(window.__chat.room); window.__chat.listUpdate(); });
    await settle(page);
    const state = await page.evaluate(() => { const list = document.querySelector('#messages'); return { first: list.firstElementChild.dataset.messageId, last: list.lastElementChild.dataset.messageId, rows: list.querySelectorAll(':scope > article.chat-msg').length, atBottom: list.scrollHeight - list.scrollTop - list.clientHeight < 2, hasOlder: list.dataset.hasOlder, empty: list.dataset.empty, title: document.querySelector('#room-title').textContent }; });
    assert.deepEqual(state, { first: 'rm_a_m31', last: 'rm_a_m130', rows: 100, atBottom: true, hasOlder: 'true', empty: 'false', title: 'rm_a' });
    assert.deepEqual(await calls(page), [['latest', 'rm_a']]);
    assert.equal(await count(page, 'GET', 'messages\\?limit=100'), 1);
    assert.equal(await count(page, 'GET', 'messages\\?after=130'), 1, 'the live cursor starts at the newest message');
    await page.close();
  }

  // An open that is still reading when another room is opened, when the chat is reset, or whose room it is, draws nothing and asks for nothing more.
  {
    const page = await mount();
    await hold(page, 'GET', 'rooms/rm_a/messages\\?limit=100');
    await openRoom(page, 'rm_a');
    const held = await waitRequest(page, 'GET', 'rooms/rm_a/messages\\?limit=100');
    await openRoom(page, 'rm_b'); await opened(page); await settle(page);
    assert.deepEqual(await ids(page), ['rm_b_m1', 'rm_b_m2', 'rm_b_m3', 'rm_b_m4', 'rm_b_m5']);
    await page.evaluate(index => { const request = window.__requests[index]; request.answer(200, window.__data.rooms.rm_a.messages.slice(-100)); }, held);
    await settle(page);
    assert.deepEqual([await ids(page), await calls(page), await count(page, 'GET', 'rooms/rm_a/messages\\?after')], [['rm_b_m1', 'rm_b_m2', 'rm_b_m3', 'rm_b_m4', 'rm_b_m5'], [['latest', 'rm_b']], 0], 'the old room neither draws, nor marks read, nor refreshes');
    await page.close();
    const reset = await mount();
    await hold(reset, 'GET', 'rooms/rm_a/messages\\?limit=100');
    await openRoom(reset, 'rm_a');
    const second = await waitRequest(reset, 'GET', 'rooms/rm_a/messages\\?limit=100');
    await reset.evaluate(() => window.__chat.reset());
    await reset.evaluate(index => window.__requests[index].answer(200, window.__data.rooms.rm_a.messages.slice(-100)), second);
    await settle(reset);
    assert.deepEqual([await ids(reset), await calls(reset), await count(reset, 'GET', 'messages\\?after'), await reset.evaluate(() => document.querySelector('#room-title').textContent)], [[], [], 0, 'Choose a room'], 'a reset takes the answer of an open');
    await reset.close();
  }
  // Live messages: a refresh appends what came after, keeps the reader at the bottom when they were there and in place when they were not, and leaves
  // the draft and the focus on a row's button alone.
  {
    const page = await mount();
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await hover(page, '[data-message-id=rm_a_m130] .chat-msg-bubble'); // the row's toolbar is made when it is reached
    await page.evaluate(() => { document.querySelector('#composer textarea[name=body]').value = 'half a thought'; document.querySelector('[data-message-id=rm_a_m130] .message-action')?.focus(); window.__focus = document.activeElement; });
    await page.evaluate(() => { window.__data.rooms.rm_a.messages.push({ id: 'rm_a_m131', seq: 131, no: 131, room_id: 'rm_a', author_kind: 'user', author_id: 'usr_ann', author_name: 'ann', body: 'live one', created_at: '2026-01-10T12:00:00Z', reply_to: '', thread_root: '' }); return window.__chat.refreshMessages(); });
    await settle(page);
    assert.deepEqual(await page.evaluate(() => { const list = document.querySelector('#messages'); return [list.lastElementChild.dataset.messageId, list.scrollHeight - list.scrollTop - list.clientHeight < 2, document.activeElement === window.__focus, document.querySelector('#composer textarea[name=body]').value]; }), ['rm_a_m131', true, true, 'half a thought']);
    assert.deepEqual(await calls(page), [['latest', 'rm_a'], ['latest', 'rm_a']], 'the new page is marked read');
    await page.evaluate(() => { const list = document.querySelector('#messages'); list.dispatchEvent(new WheelEvent('wheel', { bubbles: true })); list.scrollTop = 600; window.__top = list.scrollTop; window.__anchor = document.querySelector('[data-message-id=rm_a_m100]').getBoundingClientRect().top; });
    await page.evaluate(() => { window.__data.rooms.rm_a.messages.push({ id: 'rm_a_m132', seq: 132, no: 132, room_id: 'rm_a', author_kind: 'user', author_id: 'usr_ann', author_name: 'ann', body: 'live two', created_at: '2026-01-10T12:01:00Z', reply_to: '', thread_root: '' }); return window.__chat.refreshMessages(); });
    await settle(page);
    assert.deepEqual(await page.evaluate(() => [document.querySelector('#messages').scrollTop === window.__top, Math.abs(document.querySelector('[data-message-id=rm_a_m100]').getBoundingClientRect().top - window.__anchor) < 2, !!document.querySelector('[data-message-id=rm_a_m132]')]), [true, true, true], 'a reader scrolled up is not moved by an arrival');
    await page.close();
  }

  // A refresh still reading when another room is opened or the chat is reset draws nothing, marks nothing read and does not ask again.
  for (const how of ['open', 'reset']) {
    const page = await mount();
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await hold(page, 'GET', 'rooms/rm_a/messages\\?after=');
    await page.evaluate(() => { window.__data.rooms.rm_a.messages.push({ id: 'rm_a_m131', seq: 131, no: 131, room_id: 'rm_a', author_kind: 'user', author_id: 'usr_ann', author_name: 'ann', body: 'late', created_at: '2026-01-10T12:00:00Z', reply_to: '', thread_root: '' }); window.__refreshing = window.__chat.refreshMessages(); });
    const held = await waitRequest(page, 'GET', 'rooms/rm_a/messages\\?after=');
    await calls(page);
    if (how === 'open') { await openRoom(page, 'rm_b'); await opened(page); } else await page.evaluate(() => window.__chat.reset());
    await calls(page);
    const before = await count(page, 'GET', 'messages\\?after=');
    await serve(page, held); await page.evaluate(() => window.__refreshing.catch(() => {})); await settle(page);
    assert.deepEqual([await page.evaluate(() => !!document.querySelector('[data-message-id=rm_a_m131]')), await calls(page), await count(page, 'GET', 'messages\\?after=')], [false, [], before], `${how}: a late refresh changes nothing`);
    await page.close();
  }

  // Sign-in reads the newest page of the room it expects to open beside its other first reads (prefetchLatest); opening that room takes the page
  // instead of asking again, once; another room, or a later open, asks for its own.
  {
    const page = await mount({ openPage: 0 });
    const pageOf = id => `rooms/${id}/messages\\?limit=25`;
    await page.evaluate(() => window.__chat.prefetchLatest('rm_a'));
    assert.equal(await count(page, 'GET', pageOf('rm_a')), 1, 'the page is read at once');
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    assert.equal(await count(page, 'GET', pageOf('rm_a')), 1, 'opening that room used the page it had read');
    assert.deepEqual(await ids(page).then(list => [list.length, list[0], list.at(-1)]), [25, 'rm_a_m106', 'rm_a_m130'], 'and drew it');
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    assert.equal(await count(page, 'GET', pageOf('rm_a')), 2, 'the page is taken once: the next open asks again');
    await page.evaluate(() => window.__chat.prefetchLatest('rm_a'));
    await openRoom(page, 'rm_b'); await opened(page); await settle(page);
    assert.equal(await count(page, 'GET', pageOf('rm_b')), 1, 'another room asks for its own page');
    assert.deepEqual(await ids(page).then(list => [list.length, list[0]]), [5, 'rm_b_m1'], 'and shows it, not the one that was read for the other room');
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    assert.equal(await count(page, 'GET', pageOf('rm_a')), 4, 'a page read for a room that was not opened is not kept for later');
    await page.evaluate(() => { window.__chat.prefetchLatest('rm_gone'); });
    await page.evaluate(() => { window.__chat.prefetchLatest(''); });
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    assert.equal(await count(page, 'GET', pageOf('rm_a')), 5, 'a prefetch that was replaced (or empty) leaves nothing behind');
    await page.close();
  }

  // A reconnect keeps the reader's place (syncInPlace): scrolled up with the older pages loaded and a thread open, what happened meanwhile (a new
  // message, a new thread reply, a changed reaction) comes in without the room being opened again, the list moving or the thread closing.
  {
    const page = await mount({ openPage: 100 });
    await page.evaluate(() => {
      const list = window.__data.rooms.rm_a.messages;
      for (const [i, id] of ['rm_a_t1', 'rm_a_t2'].entries()) list.push({ id, seq: 131 + i, no: 131 + i, room_id: 'rm_a', author_kind: 'user', author_id: 'usr_ann', author_name: 'ann', body: `reply ${i + 1}`, created_at: '2026-01-10T12:00:00Z', reply_to: '', thread_root: 'rm_a_m120' });
    });
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await page.evaluate(() => { const list = document.querySelector('#messages'); list.dispatchEvent(new WheelEvent('wheel', { bubbles: true })); list.scrollTop = 0; });
    await page.waitForFunction(() => document.querySelector('#messages > article:first-child')?.dataset.messageId === 'rm_a_m1'); await settle(page);
    await page.evaluate(() => { window.__open = window.__chat.openThread(window.__chat.messages.get('rm_a_m120')); }); await page.evaluate(() => window.__open); await settle(page);
    const place = () => page.evaluate(() => { const row = document.querySelector('[data-message-id=rm_a_m50]'); return { top: Math.round(row.getBoundingClientRect().top), scrollTop: Math.round(document.querySelector('#messages').scrollTop), thread: window.__chat.threadRoot?.id || null, threadShown: !document.querySelector('#thread-panel').hidden, rows: document.querySelectorAll('#messages > article.chat-msg').length }; });
    const before = await place();
    assert.deepEqual([before.thread, before.threadShown, before.rows], ['rm_a_m120', true, 132], 'scrolled up with every older page loaded and a thread open');
    await page.evaluate(() => {
      const list = window.__data.rooms.rm_a.messages;
      list.push({ id: 'rm_a_m134', seq: 133, no: 133, room_id: 'rm_a', author_kind: 'user', author_id: 'usr_ann', author_name: 'ann', body: 'while the socket was down', created_at: '2026-01-10T12:05:00Z', reply_to: '', thread_root: '' });
      list.push({ id: 'rm_a_t3', seq: 134, no: 134, room_id: 'rm_a', author_kind: 'user', author_id: 'usr_ann', author_name: 'ann', body: 'a reply while away', created_at: '2026-01-10T12:06:00Z', reply_to: '', thread_root: 'rm_a_m120' });
      list.find(message => message.id === 'rm_a_m60').reactions = [{ emoji: '🎉', member_kind: 'user', member_id: 'usr_ann', member_name: 'ann' }];
    });
    const opens = await count(page, 'GET', 'rooms/rm_a/messages\\?limit=');
    await page.evaluate(() => { window.__sync = window.__chat.syncInPlace(); }); await page.evaluate(() => window.__sync); await settle(page);
    const after = await place();
    assert.deepEqual([after.top, after.scrollTop, after.thread, after.threadShown], [before.top, before.scrollTop, 'rm_a_m120', true], 'the reader stays where they were, with the thread open');
    assert.equal(after.rows, 134, 'the messages that arrived meanwhile, replies included, are on the list');
    assert.equal(await page.evaluate(() => window.__chat.messages.has('rm_a_t3')), true, 'and the reply to the open thread is known');
    assert.deepEqual(await page.evaluate(() => [...document.querySelectorAll('[data-message-id=rm_a_m60] .reaction-pill')].map(node => [node.textContent, node.title, node.getAttribute('aria-pressed'), node.dataset.emoji])), [['🎉 1', 'ann', 'false', '🎉']], 'a reaction that changed meanwhile is shown');
    assert.equal(await count(page, 'GET', 'rooms/rm_a/messages\\?limit='), opens, 'the room was not opened again');
    // nothing changed: the same call changes nothing
    await page.evaluate(() => { window.__sync = window.__chat.syncInPlace(); }); await page.evaluate(() => window.__sync); await settle(page);
    assert.deepEqual(await place(), after, 'a catch-up with nothing new leaves the view alone');
    await page.close();
  }

  // Older messages: reaching the top asks for the page before the oldest row (50 at a time), puts it above without moving what the reader looks at, and
  // knows when there is no more.
  {
    const page = await mount();
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await page.evaluate(() => { window.__anchor = document.querySelector('[data-message-id=rm_a_m35]'); window.__list = document.querySelector('#messages'); window.__list.dispatchEvent(new WheelEvent('wheel', { bubbles: true })); window.__list.scrollTop = 0; window.__before = window.__anchor.getBoundingClientRect().top; });
    await page.waitForFunction(() => document.querySelector('#messages > article:first-child')?.dataset.messageId === 'rm_a_m1');
    await settle(page);
    assert.deepEqual(await page.evaluate(() => [window.__data.rooms.rm_a.messages.length, document.querySelectorAll('#messages > article.chat-msg').length, document.querySelector('#messages').dataset.hasOlder, Math.abs(window.__anchor.getBoundingClientRect().top - window.__before) < 3]), [130, 130, 'false', true], 'all 130 rows, nothing more behind');
    assert.equal(await count(page, 'GET', 'messages\\?before=31&limit=50'), 1);
    await page.close();
  }

  // A room opens on its newest 25 messages (fewer rows to build, style and lay out before the first paint), and the older ones follow as the list is
  // scrolled to the top, 50 at a time.
  {
    const page = await mount({ openPage: 0 });
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    const state = await page.evaluate(() => { const list = document.querySelector('#messages'); return { first: list.firstElementChild.dataset.messageId, last: list.lastElementChild.dataset.messageId, rows: list.querySelectorAll(':scope > article.chat-msg').length, atBottom: list.scrollHeight - list.scrollTop - list.clientHeight < 3, hasOlder: list.dataset.hasOlder }; });
    assert.deepEqual(state, { first: 'rm_a_m106', last: 'rm_a_m130', rows: 25, atBottom: true, hasOlder: 'true' });
    assert.equal(await count(page, 'GET', 'messages\\?limit=25'), 1);
    await page.evaluate(() => { window.__anchor = document.querySelector('[data-message-id=rm_a_m110]'); window.__list = document.querySelector('#messages'); window.__list.dispatchEvent(new WheelEvent('wheel', { bubbles: true })); window.__list.scrollTop = 0; window.__before = window.__anchor.getBoundingClientRect().top; });
    await page.waitForFunction(() => document.querySelector('#messages > article:first-child')?.dataset.messageId === 'rm_a_m56');
    await settle(page);
    assert.equal(await count(page, 'GET', 'messages\\?before=106&limit=50'), 1);
    assert.equal(await page.evaluate(() => Math.abs(window.__anchor.getBoundingClientRect().top - window.__before) < 3), true, 'what the reader looks at stayed put');
    // Each scroll to the top asks for the page before the oldest row: 106 -> 56 -> 6, and the last one is short, so nothing is behind it.
    for (const first of ['rm_a_m6', 'rm_a_m1']) {
      await page.evaluate(() => { window.__list.dispatchEvent(new WheelEvent('wheel', { bubbles: true })); window.__list.scrollTop = 0; });
      await page.waitForFunction(first => document.querySelector('#messages > article:first-child')?.dataset.messageId === first, {}, first);
      await settle(page);
    }
    assert.equal(await count(page, 'GET', 'messages\\?before=56&limit=50'), 1); assert.equal(await count(page, 'GET', 'messages\\?before=6&limit=50'), 1);
    assert.deepEqual(await page.evaluate(() => [document.querySelectorAll('#messages > article.chat-msg').length, document.querySelector('#messages').dataset.hasOlder]), [130, 'false'], 'all 130 rows, nothing more behind');
    await page.close();
  }

  // A message outside the first page (a link to it, a search hit, an inbox item) is still reachable: the page around it is read, shown as a history
  // window, and Back to latest returns to the newest page.
  {
    const page = await mount({ openPage: 0 });
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    assert.equal(await page.evaluate(() => [document.querySelectorAll('#messages > article.chat-msg').length, !!document.querySelector('[data-message-id=rm_a_m10]')]).then(JSON.stringify), JSON.stringify([25, false]), 'the first page is the newest 25 and does not hold message 10');
    await page.evaluate(() => window.__chat.jumpToMessage('rm_a_m10'));
    await page.waitForFunction(() => !!document.querySelector('[data-message-id=rm_a_m10]'), { timeout: 5000 });
    await settle(page);
    assert.equal(await count(page, 'GET', 'messages\\?around='), 1, 'the page around it was read');
    assert.deepEqual(await page.evaluate(() => [window.__chat.contextMode, document.querySelector('.back-to-latest:not(.thread-latest):not(.thread-new)').hidden]), [true, false], 'a history window, with Back to latest offered');
    await page.evaluate(() => document.querySelector('.back-to-latest:not(.thread-latest):not(.thread-new)').click());
    await page.waitForFunction(() => !!document.querySelector('[data-message-id=rm_a_m130]') && !document.querySelector('[data-message-id=rm_a_m10]'), { timeout: 5000 });
    await page.close();
  }

  // An older page still reading when the room changes or the chat is reset is dropped, and the next room can load its own older pages.
  for (const how of ['open', 'reset']) {
    const page = await mount({ rooms: { rm_a: 130, rm_b: 130 } });
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await hold(page, 'GET', 'rooms/rm_a/messages\\?before=');
    await page.evaluate(() => { { const reader = document.querySelector('#messages'); reader.dispatchEvent(new WheelEvent('wheel', { bubbles: true })); reader.scrollTop = 0; } });
    const held = await waitRequest(page, 'GET', 'rooms/rm_a/messages\\?before=');
    if (how === 'open') { await openRoom(page, 'rm_b'); await opened(page); await settle(page); } else { await page.evaluate(() => window.__chat.reset()); await openRoom(page, 'rm_b'); await opened(page); await settle(page); }
    await serve(page, held); await settle(page);
    assert.deepEqual(await ids(page).then(list => [list.length, list[0]]), [100, 'rm_b_m31'], `${how}: the old room's older page is not drawn`);
    await page.evaluate(() => { { const reader = document.querySelector('#messages'); reader.dispatchEvent(new WheelEvent('wheel', { bubbles: true })); reader.scrollTop = 0; } });
    await page.waitForFunction(() => document.querySelector('#messages > article:first-child')?.dataset.messageId === 'rm_b_m1', { timeout: 5000 }).catch(() => {});
    assert.equal(await count(page, 'GET', 'rooms/rm_b/messages\\?before='), 1, `${how}: the next room asks for its own older page`);
    await page.close();
  }
  // A failed automatic older-page load is not retried on its own: the short-list reschedule fires only after an
  // attempt that did not fail, so a persistent failure asks once, not once per frame. An explicit retry (a scroll to
  // the top) starts a request, clears the latch and loads the page.
  {
    const page = await mount({ rooms: { rm_a: 30 }, openPage: 5 });
    await hold(page, 'GET', 'rooms/rm_a/messages\\?before=');
    await openRoom(page, 'rm_a'); await opened(page);
    const held = await waitRequest(page, 'GET', 'rooms/rm_a/messages\\?before=');
    await answer(page, held, 500, { message: 'boom' }); await settle(page);
    await rootedEvaluate(page, () => new Promise(resolve => { let n = 0; const tick = () => { if (++n > 6) resolve(); else requestAnimationFrame(tick); }; requestAnimationFrame(tick); }));
    assert.deepEqual([await count(page, 'GET', 'messages\\?before='), await page.evaluate(() => [document.querySelector('#chat-error').textContent, window.__chat.olderStatus.hidden, window.__chat.store.hasMoreOlder, window.__chat.store.oldestSeq, window.__chat.store.loadingOlder, window.__chat.store.olderLoadFailed, document.querySelectorAll('#messages > article.chat-msg').length])], [1, ['boom', true, true, 26, false, true, 5]], 'a failed short-list load is not rescheduled while it fails');
    await release(page, 'rooms/rm_a/messages\\?before=');
    await page.evaluate(() => { window.__retry = window.__chat.loadOlder(); }); await page.evaluate(() => window.__retry); await settle(page);
    assert.deepEqual([await count(page, 'GET', 'messages\\?before='), await page.evaluate(() => [window.__chat.store.hasMoreOlder, window.__chat.store.olderLoadFailed, document.querySelectorAll('#messages > article.chat-msg').length, document.querySelector('#messages > article:first-child')?.dataset.messageId])], [2, [false, false, 30, 'rm_a_m1']], 'an explicit retry after a failure starts a request and loads the page');
    await page.close();
  }
  // The same short room with no failure fills itself exactly once on its own.
  {
    const page = await mount({ rooms: { rm_a: 30 }, openPage: 5 });
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    assert.deepEqual([await count(page, 'GET', 'messages\\?before='), await page.evaluate(() => [document.querySelectorAll('#messages > article.chat-msg').length, window.__chat.store.hasMoreOlder, window.__chat.store.olderLoadFailed])], [1, [30, false, false]], 'a short room fills itself once when the load succeeds');
    await page.close();
  }
  // Jumping to a message the list has not loaded asks for the page around it and shows a history window: the newest page is not on screen, the Back to
  // latest button is, and scrolling to the bottom pages forward until the live end is reached, which makes it the latest view again.
  {
    const page = await mount();
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await calls(page);
    await page.evaluate(() => window.__chat.jumpToMessage('rm_a_m10'));
    await settle(page);
    assert.deepEqual(await page.evaluate(() => [document.querySelectorAll('#messages > article.chat-msg').length, document.querySelector('#messages > article.chat-msg').dataset.messageId, document.querySelector('.back-to-latest:not(.thread-latest):not(.thread-new)').hidden, window.__chat.contextMode, document.querySelector('#messages').dataset.hasOlder, document.querySelector('[data-message-id=rm_a_m10] .chat-msg-bubble').classList.contains('message-flash') || document.querySelector('[data-message-id=rm_a_m10]').classList.contains('message-flash')]), [100, 'rm_a_m1', false, true, 'true', true]);
    assert.deepEqual(await calls(page), [], 'a window is not the latest view: nothing is marked read');
    await page.evaluate(() => { const list = document.querySelector('#messages'); list.scrollTop = list.scrollHeight; });
    await page.waitForFunction(() => window.__chat.contextMode === false, { timeout: 5000 });
    await settle(page);
    assert.deepEqual([await count(page, 'GET', 'messages\\?after=100&limit=50'), await ids(page).then(list => [list.length, list.at(-1)]), await calls(page)], [1, [130, 'rm_a_m130'], [['latest', 'rm_a']]], 'the last page makes it the latest view again, read once');
    assert.equal(await page.evaluate(() => document.querySelector('.back-to-latest:not(.thread-latest):not(.thread-new)').hidden), true);
    await page.close();
  }

  // Back to latest reloads the room's newest page; messages that arrive while a window is shown are counted on the button instead of drawn.
  // An idle notice keeps its row and number when a later stretch edits its body.
  {
    const page = await mount();
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await page.evaluate(() => {
      const notice = window.__data.rooms.rm_a.messages.at(-1);
      notice.author_kind = 'system'; notice.author_id = 'system';
      notice.body = 'worker idle since 10:30Z'; notice.edited_at = '2026-01-11T10:00:00Z';
      return window.__chat.syncInPlace();
    });
    await settle(page);
    assert.equal(await page.evaluate(() => document.querySelectorAll('[data-message-id=rm_a_m130]').length), 1);
    assert.match(await page.$eval('[data-message-id=rm_a_m130]', node => node.textContent), /idle since 10:30Z/);
    await page.close();
  }

  {
    const page = await mount();
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await page.evaluate(() => window.__chat.jumpToMessage('rm_a_m10')); await settle(page);
    await page.evaluate(() => { window.__data.rooms.rm_a.messages.push({ id: 'rm_a_m131', seq: 131, no: 131, room_id: 'rm_a', author_kind: 'user', author_id: 'usr_ann', author_name: 'ann', body: 'while away', created_at: '2026-01-10T12:00:00Z', reply_to: '', thread_root: '' }); return window.__chat.refreshMessages(); });
    await settle(page);
    assert.deepEqual(await page.evaluate(() => [document.querySelector('.back-to-latest:not(.thread-latest):not(.thread-new)').getAttribute('aria-label'), !!document.querySelector('[data-message-id=rm_a_m131]')]), ['Back to latest · 1 new', false]);
    await page.$eval('.back-to-latest:not(.thread-latest):not(.thread-new)', node => node.click());
    await page.waitForFunction(() => window.__chat.contextMode === false && !!document.querySelector('[data-message-id=rm_a_m131]'), { timeout: 5000 });
    assert.equal(await page.evaluate(() => document.querySelector('.back-to-latest:not(.thread-latest):not(.thread-new)').hidden), true);
    await page.close();
  }

  // A failed catch-up keeps the arrival count even when a concurrent live refresh rendered one of the missed messages
  // while the catch-up was failing: the room was not marked read in the meantime, so the message is still unseen and
  // the button must keep it counted (the load race behind the smoke's failed-catch-up assertion).
  {
    const page = await mount();
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await calls(page);
    await page.evaluate(() => window.__chat.jumpToMessage('rm_a_m10')); await settle(page);
    // The arrival is counted on the button while the history window is shown.
    await page.evaluate(() => { window.__data.rooms.rm_a.messages.push({ id: 'rm_a_m131', seq: 131, no: 131, room_id: 'rm_a', author_kind: 'user', author_id: 'usr_ann', author_name: 'ann', body: 'while away', created_at: '2026-01-10T12:00:00Z', reply_to: '', thread_root: '' }); return window.__chat.fetchMessage(); });
    await settle(page);
    assert.equal(await page.evaluate(() => document.querySelector('.back-to-latest:not(.thread-latest):not(.thread-new)').getAttribute('aria-label')), 'Back to latest · 1 new', 'the arrival is counted while the window is shown');
    // The last forward page is in flight when the window reaches the live end; its response was read before the
    // arrival existed, so the catch-up it triggers still has the arrival counted. The catch-up itself then fails.
    await hold(page, 'GET', 'rooms/rm_a/messages\\?after=\\d+&limit=50$');
    await page.evaluate(() => { const list = document.querySelector('#messages'); list.scrollTop = list.scrollHeight; });
    const held = await waitRequest(page, 'GET', 'rooms/rm_a/messages\\?after=\\d+&limit=50$');
    await hold(page, 'GET', 'rooms/rm_a/messages\\?after=\\d+&limit=100$');
    await page.evaluate(index => { const request = window.__requests[index]; request.answer(200, window.__data.rooms.rm_a.messages.filter(message => message.seq > 100 && message.seq < 131)); }, held);
    const catchup = await waitRequest(page, 'GET', 'rooms/rm_a/messages\\?after=\\d+&limit=100$');
    // While the failing catch-up is in flight, a live event's refresh gets through and renders the arrival.
    await page.evaluate(() => { window.__concurrent = window.__chat.refreshMessages(); });
    const concurrent = await waitRequest(page, 'GET', 'rooms/rm_a/messages\\?after=\\d+&limit=100$');
    await serve(page, concurrent);
    await settle(page);
    assert.equal(await page.evaluate(() => window.__chat.messages.has('rm_a_m131')), true, 'the concurrent refresh rendered the arrival during the catch-up');
    await answer(page, catchup, 500, { message: 'boom' });
    await settle(page);
    const afterFailure = await page.evaluate(() => ({ button: document.querySelector('.back-to-latest:not(.thread-latest):not(.thread-new)').getAttribute('aria-label'), reads: window.__calls.length }));
    assert.deepEqual(afterFailure, { button: 'Back to latest · 1 new', reads: 0 }, 'a failed catch-up lost the arrival count that a concurrent refresh had rendered, or marked the room read');
    await page.close();
  }

  // A forward page whose response already holds the arrival (the request reached the server after the message was
  // posted) renders it while the window is still shown: the room is not read meanwhile (holdRead in app.js keeps the
  // read at the window's end), so the message is still unseen and the button must keep it counted — also when the
  // catch-up that the short page then starts fails (the load race behind the smoke's failed-catch-up assertion).
  {
    const page = await mount();
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await calls(page);
    await page.evaluate(() => window.__chat.jumpToMessage('rm_a_m10')); await settle(page);
    await page.evaluate(() => { window.__data.rooms.rm_a.messages.push({ id: 'rm_a_m131', seq: 131, no: 131, room_id: 'rm_a', author_kind: 'user', author_id: 'usr_ann', author_name: 'ann', body: 'while away', created_at: '2026-01-10T12:00:00Z', reply_to: '', thread_root: '' }); return window.__chat.fetchMessage(); });
    await settle(page);
    assert.equal(await page.evaluate(() => document.querySelector('.back-to-latest:not(.thread-latest):not(.thread-new)').getAttribute('aria-label')), 'Back to latest · 1 new', 'the arrival is counted while the window is shown');
    await hold(page, 'GET', 'rooms/rm_a/messages\\?after=\\d+&limit=50$');
    await page.evaluate(() => { const list = document.querySelector('#messages'); list.scrollTop = list.scrollHeight; });
    const held = await waitRequest(page, 'GET', 'rooms/rm_a/messages\\?after=\\d+&limit=50$');
    await hold(page, 'GET', 'rooms/rm_a/messages\\?after=\\d+&limit=100$');
    await page.evaluate(index => { const request = window.__requests[index]; request.answer(200, window.__data.rooms.rm_a.messages.filter(message => message.seq > 100)); }, held);
    const catchup = await waitRequest(page, 'GET', 'rooms/rm_a/messages\\?after=\\d+&limit=100$');
    await settle(page);
    assert.equal(await page.evaluate(() => !!document.querySelector('[data-message-id=rm_a_m131]')), true, 'the forward page rendered the arrival');
    await answer(page, catchup, 500, { message: 'boom' });
    await settle(page);
    const afterFailure = await page.evaluate(() => ({ button: document.querySelector('.back-to-latest:not(.thread-latest):not(.thread-new)').getAttribute('aria-label'), reads: window.__calls.length }));
    assert.deepEqual(afterFailure, { button: 'Back to latest · 1 new', reads: 0 }, 'a failed catch-up lost the arrival its forward page had rendered, or marked the room read');
    await page.close();
  }

  // The same forward page, and the catch-up then succeeds: everything after the window's end is rendered and the room
  // is marked read up to the newest message, so the kept count goes for good here and nothing stale is left for a
  // window opened later.
  {
    const page = await mount();
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await calls(page);
    await page.evaluate(() => window.__chat.jumpToMessage('rm_a_m10')); await settle(page);
    await page.evaluate(() => { window.__data.rooms.rm_a.messages.push({ id: 'rm_a_m131', seq: 131, no: 131, room_id: 'rm_a', author_kind: 'user', author_id: 'usr_ann', author_name: 'ann', body: 'while away', created_at: '2026-01-10T12:00:00Z', reply_to: '', thread_root: '' }); return window.__chat.fetchMessage(); });
    await settle(page);
    assert.equal(await page.evaluate(() => document.querySelector('.back-to-latest:not(.thread-latest):not(.thread-new)').getAttribute('aria-label')), 'Back to latest · 1 new', 'the arrival is counted while the window is shown');
    await hold(page, 'GET', 'rooms/rm_a/messages\\?after=\\d+&limit=50$');
    await hold(page, 'GET', 'rooms/rm_a/messages\\?after=\\d+&limit=100$');
    await page.evaluate(() => { const list = document.querySelector('#messages'); list.scrollTop = list.scrollHeight; });
    const held = await waitRequest(page, 'GET', 'rooms/rm_a/messages\\?after=\\d+&limit=50$');
    await page.evaluate(index => { const request = window.__requests[index]; request.answer(200, window.__data.rooms.rm_a.messages.filter(message => message.seq > 100)); }, held);
    const catchup = await waitRequest(page, 'GET', 'rooms/rm_a/messages\\?after=\\d+&limit=100$');
    await serve(page, catchup);
    await settle(page);
    assert.deepEqual(await page.evaluate(() => [window.__chat.contextMode, window.__chat.missedIDs.size, document.querySelector('.back-to-latest:not(.thread-latest):not(.thread-new)').hidden, window.__calls.length]), [false, 0, true, 1], 'the successful catch-up marked the room read and cleared the count the paged render had kept');
    await page.close();
  }

  // A jump or a forward page still reading when the room changes or the chat is reset changes nothing in the room that was opened since.
  for (const how of ['open', 'reset']) {
    const page = await mount();
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await hold(page, 'GET', 'rooms/rm_a/messages\\?around=');
    await page.evaluate(() => { window.__jumping = window.__chat.jumpToMessage('rm_a_m10'); });
    const held = await waitRequest(page, 'GET', 'rooms/rm_a/messages\\?around=');
    if (how === 'open') await openRoom(page, 'rm_b'); else { await page.evaluate(() => window.__chat.reset()); await openRoom(page, 'rm_b'); }
    await opened(page); await settle(page); await calls(page);
    await serve(page, held); await page.evaluate(() => window.__jumping); await settle(page);
    assert.deepEqual(await page.evaluate(() => [window.__chat.contextMode, document.querySelectorAll('#messages > article.chat-msg').length, document.querySelector('.back-to-latest:not(.thread-latest):not(.thread-new)').hidden, document.querySelector('#chat-error').textContent]), [false, 5, true, ''], `${how}: a late jump leaves the new room alone`);
    await page.close();
  }

  // A forward page of a history window still reading when the room changes or the chat is reset changes nothing in the room opened since, leaves no window
  // behind and starts no read of its own (no catch-up of the live end).
  for (const how of ['open', 'reset']) {
    const page = await mount();
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await page.evaluate(() => window.__chat.jumpToMessage('rm_a_m10')); await settle(page);
    await hold(page, 'GET', 'rooms/rm_a/messages\\?after=100');
    await page.evaluate(() => { const list = document.querySelector('#messages'); list.scrollTop = list.scrollHeight; });
    const held = await waitRequest(page, 'GET', 'rooms/rm_a/messages\\?after=100');
    if (how === 'open') { await openRoom(page, 'rm_b'); await opened(page); } else { await page.evaluate(() => window.__chat.reset()); await openRoom(page, 'rm_b'); await opened(page); }
    await settle(page); await calls(page);
    const reads = await page.evaluate(() => window.__requests.length);
    await serve(page, held); await settle(page); await settle(page);
    assert.deepEqual([await ids(page).then(list => list.length), await page.evaluate(() => [window.__chat.contextMode, window.__chat.catchingUp, document.querySelector('.back-to-latest:not(.thread-latest):not(.thread-new)').hidden, document.querySelector('#chat-error').textContent]), await calls(page), await page.evaluate(() => window.__requests.length) - reads], [5, [false, false, true, ''], [], 0], `${how}: a late forward page changes nothing and starts no read`);
    await page.close();
  }

  // A number is looked up on the server; a message of another room opens that room on it, but not once the reader has moved on.
  {
    const page = await mount({ rooms: { rm_a: 5, rm_b: 5, rm_c: 5 } });
    await page.evaluate(() => { for (const message of window.__data.rooms.rm_b.messages) message.no += 1000; });
    await openRoom(page, 'rm_a'); await opened(page); await settle(page); await calls(page);
    await page.evaluate(() => window.__chat.jumpToMessage(1003));
    await settle(page);
    assert.deepEqual(await calls(page), [['openMessage', 'rm_b_m3']], 'a message of another room opens that room');
    await page.close();
  }

  // A lookup answered after the reader has moved on to another room, or after a reset, opens nothing.
  {
    const page = await mount({ rooms: { rm_a: 5, rm_b: 5, rm_c: 5 } });
    await page.evaluate(() => { for (const message of window.__data.rooms.rm_b.messages) message.no += 1000; });
    await openRoom(page, 'rm_a'); await opened(page); await settle(page); await calls(page);
    await hold(page, 'GET', 'message-numbers/');
    await page.evaluate(() => { window.__jumping = window.__chat.jumpToMessage(1004); });
    const held = await waitRequest(page, 'GET', 'message-numbers/1004');
    await openRoom(page, 'rm_c'); await opened(page); await settle(page); await calls(page);
    await serve(page, held); await page.evaluate(() => window.__jumping); await settle(page);
    assert.deepEqual(await calls(page), [], 'a lookup answered after the reader moved on opens nothing');
    await page.evaluate(() => { window.__jumping = window.__chat.jumpToMessage(9999); });
    const missing = await waitRequest(page, 'GET', 'message-numbers/9999');
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await serve(page, missing); await page.evaluate(() => window.__jumping); await settle(page);
    assert.equal(await page.evaluate(() => document.querySelector('#chat-error').textContent), '', 'nor does a lookup that failed write its error into the new room');
    await page.close();
    const reset = await mount({ rooms: { rm_a: 5, rm_b: 5 } });
    await reset.evaluate(() => { for (const message of window.__data.rooms.rm_b.messages) message.no += 1000; });
    await openRoom(reset, 'rm_a'); await opened(reset); await settle(reset); await calls(reset);
    await hold(reset, 'GET', 'message-numbers/');
    await reset.evaluate(() => { window.__jumping = window.__chat.jumpToMessage(1004); });
    const second = await waitRequest(reset, 'GET', 'message-numbers/1004');
    await reset.evaluate(() => window.__chat.reset());
    await serve(reset, second); await reset.evaluate(() => window.__jumping); await settle(reset);
    assert.deepEqual(await calls(reset), [], 'nor after a reset');
    await reset.close();
  }

  const typeDraft = (page, text) => page.evaluate(text => { const draft = document.querySelector('#composer textarea[name=body]'); draft.value = text; draft.dispatchEvent(new Event('input', { bubbles: true })); }, text);
  const draftText = page => page.evaluate(() => document.querySelector('#composer textarea[name=body]').value);
  const submit = page => page.evaluate(() => { window.__sending = window.__chat.send(); });
  const noticeText = page => page.evaluate(() => document.querySelector('.composer-notice')?.textContent || '');
  const posts = page => page.evaluate(() => window.__requests.filter(request => request.method === 'POST' && /\/messages$/.test(request.path)).map(request => request.body));
  const file = (page, name, size = 5) => page.evaluate((name, size) => new File(['x'.repeat(size)], name, { type: 'text/plain' }) && null, name, size);
  const addFile = (page, name = 'a.txt', size = 5) => page.evaluate((name, size) => { window.__adding = window.__chat.addFiles([new File(['x'.repeat(size)], name, { type: 'text/plain' })]); }, name, size);
  const pending = page => page.evaluate(() => [...document.querySelectorAll('#pending-attachments .attachment-pending-item')].map(node => node.querySelector('.attachment-pending-name, .attachment-pending-status').textContent.trim()));

  // The thread beside the room (UX review F1-F4): the composer toolbar stays one row in the narrowed column, the thread's composer offers the same attach and
  // emoji controls (with files sent along with the reply), a reply looks like a message in the room (the bubble, bold not link blue), and a system line keeps its
  // time on its own line.
  {
    const page = await mount({ openPage: 100 });
    await page.evaluate(() => {
      const list = window.__data.rooms.rm_a.messages;
      list.find(message => message.id === 'rm_a_m120').body = 'room **bold** text';
      list.push({ id: 'rm_a_t1', seq: 131, no: 131, room_id: 'rm_a', author_kind: 'user', author_id: 'usr_me', author_name: 'me', body: 'reply **bold** text', created_at: '2026-01-10T12:00:00Z', reply_to: 'rm_a_m120', thread_root: 'rm_a_m120' });
      list.push({ id: 'rm_a_sys', seq: 132, no: 132, room_id: 'rm_a', author_kind: 'system', author_id: '', author_name: 'system', body: 'hana joined as worker; spawned per role default: claude/docker/claude-sonnet-5-5 and a good deal more words to make it wrap', created_at: '2026-01-10T12:01:00Z', reply_to: '', thread_root: '' });
    });
    await page.setViewport({ width: 1100, height: 900 });
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await page.evaluate(() => { window.__open = window.__chat.openThread(window.__chat.messages.get('rm_a_m120')); }); await page.evaluate(() => window.__open); await settle(page);
    // F1: one row of tools, however narrow the column.
    assert.deepEqual(await page.evaluate(() => [...document.querySelectorAll('.composer-toolbar')].filter(bar => bar.offsetParent).map(bar => { const tops = new Set([...bar.querySelectorAll('.composer-format')].map(button => Math.round(button.getBoundingClientRect().top))); return [bar.closest('form').id, tops.size]; })),
      [['composer', 1], ['thread-composer', 1]], 'the toolbar is one row in both composers with the thread open');
    await page.setViewport({ width: 800, height: 900 }); await settle(page);
    assert.equal(await page.evaluate(() => { const tops = new Set([...document.querySelectorAll('#composer .composer-format')].map(button => Math.round(button.getBoundingClientRect().top))); return tops.size; }), 1, 'and still one row in a narrower column (it scrolls)');
    await page.setViewport({ width: 1100, height: 900 }); await settle(page);
    // F2: the thread's toolbar carries attach and emoji, as the room's does.
    assert.deepEqual(await page.evaluate(() => ['#composer', '#thread-composer'].map(form => [...document.querySelectorAll(`${form} .composer-toolbar > .attachment-picker-btn`)].map(node => node.getAttribute('aria-label')))), [['Attach files', 'Insert emoji'], ['Attach files', 'Insert emoji']], 'attach and emoji in both toolbars');
    await page.evaluate(() => { document.querySelector('#thread-composer textarea').focus(); });
    await page.click('#thread-emoji-button'); await page.waitForSelector('.emoji-picker');
    assert.equal(await page.evaluate(() => document.querySelector('#thread-emoji-button').getAttribute('aria-expanded')), 'true', 'the emoji button of the thread opens the picker');
    await page.keyboard.press('Escape');
    await page.evaluate(() => window.__chat.insertEmoji('🎉', document.querySelector('#thread-composer textarea'))); await settle(page);
    assert.equal(await page.evaluate(() => /\p{Extended_Pictographic}/u.test(document.querySelector('#thread-composer textarea').value)), true, 'an emoji picked from the thread goes into the reply');
    await page.evaluate(() => { const draft = document.querySelector('#thread-composer textarea'); draft.value = ''; draft.dispatchEvent(new Event('input', { bubbles: true })); });
    await page.evaluate(() => { window.__adding = window.__chat.store.addThreadFiles([new File(['x'.repeat(5)], 'note.txt', { type: 'text/plain' })]); }); await page.evaluate(() => window.__adding); await settle(page);
    assert.deepEqual(await page.evaluate(() => [...document.querySelectorAll('#thread-pending-attachments .attachment-pending-item')].map(node => node.textContent.trim())).then(list => list.length), 1, 'a file picked in the thread waits under it');
    assert.equal(await page.evaluate(() => document.querySelectorAll('#pending-attachments .attachment-pending-item').length), 0, 'and is not the room composer\'s');
    await page.evaluate(() => document.querySelector('#thread-composer').requestSubmit()); await settle(page);
    assert.deepEqual((await page.evaluate(() => window.__posted)).at(-1), { body: '', reply_to: 'rm_a_m120', attachments: ['att_1'] }, 'a reply of only a file is sent in the thread with it');
    assert.equal(await page.evaluate(() => document.querySelectorAll('#thread-pending-attachments .attachment-pending-item').length), 0, 'the strip empties');
    await page.evaluate(() => { window.__adding = window.__chat.store.addThreadFiles([new File(['y'], 'gone.txt', { type: 'text/plain' })]); }); await page.evaluate(() => window.__adding); await settle(page);
    await page.evaluate(() => window.__chat.closeThread()); await settle(page);
    assert.equal(await count(page, 'DELETE', '/attachments/att_2$'), 1, 'closing the thread drops its waiting file');
    // F3: a reply is drawn like a room message: the same bubble (own messages green), bold in the text colour.
    await page.evaluate(() => { window.__open = window.__chat.openThread(window.__chat.messages.get('rm_a_m120')); }); await page.evaluate(() => window.__open); await settle(page);
    assert.deepEqual(await page.evaluate(() => {
      const style = (node, props) => props.map(prop => getComputedStyle(node)[prop]);
      const reply = document.querySelector('#thread-messages .thread-entry[data-message-id=rm_a_t1]'), room = document.querySelector('#messages [data-message-id=rm_a_t1]'); // the same message, as a row of the room
      return { sameBubble: JSON.stringify(style(reply.querySelector('.chat-msg-bubble'), ['borderTopWidth', 'borderTopStyle', 'borderRadius', 'backgroundColor'])) === JSON.stringify(style(room.querySelector('.chat-msg-bubble'), ['borderTopWidth', 'borderTopStyle', 'borderRadius', 'backgroundColor'])),
        bold: getComputedStyle(reply.querySelector('.chat-msg-body strong')).color === getComputedStyle(room.querySelector('.chat-msg-body strong')).color, name: getComputedStyle(reply.querySelector('.chat-msg-from-name')).color === getComputedStyle(room.querySelector('.chat-msg-from-name')).color };
    }), { sameBubble: true, bold: true, name: true }, 'a reply in the panel has the bubble, the bold and the name colour of the same message in the room');
    // The thread's title is in the room header's row (the icons end before the thread, the close button is at the panel's right edge), and a reply has the same toolbar as a room message.
    assert.deepEqual(await page.evaluate(() => { const head = document.querySelector('.chat > header').getBoundingClientRect(), title = document.querySelector('#thread-panel > header h2').getBoundingClientRect(), close = document.querySelector('#close-thread').getBoundingClientRect(), thread = document.querySelector('#thread-panel').getBoundingClientRect(), last = [...document.querySelectorAll('.chat > header button')].filter(node => node.offsetParent).map(node => node.getBoundingClientRect().right).reduce((a, b) => Math.max(a, b), 0);
      return { sameRow: Math.abs(title.top + title.height / 2 - (head.top + head.height / 2)) <= 2, closeAtRightEdge: close.left >= title.right && thread.right - close.right >= 0 && thread.right - close.right <= 16, iconsBeforeThread: last <= thread.left + 1 }; }),
      { sameRow: true, closeAtRightEdge: true, iconsBeforeThread: true }, 'the thread header is in the room header row, with the close button after the title');
    await hover(page, '#thread-messages .thread-entry[data-message-id=rm_a_t1] .chat-msg-bubble'); await settle(page); await new Promise(resolve => setTimeout(resolve, 500));
    assert.deepEqual(await page.evaluate(() => { const bar = document.querySelector('#thread-messages [data-message-id=rm_a_t1] .message-actions'); return { shown: getComputedStyle(bar).opacity, labels: [...bar.querySelectorAll('button')].filter(b => !b.closest('[hidden]') && !b.classList.contains('message-actions-wake')).map(b => b.getAttribute('aria-label') || b.title) }; }).then(x => ({ shown: x.shown, hasReact: x.labels.some(l => /react/i.test(l)), hasCopy: x.labels.some(l => /copy/i.test(l)), hasMore: x.labels.some(l => /more/i.test(l)), hasReply: x.labels.some(l => /^reply to/i.test(l)), noThread: !x.labels.some(l => /thread/i.test(l)) })),
      { shown: '1', hasReact: true, hasCopy: false, hasMore: true, hasReply: false, noThread: true }, 'a reply in the thread has the message toolbar (react, ⋮ with the copies behind it; no reply or thread button, a send answers the last message)');
    // A plain send from the panel answers the conversation's last message (no chip, no thread_root sent).
    // What a send answers: the conversation's last message that is not the viewer's own.
    const lastEntry = await rootedEvaluate(page, async () => { const { currentUser } = await import('/js/api.js'); return window.__chat.store.threadEntries.findLast(message => !(message.author_kind === 'user' && message.author_id === currentUser)).id; });
    await page.evaluate(() => { window.__chat.threadDraft.value = 'to the last one'; return window.__chat.sendThread(); }); await settle(page);
    assert.deepEqual([await page.evaluate(() => window.__posted.at(-1)), await page.evaluate(() => !document.querySelector('#thread-reply-chip'))], [{ body: 'to the last one', reply_to: lastEntry }, true], 'a send from the panel answers the last message of the conversation');
    await page.evaluate(() => { window.__chat.threadDraft.value = 'and again'; return window.__chat.sendThread(); }); await settle(page);
    assert.equal((await page.evaluate(() => window.__posted.at(-1))).reply_to, lastEntry, 'a second send in a row answers the same message: the last one is now its own');
    // The panel is the room's rows and composer in another container: the same row gap, header and name size, composer inset, and a clear button centred
    // in its box, in a plain theme and a high-contrast one, at a desktop and a phone width.
    for (const [theme, width] of [['', 1280], ['high-contrast-dark', 1280], ['', 390], ['high-contrast-dark', 390]]) {
      await page.setViewport({ width, height: 900 }); await settle(page);
      const shared = await page.evaluate(theme => {
        if (theme) document.documentElement.dataset.theme = theme; else delete document.documentElement.dataset.theme;
        const cs = (node, prop) => getComputedStyle(node)[prop];
        // Row styles are compared as computed CSS (the container's gap and padding, the row's padding, header and name size): this page's list has no height to lay rows out in.
        const rows = (selector, container) => { const row = [...document.querySelectorAll(selector)].find(node => node.querySelector('.chat-msg-header')); if (!row) throw new Error(`${selector}: no row with a header`); const box = document.querySelector(container); return { gap: cs(box, 'rowGap'), box: cs(box, 'padding'), top: cs(row, 'paddingTop'), border: cs(row, 'borderBottomWidth'), header: cs(row.querySelector('.chat-msg-header'), 'fontSize'), name: cs(row.querySelector('.chat-msg-from-name'), 'fontSize'), margin: cs(row.querySelector('.chat-msg-header'), 'marginBottom') }; };
        const bar = selector => { const node = document.querySelector(selector); return [cs(node, 'paddingLeft'), cs(node, 'paddingTop'), cs(node, 'borderTopWidth')]; };
        window.__chat.setReply(window.__chat.messages.get('rm_a_m120'));
        const clear = document.querySelector('#cancel-reply'), glyph = clear.querySelector('.icon-mask'), box = clear.getBoundingClientRect(), mark = glyph.getBoundingClientRect();
        const centre = [Math.abs(mark.left + mark.width / 2 - (box.left + box.width / 2)), Math.abs(mark.top + mark.height / 2 - (box.top + box.height / 2))];
        window.__chat.setReply(null);
        return { list: rows('#messages > .chat-msg', '#messages'), panel: rows('#thread-messages > .thread-entry', '#thread-messages'), bars: [bar('.chat > .send-bar'), bar('#thread-panel > .send-bar')], centre };
      }, theme);
      assert.deepEqual(shared.panel, shared.list, `panel rows have the room's gap, padding and header and name size (${theme || 'plain'}, ${width}px)`);
      assert.deepEqual(shared.bars[1], shared.bars[0], `the panel's composer bar has the room's padding and border (${theme || 'plain'}, ${width}px)`);
      assert.ok(shared.centre.every(offset => offset <= 1), `the reply chip's clear glyph is centred in its button: ${shared.centre} (${theme || 'plain'}, ${width}px)`);
    }
    await page.setViewport({ width: 1280, height: 900 }); await page.evaluate(() => { delete document.documentElement.dataset.theme; }); await settle(page);
    // The relative time carries the absolute date as a tooltip (the app's bubble, not the native title), and keeps it through the live refresh.
    {
      const tipOf = async () => { await page.hover('[data-message-id=rm_a_sys] .chat-msg-time'); await page.waitForSelector('.time-tip', { timeout: 3000 }); const text = await page.$eval('.time-tip', node => node.textContent); await page.mouse.move(0, 0); await page.waitForFunction(() => !document.querySelector('.time-tip')); return text; };
      const expected = await page.$eval('[data-message-id=rm_a_sys] .chat-msg-time', node => new Intl.DateTimeFormat(undefined, { year: 'numeric', month: 'short', day: 'numeric', hour: 'numeric', minute: '2-digit', second: '2-digit', timeZoneName: 'short' }).format(new Date(node.dateTime)));
      assert.equal(await page.$eval('[data-message-id=rm_a_sys] .chat-msg-time', node => node.title), '', 'no native title on a message time');
      assert.equal(await tipOf(), expected, 'a message time shows its absolute date in the tooltip');
      await page.$eval('[data-message-id=rm_a_sys] .chat-msg-time', async node => { const { refreshRelativeTimes } = await import('/js/time.js'); refreshRelativeTimes(node.parentElement); });
      assert.equal(await tipOf(), expected, 'the tooltip is still there after the relative time refreshed');
    }
    // F4: the time of a system line stays beside its text.
    assert.deepEqual(await page.evaluate(() => { const row = document.querySelector('[data-message-id=rm_a_sys] .chat-msg-system-row'), body = row.firstElementChild, stamp = row.querySelector('.chat-msg-time'); const b = body.getBoundingClientRect(), s = stamp.getBoundingClientRect(); return { sideBySide: s.left >= b.right - 1 && s.top < b.bottom, nowrap: getComputedStyle(row).flexWrap }; }), { sideBySide: true, nowrap: 'nowrap' }, 'the time of a system line is beside its text, not alone on a line below');
    // Seen-by markers sit at the column's right edge whatever they follow: one on a centred system line lines up with one on someone else's message
    // (the strips are added the way read-receipts.js adds them, as the row's last child), and the system line's own content is centred in the column.
    assert.deepEqual(await page.evaluate(() => {
      const strip = node => { const div = document.createElement('div'); div.className = 'message-receipts'; div.setAttribute('role', 'group'); const avatar = document.createElement('span'); avatar.className = 'receipt-avatar'; avatar.textContent = 'MA'; div.append(avatar); node.append(div); return avatar; };
      const system = document.querySelector('#messages [data-message-id=rm_a_sys]'), other = [...document.querySelectorAll('#messages > .chat-msg:not(.self):not(.chat-msg-system)')].at(-1);
      // A short line is the case that showed it: a long one wraps across the whole column anyway.
      const text = system.querySelector('.chat-msg-system-row').firstElementChild, words = text.textContent; text.textContent = 'ian looks offline';
      const onSystem = strip(system).getBoundingClientRect(), onOther = strip(other).getBoundingClientRect();
      const list = document.querySelector('#messages'), cs = getComputedStyle(list), box = list.getBoundingClientRect(), row = system.querySelector('.chat-msg-system-row'), rowBox = row.getBoundingClientRect();
      const parts = [...row.children].map(node => node.getBoundingClientRect()).filter(part => part.width > 0);
      const left = Math.min(...parts.map(part => part.left)), right = Math.max(...parts.map(part => part.right));
      document.querySelectorAll('#messages .message-receipts').forEach(node => node.remove()); text.textContent = words;
      return { sameRight: Math.abs(onSystem.right - onOther.right) <= 1, rowLeft: Math.abs(rowBox.left - (box.left + parseFloat(cs.paddingLeft))) <= 2, centred: Math.abs((left + right) / 2 - (rowBox.left + rowBox.right) / 2) <= 2, style: getComputedStyle(row).fontStyle };
    }), { sameRight: true, rowLeft: true, centred: true, style: 'normal' }, 'a receipt after a system line is right-aligned with the ones after other messages, and the line itself is a centred non-italic line');
    // The action toolbar sits at the top-right corner of the message for every message: every message sits on the left, so the corner is free
    // of the sender line. The toolbar anchors to the bubble, so this holds in the thread panel and the room alike.
    assert.deepEqual(await page.evaluate(() => {
      const root = document.querySelector('#thread-messages [data-message-id=rm_a_t1]');
      const bubble = root.querySelector('.chat-msg-bubble').getBoundingClientRect(), bar = root.querySelector('.message-actions').getBoundingClientRect();
      return { atTopRight: Math.abs(bar.right - (bubble.right - 6)) < 2 && bar.top < bubble.top && bar.bottom > bubble.top };
    }), { atTopRight: true }, 'an own message keeps its toolbar at the top-right corner of the message too');
    // Every message sits on the left (the only layout now): an own message spans the column like everyone else's, so the top right of each one
    // is free for the toolbar, and the seen-by strip keeps its bottom-right place under the viewer's own message, its right edge the message
    // row's right edge.
    await page.evaluate(() => { window.__data.rooms.rm_a.messages.push({ id: 'rm_a_own', seq: 200, no: 200, room_id: 'rm_a', author_kind: 'user', author_id: 'usr_me', author_name: 'me', body: 'mine alone', created_at: '2026-01-10T12:09:00Z', reply_to: '', thread_root: '' }); return window.__chat.refreshMessages(); }); await settle(page);
    const layoutOf = () => page.evaluate(() => { const row = document.querySelector('#messages [data-message-id=rm_a_own]'); return { align: getComputedStyle(row).alignSelf, width: getComputedStyle(row).maxWidth }; });
    assert.deepEqual(await layoutOf(), { align: 'stretch', width: 'none' }, 'an own message spans the column like everyone else\'s');
    const headerLeft = () => page.evaluate(() => { const own = document.querySelector('#messages [data-message-id=rm_a_own] .chat-msg-header'); const other = [...document.querySelectorAll('#messages > .chat-msg:not(.self):not(.chat-msg-system) .chat-msg-header')].at(-1); return own && other ? Math.round(own.getBoundingClientRect().left - other.getBoundingClientRect().left) : null; });
    assert.equal(await headerLeft(), 0, 'an own message\'s header starts where other people\'s do');
    assert.equal(flexEdge(await page.evaluate(() => getComputedStyle(document.querySelector('#messages [data-message-id=rm_a_own] .chat-msg-header')).justifyContent)), 'flex-start', 'an own header lays out left, in the shared order');
    assert.equal(await page.evaluate(() => getComputedStyle(document.querySelector('#messages [data-message-id=rm_a_own] .chat-msg-bubble')).alignSelf), 'auto', 'the own bubble is not pushed right inside the full-width row');
    assert.equal(flexEdge(await page.evaluate(() => getComputedStyle(document.querySelector('#thread-messages [data-message-id=rm_a_t1] > .chat-msg-bubble')).alignSelf)), 'flex-start', 'nothing is centred or pushed right in the thread panel either: its own bubble goes left');
    assert.deepEqual(await page.evaluate(() => {
      const own = document.querySelector('#messages [data-message-id=rm_a_own]');
      const strip = document.createElement('div'); strip.className = 'message-receipts'; strip.setAttribute('role', 'group');
      const avatar = document.createElement('span'); avatar.className = 'receipt-avatar'; avatar.textContent = 'QU'; strip.append(avatar); own.append(strip);
      const justify = getComputedStyle(strip).justifyContent;
      const stripBox = strip.getBoundingClientRect(), ownBox = own.getBoundingClientRect();
      strip.remove();
      return { atRight: Math.abs(stripBox.right - ownBox.right) < 2, justify };
    }).then(out => ({ ...out, justify: flexEdge(out.justify) })), { atRight: true, justify: 'flex-end' }, 'the receipts strip under an own message is right-aligned with its right edge');
    // The needs-attention marker is the app's bell icon mask with its tooltip and accessible name, never an emoji character.
    await page.evaluate(() => { window.__data.rooms.rm_a.messages.push({ id: 'rm_a_att', seq: 201, no: 201, room_id: 'rm_a', author_kind: 'user', author_id: 'usr_me', author_name: 'me', body: 'needs you', created_at: '2026-01-10T12:10:00Z', needs_attention: true, reply_to: '', thread_root: '' }); return window.__chat.refreshMessages(); }); await settle(page);
    const attentionMark = await page.$eval('#messages [data-message-id=rm_a_att] .chat-msg-attention-icon', node => { const mask = node.querySelector('.icon-mask.icon-mask-bell[aria-hidden="true"]'); return { icon: !!mask, size: mask ? Math.round(mask.getBoundingClientRect().width) : 0, title: node.title, name: node.getAttribute('aria-label'), emoji: node.textContent.includes('\u{1F514}') }; });
    assert.deepEqual(attentionMark, { icon: true, size: 11, title: 'Needs human attention', name: 'Needs human attention', emoji: false }, 'the attention marker is the bell icon mask at its 11px size with its tooltip and name, no emoji text');
    await page.evaluate(() => document.documentElement.setAttribute('data-theme', 'high-contrast-dark'));
    assert.equal(await page.evaluate(() => getComputedStyle(document.querySelector('#messages [data-message-id=rm_a_att] .chat-msg-attention-icon')).color), await page.evaluate(() => getComputedStyle(document.body).color), 'in high contrast the attention bell reads in the page\'s text colour');
    await page.evaluate(() => document.documentElement.removeAttribute('data-theme'));
    await page.close();
  }

  // Memory notices render their app link inline in the short row and the long dialog; a malformed address stays plain text,
  // and following a link closes the dialog before the app routes it. Screenshots cover desktop and phone.
  {
    const shots = path.join(__dirname, '..', '.aimebu', 'memory-notice-shots');
    fs.mkdirSync(shots, { recursive: true });
    for (const [name, viewport] of [['desktop', { width: 1280, height: 900 }], ['phone', { width: 390, height: 844 }]]) {
      const page = await mount({ viewport });
      await page.evaluate(() => window.__data.rooms.rm_a.messages.push(
        { id: 'rm_a_mem_short', seq: 131, no: 131, room_id: 'rm_a', author_kind: 'system', author_id: 'system', body: '@zoe updated project memory: [record](aimebu:memory:project:prj_a:knw_1:2); no approval needed', created_at: '2026-01-10T12:01:00Z' },
        { id: 'rm_a_mem_legacy', seq: 132, no: 132, room_id: 'rm_a', author_kind: 'system', author_id: 'system', body: '@zoe updated project memory: [old record](aimebu:memory:project:prj_a:knw_3); no approval needed', created_at: '2026-01-10T12:01:30Z' },
        { id: 'rm_a_mem_long', seq: 133, no: 133, room_id: 'rm_a', author_kind: 'system', author_id: 'system', body: '@zoe updated project memory: [record](aimebu:memory:project:prj_a:knw_1:2)\n\nSecond line **bold** and [bad](aimebu:memory:project:../../x:knw_2:1).', created_at: '2026-01-10T12:02:00Z' }));
      await openRoom(page, 'rm_a'); await opened(page); await settle(page);
      const short = await page.$eval('[data-message-id=rm_a_mem_short] .chat-msg-body', body => {
        const links = [...body.querySelectorAll('a')];
        return { links: links.map(link => [link.className, link.getAttribute('href'), link.textContent, link.getAttribute('target')]), bold: !!body.querySelector('strong') };
      });
      assert.deepEqual(short, { links: [['app-ref', '#aimebu:memory:project:prj_a:knw_1:2', 'record', null]], bold: false }, `${name}: the short memory notice renders its app link inline with the revision`);
      assert.deepEqual(await page.$eval('[data-message-id=rm_a_mem_legacy] .chat-msg-body', body => [...body.querySelectorAll('a')].map(link => [link.className, link.getAttribute('href'), link.textContent])), [['app-ref', '#aimebu:memory:project:prj_a:knw_3', 'old record']], `${name}: an old notice without a revision keeps its link`);
      await page.evaluate(() => { window.__appRefs = []; window.__chat.onOpenAppRef = ref => window.__appRefs.push(ref); });
      await page.$eval('[data-message-id=rm_a_mem_short] a.app-ref', node => node.click());
      assert.deepEqual(await page.evaluate(() => window.__appRefs), ['aimebu:memory:project:prj_a:knw_1:2'], `${name}: clicking the inline notice link routes the revision`);
      await page.$eval('[data-message-id=rm_a_mem_long] .system-popup-link', node => node.click());
      assert.deepEqual(await page.$eval('[data-message-id=rm_a_mem_long] dialog .system-message-dialog-body', body => ({
        links: [...body.querySelectorAll('a')].map(link => [link.className, link.getAttribute('href'), link.textContent]),
        bold: body.querySelector('strong')?.textContent,
        text: body.textContent,
      })), { links: [['app-ref', '#aimebu:memory:project:prj_a:knw_1:2', 'record']], bold: 'bold', text: '@zoe updated project memory: recordSecond line bold and bad.' }, `${name}: the long notice renders Markdown and app links; a malformed address stays plain text`);
      await page.evaluate(() => { window.__appRefs = []; window.__chat.onOpenAppRef = ref => window.__appRefs.push([ref, document.querySelector('[data-message-id=rm_a_mem_long] dialog').open]); });
      await page.$eval('[data-message-id=rm_a_mem_long] dialog a.app-ref', node => node.click());
      assert.deepEqual(await page.evaluate(() => window.__appRefs), [['aimebu:memory:project:prj_a:knw_1:2', false]], `${name}: following a notice app link closes the dialog before routing`);
      await page.$eval('[data-message-id=rm_a_mem_long] .system-popup-link', node => node.click());
      await page.focus('[data-message-id=rm_a_mem_long] dialog a.app-ref');
      await page.keyboard.press('Enter');
      assert.deepEqual(await page.evaluate(() => window.__appRefs.at(-1)), ['aimebu:memory:project:prj_a:knw_1:2', false], `${name}: keyboard activation closes the dialog before routing`);
      assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1), true, `${name}: the notice layout fits the viewport`);
      await page.screenshot({ path: path.join(shots, `${name}.png`) });
      await page.close();
    }
  }

  // Long system notices show one line and open a readable, copyable Markdown dialog.
  {
    const page = await mount();
    await page.evaluate(() => window.__data.rooms.rm_a.messages.push(
      { id: 'rm_a_long_system', seq: 131, no: 131, room_id: 'rm_a', author_kind: 'system', author_id: 'system', body: 'The team flow changed.\n\n## Instructions\n- **Review** the task with @tess. See #42.\n\n```text\nHand off active work.\n```\n\nSee #room_rmb for the notes.', entities: [{ id: 'room_rmb', name: 'Second room', kind: 'room' }], created_at: '2026-01-10T12:01:00Z' },
      { id: 'rm_a_recovery_handoff', seq: 132, no: 132, room_id: 'rm_a', author_kind: 'system', author_id: 'system', body: 'Recovery handed to the lead for agent @tess in room #room_rmb: lost (exit code 137).', entities: [{ id: 'room_rmb', name: 'Second room', kind: 'room' }], created_at: '2026-01-10T12:02:00Z' },
      { id: 'rm_a_recovery_resolved', seq: 133, no: 133, room_id: 'rm_a', author_kind: 'system', author_id: 'system', body: 'Recovery resolved by the lead: resume', created_at: '2026-01-10T12:03:00Z' },
      { id: 'rm_a_ask_withdrawn', seq: 134, no: 134, room_id: 'rm_a', author_kind: 'system', author_id: 'system', body: '@agt_tess withdrew a question', created_at: '2026-01-10T12:04:00Z' }));
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    assert.match(await page.$eval('[data-message-id=rm_a_recovery_handoff]', row => row.textContent), /Recovery handed to the lead/);
    assert.deepEqual(await page.$eval('[data-message-id=rm_a_recovery_handoff]', row => {
      const link = row.querySelector('a.room-ref');
      return [row.textContent.includes('agent @tess in room #'), link?.tagName, link?.textContent, link?.getAttribute('href')];
    }), [true, 'A', '#Second room', '#room_rmb'], 'a short recovery notice renders its room reference as a link and keeps the mention name');
    assert.match(await page.$eval('[data-message-id=rm_a_recovery_resolved]', row => row.textContent), /Recovery resolved by the lead: resume/);
    assert.match(await page.$eval('[data-message-id=rm_a_ask_withdrawn]', row => row.textContent), /withdrew a question/);
    assert.equal(await page.$eval('#messages', room => room.textContent.includes('inb_')), false, 'a withdrawal notice does not expose an Inbox ID');
    await page.evaluate(() => window.__chat.setAgents([{ id: 'agt_tess', slug: 'tess', name: 'tess', project_id: 'prj_a', room_id: 'rm_a', status: 'online' }])); await settle(page);
    assert.deepEqual(await page.$eval('[data-message-id=rm_a_long_system]', row => {
      const button = row.querySelector('.system-popup-link'), preview = row.querySelector('.system-notice-preview');
      const glyph = button.querySelector('.icon-mask.icon-mask-chevron-right[aria-hidden="true"]');
      return [preview.textContent, button.tagName, button.title, button.getAttribute('aria-label'), button.textContent, !!glyph, getComputedStyle(button).borderWidth, getComputedStyle(button).paddingTop, !!row.querySelector('.system-popup-show'), row.querySelector('dialog').open];
    }), ['The team flow changed.', 'BUTTON', 'Show the whole notice', 'Show the whole notice', '', true, '0px', '0px', false, false], 'the trigger is the quiet icon button with its tooltip and name, no button frame');
    // The icon button opens the same dialog from the keyboard: focus it, press Enter; Escape closes it again.
    await page.$eval('[data-message-id=rm_a_long_system] .system-popup-link', node => node.focus());
    await page.keyboard.press('Enter');
    assert.equal(await page.$eval('[data-message-id=rm_a_long_system]', row => row.querySelector('dialog').open), true, 'the keyboard opens the notice dialog too');
    await page.keyboard.press('Escape');
    assert.equal(await page.$eval('[data-message-id=rm_a_long_system]', row => row.querySelector('dialog').open), false, 'Escape closes the notice dialog again');
    await page.$eval('[data-message-id=rm_a_long_system] .system-popup-link', node => node.click());
    assert.deepEqual(await page.$eval('[data-message-id=rm_a_long_system]', row => {
      const dialog = row.querySelector('dialog'), body = dialog.querySelector('.system-message-dialog-body');
      return [dialog.open, body.querySelector('h2')?.textContent, body.querySelector('li strong')?.textContent, body.querySelector('pre code')?.textContent, body.querySelector('.mention[role=button]')?.textContent, getComputedStyle(body).textAlign];
    }), [true, 'Instructions', 'Review', 'Hand off active work.', '@tess', 'left']);
    assert.deepEqual(await page.$eval('[data-message-id=rm_a_long_system] dialog .system-message-dialog-body', body => {
      const link = body.querySelector('a.room-ref');
      return [link?.textContent, link?.getAttribute('href')];
    }), ['#Second room', '#room_rmb'], 'the long notice dialog renders its room reference as a link too');
    // The dialog is in the top layer, so it is centred in the window whatever the list around it is: the list is a size container (for the toolbar's query), and a
    // container's layout containment must not become the dialog's containing block, with the list scrolled to its end or not.
    for (const atEnd of [false, true]) {
      await page.evaluate(end => { const list = document.querySelector('#messages'); list.scrollTop = end ? list.scrollHeight : 0; }, atEnd);
      assert.deepEqual(await page.evaluate(() => { const box = document.querySelector('[data-message-id=rm_a_long_system] dialog').getBoundingClientRect(); return [Math.abs(box.left + box.width / 2 - innerWidth / 2) < 2, box.top >= 0, box.bottom <= innerHeight, box.width > 200]; }), [true, true, true, true], `the open notice dialog is centred in the window (list scrolled ${atEnd ? 'to its end' : 'to its start'})`);
    }
    await page.evaluate(() => window.__chat.setRaw(true)); await settle(page);
    assert.deepEqual(await page.$eval('[data-message-id=rm_a_long_system] dialog .system-message-dialog-body', body => [body.classList.contains('md-rendered'), body.textContent.includes('## Instructions'), !!body.querySelector('h2'), !!body.querySelector('.mention'), getComputedStyle(body).whiteSpace]),
      [false, true, false, false, 'pre-wrap'], 'raw mode preserves source line breaks in the open dialog');
    await page.evaluate(() => window.__chat.setRaw(false)); await settle(page);
    assert.equal(await page.$eval('[data-message-id=rm_a_long_system] dialog .system-message-dialog-body', body => body.querySelector('.mention[role=button]')?.textContent), '@tess', 'rendered mode restores mentions');
    await page.evaluate(() => { window.__chat.openMention = text => { window.__mentionFromDialog = [text, document.querySelector('[data-message-id=rm_a_long_system] dialog').open]; }; });
    await page.$eval('[data-message-id=rm_a_long_system] dialog .mention[role=button]', node => node.click());
    assert.deepEqual(await page.evaluate(() => window.__mentionFromDialog), ['@tess', false], 'opening a mentioned profile closes the dialog first');
    await page.$eval('[data-message-id=rm_a_long_system] .system-popup-link', node => node.click());
    await page.evaluate(() => { window.__mentionFromDialog = null; });
    await page.focus('[data-message-id=rm_a_long_system] dialog .mention[role=button]');
    await page.keyboard.press('Enter');
    assert.deepEqual(await page.evaluate(() => window.__mentionFromDialog), ['@tess', false], 'keyboard activation closes the dialog before opening a mentioned profile');
    await page.$eval('[data-message-id=rm_a_long_system] .system-popup-link', node => node.click());
    await page.evaluate(() => { window.__copiedSystemMessage = ''; navigator.clipboard.writeText = async value => { window.__copiedSystemMessage = value; }; });
    await page.$eval('[data-message-id=rm_a_long_system] dialog header button:first-of-type', node => node.click());
    assert.match(await page.evaluate(() => window.__copiedSystemMessage), /## Instructions/, 'Copy keeps the message source');
    await page.evaluate(() => { window.__chat.jumpToMessage = no => { window.__jumpFromDialog = [no, document.querySelector('[data-message-id=rm_a_long_system] dialog').open]; }; });
    await page.$eval('[data-message-id=rm_a_long_system] dialog a.msg-ref', node => node.click());
    assert.deepEqual(await page.evaluate(() => window.__jumpFromDialog), [42, false], 'message references close the dialog before navigating');
    assert.deepEqual(await page.evaluate(() => {
      const refs = [];
      window.__chat.onOpenAppRef = ref => refs.push(ref);
      const link = document.createElement('a'); document.body.append(link);
      for (const ref of ['aimebu:memory:project:prj_a:knw_1', 'aimebu:memory:project:prj_a:knw_1:2', 'aimebu:inbox:inb_1']) {
        link.href = `#${ref}`;
        const click = new MouseEvent('click', { bubbles: true, cancelable: true });
        link.dispatchEvent(click);
        if (!click.defaultPrevented) throw new Error('an app link navigated the browser');
      }
      link.remove();
      return refs;
    }), ['aimebu:memory:project:prj_a:knw_1', 'aimebu:memory:project:prj_a:knw_1:2', 'aimebu:inbox:inb_1'], 'memory and Inbox links are routed within the app');
    if (process.env.A13_ROOM_REF_CASE !== 'error') {
      await page.evaluate(() => {
        window.__seed('room_rmb', 1);
        window.__roomRefCalls = [];
        window.__chat.onOpenRoomRef = id => { window.__roomRefCalls.push(id); return window.__chat.open({ id, project_id: 'prj_b', title: 'Second room', kind: 'task', lifecycle: 'open', member_count: 0 }); };
      });
      await page.$eval('[data-message-id=rm_a_long_system] dialog a.room-ref', node => {
        const allowed = [];
        for (const options of [{ metaKey: true }, { ctrlKey: true }, { shiftKey: true }, { altKey: true }, { button: 1 }]) {
          const event = new MouseEvent('click', { bubbles: true, cancelable: true, ...options });
          node.dispatchEvent(event); allowed.push(!event.defaultPrevented);
        }
        window.__defaultRoomRefClicks = allowed;
      });
      await page.$eval('[data-message-id=rm_a_long_system] dialog a.room-ref', node => node.click());
      await page.waitForFunction(() => window.__chat.room?.id === 'room_rmb' && document.querySelector('#messages [data-message-id=room_rmb_m1]'));
      assert.deepEqual(await page.evaluate(() => [window.__chat.room.id, document.querySelector('#room-title').textContent, window.__roomRefCalls, window.__defaultRoomRefClicks]), ['room_rmb', 'Second room', ['room_rmb'], [true, true, true, true, true]], 'a room reference opens another project through room navigation while modified and middle clicks keep the browser default');
    }
    await page.close();
  }

  // A stale link still invokes room navigation, which can show a readable error without leaving the old room.
  if (process.env.A13_ROOM_REF_CASE !== 'success') {
    const page = await mount({ rooms: { rm_a: 1 } });
    await page.evaluate(() => {
      window.__data.rooms.rm_a.messages[0].body = 'See #room_gone';
      window.__data.rooms.rm_a.messages[0].entities = [{ id: 'room_gone', name: 'Gone room', kind: 'room' }];
      window.__chat.onOpenRoomRef = async id => {
        const response = await fetch(`/api/rooms/${id}/messages?limit=100`);
        if (!response.ok) window.__chat.say('That room could not be opened. Try again.');
      };
    });
    await openRoom(page, 'rm_a'); await opened(page);
    await page.$eval('[data-message-id=rm_a_m1] a.room-ref', node => node.click());
    await page.waitForFunction(() => document.querySelector('#chat-error').textContent.includes('could not be opened'));
    assert.deepEqual(await page.evaluate(() => [window.__chat.room.id, document.querySelector('#chat-error').textContent]), ['rm_a', 'That room could not be opened. Try again.'], 'an inaccessible room reference reports an error and keeps the shown room');
    await page.close();
  }

  // A long notice's one-line preview renders its room references too (the handover and settled lines carry them): the raw #room_<id>
  // token never shows, a room the reader may name links to it, a room it may not name renders as #private-room, and an id no
  // entity names — also in a body with no entities at all — renders as #unknown-room.
  {
    const page = await mount();
    await page.evaluate(() => window.__data.rooms.rm_a.messages.push(
      { id: 'rm_a_long_refs', seq: 135, no: 135, room_id: 'rm_a', author_kind: 'system', author_id: 'system', body: 'Agent @tess in room #room_rmb sent a final answer that could not be delivered, and a held-reply resend note did not settle it. Reason: it was not one valid JSON answer object (malformed JSON, an unknown or misplaced field, or text around the object). Item ID: inb_01LONG.', entities: [{ id: 'room_rmb', name: 'Second room', kind: 'room' }], created_at: '2026-01-10T12:05:00Z' },
      { id: 'rm_a_long_secret', seq: 136, no: 136, room_id: 'rm_a', author_kind: 'system', author_id: 'system', body: 'Agent @tess in room #room_rmc sent a final answer that could not be delivered, and a held-reply resend note did not settle it. Reason: the reply was held for another reason entirely, one long enough to make this notice take the popup path instead of the short row.', entities: [{ id: 'room_rmc', kind: 'room' }], created_at: '2026-01-10T12:06:00Z' },
      { id: 'rm_a_long_unknown', seq: 137, no: 137, room_id: 'rm_a', author_kind: 'system', author_id: 'system', body: 'Agent @tess in room #room_rmd sent a final answer that could not be delivered, and a held-reply resend note did not settle it. Reason: the room it named is gone.', entities: [], created_at: '2026-01-10T12:07:00Z' },
      { id: 'rm_a_long_mixed', seq: 138, no: 138, room_id: 'rm_a', author_kind: 'system', author_id: 'system', body: 'Agent @tess in room #room_rmb and #room_rme sent a final answer that could not be delivered, and a held-reply resend note did not settle it. Reason: one of the rooms it named is gone.', entities: [{ id: 'room_rmb', name: 'Second room', kind: 'room' }], created_at: '2026-01-10T12:08:00Z' }));
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    assert.deepEqual(await page.evaluate(ids => ids.map(id => {
      const preview = document.querySelector(`[data-message-id=${id}] .system-notice-preview`);
      const link = preview.querySelector('a.room-ref'), plain = preview.querySelector('span.room-ref-plain');
      return [preview.textContent.includes('#room_'), link?.getAttribute('href') || null, link?.textContent || null, plain?.textContent || null];
    }), ['rm_a_long_refs', 'rm_a_long_secret', 'rm_a_long_unknown', 'rm_a_long_mixed']), [[false, '#room_rmb', '#Second room', null], [false, null, null, '#private-room'], [false, null, null, '#unknown-room'], [false, '#room_rmb', '#Second room', '#unknown-room']], 'a long notice preview renders its room references, named as links, unnamed as #private-room and unknown as #unknown-room');
    await page.close();
  }

  // A model switch handoff opens the same formatted dialog.
  {
    const page = await mount();
    await page.evaluate(() => window.__data.rooms.rm_a.messages.push(
      { id: 'rm_a_switch', seq: 131, no: 131, room_id: 'rm_a', author_kind: 'system', author_id: 'system', body: '@agt_01RAW Switch handoff (written).\nCurrent task: **review** the patch.', created_at: '2026-01-10T12:01:00Z', switch_handoff: { agent_slug: 'gus', old_tool: 'claude', old_model: 'claude-opus-5-5', new_tool: 'claude', new_model: 'claude-sonnet-5-5', source: 'written' } },
      { id: 'rm_a_switch_old', seq: 132, no: 132, room_id: 'rm_a', author_kind: 'system', author_id: 'system', body: '@agt_01OLD Switch handoff (written).\nCurrent task: review.', created_at: '2026-01-10T12:02:00Z' },
      { id: 'rm_a_other', seq: 133, no: 133, room_id: 'rm_a', author_kind: 'system', author_id: 'system', body: '@agt_01OLD please read the notice.', created_at: '2026-01-10T12:03:00Z' }));
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    assert.deepEqual(await page.$eval('[data-message-id=rm_a_switch]', row => [row.querySelector('dialog').open, row.querySelector('.system-notice-preview').textContent, row.querySelector('.system-popup-show').textContent]),
      [false, 'Switch handoff: gus · claude-opus-5-5 → claude-sonnet-5-5 (written by the agent)', 'Show']);
    await page.$eval('[data-message-id=rm_a_switch] .system-popup-show', node => node.click());
    assert.deepEqual(await page.$eval('[data-message-id=rm_a_switch]', row => [row.querySelector('dialog').open, row.querySelector('.system-message-dialog-body strong')?.textContent, getComputedStyle(row.querySelector('.system-message-dialog-body')).textAlign]),
      [true, 'review', 'left'], 'the handoff dialog uses left-aligned Markdown');
    assert.deepEqual(await page.evaluate(() => ['rm_a_switch_old', 'rm_a_other'].map(id => document.querySelector(`[data-message-id=${id}] .chat-msg-system-row`).textContent.includes('@agt_01OLD'))),
      [false, true], 'legacy handoffs lose the routing prefix while ordinary system messages keep their body');
    await page.close();
  }

  // A system note that carries a server-written human `summary` shows people that (the stop notice's with its link as a real anchor);
  // the agent-facing body stays whole behind the disclosure, and a link that is not a server-relative path renders as no link.
  {
    const page = await mount();
    const rows = [
      ['rm_a_sum_held', 'Your final answer was held in message out_01JX8P2Q; use dm_agent to contact the absent agent or retry with force:true.', 'Held: mentioned an agent outside this room', null],
      ['rm_a_sum_stop', 'ian stopped gus (agent agt_gus). Its last turn was turn_01JQ in room rm_b. [Worker output](/api/rooms/rm_a/agents/agt_gus/output).', 'ian stopped gus', '/api/rooms/rm_a/agents/agt_gus/output'],
      ['rm_a_sum_link_bad_scheme', 'ian stopped gus (agent agt_gus). Its last turn was turn_01JQ in room rm_b. [Worker output](/api/rooms/rm_a/agents/agt_gus/output).', 'ian stopped gus', '//evil.example/x'],
      ['rm_a_sum_link_bad_url', 'ian stopped gus (agent agt_gus). Its last turn was turn_01JQ in room rm_b. [Worker output](/api/rooms/rm_a/agents/agt_gus/output).', 'ian stopped gus', 'https://evil.example/x']];
    await page.evaluate(items => {
      for (const [index, [id, body, summary, link]] of items.entries()) window.__data.rooms.rm_a.messages.push({ id, seq: 131 + index, no: 131 + index, room_id: 'rm_a', author_kind: 'system', author_id: 'system', body, summary, summary_link: link, created_at: '2026-01-10T12:01:00Z' });
    }, rows);
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    assert.deepEqual(await page.evaluate(ids => ids.map(id => {
      const row = document.querySelector(`[data-message-id=${id}]`), dialog = row.querySelector('dialog'), preview = row.querySelector('.system-notice-preview'), anchor = preview.querySelector('a');
      return [preview.textContent, getComputedStyle(dialog).display, dialog.open, row.querySelector('.system-popup-link')?.textContent, anchor?.getAttribute('href') || null, anchor?.textContent || null];
    }), rows.map(([id]) => id)), rows.map(([, , summary, link]) => [link && link.startsWith('/') && !link.startsWith('//') ? `${summary} Worker output` : summary, 'none', false, '', link && link.startsWith('/') && !link.startsWith('//') ? link : null, link && link.startsWith('/') && !link.startsWith('//') ? 'Worker output' : null]),
      'a summary shows with its server-relative link only, the body collapsed; a foreign link renders no anchor');
    assert.deepEqual(await page.evaluate(id => {
      const row = document.querySelector(`[data-message-id=${id}]`);
      row.querySelector('.system-popup-link').click();
      const dialog = row.querySelector('dialog');
      return [dialog.open, dialog.querySelector('.system-message-dialog-body').textContent];
    }, 'rm_a_sum_held'), [true, 'Your final answer was held in message out_01JX8P2Q; use dm_agent to contact the absent agent or retry with force:true.'], 'the opened disclosure shows the note body unchanged');
    // The row's "Worker output" anchor reads in the theme's link colour, not the browser's default blue or visited purple, in the default
    // dark theme and a high-contrast one; the probe carries the token itself, so the comparison is against var(--accent) as drawn.
    for (const theme of [null, 'high-contrast-light']) {
      await page.evaluate(name => { if (name) document.documentElement.dataset.theme = name; else delete document.documentElement.dataset.theme; }, theme);
      const [linkColor, accent] = await page.evaluate(() => {
        const anchor = document.querySelector('[data-message-id=rm_a_sum_stop] .system-notice-preview a');
        const probe = document.createElement('span'); probe.style.color = 'var(--accent)'; document.body.append(probe);
        const accentColor = getComputedStyle(probe).color; probe.remove();
        return [getComputedStyle(anchor).color, accentColor];
      });
      assert.equal(linkColor, accent, `the row's Worker output link is the theme's accent in the ${theme || 'default dark'} theme`);
    }
    await page.evaluate(() => { delete document.documentElement.dataset.theme; });
    await page.close();
  }

  // A "Worker output" link — the stop notice's summary anchor, and the same address drawn as Markdown in a recovery note's body — opens the
  // in-app agent log dialog (the members panel's) for the room and agent the link names, and never moves the window: aimebu-app-mac has no
  // back button, so a navigation to the raw API page traps the person. A modified click is intercepted too.
  {
    const page = await mount();
    await page.evaluate(() => {
      window.__data.rooms.rm_a.messages.push(
        { id: 'rm_a_wo_stop', seq: 131, no: 131, room_id: 'rm_a', author_kind: 'system', author_id: 'system', body: 'ian stopped gus (agent agt_gus). Its last turn was turn_01JQ in room rm_b. [Worker output](/api/rooms/rm_b/agents/agt_gus/output).', summary: 'ian stopped gus', summary_link: '/api/rooms/rm_b/agents/agt_gus/output', created_at: '2026-01-10T12:01:00Z' },
        { id: 'rm_a_wo_recovery', seq: 132, no: 132, room_id: 'rm_a', author_kind: 'system', author_id: 'system', body: 'Recovery handed to the lead for agent @agt_w8 in room #room_rmb: lost (exit code 137). Evidence: none at all. [Worker output](/api/rooms/rm_a/agents/agt_w8/output). Item ID: rec_01.', entities: [{ id: 'room_rmb', name: 'Second room', kind: 'room' }], created_at: '2026-01-10T12:02:00Z' });
      window.__locationBefore = location.href;
    });
    // app.js constructs the members panel at boot; the test mounts it the same way so the delegated listener and the log dialog exist.
    await rootedEvaluate(page, async () => {
      const { AgentsPanel } = await import('/js/pages/agents/page.js');
      const { HttpAgentSource } = await import('/js/agent-source.js');
      window.__agents = new AgentsPanel(new HttpAgentSource(), () => {}, () => {}, () => {}, () => {});
      window.__agents.projectRole = () => 'owner';
    });
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    // The stop notice's row anchor: the dialog opens over the panel and the read goes to the room the link names (not the shown room).
    await hold(page, 'GET', '/agents/agt_gus/output');
    await page.$eval('[data-message-id=rm_a_wo_stop] .system-notice-preview a', node => node.click());
    const held = await find(page, 'GET', '/api/rooms/rm_b/agents/agt_gus/output');
    assert.ok(held >= 0, 'the row link reads the output of the room and agent it names');
    assert.deepEqual(await page.evaluate(() => [location.href === window.__locationBefore, document.querySelector('#agent-log-dialog').open, window.__agents.logRoom]), [true, true, 'rm_b'], 'the row link opens the log dialog without navigating, for the linked room');
    await answer(page, held, 200, { text: '2026-01-10T12:00:00Z assistant hello from the log\n' }); await settle(page);
    await page.waitForFunction(() => document.querySelector('#agent-log-title')?.textContent, {}, undefined);
    assert.deepEqual(await page.evaluate(() => [document.querySelector('#agent-log-title').textContent, document.querySelector('.agent-log-text').textContent.includes('hello from the log')]),
      ['Logs · agt_gus', true], 'the dialog shows the agent the link names and its log text');
    // A modified click is intercepted as well (a new tab would trap the window the same way).
    const ctrl = await page.$eval('[data-message-id=rm_a_wo_stop] .system-notice-preview a', node => {
      const event = new MouseEvent('click', { bubbles: true, cancelable: true, ctrlKey: true });
      node.dispatchEvent(event);
      return [event.defaultPrevented, document.querySelector('#agent-log-dialog').open];
    });
    assert.deepEqual(ctrl, [true, true], 'a ctrl-click on the row link is intercepted and still opens the dialog');
    // The same address as Markdown in a recovery note's body, inside the opened disclosure.
    await page.$eval('[data-message-id=rm_a_wo_recovery] .system-popup-link', node => node.click());
    await hold(page, 'GET', '/agents/agt_w8/output');
    await page.$eval('[data-message-id=rm_a_wo_recovery] dialog .system-message-dialog-body a[href$="/output"]', node => node.click());
    const held2 = await find(page, 'GET', '/api/rooms/rm_a/agents/agt_w8/output');
    assert.ok(held2 >= 0, 'the markdown link in the note body reads the output of the room and agent it names');
    assert.deepEqual(await page.evaluate(() => [location.href === window.__locationBefore, document.querySelector('#agent-log-dialog').open, window.__agents.logRoom]), [true, true, 'rm_a'], 'the body link opens the log dialog without navigating');
    await answer(page, held2, 403, { message: 'no' }); await settle(page);
    assert.match(await page.$eval('.agent-log-status', node => node.textContent), /Only the project owner or an admin/, 'a person who may not read the output sees the dialog\'s refusal');
    await page.close();
  }

  // A canonical send response is visible immediately; a later read may improve an earlier copy, but an older copy cannot undo it.
  {
    const page = await mount();
    await page.evaluate(() => { window.__mentionResponse = true; });
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await typeDraft(page, '@harbor and @ivy please read'); await submit(page); await page.evaluate(() => window.__sending); await settle(page);
    assert.equal((await posts(page)).at(-1).body, '@harbor and @ivy please read', 'the composer sends readable mention names');
    const body = () => page.$eval('[data-message-id=rm_a_m131] .chat-msg-body', node => node.textContent);
    assert.equal(await body(), '@harbor and @ivy please read', 'the sent message shows names without a reload');
    await page.evaluate(() => {
      const store = window.__chat.store, first = store.messages.get('rm_a_m131');
      store.add({ ...first, body: '@agt_harbor and @usr_ivy please read' });
    });
    assert.equal(await body(), '@harbor and @ivy please read', 'an older raw copy does not replace the displayed names');
    await page.evaluate(() => {
      const store = window.__chat.store, first = store.messages.get('rm_a_m131');
      store.add({ ...first, body: '@harbor and @ivy please read again', edited_at: '2026-01-10T12:00:00Z' });
    });
    assert.equal(await body(), '@harbor and @ivy please read again', 'a newer server copy replaces the row');
    await page.evaluate(() => {
      const store = window.__chat.store, first = store.messages.get('rm_a_m131');
      store.add({ ...first, body: '@harbor and @ivy please read', edited_at: '2026-01-10T11:00:00Z' });
    });
    assert.equal(await body(), '@harbor and @ivy please read again', 'an older edit cannot overwrite the newer copy');
    await page.close();
  }
  // Sending: the text goes to the open room and the draft empties, the reply chip goes, the message is drawn at the bottom; a failure keeps the draft and
  // says why in the composer.
  {
    const page = await mount();
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await typeDraft(page, 'hello there'); await submit(page); await page.evaluate(() => window.__sending); await settle(page);
    assert.deepEqual([await posts(page), await draftText(page), await ids(page).then(list => list.at(-1)), await page.evaluate(() => { const list = document.querySelector('#messages'); return list.scrollHeight - list.scrollTop - list.clientHeight < 2; })], [[{ body: 'hello there', attachments: [] }], '', 'rm_a_m131', true]);
    // Your own message carries your name like anyone's, not "You" (the bubble is still the own-message one): in the list, in the quote of a reply to it, and in the chip.
    assert.deepEqual(await page.evaluate(() => { const own = document.querySelector('#messages > article.chat-msg:last-of-type'); return [own.classList.contains('self'), own.querySelector('.chat-msg-from-name').textContent.trim()]; }), [true, 'me'], 'an own message is named by its author, not "You"');
    await page.evaluate(() => { const own = window.__chat.messages.get('rm_a_m131'); window.__chat.setReply(own); });
    assert.equal(await page.evaluate(() => document.querySelector('#reply-chip-jump').textContent.startsWith('Replying to me: ')), true, 'the chip names you by your name');
    await page.evaluate(() => { const message = window.__chat.messages.get('rm_a_m120'); window.__chat.setReply(message); });
    assert.deepEqual(await page.evaluate(() => [document.querySelector('#reply-chip').hidden, document.querySelector('#reply-chip-jump').textContent]), [false, 'Replying to ann: rm_a message 120']);
    await typeDraft(page, 'a reply'); await submit(page); await page.evaluate(() => window.__sending); await settle(page);
    assert.deepEqual([(await posts(page)).at(-1), await page.evaluate(() => document.querySelector('#reply-chip').hidden), await page.evaluate(() => document.querySelector('[data-message-id=rm_a_m132] .quote')?.textContent)], [{ body: 'a reply', attachments: [], reply_to: 'rm_a_m120' }, true, '↪ #120 ann: rm_a message 120']);
    await typeDraft(page, '   '); await submit(page); await page.evaluate(() => window.__sending); await settle(page);
    assert.equal((await posts(page)).length, 2, 'an empty draft is not sent');
    await page.evaluate(() => { window.__respond0 = window.__respond; window.__holds.push({ method: 'POST', re: '/messages$' }); });
    await typeDraft(page, 'will fail'); await submit(page);
    await answer(page, await waitRequest(page, 'POST', '/messages$'), 500, { message: 'The room is read-only.' });
    await page.evaluate(() => window.__sending); await settle(page);
    assert.deepEqual([await draftText(page), await noticeText(page)], ['will fail', 'The room is read-only.'], 'a failure keeps the draft and says why');
    await page.close();
  }

  // Quote reply in the real composer (quote-popover.js -> Chat.quoteInto): the excerpt lands at the rich editor's
  // caret, the reply chip names its message, and the escaped mention and #N stay literal in the sent Markdown and in
  // the rendered blockquote of the sent reply (as .md-escaped spans), which carries reply_to like any reply.
  {
    const page = await mount();
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await page.waitForSelector('#composer .ProseMirror');
    await page.focus('#composer .ProseMirror');
    await page.keyboard.type('before after');
    const quoted = await rootedEvaluate(page, async () => {
      const { quoteExcerpt } = await import('/js/quote-reply.js');
      const chat = window.__chat, excerpt = quoteExcerpt('@ann see #12');
      chat.formatting.input.setSelectionRange(7, 7);
      const ok = chat.quoteInto(chat.messages.get('rm_a_m120'), excerpt);
      return {
        ok, excerpt,
        draft: document.querySelector('#composer textarea[name=body]').value,
        start: chat.formatting.input.selectionStart,
        end: chat.formatting.input.selectionEnd,
        focused: chat.formatting.input.hasFocus(),
        editorText: chat.formatting.editor.view.state.doc.textContent,
        chip: [document.querySelector('#reply-chip').hidden, document.querySelector('#reply-chip-jump').textContent],
      };
    });
    const expectedDraft = 'before \n> \\@ann see \\#12\nafter';
    const expectedCaret = expectedDraft.indexOf('after');
    assert.equal(quoted.ok, true, 'quoteInto accepts the excerpt in the rich composer');
    assert.equal(quoted.excerpt, '> \\@ann see \\#12', 'the quote escapes the mention and the # of #N');
    assert.equal(quoted.draft, expectedDraft, 'the blockquote is inserted at the rich editor caret, with its lines around it');
    assert.deepEqual([quoted.start, quoted.end], [expectedCaret, expectedCaret], 'the caret sits after the inserted quote, where the drafted words resume');
    assert.equal(quoted.focused, true, 'the rich editor keeps the focus');
    assert.ok(quoted.editorText.includes('\\@ann'), 'the editor document keeps the backslash escape of the mention');
    assert.ok(quoted.editorText.includes('\\#12'), 'the editor document keeps the backslash escape of the #');
    assert.deepEqual(quoted.chip, [false, 'Replying to ann: rm_a message 120'], 'the reply chip names the quoted message');
    await submit(page); await page.evaluate(() => window.__sending); await settle(page);
    assert.deepEqual((await posts(page)).at(-1), { body: expectedDraft, attachments: [], reply_to: 'rm_a_m120' }, 'the send carries the quoted Markdown and the reply target');
    const sent = await page.evaluate(() => {
      const body = document.querySelector('[data-message-id=rm_a_m131] .chat-msg-body');
      return {
        text: body?.querySelector('blockquote')?.textContent,
        refs: body?.querySelectorAll('blockquote a, blockquote .entity-ref, blockquote .mention').length,
        escaped: [...body.querySelectorAll('blockquote .md-escaped')].map(span => span.textContent),
        quote: document.querySelector('[data-message-id=rm_a_m131] .quote')?.textContent,
        chipHidden: document.querySelector('#reply-chip').hidden,
      };
    });
    assert.deepEqual(sent, { text: '@ann see #12', refs: 0, escaped: ['@', '#'], quote: '↪ #120 ann: rm_a message 120', chipHidden: true }, 'the sent reply renders the quote with the escaped mention and #N literal and the reply line above it');
    await page.close();
  }

  // A restricted room offers no quote in the real chat: no toolbar Quote button, no popover, quoteInto refuses; an
  // ordinary room offers it again, and a viewer (draft disabled) has none either.
  {
    const page = await mount({ rooms: { rm_a: 5, rm_b: 5 } });
    await openRoom(page, 'rm_a', { restricted: true }); await opened(page); await settle(page);
    await hover(page, '#messages [data-message-id=rm_a_m5] .chat-msg-bubble');
    assert.equal(await page.$('#messages [data-message-id=rm_a_m5] .message-quote'), null, 'a restricted room has no toolbar Quote button');
    assert.ok(await page.$('#messages [data-message-id=rm_a_m5] .message-reply'), 'the other actions stay in the restricted room');
    const refused = await page.evaluate(() => {
      const row = document.querySelector('[data-message-id=rm_a_m5] .chat-msg-body');
      const range = document.createRange(); range.selectNodeContents(row);
      const selection = getSelection(); selection.removeAllRanges(); selection.addRange(range);
      row.dispatchEvent(new PointerEvent('pointerup', { bubbles: true, pointerType: 'mouse', button: 0 }));
      const before = window.__chat.formatting.input.value;
      const ok = window.__chat.quoteInto(window.__chat.messages.get('rm_a_m5'), '> quoted');
      return { popover: !!document.querySelector('.quote-popover'), ok, off: window.__chat.quotesOff(), unchanged: window.__chat.formatting.input.value === before, chipHidden: document.querySelector('#reply-chip').hidden };
    });
    await settle(page);
    assert.deepEqual(refused, { popover: false, ok: false, off: true, unchanged: true, chipHidden: true }, 'a restricted room opens no popover and refuses quoteInto');
    await page.evaluate(() => { getSelection().removeAllRanges(); });
    await openRoom(page, 'rm_b'); await opened(page); await settle(page);
    await hover(page, '#messages [data-message-id=rm_b_m5] .chat-msg-bubble');
    assert.ok(await page.$('#messages [data-message-id=rm_b_m5] .message-quote'), 'an ordinary room has the toolbar Quote button');
    await page.evaluate(() => { window.__chat.projectRole = () => 'viewer'; window.__chat.setRoomFacts(window.__chat.room); window.__chat.listUpdate(); });
    await settle(page);
    await hover(page, '#messages [data-message-id=rm_b_m5] .chat-msg-bubble');
    assert.equal(await page.$('#messages [data-message-id=rm_b_m5] .message-quote'), null, 'a viewer has no toolbar Quote button');
    assert.equal(await page.evaluate(() => window.__chat.quotesOff()), true, 'and quoteInto is off for a viewer');
    await page.close();
  }

  // A sent message can be drawn by the live refresh before its POST response arrives (the server appends message_created before answering):
  // the draft is empty from the start, so a fence typed next is not wiped by the late response, and a failure does not overwrite newer text.
  {
    const page = await mount();
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await page.waitForSelector('#composer .ProseMirror');
    await hold(page, 'POST', '/messages$');
    await typeDraft(page, 'racing send'); await submit(page);
    const held = await waitRequest(page, 'POST', '/messages$');
    const live = await page.evaluate(index => {
      const request = window.__requests[index];
      const answer = window.__respond(request.method, request.path, request.body);
      window.__live = window.__chat.fetchMessage(answer.body.id);
      return answer;
    }, held);
    await page.evaluate(() => window.__live); await settle(page);
    assert.ok(await page.$('[data-message-id=rm_a_m131]'), 'the live refresh drew the sent message before its POST response');
    assert.equal(await draftText(page), '', 'the draft empties when the send starts, not after the response');
    await page.focus('#composer .ProseMirror'); await page.keyboard.type('```');
    const typed = await page.evaluate(() => ({ draft: document.querySelector('#composer textarea[name=body]').value, pre: !!document.querySelector('#composer .ProseMirror > pre') }));
    assert.equal(typed.pre, true, 'a fence can be typed while the send response is still out');
    await answer(page, held, live.status, live.body); await page.evaluate(() => window.__sending); await settle(page);
    assert.deepEqual(await page.evaluate(() => ({ draft: document.querySelector('#composer textarea[name=body]').value, pre: !!document.querySelector('#composer .ProseMirror > pre') })), typed, 'the late response does not wipe what was typed since');
    await hold(page, 'POST', '/messages$');
    await typeDraft(page, 'will fail'); await submit(page);
    const failing = await waitRequest(page, 'POST', '/messages$');
    await typeDraft(page, 'typed since');
    await answer(page, failing, 500, { message: 'Too late.' }); await page.evaluate(() => window.__sending); await settle(page);
    assert.deepEqual([await draftText(page), await noticeText(page)], ['typed since', 'Too late.'], 'a failure does not replace text typed while the send was out');
    await page.close();
  }

  // A send still out when another room is opened or the chat is reset leaves the new view alone: no notice, no row, no cleared draft of the new room.
  for (const how of ['open', 'reset']) {
    for (const outcome of ['ok', 'fail']) {
      const page = await mount();
      await openRoom(page, 'rm_a'); await opened(page); await settle(page);
      await hold(page, 'POST', '/messages$');
      await typeDraft(page, 'out the door'); await submit(page);
      const held = await waitRequest(page, 'POST', '/messages$');
      if (how === 'open') { await openRoom(page, 'rm_b'); await opened(page); } else { await page.evaluate(() => window.__chat.reset()); await openRoom(page, 'rm_b'); await opened(page); }
      await settle(page); await typeDraft(page, 'next room text'); await calls(page);
      if (outcome === 'ok') await serve(page, held); else await answer(page, held, 500, { message: 'nope' });
      await page.evaluate(() => window.__sending); await settle(page);
      assert.deepEqual([await draftText(page), await noticeText(page), await ids(page).then(list => list.length), await calls(page)], ['next room text', '', 5, []], `${how}/${outcome}: a late send changes nothing in the new room`);
      await page.close();
    }
  }

  // Sending from a history window shows the latest view with the new message instead of appending among old ones.
  {
    const page = await mount();
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await page.evaluate(() => window.__chat.jumpToMessage('rm_a_m10')); await settle(page);
    await typeDraft(page, 'from the past'); await submit(page); await page.evaluate(() => window.__sending);
    await page.waitForFunction(() => window.__chat.contextMode === false && !!document.querySelector('[data-message-id=rm_a_m131]'), { timeout: 5000 });
    assert.deepEqual(await page.evaluate(() => [document.querySelector('.back-to-latest:not(.thread-latest):not(.thread-new)').hidden, document.querySelector('#messages').lastElementChild.dataset.messageId]), [true, 'rm_a_m131']);
    await page.close();
  }

  // Attachments: a picked file uploads (the composer waits), shows in the strip and goes with the message; limits say why; a file that arrives after
  // the room changed is deleted again, and a reset aborts the upload.
  {
    const page = await mount();
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await hold(page, 'POST', '/attachments$');
    await addFile(page, 'a.txt');
    const upload = await waitRequest(page, 'POST', '/attachments$');
    assert.deepEqual([await pending(page), await page.evaluate(() => document.querySelector('#composer button[type=submit]').disabled)], [['Uploading 1…'], true], 'the composer waits for the upload');
    await serve(page, upload); await page.evaluate(() => window.__adding); await settle(page);
    assert.deepEqual([await pending(page), await page.evaluate(() => document.querySelector('#composer button[type=submit]').disabled)], [['file1.txt'], false]);
    await typeDraft(page, ''); await submit(page); await page.evaluate(() => window.__sending); await settle(page);
    assert.deepEqual([(await posts(page)).at(-1), await pending(page)], [{ body: '', attachments: ['att_1'] }, []], 'a message of only a file is sent, and the strip empties');
    await addFile(page, 'empty.txt', 0); await page.evaluate(() => window.__adding);
    assert.equal(await noticeText(page), 'empty.txt is empty.');
    await addFile(page, 'big.bin', 11 * 1024 * 1024); await page.evaluate(() => window.__adding);
    assert.match(await noticeText(page), /big\.bin is too big/);
    await page.close();
  }
  for (const how of ['open', 'reset']) {
    const page = await mount();
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await hold(page, 'POST', '/attachments$');
    await addFile(page, 'late.txt');
    const upload = await waitRequest(page, 'POST', '/attachments$');
    if (how === 'open') { await openRoom(page, 'rm_b'); await opened(page); } else { await page.evaluate(() => window.__chat.reset()); await openRoom(page, 'rm_b'); await opened(page); }
    await settle(page);
    const aborted = await page.evaluate(index => window.__requests[index].aborted, upload);
    if (!aborted) await serve(page, upload);
    await page.evaluate(() => window.__adding.catch(() => {})); await settle(page);
    assert.deepEqual([await pending(page), await noticeText(page), how === 'reset' ? aborted : await count(page, 'DELETE', '/attachments/att_1$'), await page.evaluate(() => document.querySelector('#composer button[type=submit]').disabled)], [[], '', how === 'reset' ? true : 1, false], `${how}: a late upload is dropped (deleted, or aborted by a reset) and leaves the composer usable`);
    await page.close();
  }

  // A failed upload says which file and why; once the room has changed it says nothing.
  {
    const page = await mount();
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await hold(page, 'POST', '/attachments$');
    await addFile(page, 'bad.txt');
    await answer(page, await waitRequest(page, 'POST', '/attachments$'), 413, { message: 'File too large.' });
    await page.evaluate(() => window.__adding); await settle(page);
    assert.deepEqual([await noticeText(page), await pending(page)], ['bad.txt: File too large.', []]);
    await addFile(page, 'worse.txt');
    const late = await waitRequest(page, 'POST', '/attachments$');
    await openRoom(page, 'rm_b'); await opened(page); await settle(page);
    await answer(page, late, 500, { message: 'Broken.' });
    await page.evaluate(() => window.__adding); await settle(page);
    assert.equal(await noticeText(page), '', 'a failure after the room changed says nothing');
    await page.close();
  }

  // A superseded ask is out of the Inbox but not over: its chat controls stay active and answer it through the Inbox like an open ask.
  {
    const page = await mount();
    await page.evaluate(() => {
      const messages = window.__data.rooms.rm_a.messages;
      messages[118] = { ...messages[118], author_kind: 'agent', author_id: 'agt_zed', body: 'Which one?', ask_json: '{"kind":"question","text":"Which?"}', answer_state: 'superseded' };
      messages[119] = { ...messages[119], author_kind: 'agent', author_id: 'agt_zed', body: 'Pick one', proposed_answers: ['alpha', 'beta'], answer_state: 'superseded' };
      window.__answered = [];
    });
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await page.evaluate(() => {
      window.__chat.agents = new Map([['agt_zed', { slug: 'zed' }]]);
      window.__chat.setInbox({ answer: async (item, text) => { window.__answered.push([item.id, text]); return true; } });
      window.__chat.updateAnswerControls([
        { id: 'inb_sup_options', rev: 1, kind: 'question', message_id: 'rm_a_m119', state: 'superseded', options: ['A', 'B'], free_text: true, can_decide: true },
        { id: 'inb_sup_proposed', rev: 1, kind: 'question', message_id: 'rm_a_m120', state: 'superseded', proposed_answers: ['alpha', 'beta'], options: [], free_text: false, can_decide: true },
      ]);
    });
    await page.waitForSelector('#messages [data-message-id=rm_a_m120] .answer-controls .proposed-answer-btn');
    assert.deepEqual(await page.evaluate(() => ['rm_a_m119', 'rm_a_m120'].map(id => {
      const row = document.querySelector(`#messages [data-message-id=${id}]`);
      return [!!row.querySelector('.answer-controls'), [...row.querySelectorAll('.answer-controls button')].map(button => button.disabled), row.textContent.includes('No longer pending')];
    })), [[true, [false, false, false], false], [true, [false, false], false]], 'a superseded ask keeps its active answer controls (Own answer… too, where free text is allowed) and no "No longer pending"');
    assert.deepEqual(await page.evaluate(() => ['rm_a_m119', 'rm_a_m120'].map(id => document.querySelector(`#messages [data-message-id=${id}] .answer-replaced`)?.textContent)), ['Replaced by a newer message', 'Replaced by a newer message'], 'rule 6: the replaced question says so');
    await page.$eval('#messages [data-message-id=rm_a_m120] .answer-controls .proposed-answer-btn', button => button.click());
    await page.waitForFunction(() => window.__answered.length === 1);
    assert.deepEqual(await page.evaluate(() => window.__answered), [['inb_sup_proposed', '@zed alpha']], 'answering a superseded ask goes through the Inbox like an open one');
    await page.close();
  }

  // An ask routed to its manager: the room card says it waits for the manager and when it escalates, and offers no answer controls
  // (a person's click would answer 409 with_manager); once escalated the same card carries the ordinary controls again.
  {
    const page = await mount();
    await page.evaluate(() => {
      const messages = window.__data.rooms.rm_a.messages;
      messages[118] = { ...messages[118], author_kind: 'agent', author_id: 'agt_zed', body: 'Which branch?', ask_json: '{"kind":"question","text":"Which branch?","options":["main","next"],"free_text":false}', answer_state: 'open', ask_manager: { name: 'wren', lead: true, escalates_at: '2026-01-10T18:05:00Z' } };
    });
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    const state = () => page.evaluate(() => {
      const row = document.querySelector('#messages [data-message-id=rm_a_m119]');
      return { line: row.querySelector('.answer-history-status')?.textContent.trim() || '', controls: !!row.querySelector('.answer-controls'), buttons: row.querySelectorAll('.answer-controls button').length };
    });
    assert.deepEqual(await state(), { line: 'With wren (lead), escalates at 6:05 PM', controls: false, buttons: 0 }, 'a routed ask names its manager and deadline, with no answer controls');
    // The sweep escalates it: the item reaches the Inbox and the card offers its controls again.
    await page.evaluate(() => {
      const store = window.__chat.store, escalated = { ...store.messages.get('rm_a_m119'), answer_state: 'open' };
      delete escalated.ask_manager;
      store.add(escalated);
    });
    await page.evaluate(() => {
      window.__chat.agents = new Map([['agt_zed', { slug: 'zed' }]]);
      window.__chat.setInbox({ answer: async () => true });
      window.__chat.updateAnswerControls([{ id: 'inb_escalated', rev: 1, kind: 'question', message_id: 'rm_a_m119', state: 'open', options: ['main', 'next'], free_text: false, can_decide: true }]);
    });
    await page.waitForSelector('#messages [data-message-id=rm_a_m119] .answer-controls .proposed-answer-btn');
    assert.deepEqual(await state(), { line: '', controls: true, buttons: 2 }, 'after escalation the ask is answerable again');
    await page.close();
  }

  // Choices stay on their message until answered, however much was said since; an answer posts as a reply to that message; once answered (by anyone, as the server
  // records it) every control is off for everybody, the chosen one is marked and the "Answered by" line stays, also after a reload (a page that opens it already answered).
  {
    const page = await mount();
    await page.evaluate(() => {
      const messages = window.__data.rooms.rm_a.messages;
      messages[118] = { ...messages[118], author_kind: 'agent', author_id: 'agt_zed', body: 'Old question', proposed_answers: ['alpha', 'beta'], open_questions: undefined };
      window.__answered = [];
    });
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    const state = () => page.evaluate(() => {
      const row = document.querySelector('#messages [data-message-id=rm_a_m119]');
      return { buttons: [...row.querySelectorAll('.answer-controls .proposed-answer-btn')].map(button => [button.textContent, button.disabled, button.classList.contains('chosen')]), line: row.querySelector('.answer-history-link')?.textContent.trim() || '' };
    });
    await page.evaluate(() => {
      window.__chat.agents = new Map([['agt_zed', { slug: 'zed' }]]);
      window.__chat.setInbox({ answer: async (item, text) => { window.__answered.push([item.id, item.message_id, text]); return true; } });
      // the person replied to it with a clarification and newer messages came: the card is superseded, which is not over
      window.__chat.updateAnswerControls([{ id: 'inb_old', rev: 2, kind: 'question', message_id: 'rm_a_m119', state: 'superseded', proposed_answers: ['alpha', 'beta'], options: [], free_text: false, can_decide: true }]);
    });
    await page.waitForSelector('#messages [data-message-id=rm_a_m119] .answer-controls .proposed-answer-btn');
    await typeDraft(page, 'a clarification question'); await page.evaluate(() => window.__chat.setReply(window.__chat.messages.get('rm_a_m119'))); await submit(page); await page.evaluate(() => window.__sending); await settle(page);
    assert.deepEqual([(await posts(page)).at(-1).body, (await posts(page)).at(-1).reply_to], ['a clarification question', 'rm_a_m119'], 'a text reply is an ordinary message');
    assert.deepEqual(await state(), { buttons: [['alpha', false, false], ['beta', false, false]], line: '' }, 'after a text reply the choices are still there, on and unmarked');
    await page.$$eval('#messages [data-message-id=rm_a_m119] .proposed-answer-btn', buttons => buttons[1].click());
    await page.waitForFunction(() => window.__answered.length === 1);
    assert.deepEqual(await page.evaluate(() => window.__answered), [['inb_old', 'rm_a_m119', '@zed beta']], 'an old question is answered through its own item, the answer replying to that message');
    // the server resolves it: the item leaves the list and the message carries the answered state
    await page.evaluate(() => {
      const question = window.__data.rooms.rm_a.messages.find(message => message.id === 'rm_a_m119');
      question.answer_state = 'resolved'; question.answer_body = '@zed beta'; question.answer_author_name = 'owner'; question.answer_message_no = 4242;
      window.__chat.updateAnswerControls([]);
    });
    await page.waitForSelector('#messages [data-message-id=rm_a_m119] .answer-choice-row');
    assert.deepEqual(await page.$eval('#messages [data-message-id=rm_a_m119] .answer-choice-row', row => ({ pills: [...row.querySelectorAll('.answer-choice-pill')].map(pill => [pill.textContent.trim(), pill.disabled, pill.classList.contains('chosen')]), by: row.querySelector('.answer-choice-by')?.textContent.trim() })),
      { pills: [['alpha', true, false], ['beta', true, true]], by: 'by owner' }, 'answered: the options stay, disabled, the chosen one marked, and who answered');
    assert.equal(await page.$eval('#messages [data-message-id=rm_a_m119] .answer-choice-pill', pill => getComputedStyle(pill).borderRadius), '5px', 'an answered option is a rectangle like the unanswered buttons');
    await page.$$eval('#messages [data-message-id=rm_a_m119] .answer-choice-pill', buttons => buttons.forEach(button => button.click()));
    assert.equal(await page.evaluate(() => window.__answered.length), 1, 'no answering again through the buttons');
    await page.close();
    // a reload, or another device: the page opens the room with the answered state already on the message
    const other = await mount();
    await other.evaluate(() => {
      const messages = window.__data.rooms.rm_a.messages;
      messages[118] = { ...messages[118], author_kind: 'agent', author_id: 'agt_zed', body: 'Old question', proposed_answers: ['alpha', 'beta'], answer_state: 'resolved', answer_body: '@zed beta', answer_author_name: 'owner', answer_message_no: 4242 };
    });
    await openRoom(other, 'rm_a'); await opened(other); await settle(other);
    assert.deepEqual(await other.evaluate(() => {
      const row = document.querySelector('#messages [data-message-id=rm_a_m119]');
      return { buttons: [...row.querySelectorAll('.answer-controls .proposed-answer-btn')].map(button => [button.textContent, button.disabled, button.classList.contains('chosen')]), line: row.querySelector('.answer-history-link')?.textContent.trim() || '' };
    }), { buttons: [], line: '' }, 'the answered state comes from the server and starts collapsed');
    assert.equal(await other.$eval('#messages [data-message-id=rm_a_m119] .answer-choice-row', row => [...row.querySelectorAll('.answer-choice-pill.chosen, .answer-choice-by')].map(node => node.textContent.trim()).join(' ')), 'beta by owner');
    await other.close();
  }

  // An explicit ask's options live in message.ask. A clarifying thread reply leaves them available; an Inbox pick keeps them visible on the answered card and on a fresh page.
  {
    const page = await mount();
    const seed = () => {
      const message = window.__data.rooms.rm_a.messages[118];
      Object.assign(message, { author_kind: 'agent', author_id: 'agt_zed', body: 'Which one?', ask: { kind: 'question', text: 'Which?', options: ['alpha', 'beta'] } });
    };
    await page.evaluate(seed);
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await page.evaluate(() => {
      window.__chat.agents = new Map([['agt_zed', { slug: 'zed' }]]);
      window.__picked = [];
      window.__chat.setInbox({ answer: async (item, value) => { window.__picked.push([item.id, value]); return true; } });
      window.__chat.updateAnswerControls([{ id: 'inb_explicit', rev: 0, kind: 'question', message_id: 'rm_a_m119', options: ['alpha', 'beta'], can_decide: true }]);
    });
    await page.waitForSelector('#messages [data-message-id=rm_a_m119] .proposed-answer-btn');
    await typeDraft(page, 'Can you clarify?');
    await page.evaluate(() => window.__chat.setReply(window.__chat.messages.get('rm_a_m119')));
    await submit(page); await page.evaluate(() => window.__sending); await settle(page);
    assert.deepEqual(await page.$eval('#messages [data-message-id=rm_a_m119]', row => [...row.querySelectorAll('.proposed-answer-btn')].map(button => [button.textContent, button.disabled])), [['alpha', false], ['beta', false]]);
    await page.$$eval('#messages [data-message-id=rm_a_m119] .proposed-answer-btn', buttons => buttons[1].click());
    await page.waitForFunction(() => window.__picked.length === 1);
    assert.deepEqual(await page.evaluate(() => window.__picked), [['inb_explicit', '@zed beta']]);
    await page.evaluate(() => {
      const message = window.__data.rooms.rm_a.messages[118];
      Object.assign(message, { answer_state: 'resolved', answer_body: '@zed beta', answer_author_name: 'me', answer_message_no: 4242 });
      window.__chat.updateAnswerControls([]);
    });
    await page.waitForSelector('#messages [data-message-id=rm_a_m119] .answer-choice-row');
    const choices = page => page.$eval('#messages [data-message-id=rm_a_m119] .answer-choice-row', row => [...row.querySelectorAll('.answer-choice-pill')].map(button => [button.textContent.trim(), button.disabled, button.classList.contains('chosen')]));
    assert.deepEqual(await choices(page), [['alpha', true, false], ['beta', true, true]]);
    assert.equal(await page.$eval('#messages [data-message-id=rm_a_m119] .answer-choice-reply', link => link.getAttribute('href')), '#4242');
    await page.close();
    const reloaded = await mount();
    await reloaded.evaluate(() => {
      Object.assign(window.__data.rooms.rm_a.messages[118], { author_kind: 'agent', author_id: 'agt_zed', body: 'Which one?', ask: { kind: 'question', text: 'Which?', options: ['alpha', 'beta'] }, answer_state: 'resolved', answer_body: '@zed beta', answer_author_name: 'me', answer_message_no: 4242 });
    });
    await openRoom(reloaded, 'rm_a'); await opened(reloaded); await settle(reloaded);
    assert.deepEqual(await choices(reloaded), [['alpha', true, false], ['beta', true, true]]);
    await reloaded.close();
  }

  // Answered styles render in the room for both card kinds. Open cards remain interactive for every style.
  {
    const page = await mount();
    await page.evaluate(() => {
      const messages = window.__data.rooms.rm_a.messages;
      messages[115] = { ...messages[115], author_kind: 'agent', author_id: 'agt_zed', proposed_answers: ['Ship', 'Wait'], answer_state: 'resolved', answer_body: '@zed Ship', answer_author_name: 'owner', answer_message_no: 4222 };
      messages[116] = { ...messages[116], author_kind: 'agent', author_id: 'agt_zed', open_questions: [{ question: 'Route?', options: ['North', 'South'] }], answer_state: 'resolved', answer_body: 'Q1) a) North', answer_author_name: 'owner', answer_message_no: 4223 };
      messages[117] = { ...messages[117], author_kind: 'agent', author_id: 'agt_zed', proposed_answers: ['Ship', 'Wait'] };
      messages[118] = { ...messages[118], author_kind: 'agent', author_id: 'agt_zed', open_questions: [{ question: 'Route?', options: ['North', 'South'] }] };
    });
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await page.evaluate(() => window.__chat.updateAnswerControls([
      { id: 'inb_style_proposed', rev: 1, kind: 'question', message_id: 'rm_a_m118', proposed_answers: ['Ship', 'Wait'], can_decide: true },
      { id: 'inb_style_questions', rev: 1, kind: 'question', message_id: 'rm_a_m119', open_questions: [{ question: 'Route?', options: ['North', 'South'] }], can_decide: true },
    ]));
    await page.waitForSelector('#messages [data-message-id=rm_a_m119] .open-questions-open');
    const shots = path.join(__dirname, '..', '.aimebu', 'answer-style-shots');
    fs.mkdirSync(shots, { recursive: true });
    for (const theme of ['dark', 'high-contrast-dark']) {
      await page.evaluate(theme => {
        document.querySelector('#boot-view').style.display = 'none';
        document.documentElement.dataset.theme = theme;
      }, theme);
      const result = await page.evaluate(() => [116, 117, 118, 119].map(no => {
        const row = document.querySelector(`#messages [data-message-id=rm_a_m${no}]`);
        return { resolved: !!row.querySelector('.answer-controls-resolved'), text: row.querySelector('.answer-controls')?.textContent || '', buttons: [...row.querySelectorAll('.answer-controls button')].map(button => button.disabled), check: !!row.querySelector('.answer-controls .icon-mask-check') };
      }));
      assert.equal(result[0].resolved && result[1].resolved, true, `${theme}: both answered kinds use a receipt`);
      assert.ok(result[0].text.includes('Ship') && result[1].text.includes('North') && result[0].text.includes('owner') && result[1].text.includes('owner'), `${theme}: both answers and answerer are shown`);
      assert.ok(result[0].check && result[1].check, `${theme}: SVG checks mark answers`);
      assert.deepEqual(result.slice(2).map(entry => entry.resolved), [false, false], `${theme}: open cards stay open`);
      const image = path.join(shots, `${theme}.png`);
      await page.screenshot({ path: image });
    }
    await page.close();
  }

  // A question that can no longer be answered (its room is closed, its agent is gone) keeps its choices too, switched off, with its one status line.
  {
    const page = await mount();
    await page.evaluate(() => {
      const messages = window.__data.rooms.rm_a.messages;
      messages[119] = { ...messages[119], author_kind: 'agent', author_id: 'agt_zed', body: 'Pick one', proposed_answers: ['alpha', 'beta'], answer_state: 'withdrawn' };
    });
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    assert.deepEqual(await page.evaluate(() => {
      const row = document.querySelector('#messages [data-message-id=rm_a_m120]');
      return { buttons: [...row.querySelectorAll('.answer-controls .proposed-answer-btn')].map(button => [button.textContent, button.disabled]), status: row.querySelector('.answer-history-status')?.textContent || '' };
    }), { buttons: [], status: 'Withdrawn' }, 'a closed question uses the resolved option style');
    assert.deepEqual(await page.$eval('#messages [data-message-id=rm_a_m120] .answer-choice-row', row => [...row.querySelectorAll('.answer-choice-pill')].map(button => [button.textContent, button.classList.contains('chosen'), getComputedStyle(button).opacity])), [['alpha', false, '1'], ['beta', false, '1']]);
    await page.close();
  }

  // An attention card asked outside the home room is open but left out of the Inbox (inbox_hidden): the chat still shows live answer buttons.
  {
    const page = await mount();
    await page.evaluate(() => {
      const messages = window.__data.rooms.rm_a.messages;
      messages[119] = { ...messages[119], author_kind: 'agent', author_id: 'agt_zed', body: 'Pick one', proposed_answers: ['alpha', 'beta'] };
      window.__answered = [];
    });
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await page.evaluate(() => {
      window.__chat.agents = new Map([['agt_zed', { slug: 'zed' }]]);
      window.__chat.setInbox({ answer: async (item, text) => { window.__answered.push([item.id, text]); return true; } });
      window.__chat.updateAnswerControls([{ id: 'inb_hidden', rev: 1, kind: 'question', message_id: 'rm_a_m120', state: 'open', inbox_hidden: true, proposed_answers: ['alpha', 'beta'], options: [], free_text: false, can_decide: true }]);
    });
    await page.waitForSelector('#messages [data-message-id=rm_a_m120] .answer-controls .proposed-answer-btn');
    assert.deepEqual(await page.evaluate(() => { const row = document.querySelector('#messages [data-message-id=rm_a_m120]'); return [[...row.querySelectorAll('.answer-controls button')].map(button => button.disabled), row.textContent.includes('No longer pending')]; }),
      [[false, false], false], 'a hidden attention card has live answer buttons and is not "No longer pending"');
    await page.$eval('#messages [data-message-id=rm_a_m120] .answer-controls .proposed-answer-btn', button => button.click());
    await page.waitForFunction(() => window.__answered.length === 1);
    assert.deepEqual(await page.evaluate(() => window.__answered), [['inb_hidden', '@zed alpha']], 'and answers it through the Inbox');
    await page.close();
  }

  // With no answer control to show, a superseded ask is drawn quiet while a closed one keeps its "No longer pending".
  // An author-withdrawn explicit ask closes even when it offered options, and names the reason in the room.
  {
    const page = await mount();
    await page.evaluate(() => {
      const messages = window.__data.rooms.rm_a.messages;
      messages[119] = { ...messages[119], author_kind: 'agent', author_id: 'agt_zed', body: 'Which one?', ask: { kind: 'question', text: 'Which?', options: ['A', 'B'] }, answer_state: 'withdrawn', answer_withdraw_author_name: 'zed', answer_withdraw_reason: 'x'.repeat(300) };
    });
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    assert.deepEqual(await page.evaluate(() => {
      const row = document.querySelector('#messages [data-message-id=rm_a_m120]');
      return [row.querySelectorAll('.answer-controls button').length, row.querySelector('.answer-history-status')?.textContent];
    }), [2, `Withdrawn by zed: ${'x'.repeat(300)}`]);
    assert.deepEqual(await page.$eval('#messages [data-message-id=rm_a_m120] .answer-choice-row', row => [...row.querySelectorAll('.answer-choice-pill')].map(button => [button.textContent, button.classList.contains('chosen'), getComputedStyle(button).opacity])), [['A', false, '1'], ['B', false, '1']]);
    assert.ok(await page.$eval('#messages [data-message-id=rm_a_m120] .answer-history-status', node => node.getClientRects().length > 1), 'the full 300-character reason wraps across lines');
    await page.close();
  }

  // System withdrawal and expiry use the same resolved option markup, without attributing a system decision to the agent.
  {
    const page = await mount();
    await page.evaluate(() => {
      const messages = window.__data.rooms.rm_a.messages;
      messages[117] = { ...messages[117], author_kind: 'agent', author_id: 'agt_zed', body: 'System question', ask: { kind: 'question', text: 'System?', options: ['A', 'B'] }, answer_state: 'withdrawn', answer_withdraw_reason: 'room closed' };
      messages[118] = { ...messages[118], author_kind: 'agent', author_id: 'agt_zed', body: 'Old question', ask: { kind: 'question', text: 'Old?', options: ['A', 'B'] }, answer_state: 'expired' };
      messages[119] = { ...messages[119], author_kind: 'agent', author_id: 'agt_zed', body: 'Answered question', ask: { kind: 'question', text: 'Answered?', options: ['A', 'B'] }, answer_state: 'resolved', answer_body: '@zed A', answer_author_name: 'owner' };
    });
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    const state = await page.evaluate(() => [118, 119, 120].map(no => {
      const row = document.querySelector(`#messages [data-message-id=rm_a_m${no}]`);
      return { status: row.querySelector('.answer-history')?.textContent.trim(), resolved: !!row.querySelector('.answer-controls-resolved'), classes: [...row.querySelectorAll('.answer-choice-pill')].map(button => button.className), opacity: [...row.querySelectorAll('.answer-choice-pill')].map(button => getComputedStyle(button).opacity), live: row.querySelectorAll('.proposed-answer-btn').length };
    }));
    assert.deepEqual(state.map(entry => entry.status), ['Withdrawn: room closed', 'Expired', 'Answered by owner: A']);
    assert.deepEqual(state.map(entry => entry.resolved), [true, true, true]);
    assert.deepEqual(state[0].classes, state[1].classes, 'withdrawn and expired options use the same resolved classes');
    assert.deepEqual(state[0].classes, ['answer-choice-pill', 'answer-choice-pill']);
    assert.deepEqual(state.map(entry => entry.opacity), [['1', '1'], ['1', '1'], ['1', '1']]);
    assert.deepEqual(state.map(entry => entry.live), [0, 0, 0]);

    await page.close();
  }

  {
    const page = await mount();
    await page.evaluate(() => {
      const messages = window.__data.rooms.rm_a.messages;
      messages[118] = { ...messages[118], author_kind: 'agent', author_id: 'agt_zed', body: 'Pick one', proposed_answers: ['alpha', 'beta'], answer_state: 'superseded' };
      messages[119] = { ...messages[119], author_kind: 'agent', author_id: 'agt_zed', body: 'Pick one', proposed_answers: ['alpha', 'beta'], answer_state: 'withdrawn' };
    });
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    assert.deepEqual(await page.evaluate(() => ['rm_a_m119', 'rm_a_m120'].map(id => {
      const row = document.querySelector(`#messages [data-message-id=${id}]`);
      return [!!row.querySelector('.answer-history'), row.querySelector('.answer-history-status')?.textContent || '', row.querySelectorAll('.answer-history button').length];
    })), [[false, '', 0], [true, 'Withdrawn', 0]], 'a superseded ask with no controls has no history; a withdrawn one shows one status and no chips');
    await page.close();
  }

  // A reply to a question open for this person that is one of its proposed answers answers it through the Inbox instead of posting a message; a refusal
  // An agent that was removed has no record any more; the server sends the name it had, and its row and its quotes say it is removed.
  {
    const page = await mount();
    await openRoom(page, 'rm_a'); await opened(page);
    const names = await page.evaluate(() => {
      window.__chat.agents = new Map();
      const removed = { author_kind: 'agent', author_id: 'agt_gone', author_name: 'opal', author_project_id: '' };
      return [window.__chat.authorName(removed), window.__chat.authorName({ author_kind: 'agent', author_id: 'agt_0123456789' }), window.__chat.authorName({ author_kind: 'agent', author_id: 'old-bot' })];
    });
    assert.deepEqual(names, ['opal (removed)', 'Agent 456789', 'old-bot'], 'a removed agent is named and marked; an agent with no name stays an id');
    await page.close();
  }
  // A second answer typed while the first is still out is neither lost nor posted: it stays in the composer, and the first answer's
  // outcome does not wipe it.
  {
    const page = await mount();
    await page.evaluate(() => { window.__data.rooms.rm_a.messages[119] = { ...window.__data.rooms.rm_a.messages[119], author_kind: 'agent', author_id: 'agt_zed', author_name: 'zed', body: 'Which one?', proposed_answers: ['alpha', 'beta'] }; window.__answered = []; });
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await page.evaluate(() => {
      window.__chat.agents = new Map([['agt_zed', { slug: 'zed' }]]);
      window.__chat.setInbox({ answer: async (item, text) => { window.__answered.push([item.id, text]); await new Promise(resolve => { window.__releaseAnswer = resolve; }); return true; } });
      window.__chat.updateAnswerControls([{ id: 'inb_1', rev: 1, kind: 'question', message_id: 'rm_a_m120', proposed_answers: ['alpha', 'beta'], options: [], free_text: false, can_decide: true }]);
    });
    await page.waitForSelector('#messages [data-message-id=rm_a_m120] .proposed-answer-btn');
    await page.$eval('#messages [data-message-id=rm_a_m120] .proposed-answer-btn', button => button.dispatchEvent(new MouseEvent('click', { shiftKey: true, bubbles: true, cancelable: true })));
    await typeDraft(page, '@zed beta'); await submit(page);
    await page.waitForFunction(() => window.__answered.length === 1);
    await typeDraft(page, '@zed alpha'); await submit(page); await page.evaluate(() => window.__sending);
    assert.deepEqual([await draftText(page), await page.evaluate(() => window.__answered.length), (await posts(page)).length], ['@zed alpha', 1, 0], 'a second answer sent while the first is out keeps its text and posts nothing');
    await page.evaluate(() => window.__releaseAnswer()); await settle(page);
    assert.deepEqual([await draftText(page), await page.evaluate(() => window.__answered.length)], ['@zed alpha', 1], 'the first answer finishing does not drop the second text');
    await page.close();
  }
  // says so, keeps the text and posts nothing.
  {
    const page = await mount();
    await page.evaluate(() => { window.__data.rooms.rm_a.messages[119] = { ...window.__data.rooms.rm_a.messages[119], author_kind: 'agent', author_id: 'agt_zed', author_name: 'zed', body: 'Which one?', proposed_answers: ['alpha', 'beta'] }; window.__answered = []; });
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await page.evaluate(() => {
      window.__chat.agents = new Map([['agt_zed', { slug: 'zed' }]]);
      window.__chat.setInbox({ answer: async (item, text) => { window.__answered.push([item.id, text]); return window.__answerResult ?? true; } });
      window.__chat.updateAnswerControls([{ id: 'inb_1', rev: 1, kind: 'question', message_id: 'rm_a_m120', proposed_answers: ['alpha', 'beta'], options: [], free_text: false, can_decide: true }]);
    });
    await page.waitForSelector('#messages [data-message-id=rm_a_m120] .proposed-answer-btn');
    const answerPosition = await page.$eval('#messages [data-message-id=rm_a_m120]', row => {
      const bubble = row.querySelector('.chat-msg-bubble').getBoundingClientRect();
      const answer = row.querySelector('.proposed-answer-btn').getBoundingClientRect();
      return { gap: answer.top - bubble.bottom, offset: answer.left - bubble.left };
    });
    assert.ok(answerPosition.gap >= 0 && answerPosition.gap <= 12 && Math.abs(answerPosition.offset) <= 2,
      `proposed answers sit immediately under the message: ${JSON.stringify(answerPosition)}`);
    await page.$eval('#messages [data-message-id=rm_a_m120] .proposed-answer-btn', button => button.dispatchEvent(new MouseEvent('click', { shiftKey: true, bubbles: true, cancelable: true })));
    assert.deepEqual({ draft: await draftText(page), reply: await page.evaluate(() => window.__chat.reply?.id), sent: await page.evaluate(() => window.__answered), posts: await posts(page) },
      { draft: '@zed alpha', reply: 'rm_a_m120', sent: [], posts: [] }, 'Shift-clicking a proposed answer composes it as a linked reply without sending');
    await typeDraft(page, '@zed beta'); await submit(page); await page.evaluate(() => window.__sending); await settle(page);
    assert.deepEqual([await page.evaluate(() => window.__answered), (await posts(page)).length, await draftText(page), await page.evaluate(() => document.querySelector('#reply-chip').hidden)], [[['inb_1', '@zed beta']], 0, '', true], 'an answer goes through the inbox, not as a message');
    await page.evaluate(() => { window.__answerResult = false; });
    await page.$eval('#messages [data-message-id=rm_a_m120] .proposed-answer-btn', button => button.dispatchEvent(new MouseEvent('click', { shiftKey: true, bubbles: true, cancelable: true })));
    await typeDraft(page, '@zed alpha'); await submit(page); await page.evaluate(() => window.__sending); await settle(page);
    assert.deepEqual([await noticeText(page), await draftText(page), (await posts(page)).length], ['Could not send the answer', '@zed alpha', 0], 'a refused answer keeps the text');
    await page.evaluate(() => { window.__answerResult = true; window.__chat.setReply(window.__chat.messages.get('rm_a_m120')); });
    await typeDraft(page, 'something else entirely'); await submit(page); await page.evaluate(() => window.__sending); await settle(page);
    assert.deepEqual([(await posts(page)).at(-1), (await page.evaluate(() => window.__answered)).length], [{ body: 'something else entirely', attachments: [], reply_to: 'rm_a_m120' }, 2], 'text that is not an option is an ordinary reply');
    await page.evaluate(() => {
      const question = window.__data.rooms.rm_a.messages.find(message => message.id === 'rm_a_m120');
      question.answer_state = 'resolved'; question.answer_body = '@zed beta'; question.answer_author_name = 'owner'; question.answer_message_no = window.__data.rooms.rm_a.messages[120].no;
      window.__chat.updateAnswerControls([]);
    });
    await page.waitForSelector('#messages [data-message-id=rm_a_m120] .answer-choice-row');
    const history = async (body, values, questions = []) => {
      await page.evaluate(({ body, values, questions }) => {
        const question = window.__chat.store.messages.get('rm_a_m120');
        question.answer_body = body; question.proposed_answers = values; question.open_questions = questions;
        window.__chat.updateAnswerControls([]);
      }, { body, values, questions });
      await settle(page);
      return page.$eval('#messages [data-message-id=rm_a_m120] .answer-controls', box => ({
        text: [...box.querySelectorAll('.answer-choice-pill.chosen, .answer-choice-count, .answer-choice-by')].map(node => node.textContent.trim()).join(' '), href: box.querySelector('a')?.getAttribute('href'),
        buttons: box.querySelectorAll('button').length, icon: !!box.querySelector('.icon-mask-check'), custom: box.querySelector('.answer-custom-line')?.textContent.replace(/\s+/g, ' ').trim() || '',
      }));
    };
    assert.deepEqual(await history('@zed beta', ['alpha', 'beta']),
      { text: 'beta by owner', href: `#${await page.evaluate(() => window.__chat.store.messages.get('rm_a_m120').answer_message_no)}`, buttons: 2, icon: true, custom: '' }, 'a resolved answer keeps the offered options, the chosen one with an SVG check');
    const choices = ['B after alpha.3', 'B after alpha.3 (trial)', 'Stay on D'];
    assert.deepEqual(await history('@zed B after alpha.3 (trial) - remind me pls', choices),
      { text: '', href: `#${await page.evaluate(() => window.__chat.store.messages.get('rm_a_m120').answer_message_no)}`, buttons: 3, icon: false, custom: 'Answered by owner: “B after alpha.3 (trial) - remind me pls”' }, 'rule 3: an edited option is a custom answer: it marks no option and is quoted under them');
    assert.deepEqual(await history('@zed B after alpha.3 (trialist)', choices),
      { text: '', href: `#${await page.evaluate(() => window.__chat.store.messages.get('rm_a_m120').answer_message_no)}`, buttons: 3, icon: false, custom: 'Answered by owner: “B after alpha.3 (trialist)”' }, 'an answer that only starts like an option is a custom answer');
    assert.equal((await history('@zed B after alpha.3', choices)).text, 'B after alpha.3 by owner', 'the exact text of an option, mention aside, is that option');
    assert.deepEqual(await history('@zed something else entirely', choices),
      { text: '', href: `#${await page.evaluate(() => window.__chat.store.messages.get('rm_a_m120').answer_message_no)}`, buttons: 3, icon: false, custom: 'Answered by owner: “something else entirely”' }, 'free text omits the leading mention, marks no option, and the options stay');
    const longAnswer = `@zed ${'a'.repeat(65)}`;
    assert.equal((await history(longAnswer, choices)).custom, `Answered by owner: “${'a'.repeat(65)}”`, 'a long free-text answer remains available in the receipt');
    assert.equal((await history('@zed Q1) a) A\nQ2) a) Now', [], [{ question: 'Route?' }, { question: 'When?' }])).text,
      'Q1) a) A · Q2) a) Now (2/2) by owner', 'Open Questions show the submitted answers');
    // A single-question ask shows no count; an answer whose body the page has not read yet says who answered (never "Answer recorded").
    assert.equal((await history('', [], [{ question: 'Route?' }, { question: 'When?' }])).text, 'Answered by owner (2/2)', 'a set of questions whose body is not loaded still shows the count');
    assert.equal((await history('@zed beta', ['alpha', 'beta'])).text, 'beta by owner', 'a single-question ask carries no count');
    assert.equal((await history('', ['alpha', 'beta'])).text, 'Answered by owner', 'an answer whose body is not loaded names who answered');
    await page.$eval('#messages [data-message-id=rm_a_m120] .answer-choice-reply', link => link.click());
    await page.waitForFunction(() => document.querySelector('#messages [data-message-id=rm_a_m121]')?.classList.contains('message-flash') || !!document.querySelector('#messages [data-message-id=rm_a_m121] .message-flash'));
    // The highlight stays 3 s (FLASH_MS, web/js/flash-ms.js) and the stylesheet's animation fades it over the last part: still on well past
    // the old 1.5 s, gone after the whole hold. The agreement of the CSS with the constant is asserted here from the shipped rule itself,
    // read in this process out of web/css/components-app.css: a computed read in the page is not trustworthy for this — headless Chromium
    // sometimes never starts the animation (no frame producer), and then the computed duration reads 0s though the rule says 3s (the 3s read
    // on an attached node is real on the same Chromium, the 0s on another host too), and a node found one tick can be replaced by the next
    // redraw. The page-side half only asserts the behaviour the reader sees: the class is on 1.7 s in, gone after the whole 3 s hold.
    const cssRule = /(^|[;\s])\.message-flash\s*\{([^}]*)\}/.exec(fs.readFileSync(path.join(root, 'css', 'components-app.css'), 'utf8'))?.[2] || '';
    assert.equal(/\banimation:\s*message-flash\s+3s\b/.test(cssRule), true, `the stylesheet's highlight animation runs 3 s (${cssRule.trim().slice(0, 60)})`);
    const flashMS = await rootedEvaluate(page, () => import('/js/flash-ms.js').then(module => module.FLASH_MS).catch(() => 0));
    assert.equal(flashMS, 3000, 'FLASH_MS says 3000');
    await rootedEvaluate(page, () => new Promise(resolve => setTimeout(resolve, 1700)));
    assert.ok(await page.evaluate(() => !!document.querySelector('#messages .message-flash')), 'the highlight is still on 1.7 s in: it holds, it does not fade at once');
    await page.waitForFunction(() => !document.querySelector('#messages .message-flash'), { timeout: 8000 });
    await page.close();
  }

  // docs/design/answers.md, rule 2, in the chat: the owner's sequence. A reply with words of his own to an ask with options is a clarification (a normal message; the options stay on
  // and unmarked); then Shift+click puts an option in the composer in answer mode ("Answer:" on the chip) and sending it answers; "Own answer…" opens an empty answer-mode draft.
  {
    const page = await mount();
    await page.evaluate(() => {
      window.__data.rooms.rm_a.messages[119] = { ...window.__data.rooms.rm_a.messages[119], author_kind: 'agent', author_id: 'agt_zed', author_name: 'zed', body: 'Which way?', ask: { kind: 'question', text: 'Which way?', options: ['Ship', 'Hold', 'Revise'], free_text: true } };
      window.__answered = [];
    });
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await page.evaluate(() => {
      window.__chat.agents = new Map([['agt_zed', { slug: 'zed' }]]);
      window.__chat.setInbox({ answer: async (item, text) => { window.__answered.push([item.id, text]); return true; } });
      window.__chat.updateAnswerControls([{ id: 'inb_own', rev: 0, kind: 'question', message_id: 'rm_a_m120', options: ['Ship', 'Hold', 'Revise'], free_text: true, can_decide: true }]);
    });
    const row = '#messages [data-message-id=rm_a_m120]';
    await page.waitForSelector(`${row} .proposed-answer-btn`);
    const options = () => page.$$eval(`${row} .answer-controls .proposed-answer-btn`, buttons => buttons.map(button => [button.textContent.trim(), button.disabled, button.classList.contains('chosen')]));
    const open = [['Ship', false, false], ['Hold', false, false], ['Revise', false, false], ['Own answer…', false, false]];
    assert.deepEqual(await options(), open, 'the options, and Own answer… because free text is allowed');
    // the owner's reply first: an ordinary reply, even to a question that allows free text
    await page.evaluate(() => window.__chat.setReply(window.__chat.messages.get('rm_a_m120')));
    assert.equal(await page.$eval('#reply-chip', chip => [chip.dataset.answerMode ?? null, chip.querySelector('.reply-pending-label')?.textContent ?? null].join('|')), '|', 'a plain reply chip is not answer mode');
    await typeDraft(page, '@zed what does Hold cost, and who pays?'); await submit(page); await page.evaluate(() => window.__sending); await settle(page);
    assert.deepEqual([(await posts(page)).at(-1), await page.evaluate(() => window.__answered)], [{ body: '@zed what does Hold cost, and who pays?', attachments: [], reply_to: 'rm_a_m120' }, []], 'the reply is a normal message and answers nothing');
    assert.deepEqual(await options(), open, 'after the reply the three options are still there, on and unmarked');
    // a touch long press on an option goes to the same entry point: answer mode, the option's text, nothing sent
    await page.$eval(`${row} .proposed-answer-btn:nth-of-type(3)`, button => button.dispatchEvent(new TouchEvent('touchstart', { bubbles: true, cancelable: true, touches: [new Touch({ identifier: 1, target: button, clientX: 5, clientY: 5 })] })));
    await page.waitForFunction(() => document.querySelector('#reply-chip')?.dataset.answerMode === 'true', { timeout: 3000 });
    assert.deepEqual([await draftText(page), await page.evaluate(() => window.__answered.length), await page.$eval('#reply-chip .reply-pending-label', label => label.textContent)], ['@zed Revise', 0, 'Answer:'], 'a long press starts answer mode with the option text and sends nothing');
    // lifting the finger after the hold ends the touch and sends the click the hold swallows
    await page.$eval(`${row} .proposed-answer-btn:nth-of-type(3)`, button => { button.dispatchEvent(new TouchEvent('touchend', { bubbles: true, cancelable: true })); button.click(); });
    assert.equal(await page.evaluate(() => window.__answered.length), 0, 'the click after a hold sends nothing');
    await page.$eval('#cancel-reply', button => button.click());
    await typeDraft(page, '');
    // then Shift+click on an option: answer mode, labelled
    await page.$eval(`${row} .proposed-answer-btn:nth-of-type(2)`, button => button.dispatchEvent(new MouseEvent('click', { shiftKey: true, bubbles: true, cancelable: true })));
    assert.deepEqual(await page.$eval('#reply-chip', chip => [chip.hidden, chip.dataset.answerMode, chip.querySelector('.reply-pending-label')?.textContent]), [false, 'true', 'Answer:'], 'Shift+click starts answer mode, with the "Answer:" label');
    assert.equal(await draftText(page), '@zed Hold');
    const before = (await posts(page)).length;
    await submit(page); await page.evaluate(() => window.__sending); await settle(page);
    assert.deepEqual([await page.evaluate(() => window.__answered), (await posts(page)).length - before], [[['inb_own', '@zed Hold']], 0], 'sending the answer-mode draft answers through the Inbox and posts no message');
    // "Own answer…": an empty draft in answer mode
    await page.$eval(`${row} .answer-free-open`, button => button.click());
    assert.deepEqual([await draftText(page), await page.$eval('#reply-chip', chip => chip.dataset.answerMode)], ['@zed ', 'true'], 'Own answer… opens a draft in answer mode');
    await page.$eval('#cancel-reply', button => button.click());
    assert.equal(await page.$eval('#reply-chip', chip => chip.hidden || chip.dataset.answerMode === undefined), true, 'cancelling the chip leaves answer mode');
    await page.$eval(`${row} .answer-free-open`, button => button.click());
    await typeDraft(page, '@zed none of these: ship C'); await submit(page); await page.evaluate(() => window.__sending); await settle(page);
    assert.deepEqual(await page.evaluate(() => window.__answered.at(-1)), ['inb_own', '@zed none of these: ship C'], 'a custom answer goes through the Inbox too');
    // answered with that custom text: the options stay, disabled, none marked, and the custom line is under them
    await page.evaluate(() => {
      // the server resolves it: the message carries the answer (the page reads it again when the card leaves the list)
      const answer = { answer_state: 'resolved', answer_body: '@zed none of these: ship C', answer_author_name: 'owner', answer_message_no: 4242, answer_at: new Date().toISOString() };
      Object.assign(window.__data.rooms.rm_a.messages.find(message => message.id === 'rm_a_m120'), answer);
      window.__chat.updateAnswerControls([]);
    });
    await page.waitForSelector(`${row} .answer-custom-line`, { timeout: 3000 }).catch(async error => { throw new Error(`${error.message}\n${await page.$eval(row, r => r.innerHTML.slice(-1500))}`); });
    assert.deepEqual(await page.$eval(`${row} .answer-controls`, box => ({ pills: [...box.querySelectorAll('.answer-choice-pill')].map(pill => [pill.textContent.trim(), pill.disabled, pill.classList.contains('chosen')]), line: box.querySelector('.answer-custom-line').textContent.replace(/\s+/g, ' ').trim().replace(/ · .*$/, ''), href: box.querySelector('.answer-custom-line a')?.getAttribute('href') })),
      { pills: [['Ship', true, false], ['Hold', true, false], ['Revise', true, false]], line: 'Answered by owner: “none of these: ship C”', href: '#4242' }, 'rule 3: a custom answer marks no option; the options stay disabled; the answer is linked');
    await page.evaluate(() => {
      window.__data.rooms.rm_a.messages.find(message => message.id === 'rm_a_m120').answer_body = '@zed Hold';
      window.__chat.store.messages.get('rm_a_m120').answer_body = '@zed Hold'; window.__chat.updateAnswerControls([]);
    });
    await settle(page);
    assert.deepEqual(await page.$eval(`${row} .answer-controls`, box => ({ chosen: [...box.querySelectorAll('.answer-choice-pill.chosen')].map(pill => pill.textContent.trim()), by: box.querySelector('.answer-choice-by')?.textContent.replace(/\s+/g, ' ').trim().replace(/ · .*$/, ''), custom: !!box.querySelector('.answer-custom-line'), time: !!box.querySelector('.answer-choice-by time') })),
      { chosen: ['Hold'], by: 'by owner', custom: false, time: true }, 'rule 3: a chosen option has the check, "by <person> · <time>" and no custom line');
    await page.close();
  }

  // Shift-clicking the review submit composes a structural reply, ready for
  // editing, and leaves the request open until that draft is sent.
  {
    const page = await mount();
    await page.evaluate(() => {
      window.__data.rooms.rm_a.messages[119] = { ...window.__data.rooms.rm_a.messages[119], author_kind: 'agent', author_id: 'agt_zed', author_name: 'zed', body: 'Choose a route', open_questions: [
        { question: 'Route?', options: ['A', 'B'] }, { question: 'When?', options: ['Now', 'Later'] },
      ] };
      window.__answered = [];
    });
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await page.evaluate(() => {
      window.__chat.agents = new Map([['agt_zed', { slug: 'zed' }]]);
      window.__chat.setInbox({ answer: async (item, text) => { window.__answered.push([item.id, text]); return true; } });
      window.__chat.updateAnswerControls([{ id: 'inb_questions', rev: 1, kind: 'question', message_id: 'rm_a_m120', open_questions: [
        { question: 'Route?', options: ['A', 'B'] }, { question: 'When?', options: ['Now', 'Later'] },
      ], free_text: true, can_decide: true }]);
    });
    await page.$eval('#messages [data-message-id=rm_a_m120] .open-questions-open', button => button.click());
    await page.waitForSelector('#open-questions-dialog[open]');
    await page.$eval('#open-questions-dialog [name=question-0][value="0"]', input => input.click());
    await page.$eval('#open-questions-dialog [name=question-1][value="0"]', input => input.click());
    await page.waitForFunction(() => !document.querySelector('#open-questions-dialog .open-questions-send').hidden);
    const hint = await page.$eval('#open-questions-dialog .open-questions-send', button => button.title);
    await page.$eval('#open-questions-dialog .open-questions-send', button => button.dispatchEvent(new MouseEvent('click', { shiftKey: true, bubbles: true, cancelable: true })));
    await page.waitForFunction(() => !document.querySelector('#open-questions-dialog')?.open && document.activeElement?.getAttribute('aria-label') === 'Message');
    assert.deepEqual({
      hint, draft: await draftText(page), reply: await page.evaluate(() => window.__chat.reply?.id),
      focused: await page.evaluate(() => document.activeElement?.isContentEditable && document.activeElement.getAttribute('aria-label') === 'Message'),
      sent: await page.evaluate(() => window.__answered), posts: await posts(page),
    }, { hint: 'Send answers (Shift-click or touch-and-hold to edit them in the composer first)', draft: '@zed Q1) a) A\nQ2) a) Now', reply: 'rm_a_m120', focused: true, sent: [], posts: [] }, 'Shift-click puts Open Questions answers in the composer with the reply link without sending');
    await page.evaluate(() => { window.__chat.setReply(null); window.__chat.setReply(window.__chat.messages.get('rm_a_m120')); });
    await typeDraft(page, '2) check the host architecture'); await submit(page); await page.evaluate(() => window.__sending); await settle(page);
    assert.deepEqual([await page.evaluate(() => window.__answered), (await posts(page)).at(-1), await page.$eval('#messages [data-message-id=rm_a_m120] .open-questions-open', button => button.disabled)],
      [[], { body: '2) check the host architecture', attachments: [], reply_to: 'rm_a_m120' }, false], 'an ordinary reply does not answer or disable Open Questions');
    await openRoom(page, 'rm_b'); await opened(page); await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    assert.equal(await page.$eval('#messages [data-message-id=rm_a_m120] .open-questions-open', button => button.disabled), false, 'the unanswered request remains active after changing rooms');
    await page.evaluate(() => {
      const question = window.__data.rooms.rm_a.messages.find(message => message.id === 'rm_a_m120');
      question.answer_state = 'resolved'; question.answer_body = 'Q1) a) A\nQ2) a) Now'; question.answer_author_name = 'owner'; question.answer_message_no = 121;
      window.__chat.updateAnswerControls([]);
    });
    await page.waitForSelector('#messages [data-message-id=rm_a_m120] .answer-choice-row');
    assert.deepEqual(await page.$eval('#messages [data-message-id=rm_a_m120] .answer-controls', box => [[...box.querySelectorAll('.answer-choice-pill.chosen, .answer-choice-count, .answer-choice-by')].map(node => node.textContent.trim()).join(' '), box.querySelector('a')?.getAttribute('href'), box.querySelectorAll('button').length, getComputedStyle(box.querySelector('.answer-choice-pill')).borderRadius]),
      ['Q1) a) A · Q2) a) Now (2/2) by owner', '#121', 1, '5px'], 'a submitted Open Questions answer is one rectangular row: the answers, the count, who answered');
    await openRoom(page, 'rm_b'); await opened(page); await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    assert.equal(await page.$eval('#messages [data-message-id=rm_a_m120] .answer-controls', box => [...box.querySelectorAll('.answer-choice-pill.chosen, .answer-choice-count, .answer-choice-by')].map(node => node.textContent.trim()).join(' ')), 'Q1) a) A · Q2) a) Now (2/2) by owner', 'the answer summary survives a room change from message state');
    await page.close();
  }

  // The "Other" row of an Open Questions card: its radio, label and field share one centre line (desktop and phone, plain, dark and both high-contrast themes).
  {
    const page = await mount();
    await page.evaluate(() => {
      window.__data.rooms.rm_a.messages[119] = { ...window.__data.rooms.rm_a.messages[119], author_kind: 'agent', author_id: 'agt_zed', author_name: 'zed', body: 'Choose a route', open_questions: [{ question: 'Route?', options: ['A', 'B'] }] };
    });
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await page.evaluate(() => {
      window.__chat.agents = new Map([['agt_zed', { slug: 'zed' }]]);
      window.__chat.setInbox({ answer: async () => true });
      window.__chat.updateAnswerControls([{ id: 'inb_other', rev: 1, kind: 'question', message_id: 'rm_a_m120', open_questions: [{ question: 'Route?', options: ['A', 'B'] }], free_text: true, can_decide: true }]);
    });
    await page.$eval('#messages [data-message-id=rm_a_m120] .open-questions-open', button => button.click());
    await page.waitForSelector('#open-questions-dialog[open]');
    for (const [theme, width] of [['', 1280], ['dark', 1280], ['high-contrast-dark', 1280], ['high-contrast-light', 1280], ['', 390], ['dark', 390], ['high-contrast-dark', 390], ['high-contrast-light', 390]]) {
      await page.setViewport({ width, height: 900 });
      await page.evaluate(theme => { if (theme) document.documentElement.dataset.theme = theme; else delete document.documentElement.dataset.theme; }, theme);
      await settle(page);
      const centres = await page.evaluate(() => {
        const label = document.querySelector('#open-questions-dialog .open-question-sheet label:has(input[type=text])');
        const mid = node => { const box = node.getBoundingClientRect(); return (box.top + box.bottom) / 2; };
        return { radio: mid(label.querySelector('input[type=radio]')), label: mid(label.querySelector('.open-question-option')), input: mid(label.querySelector('input[type=text]')) };
      });
      const spread = Math.max(centres.radio, centres.label, centres.input) - Math.min(centres.radio, centres.label, centres.input);
      assert.ok(spread <= 2, `the Other row's radio, label and field share a centre line in ${theme || 'plain'} at ${width}px: ${JSON.stringify(centres)}`);
    }
    await page.close();
  }

  // Opens a root's conversation the way its chip does; with replies as rows of the room the root may lie outside the loaded window, and then it is fetched as a jump would.
  const chip = (page, root) => page.evaluate(async root => {
    const node = document.querySelector(`[data-message-id=${root}] .thread-chip`);
    if (node) { node.click(); return; }
    const found = (await (await fetch(`/api/rooms/rm_a/messages?around=${root}&limit=1`)).json()).find(item => item.id === root);
    window.__open = window.__chat.openThread(found); await window.__open;
  }, root);
  // Threads. Replies of m120 are seq 131 on; the room list shows the root with a reply count and the thread panel the root and its replies.
  const addReplies = (page, count, root = 'rm_a_m120') => page.evaluate((count, root) => {
    const messages = window.__data.rooms.rm_a.messages;
    const start = messages.length;
    for (let i = 1; i <= count; i++) messages.push({ id: `rm_a_t${i}`, seq: start + i, no: start + i, room_id: 'rm_a', author_kind: 'user', author_id: 'usr_ann', author_name: 'ann', body: `reply ${i}`, created_at: new Date(Date.parse('2026-01-10T11:00:00Z') + i * 1000).toISOString(), reply_to: root, thread_root: root, thread_count: count });
    messages.find(message => message.id === root).thread_count = count;
  }, count, root);
  const panel = page => page.evaluate(() => ({ hidden: document.querySelector('#thread-panel').hidden, title: document.querySelector('#thread-panel h2').textContent, entries: [...document.querySelectorAll('#thread-messages > article.thread-entry')].map(node => node.dataset.messageId), error: document.querySelector('#thread-error').textContent, focus: window.__chat.threadForm.contains(document.activeElement) }));

  // Opening a thread shows its root and the newest page of replies in order and puts the cursor in the thread's composer; the room list's root shows the count.
  {
    const page = await mount();
    await addReplies(page, 3);
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    assert.equal(await page.evaluate(() => document.querySelector('[data-message-id=rm_a_m120] .thread-chip').textContent), '3 replies', 'the root counts its replies from the live page');
    await chip(page, 'rm_a_m120');
    await page.waitForFunction(() => document.querySelectorAll('#thread-messages > article.thread-entry').length === 4); await settle(page);
    assert.deepEqual(await panel(page), { hidden: false, title: 'Replies · 3', entries: ['rm_a_m120', 'rm_a_t1', 'rm_a_t2', 'rm_a_t3'], error: '', focus: true });
    assert.equal(await count(page, 'GET', 'thread_root=rm_a_m120&limit=100'), 1);
    await page.evaluate(() => { const draft = window.__chat.threadDraft; draft.value = 'my reply'; });
    await page.evaluate(() => window.__chat.sendThread()); await settle(page);
    assert.deepEqual([(await posts(page)).at(-1), (await panel(page)).entries.at(-1), await page.evaluate(() => window.__chat.threadDraft.value)], [{ body: 'my reply', reply_to: 'rm_a_t3' }, (await panel(page)).entries.at(-1), ''], 'a reply is posted into the thread (answering its last message) and the box empties');
    assert.equal(await page.evaluate(() => document.querySelector('[data-message-id=rm_a_m120] .thread-chip').textContent), '4 replies');
    await page.evaluate(() => { window.__holds.push({ method: 'POST', re: '/messages$' }); window.__chat.threadDraft.value = 'will fail'; window.__sendingThread = window.__chat.sendThread(); });
    await answer(page, await waitRequest(page, 'POST', '/messages$'), 500, { message: 'Thread is closed.' }); await page.evaluate(() => window.__sendingThread); await settle(page);
    assert.deepEqual([await page.evaluate(() => window.__chat.threadDraft.value), await page.evaluate(() => document.querySelector('#thread-notice .composer-notice-text')?.textContent || '')], ['will fail', 'Thread is closed.']);
    await page.$eval('#close-thread', node => node.click());
    assert.equal((await panel(page)).hidden, true);
    await page.close();
  }

  // A thread reply is cleared from its box at the start too: the late response never wipes a reply typed since, and a failure restores the sent text only when the box is still empty.
  {
    const page = await mount();
    await addReplies(page, 3);
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await chip(page, 'rm_a_m120');
    await page.waitForFunction(() => document.querySelectorAll('#thread-messages > article.thread-entry').length === 4); await settle(page);
    await hold(page, 'POST', '/messages$');
    await page.evaluate(() => { window.__chat.threadDraft.value = 'racing reply'; window.__sendingThread = window.__chat.sendThread(); });
    const held = await waitRequest(page, 'POST', '/messages$');
    assert.equal(await page.evaluate(() => window.__chat.threadDraft.value), '', 'the reply box empties when its send starts');
    await page.evaluate(() => { window.__chat.threadDraft.value = 'typed since'; });
    await serve(page, held); await page.evaluate(() => window.__sendingThread); await settle(page);
    assert.equal(await page.evaluate(() => window.__chat.threadDraft.value), 'typed since', 'the late reply response does not wipe what was typed since');
    await hold(page, 'POST', '/messages$');
    await page.evaluate(() => { window.__chat.threadDraft.value = 'will fail'; window.__sendingThread = window.__chat.sendThread(); });
    const failing = await waitRequest(page, 'POST', '/messages$');
    await answer(page, failing, 500, { message: 'Thread is closed.' }); await page.evaluate(() => window.__sendingThread); await settle(page);
    assert.deepEqual([await page.evaluate(() => window.__chat.threadDraft.value), await page.evaluate(() => document.querySelector('#thread-notice .composer-notice-text')?.textContent || '')], ['will fail', 'Thread is closed.'], 'a failed reply restores its text when nothing newer was typed');
    await hold(page, 'POST', '/messages$');
    await page.evaluate(() => { window.__chat.threadDraft.value = 'will fail'; window.__sendingThread = window.__chat.sendThread(); });
    const failingAgain = await waitRequest(page, 'POST', '/messages$');
    await page.evaluate(() => { window.__chat.threadDraft.value = 'typed since'; });
    await answer(page, failingAgain, 500, { message: 'Thread is closed.' }); await page.evaluate(() => window.__sendingThread); await settle(page);
    assert.deepEqual([await page.evaluate(() => window.__chat.threadDraft.value), await page.evaluate(() => document.querySelector('#thread-notice .composer-notice-text')?.textContent || '')], ['typed since', 'Thread is closed.'], 'a failed reply does not replace text typed while it was out');
    await page.close();
  }

  // A thread that is still loading when the room changes, the thread is closed or the chat is reset draws nothing and leaves the panel alone.
  for (const how of ['open', 'close', 'reset']) {
    const page = await mount();
    await addReplies(page, 3);
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await hold(page, 'GET', 'thread_root=');
    await chip(page, 'rm_a_m120');
    const held = await waitRequest(page, 'GET', 'thread_root=');
    if (how === 'open') { await openRoom(page, 'rm_b'); await opened(page); } else if (how === 'close') await page.$eval('#close-thread', node => node.click()); else await page.evaluate(() => window.__chat.reset());
    await settle(page);
    await serve(page, held); await settle(page);
    assert.deepEqual([(await panel(page)).entries.filter(id => id !== 'rm_a_m120'), (await panel(page)).error, await count(page, 'GET', 'thread_root=.*after=')], [[], '', 0], `${how}: a late thread page is not drawn`);
    await page.close();
  }

  // A long thread opens on its newest 100 replies, older ones come as the panel is scrolled to the top.
  {
    const page = await mount();
    await addReplies(page, 130);
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await chip(page, 'rm_a_m120');
    await page.waitForFunction(() => document.querySelectorAll('#thread-messages > article.thread-entry').length === 101); await settle(page);
    assert.deepEqual(await page.evaluate(() => [document.querySelector('#thread-messages').dataset.hasOlder, document.querySelector('#thread-messages > article:nth-child(2)').dataset.messageId]), ['true', 'rm_a_t31']);
    await page.evaluate(() => { document.querySelector('#thread-messages').scrollTop = 0; });
    await page.waitForFunction(() => document.querySelectorAll('#thread-messages > article.thread-entry').length === 131, { timeout: 5000 }); await settle(page);
    assert.deepEqual(await page.evaluate(() => [document.querySelector('#thread-messages').dataset.hasOlder, document.querySelector('#thread-messages > article:nth-child(2)').dataset.messageId]), ['false', 'rm_a_t1']);
    await page.close();
  }

  // An older page of replies still loading when the thread closes, the room changes or the chat is reset is dropped.
  for (const how of ['close', 'open', 'reset']) {
    const page = await mount();
    await addReplies(page, 130);
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await chip(page, 'rm_a_m120');
    await page.waitForFunction(() => document.querySelectorAll('#thread-messages > article.thread-entry').length === 101); await settle(page);
    await hold(page, 'GET', 'thread_root=.*before=');
    await page.evaluate(() => { document.querySelector('#thread-messages').scrollTop = 0; });
    const held = await waitRequest(page, 'GET', 'thread_root=.*before=');
    if (how === 'close') await page.$eval('#close-thread', node => node.click()); else if (how === 'open') { await openRoom(page, 'rm_b'); await opened(page); await settle(page); } else await page.evaluate(() => window.__chat.reset());
    const reads = await count(page, 'GET', 'thread_root=');
    await serve(page, held); await settle(page);
    assert.equal(await count(page, 'GET', 'thread_root='), reads, `${how}: no read follows`);
    assert.deepEqual([(await panel(page)).entries.length, (await panel(page)).error, await page.evaluate(() => window.__chat.loadingOlderThread)], [0, '', false], `${how}: a late older page is dropped`);
    await page.close();
  }

  // A reply still being sent when its thread is closed, its room left or the chat reset changes nothing; a failure of the thread's page says nothing then.
  for (const how of ['close', 'open', 'reset']) {
    const page = await mount();
    await addReplies(page, 2);
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await chip(page, 'rm_a_m120');
    await page.waitForFunction(() => document.querySelectorAll('#thread-messages > article.thread-entry').length === 3); await settle(page);
    await hold(page, 'POST', '/messages$');
    await page.evaluate(() => { window.__chat.threadDraft.value = 'sent late'; window.__sendingThread = window.__chat.sendThread(); });
    const held = await waitRequest(page, 'POST', '/messages$');
    if (how === 'close') await page.$eval('#close-thread', node => node.click()); else if (how === 'open') { await openRoom(page, 'rm_b'); await opened(page); } else await page.evaluate(() => window.__chat.reset());
    await settle(page);
    await page.evaluate(() => { window.__chat.threadDraft.value = 'typed since'; });
    await serve(page, held); await page.evaluate(() => window.__sendingThread); await settle(page);
    assert.deepEqual([await page.evaluate(() => window.__chat.threadDraft.value), await page.evaluate(() => [...window.__chat.messages.keys()].filter(id => /_m(131|132|133)$|_new/.test(id) || window.__chat.messages.get(id)?.body === 'sent late')), (await panel(page)).entries], ['typed since', [], []], `${how}: a late thread reply neither clears the box nor lands in a panel`);
    await page.close();
    const failing = await mount();
    await addReplies(failing, 2);
    await openRoom(failing, 'rm_a'); await opened(failing); await settle(failing);
    await failing.evaluate(() => { window.__holds.push({ method: 'POST', re: '/messages$' }); });
    await chip(failing, 'rm_a_m120');
    await failing.waitForFunction(() => document.querySelectorAll('#thread-messages > article.thread-entry').length === 3); await settle(failing);
    await failing.evaluate(() => { window.__chat.threadDraft.value = 'will fail'; window.__sendingThread = window.__chat.sendThread(); });
    const bad = await waitRequest(failing, 'POST', '/messages$');
    if (how === 'close') await failing.$eval('#close-thread', node => node.click()); else if (how === 'open') { await openRoom(failing, 'rm_b'); await opened(failing); } else await failing.evaluate(() => window.__chat.reset());
    await answer(failing, bad, 500, { message: 'Too late.' }); await failing.evaluate(() => window.__sendingThread); await settle(failing);
    assert.equal(await failing.evaluate(() => document.querySelector('#thread-notice .composer-notice-text')?.textContent || ''), how === 'close' ? 'Too late.' : '', `${how}: a failed reply says so only in the room it was sent from`);
    await failing.close();
  }
  for (const how of ['close', 'open']) {
    const page = await mount();
    await addReplies(page, 2);
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await hold(page, 'GET', 'thread_root=');
    await chip(page, 'rm_a_m120');
    const held = await waitRequest(page, 'GET', 'thread_root=');
    if (how === 'close') await page.$eval('#close-thread', node => node.click()); else { await openRoom(page, 'rm_b'); await opened(page); }
    await answer(page, held, 500, { message: 'Thread unavailable.' }); await settle(page);
    assert.equal((await panel(page)).error, '', `${how}: a failed thread page says nothing once the thread is gone`);
    await page.close();
  }

  // An older page of one thread that finishes after another thread was opened does not clear the second thread's own loading state.
  {
    const page = await mount();
    await addReplies(page, 130);
    await addReplies(page, 130, 'rm_a_m110');
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await chip(page, 'rm_a_m120');
    await page.waitForFunction(() => document.querySelectorAll('#thread-messages > article.thread-entry').length === 101); await settle(page);
    await hold(page, 'GET', 'thread_root=rm_a_m120.*before=');
    await page.evaluate(() => { document.querySelector('#thread-messages').scrollTop = 0; });
    const first = await waitRequest(page, 'GET', 'thread_root=rm_a_m120.*before=');
    await chip(page, 'rm_a_m110');
    await page.waitForFunction(() => document.querySelector('#thread-messages > article')?.dataset.messageId === 'rm_a_m110' && document.querySelectorAll('#thread-messages > article.thread-entry').length === 101); await settle(page);
    await hold(page, 'GET', 'thread_root=rm_a_m110.*before=');
    await page.evaluate(() => { document.querySelector('#thread-messages').scrollTop = 0; });
    await waitRequest(page, 'GET', 'thread_root=rm_a_m110.*before=');
    await serve(page, first); await settle(page);
    assert.deepEqual(await page.evaluate(() => [window.__chat.loadingOlderThread, window.__chat.threadRoot.id, document.querySelectorAll('#thread-messages > article.thread-entry').length]), [true, 'rm_a_m110', 101], 'the first thread\'s late page neither draws nor ends the second thread\'s load');
    await page.close();
  }

  // Live replies: one for the open thread joins the panel and the root's count; one for a thread that is not open only raises the count.
  {
    const page = await mount();
    await addReplies(page, 2);
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await chip(page, 'rm_a_m120');
    await page.waitForFunction(() => document.querySelectorAll('#thread-messages > article.thread-entry').length === 3); await settle(page);
    await page.evaluate(() => { const messages = window.__data.rooms.rm_a.messages; messages.push({ id: 'rm_a_live', seq: messages.length + 1, no: messages.length + 1, room_id: 'rm_a', author_kind: 'user', author_id: 'usr_ann', author_name: 'ann', body: 'live reply', created_at: '2026-01-10T12:00:00Z', reply_to: 'rm_a_m120', thread_root: 'rm_a_m120', thread_count: 3 }); return window.__chat.refreshMessages(); });
    await settle(page);
    assert.deepEqual([(await panel(page)).entries.at(-1), await page.evaluate(() => document.querySelector('[data-message-id=rm_a_m120] .thread-chip').textContent), (await panel(page)).title], ['rm_a_live', '3 replies', 'Replies · 3']);
    await page.evaluate(() => { const messages = window.__data.rooms.rm_a.messages; messages.push({ id: 'rm_a_other', seq: messages.length + 1, no: messages.length + 1, room_id: 'rm_a', author_kind: 'user', author_id: 'usr_ann', author_name: 'ann', body: 'other reply', created_at: '2026-01-10T12:01:00Z', reply_to: 'rm_a_m110', thread_root: 'rm_a_m110', thread_count: 1 }); return window.__chat.refreshMessages(); });
    await settle(page);
    assert.deepEqual([await page.evaluate(() => document.querySelector('[data-message-id=rm_a_m110] .thread-chip').textContent), (await panel(page)).entries.length], ['1 reply', 4]);
    await page.close();
  }

  // A reply is a row of the room like any message: a jump to it shows that row (flashing) and leaves the panel alone; opening its conversation from the reply opens
  // its root's panel with the reply in view.
  {
    const page = await mount();
    await addReplies(page, 130);
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await page.evaluate(() => window.__chat.jumpToMessage('rm_a_t5')); await settle(page);
    assert.deepEqual(await page.evaluate(() => [document.querySelector('#thread-panel').hidden, !!document.querySelector('#messages [data-message-id=rm_a_t5]'), document.querySelector('#messages [data-message-id=rm_a_t5] .chat-msg-bubble')?.classList.contains('message-flash')]), [true, true, true], 'a jump to a reply shows its row in the room');
    await page.evaluate(() => { window.__open = window.__chat.openConversation(window.__chat.messages.get('rm_a_t5')); }); await page.evaluate(() => window.__open); await settle(page);
    assert.deepEqual(await page.evaluate(() => [document.querySelector('#thread-panel').hidden, window.__chat.threadRoot?.id, !!document.querySelector('#thread-messages [data-message-id=rm_a_t5]')]), [false, 'rm_a_m120', true], 'a reply opens its root conversation with itself in it');
    await page.close();
  }

  // Reactions. A message that carries its reactions shows them without a request; one that does not asks for them. Entries group by emoji with a count, the
  // names as the tooltip, and the viewer's own pressed; a click on a pill adds or removes the viewer's reaction and reads the pills again.
  const pills = (page, id) => page.evaluate(id => [...document.querySelectorAll(`[data-message-id=${id}] .reaction-pill`)].map(node => [node.textContent, node.title, node.getAttribute('aria-pressed'), node.dataset.emoji]), id);
  const reactionRoom = async () => {
    const page = await mount();
    await page.evaluate(() => {
      window.__data.rooms.rm_a.messages[129].reactions = [{ emoji: '👍', member_kind: 'user', member_id: 'usr_ann', member_name: 'ann' }, { emoji: '👍', member_kind: 'user', member_id: 'usr_me', member_name: 'me' }, { emoji: '🎉', member_kind: 'agent', member_id: 'agt_zed', member_name: 'zed' }];
      window.__data.reactions.rm_a_m129 = [{ emoji: '👀', member_kind: 'user', member_id: 'usr_ann', member_name: 'ann' }];
    });
    return page;
  };
  {
    const page = await reactionRoom();
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    assert.deepEqual(await pills(page, 'rm_a_m130'), [['👍 2', 'ann, me', 'true', '👍'], ['🎉 1', 'zed', 'false', '🎉']]);
    assert.deepEqual(await pills(page, 'rm_a_m129'), [['👀 1', 'ann', 'false', '👀']], 'a message without its reactions asks for them');
    assert.equal(await count(page, 'GET', '/api/messages/rm_a_m130/reactions'), 0, 'a message that carries them does not');
    assert.equal(await count(page, 'GET', '/api/messages/rm_a_m129/reactions'), 1);
    await page.$eval('[data-message-id=rm_a_m130] .reaction-pill[data-emoji="👍"]', node => node.click()); await settle(page);
    assert.deepEqual([await count(page, 'DELETE', '/api/messages/rm_a_m130/reactions/'), await pills(page, 'rm_a_m130')], [1, [['👍 1', 'ann', 'false', '👍'], ['🎉 1', 'zed', 'false', '🎉']]], 'my own pill removes my reaction');
    await page.$eval('[data-message-id=rm_a_m130] .reaction-pill[data-emoji="🎉"]', node => node.click()); await settle(page);
    assert.deepEqual([await count(page, 'PUT', '/api/messages/rm_a_m130/reactions/'), (await pills(page, 'rm_a_m130')).at(-1)], [1, ['🎉 2', 'zed, me', 'true', '🎉']], 'someone else\'s pill adds mine');
    await page.$eval('[data-message-id=rm_a_m130] .chat-msg-bubble', node => node.scrollIntoView());
    await hover(page, '[data-message-id=rm_a_m130] .chat-msg-bubble'); // a row's toolbar is made when the row is reached
    await page.$eval('[data-message-id=rm_a_m130] .message-quick[data-emoji="✅"]', node => node.click()); await settle(page);
    assert.deepEqual((await pills(page, 'rm_a_m130')).map(pill => pill[3]), ['👍', '🎉', '✅'], 'a quick reaction from the message actions');
    await page.close();
  }

  // The automatic read of a message's reactions that is still out when another room is opened or the chat is reset draws no pill, says nothing and starts
  // nothing in the new view, answered well.
  for (const how of ['open', 'reset']) {
    const page = await reactionRoom();
    await hold(page, 'GET', '/api/messages/rm_a_m129/reactions');
    await openRoom(page, 'rm_a');
    const held = await waitRequest(page, 'GET', '/api/messages/rm_a_m129/reactions');
    await opened(page);
    if (how === 'open') { await openRoom(page, 'rm_b'); await opened(page); } else { await page.evaluate(() => window.__chat.reset()); await openRoom(page, 'rm_b'); await opened(page); }
    await settle(page);
    const before = errors.length, reads = await page.evaluate(() => window.__requests.length);
    await serve(page, held); await settle(page);
    assert.deepEqual([await page.evaluate(() => document.querySelectorAll('.reaction-pill').length), await page.evaluate(() => document.querySelector('#chat-error').textContent), await page.evaluate(() => window.__requests.length) - reads, errors.slice(before), await page.evaluate(() => window.__chat.reactions.has('rm_a_m129'))], [0, '', 0, [], false], `${how}: a late reactions read changes nothing and is not kept`);
    await page.close();
  }

  // A reaction change still out when another room is opened or the chat is reset reads nothing afterwards and says nothing, answered well or badly; in its
  // own room a failure is told.
  for (const how of ['open', 'reset']) {
    for (const outcome of ['ok', 'fail']) {
      const page = await reactionRoom();
      await openRoom(page, 'rm_a'); await opened(page); await settle(page);
      await hold(page, 'PUT', '/reactions/');
      await page.$eval('[data-message-id=rm_a_m130] .reaction-pill[data-emoji="🎉"]', node => node.click());
      const held = await waitRequest(page, 'PUT', '/reactions/');
      if (how === 'open') { await openRoom(page, 'rm_b'); await opened(page); } else { await page.evaluate(() => window.__chat.reset()); await openRoom(page, 'rm_b'); await opened(page); }
      await settle(page);
      const reads = await count(page, 'GET', '/api/messages/');
      if (outcome === 'ok') await serve(page, held); else await answer(page, held, 500, { message: 'Reaction refused.' });
      await settle(page);
      assert.deepEqual([await count(page, 'GET', '/api/messages/'), await page.evaluate(() => document.querySelector('#chat-error').textContent)], [reads, ''], `${how}/${outcome}: a late reaction answer reads nothing and says nothing`);
      await page.close();
    }
  }
  {
    const page = await reactionRoom();
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await hold(page, 'PUT', '/reactions/');
    await page.$eval('[data-message-id=rm_a_m130] .reaction-pill[data-emoji="🎉"]', node => node.click());
    await answer(page, await waitRequest(page, 'PUT', '/reactions/'), 403, { message: 'Viewers cannot react.' }); await settle(page);
    assert.equal(await page.evaluate(() => document.querySelector('#chat-error').textContent), 'Viewers cannot react.');
    await page.close();
  }

  // The read of a message's reactions that fails (the room's server is down, the message is gone) is not an error of the page: the message shows without
  // pills and the rest of the room draws.
  {
    const page = await mount();
    await hold(page, 'GET', '/api/messages/rm_a_m129/reactions');
    await openRoom(page, 'rm_a');
    const failing = await waitRequest(page, 'GET', '/api/messages/rm_a_m129/reactions');
    await opened(page);
    const before = errors.length;
    await answer(page, failing, 500, { message: 'Reactions are unavailable.' }); await settle(page); await settle(page);
    assert.deepEqual([errors.slice(before), await pills(page, 'rm_a_m129'), await ids(page).then(list => list.length)], [[], [], 100], 'a failed read of the reactions is quiet');
    await page.close();
  }

  // The same read that fails (and the one that fails after the room changed or the chat was reset) is quiet in the new view.
  for (const how of ['open', 'reset']) {
    const page = await reactionRoom();
    await hold(page, 'GET', '/api/messages/rm_a_m129/reactions');
    await openRoom(page, 'rm_a');
    const held = await waitRequest(page, 'GET', '/api/messages/rm_a_m129/reactions');
    await opened(page);
    if (how === 'open') { await openRoom(page, 'rm_b'); await opened(page); } else { await page.evaluate(() => window.__chat.reset()); await openRoom(page, 'rm_b'); await opened(page); }
    await settle(page);
    const before = errors.length, reads = await page.evaluate(() => window.__requests.length);
    await answer(page, held, 500, { message: 'Reactions are unavailable.' }); await settle(page); await settle(page);
    assert.deepEqual([await page.evaluate(() => document.querySelectorAll('.reaction-pill').length), await page.evaluate(() => document.querySelector('#chat-error').textContent), await page.evaluate(() => window.__requests.length) - reads, errors.slice(before)], [0, '', 0, []], `${how}: a late failed reactions read is quiet`);
    await page.close();
  }

  // Keyboard. The arrows, Home and End move between the buttons of a focused message's action bar and wrap; Up in an empty composer walks back through the
  // viewer's own messages, Down walks forward and past the newest restores what was being written, Escape restores it too; Enter sends and Shift+Enter
  // does not.
  {
    const page = await mount({ plain: true });
    await page.evaluate(() => { for (const [seq, body] of [[121, 'mine one'], [124, 'mine two'], [127, 'mine two'], [129, 'mine three']]) Object.assign(window.__data.rooms.rm_a.messages[seq - 1], { author_id: 'usr_me', author_name: 'me', body }); });
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    for (const id of ['rm_a_m120', 'rm_a_m121']) {
      await hover(page, `[data-message-id=${id}] .chat-msg-bubble`);
      assert.equal(await page.$eval(`[data-message-id=${id}]`, row => {
        const bubble = row.querySelector('.chat-msg-bubble').getBoundingClientRect();
        const actions = row.querySelector('.message-actions').getBoundingClientRect();
        const parts = [...row.querySelectorAll('.chat-msg-header *')].map(node => node.getBoundingClientRect()).filter(box => box.width > 0 && box.height > 0);
        const header = { left: Math.min(...parts.map(box => box.left)), right: Math.max(...parts.map(box => box.right)), top: Math.min(...parts.map(box => box.top)), bottom: Math.max(...parts.map(box => box.bottom)) };
        const clear = actions.right <= header.left + 1 || actions.left >= header.right - 1 || actions.bottom <= header.top + 1 || actions.top >= header.bottom - 1;
        // Every toolbar is at the bubble's top-right corner; someone else's sender line is at the left, clear of it, and the viewer's own
        // right-aligned line is covered at its right end, which the owner accepts.
        return Math.abs(bubble.right - actions.right - 6) < 2 && (row.classList.contains('self') || clear) ? true : JSON.stringify({ self: row.classList.contains('self'), bubble, actions, header });
      }), true, `message actions sit at the bubble's top-right corner for ${id}`);
    }
    await hover(page, '[data-message-id=rm_a_m120] .chat-msg-bubble');
    await page.evaluate(() => { const bar = document.querySelector('[data-message-id=rm_a_m120] .message-actions'); window.__buttons = [...bar.querySelectorAll('button')].filter(button => !button.closest('[hidden]')).map(button => button.getAttribute('aria-label')); bar.querySelector('button').focus(); });
    const focused = () => page.evaluate(() => document.activeElement.getAttribute('aria-label'));
    const labels = await page.evaluate(() => window.__buttons);
    assert.ok(labels.length >= 4, 'the bar has its buttons');
    await page.keyboard.press('ArrowRight'); assert.equal(await focused(), labels[1]);
    await page.keyboard.press('End'); assert.equal(await focused(), labels.at(-1));
    await page.keyboard.press('ArrowRight'); assert.equal(await focused(), labels[0], 'wraps after the last');
    await page.keyboard.press('ArrowLeft'); assert.equal(await focused(), labels.at(-1), 'wraps before the first');
    await page.keyboard.press('Home'); assert.equal(await focused(), labels[0]);
    await page.focus('#composer textarea[name=body]');
    const draft = () => draftText(page);
    await page.keyboard.press('ArrowUp'); assert.equal(await draft(), 'mine three');
    await page.keyboard.press('ArrowUp'); assert.equal(await draft(), 'mine two', 'consecutive duplicates are one entry');
    await page.keyboard.press('ArrowUp'); assert.equal(await draft(), 'mine one');
    await page.keyboard.press('ArrowDown'); assert.equal(await draft(), 'mine two');
    await page.keyboard.press('Escape'); assert.equal(await draft(), '', 'Escape restores what was being written');
    await page.keyboard.type('draft in progress'); await page.evaluate(() => { const draft = document.querySelector('#composer textarea[name=body]'); draft.setSelectionRange(0, 0); });
    await page.keyboard.press('ArrowUp'); assert.equal(await draft(), 'mine three', 'Up at the start of a draft recalls too');
    await page.keyboard.press('ArrowDown'); await page.keyboard.press('ArrowDown'); await page.keyboard.press('ArrowDown'); await page.keyboard.press('ArrowDown');
    assert.equal(await draft(), 'draft in progress', 'past the newest the draft is back');
    await page.keyboard.down('Shift'); await page.keyboard.press('Enter'); await page.keyboard.up('Shift');
    assert.deepEqual([await posts(page), (await draft()).includes('\n')], [[], true], 'Shift+Enter is a new line');
    await typeDraft(page, 'sent with enter'); await page.focus('#composer textarea[name=body]'); await page.keyboard.press('Enter'); await settle(page);
    assert.deepEqual([(await posts(page)).map(post => post.body), await draft()], [['sent with enter'], '']);
    await page.close();
  }

  // The same history in the rich composer (the editor has the focus and the caret, not the textarea) and in the thread panel's composer, over that conversation's own
  // messages. The keys are the editor's own: Up at the start of the document, Down at its end, a picker that is open keeps them, a modifier or composing is no history.
  {
    const page = await mount();
    await page.evaluate(() => { for (const [seq, body] of [[121, 'mine one'], [124, 'mine two'], [129, 'mine three']]) Object.assign(window.__data.rooms.rm_a.messages[seq - 1], { author_id: 'usr_me', author_name: 'me', body }); });
    await addReplies(page, 3);
    await page.evaluate(() => { const messages = window.__data.rooms.rm_a.messages; for (const [id, body] of [['rm_a_t1', 'thread mine one'], ['rm_a_t3', 'thread mine two']]) Object.assign(messages.find(message => message.id === id), { author_id: 'usr_me', author_name: 'me', body }); });
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await page.waitForSelector('#composer .ProseMirror');
    const text = (thread = false) => page.evaluate(thread => (thread ? window.__chat.threadFormatting : window.__chat.formatting).input.value, thread);
    const press = async (key, modifier) => { if (modifier) await page.keyboard.down(modifier); await page.keyboard.press(key); if (modifier) await page.keyboard.up(modifier); await settle(page); };
    await page.focus('#composer .ProseMirror');
    // (A reply is a message of the room, so the room's history has the conversation's own replies too, in the order they were sent.)
    await press('ArrowUp'); assert.equal(await text(), 'thread mine two', 'Up in an empty rich composer recalls the newest own message');
    await press('ArrowUp'); assert.equal(await text(), 'thread mine one');
    await press('ArrowUp'); assert.equal(await text(), 'mine three');
    await press('ArrowDown'); assert.equal(await text(), 'thread mine one');
    await press('Escape'); assert.equal(await text(), '', 'Escape puts the draft back');
    await page.keyboard.type('line one'); await page.keyboard.down('Shift'); await page.keyboard.press('Enter'); await page.keyboard.up('Shift'); await page.keyboard.type('line two'); await settle(page);
    await press('ArrowUp'); assert.equal(await text(), 'line one\nline two', 'Up from the second line of a draft moves the caret, it is not history');
    await page.evaluate(() => window.__chat.formatting.input.setSelectionRange(0, 0)); await press('ArrowUp'); assert.equal(await text(), 'thread mine two', 'at the very start of the document it is');
    for (let i = 0; i < 2; i++) await press('ArrowDown');
    assert.equal(await text(), 'line one\nline two', 'past the newest the draft is back');
    await press('Escape'); await page.evaluate(() => { window.__chat.formatting.input.value = ''; });
    await press('ArrowUp', 'Control'); assert.equal(await text(), '', 'a modifier makes it no history');
    // A formatted draft survives a walk: Up saves the editor's document, and Escape (or Down past the newest) puts it back as it was, with its bold and list; a recalled
    // message that has formatting loads as formatting, not as asterisks.
    await page.evaluate(() => { window.__chat.formatting.input.value = ''; });
    await page.evaluate(() => window.__chat.formatting.loadMarkdown('plain start **bold draft**\n\n- item a\n- item b'));
    const shape = () => page.evaluate(() => { const root = document.querySelector('#composer .ProseMirror'); return { strong: [...root.querySelectorAll('strong')].map(node => node.textContent), items: [...root.querySelectorAll('li')].map(node => node.textContent), markdown: window.__chat.draft.value }; });
    const drafted = await shape();
    assert.deepEqual([drafted.strong, drafted.items], [['bold draft'], ['item a', 'item b']], `the formatted draft is in the editor as formatting: ${JSON.stringify(drafted)}`);
    await page.focus('#composer .ProseMirror'); await page.evaluate(() => window.__chat.formatting.input.setSelectionRange(0, 0));
    await press('ArrowUp');
    const recalled = await shape();
    assert.ok(recalled.strong.length > 0 || recalled.items.length > 0 || recalled.markdown.length > 0, 'something was recalled');
    await press('Escape');
    const restored = await shape();
    assert.deepEqual([restored.strong, restored.items, restored.markdown], [drafted.strong, drafted.items, drafted.markdown], `Escape puts the formatted draft back as it was: ${JSON.stringify(restored)}`);
    await page.evaluate(() => window.__chat.formatting.input.setSelectionRange(0, 0)); await press('ArrowUp');
    for (let i = 0; i < 6; i++) await press('ArrowDown');
    const back = await shape();
    assert.deepEqual([back.strong, back.items, back.markdown], [drafted.strong, drafted.items, drafted.markdown], `and so does Down past the newest: ${JSON.stringify(back)}`);
    // A recalled message with formatting is loaded as formatting.
    await page.evaluate(() => { window.__chat.formatting.input.value = ''; });
    await page.evaluate(() => { const own = window.__chat.messages.get('rm_a_m129'); own.body = 'a **bold** word and a list:\n\n- one\n- two'; });
    await page.evaluate(() => window.__chat.formatting.loadMarkdown(''));
    await page.focus('#composer .ProseMirror'); await press('ArrowUp'); await press('ArrowUp'); await press('ArrowUp');
    const fromHistory = await shape();
    assert.ok(fromHistory.strong.includes('bold') && fromHistory.items.length === 2, `a recalled message keeps its formatting: ${JSON.stringify(fromHistory)}`);
    await page.evaluate(() => { window.__chat.formatting.input.value = ''; window.__chat.recall.index = null; });
    // An open picker keeps the arrow keys.
    await page.keyboard.type('@'); await settle(page);
    const open = await page.evaluate(() => window.__chat.mentionAutocomplete.popup.hidden === false);
    if (open) { await press('ArrowUp'); assert.equal(await text(), '@', 'the open mention picker takes Up'); }
    await page.evaluate(() => { window.__chat.formatting.input.value = ''; });
    // The thread panel: the same over the conversation's own messages (the room's own messages are not in it).
    await page.$eval('[data-message-id=rm_a_m120] .thread-chip', node => node.click());
    await page.waitForFunction(() => document.querySelectorAll('#thread-messages > article.thread-entry').length === 4); await settle(page);
    await page.waitForSelector('#thread-composer .ProseMirror');
    await page.focus('#thread-composer .ProseMirror');
    await press('ArrowUp'); assert.equal(await text(true), 'thread mine two', 'Up in the thread composer recalls the newest own message of the conversation');
    await press('ArrowUp'); assert.equal(await text(true), 'thread mine one');
    await press('ArrowUp'); assert.equal(await text(true), 'thread mine one', 'and stays at the oldest');
    await press('ArrowDown'); await press('ArrowDown'); assert.equal(await text(true), '', 'past the newest the (empty) draft is back');
    assert.equal(await text(), '', 'the room composer is untouched');
    await page.close();
  }

  // Enter on a touch screen with no fine pointer makes a new line and the send button sends; with a fine pointer Enter sends. It is read at every key, so a device that gets a
  // pointer behaves like a desktop at once. Both composers (room and thread panel), the rich editor and the plain textarea, and an open picker still takes Enter.
  for (const plain of [false, true]) {
    const page = await mount(plain ? { plain: true } : {});
    await addReplies(page, 3);
    // The page has no touch device: the media query that asks is answered by a switch the test flips.
    await page.evaluate(() => { const ask = window.matchMedia.bind(window); window.__coarse = true; window.matchMedia = query => (/hover:\s*none/.test(query) && /pointer:\s*coarse/.test(query) ? { matches: window.__coarse, media: query, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {} } : ask(query)); });
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    const room = plain ? '#composer textarea[name=body]' : '#composer .ProseMirror', thread = plain ? '#thread-composer textarea' : '#thread-composer .ProseMirror';
    const value = which => page.evaluate(which => (which === 'thread' ? window.__chat.threadFormatting : window.__chat.formatting).input.value, which);
    const sent = () => page.evaluate(() => window.__requests.filter(request => request.method === 'POST' && /\/messages$/.test(request.path)).length);
    const coarse = on => page.evaluate(on => { window.__coarse = on; }, on);
    // Room composer, touch: Enter is a new line and nothing is sent; the send button sends.
    if (!plain) await page.waitForSelector('#composer .ProseMirror');
    await page.focus(room); await page.keyboard.type('line one'); await page.keyboard.press('Enter'); await page.keyboard.type('line two'); await settle(page);
    assert.deepEqual([await value('room'), await sent()], ['line one\nline two', 0], `${plain ? 'plain' : 'rich'}: Enter is a new line on a touch screen, nothing is sent`);
    await page.click('#composer button[type=submit]'); await settle(page);
    assert.equal(await sent(), 1, 'the send button sends');
    // A pointer appears (a trackpad on an iPad): the next Enter sends.
    await coarse(false);
    await page.focus(room); await page.keyboard.type('now a desktop'); await page.keyboard.press('Enter'); await settle(page);
    assert.equal(await sent(), 2, 'with a fine pointer Enter sends again, with no reload');
    // Thread composer, touch.
    await coarse(true);
    await page.$eval('[data-message-id=rm_a_m120] .thread-chip', node => node.click());
    await page.waitForFunction(() => document.querySelectorAll('#thread-messages > article.thread-entry').length >= 4); await settle(page);
    if (!plain) await page.waitForSelector('#thread-composer .ProseMirror');
    await page.focus(thread); await page.keyboard.type('reply one'); await page.keyboard.press('Enter'); await page.keyboard.type('reply two'); await settle(page);
    assert.deepEqual([await value('thread'), await sent()], ['reply one\nreply two', 2], 'the thread composer: Enter is a new line too');
    await page.click('#thread-composer button[type=submit]'); await settle(page);
    assert.equal(await sent(), 3, 'its send button sends');
    await coarse(false);
    await page.focus(thread); await page.keyboard.type('thread desktop'); await page.keyboard.press('Enter'); await settle(page);
    assert.equal(await sent(), 4, 'the thread composer sends with Enter again with a fine pointer');
    // Shift+Enter is a new line either way, and an open picker still takes Enter on a touch screen.
    await coarse(true);
    await page.focus(room); await page.keyboard.type('@'); await settle(page);
    const open = await page.evaluate(() => window.__chat.mentionAutocomplete.popup.hidden === false);
    if (open) { const before = await value('room'); await page.keyboard.press('Enter'); await settle(page); assert.notEqual(await value('room'), before, 'Enter picks in an open picker'); assert.equal(await sent(), 4, 'and sends nothing'); }
    await page.close();
  }

  // The reader's place survives a live update: the composer keeps its text and caret and the focus, the thread's composer keeps its text, and a button of
  // a message row that has the focus keeps it while rows are added below, and after an older page is put above.
  {
    const page = await mount({ plain: true });
    await addReplies(page, 2);
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await chip(page, 'rm_a_m120');
    await page.waitForFunction(() => document.querySelectorAll('#thread-messages > article.thread-entry').length === 3); await settle(page);
    await page.evaluate(() => { window.__chat.threadDraft.value = 'thread draft'; });
    await page.focus('#composer textarea[name=body]'); await page.keyboard.type('main draft'); await page.keyboard.press('Home');
    await page.evaluate(() => { const messages = window.__data.rooms.rm_a.messages; messages.push({ id: 'rm_a_live', seq: messages.length + 1, no: messages.length + 1, room_id: 'rm_a', author_kind: 'user', author_id: 'usr_ann', author_name: 'ann', body: 'live', created_at: '2026-01-10T12:00:00Z', reply_to: '', thread_root: '' }); return window.__chat.refreshMessages(); });
    await settle(page);
    assert.deepEqual(await page.evaluate(() => { const draft = document.querySelector('#composer textarea[name=body]'); return [document.activeElement === draft, draft.value, draft.selectionStart, window.__chat.threadDraft.value, !!document.querySelector('[data-message-id=rm_a_live]')]; }), [true, 'main draft', 0, 'thread draft', true]);
    await page.evaluate(() => { const list = document.querySelector('#messages'); list.dispatchEvent(new WheelEvent('wheel', { bubbles: true })); list.scrollTop = 0; });
    await hover(page, '[data-message-id=rm_a_m40] .chat-msg-bubble'); // the row's toolbar is made when it is reached
    await page.evaluate(() => document.querySelector('[data-message-id=rm_a_m40] .message-action').focus());
    await page.evaluate(() => { window.__focus = document.activeElement; });
    await page.waitForFunction(() => document.querySelector('#messages > article:first-child')?.dataset.messageId === 'rm_a_m1'); await settle(page);
    assert.equal(await page.evaluate(() => document.activeElement === window.__focus), true, 'a button of a row keeps the focus when an older page is put above');
    await page.close();
  }

  // The room panel: rename, the memory setting, the worktree, archive and reopen, leaving a chat, removing a room and the export. Each call that is still
  // out when another room is opened or the chat is reset changes nothing in what the reader sees now and reports nothing to the app, answered well or badly.
  const dialogOk = async page => { await page.waitForFunction(() => document.querySelector('#app-dialog')?.open); await page.evaluate(() => document.querySelector('#app-dialog .app-dialog-ok').click()); };
  const panelState = page => page.evaluate(() => ({ title: document.querySelector('#room-title').textContent, rename: document.querySelector('#room-rename-status').textContent, memory: window.__chat.memorySection.querySelector('p').textContent, worktree: window.__chat.worktreeSection.querySelector('p').textContent, info: document.querySelector('#room-info-error').textContent, error: document.querySelector('#chat-error').textContent, urls: window.__urls, calls: window.__calls.splice(0) }));
  const panelRoom = async ({ extra = {}, who = 'owner' } = {}) => {
    const page = await mount();
    await page.evaluate(() => { window.__mutations = []; window.__chat.onRoomMutation = room => window.__mutations.push(['mutation', room.id, room.lifecycle]); window.__chat.onChatLeft = room => window.__mutations.push(['left', room.id]); window.__chat.onRoomRemoved = room => window.__mutations.push(['removed', room.id]); const original = URL.createObjectURL; window.__urls = 0; URL.createObjectURL = blob => { window.__urls++; return original.call(URL, blob); }; });
    await openRoom(page, 'rm_a', extra); await opened(page); await settle(page); await calls(page);
    return page;
  };
  const leave = async (page, how, extra = {}) => {
    if (how === 'open') { await openRoom(page, 'rm_b'); await opened(page); }
    else if (how === 'revisit') { await openRoom(page, 'rm_b'); await opened(page); await settle(page); await openRoom(page, 'rm_a', extra); await opened(page); }
    else if (how === 'reset-same') { await page.evaluate(() => window.__chat.reset()); await openRoom(page, 'rm_a', extra); await opened(page); }
    else { await page.evaluate(() => window.__chat.reset()); await openRoom(page, 'rm_b'); await opened(page); }
    await settle(page); await calls(page);
  };
  const cases = [
    ['rename', {}, page => page.evaluate(() => { const form = window.__chat.renameForm; form.elements.title.value = 'renamed'; window.__panel = window.__chat.saveRoomTitle(); }), 'PATCH', '^/api/rooms/rm_a$', null],
    ['memory load', {}, page => page.evaluate(() => { window.__panel = window.__chat.loadRoomMemory(); }), 'GET', '/api/projects/prj_a/memory', null],
    ['memory change', {}, page => page.evaluate(() => { const select = window.__chat.memorySection.querySelector('select'); select.disabled = false; select.value = 'off'; window.__panel = window.__chat.changeRoomMemory(); }), 'PUT', '/memory-enabled$', null],
    ['worktree load', {}, page => page.evaluate(() => { window.__panel = window.__chat.loadWorktree(); }), 'GET', '/rooms/rm_a/worktree$', null],
    ['worktree create', {}, async page => { await page.evaluate(() => { window.__panel = window.__chat.createWorktree(); }); await page.waitForFunction(() => document.querySelector('#app-dialog')?.open); await page.evaluate(() => document.querySelector('#app-dialog .app-dialog-ok').click()); }, 'POST', '/rooms/rm_a/worktree$', null],
    ['worktree cancel', {}, page => page.evaluate(() => { window.__panel = window.__chat.removeWorktree(); }), 'DELETE', '/rooms/rm_a/worktree$', null],
    ['archive', {}, async page => { await page.evaluate(() => { window.__panel = window.__chat.changeRoomLifecycle('archive'); }); await dialogOk(page); }, 'POST', '/rooms/rm_a/close$', null],
    ['reopen', { lifecycle: 'closed' }, page => page.evaluate(() => { window.__panel = window.__chat.changeRoomLifecycle('toggle'); }), 'POST', '/rooms/rm_a/reopen$', null],
    ['leave chat', { agent_chat: true }, page => page.evaluate(() => { window.__panel = window.__chat.leaveChat(); }), 'POST', '/rooms/rm_a/leave$', null],
    ['remove room', { lifecycle: 'closed' }, async page => { await page.evaluate(() => { window.__panel = window.__chat.removeRoom(); }); await dialogOk(page); }, 'DELETE', '^/api/rooms/rm_a$', null],
    ['export', {}, page => page.evaluate(() => { window.__panel = window.__chat.exportRoom('json'); }), 'GET', '/rooms/rm_a/export', null],
  ];
  {
    const page = await panelRoom();
    await page.evaluate(() => window.__chat.loadWorktree());
    await page.waitForFunction(() => !window.__chat.worktreeSection.querySelector('button.btn-danger')?.hidden);
    assert.equal(await page.evaluate(() => window.__chat.worktreeSection.querySelector('button.btn-danger').textContent), 'Remove worktree', 'a live room offers worktree removal');
    await page.evaluate(() => { window.__panel = window.__chat.removeWorktree(); });
    await page.waitForFunction(() => document.querySelector('#app-dialog')?.open);
    assert.match(await page.$eval('#app-dialog', node => node.textContent), /Archive this room and remove its worktree.*Agents homed here stop/s);
    await dialogOk(page);
    await page.waitForFunction(() => window.__requests.some(request => request.method === 'DELETE' && request.path === '/api/rooms/rm_a/worktree'));
    await page.close();
  }
  for (const [name, extra, start, method, re] of cases) {
    for (const how of ['open', 'reset', 'reset-same', 'revisit']) {
      for (const outcome of ['ok', 'fail']) {
        const page = await panelRoom({ extra });
        await hold(page, method, re);
        await start(page);
        const held = await waitRequest(page, method, re);
        await leave(page, how, extra);
        const before = await panelState(page);
        const reads = await page.evaluate(() => window.__requests.length);
        if (outcome === 'ok') await serve(page, held); else await answer(page, held, 500, { message: 'Refused.' });
        await page.evaluate(() => window.__panel.catch(() => {})); await settle(page); await settle(page);
        const after = await panelState(page);
        assert.deepEqual([after, await page.evaluate(() => window.__mutations), await page.evaluate(() => window.__requests.length) - reads], [{ ...before, calls: [] }, [], 0], `${name} ${how}/${outcome}: a late answer changes nothing and starts nothing`);
        await page.close();
      }
    }
  }
  // Archiving a room that has open child rooms asks again for the whole tree; removing the worktree of an archived room asks, and a preserved one asks
  // again to be discarded. A late answer to any of these asks nothing more and starts nothing.
  for (const how of ['open', 'reset']) {
    for (const [name, extra, start, method, re, reply] of [
      ['cascade', {}, async page => { await page.evaluate(() => { window.__panel = window.__chat.changeRoomLifecycle('archive'); }); await dialogOk(page); }, 'POST', '/rooms/rm_a/close$', [409, { error: 'open_children', message: 'Open child rooms.' }]],
      ['archived worktree', { lifecycle: 'closed' }, async page => { await page.evaluate(() => { window.__panel = window.__chat.removeWorktree(); }); await dialogOk(page); }, 'DELETE', '/rooms/rm_a/worktree$', [200, { state: 'preserved', reason: 'dirty' }]],
    ]) {
      const page = await panelRoom({ extra });
      await hold(page, method, re);
      await start(page);
      const held = await waitRequest(page, method, re);
      await leave(page, how);
      const reads = await page.evaluate(() => window.__requests.length);
      await answer(page, held, reply[0], reply[1]); await page.evaluate(() => window.__panel.catch(() => {})); await settle(page); await settle(page);
      assert.deepEqual([await page.evaluate(() => !!document.querySelector('#app-dialog')?.open), await page.evaluate(() => window.__requests.length) - reads, await page.evaluate(() => window.__mutations)], [false, 0, []], `${name} ${how}: a late answer asks nothing more and starts nothing`);
      await page.close();
    }
  }
  // A preserved worktree that the reader agrees to discard is removed with a second request; its late answer changes nothing in the room opened since.
  for (const how of ['open', 'reset']) {
    for (const outcome of ['ok', 'fail']) {
      const page = await panelRoom({ extra: { lifecycle: 'closed' } });
      await hold(page, 'DELETE', '/rooms/rm_a/worktree$');
      await page.evaluate(() => { window.__panel = window.__chat.removeWorktree(); }); await dialogOk(page);
      await answer(page, await waitRequest(page, 'DELETE', '/rooms/rm_a/worktree$'), 200, { state: 'preserved', reason: 'dirty' });
      await dialogOk(page);
      const held = await waitRequest(page, 'DELETE', '/rooms/rm_a/worktree$');
      await leave(page, how);
      const reads = await page.evaluate(() => window.__requests.length);
      if (outcome === 'ok') await serve(page, held); else await answer(page, held, 500, { message: 'Could not remove.' });
      await page.evaluate(() => window.__panel.catch(() => {})); await settle(page); await settle(page);
      assert.deepEqual([await page.evaluate(() => window.__chat.worktreeSection.querySelector('p').textContent), await page.evaluate(() => window.__requests.length) - reads], ['', 0], `forced removal ${how}/${outcome}: a late answer changes nothing and starts nothing`);
      await page.close();
    }
  }
  // A refused archive is told in the chat's own error line, and in the dialog only while the dialog is open.
  for (const dialogOpen of [false, true]) {
    const page = await panelRoom();
    if (dialogOpen) await page.evaluate(() => window.__chat.showRoomInfo());
    await hold(page, 'POST', '/rooms/rm_a/close$');
    await page.evaluate(() => { window.__panel = window.__chat.changeRoomLifecycle('archive'); }); await dialogOk(page);
    await answer(page, await waitRequest(page, 'POST', '/rooms/rm_a/close$'), 500, { message: 'The room cannot be archived.' });
    await page.evaluate(() => window.__panel); await settle(page);
    assert.deepEqual(await page.evaluate(() => [document.querySelector('#chat-error').textContent, document.querySelector('#room-info-error').textContent]), ['The room cannot be archived.', dialogOpen ? 'The room cannot be archived.' : ''], `a refused archive with the dialog ${dialogOpen ? 'open' : 'closed'}`);
    await page.close();
  }
  // A question the reader has not answered yet when the room changes or the chat is reset: answering it afterwards starts nothing.
  const asking = [
    ['create worktree', {}, page => page.evaluate(() => { window.__panel = window.__chat.createWorktree(); }), 'POST', 'worktree'],
    ['archived worktree', { lifecycle: 'closed' }, page => page.evaluate(() => { window.__panel = window.__chat.removeWorktree(); }), 'DELETE', 'worktree'],
    ['archive', {}, page => page.evaluate(() => { window.__panel = window.__chat.changeRoomLifecycle('archive'); }), 'POST', 'close'],
    ['remove room', { lifecycle: 'closed' }, page => page.evaluate(() => { window.__panel = window.__chat.removeRoom(); }), 'DELETE', 'rooms/rm_a'],
  ];
  for (const how of ['open', 'reset', 'revisit']) {
    for (const [name, extra, start, method, mark] of asking) {
      const page = await panelRoom({ extra });
      await start(page);
      await page.waitForFunction(() => document.querySelector('#app-dialog')?.open);
      await leave(page, how, extra);
      const reads = await page.evaluate(() => window.__requests.length);
      await page.evaluate(() => document.querySelector('#app-dialog .app-dialog-ok').click());
      await page.evaluate(() => window.__panel.catch(() => {})); await settle(page); await settle(page);
      assert.deepEqual([await page.evaluate(() => window.__requests.length) - reads, await page.evaluate(() => window.__mutations)], [0, []], `${name} ${how}: confirming a question after the room changed starts nothing`);
      await page.close();
    }
  }
  for (const how of ['open', 'reset', 'revisit']) {
    for (const [name, extra, start, reply] of [
      ['cascade', {}, page => page.evaluate(() => { window.__panel = window.__chat.changeRoomLifecycle('archive'); }), [409, { error: 'open_children', message: 'Open child rooms.' }]],
      ['forced worktree removal', { lifecycle: 'closed' }, page => page.evaluate(() => { window.__panel = window.__chat.removeWorktree(); }), [200, { state: 'preserved', reason: 'dirty' }]],
    ]) {
      const page = await panelRoom({ extra });
      await page.evaluate(() => { window.__holds.push({ method: 'POST', re: 'close$' }, { method: 'DELETE', re: 'worktree$' }); });
      await start(page); await dialogOk(page);
      const first = await waitRequest(page, name === 'cascade' ? 'POST' : 'DELETE', name === 'cascade' ? 'close$' : 'worktree$');
      await answer(page, first, reply[0], reply[1]);
      await page.waitForFunction(() => document.querySelector('#app-dialog')?.open);
      await leave(page, how, extra);
      const reads = await page.evaluate(() => window.__requests.length);
      await page.evaluate(() => document.querySelector('#app-dialog .app-dialog-ok').click());
      await page.evaluate(() => window.__panel.catch(() => {})); await settle(page); await settle(page);
      assert.equal(await page.evaluate(() => window.__requests.length) - reads, 0, `${name} ${how}: the second question, answered after the room changed, starts nothing`);
      await page.close();
    }
  }
  // The app's callback after an archive may take a while; a room left meanwhile keeps its own dialog open and hears nothing of the old one's result.
  for (const outcome of ['ok', 'fail']) {
    const page = await panelRoom();
    await page.evaluate(() => { window.__chat.onRoomMutation = () => new Promise((resolve, reject) => { window.__finish = outcome => (outcome === 'ok' ? resolve() : reject(new Error('The app refused.'))); }); window.__panel = window.__chat.changeRoomLifecycle('archive'); });
    await dialogOk(page);
    await page.waitForFunction(() => typeof window.__finish === 'function');
    await openRoom(page, 'rm_b'); await opened(page); await settle(page);
    await page.evaluate(() => window.__chat.showRoomInfo()); await settle(page);
    await page.evaluate(outcome => window.__finish(outcome), outcome); await page.evaluate(() => window.__panel.catch(() => {})); await settle(page);
    assert.deepEqual(await page.evaluate(() => [document.querySelector('#room-info-dialog').open, document.querySelector('#room-info-error').textContent, document.querySelector('#chat-error').textContent]), [true, '', ''], `${outcome}: the old room's result does not close or write into the new room's dialog`);
    await page.close();
  }

  // Hide takes the room off the person's lists and closes the dialog; the answer of a hide that outlives its room closes nothing.
  {
    const page = await panelRoom();
    await page.evaluate(() => { window.__hidden = []; window.__chat.setRoomPreference = async (room, field, value) => { window.__hidden.push([room.id, field, value]); return true; }; window.__chat.showRoomInfo(); });
    await settle(page);
    // The pane is inset on a desktop (24px above and below, never under the top bar or off the bottom), and Hide room is a button that says what it is (an icon and its name), with a tooltip.
    assert.deepEqual(await page.evaluate(() => { const pane = document.querySelector('#room-info-dialog .settings-pane').getBoundingClientRect(); return [Math.round(pane.top), Math.round(innerHeight - pane.bottom)]; }), [24, 24], 'the room settings pane is inset 24px from the top and the bottom of the window');
    assert.deepEqual(await page.$eval('#room-hide', el => [el.textContent.trim(), !!el.querySelector('.icon-mask-eye-off'), el.title.length > 10, el.classList.contains('btn-icon'), el.getAttribute('aria-label')]), ['', true, true, true, 'Hide room']);
    await page.$eval('#room-hide', node => node.click()); await settle(page);
    assert.deepEqual(await page.evaluate(() => [window.__hidden, document.querySelector('#room-info-dialog').open, document.querySelector('#room-hide').disabled]), [[['rm_a', 'hidden', true]], false, false]);
    await page.evaluate(() => { window.__chat.setRoomPreference = () => new Promise(resolve => { window.__hideDone = resolve; }); window.__chat.showRoomInfo(); });
    await settle(page);
    await page.$eval('#room-hide', node => node.click());
    await openRoom(page, 'rm_b'); await opened(page); await settle(page);
    await page.evaluate(() => window.__chat.showRoomInfo()); await settle(page);
    await page.evaluate(() => window.__hideDone(true)); await settle(page);
    assert.equal(await page.evaluate(() => document.querySelector('#room-info-dialog').open), true, 'a late hide does not close the dialog of the room opened since');
    await page.close();
  }

  // In its own room each of them does its work and tells the reader.
  {
    const page = await panelRoom();
    await page.evaluate(() => { window.__chat.renameForm.elements.title.value = 'renamed'; return window.__chat.saveRoomTitle(); }); await settle(page);
    assert.deepEqual(await page.evaluate(() => [document.querySelector('#room-title').textContent, document.querySelector('#room-rename-status').textContent]), ['renamed', 'Saved.']);
    await page.evaluate(() => { window.__chat.renameForm.elements.title.value = '  '; return window.__chat.saveRoomTitle(); });
    assert.equal(await page.evaluate(() => document.querySelector('#room-rename-status').textContent), 'A room needs a title.');
    await page.evaluate(() => { window.__chat.renameForm.elements.title.value = 'renamed'; return window.__chat.saveRoomTitle(); });
    assert.equal(await page.evaluate(() => document.querySelector('#room-rename-status').textContent), 'Nothing changed.');
    await page.evaluate(() => window.__chat.loadRoomMemory()); await settle(page);
    assert.equal(await page.evaluate(() => window.__chat.memorySection.querySelector('p').textContent), 'Project memory is on.');
    await page.evaluate(() => window.__chat.loadWorktree()); await settle(page);
    assert.equal(await page.evaluate(() => window.__chat.worktreeSection.querySelector('p').textContent), 'ready: /w/x');
    await page.evaluate(() => { window.__panel = window.__chat.changeRoomLifecycle('archive'); }); await dialogOk(page); await page.evaluate(() => window.__panel); await settle(page);
    assert.deepEqual(await page.evaluate(() => window.__mutations), [['mutation', 'rm_a', 'closing']], 'archiving tells the app');
    await page.close();
    const chat = await panelRoom({ extra: { agent_chat: true } });
    await chat.evaluate(() => window.__chat.leaveChat()); await settle(chat);
    assert.deepEqual(await chat.evaluate(() => window.__mutations), [['left', 'rm_a']]);
    await chat.close();
    const removal = await panelRoom({ extra: { lifecycle: 'closed' } });
    await removal.evaluate(() => { window.__panel = window.__chat.removeRoom(); }); await dialogOk(removal); await removal.evaluate(() => window.__panel); await settle(removal);
    assert.deepEqual(await removal.evaluate(() => window.__mutations), [['removed', 'rm_a']]);
    await removal.close();
    const exporting = await panelRoom();
    await exporting.evaluate(() => window.__chat.exportRoom('markdown')); await settle(exporting);
    assert.equal(await exporting.evaluate(() => window.__urls), 1, 'the export is saved once');
    await exporting.close();
  }

  // The read mark of the latest view is the live cursor and costs no look at the list; a history window reads its newest row.
  {
    const page = await mount();
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    const reads = await page.evaluate(() => {
      const list = document.querySelector('#messages'), chat = window.__chat; let count = 0;
      const real = Object.getOwnPropertyDescriptor(Element.prototype, 'lastElementChild') || Object.getOwnPropertyDescriptor(Node.prototype, 'lastElementChild');
      Object.defineProperty(list, 'lastElementChild', { configurable: true, get() { count++; return real.get.call(this); } });
      const latest = [chat.newestShownSeq(), count];
      chat.contextMode = true; count = 0;
      const window_ = [chat.newestShownSeq(), count > 0];
      chat.contextMode = false; chat.catchingUp = true; count = 0;
      const catching = [chat.newestShownSeq(), count > 0];
      chat.catchingUp = false; chat.initialLoading = true; count = 0;
      const loading = [chat.newestShownSeq(), count];
      chat.initialLoading = false; delete list.lastElementChild;
      return { latest, window_, catching, loading };
    });
    assert.deepEqual(reads, { latest: [130, 0], window_: [130, true], catching: [130, true], loading: [0, 0] }, 'the latest view and a loading room do not look at the list');
    await page.close();
  }

  // Late growth (an image or a diagram that finishes after its row was drawn) does not move the reader: a list at the bottom stays pinned to it, a list
  // scrolled up keeps the first visible message where it was.
  {
    const page = await mount();
    await page.evaluate(() => { window.__data.rooms.rm_a.messages[119].attachments = [{ id: 'att_i', name: 'pic.png', mime: 'image/png', url: 'data:image/gif;base64,R0lGODlhAQABAAAAACw=', width: 0, height: 0 }]; });
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    const grow = (page, id, height) => page.evaluate((id, height) => { const body = document.querySelector(`[data-message-id=${id}] .chat-msg-body`); const filler = document.createElement('div'); filler.className = 'late-growth'; filler.style.height = `${height}px`; body.append(filler); }, id, height);
    await grow(page, 'rm_a_m120', 400); await settle(page); await settle(page);
    assert.equal(await page.evaluate(() => { const list = document.querySelector('#messages'); return list.scrollHeight - list.scrollTop - list.clientHeight < 3; }), true, 'a list at the bottom stays pinned when a row above grows');
    await page.evaluate(() => { const list = document.querySelector('#messages'); list.dispatchEvent(new WheelEvent('wheel', { bubbles: true })); list.scrollTop = 1500; window.__before = document.querySelector('[data-message-id=rm_a_m60]').getBoundingClientRect().top; window.__top = list.scrollTop; });
    await settle(page);
    await page.evaluate(() => { window.__before = document.querySelector('[data-message-id=rm_a_m60]').getBoundingClientRect().top; });
    await grow(page, 'rm_a_m40', 300); await settle(page); await settle(page);
    assert.equal(await page.evaluate(() => Math.abs(document.querySelector('[data-message-id=rm_a_m60]').getBoundingClientRect().top - window.__before) < 3), true, 'a list scrolled up keeps the first visible message in place when a row above grows');
    await page.close();
  }

  // The caps: a reader at the live end keeps only the live cap of rows (older ones come back by scrolling up); paging far back drops the newest rows and
  // the view becomes a history window with Back to latest.
  {
    const page = await mount({ setup: 'window.__renderCap = 60; window.__liveCap = 60;' });
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await page.evaluate(() => { const messages = window.__data.rooms.rm_a.messages; messages.push({ id: 'rm_a_m131', seq: 131, no: 131, room_id: 'rm_a', author_kind: 'user', author_id: 'usr_ann', author_name: 'ann', body: 'one more', created_at: '2026-01-10T12:00:00Z', reply_to: '', thread_root: '' }); return window.__chat.refreshMessages(); });
    await settle(page);
    assert.deepEqual(await page.evaluate(() => { const rows = [...document.querySelectorAll('#messages > article.chat-msg')]; return [rows.length, rows[0].dataset.messageId, rows.at(-1).dataset.messageId, document.querySelector('#messages').dataset.hasOlder, window.__chat.contextMode]; }), [60, 'rm_a_m72', 'rm_a_m131', 'true', false], 'the live end keeps its cap');
    await page.close();
    const history = await mount({ setup: 'window.__renderCap = 60; window.__liveCap = 60;' });
    await openRoom(history, 'rm_a'); await opened(history); await settle(history);
    await history.evaluate(() => { { const reader = document.querySelector('#messages'); reader.dispatchEvent(new WheelEvent('wheel', { bubbles: true })); reader.scrollTop = 0; } });
    await history.waitForFunction(() => window.__chat.contextMode === true, { timeout: 5000 }); await settle(history);
    assert.deepEqual(await history.evaluate(() => { const rows = [...document.querySelectorAll('#messages > article.chat-msg')]; return [rows.length, rows[0].dataset.messageId, document.querySelector('.back-to-latest:not(.thread-latest):not(.thread-new)').hidden]; }), [60, 'rm_a_m1', false], 'paging back past the cap drops the newest rows and shows a window');
    await history.close();
  }

  // The room's header (icon, title, member count and what its lifecycle or project says) follows the room, and the settings dialog shows what this person
  // may do with it: the facts, the title field for whoever may rename, archive or reopen, remove, leave and hide, the notes, the worktree and the memory.
  {
    const header = page => page.evaluate(() => { const icon = document.querySelector('#room-icon'), members = document.querySelector('#room-members'); return { title: document.querySelector('#room-title').textContent, icon: [icon.textContent, icon.hidden, icon.classList.contains('dm')], count: members.querySelector('.room-members-count').textContent, status: members.querySelector('.room-header-status')?.textContent || '', label: members.getAttribute('aria-label'), tooltip: members.title, hidden: members.hidden }; });
    const page = await mount();
    assert.deepEqual(await header(page), { title: 'Choose a room', icon: ['', true, false], count: '', status: '', label: null, tooltip: '', hidden: true });
    for (const [extra, expected] of [
      [{}, ['#', false, false, '2 members', '']],
      [{ kind: 'home', title: 'Alpha' }, ['⌂', false, false, '2 members', '']],
      [{ kind: 'dm', member_count: 1 }, ['@', false, true, '1 member', '']],
      [{ agent_chat: true }, ['⇄', false, false, '2 members', '']],
      [{ lifecycle: 'closing' }, ['#', false, false, '2 members · Closing…', 'Closing…']],
      [{ lifecycle: 'closed' }, ['#', false, false, '2 members · Archived', 'Archived']],
    ]) {
      await openRoom(page, 'rm_a', extra); await opened(page); await settle(page);
      const state = await header(page);
      assert.deepEqual([state.title, ...state.icon, state.count, state.status, state.label, state.tooltip, state.hidden], [extra.title || 'rm_a', expected[0], expected[1], expected[2], String(extra.member_count ?? 2), expected[4], expected[3], expected[3], false]);
    }
    // A restricted room shows a lock beside its title, and an open one does not.
    const lock = () => page.evaluate(() => { const node = document.querySelector('#room-restricted'); return node && [node.hidden, node.title, node.previousElementSibling.id]; });
    await openRoom(page, 'rm_a', { restricted: true }); await opened(page); await settle(page);
    assert.deepEqual(await lock(), [false, 'Restricted room', 'room-title'], 'the header of a restricted room carries a lock beside the title');
    await openRoom(page, 'rm_a', {}); await opened(page); await settle(page);
    assert.equal((await lock())[0], true, 'an unrestricted room has no lock');
    await page.evaluate(() => { window.__chat.projectArchived = () => true; window.__chat.setRoomFacts(window.__chat.room); }); await settle(page);
    assert.equal((await header(page)).status, 'Project archived');
    await page.evaluate(() => { window.__chat.room.title = 'renamed elsewhere'; window.__chat.setRoomFacts(window.__chat.room); }); await settle(page);
    assert.equal((await header(page)).title, 'renamed elsewhere', 'a rename by someone else reaches the header');
    await page.evaluate(() => window.__chat.reset()); await settle(page);
    assert.deepEqual([(await header(page)).title, (await header(page)).icon[1], (await header(page)).hidden], ['Choose a room', true, true], 'a reset takes the room away');
    await page.close();
  }
  {
    const dialog = page => page.evaluate(() => {
      const visible = node => !!node && !node.hidden && !node.closest('[hidden]');
      const button = id => { const node = document.querySelector(id); return { shown: visible(node), disabled: node.disabled, label: node.getAttribute('aria-label'), title: node.title }; };
      const section = node => ({ shown: visible(node), text: [...node.children].filter(child => !child.hidden).map(child => child.textContent.replace(/\s+/g, ' ').trim()).join(' ') });
      return { open: document.querySelector('#room-info-dialog').open, rename: [visible(document.querySelector('#room-rename-form')), document.querySelector('#room-rename-title').value],
        facts: [...document.querySelectorAll('#room-info-facts > *')].map(node => node.textContent), debug: [...document.querySelectorAll('#room-info-facts .room-fact-debug')].length,
        lifecycle: button('#room-lifecycle'), leave: button('#room-leave'), remove: button('#room-remove'), hide: visible(document.querySelector('#room-hide')),
        notes: section(window.__chat.notesSection), worktree: section(window.__chat.worktreeSection), memory: section(window.__chat.memorySection), error: document.querySelector('#room-info-error').textContent };
    });
    const show = async (extra, role = 'owner') => {
      const page = await mount();
      await page.evaluate(role => { window.__chat.projectRole = () => role; }, role);
      await openRoom(page, 'rm_a', extra); await opened(page); await settle(page);
      await page.evaluate(() => window.__chat.showRoomInfo()); await settle(page); await settle(page);
      return page;
    };
    let page = await show({});
    let state = await dialog(page);
    assert.deepEqual([state.open, state.rename, state.facts, state.debug], [true, [true, 'rm_a'], ['Kind', 'Task room', 'Status', 'Open', 'Members', '2', 'Room ID', 'rm_a'], 4], 'an owner renames the task room in its own field');
    assert.deepEqual([state.lifecycle, state.leave.shown, state.remove, state.hide], [{ shown: true, disabled: false, label: 'Archive room', title: 'Archive room' }, false, { shown: true, disabled: false, label: 'Delete room', title: 'Delete room' }, true]);
    assert.deepEqual([state.notes, state.worktree.shown, state.memory.shown], [{ shown: true, text: 'Task notes Notes the agents keep for this task. They stay with this room. Open task notes' }, true, true]);
    await page.$eval('#room-info-close', node => node.click());
    assert.equal((await dialog(page)).open, false, 'Close closes the dialog');
    await page.evaluate(() => { window.__chat.setRoomFacts({ ...window.__chat.room, lifecycle: 'closing' }); window.__chat.showRoomInfo(); }); await settle(page); await settle(page);
    assert.deepEqual((await dialog(page)).lifecycle, { shown: true, disabled: true, label: 'Closing…', title: 'Closing…' }, 'a room that is closing cannot be archived again');
    await page.evaluate(() => window.__chat.setRoomFacts({ ...window.__chat.room, lifecycle: 'closed' })); await settle(page);
    state = await dialog(page);
    assert.deepEqual([state.lifecycle, state.remove], [{ shown: true, disabled: false, label: 'Reopen room', title: 'Reopen room' }, { shown: true, disabled: false, label: 'Delete room', title: 'Delete room' }], 'the open dialog follows the room\'s lifecycle');
    await page.close();
    page = await show({});
    await page.$eval('#room-remove', node => node.click());
    await page.waitForFunction(() => document.querySelector('#app-dialog')?.open);
    assert.match(await page.$eval('#app-dialog', node => node.textContent), /Agents homed here stop.*cannot be restored/s, 'deleting an open room explains the permanent stop');
    await page.$eval('#app-dialog .app-dialog-ok', node => node.click());
    await page.waitForFunction(() => window.__requests.some(request => request.method === 'DELETE' && request.path === '/api/rooms/rm_a'));
    await page.close();
    page = await show({}, 'viewer');
    state = await dialog(page);
    assert.deepEqual([state.rename[0], state.facts.slice(0, 2), state.remove.shown], [false, ['Name', 'rm_a'], false], 'a viewer reads the name and cannot remove the room');
    await page.close();
    page = await show({ kind: 'home', title: 'Alpha' });
    state = await dialog(page);
    assert.deepEqual([state.lifecycle.shown, state.remove.shown, state.notes.text, state.worktree, state.memory.shown], [false, false, 'Project memory The home room has no task notes of its own: its agents use the project’s memory (project facts). Open project memory', { shown: true, text: 'Git worktree The home room works in the project folder. Task rooms can have their own Git worktree.' }, true]);
    await page.close();
    page = await show({ kind: 'dm' });
    state = await dialog(page);
    assert.deepEqual([state.rename[0], state.remove.shown, state.notes.shown, state.worktree.shown], [false, false, false, false], 'a private chat without deletion rights has no title field, removal, notes or worktree');
    await page.$eval('#room-info-agents-tab', node => node.click()); await settle(page);
    assert.deepEqual(await page.$$eval('#room-info-dialog .settings-sub-row', nodes => nodes.map(node => node.textContent.trim())), ['Schedules'], 'a private chat has no agent Control subcategory');
    await page.$eval('#room-info-workspace-tab', node => node.click()); await settle(page);
    assert.deepEqual(await page.$$eval('#room-info-dialog .settings-sub-row', nodes => nodes.map(node => node.textContent.trim())), ['Usage'], 'a private chat has no Git worktree subcategory');
    await page.close();
    page = await show({ kind: 'dm', dm_key: 'user:u:agent:a', can_delete: true });
    await page.$eval('#room-info-leave-tab', node => node.click()); await settle(page);
    assert.deepEqual(await page.evaluate(() => ['lifecycle', 'remove'].map(name => {
      const button = document.querySelector(`#room-${name}`), row = button.closest('.settings-row');
      return [row.querySelector('.settings-label').textContent, !!row.querySelector('.settings-desc').textContent, button.title, !!button.querySelector('.icon-mask')];
    })), [['Archive room', true, 'Archive room', true], ['Delete room', true, 'Delete room', true]], 'DM actions have labels, descriptions, tooltips and SVG icons');
    assert.equal((await dialog(page)).leave.shown, false, 'a person-agent chat cannot be left');
    await page.$eval('#room-remove', node => node.click());
    await page.waitForFunction(() => document.querySelector('#app-dialog')?.open);
    assert.match(await page.$eval('#app-dialog', node => node.textContent), /for everyone.*cannot be restored/s);
    await page.$eval('#app-dialog .app-dialog-ok', node => node.click());
    await page.waitForFunction(() => window.__requests.some(request => request.method === 'DELETE' && request.path === '/api/rooms/rm_a'));
    await page.close();
    page = await show({ kind: 'dm', dm_key: 'users:p:u:v', can_delete: true });
    assert.equal((await dialog(page)).leave.shown, true, 'a person-person chat can be left');
    await page.$eval('#room-leave', node => node.click());
    await page.waitForFunction(() => window.__requests.some(request => request.method === 'PATCH' && request.path === '/api/rooms/rm_a/preferences'));
    await page.close();
    page = await show({ agent_chat: true });
    state = await dialog(page);
    assert.deepEqual([state.leave.shown, state.leave.label, state.memory.shown], [true, 'Leave chat', false], 'a chat between agents can be left and has no memory setting');
    await page.close();
  }

  // A destroyed room panel: a call that was still out when it was destroyed changes nothing, tells the app nothing and starts nothing, and none of its
  // entries starts a request afterwards, not even for a room it is handed again.
  if (PANEL) {
    for (const [name, extra, start, method, re] of cases) {
      const page = await panelRoom({ extra });
      await hold(page, method, re);
      await start(page);
      const held = await waitRequest(page, method, re);
      await page.evaluate(() => window.__chat.panel.destroy());
      await settle(page);
      const sent = await page.evaluate(() => window.__requests.length), before = errors.length;
      await serve(page, held); await page.evaluate(() => window.__panel.catch(() => {})); await settle(page); await settle(page);
      assert.deepEqual([await page.evaluate(() => window.__mutations), await page.evaluate(() => window.__requests.length) - sent, errors.slice(before)], [[], 0, []], `destroy: ${name} answered after the panel was destroyed changes nothing and starts nothing`);
      await page.close();
    }
    const page = await panelRoom({ extra: { lifecycle: 'closed', agent_chat: true } });
    await page.evaluate(() => window.__chat.panel.destroy());
    const sent = await page.evaluate(() => window.__requests.length);
    await page.evaluate(async () => {
      const panel = window.__chat.panel, store = panel.store;
      panel.setRoom(window.__chat.room);
      for (const call of [() => store.loadMemory(), () => store.changeMemory('off'), () => store.loadWorktree(), () => store.createWorktree(), () => store.removeWorktree(), () => store.changeLifecycle(), () => store.leave(), () => store.remove(), () => store.exportRoom('json'), () => panel.saveTitle(), () => store.hide()]) { try { await call(); } catch {} }
    });
    await settle(page);
    assert.equal(await page.evaluate(() => window.__requests.length) - sent, 0, 'no entry of a destroyed panel starts a request');
    await page.close();
  }

  // The panel's calls of one kind answered out of order: the answer of the older one is dropped (the title, the memory setting and the worktree show what
  // the newer one said; the app hears of a leave, a removal, an archive or a hide once; an export is saved once). A destroyed panel takes the answer of a
  // question left open too.
  if (PANEL) {
    const twice = async (name, extra, first, second, method, re, bodies, check) => {
      const page = await panelRoom({ extra });
      await hold(page, method, re);
      await page.evaluate(first); const one = await waitRequest(page, method, re);
      await page.evaluate(second); await page.waitForFunction((method, re) => window.__requests.filter(request => request.method === method && !request.answered && new RegExp(re).test(request.path)).length === 2, {}, method, re);
      const newer = await find(page, method, re);
      await answer(page, newer, ...bodies[1]); await settle(page);
      await answer(page, one, ...bodies[0]); await settle(page); await settle(page);
      await check(page, name);
      await page.close();
    };
    await twice('title', {}, () => { window.__a = window.__chat.panel.store.saveTitle('older title'); }, () => { window.__b = window.__chat.panel.store.saveTitle('newer title'); }, 'PATCH', '^/api/rooms/rm_a$', [[200, { id: 'rm_a', title: 'older title' }], [200, { id: 'rm_a', title: 'newer title' }]],
      async (page, name) => assert.deepEqual(await page.evaluate(() => [window.__chat.panel.store.room.peek().title, document.querySelector('#room-title').textContent, window.__chat.panel.store.renameStatus.peek().text]), ['newer title', 'newer title', 'Saved.'], `${name}: the older save does not overwrite the newer`));
    await twice('memory read', {}, () => { window.__a = window.__chat.panel.store.loadMemory(); }, () => { window.__b = window.__chat.panel.store.loadMemory(); }, 'GET', '/projects/prj_a/memory$', [[200, { enabled: false, can_edit: false }], [200, { enabled: true, can_edit: true }]],
      async (page, name) => assert.deepEqual(await page.evaluate(() => [window.__chat.panel.store.memory.peek().status, window.__chat.panel.store.memory.peek().disabled]), ['Project memory is on.', false], `${name}: the older read does not overwrite the newer`));
    await twice('memory change', {}, () => { window.__a = window.__chat.panel.store.changeMemory('off'); }, () => { window.__b = window.__chat.panel.store.changeMemory('inherit'); }, 'PUT', '/memory-enabled$', [[200, { memory_enabled: false }], [200, { memory_enabled: null }]],
      async (page, name) => assert.deepEqual(await page.evaluate(() => [window.__chat.panel.store.memory.peek().value, window.__chat.panel.store.memory.peek().status, window.__chat.panel.store.room.peek().memory_enabled]), ['inherit', 'Room follows the project setting.', null], `${name}: the older change does not overwrite the newer`));
    await twice('worktree read', {}, () => { window.__a = window.__chat.panel.store.loadWorktree(); }, () => { window.__b = window.__chat.panel.store.loadWorktree(); }, 'GET', '/rooms/rm_a/worktree$', [[200, { enabled: true, state: 'ready', path: '/w/old' }], [200, { enabled: true, state: 'failed', reason: 'git said no', relative_path: 'x' }]],
      async (page, name) => assert.equal(await page.evaluate(() => window.__chat.panel.store.worktree.peek().status), 'failed: x · git said no', `${name}: the older read does not overwrite the newer`));
    await twice('leave chat', { agent_chat: true }, () => { window.__a = window.__chat.panel.store.leave(); }, () => { window.__b = window.__chat.panel.store.leave(); }, 'POST', '/leave$', [[204, null], [204, null]],
      async (page, name) => assert.deepEqual(await page.evaluate(() => window.__mutations), [['left', 'rm_a']], `${name}: the app hears of it once`));
    await twice('export', {}, () => { window.__a = window.__chat.panel.store.exportRoom('json'); }, () => { window.__b = window.__chat.panel.store.exportRoom('json'); }, 'GET', '/export', [[200, { messages: [1] }], [200, { messages: [] }]],
      async (page, name) => assert.equal(await page.evaluate(() => window.__urls), 1, `${name}: it is saved once`));
    {
      const page = await panelRoom();
      await hold(page, 'PATCH', '^/api/rooms/rm_a$'); await hold(page, 'GET', '/projects/prj_a/memory$'); await hold(page, 'GET', '/rooms/rm_a/worktree$');
      await page.evaluate(() => { const store = window.__chat.panel.store; window.__a = store.saveTitle('three at once'); window.__b = store.loadMemory(); window.__c = store.loadWorktree(); });
      await answer(page, await waitRequest(page, 'GET', '/rooms/rm_a/worktree$'), 200, { enabled: true, state: 'ready', path: '/w/x' });
      await answer(page, await waitRequest(page, 'GET', '/projects/prj_a/memory$'), 200, { enabled: true, can_edit: true });
      await answer(page, await waitRequest(page, 'PATCH', '^/api/rooms/rm_a$'), 200, { id: 'rm_a', title: 'three at once' }); await settle(page); await settle(page);
      assert.deepEqual(await page.evaluate(() => [window.__chat.panel.store.room.peek().title, window.__chat.panel.store.memory.peek().status, window.__chat.panel.store.worktree.peek().status]), ['three at once', 'Project memory is on.', 'ready: /w/x'], 'calls of different kinds do not cancel each other');
      await page.close();
    }
    // A control stays busy while the newest call of its kind is out: the answer of an older one, well or badly, does not free it.
    {
      const page = await panelRoom();
      await hold(page, 'PATCH', '^/api/rooms/rm_a$');
      await page.evaluate(() => { window.__chat.showRoomInfo(); window.__a = window.__chat.panel.store.saveTitle('first'); }); const first = await waitRequest(page, 'PATCH', '^/api/rooms/rm_a$');
      await page.evaluate(() => { window.__b = window.__chat.panel.store.saveTitle('second'); }); await page.waitForFunction(() => window.__requests.filter(request => request.method === 'PATCH' && !request.answered).length === 2);
      await answer(page, first, 500, { message: 'Too late.' }); await settle(page); await settle(page);
      assert.equal(await page.evaluate(() => document.querySelector('#room-rename-save').disabled), true, 'rename: the older answer does not free the button');
      await page.evaluate(() => document.querySelector('#room-rename-save').click()); await settle(page);
      assert.equal(await count(page, 'PATCH', '^/api/rooms/rm_a$'), 2, 'rename: no third request starts');
      await answer(page, await find(page, 'PATCH', '^/api/rooms/rm_a$'), 200, { id: 'rm_a', title: 'second' }); await settle(page); await settle(page);
      assert.equal(await page.evaluate(() => document.querySelector('#room-rename-save').disabled), false, 'rename: the newest answer frees it');
      await page.close();
    }
    {
      const page = await panelRoom({ extra: { agent_chat: true } });
      await hold(page, 'POST', '/leave$');
      await page.evaluate(() => { window.__chat.showRoomInfo(); window.__a = window.__chat.panel.store.leave(); }); const first = await waitRequest(page, 'POST', '/leave$');
      await page.evaluate(() => { window.__b = window.__chat.panel.store.leave(); }); await page.waitForFunction(() => window.__requests.filter(request => request.method === 'POST' && /leave$/.test(request.path) && !request.answered).length === 2);
      await answer(page, first, 500, { message: 'Could not leave.' }); await settle(page); await settle(page);
      assert.equal(await page.evaluate(() => document.querySelector('#room-leave').disabled), true, 'leave: the older failure does not free the button');
      await page.evaluate(() => document.querySelector('#room-leave').click()); await settle(page);
      assert.equal(await count(page, 'POST', '/leave$'), 2, 'leave: no third request starts');
      await answer(page, await find(page, 'POST', '/leave$'), 204, null); await settle(page); await settle(page);
      assert.equal(await page.evaluate(() => window.__chat.panel.store.busy.peek().leave), false, 'leave: the newest answer frees it');
      await page.close();
    }
    {
      const page = await panelRoom();
      await page.evaluate(() => { window.__hides = []; window.__chat.setRoomPreference = () => new Promise(resolve => window.__hides.push(resolve)); window.__chat.showRoomInfo(); window.__a = window.__chat.panel.store.hide(); window.__b = window.__chat.panel.store.hide(); });
      await settle(page);
      await page.evaluate(() => window.__hides[0](false)); await settle(page);
      assert.equal(await page.evaluate(() => document.querySelector('#room-hide').disabled), true, 'hide: the older answer does not free the button');
      await page.evaluate(() => document.querySelector('#room-hide').click()); await settle(page);
      assert.equal(await page.evaluate(() => window.__hides.length), 2, 'hide: no third call starts');
      await page.evaluate(() => window.__hides[1](false)); await settle(page);
      assert.equal(await page.evaluate(() => document.querySelector('#room-hide').disabled), false, 'hide: the newest answer frees it');
      await page.close();
    }
    for (const [name, extra, call, method, re, bodies, expected] of [
      ['archive', {}, 'changeLifecycle(\'archive\')', 'POST', '/rooms/rm_a/close$', [[200, { id: 'rm_a', project_id: 'prj_a', title: 'rm_a', kind: 'task', lifecycle: 'closing' }], [200, { id: 'rm_a', project_id: 'prj_a', title: 'rm_a', kind: 'task', lifecycle: 'closing' }]], [['mutation', 'rm_a', 'closing']]],
      ['remove room', { lifecycle: 'closed' }, 'remove()', 'DELETE', '^/api/rooms/rm_a$', [[204, null], [204, null]], [['removed', 'rm_a']]],
    ]) {
      const page = await panelRoom({ extra });
      await hold(page, method, re);
      await page.evaluate(call => { window.__a = new Function('return window.__chat.panel.store.' + call)(); }, call); await dialogOk(page);
      const one = await waitRequest(page, method, re);
      await page.evaluate(call => { window.__b = new Function('return window.__chat.panel.store.' + call)(); }, call); await dialogOk(page);
      await page.waitForFunction((method, re) => window.__requests.filter(request => request.method === method && !request.answered && new RegExp(re).test(request.path)).length === 2, {}, method, re);
      const newer = await find(page, method, re);
      await answer(page, newer, ...bodies[1]); await settle(page);
      await answer(page, one, ...bodies[0]); await settle(page); await settle(page);
      assert.deepEqual(await page.evaluate(() => window.__mutations), expected, `${name}: the app hears of it once`);
      await page.close();
    }
    {
      const page = await panelRoom();
      await page.evaluate(() => { window.__hides = []; window.__chat.setRoomPreference = () => new Promise(resolve => window.__hides.push(resolve)); window.__chat.showRoomInfo(); window.__a = window.__chat.panel.store.hide(); window.__b = window.__chat.panel.store.hide(); });
      await settle(page);
      await page.evaluate(() => window.__hides[1](false)); await settle(page);
      await page.evaluate(() => window.__hides[0](true)); await page.evaluate(() => Promise.all([window.__a, window.__b])); await settle(page);
      assert.equal(await page.evaluate(() => document.querySelector('#room-info-dialog').open), true, 'hide: the older answer does not close the dialog the newer one left open');
      await page.close();
    }
    for (const [name, extra, start] of [
      ['create worktree', {}, page => page.evaluate(() => { window.__panel = window.__chat.createWorktree(); })],
      ['archived worktree', { lifecycle: 'closed' }, page => page.evaluate(() => { window.__panel = window.__chat.removeWorktree(); })],
      ['archive', {}, page => page.evaluate(() => { window.__panel = window.__chat.changeRoomLifecycle('archive'); })],
      ['remove room', { lifecycle: 'closed' }, page => page.evaluate(() => { window.__panel = window.__chat.removeRoom(); })],
    ]) {
      const page = await panelRoom({ extra });
      await start(page);
      await page.waitForFunction(() => document.querySelector('#app-dialog')?.open);
      await page.evaluate(() => window.__chat.panel.destroy());
      const reads = await page.evaluate(() => window.__requests.length);
      await page.evaluate(() => document.querySelector('#app-dialog .app-dialog-ok').click());
      await page.evaluate(() => window.__panel.catch(() => {})); await settle(page); await settle(page);
      assert.equal(await page.evaluate(() => window.__requests.length) - reads, 0, `destroy: ${name}: confirming a question after the panel was destroyed starts nothing`);
      await page.close();
    }
  }

  // The store holds the room's records and cursors; the cases above read the page, these read the store.
  // The rows, the thread's entries and the counts are the store's: the chat holds none of its own and the page shows what the store holds.
  if (ROWS) {
    const page = await mount();
    await addReplies(page, 3);
    await page.evaluate(() => { window.__data.rooms.rm_a.messages.find(message => message.id === 'rm_a_m125').reply_to = 'rm_a_m100'; });
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await chip(page, 'rm_a_m120');
    await page.waitForFunction(() => document.querySelectorAll('#thread-messages > article.thread-entry').length === 4); await settle(page);
    const own = names => page.evaluate(names => names.map(name => Object.hasOwn(window.__chat, name)), names);
    assert.deepEqual(await own(['rows', 'threadEntries', 'threadEntryIDs', 'threadNewReplyIDs', 'quotes', 'expiry', 'messages', 'threadCounts']), Array(8).fill(false), 'the chat keeps no state of its own for the lists');
    const shown = () => page.evaluate(() => { const store = window.__chat.store; return [store.rows.map(row => row.id).join() === [...document.querySelectorAll('#messages > article.chat-msg')].map(node => node.dataset.messageId).join(), store.threadEntries.map(row => row.id).join() === [...document.querySelectorAll('#thread-messages > article')].map(node => node.dataset.messageId).join(), store.rows.length, store.threadEntries.length]; });
    assert.deepEqual(await shown(), [true, true, 100, 4], 'the page shows what the store holds');
    // computing a row's view writes nothing, and the page's effects change no store state: the transitions are the store's
    const probe = await page.evaluate(() => {
      const chat = window.__chat, store = chat.store, reply = store.rows.find(row => row.reply_to), item = { id: 'inb-x', message_id: 'x', kind: 'question', rev: 0, proposed_answers: ['Go'], can_decide: true };
      const out = {};
      store.quotes.delete(reply.id); chat.rowView(reply, true); out.quoteRead = store.quotes.has(reply.id);
      store.answeredMessages.add('x'); store.answerItems = new Map([['x', item]]); chat.answerView({ id: 'x' }); out.answeredRead = store.answeredMessages.has('x');
      store.updateAnswerControls([item]); out.answeredCleared = !store.answeredMessages.has('x');
      store.updateAnswerControls([]); out.answeredSet = store.answeredMessages.has('x') ? 'kept' : 'not set (no row)';
      const files = [{ id: 'att_1', mime: 'image/png', url: '/x.png', name: 'x.png' }]; store.pendingAttachments = files;
      chat.sentMessage(); out.sentKept = store.pendingAttachments === files;
      const room = chat.room; chat.beginOpen({ ...room, id: 'rm_other' }); out.openKept = store.pendingAttachments === files; chat.room = room;
      store.pendingAttachments = []; store.answeredMessages.delete('x');
      return out;
    });
    assert.deepEqual(probe, { quoteRead: false, answeredRead: true, answeredCleared: true, answeredSet: 'not set (no row)', sentKept: true, openKept: true }, 'a row view and the page effects write no store state');
    await page.evaluate(() => window.__chat.store.dropRows(window.__chat.store.rows.slice(0, 10).map(row => row.id)));
    assert.deepEqual(await shown(), [true, true, 90, 4], 'and follows a drop');
    await page.evaluate(() => window.__chat.reset());
    assert.deepEqual(await shown(), [true, true, 0, 0], 'and a reset');
    await page.close();
  }
  // A row's toolbar is not in the page until the row is reached: 100 rows used to carry 3000 nodes of buttons nobody was looking at. Hovering, focusing
  // or touching a row makes its toolbar, only the last three made are kept, and a row that holds the focus keeps its own.
  if (ROWS) {
    const page = await mount();
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    const built = () => page.evaluate(() => [...document.querySelectorAll('#messages .message-actions')].filter(bar => !bar.querySelector(':scope > .message-actions-wake')).map(bar => bar.closest('.chat-msg').dataset.messageId));
    const rowsNow = await page.evaluate(() => document.querySelectorAll('#messages > article.chat-msg[data-message-id]').length);
    assert.deepEqual([rowsNow > 5, await built(), await page.evaluate(() => document.querySelectorAll('#messages .message-actions button:not(.message-actions-wake)').length)], [true, [], 0], 'no row has a toolbar before it is reached');
    assert.equal(await page.evaluate(() => getComputedStyle(document.querySelector('#messages .message-actions')).width), '1px', 'and an unmade toolbar is not drawn, only its hidden "Message actions" button is left');
    await hover(page, '#messages [data-message-id=rm_a_m120] .chat-msg-bubble');
    assert.deepEqual(await built(), ['rm_a_m120'], 'a hovered row makes its toolbar');
    assert.equal(await page.evaluate(() => document.querySelectorAll('[data-message-id=rm_a_m120] .message-actions > button').length), 8, 'with its eight buttons (the three quick reactions, then the picker, reply, quote, thread and ⋮; the copies live behind ⋮)');
    for (const id of ['rm_a_m121', 'rm_a_m122', 'rm_a_m123', 'rm_a_m124']) await hover(page, `#messages [data-message-id=${id}] .chat-msg-bubble`);
    const live = await built();
    assert.equal(live.length <= 3 && live.includes('rm_a_m124') && !live.includes('rm_a_m120'), true, `only the last three rows reached keep a toolbar: ${live}`);
    // The keyboard reaches a row's toolbar too: focus lands on something in the row, the toolbar is made, and the next Tab is its first button.
    await page.mouse.move(2, 2);
    await page.evaluate(() => document.querySelector('#messages [data-message-id=rm_a_m125] .chat-msg-id').focus());
    assert.equal((await built()).includes('rm_a_m125'), true, 'focus in a row makes its toolbar');
    await page.keyboard.press('Tab'); await page.keyboard.press('Tab');
    const reached = await page.evaluate(() => document.activeElement.closest('.message-actions')?.closest('.chat-msg')?.dataset.messageId || '');
    assert.equal(reached, 'rm_a_m125', 'and Tab goes on into it');
    // Shift+Tab from the row below lands in the row's toolbar (its last button), not before an empty one.
    await page.evaluate(() => document.activeElement.blur());
    await page.mouse.move(2, 2);
    await page.evaluate(() => { document.querySelector('#messages [data-message-id=rm_a_m129] .chat-msg-id').focus(); });
    const before = 'rm_a_m128';
    await page.keyboard.down('Shift'); await page.keyboard.press('Tab'); await page.keyboard.up('Shift');
    const back = await page.evaluate(() => ({ row: document.activeElement.closest('.chat-msg')?.dataset.messageId, inBar: !!document.activeElement.closest('.message-actions'), last: document.activeElement === document.activeElement.closest('.message-actions')?.querySelector(':scope > button:last-of-type') }));
    assert.deepEqual([back.row, back.inBar, back.last], [before, true, true], `reverse Tab from the next row enters the toolbar at its last button: ${JSON.stringify(back)}`);
    // A row that holds the focus keeps its toolbar however many others are reached.
    await page.evaluate(() => document.querySelector('#messages [data-message-id=rm_a_m125] .chat-msg-id').focus());
    for (const id of ['rm_a_m126', 'rm_a_m127', 'rm_a_m128', 'rm_a_m129']) await page.evaluate(id => document.querySelector(`#messages [data-message-id=${id}] .chat-msg-bubble`).dispatchEvent(new PointerEvent('pointerover', { bubbles: true })), id);
    assert.equal((await built()).includes('rm_a_m125'), true, 'a focused row keeps its toolbar');
    await page.close();
  }
  // The message list's rows follow the expiry window and their thread's count without a redraw of the others.
  if (ROWS) {
    const page = await mount();
    await addReplies(page, 3);
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await hover(page, '#messages [data-message-id=rm_a_m120] .chat-msg-bubble'); // its toolbar is made when the row is reached
    const state = () => page.evaluate(() => {
      const rows = [...document.querySelectorAll('#messages > article.chat-msg[data-message-id]')];
      const root = document.querySelector('#messages [data-message-id=rm_a_m120]');
      return { expired: rows.filter(node => node.classList.contains('chat-msg-expired')).length, marks: document.querySelectorAll('#messages .chat-msg-expired-icon').length,
        boundary: rows.filter(node => node.classList.contains('expiry-boundary')).map(node => node.dataset.seq), labels: document.querySelectorAll('#messages .expiry-label').length,
        chip: root.querySelector(':scope > .chat-msg-bubble > .thread-chip').textContent, action: root.querySelector('.thread-action').title, toolbar: root.querySelector('.message-actions').getAttribute('aria-label') };
    });
    const before = await state();
    assert.equal(before.chip, '3 replies');
    await rootedEvaluate(page, async () => {
      const { retention } = await import('/js/retention.js'), chat = window.__chat;
      chat.rows = chat.rows.map(message => ({ ...message, expirable: true, created_at: message.seq <= 60 ? '2020-01-01T00:00:00Z' : new Date().toISOString() }));
      retention.seconds = 3600; chat.store.syncExpiry();
    });
    const marked = await state();
    assert.deepEqual([marked.expired, marked.marks, marked.boundary, marked.labels], [27, 27, ['61'], 1], 'the old rows carry the hourglass and the first newer one the boundary');
    await rootedEvaluate(page, async () => { const { retention } = await import('/js/retention.js'); retention.seconds = 0; window.__chat.store.syncExpiry(); });
    assert.deepEqual(await page.evaluate(() => [document.querySelectorAll('#messages .chat-msg-expired').length, document.querySelectorAll('#messages .expiry-boundary').length, document.querySelectorAll('#messages .chat-msg-expired-icon, #messages .expiry-label').length]), [0, 0, 0], 'and they leave when expiry is turned off');
    await page.evaluate(() => { window.__data.rooms.rm_a.messages.push({ id: 'rm_a_t9', seq: 998, no: 998, room_id: 'rm_a', author_kind: 'user', author_id: 'usr_ann', author_name: 'ann', body: 'one more', created_at: '2026-01-10T12:00:00Z', reply_to: '', thread_root: 'rm_a_m120' }); return window.__chat.refreshMessages(); });
    await settle(page);
    const grown = await state();
    assert.deepEqual([grown.chip, grown.action === before.action], ['4 replies', false], 'a new reply updates its root\'s chip and thread action');
    await page.evaluate(() => { const chat = window.__chat; chat.rows = chat.rows.map(message => message.id === 'rm_a_m120' ? { ...message, no: 4242 } : message); chat.listUpdate(); });
    assert.equal((await state()).toolbar, 'Actions for message #4242', 'a changed record draws its toolbar again');
    assert.equal(await page.evaluate(() => document.querySelector('#messages [data-message-id=rm_a_m120] .message-reply').title), 'Reply to #4242', 'and its buttons');
    await page.close();
  }

  // The thread panel's rows draw only when their record or their keys change, and leave with their thread.
  if (ROWS) {
    const renders = page => rootedEvaluate(page, () => import('/js/pages/chat/rows.js').then(rows => rows.rowRenders.thread));
    const entries = page => page.evaluate(() => [...document.querySelectorAll('#thread-messages > article.thread-entry')].map(node => node.dataset.messageId));
    const opened_ = async () => {
      const page = await mount();
      await addReplies(page, 3);
      await page.evaluate(() => {
        const messages = window.__data.rooms.rm_a.messages, last = messages.find(message => message.id === 'rm_a_t2');
        last.author_kind = 'agent'; last.author_id = 'agt_x'; last.author_name = 'tess'; last.author_tool = 'claude'; last.author_model = 'm';
        window.__data.agents = [{ id: 'agt_x', room_id: 'rm_a', slug: 'tess', name: 'tess', tool: 'claude', model: 'm', role_emoji: '🛠', role: 'dev', project_id: 'prj_a' }];
      });
      await openRoom(page, 'rm_a'); await opened(page); await settle(page);
      await chip(page, 'rm_a_m120');
      await page.waitForFunction(() => document.querySelectorAll('#thread-messages > article.thread-entry').length === 4); await settle(page);
      return page;
    };
    {
      const page = await opened_();
      const delta = async action => { const before = await renders(page); await page.evaluate(action); await settle(page); return (await renders(page)) - before; };
      assert.deepEqual(await entries(page), ['rm_a_m120', 'rm_a_t1', 'rm_a_t2', 'rm_a_t3']);
      await page.evaluate(() => { window.__data.rooms.rm_a.messages.push({ id: 'rm_a_t4', seq: 999, no: 999, room_id: 'rm_a', author_kind: 'user', author_id: 'usr_ann', author_name: 'ann', body: 'live reply', created_at: '2026-01-10T12:00:00Z', reply_to: '', thread_root: 'rm_a_m120' }); });
      assert.equal(await delta(() => window.__chat.refreshMessages()), 1, 'a live reply draws one row');
      await page.evaluate(() => { const chat = window.__chat; chat.threadEntries = chat.threadEntries.map(message => message.id === 'rm_a_t3' ? { ...message, body: 'a **bold** b' } : message); chat.threadUpdate(); });
      const bold = () => page.evaluate(() => !!document.querySelector('#thread-messages [data-message-id=rm_a_t3] .chat-msg-body strong'));
      assert.equal(await bold(), true, 'rendered Markdown');
      assert.equal(await delta(() => window.__chat.setRaw(true)), 5, 'the Markdown mode draws every row');
      assert.equal(await bold(), false, 'and shows the raw text');
      assert.equal(await delta(() => window.__chat.setRaw(false)), 5, 'and back');
      assert.equal(await delta(() => { window.__chat.mentionIndex = { signature: 'other' }; window.__chat.threadUpdate(); }), 5, 'a new mention index draws every row');
      assert.equal(await delta(() => { window.__chat.mentionIndex = null; window.__chat.threadUpdate(); }), 5, 'and back');
      assert.equal(await delta(() => window.__chat.threadUpdate()), 0, 'an update with nothing new draws nothing');
      const item = { id: 'inb', message_id: 'rm_a_t1', kind: 'question', rev: 0, proposed_answers: ['Go'], free_text: true, can_decide: true };
      assert.equal(await delta(() => window.__chat.updateAnswerControls([{ id: 'inb', message_id: 'rm_a_t1', kind: 'question', rev: 0, proposed_answers: ['Go'], free_text: true, can_decide: true }])), 1, 'an answer for one reply draws that row');
      assert.deepEqual(await page.evaluate(() => [...document.querySelectorAll('#thread-messages .answer-controls')].map(node => node.closest('article').dataset.messageId)), ['rm_a_t1']);
      const goButtons = () => page.evaluate(() => [...document.querySelectorAll('#thread-messages [data-message-id=rm_a_t1] .answer-controls .proposed-answer-btn')].map(button => button.textContent).join());
      assert.equal(await goButtons(), 'Go,Own answer…', 'the buttons of the question (and Own answer…, as free text is allowed)');
      assert.equal(await delta(() => window.__chat.updateAnswerControls([{ id: 'inb', message_id: 'rm_a_t1', kind: 'question', rev: 1, proposed_answers: ['Go', 'Other'], free_text: true, can_decide: true }])), 1, 'a new revision draws it again');
      assert.equal(await goButtons(), 'Go,Other,Own answer…', 'with the new revision\'s buttons');
      assert.equal(await delta(() => window.__chat.updateAnswerControls([])), 1, 'a closed question draws its row');
      assert.equal(await page.evaluate(() => !!document.querySelector('#thread-messages [data-message-id=rm_a_t1] .answer-done')), true, 'and leaves "Answered"');
      await page.evaluate(() => window.__chat.setAgents([{ id: 'agt_x', room_id: 'rm_a', slug: 'tess', name: 'tess', tool: 'claude', model: 'm', role_emoji: '🛠', role: 'dev', project_id: 'prj_a' }])); await settle(page);
      assert.equal(await delta(() => { window.__chat.setAgents([{ id: 'agt_x', room_id: 'rm_a', slug: 'tess', name: 'tess', tool: 'claude', model: 'm', role_emoji: '🔧', role: 'dev', project_id: 'prj_a' }]); }), 1, 'a changed sender draws only its rows');
      assert.equal(await page.evaluate(() => document.querySelector('#thread-messages [data-message-id=rm_a_t2] .message-role').textContent), '🔧');
      assert.equal(await delta(() => { window.__chat.setAgents([{ id: 'agt_x', room_id: 'rm_a', slug: 'tess', name: 'tess', tool: 'codex', model: 'm', role_emoji: '🔧', role: 'dev', project_id: 'prj_a' }]); }), 1, 'a changed agent redraws only its rows');
      assert.match(await page.evaluate(() => document.querySelector('#thread-messages [data-message-id=rm_a_t2] .msg-sender-icon').getAttribute('src')), /claude/, 'the old message keeps its recorded harness icon');
      // a changed record draws its row, one field at a time
      const fields = [
        ['no', { no: 4242 }, () => document.querySelector('#thread-messages [data-message-id=rm_a_t3] .chat-msg-id').textContent === '#4242'],
        ['body', { body: 'changed words' }, () => document.querySelector('#thread-messages [data-message-id=rm_a_t3] .chat-msg-body').textContent.includes('changed words')],
        ['created_at', { created_at: '2020-02-02T02:02:02Z' }, () => document.querySelector('#thread-messages [data-message-id=rm_a_t3] time').dateTime === '2020-02-02T02:02:02Z'],
        ['needs_attention', { needs_attention: true }, () => !!document.querySelector('#thread-messages [data-message-id=rm_a_t3] .chat-msg-attention-icon') && document.querySelector('#thread-messages [data-message-id=rm_a_t3]').classList.contains('needs-attention')],
        ['usage', { usage: { input_tokens: 5, output_tokens: 6 } }, () => !!document.querySelector('#thread-messages [data-message-id=rm_a_t3] .chat-msg-usage-toggle')],
        ['visual_plan', { visual_plan: [{ type: 'markdown', title: 'Plan', data: { markdown: 'Plan **text**' } }] }, () => !!document.querySelector('#thread-messages [data-message-id=rm_a_t3] .visual-plan .visual-plan-block')],
        ['proposed_answers', { proposed_answers: ['Proceed', 'Hold'] }, () => document.querySelector('#thread-messages [data-message-id=rm_a_t3] .answer-history')?.textContent === 'No longer pending'],
        ['proposed_answers again', { proposed_answers: ['Other'] }, () => document.querySelector('#thread-messages [data-message-id=rm_a_t3] .answer-history')?.textContent === 'No longer pending'],
        // a handoff's outcome: a word with a glyph; failed is filled, so it does not rest on the text colour alone, and done is not
        ['outcome done', { outcome: 'done' }, () => { const badge = document.querySelector('#thread-messages [data-message-id=rm_a_t3] .handoff-outcome'); return badge?.dataset.outcome === 'done' && badge.textContent.trim() === '✓ Done' && getComputedStyle(badge).backgroundColor === 'rgba(0, 0, 0, 0)'; }],
        ['outcome failed', { outcome: 'failed' }, () => { const badge = document.querySelector('#thread-messages [data-message-id=rm_a_t3] .handoff-outcome'); return badge?.classList.contains('handoff-outcome-failed') && badge.textContent.trim() === '✕ Failed' && badge.title.includes('could not be done') && getComputedStyle(badge).backgroundColor !== 'rgba(0, 0, 0, 0)' && getComputedStyle(badge).fontWeight === '700'; }],
        ['outcome unknown', { outcome: null }, () => !document.querySelector('#thread-messages [data-message-id=rm_a_t3] .handoff-outcome')],
      ];
      for (const [name, change, check] of fields) {
        const drawn = await rootedEvaluate(page, async (change, source) => {
          const rows = await import('/js/pages/chat/rows.js'), chat = window.__chat, before = rows.rowRenders.thread;
          chat.threadEntries = chat.threadEntries.map(message => message.id === 'rm_a_t3' ? { ...message, ...change } : message); chat.threadUpdate();
          return rows.rowRenders.thread - before;
        }, change);
        assert.equal(drawn, 1, `a changed ${name} draws one row`);
        assert.equal(await page.evaluate(check), true, `a changed ${name} shows`);
      }
      // the rows leave with their thread
      await page.evaluate(() => window.__chat.closeThread()); await settle(page);
      assert.deepEqual(await entries(page), [], 'closing the thread removes its rows');
      await chip(page, 'rm_a_m120');
      await page.waitForFunction(() => document.querySelectorAll('#thread-messages > article.thread-entry').length > 1); await settle(page);
      await openRoom(page, 'rm_b'); await opened(page); await settle(page);
      assert.deepEqual(await entries(page), [], 'leaving the room removes them too');
      await page.close();
    }
  }

  if (STORE) {
    const view = page => page.evaluate(() => { const store = window.__chat.store; return { rows: store.messages.size, newest: store.newestSeq, oldest: store.oldestSeq, more: store.hasMoreOlder, window: store.contextMode, windowSeq: store.windowSeq, catching: store.catchingUp, missed: store.missedIDs.size, loadingOlder: store.loadingOlder, loadingNewer: store.loadingNewer, loading: store.initialLoading }; });
    const page = await mount();
    assert.deepEqual(await view(page), { rows: 0, newest: 0, oldest: 0, more: false, window: false, windowSeq: 0, catching: false, missed: 0, loadingOlder: false, loadingNewer: false, loading: false });
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    assert.deepEqual(await view(page), { rows: 100, newest: 130, oldest: 31, more: true, window: false, windowSeq: 0, catching: false, missed: 0, loadingOlder: false, loadingNewer: false, loading: false }, 'the newest page');
    await page.evaluate(() => window.__chat.jumpToMessage('rm_a_m10')); await settle(page);
    assert.deepEqual(await view(page), { rows: 100, newest: 130, oldest: 1, more: true, window: true, windowSeq: 100, catching: false, missed: 0, loadingOlder: false, loadingNewer: false, loading: false }, 'a window around a message');
    await page.evaluate(() => { window.__data.rooms.rm_a.messages.push({ id: 'rm_a_m131', seq: 131, no: 131, room_id: 'rm_a', author_kind: 'user', author_id: 'usr_ann', author_name: 'ann', body: 'while away', created_at: '2026-01-10T12:00:00Z', reply_to: '', thread_root: '' }); return window.__chat.refreshMessages(); }); await settle(page);
    assert.deepEqual([(await view(page)).missed, (await view(page)).newest], [1, 131], 'an arrival while a window is shown is counted');
    await page.evaluate(() => { const list = document.querySelector('#messages'); list.scrollTop = list.scrollHeight; });
    await page.waitForFunction(() => window.__chat.store.contextMode === false, { timeout: 5000 }); await settle(page);
    assert.deepEqual(await view(page), { rows: 131, newest: 131, oldest: 1, more: true, window: false, windowSeq: 0, catching: false, missed: 0, loadingOlder: false, loadingNewer: false, loading: false }, 'the latest view again');
    await page.evaluate(() => window.__chat.reset());
    assert.deepEqual(await view(page), { rows: 0, newest: 0, oldest: 0, more: false, window: false, windowSeq: 0, catching: false, missed: 0, loadingOlder: false, loadingNewer: false, loading: false }, 'a reset empties it');
    await page.close();
    // overlapping live refreshes draw a message once and leave the cursor at the newest
    for (const order of ['older first', 'newer first']) {
      const page = await mount();
      await openRoom(page, 'rm_a'); await opened(page); await settle(page);
      await hold(page, 'GET', 'rooms/rm_a/messages\\?after=');
      await page.evaluate(() => { window.__data.rooms.rm_a.messages.push({ id: 'rm_a_m131', seq: 131, no: 131, room_id: 'rm_a', author_kind: 'user', author_id: 'usr_ann', author_name: 'ann', body: 'twice', created_at: '2026-01-10T12:00:00Z', reply_to: '', thread_root: '' }); window.__a = window.__chat.refreshMessages(); });
      const one = await waitRequest(page, 'GET', 'rooms/rm_a/messages\\?after=');
      await page.evaluate(() => { window.__b = window.__chat.refreshMessages(); }); await page.waitForFunction(() => window.__requests.filter(request => request.method === 'GET' && /messages\?after=/.test(request.path) && !request.answered).length === 2);
      const two = await find(page, 'GET', 'rooms/rm_a/messages\\?after=');
      for (const index of order === 'older first' ? [one, two] : [two, one]) await serve(page, index);
      await page.evaluate(() => Promise.all([window.__a, window.__b])); await settle(page);
      assert.deepEqual([await page.evaluate(() => document.querySelectorAll('[data-message-id=rm_a_m131]').length), (await view(page)).newest, (await view(page)).rows], [1, 131, 101], `overlapping refreshes, ${order}: one row, the cursor at the newest`);
      await page.close();
    }
    // the reactions of different messages read at once are both kept; of one message the newest read wins whichever answer comes first
    for (const order of ['older first', 'newer first']) {
      const page = await reactionRoom();
      await openRoom(page, 'rm_a'); await opened(page); await settle(page);
      await hold(page, 'GET', '/api/messages/rm_a_m1(28|29)/reactions');
      await page.evaluate(() => { window.__data.reactions.rm_a_m128 = [{ emoji: '👍', member_kind: 'user', member_id: 'usr_ann', member_name: 'ann' }]; window.__chat.refreshReactions('rm_a_m128'); window.__first = window.__chat.refreshReactions('rm_a_m129'); });
      await page.waitForFunction(() => window.__requests.filter(request => /reactions$/.test(request.path) && !request.answered && /m129|m128/.test(request.path)).length >= 2);
      const older = await find(page, 'GET', '/api/messages/rm_a_m129/reactions'), other = await find(page, 'GET', '/api/messages/rm_a_m128/reactions');
      await page.evaluate(() => { window.__data.reactions.rm_a_m129 = [{ emoji: '🚀', member_kind: 'user', member_id: 'usr_ann', member_name: 'ann' }]; window.__second = window.__chat.refreshReactions('rm_a_m129'); });
      await page.waitForFunction(() => window.__requests.filter(request => request.path.endsWith('rm_a_m129/reactions') && !request.answered).length === 2);
      const newer = await find(page, 'GET', '/api/messages/rm_a_m129/reactions');
      await answer(page, other, 200, [{ emoji: '👍', member_kind: 'user', member_id: 'usr_ann', member_name: 'ann' }]);
      const answers = [[older, [{ emoji: '👀', member_kind: 'user', member_id: 'usr_ann', member_name: 'ann' }]], [newer, [{ emoji: '🚀', member_kind: 'user', member_id: 'usr_ann', member_name: 'ann' }]]];
      for (const [index, body] of order === 'older first' ? answers : answers.slice().reverse()) await answer(page, index, 200, body);
      await page.evaluate(() => Promise.all([window.__first, window.__second])); await settle(page);
      assert.deepEqual(await page.evaluate(() => [window.__chat.store.reactions.get('rm_a_m129')?.map(entry => entry.emoji), window.__chat.store.reactions.get('rm_a_m128')?.map(entry => entry.emoji)]), [['🚀'], ['👍']], `reactions, ${order}: the newest read of a message wins and another message's read is kept`);
      await page.close();
    }
    // one older page at a time; a forward page only in a window and not beside an older page
    {
      const page = await mount();
      await openRoom(page, 'rm_a'); await opened(page); await settle(page);
      const count = (re) => page.evaluate(re => window.__requests.filter(request => request.method === 'GET' && new RegExp(re).test(request.path)).length, re);
      const sent = await page.evaluate(() => window.__requests.length);
      await page.evaluate(() => window.__chat.loadNewer()); await settle(page);
      assert.equal(await page.evaluate(() => window.__requests.length), sent, 'no forward page outside a window');
      await hold(page, 'GET', 'rooms/rm_a/messages\\?before=');
      await page.evaluate(() => { window.__a = window.__chat.loadOlder(); window.__b = window.__chat.loadOlder(); }); await settle(page);
      assert.equal(await count('messages\\?before='), 1, 'a second older page is not asked for while one is out');
      const older = await waitRequest(page, 'GET', 'rooms/rm_a/messages\\?before=');
      await page.evaluate(() => { window.__chat.store.contextMode = true; window.__chat.store.windowSeq = 77; window.__chat.loadNewer(); }); await settle(page);
      assert.equal(await count('messages\\?after=77'), 0, 'no forward page while an older page is out');
      await page.evaluate(() => { window.__chat.store.contextMode = false; window.__chat.store.windowSeq = 0; });
      await serve(page, older); await settle(page);
      await hold(page, 'GET', 'rooms/rm_a/messages\\?after=77');
      await page.evaluate(() => { window.__chat.store.contextMode = true; window.__chat.store.windowSeq = 77; window.__c = window.__chat.loadNewer(); window.__d = window.__chat.loadNewer(); }); await settle(page);
      assert.equal(await count('messages\\?after=77'), 1, 'a second forward page is not asked for while one is out');
      await serve(page, await waitRequest(page, 'GET', 'rooms/rm_a/messages\\?after=77')); await page.evaluate(() => Promise.all([window.__c, window.__d])); await page.evaluate(() => Promise.all([window.__a, window.__b])); await settle(page);
      await page.close();
    }
    // An older page asked for while a forward page is out is queued, then fetched from the cursor the window settled
    // on: the two directions never overlap in one window, so no gap opens between the pages.
    {
      // The render cap is lowered so that when the forward page lands the oldest trim really moves the cursor (150
      // rows past a cap of 130 drop seq 1..20 and settle the cursor on 21); with the default cap the cursor would
      // never move and the queued page could not be told from one asked for the settled cursor.
      const page = await mount({ rooms: { rm_a: 170 }, setup: 'window.__renderCap = 130;' });
      await openRoom(page, 'rm_a'); await opened(page); await settle(page);
      await page.evaluate(() => window.__chat.jumpToMessage('rm_a_m10')); await settle(page);
      assert.deepEqual(await page.evaluate(() => [window.__chat.contextMode, window.__chat.store.windowSeq, window.__chat.store.oldestSeq]), [true, 100, 1], 'the window sits on the room\'s first page');
      await hold(page, 'GET', 'rooms/rm_a/messages\\?after=100');
      await hold(page, 'GET', 'rooms/rm_a/messages\\?before=');
      await page.evaluate(() => { window.__fwd = window.__chat.loadNewer(); }); await settle(page);
      await page.evaluate(() => { window.__older = window.__chat.loadOlder(); }); await settle(page);
      assert.deepEqual(await page.evaluate(() => [window.__requests.filter(request => request.method === 'GET' && /messages\?before=/.test(request.path)).length, window.__chat.store.pendingOlder, window.__chat.store.loadingOlder, window.__chat.olderStatus.hidden]), [0, true, false, true], 'an older page beside a forward page is queued, not asked for');
      // The reader mid-window keeps the oldest trim from deferring (the jump left them near the window's top) and the
      // scroll listeners from paging on their own.
      await page.evaluate(() => { const list = document.querySelector('#messages'); list.scrollTop = Math.floor(list.scrollHeight / 2); }); await settle(page);
      await serve(page, await waitRequest(page, 'GET', 'rooms/rm_a/messages\\?after=100'));
      const queued = await waitRequest(page, 'GET', 'rooms/rm_a/messages\\?before=21&limit=50$');
      await serve(page, queued); await settle(page);
      assert.deepEqual(await page.evaluate(() => {
        const store = window.__chat.store;
        const rows = [...document.querySelectorAll('#messages > article.chat-msg')].map(node => store.messages.get(node.dataset.messageId).seq);
        return [rows.some((seq, i) => i && seq !== rows[i - 1] + 1), store.oldestSeq, store.hasMoreOlder, store.pendingOlder, store.loadingOlder, store.loadingNewer];
      }), [false, 1, false, false, false, false], 'the queued older page lands from the moved cursor, with no gap and no flag left set');
      await page.close();
    }
    // An older page whose cursor moved while it was out is dropped: it would land behind a gap, so the rows and the
    // cursor stay as they are and the next fetch reads from the current cursor.
    {
      const page = await mount({ rooms: { rm_a: 130 } });
      await openRoom(page, 'rm_a'); await opened(page); await settle(page);
      await hold(page, 'GET', 'rooms/rm_a/messages\\?before=');
      await page.evaluate(() => { { const reader = document.querySelector('#messages'); reader.dispatchEvent(new WheelEvent('wheel', { bubbles: true })); reader.scrollTop = 0; } });
      const held = await waitRequest(page, 'GET', 'rooms/rm_a/messages\\?before=');
      // The cursor moving under the page while it was out (a trim dropped the rows it was aimed at), stood in for directly: the request went out for seq 31.
      await page.evaluate(() => { window.__chat.store.oldestSeq = 56; });
      await serve(page, held); await settle(page);
      assert.deepEqual(await page.evaluate(() => {
        const store = window.__chat.store;
        const rows = [...document.querySelectorAll('#messages > article.chat-msg')].map(node => store.messages.get(node.dataset.messageId).seq);
        return [rows.length, rows[0], store.oldestSeq, store.hasMoreOlder, store.loadingOlder, store.pendingOlder];
      }), [100, 31, 56, true, false, false], 'a stale older page is dropped, rows and cursor untouched');
      await release(page, 'rooms/rm_a/messages\\?before=');
      await page.evaluate(() => { window.__again = window.__chat.loadOlder(); }); await page.evaluate(() => window.__again); await settle(page);
      assert.deepEqual(await page.evaluate(() => {
        const store = window.__chat.store;
        const rows = [...document.querySelectorAll('#messages > article.chat-msg')].map(node => store.messages.get(node.dataset.messageId).seq);
        return [rows.length, rows[0], rows.every((seq, i) => !i || seq === rows[i - 1] + 1), store.oldestSeq];
      }), [125, 6, true, 6], 'the next fetch reads from the current cursor');
      await page.close();
    }
    // An older page queued while a forward page is out is fetched even when that forward page is short and the window
    // ends at the live end: the queue is the reader's scroll, not the window's, and it is not dropped with the window.
    {
      const page = await mount({ rooms: { rm_a: 130 }, openPage: 25 });
      await openRoom(page, 'rm_a'); await opened(page); await settle(page);
      await page.evaluate(() => window.__chat.jumpToMessage('rm_a_m60')); await settle(page);
      assert.deepEqual(await page.evaluate(() => [window.__chat.contextMode, window.__chat.store.oldestSeq, window.__chat.store.windowSeq, window.__chat.store.hasMoreOlder]), [true, 10, 109, true], 'the jump window sits on rows 10..109');
      await hold(page, 'GET', 'rooms/rm_a/messages\\?after=109');
      await page.evaluate(() => { window.__fwd = window.__chat.loadNewer(); }); await settle(page);
      await page.evaluate(() => { window.__older = window.__chat.loadOlder(); }); await settle(page);
      assert.deepEqual(await page.evaluate(() => [window.__requests.filter(request => request.method === 'GET' && /messages\?before=/.test(request.path)).length, window.__chat.store.pendingOlder, window.__chat.store.loadingOlder, window.__chat.olderStatus.hidden]), [0, true, false, true], 'the older page is queued while the forward page is out');
      // The forward page is short (seq 110..130): leaveWindow makes the room the latest view, and the queued older
      // page must still be asked for afterwards, from the cursor the window left behind (seq 10). The queued page is
      // held like the forward one, so the fetch the queue turns into stays unanswered for the test to answer.
      await hold(page, 'GET', 'rooms/rm_a/messages\\?before=10&limit=50$');
      await serve(page, await waitRequest(page, 'GET', 'rooms/rm_a/messages\\?after=109'));
      await page.evaluate(() => Promise.all([window.__fwd])); await settle(page);
      assert.equal(await page.evaluate(() => window.__requests.filter(request => request.method === 'GET' && /messages\?before=10&limit=50$/.test(request.path)).length), 1, 'the queued older page is fetched even when the forward page ends at the live end');
      await serve(page, await waitRequest(page, 'GET', 'rooms/rm_a/messages\\?before=10&limit=50$')); await settle(page);
      assert.deepEqual(await page.evaluate(() => {
        const store = window.__chat.store;
        const rows = [...document.querySelectorAll('#messages > article.chat-msg')].map(node => store.messages.get(node.dataset.messageId).seq);
        return [rows.length, rows[0], rows.some((seq, i) => i && seq !== rows[i - 1] + 1), store.oldestSeq, store.hasMoreOlder, store.pendingOlder, store.loadingOlder, store.loadingNewer];
      }), [130, 1, false, 1, false, false, false, false], 'the queued older page lands behind the rows the window kept, with no gap and no flag left set');
      await page.close();
    }
    // a forward page that was out when the window moved or closed is dropped
    for (const how of ['another window', 'latest view']) {
      const page = await mount();
      await openRoom(page, 'rm_a'); await opened(page); await settle(page);
      await page.evaluate(() => window.__chat.jumpToMessage('rm_a_m10')); await settle(page);
      await hold(page, 'GET', 'rooms/rm_a/messages\\?after=100');
      await page.evaluate(() => { window.__late = window.__chat.loadNewer(); });
      const held = await waitRequest(page, 'GET', 'rooms/rm_a/messages\\?after=100');
      if (how === 'another window') { await page.evaluate(() => window.__chat.jumpToMessage('rm_a_m120')); await settle(page); }
      else await page.evaluate(() => { window.__chat.store.contextMode = false; });
      const before = await view(page);
      await serve(page, held); await page.evaluate(() => window.__late); await settle(page);
      assert.deepEqual(await view(page), { ...before, loadingNewer: false }, `${how}: a late forward page changes nothing`);
      await page.close();
    }
    // a reaction change released after the room was left and shown again reads nothing
    {
      const page = await reactionRoom();
      await openRoom(page, 'rm_a'); await opened(page); await settle(page);
      await hold(page, 'PUT', '/reactions/');
      await page.evaluate(() => { window.__toggle = window.__chat.toggleReaction('rm_a_m130', '🎉'); });
      const held = await waitRequest(page, 'PUT', '/reactions/');
      await page.evaluate(() => { window.__holds.length = 0; });
      await openRoom(page, 'rm_b'); await opened(page); await settle(page);
      await openRoom(page, 'rm_a'); await opened(page); await settle(page);
      const reads = await page.evaluate(() => window.__requests.filter(request => request.method === 'GET' && /reactions$/.test(request.path)).length);
      await serve(page, held); await page.evaluate(() => window.__toggle); await settle(page);
      assert.equal(await page.evaluate(() => window.__requests.filter(request => request.method === 'GET' && /reactions$/.test(request.path)).length), reads, 'a stale reaction change starts no reactions read');
      await page.close();
    }
    // a catch-up released after the room changed leaves the suppression set of a newer catch-up alone
    {
      const page = await mount();
      await openRoom(page, 'rm_a'); await opened(page); await settle(page);
      await page.evaluate(() => window.__chat.jumpToMessage('rm_a_m10')); await settle(page);
      await hold(page, 'GET', 'rooms/rm_a/messages\\?after=');
      await page.evaluate(() => { window.__old = window.__chat.store.leaveWindow(); });
      const oldRead = await waitRequest(page, 'GET', 'rooms/rm_a/messages\\?after=');
      await page.evaluate(() => { window.__holds.length = 0; });
      assert.equal(await page.evaluate(() => window.__chat.store.announcedIDs instanceof Set), true, 'a catch-up in flight holds a suppression set');
      await openRoom(page, 'rm_b'); await opened(page); await settle(page);
      assert.equal(await page.evaluate(() => window.__chat.store.announcedIDs), null, 'another room starts with none');
      await openRoom(page, 'rm_a'); await opened(page); await settle(page);
      await page.evaluate(() => window.__chat.jumpToMessage('rm_a_m10')); await settle(page);
      await page.evaluate(() => { window.__data.rooms.rm_a.messages.push({ id: 'rm_a_m131', seq: 131, no: 131, room_id: 'rm_a', author_kind: 'user', author_id: 'usr_ann', author_name: 'ann', body: 'while away', created_at: '2026-01-10T12:00:00Z', reply_to: '', thread_root: '' }); return window.__chat.refreshMessages(); }); await settle(page);
      await hold(page, 'GET', 'rooms/rm_a/messages\\?after=');
      await page.evaluate(() => { window.__new = window.__chat.store.leaveWindow(); });
      const newRead = await waitRequest(page, 'GET', 'rooms/rm_a/messages\\?after=');
      await page.evaluate(() => { window.__holds.length = 0; });
      await serve(page, oldRead); await page.evaluate(() => window.__old); await settle(page);
      assert.equal(await page.evaluate(() => window.__chat.store.announcedIDs instanceof Set), true, 'an old catch-up leaves the newer one its suppression set');
      await serve(page, newRead); await page.evaluate(() => window.__new); await settle(page);
      assert.equal(await page.evaluate(() => window.__chat.store.announcedIDs), null, 'the newer catch-up clears it');
      await page.close();
    }
    // a jump to another window ends the suppression of a catch-up that was out
    {
      const page = await mount();
      await openRoom(page, 'rm_a'); await opened(page); await settle(page);
      await page.evaluate(() => window.__chat.jumpToMessage('rm_a_m10')); await settle(page);
      await hold(page, 'GET', 'rooms/rm_a/messages\\?after=');
      await page.evaluate(() => { window.__old = window.__chat.store.leaveWindow(); });
      const read = await waitRequest(page, 'GET', 'rooms/rm_a/messages\\?after=');
      await page.evaluate(() => { window.__holds.length = 0; window.__chat.jumpToMessage('rm_a_m110'); }); await settle(page);
      assert.equal(await page.evaluate(() => window.__chat.store.announcedIDs), null, 'a new window starts with none');
      await serve(page, read); await page.evaluate(() => window.__old); await settle(page);
      await page.close();
    }
    // once the store is destroyed none of its entries touches the host or sends a request
    {
      const page = await mount();
      await openRoom(page, 'rm_a'); await opened(page); await settle(page);
      await page.evaluate(() => window.__chat.jumpToMessage('rm_a_m10')); await settle(page);
      await page.evaluate(() => window.__chat.destroy());
      const outcome = await page.evaluate(async () => {
        const chat = window.__chat, store = chat.store, hostCalls = [], sent = window.__requests.length;
        for (const name of ['beginOpen', 'pageDrawn', 'showNewest', 'loadOlderIfShort', 'announce', 'updateLatestLabel', 'showOlderStatus', 'holdPlace', 'say', 'anchorUpdate', 'showLatestButton', 'beginWindow', 'windowDrawn', 'showWindow', 'showReply', 'showRow', 'beginThread', 'showThreadPage', 'showThreadOlderStatus', 'holdThreadPlace', 'beginThreadSend', 'sentThreadReply', 'threadSendFailed', 'restoreThreadDraft', 'sendInput', 'beginSend', 'sendAsAnswer', 'sentMessage', 'sendFailed', 'sendFinished', 'listUpdate', 'threadUpdate', 'threadClosed', 'updateThreadNewMarker', 'hideThreadLatest', 'noteRow', 'scheduleMentions', 'showThreadCount', 'followList', 'renderPending']) { const original = chat[name]; chat[name] = function (...args) { hostCalls.push(name); return original.apply(this, args); }; }
        chat.room = { id: 'rm_a', lifecycle: 'open' }; store.expiry = { expired: new Set(['zz']), divider: null }; store.hasMoreOlder = true; store.oldestSeq = 5; chat.nodes.set('rm_a_m1', document.createElement('article'));
        chat.threadRoot = { id: 'rm_a_m120', seq: 120 }; store.threadHasMoreOlder = true; store.threadOldestSeq = 5; chat.threadDraft.value = 'late reply'; chat.draft.value = 'late message';
        for (const name of ['open', 'openThread']) { const original = store[name]; store[name] = function (...args) { hostCalls.push(`store.${name}`); return original.apply(this, args); }; }
        store.windowSeq = 5; store.contextMode = true; store.newestSeq = 9; const before = [store.windowSeq, store.contextMode, store.newestSeq, store.catchingUp, store.threadGeneration, store.loadingOlderThread];
        for (const call of [() => store.open({ id: 'rm_a' }), () => store.refresh(), () => store.loadOlder(), () => store.loadNewer(), () => store.leaveWindow(), () => store.jump('rm_a_m10'), () => store.jump(7), () => store.refreshReactions('rm_a_m1'), () => store.toggleReaction('rm_a_m1', '👍'), () => store.openThread({ id: 'rm_a_m120', seq: 120 }), () => store.loadOlderThread(), () => store.sendThread(), () => store.send(), () => store.reopenLatest(), () => store.syncExpiry(), () => store.addFiles([new File(['x'], 'a.txt')]), () => store.removeAttachment({ id: 'att_1' })]) { try { await call(); } catch (error) { hostCalls.push(`threw ${error.message}`); } }
        return [hostCalls, window.__requests.length - sent, before, [store.windowSeq, store.contextMode, store.newestSeq, store.catchingUp, store.threadGeneration, store.loadingOlderThread]];
      });
      assert.deepEqual([outcome[0], outcome[1], outcome[3]], [['store.open', 'store.openThread'], 0, outcome[2]], 'a destroyed store entry touches nothing and reopens nothing');
      await page.close();
    }
    // an open thread: a late check for newer replies after the thread closed settles nothing
    {
      const page = await mount();
      await addReplies(page, 3);
      await openRoom(page, 'rm_a'); await opened(page); await settle(page);
      await hold(page, 'GET', 'thread_root=rm_a_m120&after=');
      await page.evaluate(() => { window.__settled = 0; const store = window.__chat.store, settled = store.settleThreadLatest; store.settleThreadLatest = function (...args) { window.__settled++; return settled.apply(this, args); }; window.__open = window.__chat.openThread(window.__chat.messages.get('rm_a_m120'), { id: 'rm_a_t2' }); });
      const held = await waitRequest(page, 'GET', 'thread_root=rm_a_m120&after=');
      await page.evaluate(() => { window.__holds.length = 0; window.__chat.closeThread(); });
      await serve(page, held); await page.evaluate(() => window.__open); await settle(page);
      assert.equal(await page.evaluate(() => window.__settled), 0, 'a late newer-replies check settles nothing');
      await page.close();
    }
    // older replies of a thread: one read at a time, only with a thread open and more behind it, and a read of a closed thread leaves the new one's flag alone
    {
      const page = await mount();
      await addReplies(page, 130);
      await openRoom(page, 'rm_a'); await opened(page); await settle(page);
      const reads = () => page.evaluate(() => window.__requests.filter(request => request.method === 'GET' && /thread_root=.*before=/.test(request.path)).length);
      await page.evaluate(() => { window.__chat.store.threadHasMoreOlder = true; window.__chat.store.threadOldestSeq = 5; window.__chat.loadOlderThread(); }); await settle(page);
      assert.equal(await reads(), 0, 'no older replies without a thread open');
      await page.evaluate(() => { window.__chat.store.threadHasMoreOlder = false; window.__chat.store.threadOldestSeq = 0; });
      await chip(page, 'rm_a_m120');
      await page.waitForFunction(() => document.querySelectorAll('#thread-messages > article.thread-entry').length > 1); await settle(page);
      await page.evaluate(() => { window.__chat.store.threadHasMoreOlder = false; window.__chat.loadOlderThread(); }); await settle(page);
      assert.equal(await reads(), 0, 'no older replies when none are behind');
      await page.evaluate(() => { window.__chat.store.threadHasMoreOlder = true; window.__chat.store.threadOldestSeq = 0; window.__chat.loadOlderThread(); }); await settle(page);
      assert.equal(await reads(), 0, 'no older replies without a cursor');
      await page.evaluate(() => { window.__chat.store.threadOldestSeq = 5; });
      await hold(page, 'GET', 'thread_root=.*before=');
      await page.evaluate(() => { window.__a = window.__chat.loadOlderThread(); window.__b = window.__chat.loadOlderThread(); }); await settle(page);
      assert.equal(await reads(), 1, 'a second older read is not asked for while one is out');
      const first = await waitRequest(page, 'GET', 'thread_root=.*before=');
      await page.evaluate(() => { window.__holds.length = 0; window.__chat.closeThread(); });
      await chip(page, 'rm_a_m120');
      await page.waitForFunction(() => document.querySelectorAll('#thread-messages > article.thread-entry').length > 1); await settle(page);
      await hold(page, 'GET', 'thread_root=.*before=');
      await page.evaluate(() => { window.__c = window.__chat.loadOlderThread(); });
      const second = await waitRequest(page, 'GET', 'thread_root=.*before=');
      await page.evaluate(() => { window.__holds.length = 0; });
      await serve(page, first); await page.evaluate(() => window.__a); await settle(page);
      assert.equal(await page.evaluate(() => window.__chat.store.loadingOlderThread), true, 'a read of the closed thread leaves the new one flagged loading');
      await serve(page, second); await page.evaluate(() => window.__c); await settle(page);
      await page.close();
    }
    // older replies go above the first reply without moving what the reader looks at
    {
      const page = await mount();
      await addReplies(page, 130);
      await openRoom(page, 'rm_a'); await opened(page); await settle(page);
      await chip(page, 'rm_a_m120');
      await page.waitForFunction(() => document.querySelectorAll('#thread-messages > article.thread-entry').length > 50); await settle(page);
      await hold(page, 'GET', 'thread_root=.*before=');
      await page.evaluate(() => { document.querySelector('#thread-messages').scrollTop = 0; });
      const held = await waitRequest(page, 'GET', 'thread_root=.*before=');
      await page.evaluate(() => { window.__holds.length = 0; });
      const before = await page.evaluate(() => { const node = document.querySelector('#thread-messages').children[1]; return { id: node.dataset.messageId, top: node.getBoundingClientRect().top }; });
      await serve(page, held);
      await page.waitForFunction(() => document.querySelectorAll('#thread-messages > article').length > 101, { timeout: 5000 }); await settle(page);
      const after = await page.evaluate(id => document.querySelector(`#thread-messages [data-message-id=${id}]`).getBoundingClientRect().top, before.id);
      assert.ok(Math.abs(after - before.top) < 1.5, `the reader's reply stays where it was (${before.top} -> ${after})`);
      await page.close();
    }
    // a failed older-replies read of a thread that was closed shows no error in the next
    {
      const page = await mount();
      await addReplies(page, 130);
      await openRoom(page, 'rm_a'); await opened(page); await settle(page);
      await chip(page, 'rm_a_m120');
      await page.waitForFunction(() => document.querySelectorAll('#thread-messages > article.thread-entry').length > 1); await settle(page);
      await hold(page, 'GET', 'thread_root=.*before=');
      await page.evaluate(() => { window.__late = window.__chat.loadOlderThread(); });
      const held = await waitRequest(page, 'GET', 'thread_root=.*before=');
      await page.evaluate(() => { window.__holds.length = 0; window.__chat.closeThread(); });
      await answer(page, held, 500, { error: 'late failure' }); await page.evaluate(() => window.__late); await settle(page);
      assert.equal(await page.evaluate(() => document.querySelector('#thread-error').textContent), '', 'a late failure shows no error');
      await page.close();
    }
    // a thread read of a store that was reset draws nothing
    {
      const page = await mount();
      await addReplies(page, 3);
      await openRoom(page, 'rm_a'); await opened(page); await settle(page);
      await hold(page, 'GET', 'thread_root=rm_a_m120');
      await page.evaluate(() => { window.__drawn = 0; const draw = window.__chat.updateThreadNewMarker; window.__chat.updateThreadNewMarker = function (...args) { window.__drawn++; return draw.apply(this, args); }; window.__open = window.__chat.openThread(window.__chat.messages.get('rm_a_m120')); });
      const held = await waitRequest(page, 'GET', 'thread_root=rm_a_m120');
      await page.evaluate(() => { window.__holds.length = 0; window.__chat.store.reset(); });
      await serve(page, held); await page.evaluate(() => window.__open); await settle(page);
      assert.equal(await page.evaluate(() => window.__drawn), 0, 'a thread read of a reset store draws nothing');
      await page.close();
    }
    // an answer sent through the inbox is current only while its room stays open
    for (const leave of [false, true]) {
      const page = await mount();
      await openRoom(page, 'rm_a'); await opened(page); await settle(page);
      await typeDraft(page, 'my answer');
      await page.evaluate(() => { window.__chat.sendAsAnswer = async (reply, attachments, body, current) => { await new Promise(resolve => { window.__release = resolve; }); window.__current = current(); return true; }; });
      await submit(page);
      await page.waitForFunction(() => !!window.__release);
      if (leave) { await openRoom(page, 'rm_b'); await opened(page); await settle(page); }
      await page.evaluate(() => { window.__release(); return window.__sending; }); await settle(page);
      assert.equal(await page.evaluate(() => window.__current), !leave, `an inbox answer is ${leave ? 'not ' : ''}current ${leave ? 'after the room changed' : 'in its room'}`);
      await page.close();
    }
    // a thread reply: none without a thread or text, and one answered after the room changed is not shown
    {
      const page = await mount();
      await addReplies(page, 3);
      await openRoom(page, 'rm_a'); await opened(page); await settle(page);
      const posts = () => page.evaluate(() => window.__requests.filter(request => request.method === 'POST').length);
      await page.evaluate(() => { window.__chat.threadDraft.value = 'alone'; window.__chat.sendThread(); }); await settle(page);
      assert.equal(await posts(), 0, 'no thread reply without a thread open');
      await chip(page, 'rm_a_m120');
      await page.waitForFunction(() => document.querySelectorAll('#thread-messages > article.thread-entry').length > 1); await settle(page);
      await page.evaluate(() => { window.__chat.threadDraft.value = '   '; window.__chat.sendThread(); }); await settle(page);
      assert.equal(await posts(), 0, 'no thread reply without text');
      await hold(page, 'POST', '/messages$');
      await page.evaluate(() => { window.__shown = 0; const sent = window.__chat.sentThreadReply; window.__chat.sentThreadReply = function (...args) { window.__shown++; return sent.apply(this, args); }; window.__chat.threadDraft.value = 'late'; window.__late = window.__chat.sendThread(); });
      const held = await waitRequest(page, 'POST', '/messages$');
      await page.evaluate(() => { window.__holds.length = 0; });
      await openRoom(page, 'rm_b'); await opened(page); await settle(page);
      await serve(page, held); await page.evaluate(() => window.__late); await settle(page);
      assert.equal(await page.evaluate(() => window.__shown), 0, 'a thread reply answered after the room changed shows nothing');
      await page.close();
    }
    // a thread reply released after the room was left and shown again, or after destroy, shows nothing and keeps the new draft
    for (const how of ['A, B, A', 'destroy']) {
      const page = await mount();
      await addReplies(page, 3);
      await openRoom(page, 'rm_a'); await opened(page); await settle(page);
      await chip(page, 'rm_a_m120');
      await page.waitForFunction(() => document.querySelectorAll('#thread-messages > article.thread-entry').length > 1); await settle(page);
      await hold(page, 'POST', '/messages$');
      await page.evaluate(() => { window.__shown = 0; window.__failed = 0; const sent = window.__chat.sentThreadReply; window.__chat.sentThreadReply = function (...args) { window.__shown++; return sent.apply(this, args); }; window.__chat.threadDraft.value = 'late'; window.__late = window.__chat.sendThread(); });
      const held = await waitRequest(page, 'POST', '/messages$');
      await page.evaluate(() => { window.__holds.length = 0; });
      if (how === 'destroy') await page.evaluate(() => window.__chat.destroy());
      else {
        await openRoom(page, 'rm_b'); await opened(page); await settle(page);
        await openRoom(page, 'rm_a'); await opened(page); await settle(page);
        await chip(page, 'rm_a_m120');
        await page.waitForFunction(() => document.querySelectorAll('#thread-messages > article.thread-entry').length > 1); await settle(page);
        await page.evaluate(() => { window.__chat.threadDraft.value = 'typed since'; });
      }
      const draft = await page.evaluate(() => window.__chat.threadDraft.value);
      await serve(page, held); await page.evaluate(() => window.__late); await settle(page);
      assert.deepEqual([await page.evaluate(() => window.__shown), await page.evaluate(() => window.__chat.threadDraft.value)], [0, draft], `${how}: a released thread reply shows nothing and keeps the draft`);
      await page.close();
    }
    // reopening the latest view for a sent message, then leaving the room, opens no thread
    {
      const page = await mount();
      await addReplies(page, 3);
      await openRoom(page, 'rm_a'); await opened(page); await settle(page);
      await chip(page, 'rm_a_m120');
      await page.waitForFunction(() => document.querySelectorAll('#thread-messages > article.thread-entry').length > 1); await settle(page);
      await hold(page, 'GET', 'rooms/rm_a/messages\\?limit=100');
      await page.evaluate(() => { window.__re = window.__chat.store.reopenLatest(); });
      await waitRequest(page, 'GET', 'rooms/rm_a/messages\\?limit=100');
      const held = await find(page, 'GET', 'rooms/rm_a/messages\\?limit=100');
      await page.evaluate(() => { window.__holds.length = 0; window.__chat.reset(); });
      const sent = await page.evaluate(() => window.__requests.length);
      await serve(page, held); await page.evaluate(() => window.__re); await settle(page);
      assert.deepEqual([(await panel(page)).hidden, await page.evaluate(() => window.__requests.length) - sent], [true, 0], 'a reopen outlived by a reset opens no thread');
      await page.close();
    }
    // each message leaf is its builder's root plus its fill
    {
      const page = await mount();
      const same = await rootedEvaluate(page, async () => {
        const plan = await import('/js/visual-plan.js'); // the sender presence is rendered by its row now (no builder + fill pair to compare)
        const make = ({ tag, class: className, ...attributes }, fill) => { const root = document.createElement(tag); root.className = className; for (const [name, value] of Object.entries(attributes)) root.setAttribute(name, value); fill(root); return root.outerHTML; };
        const message = { id: 'm1', no: 7, visual_plan: [{ type: 'markdown', title: 'Plan', data: { markdown: 'Plan **text**' } }], appendix_pages: [{ title: 'Page', body: 'Body' }], proposed_answers: ['Proceed', 'Hold'], open_questions: [{ question: 'Scope?', options: ['Small', 'Large'] }] };
        return [
          [plan.renderVisualPlan(message).outerHTML, make(plan.VISUAL_PLAN_ROOT, root => plan.fillVisualPlan(root, message))],
        ].map(([built, filled]) => built === filled);
      });
      assert.deepEqual(same, [true], 'each leaf equals its root plus fill');
      await page.close();
    }
    // Chart plans draw all three kinds and leave malformed data visible.
    {
      const page = await mount();
      await rootedEvaluate(page, async () => {
        const { renderVisualPlan } = await import('/js/visual-plan.js');
        const blocks = [
          { type: 'chart', data: { kind: 'bar', labels: ['Jan', 'Feb'], series: [{ name: 'A', values: [2, -3] }] } },
          { type: 'chart', data: { kind: 'line', labels: ['Jan', 'Feb'], series: [{ name: 'A', values: [0, 4] }, { name: 'A', values: [1, 2] }] } },
          { type: 'chart', data: { kind: 'stacked_bar', labels: ['Jan'], series: [{ name: 'A', values: [2] }, { name: 'B', values: [-1] }] } },
          { type: 'chart', data: { kind: 'bar', labels: ['Jan', 'Feb'], series: [{ name: 'Zeros', values: [0, 0] }] } },
          { type: 'chart', data: { kind: 'bar', labels: ['Jan'], series: [{ name: 'A', values: [1, 2] }] } },
          { type: 'chart', data: { kind: 'line', labels: Array(201).fill('x'), series: [{ name: 'A', values: Array(201).fill(1) }] } },
        ];
        document.body.append(renderVisualPlan({ visual_plan: blocks }));
      });
      await page.waitForSelector('.visual-plan-chart svg');
      const charts = await page.evaluate(() => ({
        kinds: [...document.querySelectorAll('.visual-plan-chart')].map(node => node.dataset.kind),
        titles: document.querySelectorAll('.visual-plan-chart svg > title').length,
        raw: document.querySelectorAll('.visual-plan-raw-fallback').length,
        marks: document.querySelectorAll('.visual-plan-chart [tabindex="0"]').length,
      }));
      assert.deepEqual(charts.kinds, ['bar', 'line', 'stacked_bar', 'bar']);
      assert.equal(charts.titles, 4);
      assert.equal(charts.raw, 2);
      assert.equal(charts.marks, 10);
      assert.deepEqual(await page.$$eval('.visual-plan-chart[data-kind="line"] .visual-plan-chart-legend span', nodes => nodes.map(node => node.textContent)), ['A (1)', 'A (2)']);
      const positions = await page.evaluate(() => {
        const svg = document.querySelector('.visual-plan-chart[data-kind="stacked_bar"] svg');
        const zero = Number(svg.querySelectorAll('.visual-plan-chart-axis')[1].getAttribute('y1'));
        const bars = [...svg.querySelectorAll('rect')].map(bar => ({ y: Number(bar.getAttribute('y')), h: Number(bar.getAttribute('height')) }));
        return { zero, bars };
      });
      assert.equal(positions.bars.length, 2);
      assert.ok(positions.bars[0].y + positions.bars[0].h <= positions.zero + 1, 'positive stack ends at zero');
      assert.ok(positions.bars[1].y >= positions.zero - 1, 'negative stack starts at zero');
      const zeroBars = await page.evaluate(() => [...document.querySelectorAll('.visual-plan-chart[data-kind="bar"]')][1].querySelectorAll('rect').length);
      assert.equal(zeroBars, 2, 'an all-zero series still draws visible marks');
      const palette = await page.evaluate(() => {
        const mark = document.querySelector('.visual-plan-chart-mark');
        return ['light', 'dark', 'high-contrast-dark', 'high-contrast-light'].map(theme => {
          document.documentElement.dataset.theme = theme;
          return getComputedStyle(mark).fill;
        });
      });
      assert.equal(new Set(palette).size, 4, 'chart colours follow all four theme palettes');
      assert.equal(await page.evaluate(() => { const mark = document.querySelector('.visual-plan-chart [tabindex="0"]'); mark.focus(); return document.activeElement === mark; }), true, 'a chart mark accepts keyboard focus');
      assert.match(await page.$eval('.visual-plan-chart-tooltip', node => node.textContent), /2/);
      await page.close();
    }
    // Chart geometry stays at chat text size in wide and phone message columns.
    {
      const page = await mount();
      await rootedEvaluate(page, async () => {
        const { renderVisualPlan } = await import('/js/visual-plan.js');
        const labels = ['claude sonnet latest release', 'another long model name'];
        document.body.append(renderVisualPlan({ visual_plan: ['bar', 'line', 'stacked_bar'].map(kind =>
          ({ type: 'chart', data: { kind, labels, unit: '%', series: [{ name: 'A', values: [25, 75] }] } })) }));
      });
      await page.waitForSelector('.visual-plan-chart[data-kind="stacked_bar"] svg');
      for (const width of [1200, 2400, 390]) {
        await page.setViewport({ width, height: 900 });
        await new Promise(resolve => setTimeout(resolve, 80));
        const measurements = await page.$$eval('.visual-plan-chart', figures => figures.map(figure => {
          const svg = figure.querySelector('svg'), tick = svg.querySelector('.visual-plan-chart-y-tick');
          const xTick = svg.querySelector('.visual-plan-chart-x-tick');
          const font = parseFloat(getComputedStyle(tick).fontSize) * tick.getScreenCTM().a;
          const bodyFont = parseFloat(getComputedStyle(figure.closest('.visual-plan-block-body')).fontSize);
          return { kind: figure.dataset.kind, font, bodyFont, height: figure.getBoundingClientRect().height,
            svgWidth: svg.getBoundingClientRect().width, available: figure.closest('.visual-plan-block-body').clientWidth,
            bottomGap: svg.getBoundingClientRect().bottom - xTick.getBoundingClientRect().bottom,
            unit: tick.textContent, label: xTick.getAttribute('aria-label'), title: xTick.querySelector('title')?.textContent };
        }));
        console.log(`chart geometry ${width}: ${JSON.stringify(measurements[0])}`);
        for (const chart of measurements) {
          assert.ok(Math.abs(chart.font - chart.bodyFont) <= 1, `${chart.kind} font at ${width}: ${JSON.stringify(chart)}`);
          assert.ok(chart.height <= 320, `${chart.kind} height at ${width}: ${JSON.stringify(chart)}`);
          assert.ok(chart.svgWidth <= Math.min(640, chart.available), `${chart.kind} width at ${width}: ${JSON.stringify(chart)}`);
          assert.ok(chart.bottomGap < 40, `${chart.kind} axis gap at ${width}: ${JSON.stringify(chart)}`);
          assert.match(chart.unit, /%/, `${chart.kind} unit at ${width}`);
          assert.equal(chart.label, 'claude sonnet latest release');
          assert.equal(chart.title, chart.label);
        }
      }
      await page.close();
    }
    // a pick of several files stops once the room has changed
    {
      const page = await mount();
      await openRoom(page, 'rm_a'); await opened(page); await settle(page);
      await hold(page, 'POST', '/attachments$');
      await page.evaluate(() => { window.__adding = window.__chat.addFiles([new File(['one'], 'one.txt'), new File(['two'], 'two.txt')]); });
      const first = await waitRequest(page, 'POST', '/attachments$');
      await page.evaluate(() => { window.__holds.length = 0; });
      await openRoom(page, 'rm_b'); await opened(page); await settle(page);
      await serve(page, first); await page.evaluate(() => window.__adding); await settle(page);
      assert.equal(await page.evaluate(() => window.__requests.filter(request => request.method === 'POST' && /attachments$/.test(request.path)).length), 1, 'the second file of a pick is not sent from another room');
      await page.close();
    }
    // removing a pending file: the answer of a room that was left changes and says nothing
    for (const how of ['removed', 'failed', 'failed here']) {
      const page = await mount();
      await openRoom(page, 'rm_a'); await opened(page); await settle(page);
      await hold(page, 'POST', '/attachments$');
      await addFile(page, 'x.txt');
      await serve(page, await waitRequest(page, 'POST', '/attachments$')); await page.evaluate(() => window.__adding); await settle(page);
      await page.evaluate(() => { window.__holds.length = 0; });
      await hold(page, 'DELETE', '/attachments/att_1$');
      await page.$eval('#pending-attachments .attachment-pending-item button', node => node.click());
      const held = await waitRequest(page, 'DELETE', '/attachments/att_1$');
      await page.evaluate(() => { window.__holds.length = 0; window.__redrawn = 0; window.__said = 0; const chat = window.__chat, pending = chat.renderPending, say = chat.say; chat.renderPending = function (...args) { window.__redrawn++; return pending.apply(this, args); }; chat.say = function (...args) { window.__said++; return say.apply(this, args); }; });
      if (how !== 'failed here') { await openRoom(page, 'rm_b'); await opened(page); await settle(page); await page.evaluate(() => { window.__redrawn = 0; window.__said = 0; }); }
      if (how === 'removed') await serve(page, held); else await answer(page, held, 500, { error: 'cannot remove' });
      await settle(page);
      const result = await page.evaluate(() => [window.__redrawn, window.__said, document.querySelector('#chat-error').textContent]);
      assert.deepEqual(result, how === 'failed here' ? [0, 1, 'Request failed (500)'] : [0, 0, ''], `a removal ${how === 'failed here' ? 'that failed here says why' : `that ${how} after the room changed changes and says nothing`}`);
      await page.close();
    }
    // the live end keeps its cap, but not while an older page is in flight
    {
      const page = await mount();
      await page.evaluate(() => { window.__liveCap = 20; });
      await openRoom(page, 'rm_a'); await opened(page); await settle(page);
      const rows = () => page.evaluate(() => window.__chat.store.rows.length);
      assert.equal(await rows(), 100, 'a page of rows');
      await page.evaluate(() => { const store = window.__chat.store; store.loadingOlder = true; store.trimLive(); });
      assert.equal(await rows(), 100, 'nothing is dropped while an older page is out');
      await page.evaluate(() => { const store = window.__chat.store; store.loadingOlder = false; store.trimLive(); });
      assert.equal(await rows(), 20, 'and the live cap applies once it is back');
      await page.close();
    }
    // with no room the list calls resolve and send nothing
    {
      const page = await mount();
      const outcome = await page.evaluate(async () => { document.querySelector('#composer textarea[name=body]').value = 'x'; window.__chat.threadDraft.value = 'x'; const store = window.__chat.store, sent = window.__requests.length, results = []; for (const call of [() => store.refresh(), () => store.loadOlder(), () => store.loadNewer(), () => store.jump('rm_a_m1'), () => store.jump(7), () => store.toggleReaction('rm_a_m1', '👍'), () => store.loadOlderThread(), () => store.sendThread(), () => store.send(), () => store.addFiles([new File(['x'], 'a.txt')]), () => store.removeAttachment({ id: 'att_1' })]) { try { await call(); results.push('ok'); } catch (error) { results.push(error.message); } } return [results, window.__requests.length - sent]; });
      assert.deepEqual(outcome, [['ok', 'ok', 'ok', 'ok', 'ok', 'ok', 'ok', 'ok', 'ok', 'ok', 'ok'], 0], 'no room: the calls resolve and send nothing');
      await page.close();
    }
    // a jump that a newer jump replaced, or that a room change outlived, changes nothing when its answer comes
    for (const how of ['newer jump', 'room change', 'leaving the window']) {
      const page = await mount();
      await openRoom(page, 'rm_a'); await opened(page); await settle(page);
      if (how === 'leaving the window') { await page.evaluate(() => window.__chat.jumpToMessage('rm_a_m10')); await settle(page); await hold(page, 'GET', 'rooms/rm_a/messages\\?after='); await page.evaluate(() => { window.__late = window.__chat.leaveWindow(); }); }
      else { await hold(page, 'GET', 'rooms/rm_a/messages\\?around='); await page.evaluate(() => { window.__late = window.__chat.jumpToMessage('rm_a_m10'); }); }
      const held = await waitRequest(page, 'GET', how === 'leaving the window' ? 'rooms/rm_a/messages\\?after=' : 'rooms/rm_a/messages\\?around=');
      if (how === 'newer jump') { await page.evaluate(() => { window.__chat.store.jumpGeneration++; }); }
      else { await openRoom(page, 'rm_b'); await opened(page); await settle(page); }
      const before = await view(page); await calls(page);
      await serve(page, held); await page.evaluate(() => window.__late); await settle(page);
      assert.deepEqual([await view(page), await calls(page)], [before, []], `${how}: a late answer changes nothing and marks nothing read`);
      await page.close();
    }
  }

  // The thread panel's root is destroyed with the chat: it is unmounted once and later updates draw nothing.
  if (ROWS) {
    const page = await mount();
    await addReplies(page, 3);
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await chip(page, 'rm_a_m120');
    await page.waitForFunction(() => document.querySelectorAll('#thread-messages > article.thread-entry').length === 4); await settle(page);
    const result = await page.evaluate(() => {
      const chat = window.__chat, root = chat.threadView, destroy = root.destroy; let destroyed = 0;
      root.destroy = (...args) => { destroyed++; return destroy.apply(root, args); };
      const entries = chat.threadEntries.slice();
      chat.destroy();
      chat.threadEntries = entries; chat.threadUpdate();
      return { destroyed, drawn: document.querySelectorAll('#thread-messages > *').length };
    });
    assert.deepEqual(result, { destroyed: 1, drawn: 0 }, 'a destroyed chat unmounts the thread panel once and draws nothing after');
    await page.close();
  }
  // The message list's root goes the same way.
  if (ROWS) {
    const page = await mount();
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    const result = await page.evaluate(() => {
      const chat = window.__chat, root = chat.listView, destroy = root.destroy; let destroyed = 0;
      root.destroy = (...args) => { destroyed++; return destroy.apply(root, args); };
      const rows = chat.rows.slice();
      chat.destroy();
      chat.rows = rows; chat.listUpdate(); chat.setAgents([]);
      return { destroyed, drawn: document.querySelectorAll('#messages > *').length };
    });
    assert.deepEqual(result, { destroyed: 1, drawn: 0 }, 'a destroyed chat unmounts the message list once and draws nothing after');
    await page.close();
  }
  // So does the frame.
  if (ROWS) {
    const page = await mount();
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    const result = await page.evaluate(() => {
      const chat = window.__chat, root = chat.frame, destroy = root.destroy; let destroyed = 0;
      root.destroy = (...args) => { destroyed++; return destroy.apply(root, args); };
      chat.destroy();
      chat.pendingAttachments = [{ id: 'att_1', mime: 'image/png', url: '/x.png', name: 'x.png' }]; chat.renderPending();
      return { destroyed, drawn: document.querySelectorAll('#pending-attachments > *').length };
    });
    assert.deepEqual(result, { destroyed: 1, drawn: 0 }, 'a destroyed chat unmounts the pending attachments once and draws nothing after');
    await page.close();
  }

  // A destroyed chat (the replacement's adapter has destroy(); the hand-written chat does not): what was still out when it was destroyed changes nothing
  // and starts no request, and none of its entries sends one afterwards.
  if (REPLACED || STORE) {
    const destroyed = [
      ['open', {}, page => openRoom(page, 'rm_a'), 'GET', 'rooms/rm_a/messages\\?limit=100'],
      ['refresh', { opened: true }, page => page.evaluate(() => { window.__data.rooms.rm_a.messages.push({ id: 'rm_a_m131', seq: 131, no: 131, room_id: 'rm_a', author_kind: 'user', author_id: 'usr_ann', author_name: 'ann', body: 'late', created_at: '2026-01-10T12:00:00Z', reply_to: '', thread_root: '' }); window.__late = window.__chat.refreshMessages(); }), 'GET', 'rooms/rm_a/messages\\?after='],
      ['older', { opened: true }, page => page.evaluate(() => { { const reader = document.querySelector('#messages'); reader.dispatchEvent(new WheelEvent('wheel', { bubbles: true })); reader.scrollTop = 0; } }), 'GET', 'rooms/rm_a/messages\\?before='],
      ['jump', { opened: true }, page => page.evaluate(() => { window.__late = window.__chat.jumpToMessage('rm_a_m10'); }), 'GET', 'rooms/rm_a/messages\\?around='],
      ['number lookup', { opened: true, other: true }, page => page.evaluate(() => { window.__late = window.__chat.jumpToMessage(1003); }), 'GET', 'message-numbers/'],
      ['forward page', { opened: true, windowed: true }, page => page.evaluate(() => { const list = document.querySelector('#messages'); list.scrollTop = list.scrollHeight; }), 'GET', 'rooms/rm_a/messages\\?after=100'],
      ['send', { opened: true }, async page => { await typeDraft(page, 'out the door'); await submit(page); }, 'POST', '/messages$'],
      ['thread read', { opened: true, replies: true }, page => chip(page, 'rm_a_m120'), 'GET', 'thread_root='],
      ['older thread read', { opened: true, replies: 130, threadOpen: true }, page => page.evaluate(() => { document.querySelector('#thread-messages').scrollTop = 0; }), 'GET', 'thread_root=.*before='],
      ['thread send', { opened: true, replies: true, threadOpen: true }, page => page.evaluate(() => { window.__chat.threadDraft.value = 'late reply'; window.__late = window.__chat.sendThread(); }), 'POST', '/messages$'],
      ['reactions read', { reactions: true }, page => openRoom(page, 'rm_a'), 'GET', '/api/messages/rm_a_m129/reactions'],
      ['reaction change', { opened: true, reactions: true }, page => page.$eval('[data-message-id=rm_a_m130] .reaction-pill[data-emoji="🎉"]', node => node.click()), 'PUT', '/reactions/'],
    ];
    for (const [name, setup, start, method, re] of destroyed) {
      const page = await mount({ rooms: { rm_a: 130, rm_b: 5 } });
      if (setup.other) await page.evaluate(() => { for (const message of window.__data.rooms.rm_b.messages) message.no += 1000; });
      if (setup.reactions) await page.evaluate(() => { window.__data.rooms.rm_a.messages[129].reactions = [{ emoji: '🎉', member_kind: 'agent', member_id: 'agt_zed', member_name: 'zed' }]; window.__data.reactions.rm_a_m129 = [{ emoji: '👀', member_kind: 'user', member_id: 'usr_ann', member_name: 'ann' }]; });
      if (setup.replies) await addReplies(page, setup.replies === true ? 3 : setup.replies);
      if (setup.opened) { await openRoom(page, 'rm_a'); await opened(page); await settle(page); await calls(page); }
      if (setup.windowed) { await page.evaluate(() => window.__chat.jumpToMessage('rm_a_m10')); await settle(page); }
      if (setup.threadOpen) { await chip(page, 'rm_a_m120'); await page.waitForFunction(count => document.querySelectorAll('#thread-messages > article.thread-entry').length > 1, {}, 1); await settle(page); }
      await hold(page, method, re);
      await start(page);
      const held = await waitRequest(page, method, re);
      await page.evaluate(() => window.__chat.destroy());
      await settle(page);
      const state = () => page.evaluate(() => ({ rows: document.querySelectorAll('#messages article').length, thread: document.querySelectorAll('#thread-messages article').length, error: document.querySelector('#chat-error').textContent, calls: window.__calls.splice(0), pills: document.querySelectorAll('.reaction-pill').length }));
      const before = await state(), sent = await page.evaluate(() => window.__requests.length), draft = await draftText(page);
      const failBefore = errors.length;
      await serve(page, held); await page.evaluate(() => (window.__late || window.__sending || Promise.resolve()).catch?.(() => {})); await settle(page); await settle(page);
      assert.deepEqual([await state(), await page.evaluate(() => window.__requests.length) - sent, await draftText(page), errors.slice(failBefore)], [{ ...before, calls: [] }, 0, draft, []], `destroy: ${name} answered after destroy changes nothing and starts nothing`);
      await page.close();
    }
    // no entry sends a request once the chat is destroyed
    {
      const page = await mount();
      await openRoom(page, 'rm_a'); await opened(page); await settle(page);
      await page.evaluate(() => window.__chat.destroy());
      const sent = await page.evaluate(() => window.__requests.length);
      await page.evaluate(async () => {
        const chat = window.__chat, room = { id: 'rm_a', project_id: 'prj_a', title: 'rm_a', kind: 'task', lifecycle: 'open', member_count: 2 };
        const calls = [() => chat.open(room), () => chat.refreshMessages(), () => chat.loadOlder(), () => chat.loadNewer(), () => chat.jumpToMessage('rm_a_m10'), () => chat.jumpToMessage(7), () => chat.send(), () => chat.sendThread(), () => chat.openThread({ id: 'rm_a_m120', seq: 120 }), () => chat.loadOlderThread(), () => chat.refreshReactions('rm_a_m129'), () => chat.toggleReaction('rm_a_m129', '🎉'), () => chat.saveRoomTitle(), () => chat.loadRoomMemory(), () => chat.changeRoomMemory(), () => chat.loadWorktree(), () => chat.leaveChat(), () => chat.exportRoom('json'), () => chat.addFiles([new File(['x'], 'a.txt')])];
        for (const call of calls) { try { await call(); } catch {} }
      });
      await new Promise(resolve => setTimeout(resolve, 400));
      assert.equal(await page.evaluate(() => window.__requests.length) - sent, 0, 'no entry of a destroyed chat starts a request');
      await page.close();
    }
  }

  // The thread panel's chrome: both composers' toolbar buttons share one top (dark and both high-contrast themes), the close button is the panel header's right end, with
  // the members column collapsed the button that brings it back is the right-most control after the close button (and stays in the room header without a thread), the
  // thread's resize handle has no grip dots (the others keep theirs), and a pressed format button shows in the high-contrast themes.
  {
    const page = await mount();
    await addReplies(page, 3);
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await page.$eval('[data-message-id=rm_a_m120] .thread-chip', node => node.click());
    await page.waitForFunction(() => document.querySelectorAll('#thread-messages > article.thread-entry').length === 4); await settle(page);
    for (const theme of ['dark', 'high-contrast-dark', 'high-contrast-light']) {
      await page.evaluate(theme => { document.documentElement.dataset.theme = theme; }, theme);
      await settle(page);
      const seen = await page.evaluate(() => {
        const tops = form => [...document.querySelectorAll(`${form} :is(.attachment-picker-btn, .composer-format)`)].map(el => Math.round(el.getBoundingClientRect().top * 10) / 10);
        const main = tops('#composer'), thread = tops('#thread-composer');
        const panel = document.querySelector('#thread-panel').getBoundingClientRect(), close = document.querySelector('#close-thread').getBoundingClientRect();
        return { main: [...new Set(main)], thread: [...new Set(thread)], counts: [main.length, thread.length], closeGap: Math.round(panel.right - close.right) };
      });
      assert.deepEqual([...new Set(seen.main.concat(seen.thread))].length, 1, `every toolbar button of both composers has the same top in ${theme}: ${JSON.stringify(seen)}`);
      assert.ok(seen.counts[0] > 3 && seen.counts[1] > 3, `both toolbars have their buttons: ${JSON.stringify(seen.counts)}`);
      assert.ok(seen.closeGap >= 0 && seen.closeGap <= 16, `the close button is at the thread header's right edge in ${theme}: ${seen.closeGap}px`);
      // A pressed format button reads as pressed in every theme (in the high-contrast ones it used to look like the others).
      const look = () => page.evaluate(() => { const style = getComputedStyle(document.querySelector('#thread-composer .composer-format')); return [style.backgroundColor, style.borderTopColor].join('|'); });
      const flip = async value => { await page.evaluate(value => document.querySelector('#thread-composer .composer-format').setAttribute('aria-pressed', value), value); await settleColour(page, ['#thread-composer .composer-format']); return look(); }; // (colours fade over a moment: await the button's own transitions, base.css button)
      const pressed = { off: await flip('false'), on: await flip('true') }; await flip('false');
      assert.notEqual(pressed.on, pressed.off, `a pressed format button looks different in ${theme}: ${JSON.stringify(pressed)}`);
    }
    // The members column collapsed, a thread open: the expand button is the right-most control of the row, right of the close button, inside the chat's right edge.
    await page.evaluate(() => document.querySelector('.chat').classList.add('agents-collapsed'));
    await settle(page);
    const withThread = await page.evaluate(() => { const expand = document.querySelector('#edge-agents-expand').getBoundingClientRect(), close = document.querySelector('#close-thread').getBoundingClientRect(), chat = document.querySelector('.chat').getBoundingClientRect(), title = document.querySelector('#thread-panel h2').getBoundingClientRect(); return { expand: getComputedStyle(document.querySelector('#edge-agents-expand')).display !== 'none' && expand.left >= close.right, insideChat: expand.right <= chat.right + 0.5, sameRow: Math.abs(expand.top + expand.height / 2 - (title.top + title.height / 2)) <= 3 }; });
    assert.deepEqual(withThread, { expand: true, insideChat: true, sameRow: true }, 'with the members collapsed and a thread open, the expand button follows the close button on the same row');
    await page.$eval('#close-thread', node => node.click()); await settle(page);
    const noThread = await page.evaluate(() => { const expand = document.querySelector('#edge-agents-expand'), style = getComputedStyle(expand), header = document.querySelector('.chat > header').getBoundingClientRect(); const rect = expand.getBoundingClientRect(); return { position: style.position, inHeader: rect.right <= header.right + 0.5 && rect.left >= header.left }; });
    assert.deepEqual(noThread, { position: 'static', inHeader: true }, 'without a thread the expand button stays at the end of the room header');
    await page.close();
  }
  // A reply's quote names its author the way a message header does, also an agent the page learns of after the row was drawn, and is v1's: a left bar, the accent
  // text, no fill, across the bubble's width.
  {
    const page = await mount();
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await page.evaluate(() => { document.documentElement.dataset.theme = 'high-contrast-dark'; window.__chat.store.add({ id: 'q_late', seq: 951, no: 951, room_id: 'rm_a', author_kind: 'user', author_id: 'usr_ann', author_name: 'ann', body: 'ola', created_at: new Date().toISOString(), reply_to: 'unloaded_parent', reply_preview: { no: 77, author_kind: 'agent', author_id: 'agt_3f9a2b', snippet: 'earlier text' } }); });
    await settle(page);
    const quote = () => page.evaluate(() => { const el = document.querySelector('[data-message-id=q_late] .quote'), style = getComputedStyle(el), bubble = el.closest('.chat-msg-bubble'), cell = getComputedStyle(bubble); return { text: el.textContent, fill: style.backgroundColor, bar: style.borderLeftWidth, full: Math.abs(el.getBoundingClientRect().width - (bubble.getBoundingClientRect().width - parseFloat(cell.paddingLeft) - parseFloat(cell.paddingRight) - parseFloat(cell.borderLeftWidth) - parseFloat(cell.borderRightWidth))) <= 1 }; });
    const before = await quote();
    assert.match(before.text, /^↪ #77 Agent 3f9a2b: earlier text$/, 'an agent the page does not know yet reads as its short id');
    assert.deepEqual([before.fill, before.bar, before.full], ['rgba(0, 0, 0, 0)', '2px', true], `the quote has no fill and runs across the bubble: ${JSON.stringify(before)}`);
    await page.evaluate(() => window.__chat.setAgents([{ id: 'agt_3f9a2b', slug: 'owen', name: 'owen', project_id: 'prj_a', room_id: 'rm_a', status: 'online' }]));
    await settle(page);
    const after = await quote();
    assert.match(after.text, /^↪ #77 owen\S*: earlier text$/, `once the agent is known the quote names it, as the message header does: ${after.text}`);
    await page.close();
  }
  // What a plain send in the panel answers when the newest replies are all the viewer's own: the search goes back, past the loaded window and past a server page, to the last
  // reply of someone else; with only the viewer's own replies it falls back to the first message.
  if (ROWS) {
    const send = async (page, fixture) => {
      await page.evaluate(fixture => {
        const messages = window.__data.rooms.rm_a.messages, start = messages.length;
        fixture.forEach((item, i) => messages.push({ id: `rm_a_${item.id}`, seq: start + 1 + i, no: start + 1 + i, room_id: 'rm_a', author_kind: 'user', author_id: item.mine ? 'usr_me' : 'usr_ann', author_name: item.mine ? 'me' : 'ann', body: item.id, created_at: new Date(Date.parse('2026-01-10T11:00:00Z') + i * 1000).toISOString(), reply_to: item.reply || 'rm_a_m120', thread_root: 'rm_a_m120', thread_count: fixture.length }));
        messages.find(message => message.id === 'rm_a_m120').thread_count = fixture.length;
      }, fixture);
      await openRoom(page, 'rm_a'); await opened(page); await settle(page);
      await chip(page, 'rm_a_m120');
      await page.waitForFunction(() => document.querySelectorAll('#thread-messages > article.thread-entry').length > 1); await settle(page);
      await page.evaluate(() => { window.__chat.threadDraft.value = 'answer'; return window.__chat.sendThread(); }); await settle(page);
      return page.evaluate(() => window.__posted.at(-1).reply_to);
    };
    const mine = id => ({ id, mine: true }), someone = id => ({ id, mine: false });
    // A reply of someone else, then 130 of the viewer's own: the panel holds the newest 100 (and the first message), so the answer is further back than the panel, in the page before it.
    let page = await mount();
    assert.equal(await send(page, [someone('older'), ...Array.from({ length: 130 }, (_, i) => mine(`own${i}`))]), 'rm_a_older', 'a send answers the last reply of someone else, beyond the loaded window');
    await page.close();
    // The same, but the other person's reply is further back than one server page of 50 beyond the window.
    page = await mount();
    assert.equal(await send(page, [someone('farback'), ...Array.from({ length: 190 }, (_, i) => mine(`own${i}`))]), 'rm_a_farback', 'and beyond more than one page');
    await page.close();
    // Only the viewer's own replies: the first message.
    page = await mount();
    assert.equal(await send(page, Array.from({ length: 120 }, (_, i) => mine(`own${i}`))), 'rm_a_m120', 'with only their own replies a send answers the first message');
    await page.close();
  }
  // The thread panel shows the conversation like `tree`: the rows depth first with the connectors in a gutter. A first message m120, a chain c1..c8 under it (eight levels: the
  // cap is six), a fork from c2 (f1, the viewer's own) and a second reply to the first message (f2).
  if (ROWS) {
    const page = await mount();
    await page.evaluate(() => {
      const messages = window.__data.rooms.rm_a.messages, start = messages.length;
      const chain = ['c1', 'c2', 'c3', 'c4', 'c5', 'c6', 'c7', 'c8'];
      const base = chain.map((name, i) => [name, i ? chain[i - 1] : 'm120', 'usr_ann']), spec = [...base.slice(0, 4), ['f1', 'c2', 'usr_me'], ...base.slice(4), ['f2', 'm120', 'usr_ann']];
      spec.forEach(([name, parent, author], i) => messages.push({ id: `rm_a_${name}`, seq: start + 1 + i, no: start + 1 + i, room_id: 'rm_a', author_kind: 'user', author_id: author, author_name: author === 'usr_me' ? 'me' : 'ann', body: `tree reply ${name}`, created_at: new Date(Date.parse('2026-01-10T11:00:00Z') + i * 1000).toISOString(), reply_to: parent === 'm120' ? 'rm_a_m120' : `rm_a_${parent}`, thread_root: 'rm_a_m120', thread_count: spec.length }));
      messages.find(message => message.id === 'rm_a_m120').thread_count = spec.length;
    });
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await chip(page, 'rm_a_m120');
    await page.waitForFunction(() => document.querySelectorAll('#thread-messages > article.thread-entry').length === 11); await settle(page);
    const ids = () => page.evaluate(() => [...document.querySelectorAll('#thread-messages > article.thread-entry')].map(row => row.dataset.messageId.replace('rm_a_', '')));
    // m120 / c1 / c2 / c3..c8 chain, then f1 (second reply to c2), then f2 (second reply to the first message): depth first.
    const TREE = ['m120', 'c1', 'c2', 'c3', 'c4', 'c5', 'c6', 'c7', 'c8', 'f1', 'f2'];
    assert.deepEqual(await ids(), TREE, 'depth first: a message, its first reply\'s subtree, then its next reply (f1 was written before c5 but comes after the chain it forks from)');
    const read = () => page.evaluate(() => {
      const list = document.querySelector('#thread-messages'), box = node => node.getBoundingClientRect();
      return {
        step: getComputedStyle(document.documentElement).getPropertyValue('--tree-step').trim(), overflow: list.scrollWidth > list.clientWidth,
        rows: Object.fromEntries([...list.querySelectorAll(':scope > article.thread-entry')].map(row => {
          const style = getComputedStyle(row), gutter = row.querySelector(':scope > .tree-gutter'), cells = [...(gutter?.querySelectorAll(':scope > span') || [])], label = row.querySelector(':scope > .tree-label');
          const cell = name => cells.find(item => item.classList.contains(`tree-${name}`));
          return [row.dataset.messageId.replace('rm_a_', ''), {
            levels: row.dataset.tree, pad: style.paddingLeft, cells: cells.map(item => item.className.replace('tree-', '')), seen: gutter ? getComputedStyle(gutter).display !== 'none' : false,
            at: gutter ? Math.round(box(gutter).left - box(row).left) : null, connector: (cell('tee') || cell('elbow')) ? Math.round(box(cell('tee') || cell('elbow')).left - box(row).left) : null,
            label: label && getComputedStyle(label).display !== 'none' && box(label).width > 2 ? label.textContent : '', words: label ? label.textContent : '',
            lines: [...cells].map(item => item.className.replace('tree-', '') + ':' + [getComputedStyle(item, '::before').borderLeftStyle, getComputedStyle(item, '::after').borderTopStyle].join('/')),
            bubbleLeft: Math.round(box(row.querySelector(':scope > .chat-msg-bubble')).left - box(list).left), own: row.classList.contains('self'),
          }];
        })),
      };
    });
    let tree = await read();
    // A level is 18px wide, and a row is that many levels in from the left, six at most.
    assert.equal(tree.step, '18px');
    assert.deepEqual(Object.values(tree.rows).map(row => row.levels), ['0', '1', '2', '3', '4', '5', '6', '6', '6', '3', '1'], 'a row is as many levels in as it is deep, six at most');
    // `tree` for this conversation (the cells of each row, ancestors first):
    //   m120
    //   \u251c\u2500\u2500 c1             c1: tee           (f2 follows)
    //   \u2502   \u2514\u2500\u2500 c2         c2: pipe elbow
    //   \u2502       \u251c\u2500\u2500 c3     c3: pipe blank tee (f1 follows)
    //   \u2502       \u2502   \u2514\u2500\u2500 c4 ...
    //   \u2502       \u2514\u2500\u2500 f1
    //   \u2514\u2500\u2500 f2
    assert.deepEqual(Object.fromEntries(Object.entries(tree.rows).map(([name, row]) => [name, row.cells.join(' ')])), { m120: '', c1: 'tee', c2: 'pipe elbow', c3: 'pipe blank tee', c4: 'pipe blank pipe elbow', c5: 'pipe blank pipe blank elbow', c6: 'pipe blank pipe blank blank elbow', c7: 'pipe blank pipe blank blank elbow', c8: 'pipe blank pipe blank blank elbow', f1: 'pipe blank elbow', f2: 'elbow' });
    assert.deepEqual([tree.rows.m120.cells.length, tree.rows.c1.seen], [0, true], 'the first message has nothing in its gutter; every other row has its lines');
    assert.equal(tree.rows.m120.pad, '0px');
    assert.deepEqual(['c1', 'c3', 'c5', 'c6'].map(name => tree.rows[name].pad), ['18px', '54px', '90px', '108px'], 'the row\'s own padding is its levels times the step');
    assert.deepEqual(['c6', 'c7', 'c8'].map(name => tree.rows[name].levels), ['6', '6', '6'], 'past six levels no further step');
    assert.deepEqual([tree.rows.c6.label, tree.rows.c7.label, tree.rows.c8.label, tree.rows.c5.label], ['', '\u21b3 to #137', '\u21b3 to #138', ''], 'a row too deep to show another step says which message it answers; the others have it for a screen reader only');
    assert.match(tree.rows.c5.words, /^\u21b3 to #\d+$/);
    assert.equal(tree.rows.c1.at, 0, 'the gutter starts at the row\'s left edge');
    assert.equal(tree.rows.f1.connector, tree.rows.c3.connector, 'a sibling\'s connector is in the same column, even for an own row');
    assert.ok(tree.rows.f1.own && Math.abs(tree.rows.f1.bubbleLeft - tree.rows.c3.bubbleLeft) <= 1, `an own row's bubble starts where the others' do (every message on the left): ${tree.rows.f1.bubbleLeft} vs ${tree.rows.c3.bubbleLeft}`);
    assert.deepEqual(tree.rows.c3.lines, ['pipe:solid/none', 'blank:none/none', 'tee:solid/solid'], 'a pipe is a vertical line, a tee a vertical line and an arm');
    assert.equal(tree.rows.f1.lines.at(-1), 'elbow:solid/solid');
    assert.equal(tree.overflow, false, 'the panel does not grow sideways');
    // A narrower window makes the step smaller.
    await page.setViewport({ width: 700, height: 800 });
    await page.waitForFunction(() => getComputedStyle(document.documentElement).getPropertyValue('--tree-step').trim() === '11px');
    tree = await read();
    assert.deepEqual([tree.rows.c1.pad, tree.rows.c6.pad, tree.overflow], ['11px', '66px', false], 'a narrow window: smaller steps, still inside the panel');
    await page.setViewport({ width: 1280, height: 800 });
    // The live paths of the panel, in a window short enough that the panel scrolls.
    await page.setViewport({ width: 1280, height: 430 });
    await settle(page);
    const view = () => page.evaluate(() => {
      const list = document.querySelector('#thread-messages'), box = list.getBoundingClientRect(), pill = document.querySelector('.thread-tree-new');
      const visible = id => { const row = list.querySelector(`:scope > [data-message-id="rm_a_${id}"]`); if (!row) return null; const at = row.getBoundingClientRect(); return at.top >= box.top - 1 && at.bottom <= box.bottom + 1; };
      return { scrolls: list.scrollHeight > list.clientHeight + 40, pill: !pill.hidden, label: pill.getAttribute('aria-label'), dir: pill.dataset.dir, count: pill.querySelector('.badge')?.textContent || '', visible: Object.fromEntries(['x1', 'x2', 'f2', 'c1'].map(id => [id, visible(id)])), flashed: [...list.querySelectorAll('.message-flash')].map(row => row.dataset.messageId.replace('rm_a_', '')), ids: [...list.querySelectorAll(':scope > article.thread-entry')].map(row => row.dataset.messageId.replace('rm_a_', '')) };
    });
    const live = (name, parent, author = 'usr_ann') => page.evaluate(async ({ name, parent, author }) => {
      const messages = window.__data.rooms.rm_a.messages, seq = Math.max(...messages.map(message => message.seq)) + 1;
      messages.push({ id: `rm_a_${name}`, seq, no: seq, room_id: 'rm_a', author_kind: 'user', author_id: author, author_name: author === 'usr_me' ? 'me' : 'ann', body: `live ${name}`, created_at: new Date(Date.parse('2026-01-10T12:00:00Z') + seq * 1000).toISOString(), reply_to: `rm_a_${parent}`, thread_root: 'rm_a_m120', thread_count: 20 });
      await window.__chat.refreshMessages();
    }, { name, parent, author });
    const toEnd = () => rootedEvaluate(page, async () => { const list = document.querySelector('#thread-messages'); list.dispatchEvent(new WheelEvent('wheel', { bubbles: true })); list.scrollTop = list.scrollHeight; await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))); });
    // A tail under f2 (three replies at the end), so a reply in the middle is well above what the reader at the bottom sees.
    await live('t1', 'f2'); await live('t2', 't1'); await live('t3', 't2'); await settle(page);
    await toEnd();
    assert.equal((await view()).scrolls, true, 'the panel scrolls in this window');
    // 1. A reply to c5 (under it, after c6's whole chain: in the middle of the tree, above f1 and f2) while the reader is at the bottom: it is marked, and the pill leads to it.
    await live('x1', 'c5'); await settle(page);
    let state = await view();
    assert.deepEqual(state.ids.slice(-6), ['x1', 'f1', 'f2', 't1', 't2', 't3'], 'the new reply is under its parent, not at the end');
    assert.deepEqual([state.pill, state.dir, state.count, state.visible.x1, state.label], [true, 'up', '1', false, '1 new reply in the conversation above'], `a reply in the middle of the tree is marked for a reader at the bottom: ${JSON.stringify(state)}`);
    await page.evaluate(() => document.querySelector('.thread-tree-new').click()); await settle(page);
    state = await view();
    assert.deepEqual([state.visible.x1, state.flashed, state.pill], [true, ['x1'], false], `the pill takes the reader to it, highlighted, and goes: ${JSON.stringify(state)}`);
    // A reply at the end (to t3) is where a live reply always was: no marker.
    await toEnd(); await live('x2', 't3'); await settle(page);
    state = await view();
    assert.deepEqual([state.ids.at(-1), state.pill], ['x2', false], 'a reply at the end needs no marker');
    // 2. The viewer's own send is shown where it lands: the panel goes to it and highlights it, not to the end. The reply answers the newest of someone else's (x3, a reply to c1: it lands in the middle, above f2).
    await live('x3', 'c1'); await settle(page);
    await page.evaluate(() => { const list = document.querySelector('#thread-messages'); list.dispatchEvent(new WheelEvent('wheel', { bubbles: true })); list.scrollTop = 0; });
    await page.evaluate(() => { window.__chat.threadDraft.value = 'my reply'; return window.__chat.sendThread(); }); await settle(page);
    state = await view();
    const mineAt = await page.evaluate(() => { const list = document.querySelector('#thread-messages'), box = list.getBoundingClientRect(), rows = [...list.querySelectorAll(':scope > article.thread-entry')]; const row = rows.find(item => item.querySelector('.chat-msg-body')?.textContent === 'my reply'); const at = row?.getBoundingClientRect(); return { found: !!row, visible: !!at && at.top >= box.top - 1 && at.bottom <= box.bottom + 1, flashed: !!row?.classList.contains('message-flash'), last: rows.at(-1) === row, before: row?.previousElementSibling?.querySelector('.chat-msg-body')?.textContent }; });
    assert.deepEqual([mineAt.found, mineAt.visible, mineAt.flashed], [true, true, true], `a send shows the sent row, highlighted: ${JSON.stringify(mineAt)}`);
    await page.close();
  }
  // The mention list names same-named agents by their project's name and lists an agent once, however many records carry its id.
  {
    const page = await mount({ rooms: { rm_a: 1 } });
    const result = await rootedEvaluate(page, async () => {
      const { MentionIndex } = await import('/js/mentions.js'), { setProjectNames } = await import('/js/sender-identity.js');
      setProjectNames(id => ({ prj_a: 'demo', prj_b: 'My Project', prj_c: 'other', prj_d: 'other' })[id] || '');
      const card = (id, slug) => ({ id, slug, project_id: 'prj_a', role_key: 'worker', tool: 'codex', model: 'm' });
      const index = new MentionIndex([card('agt_1', 'wren'), card('agt_1', 'wren'), card('agt_2', 'ada'), { ...card('agt_3', 'ada'), project_id: 'prj_b' }, { ...card('agt_4', 'kim'), project_id: 'prj_c' }, { ...card('agt_5', 'kim'), project_id: 'prj_a' }, { ...card('agt_6', 'lou'), project_id: 'prj_c' }, { ...card('agt_7', 'lou'), project_id: 'prj_d' }, { ...card('agt_8', 'moe'), project_id: 'prj_a' }, { ...card('agt_9', 'moe'), project_id: 'demo' }], 'prj_a', ['bert'], []);
      const out = { items: index.candidates('').filter(item => /@(wren|ada|kim|lou|moe)/.test(item.insertText)).map(item => item.insertText), byName: index.resolve('ada@demo'), byID: index.resolve('ada@prj_a'), unparseable: index.resolve('ada@prj_b'), perCard: index.resolve('kim@other'), sharedName: index.resolve('lou@other'), sharedID: index.resolve('lou@prj_d'), other: index.resolve('ada@nope') };
      setProjectNames(() => ''); return out;
    });
    assert.deepEqual(result.items, ['@ada@demo', '@ada@prj_b', '@kim@other', '@kim@demo', '@lou@prj_c', '@lou@prj_d', '@moe@prj_a', '@moe@demo', '@wren'], 'an agent is listed once per id and each one is suffixed with its own project name, or its id when the name is not a valid qualifier');
    assert.deepEqual([result.unparseable, result.perCard, result.sharedName, result.sharedID], ['mention', 'mention', null, 'mention'], 'the id of a project whose name is unusable, and a name of another card, are read back; a name two same-named agents share is not');
    assert.deepEqual([result.byName, result.byID, result.other], ['mention', 'mention', null], 'the qualifier is read as the project name or id');
    await page.close();
  }
  // A person's login equal to one agent's slug is a live mention of that agent (the server addresses the agent and the person); two agents
  // with one slug stay ambiguous.
  {
    const page = await mount({ rooms: { rm_a: 1 } });
    const result = await rootedEvaluate(page, async () => {
      const { MentionIndex } = await import('/js/mentions.js');
      const card = (id, slug) => ({ id, slug, project_id: 'prj_a', role_key: 'worker', tool: 'codex', model: 'm' });
      const index = new MentionIndex([card('agt_1', 'wren'), card('agt_2', 'ada'), { ...card('agt_3', 'ada'), project_id: 'prj_b' }], 'prj_a', ['wren', 'ada'], []);
      return { wren: index.resolve('wren'), ada: index.resolve('ada'), profile: index.opensProfile('wren') };
    });
    assert.deepEqual(result, { wren: 'mention', ada: null, profile: true }, 'one agent sharing its slug with a login is a mention; two agents are not');
    await page.close();
  }
  // A person's unambiguous login is a live mention: it is highlighted like an agent's slug.
  {
    const page = await mount({ rooms: { rm_a: 1 } });
    const result = await rootedEvaluate(page, async () => {
      const { MentionIndex } = await import('/js/mentions.js'), { highlightMentions } = await import('/js/mentions-highlight.js');
      const index = new MentionIndex([], 'prj_a', ['harper'], []);
      const row = document.createElement('div');
      row.textContent = '@harper please read the panel';
      highlightMentions(row, index);
      return { chips: [...row.querySelectorAll('.mention')].map(node => node.textContent), resolved: index.resolve('harper') };
    });
    assert.deepEqual(result, { chips: ['@harper'], resolved: 'mention' }, 'a person login alone in the room renders as a mention');
    await page.close();
  }
  // Two agents that share a name in one room (a reused name): the later one is shown and addressed as name-2, a bare
  // @name of both stays unhighlighted, and a stored agent-ID mention is shown as the text it carries.
  {
    const page = await mount({ rooms: { rm_a: 1 } });
    const result = await rootedEvaluate(page, async () => {
      const { MentionIndex } = await import('/js/mentions.js'), { highlightMentions } = await import('/js/mentions-highlight.js');
      const card = (id, slug) => ({ id, slug, project_id: 'prj_a', role_key: 'worker', tool: 'codex', model: 'm' });
      const index = new MentionIndex([card('agt_1', 'robin'), card('agt_2', 'robin'), card('agt_3', 'zed-2')], 'prj_a', [], []);
      const row = document.createElement('div');
      row.textContent = '@robin-2 take the panel, @robin stays put, @zed-2 ships, @agt_agt_9 stays text';
      highlightMentions(row, index);
      const chips = [...row.querySelectorAll('.mention')].map(node => node.textContent);
      const candidates = index.candidates('').filter(item => /@robin/.test(item.insertText)).map(item => item.insertText);
      return { chips, later: index.displaySlug(index.ordered[1]), first: index.displaySlug(index.ordered[0]), profile: index.opensProfile('robin-2'), candidates };
    });
    assert.deepEqual(result.chips, ['@robin-2', '@zed-2'], 'the ordinal mention and the real agent called zed-2 are highlighted; a bare name of two agents and a stored ID text are not');
    assert.equal(result.later, 'robin-2', 'the later duplicate is displayed as name-2');
    assert.equal(result.first, 'robin', 'the first duplicate keeps the plain name');
    assert.equal(result.profile, true, 'a name-2 mention opens the later duplicate\'s profile');
    assert.deepEqual(result.candidates, ['@robin@prj_a', '@robin-2'], 'the composer offers the qualifier for the first agent and the ordinal form for the later duplicate');
    await page.close();
  }
  // A message's context menu (pages/chat/message-menu.js): a right-click or Shift+F10 inside a row opens it on that message; Mark unread from here hands
  // the app the message's seq; the toolbar's actions follow (reply, the conversation, react, copy) and the debug inspector while it is on; the thread panel
  // offers neither reply nor the conversation, a system notice only the read mark, the copies and the inspector; Escape gives the focus back.
  {
    const page = await mount({ rooms: { rm_a: 5 } });
    await page.evaluate(() => {
      window.__seed('rm_s', 3, i => (i === 2 ? { author_kind: 'system', author_id: 'system', author_name: '' } : {}));
      window.__chat.markUnreadFrom = (room, seq) => window.__calls.push(['unread', room.id, seq]);
      window.__chat.setDebugInspector(message => window.__calls.push(['debug', message.id]));
    });
    await openRoom(page, 'rm_a'); await opened(page); await settle(page); await calls(page);
    const menu = () => page.evaluate(() => { const node = document.querySelector('.context-menu[role=menu]'); return node ? { label: node.getAttribute('aria-label'), items: [...node.querySelectorAll('[role=menuitem]')].map(item => item.textContent.trim()), focused: document.activeElement?.closest('.context-menu') ? document.activeElement.textContent.trim() : null } : null; });
    // The menu renders after the right click: wait for the item before clicking it, whatever the load.
    const pick = async label => { await page.waitForFunction(label => [...document.querySelectorAll('.context-menu [role=menuitem]')].some(item => item.textContent.trim().startsWith(label)), {}, label); return page.evaluate(label => [...document.querySelectorAll('.context-menu [role=menuitem]')].find(item => item.textContent.trim().startsWith(label)).click(), label); };
    await hover(page, '[data-message-id=rm_a_m3] .chat-msg-body');
    await page.click('[data-message-id=rm_a_m3] .chat-msg-body', { button: 'right' });
    let shown = await menu();
    assert.deepEqual(shown, { label: 'Actions for message #3', items: ['Mark unread from here', 'Add reaction…', 'Reply to #3', 'Reply in thread', 'Copy message text', 'Copy link to #3'], focused: 'Mark unread from here' }, 'the menu of a message, with no debug item while the inspector is off');
    await pick('Mark unread from here');
    assert.deepEqual(await calls(page), [['unread', 'rm_a', 3]], 'Mark unread from here names the room and the message');
    assert.equal(await menu(), null);
    // Shift+F10 with the focus in a row's toolbar: the menu of that row; Escape gives the focus back to the button; Reply sets the reply.
    await page.focus('[data-message-id=rm_a_m4] .message-actions-wake');
    await page.waitForFunction(() => document.activeElement?.closest('[data-message-id=rm_a_m4] .message-actions') && !document.activeElement.classList.contains('message-actions-wake'));
    const button = await page.evaluate(() => document.activeElement.getAttribute('aria-label'));
    await page.keyboard.down('Shift'); await page.keyboard.press('F10'); await page.keyboard.up('Shift');
    assert.equal((await menu()).label, 'Actions for message #4');
    await page.keyboard.press('Escape');
    assert.deepEqual([await menu(), await page.evaluate(() => document.activeElement.getAttribute('aria-label'))], [null, button], 'Escape closes it and the focus is back on the toolbar button');
    await page.keyboard.press('ContextMenu');
    await page.keyboard.press('ArrowDown'); await page.keyboard.press('ArrowDown');
    assert.equal((await menu()).focused, 'Reply to #4');
    await page.keyboard.press('Enter');
    assert.equal(await page.evaluate(() => window.__chat.reply?.id), 'rm_a_m4', 'Reply sets the reply to the message');
    // The debug inspector while it is on.
    await page.evaluate(() => { document.documentElement.dataset.debugInspector = 'on'; });
    await page.click('[data-message-id=rm_a_m2] .chat-msg-body', { button: 'right' });
    assert.equal((await menu()).items.at(-1), 'Open debug inspector');
    await pick('Open debug inspector');
    assert.deepEqual(await calls(page), [['debug', 'rm_a_m2']]);
    // The thread panel: no reply and no conversation item.
    await page.evaluate(() => window.__chat.openConversation(window.__chat.messages.get('rm_a_m2')));
    await page.waitForSelector('#thread-messages article.thread-entry[data-message-id=rm_a_m2]');
    await page.click('#thread-messages [data-message-id=rm_a_m2] .chat-msg-body', { button: 'right' });
    assert.deepEqual((await menu()).items, ['Mark unread from here', 'Add reaction…', 'Copy message text', 'Copy link to #2', 'Open debug inspector']);
    await page.keyboard.press('Escape');
    // A system notice: the read mark, the copies and the inspector.
    await page.evaluate(() => window.__chat.closeThread());
    await openRoom(page, 'rm_s'); await opened(page); await settle(page);
    await page.evaluate(() => { const row = document.querySelector('[data-message-id=rm_s_m2]'), box = row.getBoundingClientRect(); row.dispatchEvent(new MouseEvent('contextmenu', { bubbles: true, cancelable: true, clientX: box.left + 20, clientY: box.top + 5, button: 2 })); });
    assert.deepEqual((await menu()).items, ['Mark unread from here', 'Copy message text', 'Copy link to #2', 'Open debug inspector']);
    await page.keyboard.press('Escape');
    // The toolbar's last button (⋮ More actions) opens the same menu a right-click opens: one component, one list of items, anchored to the
    // button. Mark unread from here works from it; Escape gives the focus back to the button; the arrows move and Enter picks.
    await openRoom(page, 'rm_a'); await opened(page); await settle(page); await calls(page);
    await hover(page, '[data-message-id=rm_a_m3] .chat-msg-bubble');
    await page.click('[data-message-id=rm_a_m3] .message-action[aria-haspopup="menu"]');
    const fromBar = await menu();
    assert.equal(fromBar.label, 'Actions for message #3', 'the toolbar ⋮ opens the message menu');
    await page.click('[data-message-id=rm_a_m3] .chat-msg-body', { button: 'right' });
    assert.deepEqual((await menu()).items, fromBar.items, 'a right-click and the ⋮ open the same list');
    await page.keyboard.press('Escape');
    await hover(page, '[data-message-id=rm_a_m5] .chat-msg-bubble');
    await page.click('[data-message-id=rm_a_m5] .message-action[aria-haspopup="menu"]');
    await pick('Mark unread from here');
    assert.deepEqual(await calls(page), [['unread', 'rm_a', 5]], 'Mark unread from here works from the ⋮ menu');
    await hover(page, '[data-message-id=rm_a_m4] .chat-msg-bubble');
    await page.evaluate(() => document.querySelector('[data-message-id=rm_a_m4] .message-action[aria-haspopup="menu"]').focus());
    await page.keyboard.press('Enter');
    assert.equal((await menu()).label, 'Actions for message #4', 'the focused ⋮ opens the menu on Enter');
    await page.keyboard.press('ArrowDown'); await page.keyboard.press('ArrowDown');
    assert.equal((await menu()).focused, 'Reply to #4', 'the arrows move between the items');
    await page.keyboard.press('Enter');
    assert.equal(await page.evaluate(() => window.__chat.reply?.id), 'rm_a_m4', 'Enter picks the focused item');
    await hover(page, '[data-message-id=rm_a_m4] .chat-msg-bubble');
    await page.evaluate(() => document.querySelector('[data-message-id=rm_a_m4] .message-action[aria-haspopup="menu"]').focus());
    await page.keyboard.press('Enter');
    await page.keyboard.press('Escape');
    assert.deepEqual([await menu(), await page.evaluate(() => document.activeElement.getAttribute('aria-label'))], [null, 'More actions'], 'Escape closes the menu and the focus is back on the ⋮ button');
    await openRoom(page, 'rm_s'); await opened(page); await settle(page); await calls(page);
    // A link in a message keeps the browser's own menu.
    await page.evaluate(() => { const body = document.querySelector('[data-message-id=rm_s_m3] .chat-msg-body'); const link = document.createElement('a'); link.href = 'https://example.invalid/'; link.textContent = 'link'; body.append(link); });
    const native = await page.evaluate(() => { const event = new MouseEvent('contextmenu', { bubbles: true, cancelable: true, button: 2 }); document.querySelector('[data-message-id=rm_s_m3] .chat-msg-body a').dispatchEvent(event); return event.defaultPrevented; });
    assert.equal(native, false, 'a right-click on a link is left to the browser');
    assert.equal(await menu(), null);
    await page.close();
  }

  // The message menu changes an existing approval, updates both the row and its next menu, and never offers a revoked grant again.
  {
    const page = await mount({ rooms: { rm_a: 1 } });
    await page.evaluate(() => { window.__data.rooms.rm_a.messages[0].author_id = 'usr_me'; });
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    // The menu renders after the right click: wait for the item before clicking it (a click on a menu that is not there yet would do nothing and the wait that follows would time out).
    const item = async label => { await page.waitForFunction(label => [...document.querySelectorAll('.context-menu [role=menuitem]')].some(node => node.textContent.trim() === label), {}, label); return page.evaluate(label => [...document.querySelectorAll('.context-menu [role=menuitem]')].find(node => node.textContent.trim() === label)?.click(), label); };
    const open = () => page.click('[data-message-id=rm_a_m1] .chat-msg-body', { button: 'right' });
    await open(); await item('Make standing approval');
    await page.waitForFunction(() => document.querySelector('[data-message-id=rm_a_m1] .chat-msg-header')?.textContent.includes('Standing approval'));
    assert.equal(await count(page, 'POST', 'messages/rm_a_m1/standing-approval'), 1);
    await open(); await item('Revoke standing approval');
    await page.waitForFunction(() => document.querySelector('[data-message-id=rm_a_m1] .chat-msg-header')?.textContent.includes('Approval revoked'));
    assert.equal(await count(page, 'POST', 'messages/rm_a_m1/revoke-approval'), 1);
    await open(); await page.waitForFunction(() => document.querySelector('.context-menu [role=menuitem]')); // the menu is drawn before its items are read
    assert.equal(await page.evaluate(() => [...document.querySelectorAll('.context-menu [role=menuitem]')].some(node => /standing approval/i.test(node.textContent))), false);
    await page.close();
  }

  // The message itself offers its author the same grant as a labelled button on its header line, only while the marker message is neither
  // standing nor revoked; the badge takes the button's place once the grant is saved, and nobody else's marker message grows one.
  {
    const page = await mount({ rooms: { rm_a: 1 } });
    await page.evaluate(() => {
      const first = window.__data.rooms.rm_a.messages[0];
      first.author_id = 'usr_me'; first.approval_marker = true; first.body = 'approve-model tool=fake variant=test model=test';
      const twin = { ...first, id: 'rm_a_m2', seq: 2, no: 2, author_id: 'usr_ann', body: 'ann approves too' };
      const plain = { ...first, id: 'rm_a_m3', seq: 3, no: 3, approval_marker: false, body: 'plain words' };
      window.__data.rooms.rm_a.messages.push(twin, plain);
    });
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    assert.deepEqual(await page.evaluate(() => [...document.querySelectorAll('.standing-grant')].map(node => node.closest('[data-message-id]')?.dataset.messageId)), ['rm_a_m1'], 'the button shows for the author of a marker message alone');
    await page.click('[data-message-id=rm_a_m1] .standing-grant');
    await page.waitForFunction(() => document.querySelector('[data-message-id=rm_a_m1] .chat-msg-header')?.textContent.includes('Standing approval'));
    assert.equal(await count(page, 'POST', 'messages/rm_a_m1/standing-approval'), 1);
    assert.equal(await page.evaluate(() => document.querySelectorAll('.standing-grant').length), 0, 'the badge replaces the button once the grant is saved');
    await page.close();
  }

  // A phone (390 wide, touch): a tap on a message, the viewer's own or someone else's, opens its actions at the message's top-right corner,
  // over its top edge like the desktop's, without making the row taller; the desktop keeps its hover place.
  {
    let page = await mount({ rooms: { rm_a: 6 } });
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await page.evaluate(() => { window.__data.rooms.rm_a.messages.push({ id: 'rm_a_own', seq: 200, no: 200, room_id: 'rm_a', author_kind: 'user', author_id: 'usr_me', author_name: 'me', body: 'mine alone', created_at: '2026-01-10T12:09:00Z', reply_to: '', thread_root: '' }); return window.__chat.refreshMessages(); }); await settle(page);
    const geometry = id => page.evaluate(id => {
      const row = document.querySelector(`#messages [data-message-id=${id}]`), bubble = row.querySelector('.chat-msg-bubble').getBoundingClientRect(), bar = row.querySelector('.message-actions'), box = bar.getBoundingClientRect();
      const cs = getComputedStyle(bar);
      return { open: row.classList.contains('actions-open'), visible: Number(cs.opacity) > 0.9 && cs.display !== 'none' && cs.pointerEvents !== 'none', position: cs.position, height: Math.round(row.getBoundingClientRect().height), topRight: Math.abs(box.right - (bubble.right - 6)) < 2 && box.top < bubble.top && box.bottom > bubble.top };
    }, id);
    // Desktop first: hovering shows the bar at the top-right corner.
    await hover(page, '#messages [data-message-id=rm_a_own] .chat-msg-body'); await settle(page);
    assert.deepEqual(await geometry('rm_a_own'), { ...(await geometry('rm_a_own')), open: false, visible: true, position: 'absolute', topRight: true }, 'desktop: the bar floats at the top-right corner on hover');
    await page.close();
    // The phone: a viewport with touch is set when the page opens (changing it afterwards reloads the page).
    page = await mount({ rooms: { rm_a: 6 }, viewport: { width: 390, height: 844, hasTouch: true, isMobile: true, deviceScaleFactor: 2 } });
    await page.evaluate(() => { document.querySelector('#app-view').classList.add('chat-open'); }); // as the app does when a room is opened on a phone
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await page.evaluate(() => { window.__data.rooms.rm_a.messages.push({ id: 'rm_a_own', seq: 200, no: 200, room_id: 'rm_a', author_kind: 'user', author_id: 'usr_me', author_name: 'me', body: 'mine alone', created_at: '2026-01-10T12:09:00Z', reply_to: '', thread_root: '' }); return window.__chat.refreshMessages(); }); await settle(page);
    assert.equal(await page.evaluate(() => matchMedia('(hover: none) and (pointer: coarse)').matches), true, 'the emulated phone is a touch screen');
    await page.evaluate(() => { document.activeElement?.blur(); });
    for (const id of ['rm_a_own', 'rm_a_m2']) {
      const before = await geometry(id);
      assert.equal(before.visible, false, `${id}: the bar is not shown before a tap`);
      await page.evaluate(id => document.querySelector(`#messages [data-message-id=${id}]`).scrollIntoView({ block: 'center' }), id);
      const point = await page.evaluate(id => { const box = document.querySelector(`#messages [data-message-id=${id}] .chat-msg-body`).getBoundingClientRect(); return { x: box.left + 20, y: box.top + box.height / 2 }; }, id);
      // The bar opens with a transition: wait for it to be open and shown instead of a fixed pause, then measure.
      await page.touchscreen.tap(point.x, point.y);
      await page.waitForFunction(id => { const row = document.querySelector(`#messages [data-message-id=${id}]`), bar = row.querySelector('.message-actions'), cs = getComputedStyle(bar); return row.classList.contains('actions-open') && Number(cs.opacity) > 0.9 && cs.display !== 'none' && cs.pointerEvents !== 'none'; }, {}, id);
      const after = await geometry(id);
      assert.deepEqual(after, { ...after, open: true, visible: true, position: 'absolute', topRight: true, height: before.height }, `${id}: a tap opens the bar at the top-right corner, over the message, without changing its height`);
      await page.keyboard.press('Escape'); await settle(page);
    }
    // The ⋮ of the selected message opens the shared menu on a phone too, kept inside the screen.
    await page.evaluate(() => document.querySelector('#messages [data-message-id=rm_a_own] .message-action[aria-haspopup="menu"]').click());
    await page.waitForFunction(() => document.querySelector('.context-menu[role=menu]'));
    const menuBox = await page.evaluate(() => { const box = document.querySelector('.context-menu[role=menu]').getBoundingClientRect(); return { left: box.left, top: box.top, right: box.right, bottom: box.bottom, width: innerWidth, height: innerHeight, items: [...document.querySelectorAll('.context-menu [role=menuitem]')].length }; });
    assert.equal(menuBox.items > 0, true, 'the ⋮ opens the menu on a phone');
    assert.equal(menuBox.left >= 0 && menuBox.top >= 0 && menuBox.right <= menuBox.width && menuBox.bottom <= menuBox.height, true, `the ⋮ menu stays inside a phone viewport: ${JSON.stringify(menuBox)}`);
    await page.keyboard.press('Escape');
    await page.close();
  }

  // A10-3b: rooms are referenced by id. A stored `#room_<id>` renders as `#<title>` and is a link when the entities table
  // names the room for the reader; an unnamed entry (a room the reader may not see) renders as plain `#private-room`, an
  // id with no entry as plain `#unknown-room`, and two visible rooms that share a title get `-2` on the later one.
  {
    const page = await mount({ rooms: { rm_a: 1 } });
    const result = await rootedEvaluate(page, async () => {
      const { roomOrdinals, RoomRefIndex } = await import('/js/room-refs.js'), { renderRoomRefs } = await import('/js/room-refs-highlight.js');
      const entities = [
        { id: 'room_r1', name: 'General', kind: 'room' },
        { id: 'room_r2', name: '', kind: 'room' },
        { id: 'room_r3', name: 'Annexe', kind: 'room' },
      ];
      const { ordinals } = roomOrdinals([{ entities }, { entities: [{ id: 'room_r4', name: 'General', kind: 'room' }] }]);
      const row = document.createElement('div');
      row.textContent = 'moved to #room_r1 from #room_r2 and #room_r3, not #room_r9';
      renderRoomRefs(row, entities, ordinals);
      const shown = [...row.querySelectorAll('.room-ref')].map(node => [node.tagName, node.textContent, node.getAttribute('href')]);
      const later = document.createElement('div');
      later.textContent = 'also #room_r4';
      renderRoomRefs(later, [{ id: 'room_r4', name: 'General', kind: 'room' }], ordinals);
      const ordinal = [...later.querySelectorAll('.room-ref')].map(node => [node.tagName, node.textContent]);
      const index = new RoomRefIndex([{ id: 'room_g1', title: 'General' }, { id: 'room_g2', title: 'Vault' }]);
      return {
        shown, ordinal,
        typed: index.rewrite('see #General and #vault, but #nope and #1 and #room_g1 stay'),
        ambiguous: index.rewrite('two rooms: #twin').length === 'two rooms: #twin'.length,
        number: index.rewrite('#42 stays'),
        id: index.resolve('room_g1'),
      };
    });
    assert.deepEqual(result.shown, [
      ['A', '#General', '#room_r1'], ['SPAN', '#private-room', null], ['A', '#Annexe', '#room_r3'], ['SPAN', '#unknown-room', null],
    ], 'a named room is a link to the room, an unnamed one is #private-room, an unknown id is #unknown-room');
    assert.deepEqual(result.ordinal, [['A', '#General-2']], 'the later of two rooms that share a title in the view is #-2');
    assert.equal(result.typed, 'see #room_g1 and #room_g2, but #nope and #1 and #room_g1 stay', 'a typed title resolves on send; unknown, numbered and id tokens stay');
    assert.equal(result.ambiguous, true, 'an ambiguous title is left as it was typed');
    assert.equal(result.number, '#42 stays', 'a message number is never a room');
    assert.equal(result.id, null, 'a stored id token is resolved no further');
    await page.close();
  }
  // A drawn row renders its room references from the message's entities table, and the composer resolves a typed title
  // against the rooms the person can see before the message is sent.
  {
    const page = await mount({ rooms: { rm_a: 1 }, plain: true });
    await page.evaluate(() => {
      window.__seed('rm_r', 2, i => (i === 1
        ? { body: 'moved to #room_g1 from #room_h1 and #room_x9', entities: [{ id: 'room_g1', name: 'General', kind: 'room' }, { id: 'room_h1', name: '', kind: 'room' }] }
        : { body: 'also #room_g2', entities: [{ id: 'room_g2', name: 'General', kind: 'room' }] }));
    });
    await openRoom(page, 'rm_r'); await opened(page); await settle(page);
    const shown = await page.evaluate(() => [...document.querySelectorAll('#messages [data-message-id] .chat-msg-body .room-ref')].map(node => [node.tagName, node.textContent, node.getAttribute('href')]));
    assert.deepEqual(shown, [
      ['A', '#General', '#room_g1'], ['SPAN', '#private-room', null], ['SPAN', '#unknown-room', null], ['A', '#General-2', '#room_g2'],
    ], 'a drawn row links its named rooms and marks the unnamed one private; an id with no entity is unknown; the second General of the view is #-2');
    await page.evaluate(() => {
      window.__chat.visibleRooms = () => [{ id: 'room_g1', title: 'General' }, { id: 'room_g2', title: 'Vault' }];
      window.__chat.refreshRoomRefs();
      const draft = document.querySelector('#composer textarea[name=body]');
      draft.value = 'see #General and #vault about #nope';
      draft.dispatchEvent(new Event('input', { bubbles: true }));
    });
    await page.evaluate(() => window.__chat.send()); await settle(page);
    assert.equal(await page.evaluate(() => window.__posted[0]?.body), 'see #room_g1 and #room_g2 about #nope', 'the composer resolves typed titles to ids on send');
    // The picker offers the visible rooms while a `#` token is typed and inserts the picked room's id.
    await page.evaluate(() => {
      const draft = document.querySelector('#composer textarea[name=body]');
      draft.focus();
      draft.value = 'ask in #Gen';
      draft.setSelectionRange(draft.value.length, draft.value.length);
      draft.dispatchEvent(new Event('input', { bubbles: true }));
    });
    await settle(page);
    const picker = await page.evaluate(() => {
      const list = window.__chat.roomRefAutocomplete;
      const open = list.popup.hidden === false;
      const items = open ? [...list.popup.querySelectorAll('.quick-command')].map(node => ({
        key: node.querySelector('strong')?.textContent.trim(), hint: node.querySelector('span')?.textContent.trim(),
      })) : [];
      return { open, items };
    });
    assert.equal(picker.open, true, 'typing a `#` title opens the room picker');
    assert.deepEqual(picker.items, [{ key: '#General', hint: 'room_g1' }], 'the room row shows the title as the reference and the id as the hint');
    await page.evaluate(() => window.__chat.roomRefAutocomplete.pick(0)); await settle(page);
    assert.equal(await page.evaluate(() => document.querySelector('#composer textarea[name=body]').value), 'ask in #room_g1 ', 'picking a room inserts its id');
    await page.close();
  }

  // The "Go to message" dialog takes the number forms the app itself writes and copies (a plain number, the `#N`
  // reference with whitespace around it, a pasted link whose fragment carries that `#N`), and keeps its error for
  // anything else: an empty input, words, zero, a negative number, a link without a message number.
  {
    const page = await mount({ rooms: { rm_a: 3 } });
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    const parse = forms => rootedEvaluate(page, forms => {
      const parseMessageJump = import('/js/message-jump.js');
      return parseMessageJump.then(({ parseMessageJump: parse }) => forms.map(form => parse(form)));
    }, forms);
    const accepted = ['42', '  42  ', '#42', '  #42  ', '# 42', 'https://host.example/#42', 'https://host.example/rooms/#42', 'https://host.example/?room=x#42', 'https://host.example/#42/', 'https://host.example/#42?after=1', '/rooms#42', '//host.example/#42'];
    assert.deepEqual(await parse(accepted), accepted.map(() => 42), 'every number and link form the app writes or copies parses to the number');
    const rejected = ['', '   ', 'soon', '#soon', '#0', '#-42', '-42', '0', '42 42', '#42x', '#room_x', 'soon#42', 'https://host.example/#room_x', 'https://host.example/', 'https://host.example/#'];
    assert.deepEqual(await parse(rejected), rejected.map(() => 0), 'an empty input, words, zero, a negative number and a link without a message number parse to nothing');
    await page.evaluate(() => { window.__chat.jumpToMessage = key => { window.__jumpFromDialog = key; }; });
    const ask = async value => {
      await page.$eval('#room-jump', node => node.click());
      await page.waitForFunction(() => document.querySelector('#app-dialog')?.open);
      await page.$eval('#app-dialog-field-0', (node, text) => { node.value = text; node.dispatchEvent(new Event('input', { bubbles: true })); }, value);
      await page.$eval('#app-dialog .app-dialog-ok', node => node.click());
    };
    await ask('# 42');
    await page.waitForFunction(() => window.__jumpFromDialog === 42 && !document.querySelector('#app-dialog')?.open);
    assert.equal(await page.evaluate(() => window.__jumpFromDialog), 42, 'the dialog jumps to the parsed number of a `#N` input');
    await page.evaluate(() => { window.__jumpFromDialog = null; });
    await ask('https://host.example/#room_x');
    await page.waitForFunction(() => document.querySelector('#app-dialog .error')?.textContent === 'Enter a message number.');
    const state = await page.evaluate(() => [!!document.querySelector('#app-dialog')?.open, window.__jumpFromDialog, document.querySelector('#app-dialog .error')?.textContent]);
    assert.deepEqual(state, [true, null, 'Enter a message number.'], 'a link without a message number keeps the dialog open with its error and does not jump');
    await page.$eval('#app-dialog .app-dialog-cancel', node => node.click());
    await page.close();
  }

  // A thread root has a row in the room's list and one in the thread panel: a selection or an open popover belongs to the row that was used, and a
  // selection read by the lists never replays an old scroll correction.
  {
    const page = await mount({ openPage: 100 });
    await page.evaluate(() => {
      const list = window.__data.rooms.rm_a.messages;
      list.find(message => message.id === 'rm_a_m120').usage = { turn_id: 'turn_1', index: 1, count: 1, tokens_in: 10, tokens_out: 2, model: 'm' };
      list.push({ id: 'rm_a_t1', seq: 131, no: 131, room_id: 'rm_a', author_kind: 'user', author_id: 'usr_me', author_name: 'me', body: 'a reply', created_at: '2026-01-10T12:00:00Z', reply_to: 'rm_a_m120', thread_root: 'rm_a_m120' });
    });
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await page.evaluate(() => { window.__open = window.__chat.openThread(window.__chat.messages.get('rm_a_m120')); }); await page.evaluate(() => window.__open); await settle(page);
    const rootRows = () => page.evaluate(() => ({ main: !!document.querySelector('#messages [data-message-id=rm_a_m120]'), thread: !!document.querySelector('#thread-messages [data-message-id=rm_a_m120]') }));
    assert.deepEqual(await rootRows(), { main: true, thread: true }, 'the thread root is in both lists');
    // The selection (touch tap) names one row.
    const open = which => rootedEvaluate(page, async which => {
      const { openActionsID } = await import('/js/message-actions.js'); openActionsID.value = which ? `${which}:rm_a_m120` : '';
      await new Promise(resolve => setTimeout(resolve, 80));
      return { main: document.querySelector('#messages [data-message-id=rm_a_m120]').classList.contains('actions-open'), thread: document.querySelector('#thread-messages [data-message-id=rm_a_m120]').classList.contains('actions-open') };
    }, which);
    assert.deepEqual(await open('thread'), { main: false, thread: true }, 'selecting the root in the thread panel leaves the room list row alone');
    assert.deepEqual(await open('main'), { main: true, thread: false }, 'selecting it in the room list leaves the thread panel entry alone');
    // The usage popover opened from one row marks only that row's button.
    const expanded = () => page.evaluate(() => ({ main: document.querySelector('#messages [data-message-id=rm_a_m120] .chat-msg-usage-toggle').getAttribute('aria-expanded'), thread: document.querySelector('#thread-messages [data-message-id=rm_a_m120] .chat-msg-usage-toggle').getAttribute('aria-expanded') }));
    await page.$eval('#thread-messages [data-message-id=rm_a_m120] .chat-msg-usage-toggle', node => node.click()); await settle(page);
    assert.deepEqual(await expanded(), { main: 'false', thread: 'true' }, 'opening the usage popover from the thread panel marks only that button');
    await page.keyboard.press('Escape'); await settle(page);
    await page.$eval('#messages [data-message-id=rm_a_m120] .chat-msg-usage-toggle', node => node.click()); await settle(page);
    assert.deepEqual(await expanded(), { main: 'true', thread: 'false' }, 'opening it from the room list marks only that button');
    // A scroll correction runs once: selecting a row afterwards must not replay it.
    const replays = await rootedEvaluate(page, async () => {
      const { openActionsID } = await import('/js/message-actions.js'); let calls = 0;
      window.__chat.listView.update({ restore: () => { calls++; } }); await new Promise(resolve => setTimeout(resolve, 80));
      const first = calls; openActionsID.value = 'main:rm_a_m1'; await new Promise(resolve => setTimeout(resolve, 80)); openActionsID.value = ''; await new Promise(resolve => setTimeout(resolve, 80));
      return [first, calls];
    });
    assert.deepEqual(replays, [1, 1], 'a selection re-renders the list without running the last scroll correction again');
    await open('');
    // A message that is not text (an error object, null) reads as text on the error line and does not break the checks that read it back.
    assert.deepEqual(await page.evaluate(() => { const chat = window.__chat; chat.say(null); const none = document.querySelector('#chat-error').textContent; chat.say(new Error('boom')); const error = document.querySelector('#chat-error').textContent; chat.setRoomFacts(chat.room); chat.say(''); return [none, error]; }), ['', 'Error: boom'], 'the error line takes any value as text');
    await page.close();
  }

  // A person's agent DM offers a room reference without sending the draft.
  {
    const page = await mount({ rooms: { dm_a: 0 } });
    await openRoom(page, 'dm_a', { kind: 'dm', dm_key: 'user:usr_me:agent:agt_a' }); await opened(page); await settle(page);
    assert.equal(await page.$eval('#reply-in-host button', button => button.title), 'Reply in…');
    await page.click('#reply-in-host > .reply-in-control > button');
    await page.waitForSelector('.reply-in-menu [role=option]');
    await page.keyboard.press('Escape');
    assert.equal(await page.$eval('#reply-in-host button', button => button.getAttribute('aria-expanded')), 'false');
    await page.click('#reply-in-host > .reply-in-control > button');
    await page.waitForSelector('.reply-in-menu [role=option]');
    await page.keyboard.press('ArrowDown');
    await page.keyboard.press('Enter');
    assert.equal(await page.$eval('#composer textarea[name=body]', input => input.value), '#room_other ');
    assert.equal(await page.evaluate(() => window.__posted.length), 0);
    assert.equal(await page.$eval('.reply-in-menu', menu => menu.hidden), true);
    await page.evaluate(() => { window.__replyInRooms = []; });
    await page.click('#reply-in-host > .reply-in-control > button');
    await page.waitForFunction(() => document.querySelector('.reply-in-menu [role=status]')?.textContent === 'No shared rooms');
    assert.equal(await page.$eval('.reply-in-menu [role=status]', status => status.textContent), 'No shared rooms');
    await page.keyboard.press('Enter');
    assert.equal(await page.$eval('#composer textarea[name=body]', input => input.value), '#room_other ');
    assert.equal(await page.evaluate(() => window.__posted.length), 0);
    await page.keyboard.press('Escape');
    assert.equal(await page.$eval('.reply-in-menu', menu => menu.hidden), true);
    await page.close();
  }

  // Pin C: an unresolved native author is loading or unavailable, never departed; a roster list resolving to another empty list still redraws
  // the row, its quote and the reply chip; removed, historical and human identities keep their meaning.
  {
    const page = await mount();
    await page.evaluate(() => {
      const messages = window.__data.rooms.rm_a.messages;
      Object.assign(messages[119], { author_kind: 'agent', author_id: 'agt_abcdef', author_name: '', author_tool: 'claude', author_model: 'opus', body: 'native message' });
      Object.assign(messages[118], { author_kind: 'agent', author_id: 'agt_removed', author_name: 'opal', author_project_id: '', body: 'removed message' });
      Object.assign(messages[117], { author_kind: 'agent', author_id: 'veteran', author_name: '', body: 'historical message' });
      Object.assign(messages[116], { author_kind: 'user', author_id: 'usr_ann', author_name: 'ann', body: 'human message' });
      Object.assign(messages[120], { author_kind: 'user', author_id: 'usr_ann', author_name: 'ann', reply_to: 'rm_a_m120', reply_preview: null, body: 'reply to native' });
    });
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    const read = () => page.evaluate(() => {
      const info = id => {
        const row = document.querySelector(`#messages [data-message-id="${id}"]`), name = row.querySelector('.chat-msg-from-name'), dot = row.querySelector('.msg-sender-dot'), icon = row.querySelector('.msg-sender-icon');
        return { name: name.textContent, kind: name.dataset.senderKind, link: name.classList.contains('agent-profile-link'), title: name.title, dot: dot.hidden ? null : [dot.className.replace('msg-sender-dot ', ''), dot.title], iconTitle: icon.title, quote: row.querySelector('.quote')?.textContent || '' };
      };
      return { native: info('rm_a_m120'), removed: info('rm_a_m119'), historical: info('rm_a_m118'), human: info('rm_a_m117'), reply: info('rm_a_m121'), chip: window.__chat.frameView.chip.text };
    });
    await page.evaluate(() => { window.__chat.setAgents({ roomID: 'rm_a', state: 'loading', agents: [] }); window.__chat.setReply(window.__chat.messages.get('rm_a_m120')); });
    const loading = await read();
    assert.deepEqual(loading.native, { name: 'Agent details loading', kind: 'loading', link: false, title: '', dot: null, iconTitle: '', quote: '' }, 'an unresolved native author says details are loading with no departed dot, link or runtime claim');
    assert.equal(loading.removed.name, 'opal (removed)', 'a removed author with its server name keeps the removed label while loading');
    assert.equal(loading.removed.kind, 'departed', 'a removed author is still departed');
    assert.deepEqual([loading.historical.name, loading.historical.kind, loading.historical.dot?.[0]], ['veteran', 'historical', 'dot-historical'], 'a historical author is unchanged while the roster loads');
    assert.deepEqual([loading.human.name, loading.human.kind, loading.human.link], ['ann', 'live', false], 'a human sender is unchanged while the roster loads');
    assert.equal(loading.reply.quote, '↪ #120 Agent details loading: native message', 'a quote names the loading author');
    assert.equal(loading.chip, 'Replying to Agent details loading: native message', 'the reply chip names the loading author');
    // An accepted empty list is departure, not loading, and empty-to-empty still redraws the row, quote and chip without a new message.
    await page.evaluate(() => { window.__chat.setAgents({ roomID: 'rm_a', state: 'ready', agents: [] }); });
    const ready = await read();
    assert.deepEqual(ready.native, { name: 'Agent abcdef', kind: 'departed', link: true, title: 'Departed agent: open profile', dot: ['dot-departed', 'departed'], iconTitle: 'opus · Claude Code (departed)', quote: '' }, 'a ready empty list shows the departed author and restores the profile link');
    assert.equal(ready.reply.quote, '↪ #120 Agent abcdef: native message', 'the quote redraws to the ready author');
    assert.equal(ready.chip, 'Replying to Agent abcdef: native message', 'the reply chip redraws to the ready author');
    // An unavailable list is not departure either: no departed label, liveness dot, profile link or runtime claim.
    await page.evaluate(() => { window.__chat.setAgents({ roomID: 'rm_a', state: 'unavailable', agents: [] }); });
    const unavailable = await read();
    assert.deepEqual(unavailable.native, { name: 'Agent details unavailable', kind: 'unavailable', link: false, title: '', dot: null, iconTitle: '', quote: '' }, 'an unavailable list says details are unavailable, never departed');
    assert.equal(unavailable.reply.quote, '↪ #120 Agent details unavailable: native message', 'the quote follows unavailable');
    assert.equal(unavailable.chip, 'Replying to Agent details unavailable: native message', 'the reply chip follows unavailable');
    // A successful populated list resolves the live agent; historical, removed and human keep their own identities.
    await page.evaluate(() => { window.__chat.setAgents({ roomID: 'rm_a', state: 'ready', agents: [{ id: 'agt_abcdef', slug: 'ada', name: 'ada', room_id: 'rm_a', project_id: 'prj_a', tool: 'claude', model: 'opus', observed: 'in_turn' }] }); });
    const live = await read();
    assert.deepEqual(live.native, { name: 'ada', kind: 'live', link: true, title: 'Open profile', dot: ['dot-active', 'working'], iconTitle: 'opus · Claude Code', quote: '' }, 'a ready populated list resolves the live agent');
    assert.equal(live.reply.quote, '↪ #120 ada: native message');
    assert.equal(live.chip, 'Replying to ada: native message');
    assert.equal(live.removed.name, 'opal (removed)');
    assert.deepEqual([live.historical.name, live.historical.kind], ['veteran', 'historical']);
    assert.deepEqual([live.human.name, live.human.kind], ['ann', 'live']);
    await page.close();
  }

  // Macro autocomplete: a dismissed list or a failed read asks the server again, and a stale answer is dropped.
  {
    const page = await mount({ rooms: { rm_a: 3 } });
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    const options = page => page.evaluate(() => [...window.__macroPicker.popup.querySelectorAll('[role=option]')].map(button => button.textContent));
    await rootedEvaluate(page, async () => {
      const { MacroAutocomplete } = await import('/js/macros.js');
      window.__macros = { greet: 'Hello' };
      const draft = document.createElement('textarea'); document.body.append(draft);
      window.__macroPicker = new MacroAutocomplete(draft);
      draft.value = '<gr'; draft.setSelectionRange(3, 3);
      await window.__macroPicker.refresh();
    });
    assert.deepEqual(await options(page), ['<GREET>Hello'], 'a macro prefix offers its macro');
    await rootedEvaluate(page, async () => { const draft = document.querySelector('body > textarea'); draft.dispatchEvent(new Event('blur')); await new Promise(resolve => setTimeout(resolve, 180)); });
    await page.evaluate(async () => { window.__macros = { greet: 'Hello again' }; await window.__macroPicker.refresh(); });
    assert.deepEqual(await options(page), ['<GREET>Hello again'], 'a dismissed list reads the macros again');
    await page.evaluate(async () => { const draft = document.querySelector('body > textarea'); draft.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true })); window.__macros = { greet: 'Hello third' }; await window.__macroPicker.refresh(); });
    assert.deepEqual(await options(page), ['<GREET>Hello third'], 'Escape dismisses the list and the next offer reads again');
    await hold(page, 'GET', '^/api/macros$');
    await page.evaluate(() => { window.__macroPicker.reset(); const draft = document.querySelector('body > textarea'); draft.value = '<gr'; draft.setSelectionRange(3, 3); window.__macroRefreshing = window.__macroPicker.refresh(); });
    const failed = await waitRequest(page, 'GET', '/api/macros');
    await answer(page, failed, 500, { message: 'down' });
    await page.evaluate(() => window.__macroRefreshing); await release(page, '^/api/macros$');
    await page.evaluate(async () => { window.__macros = { greet: 'Recovered' }; await window.__macroPicker.refresh(); });
    assert.deepEqual(await options(page), ['<GREET>Recovered'], 'a failed macro read is tried again');
    await page.close();
  }

  // Macro expansion: a literal U+0002 byte is not the escape sentinel.
  {
    const page = await mount({ rooms: { rm_a: 3 } });
    const expansion = await rootedEvaluate(page, async () => {
      const { expandMacros, MAX_MACRO_EXPANSION } = await import('/js/macros.js');
      return {
        literal: expandMacros('a\x02b', {}),
        direct: expandMacros('<x>', { x: 'a\x02b' }),
        nested: expandMacros('<outer>', { outer: 'a\x02b <inner>', inner: 'ok' }),
        overflow: expandMacros('\x02'.repeat(100) + '<a>', { a: '\x02'.repeat(MAX_MACRO_EXPANSION) }),
        escaped: expandMacros('\\<NAME> <name>', { name: 'x' }),
        adjacent: expandMacros('\\<\\<NAME>', { name: 'x' }),
      };
    });
    assert.deepEqual(expansion, { literal: 'a\x02b', direct: 'a\x02b', nested: 'a\x02b ok', overflow: '\x02'.repeat(100) + '<a>', escaped: '<NAME> x', adjacent: '<<NAME>' }, 'literal U+0002 bytes are not mistaken for an escaped opener');
    await page.close();
  }

  // A multiline macro inserted into the rich composer keeps the marks, lists and links around it, and the caret follows it.
  {
    const page = await mount({ rooms: { rm_a: 3 } });
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await page.evaluate(async () => {
      const chat = window.__chat, input = chat.formatting.input;
      window.__macros = { multi: 'line one\nline two' };
      chat.formatting.loadMarkdown('**keep bold** tail\n\n- keep item\n\n[keep link](https://example.com)');
      chat.macroAutocomplete.reset();
      input.setSelectionRange(14, 14);
      const current = input.value;
      input.value = current.slice(0, 14) + ' <multi' + current.slice(14);
      input.setSelectionRange(21, 21);
      await chat.macroAutocomplete.refresh();
      chat.macroAutocomplete.pick(0);
    });
    const rich = await page.evaluate(() => {
      const doc = window.__chat.formatting.editor.view.state.doc.toJSON();
      return {
        marks: JSON.stringify(doc.content[0]),
        listItems: (doc.content.find(node => node.type === 'bullet_list')?.content || []).map(item => item.content[0].content[0].text),
        link: JSON.stringify(doc.content.find(node => node.type === 'paragraph' && JSON.stringify(node).includes('keep link'))),
        caret: window.__chat.formatting.input.selectionStart,
        markdown: window.__chat.formatting.editor.markdown(),
        blocks: doc.content.map(node => node.type),
      };
    });
    assert.equal(rich.marks.includes('"type":"strong"'), true, 'bold text beside the macro keeps its mark');
    assert.deepEqual(rich.listItems, ['keep item'], 'the list beside the macro stays a list');
    assert.match(rich.link, /"href":"https:\/\/example\.com\/?"/, 'the link beside the macro keeps its address');
    assert.deepEqual(rich.blocks, ['paragraph', 'bullet_list', 'paragraph'], 'the macro adds no flattened block');
    assert.equal(rich.markdown.includes('**keep bold** tail line one\nline two'), true, 'both macro lines land in the paragraph');
    assert.equal(rich.caret, 32, 'the caret follows the inserted macro');
    await page.close();
  }


  // A multiline macro inside a code block stays one code block: its lines are literal newlines in one text node (no hard_break,
  // no split), undo restores the trigger, empty replacement deletes in place, and a selection leaving the block inserts valid text.
  {
    const page = await mount({ rooms: { rm_a: 3 } });
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await page.evaluate(async () => {
      const chat = window.__chat, input = chat.formatting.input;
      window.__macros = { multi: 'line one\nline two' };
      chat.formatting.loadMarkdown('```js\nlet a = <multi\nlet b = 2;\n```');
      const pos = input.value.indexOf('<multi') + '<multi'.length;
      chat.macroAutocomplete.reset();
      input.setSelectionRange(pos, pos);
      await chat.macroAutocomplete.refresh();
      chat.macroAutocomplete.pick(0);
    });
    const rich = await page.evaluate(() => {
      const chat = window.__chat, editor = chat.formatting.editor, doc = editor.view.state.doc.toJSON();
      const code = (doc.content[0]?.content || []).map(node => node.text ?? node.type);
      return {
        blocks: doc.content.map(node => node.type),
        code,
        hardBreaks: (JSON.stringify(doc).match(/"type":"hard_break"/g) || []).length,
        markdown: editor.markdown(),
        caret: chat.formatting.input.selectionStart,
        expectedCaret: chat.formatting.input.value.indexOf('line one') + 'line one\nline two'.length,
      };
    });
    assert.deepEqual(rich.blocks, ['code_block'], 'the macro keeps one code block');
    assert.equal(rich.hardBreaks, 0, 'the code block holds no hard_break node');
    assert.equal(rich.code.length, 1, 'the macro lines are one text node inside the code block');
    assert.equal(rich.code[0].includes('let a = line one\nline two'), true, 'both macro lines land inside the code block');
    assert.equal(rich.code[0].includes('let b = 2;'), true, 'the code after the macro stays in the same block');
    assert.equal((rich.markdown.match(/```/g) || []).length, 2, 'the Markdown is one fenced code block');
    assert.equal(rich.markdown.includes('line one\nline two'), true, 'both macro lines are inside the fence');
    assert.equal(rich.caret, rich.expectedCaret, 'the caret follows the inserted macro inside the code block');
    const history = await page.evaluate(() => {
      const chat = window.__chat, editor = chat.formatting.editor, { PM, view } = editor;
      PM.undo(view.state, tr => view.dispatch(tr));
      const before = view.state.doc.toJSON();
      const undone = { blocks: before.content.map(node => node.type), value: chat.formatting.input.value, hardBreaks: (JSON.stringify(before).match(/"type":"hard_break"/g) || []).length };
      PM.redo(view.state, tr => view.dispatch(tr));
      const after = view.state.doc.toJSON();
      return { undone, redone: { blocks: after.content.map(node => node.type), value: chat.formatting.input.value } };
    });
    assert.deepEqual(history.undone.blocks, ['code_block'], 'undo keeps one code block');
    assert.equal(history.undone.value.includes('<multi'), true, 'undo restores the macro trigger inside the code block');
    assert.equal(history.undone.hardBreaks, 0, 'undo leaves no hard_break');
    assert.deepEqual(history.redone.blocks, ['code_block'], 'redo keeps one code block');
    assert.equal(history.redone.value.includes('line one\nline two'), true, 'redo restores both macro lines');
    const edges = await page.evaluate(() => {
      const chat = window.__chat, input = chat.formatting.input, editor = chat.formatting.editor;
      const hardBreaks = doc => (JSON.stringify(doc).match(/"type":"hard_break"/g) || []).length;
      chat.formatting.loadMarkdown('```js\nlet a = 1;\nlet b = 2;\n```');
      let value = input.value, atB = value.indexOf('let b');
      input.setRangeText('', atB, atB + 'let b'.length);
      const emptyDoc = editor.view.state.doc.toJSON();
      const empty = { blocks: emptyDoc.content.map(node => node.type), text: (emptyDoc.content[0]?.content || []).map(node => node.text || '').join(''), hardBreaks: hardBreaks(emptyDoc) };
      chat.formatting.loadMarkdown('```js\nlet a = 1;\nlet b = 2;\n```\n\nafter');
      value = input.value;
      const start = value.indexOf('let b'), end = value.indexOf('after') + 3;
      input.setRangeText('X\nY', start, end);
      const crossDoc = editor.view.state.doc.toJSON();
      const cross = { blocks: crossDoc.content.map(node => node.type), code: (crossDoc.content[0]?.content || []).map(node => node.text || '').join(''), doc: JSON.stringify(crossDoc), hardBreaks: hardBreaks(crossDoc) };
      return { empty, cross };
    });
    assert.deepEqual(edges.empty.blocks, ['code_block'], 'an empty replacement inside a code block keeps one code block');
    assert.equal(edges.empty.text.includes('let a = 1;\n = 2;'), true, 'an empty replacement deletes only the selected text inside the code block');
    assert.equal(edges.empty.hardBreaks, 0, 'an empty replacement adds no hard_break');
    assert.equal(edges.cross.blocks.includes('code_block'), true, 'a selection leaving the code block keeps a code block');
    assert.equal(edges.cross.doc.includes('"type":"hard_break"'), false, 'a selection leaving the code block inserts no hard_break into the code block');
    assert.equal(edges.cross.code.includes('X\nY'), true, 'a selection leaving the code block inserts the literal newline text');
    await page.close();
  }

  // A thread reply the panel loads outside the room's history window still shows and updates its reactions.
  {
    const page = await mount();
    await page.evaluate(() => {
      const messages = window.__data.rooms.rm_a.messages;
      messages.find(message => message.id === 'rm_a_m50').thread_count = 1;
      messages.push({ id: 'rm_a_t1', seq: 131, no: 131, room_id: 'rm_a', author_kind: 'user', author_id: 'usr_ann', author_name: 'ann', body: 'panel reply', created_at: '2026-01-10T12:00:00Z', reply_to: 'rm_a_m50', thread_root: 'rm_a_m50', reactions: [{ emoji: '👍', member_kind: 'user', member_id: 'usr_ann', member_name: 'ann' }] });
    });
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await page.evaluate(() => window.__chat.jumpToMessage('rm_a_m10')); await settle(page);
    assert.equal((await ids(page)).includes('rm_a_t1'), false, 'the panel-only reply is outside the room window');
    await chip(page, 'rm_a_m50');
    await page.waitForFunction(() => document.querySelector('#thread-messages [data-message-id=rm_a_t1] .reaction-pill')); await settle(page);
    const pill = () => page.evaluate(() => { const node = document.querySelector('#thread-messages [data-message-id=rm_a_t1] .reaction-pill'); return node ? [node.textContent.trim(), node.getAttribute('aria-pressed')] : null; });
    assert.deepEqual(await pill(), ['👍 1', 'false'], 'a panel-only reply keeps its stored reactions');
    await page.evaluate(() => document.querySelector('#thread-messages [data-message-id=rm_a_t1] .reaction-pill').click());
    await page.waitForFunction(() => document.querySelector('#thread-messages [data-message-id=rm_a_t1] .reaction-pill')?.textContent.trim() === '👍 2'); await settle(page);
    assert.deepEqual(await pill(), ['👍 2', 'true'], 'a reaction added in the panel redraws the panel entry');
    await page.evaluate(() => { window.__data.reactions.rm_a_t1 = [{ emoji: '🚀', member_kind: 'user', member_id: 'usr_ann', member_name: 'ann' }]; return window.__chat.refreshReactions('rm_a_t1'); }); await settle(page);
    assert.equal(await page.evaluate(() => document.querySelector('#thread-messages [data-message-id=rm_a_t1] .reaction-pill')?.textContent.trim()), '🚀 1', 'a refreshed reaction repaints a reply outside the room rows');
    assert.equal((await ids(page)).includes('rm_a_t1'), false, 'and the panel-only reply stays out of the room rows');
    await page.close();
  }
  assert.match(fs.readFileSync(path.join(root, 'js', 'app.js'), 'utf8'), /event\.kind === 'reaction_changed' && \(chat\.nodes\.has\(payload\.message_id\) \|\| chat\.threadEntryIDs\.has\(payload\.message_id\)\)/, 'app.js refreshes reactions for a panel-only reply too');

  // While the active room's first page is still loading, a refresh with attention and unread counts sends no read mark.
  {
    const page = await mount({ rooms: { rm_a: 3 } });
    await hold(page, 'GET', '^/api/rooms/rm_a/messages\\?limit=100$');
    const room = { id: 'rm_a', project_id: 'prj_a', title: 'rm_a', kind: 'task', lifecycle: 'open', member_count: 2, unread_count: 4, attention_count: 2, read_cursor: 100 };
    await page.evaluate(room => { window.__opening = window.__chat.open(room); }, room);
    await waitRequest(page, 'GET', '^/api/rooms/rm_a/messages\\?limit=100$');
    await hold(page, 'GET', '^/api/projects/prj_a/rooms$');
    await rootedEvaluate(page, async room => {
      const { SidebarStore } = await import('/js/pages/sidebar/store.js');
      const sidebar = window.__sidebar = new SidebarStore(() => {});
      sidebar.rooms.set('rm_a', { ...room });
      sidebar.active.value = 'rm_a';
      sidebar.shownSeq = id => window.__chat.room?.id === id ? window.__chat.newestShownSeq() : 0;
      sidebar.holdRead = id => window.__chat.room?.id === id && (window.__chat.initialLoading || window.__chat.contextMode || window.__chat.catchingUp || document.visibilityState !== 'visible' || !document.hasFocus());
      window.__refresh = sidebar.refreshProject('prj_a');
    }, room);
    const listRequest = await waitRequest(page, 'GET', '^/api/projects/prj_a/rooms$');
    await answer(page, listRequest, 200, [room]);
    await page.evaluate(() => window.__refresh); await settle(page);
    assert.equal(await page.evaluate(() => window.__chat.initialLoading), true, 'the first page is still pending');
    assert.equal(await count(page, 'POST', '/read$'), 0, 'no read mark moves the cursor past an unloaded room');
    await serve(page, await find(page, 'GET', '^/api/rooms/rm_a/messages\\?limit=100$'));
    await page.evaluate(() => window.__opening); await settle(page);
    await page.close();
  }
  assert.match(fs.readFileSync(path.join(root, 'js', 'app.js'), 'utf8'), /const chatNotOnScreen = \(\) => !inbox\.view\.hidden \|\| drawerCoversChat\(\) \|\| document\.visibilityState !== 'visible' \|\| !document\.hasFocus\(\)/, 'app.js has one predicate for a chat that is not on screen');
  assert.match(fs.readFileSync(path.join(root, 'js', 'app.js'), 'utf8'), /sidebar\.holdRead = id => chat\.room\?\.id === id && \(chat\.initialLoading \|\| chat\.contextMode \|\| chat\.catchingUp \|\| chatNotOnScreen\(\)\)/, 'app.js holds read marks while the active room is loading its first page or its chat is off screen');

  // Syncing after a reconnect refreshes a panel-only reply without making it a room row outside the history window.
  {
    const page = await mount({ openPage: 10 });
    await page.evaluate(() => {
      const messages = window.__data.rooms.rm_a.messages;
      messages.push({ id: 'rm_a_tx', seq: 15, no: 15, room_id: 'rm_a', author_kind: 'user', author_id: 'usr_ann', author_name: 'ann', body: 'panel only', created_at: '2026-01-10T09:14:00Z', reply_to: 'rm_a_m1', thread_root: 'rm_a_m1', reactions: [{ emoji: '👍', member_kind: 'user', member_id: 'usr_ann', member_name: 'ann' }] });
      messages.sort((a, b) => a.seq - b.seq);
      messages.find(message => message.id === 'rm_a_m1').thread_count = 1;
    });
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await page.evaluate(() => window.__chat.jumpToMessage('rm_a_m120')); await settle(page);
    const before = await ids(page);
    assert.equal(before.includes('rm_a_tx'), false, 'the reply is outside the room window');
    await chip(page, 'rm_a_m1');
    await page.waitForFunction(() => !!document.querySelector('#thread-messages [data-message-id=rm_a_tx]')); await settle(page);
    await page.evaluate(() => {
      const panel = window.__data.rooms.rm_a.messages.find(message => message.id === 'rm_a_tx');
      panel.reactions = [{ emoji: '🎉', member_kind: 'user', member_id: 'usr_ann', member_name: 'ann' }];
      return window.__chat.syncInPlace();
    }); await settle(page);
    assert.deepEqual(await ids(page), before, 'syncing does not add the panel-only reply as a room row');
    assert.equal(await page.evaluate(() => document.querySelector('#thread-messages [data-message-id=rm_a_tx] .reaction-pill')?.textContent.trim()), '🎉 1', 'the panel entry takes the refreshed reaction');
    await page.close();
  }

  // Sending from a history window reopens the latest view without losing the open thread's draft or its queued attachment.
  {
    const page = await mount();
    await addReplies(page, 1, 'rm_a_m10');
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await page.evaluate(() => window.__chat.jumpToMessage('rm_a_m10')); await settle(page);
    await chip(page, 'rm_a_m10');
    await page.waitForFunction(() => document.querySelectorAll('#thread-messages article.thread-entry').length === 2); await settle(page);
    await page.evaluate(() => { window.__chat.threadDraft.value = 'still writing'; window.__addingThread = window.__chat.store.addThreadFiles([new File(['x'], 'note.txt', { type: 'text/plain' })]); });
    await page.evaluate(() => window.__addingThread); await settle(page);
    assert.equal(await page.evaluate(() => window.__chat.store.threadPending.length), 1, 'the thread has a queued attachment before sending');
    const deletesBefore = await count(page, 'DELETE', '/attachments/');
    await typeDraft(page, 'from the past'); await submit(page); await page.evaluate(() => window.__sending);
    await page.waitForFunction(() => window.__chat.contextMode === false && !!document.querySelector('#messages [data-message-id=rm_a_m132]'), { timeout: 5000 }); await settle(page);
    const after = await page.evaluate(() => ({ draft: window.__chat.threadDraft.value, pending: window.__chat.store.threadPending.map(item => item.name), entries: [...document.querySelectorAll('#thread-messages article.thread-entry')].map(node => node.dataset.messageId), hidden: document.querySelector('#thread-panel').hidden }));
    assert.equal(after.draft, 'still writing', 'the thread draft survives reopening at the latest');
    assert.deepEqual(after.pending, ['file1.txt'], 'the queued thread attachment survives reopening at the latest');
    assert.deepEqual([after.hidden, after.entries.includes('rm_a_m10')], [false, true], 'the thread panel is open again on its root');
    assert.equal(await count(page, 'DELETE', '/attachments/'), deletesBefore, 'reopening does not delete the queued attachment');
    await page.close();
  }

  // A send whose room was left and reopened does not touch a newer reply, upload or draft, and shows no stale notice.
  for (const outcome of ['ok', 'fail']) {
    const page = await mount();
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await page.evaluate(() => { window.__chat.setReply(window.__chat.messages.get('rm_a_m120')); window.__adding = window.__chat.addFiles([new File(['old'], 'old.txt', { type: 'text/plain' })]); });
    await page.evaluate(() => window.__adding); await settle(page);
    await hold(page, 'POST', '/messages$');
    await typeDraft(page, 'held send'); await submit(page);
    const held = await waitRequest(page, 'POST', '/messages$');
    await openRoom(page, 'rm_b'); await opened(page); await settle(page);
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await page.evaluate(() => { window.__chat.setReply(window.__chat.messages.get('rm_a_m119')); window.__newUpload = window.__chat.store.addFiles([new File(['new'], 'new.txt', { type: 'text/plain' })]); });
    await page.evaluate(() => window.__newUpload); await settle(page);
    await typeDraft(page, 'new draft');
    if (outcome === 'ok') await serve(page, held); else await answer(page, held, 500, { message: 'stale failure' });
    await page.evaluate(() => window.__sending); await settle(page);
    const after = await page.evaluate(() => ({ draft: document.querySelector('#composer textarea[name=body]').value, notice: document.querySelector('.composer-notice')?.textContent || '', replyVisible: !document.querySelector('#reply-chip').hidden, reply: document.querySelector('#reply-chip-jump')?.textContent || '', pending: window.__chat.pendingAttachments.map(item => item.name), pendingDom: document.querySelectorAll('#pending-attachments .attachment-pending-item').length }));
    assert.equal(after.draft, 'new draft', `${outcome}: the late send leaves the new draft`);
    assert.deepEqual([after.pending, after.pendingDom], [['file2.txt'], 1], `${outcome}: the new attachment survives the late send`);
    assert.deepEqual([after.replyVisible, /Replying to ann: rm_a message 119/.test(after.reply)], [true, true], `${outcome}: the new reply link survives the late send`);
    assert.equal(after.notice, '', `${outcome}: the late send shows no stale notice`);
    if (outcome === 'ok') assert.equal(await page.evaluate(() => !!document.querySelector('#messages [data-message-id=rm_a_m131]')), true, 'the sent message still lands in its room');
    await page.close();
  }

  // A late answer send after leaving and returning leaves a newer reply and draft alone.
  for (const outcome of ['ok', 'fail']) {
    const page = await mount();
    await page.evaluate(() => {
      window.__data.rooms.rm_a.messages[119] = { ...window.__data.rooms.rm_a.messages[119], author_kind: 'agent', author_id: 'agt_zed', author_name: 'zed', body: 'Which way?', ask: { kind: 'question', text: 'Which way?', options: ['Ship', 'Hold'], free_text: true } };
    });
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await page.evaluate(() => {
      window.__chat.agents = new Map([['agt_zed', { slug: 'zed' }]]);
      window.__answerGate = null;
      window.__chat.setInbox({ answer: (item, text) => { window.__answered = [item.id, text]; return new Promise((resolve, reject) => { window.__answerGate = { resolve, reject }; }); } });
      window.__chat.updateAnswerControls([{ id: 'inb_late', rev: 0, kind: 'question', message_id: 'rm_a_m120', options: ['Ship', 'Hold'], free_text: true, can_decide: true }]);
      window.__chat.enterAnswerMode(window.__chat.messages.get('rm_a_m120'), '@zed Ship');
    });
    await settle(page);
    await submit(page);
    await page.waitForFunction(() => !!window.__answerGate); await settle(page);
    await openRoom(page, 'rm_b'); await opened(page); await settle(page);
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await page.evaluate(() => { window.__chat.setReply(window.__chat.messages.get('rm_a_m119')); });
    await typeDraft(page, 'new answer draft');
    await page.evaluate(outcome => { if (outcome === 'ok') window.__answerGate.resolve(true); else window.__answerGate.reject(new Error('answer failed')); }, outcome);
    await page.evaluate(() => window.__sending); await settle(page);
    const after = await page.evaluate(() => ({ draft: document.querySelector('#composer textarea[name=body]').value, notice: document.querySelector('.composer-notice')?.textContent || '', replyVisible: !document.querySelector('#reply-chip').hidden, reply: document.querySelector('#reply-chip-jump')?.textContent || '' }));
    assert.equal(after.draft, 'new answer draft', `${outcome}: a late answer leaves the new draft`);
    assert.equal(after.notice, '', `${outcome}: a late answer shows no stale notice`);
    assert.deepEqual([after.replyVisible, /rm_a message 119/.test(after.reply)], [true, true], `${outcome}: a late answer leaves the new reply link`);
    await page.close();
  }

  // An upload started before leaving a room and completed after returning is deleted, and the new composition's file stays.
  {
    const page = await mount();
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await hold(page, 'POST', '/attachments$');
    await page.evaluate(() => { window.__oldUpload = window.__chat.store.addFiles([new File(['old'], 'old.txt', { type: 'text/plain' })]); });
    const old = await waitRequest(page, 'POST', '/attachments$');
    await openRoom(page, 'rm_b'); await opened(page); await settle(page);
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await release(page, '/attachments$');
    await page.evaluate(() => { window.__newUpload = window.__chat.store.addFiles([new File(['new'], 'new.txt', { type: 'text/plain' })]); });
    await page.evaluate(() => window.__newUpload); await settle(page);
    await serve(page, old);
    await page.evaluate(() => window.__oldUpload); await settle(page);
    const after = await page.evaluate(() => ({ names: window.__chat.pendingAttachments.map(item => item.name), deletes: window.__requests.filter(request => request.method === 'DELETE' && /\/attachments\//.test(request.path)).length }));
    assert.deepEqual(after, { names: ['file1.txt'], deletes: 1 }, 'the late upload from the old visit is deleted and the new file stays');
    await page.close();
  }

  // A closed room disables reaction pills and reaction actions in the room list and the thread panel.
  {
    const page = await mount({ rooms: { rm_a: 5 } });
    await page.evaluate(() => {
      const messages = window.__data.rooms.rm_a.messages;
      messages[3].reactions = [{ emoji: '👍', member_kind: 'user', member_id: 'usr_ann', member_name: 'ann' }];
      messages[3].thread_count = 1;
      messages.push({ id: 'rm_a_t1', seq: 6, no: 6, room_id: 'rm_a', author_kind: 'user', author_id: 'usr_ann', author_name: 'ann', body: 'thread reply', created_at: '2026-01-10T09:06:00Z', reply_to: 'rm_a_m4', thread_root: 'rm_a_m4', reactions: [{ emoji: '🎉', member_kind: 'user', member_id: 'usr_ann', member_name: 'ann' }] });
    });
    await openRoom(page, 'rm_a', { lifecycle: 'closed' }); await opened(page); await settle(page);
    assert.deepEqual(await page.evaluate(() => [...document.querySelectorAll('#messages [data-message-id=rm_a_m4] .reaction-pill')].map(button => button.disabled)), [true], 'a closed room renders its reaction pill disabled');
    await hover(page, '#messages [data-message-id=rm_a_m4] .chat-msg-bubble');
    assert.deepEqual(await page.evaluate(() => [...document.querySelectorAll('#messages [data-message-id=rm_a_m4] .message-quick, #messages [data-message-id=rm_a_m4] .message-find')].map(button => button.disabled)), [true, true, true, true], 'the reaction toolbar buttons are disabled in a closed room');
    await page.click('#messages [data-message-id=rm_a_m4] .message-more');
    await page.waitForSelector('.context-menu [data-action=react]');
    assert.equal(await page.evaluate(() => document.querySelector('.context-menu [data-action=react]').disabled), true, 'Add reaction is disabled in the message menu');
    await page.keyboard.press('Escape');
    await chip(page, 'rm_a_m4');
    await page.waitForFunction(() => document.querySelectorAll('#thread-messages article.thread-entry').length === 2); await settle(page);
    assert.deepEqual(await page.evaluate(() => [...document.querySelectorAll('#thread-messages [data-message-id=rm_a_m4] .reaction-pill, #thread-messages [data-message-id=rm_a_t1] .reaction-pill')].map(button => [button.textContent.trim(), button.disabled])), [['👍 1', true], ['🎉 1', true]], 'thread pills are disabled in a closed room');
    await hover(page, '#thread-messages [data-message-id=rm_a_t1] .chat-msg-bubble');
    assert.deepEqual(await page.evaluate(() => [...document.querySelectorAll('#thread-messages [data-message-id=rm_a_t1] .message-quick, #thread-messages [data-message-id=rm_a_t1] .message-find')].map(button => button.disabled)), [true, true, true, true], 'thread reaction toolbar buttons are disabled');
    await page.click('#thread-messages [data-message-id=rm_a_t1] .message-more');
    await page.waitForSelector('.context-menu [data-action=react]');
    assert.equal(await page.evaluate(() => document.querySelector('.context-menu [data-action=react]').disabled), true, 'thread menu Add reaction is disabled');
    await page.keyboard.press('Escape');
    await page.evaluate(() => window.__chat.toggleReaction('rm_a_m4', '👍')); await settle(page);
    assert.equal(await count(page, 'PUT', '/reactions/'), 0, 'no reaction request is made in a closed room');
    await page.close();
  }

  // Every Markdown host, the Markdown leaf, a visual plan block and an Open Questions description keep #N as a message
  // link with its data-no click target after the registry took over reference rendering; hosts with no entity context also
  // keep an unresolved #room_ token verbatim. Chat.highlight re-passing a resolved element with no entities must leave
  // the resolved references in SKIP untouched.
  {
    const rawRoom = '#room_01MISSING000000000000000000';
    const page = await mount();
    await page.evaluate(rawRoom => {
      const description = `Read #42 before answering; raw ${rawRoom} stays`;
      window.__data.rooms.rm_a.messages[119] = { ...window.__data.rooms.rm_a.messages[119], author_kind: 'agent', author_id: 'agt_zed', author_name: 'zed', body: 'Choose a route', open_questions: [{ question: 'Route?', description, options: ['A', 'B'] }] };
    }, rawRoom);
    await openRoom(page, 'rm_a'); await opened(page); await settle(page);
    await page.evaluate(rawRoom => {
      const description = `Read #42 before answering; raw ${rawRoom} stays`;
      window.__chat.agents = new Map([['agt_zed', { slug: 'zed' }]]);
      window.__chat.updateAnswerControls([{ id: 'inb_description', rev: 1, kind: 'question', message_id: 'rm_a_m120', open_questions: [{ question: 'Route?', description, options: ['A', 'B'] }], free_text: true, can_decide: true }]);
    }, rawRoom);
    await page.waitForSelector('#messages [data-message-id=rm_a_m120] .open-questions-open');
    await page.$eval('#messages [data-message-id=rm_a_m120] .open-questions-open', button => button.click());
    await page.waitForSelector('#open-questions-dialog[open]');
    assert.deepEqual(await page.$eval('#open-questions-dialog .answer-description', box => ({ text: box.textContent, refs: [...box.querySelectorAll('a.msg-ref')].map(a => [a.getAttribute('href'), a.getAttribute('data-no'), a.textContent]), roomRefs: box.querySelectorAll('.room-ref').length })),
      { text: `Read #42 before answering; raw ${rawRoom} stays`, refs: [['#42', '42', '#42']], roomRefs: 0 }, '#N in an ask description is a message link and an unresolved #room_ stays verbatim');
    await rootedEvaluate(page, async rawRoom => {
      const { html, render } = await import('/js/ui.js');
      const { Markdown } = await import('/js/markdown-leaf.js');
      const host = document.createElement('div'); host.id = 'default-fill-leaf'; document.body.append(host);
      render(html`<${Markdown} source=${`See #42 in the leaf; raw ${rawRoom} stays`} />`, host);
      const { renderVisualPlan } = await import('/js/visual-plan.js');
      document.body.append(renderVisualPlan({ visual_plan: [{ type: 'markdown', title: 'Plan', data: { markdown: `See #42 in the plan; raw ${rawRoom} stays` } }] }));
    }, rawRoom);
    await page.waitForSelector('#default-fill-leaf a.msg-ref[href="#42"]');
    await page.waitForSelector('.visual-plan a.msg-ref[href="#42"]');
    assert.deepEqual({
      leaf: await page.$eval('#default-fill-leaf a.msg-ref', a => [a.getAttribute('href'), a.getAttribute('data-no'), a.textContent]),
      plan: await page.$eval('.visual-plan a.msg-ref', a => [a.getAttribute('href'), a.getAttribute('data-no'), a.textContent]),
    }, { leaf: ['#42', '42', '#42'], plan: ['#42', '42', '#42'] }, 'the Markdown leaf default fill and a visual plan block both keep #N as a message link with the right click target');
    assert.deepEqual({
      leaf: await page.$eval('#default-fill-leaf', node => ({ text: node.textContent, roomRefs: node.querySelectorAll('.room-ref').length })),
      plan: await page.$eval('.visual-plan .visual-plan-block-body', node => ({ text: node.textContent, roomRefs: node.querySelectorAll('.room-ref').length })),
    }, { leaf: { text: `See #42 in the leaf; raw ${rawRoom} stays`, roomRefs: 0 }, plan: { text: `See #42 in the plan; raw ${rawRoom} stays`, roomRefs: 0 } }, 'the Markdown leaf default fill and a visual plan block keep an unresolved #room_ token verbatim');
    assert.deepEqual(await page.evaluate(() => {
      const host = document.createElement('div');
      host.innerHTML = '<p>See <a class="room-ref" href="#room_rmb">#Second room</a>, <span class="room-ref room-ref-plain">#unknown-room</span>, <a class="msg-ref" href="#42" data-no="42">#42</a>, <span class="entity-ref entity-ref-agent">@ada</span>, <code>#room_code</code> and <a href="https://x.test/#room_link">#room_link</a>.</p>';
      const before = host.innerHTML;
      window.__chat.highlight(host);
      return [before, host.innerHTML];
    }).then(([before, after]) => before === after), true, 'Chat.highlight re-passing a resolved element leaves its references in SKIP untouched');
    await page.close();
  }

  // app.js runs without the harness here, so its event wiring is asserted statically: an in-place rewrite (message_updated) of the open room syncs
  // the room in place and nothing else — the sidebar preview shows the last non-system message, which an in-place notice rewrite never changes.
  assert.match(fs.readFileSync(path.join(root, 'js', 'app.js'), 'utf8'), /event\.kind === 'message_updated' && chat\.room\?\.id === event\.room_id\) await chat\.syncInPlace\(\);/, 'app.js syncs the open room in place on a message_updated and nothing else');

  assert.deepEqual(errors, []);
  await browser.close(); server.close();
  console.log('chat page: ok');
}
main().catch(error => { console.error(error); process.exit(1); });
