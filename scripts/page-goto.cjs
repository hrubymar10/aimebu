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

// rootedEvaluate(page, fn, ...args) boots a long async page function with its promise rooted in
// the page, the shape scripts/test-chat-page.cjs's mount() has carried since 02bca4961 and
// c0bd40cb6: the first protocol call is a non-async expression that stores the boot arrow's
// promise on window (with a no-op catch, so a failed boot is reported by the awaiting evaluate
// rather than as an unhandled rejection) and returns before the boot finishes; a second evaluate
// then awaits the stored promise. Every protocol evaluate awaits its promise through a handle V8
// arms weak (puppeteer-core sends Runtime.callFunctionOn and Runtime.evaluate with awaitPromise:
// true, lib/puppeteer/cdp/ExecutionContext.js #evaluate), so a single unrooted async evaluate can
// fail with "Promise was collected" under load once the boot has finished but before the CDP
// response is delivered; the window store keeps the promise reachable through that window. The
// expression is built as a string on purpose: a string body goes through Runtime.evaluate, which
// is not subject to the page's CSP (an in-page eval is — a page script's own eval throws EvalError
// under script-src 'self'), so no eval lives in the page's own code. fn and the args must be
// JSON-serializable (fn is inlined by toString()); a site that needs a handle argument keeps the
// inline rooted shape instead and then needs an explicit, reasoned allowlist entry in
// scripts/test-boot-root-rule.cjs.
// Calls are sequential by construction: the helper awaits the boot before it returns, so the one
// window slot is never shared by two live boots.
async function rootedEvaluate(page, fn, ...args) {
  await page.evaluate(`(() => { window.__rootedBoot = (${fn.toString()})(...${JSON.stringify(args)}); window.__rootedBoot.catch(() => {}); })()`);
  return page.evaluate(() => window.__rootedBoot);
}

module.exports = { PAGE_DEFAULT_TIMEOUT_MS, gotoPage, navigationTimeout, isNavigationTimeout, rootedEvaluate };
