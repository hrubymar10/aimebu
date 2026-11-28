const { visible } = require('./_shared.js');
module.exports = { async run({ page }) {
  await visible(page, '#inbox-toggle', '#projects', '#room-title');
  await page.locator('#inbox-toggle').click();
  await visible(page, '#inbox-view:not([hidden])', '#inbox-view h1', '#inbox-list');
} };
