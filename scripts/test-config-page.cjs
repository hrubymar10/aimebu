// Settings -> Config file in the real app on a scratch server: the rows are grouped like the TOML tables, a setting the environment decides is
// read-only and says so, a save writes the file in aimebu's commented format with mode 0600, and a security-sensitive key asks for the owner's
// password. Part of `make test-ui`.
'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { gotoPage } = require('./page-goto.cjs');
const { scratch, OWNER } = require('./scratch-server.cjs');

async function main() {
  const server = await scratch({ env: { AIMEBU_EMBEDDED_SUPERVISOR: '0' } });
  try {
    const page = await server.open();
    await gotoPage(page, server.origin);
    await page.waitForSelector('#login-view:not([hidden])');
    await page.type('#login-form [name=login]', OWNER.login); await page.type('#login-form [name=password]', OWNER.password);
    await page.$eval('#login-form', form => form.requestSubmit());
    await page.waitForFunction(() => document.querySelector('#welcome-continue') || !document.querySelector('#app-view').hidden);
    if (await page.$('#welcome-continue')) { await page.waitForSelector('#welcome-continue:not([inert])'); await page.click('#welcome-continue'); }
    await page.waitForSelector('#app-view:not([hidden])');
    // Hidden from the beta.7 nav and search; the direct route keeps the page testable until rc.1.
    await page.evaluate(() => document.querySelector('#settings-toggle').click());
    await page.waitForFunction(() => document.querySelector('#settings-dialog').open);
    await page.evaluate(() => { location.hash = '#settings/server/config'; window.dispatchEvent(new PopStateEvent('popstate')); });
    await page.waitForFunction(() => !document.querySelector('#settings-config').hidden && document.querySelector('#settings-config h3'));
    const tables = await page.$$eval('#settings-config h3', nodes => nodes.map(node => node.textContent.trim()));
    assert.ok(tables.includes('Server') && tables.includes('TLS') && tables.includes('Telemetry') && tables.includes('Client'), `the tables are grouped: ${tables.join(', ')}`);
    // AIMEBU_PORT is the scratch server's own picked port, so that row is locked and says so.
    const portText = await page.$eval('#config-server-port-desc', node => node.textContent);
    assert.ok(portText.includes('Overridden by env `AIMEBU_PORT` = ') && portText.includes('a change here has no effect'), `the locked row says so: ${portText}`);
    const portInput = await page.$eval('#config-server-port', node => ({ disabled: node.disabled }));
    assert.equal(portInput.disabled, true, 'the env-overridden row is read-only');
    // A value from the file wins; the file does not exist yet, so update.remote has no value anywhere: the row's source is
    // "default" and the input is empty, because a no-value default renders as "" (the reader keeps its own downstream default,
    // the same thing TestSettingsConfigGetShowsSourcesAndMasksSecrets asserts for server.bind).
    const remote = await page.$eval('#config-update-remote', node => ({ value: node.value, disabled: node.disabled }));
    assert.equal(remote.value, '');
    assert.equal(remote.disabled, false, 'the owner edits a file-backed row');
    // Saving regenerates the file with the header that warns about comments, and the resolver picks it up.
    await page.$eval('#config-update-remote', node => { node.value = 'upstream'; node.dispatchEvent(new Event('input', { bubbles: true })); });
    await page.evaluate(() => document.querySelector('#config-save').click());
    await page.waitForFunction(() => (document.querySelector('#config-status')?.textContent || '').includes('Saved'));
    const configPath = await page.evaluate(path => path, await server.api(page, '/api/settings/config').then(r => r.body.file_path));
    const written = fs.readFileSync(configPath, 'utf8');
    assert.ok(written.includes('hand-written comments are lost'), 'the header warns that saving loses comments');
    assert.ok(written.includes('remote = "upstream"'), written);
    assert.equal((fs.statSync(configPath).mode & 0o777), 0o600, 'the file is mode 0600');
    // A security-sensitive key needs the owner's password: the save stays disabled until one is typed, and a wrong one is refused.
    await page.$eval('#config-server-debug_pprof', node => { node.click(); });
    const saveDisabled = await page.$eval('#config-save', node => node.disabled);
    assert.ok(saveDisabled, 'the save is disabled until the password is typed');
    await page.type('#config-save-password input', 'wrong');
    const saveEnabled = await page.$eval('#config-save', node => !node.disabled);
    assert.ok(saveEnabled, 'a typed password enables the save');
    await page.evaluate(() => document.querySelector('#config-save').click());
    await page.waitForFunction(() => (document.querySelector('#config-error')?.textContent || '').length > 0);
    const wrong = await page.$eval('#config-error', node => node.textContent);
    assert.ok(wrong.length > 0, 'a wrong password is refused');
    await page.$eval('#config-save-password input', (node, pass) => { node.value = pass; node.dispatchEvent(new Event('input', { bubbles: true })); }, OWNER.password);
    await page.evaluate(() => document.querySelector('#config-save').click());
    await page.waitForFunction(() => (document.querySelector('#config-status')?.textContent || '').includes('Saved'));
    const after = fs.readFileSync(configPath, 'utf8');
    assert.ok(after.includes('debug_pprof = true'), after);
    assert.ok((await page.$eval('#config-status', node => node.textContent)).includes('Restart the server'), 'the answer marks the restart');
  } finally {
    await server.stop();
  }
  console.log('config page tests passed');
}

main().catch(error => { console.error(error); process.exit(1); });
