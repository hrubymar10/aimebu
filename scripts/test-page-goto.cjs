// scripts/page-goto.cjs: one retry on a navigation timeout only, logged; any other error is thrown unretried; the timeout follows the load.
'use strict';
const assert = require('node:assert/strict');
const { gotoPage, navigationTimeout, isNavigationTimeout } = require('./page-goto.cjs');

const timeoutError = () => Object.assign(new Error('Navigation timeout of 30000 ms exceeded'), { name: 'TimeoutError' });
const fake = outcomes => { const calls = []; return { calls, goto: async (url, options) => { calls.push({ url, options }); const next = outcomes.shift(); if (next instanceof Error) throw next; return next; } }; };

(async () => {
  let logs = [];
  const deps = { timeout: () => 45000, log: line => logs.push(line) };

  // success: one call, the computed timeout, caller options kept, nothing logged
  let page = fake(['ok']);
  assert.equal(await gotoPage(page, 'http://x/', { waitUntil: 'load' }, deps), 'ok');
  assert.deepEqual(page.calls, [{ url: 'http://x/', options: { waitUntil: 'load', timeout: 45000 } }]);
  assert.deepEqual(logs, []);

  // an explicit timeout is kept
  page = fake(['ok']);
  await gotoPage(page, 'http://x/', { timeout: 5000 }, deps);
  assert.equal(page.calls[0].options.timeout, 5000);

  // a navigation timeout is retried once and the retry is logged
  page = fake([timeoutError(), 'second']);
  assert.equal(await gotoPage(page, 'http://x/a', {}, deps), 'second');
  assert.equal(page.calls.length, 2);
  assert.equal(logs.length, 1);
  assert.match(logs[0], /retrying once/);
  assert.match(logs[0], /http:\/\/x\/a/);

  // a second timeout is thrown, not retried again
  logs = []; page = fake([timeoutError(), timeoutError(), 'never']);
  await assert.rejects(gotoPage(page, 'http://x/', {}, deps), /Navigation timeout/);
  assert.equal(page.calls.length, 2);

  // any other error is thrown at once, unretried, unlogged
  logs = []; page = fake([new Error('net::ERR_CONNECTION_REFUSED at http://x/'), 'never']);
  await assert.rejects(gotoPage(page, 'http://x/', {}, deps), /ERR_CONNECTION_REFUSED/);
  assert.equal(page.calls.length, 1);
  assert.deepEqual(logs, []);

  assert.equal(isNavigationTimeout(new Error('Navigation timeout of 1 ms exceeded')), true);
  assert.equal(isNavigationTimeout(new Error('Timeout waiting for selector')), false);
  // the floor is the 60 s the smoke harness gives its pages, and the timeout scales with the load up to 120 s
  const os = require('node:os'); const cpus = os.cpus().length;
  const withLoad = load => { const real = os.loadavg; os.loadavg = () => [load, 0, 0]; try { return navigationTimeout(); } finally { os.loadavg = real; } };
  assert.equal(withLoad(0), 60000);
  assert.equal(withLoad(cpus * 1.5), 90000);
  assert.equal(withLoad(cpus * 10), 120000);
  const t = navigationTimeout();
  assert.ok(t >= 60000 && t <= 120000, `timeout ${t}`);
  // one page default: the libs that set a page's default timeout read the shared constant, and no script hard-codes a number
  const fs = require('node:fs'); const path = require('node:path');
  const { PAGE_DEFAULT_TIMEOUT_MS } = require('./page-goto.cjs');
  assert.equal(PAGE_DEFAULT_TIMEOUT_MS, 60000);
  for (const lib of ['ui-smoke-lib.cjs', 'scratch-server.cjs', 'harness-settings.cjs']) {
    assert.match(fs.readFileSync(path.join(__dirname, lib), 'utf8'), /setDefaultTimeout\(PAGE_DEFAULT_TIMEOUT_MS\)/, `${lib} applies the shared page default`);
  }
  for (const file of fs.readdirSync(__dirname).filter(name => name.endsWith('.cjs') && name !== 'test-page-goto.cjs')) {
    const source = fs.readFileSync(path.join(__dirname, file), 'utf8');
    assert.doesNotMatch(source, /setDefault(Navigation)?Timeout\(\s*[\d_]/, `${file} hard-codes a page default; use PAGE_DEFAULT_TIMEOUT_MS`);
  }
  console.log('page-goto tests passed');
})().catch(err => { console.error(err); process.exit(1); });
