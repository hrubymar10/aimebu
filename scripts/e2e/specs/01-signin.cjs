const { visible } = require('./_shared.js');
module.exports = { signedOut: true, async run({ page }) {
  await visible(page, '#login-view:not([hidden])', '#login-form [name=login]', '#login-form [name=password]');
  await page.locator('#login-form [name=login]').fill('owner');
  await page.locator('#login-form [name=password]').fill('test-password-123');
  await page.locator('#login-form button').first().click();
  await page.locator('#login-view').waitFor({ state: 'hidden', timeout: 45000 });
  if (await page.locator('#welcome-view').isVisible().catch(() => false)) {
    await page.locator('#welcome-view').click();
    await page.locator('#welcome-continue:not([inert])').click();
  }
  await visible(page, '#app-view:not([hidden])');
} };
