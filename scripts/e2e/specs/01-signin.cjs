const { visible } = require('./_shared.js');

async function fillAndSubmit(page) {
  await page.locator('#login-form [name=login]').fill('owner');
  await page.locator('#login-form [name=password]').fill('test-password-123');
  await page.locator('#login-form button').first().click();
}

module.exports = { signedOut: true, async run({ page }) {
  await visible(page, '#login-view:not([hidden])', '#login-form [name=login]', '#login-form [name=password]');
  // Under full gate load the cold first page can still be mounting when the
  // form first shows: wait until the submit control is there and enabled
  // before filling, so the click lands on a form the page's JS has bound.
  await page.locator('#login-form button').first().waitFor({ state: 'visible' });
  await page.waitForFunction(() => {
    const button = document.querySelector('#login-form button');
    return !!button && !button.disabled;
  }, null, { timeout: 30000 });
  // The page binds the submit handler in the same render that puts the form
  // in the DOM and never disables the button, so a click on a visible button
  // always reaches the store: submit once and wait out the full budget for
  // the sign-in.
  await fillAndSubmit(page);
  await page.locator('#login-view').waitFor({ state: 'hidden', timeout: 45000 });
  // The successful sign-in hides the form before its lazy welcome chunk has
  // mounted. Wait for one of the two states that can actually follow it.
  await page.waitForFunction(() => document.querySelector('#welcome-continue:not([inert])') || !document.querySelector('#app-view').hidden, null, { timeout: 45000 });
  if (await page.locator('#welcome-continue:not([inert])').isVisible()) await page.locator('#welcome-continue:not([inert])').click();
  await visible(page, '#app-view:not([hidden])');
} };
