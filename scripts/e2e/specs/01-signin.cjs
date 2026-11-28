const { visible } = require('./_shared.js');
module.exports = { signedOut: true, async run({ page }) {
  await visible(page, '#login-view:not([hidden])', '#login-form [name=login]', '#login-form [name=password]');
  await page.locator('#login-form [name=login]').fill('owner');
  await page.locator('#login-form [name=password]').fill('test-password-123');
  await page.locator('#login-form button[type=submit]').click();
  await page.waitForFunction(() => document.querySelector('#welcome-continue:not([inert])') || !document.querySelector('#app-view').hidden);
  if (await page.locator('#welcome-continue').isVisible().catch(() => false)) await page.locator('#welcome-continue').click();
  await visible(page, '#app-view:not([hidden])');
} };
