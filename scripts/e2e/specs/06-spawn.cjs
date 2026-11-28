const { visible } = require('./_shared.js');
module.exports = { room: 'home', async run({ page }) {
  await visible(page, '#agents-panel', '#spawn-open', '#room-title');
  await page.locator('#spawn-open').click();
  await visible(page, '#spawn-dialog[open]', '#spawn-dialog h2', '#spawn-dialog button');
} };
