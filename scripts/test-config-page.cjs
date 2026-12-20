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
  const server = await scratch({ env: { AIMEBU_EMBEDDED_SUPERVISOR: '0', AIMEBU_USAGES: null } }); // usages is left unset so its default-on checkbox shows
  try {
    const page = await server.open();
    await gotoPage(page, server.origin);
    await page.waitForSelector('#login-view:not([hidden])');
    await page.type('#login-form [name=login]', OWNER.login); await page.type('#login-form [name=password]', OWNER.password);
    await page.$eval('#login-form', form => form.requestSubmit());
    await page.waitForFunction(() => document.querySelector('#welcome-continue') || !document.querySelector('#app-view').hidden);
    if (await page.$('#welcome-continue')) { await page.waitForSelector('#welcome-continue:not([inert])'); await page.click('#welcome-continue'); }
    await page.waitForSelector('#app-view:not([hidden])');
    await page.evaluate(() => document.querySelector('#settings-toggle').click());
    await page.waitForFunction(() => document.querySelector('#settings-dialog').open);
    await page.evaluate(() => document.querySelector('#settings-config-tab').click());
    await page.waitForFunction(() => !document.querySelector('#settings-config').hidden && document.querySelector('#settings-config h3'));
    const tables = await page.$$eval('#settings-config h3', nodes => nodes.map(node => node.textContent.trim()));
    assert.ok(tables.includes('Server') && tables.includes('TLS') && tables.includes('Telemetry') && tables.includes('Client'), `the tables are grouped: ${tables.join(', ')}`);
    // Every row's parent is the group itself (no per-table wrapper between them), what the ui audit's grouped check requires. The wait above
    // only proves an h3 exists, so the row count is asserted too: the check cannot pass vacuously before the config rows have loaded.
    const ungrouped = await page.$$eval('#settings-config .settings-row', rows => rows.filter(row => !row.parentElement.classList.contains('settings-group')).length);
    assert.equal(ungrouped, 0, 'every config row sits directly in its settings group');
    assert.ok(await page.$$eval('#settings-config .settings-row', rows => rows.length) > 0, 'the config rows are loaded before the group check');
    // AIMEBU_PORT is the scratch server's own picked port, so that row is locked and says so.
    const portText = await page.$eval('#config-server-port-desc', node => node.textContent);
    assert.ok(portText.includes('The environment decides this value') && portText.includes('a change here has no effect'), `the locked row says so: ${portText}`);
    // The nav entry and the page header draw a glyph (scroll-text had no path), and Network & HTTPS has its own, not the shield's.
    const glyphs = await page.evaluate(() => Object.fromEntries(['config', 'network', 'account', 'isolation'].map(id => [id, document.querySelector(`#settings-${id}-tab svg.settings-icon`)?.innerHTML || ''])));
    assert.ok(glyphs.config.includes('<path'), 'the Config file nav entry has an icon');
    assert.ok(glyphs.network.includes('<path') && glyphs.network !== glyphs.account && glyphs.network !== glyphs.isolation, 'Network & HTTPS has its own icon');
    assert.ok(await page.$eval('#settings-dialog .settings-cat-icon svg > *', node => !!node), 'the page header has an icon');
    // Defaults show: a default-on checkbox is checked, a default-sourced text field shows its default as the placeholder, copy ends in a period.
    const usages = await page.$eval('#config-server-usages', node => ({ checked: node.checked, disabled: node.disabled }));
    assert.equal(usages.checked, true, 'server.usages defaults on and its checkbox shows it');
    assert.equal(await page.$eval('#config-server-debug_pprof', node => node.checked), false, 'a default-off checkbox is unchecked');
    assert.equal(await page.$eval('#config-server-bind', node => node.placeholder), '127.0.0.1', 'a default-sourced text field shows the default as its placeholder');
    const descs = await page.$$eval('#settings-config .settings-desc[id^=config-]', nodes => nodes.map(node => node.textContent));
    assert.ok(descs.length > 10 && descs.every(text => !/[^.]\s+Source: /.test(text)), `every doc ends in a period before "Source:": ${descs.find(text => /[^.]\s+Source: /.test(text))}`);
    const portInput = await page.$eval('#config-server-port', node => ({ disabled: node.disabled }));
    assert.equal(portInput.disabled, true, 'the env-overridden row is read-only');
    const locked = await page.$eval('#config-server-port', node => ({ opacity: getComputedStyle(node).opacity, cursor: getComputedStyle(node).cursor }));
    assert.ok(Number(locked.opacity) < 1 && locked.cursor === 'not-allowed', `the env-overridden row looks disabled: ${JSON.stringify(locked)}`);
    const supervisor = await page.$eval('#config-server-embedded_supervisor', node => ({ checked: node.checked, disabled: node.disabled, opacity: getComputedStyle(node).opacity }));
    assert.deepEqual([supervisor.checked, supervisor.disabled, Number(supervisor.opacity) < 1], [false, true, true], 'an env-overridden checkbox shows the env value, disabled and greyed');
    // A long env value wraps inside its description instead of running under the control.
    const wraps = await page.$eval('#config-server-port-desc', node => getComputedStyle(node).overflowWrap);
    assert.equal(wraps, 'anywhere', 'a long value wraps');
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
    // A file that stops parsing does not take the page down and cannot be saved over: the save is refused at the entry with the
    // sanitized load error (file, line, key, reason — never the file's contents), and the broken file is left as it is.
    const broken = '[server]\nport = 9998\nhunter2-secret-marker = [[[\n';
    fs.writeFileSync(configPath, broken);
    await page.$eval('#config-update-remote', (node, value) => { node.value = value; node.dispatchEvent(new Event('input', { bubbles: true })); }, 'upstream2');
    await page.evaluate(() => document.querySelector('#config-save').click());
    await page.waitForFunction(() => (document.querySelector('#config-error')?.textContent || '').includes('does not parse'));
    const refusal = await page.$eval('#config-error', node => node.textContent);
    assert.ok(refusal.includes('line'), `the refusal names the line: ${refusal}`);
    assert.ok(!refusal.includes('hunter2-secret-marker'), "the refusal does not quote the file's contents");
    assert.equal(fs.readFileSync(configPath, 'utf8'), broken, 'the refused save left the broken file as it is');
    // Fixing the file unblocks the save: the PUT goes through and regenerates the file.
    fs.writeFileSync(configPath, '[server]\nport = 9998\n');
    await page.evaluate(() => document.querySelector('#config-save').click());
    await page.waitForFunction(() => (document.querySelector('#config-status')?.textContent || '').includes('Saved'));
    assert.ok(fs.readFileSync(configPath, 'utf8').includes('remote = "upstream2"'), 'the save after the fix wrote the file');
  } finally {
    await server.stop();
  }
  console.log('config page tests passed');
}

main().catch(error => { console.error(error); process.exit(1); });
