const { visible } = require('./_shared.js');
module.exports = { signedOut: true, async run({ page }) {
  await visible(page, '#login-view:not([hidden])', '#login-form [name=login]', '#login-form [name=password]');
  await page.locator('#login-form [name=login]').fill('owner');
  await page.locator('#login-form [name=password]').fill('test-password-123');
  await page.locator('#login-form button').first().click();
  await page.locator('#login-view').waitFor({ state: 'hidden', timeout: 45000 });
  // The successful sign-in hides the form before its lazy welcome chunk has
  // mounted. Wait for one of the two states that can actually follow it.
  await page.waitForFunction(() => document.querySelector('#welcome-continue:not([inert])') || !document.querySelector('#app-view').hidden, null, { timeout: 45000 });
  if (await page.locator('#welcome-continue:not([inert])').isVisible()) await page.locator('#welcome-continue:not([inert])').click();
  await visible(page, '#app-view:not([hidden])');
} };
