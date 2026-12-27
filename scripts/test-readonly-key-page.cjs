// Backspace and Delete in a read-only or disabled field never navigate the real app: Chromium does not navigate on these keys,
// so the test installs WebKit's default action (Backspace on a non-editable target goes back) after the app's own listeners. Part of
// `make test-ui`.
'use strict';
const { gotoPage, rootedEvaluate } = require('./page-goto.cjs');
const assert = require('node:assert/strict');
const { scratch, OWNER } = require('./scratch-server.cjs');

async function signIn(page, origin) {
  await gotoPage(page, origin);
  await page.waitForSelector('#login-view:not([hidden])');
  await page.type('#login-form [name=login]', OWNER.login);
  await page.type('#login-form [name=password]', OWNER.password);
  await page.$eval('#login-form', form => form.requestSubmit());
  await page.waitForFunction(() => document.querySelector('#welcome-continue') || !document.querySelector('#app-view').hidden);
  if (await page.$('#welcome-continue')) {
    await page.waitForSelector('#welcome-continue:not([inert])');
    await page.click('#welcome-continue');
  }
  await page.waitForSelector('#app-view:not([hidden])');
}

async function main() {
  const server = await scratch({ env: { AIMEBU_EMBEDDED_SUPERVISOR: '1' } });
  try {
    const owner = await server.ownerClient();
    const enabled = await owner('/api/telemetry/settings', { method: 'PUT', body: { enabled: true, prompted: true } });
    assert.equal(enabled.status, 200, `telemetry can be enabled for an enabled read-only field: ${JSON.stringify(enabled.body)}`);
    const context = await server.context();
    const page = await server.open({ width: 1280, height: 900, context });
    const settle = () => rootedEvaluate(page, () => new Promise(resolve => setTimeout(resolve, 350)));
    await signIn(page, server.origin);
    await page.evaluate(async () => {
      const csrf = (await (await fetch('/api/me')).json()).csrf_token;
      await fetch('/api/me/preferences', { method: 'PUT', headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': csrf }, body: JSON.stringify({ preferences: { harness_setup_skipped: '1' } }) });
    });
    await page.reload();
    await page.waitForSelector('#app-view:not([hidden])');
    await settle();

    // Open Settings from a room entry with a read-only field (the telemetry fingerprint) selected.
    await page.evaluate(() => { history.pushState(null, '', '#settings/server/telemetry'); location.reload(); });
    await page.waitForSelector('#app-view:not([hidden])');
    await page.waitForFunction(() => document.querySelector('#settings-dialog')?.open);
    await page.waitForFunction(() => {
      const input = document.querySelector('#telemetry-fingerprint');
      return input && !input.disabled && input.value.length > 0;
    });
    await settle();
    const before = await page.evaluate(() => ({ hash: location.hash, open: document.querySelector('#settings-dialog').open, value: document.querySelector('#telemetry-fingerprint').value }));
    assert.equal(await page.$eval('#telemetry-fingerprint', input => { input.focus(); input.select(); return input.readOnly; }), true, 'the fingerprint field is read-only');

    // Give the page WebKit's Backspace-as-Back default action, after the document key guard has had its say.
    await page.evaluate(() => {
      window.__webkitBacks = 0;
      window.addEventListener('keydown', event => {
        if (event.defaultPrevented || event.isComposing || event.metaKey || event.ctrlKey || event.altKey) return;
        if (event.key !== 'Backspace' && event.key !== 'Delete') return;
        const target = event.target;
        const editable = target && ((target.tagName === 'TEXTAREA' && !target.readOnly && !target.disabled) ||
          (target.tagName === 'INPUT' && !target.readOnly && !target.disabled && ['text', 'search', 'url', 'tel', 'email', 'password', 'number', 'date', 'datetime-local', 'month', 'time', 'week'].includes(target.type)) ||
          target.isContentEditable);
        if (editable) return;
        window.__webkitBacks += 1;
        history.back();
      });
    });

    for (const key of ['Backspace', 'Delete']) {
      await page.$eval('#telemetry-fingerprint', input => { input.focus(); input.select(); });
      await page.keyboard.press(key);
      await settle();
      const after = await page.evaluate(() => ({ hash: location.hash, open: document.querySelector('#settings-dialog').open, value: document.querySelector('#telemetry-fingerprint')?.value ?? null }));
      assert.deepEqual(after, before, `${key} in the selected read-only field leaves the Settings route and open state alone`);
      assert.equal(await page.evaluate(() => window.__webkitBacks), 0, `${key} in the read-only field is cancelled before WebKit's navigation`);
    }

    // An editable field keeps Backspace's native editing.
    await page.evaluate(() => { const input = document.createElement('input'); input.id = '__key-test-input'; input.value = 'abc'; document.querySelector('#settings-dialog').append(input); });
    await page.$eval('#__key-test-input', input => { input.focus(); input.select(); });
    await page.keyboard.press('Backspace');
    await settle();
    assert.equal(await page.$eval('#__key-test-input', input => input.value), '', 'Backspace still deletes selected text in an editable field');
    assert.deepEqual(await page.evaluate(() => ({ hash: location.hash, open: document.querySelector('#settings-dialog').open })), { hash: before.hash, open: before.open }, 'and leaves the route alone');

    assert.deepEqual(server.errors, [], `the page reported errors: ${server.errors.join(' | ')}`);
    console.log('readonly key page: ok');
  } finally {
    await server.stop();
  }
}

main().catch(error => { console.error(error); process.exit(1); });
