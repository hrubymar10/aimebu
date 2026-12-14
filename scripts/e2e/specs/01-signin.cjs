const assert = require('node:assert/strict');
const { visible } = require('./_shared.js');

async function waitForSignedOutForm(page) {
  await visible(page, '#login-view:not([hidden])', '#login-form [name=login]', '#login-form [name=password]', '#login-form button');
  try {
    await page.waitForFunction(() => {
      const view = document.querySelector('#login-view');
      const boot = document.querySelector('#boot-view');
      const form = document.querySelector('#login-form');
      const button = form?.querySelector('button');
      return document.readyState === 'complete'
        && !!view && !view.hidden
        && !!boot && boot.hidden
        && !!form && !form.hidden
        && !!button && !button.disabled;
    }, null, { timeout: 30000 });
  } catch (error) {
    throw new Error(`the signed-out form did not become ready: ${error.message.split('\n')[0]}`);
  }
}

async function submitSignin(page) {
  await page.locator('#login-form [name=login]').fill('owner');
  await page.locator('#login-form [name=password]').fill('test-password-123');
  try {
    await page.waitForFunction(() => {
      const form = document.querySelector('#login-form');
      return form?.elements.login.value === 'owner'
        && form.elements.password.value === 'test-password-123'
        && form.checkValidity();
    }, null, { timeout: 10000 });
  } catch (error) {
    throw new Error(`the sign-in form did not accept the credentials: ${error.message.split('\n')[0]}`);
  }
  // Submit through the form's own submit path: Playwright's Firefox click can
  // drop the synthetic press under CPU load, while requestSubmit still runs
  // the form's validation and the page's submit handler exactly once.
  const responsePromise = page.waitForResponse(
    response => response.request().method() === 'POST' && new URL(response.url()).pathname === '/api/login',
    { timeout: 45000 },
  );
  await page.locator('#login-form').evaluate(form => form.requestSubmit());
  let response;
  try {
    response = await responsePromise;
  } catch (error) {
    throw new Error(`the sign-in form did not send POST /api/login: ${error.message.split('\n')[0]}`);
  }
  assert.equal(response.status(), 200, 'POST /api/login succeeds');
}

module.exports = { signedOut: true, async run({ page }) {
  await waitForSignedOutForm(page);
  await submitSignin(page);
  try {
    await page.locator('#login-view').waitFor({ state: 'hidden', timeout: 45000 });
  } catch (error) {
    throw new Error(`the sign-in view did not clear after POST /api/login: ${error.message.split('\n')[0]}`);
  }
  // The successful sign-in hides the form before its lazy welcome chunk has
  // mounted. Wait for one of the two states that can actually follow it.
  await page.waitForFunction(() => document.querySelector('#welcome-continue:not([inert])') || !document.querySelector('#app-view').hidden, null, { timeout: 45000 });
  if (await page.locator('#welcome-continue:not([inert])').isVisible()) await page.locator('#welcome-continue:not([inert])').click();
  await visible(page, '#app-view:not([hidden])');
} };
