// The boot-root rule (docs/design/frontend-preact.md, "The boot-root rule"): a page script's boot
// evaluate whose result can stay pending beyond a tick — whether spelled with async or not — must
// run through rootedEvaluate (scripts/page-goto.cjs), which stores the boot promise on window so
// the renderer cannot collect it between fulfillment and the delivery of the CDP response
// ("Promise was collected", 02bca4961).
//
// The scanner counts, per scripts/*.cjs, every evaluate/evaluateHandle call whose result can stay
// pending. An async body counts when it awaits a timer (setTimeout, a zero-delay one included;
// setInterval too), requestAnimationFrame, a dynamic import(), or a helper defined inside the body
// that does (a local wait(ms), an until() polling loop, tick(), press()). A non-async body counts
// only when its returned result can stay pending: a returned expression that builds a new Promise
// with a timer or requestAnimationFrame (expression-bodied arrow or a top-level return in a block
// body), an import() call or .then chain, an async IIFE/function, or a returned expression that
// references a top-level local binding whose initializer is one of those pending shapes (a local
// wait/settle helper, or a stored import promise). Returns inside nested callbacks are ignored, so
// a fetch-wrapper installer that returns a timer promise only from its wrapper stays out. A body
// that only iterates operations without awaiting a timer (a for loop of fetches or application
// calls) stays out, and so do an ordinary fetch, an image decode, a plain app-promise read
// (Promise.all of window-stored promises, window.__ready.then), waitForFunction (a Puppeteer call,
// not an evaluate) and an animation's .finished promise. Comments, strings and template literals
// are masked before call matching, so a mention inside them is not counted.
//
// Known blind spots of the outer scan: a helper defined outside the body — script-level, or in the
// page like test-quota-page.cjs's window.__stores.limit.sync and its window.__render (an in-page
// timer helper; the sync helper near the top of that file and its three default-limit guard-state
// resets) and test-ui.cjs's quota.sync (the clean-focus read) — is not seen, because the body awaits
// a name, not a timer literal; those five sites are routed through rootedEvaluate by hand. The same
// holds for a deferred function handed to a plain evaluate by name (scripts/settle-colour.cjs's
// settleScript, test-ui.cjs's phoneFit, ui-fixture.cjs's FIXTURE, and test-inbox-page.cjs's install)
// — those are routed through rootedEvaluate by hand. A page-object method reached through a window
// handle — a card wait on the agents panel, window.__popover.show(...), window.__page.open() — has
// no timer literal in the body either: PINNED_PENDING_CALLS below lists the pending page methods
// verified per script, the scan counts an unrooted evaluate that returns or awaits one, and every
// pinned entry must appear inside rootedEvaluate in its script. Any other page-object method stays
// outside the scan, so a new pending one must be added to the pinned list by hand. Also outside the
// scan: an aliased evaluate, a waitForFunction, and a string-body evaluate that builds a boot
// (test-sidebar-page.cjs's two call-source wrappers are routed through rootedEvaluate by hand). A
// comment or string that looks like a call is masked and not counted. Stated scan boundaries, not conversions: the guard reads only top-level scripts/*.cjs,
// so Playwright specs under scripts/e2e/ (for example specs/03-room-switch-scroll.cjs has a pending
// evaluate) and Puppeteer $eval callbacks (for example test-knowledge-page.cjs has pending $eval
// callbacks that receive the element and wait on rAF) are outside this rule; a $eval callback would
// need a selector-based rewrite to use rootedEvaluate. The fixture self-test below pins each shape
// the rule covers, red on the scanners the rule widened from, plus the short bodies and setup
// shapes that must not count. An allowlist
// entry pins a file at its sanctioned count: a file the map does not name fails with a message
// naming rootedEvaluate, and an entry whose count no longer matches the scan fails too. The map is
// empty today; a new exception needs an explicit, reasoned entry here.
'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const scriptsDir = __dirname;

const REGEX_PRECEDING_KEYWORDS = new Set(['return', 'typeof', 'instanceof', 'in', 'of', 'new', 'delete', 'void', 'throw', 'case', 'do', 'else', 'yield', 'await']);

