// The colour-transition settle: the shared replacement for the fixed "past the colour transition" sleeps the page tests used to
// run after a theme or hover change. The theme colours transition over 150ms (--transition / --duration in web/css/tokens.css), so a
// fixed sleep can end before the machine has even started the transition and read the previous colour as the resting one. Instead:
// flush the computed style of each target (which starts its transitions), then await the finished promise of every CSS transition
// running on those elements. Transitions only (not keyframe animations, which can be infinite or scripted), and finite ones only, so
// the helper cannot hang on a paused or infinite animation; a cancelled transition is settled as G2's settleQuietTheme did
// (finished.catch(() => {})). A target with transition: none has no animation at all and resolves at once. The cap is a belt over
// that: no wait inside the helper outlasts CAP_MS, so a surprise long animation delays the test instead of hanging it.
//
// settleColour(page, selectors, options?) -> { awaited } where awaited counts the transition-finished promises the helper awaited
// across the selectors, so a call site (or a probe) can tell a real wait from a vacuous one. options.probe receives the same counts
// per selector; missing elements are tolerated and count 0.
'use strict';

const { rootedEvaluate } = require('./page-goto.cjs');

const CAP_MS = 3000;

const settleScript = async (selectors, cap) => {
  const flush = element => {
    const style = getComputedStyle(element);
    style.backgroundColor; style.color; style.borderTopColor; style.borderTopWidth; style.opacity;
  };
  const collect = element => element.getAnimations().filter(animation => animation instanceof CSSTransition && animation.effect
    && Number.isFinite(animation.effect.getComputedTiming().endTime) && Number.isFinite(animation.effect.getComputedTiming().duration)
    && animation.playState !== 'paused' && animation.playState !== 'idle');
  let awaited = 0;
  const perSelector = [];
  for (const selector of selectors) {
    const elements = [...document.querySelectorAll(selector)];
    if (!elements.length) { perSelector.push([selector, 0]); continue; }
    const before = elements.map(collect).flat();
    for (const element of elements) flush(element); // flush the style change, which starts the transitions
    // One tick so the style engine has started the transitions before we collect again, then await the new set.
    await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)));
    const animations = [...new Set(elements.map(collect).flat().concat(before))];
    perSelector.push([selector, animations.length]);
    awaited += animations.length;
    await Promise.all(animations.map(animation => Promise.race([
      animation.finished.catch(() => {}), new Promise(resolve => setTimeout(resolve, cap)),
    ])));
  }
  return { awaited, perSelector };
};

// settleColour(page, selectors, options?) -> { awaited, perSelector }. perSelector is per selector the number of finite CSS
// transitions the helper awaited (0 is legitimate: an element with transition: none has none). The body is itself a long async
// evaluate (it awaits animation frames and transitions up to the cap), so it runs through rootedEvaluate like every other boot:
// the selectors and the cap are the only arguments and both are JSON-safe, so the promise is rooted on window and the renderer
// cannot collect it between fulfillment and the delivery of the CDP response.
async function settleColour(page, selectors, options = {}) {
  const cap = options.cap ?? CAP_MS;
  const result = await rootedEvaluate(page, settleScript, selectors, cap);
  if (options.probe) options.probe(result);
  return result;
}

module.exports = { settleColour, CAP_MS };
