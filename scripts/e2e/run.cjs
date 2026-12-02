// Browser smoke checks run inside the pinned Playwright container. The host
// driver owns the isolated Go server and passes only its scratch URL here.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { chromium, firefox, webkit } = require('playwright');
const { LimitGuardMock } = require('/mocks/limit-guard-mock.cjs');
const { QuotaMock } = require('/mocks/quota-mock.cjs');

const base = process.env.AIMEBU_E2E_BASE_URL;
const folder = process.env.AIMEBU_E2E_PROJECT_FOLDER;
assert.ok(base && folder, 'the host scratch driver must provide its URL and project folder');

async function seed() {
  const login = await fetch(`${base}/api/login`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ login: 'owner', password: 'test-password-123' }) });
  assert.equal(login.status, 200, 'scratch owner can sign in');
  const cookie = login.headers.getSetCookie().map(value => value.split(';')[0]).join('; ');
  const { csrf_token: csrf } = await login.json();
  const call = async (url, method = 'GET', body) => {
    const response = await fetch(base + url, { method, headers: { Cookie: cookie, 'X-CSRF-Token': csrf, 'Content-Type': 'application/json' }, body: body === undefined ? undefined : JSON.stringify(body) });
    const raw = await response.text();
    assert.ok(response.ok, `${method} ${url}: ${response.status} ${raw.slice(0, 300)}`);
    return raw ? JSON.parse(raw) : null;
  };
  const project = await call('/api/projects', 'POST', { name: 'E2E Smoke', folder });
  const flow = await call(`/api/projects/${project.id}/team-flow`);
  await call(`/api/projects/${project.id}/team-flow`, 'PUT', { key: 'custom', rev: flow.rev });
  const home = (await call(`/api/projects/${project.id}/rooms`)).find(room => room.kind === 'home');
  const second = await call(`/api/projects/${project.id}/rooms`, 'POST', { title: 'Second room' });
  for (const room of [home, second]) for (let i = 0; i < 35; i++) {
    await call(`/api/rooms/${room.id}/messages`, 'POST', { body: `Message ${i + 1} in ${room.title}\n\n${'Long enough to make the list scroll. '.repeat(5)}` });
  }
  await call('/api/me/preferences', 'PUT', { preferences: { harness_setup_skipped: '1' } });
  return { cookie, home, second, project };
}

