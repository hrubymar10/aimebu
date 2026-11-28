const { visible } = require('./_shared.js');
module.exports = { room: 'home', async run({ page }) {
  await visible(page, '#room-title', '#messages .chat-msg', '#room-info');
  await page.locator('#room-info').click();
  await visible(page, '#room-info-dialog[open]', '#room-info-facts', '#room-member-list');
} };
