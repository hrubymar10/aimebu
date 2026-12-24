// A room's and a project's settings in the real app on a scratch server: the dialog is the shared settings shell, so every level has an address
// (#room/<id>/settings/<category>[/<sub>], and #project/<id>/settings/... for the project's categories of a home room), Back and Forward walk the levels, a link
// opens the dialog where it points, search finds a setting in a category nobody opened, a phone stacks the levels with a back arrow, and closing and reopening at
// once never loses the dialog. A task room has no project categories; a home room has no Leave & remove. Part of `make test-ui`.
const { gotoPage, rootedEvaluate } = require('./page-goto.cjs');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { execFileSync } = require('node:child_process');
const { scratch, OWNER } = require('./scratch-server.cjs');

async function main() {
  const server = await scratch({ env: { AIMEBU_EMBEDDED_SUPERVISOR: '1' } });
  try {
    const context = await server.context();
    const page = await server.open({ width: 1280, height: 900, context });
    await gotoPage(page, server.origin);
    await page.waitForSelector('#login-view:not([hidden])');
    await page.type('#login-form [name=login]', OWNER.login); await page.type('#login-form [name=password]', OWNER.password);
    await page.$eval('#login-form', form => form.requestSubmit());
    await page.waitForFunction(() => document.querySelector('#welcome-continue') || !document.querySelector('#app-view').hidden);
    if (await page.$('#welcome-continue')) { await page.waitForSelector('#welcome-continue:not([inert])'); await page.click('#welcome-continue'); }
    await page.waitForSelector('#app-view:not([hidden])');
    const call = (url, method, payload) => page.evaluate(async (url, method, payload) => {
      const csrf = (await (await fetch('/api/me')).json()).csrf_token;
      const response = await fetch(url, { method, headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': csrf }, body: payload ? JSON.stringify(payload) : undefined });
      const text = await response.text(); return { status: response.status, body: text ? JSON.parse(text) : null };
    }, url, method, payload);
    const folder = fs.mkdtempSync(path.join(fs.realpathSync(os.tmpdir()), 'room-settings-')); execFileSync('git', ['init', '-q'], { cwd: folder });
    const project = (await call('/api/projects', 'POST', { name: 'Settings nav', folder })).body;
    const rooms = (await call(`/api/projects/${project.id}/rooms`, 'GET')).body;
    const home = rooms.find(room => room.kind === 'home');
    const task = (await call(`/api/projects/${project.id}/rooms`, 'POST', { kind: 'task', title: 'A task', parent_id: home.id })).body;
    assert.equal((await call('/api/me/preferences', 'PUT', { preferences: { harness_setup_skipped: '1' } })).status, 200);
    await page.reload(); await page.waitForSelector('#app-view:not([hidden])');

    const settle = (target = page) => rootedEvaluate(target, () => new Promise(resolve => setTimeout(resolve, 350)));
    const openRoom = async (id, target = page) => {
      await target.waitForSelector(`[data-room-id="${id}"] .room-item-name`);
      await target.evaluate(id => document.querySelector(`[data-room-id="${id}"] .room-item-name`).click(), id);
      await target.waitForFunction(id => location.hash === `#${id}`, {}, id); await settle(target);
    };
    const state = (target = page) => target.evaluate(() => {
      const dialog = document.querySelector('#room-info-dialog');
      return { hash: location.hash, open: dialog.open, category: dialog.dataset.category, view: dialog.dataset.view, title: document.querySelector('#room-info-title').textContent, history: history.length };
    });
    const shown = (selector, target = page) => target.evaluate(selector => { const node = document.querySelector(selector); return !!node && node.getClientRects().length > 0; }, selector);
    const tabs = (target = page) => target.$$eval('#room-info-dialog .settings-nav-item', nodes => nodes.map(node => node.id.replace(/^room-info-|-tab$/g, '')));
    const click = async (selector, target = page) => { await target.$eval(selector, el => el.click()); await settle(target); };
    const back = async (target = page) => { await target.evaluate(() => history.back()); await settle(target); };
    const project_ = `#project/${project.id}/settings`, room_ = id => `#room/${id}/settings`;

    // A home room: the project's categories above the room's. Opening gives the dialog an address, and the title says it is the project's.
    await openRoom(home.id);
    const before = (await state()).history;
    await click('#room-info');
    assert.deepEqual(await state(), { hash: room_(home.id), open: true, category: 'details', view: 'list', title: 'Project settings', history: before + 1 }, 'opening: its own address, the project General shown on a wide screen');
    await page.waitForFunction(() => document.querySelector('#room-info-danger-tab')); // the project's lifecycle controls arrive with the project
    // The search box's text starts to the right of its magnifier: a generic dialog input rule must not reset the shared search padding.
    const searchClear = async what => assert.equal(await page.$eval('#room-info-search', input => {
      const icon = input.parentElement.querySelector('.settings-icon').getBoundingClientRect();
      return input.getBoundingClientRect().left + parseFloat(getComputedStyle(input).paddingLeft) + parseFloat(getComputedStyle(input).borderLeftWidth) >= icon.right;
    }), true, what + ': the search text starts clear of the magnifier icon');
    await searchClear('project settings');
    // Structural guard: every block the dialog renders belongs to exactly one category of the registry. The dialog hides what the shown
    // category lists and leaves the rest (room-panel/page.js applyBlocks), so a section no category lists would show under every category.
    // The blocks are read from the rendered dialog: the project page's children and the room section's, minus the container that holds the
    // project page, the dialog's error line and the anonymous hosts the pages mount into.
    await page.waitForFunction(() => document.querySelector('#project-commit-guard-section') && document.querySelector('#project-command-env-section') && document.querySelector('#project-reclaimable-build-dirs-section'));
    const ownerless = await rootedEvaluate(page, async () => {
      const { ROOM_REGISTRY } = await import('/js/pages/shell/room-registry.js');
      const body = document.querySelector('#project-settings-body'), room = document.querySelector('#room-info-content');
      const owners = node => ROOM_REGISTRY.categories.filter(category => category.blocks.some(selector => node.matches(selector)));
      return [...body.children, ...room.children]
        .filter(node => !node.contains(body) && node.getAttribute('role') !== 'alert' && (node.id || node.className))
        .map(node => [node.id || `.${node.className}`, owners(node).map(owner => owner.id).join('+') || '(none)'])
        .filter(([id, owner]) => owner === '(none)' || owner.includes('+'));
    });
    assert.deepEqual(ownerless, [], 'every block the dialog renders belongs to exactly one category of the registry');
    assert.deepEqual(await tabs(), ['details', 'project-agents', 'team-flow', 'recovery', 'commands-git', 'limits', 'sessions', 'danger', 'general', 'members', 'notifications', 'agents', 'memory', 'workspace'],
      'a home room: the project categories, then the room\'s without Leave & remove (a home room cannot be archived, left or deleted as a room)');
    assert.deepEqual([await shown('#project-details'), await shown('#room-rename-form'), await shown('#room-member-list')], [true, false, false], 'only the category\'s blocks are shown');
    await click('#room-info-members-tab');
    assert.equal((await state()).hash, room_(home.id) + '/members');
    assert.deepEqual([await shown('#room-member-list'), await shown('#project-details')], [true, false]);
    assert.equal(await page.$('#room-member-list h3'), null, 'the Members category does not repeat its own name as a heading');
    await click('#room-info-limits-tab');
    assert.equal((await state()).hash, `${project_}/limits`, 'a project category is under the project');
    assert.deepEqual([await shown('#project-usage-limit'), await shown('#project-usage')], [true, true]);
    await click('#room-info-agents-tab');
    await click('.settings-sub-row:last-child');
    assert.equal((await state()).hash, room_(home.id) + '/agents/schedules');
    assert.equal(await page.$eval('#room-schedules', el => el.getClientRects().length > 0), true, 'the subcategory opens its own page holding its block');
    // Back walks the levels in reverse; Forward walks them again.
    await back();
    assert.deepEqual([(await state()).hash, (await state()).category], [room_(home.id) + '/agents', 'agents']);
    await back();
    assert.deepEqual([(await state()).hash, (await state()).category], [`${project_}/limits`, 'limits']);
    await page.evaluate(() => history.forward()); await settle();
    assert.equal((await state()).hash, room_(home.id) + '/agents', 'Forward goes down again');
    await back(); await back(); await back();
    assert.deepEqual([(await state()).hash, (await state()).open], [room_(home.id), true]);
    await back();
    assert.deepEqual([(await state()).hash, (await state()).open], [`#${home.id}`, false], 'Back from the first level closes it and the room is in the address again');
    // The close button from a deep level walks the entries back the same way; Escape closes too.
    await click('#room-info'); await click('#room-info-members-tab'); await click('#room-info-notifications-tab');
    // A save of the notify level that completes with the room gone (the room is left while the save is under way) re-enables the two
    // selects as the hand-built settings did, and the pending choice gives way to what the room as the list knows it says.
    await page.evaluate(() => { document.querySelector('#room-notify-level').value = 'mentions'; document.querySelector('#room-notify-level').dispatchEvent(new Event('change', { bubbles: true })); });
    await click('#room-info-close'); // the room is left (the page goes away) before the save answers
    await page.waitForFunction(id => location.hash === `#${id}`, {}, home.id);
    await settle();
    await click('#room-info'); await click('#room-info-notifications-tab');
    await page.waitForFunction(() => document.querySelector('#room-notify-level').disabled === false, {}, );
    assert.equal(await page.$eval('#room-notify-level', node => node.disabled), false, 'a save answered with no room re-enables the selects');
    assert.equal(await page.$eval('#room-notify-mute', node => node.disabled), false, 'a save answered with no room re-enables the mute');
    await click('#room-info-close');
    await page.waitForFunction(id => location.hash === `#${id}`, {}, home.id);
    assert.equal((await state()).open, false);
    await click('#room-info');
    await page.keyboard.press('Escape'); await settle();
    assert.deepEqual([(await state()).hash, (await state()).open], [`#${home.id}`, false]);

    // The project's role prompt extensions belong to the Agents category alone; a category shows only its own blocks.
    await click('#room-info'); await click('#room-info-limits-tab');
    assert.equal(await shown('#project-role-prompts'), false, 'limits does not show the role prompt extensions');
    await click('#room-info-details-tab');
    assert.equal(await shown('#project-role-prompts'), false, 'General does not show the role prompt extensions');
    await click('#room-info-project-agents-tab');
    assert.deepEqual([await shown('#project-role-prompts'), await shown('#project-max-live-agents')], [true, true], 'Agents shows the role prompt extensions and the live agents limit');
    // The pause, stop and resume buttons keep their icon and label inside their box.
    assert.deepEqual(await page.$$eval('#project-scope-control .btn-glyph', nodes => nodes.filter(node => { const box = node.getBoundingClientRect(), label = node.querySelector('span:not(.icon-mask)').getBoundingClientRect(); return label.top < box.top || label.bottom > box.bottom; }).map(node => node.dataset.scopeAction)), [], 'no button label spills out of its button');
    // The live agents limit is saved when the person is done with the field, not on every key.
    const liveAgents = async () => (await call(`/api/projects/${project.id}/settings`, 'GET')).body.max_live_agents;
    const liveBefore = await liveAgents();
    await page.$eval('#project-max-live-agents', el => { el.value = '25'; el.dispatchEvent(new Event('input', { bubbles: true })); });
    await settle();
    assert.equal(await liveAgents(), liveBefore, 'typing alone saves nothing');
    await page.$eval('#project-max-live-agents', el => el.dispatchEvent(new Event('change', { bubbles: true })));
    await settle();
    assert.equal(await liveAgents(), 25, 'the change is saved through the project settings');
    // Out of range, or refused by the server: the field shows the saved value again, and nothing is saved on a refusal.
    const field = () => page.$eval('#project-max-live-agents', el => el.value);
    await page.$eval('#project-max-live-agents', el => { el.value = '500'; el.dispatchEvent(new Event('change', { bubbles: true })); });
    await settle();
    assert.deepEqual([await field(), await liveAgents()], ['25', 25], 'an out-of-range value gives way to the saved one');
    await page.evaluate(() => { const real = window.fetch; window.fetch = (url, options = {}) => (options.method === 'PUT' && /\/settings$/.test(String(url)) ? Promise.resolve(new Response(JSON.stringify({ error: 'refused' }), { status: 409, headers: { 'Content-Type': 'application/json' } })) : real(url, options)); window.__realFetch = real; });
    await page.$eval('#project-max-live-agents', el => { el.value = '40'; el.dispatchEvent(new Event('change', { bubbles: true })); });
    await settle();
    await page.evaluate(() => { window.fetch = window.__realFetch; });
    assert.deepEqual([await field(), await liveAgents()], ['25', 25], 'a refused save shows the saved value again');
    // The category head scrolls with the settings; it is not a pinned block that the content slides under.
    const headTop = () => page.$eval('#room-info-dialog .settings-cat-host', el => el.getBoundingClientRect().top);
    const top0 = await headTop();
    await page.$eval('#room-info-dialog .settings-body', el => { el.scrollTop = 400; });
    await page.$eval('#room-info-dialog .settings-section.active', el => { el.scrollTop = 400; });
    await settle();
    assert.ok(await headTop() < top0 - 100, 'scrolling the category moves its subcategory rows away with the content');
    // Nothing is pinned between the top bar and the scrolled settings: the point just under the bar is the content, not the subcategory rows.
    assert.equal(await page.evaluate(() => { const bar = document.querySelector('#room-info-dialog .settings-body-header').getBoundingClientRect(); return !!document.elementFromPoint(bar.left + bar.width / 2, bar.bottom + 10)?.closest('.settings-cat-host'); }), false, 'the subcategory rows do not sit over the scrolled settings');
    await page.$eval('#room-info-dialog .settings-body', el => { el.scrollTop = 0; });
    await page.$eval('#room-info-dialog .settings-section.active', el => { el.scrollTop = 0; });
    await click('#room-info-close');

    // The project's danger zone is the owner's, and the usage link goes from the room's usage to the project's.
    await click('#room-info'); await click('#room-info-danger-tab');
    assert.deepEqual([await shown('#project-lifecycle'), await shown('#project-archive')], [true, true]);
    await click('#room-info-workspace-tab');
    assert.equal(await shown('#room-usage-project'), true, 'a home room links its usage to the project\'s');
    assert.equal(await page.$eval('#room-usage-project', el => [el.getAttribute('aria-label'), el.title, el.textContent.trim()]).then(list => list.join('|')), 'Project usage|Project usage|', 'an icon with a tooltip, no text');
    await click('#room-usage-project');
    assert.deepEqual([(await state()).hash, (await state()).category], [`${project_}/limits/usage`, 'limits']);
    await click('#room-info-close');

    // Commands & Git: the three agent-command sections belong to this category alone, on the category's page and on each sub page.
    await click('#room-info'); await click('#room-info-commands-git-tab');
    assert.equal((await state()).hash, `${project_}/commands-git`);
    assert.deepEqual([await shown('#project-commit-guard-section'), await shown('#project-command-env-section'), await shown('#project-reclaimable-build-dirs-section')], [true, true, true], 'the category shows its three sections');
    assert.deepEqual([await shown('#project-details'), await shown('#project-usage-limit'), await shown('#project-recovery')], [false, false, false], 'and no other category\'s blocks');
    await click('.settings-sub-row'); // the first: Commit guard
    assert.equal((await state()).hash, `${project_}/commands-git/commit-guard`);
    assert.deepEqual([await shown('#project-commit-guard-section'), await shown('#project-command-env-section')], [true, false], 'a sub page holds its own block alone');
    await back();
    assert.equal((await state()).hash, `${project_}/commands-git`);
    await click('#room-info-close');

    // A task room has the room's categories only, and the room's own lifecycle.
    await openRoom(task.id);
    await click('#room-info');
    assert.deepEqual([(await state()).title, (await state()).category, (await state()).hash], ['A task · Room settings', 'general', room_(task.id)], 'the header names the room it is about');
    assert.deepEqual(await tabs(), ['general', 'members', 'notifications', 'agents', 'memory', 'workspace', 'leave']);
    assert.equal(await shown('#room-usage-project'), false, 'a task room has no project usage to link');
    await click('#room-info-leave-tab');
    await searchClear('room settings');
    assert.deepEqual([await shown('#room-lifecycle'), await shown('#room-remove')], [true, true]);
    await click('#room-info-close');

    // Search finds a setting in a category nobody opened, and a click opens it with its row marked; a project setting is found only in a home room.
    {
      await click('#room-info');
      const type = async text => { await page.$eval('#room-info-search', (input, text) => { input.value = text; input.dispatchEvent(new Event('input', { bubbles: true })); }, text); await settle(); };
      await type('schedule');
      assert.deepEqual(await page.$$eval('.settings-result-path', rows => rows.map(row => row.textContent)), ['Room \u203a Agents \u203a Schedules', 'Room \u203a Agents']);
      await page.$eval('.settings-result', el => el.click()); await settle();
      assert.equal((await state()).hash, room_(task.id) + '/agents/schedules', 'a hit inside a sub opens the sub page');
      assert.equal(await page.$eval('#room-schedules', el => !!el.closest('.settings-flash') || el.classList.contains('settings-flash')), true, 'the opened setting is marked for a moment');
      assert.equal(await page.$eval('#room-info-search', el => el.value), '', 'the box is empty again');
      await type('recoveries');
      assert.equal(await page.$eval('#room-info-results-empty', el => el.textContent.includes('No settings match')), true, 'a project setting is not found in a task room');
      await type('');
      await click('#room-info-close');
      await openRoom(home.id); await click('#room-info');
      await type('environment passed to commands');
      assert.ok((await page.$$eval('.settings-result-path', rows => rows.map(row => row.textContent))).includes('Project \u203a Commands & Git \u203a Environment passed to commands'), 'search finds a setting of the new category');
      await page.$eval('#room-info-search', input => { input.value = 'revi'; input.dispatchEvent(new Event('input', { bubbles: true })); }); await settle();
      for (const width of [1280, 390]) {
        await page.setViewport({ width, height: 900 });
        for (const theme of ['dark', 'light', 'high-contrast-dark', 'high-contrast-light', 'blue-dark', 'blue-light', 'green-dark', 'green-light', 'red-dark', 'red-light']) {
          const searchLayout = await page.evaluate(theme => {
            document.documentElement.dataset.theme = theme;
            return [...document.querySelectorAll('#room-info-results .settings-result')].map(row => {
              const path = row.querySelector('.settings-result-path');
              return { row: row.getBoundingClientRect().toJSON(), path: path.getBoundingClientRect().toJSON(),
                pathWidth: path.scrollWidth, visibleWidth: path.clientWidth, lineHeight: getComputedStyle(path).lineHeight, title: row.title };
            });
          }, theme);
          assert.ok(searchLayout.length >= 2, `${theme}, ${width}: project search has adjacent results for revi`);
          for (let index = 0; index < searchLayout.length; index += 1) {
            const result = searchLayout[index];
            assert.ok(result.path.bottom <= result.row.bottom, `${theme}, ${width}: breadcrumb fits inside its row: ${JSON.stringify(result)}`);
            assert.ok(result.path.height <= parseFloat(result.lineHeight) + 1, `${theme}, ${width}: breadcrumb stays on one line`);
            if (index + 1 < searchLayout.length) assert.ok(result.row.bottom <= searchLayout[index + 1].row.top, `${theme}, ${width}: result rows do not overlap`);
          }
        }
      }
      await page.setViewport({ width: 1280, height: 900 });
      await page.evaluate(() => document.documentElement.removeAttribute('data-theme'));
      const resultCount = await page.$$eval('#room-info-results .settings-result', rows => rows.length);
      for (let index = 0; index < resultCount; index += 1) {
        await page.hover(`#room-info-results .settings-result:nth-child(${index + 1})`); await settle();
        const tooltip = await page.$eval(`#room-info-results .settings-result:nth-child(${index + 1})`, row => {
          const path = row.querySelector('.settings-result-path');
          return { actual: row.title, expected: path.scrollWidth > path.clientWidth ? path.textContent : '' };
        });
        assert.equal(tooltip.actual, tooltip.expected, 'a native breadcrumb tooltip appears only while its text is truncated');
      }
      await page.$eval('#room-info-search', input => { input.value = 'recoveries'; input.dispatchEvent(new Event('input', { bubbles: true })); }); await settle();
      assert.ok((await page.$$eval('.settings-result-path', rows => rows.map(row => row.textContent))).includes("Project › Recovery & worktrees › Route workers' recoveries and asks to their manager first"));
      await page.hover('#room-info-results .settings-result'); await settle();
      const longBreadcrumb = await page.$eval('#room-info-results .settings-result', row => {
        const path = row.querySelector('.settings-result-path');
        return { clipped: path.scrollWidth > path.clientWidth, title: row.title, path: path.textContent };
      });
      assert.ok(longBreadcrumb.clipped, 'the long breadcrumb is truncated');
      assert.equal(longBreadcrumb.title, longBreadcrumb.path, 'the truncated breadcrumb has a native tooltip');
      await page.$eval('.settings-result', el => el.click()); await settle();
      assert.equal((await state()).hash, `${project_}/recovery`);
      assert.equal(await shown('#worker-recovery-to-lead'), true);
      await click('#room-info-close');
    }

    // A link opens the dialog where it points, once the room is open, and closing it does not leave the app: the entry becomes the room's.
    for (const [hash, category, open] of [[`${room_(task.id)}/notifications`, 'notifications', '#room-notify-level'], [`${project_}/limits`, 'limits', '#project-usage-limit'], [`${project_}`, 'details', '#project-details']]) {
      const linked = await server.open({ width: 1280, height: 900, context });
      await gotoPage(linked, `${server.origin}/${hash}`);
      await linked.waitForSelector('#app-view:not([hidden])');
      await linked.waitForFunction(() => document.querySelector('#room-info-dialog').open);
      await settle(linked);
      const opened = await state(linked);
      assert.deepEqual([opened.hash, opened.category], [hash, category], `a link opens the category it names and keeps its address: ${hash}`);
      assert.equal(await shown(open, linked), true);
      await click('#room-info-close', linked);
      await linked.waitForFunction(() => !location.hash.includes('settings'));
      assert.deepEqual([(await state(linked)).open, (await state(linked)).hash.startsWith('#rm_') || (await state(linked)).hash.length > 1], [false, true], 'closing it stays in the app, in a room');
      await linked.close();
    }
    // A plain room link is still a room, and a link for a project category in a task room opens the room's dialog at what exists.
    {
      const plain = await server.open({ width: 1280, height: 900, context });
      await gotoPage(plain, `${server.origin}/#${task.id}`);
      await plain.waitForSelector('#app-view:not([hidden])'); await settle(plain);
      assert.deepEqual([await plain.evaluate(() => document.querySelector('#room-info-dialog').open), await plain.evaluate(() => document.querySelector('#room-title').textContent)], [false, 'A task'], 'a room address opens the room, not its settings');
      await plain.close();
    }

    // A Forward entry for another room's settings must not leave that stale address over the room now on screen.
    {
      const routed = await server.open({ width: 1280, height: 900, context });
      await gotoPage(routed, `${server.origin}/#${task.id}`);
      await routed.waitForSelector('#app-view:not([hidden])');
      await routed.waitForFunction(id => document.querySelector('#room-title').textContent === 'A task' && location.hash === `#${id}`, {}, task.id);
      await click('#room-info', routed);
      await click('#room-info-members-tab', routed);
      await click('#room-info-close', routed);
      await routed.waitForFunction(id => location.hash === `#${id}`, {}, task.id);
      await openRoom(home.id, routed);
      await routed.evaluate(() => history.forward()); await settle(routed);
      assert.deepEqual([(await state(routed)).hash, (await state(routed)).open], [`#${home.id}`, false], 'Forward to the previous room settings keeps the selected room address');
      await routed.close();
    }

    // Close and reopen at once: the history walk of the close is asynchronous, and its popstate must not close the dialog opened right after it.
    {
      const stays = await rootedEvaluate(page, async () => {
        const dialog = document.querySelector('#room-info-dialog'), toggle = document.querySelector('#room-info');
        const wait = ms => new Promise(resolve => setTimeout(resolve, ms));
        const failures = [];
        if (!dialog.open) toggle.click();
        for (let round = 0; round < 20; round += 1) {
          if (!dialog.open) { toggle.click(); await wait(50); }
          document.querySelector('#room-info-notifications-tab').click(); await wait(20);
          document.querySelector('#room-info-close').click();
          if (round % 2 === 0) toggle.click(); else { await Promise.resolve(); toggle.click(); }
          await wait(600);
          if (!dialog.open || !location.hash.includes('/settings')) failures.push({ round, open: dialog.open, hash: location.hash });
        }
        if (dialog.open) document.querySelector('#room-info-close').click();
        return failures;
      });
      assert.deepEqual(stays, [], 'a close followed at once by an open leaves the dialog open, 20 times');
      await page.waitForFunction(() => !document.querySelector('#room-info-dialog').open);
      await settle();
    }

    // A phone: the list first, a category a level down with a back arrow and a centred title; Back and the arrow agree.
    await page.setViewport({ width: 390, height: 844 });
    await click('#room-info');
    assert.deepEqual([(await state()).hash, (await state()).view], [room_(home.id), 'list'], 'on a phone the dialog opens on the list');
    assert.equal(await shown('#room-info-content'), false, 'and the categories fill the screen, not their content');
    await click('#room-info-danger-tab');
    assert.deepEqual(await page.$eval('#room-remove', node => [getComputedStyle(node.querySelector('.room-action-text')).display !== 'none', node.querySelector('.room-action-text').textContent]), [true, 'Delete room'], 'on a phone Delete room names its action in the button');
    await click('#room-info-back');
    await click('#room-info-members-tab');
    assert.deepEqual([(await state()).hash, (await state()).view, (await state()).title], [room_(home.id) + '/members', 'section', 'Members']);
    await click('#room-info-back');
    assert.deepEqual([(await state()).hash, (await state()).view], [room_(home.id), 'list'], 'the arrow goes up a level (a step back in the history)');
    await click('#room-info-notifications-tab');
    await back();
    assert.deepEqual([(await state()).hash, (await state()).view], [room_(home.id), 'list'], 'Back goes up a level too');
    await click('#room-info-nav-close');
    await page.waitForFunction(id => location.hash === `#${id}`, {}, home.id);
    assert.equal((await state()).open, false);

    // A save that answers with no room (the room was left while the save was under way) still re-enables the two selects, as the
    // hand-built settings re-enabled them directly; the section keeps the tree it drew.
    const modulePage = await server.open({ width: 900, height: 700 });
    await gotoPage(modulePage, server.origin);
    const state2 = await rootedEvaluate(modulePage, async () => {
      const before = document.createElement('p'); document.body.append(before);
      const { RoomNotifySettings } = await import('/js/room-notify-settings.js');
      const room = { notify: 'default', muted_until: '' };
      let release;
      const gate = new Promise(resolve => { release = resolve; });
      const panel = new RoomNotifySettings(before, () => gate, () => null);
      panel.render(room);
      const level = () => panel.section.querySelector('#room-notify-level'), mute = () => panel.section.querySelector('#room-notify-mute');
      const mid = { disabledBefore: [level().disabled, mute().disabled] };
      let failure = null;
      const pending = panel.change('notify', 'mentions').catch(error => { failure = String(error); });
      await new Promise(resolve => setTimeout(resolve, 20));
      const inFlight = [level().disabled, mute().disabled, level().value, failure === undefined ? null : failure, panel.busy, panel.pending && panel.pending.field];
      release(true);
      await pending;
      await new Promise(resolve => setTimeout(resolve, 20));
      const done = { disabledAfter: [level().disabled, mute().disabled], status: panel.section.querySelector('.room-notify-status').textContent, sectionStillThere: panel.section.isConnected };
      return { mid, inFlight, done };
    });
    assert.deepEqual(state2.mid.disabledBefore, [false, false], 'the selects start enabled');
    assert.deepEqual(state2.inFlight, [true, true, 'mentions', null, true, 'notify'], 'the selects lock while the save is out and show the pending choice');
    assert.deepEqual(state2.done.disabledAfter, [false, false], 'the answer with no room re-enables both selects');
    assert.equal(state2.done.status, 'Saved.', 'the status says the save went through');
    assert.equal(state2.done.sectionStillThere, true, 'the section keeps its tree');
    await modulePage.close();

    assert.deepEqual(server.errors, [], `the page reported errors: ${server.errors.join(' | ')}`);
    console.log('room settings nav page: ok');
  } finally {
    await server.stop();
  }
}

main().catch(error => { console.error(error); process.exit(1); });