// Replace comments, string literals, template literals and regex literals with spaces, keeping
// newlines and string length. Positions in the masked text match the original source.
function maskCode(text) {
  const out = text.split('');
  const blank = (from, to) => { for (let k = from; k < to; k++) if (out[k] !== '\n') out[k] = ' '; };
  let prev = '', word = '', i = 0;
  while (i < text.length) {
    const ch = text[i];
    if (ch === '/' && text[i + 1] === '/') { const s = i; while (i < text.length && text[i] !== '\n') i++; blank(s, i); prev = ''; word = ''; continue; }
    if (ch === '/' && text[i + 1] === '*') { const s = i; const end = text.indexOf('*/', i + 2); i = end < 0 ? text.length : end + 2; blank(s, i); prev = ''; word = ''; continue; }
    if (ch === '"' || ch === "'" || ch === '`') {
      const quote = ch; const s = i; i++;
      while (i < text.length) {
        if (text[i] === '\\') { i += 2; continue; }
        if (text[i] === quote) { i++; break; }
        i++;
      }
      blank(s, i); prev = 's'; word = ''; continue;
    }
    if (/\s/.test(ch)) { i++; continue; }
    if (/[\w$]/.test(ch)) {
      const s = i; while (i < text.length && /[\w$]/.test(text[i])) i++;
      word = text.slice(s, i); prev = ch; continue;
    }
    if (ch === '/') {
      const isKeyword = REGEX_PRECEDING_KEYWORDS.has(word);
      if (isKeyword || !prev || !/[\w$)\]}".'`\/]/.test(prev)) {
        const s = i; let inClass = false; i++;
        while (i < text.length) {
          const c = text[i];
          if (c === '\\') { i += 2; continue; }
          if (inClass) { if (c === ']') inClass = false; }
          else if (c === '[') inClass = true;
          else if (c === '/') { i++; while (i < text.length && /[a-z]/i.test(text[i])) i++; break; }
          else if (c === '\n') break;
          i++;
        }
        blank(s, i); prev = 'r'; word = ''; continue;
      }
      prev = ch; word = ''; i++; continue;
    }
    prev = ch; word = ''; i++;
  }
  return out.join('');
}

// Lex a call whose "(" is at open: returns the end index just past ")" and the top-level argument
// spans. Honours strings, template literals (including ${...}), comments and regex literals.
function parseCall(text, open) {
  const args = [];
  let argStart = open + 1;
  const stack = [{ braces: 0, parens: 1 }];
  let inRegexClass = false, prev = '', word = '';
  for (let i = open + 1; i < text.length; i++) {
    const ch = text[i];
    const top = stack[stack.length - 1];
    if (!top) return null;
    if (top.template) {
      if (ch === '\\') { i++; prev = 'x'; word = ''; continue; }
      if (ch === '`') { stack.pop(); prev = '`'; word = ''; continue; }
      if (ch === '$' && text[i + 1] === '{') { i++; stack.push({ braces: 0, parens: 0 }); prev = '{'; word = ''; continue; }
      prev = ch; continue;
    }
    if (top.regex) {
      if (ch === '\\') { i++; word = ''; continue; }
      if (inRegexClass) { if (ch === ']') inRegexClass = false; }
      else if (ch === '[') inRegexClass = true;
      else if (ch === '/') { top.regex = false; prev = 'r'; word = ''; }
      continue;
    }
    if (top.string) {
      if (ch === '\\') { i++; continue; }
      if (ch === top.string) { top.string = null; prev = 's'; word = ''; }
      continue;
    }
    if (ch === '"' || ch === "'") { top.string = ch; word = ''; continue; }
    if (ch === '/' && text[i + 1] === '/') { while (i < text.length && text[i] !== '\n') i++; prev = ''; word = ''; continue; }
    if (ch === '/' && text[i + 1] === '*') { const end = text.indexOf('*/', i + 2); i = end < 0 ? text.length : end + 1; prev = ''; word = ''; continue; }
    if (ch === '`') { stack.push({ template: true }); prev = '`'; word = ''; continue; }
    if (/\s/.test(ch)) continue;
    if (/[\w$]/.test(ch)) { word += ch; prev = ch; continue; }
    const isKeyword = REGEX_PRECEDING_KEYWORDS.has(word);
    word = '';
    if (ch === '/') {
      if (isKeyword || !prev || !/[\w$)\]}"'`./]/.test(prev)) { top.regex = true; inRegexClass = false; prev = 'r'; continue; }
      prev = ch; continue;
    }
    if (ch === '(') top.parens++;
    else if (ch === ')') {
      if (top.parens === 1 && stack.length === 1) {
        args.push({ start: argStart, end: i });
        return { end: i + 1, args };
      }
      top.parens--;
    } else if (ch === '{') top.braces++;
    else if (ch === '}') {
      if (top.braces === 0) { stack.pop(); prev = '}'; continue; }
      top.braces--;
    } else if (ch === ',' && top.parens === 1 && top.braces === 0 && stack.length === 1) {
      args.push({ start: argStart, end: i });
      argStart = i + 1;
      prev = ','; continue;
    }
    if (!/\s/.test(ch)) prev = ch;
  }
  return null;
}

function skipTrivia(s, pos = 0) {
  while (pos < s.length) {
    if (/\s/.test(s[pos])) { pos++; continue; }
    if (s[pos] === '/' && s[pos + 1] === '/') { while (pos < s.length && s[pos] !== '\n') pos++; continue; }
    if (s[pos] === '/' && s[pos + 1] === '*') { const e = s.indexOf('*/', pos + 2); pos = e < 0 ? s.length : e + 2; continue; }
    break;
  }
  return pos;
}

