const { visible } = require('./_shared.js');
module.exports = { room: 'home', async run({ page }) {
  await visible(page, '#room-title', '#room-info', '#messages .chat-msg');
  await page.locator('#room-info').click();
  await visible(page, '#room-info-dialog[open]', '#room-project:not([hidden])', '#project-details', '#project-details-folder');
} };
