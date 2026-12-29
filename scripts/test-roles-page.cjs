// Settings → Roles in Chromium, with every request held until the test answers it, so the order of answers is chosen. web/ is served as is
// with its import map; no Go server. Part of `make test-ui`.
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
<body><dialog id="settings-dialog" open><nav></nav><section id="settings-roles" class="settings-section active" hidden></section></dialog></body></html>`;
const types = { '.js': 'text/javascript', '.mjs': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml', '.png': 'image/png' };
const server = http.createServer((req, res) => {
  const url = new URL(req.url, 'http://x');
  if (url.pathname === '/fixture.html') { res.writeHead(200, { 'Content-Type': 'text/html' }); res.end(fixture); return; }
  const file = path.join(root, url.pathname);
  if (!file.startsWith(root) || !fs.existsSync(file) || fs.statSync(file).isDirectory()) { res.writeHead(404); res.end(); return; }
  res.writeHead(200, { 'Content-Type': types[path.extname(file)] || 'application/octet-stream' }); res.end(fs.readFileSync(file));
});

const role = (key, extra = {}) => ({ id: `role_${key}`, rev: 1, role_key: key, label: key[0].toUpperCase() + key.slice(1), emoji: '', body: `${key} instructions`, extends: '', cardinality: 'multi', builtin: false, default_agents: [], pick_mode: 'in_turn', ...extra });
const ROLES = [role('leader', { builtin: true, cardinality: 'singleton', cap_is_lead: true, emoji: '👑' }), role('reviewer', { builtin: true }), role('sec', { extends: 'reviewer', body: 'Additional focus.', resolved_body: 'reviewer instructions\n\nAdditional focus.', builtin: true }), role('worker', { builtin: true, rev: 4, default_agents: [{ launcher_id: 'l1', model: 'a' }], body_extension: 'instance rules', effective_body: 'worker instructions\n\ninstance rules' }), role('analyst')];
const READ = 'GET /api/roles';
const AUTO = {
  [READ]: ROLES, 'GET /api/machines': { machines: [{ id: 'm1', name: 'Host' }] },
  'GET /api/spawn-catalog?machine_id=m1': { tools: [{ launcher_id: 'l1', label: 'Codex', models: [{ id: 'a', label: 'A' }, { id: 'b', label: 'B' }] }] },
  // The role editor's compaction override reads the saved settings before anything is editable; an empty list loads fine.
  'GET /api/compaction-settings': [],
};

// fetch is held: each request waits for __answer(index, status, body) unless an `auto` rule answers it.
function installFetch(auto) {
  window.__requests = []; window.__auto = auto;
  window.fetch = (input, options = {}) => new Promise(resolve => {
    const request = { path: String(input), method: options.method || 'GET', body: options.body ? JSON.parse(options.body) : undefined, answered: false };
    request.answer = (status, body) => { request.answered = true; resolve(new Response(status === 204 ? null : JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })); };
    window.__requests.push(request);
    const rule = window.__auto[`${request.method} ${request.path}`];
    if (rule) request.answer(200, rule);
  });
  window.__answer = (index, status, body) => window.__requests[index].answer(status, body);
}

async function main() {
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  const origin = `http://127.0.0.1:${server.address().port}`;
  const browser = await puppeteer.launch({ executablePath: chromiumPath(), headless: true, args: ['--no-sandbox', '--disable-setuid-sandbox', '--disable-dev-shm-usage'] });
  const errors = [];
  const mount = async ({ auto = AUTO, open = true, effort = true } = {}) => {
    const page = await browser.newPage();
    page.on('pageerror', error => errors.push(error.message));
    page.on('console', message => { if (message.type() === 'error') errors.push(message.text()); });
    await gotoPage(page, `${origin}/fixture.html`);
    await page.evaluate(installFetch, auto);
    await page.evaluate(effort => { globalThis.__aimebuEffortEnabled = effort; }, effort);
    await rootedEvaluate(page, async open => {
      const { RoleSettings } = await import('/js/pages/roles/page.js');
      window.__events = [];
      document.addEventListener('role-defaults-change', event => window.__events.push(event.detail?.source ? 'own' : 'foreign'));
      window.__page = new RoleSettings(document.querySelector('#settings-roles'));
      window.__page.section.hidden = false; window.__page.section.classList.add('active');
      if (open) window.__page.open();
    }, open);
    if (open && auto[READ]) await page.waitForFunction(() => document.querySelector('#roles-list')?.dataset.loaded === '1');
    return page;
  };
  const pending = async (page, method, requestPath) => {
    await page.waitForFunction((method, requestPath) => window.__requests.some(request => !request.answered && request.method === method && request.path.startsWith(requestPath)), {}, method, requestPath);
    return page.evaluate((method, requestPath) => window.__requests.findIndex(request => !request.answered && request.method === method && request.path.startsWith(requestPath)), method, requestPath);
  };
  const answer = (page, index, status, body) => page.evaluate((index, status, body) => window.__answer(index, status, body), index, status, body);
  const settle = page => rootedEvaluate(page, () => new Promise(resolve => setTimeout(resolve, 60)));
  const type = (page, selector, value) => page.$eval(selector, (el, value) => { el.value = value; el.dispatchEvent(new Event('input', { bubbles: true })); }, value);
  const click = (page, selector) => page.$eval(selector, el => el.click());
  // A row's model: its choice is a button that opens the Spawn dialog's picker, and an option in the list picks it; the hidden native select
  // carries the picked value, so the tests read what the form would save.
  const models = page => page.$$eval('#role-editor .spawn-default-row .model-combobox-native', selects => selects.map(select => select.value));
  const pick = async (page, index, text) => {
    const row = (await page.$$('#role-editor .spawn-default-row'))[index];
    await (await row.$('.model-combobox-value')).click();
    await row.waitForSelector('.model-combobox-list:not([hidden])');
    for (const option of await row.$$('.model-combobox-option')) if (await option.evaluate(node => node.textContent) === text) { await option.click(); return; }
    throw new Error(`no model option "${text}"`);
  };
  const count = (page, method, requestPath = '') => page.evaluate((method, requestPath) => window.__requests.filter(request => request.method === method && request.path.startsWith(requestPath)).length, method, requestPath);
  const shown = page => page.evaluate(() => {
    const form = document.querySelector('#role-editor');
    return { open: !form.hidden, heading: document.querySelector('#role-editor-title').textContent, key: form.elements.role_key.value, keyReadOnly: form.elements.role_key.readOnly, label: form.elements.label.value,
      selected: [...document.querySelectorAll('#roles-cards .role-card-selected')].map(card => card.dataset.roleKey), error: document.querySelector('#roles-error').textContent,
      focus: document.activeElement?.name || document.activeElement?.className || document.activeElement?.id };
  });
  const dialog = page => page.waitForFunction(() => document.querySelector('#app-dialog')?.open);
  try {
    // The cards, the hidden select behind them, and what opening a role or a new one shows.
    {
      const page = await mount();
      assert.deepEqual(await page.evaluate(() => [...document.querySelectorAll('#roles-cards .role-card')].map(card => [card.dataset.roleKey, [...card.querySelectorAll('.role-chip')].map(chip => chip.textContent).join('|'), card.querySelector('.role-card-edit').getAttribute('aria-label')])),
        [['leader', 'one holder|leader|built in', 'Edit Leader'], ['reviewer', 'many holders|built in', 'Edit Reviewer'], ['sec', 'many holders|extends Reviewer|built in', 'Edit Sec'], ['worker', 'many holders|built in', 'Edit Worker'], ['analyst', 'many holders', 'Edit Analyst']]);
      assert.deepEqual(await page.evaluate(() => [document.querySelector('#roles-list').closest('.settings-row').hidden, [...document.querySelectorAll('#roles-list option')].map(option => option.textContent).join('|')]), [true, 'New role|Leader (leader)|Reviewer (reviewer)|Sec (sec)|Worker (worker)|Analyst (analyst)']);
      assert.equal((await shown(page)).open, false, 'the editor stays closed until a role is opened');
      await click(page, '#role-new');
      assert.deepEqual(await shown(page).then(({ open, heading, key, keyReadOnly, selected, focus }) => ({ open, heading, key, keyReadOnly, selected, focus })), { open: true, heading: 'New role', key: '', keyReadOnly: false, selected: [], focus: 'role_key' }, 'New role opens a blank form on its key');
      assert.equal(await page.$('#role-writer'), null, 'legacy writer capability is not offered as a role setting');
      await click(page, '#roles-cards [data-role-key=sec] .role-card-edit');
      assert.deepEqual(await page.evaluate(() => {
        const form = document.querySelector('#role-editor');
        return { heading: document.querySelector('#role-editor-title').textContent, key: form.elements.role_key.value, readOnly: form.elements.role_key.readOnly, extends: form.elements.extends.value, parents: [...form.elements.extends.options].map(option => option.value).join('|'),
          resolved: document.querySelector('#role-resolved').value, resolvedRow: document.querySelector('#role-resolved-row').hidden, reset: document.querySelector('#role-reset').disabled, remove: document.querySelector('#role-delete').disabled,
          button: document.querySelector('#roles-cards [data-role-key=sec] .role-card-edit').getAttribute('aria-label') };
      }), { heading: 'Editing Sec', key: 'sec', readOnly: true, extends: 'reviewer', parents: '|leader|reviewer|worker|analyst'.replace('|leader|reviewer|worker|analyst', '|analyst|leader|reviewer|worker'), resolved: 'reviewer instructions\n\nAdditional focus.', resolvedRow: false, reset: false, remove: true, button: 'Close Sec without saving' });
      await click(page, '#roles-cards [data-role-key=analyst] .role-card-edit');
      assert.deepEqual(await page.evaluate(() => [document.querySelector('#role-resolved-row').hidden, document.querySelector('#role-reset').disabled, document.querySelector('#role-delete').disabled]), [true, true, false], 'a role of one\'s own can be deleted, not reset');
      await page.close();
    }
    // Two reads answered out of order: only the newer one draws.
    {
      const page = await mount({ auto: { ...AUTO, [READ]: undefined } , open: false });
      await page.evaluate(() => { window.__page.open(); window.__page.open(); });
      await page.waitForFunction(() => window.__requests.filter(request => request.path === '/api/roles').length === 2);
      const [first, second] = await page.evaluate(() => window.__requests.flatMap((request, index) => request.path === '/api/roles' ? [index] : []));
      await answer(page, second, 200, [role('newer')]);
      await page.waitForFunction(() => document.querySelector('#roles-cards [data-role-key=newer]'));
      await answer(page, first, 200, [role('older')]);
      await settle(page);
      assert.deepEqual(await page.$$eval('#roles-cards .role-card', cards => cards.map(card => card.dataset.roleKey)), ['newer'], 'an older read answered late does not draw');
      await page.close();
    }
    // A save sends the draft with the stored revision, one write at a time; the form closes and focus goes to the role's card.
    {
      const page = await mount();
      await click(page, '#roles-cards [data-role-key=worker] .role-card-edit');
      assert.equal(await page.evaluate(() => window.__page.hasUnsavedChanges()), false);
      await type(page, '#role-editor [name=label]', ' Builder ');
      await click(page, '#role-editor [name=cap_can_spawn]');
      assert.equal(await page.evaluate(() => window.__page.hasUnsavedChanges()), true);
      await page.evaluate(() => { delete window.__auto['GET /api/roles']; document.querySelector('#role-editor').requestSubmit(); document.querySelector('#role-editor').requestSubmit(); });
      const put = await pending(page, 'PUT', '/api/roles/role_worker');
      await settle(page);
      assert.deepEqual([await count(page, 'PUT'), await page.evaluate(() => [document.querySelector('#role-editor [type=submit]').disabled, document.querySelector('#role-reset').disabled, document.querySelector('#role-delete').disabled])], [1, [true, true, true]], 'a second submit sends nothing and the write buttons wait');
      assert.deepEqual(await page.evaluate(index => window.__requests[index].body, put), { role_key: 'worker', label: 'Builder', emoji: '', body: 'worker instructions', extends: '', cardinality: 'multi', cap_is_lead: false, cap_can_spawn: true, cap_singleton_writer: false, default_agents: [{ launcher_id: 'l1', model: 'a' }], pick_mode: 'in_turn', id: 'role_worker', rev: 4 });
      await answer(page, put, 200, { id: 'role_worker' });
      const read = await pending(page, 'GET', '/api/roles');
      await answer(page, read, 200, ROLES.map(item => (item.id === 'role_worker' ? { ...item, label: 'Builder', rev: 5 } : item)));
      await page.waitForFunction(() => document.querySelector('#role-editor').hidden && document.activeElement === document.querySelector('#roles-cards [data-role-key=worker] .role-card-edit'));
      assert.deepEqual(await page.evaluate(() => [window.__events.length, document.querySelector('#roles-cards [data-role-key=worker] .role-card-label').textContent]), [1, 'Builder'], 'a save closes the form, focuses the card and tells the Harnesses page');
      await page.close();
    }
    // A refused save says why and keeps the editor and what was typed; the next save can go.
    {
      const page = await mount();
      await click(page, '#roles-cards [data-role-key=analyst] .role-card-edit');
      await type(page, '#role-editor [name=label]', 'Changed');
      await page.evaluate(() => { document.querySelector('#role-editor').requestSubmit(); });
      await answer(page, await pending(page, 'PUT', '/api/roles/role_analyst'), 409, { message: 'This role changed elsewhere' });
      await page.waitForFunction(() => document.querySelector('#roles-error').textContent === 'This role changed elsewhere');
      assert.deepEqual(await shown(page).then(({ open, label, error }) => ({ open, label, error })), { open: true, label: 'Changed', error: 'This role changed elsewhere' });
      assert.equal(await page.$eval('#role-editor [type=submit]', el => el.disabled), false);
      assert.equal(await page.evaluate(() => window.__events.length), 0, 'a refused save tells no one');
      await page.close();
    }
    // The role's extension and the final-prompt preview: a non-owner reads, the owner edits and sends the field with the save.
    {
      const page = await mount();
      await click(page, '#roles-cards [data-role-key=worker] .role-card-edit');
      assert.equal(await page.$eval('#role-extension', el => el.readOnly && el.value === 'instance rules'), true, 'a non-owner reads the extension');
      assert.equal(await page.$eval('#role-effective', el => !el.closest('details').open && el.value === 'worker instructions\n\ninstance rules'), true, 'the preview hides until asked and shows the saved text');
      await page.close();
    }
    {
      const page = await mount();
      await rootedEvaluate(page, async () => { (await import('/js/api.js')).rights.owner = true; });
      await click(page, '#roles-cards [data-role-key=worker] .role-card-edit');
      assert.equal(await page.$eval('#role-extension', el => !el.readOnly), true, 'the owner edits the extension');
      await type(page, '#role-extension', 'Instance rules, renewed.');
      await page.evaluate(() => { delete window.__auto['GET /api/roles']; document.querySelector('#role-editor').requestSubmit(); });
      const put = await pending(page, 'PUT', '/api/roles/role_worker');
      assert.equal(await page.evaluate(index => window.__requests[index].body.body_extension, put), 'Instance rules, renewed.', 'the owner\'s save sends the extension');
      await answer(page, put, 200, { id: 'role_worker' });
      const read = await pending(page, 'GET', '/api/roles');
      await answer(page, read, 200, ROLES);
      await page.close();
    }
    // Closing with edits asks first; Keep leaves the form, Discard closes it and gives focus back to the card; Escape only closes the editor.
    {
      const page = await mount();
      await click(page, '#roles-cards [data-role-key=reviewer] .role-card-edit');
      await click(page, '#role-cancel');
      assert.equal((await shown(page)).open, false, 'a form without edits closes at once');
      await click(page, '#roles-cards [data-role-key=reviewer] .role-card-edit');
      await type(page, '#role-editor [name=label]', 'Typed');
      await click(page, '#role-cancel');
      await dialog(page);
      assert.match(await page.$eval('#app-dialog', el => el.textContent), /Discard your changes to this role\?/);
      await click(page, '#app-dialog .app-dialog-cancel');
      await settle(page);
      assert.deepEqual(await shown(page).then(({ open, label }) => ({ open, label })), { open: true, label: 'Typed' }, 'Keep leaves the editor and the text');
      await page.focus('#role-editor [name=label]');
      await page.keyboard.press('Escape');
      await dialog(page);
      assert.equal(await page.evaluate(() => document.querySelector('#settings-dialog').open), true, 'Escape in the editor does not close Settings');
      await click(page, '#app-dialog .app-dialog-ok');
      await page.waitForFunction(() => document.querySelector('#role-editor').hidden);
      assert.deepEqual(await page.evaluate(() => [document.activeElement === document.querySelector('#roles-cards [data-role-key=reviewer] .role-card-edit'), document.querySelectorAll('#roles-cards .role-card-selected').length, window.__page.hasUnsavedChanges()]), [true, 0, false]);
      await click(page, '#roles-cards [data-role-key=reviewer] .role-card-edit');
      await click(page, '#roles-cards [data-role-key=reviewer] .role-card-edit');
      assert.equal((await shown(page)).open, false, 'the open card\'s button closes the editor');
      await page.close();
    }
    // Delete and reset ask first and send the stored revision; reset leaves the role open on its stored values.
    {
      const page = await mount();
      await click(page, '#roles-cards [data-role-key=analyst] .role-card-edit');
      await click(page, '#role-delete');
      await dialog(page);
      await click(page, '#app-dialog .app-dialog-cancel');
      await settle(page);
      assert.equal(await count(page, 'DELETE'), 0, 'a declined delete sends nothing');
      await click(page, '#role-delete');
      await dialog(page);
      await click(page, '#app-dialog .app-dialog-ok');
      const del = await pending(page, 'DELETE', '/api/roles/role_analyst?rev=1');
      await page.evaluate(() => { delete window.__auto['GET /api/roles']; });
      await answer(page, del, 204);
      await answer(page, await pending(page, 'GET', '/api/roles'), 200, ROLES.filter(item => item.role_key !== 'analyst'));
      await page.waitForFunction(() => !document.querySelector('#roles-cards [data-role-key=analyst]') && document.querySelector('#role-editor').hidden);
      await click(page, '#roles-cards [data-role-key=reviewer] .role-card-edit');
      await type(page, '#role-editor [name=body]', 'edited');
      await click(page, '#role-reset');
      await dialog(page);
      await click(page, '#app-dialog .app-dialog-ok');
      const reset = await pending(page, 'POST', '/api/roles/role_reviewer/reset');
      assert.deepEqual(await page.evaluate(index => window.__requests[index].body, reset), { rev: 1 });
      await answer(page, reset, 200, {});
      await answer(page, await pending(page, 'GET', '/api/roles'), 200, ROLES.filter(item => item.role_key !== 'analyst'));
      await page.waitForFunction(() => document.querySelector('#role-editor [name=body]')?.value === 'reviewer instructions');
      assert.deepEqual(await shown(page).then(({ open, selected }) => ({ open, selected })), { open: true, selected: ['reviewer'] }, 'after a reset the role stays open on its stored values');
      await page.close();
    }
    // The Harnesses page saves the same roles: its event is read here while no editor is open and ignored while one is; ours is not read back.
    {
      const page = await mount();
      const reads = () => count(page, 'GET', '/api/roles');
      const before = await reads();
      await page.evaluate(() => document.dispatchEvent(new CustomEvent('role-defaults-change', { detail: { source: {} } })));
      await page.waitForFunction(before => window.__requests.filter(request => request.path === '/api/roles').length === before + 1, {}, before);
      await click(page, '#roles-cards [data-role-key=worker] .role-card-edit');
      await type(page, '#role-editor [name=label]', 'Mid-edit');
      await page.evaluate(() => document.dispatchEvent(new CustomEvent('role-defaults-change', { detail: { source: {} } })));
      await settle(page);
      assert.deepEqual([await reads(), (await shown(page)).label], [before + 1, 'Mid-edit'], 'an open editor is left alone');
      await page.close();
    }
    // Destroying the page during a held save: the answer draws and reads nothing, and no listener is left.
    {
      const page = await mount();
      await click(page, '#roles-cards [data-role-key=analyst] .role-card-edit');
      await type(page, '#role-editor [name=label]', 'Gone');
      await page.evaluate(() => { document.querySelector('#role-editor').requestSubmit(); });
      const put = await pending(page, 'PUT', '/api/roles/role_analyst');
      await page.evaluate(() => window.__page.destroy());
      const made = await page.evaluate(() => window.__requests.length);
      await answer(page, put, 200, { id: 'role_analyst' });
      await page.evaluate(() => document.dispatchEvent(new CustomEvent('role-defaults-change', { detail: { source: {} } })));
      await settle(page);
      assert.deepEqual(await page.evaluate(() => [window.__requests.length, document.querySelector('#settings-roles').childElementCount, window.__events.length]), [made, 0, 1], 'nothing is read, drawn or announced after destroy (the one event is the test\'s own)');
      await page.close();
    }
    // Default agent effort: a select beside the harness and model offers "Harness default" and that model's levels, "No effort control" (disabled) for a
    // model with none; a model change drops a level the new model lacks, and the saved body carries the level only when one is set.
    {
      const effortAuto = { ...AUTO, 'GET /api/spawn-catalog?machine_id=m1': { tools: [{ launcher_id: 'l1', label: 'Codex', models: [{ id: 'a', label: 'A', effort_levels: ['low', 'high'] }, { id: 'b', label: 'B', effort_levels: [] }, { id: 'c', label: 'C', effort_levels: ['high', 'max'] }] }] } };
      const off = await mount({ auto: effortAuto, effort: false });
      await click(off, '#roles-cards [data-role-key=leader] .role-card-edit');
      await click(off, '#role-editor [aria-label="Add default agent"]');
      assert.equal(await off.$('#role-editor [aria-label="Default agent 1 reasoning effort"]'), null, 'the switch off hides the pool effort select');
      await off.close();
      const page = await mount({ auto: effortAuto });
      await click(page, '#roles-cards [data-role-key=leader] .role-card-edit');
      await click(page, '#role-editor [aria-label="Add default agent"]');
      const effort = () => page.$eval('#role-editor [aria-label="Default agent 1 reasoning effort"]', select => ({ options: [...select.options].map(option => [option.value, option.textContent]), value: select.value, disabled: select.disabled, name: select.labels.length > 0 || !!select.getAttribute('aria-label') }));
      assert.deepEqual(await effort(), { options: [['', 'Harness default'], ['low', 'Low'], ['high', 'High']], value: '', disabled: false, name: true });
      await page.select('#role-editor [aria-label="Default agent 1 reasoning effort"]', 'high');
      assert.equal((await effort()).value, 'high');
      assert.equal(await page.evaluate(() => window.__page.hasUnsavedChanges()), true, 'an effort pick is an edit');
      // A model that also offers the level keeps it; one with no levels drops it and disables the select.
      await pick(page, 0, 'Codex · c');
      assert.deepEqual(await effort(), { options: [['', 'Harness default'], ['high', 'High'], ['max', 'Max']], value: 'high', disabled: false, name: true });
      await pick(page, 0, 'Codex · b');
      assert.deepEqual(await effort(), { options: [['', 'No effort control']], value: '', disabled: true, name: true });
      await pick(page, 0, 'Codex · a');
      assert.equal((await effort()).value, '', 'the level dropped with model B does not come back with model A');
      await page.select('#role-editor [aria-label="Default agent 1 reasoning effort"]', 'low');
      await page.evaluate(() => { delete window.__auto['GET /api/roles']; document.querySelector('#role-editor').requestSubmit(); });
      const put = await pending(page, 'PUT', '/api/roles/role_leader');
      assert.deepEqual(await page.evaluate(index => window.__requests[index].body.default_agents, put), [{ launcher_id: 'l1', model: 'a', effort: 'low' }]);
      await page.close();
    }
    // Default agents: add, order, pick order (only with several), remove, and a choice that is no longer offered.
    {
      const page = await mount();
      await click(page, '#roles-cards [data-role-key=leader] .role-card-edit');
      await type(page, '#role-editor [aria-label="Filter default agent models"]', 'b');
      await click(page, '#role-editor [aria-label="Add default agent"]');
      assert.deepEqual(await models(page), ['l1:b'], 'Add uses the visible filtered choice');
      await page.evaluate(() => { delete window.__auto['GET /api/roles']; document.querySelector('#role-editor').requestSubmit(); });
      const put = await pending(page, 'PUT', '/api/roles/role_leader');
      assert.deepEqual(await page.evaluate(index => window.__requests[index].body.default_agents, put), [{ launcher_id: 'l1', model: 'b' }], 'the filtered choice is saved');
      await page.close();
    }
    {
      const auto = { ...AUTO, 'GET /api/spawn-catalog?machine_id=m1': { tools: [{ tool: 'pi', launcher_id: 'l1', label: 'Pi',
        models: [{ id: 'cloud/flash', label: 'Flash' }, { id: 'local/flash', label: 'Flash' }] }] } };
      const page = await mount({ auto });
      await click(page, '#roles-cards [data-role-key=worker] .role-card-edit');
      await page.waitForFunction(() => document.querySelector('#role-editor .spawn-default-controls'));
      assert.deepEqual(await page.$$eval('#role-editor .spawn-default-row .model-combobox-native option', rows => rows.map(row => [row.textContent, row.title])),
        [['l1 · unknown/a (unavailable)', 'No longer offered by this harness'], ['Pi · cloud/flash', 'Flash · Host'], ['Pi · local/flash', 'Flash · Host']], 'role defaults distinguish providers');
      await page.close();
    }
    {
      // The picker's choices are sorted with compareModelNames inside a group, while a pool's own order is the person's priority: the rows keep
      // the order the person picked (zulu before alpha), and the list offers alpha before zulu.
      const auto = { ...AUTO, 'GET /api/spawn-catalog?machine_id=m1': { tools: [{ tool: 'pi', launcher_id: 'l1', label: 'Pi',
        models: [{ id: 'zulu', label: 'Zulu' }, { id: 'alpha', label: 'Alpha' }] }] } };
      const pooled = { ...AUTO, ...auto, [READ]: ROLES.map(item => item.role_key === 'worker' ? { ...item, default_agents: [{ launcher_id: 'l1', model: 'a' }, { launcher_id: 'l1', model: 'zulu' }, { launcher_id: 'l1', model: 'alpha' }] } : item) };
      const page = await mount({ auto: pooled });
      await click(page, '#roles-cards [data-role-key=worker] .role-card-edit');
      await page.waitForFunction(() => document.querySelector('#role-editor .spawn-default-controls'));
      assert.deepEqual(await page.evaluate(() => [...document.querySelectorAll('#role-editor .spawn-default-row')[0].querySelectorAll('.model-combobox-native option')].map(option => option.textContent)),
        ['l1 · unknown/a (unavailable)', 'Pi · ollama-cloud/alpha', 'Pi · ollama-cloud/zulu'], 'the picker\'s choices are sorted by name, the model it no longer offers stays listed');
      assert.deepEqual(await models(page), ['l1:a', 'l1:zulu', 'l1:alpha'], 'the pool entries keep the person\'s own order');
      await page.close();
    }
    {
      const page = await mount();
      await click(page, '#roles-cards [data-role-key=leader] .role-card-edit');
      const rows = () => models(page);
      assert.deepEqual([await rows(), await page.$('#role-editor select[aria-label="Default agent selection mode"]')], [[], null]);
      await click(page, '#role-editor [aria-label="Add default agent"]');
      assert.deepEqual([await rows(), await page.evaluate(() => document.activeElement.getAttribute('aria-label'))], [['l1:a'], 'Default agent 1 harness and model'], 'Add picks the first choice and focuses it');
      await pick(page, 0, 'Codex · b');
      await click(page, '#role-editor [aria-label="Add default agent"]');
      assert.deepEqual(await rows(), ['l1:b', 'l1:a']);
      assert.notEqual(await page.$('#role-editor select[aria-label="Default agent selection mode"]'), null, 'with several defaults the form offers Pick order');
      // The pick order offers the three modes, the default being In turn; By priority is picked and kept by the select.
      assert.deepEqual(await page.$$eval('#role-editor select[aria-label="Default agent selection mode"] option', options => options.map(option => [option.value, option.textContent.trim()])), [['in_turn', 'In turn'], ['randomly', 'Randomly'], ['priority', 'By priority']], 'the pick order offers In turn, Randomly and By priority');
      assert.equal(await page.$eval('#role-editor select[aria-label="Default agent selection mode"]', select => select.value), 'in_turn', 'a role with no mode saved shows In turn');
      await page.select('#role-editor select[aria-label="Default agent selection mode"]', 'priority');
      assert.equal(await page.$eval('#role-editor select[aria-label="Default agent selection mode"]', select => select.value), 'priority', 'the pick order keeps By priority once picked');
      await click(page, '#role-editor [aria-label="Move default agent 1 down"]');
      assert.deepEqual([await rows(), await page.$eval('#role-editor [aria-label="Move default agent 1 down"]', el => el.disabled)], [['l1:a', 'l1:b'], false]);
      await click(page, '#role-editor [aria-label="Remove default agent 1"]');
      assert.deepEqual([await rows(), await page.evaluate(() => document.activeElement.getAttribute('aria-label')), await page.$('#role-editor select[aria-label="Default agent selection mode"]')], [['l1:b'], 'Default agent 1 harness and model', null], 'removing the second one leaves one and hides Pick order');
      await click(page, '#roles-cards [data-role-key=worker] .role-card-edit');
      await page.waitForFunction(() => document.querySelector('#role-editor [name=label]').value === 'Worker');
      assert.deepEqual(await rows(), ['l1:a'], 'a choice that is offered shows as chosen');
      await page.evaluate(() => { window.__page.destroy(); });
      await page.close();
      const gone = await mount({ auto: { ...AUTO, 'GET /api/spawn-catalog?machine_id=m1': { tools: [] } } });
      await click(gone, '#roles-cards [data-role-key=worker] .role-card-edit');
      assert.deepEqual(await gone.$$eval('#role-editor .spawn-default-row .model-combobox-native option', options => options.map(option => option.textContent)), ['l1 · unknown/a (unavailable)'], 'a default that is no longer offered stays visible, named as unavailable');
      assert.equal(await gone.$eval('#role-editor [aria-label="Add default agent"]', el => el.disabled), true, 'nothing to add when nothing is offered');
      await gone.close();
    }

    // The Pick order row uses the same .settings-control wrapper as Filter models: on desktop both controls align beside their labels, and on a phone both stack cleanly under them.
    {
      const page = await mount();
      await page.setViewport({ width: 1200, height: 900 });
      await click(page, '#roles-cards [data-role-key=worker] .role-card-edit');
      await page.waitForFunction(() => document.querySelector('#role-editor .spawn-default-controls'));
      await click(page, '#role-editor [aria-label="Add default agent"]');
      await page.waitForFunction(() => document.querySelector('#role-editor select[aria-label="Default agent selection mode"]'));
      const geometry = () => page.evaluate(() => {
        const box = node => { const r = node.getBoundingClientRect(); return { left: Math.round(r.left), right: Math.round(r.right), top: Math.round(r.top), bottom: Math.round(r.bottom), width: Math.round(r.width) }; };
        const find = selector => [...document.querySelectorAll('#role-editor .spawn-defaults .settings-row')].find(row => row.querySelector(selector));
        const measure = row => { const select = row.querySelector('select, input'); const control = row.querySelector(':scope > .settings-control'); return { row: box(row), info: box(row.querySelector('.settings-row-info')), control: control && box(control), select: box(select) }; };
        return { pick: measure(find('select[aria-label="Default agent selection mode"]')), filter: measure(find('[aria-label="Filter default agent models"]')), viewport: window.innerWidth, scrolled: document.documentElement.scrollWidth };
      });
      const desktop = await geometry();
      assert.ok(desktop.pick.control && desktop.filter.control, 'both rows wrap their control in .settings-control');
      assert.equal(desktop.pick.control.right, desktop.filter.control.right, 'the desktop controls share the right edge');
      assert.ok(desktop.pick.info.width >= 180, `the Pick order label keeps a readable width (${desktop.pick.info.width}px)`);
      assert.ok(desktop.pick.control.left >= desktop.pick.info.right, 'the Pick order control sits beside its label without overlap');
      assert.ok(desktop.pick.select.left >= desktop.pick.control.left && desktop.pick.select.right <= desktop.pick.control.right && desktop.pick.select.right <= desktop.pick.row.right, 'the desktop select stays inside its control and row');
      await page.setViewport({ width: 390, height: 844 });
      const phone = await geometry();
      assert.ok(phone.scrolled <= phone.viewport, `the phone form does not scroll sideways (${phone.scrolled} > ${phone.viewport})`);
      for (const [name, measured] of Object.entries({ pick: phone.pick, filter: phone.filter })) {
        assert.ok(measured.control, `${name} keeps its .settings-control on a phone`);
        assert.ok(measured.control.top >= measured.info.bottom, `${name} control stacks below its label`);
        assert.equal(measured.control.left, measured.info.left, `${name} control starts at the row padding`);
        assert.equal(measured.control.right, measured.info.right, `${name} control fills the stacked row`);
        assert.ok(measured.select.left >= measured.control.left && measured.select.right <= measured.control.right, `${name} select stays inside its control`);
      }
      await page.close();
    }
    // The role editor's Compaction override keeps its grouped pair laid out at every width: the
    // unit select shows its whole option text (the id-qualified #role-editor width rules would
    // otherwise fill the row with the select and clip the value input), the input keeps a minimum
    // width, the save/clear buttons wrap below the pair, and the row never overflows sideways.
    for (const width of [1200, 390]) {
      const page = await mount();
      await page.setViewport({ width, height: 900 });
      await click(page, '#roles-cards [data-role-key=worker] .role-card-edit');
      await page.waitForSelector('#role-editor .compaction-choice select:not([disabled])');
      const layout = await page.evaluate(() => {
        const row = [...document.querySelectorAll('#role-editor .settings-row')].find(node => node.querySelector('.compaction-choice'));
        const choice = row.querySelector('.compaction-choice');
        const select = choice.querySelector('select');
        const input = choice.querySelector('input');
        const choiceBox = choice.getBoundingClientRect();
        return {
          choiceDisplay: getComputedStyle(choice).display,
          pairSideBySide: input.getBoundingClientRect().left >= select.getBoundingClientRect().right - 2,
          selectReadable: select.scrollWidth <= select.clientWidth,
          selectWide: select.getBoundingClientRect().width > 40,
          inputWideEnough: input.getBoundingClientRect().width >= 44,
          buttonsBelowPair: ['Save override', 'Clear override'].every(name => {
            const button = [...row.querySelectorAll('button')].find(node => node.textContent === name);
            return !!button && button.getBoundingClientRect().top >= choiceBox.bottom - 1;
          }),
          rowOverflow: row.scrollWidth > row.clientWidth,
          choiceOverflow: choice.scrollWidth > choice.clientWidth + 1,
          insideForm: choice.getBoundingClientRect().right <= document.querySelector('#role-editor').getBoundingClientRect().right + 1,
        };
      });
      assert.deepEqual(layout, { choiceDisplay: 'flex', pairSideBySide: true, selectReadable: true, selectWide: true, inputWideEnough: true, buttonsBelowPair: true, rowOverflow: false, choiceOverflow: false, insideForm: true }, `${width}px keeps the role editor's override pair laid out: ${JSON.stringify(layout)}`);
      await page.close();
    }
    // A changed built-in prompt shows a quiet marker, an explicit comparison, and two icon actions.
    {
      const changed = ROLES.map(item => item.role_key === 'worker' ? { ...item, default_body_changed: true, default_body: 'new default instructions' } : item);
      const page = await mount({ auto: { ...AUTO, [READ]: changed } });
      assert.deepEqual(await page.$eval('[data-role-key=worker] .role-default-marker', el => [el.querySelector('svg') !== null, el.title, el.getAttribute('aria-label')]),
        [true, 'The default prompt has changed since you edited this role', 'The default prompt has changed since you edited this role']);
      assert.equal(await page.$('[data-role-key=reviewer] .role-default-marker'), null);
      await click(page, '#roles-cards [data-role-key=worker] .role-card-edit');
      assert.match(await page.$eval('#role-default-change', el => el.textContent), /We do not know which default this was based on/);
      assert.equal(await page.$eval('#role-default-change pre', el => el.textContent), '- worker instructions\n+ new default instructions');
      assert.deepEqual(await page.$$eval('#role-default-change button', buttons => buttons.map(button => [button.getAttribute('aria-label'), button.title, !!button.querySelector('svg'), button.textContent.trim()])),
        [['Use the new default', 'Use the new default', true, ''], ['Keep my version', 'Keep my version', true, '']]);
      await click(page, '[aria-label="Use the new default"]');
      await dialog(page);
      await click(page, '#app-dialog .app-dialog-cancel');
      assert.equal(await count(page, 'POST', '/api/roles/role_worker/use-default'), 0);
      await click(page, '[aria-label="Keep my version"]');
      const keep = await pending(page, 'POST', '/api/roles/role_worker/keep-default');
      assert.deepEqual(await page.evaluate(index => window.__requests[index].body, keep), { rev: 4 });
      await page.evaluate(() => { delete window.__auto['GET /api/roles']; });
      await answer(page, keep, 200, { rev: 5 });
      await answer(page, await pending(page, 'GET', '/api/roles'), 200, ROLES);
      await page.waitForFunction(() => !document.querySelector('[data-role-key=worker] .role-default-marker'));
      await page.close();
      const usePage = await mount({ auto: { ...AUTO, [READ]: changed } });
      await click(usePage, '#roles-cards [data-role-key=worker] .role-card-edit');
      await click(usePage, '[aria-label="Use the new default"]');
      await dialog(usePage);
      await click(usePage, '#app-dialog .app-dialog-ok');
      const use = await pending(usePage, 'POST', '/api/roles/role_worker/use-default');
      assert.deepEqual(await usePage.evaluate(index => window.__requests[index].body, use), { rev: 4 });
      await usePage.evaluate(() => { delete window.__auto['GET /api/roles']; });
      await answer(usePage, use, 200, { rev: 5 });
      await answer(usePage, await pending(usePage, 'GET', '/api/roles'), 200, ROLES);
      await usePage.waitForFunction(() => !document.querySelector('[data-role-key=worker] .role-default-marker'));
      await usePage.close();
      const based = changed.map(item => item.role_key === 'worker' ? { ...item, default_body_base: 'previous shipped instructions' } : item);
      const basedPage = await mount({ auto: { ...AUTO, [READ]: based } });
      await click(basedPage, '#roles-cards [data-role-key=worker] .role-card-edit');
      assert.equal(await basedPage.$eval('#role-default-change pre', el => el.textContent), '- previous shipped instructions\n+ new default instructions');
      assert.match(await basedPage.$eval('#role-default-change', el => el.textContent), /default you edited against/);
      await basedPage.close();
    }
    assert.deepEqual(errors, [], 'no page errors');
    console.log('roles page tests passed');
  } finally {
    await browser.close();
    server.close();
  }
}

main().catch(error => { console.error(error); process.exit(1); });