function skipBalancedBlock(s, open) {
  let depth = 0, i = open;
  while (i < s.length) {
    const ch = s[i];
    if (ch === '"' || ch === "'" || ch === '`') {
      const q = ch; i++;
      while (i < s.length) { if (s[i] === '\\') i += 2; else if (s[i] === q) { i++; break; } else i++; }
      continue;
    }
    if (ch === '/' && s[i + 1] === '/') { while (i < s.length && s[i] !== '\n') i++; continue; }
    if (ch === '/' && s[i + 1] === '*') { const e = s.indexOf('*/', i + 2); i = e < 0 ? s.length : e + 2; continue; }
    if (ch === '{') depth++;
    else if (ch === '}') { depth--; if (depth === 0) return i + 1; }
    i++;
  }
  return s.length;
}

// Parse a function expression/arrow at the start of s. Returns { async, bodyStart, bodyEnd,
// expressionBody } where bodyStart/bodyEnd are offsets of the block body, or expressionBody is
// the text of an expression-bodied arrow.
function parseFunction(s) {
  let i = skipTrivia(s);
  let async = false;
  const wordAt = (j, w) => s.slice(j, j + w.length) === w && !/[\w$]/.test(s[j + w.length] || '');
  if (wordAt(i, 'async')) {
    const afterAsync = skipTrivia(s, i + 5);
    if (s[afterAsync] === '(' || s[afterAsync] === '{' || /[\w$]/.test(s[afterAsync] || '') || wordAt(afterAsync, 'function')) { async = true; i = afterAsync; }
  }
  if (wordAt(i, 'function')) {
    i = skipTrivia(s, i + 8);
    if (/[\w$]/.test(s[i] || '')) { while (i < s.length && /[\w$]/.test(s[i])) i++; i = skipTrivia(s, i); }
    if (s[i] !== '(') return null;
    const p = parseCall(s, i); if (!p) return null;
    i = skipTrivia(s, p.end);
    if (s[i] !== '{') return null;
    return finishBlock(s, i, async);
  }
  if (s[i] === '(') {
    const p = parseCall(s, i); if (!p) return null;
    i = skipTrivia(s, p.end);
  } else if (/[\w$]/.test(s[i] || '')) {
    while (i < s.length && /[\w$]/.test(s[i])) i++;
    i = skipTrivia(s, i);
  } else return null;
  if (s.slice(i, i + 2) !== '=>') return null;
  i = skipTrivia(s, i + 2);
  if (s[i] === '{') return finishBlock(s, i, async);
  return { async, bodyStart: i, bodyEnd: s.length, expressionBody: s.slice(i) };
}

function finishBlock(s, open, async) {
  let depth = 0, i = open;
  while (i < s.length) {
    const ch = s[i];
    if (ch === '"' || ch === "'" || ch === '`') {
      const q = ch; i++;
      while (i < s.length) { if (s[i] === '\\') i += 2; else if (s[i] === q) { i++; break; } else i++; }
      continue;
    }
    if (ch === '/' && s[i + 1] === '/') { while (i < s.length && s[i] !== '\n') i++; continue; }
    if (ch === '/' && s[i + 1] === '*') { const e = s.indexOf('*/', i + 2); i = e < 0 ? s.length : e + 2; continue; }
    if (ch === '{') depth++;
    else if (ch === '}') { depth--; if (depth === 0) return { async, bodyStart: open + 1, bodyEnd: i, expressionBody: null }; }
    i++;
  }
  return null;
}

