// The top bar's overflow menu against a scratch server: on a narrow screen the Events, Health, Memory and Sign out buttons are offered in a
// "more" menu whose items forward to the real buttons. Opening, focus, the arrow keys, Escape, a click outside, forwarding, the health mark,
// hidden and badge mirroring, and signing out through it. `AUTH_BINARY` shares a built binary.
const { gotoPage, rootedEvaluate } = require('./page-goto.cjs');
const assert = require('node:assert/strict');
const { scratch, OWNER, MODULES } = require('./scratch-server.cjs');

const APP = '#app-view:not([hidden])';
// Chromium 158 serializes the flex keywords of justify-content and align-* by writing mode ('flex-end' reads 'flow-end'); compare their meaning.
const flexEdge = value => ({ start: 'flex-start', 'flow-start': 'flex-start', end: 'flex-end', 'flow-end': 'flex-end' })[value] ?? value;

async function main() {
  const server = await scratch({ env: MODULES });
  try {
    const page = await server.open({ width: 390, height: 844, context: await server.context() });
    await gotoPage(page, server.origin);
    await page.waitForSelector('#login-view:not([hidden])');
    await page.type('#login-form [name=login]', OWNER.login); await page.type('#login-form [name=password]', OWNER.password);
    await page.$eval('#login-form', form => form.requestSubmit());
    await page.waitForFunction(() => document.querySelector('#welcome-continue') || !document.querySelector('#app-view').hidden);
    if (await page.$('#welcome-continue')) { await page.waitForSelector('#welcome-continue:not([inert])'); await page.click('#welcome-continue'); }
    await page.waitForSelector(APP);
    await page.waitForSelector('#onboarding-view:not([hidden])'); await page.keyboard.press('Escape');
    await page.$eval('#onboarding-view', view => { view.hidden = true; });
    const menu = () => page.evaluate(() => ({ open: !document.querySelector('#more-menu').hidden, expanded: document.querySelector('#more-toggle').getAttribute('aria-expanded'), focus: document.activeElement?.classList.contains('more-item') ? document.activeElement.firstElementChild.textContent : document.activeElement?.id || '', items: [...document.querySelectorAll('#more-menu .more-item')].map(button => [button.firstElementChild.textContent, button.hidden]) }));
    // on a phone the bar tucks controls only when they do not fit, in the order Sign out, System events, Memory, Health
    const bar = () => page.evaluate(() => ({
      tucked: [...document.querySelectorAll('.topbar nav .topbar-tucked')].map(button => button.id),
      more: getComputedStyle(document.querySelector('#more-toggle')).display !== 'none',
      offered: [...document.querySelectorAll('#more-menu .more-item')].filter(button => !button.hidden).map(button => button.firstElementChild.textContent),
      mark: document.querySelector('#more-toggle').classList.contains('has-issues'),
      overflow: document.querySelector('.topbar nav').scrollWidth > document.querySelector('.topbar nav').clientWidth + 1 || document.documentElement.scrollWidth > innerWidth,
    }));
    const settle = () => rootedEvaluate(page, () => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(() => setTimeout(resolve, 50)))));
    // At a phone width the four secondary controls live in the menu before any measuring (the beta.4 review's Q11): the bar keeps the
    // rooms drawer, the Inbox, the bell and Settings, and More shows.
    await page.setViewport({ width: 600, height: 900 }); await settle();
    assert.deepEqual((await bar()).tucked.slice().sort(), ['health-toggle', 'knowledge-toggle', 'logout', 'usages-toggle'].sort(), 'a phone-width bar tucks Health, Memory, Usages and Sign out before measuring (the beta.4 review Q11)');
    assert.equal((await bar()).more, true, 'and the More button shows');
    const aligned = await page.evaluate(() => { const nav = document.querySelector('.topbar nav'), brand = document.querySelector('.topbar-left').getBoundingClientRect(); return [getComputedStyle(nav).justifyContent, [...nav.querySelectorAll('button')].find(button => button.getBoundingClientRect().width).getBoundingClientRect().left > brand.right + 20, innerWidth - document.querySelector('#connection').getBoundingClientRect().right <= 16]; });
    assert.deepEqual([flexEdge(aligned[0]), ...aligned.slice(1)], ['flex-end', true, true], 'the controls sit at the right edge, away from the logo');
    await page.$eval('#health-toggle', button => button.classList.add('has-issues')); await settle();
    assert.equal((await bar()).mark, true, 'with Health tucked the overflow button carries its warning');
    await page.$eval('#health-toggle', button => button.classList.remove('has-issues'));
    // from here on every control is crowded out, so the menu has all four
    await page.setViewport({ width: 390, height: 844 });
    await page.$eval('#settings-toggle', button => { button.style.cssText = 'width:600px;min-width:600px;flex-basis:600px'; }); await settle();
    assert.ok((await bar()).more, 'the overflow button is there');
    // closed at first, with its toggle described; the menu has an item for each button
    assert.deepEqual(await page.evaluate(() => [document.querySelector('#more-toggle').getAttribute('aria-haspopup'), getComputedStyle(document.querySelector('#more-toggle')).display !== 'none', document.querySelector('#more-menu').hidden, [...document.querySelectorAll('#more-menu .more-item')].map(button => [button.getAttribute('role'), button.firstElementChild.textContent])]),
      ['menu', true, true, [['menuitem', 'System events'], ['menuitem', 'Health'], ['menuitem', 'Memory'], ['menuitem', 'Sign out'], ['menuitem', 'Usages']]], 'on a phone the overflow toggle is there and its menu is closed (Q11 added Usages)');
    // opening moves focus to the first item that is shown
    await page.$eval('#more-toggle', button => button.click());
    const opened = await menu();
    assert.deepEqual([opened.open, opened.expanded], [true, 'true']);
    const visible = opened.items.filter(item => !item[1]).map(item => item[0]);
    assert.equal(opened.focus, visible[0], 'focus goes to the first item that is shown');
    // arrows wrap, Home and End jump, other keys do nothing
    const key = async name => { await page.keyboard.press(name); return (await menu()).focus; };
    assert.equal(await key('ArrowDown'), visible[1]);
    assert.equal(await key('End'), visible.at(-1));
    assert.equal(await key('ArrowDown'), visible[0], 'ArrowDown wraps from the last');
    assert.equal(await key('ArrowUp'), visible.at(-1), 'ArrowUp wraps from the first');
    assert.equal(await key('Home'), visible[0]);
    // Escape closes it and gives the focus back to the toggle
    await page.keyboard.press('Escape');
    assert.deepEqual([await menu().then(state => [state.open, state.expanded, state.focus])], [[false, 'false', 'more-toggle']]);
    // a click outside closes it; a click on the toggle while it is open does too
    await page.$eval('#more-toggle', button => button.click());
    assert.equal((await menu()).open, true);
    await page.mouse.click(5, 400);
    assert.equal((await menu()).open, false, 'a click outside closes it');
    await page.$eval('#more-toggle', button => button.click()); await page.$eval('#more-toggle', button => button.click());
    assert.equal((await menu()).open, false, 'the toggle closes it again');
    // the health mark of the real button shows on the toggle
    await page.$eval('#health-toggle', button => button.classList.add('has-issues'));
    await page.waitForFunction(() => document.querySelector('#more-toggle').classList.contains('has-issues'));
    await page.$eval('#health-toggle', button => button.classList.remove('has-issues'));
    await page.waitForFunction(() => !document.querySelector('#more-toggle').classList.contains('has-issues'));
    // an item follows its button's hidden state, and the arrows skip it
    await page.$eval('#knowledge-toggle', button => { button.hidden = true; });
    await page.waitForFunction(() => [...document.querySelectorAll('#more-menu .more-item')].find(button => button.firstElementChild.textContent === 'Memory').hidden);
    await page.$eval('#more-toggle', button => button.click());
    const skip = (await menu()).items.filter(item => !item[1]).map(item => item[0]);
    assert.ok(!skip.includes('Memory'), 'a hidden button\'s item is hidden');
    await page.keyboard.press('Escape');
    await page.$eval('#knowledge-toggle', button => { button.hidden = false; });
    // an item forwards its click to the real button and closes the menu
    await page.evaluate(() => { window.__forwarded = []; for (const id of ['system-events-toggle', 'health-toggle', 'knowledge-toggle']) document.querySelector(`#${id}`).addEventListener('click', () => window.__forwarded.push(id)); });
    for (const [label, id] of [['System events', 'system-events-toggle'], ['Health', 'health-toggle'], ['Memory', 'knowledge-toggle']]) {
      await page.$eval('#more-toggle', button => button.click());
      await page.evaluate(label => [...document.querySelectorAll('#more-menu .more-item')].find(button => button.firstElementChild.textContent === label).click(), label);
      assert.equal(await page.evaluate(() => window.__forwarded.at(-1)), id, `${label} clicks its button`);
      assert.equal((await menu()).open, false, 'and closes the menu');
      // Memory is a lazily fetched chunk: its dialog opens a moment after the click, and Escape closes it then.
      if (id === 'knowledge-toggle') await page.waitForFunction(() => document.querySelector('#knowledge-dialog')?.open, { timeout: 5000 });
      await page.keyboard.press('Escape');
    }
    // a badge on the real button is mirrored on the item
    await page.evaluate(() => { const badge = document.querySelector('#system-events-toggle .badge'); if (badge) { badge.textContent = '7'; badge.hidden = false; } });
    const badge = await page.evaluate(() => { const item = [...document.querySelectorAll('#more-menu .more-item')][0]; const mark = item.querySelector('.badge'); return mark ? [mark.textContent, mark.hidden] : null; });
    if (badge) assert.deepEqual(badge, ['7', false], 'the badge of the real button shows on its item');
    // the overflow button carries the sum of the badges of the controls in its menu, in the same pill as Inbox and Health
    const moreBadge = () => page.evaluate(() => {
      const toggle = document.querySelector('#more-toggle'), count = toggle.querySelector('.badge');
      return {
        count: count ? [count.textContent, count.hidden] : null,
        title: toggle.title, label: toggle.getAttribute('aria-label'), shown: getComputedStyle(toggle).display !== 'none',
        items: Object.fromEntries([...document.querySelectorAll('#more-menu .more-item')].map(item => [item.firstElementChild.textContent, (mark => mark ? [mark.textContent, mark.hidden] : null)(item.querySelector('.badge'))])),
      };
    });
    const setBadge = (selector, text, hidden) => page.evaluate((selector, text, hidden) => { const mark = document.querySelector(`${selector} .badge`); mark.textContent = text; mark.hidden = hidden; }, selector, text, hidden);
    await settle();
    assert.ok(await page.evaluate(() => document.querySelector('#health-toggle').classList.contains('topbar-tucked')), 'Health is in the menu for the summed badge');
    await setBadge('#health-toggle', '0', true); await setBadge('#system-events-toggle', '0', true); await settle();
    assert.deepEqual(await moreBadge(), { count: null, title: 'More', label: 'More', shown: true, items: { 'System events': ['0', true], Health: ['0', true], Memory: null, 'Sign out': null, Usages: null } }, 'with no hidden badge the overflow button carries no badge');
    await setBadge('#health-toggle', '5', false); await settle();
    assert.deepEqual(await moreBadge(), { count: ['5', false], title: 'More, 5 hidden', label: 'More, 5 hidden', shown: true, items: { 'System events': ['0', true], Health: ['5', false], Memory: null, 'Sign out': null, Usages: null } }, 'a badge on a control in the menu shows on the overflow button, and the item keeps its own');
    await setBadge('#health-toggle', '2', false); await settle();
    assert.deepEqual([(await moreBadge()).count, (await moreBadge()).title, (await moreBadge()).label], [['2', false], 'More, 2 hidden', 'More, 2 hidden'], 'a hidden badge that changes updates the count and the name live');
    await setBadge('#health-toggle', '0', true); await settle();
    assert.deepEqual([(await moreBadge()).count, (await moreBadge()).title, (await moreBadge()).label], [null, 'More', 'More'], 'and with no hidden badge left there is no badge and the plain name');
    await setBadge('#health-toggle', '5', false); await settle();
    await page.setViewport({ width: 1600, height: 900 }); await settle();
    assert.deepEqual([(await bar()).tucked.length, (await moreBadge()).shown, (await moreBadge()).count, (await moreBadge()).title], [0, false, null, 'More'], 'when every control is back in the bar the hidden count is gone');
    await page.setViewport({ width: 390, height: 844 }); await settle();
    assert.deepEqual([(await moreBadge()).shown, (await moreBadge()).count, (await moreBadge()).title, (await moreBadge()).label], [true, ['5', false], 'More, 5 hidden', 'More, 5 hidden'], 'and tucking them again brings the sum back');
    const pills = await page.evaluate(() => {
      const inbox = document.querySelector('#inbox-count'), more = document.querySelector('#more-count');
      const was = [inbox.textContent, inbox.hidden]; inbox.textContent = '3'; inbox.hidden = false;
      const props = ['position', 'top', 'right', 'minWidth', 'height', 'borderRadius', 'fontSize', 'fontWeight', 'lineHeight', 'paddingLeft', 'paddingRight', 'backgroundColor', 'color'];
      const read = element => { const style = getComputedStyle(element), box = element.getBoundingClientRect(), parent = element.parentElement.getBoundingClientRect(); return { style: Object.fromEntries(props.map(prop => [prop, style[prop]])), offset: [Math.round(parent.right - box.right), Math.round(box.top - parent.top)] }; };
      const out = {}, saved = document.documentElement.dataset.theme;
      for (const theme of ['dark', 'light', 'high-contrast-dark', 'high-contrast-light']) {
        if (theme === 'dark') delete document.documentElement.dataset.theme; else document.documentElement.dataset.theme = theme;
        const inboxPill = read(inbox), morePill = read(more);
        out[theme] = { same: JSON.stringify(inboxPill) === JSON.stringify(morePill), inbox: inboxPill, more: morePill };
      }
      if (saved === undefined) delete document.documentElement.dataset.theme; else document.documentElement.dataset.theme = saved;
      inbox.textContent = was[0]; inbox.hidden = was[1]; return out;
    });
    for (const [theme, pair] of Object.entries(pills)) assert.ok(pair.same, `the overflow count is styled and placed like the Inbox pill in ${theme}: ${JSON.stringify(pair)}`);
    await setBadge('#health-toggle', '0', true); await settle();
    // the sum across several items, with hidden badges and hidden items kept out of it
    {
      const summed = await rootedEvaluate(page, async () => {
        const { TopbarMenu } = await import('/js/pages/topbar/page.js');
        const host = document.createElement('div'); document.body.append(host);
        const button = (id, label) => { const node = document.createElement('button'); node.id = id; node.textContent = label; host.append(node); return node; };
        const toggle = button('sum-toggle', 'more'), menu = document.createElement('div'); menu.id = 'sum-menu'; menu.hidden = true; host.append(menu);
        const targets = [button('sum-a', 'A'), button('sum-b', 'B'), button('sum-c', 'C')];
        const badge = (target, text, hidden) => { const mark = document.createElement('span'); mark.className = 'badge'; mark.textContent = text; mark.hidden = hidden; target.append(mark); return mark; };
        const a = badge(targets[0], '2', false), b = badge(targets[1], '5', false);
        const menuObject = new TopbarMenu({ toggle, menu, health: targets[1], sources: targets.map((target, index) => ({ target, label: ['A', 'B', 'C'][index] })) });
        const settle = () => new Promise(resolve => setTimeout(resolve, 50));
        const read = () => ({ count: (count => count ? [count.textContent, count.hidden] : null)(toggle.querySelector('.badge')), title: toggle.title, label: toggle.getAttribute('aria-label'), items: Object.fromEntries([...menu.querySelectorAll('[role=menuitem]')].map(item => [item.firstElementChild.textContent, (mark => mark ? [mark.textContent, mark.hidden] : null)(item.querySelector('.badge'))])) });
        await settle(); const out = { initial: read() };
        a.textContent = '4'; await settle(); out.changed = read();
        b.hidden = true; await settle(); out.badgeHidden = read();
        b.hidden = false; targets[1].hidden = true; await settle(); out.targetHidden = read();
        targets[1].hidden = false; await settle(); out.back = read();
        menuObject.destroy(); host.remove(); return out;
      });
      const items = { A: ['4', false], B: ['5', false], C: null };
      assert.deepEqual(summed.initial, { count: ['7', false], title: 'More, 7 hidden', label: 'More, 7 hidden', items: { A: ['2', false], B: ['5', false], C: null } }, 'the overflow button sums the badges of several items, each item keeping its own');
      assert.deepEqual(summed.changed, { count: ['9', false], title: 'More, 9 hidden', label: 'More, 9 hidden', items }, 'a badge change updates the sum live');
      assert.deepEqual(summed.badgeHidden, { count: ['4', false], title: 'More, 4 hidden', label: 'More, 4 hidden', items: { A: ['4', false], B: ['5', true], C: null } }, 'a hidden badge stays out of the sum');
      assert.deepEqual([summed.targetHidden.count, summed.targetHidden.title, summed.targetHidden.label], [['4', false], 'More, 4 hidden', 'More, 4 hidden'], 'a target hidden in the bar leaves the sum');
      assert.deepEqual(summed.back, summed.changed, 'restoring the hidden target restores its badge to the sum');
    }

    // teardown: a menu destroyed while open stops answering the page, and stops following the buttons it mirrored
    {
      const torn = await rootedEvaluate(page, async () => {
        const { TopbarMenu } = await import('/js/pages/topbar/page.js');
        const host = document.createElement('div'); document.body.append(host);
        const button = (id, label) => { const node = document.createElement('button'); node.id = id; node.textContent = label; host.append(node); return node; };
        const toggle = button('late-toggle', 'more'), menu = document.createElement('div'); menu.id = 'late-menu'; menu.hidden = true; host.append(menu);
        const targets = [button('late-a', 'a'), button('late-health', 'health'), button('late-c', 'c')];
        const badge = document.createElement('span'); badge.className = 'badge'; badge.textContent = '2'; targets[1].append(badge);
        const clicks = []; for (const target of targets) target.addEventListener('click', () => clicks.push(target.id));
        const menuObject = new TopbarMenu({ toggle, menu, health: targets[1], sources: targets.map((target, index) => ({ target, label: ['A', 'Health', 'C'][index] })) });
        const settle = () => new Promise(resolve => setTimeout(resolve, 50));
        await settle();
        const out = { items: [...menu.querySelectorAll('[role=menuitem]')].map(item => item.textContent), expanded: toggle.getAttribute('aria-expanded') };
        toggle.click();
        out.opened = [!menu.hidden, toggle.getAttribute('aria-expanded'), document.activeElement === menu.querySelector('[role=menuitem]')];
        menuObject.destroy();
        out.afterDestroy = { menuKept: !menu.hidden, children: menu.children.length };
        // the page no longer reaches it: Escape, a click outside and the toggle change nothing
        document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
        document.body.click();
        out.escapeAndOutside = [!menu.hidden, menuObject.store.open.value];
        toggle.click();
        out.toggled = [!menu.hidden, menuObject.store.open.value];
        // and the buttons it mirrored no longer reach it
        targets[0].hidden = true; badge.textContent = '9'; targets[1].classList.add('has-issues');
        await settle();
        out.mirrored = { hidden: menuObject.store.items.value[0].hidden, badge: menuObject.store.items.value[1].badge.text, issues: menuObject.store.issues.value, mark: toggle.classList.contains('has-issues') };
        out.clicks = clicks.length;
        host.remove();
        return out;
      });
      // a second menu on the same toggle and menu replaces the first: one click opens it once
      const again = await rootedEvaluate(page, async () => {
        const { TopbarMenu } = await import('/js/pages/topbar/page.js');
        const host = document.createElement('div'); document.body.append(host);
        const toggle = document.createElement('button'), menu = document.createElement('div'), target = document.createElement('button');
        menu.hidden = true; host.append(toggle, menu, target);
        const sources = [{ target, label: 'One' }];
        const first = new TopbarMenu({ toggle, menu, sources, health: target }), second = new TopbarMenu({ toggle, menu, sources, health: target });
        toggle.click();
        const out = { open: !menu.hidden, first: first.store.open.value, second: second.store.open.value, items: menu.querySelectorAll('[role=menuitem]').length };
        // destroying the replaced menu again takes nothing from the one that replaced it, nor its claim on the menu
        toggle.click(); first.destroy(); first.destroy();
        out.afterStale = { items: menu.querySelectorAll('[role=menuitem]').length, open: !menu.hidden };
        toggle.click();
        out.afterToggle = !menu.hidden;
        const third = new TopbarMenu({ toggle, menu, sources, health: target });
        toggle.click();
        out.third = { open: !menu.hidden, second: second.store.open.value, third: third.store.open.value };
        second.destroy(); third.destroy(); host.remove();
        return out;
      });
      assert.deepEqual(again, { open: true, first: false, second: true, items: 1, afterStale: { items: 1, open: false }, afterToggle: true, third: { open: true, second: true, third: true } }, 'a second menu on the same elements replaces the first, and destroying the first again takes nothing from the second');
      assert.deepEqual(torn.items, ['A', 'Health2', 'C'], 'the menu draws an item per button, with the badge');
      assert.deepEqual([torn.expanded, torn.opened], ['false', [true, 'true', true]], 'it opens and focuses the first item');
      assert.deepEqual([torn.escapeAndOutside, torn.toggled], [[true, true], [true, true]], 'a destroyed menu is not closed by Escape or a click outside, nor toggled');
      assert.deepEqual(torn.mirrored, { hidden: false, badge: '2', issues: false, mark: false }, 'a destroyed menu no longer mirrors its buttons');
      assert.equal(torn.clicks, 0, 'and nothing was forwarded');
    }

    await page.$eval('#settings-toggle', button => { button.style.cssText = ''; }); await page.keyboard.press('Escape');
    // The bar folds only what does not fit, at every width: a tablet upright (a touch screen, 744px) has room for every control, so there is no ⋯ at all
    // (it used to fold four of them at any touch width up to 900px); a narrow phone folds some; resizing between them re-flows.
    // The testing pill is the first (leftmost) control of the bar's right part, before the rooms and inbox buttons, on a desktop and on a phone alike.
    for (const [width, height] of [[1280, 900], [390, 800]]) {
      await page.setViewport({ width, height, isMobile: width < 700, hasTouch: width < 700 });
      const order = await page.evaluate(() => { const pill = document.querySelector('#ui-variant-toggle'), was = pill.hidden; pill.hidden = false; const lefts = ['#ui-variant-toggle', '#rooms-toggle', '#inbox-toggle'].map(selector => document.querySelector(selector).getBoundingClientRect()); pill.hidden = was; return { lefts: lefts.map(r => [Math.round(r.left), Math.round(r.right)]), first: document.querySelector('.topbar nav').firstElementChild.id, pillBeforeRooms: lefts[0].right <= lefts[1].left + 0.5 || lefts[1].width === 0, rooms: lefts[1].width > 0 }; });
      assert.equal(order.first, 'ui-variant-toggle', `the pill comes first in the bar's markup at ${width}px`);
      if (order.rooms) assert.ok(order.pillBeforeRooms, `and is drawn left of the rooms button at ${width}px: ${JSON.stringify(order)}`);
    }
    const crowd = () => page.evaluate(() => ({ tucked: [...document.querySelectorAll('.topbar nav .topbar-tucked')].map(node => node.id), more: getComputedStyle(document.querySelector('#more-toggle')).display !== 'none', visible: ['#system-events-toggle', '#health-toggle', '#knowledge-toggle', '#logout', '#inbox-toggle', '#settings-toggle'].filter(id => { const node = document.querySelector(id); return node && !node.hidden && getComputedStyle(node).display !== 'none'; }).length, spills: document.documentElement.scrollWidth > innerWidth }));
    for (const [width, height] of [[744, 1133], [1133, 744], [1024, 768], [1440, 900]]) {
      await page.setViewport({ width, height, isMobile: width < 1100, hasTouch: width < 1100 }); await settle();
      const state = await crowd();
      assert.deepEqual([state.tucked.length, state.more, state.spills], [0, false, false], `all the controls are in the bar at ${width}px: ${JSON.stringify(state)}`);
      // A desktop bar (over 700px, not a touch screen) is 43px with the usual 30px buttons; a touch screen keeps the 53px bar and its 40px targets.
      const touch = width < 1100, size = await page.evaluate(() => ({ bar: Math.round(document.querySelector('.topbar').getBoundingClientRect().height), button: Math.round(document.querySelector('#settings-toggle').getBoundingClientRect().width) }));
      assert.deepEqual(size, touch ? { bar: 53, button: 40 } : { bar: 43, button: 30 }, `the bar and its buttons at ${width}px${touch ? ' (touch)' : ''}: ${JSON.stringify(size)}`);
    }
    await page.setViewport({ width: 320, height: 568, isMobile: true, hasTouch: true }); await settle();
    const phone = await crowd();
    assert.ok(phone.tucked.length > 0 && phone.more && !phone.spills, `a narrow phone (320px) folds some controls into ⋯: ${JSON.stringify(phone)}`);
    // At 320px the brand is hidden with the version in it (components-extra.css hides .topbar-left at most 360px), so the version has a home
    // in the more menu: a static row that takes no click or focus, and the ⋯ button shows for it even with every control still in the bar.
    const versionRow = () => page.evaluate(() => ({ more: getComputedStyle(document.querySelector('#more-toggle')).display !== 'none', row: (element => element && { hidden: element.hidden, text: element.textContent, role: element.getAttribute('role') })(document.querySelector('#more-menu .more-item-version')), brandHidden: getComputedStyle(document.querySelector('.topbar-left')).display === 'none' }));
    const version = await versionRow();
    assert.deepEqual([version.brandHidden, version.more], [true, true], `at 320px the brand is hidden and ⋯ shows for the version row: ${JSON.stringify(version)}`);
    assert.deepEqual([version.row?.hidden, version.row?.role], [false, 'note'], `the version row is on offer in the menu: ${JSON.stringify(version.row)}`);
    assert.ok((version.row?.text || '').length > 0, 'the version row carries the build version text');
    // a viewport change that flips isMobile reloads the page, and the first-run onboarding comes back and takes the focus: dismiss it again
    await page.$eval('#onboarding-view', view => { view.hidden = true; }); await settle();
    await page.$eval('#more-toggle', button => button.click()); await settle();
    assert.deepEqual(await page.evaluate(() => ({ open: !document.querySelector('#more-menu').hidden, focusOnVersionRow: !!document.activeElement?.classList.contains('more-item-version') })), { open: true, focusOnVersionRow: false }, 'opening the menu never focuses the static version row (the first-item focus is asserted at 390px below)');
    await page.keyboard.press('Escape');
    await page.setViewport({ width: 390, height: 844 }); await settle();
    const wide = await versionRow();
    // Where the brand is back (390px) the version row follows it and is hidden; the ⋯ button there is the phone's own (Q11), not the row's.
    assert.deepEqual([wide.brandHidden, wide.row?.hidden], [false, true], `where the brand is back the version row is hidden: ${JSON.stringify(wide)}`);
    await page.setViewport({ width: 390, height: 844, isMobile: true, hasTouch: true }); await settle();
    const q11 = await crowd();
    assert.deepEqual(q11.tucked.slice().sort(), ['health-toggle', 'knowledge-toggle', 'logout', 'usages-toggle'].sort(), 'a phone tucks Health, Memory, Usages and Sign out into the menu before measuring (the beta.4 review Q11)');
    assert.equal(q11.more, true, 'and the More button shows on a phone');
    assert.equal(q11.visible, 3, 'the phone bar keeps the bell, the Inbox and Settings (3 of the audited six; the bell follows its preference)');
    await page.setViewport({ width: 744, height: 1133, isMobile: true, hasTouch: true }); await settle();
    assert.deepEqual([(await crowd()).tucked.length, (await crowd()).more], [0, false], 'and widening the window brings them back');
    await page.setViewport({ width: 390, height: 844 });
    await page.$eval('#settings-toggle', button => { button.style.cssText = 'width:600px;min-width:600px;flex-basis:600px'; }); await settle();

    // Sign out through the menu signs out
    await page.$eval('#more-toggle', button => button.click());
    await page.evaluate(() => [...document.querySelectorAll('#more-menu .more-item')].find(button => button.firstElementChild.textContent === 'Sign out').click());
    await page.waitForSelector('#login-view:not([hidden])');
    assert.equal((await page.evaluate(async () => (await fetch('/api/session')).json())).signed_in, false, 'Sign out in the menu signs out');
    await page.close();
    assert.deepEqual(server.errors, [], `the page reported errors: ${server.errors.join(' | ')}`);
    console.log('top bar page: ok');
  } finally {
    await server.stop();
  }
}

main().catch(error => { console.error(error); process.exit(1); });
