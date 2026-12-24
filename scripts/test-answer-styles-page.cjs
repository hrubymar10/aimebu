// Render the four question states in Chromium, check the answered receipt's shape against the unanswered buttons in four themes (ANSWER_SHOTS_DIR keeps screenshots).
'use strict';
const { gotoPage, rootedEvaluate } = require('./page-goto.cjs');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const http = require('node:http');
const path = require('node:path');
const { chromiumPath } = require('./chromium-path.cjs');
let puppeteer;
try { puppeteer = require('puppeteer-core'); } catch { puppeteer = require('/usr/local/lib/node_modules/puppeteer-core'); }

const root = path.join(__dirname, '..', 'web');
const fixture = fs.readFileSync(path.join(root, 'index.html'), 'utf8').replace(/<script type="module" src="\/js\/app\.js[^"]*"><\/script>/, '');
const types = { '.js': 'text/javascript', '.mjs': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml', '.png': 'image/png' };
const server = http.createServer((req, res) => {
  const url = new URL(req.url, 'http://x');
  if (url.pathname === '/fixture.html') { res.writeHead(200, { 'Content-Type': 'text/html' }); res.end(fixture); return; }
  const file = path.join(root, url.pathname);
  if (!file.startsWith(root) || !fs.existsSync(file) || fs.statSync(file).isDirectory()) { res.writeHead(404); res.end(); return; }
  res.writeHead(200, { 'Content-Type': types[path.extname(file)] || 'application/octet-stream' }); res.end(fs.readFileSync(file));
});

async function main() {
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  const browser = await puppeteer.launch({ executablePath: chromiumPath(), headless: true, args: ['--no-sandbox', '--disable-setuid-sandbox', '--disable-dev-shm-usage'] });
  const errors = [];
  try {
    const page = await browser.newPage();
    page.on('pageerror', error => errors.push(error.message));
    await page.setViewport({ width: 1000, height: 700 });
    await gotoPage(page, `http://127.0.0.1:${server.address().port}/fixture.html`);
    await rootedEvaluate(page, async () => {
      document.querySelector('#boot-view').style.display = 'none';
      document.querySelector('#app-view').style.display = 'none';
      const host = document.createElement('main');
      host.id = 'answer-style-fixture';
      host.style.cssText = 'box-sizing:border-box;width:780px;min-height:280px;padding:20px;background:var(--bg-primary);color:var(--text-primary);font:13px var(--font-sans);';
      document.body.append(host);
      const { html, render } = await import('/js/ui.js');
      const { AnswerControls } = await import('/js/components/answer-controls.js');
      const proposed = { proposed_answers: ['Ship now', 'Wait for review'] };
      const questions = { open_questions: [{ question: 'Route?', options: ['North', 'South'] }, { question: 'When?', options: ['Now', 'Later'] }] };
      window.drawAnswers = () => render(html`<div>
        <section><h3>Proposed answer · answered</h3><${AnswerControls} item=${proposed} answered="@agent Ship now" answerAuthor="owner" answerReplyNo=${42} /></section>
        <section><h3>Open Questions · answered</h3><${AnswerControls} item=${questions} answered=${'Q1) a) North\nQ2) b) Later'} answerAuthor="owner" answerReplyNo=${43} /></section>
        <section><h3>Proposed answer · open</h3><${AnswerControls} item=${proposed} submit=${() => true} /></section>
        <section><h3>Open Questions · open</h3><${AnswerControls} item=${questions} submit=${() => true} /></section>
        <section><h3>Open Questions · answered, body not loaded</h3><${AnswerControls} item=${questions} answered="" answerAuthor="owner" /></section>
        <section><h3>Proposed answer · answered, body not loaded</h3><${AnswerControls} item=${proposed} answered="" answerAuthor="owner" /></section>
        <section><h3>Proposed answer · custom answer</h3><${AnswerControls} item=${proposed} answered="@agent Ship now, but next week" answerAuthor="owner" answerReplyNo=${44} /></section>
      </div>`, host);
      window.drawAnswers();
    });
    const shots = process.env.ANSWER_SHOTS_DIR || '';
    if (shots) fs.mkdirSync(shots, { recursive: true });
    for (const theme of ['dark', 'light', 'high-contrast-dark', 'high-contrast-light']) {
      await page.evaluate(theme => { document.documentElement.dataset.theme = theme; }, theme);
      await page.waitForFunction(() => document.querySelectorAll('#answer-style-fixture .answer-choice-row').length === 5);
      await page.waitForFunction(() => !document.getAnimations().some(animation => animation.playState === 'running'));
      const states = await page.$$eval('#answer-style-fixture section', sections => sections.map(section => ({
        text: [...section.querySelectorAll('.answer-choice-pill.chosen, .answer-choice-count, .answer-choice-by')].map(node => node.textContent.trim()).join(' '),
        resolved: !!section.querySelector('.answer-controls-resolved'),
        check: !!section.querySelector('.icon-mask-check'),
        pills: [...section.querySelectorAll('.answer-choice-pill')].map(pill => [pill.textContent.trim(), pill.disabled, pill.classList.contains('chosen')]),
        buttons: [...section.querySelectorAll('.answer-controls button')].map(button => button.disabled),
        custom: section.querySelector('.answer-custom-line')?.textContent.replace(/\s+/g, ' ').trim() || '',
      })));
      assert.deepEqual(states.map(state => state.resolved), [true, true, false, false, true, true, true]);
      // A set of questions shows its count; an answer that is not loaded yet names who answered, never "Answer recorded".
      assert.equal(states[0].text, 'Ship now by owner');
      assert.equal(states[1].text, 'Q1) a) North · Q2) b) Later (2/2) by owner', 'only a set of questions carries a count');
      assert.equal(states[4].text, 'Answered by owner (2/2)');
      assert.equal(states[5].text, 'Answered by owner');
      // A custom (here edited) answer marks no option; its own line says who answered and what, under the options that stay, disabled.
      assert.equal(states[6].text, '', 'a custom answer marks no option');
      assert.deepEqual(states[6].pills, [['Ship now', true, false], ['Wait for review', true, false]]);
      assert.equal(states[6].custom, 'Answered by owner: “Ship now, but next week”');
      assert.deepEqual(states[0].pills, [['Ship now', true, true], ['Wait for review', true, false]], 'the offered options stay, disabled, the chosen one marked');
      assert.equal(states[1].pills.length, 1, 'a set of questions is one chosen row');
      assert.ok(states[0].check && states[1].check);
      assert.ok(states[2].buttons.some(disabled => !disabled) && states[3].buttons.some(disabled => !disabled));
      // The receipt's options have the shape of the unanswered buttons: the same radius, height, padding and font.
      const shape = await page.evaluate(() => {
        const read = node => { const style = getComputedStyle(node); return { radius: style.borderRadius, minHeight: style.minHeight, padding: style.padding, font: `${style.fontSize} ${style.fontWeight} ${style.fontFamily}`, lineHeight: style.lineHeight }; };
        return { open: read(document.querySelector('.proposed-answer-btn:not(:disabled)')), answered: [...document.querySelectorAll('.answer-choice-pill')].map(read) };
      });
      assert.equal(shape.open.radius, '5px');
      for (const answered of shape.answered) assert.deepEqual(answered, shape.open, `${theme}: an answered option has the shape of an unanswered one`);
      const colors = await page.$$eval('.answer-choice-pill.chosen', nodes => nodes.map(node => [getComputedStyle(node).opacity, getComputedStyle(node).color, getComputedStyle(node).backgroundColor]));
      assert.deepEqual(colors.map(color => color[0]), ['1', '1', '1']);
      assert.ok(colors.every(color => color.join() === colors[0].join()), 'every chosen option retains the same contrast');
      assert.notEqual(colors[0][1], colors[0][2], 'the chosen option is readable: text differs from its background');
      if (shots) await (await page.$('#answer-style-fixture')).screenshot({ path: path.join(shots, `${theme}.png`) });
    }
    assert.deepEqual(errors, []);
    await page.close();
    console.log('answer styles page: ok');

  // A long press on a proposed answer edits it in the composer on a touch screen (Shift+click's twin): the hold composes and sends nothing, a
  // tap still sends, a moved touch is a scroll, the press raises no context menu, and the click a lift after the hold would still send is
  // swallowed once; while it is down the press holds the panel swipe off its touch (the busy hook of swipe-panels.js), and every way it ends
  // gives the swipe back. Touch viewport; the product's 500 ms hold is waited out with generous deadlines that only detect a hang.
  {
    const page = await browser.newPage();
    page.on('pageerror', error => errors.push(error.message));
    await page.setViewport({ width: 390, height: 800, hasTouch: true, isMobile: true });
    await gotoPage(page, `http://127.0.0.1:${server.address().port}/fixture.html`);
    await rootedEvaluate(page, async () => {
      document.querySelector('#boot-view').style.display = 'none';
      document.querySelector('#app-view').style.display = 'none';
      let host = null;
      const { html, render } = await import('/js/ui.js');
      const { AnswerControls } = await import('/js/components/answer-controls.js');
      // The long press holds the phone's panel swipe off its touch: the same module the swipe test drives, installed so the busy hook is the real one.
      // item's answered state, which this fixture never draws), so a second send on the same controls would be refused, not swallowed — and
      // rendering over the same host would diff, not remount, and keep that pending state, so each fresh set gets a host of its own.
      window.fresh = () => {
        document.getElementById('answer-press-fixture')?.remove();
        host = document.createElement('main');
        host.id = 'answer-press-fixture';
        host.style.cssText = 'padding:20px;background:var(--bg-primary);color:var(--text-primary);font:13px var(--font-sans);';
        document.body.append(host);
        window.record = { composed: [], sent: [] };
        window.menuPrevented = null;
        render(html`<${AnswerControls} item=${{ proposed_answers: ['Ship now', 'Wait for review'] }}
          submit=${value => { window.record.sent.push(value); return true; }}
          compose=${value => { window.record.composed.push(value); }} />`, host);
      };
      const button = () => document.querySelector('#answer-press-fixture .proposed-answer-btn');
      const touch = (type, x, y) => {
        const box = button().getBoundingClientRect();
        const at = new Touch({ identifier: 1, target: button(), clientX: box.left + x, clientY: box.top + y });
        button().dispatchEvent(new TouchEvent(type, { bubbles: true, cancelable: true, touches: type === 'touchend' ? [] : [at], changedTouches: [at] }));
      };
      const wait = ms => new Promise(resolve => setTimeout(resolve, ms));
      const click = () => button().click();
      window.__swipe = await import('/js/swipe-panels.js');
      window.__swipe.installSwipePanels({ phone: () => true, roomsOpen: () => false, agentsOpen: () => false, setRoomsOpen: () => {}, setAgentsOpen: () => {} });
      const contextMenuDuringHold = async () => {
        window.fresh();
        touch('touchstart', 10, 10);
        await wait(150);
        const event = new MouseEvent('contextmenu', { bubbles: true, cancelable: true });
        button().dispatchEvent(event);
        window.menuPrevented = event.defaultPrevented;
        await wait(1200);
        touch('touchend', 10, 10);
      };
      window.scenario = {
        longPress: async () => { window.fresh(); touch('touchstart', 10, 10); await wait(1200); const held = { ...window.record, busy: window.__swipe.touchGestureBusy() }; touch('touchend', 10, 10); click(); return { ...held, after: { ...window.record }, userSelect: getComputedStyle(button()).userSelect }; },
        menu: contextMenuDuringHold,
        tap: async () => { window.fresh(); touch('touchstart', 10, 10); touch('touchend', 10, 10); click(); return { ...window.record, busy: window.__swipe.touchGestureBusy() }; },
        moved: async () => { window.fresh(); touch('touchstart', 10, 10); await wait(150); touch('touchmove', 70, 50); await wait(1200); touch('touchend', 70, 50); return { ...window.record, busy: window.__swipe.touchGestureBusy() }; },
        againAfterHold: async () => { window.fresh(); touch('touchstart', 10, 10); await wait(1200); touch('touchend', 10, 10); touch('touchstart', 10, 10); touch('touchend', 10, 10); click(); return { ...window.record, busy: window.__swipe.touchGestureBusy() }; },
      };
      window.fresh();
    });
    await page.waitForFunction(() => document.querySelectorAll('#answer-press-fixture .proposed-answer-btn').length === 2);

    const longPress = await rootedEvaluate(page, () => window.scenario.longPress());
    assert.deepEqual([longPress.composed, longPress.sent], [['Ship now'], []], 'a long press opens the answer for editing and sends nothing');
    assert.equal(longPress.busy, true, 'a press holds the swipe gesture busy while it is down');
    assert.deepEqual(longPress.after.sent, [], 'the click the lift after the hold would still send is swallowed');
    assert.equal(longPress.userSelect, 'none', 'the button takes no text selection during the press');
    await rootedEvaluate(page, () => window.scenario.menu());
    assert.equal(await page.evaluate(() => window.menuPrevented), true, 'a context menu is kept off while the touch is down');
    assert.deepEqual(await page.evaluate(() => window.record.composed), ['Ship now'], 'the long press behind the menu check still edited the answer');
    assert.equal((await rootedEvaluate(page, () => window.scenario.tap())).busy, false, 'a tap that sends leaves the swipe gesture free again');
    assert.equal((await rootedEvaluate(page, () => window.scenario.moved())).busy, false, 'a touch that turned into a scroll leaves the swipe gesture free again');
    assert.deepEqual(await rootedEvaluate(page, () => window.scenario.againAfterHold()), { composed: ['Ship now'], sent: ['Ship now'], busy: false }, 'a tap after a hold whose click never came still sends');
    assert.deepEqual(errors, []);
    await page.close();
    console.log('answer long-press page: ok');
  }

  // The Open Questions dialog's "Send answers" takes the same touch long press as a proposed answer (its Shift-click twin): the hold puts the
  // formatted answers in the composer as a draft and sends nothing, a tap sends them, a moved touch is a scroll and does neither, and the click
  // the lift after the hold would still turn into the form's send is swallowed. Touch viewport; the product's 500 ms hold is waited out with
  // generous deadlines that only detect a hang. Each scenario opens the dialog of its own request id, so kept drafts never leak between them.
  {
    const page = await browser.newPage();
    page.on('pageerror', error => errors.push(error.message));
    await page.setViewport({ width: 390, height: 800, hasTouch: true, isMobile: true });
    await gotoPage(page, `http://127.0.0.1:${server.address().port}/fixture.html`);
    await rootedEvaluate(page, async () => {
      document.querySelector('#boot-view').style.display = 'none';
      document.querySelector('#app-view').style.display = 'none';
      const { html, render } = await import('/js/ui.js');
      const { AnswerControls } = await import('/js/components/answer-controls.js');
      window.__swipe = await import('/js/swipe-panels.js');
      window.__swipe.installSwipePanels({ phone: () => true, roomsOpen: () => false, agentsOpen: () => false, setRoomsOpen: () => {}, setAgentsOpen: () => {} });
      window.record = { composed: [], sent: [] };
      // One live set of controls per scenario: a fresh host remounts them (a re-render over the same host would diff, not remount), and the
      // item's id keys both the dialog and the kept draft, so one scenario's answers never reach the next one's dialog.
      window.openDialog = async id => {
        document.getElementById('dialog-press-fixture')?.remove();
        const host = document.createElement('main');
        host.id = 'dialog-press-fixture';
        host.style.cssText = 'padding:20px;background:var(--bg-primary);color:var(--text-primary);font:13px var(--font-sans);';
        document.body.append(host);
        window.record = { composed: [], sent: [] };
        render(html`<${AnswerControls} item=${{ id, open_questions: [{ question: 'Route?', options: ['A', 'B'] }, { question: 'When?', options: ['Now', 'Later'] }] }}
          submit=${value => { window.record.sent.push(value); return true; }}
          compose=${value => { window.record.composed.push(value); }} />`, host);
        await new Promise(resolve => setTimeout(resolve, 50));
        host.querySelector('.open-questions-open').click();
        await new Promise(resolve => setTimeout(resolve, 50));
        const dialog = document.querySelector('#open-questions-dialog');
        dialog.querySelector('[name=question-0][value="0"]').click();
        dialog.querySelector('[name=question-1][value="0"]').click();
        // Picking the second option lands on the review step, where the send button is drawn.
        for (let waited = 0; !dialog.querySelector('.open-questions-send') || dialog.querySelector('.open-questions-send').hidden; waited += 50) {
          if (waited > 2000) throw new Error('the review step never drew the send button');
          await new Promise(resolve => setTimeout(resolve, 50));
        }
        return dialog.querySelector('.open-questions-send');
      };
      const touch = (type, x, y) => {
        const box = window.__send.getBoundingClientRect();
        const at = new Touch({ identifier: 1, target: window.__send, clientX: box.left + x, clientY: box.top + y });
        window.__send.dispatchEvent(new TouchEvent(type, { bubbles: true, cancelable: true, touches: type === 'touchend' ? [] : [at], changedTouches: [at] }));
      };
      const wait = ms => new Promise(resolve => setTimeout(resolve, ms));
      window.scenario = {
        longPress: async () => {
          window.__send = await window.openDialog('oq-hold');
          touch('touchstart', 10, 10);
          await wait(150);
          const down = { composed: [...window.record.composed], sent: [...window.record.sent], busy: window.__swipe.touchGestureBusy(), userSelect: getComputedStyle(window.__send).userSelect };
          await wait(1050);
          const held = { composed: [...window.record.composed], sent: [...window.record.sent], busy: window.__swipe.touchGestureBusy() };
          touch('touchend', 10, 10);
          window.__send.click();
          await wait(100);
          return { down, held, after: { composed: [...window.record.composed], sent: [...window.record.sent] }, open: document.querySelector('#open-questions-dialog')?.open ?? false, title: window.__send.title, busy: window.__swipe.touchGestureBusy() };
        },
        tap: async () => {
          window.__send = await window.openDialog('oq-tap');
          touch('touchstart', 10, 10);
          touch('touchend', 10, 10);
          window.__send.click();
          await wait(100);
          return { composed: [...window.record.composed], sent: [...window.record.sent], busy: window.__swipe.touchGestureBusy(), open: document.querySelector('#open-questions-dialog')?.open ?? false };
        },
        moved: async () => {
          window.__send = await window.openDialog('oq-move');
          touch('touchstart', 10, 10);
          await wait(150);
          touch('touchmove', 70, 50);
          await wait(1200);
          touch('touchend', 70, 50);
          await wait(100);
          return { composed: [...window.record.composed], sent: [...window.record.sent], busy: window.__swipe.touchGestureBusy(), open: document.querySelector('#open-questions-dialog')?.open ?? false };
        },
      };
    });

    // The formatted answers the dialog's send composes or sends, read here for the assertions below.
    const answers = 'Q1) a) A\nQ2) a) Now';
    const longPress = await rootedEvaluate(page, () => window.scenario.longPress());
    assert.deepEqual(longPress.down, { composed: [], sent: [], busy: true, userSelect: 'none' }, 'a hold on Send answers keeps the swipe gesture busy while it is down and the button takes no text selection during the press');
    assert.deepEqual(longPress.held, { composed: [answers], sent: [], busy: false }, 'a long press on Send answers puts the answers in the composer, sends nothing and gives the swipe back');
    assert.deepEqual(longPress.after, { composed: [answers], sent: [] }, 'the click the lift after the hold would still turn into the form send is swallowed');
    assert.equal(longPress.open, false, 'the hold closes the dialog the way Shift-click does');
    assert.match(longPress.title, /touch-and-hold/, 'the button names the touch-and-hold in its title');
    assert.equal(longPress.busy, false, 'the press leaves the swipe gesture free once it is over');
    const tap = await rootedEvaluate(page, () => window.scenario.tap());
    assert.deepEqual(tap, { composed: [], sent: [answers], busy: false, open: false }, 'a tap on Send answers still sends');
    const moved = await rootedEvaluate(page, () => window.scenario.moved());
    assert.deepEqual(moved, { composed: [], sent: [], busy: false, open: true }, 'a touch that turned into a scroll neither edits nor sends');
    assert.deepEqual(errors, []);
    await page.close();
    console.log('dialog send long-press page: ok');
  }
  } finally { await browser.close(); server.close(); }
}
main().catch(error => { console.error(error); process.exitCode = 1; server.close(); });
