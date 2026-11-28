const assert = require('node:assert/strict');

async function visible(page, ...selectors) {
  for (const selector of selectors) {
    const node = page.locator(selector).first();
    await node.waitFor({ state: 'visible', timeout: 20000 });
    assert.ok(await node.isVisible(), `${selector} is visible`);
  }
}

async function settings(page, category, pageName, ...parts) {
  await page.locator('#settings-toggle').click();
  await visible(page, '#settings-dialog[open]', '#settings-appearance-tab');
  if (category === 'users') await page.locator('#settings-users-tab:not(.settings-tab-pending)').waitFor();
  await page.locator(`#settings-${category}-tab`).click();
  await visible(page, `#settings-${category}-tab[aria-current="page"]`, '#settings-dialog .settings-cat-head', `#settings-${pageName}:not([hidden])`, ...parts);
}

module.exports = { visible, settings };
