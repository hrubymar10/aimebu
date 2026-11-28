const { visible } = require('./_shared.js');
module.exports = { room: 'home', async run({ page, fixture, assert }) {
  await visible(page, '#projects', '#room-title', '#messages .chat-msg', '#composer .ProseMirror');
  assert.equal(await page.locator('#room-title').textContent(), fixture.home.title);
  await page.locator('#composer .ProseMirror').fill('Playwright smoke message');
  await page.locator('#composer button[type=submit]').click();
  await visible(page, '#messages .chat-msg:has-text("Playwright smoke message")');
} };
