// The Inbox view (its cards by kind, answering, deciding, dismissing, the count and the live refresh) in Chromium, over a source whose
// calls are held until the test lets them go. web/ is served as is with its import map; no Go server. It runs unchanged against the page
// that replaced the hand-written view. Part of `make test-ui`.
'use strict';
const { gotoPage, rootedEvaluate } = require('./page-goto.cjs');
const { settleColour } = require('./settle-colour.cjs');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const http = require('node:http');
const path = require('node:path');
const { chromiumPath } = require('./chromium-path.cjs');
let puppeteer;
try { puppeteer = require('puppeteer-core'); } catch { puppeteer = require('/usr/local/lib/node_modules/puppeteer-core'); }

const root = path.join(__dirname, '..', 'web');
const INBOX = fs.existsSync(path.join(root, 'js', 'pages', 'inbox', 'page.js')) ? '/js/pages/inbox/page.js' : '/js/inbox.js';
const importMap = /<script type="importmap">.*?<\/script>/s.exec(fs.readFileSync(path.join(root, 'index.html'), 'utf8'))[0];
const fixture = `<!doctype html><html><head><meta charset="utf-8"><link rel="stylesheet" href="/css/layers.css"><link rel="stylesheet" href="/css/reset.css"><link rel="stylesheet" href="/css/tokens.css"><link rel="stylesheet" href="/css/base.css"><link rel="stylesheet" href="/css/layout.css"><link rel="stylesheet" href="/css/components-v1.css"><link rel="stylesheet" href="/css/components-app.css"><link rel="stylesheet" href="/css/components-extra.css"><link rel="stylesheet" href="/css/themes.css"><link rel="stylesheet" href="/css/utilities.css">${importMap}</head>
<body><main id="app-view" class="app"><header class="topbar"><nav class="topbar-right"><button id="inbox-toggle" class="btn-icon" type="button" title="Inbox" aria-label="Inbox"><span id="inbox-count" class="badge" hidden>0</span></button></nav></header>
<aside class="sidebar"></aside><section class="chat"></section>
<section id="inbox-view" class="inbox-view" hidden><header><div><h1>Inbox</h1><p>Questions, approvals, and agent recovery</p></div></header><div id="inbox-list" class="inbox-list"></div><p id="inbox-error" class="error" role="alert"></p></section></main></body></html>`;
const types = { '.js': 'text/javascript', '.mjs': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml', '.png': 'image/png' };
const server = http.createServer((req, res) => {
  const url = new URL(req.url, 'http://x');
  if (url.pathname === '/fixture.html') { res.writeHead(200, { 'Content-Type': 'text/html' }); res.end(fixture); return; }
  const file = path.join(root, url.pathname);
  if (!file.startsWith(root) || !fs.existsSync(file) || fs.statSync(file).isDirectory()) { res.writeHead(404); res.end(); return; }
  const send = () => { res.writeHead(200, { 'Content-Type': types[path.extname(file)] || 'application/octet-stream' }); res.end(fs.readFileSync(file)); };
  // The memory approval controls are a lazy chunk (inbox-page.js): a card shows without its buttons until it arrives. The server holds the chunk, so
  // every run has that gap and a read that does not wait fails each time, not only on a loaded machine. AIMEBU_TEST_CHUNK_DELAY_MS overrides the hold.
  if (url.pathname.endsWith('/memory-approval-controls.js')) setTimeout(send, Number(process.env.AIMEBU_TEST_CHUNK_DELAY_MS ?? 300)); else send();
});

const base = { project_id: 'p1', room_id: 'r1', rev: 1, state: 'open', can_decide: true };
const diskWatchRoom = 'room_01SYSTEMALERT0000000000';
const items = () => [
  { ...base, id: 'q1', kind: 'question', question: 'Which option should the team use?', options: ['Option A', 'Option B'], free_text: true },
  { ...base, id: 'ap1', kind: 'approval', question: 'Approve the proposed change?', proposed_answers: ['Approve', 'Revise'] },
  { ...base, id: 'ro1', kind: 'question', question: 'Only the owner answers this', options: ['Yes'], can_decide: false },
  { ...base, id: 'rec1', kind: 'recovery', turn_id: 't1', question: 'Agent needs recovery', evidence: 'Work may have partially completed.', withdraw_notes: 3, withdraw_rooms: 2, diagnostic_report: { status: 'clean', details: { checked: true, files: 3 } } },
  { ...base, id: 'rec2', kind: 'recovery', recovery_phase: 'quiescence_wait', question: 'Waiting for the old process to be confirmed gone', evidence: 'Still running.' },
  { ...base, id: 'rec4', kind: 'recovery', recovery_phase: 'broken_session', turn_id: 't4', question: 'The agent answered twice in a row with an empty answer' },
  { ...base, id: 'del2', kind: 'delivery_failed', recovery_phase: 'answer_held', held_reason: 'correction_unavailable', question: 'An agent reply could not be delivered.' },
  { ...base, id: 'rec3', kind: 'recovery', question: 'Recovery nobody here can decide', can_decide: false },
  { ...base, id: 'del1', kind: 'delivery_failed', question: 'An agent reply could not be delivered.', held_reason: 'room_closed', room_lifecycle: 'closed', candidate_preview: '{"messages":[{"body":"Hello there"}]}' },
  { ...base, id: 'bnd1', kind: 'approval', boundary_pending: true, boundary_machine: 'Remote', boundary_path: '/work', boundary_requester: 'lead', question: 'Approve agent on remote machine?' },
  { ...base, id: 'bnd2', kind: 'approval', boundary_pending: true, boundary_machine: 'Remote', boundary_path: '/work', boundary_requester: 'lead', question: 'Another request', can_decide: false },
  { id: 'ua1', project_id: '', room_id: '', kind: 'usage_alert', question: 'Codex session: 19.0% remaining', rev: 0, state: 'open' },
  { ...base, id: 'ul1', kind: 'usage_info', turn_id: 't_ul1', question: 'account pi: 2 agents paused by the provider limit; they continue on their own when it lifts.', options: ['Retry now', 'Abandon'], provider_limit_account: 'pi', provider_limit_agents: 2, provider_limit_reset_at: '2027-01-20T19:14:00Z' },
  { ...base, id: 'ul2', kind: 'usage_info', question: 'account codex: 1 agent paused by the provider limit; it continues on its own once fresh usage shows headroom.', options: ['Retry now', 'Abandon'], provider_limit_account: 'codex', provider_limit_agents: 1 },
  { id: 'q2', project_id: 'p2', room_id: 'r2', kind: 'question', question: 'In another room', options: ['Fine'], rev: 1, state: 'open', can_decide: true },
];

async function main() {
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  const origin = `http://127.0.0.1:${server.address().port}`;
  const browser = await puppeteer.launch({ executablePath: chromiumPath(), headless: true, args: ['--no-sandbox', '--disable-setuid-sandbox', '--disable-dev-shm-usage'] });
  const errors = [];
  // The fixture page's Inbox adapter over the controllable source. Mount, and again after a reload, use this one installer.
  const install = async ({ list, held = [], refresh = true, owner = true, usages = true, module, diskWatchRoom }) => {
    (await import('/js/api.js')).setSession({ csrf_token: 'token', id: 'usr_1', owner, admin: owner });
    const { Inbox } = await import(module);
    window.__items = list; window.__calls = []; window.__waiting = {}; window.__listeners = new Set(); window.__arrived = []; window.__jumps = []; window.__onItems = [];
    const wrap = (name, run) => (...args) => {
      window.__calls.push([name, ...args]);
      if (!held.includes(name)) return Promise.resolve(run(...args));
      return new Promise((resolve, reject) => { (window.__waiting[name] ||= []).push(() => Promise.resolve().then(() => run(...args)).then(resolve, reject)); });
    };
    window.__fail = {};
    const source = {
      list: wrap('list', async () => structuredClone(window.__items)),
      answer: wrap('answer', async (id, value) => { if (window.__fail.answer) throw Object.assign(new Error(window.__fail.answer), { code: window.__fail.code }); window.__items = window.__items.filter(item => item.id !== id); return {}; }),
      decision: wrap('decision', async (id) => { if (window.__fail.decision) throw Object.assign(new Error(window.__fail.decision), { code: window.__fail.code }); window.__items = window.__items.filter(item => item.id !== id); return {}; }),
      dismiss: wrap('dismiss', async (id) => { if (window.__fail.dismiss) throw new Error(window.__fail.dismiss); window.__items = window.__items.filter(item => item.id !== id); return {}; }),
      subscribe: listener => { window.__listeners.add(listener); return () => window.__listeners.delete(listener); },
    };
    window.__release = name => (window.__waiting[name] || []).shift()?.();
    const projects = new Map([['p1', { name: 'Alpha' }], ['p2', { name: 'Beta' }]]);
    const rooms = new Map([['r1', { id: 'r1', title: 'Fix login' }], ['r2', { id: 'r2', title: 'Docs' }], [diskWatchRoom, { id: diskWatchRoom, title: 'Disk Watch' }]]);
    window.__notices = [];
    const notifications = { arrived: (arrived, p, r) => window.__arrived.push(arrived.map(item => item.id)), notice: item => window.__notices.push(item.id) };
    window.__inbox = new Inbox(source, projects, rooms, item => window.__jumps.push(item.id), notifications, list => window.__onItems.push(list.map(item => item.id)));
    if (usages) window.__inbox.openUsages = () => window.__calls.push(['usages']);
    if (refresh) window.__first = window.__inbox.refresh({ notify: false });
  };
  // `held` names the source calls that wait for window.__release(name) (the oldest first); the list answers from window.__items.
  const mount = async ({ list = items(), held = [], refresh = true, owner = true, usages = true, query = '' } = {}) => {
    const page = await browser.newPage();
    page.on('pageerror', error => errors.push(error.message));
    page.on('console', message => { if (message.type() === 'error') errors.push(message.text()); });
    await gotoPage(page, `${origin}/fixture.html${query}`);
    await rootedEvaluate(page, install, { list, held, refresh, owner, usages, module: INBOX, diskWatchRoom });
    return page;
  };
  const settle = page => rootedEvaluate(page, () => new Promise(resolve => setTimeout(resolve, 80)));
  const cardCount = page => page.$$eval('.inbox-card', cards => cards.length);
  const calls = (page, name) => page.evaluate(name => window.__calls.filter(call => call[0] === name), name);
  const summary = page => page.$$eval('.inbox-card', cards => cards.map(card => ({ id: card.dataset.inboxId, kind: card.querySelector('small').textContent, kindClass: card.querySelector('small').className, question: card.querySelector('h3').textContent,
    buttons: [...card.querySelectorAll('button')].filter(b => !b.classList.contains('inbox-raw-toggle')).map(b => b.getAttribute('aria-label') || b.textContent), evidence: [...card.querySelectorAll('.inbox-evidence')].map(p => p.textContent),
    extra: [card.querySelector('.inbox-retry-warning')?.textContent ?? null, card.querySelector('details summary')?.textContent ?? null, card.querySelector('details pre')?.textContent ?? null, card.querySelector('.inbox-archived')?.textContent ?? null, /Read only/.test(card.textContent), !!card.querySelector('form.answer-other'), !!card.querySelector('.answer-controls')] })));
  const waitList = page => page.waitForFunction(() => document.querySelectorAll('.inbox-card').length > 0);
  try {
    // Nothing waiting: one calm line, a hidden count, and the toggle and the tab title say so; showing and hiding the view moves the chat aside.
    {
      const page = await mount({ list: [] });
      await page.evaluate(() => window.__first);
      assert.deepEqual(await page.evaluate(() => [document.querySelector('.inbox-empty').textContent, document.querySelector('#inbox-count').hidden, document.querySelector('#inbox-count').textContent, document.querySelector('#inbox-toggle').title, document.querySelector('#inbox-toggle').getAttribute('aria-label'), document.title, window.__onItems]),
        ['All caught up. When an agent needs you, its question, approval or recovery item lands here.', true, '0', 'Inbox', 'Inbox', 'aimebu', [[]]]);
      const idle = await page.evaluate(() => { const s = getComputedStyle(document.querySelector('#inbox-toggle')); return [s.borderTopColor, s.backgroundColor]; });
      await page.evaluate(() => window.__inbox.show());
      assert.deepEqual(await page.evaluate(() => [document.querySelector('#inbox-view').hidden, document.querySelector('.chat').hidden, document.querySelector('#app-view').classList.contains('inbox-open'), document.querySelector('#inbox-toggle').getAttribute('aria-pressed')]), [false, true, true, 'true'], 'the Inbox button is the marked one while the Inbox is open');
      // The pressed look rides a transition (v1's .btn-icon transitions everything over 0.15s); read it after the button's own transitions have settled.
      await settleColour(page, ['#inbox-toggle']);
      assert.notDeepEqual(await page.evaluate(() => { const s = getComputedStyle(document.querySelector('#inbox-toggle')); return [s.borderTopColor, s.backgroundColor]; }), idle, 'the open Inbox reads as pressed on the top-bar button (the accent edge and tint)');
      await page.evaluate(() => window.__inbox.hide());
      assert.equal(await page.evaluate(() => document.querySelector('#inbox-toggle').getAttribute('aria-pressed')), 'false', 'and not once it is closed');
      assert.deepEqual(await page.evaluate(() => [document.querySelector('#inbox-view').hidden, document.querySelector('.chat').hidden, document.querySelector('.sidebar').hidden, document.querySelector('#app-view').classList.contains('inbox-open')]), [true, false, false, false]);
      await page.close();
    }
    // An open attention item outside the home room (inbox_hidden) is not listed or counted either, but the chat gets it and keeps its controls.
    {
      const page = await mount({ list: [...items(), { ...base, id: 'hid1', kind: 'question', question: 'Asked in a task room', options: ['A', 'B'], state: 'open', inbox_hidden: true }] });
      await waitList(page);
      assert.deepEqual(await page.evaluate(() => [document.querySelectorAll('.inbox-card').length, document.querySelector('#inbox-count').textContent, window.__onItems.at(-1).includes('hid1'), !!document.querySelector('[data-inbox-id=hid1]')]),
        [items().length, String(items().length), true, false], 'a hidden attention item is not in the Inbox but is handed to the chat');
      await page.close();
    }
    // A superseded ask is out of the Inbox (no card, not counted) but still reaches the chat, which answers it there.
    {
      const page = await mount({ list: [...items(), { ...base, id: 'sup1', kind: 'question', question: 'A question a newer message overtook', options: ['A', 'B'], state: 'superseded' }] });
      await waitList(page);
      assert.deepEqual(await page.evaluate(() => [document.querySelectorAll('.inbox-card').length, document.querySelector('#inbox-count').textContent, document.querySelector('#inbox-count').hidden, window.__onItems.at(-1).includes('sup1'), !!document.querySelector('[data-inbox-id=sup1]')]),
        [items().length, String(items().length), false, true, false], 'a superseded ask is not in the Inbox but is handed to the chat');
      await page.close();
    }
    // A withdrawn question with structured choices (dismissed from the Inbox) stays answerable in the chat; the Inbox list, its count and its badge do not grow.
    {
      const page = await mount({ list: [...items(), { ...base, id: 'wd1', kind: 'question', question: 'Pick', proposed_answers: ['A', 'B'], options: [], state: 'withdrawn' }] });
      await waitList(page);
      assert.deepEqual(await page.evaluate(() => [document.querySelectorAll('.inbox-card').length, document.querySelector('#inbox-count').textContent, window.__onItems.at(-1).includes('wd1'), !!document.querySelector('[data-inbox-id=wd1]')]),
        [items().length, String(items().length), true, false], 'a withdrawn structured card is handed to the chat and is not in the Inbox list or its count');
      await page.close();
    }
    // A recovery card of a turn that failed before it did anything shows the sentence the harness gave, the raw output folded away behind a
    // toggle, Retry and Abandon only (nothing to resume), and a repeated failure says so in its question.
    {
      const sentence = 'Failed to authenticate: OAuth session expired · Please run /login';
      const raw = 'Process exited with code 1.\nClaude Code error result: {"type":"result","is_error":true,"result":"Failed to authenticate"}';
      const failed = { ...base, id: 'def1', kind: 'recovery', turn_id: 't9', definite_failure: true, result_text: sentence, evidence: raw,
        question: 'Same failure again — fix the cause first; doing the same thing will fail the same way. The turn failed before it did anything: ' + sentence };
      const page = await mount({ list: [failed] });
      await waitList(page);
      const card = await page.$eval('[data-inbox-id=def1]', node => ({ question: node.querySelector('h3').textContent, buttons: [...node.querySelectorAll('.inbox-decisions button')].map(b => b.textContent),
        evidence: [...node.querySelectorAll('.inbox-evidence')].map(p => p.textContent), summary: node.querySelector('details.inbox-details summary')?.textContent, raw: node.querySelector('details.inbox-details pre')?.textContent,
        label: node.querySelector('details.inbox-details small')?.textContent, open: node.querySelector('details.inbox-details')?.open, warning: node.querySelector('.inbox-retry-warning')?.textContent }));
      assert.match(card.question, /^Same failure again — fix the cause first/);
      assert.deepEqual(card.buttons, ['Retry', 'Abandon', 'Abandon and stop']);
      assert.deepEqual(card.evidence, [sentence], 'the card reads the harness sentence, not the raw JSON');
      assert.deepEqual([card.summary, card.label, card.open], ['Details', 'Raw output', false], 'the raw output is folded away under Details');
      assert.equal(card.raw, raw);
      assert.match(card.warning, /^Retry is safe: the turn failed before it did anything/);
      await page.close();
    }
    // A recovery card whose harness gave no sentence of its own, only a wall of output: one line made from it comes first, the decision is next, and the
    // output (all of it) is folded under Details, so Resume, Retry and Abandon are on screen without scrolling past it.
    {
      const wall = ['Process exited with code 1.', 'SessionEnd hook [node "${CLAUDE_PLUGIN_ROOT}/scripts/x.mjs"] failed: /bin/sh: node: command not found',
        'Codex error event: {"is_error":true,"result":"Failed to authenticate: OAuth session expired and could not be refreshed","type":"result","usage":{"input_tokens":0}}', 'x'.repeat(3000)].join('\n');
      const uncertain = { ...base, id: 'wall1', kind: 'recovery', turn_id: 't7', question: 'An agent turn has an uncertain outcome. Review the evidence before continuing.', evidence: wall };
      const page = await mount({ list: [uncertain] });
      await waitList(page);
      await page.setViewport({ width: 1280, height: 800 });
      await page.evaluate(() => window.__inbox.show()); // shown, so the layout is real
      const shown = await page.$eval('[data-inbox-id=wall1]', node => {
        const card = node.getBoundingClientRect(), details = node.querySelector('details.inbox-details'), summary = node.querySelector('.inbox-summary'), decisions = node.querySelector('.inbox-decisions');
        return { summary: summary.textContent, buttons: [...decisions.querySelectorAll('button')].map(b => b.textContent), open: details.open, label: details.querySelector('small').textContent, text: details.querySelector('pre').textContent,
          order: [summary, decisions, details].map(el => Math.round(el.getBoundingClientRect().top)), cardHeight: Math.round(card.height), decisionsBottom: Math.round(decisions.getBoundingClientRect().bottom - card.top) };
      });
      assert.equal(shown.summary, "The agent's process exited with code 1: Failed to authenticate: OAuth session expired and could not be refreshed");
      assert.deepEqual([shown.buttons, shown.open, shown.label], [['Resume', 'Retry', 'Abandon', 'Abandon and stop'], false, 'Output'], 'the decision is shown and the output is folded');
      assert.equal(shown.text, wall, 'and all of the output is behind Details');
      assert.deepEqual([...shown.order].sort((a, b) => a - b), shown.order, 'summary, then the decision, then Details');
      assert.ok(shown.decisionsBottom < 420 && shown.cardHeight < 520, `the decision is near the top of the card: its bottom edge is at ${shown.decisionsBottom}px of a card ${shown.cardHeight}px tall`);
      // Opening Details shows it.
      await page.click('[data-inbox-id=wall1] details.inbox-details summary');
      await page.waitForFunction(() => document.querySelector('[data-inbox-id=wall1] details.inbox-details')?.open === true, { timeout: 5000 });
      assert.equal(await page.$eval('[data-inbox-id=wall1] details.inbox-details pre', el => el.offsetParent !== null && el.getBoundingClientRect().height > 20), true);
      await page.close();
    }
    // The card previews a global note and opens Review; only its Reject control decides directly.
    {
      const noteItems = [{ ...base, id: 'note1', kind: 'approval', note_id: 'knw_1', question: 'zoe wrote a note for the shared agent notes, which every project\'s agents would read once approved: “use tabs”', options: ['Approve', 'Decline'] },
        { ...base, id: 'note2', kind: 'approval', note_id: 'knw_2', question: 'Another note', options: ['Approve', 'Decline'], can_decide: false }];
      const page = await mount({ list: noteItems });
      await waitList(page);
      await page.evaluate(() => { window.__reviewed = []; window.__inbox.store.openMemoryReview = id => window.__reviewed.push(id); });
      await page.waitForSelector('[data-inbox-id=note1] .btn-primary');
      await page.waitForSelector('[data-inbox-id=note1] .btn-danger');
      await page.waitForFunction(() => /An owner or admin must decide this note/.test(document.querySelector('[data-inbox-id=note2]')?.textContent ?? ''));
      const cards = await summary(page);
      const note = id => cards.find(card => card.id === id);
      assert.deepEqual([note('note1').kind, note('note1').buttons], ['Approval', ['Review', 'Reject']]);
      assert.match(await page.$eval('[data-inbox-id=note1] h3', el => el.textContent), /use tabs/);
      assert.deepEqual(note('note2').buttons, [], 'someone who may not decide it only reads it');
      assert.match(await page.$eval('[data-inbox-id=note2]', el => el.textContent), /An owner or admin must decide this note/);
      await page.$eval('[data-inbox-id=note1] .btn-primary', el => el.click());
      assert.deepEqual(await page.evaluate(() => window.__reviewed), ['knw_1']);
      assert.equal(await page.evaluate(() => window.__calls.filter(call => call[0] === 'decision').length), 0);
      await page.$eval('[data-inbox-id=note1] .btn-danger', el => el.click());
      await page.waitForFunction(() => !document.querySelector('[data-inbox-id=note1]'));
      assert.deepEqual(await page.evaluate(() => window.__calls.filter(call => call[0] === 'decision').at(-1).slice(1, 3)), ['note1', 'deny']);
      await page.close();
    }
    // Every kind of item, grouped by project and room, with its words, its decisions and what it says to someone who may not decide it.
    {
      const page = await mount();
      await waitList(page);
      assert.deepEqual(await page.$$eval('.inbox-group', groups => groups.map(group => group.querySelectorAll('.inbox-card').length)), [13, 1, 1]);
      assert.deepEqual(await page.evaluate(() => [document.querySelector('#inbox-count').textContent, document.querySelector('#inbox-count').hidden, document.querySelector('#inbox-toggle').title, document.title]), ['15', false, 'Inbox, 15 waiting', '(15) aimebu']);
      const cards = await summary(page);
      const by = id => cards.find(card => card.id === id);
      assert.deepEqual([by('q1').kind, by('q1').buttons, by('q1').extra[5]], ['Question', ['Open in room', 'Option A', 'Option B', 'Own answer…', 'Send answer', 'Dismiss'], true]);
      assert.deepEqual([by('ap1').kind, by('ap1').buttons, by('ap1').extra[6]], ['Approval', ['Open in room', 'Approve', 'Revise', 'Dismiss'], true]);
      assert.deepEqual([by('ro1').buttons, by('ro1').extra[4]], [['Open in room'], true]);
      assert.deepEqual([by('rec1').kind, by('rec1').buttons, by('rec1').evidence, by('rec1').extra.slice(0, 3)], ['Recovery', ['Open in room', 'Resume', 'Retry', 'Abandon', 'Abandon and stop'], ['Work may have partially completed.'],
        ['Resume may repeat an action if the diagnostic missed an effect. Retry repeats the task.', 'Details', 'status: clean\nchecked: Yes\nfiles: 3']]); // the diagnostic report is the first labelled text under Details
      assert.deepEqual([by('rec2').buttons, by('rec2').extra[0]], [['Open in room', 'Override', 'Abandon', 'Abandon and stop'], 'The old process may still be running. Override can overlap it and repeat an action.']);
      assert.deepEqual([by('rec4').buttons, by('del2').buttons], [['Open in room', 'Restart', 'Abandon', 'Abandon and stop'], ['Open in room', 'Retry', 'Abandon', 'Abandon and stop']], 'a broken session offers a fresh session, a held answer offers a retry');
      assert.deepEqual([by('rec4').extra[0], by('ul1').extra[0]], [null, null], 'a broken session restarts and a provider limit only resumes paused turns: neither card carries the resume warning');
      assert.deepEqual([by('rec3').buttons, by('rec3').evidence], [['Open in room'], ['No diagnostic report is available yet.', 'A project owner or operator must decide this recovery item.']]);
      assert.deepEqual([by('del1').kind, by('del1').kindClass, by('del1').buttons, by('del1').evidence, by('del1').extra[3]], ['Delivery failed', 'inbox-kind-error', ['Open in room', 'Dismiss'], ['The room was archived before this reply could be posted.', 'Hello there'], 'In archived room']);
      assert.equal(await page.$eval('[data-inbox-id=del1] .inbox-kind-error', el => getComputedStyle(el).color), await page.evaluate(() => { const probe = document.createElement('span'); probe.style.color = 'var(--red)'; document.body.appendChild(probe); const color = getComputedStyle(probe).color; probe.remove(); return color; }), 'a genuine delivery failure still shows the red kind label');
      assert.deepEqual([by('bnd1').buttons, by('bnd1').evidence], [['Approve', 'Deny'], ['Requested by lead · Machine Remote · Folder /work']]);
      assert.deepEqual([by('bnd2').buttons, by('bnd2').evidence], [[], ['Requested by lead · Machine Remote · Folder /work', 'The project owner must decide this request.']]);
      assert.deepEqual([by('ua1').kind, by('ua1').buttons], ['Usage alert', ['Open Usages', 'Dismiss usage alert']]);
      assert.deepEqual(await page.$eval('[data-inbox-id=ua1]', card => [...card.querySelectorAll('button')].map(b => b.textContent.trim()).filter(Boolean)), ['Open Usages', 'Dismiss'], 'Dismiss is a word, and the chart is marked as the state now, the headline being the one sent with the alert');
      assert.deepEqual([by('ul1').kind, by('ul1').buttons], ['Usage notice', ['Open in room', 'Retry now', 'Abandon']]);
      assert.deepEqual(by('ul1').evidence, ['They continue on their own at ' + await page.$eval('[data-inbox-id=ul1] time', el => el.textContent) + '.'], 'the card promises the held turns continue on their own, at the reset in the viewer\'s zone');
      assert.deepEqual(await page.$eval('[data-inbox-id=ul1] time', el => [el.getAttribute('dateTime'), el.getAttribute('data-time-tip') !== '']), ['2027-01-20T19:14:00Z', true]);
      assert.equal(await page.$eval('[data-inbox-id=ul1] time', el => { const at = new Date(el.getAttribute('dateTime')); return el.textContent === new Intl.DateTimeFormat(undefined, { hour: 'numeric', minute: '2-digit' }).format(at); }), true, 'the shown time is the viewer\'s local clock rendering of the payload instant');
      assert.deepEqual(by('ul2').evidence, [], 'no reset time in the payload: the card shows the server text, whose own continuation sentence keeps the promise on screen');
      assert.deepEqual([by('q2').buttons], [['Open in room', 'Fine', 'Dismiss']]);
      assert.deepEqual(await page.evaluate(() => window.__onItems.length), 1);
      await page.close();
      const guest = await mount({ owner: false, usages: false });
      await waitList(guest);
      assert.deepEqual((await summary(guest)).find(card => card.id === 'ua1').buttons, ['Dismiss usage alert'], 'only the owner is offered the Usages page');
      await guest.close();
    }
    // The card's header names the room once, who asked, and when; Dismiss sits at the end of the answer row.
    {
      const page = await mount({ list: [{ ...base, id: 'meta1', kind: 'question', question: 'Choose?', options: ['A'], requester_name: 'wren', created_at: new Date(Date.now() - 180000).toISOString() }, { ...base, id: 'meta2', kind: 'recovery', turn_id: 't', question: 'Needs recovery', evidence: 'x' }] });
      await waitList(page);
      await page.evaluate(() => window.__inbox.show());
      assert.deepEqual(await page.evaluate(() => [...document.querySelectorAll('.inbox-card-meta')].map(p => p.textContent)), ['Fix login · wren · 3m ago', 'Fix login'], 'the header names the room, who asked and when; an item the server raised names nobody');
      assert.notEqual(await page.$eval('[data-inbox-id=meta1] .inbox-card-meta time', el => el.getAttribute('data-time-tip')), '', 'the age carries the absolute time as a tooltip');
      assert.equal(await page.$eval('[data-inbox-id=meta1] .inbox-actions', row => { const dismiss = row.querySelector('.inbox-dismiss'); const answers = row.querySelector('.inbox-answer-host'); return !!dismiss && !!answers && dismiss.getBoundingClientRect().left > answers.getBoundingClientRect().left; }), true, 'Dismiss closes the row the answer controls open');
      await page.close();
    }
    // The title uses the body's inline Markdown rules and keeps code spans literal.
    {
      const page = await mount({ list: [{ ...base, id: 'markdown1', kind: 'question', question: '`__others/x/` **review**\nChoose a path', options: ['A'] }] });
      await waitList(page);
      await page.evaluate(() => window.__inbox.show());
      if (process.env.AIMEBU_SHOT_DIR) await page.screenshot({ path: path.join(process.env.AIMEBU_SHOT_DIR, 'after-inbox.png') });
      const details = await page.$eval('[data-inbox-id=markdown1]', card => {
        const title = card.querySelector('h3'), code = title.querySelector('code'), row = card.querySelector('.inbox-actions');
        const jump = row.querySelector('.inbox-jump'), choice = row.querySelector('.answer-controls .proposed-answer-btn:not(.answer-free-open)'), dismiss = row.querySelector('.inbox-dismiss');
        const boxes = [jump, choice, dismiss].map(node => node.getBoundingClientRect());
        return { title: title.textContent, code: code?.textContent, strong: title.querySelector('strong')?.textContent,
          boxes: boxes.map(box => ({ top: box.top, left: box.left, height: box.height })),
          sameRow: boxes.every(box => Math.abs(box.top - boxes[0].top) < 1 && Math.abs(box.height - boxes[0].height) < 1),
          order: boxes.every((box, index) => !index || box.left > boxes[index - 1].left),
          jumpDecoration: getComputedStyle(jump).textDecorationLine, dismissColor: getComputedStyle(dismiss).color,
          dismissBackground: getComputedStyle(dismiss).backgroundColor };
      });
      assert.deepEqual([details.title, details.code, details.strong], ['__others/x/ review', '__others/x/', 'review']);
      assert.equal(details.sameRow && details.order, true, `Open in room, the answer, and Dismiss share one aligned row: ${JSON.stringify(details.boxes)}`);
      assert.equal(details.jumpDecoration, 'none', 'Open in room is a button without link decoration');
      assert.equal(details.dismissBackground, 'rgba(0, 0, 0, 0)', 'Dismiss is a ghost button');
      await page.evaluate(() => document.documentElement.style.setProperty('--duration', '0ms'));
      for (const theme of ['', 'light', 'high-contrast-dark', 'high-contrast-light', 'red-dark', 'red-light', 'blue-dark', 'blue-light', 'green-dark', 'green-light']) {
        const ratio = await page.evaluate(theme => {
          if (theme) document.documentElement.dataset.theme = theme; else delete document.documentElement.dataset.theme;
          const button = document.querySelector('[data-inbox-id=markdown1] .inbox-dismiss');
          const color = getComputedStyle(button).color, background = getComputedStyle(button.closest('.inbox-card')).backgroundColor;
          const luminance = value => {
            const channels = value.match(/[\d.]+/g).slice(0, 3).map(Number).map(channel => channel / 255);
            const linear = channels.map(channel => channel <= .04045 ? channel / 12.92 : ((channel + .055) / 1.055) ** 2.4);
            return linear[0] * .2126 + linear[1] * .7152 + linear[2] * .0722;
          };
          const a = luminance(color), b = luminance(background);
          return (Math.max(a, b) + .05) / (Math.min(a, b) + .05);
        }, theme);
        assert.ok(ratio >= 4.5, `Dismiss text has 4.5:1 contrast in ${theme || 'dark'} (${ratio})`);
      }
      await page.close();
    }
    // An Inbox question has no entities table, so its #room_ ids cannot resolve; it keeps the raw tokens in both the
    // heading and the body instead of #unknown-room, which hides an id the reader could still use.
    {
      const rawRoom = '#room_01MISSING000000000000000000';
      const page = await mount({ list: [{ ...base, id: 'raw1', kind: 'question', question: `Heading ${rawRoom}\nBody ${rawRoom}`, options: ['A'] }] });
      await waitList(page);
      await page.evaluate(() => window.__inbox.show());
      const card = await page.$eval('[data-inbox-id=raw1]', node => {
        const title = node.querySelector('h3'), body = node.querySelector('.inbox-question-body');
        return { title: title.textContent, body: body.textContent, unknown: node.textContent.includes('#unknown-room'), plainRooms: node.querySelectorAll('.room-ref-plain').length };
      });
      assert.deepEqual(card, { title: `Heading ${rawRoom}`, body: `Body ${rawRoom}`, unknown: false, plainRooms: 0 }, 'an Inbox question keeps an unresolved #room_ token verbatim in its heading and body');
      await page.close();
    }
    // A seen request remains answerable until Dismiss closes it without an answer.
    {
      const page = await mount({ list: [{ ...base, id: 'seen1', kind: 'question', seen: true, question: 'Choose?', options: ['A'], can_decide: true }] });
      await waitList(page);
      assert.equal(await page.$eval('[data-inbox-id=seen1] .answer-controls .proposed-answer-btn:not(.answer-free-open)', node => node.disabled), false);
      await page.$eval('[data-inbox-id=seen1] .inbox-dismiss', node => node.click());
      await page.waitForFunction(() => !document.querySelector('[data-inbox-id=seen1]'));
      assert.deepEqual(await page.evaluate(() => window.__calls.filter(call => call[0] === 'dismiss' || call[0] === 'answer').map(call => call[0])), ['dismiss']);
      await page.close();
    }
    // A send the store refuses (the item is already pending) answers false, never undefined: the controls treat only
    // true as sent, so a refused send makes no second request, re-enables the controls under the fallback copy and, for
    // Open Questions, keeps the dialog open with the draft instead of closing it as if the answers were sent.
    {
      const page = await mount({ held: ['answer'] });
      // A second controls instance for the same item over the same store: the chat's option click in the real app.
      await rootedEvaluate(page, async () => {
        const { AnswerControls } = await import('/js/components/answer-controls.js');
        const { html, render } = await import('/js/ui.js');
        const host = document.createElement('div'); host.id = 'stray-controls'; document.body.append(host);
        render(html`<${AnswerControls} item=${window.__items[0]} submit=${value => window.__inbox.store.answer(window.__items[0], value)} freeAnswer />`, host);
      });
      await waitList(page);
      await page.$eval('[data-inbox-id=q1] .answer-controls .proposed-answer-btn:not(.answer-free-open)', node => node.click());
      await page.waitForFunction(() => window.__calls.filter(call => call[0] === 'answer').length === 1);
      assert.equal(await page.evaluate(() => [...window.__inbox.store.pending.peek()].includes('q1')), true, 'the held answer keeps the item pending');
      assert.equal(await page.evaluate(() => window.__inbox.store.answer(window.__items[0], 'Option B')), false, 'a refused send answers false');
      assert.equal(await page.evaluate(() => window.__calls.filter(call => call[0] === 'answer').length), 1, 'a refused send makes no second request');
      await page.$eval('#stray-controls .proposed-answer-btn:not(.answer-free-open)', node => node.click());
      await page.waitForFunction(() => document.querySelector('#stray-controls .answer-error')?.textContent === 'Could not send answer');
      assert.equal(await page.evaluate(() => document.querySelector('#stray-controls .proposed-answer-btn:not(.answer-free-open)').disabled), false, 'the refused send re-enables the controls that sent it');
      assert.equal(await page.evaluate(() => [...window.__inbox.store.pending.peek()].includes('q1')), true, 'the first answer stays pending through a refused send');
      // The first request rejects: its own controls re-enable with the failure, the refused one stays enabled.
      await page.evaluate(() => { window.__fail.answer = 'No'; window.__release('answer'); });
      await page.waitForFunction(() => document.querySelector('#inbox-error')?.textContent === 'No');
      assert.equal(await page.$eval('[data-inbox-id=q1] .answer-controls .proposed-answer-btn:not(.answer-free-open)', node => node.disabled), false, 'the failed first answer re-enables its controls too');
      await page.close();
    }
    // The same refusal through Open Questions keeps the dialog open with the draft: the refused send answers false, so
    // the review step shows the fallback copy and keeps every answer instead of closing as if the answers were sent.
    {
      const oq = { ...base, id: 'oq1', kind: 'question', question: 'Two questions', open_questions: [{ question: 'Database?', options: ['postgres', 'sqlite'] }, { question: 'Cache?', options: ['redis', 'memcached'] }] };
      const page = await mount({ list: [oq], held: ['answer'] });
      await rootedEvaluate(page, async () => {
        const { AnswerControls } = await import('/js/components/answer-controls.js');
        const { html, render } = await import('/js/ui.js');
        const host = document.createElement('div'); host.id = 'stray-oq'; document.body.append(host);
        render(html`<${AnswerControls} item=${window.__items[0]} submit=${value => window.__inbox.store.answer(window.__items[0], value)} />`, host);
      });
      await waitList(page);
      // The first answer is held straight through the store, so the item is pending before the dialog sends.
      await page.evaluate(() => { window.__inbox.store.answer(window.__items[0], 'x'); });
      await page.waitForFunction(() => [...window.__inbox.store.pending.peek()].includes('oq1'));
      await page.$eval('#stray-oq .open-questions-open', node => node.click());
      await page.waitForSelector('.open-questions-dialog');
      await page.evaluate(() => document.querySelectorAll('.open-questions-dialog fieldset')[0].querySelector('label input').click());
      await page.evaluate(() => document.querySelectorAll('.open-questions-dialog fieldset')[1].querySelector('label input').click());
      await page.waitForFunction(() => !document.querySelector('.open-questions-dialog .open-questions-send').hidden);
      await page.$eval('.open-questions-dialog .open-questions-send', node => node.click());
      await page.waitForFunction(() => document.querySelector('.open-questions-dialog .answer-error')?.textContent === 'Could not send answers');
      assert.equal(await page.evaluate(() => window.__calls.filter(call => call[0] === 'answer').length), 1, 'the refused Open Questions send makes no request');
      assert.equal(await page.evaluate(() => !!document.querySelector('.open-questions-dialog')), true, 'the dialog stays open');
      const review = await page.$$eval('.open-questions-dialog .open-questions-review li', nodes => nodes.map(node => node.textContent));
      assert.equal(review.length === 2 && review[0].includes('Database?') && review[0].includes('postgres') && review[1].includes('Cache?') && review[1].includes('redis'), true, 'the draft is kept');
      await page.close();
    }
    // A successful dismissal releases the item's pending flag and its cached idempotency key before the refresh, so a
    // held or failed refresh leaves neither a locked row nor a stale key behind (the failed answer cached the key).
    {
      const page = await mount({ held: ['answer', 'dismiss', 'list'] });
      await page.evaluate(() => window.__release('list'));
      await waitList(page);
      await page.$eval('[data-inbox-id=q1] .answer-controls .proposed-answer-btn:not(.answer-free-open)', node => node.click());
      await page.waitForFunction(() => window.__calls.filter(call => call[0] === 'answer').length === 1);
      await page.evaluate(() => { window.__fail.answer = 'No'; window.__release('answer'); });
      await page.waitForFunction(() => document.querySelector('#inbox-error')?.textContent === 'No');
      assert.equal(await page.evaluate(() => window.__inbox.store.keys.size), 1, 'the failed answer cached its idempotency key');
      await page.$eval('[data-inbox-id=q1] .inbox-dismiss', node => node.click());
      await page.waitForFunction(() => window.__calls.filter(call => call[0] === 'dismiss').length === 1);
      assert.equal(await page.evaluate(() => [...window.__inbox.store.pending.peek()].includes('q1')), true, 'the held dismissal keeps the item pending');
      await page.evaluate(() => window.__release('dismiss'));
      await page.waitForFunction(() => ![...window.__inbox.store.pending.peek()].includes('q1'));
      assert.equal(await page.evaluate(() => !!document.querySelector('[data-inbox-id=q1]')), true, 'the refresh is still held and the row is still there');
      assert.equal(await page.evaluate(() => window.__inbox.store.keys.size), 0, 'the cached key went with the dismissal');
      await page.evaluate(() => window.__release('list'));
      await page.waitForFunction(() => !document.querySelector('[data-inbox-id=q1]'));
      await page.close();
    }
    // The raw record is behind a switch; "View in room" jumps; "Open Usages" opens it.
    {
      const page = await mount();
      await waitList(page);
      assert.deepEqual(await page.$eval('[data-inbox-id=q1] .inbox-raw-toggle', el => [el.getAttribute('aria-expanded'), el.title, document.querySelector('[data-inbox-id=q1] .inbox-raw').hidden]), ['false', 'Open debug inspector', true]);
      await page.$eval('[data-inbox-id=q1] .inbox-raw-toggle', el => el.click());
      assert.deepEqual(await page.$eval('[data-inbox-id=q1] .inbox-raw-toggle', el => [el.getAttribute('aria-expanded'), JSON.parse(document.querySelector('[data-inbox-id=q1] .inbox-raw').textContent).id, document.querySelector('[data-inbox-id=q1] .inbox-raw').hidden]), ['true', 'q1', false]);
      await page.$eval('[data-inbox-id=q1] .inbox-jump', el => el.click());
      await page.$eval('[data-inbox-id=ua1] .btn-primary', el => el.click());
      assert.deepEqual(await page.evaluate(() => [window.__jumps, window.__calls.filter(call => call[0] === 'usages').length]), [['q1'], 1]);
      await page.close();
    }
    // A usage alert card draws its window's chart (the Usages panel's own block): the bar, the numbers and, for a pace alert, the runs-out line. A card
    // whose provider has no data draws no chart and no error, and the chart follows the usage data when it changes.
    {
      const alert = (id, provider, profile, window) => ({ id, project_id: '', room_id: '', kind: 'usage_alert', question: `${provider} · ${profile} · ${window}: projected to run out; 98.0% remaining.`, provider, profile, window, rev: 0, state: 'open' });
      const page = await mount({ list: [alert('uc1', 'codex', 'main', 'session'), alert('uc2', 'mistral', 'local', 'local'), { ...alert('uc3', 'codex', 'main', 'weekly'), window: 'weekly' }, alert('uc4', 'claude-code', 'work', 'session'), alert('uc5', 'mistral', 'local', 'session')] });
      await page.evaluate(() => {
        const now = new Date().toISOString();
        window.__usage = { settings: { percent_display: 'remaining', refresh_interval_sec: 300 }, providers: [
          { provider_name: 'codex', profiles: [{ profile_name: 'main', last_refresh_at: now,
            windows: [{ key: 'session', percent_used: 40, reset_at: new Date(Date.now() + 3 * 3600e3).toISOString(), pace: { state: 'deficit', delta_percent: 20, expected_percent: 20, eta_seconds: 3600 } }] }] },
          { provider_name: 'claude-code', profiles: [{ profile_name: 'work', last_refresh_at: now, windows: [{ key: 'session', percent_used: 30 }] }] },
          { provider_name: 'mistral', profiles: [{ profile_name: 'local', last_refresh_at: now, windows: [{ key: 'session', percent_used: 20 }] }] },
        ] };
        window.__inbox.setUsageList(async () => structuredClone(window.__usage));
        return window.__inbox.refresh({ notify: false });
      });
      await page.waitForSelector('[data-inbox-id=uc1] .inbox-usage-chart .usages-progress');
      assert.match(await page.$eval('[data-inbox-id=uc1] .inbox-usage-now', node => node.textContent), /^Now/, 'the chart is marked as the state now; the headline is the one sent with the alert');
      assert.deepEqual(await page.$eval('[data-inbox-id=uc1] .inbox-usage-chart', node => [node.querySelector('.usages-window-meta strong').textContent, /Runs out in/.test(node.querySelector('.usages-pace-text')?.textContent || '')]), ['60% left', true]);
      assert.deepEqual(await page.$$eval('[data-inbox-id="uc1"] .inbox-usage-chart, [data-inbox-id="uc4"] .inbox-usage-chart, [data-inbox-id="uc5"] .inbox-usage-chart', nodes => nodes.map(node => {
        const fill = getComputedStyle(node.querySelector('.usages-progress span')).backgroundColor;
        const track = getComputedStyle(node.querySelector('.usages-progress')).backgroundColor;
        const card = getComputedStyle(node.closest('.inbox-card')).backgroundColor;
        const accent = getComputedStyle(node.closest('.inbox-card').querySelector('small')).color;
        return [node.dataset.provider, fill, track !== card, fill === accent];
      })), [['codex', 'rgb(91, 186, 196)', true, false], ['claude-code', 'rgb(219, 139, 112)', true, false], ['mistral', 'rgb(88, 166, 255)', true, true]], 'provider fill, default fill and visible track');
      assert.deepEqual(await page.$$eval('[data-inbox-id=uc2] .inbox-usage-chart, [data-inbox-id=uc3] .inbox-usage-chart', nodes => nodes.length), 0, 'no data for the window: no chart');
      assert.deepEqual(await page.$$eval('.error:not(:empty)', nodes => nodes.length), 0, 'a missing chart is not an error');
      await page.evaluate(() => { window.__usage.providers[0].profiles[0].windows[0].percent_used = 70; return window.__inbox.usagesChanged(); });
      await page.waitForFunction(() => document.querySelector('[data-inbox-id=uc1] .usages-window-meta strong')?.textContent === '30% left');
      await page.evaluate(() => { window.__usage.providers[0].profiles[0].last_refresh_at = new Date(Date.now() - 3600e3).toISOString(); return window.__inbox.usagesChanged(); });
      await page.waitForSelector('[data-inbox-id=uc1] .inbox-usage-chart.is-stale');
      assert.equal(await page.$eval('[data-inbox-id=uc1] .inbox-usage-chart', node => getComputedStyle(node.querySelector('.usages-progress span')).backgroundColor === getComputedStyle(node.querySelector('.usages-window-meta strong')).color), true, 'stale fill stays muted');
      await page.close();
    }
    // A usage read that began while an alert was still up loses to the alert's removal: the no-alert read bumps the ticket, so the
    // late snapshot cannot land after the last alert is gone (the next alert would draw it as the state now).
    {
      const alert = { id: 'ua_late', project_id: '', room_id: '', kind: 'usage_alert', question: 'Codex · main · session: 19.0% remaining.', provider: 'codex', profile: 'main', window: 'session', rev: 0, state: 'open' };
      const page = await mount({ list: [alert], refresh: false });
      await page.evaluate(() => {
        window.__lateUsage = new Promise(resolve => { window.__releaseLateUsage = resolve; });
        window.__inbox.setUsageList(() => window.__lateUsage);
        window.__lateStore = window.__inbox.store;
        window.__lateRead = window.__lateStore.loadUsages([alert]);
        window.__lateClear = window.__lateStore.loadUsages([]);
      });
      await page.evaluate(() => window.__releaseLateUsage({ providers: [{ provider_name: 'codex', profiles: [{ profile_name: 'main', windows: [{ key: 'session', percent_used: 40 }] }] }] }));
      await page.evaluate(() => Promise.all([window.__lateRead, window.__lateClear]));
      assert.equal(await page.evaluate(() => window.__lateStore.usages.value), null, 'the read of the list that still had the alert loses to its removal');
      await page.close();
    }
    // A new list keeps the cards that did not change (the same nodes, what was typed in them), replaces a changed one, drops a gone one and
    // its group, and tells the notifier only about what is new.
    {
      const page = await mount();
      await waitList(page);
      await page.evaluate(() => { document.querySelector('[data-inbox-id=q1] .answer-other textarea').value = 'half an answer'; window.__marked = [...document.querySelectorAll('.inbox-card')]; window.__marked.forEach(card => { card.__marked = true; }); });
      await page.evaluate(() => { window.__items = window.__items.filter(item => item.id !== 'q2').map(item => (item.id === 'rec1' ? { ...item, rev: 2 } : item)); window.__items.push({ project_id: 'p1', room_id: 'r1', id: 'new1', kind: 'question', question: 'Brand new', options: ['Ok'], rev: 1, state: 'open', can_decide: true }); return window.__inbox.refresh(); });
      assert.deepEqual(await page.evaluate(() => ({ kept: ['q1', 'ap1', 'ro1'].every(id => document.querySelector(`[data-inbox-id=${id}]`).__marked), typed: document.querySelector('[data-inbox-id=q1] .answer-other textarea').value, replaced: !document.querySelector('[data-inbox-id=rec1]').__marked,
        gone: !document.querySelector('[data-inbox-id=q2]'), groups: [...document.querySelectorAll('.inbox-group')].map(g => g.querySelectorAll('.inbox-card').length), arrived: window.__arrived, count: document.querySelector('#inbox-count').textContent })),
        { kept: true, typed: 'half an answer', replaced: true, gone: true, groups: [14, 1], arrived: [['new1']], count: '15' });
      await page.close();
    }
    // The resolved event from an agent withdrawal removes its open ask without a page reload.
    {
      const page = await mount({ list: [{ ...base, id: 'withdrawn-ask', kind: 'question', question: 'Choose?', options: ['A'] }] });
      await page.waitForSelector('[data-inbox-id="withdrawn-ask"]');
      await page.evaluate(() => {
        window.__items = [];
        for (const listener of window.__listeners) listener({ kind: 'inbox_item_resolved', payload: { inbox_item_id: 'withdrawn-ask' } });
      });
      await page.waitForFunction(() => !document.querySelector('[data-inbox-id="withdrawn-ask"]'));
      assert.deepEqual(await page.evaluate(() => [document.querySelector('#inbox-count').hidden, document.querySelector('.inbox-empty')?.textContent]), [true, 'All caught up. When an agent needs you, its question, approval or recovery item lands here.']);
      await page.close();
    }
    // A low-disk system alert is a read-only card: the alert text goes through the entity-ref registry, there are no answer or dismiss
    // controls, and the row leaves the Inbox when the server resolves it, like any other open entry.
    {
      const alert = { ...base, id: 'sa1', room_id: diskWatchRoom, kind: 'system_alert', subtype: 'disk_space_low', can_decide: false,
        question: `Low disk space on ${diskWatchRoom}\nFree space from the Health page, see #42.` };
      const page = await mount({ list: [alert] });
      await page.waitForSelector('[data-inbox-id="sa1"]');
      const card = await page.$eval('[data-inbox-id="sa1"]', node => ({
        kind: node.querySelector('small').textContent,
        meta: node.querySelector('.inbox-card-meta').textContent,
        title: node.querySelector('h3').textContent,
        roomRef: [node.querySelector('h3 .room-ref')?.textContent, node.querySelector('h3 .room-ref')?.getAttribute('href')],
        msgRef: [node.querySelector('.inbox-question-body .msg-ref')?.textContent, node.querySelector('.inbox-question-body .msg-ref')?.getAttribute('href')],
        buttons: [...node.querySelectorAll('button')].filter(b => !b.classList.contains('inbox-raw-toggle')).map(b => b.getAttribute('aria-label') || b.textContent),
        evidence: node.querySelector('.inbox-evidence')?.textContent,
        subtype: node.querySelector('.inbox-evidence')?.dataset.subtype,
        controls: !!node.querySelector('.answer-controls, .inbox-decisions, .inbox-dismiss, .inbox-actions, form'),
        readOnly: /Read only/.test(node.textContent),
      }));
      assert.deepEqual(card, {
        kind: 'System alert',
        meta: 'Disk Watch',
        title: 'Low disk space on Disk Watch',
        roomRef: ['Disk Watch', `#${diskWatchRoom}`],
        msgRef: ['#42', '#42'],
        buttons: ['Open in room'],
        evidence: 'Read only. This alert clears on its own when disk space recovers.',
        subtype: 'disk_space_low',
        controls: false,
        readOnly: true,
      }, 'the system alert is read-only, resolves entity references in its text, and offers no answer controls');
      await page.evaluate(() => window.__inbox.show());
      if (process.env.AIMEBU_SHOT_DIR) await page.screenshot({ path: path.join(process.env.AIMEBU_SHOT_DIR, 'system-alert-inbox.png') });
      await page.evaluate(() => {
        window.__items = [];
        for (const listener of window.__listeners) listener({ kind: 'inbox_item_resolved', payload: { inbox_item_id: 'sa1' } });
      });
      await page.waitForFunction(() => !document.querySelector('[data-inbox-id="sa1"]'));
      assert.deepEqual(await page.evaluate(() => [document.querySelector('#inbox-count').hidden, document.querySelector('.inbox-empty')?.textContent]),
        [true, 'All caught up. When an agent needs you, its question, approval or recovery item lands here.'], 'a resolved system alert leaves the Inbox like any other open row');
      await page.close();
    }
    // A system alert with no subtype or an unknown one uses the generic read-only note and keeps any subtype it was given on the card.
    {
      const page = await mount({ list: [
        { ...base, id: 'sa_missing', kind: 'system_alert', can_decide: false, question: 'A system alert without a subtype.' },
        { ...base, id: 'sa_unknown', kind: 'system_alert', subtype: 'temperature_high', can_decide: false, question: 'A system alert with an unknown subtype.' },
      ] });
      await page.waitForSelector('[data-inbox-id="sa_unknown"]');
      const cards = await page.$$eval('[data-inbox-id^="sa_"]', nodes => nodes.map(node => ({
        id: node.dataset.inboxId,
        kind: node.querySelector('small').textContent,
        evidence: node.querySelector('.inbox-evidence')?.textContent,
        subtype: node.querySelector('.inbox-evidence')?.dataset.subtype,
        buttons: [...node.querySelectorAll('button')].filter(b => !b.classList.contains('inbox-raw-toggle')).map(b => b.getAttribute('aria-label') || b.textContent),
        controls: !!node.querySelector('.answer-controls, .inbox-decisions, .inbox-dismiss, .inbox-actions, form'),
        readOnly: /Read only/.test(node.textContent),
      })));
      assert.deepEqual(cards, [
        { id: 'sa_missing', kind: 'System alert', evidence: 'Read only. This alert clears on its own when the condition does.', subtype: '', buttons: ['Open in room'], controls: false, readOnly: true },
        { id: 'sa_unknown', kind: 'System alert', evidence: 'Read only. This alert clears on its own when the condition does.', subtype: 'temperature_high', buttons: ['Open in room'], controls: false, readOnly: true },
      ], 'missing and unknown system-alert subtypes fall back to the generic read-only note');
      await page.close();
    }
    // A usage reset notice is never an Inbox card nor counted: a notice already there on the first read stays quiet, a new one is shown once
    // (the notifier's toast), and a later read of the same notice does not repeat it.
    {
      const notice = id => ({ id, project_id: '', room_id: '', kind: 'usage_notice', question: 'Codex · work · session: the window reset; a fresh allowance is available.', rev: 0, state: 'notice' });
      const page = await mount({ list: [...items(), notice('un_old')] });
      await waitList(page);
      await page.evaluate(() => window.__first);
      const count = await page.$eval('#inbox-count', el => el.textContent);
      await page.evaluate(item => { window.__items.push(item); return window.__inbox.refresh(); }, notice('un_new'));
      await page.evaluate(() => window.__inbox.refresh());
      assert.deepEqual(await page.evaluate(() => ({ cards: ['un_old', 'un_new'].filter(id => document.querySelector(`[data-inbox-id=${id}]`)), notices: window.__notices, arrived: window.__arrived, count: document.querySelector('#inbox-count').textContent })),
        { cards: [], notices: ['un_new'], arrived: [[], []], count }, 'a notice is a toast, never an Inbox card or count');
      assert.equal(count, String(items().length), 'the count leaves the notice out');
      await page.close();
    }
    // A silent read (a reconnect resync or a snapshot_required refresh) must not consume a notice it had not shown: a notice first seen
    // there is still toasted by the next notifying read.
    {
      const notice = id => ({ id, project_id: '', room_id: '', kind: 'usage_notice', question: 'Codex · work · session: the window reset; a fresh allowance is available.', rev: 0, state: 'notice' });
      const page = await mount({ list: [...items(), notice('un_old')] });
      await waitList(page);
      await page.evaluate(() => window.__first);
      await page.evaluate(item => { window.__items.push(item); return window.__inbox.refresh({ notify: false }); }, notice('un_new'));
      await page.evaluate(() => window.__inbox.refresh());
      assert.deepEqual(await page.evaluate(() => window.__notices), ['un_new'], 'a notice first seen in a silent refresh is still shown by the next notifying read');
      await page.close();
    }
    // A usage alert is announced once by its server-stable ID, not by whether it was in the previous Inbox snapshot: a guard hiding it
    // and releasing it, a silent refresh or a reload while it is hidden stays quiet. A different ID (an escalation, another account or
    // a reset cycle) still announces once, and two alerts with identical wording are two alerts, never deduplicated by display text.
    {
      const alert = (digit, question = 'Codex · work · session: 19.0% remaining') => ({ id: `usage_alert_${digit.repeat(24)}`, project_id: '', room_id: '', kind: 'usage_alert', question, rev: 0, state: 'open' });
      const a = alert('a'), b = alert('b'), c = alert('c');
      const arrived = page => page.evaluate(() => window.__arrived.flat());
      const cards = page => page.$$eval('.inbox-card', entries => entries.map(card => card.dataset.inboxId));
      const page = await mount({ list: [a] }); // the app's startup read is silent
      await page.waitForSelector(`[data-inbox-id="${a.id}"]`);
      assert.deepEqual({ cards: await cards(page), arrived: await arrived(page) }, { cards: [a.id], arrived: [] }, 'a silent initial load shows a usage alert without announcing it');
      await page.evaluate(() => { window.__items = []; return window.__inbox.refresh(); }); // an active guard hides the alert
      await page.evaluate(item => { window.__items = [item]; return window.__inbox.refresh(); }, a); // the guard releases it, same ID
      await page.waitForSelector(`[data-inbox-id="${a.id}"]`);
      assert.deepEqual({ cards: await cards(page), arrived: await arrived(page) }, { cards: [a.id], arrived: [] }, 'repeated same-ID disappearance and reappearance does not replay the alert');
      await page.evaluate(item => { window.__items = [{ ...item, question: 'Codex · work · session: 18.0% remaining' }]; return window.__inbox.refresh(); }, a);
      assert.deepEqual(await arrived(page), [], 'rewording the same usage alert does not announce it again');
      await page.evaluate(() => { window.__items = []; return window.__inbox.refresh(); });
      await page.evaluate(item => { window.__items = [item]; return window.__inbox.refresh(); }, b);
      assert.deepEqual(await arrived(page), [b.id], 'a distinct usage alert ID is announced once');
      await page.evaluate(() => window.__inbox.refresh());
      assert.deepEqual(await arrived(page), [b.id], 'and not again on the next identical read');
      await page.evaluate(() => { window.__items = []; return window.__inbox.refresh(); });
      await page.evaluate(({ next, text }) => { window.__items = [{ ...next, question: text }]; return window.__inbox.refresh(); }, { next: c, text: b.question });
      assert.deepEqual(await arrived(page), [b.id, c.id], 'a new ID with the same wording (escalation or reset cycle) announces once');
      await page.close();
    }
    // A silent refresh records usage-alert IDs too: a later notifying read does not announce one already present during a silent read,
    // while a genuinely new ID on a first notifying read is not swallowed by the missing previous snapshot.
    {
      const alert = (digit, question = 'Codex · work · session: 19.0% remaining') => ({ id: `usage_alert_${digit.repeat(24)}`, project_id: '', room_id: '', kind: 'usage_alert', question, rev: 0, state: 'open' });
      const a = alert('d'), b = alert('e');
      const page = await mount({ list: [], refresh: false });
      await page.evaluate(item => { window.__items = [item]; return window.__inbox.refresh({ notify: false }); }, a);
      await page.evaluate(() => { window.__items = []; return window.__inbox.refresh({ notify: false }); });
      await page.evaluate(item => { window.__items = [item]; return window.__inbox.refresh(); }, a);
      assert.deepEqual(await page.evaluate(() => window.__arrived.flat()), [], 'a silent refresh records the usage alert ID');
      await page.close();
      const first = await mount({ list: [b], refresh: false });
      await first.evaluate(() => window.__inbox.refresh());
      await first.evaluate(() => window.__inbox.refresh());
      assert.deepEqual(await first.evaluate(() => window.__arrived.flat()), [b.id], 'a first notifying read announces a usage alert once');
      await first.close();
    }
    // A reload while the alert is hidden keeps the tab's seen ID: the guard's release after the reload does not replay its notification.
    {
      const a = { id: `usage_alert_${'7'.repeat(24)}`, project_id: '', room_id: '', kind: 'usage_alert', question: 'Codex · work · session: 19.0% remaining', rev: 0, state: 'open' };
      const page = await mount({ list: [a], refresh: false });
      await page.evaluate(() => window.__inbox.refresh({ notify: false }));
      await gotoPage(page, `${origin}/fixture.html`);
      await rootedEvaluate(page, install, { list: [], refresh: false, module: INBOX });
      await page.evaluate(() => window.__inbox.refresh({ notify: false }));
      await page.evaluate(item => { window.__items = [item]; return window.__inbox.refresh(); }, a);
      assert.deepEqual(await page.evaluate(() => window.__arrived.flat()), [], 'a reload while hidden does not replay the usage alert when it reappears');
      await page.close();
    }
    // Dismissing a usage alert closes it without a second announcement; its replacement reset-cycle ID announces once.
    {
      const a = { id: `usage_alert_${'f'.repeat(24)}`, project_id: '', room_id: '', kind: 'usage_alert', question: 'Codex · work · session: 19.0% remaining', rev: 0, state: 'open' };
      const next = { ...a, id: `usage_alert_${'0'.repeat(24)}`, question: 'Codex · work · session: 20.0% remaining' };
      const page = await mount({ list: [a], refresh: false });
      await page.evaluate(() => window.__inbox.refresh({ notify: false }));
      await page.waitForSelector(`[data-inbox-id="${a.id}"] button[aria-label="Dismiss usage alert"]`);
      await page.$eval(`[data-inbox-id="${a.id}"] button[aria-label="Dismiss usage alert"]`, el => el.click());
      await page.waitForFunction(id => !document.querySelector(`[data-inbox-id="${id}"]`), {}, a.id);
      assert.deepEqual(await page.evaluate(() => ({ cards: document.querySelectorAll('.inbox-card').length, arrived: window.__arrived.flat(), dismiss: window.__calls.filter(call => call[0] === 'dismiss').map(call => call[1]) })),
        { cards: 0, arrived: [], dismiss: [a.id] }, 'dismissal sends no usage-alert notification');
      await page.evaluate(item => { window.__items = [item]; return window.__inbox.refresh(); }, next);
      assert.deepEqual(await page.evaluate(() => window.__arrived.flat()), [next.id], 'a reset cycle with a new ID announces once');
      await page.close();
    }
    // Seen usage alert IDs are kept per tab, per user and per server: another tab is not silenced, another user on this origin starts
    // fresh, and the stored list is bounded to the newest 100 IDs.
    {
      const a = { id: `usage_alert_${'8'.repeat(24)}`, project_id: '', room_id: '', kind: 'usage_alert', question: 'Codex · work · session: 19.0% remaining', rev: 0, state: 'open' };
      const tab = await mount({ list: [a], refresh: false });
      await tab.evaluate(() => window.__inbox.refresh({ notify: false }));
      const stored = await tab.evaluate(() => Object.keys(sessionStorage).filter(key => key.startsWith('aimebu2:usage-alert-seen:')).map(key => [key, sessionStorage.getItem(key)]));
      assert.equal(stored.length, 1, 'one seen list is stored for this user and server');
      assert.ok(stored[0][0].includes('usr_1') && stored[0][0].includes(encodeURIComponent(origin)), 'its key names the user and the server origin');
      assert.ok(JSON.parse(stored[0][1]).includes(a.id), 'its value names the seen ID');
      const otherTab = await mount({ list: [a], refresh: false });
      await otherTab.evaluate(() => window.__inbox.refresh());
      assert.deepEqual(await otherTab.evaluate(() => window.__arrived.flat()), [a.id], 'another tab is not silenced by the first tab’s seen list');
      await otherTab.close();
      await rootedEvaluate(tab, async item => {
        const { setSession } = await import('/js/api.js');
        setSession({ csrf_token: 'token2', id: 'usr_2', owner: true, admin: true });
        window.__inbox.reset();
        window.__items = [item];
        return window.__inbox.refresh();
      }, a);
      assert.deepEqual(await tab.evaluate(() => window.__arrived.flat()), [a.id], 'another user on this origin is not silenced');
      await tab.close();
      const many = Array.from({ length: 105 }, (_, index) => ({ ...a, id: `usage_alert_${String(index).padStart(24, '0')}`, question: `Alert ${index}` }));
      const bounded = await mount({ list: many, refresh: false });
      await bounded.evaluate(() => window.__inbox.refresh({ notify: false }));
      const list = await bounded.evaluate(() => {
        const entries = Object.keys(sessionStorage).filter(key => key.startsWith('aimebu2:usage-alert-seen:')).map(key => JSON.parse(sessionStorage.getItem(key)));
        return entries[0];
      });
      assert.deepEqual([list.length, list[0] === many[105 - 100].id, list.at(-1) === many[104].id], [100, true, true], 'the stored seen list keeps only the newest 100 IDs');
      await bounded.close();
    }
    // More than 100 open usage alerts must not overflow deduplication: repeated identical reads cannot make an evicted ID fresh,
    // and a guard hiding and releasing all (or the oldest) alert stays quiet while a genuinely new ID still announces once.
    {
      const alert = (id, question) => ({ id, project_id: '', room_id: '', kind: 'usage_alert', question, rev: 0, state: 'open' });
      const many = Array.from({ length: 105 }, (_, index) => alert(`usage_alert_${String(index).padStart(24, '0')}`, `Alert ${index}`));
      const page = await mount({ list: many, refresh: false });
      await page.evaluate(() => window.__inbox.refresh({ notify: false }));
      await page.evaluate(() => window.__inbox.refresh());
      await page.evaluate(() => window.__inbox.refresh());
      assert.deepEqual(await page.evaluate(() => window.__arrived.flat()), [], 'repeated identical refreshes with >100 open alerts do not replay evicted IDs');
      await page.evaluate(() => { window.__items = []; return window.__inbox.refresh(); });
      await page.evaluate(() => window.__inbox.refresh());
      await page.evaluate(items => { window.__items = items; return window.__inbox.refresh(); }, many);
      assert.deepEqual(await page.evaluate(() => window.__arrived.flat()), [], 'hiding and releasing >100 alerts does not replay any alert');
      await page.evaluate(items => { window.__items = items.slice(1); return window.__inbox.refresh(); }, many);
      await page.evaluate(items => { window.__items = items; return window.__inbox.refresh(); }, many);
      assert.deepEqual(await page.evaluate(() => window.__arrived.flat()), [], 'the oldest alert evicted from persisted history stays quiet when hidden and released');
      const escalated = many.map((item, index) => index === 0 ? { ...item, id: `usage_alert_${'f'.repeat(24)}`, question: 'Escalated' } : item);
      await page.evaluate(items => { window.__items = items; return window.__inbox.refresh(); }, escalated);
      await page.evaluate(items => { window.__items = items; return window.__inbox.refresh(); }, escalated);
      assert.deepEqual(await page.evaluate(() => window.__arrived.flat()), [`usage_alert_${'f'.repeat(24)}`], 'a new alert ID still announces once among >100 alerts');
      await page.close();
    }
    // A real usage-alert ID carried by a native tap opens and flashes its Inbox card; the existing bridge hook must not drop or mistranslate it.
    {
      const a = { id: `usage_alert_${'9'.repeat(24)}`, project_id: '', room_id: '', kind: 'usage_alert', question: 'Codex · work · session: 19.0% remaining', rev: 0, state: 'open' };
      const page = await mount({ list: [a], query: '?native=macos', refresh: false });
      await rootedEvaluate(page, async () => {
        await import('/js/native-bridge.js');
        window.__tap = [];
        document.addEventListener('aimebu:native-open-inbox', () => {
          const pending = window.aimebuNativePendingInbox;
          if (!pending) return;
          window.aimebuNativePendingInbox = null;
          window.__tap.push(pending.itemID);
          window.__inbox.show();
          requestAnimationFrame(() => window.__inbox.focusItem(pending.itemID));
        });
      });
      await page.evaluate(() => window.__inbox.refresh({ notify: false }));
      await page.waitForSelector(`[data-inbox-id="${a.id}"]`);
      await page.evaluate(id => window.aimebuNativeOpenInboxItem(id), a.id);
      await page.waitForFunction(id => window.__tap.includes(id) && !document.querySelector('#inbox-view').hidden
        && document.querySelector(`[data-inbox-id="${id}"]`)?.classList.contains('message-flash'), {}, a.id);
      await page.close();
    }
    // Two reads answered out of order: the newer list is the one drawn.
    {
      const page = await mount({ held: ['list'], refresh: false });
      await page.evaluate(() => { window.__inbox.refresh(); window.__inbox.refresh(); });
      await page.waitForFunction(() => window.__waiting.list?.length === 2);
      await page.evaluate(() => { window.__all = window.__items; window.__items = window.__all.slice(0, 1); window.__release('list'); });
      await page.evaluate(() => { window.__items = window.__all.slice(0, 3); window.__release('list'); });
      await settle(page);
      assert.equal(await cardCount(page), 3);
      await page.close();
    }
    // A change the source announces reads the list again.
    {
      const page = await mount({ list: [items()[0]] });
      await waitList(page);
      await page.evaluate(() => { window.__items = [...window.__items, { ...window.__items[0], id: 'qx', question: 'Pushed' }]; window.__listeners.forEach(listener => listener()); });
      await page.waitForFunction(() => document.querySelectorAll('.inbox-card').length === 2);
      await page.close();
    }
    // docs/design/answers.md, rule 2 on the card: the options are the chat's own controls; a click answers with the option's exact text; Shift+click and "Own answer…" open the
    // field (the card has no composer) with the option's text, or empty, and sending that closes the card on this device (the item leaves the list).
    {
      const page = await mount();
      await waitList(page);
      const card = '[data-inbox-id=q1]';
      assert.deepEqual(await page.$$eval(`${card} .answer-controls .proposed-answer-btn`, buttons => buttons.map(button => [button.textContent.trim(), button.disabled])), [['Option A', false], ['Option B', false], ['Own answer…', false]], 'the options and Own answer… when free text is allowed');
      assert.equal(await page.$eval(`${card} .answer-other`, form => form.hidden), true, 'the field is closed until it is asked for');
      await page.$eval(`${card} .answer-free-open`, button => button.click());
      assert.deepEqual(await page.$eval(`${card} .answer-other`, form => [form.hidden, form.querySelector('textarea').value]), [false, ''], 'Own answer… opens an empty field');
      await page.$eval(`${card} .answer-free-open`, button => button.click());
      await page.evaluate(card => { const button = document.querySelectorAll(`${card} .proposed-answer-btn`)[1]; button.dispatchEvent(new MouseEvent('click', { bubbles: true, shiftKey: true })); }, card);
      assert.deepEqual(await page.$eval(`${card} .answer-other`, form => [form.hidden, form.querySelector('textarea').value]), [false, 'Option B'], 'Shift+click puts the option text in the field');
      assert.equal((await calls(page, 'answer')).length, 0, 'neither Own answer… nor Shift+click sends anything');
      await page.$eval(`${card} .answer-other textarea`, el => { el.value = 'Option B, but on Friday'; });
      await page.$eval(`${card} .answer-other`, form => form.requestSubmit());
      await page.waitForFunction(() => window.__calls.some(call => call[0] === 'answer'));
      assert.deepEqual(await page.evaluate(() => window.__calls.find(call => call[0] === 'answer').slice(1, 3)), ['q1', 'Option B, but on Friday'], 'the edited text goes as the answer');
      await page.waitForFunction(() => !document.querySelector('[data-inbox-id=q1]'));
      await page.close();
      const plain = await mount();
      await waitList(plain);
      await plain.evaluate(card => { document.querySelector(`${card} .proposed-answer-btn`).click(); }, card);
      await plain.waitForFunction(() => window.__calls.some(call => call[0] === 'answer'));
      assert.deepEqual(await plain.evaluate(() => window.__calls.find(call => call[0] === 'answer').slice(1, 3)), ['q1', 'Option A'], 'a click answers with the option\'s exact text');
      await plain.close();
    }
    // Answering: the card's controls go off while it waits, one idempotency key serves a retry of the same answer, a refusal says why and puts them back.
    {
      const page = await mount({ held: ['answer'] });
      await waitList(page);
      await page.$eval('[data-inbox-id=q2] .answer-controls .proposed-answer-btn:not(.answer-free-open)', el => el.click());
      await page.waitForFunction(() => window.__waiting.answer?.length === 1);
      assert.deepEqual(await page.evaluate(() => [document.querySelector('[data-inbox-id=q2]').dataset.pending, [...document.querySelectorAll('[data-inbox-id=q2] button')].every(b => b.disabled), window.__calls.find(call => call[0] === 'answer').slice(0, 3)]), ['true', true, ['answer', 'q2', 'Fine']]);
      assert.equal(await page.evaluate(() => typeof window.__calls.find(call => call[0] === 'answer')[3]), 'string');
      await page.$eval('[data-inbox-id=q2] .answer-controls .proposed-answer-btn:not(.answer-free-open):not([disabled])', el => el.click()).catch(() => {});
      assert.equal((await calls(page, 'answer')).length, 1, 'a card that is waiting is not answered twice');
      await page.evaluate(() => { window.__fail.answer = 'The server said no'; window.__release('answer'); });
      await page.waitForFunction(() => document.querySelector('#inbox-error').textContent === 'The server said no');
      assert.deepEqual(await page.evaluate(() => [document.querySelector('[data-inbox-id=q2]').dataset.pending ?? null, [...document.querySelectorAll('[data-inbox-id=q2] button')].filter(b => !b.classList.contains('inbox-raw-toggle') && !b.classList.contains('inbox-jump')).every(b => !b.disabled)]), [null, true]);
      const firstKey = await page.evaluate(() => window.__calls.find(call => call[0] === 'answer')[3]);
      await page.evaluate(() => { window.__fail.answer = ''; });
      await page.$eval('[data-inbox-id=q2] .answer-controls .proposed-answer-btn:not(.answer-free-open)', el => el.click());
      await page.waitForFunction(() => window.__calls.filter(call => call[0] === 'answer').length === 2);
      assert.equal(await page.evaluate(() => window.__calls.filter(call => call[0] === 'answer')[1][3]), firstKey, 'the same answer retried keeps its key');
      await page.evaluate(() => window.__release('answer'));
      await page.waitForFunction(() => !document.querySelector('[data-inbox-id=q2]'));
      assert.equal(await page.$eval('#inbox-error', el => el.textContent), '');
      await page.close();
      const typed = await mount();
      await waitList(typed);
      await typed.$eval('[data-inbox-id=q1] .answer-other textarea', el => { el.value = '  my own answer  '; });
      await typed.$eval('[data-inbox-id=q1] .answer-other', el => el.requestSubmit());
      await typed.waitForFunction(() => window.__calls.some(call => call[0] === 'answer'));
      assert.deepEqual(await typed.evaluate(() => window.__calls.find(call => call[0] === 'answer').slice(1, 3)), ['q1', 'my own answer']);
      await typed.$eval('[data-inbox-id=ap1] .proposed-answer-btn', el => el.click());
      await typed.waitForFunction(() => window.__calls.filter(call => call[0] === 'answer').length === 2);
      assert.deepEqual(await typed.evaluate(() => window.__calls.filter(call => call[0] === 'answer')[1].slice(1, 3)), ['ap1', 'Approve']);
      await typed.close();
    }
    // Abandon and Abandon and stop ask first and say how many queued notes they withdraw and in how many rooms (the server's counts on the item);
    // cancelling decides nothing, and Abandon and stop sends its own choice and says the agent will be stopped.
    {
      const page = await mount();
      await waitList(page);
      const decisions = () => page.evaluate(() => window.__calls.filter(call => call[0] === 'decision').map(call => call.slice(1, 3)));
      await page.$eval('[data-inbox-id=rec1] [data-choice=abandon_stop]', el => el.click());
      await page.waitForSelector('#app-dialog[open] .app-dialog-ok');
      assert.equal(await page.$eval('#app-dialog .app-dialog-ok', node => node.textContent), 'Abandon and stop');
      const stopText = await page.$eval('#app-dialog', node => node.textContent);
      assert.match(stopText, /withdraws 3 queued notes in 2 rooms/);
      assert.match(stopText, /The agent will be stopped/);
      await page.click('#app-dialog .app-dialog-cancel');
      assert.deepEqual(await decisions(), [], 'cancelling decides nothing');
      await page.$eval('[data-inbox-id=rec1] [data-choice=abandon]', el => el.click());
      await page.waitForSelector('#app-dialog[open] .app-dialog-ok');
      const abandonText = await page.$eval('#app-dialog', node => node.textContent);
      assert.match(abandonText, /withdraws 3 queued notes in 2 rooms/);
      assert.ok(!/will be stopped/.test(abandonText), 'plain Abandon does not say the agent is stopped');
      await page.click('#app-dialog .app-dialog-cancel');
      await page.$eval('[data-inbox-id=rec1] [data-choice=resume]', el => el.click());
      await page.waitForFunction(() => window.__calls.some(call => call[0] === 'decision'));
      assert.deepEqual(await decisions(), [['rec1', 'resume']], 'Resume asks nothing');
      await page.evaluate(() => { window.__items = window.__items.map(item => (item.id === 'rec2' ? { ...item, withdraw_notes: 1, withdraw_rooms: 1 } : item)); return window.__inbox.refresh(); });
      await page.$eval('[data-inbox-id=rec2] [data-choice=abandon_stop]', el => el.click());
      await page.waitForSelector('#app-dialog[open] .app-dialog-ok');
      await page.click('#app-dialog .app-dialog-ok');
      await page.waitForFunction(() => window.__calls.filter(call => call[0] === 'decision').length === 2);
      assert.deepEqual(await decisions(), [['rec1', 'resume'], ['rec2', 'abandon_stop']]);
      await page.close();
    }
    // The bulk Retry: every card whose decision row offers Retry carries a tick, the run row under the header offers the ticked
    // cards' run or one button per shared cause, the confirmation names the agents once, cancelling decides nothing, and a failure
    // mid-run is reported while the rest still goes out.
    {
      const page = await mount({ list: [...items(),
        { ...base, id: 'rec5', kind: 'recovery', turn_id: 't5', question: 'Agent cannot start', result_text: "can't fork: resource temporarily unavailable", requester_name: 'wade3' },
        { ...base, id: 'rec6', kind: 'recovery', turn_id: 't6', question: 'Agent cannot start either', result_text: "can't fork: resource temporarily unavailable", requester_name: 'lena2' }] });
      await waitList(page);
      const ticked = () => page.$$eval('.inbox-select input', boxes => boxes.map(box => box.closest('.inbox-card').dataset.inboxId));
      assert.deepEqual(await ticked(), ['rec1', 'del2', 'rec5', 'rec6'], 'the tick rides exactly the cards that offer Retry');
      assert.deepEqual(await page.$$eval('.inbox-bulk button', buttons => buttons.map(button => button.textContent)), ['Retry all with the same failure (2)'], 'with nothing ticked, the bar offers the shared cause');
      // The same-cause run asks first, naming each agent once; cancelling decides nothing.
      await page.$eval('.inbox-bulk button', el => el.click());
      await page.waitForSelector('#app-dialog[open] .app-dialog-ok');
      const ask = await page.$eval('#app-dialog', node => node.textContent);
      assert.match(ask, /Send the failed work again to wade3, lena2\? Each agent's task runs once more on a new turn\./);
      await page.click('#app-dialog .app-dialog-cancel');
      assert.deepEqual(await page.evaluate(() => window.__calls.filter(call => call[0] === 'decision')), [], 'cancelling decides nothing');
      // Ticking cards swaps the bar to the selection's run; the confirmation follows the selection, whatever causes it mixes.
      await page.$eval('[data-inbox-id=rec5] .inbox-select input', el => { el.click(); });
      await page.$eval('[data-inbox-id=rec1] .inbox-select input', el => { el.click(); });
      assert.deepEqual(await page.$$eval('.inbox-bulk button', buttons => buttons.map(button => button.textContent)), ['Retry all (2)', 'Clear selection']);
      await page.$eval('.inbox-bulk button', el => el.click());
      await page.waitForSelector('#app-dialog[open] .app-dialog-ok');
      assert.match(await page.$eval('#app-dialog', node => node.textContent), /Send the failed work again to wade3, 1 agent\?/);
      await page.click('#app-dialog .app-dialog-ok');
      await page.waitForFunction(() => window.__calls.filter(call => call[0] === 'decision').length === 2);
      assert.deepEqual(await page.evaluate(() => window.__calls.filter(call => call[0] === 'decision').map(call => [call[1], call[2], call[4]])),
        [['rec1', 'retry', 1], ['rec5', 'retry', 1]], 'the retry carries each card\'s own revision, in list order');
      await page.waitForFunction(() => !document.querySelector('.inbox-bulk'));
      assert.deepEqual(await ticked(), ['del2', 'rec6'], 'the decided cards lose their ticks with the refresh');
      // A failure mid-run is reported once, after the whole run went out.
      await page.evaluate(() => { window.__fail.decision = 'The agent is busy'; window.__fail.code = ''; });
      await page.$eval('[data-inbox-id=rec6] .inbox-select input', el => { el.click(); });
      await page.$eval('[data-inbox-id=del2] .inbox-select input', el => { el.click(); });
      await page.$eval('.inbox-bulk button', el => el.click());
      await page.waitForSelector('#app-dialog[open] .app-dialog-ok');
      await page.click('#app-dialog .app-dialog-ok');
      await page.waitForFunction(() => window.__calls.filter(call => call[0] === 'decision').length === 4);
      await page.waitForFunction(() => document.querySelector('#inbox-error').textContent === 'The agent is busy');
      await page.close();
    }
    // Deciding: the choice goes with the item's revision; a stale item says so and is read again; other refusals show their message.
    {
      const page = await mount();
      await waitList(page);
      await page.evaluate(() => { window.__fail.decision = 'stale'; window.__fail.code = 'stale_rev'; });
      await page.$eval('[data-inbox-id=rec1] .decisions, [data-inbox-id=rec1] .inbox-decisions button', el => el.click());
      await page.waitForFunction(() => document.querySelector('#inbox-error').textContent === 'This item changed, reload item.');
      await page.waitForFunction(() => window.__calls.filter(call => call[0] === 'list').length === 2);
      assert.deepEqual(await page.evaluate(() => window.__calls.find(call => call[0] === 'decision').slice(1, 3).concat([window.__calls.find(call => call[0] === 'decision')[4]])), ['rec1', 'resume', 1]);
      await page.evaluate(() => { window.__fail.decision = 'Not allowed'; window.__fail.code = ''; });
      await page.$eval('[data-inbox-id=rec2] .btn-danger', el => el.click());
      await page.waitForSelector('#app-dialog[open] .app-dialog-ok');
      await page.click('#app-dialog .app-dialog-ok'); // Abandon asks first
      await page.waitForFunction(() => document.querySelector('#inbox-error').textContent === 'Not allowed');
      assert.deepEqual(await page.evaluate(() => [...document.querySelectorAll('[data-inbox-id=rec2] .inbox-decisions button')].map(b => b.disabled)), [false, false, false]);
      const refusal = 'Not allowed to reject this proposal.';
      await page.evaluate(message => {
        window.__items.push({ id: 'note-limit', project_id: 'p1', room_id: 'r1', kind: 'approval', note_id: 'knw_limit', question: 'Review this profile note?', options: ['Review', 'Reject'], rev: 1, state: 'open', can_decide: true });
        window.__fail.decision = message; window.__fail.code = 'forbidden';
        return window.__inbox.refresh();
      }, refusal);
      await page.waitForSelector('[data-inbox-id=note-limit] .btn-danger');
      await page.$eval('[data-inbox-id=note-limit] .btn-danger', el => el.click());
      await page.waitForFunction(message => document.querySelector('#inbox-error').textContent === message, {}, refusal);
      assert.equal(await page.$eval('[data-inbox-id=note-limit] .btn-primary', el => el.disabled), false, 'the note stays reviewable after a refused rejection');
      await page.evaluate(() => { window.__fail.decision = ''; });
      await page.$eval('[data-inbox-id=bnd1] .btn', el => el.click());
      await page.waitForFunction(() => !document.querySelector('[data-inbox-id=bnd1]'));
      assert.deepEqual(await page.evaluate(() => window.__calls.filter(call => call[0] === 'decision').at(-1).slice(1, 3)), ['bnd1', 'approve']);
      await page.$eval('[data-inbox-id=ul1] .btn-primary', el => el.click());
      await page.waitForFunction(() => !document.querySelector('[data-inbox-id=ul1]'));
      assert.deepEqual(await page.evaluate(() => window.__calls.filter(call => call[0] === 'decision').at(-1).slice(1, 3)), ['ul1', 'retry']);
      await page.close();
    }
    // A bulk run that met a stale revision drops the failed item's cached idempotency key, so the run after it sends a fresh key
    // over the refreshed revision; the mock source (web/js/inbox-source.js) refuses a reused key after a stale revision, as the
    // server does, so the store test runs over it with staleOnce set.
    {
      const page = await mount({ list: [], refresh: false });
      await rootedEvaluate(page, async () => {
        const { MockInboxSource } = await import('/js/inbox-source.js');
        const source = window.__bulkSource = new MockInboxSource();
        source.items = [
          { id: 'bulk_a', project_id: 'p1', room_id: 'r1', kind: 'recovery', question: 'A failed turn', turn_id: 't1', rev: 1, state: 'open', can_decide: true },
          { id: 'bulk_b', project_id: 'p1', room_id: 'r1', kind: 'recovery', question: 'Another failed turn', turn_id: 't2', rev: 1, state: 'open', can_decide: true },
        ];
        source.staleOnce = true;
        window.__inbox.store.source = source;
        return window.__inbox.store.refresh({ notify: false });
      });
      await waitList(page);
      await page.evaluate(() => window.__inbox.store.retrySelected(['bulk_a', 'bulk_b']));
      assert.equal(await page.evaluate(() => window.__inbox.store.error.peek()), 'This item changed, reload item.', 'the stale item reports itself');
      assert.deepEqual(await page.evaluate(() => window.__bulkSource.items.map(item => [item.id, item.state, item.rev])), [['bulk_a', 'open', 2], ['bulk_b', 'resolved', 1]], 'the stale item stays open at its new revision, the other one lands');
      assert.equal(await page.evaluate(() => window.__inbox.store.keys.size), 0, 'the failed run leaves no cached key behind');
      await page.evaluate(() => window.__inbox.store.retrySelected(['bulk_a']));
      assert.deepEqual(await page.evaluate(() => [window.__inbox.store.error.peek(), window.__bulkSource.items.map(item => item.state)]), ['', ['resolved', 'resolved']], 'the run after the stale revision sends a fresh key and lands');
      await page.close();
    }
    // A pool change: one card with the room-grouped list of agents it would switch (each counted once under its own room, never an id), and the
    // two decisions, the respawn first and the default. Someone who cannot decide sees no buttons.
    {
      const pool = { ...base, id: 'pc1', kind: 'pool_change', question: "A role's default pool changed: 3 running agents use a harness or model the pool no longer lists.", options: ['Respawn on the pool model', 'Keep the current model'],
        pool_agents: [{ agent_id: 'agt_01', slug: 'lead', role_label: 'Leader', room_id: 'r1', room_title: 'Home', respawn_error: 'respawn failed: machine_unavailable' }, { agent_id: 'agt_02', role_label: 'Worker', room_id: 'r9', room_title: 'A1: task' }, { agent_id: 'agt_03', role_label: 'Worker', room_id: 'r9', room_title: 'A1: task' }] };
      const page = await mount({ list: [pool, { ...pool, id: 'pc2', can_decide: false, pool_agents: [pool.pool_agents[1]] }] });
      await waitList(page);
      const card = await page.$eval('[data-inbox-id=pc1]', node => ({ kind: node.querySelector('small').textContent, lines: [...node.querySelectorAll('.inbox-pool-list li')].map(li => li.textContent),
        buttons: [...node.querySelectorAll('.inbox-decisions button')].map(b => [b.textContent.trim(), b.dataset.choice, b.className, b.title, !!b.querySelector('.icon-mask')]) }));
      assert.equal(card.kind, 'Pool change');
      assert.deepEqual(card.lines, ['Home: leader', 'A1: task: 2 workers']);
      assert.ok(!(await page.$eval('[data-inbox-id=pc1]', node => { const copy = node.cloneNode(true); copy.querySelector('.inbox-raw-holder').remove(); return copy.textContent; })).includes('agt_'), 'no raw agent id is shown');
      assert.equal(await page.$eval('[data-inbox-id=pc1] .pool-failed', el => el.textContent), 'lead: respawn failed: machine_unavailable', 'a failed respawn is shown with its reason');
      assert.deepEqual(card.buttons, [['Respawn on the pool model', 'respawn', 'btn btn-primary', 'Respawn on the pool model', true], ['Keep the current model', 'keep', 'btn', 'Keep the current model', true]], 'the respawn is the default, first and primary');
      assert.deepEqual(await page.$eval('[data-inbox-id=pc2]', node => [node.querySelectorAll('.inbox-decisions button').length, node.querySelector('.inbox-pool-list li').textContent]), [0, 'A1: task: worker']);
      await page.$eval('[data-inbox-id=pc1] [data-choice=respawn]', el => el.click());
      await page.waitForFunction(() => !document.querySelector('[data-inbox-id=pc1]'));
      assert.deepEqual(await page.evaluate(() => window.__calls.filter(call => call[0] === 'decision').at(-1).slice(1, 3)), ['pc1', 'respawn']);
      await page.close();
    }
    // Dismissing one, and every resolved delivery failure of an archived room at once.
    {
      const failures = [{ ...base, id: 'd1', kind: 'delivery_failed', room_lifecycle: 'closed', question: 'First', held_reason: 'room_closed' }, { ...base, id: 'd2', kind: 'delivery_failed', room_lifecycle: 'closing', question: 'Second', held_reason: 'room_closed' }, { ...base, id: 'd3', kind: 'delivery_failed', room_lifecycle: 'open', question: 'Third', held_reason: 'correction_unavailable', delivery_error: 'message 0 needs at least two proposed answers' }];
      const page = await mount({ list: [...failures, items()[11]] });
      await waitList(page);
      assert.deepEqual(await page.evaluate(() => { const b = document.querySelector('.inbox-dismiss-resolved'); return [b.hidden, b.title, b.querySelector('.inbox-dismiss-count').textContent, b.getAttribute('aria-label')]; }), [false, 'Dismiss all resolved (2): the delivery failures of archived rooms', '2', 'Dismiss all resolved (2)']);
      assert.match(await page.$eval('[data-inbox-id=d3]', el => el.textContent), /Reason: message 0 needs at least two proposed answers/, 'the card says why the reply was held');
      await page.$eval('[data-inbox-id=d3] .btn-icon:not(.inbox-raw-toggle):not(.inbox-jump)', el => el.click());
      await page.waitForFunction(() => !document.querySelector('[data-inbox-id=d3]'));
      assert.deepEqual(await page.evaluate(() => window.__calls.find(call => call[0] === 'dismiss').slice(1, 3)), ['d3', 1]);
      await page.$eval('.inbox-dismiss-resolved', el => el.click());
      await page.waitForFunction(() => !document.querySelector('[data-inbox-id=d1]') && !document.querySelector('[data-inbox-id=d2]'));
      assert.deepEqual(await page.evaluate(() => [window.__calls.filter(call => call[0] === 'dismiss').map(call => call[1]), document.querySelector('.inbox-dismiss-resolved').hidden]), [['d3', 'd1', 'd2'], true]);
      await page.close();
      const refused = await mount({ list: [failures[0], failures[1]] });
      await waitList(refused);
      await refused.evaluate(() => { window.__fail.dismiss = 'Cannot dismiss'; });
      await refused.$eval('.inbox-dismiss-resolved', el => el.click());
      await refused.waitForFunction(() => document.querySelector('#inbox-error').textContent === 'Cannot dismiss');
      assert.equal(await refused.$$eval('.inbox-card', cards => cards.length), 2);
      await refused.close();
    }
    // Resetting (sign-out) clears the list, the count and the title.
    {
      const page = await mount();
      await waitList(page);
      await page.evaluate(() => { window.__inbox.setError('Something'); window.__inbox.reset(); });
      assert.deepEqual(await page.evaluate(() => [document.querySelectorAll('.inbox-card').length, document.querySelector('#inbox-count').hidden, document.querySelector('#inbox-count').textContent, document.querySelector('#inbox-error').textContent, document.querySelector('#inbox-view').hidden, window.__inbox.items === undefined]), [0, true, '0', '', true, true]);
      await page.close();
    }
    // A view destroyed while a read or a write is held draws nothing and sends nothing more; it lets go of the source, and an event it was told of
    // after that reads nothing.
    {
      const read = await mount({ held: ['list'], refresh: false });
      await read.evaluate(() => { window.__listener = [...window.__listeners][0]; window.__inbox.refresh({ notify: false }); });
      await read.waitForFunction(() => window.__waiting.list?.length === 1);
      await read.evaluate(() => { window.__inbox.destroy(); window.__release('list'); });
      await settle(read);
      assert.deepEqual(await read.evaluate(() => [document.querySelectorAll('.inbox-card').length, window.__listeners.size, window.__onItems.length]), [0, 0, 0], 'a list answered after destroy draws nothing and the source is let go');
      await read.evaluate(() => { window.__listener(); window.__inbox.refresh(); });
      await settle(read);
      assert.equal((await calls(read, 'list')).length, 1, 'an event after destroy reads nothing');
      await read.close();
      const answering = await mount({ held: ['answer'] });
      await waitList(answering);
      await answering.$eval('[data-inbox-id=q2] .answer-controls .proposed-answer-btn:not(.answer-free-open)', el => el.click());
      await answering.waitForFunction(() => window.__waiting.answer?.length === 1);
      await answering.evaluate(() => { window.__inbox.destroy(); window.__release('answer'); });
      await settle(answering);
      assert.equal((await calls(answering, 'list')).length, 1, 'an answer finishing after destroy reads the list no more');
      assert.deepEqual(await answering.evaluate(async () => { const before = window.__calls.length; const inbox = window.__inbox; await inbox.answer(window.__items[0], 'x'); await inbox.store.decide(window.__items[0], 'resume'); await inbox.store.dismiss(window.__items[0]); await inbox.store.dismissResolved(); return window.__calls.length - before; }), 0, 'a destroyed view sends nothing');
      await answering.close();
      const failures = [{ ...base, id: 'd1', kind: 'delivery_failed', room_lifecycle: 'closed', question: 'First', held_reason: 'room_closed' }, { ...base, id: 'd2', kind: 'delivery_failed', room_lifecycle: 'closed', question: 'Second', held_reason: 'room_closed' }];
      const bulk = await mount({ list: failures, held: ['dismiss'] });
      await waitList(bulk);
      await bulk.$eval('.inbox-dismiss-resolved', el => el.click());
      await bulk.waitForFunction(() => window.__waiting.dismiss?.length === 1);
      await bulk.evaluate(() => { window.__inbox.destroy(); window.__release('dismiss'); });
      await settle(bulk);
      assert.equal((await calls(bulk, 'dismiss')).length, 1, 'the dismissal stops where the view was destroyed');
      await bulk.close();
    }
    // A write begun before the list is reset (sign-out) does not bring the Inbox back when it finishes, and a bulk dismissal stops where it was.
    {
      for (const [name, id, press] of [['answer', 'q2', '[data-inbox-id=q2] .answer-controls .proposed-answer-btn:not(.answer-free-open)'], ['decision', 'rec1', '[data-inbox-id=rec1] .inbox-decisions .btn'], ['dismiss', 'del1', '[data-inbox-id=del1] .btn-icon:not(.inbox-raw-toggle):not(.inbox-jump)']]) {
        const page = await mount({ held: [name] });
        await waitList(page);
        await page.$eval(press, el => el.click());
        await page.waitForFunction(name => window.__waiting[name]?.length === 1, {}, name);
        await page.evaluate(() => window.__inbox.reset());
        await page.evaluate(name => window.__release(name), name);
        await settle(page);
        assert.deepEqual(await page.evaluate(() => [document.querySelectorAll('.inbox-card').length, window.__calls.filter(call => call[0] === 'list').length, window.__inbox.items === undefined]), [0, 1, true], `a ${name} finishing after a reset does not read or draw the list (${id})`);
        await page.close();
      }
      const failures = [{ ...base, id: 'd1', kind: 'delivery_failed', room_lifecycle: 'closed', question: 'First', held_reason: 'room_closed' }, { ...base, id: 'd2', kind: 'delivery_failed', room_lifecycle: 'closed', question: 'Second', held_reason: 'room_closed' }];
      const bulk = await mount({ list: failures, held: ['dismiss'] });
      await waitList(bulk);
      await bulk.$eval('.inbox-dismiss-resolved', el => el.click());
      await bulk.waitForFunction(() => window.__waiting.dismiss?.length === 1);
      await bulk.evaluate(() => window.__inbox.reset());
      await bulk.evaluate(() => window.__release('dismiss'));
      await settle(bulk);
      assert.deepEqual(await bulk.evaluate(() => [window.__calls.filter(call => call[0] === 'dismiss').length, window.__calls.filter(call => call[0] === 'list').length, document.querySelector('.inbox-dismiss-resolved').disabled]), [1, 1, false], 'a bulk dismissal stops after its current item on a reset, reads nothing and is free to run again');
      await bulk.close();
    }
    // An item revised while its card is open keeps the card, the node and what was typed in it, and is answered at the new revision.
    {
      const page = await mount();
      await waitList(page);
      await page.$eval('[data-inbox-id=q1] .answer-other textarea', el => { el.value = 'my draft'; el.__node = true; });
      await page.evaluate(() => { window.__items = window.__items.map(item => ({ ...item, rev: 2 })); return window.__inbox.refresh(); });
      assert.deepEqual(await page.$eval('[data-inbox-id=q1] .answer-other textarea', el => [el.__node === true, el.value, document.querySelector('[data-inbox-id=q1]').dataset.rev]), [true, 'my draft', '2'], 'the draft and its node survive the revision');
      await page.$eval('[data-inbox-id=q2] .answer-controls .proposed-answer-btn:not(.answer-free-open)', el => el.click());
      await page.$eval('[data-inbox-id=ap1] .proposed-answer-btn', el => el.click());
      await page.$eval('[data-inbox-id=q1] .answer-other', el => el.requestSubmit());
      await page.waitForFunction(() => window.__calls.filter(call => call[0] === 'answer').length === 3);
      assert.deepEqual(await page.evaluate(() => window.__calls.filter(call => call[0] === 'answer').map(call => [call[1], call[2], call[4]])), [['q2', 'Fine', 2], ['ap1', 'Approve', 2], ['q1', 'my draft', 2]]);
      await page.close();
    }
    // The badge follows the count wherever the person is: with the Inbox view closed, a refresh still updates the app badge (the effect
    // lives in the app-wide adapter, made at start-up, not in the view).
    {
      const page = await mount({ list: items() });
      await page.evaluate(() => window.__first);
      await page.evaluate(() => {
        window.__badge = [];
        Object.defineProperty(navigator, 'setAppBadge', { value: n => { window.__badge.push(['set', n]); return Promise.resolve(); }, configurable: true });
        Object.defineProperty(navigator, 'clearAppBadge', { value: () => { window.__badge.push(['clear']); return Promise.resolve(); }, configurable: true });
      });
      await page.evaluate(() => window.__inbox.hide());
      const extra = { ...base, id: 'new1', kind: 'question', question: 'Asked elsewhere', options: ['A'], rev: 1 };
      await page.evaluate(item => { window.__items = [...window.__items, item]; for (const listener of window.__listeners) listener(); }, extra);
      await settle(page);
      assert.deepEqual(await page.evaluate(() => [document.querySelector('#inbox-view').hidden, window.__badge.at(-1)]),
        [true, ['set', items().length + 1]], 'a refresh with the Inbox closed still badges the app icon');
      await page.close();
    }
    // A "Worker output" link in an Inbox item's question body is intercepted by the same delegated listener the members panel installs
    // (agent-output-link.js): the test stands in for the panel's handler, as the fixture carries no log dialog; the dialog itself is
    // covered by the chat and agents page tests.
    {
      const page = await mount({ list: [{ ...base, id: 'q3', kind: 'question', question: 'Worker output needed\n\nSee [Worker output](/api/rooms/r1/agents/a2/output) for the details.', options: ['A'] }] });
      await page.evaluate(() => window.__first);
      await rootedEvaluate(page, async () => {
        const { watchAgentOutputLinks } = await import('/js/agent-output-link.js');
        window.__outLinks = [];
        window.__stopLinks = watchAgentOutputLinks(link => window.__outLinks.push(link));
        window.__locationBefore = location.href;
      });
      await waitList(page);
      await page.$eval('.inbox-question-body a[href$="/output"]', node => node.click());
      assert.deepEqual(await page.evaluate(() => [window.__outLinks.map(({ roomID, agentID }) => ({ roomID, agentID })), location.href === window.__locationBefore]),
        [[{ roomID: 'r1', agentID: 'a2' }], true], 'an Inbox item\'s Worker output link reaches the dialog watcher and does not navigate');
      await page.evaluate(() => window.__stopLinks());
      await page.close();
    }
    assert.deepEqual(errors, [], 'no page errors');
    console.log('inbox page tests passed');
  } finally {
    await browser.close();
    server.close();
  }
}

main().catch(error => { console.error(error); process.exit(1); });
