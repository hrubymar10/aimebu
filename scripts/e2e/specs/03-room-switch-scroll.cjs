const { visible } = require('./_shared.js');
module.exports = { room: 'home', async run({ page, fixture, assert }) {
  await visible(page, '#room-title', '#messages .chat-msg', '#composer', `[data-room-id="${fixture.second.id}"] .room-item-name`);
  await page.locator(`[data-room-id="${fixture.second.id}"] .room-item-name`).click();
  await page.waitForFunction(title => document.querySelector('#room-title')?.textContent === title && document.querySelectorAll('#messages .chat-msg').length >= 25, fixture.second.title);
  await page.waitForFunction(() => { const list = document.querySelector('#messages'); return list.scrollHeight > list.clientHeight && list.scrollHeight - list.scrollTop - list.clientHeight < 5; });
  // WebKit can jump after the first paint as fonts and image layout settle.
  await page.waitForTimeout(300);
  const distance = await page.locator('#messages').evaluate(node => node.scrollHeight - node.scrollTop - node.clientHeight);
  assert.ok(distance < 5, `room switch left the chat ${distance}px above the newest message`);
} };
