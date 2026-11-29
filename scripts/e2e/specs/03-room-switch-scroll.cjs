const { visible } = require('./_shared.js');
module.exports = { room: 'home', async run({ page, fixture, assert }) {
  await visible(page, '#room-title', '#messages .chat-msg', '#composer', `[data-room-id="${fixture.second.id}"] .room-item-name`);
  await page.locator(`[data-room-id="${fixture.second.id}"] .room-item-name`).click();
  await page.waitForFunction(title => document.querySelector('#room-title')?.textContent === title && document.querySelectorAll('#messages .chat-msg').length >= 25, fixture.second.title);
  await page.waitForFunction(() => { const list = document.querySelector('#messages'); return list.scrollHeight > list.clientHeight && list.scrollHeight - list.scrollTop - list.clientHeight < 5; });
  // WebKit can jump after the first paint as fonts and image layout settle.
  await page.waitForTimeout(300);
  // The read-receipts strip lands on the newest row ~300 ms after the switch and grows it 26 px
  // (web/js/read-receipts.js:20, web/css/components-app.css:781-782 with web/css/tokens.css:57);
  // the scroll anchor re-pins a pinned list in the same rendering frame, before paint
  // (web/js/scroll-anchor.js:67, :181), so read the distance inside a rendering frame that saw
  // no layout change since the previous one. The 5 s fallback reads as-is, so the assert below
  // still judges honestly if the page never goes quiet.
  const distance = await page.evaluate(() => new Promise(resolve => {
    const list = document.querySelector('#messages');
    const read = () => list.scrollHeight - list.scrollTop - list.clientHeight;
    let dirty = true;
    const ro = new ResizeObserver(() => { dirty = true; });
    const mo = new MutationObserver(() => { dirty = true; });
    for (const el of list.children) ro.observe(el);
    ro.observe(list);
    mo.observe(list, { childList: true, subtree: true, attributes: true, characterData: true });
    const tick = () => {
      if (!dirty) { ro.disconnect(); mo.disconnect(); resolve(read()); return; }
      dirty = false;
      requestAnimationFrame(tick);
    };
    requestAnimationFrame(tick);
    setTimeout(() => { ro.disconnect(); mo.disconnect(); resolve(read()); }, 5000);
  }));
  assert.ok(distance < 5, `room switch left the chat ${distance}px above the newest message`);
} };
