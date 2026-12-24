// The boot-root rule (docs/design/frontend-preact.md, "The boot-root rule"): a page script's long
// async boot evaluate — an async <expr>.evaluate whose body can stay pending beyond a tick, or
// otherwise holds the protocol for a while — must run through rootedEvaluate (scripts/page-goto.cjs),
// which stores the boot promise on window so the renderer cannot collect it between fulfillment and
// the delivery of the CDP response ("Promise was collected", 02bca4961). The scanner counts, per
// scripts/*.cjs, every async evaluate/evaluateHandle call whose body awaits a timer (setTimeout, a
// zero-delay one included), requestAnimationFrame, a dynamic import(), or a helper defined inside
// the body that does (a local wait(ms), an until() polling loop, tick(), press()), and whose call
// is not already the rooted shape (the outer evaluate is a string expression that only stores the
// promise, so it is non-async and does not match). A body that only iterates operations without
// awaiting a timer (a for loop of fetches or application calls) stays out, and so do an ordinary
// fetch, an image decode, waitForFunction (a Puppeteer call, not an evaluate) and an animation's
// .finished promise. Known blind spots of the outer scan: a helper defined outside the body —
// script-level, or in the page like test-quota-page.cjs's window.__stores.limit.sync and its
// window.__render (an in-page timer helper; the sync helper near the top of that file and its
// three default-limit guard-state resets) and test-ui.cjs's quota.sync (the clean-focus read) —
// is not seen, because the body awaits a name, not a timer literal; those five sites are routed
// through rootedEvaluate by hand. The same holds for a deferred function handed to a plain
// evaluate by name (scripts/settle-colour.cjs's settleScript, now routed through rootedEvaluate
// itself), a non-async-keyword evaluate
// (page.evaluate(() => new Promise(resolve => setTimeout(…)))) — the settle/wait helpers and
// inline sleep evaluates of the page tests (for example test-columns-page.cjs's wait helpers and
// test-quota-page.cjs's settle) — an aliased evaluate, a
// comment between "(" and "async", a waitForFunction(async …) and a string-body evaluate that
// builds a boot are not matched; a comment or string between "(" and "async" that mentions
// "evaluate(async … setTimeout(" can be counted in error. The fixture self-test below pins each
// shape the rule covers, red on the parent's import-only scanner, plus the short bodies that must
// not count. An allowlist entry pins a file at
// its sanctioned count: a file the map does not name fails with a message naming rootedEvaluate,
// and an entry whose count no longer matches the scan fails too. The map is empty today; a new
// exception needs an explicit, reasoned entry here.
'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const scriptsDir = __dirname;

// A small lexer over the call's arguments: honours strings, template literals (including
// ${…} interpolations and nested templates), line and block comments and regex literals
// (told from division by the previous meaningful character, keywords included), so an
// import() inside a nested call or a regex in the body cannot end the scan early. Returns
// the index just past the matching ")" or -1.
const REGEX_PRECEDING_KEYWORDS = new Set(['return', 'typeof', 'instanceof', 'in', 'of', 'new', 'delete', 'void', 'throw', 'case', 'do', 'else', 'yield', 'await']);
function matchCall(text, start) {
  const stack = [{ braces: 0, parens: 1 }]; // the call's own "(" is already open
  let inRegexClass = false, prev = '', word = '';
  for (let i = start; i < text.length; i++) {
    const ch = text[i];
    const top = stack[stack.length - 1];
    if (!top) return -1; // a drained stack means a malformed scan; the caller reports it
    if (top.template) {
      if (ch === '\\') { i++; prev = 'x'; word = ''; continue; }
      if (ch === '`') { stack.pop(); prev = '`'; word = ''; continue; }
      if (ch === '$' && text[i + 1] === '{') { i++; stack.push({ braces: 0, parens: 0 }); prev = '{'; word = ''; continue; }
      prev = ch;
      continue;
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
    if (/\s/.test(ch)) continue; // whitespace keeps the trailing word, so "return /" still reads as a keyword
    if (/[\w$]/.test(ch)) { word += ch; prev = ch; continue; }
    const isKeyword = REGEX_PRECEDING_KEYWORDS.has(word);
    word = '';
    if (ch === '/') {
      // A regex literal, not a division: the previous meaningful character (or a preceding
      // keyword like return) decides.
      if (isKeyword || !prev || !/[\w$)\]}"'`./]/.test(prev)) { top.regex = true; inRegexClass = false; prev = 'r'; continue; }
      prev = ch; continue;
    }
    if (ch === '(') top.parens++;
    else if (ch === ')') {
      if (top.parens === 1 && stack.length === 1) return i + 1;
      top.parens--;
    }
    else if (ch === '{') top.braces++;
    else if (ch === '}') {
      if (top.braces === 0) { stack.pop(); prev = '}'; continue; } // closes a ${…} interpolation
      top.braces--;
    }
    if (!/\s/.test(ch)) prev = ch;
  }
  return -1;
}

