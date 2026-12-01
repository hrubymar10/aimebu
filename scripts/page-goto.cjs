// The one way a page script navigates: page.goto with a load-aware timeout and one retry on a navigation timeout.
// Under the gate the test-ui lane shares the machine with test-full, so a cold navigation can outlast puppeteer's flat 30 s; the
// timeout grows with the 1-minute load average per CPU (never below 60 s, never above 120 s). A navigation timeout is retried once,
// and the retry is logged to stderr so it shows in the run's output. Any other error is thrown at once, unretried, so a real failure
// (refused connection, bad URL, a crashed page) is never hidden.
'use strict';
const os = require('node:os');

// puppeteer has no public getter for a page's default timeout, and passing any timeout overrides it, so the floor is the 60 s the smoke
// harness sets with setDefaultTimeout (scripts/ui-smoke-lib.cjs:147): a navigation never gets less than the page would have had there.
const PAGE_DEFAULT_TIMEOUT_MS = 60000; // the one page default: the libs that call setDefaultTimeout read it, and it is the navigation floor
const BASE_TIMEOUT_MS = PAGE_DEFAULT_TIMEOUT_MS;
const MAX_TIMEOUT_MS = 120000;

function navigationTimeout() {
  const cpus = Math.max(1, os.cpus().length);
  const load = os.loadavg()[0] / cpus; // 1 = every CPU busy
  const factor = Math.min(MAX_TIMEOUT_MS / BASE_TIMEOUT_MS, Math.max(1, load));
  return Math.round(BASE_TIMEOUT_MS * factor);
}

const isNavigationTimeout = err => Boolean(err) && (err.name === 'TimeoutError' || /Navigation timeout of \d+ ms exceeded/.test(String(err.message)));

// gotoPage(page, url, options?) -> the response, like page.goto. An explicit options.timeout is kept as given.
async function gotoPage(page, url, options = {}, deps = {}) {
  const timeoutFor = deps.timeout || navigationTimeout;
  const log = deps.log || (line => process.stderr.write(line + '\n'));
  const attempt = () => page.goto(url, { ...options, timeout: options.timeout ?? timeoutFor() });
  try {
    return await attempt();
  } catch (err) {
    if (!isNavigationTimeout(err)) throw err;
    log(`page-goto: navigation to ${url} timed out (${err.message}); retrying once`);
    return attempt();
  }
}

module.exports = { PAGE_DEFAULT_TIMEOUT_MS, gotoPage, navigationTimeout, isNavigationTimeout };
