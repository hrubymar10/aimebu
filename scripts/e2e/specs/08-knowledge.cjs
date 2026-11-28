const { visible } = require('./_shared.js');
module.exports = { room: 'home', async run({ page }) {
  await visible(page, '#room-title', '#task-notes-toggle', '#messages .chat-msg');
  await page.locator('#task-notes-toggle').click();
  await visible(page, '#knowledge-dialog[open]', '#knowledge-scope', '#knowledge-project');
} };