const files = fs.readdirSync(scriptsDir).filter(name => name.endsWith('.cjs') && name !== path.basename(__filename));
const counts = new Map(); // file -> [{ line, receiver, kind }]
const problems = [];
// The pending-body test: an async evaluate whose body can stay pending beyond a tick — it awaits a
// timer (setTimeout, a zero-delay one included: it still yields to another task, and several
// callbacks chain those ticks), requestAnimationFrame, a dynamic import(), or a helper defined
// inside the body that does (a local wait(ms), until() polling loop, tick() or press()). A body
// that only iterates operations without awaiting a timer (a for loop of fetches or application
// calls) stays out, and so do an ordinary fetch, an image decode, waitForFunction (a Puppeteer
// call, not an evaluate) and an animation's .finished promise. Known blind spots of the scan: a
// helper defined outside the body — script-level, or in the page like test-quota-page.cjs's
// window.__stores.limit.sync and its window.__render (an in-page timer helper; the sync helper
// near the top of that file and its three default-limit guard-state resets) and test-ui.cjs's
// quota.sync (the clean-focus read) — is not seen, because the body awaits a name, not a timer
// literal; those five sites are routed through rootedEvaluate by hand. The same holds for a
// deferred function handed to a plain evaluate by name (scripts/settle-colour.cjs's
// settleScript, now routed through rootedEvaluate itself); a non-async-keyword evaluate
// (page.evaluate(() => new Promise(resolve =>
// setTimeout(...)))) — the settle/wait helpers and inline sleep evaluates of the page tests (for
// example test-columns-page.cjs's wait helpers and test-quota-page.cjs's settle) — an aliased
// evaluate, a comment between "(" and "async", a
// waitForFunction(async …) and a string-body evaluate that builds a boot are not matched; a
// comment or string between "(" and "async" that mentions "evaluate(async … setTimeout(" can be
// counted in error. An allowlist entry pins a file at
// its sanctioned count: a file the map does not name fails with a message naming rootedEvaluate,
// and an entry whose count no longer matches the scan fails too. The map is empty today; a new
// exception needs an explicit, reasoned entry here.
const pendingBody = body => /\bimport\s*\(/.test(body) || /\bsetTimeout\s*\(/.test(body) || /\brequestAnimationFrame\s*\(/.test(body);

const scanWith = (text, pending) => {
  const found = [];
  // An async call to evaluate/evaluateHandle on any receiver: the body is brace-matched from the
  // first "(" after the name so an import() inside a nested call cannot end it early.
  const re = /(?<![\w$.])([\w$.]*)\.?(evaluate|evaluateHandle)\s*\(\s*async\b/g;
  let match;
  while ((match = re.exec(text))) {
    const open = text.indexOf('(', match.index + match[0].indexOf('('));
    const end = matchCall(text, open + 1); // the lexer counts the call's own "(" as already open
    if (end < 0) return { found, malformed: `${text.slice(0, match.index).split('\n').length}` };
    const body = text.slice(open + 1, end - 1);
    // The body itself is scanned with the same bracket logic: the pending await must open and close
    // inside this call's arguments, not across them.
    if (!pending(body)) continue;
    const receiver = match[1] || 'page';
    found.push({ line: text.slice(0, match.index).split('\n').length, receiver, kind: match[2] });
  }
  return { found, malformed: null };
};

const scan = text => scanWith(text, pendingBody);

for (const file of files) {
  const text = fs.readFileSync(path.join(scriptsDir, file), 'utf8');
  const { found, malformed } = scan(text);
  if (malformed) { problems.push(`${file}: an async evaluate call near line ${malformed} did not scan to its closing parenthesis — the scanner or the file is malformed; fix before relying on the count`); continue; }
  if (found.length) counts.set(file, found);
}

// The fixtures: the shapes the rule covers, red on the parent scanner (whose body test saw only
// import()), plus the short body that must not count. Each fixture names what the widened rule
// counts and what the import-only rule counted, so a widening that stops covering a shape fails
// here.
const fixtures = [
  { name: 'a timer await', code: 'page.evaluate(async () => { await new Promise(resolve => setTimeout(resolve, 400)); });', pending: 1 },
  { name: 'a zero-delay tick', code: 'page.evaluate(async () => { await new Promise(resolve => setTimeout(resolve, 0)); });', pending: 1 },
  { name: 'a requestAnimationFrame await', code: 'page.evaluate(async () => { await new Promise(resolve => requestAnimationFrame(resolve)); });', pending: 1 },
  { name: 'a polling until loop', code: 'page.evaluate(async () => { const until = async () => { while (!ready()) await new Promise(resolve => setTimeout(resolve, 20)); }; await until(); });', pending: 1 },
  { name: 'a local wait(ms) helper', code: 'page.evaluate(async () => { const wait = ms => new Promise(resolve => setTimeout(resolve, ms)); await wait(50); });', pending: 1 },
  { name: 'a dynamic import()', code: 'page.evaluate(async () => { await import("/js/ui.js"); });', pending: 1 },
  { name: 'a short body that must not count', code: 'page.evaluate(async () => { return document.title; });', pending: 0 },
  { name: 'a fetch loop that must not count', code: 'page.evaluate(async () => { for (const path of paths) await fetch(path); });', pending: 0 },
  // The blind spot pinned, not fixed: a deferred function handed to a plain evaluate by name is
  // invisible to the body scan (the argument is not an inline async body). settle-colour.cjs's
  // settleScript is that shape, so it is routed through rootedEvaluate instead of left to this gap.
  { name: 'a deferred helper passed by name that must not count', code: 'page.evaluate(settleScript);', pending: 0 },
];
const importOnly = body => /\bimport\s*\(/.test(body);
for (const fixture of fixtures) {
  const scanned = scan(fixture.code);
  assert.equal(scanned.malformed, null, `the fixture "${fixture.name}" did not scan to its closing parenthesis`);
  assert.equal(scanned.found.length, fixture.pending, `the fixture "${fixture.name}" counts ${scanned.found.length}, expected ${fixture.pending}`);
  const parent = scanWith(fixture.code, importOnly).found.length;
  if (fixture.name === 'a dynamic import()') assert.equal(parent, 1, 'the import() shape must stay covered');
  else if (fixture.pending) assert.equal(parent, 0, `the fixture "${fixture.name}" must be red on the parent's import-only scanner`);
  else assert.equal(parent, 0, `the fixture "${fixture.name}" must not count on the parent's scanner either`);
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
