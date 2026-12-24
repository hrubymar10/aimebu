// The top bar's brand toggle: on a phone a tap on the brand shows the version under a smaller wordmark (a second tap hides it again), and the state is
// remembered in localStorage across a reload; at the widths where the version always shows (a desktop window, a touch tablet from 744px up) the button
// is disabled and the version is plain. The bar keeps its height and does not spill at any of the widths. `AUTH_BINARY` shares a built binary.
'use strict';
const { gotoPage, rootedEvaluate } = require('./page-goto.cjs');
const assert = require('node:assert/strict');
const { scratch, OWNER, MODULES } = require('./scratch-server.cjs');

const APP = '#app-view:not([hidden])';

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
    // The page is ready when the startup state clears aria-busy; until then the bar's buttons (this toggle among them) are inert and a click on one is lost.
    await page.waitForSelector('#app-view:not([hidden]):not([aria-busy])', { timeout: 90000 });
    // Startup shows the onboarding over everything while there is no project (it calls onboarding.show() during startup), so it is dismissed after
    // ready, not before: a hide that runs while startup is still going is undone by that call. "Skip for now" closes it, as a person would.
    await page.waitForSelector('#onboarding-view:not([hidden])', { timeout: 30000 });
    await page.click('#onboarding-view .onboarding-skip');
    await page.waitForFunction(() => document.querySelector('#onboarding-view').hidden, { timeout: 30000 });
    await page.waitForFunction(() => !document.querySelector('#build-version').textContent.match(/^v2$/), { timeout: 15000 }).catch(() => {}); // the served placeholder or the build's answer: either is a version to show
    const settle = () => rootedEvaluate(page, () => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(() => setTimeout(resolve, 50)))));
    const brand = () => page.evaluate(() => {
      const button = document.querySelector('#brand-toggle'), logo = document.querySelector('.topbar-left .logo'), version = document.querySelector('#build-version'), bar = document.querySelector('.topbar'), nav = bar.querySelector('nav');
      const box = node => node.getBoundingClientRect(), middle = node => { const rect = box(node); return (rect.top + rect.bottom) / 2; };
      const rect = box(button), at = document.elementFromPoint(rect.left + rect.width / 2, rect.top + rect.height / 2);
      const contains = node => { const child = box(node); return child.left >= rect.left - 1 && child.right <= rect.right + 1 && child.top >= rect.top - 1 && child.bottom <= rect.bottom + 1; };
      const mark = [...button.querySelectorAll('.brand-logo')].find(node => getComputedStyle(node).display !== 'none');
      const firstNav = [...nav.querySelectorAll('button')].find(node => getComputedStyle(node).display !== 'none' && !node.hidden);
      return {
        disabled: button.disabled, expanded: button.getAttribute('aria-expanded'), label: button.getAttribute('aria-label'), compact: button.classList.contains('brand-compact'), inert: button.inert,
        hit: at === button || button.contains(at) ? 'the button' : `${at?.tagName.toLowerCase()}${at?.id ? '#' + at.id : ''}`,
        logoShown: getComputedStyle(logo).display !== 'none', logoSize: getComputedStyle(logo).fontSize,
        versionShown: getComputedStyle(version).display !== 'none', versionText: version.textContent.trim(),
        under: box(version).top >= box(logo).bottom - 1, aligned: box(version).left >= box(logo).left - 1,
        centred: Math.abs(middle(version) - middle(logo)) <= 1,
        barHeight: Math.round(box(bar).height), spills: document.documentElement.scrollWidth > innerWidth, barScrolls: nav.scrollWidth > nav.clientWidth + 1,
        logoInButton: contains(logo), versionInButton: contains(version), markInButton: contains(mark),
        markInPadding: box(mark).left >= box(bar).left + parseFloat(getComputedStyle(bar).paddingLeft) - 1,
        brandBeforeNav: !firstNav || box(document.querySelector('.topbar-left')).right <= box(firstNav).left + 1,
        stored: (() => { try { return localStorage.getItem('aimebu2.brand-version'); } catch { return null; } })(),
      };
    });
    // Touch emulation is on for the whole run (a phone and a touch tablet are both what this is about), and setViewport with isMobile
    // keeps its value: puppeteer reloads the page when isMobile changes (see scripts/harness-settings.cjs), which would restart startup
    // and show the onboarding again mid-test.
    const setViewport = async ({ width, height }) => { await page.setViewport({ width, height, isMobile: true, hasTouch: true }); await settle(); };
    // After a reload the page starts up again: busy while it loads, and the onboarding comes back over everything (there is still no project).
    const ready = async () => {
      await page.waitForSelector(APP);
      await page.waitForSelector('#app-view:not([hidden]):not([aria-busy])', { timeout: 90000 });
      await page.waitForSelector('#onboarding-view:not([hidden])', { timeout: 30000 });
      await page.click('#onboarding-view .onboarding-skip');
      await page.waitForFunction(() => document.querySelector('#onboarding-view').hidden, { timeout: 30000 });
      await settle();
    };

    // A phone: the wordmark and the version are hidden, the button is the toggle, and the bar keeps its height.
    await setViewport({ width: 390, height: 844 });
    await ready();
    let state = await brand();
    assert.deepEqual([state.disabled, state.expanded, state.label], [false, 'false', 'Show version'], `the toggle is on, off, and named: ${JSON.stringify(state)}`);
    assert.equal(state.inert, false, `the toggle is not inert once the page is ready: ${JSON.stringify(state)}`);
    assert.equal(state.hit, 'the button', `nothing covers the toggle: ${JSON.stringify(state)}`);
    assert.deepEqual([state.logoShown, state.versionShown], [false, false], `a phone hides the wordmark and the version until the brand is tapped: ${JSON.stringify(state)}`);
    assert.deepEqual([state.barHeight, state.spills, state.barScrolls], [49, false, false], `the bar is untouched at 390px: ${JSON.stringify(state)}`);
    assert.ok(state.markInButton && state.markInPadding && state.brandBeforeNav, `the phone brand fits its button and bar: ${JSON.stringify(state)}`);
    // The compact state: a smaller wordmark with the version on a second line under it, still inside the bar.
    await page.click('#brand-toggle'); await settle();
    state = await brand();
    assert.deepEqual([state.compact, state.expanded, state.stored], [true, 'true', '1'], `the tap turns the compact state on and remembers it: ${JSON.stringify(state)}`);
    assert.deepEqual([state.logoShown, state.versionShown], [true, true], `the compact state shows the wordmark and the version: ${JSON.stringify(state)}`);
    assert.ok(parseFloat(state.logoSize) < 16.1, `the wordmark is smaller than the desktop's 1.15rem (16.1px): ${state.logoSize}`);
    assert.ok(state.under && state.aligned, `the version sits under the wordmark: ${JSON.stringify(state)}`);
    assert.ok(state.versionText.length > 0, `the version has text: "${state.versionText}"`);
    assert.deepEqual([state.barHeight, state.spills, state.barScrolls], [49, false, false], `the compact state keeps the bar at its height at 390px: ${JSON.stringify(state)}`);
    assert.ok(state.logoInButton && state.versionInButton && state.markInButton && state.markInPadding && state.brandBeforeNav, `the compact brand fits before the phone controls: ${JSON.stringify(state)}`);
    // The state survives a reload.
    await page.reload(); await ready();
    state = await brand();
    assert.deepEqual([state.compact, state.expanded, state.versionShown], [true, 'true', true], `a reload brings the compact state back: ${JSON.stringify(state)}`);
    // A second tap hides it again, and that is remembered too.
    await page.click('#brand-toggle'); await settle();
    state = await brand();
    assert.deepEqual([state.compact, state.expanded, state.versionShown, state.stored], [false, 'false', false, '0'], `a second tap hides the version and remembers that: ${JSON.stringify(state)}`);
    await page.reload(); await ready();
    state = await brand();
    assert.deepEqual([state.compact, state.versionShown], [false, false], `and after a reload it stays hidden: ${JSON.stringify(state)}`);

    // A touch tablet the version fits on (an iPad mini portrait, 744px): it shows as the desktop does, and the button is out of the way.
    await setViewport({ width: 744, height: 1000 });
    state = await brand();
    assert.deepEqual([state.disabled, state.expanded, state.compact], [true, 'false', false], `the toggle is off at 744px: ${JSON.stringify(state)}`);
    assert.deepEqual([state.logoShown, state.versionShown], [true, true], `a 744px touch tablet shows the wordmark and the version: ${JSON.stringify(state)}`);
    assert.deepEqual([state.barHeight, state.spills, state.barScrolls], [53, false, false], `the bar is untouched at 744px: ${JSON.stringify(state)}`);
    assert.ok(state.logoInButton && state.versionInButton && state.markInButton && state.markInPadding && state.brandBeforeNav, `the tablet brand fits before its controls: ${JSON.stringify(state)}`);
    // A narrower touch tablet: the version stays hidden there (there is no room for it), and the toggle is off above the phone widths.
    await setViewport({ width: 720, height: 1000 });
    state = await brand();
    assert.deepEqual([state.disabled, state.versionShown], [true, false], `a 720px touch tablet still hides the version: ${JSON.stringify(state)}`);
    // A desktop window (a mouse, not a touch screen): the version shows, centred with the wordmark as before, the bar at its desktop height.
    // A separate context: isMobile and hasTouch stay on in this page's emulation for the phone and tablet widths above, and a touch window keeps the 53px
    // bar (the desktop 43px rule needs a window that is not a touch screen). The 1280px width check above still covers the toggle being off there.
    const desktop = await server.open({ width: 1280, height: 900, context: await server.context() });
    await gotoPage(desktop, server.origin);
    await server.signIn(desktop); // a fresh context has no session: sign in through the API in this context
    await gotoPage(desktop, server.origin);
    await desktop.waitForSelector(APP);
    await desktop.waitForSelector('#app-view:not([hidden]):not([aria-busy])', { timeout: 90000 });
    await desktop.waitForFunction(() => !document.querySelector('#build-version').textContent.match(/^v2$/), { timeout: 15000 }).catch(() => {});
    await desktop.evaluate(() => { document.querySelector('#onboarding-view') && (document.querySelector('#onboarding-view').hidden = true); });
    state = await desktop.evaluate(() => {
      const button = document.querySelector('#brand-toggle'), logo = document.querySelector('.topbar-left .logo'), version = document.querySelector('#build-version'), bar = document.querySelector('.topbar'), nav = bar.querySelector('nav');
      const box = node => node.getBoundingClientRect(), middle = node => { const rect = box(node); return (rect.top + rect.bottom) / 2; };
      const brand = box(button), contains = node => { const child = box(node); return child.left >= brand.left - 1 && child.right <= brand.right + 1 && child.top >= brand.top - 1 && child.bottom <= brand.bottom + 1; };
      const mark = [...button.querySelectorAll('.brand-logo')].find(node => getComputedStyle(node).display !== 'none');
      const firstNav = [...nav.querySelectorAll('button')].find(node => getComputedStyle(node).display !== 'none' && !node.hidden);
      return {
        disabled: button.disabled, logoShown: getComputedStyle(logo).display !== 'none', versionShown: getComputedStyle(version).display !== 'none',
        centred: Math.abs(middle(version) - middle(logo)) <= 1, logoSize: getComputedStyle(logo).fontSize,
        barHeight: Math.round(box(bar).height), spills: document.documentElement.scrollWidth > innerWidth,
        logoInButton: contains(logo), versionInButton: contains(version), markInButton: contains(mark),
        markInPadding: box(mark).left >= box(bar).left + parseFloat(getComputedStyle(bar).paddingLeft) - 1,
        brandBeforeNav: !firstNav || box(document.querySelector('.topbar-left')).right <= box(firstNav).left + 1,
        hasButtonLabel: button.hasAttribute('aria-label'), buttonBackground: getComputedStyle(button).backgroundColor,
      };
    });
    assert.deepEqual([state.disabled, state.logoShown, state.versionShown], [true, true, true], `a desktop window shows the version: ${JSON.stringify(state)}`);
    assert.ok(state.centred, `the version is centred with the wordmark on the desktop: ${JSON.stringify(state)}`);
    assert.equal(state.logoSize, '16.1px', `the desktop wordmark keeps its size: ${state.logoSize}`);
    assert.deepEqual([state.barHeight, state.spills], [43, false], `the desktop bar is untouched: ${JSON.stringify(state)}`);
    assert.ok(state.logoInButton && state.versionInButton && state.markInButton && state.markInPadding && state.brandBeforeNav && !state.hasButtonLabel,
      `the desktop brand fits its button, before the controls, and uses its content as its name: ${JSON.stringify(state)}`);
    const originalTheme = await desktop.evaluate(() => document.documentElement.dataset.theme || '');
    // The button reads as the plain brand in every theme: no drawn chrome when it is not focused (the high-contrast plain-.btn field used to paint a
    // rectangle around mark, wordmark and version); a focus ring comes only from the generic :focus-visible rules.
    for (const theme of ['', 'light', 'high-contrast-dark', 'high-contrast-light']) {
      const styling = await desktop.evaluate(value => {
        if (value) document.documentElement.dataset.theme = value; else delete document.documentElement.dataset.theme;
        const version = getComputedStyle(document.querySelector('#build-version')), button = getComputedStyle(document.querySelector('#brand-toggle'));
        return [version.fontSize, version.opacity, version.lineHeight, button.backgroundColor, button.borderStyle, button.borderWidth, button.outlineStyle];
      }, theme);
      assert.deepEqual(styling, ['8.4px', theme.startsWith('high-contrast') ? '1' : '0.6', '12.6px', 'rgba(0, 0, 0, 0)', 'none', '0px', 'none'], `desktop brand styling in ${theme || 'dark'}`);
    }
    await desktop.evaluate(theme => { if (theme) document.documentElement.dataset.theme = theme; else delete document.documentElement.dataset.theme; }, originalTheme);
    await desktop.close();

    console.log('brand version page test passed');
  } finally { await server.stop(); }
}

main().catch(error => { console.error(error); process.exit(1); });
