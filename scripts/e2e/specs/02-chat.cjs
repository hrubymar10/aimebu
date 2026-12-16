const { visible } = require('./_shared.js');
module.exports = { room: 'home', async run({ page, fixture, assert }) {
  await visible(page, '#projects', '#room-title', '#messages .chat-msg', '#composer .ProseMirror');
  assert.equal(await page.locator('#room-title').textContent(), fixture.home.title);
  // The live message_created event can draw a sent row before the POST response reaches the page. Hold the first send's
  // response for a second after the server saved and broadcast the message, so the live row and the still-cleared composer
  // are tested together on WebKit.
  let firstPost = true;
  await page.route(/\/api\/rooms\/[^/]+\/messages$/, async route => {
    if (route.request().method() !== 'POST' || !firstPost) return route.continue();
    firstPost = false;
    const response = await route.fetch();
    await new Promise(resolve => setTimeout(resolve, 1000));
    await route.fulfill({ response });
  });
  const firstPostAnswered = page.waitForResponse(response => response.request().method() === 'POST' && /\/api\/rooms\/[^/]+\/messages$/.test(new URL(response.url()).pathname));
  await page.locator('#composer .ProseMirror').fill('Playwright smoke message');
  await page.locator('#composer button[type=submit]').click();
  await visible(page, '#messages .chat-msg:has-text("Playwright smoke message")');

  if (page.context().browser().browserType().name() !== 'webkit') return;
  // A terminal's styled HTML must not split text pasted inside a code block into paragraphs or a list in WebKit.
  const snippet = 'status command\nExclude masking: 2 paths hidden\n   PROJECT               VERSION    SESSIONS LAST_HEARTBEAT  \n*  example-project       abc123     1        14s  ';
  const html = `<div style="white-space: pre"><span>${snippet.split('\n').join('</span><br><span>')}</span></div>`;
  const fence = `\`\`\`\n${snippet}\n\`\`\``;
  await page.locator('#composer .ProseMirror').focus();
  await page.keyboard.type('```');
  await page.locator('#composer .ProseMirror > pre').waitFor();
  await page.evaluate(({ snippet, html }) => {
    const data = new DataTransfer();
    data.setData('text/plain', snippet); data.setData('text/html', html);
    document.querySelector('#composer .ProseMirror').dispatchEvent(new ClipboardEvent('paste', { bubbles: true, cancelable: true, clipboardData: data }));
  }, { snippet, html });
  assert.deepEqual(await page.locator('#composer .ProseMirror > *').evaluateAll(nodes => nodes.map(node => node.tagName)), ['PRE']);
  assert.equal(await page.locator('#composer .ProseMirror > pre').textContent(), snippet);
  assert.equal(await page.locator('#composer textarea[name=body]').inputValue(), fence);
  const posted = page.waitForRequest(request => request.method() === 'POST' && /\/rooms\/[^/]+\/messages$/.test(new URL(request.url()).pathname));
  await page.locator('#composer button[type=submit]').click();
  assert.equal((await posted).postDataJSON().body, fence);
  await firstPostAnswered;
} };
