// The viewport-resize settle: the shared wait for page.setViewport to land, replacing a fixed sleep after a resize when the test
// then opens something a resize closes. setViewport resolves once the metrics are applied, but Chromium dispatches the window's
// resize event on a later frame. openContextMenu (web/js/components/context-menu.js) closes its menu on resize, and ProjectStatus
// (web/js/pages/sidebar/project-status.js) hides its tooltip on resize; a test that resizes and then opens either after a fixed
// sleep can have the late event close what it just opened. Wait for a resize event whose dimensions are the target ones, so an
// earlier resize event still carrying the old size does not count. A viewport already at the target size dispatches no resize
// event, but the helper still awaits the setViewport round trip. Callers must not call page.setViewport themselves before
// settleViewport (the size would already equal the target and the pending resize event would not be waited for), and calls on
// one page must stay sequential because the helper keeps one window.__viewportResize slot.
'use strict';

async function settleViewport(page, viewport) {
  const target = { width: Math.round(viewport.width), height: Math.round(viewport.height) };
  const same = await page.evaluate(({ width, height }) => {
    window.__viewportResize = null;
    if (innerWidth === width && innerHeight === height) return true;
    const state = window.__viewportResize = { width, height, landed: false };
    const onResize = () => {
      if (innerWidth !== state.width || innerHeight !== state.height) return;
      state.landed = true;
      removeEventListener('resize', onResize);
    };
    addEventListener('resize', onResize);
    return false;
  }, target);
  await page.setViewport(viewport);
  if (!same) {
    await page.waitForFunction(({ width, height }) => {
      const state = window.__viewportResize;
      return !!state && state.landed && innerWidth === width && innerHeight === height;
    }, {}, target);
  }
}

module.exports = { settleViewport };