async function main() {
  const fixture = await seed();
  const specs = fs.readdirSync(path.join(__dirname, 'specs')).filter(name => name.endsWith('.cjs') && (!process.env.AIMEBU_E2E_SPEC || name === process.env.AIMEBU_E2E_SPEC)).sort().map(name => ({ file: name, ...require(path.join(__dirname, 'specs', name)) }));
  assert.ok(specs.length, `unknown e2e spec: ${process.env.AIMEBU_E2E_SPEC}`);
  assert.ok(!process.env.AIMEBU_E2E_BROWSER || ['chromium', 'firefox', 'webkit'].includes(process.env.AIMEBU_E2E_BROWSER), `unknown e2e browser: ${process.env.AIMEBU_E2E_BROWSER}`);
  let failed = 0;
  for (const [browserName, browserType] of Object.entries({ chromium, firefox, webkit })) {
    if (process.env.AIMEBU_E2E_BROWSER && browserName !== process.env.AIMEBU_E2E_BROWSER) continue;
    const browser = await browserType.launch({ headless: true, args: browserName === 'chromium' ? ['--no-sandbox', '--disable-dev-shm-usage'] : [] });
    try {
      for (const spec of specs) {
        const started = Date.now();
        const context = await browser.newContext({ viewport: { width: 1280, height: 800 }, reducedMotion: 'reduce' });
        if (!spec.signedOut) {
          const [name, value] = fixture.cookie.split('; ')[0].split('=');
          await context.addCookies([{ name, value, url: base }]);
        }
        const page = await context.newPage();
        const guard = new LimitGuardMock(), quota = new QuotaMock();
        await page.route('**/api/limit-guard**', async route => {
          const url = new URL(route.request().url());
          const data = route.request().postDataJSON();
          const answer = guard.handle(route.request().method(), url.pathname, data);
          await route.fulfill({ status: answer.status, contentType: 'application/json', body: JSON.stringify(answer.body) });
        });
        await page.route('**/api/quota-switcher**', async route => {
          const url = new URL(route.request().url());
          const data = route.request().postDataJSON();
          const answer = quota.handle(route.request().method(), url.pathname, data);
          await route.fulfill({ status: answer.status, contentType: 'application/json', body: JSON.stringify(answer.body) });
        });
        await page.route('**/api/projects/*/team-flow/migration', route =>
          route.fulfill({ status: 200, contentType: 'application/json', body: '{"migration":null}' }));
        const errors = [];
        const network = [];
        page.on('pageerror', error => errors.push(error.message));
        page.on('console', message => { if (message.type() === 'error') errors.push(message.text()); });
        page.on('response', response => { if (response.status() >= 400) errors.push(`${response.status()} ${response.url()}`); });
        page.on('request', request => { if (request.url().includes('/api/')) network.push(`${request.method()} ${new URL(request.url()).pathname}`); });
        page.on('response', response => { if (response.url().includes('/api/')) network.push(`${response.status()} ${new URL(response.url()).pathname}`); });
        page.on('requestfailed', request => network.push(`FAILED ${request.method()} ${new URL(request.url()).pathname}: ${request.failure()?.errorText}`));
        try {
          const url = `${base}/?mock_usages=1&mock_project_settings=1${spec.room ? `#${fixture[spec.room].id}` : ''}`;
          await page.goto(url, { waitUntil: 'domcontentloaded' });
          if (!spec.signedOut) {
            await page.waitForFunction(() => document.querySelector('#welcome-continue:not([inert])') || !document.querySelector('#app-view').hidden, null, { timeout: 45000 });
            const welcome = page.locator('#welcome-continue');
            if (await welcome.isVisible().catch(() => false)) await welcome.click();
            await page.locator('#app-view:not([hidden]):not([aria-busy])').waitFor({ timeout: 45000 });
            await page.waitForFunction(() => document.querySelector('#app-view')?.dataset.harnessOffer === 'settled', null, { timeout: 45000 });
            await page.locator('#onboarding-view').waitFor({ state: 'hidden', timeout: 15000 });
          }
          await spec.run({ page, base, fixture, assert });
          // Lazy work may log after the last visibility assertion.
          await page.waitForTimeout(100);
          assert.deepEqual(errors, [], `browser console errors on ${spec.file}`);
          console.log(`${browserName} ${spec.file}: ok (${Date.now() - started} ms)`);
        } catch (error) {
          failed++;
          const dom = await page.evaluate(() => ({ login: document.querySelector('#login-view')?.outerHTML.slice(0, 2000), app: document.querySelector('#app-view')?.outerHTML.slice(0, 300), boot: document.querySelector('#boot-view')?.outerHTML.slice(0, 300), welcome: document.querySelector('#welcome-view')?.outerHTML.slice(0, 500), dialogs: [...document.querySelectorAll('dialog[open]')].map(node => node.outerHTML.slice(0, 300)) })).catch(failure => ({ error: failure.message }));
          console.error(`${browserName} ${spec.file}: FAIL (${Date.now() - started} ms)\n${error.stack || error}\nconsole: ${errors.join(' | ')}\nnetwork: ${network.join(' | ')}\ndom: ${JSON.stringify(dom)}`);
        } finally { await context.close(); }
      }
    } finally { await browser.close(); }
  }
  if (failed) throw new Error(`${failed} browser/page checks failed`);
}

main().catch(error => { console.error(error); process.exitCode = 1; });