function hasTimerOrImport(s) {
  return /\bimport\s*\(/.test(s) || /\b(?:setTimeout|setInterval|requestAnimationFrame)\s*\(/.test(s);
}

function hasTimer(s) {
  return /\b(?:setTimeout|setInterval|requestAnimationFrame)\s*\(/.test(s);
}

function extractReturnExpressions(body) {
  // Returns in the evaluate body, skipping nested function bodies (callbacks that have their own return).
  const rets = [];
  let i = 0;
  while (i < body.length) {
    const ch = body[i];
    if (ch === '"' || ch === "'" || ch === '`') { const q = ch; i++; while (i < body.length) { if (body[i] === '\\') i += 2; else if (body[i] === q) { i++; break; } else i++; } continue; }
    if (ch === '/' && body[i + 1] === '/') { while (i < body.length && body[i] !== '\n') i++; continue; }
    if (ch === '/' && body[i + 1] === '*') { const e = body.indexOf('*/', i + 2); i = e < 0 ? body.length : e + 2; continue; }
    if (ch === '=' && body[i + 1] === '>') {
      const j = skipTrivia(body, i + 2);
      if (body[j] === '{') { i = skipBalancedBlock(body, j); continue; }
      i = j; continue;
    }
    if (/[\w$]/.test(ch)) {
      const s = i; while (i < body.length && /[\w$]/.test(body[i])) i++;
      const w = body.slice(s, i);
      if (w === 'function') {
        let j = skipTrivia(body, i);
        if (/[\w$]/.test(body[j] || '')) { while (j < body.length && /[\w$]/.test(body[j])) j++; j = skipTrivia(body, j); }
        if (body[j] === '(') { const p = parseCall(body, j); if (p) { j = skipTrivia(body, p.end); if (body[j] === '{') { i = skipBalancedBlock(body, j); continue; } } }
        i = j; continue;
      }
      if (w === 'return') {
        const start = skipTrivia(body, i);
        if (body[start] === ';' || start >= body.length || body[start] === '\n') { i = start; continue; }
        let j = start, depth = 0, st = null;
        while (j < body.length) {
          const c = body[j];
          if (st) { if (c === '\\') { j += 2; continue; } if (c === st) st = null; j++; continue; }
          if (c === '"' || c === "'" || c === '`') { st = c; j++; continue; }
          if (c === '/' && body[j + 1] === '/') { while (j < body.length && body[j] !== '\n') j++; continue; }
          if (c === '/' && body[j + 1] === '*') { const e = body.indexOf('*/', j + 2); j = e < 0 ? body.length : e + 2; continue; }
          if ('([{'.includes(c)) depth++;
          else if (')]}'.includes(c)) { if (depth === 0) break; depth--; }
          if (depth === 0 && c === ';') break;
          if (depth === 0 && c === '\n') {
            const before = body.slice(start, j).trimEnd();
            const next = body.slice(j + 1).replace(/^\s+/, '');
            if (before && !/[.,+\-*/&|?=<>!:]$/.test(before) && !/^[.+\-*/&|?=<>!]/.test(next)) break;
          }
          j++;
        }
        rets.push(body.slice(start, j).trim());
        i = j; continue;
      }
      continue;
    }
    i++;
  }
  return rets;
}

function extractBindings(body) {
  const map = new Map();
  let i = 0, depth = 0;
  while (i < body.length) {
    const ch = body[i];
    if (ch === '"' || ch === "'" || ch === '`') { const q = ch; i++; while (i < body.length) { if (body[i] === '\\') i += 2; else if (body[i] === q) { i++; break; } else i++; } continue; }
    if (ch === '/' && body[i + 1] === '/') { while (i < body.length && body[i] !== '\n') i++; continue; }
    if (ch === '/' && body[i + 1] === '*') { const e = body.indexOf('*/', i + 2); i = e < 0 ? body.length : e + 2; continue; }
    if ('([{'.includes(ch)) { depth++; i++; continue; }
    if (')]}'.includes(ch)) { depth = Math.max(0, depth - 1); i++; continue; }
    if (depth === 0 && /[A-Za-z_$]/.test(ch)) {
      const s = i; while (i < body.length && /[\w$]/.test(body[i])) i++;
      const w = body.slice(s, i);
      if (w === 'const' || w === 'let' || w === 'var') {
        let j = skipTrivia(body, i);
        if (/[\w$]/.test(body[j] || '')) {
          const ns = j; while (j < body.length && /[\w$]/.test(body[j])) j++;
          const name = body.slice(ns, j);
          j = skipTrivia(body, j);
          if (body[j] === '=' && body[j + 1] !== '>' && body[j + 1] !== '=') {
            j = skipTrivia(body, j + 1);
            let k = j, d = 0, st = null;
            while (k < body.length) {
              const c = body[k];
              if (st) { if (c === '\\') k += 2; else { if (c === st) st = null; k++; } continue; }
              if (c === '"' || c === "'" || c === '`') { st = c; k++; continue; }
              if (c === '/' && body[k + 1] === '/') { while (k < body.length && body[k] !== '\n') k++; continue; }
              if (c === '/' && body[k + 1] === '*') { const e = body.indexOf('*/', k + 2); k = e < 0 ? body.length : e + 2; continue; }
              if ('([{'.includes(c)) d++;
              else if (')]}'.includes(c)) { if (d === 0) break; d--; }
              if (d === 0 && c === ';') break;
              if (d === 0 && c === '\n') {
                const before = body.slice(j, k).trimEnd();
                const next = body.slice(k + 1).replace(/^\s+/, '');
                if (before && !/[.,+\-*/&|?=<>!:]$/.test(before) && !/^[.+\-*/&|?=<>!]/.test(next)) break;
              }
              k++;
            }
            map.set(name, body.slice(j, k).trim());
            i = k; continue;
          }
        }
      }
      continue;
    }
    i++;
  }
  return map;
}

function directPending(expr) {
  expr = expr.trim();
  if (!expr) return false;
  if (/\bnew\s+Promise\b/.test(expr) && hasTimer(expr)) return true;
  if (/\bimport\s*\(/.test(expr)) return true;
  if (/\basync\b/.test(expr) && hasTimerOrImport(expr)) return true;
  return false;
}

function bindingPending(init) {
  if (/\bimport\s*\(/.test(init)) return true;
  if (/\bnew\s+Promise\b/.test(init) && hasTimer(init)) return true;
  if (/\basync\b/.test(init) && hasTimerOrImport(init)) return true;
  const fn = parseFunction(init);
  return Boolean(fn && functionPending(fn));
}

function functionPending(fn) {
  if (!fn) return false;
  if (fn.async) {
    const body = fn.expressionBody !== null && fn.expressionBody !== undefined ? fn.expressionBody : (fn.bodyText ?? '');
    return hasTimerOrImport(body);
  }
  if (fn.expressionBody !== null && fn.expressionBody !== undefined) return directPending(fn.expressionBody);
  const body = fn.bodyText ?? '';
  const bindings = extractBindings(body);
  const pendingNames = new Set();
  for (const [name, init] of bindings) if (bindingPending(init)) pendingNames.add(name);
  for (const ret of extractReturnExpressions(body)) {
    if (directPending(ret)) return true;
    if (/\bimport\s*\(/.test(ret)) return true;
    if (/\bnew\s+Promise\b/.test(ret) && hasTimer(ret)) return true;
    if (/\basync\b/.test(ret) && hasTimerOrImport(ret)) return true;
    for (const name of pendingNames) {
      if (new RegExp(`(?<![\\w$])${name.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}(?![\\w$])`).test(ret)) return true;
    }
  }
  return false;
}

function parseFirstFunction(argText) {
  const fn = parseFunction(argText);
  if (!fn) return null;
  if (fn.expressionBody !== null && fn.expressionBody !== undefined) fn.bodyText = null;
  else fn.bodyText = argText.slice(fn.bodyStart, fn.bodyEnd);
  return fn;
}

// Pending page methods reached as member calls, which have no timer literal in the body. Each
// entry names the script where that window handle is the page object. An unrooted evaluate that
// returns or awaits one is counted, and the list is checked against the file's rootedEvaluate
// calls below; any other member call is outside the scan until listed here by hand.
const waitCardParts = ['waitFor', 'Card'];
const PINNED_PENDING_CALLS = [
  { file: 'test-agents-page.cjs', call: `window.__panel.${waitCardParts.join('')}`, parts: waitCardParts },
  { file: 'test-answer-styles-page.cjs', call: 'window.scenario.longPress' },
  { file: 'test-answer-styles-page.cjs', call: 'window.scenario.menu' },
  { file: 'test-answer-styles-page.cjs', call: 'window.scenario.tap' },
  { file: 'test-answer-styles-page.cjs', call: 'window.scenario.moved' },
  { file: 'test-answer-styles-page.cjs', call: 'window.scenario.againAfterHold' },
  { file: 'test-harness-page.cjs', call: 'window.__page.open' },
  { file: 'test-sidebar-page.cjs', call: 'window.__sidebar.load' },
  { file: 'test-usages-popover-page.cjs', call: 'window.__popover.show' },
];

const escapeRegex = text => text.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');

function pinPattern(entry) {
  const cut = entry.call.lastIndexOf('.');
  const receiver = entry.call.slice(0, cut);
  const callRe = new RegExp(`(?<![\\w$])${escapeRegex(entry.call)}\\s*\\(`);
  const bracketRe = entry.parts
    ? new RegExp(`(?<![\\w$])${escapeRegex(receiver)}\\s*\\[\\s*['"]${escapeRegex(entry.parts[0])}['"]\\s*\\+\\s*['"]${escapeRegex(entry.parts[1])}['"]\\s*\\]\\s*\\(`)
    : null;
  return { call: entry.call, callRe, bracketRe };
}

function pinPatterns(file) {
  return PINNED_PENDING_CALLS.filter(entry => entry.file === file).map(pinPattern);
}

function matchesPin(expr, pattern) {
  return pattern.callRe.test(maskCode(expr)) || Boolean(pattern.bracketRe && pattern.bracketRe.test(expr));
}

function containsPinnedCall(expr, patterns) {
  return patterns.some(pattern => matchesPin(expr, pattern));
}

function pinnedMemberPending(fn, file) {
  const patterns = pinPatterns(file);
  if (!patterns.length) return false;
  if (fn.expressionBody !== null && fn.expressionBody !== undefined) return containsPinnedCall(fn.expressionBody, patterns);
  const body = fn.bodyText ?? '';
  const bodyMasked = maskCode(body);
  const bindings = extractBindings(body);
  const pendingNames = new Set();
  for (const [name, init] of bindings) if (containsPinnedCall(init, patterns)) pendingNames.add(name);
  if (fn.async) {
    for (const pattern of patterns) if (new RegExp(`\\bawait\\s+\\(*\\s*${escapeRegex(pattern.call)}\\s*\\(`).test(bodyMasked)) return true;
    for (const name of pendingNames) if (new RegExp(`\\bawait\\s+\\(*\\s*${escapeRegex(name)}(?![\\w$])`).test(bodyMasked)) return true;
  }
  for (const ret of extractReturnExpressions(body)) {
    if (containsPinnedCall(ret, patterns)) return true;
    for (const name of pendingNames) if (new RegExp(`(?<![\\w$])${escapeRegex(name)}(?![\\w$])`).test(ret)) return true;
  }
  return false;
}

function rootedBodies(text) {
  const bodies = [];
  const masked = maskCode(text);
  const re = /rootedEvaluate\s*\(/g;
  let match;
  while ((match = re.exec(masked))) {
    const open = match.index + match[0].length - 1;
    const parsed = parseCall(text, open);
    if (!parsed || parsed.args.length < 2) continue;
    const arg = text.slice(parsed.args[1].start, parsed.args[1].end);
    const fn = parseFirstFunction(arg);
    if (!fn) continue;
    bodies.push(fn.expressionBody !== null && fn.expressionBody !== undefined ? fn.expressionBody : (fn.bodyText ?? ''));
  }
  return bodies;
}

function scan(text, file = null) {
  const masked = maskCode(text);
  const found = [];
  const re = /([A-Za-z_$][\w$]*(?:\.[A-Za-z_$][\w$]*)*)\s*\.\s*(evaluate|evaluateHandle)\s*\(/g;
  let match;
  while ((match = re.exec(masked))) {
    const open = match.index + match[0].length - 1;
    const parsed = parseCall(text, open);
    if (!parsed) return { found, malformed: `${text.slice(0, match.index).split('\n').length}` };
    const firstArg = parsed.args.length ? text.slice(parsed.args[0].start, parsed.args[0].end) : '';
    const fn = parseFirstFunction(firstArg);
    if (!fn || !(functionPending(fn) || (file && pinnedMemberPending(fn, file)))) continue;
    found.push({ line: text.slice(0, match.index).split('\n').length, receiver: match[1], kind: match[2] });
  }
  return { found, malformed: null };
}

// The G5 scanner: only an inline async evaluate whose body mentions import/setTimeout/rAF.
const G5_PENDING = body => /\bimport\s*\(/.test(body) || /\bsetTimeout\s*\(/.test(body) || /\brequestAnimationFrame\s*\(/.test(body);
function scanG5(text) {
  const found = [];
  const re = /(?<![\w$.])([\w$.]*)\.?(evaluate|evaluateHandle)\s*\(\s*async\b/g;
  let match;
  while ((match = re.exec(text))) {
    const open = text.indexOf('(', match.index + match[0].indexOf('('));
    const parsed = parseCall(text, open);
    if (!parsed) continue;
    const body = text.slice(open + 1, parsed.end - 1);
    if (G5_PENDING(body)) found.push({ line: text.slice(0, match.index).split('\n').length });
  }
  return { found, malformed: null };
}

// The original import-only scanner, kept so the async import fixture stays pinned red on it.
const IMPORT_ONLY = body => /\bimport\s*\(/.test(body);
function scanImportOnly(text) {
  const found = [];
  const re = /(?<![\w$.])([\w$.]*)\.?(evaluate|evaluateHandle)\s*\(\s*async\b/g;
  let match;
  while ((match = re.exec(text))) {
    const open = text.indexOf('(', match.index + match[0].indexOf('('));
    const parsed = parseCall(text, open);
    if (!parsed) continue;
    const body = text.slice(open + 1, parsed.end - 1);
    if (IMPORT_ONLY(body)) found.push({ line: text.slice(0, match.index).split('\n').length });
  }
  return { found };
}

const files = fs.readdirSync(scriptsDir).filter(name => name.endsWith('.cjs') && name !== path.basename(__filename));
const counts = new Map();
const problems = [];
const sources = new Map();
for (const file of files) {
  const text = fs.readFileSync(path.join(scriptsDir, file), 'utf8');
  sources.set(file, text);
  const { found, malformed } = scan(text, file);
  if (malformed) { problems.push(`${file}: an evaluate call near line ${malformed} did not scan to its closing parenthesis — the scanner or the file is malformed; fix before relying on the count`); continue; }
  if (found.length) counts.set(file, found);
}
for (const entry of PINNED_PENDING_CALLS) {
  const text = sources.get(entry.file);
  if (!text) { problems.push(`pinned pending call ${entry.call}: scripts/${entry.file} does not exist; remove or correct the PINNED_PENDING_CALLS entry`); continue; }
  const pattern = pinPattern(entry);
  if (!rootedBodies(text).some(body => matchesPin(body, pattern))) {
    problems.push(`${entry.call} is pinned as a pending page method for ${entry.file}, but no rootedEvaluate call in that script calls it; root it through rootedEvaluate (scripts/page-goto.cjs) or remove the PINNED_PENDING_CALLS entry`);
  }
}

const fixtures = [
  // The async shapes G5 already covered.
  { name: 'a timer await', code: 'page.evaluate(async () => { await new Promise(resolve => setTimeout(resolve, 400)); });', pending: 1 },
  { name: 'a zero-delay tick', code: 'page.evaluate(async () => { await new Promise(resolve => setTimeout(resolve, 0)); });', pending: 1 },
  { name: 'a requestAnimationFrame await', code: 'page.evaluate(async () => { await new Promise(resolve => requestAnimationFrame(resolve)); });', pending: 1 },
  { name: 'a polling until loop', code: 'page.evaluate(async () => { const until = async () => { while (!ready()) await new Promise(resolve => setTimeout(resolve, 20)); }; await until(); });', pending: 1 },
  { name: 'a local wait(ms) helper', code: 'page.evaluate(async () => { const wait = ms => new Promise(resolve => setTimeout(resolve, ms)); await wait(50); });', pending: 1 },
  { name: 'a dynamic import()', code: 'page.evaluate(async () => { await import("/js/ui.js"); });', pending: 1 },
  { name: 'a short body that must not count', code: 'page.evaluate(async () => { return document.title; });', pending: 0 },
  { name: 'a fetch loop that must not count', code: 'page.evaluate(async () => { for (const path of paths) await fetch(path); });', pending: 0 },
  // The non-async pending shapes G6 adds, each red on G5's inline-async scanner.
  { name: 'a non-async timer promise', code: 'page.evaluate(() => new Promise(resolve => setTimeout(resolve, 80)));', pending: 1, newShape: true },
  { name: 'a non-async rAF promise', code: 'page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));', pending: 1, newShape: true },
  { name: 'a non-async polling promise', code: 'page.evaluate(() => new Promise(resolve => { const tick = () => { if (ready()) resolve(); else requestAnimationFrame(tick); }; tick(); }));', pending: 1, newShape: true },
  { name: 'a non-async block timer helper with an argument', code: 'page.evaluate(ms => { return new Promise(resolve => setTimeout(resolve, ms)); }, 80);', pending: 1, newShape: true },
  { name: 'a non-async local wait helper', code: 'page.evaluate(() => { const wait = ms => new Promise(resolve => setTimeout(resolve, ms)); return wait(50); });', pending: 1, newShape: true },
  { name: 'a non-async dynamic import chain', code: 'page.evaluate(() => import("/js/flash-ms.js").then(module => module.default));', pending: 1, newShape: true },
  { name: 'a non-async stored import returned through then', code: 'page.evaluate(() => { const load = import("/js/ui.js"); return load.then(module => module.ready); });', pending: 1, newShape: true },
  { name: 'a non-async async IIFE result', code: 'page.evaluate(() => (async () => { await new Promise(resolve => setTimeout(resolve, 10)); return true; })());', pending: 1, newShape: true },
  { name: 'a non-async evaluateHandle timer promise', code: 'handle.evaluateHandle(() => new Promise(resolve => setTimeout(resolve, 10)));', pending: 1, newShape: true },
  { name: 'a non-async returned pinned page-method call', code: 'page.evaluate(() => window.__popover.show({ provider: "codex", profile: "main" }));', pending: 1, newShape: true, file: 'test-usages-popover-page.cjs' },
  { name: 'a non-async block returned pinned page-method call', code: 'page.evaluate(() => { return window.__page.open(); });', pending: 1, newShape: true, file: 'test-harness-page.cjs' },
  { name: 'a non-async returned computed pinned page-method call', code: 'page.evaluate(() => window.__panel["waitFor" + "Card"]("a1", "r1", 100));', pending: 1, newShape: true, file: 'test-agents-page.cjs' },
  { name: 'a non-async stored pinned page-method promise returned', code: 'page.evaluate(() => { const shown = window.__popover.show({ provider: "codex", profile: "main" }); return shown; });', pending: 1, newShape: true, file: 'test-usages-popover-page.cjs' },
  { name: 'an async awaited pinned page-method call', code: 'page.evaluate(async () => { await window.__sidebar.load(); });', pending: 1, newShape: true, file: 'test-sidebar-page.cjs' },
  // Short and setup shapes that must NOT count, even though they contain a timer or promise somewhere.
  { name: 'a short synchronous expression', code: 'page.evaluate(() => document.title);', pending: 0 },
  { name: 'a short synchronous block', code: 'page.evaluate(() => { const x = 1; return x + 1; });', pending: 0 },
  { name: 'a plain fetch-only body', code: 'page.evaluate(() => fetch("/api/x").then(response => response.json()));', pending: 0 },
  { name: 'an image decode that must not count', code: 'page.evaluate(img => img.decode());', pending: 0 },
  { name: 'a fetch-wrapper installer that must not count', code: 'page.evaluate(() => { window.fetch = (input, options) => { const response = window.__realFetch(input, options); return response.then(answer => new Promise(resolve => setTimeout(() => resolve(answer), 700))); }; });', pending: 0 },
  { name: 'a window gate assignment that must not count', code: 'page.evaluate(() => { window.__hold = new Promise(resolve => setTimeout(resolve, 500)); });', pending: 0 },
  { name: 'a standalone timer throw that must not count', code: 'page.evaluate(() => { setTimeout(() => { throw new Error("x"); }, 0); });', pending: 0 },
  { name: 'a window-stored async mount boot that must not count', code: 'page.evaluate(() => { window.__mount = (async () => { await import("/js/ui.js"); })(); window.__mount.catch(() => {}); });', pending: 0 },
  { name: 'a Promise.all of stored app promises that must not count', code: 'page.evaluate(() => Promise.all([window.__a, window.__b]));', pending: 0 },
  { name: 'a stored app promise read that must not count', code: 'page.evaluate(() => window.__ready.then(value => value));', pending: 0 },
  { name: 'a waitForFunction timer that must not count', code: 'page.waitForFunction(() => new Promise(resolve => setTimeout(resolve, 10)));', pending: 0 },
  { name: 'a page-method call not on the pinned list that must not count', code: 'page.evaluate(() => window.__panel.reset());', pending: 0, file: 'test-agents-page.cjs' },
  { name: 'a dropped pinned page-method call that must not count', code: 'page.evaluate(() => { window.__page.open(); });', pending: 0, file: 'test-harness-page.cjs' },
  { name: 'a page-method call pinned only for another script that must not count', code: 'page.evaluate(() => window.__page.open());', pending: 0, file: 'test-agents-page.cjs' },
  { name: 'a rooted page-method call that must not count', code: 'rootedEvaluate(page, () => window.__popover.show({ provider: "codex", profile: "main" }));', pending: 0, file: 'test-usages-popover-page.cjs' },
  { name: 'a deferred helper passed by name that must not count', code: 'page.evaluate(settleScript);', pending: 0 },
  { name: 'a comment mention that must not count', code: '// page.evaluate(() => new Promise(resolve => setTimeout(resolve, 10)))\nconst ok = 1;', pending: 0 },
  { name: 'a string mention that must not count', code: 'const note = "page.evaluate(() => new Promise(resolve => setTimeout(resolve, 10)))";', pending: 0 },
];

for (const fixture of fixtures) {
  const scanned = scan(fixture.code, fixture.file || null);
  assert.equal(scanned.malformed, null, `the fixture "${fixture.name}" did not scan to its closing parenthesis`);
  assert.equal(scanned.found.length, fixture.pending, `the fixture "${fixture.name}" counts ${scanned.found.length}, expected ${fixture.pending}`);
  const g5 = scanG5(fixture.code);
  if (fixture.newShape) assert.equal(g5.found.length, 0, `the fixture "${fixture.name}" must be red on the G5 inline-async scanner`);
  else if (fixture.pending) assert.equal(g5.found.length >= 1, true, `the fixture "${fixture.name}" stays covered on the G5 scanner`);
  else assert.equal(g5.found.length, 0, `the fixture "${fixture.name}" must not count on the G5 scanner either`);
  const importOnly = scanImportOnly(fixture.code).found.length;
  if (fixture.name === 'a dynamic import()') assert.equal(importOnly, 1, 'the import() shape must stay covered');
  else assert.equal(importOnly, 0, `the fixture "${fixture.name}" must not count on the import-only scanner`);
}

// The allowlist. Empty today: every scripts/*.cjs, test-ui.cjs included, roots its boot
// evaluates through rootedEvaluate. A new exception — a file that must keep an unrooted boot —
// is added here only with an explicit, reasoned entry (the file, its count and why).
const ALLOWED = {};

if (process.env.BOOT_ROOT_REPORT) {
  for (const [file, found] of [...counts].sort()) console.log(`${file}: ${found.length}`);
  process.exit(0);
}

for (const file of counts.keys()) {
  if (!ALLOWED[file]) problems.push(`no allowlist entry for ${file} (${counts.get(file).length} unrooted boot evaluate(s) at lines ${counts.get(file).map(h => h.line).join(', ')})\n  boot them through rootedEvaluate (scripts/page-goto.cjs) instead: it stores the boot promise on window with a no-op catch and awaits it in a second evaluate, so the renderer cannot collect it between fulfillment and the delivery of the CDP response ("Promise was collected", commits 02bca4961 and c0bd40cb6).`);
}
for (const [file, entry] of Object.entries(ALLOWED)) {
  const found = counts.get(file);
  const n = found ? found.length : 0;
  if (n !== entry.count) {
    problems.push(`${file}: the allowlist says ${entry.count}, the scanner counts ${n}${found ? ` (lines ${found.map(h => h.line).join(', ')})` : ''}\n  ${n < entry.count ? `the count fell: convert the file (boot through rootedEvaluate, scripts/page-goto.cjs) and lower or remove its entry (${entry.reason})` : `the count grew: a new unrooted boot evaluate — boot it through rootedEvaluate (scripts/page-goto.cjs) instead`}`);
  }
}

assert.deepEqual(problems, [], `the boot-root rule's allowlist does not match the source:\n${problems.join('\n')}`);
console.log('boot-root rule tests passed');
