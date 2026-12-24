// The boot-root rule (docs/design/frontend-preact.md, "The boot-root rule"): a page script's long
// async boot evaluate — an async <expr>.evaluate whose body awaits a dynamic import() or otherwise
// holds the protocol for a while — must run through rootedEvaluate (scripts/page-goto.cjs), which
// stores the boot promise on window so the renderer cannot collect it between fulfillment and the
// delivery of the CDP response ("Promise was collected", 02bca4961). The scanner counts, per
// scripts/*.cjs, every async evaluate/evaluateHandle call whose body awaits import() and whose
// call is not already the rooted shape (the outer evaluate is a string expression that only
// stores the promise, so it is non-async and does not match). The scope is exactly that shape: an
// async evaluate whose body opens and closes an import() inside the call's own arguments — a call
// whose body holds no import(), a non-async call or a waitForFunction is not counted. Known blind
// spots of the outer scan: an aliased evaluate, a comment between "(" and "async", a
// waitForFunction(async …) and a string-body evaluate that builds a boot are not matched; a
// comment or string between "(" and "async" that mentions "evaluate(async … import(" can be
// counted in error. An allowlist entry pins a file at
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
for (const file of files) {
  const text = fs.readFileSync(path.join(scriptsDir, file), 'utf8');
  const lines = [];
  // An async call to evaluate/evaluateHandle on any receiver: the body is brace-matched from the
  // first "(" after the name so an import() inside a nested call cannot end it early.
  const re = /(?<![\w$.])([\w$.]*)\.?(evaluate|evaluateHandle)\s*\(\s*async\b/g;
  let match;
  while ((match = re.exec(text))) {
    const open = text.indexOf('(', match.index + match[0].indexOf('('));
    const end = matchCall(text, open + 1); // the lexer counts the call's own "(" as already open
    if (end < 0) { problems.push(`${file}: an async ${match[2]} call near line ${text.slice(0, match.index).split('\n').length} did not scan to its closing parenthesis — the scanner or the file is malformed; fix before relying on the count`); continue; }
    const body = text.slice(open + 1, end - 1);
    // The body itself is scanned with the same bracket logic: the import( must open and close
    // inside this call's arguments, not across them.
    if (!/\bimport\s*\(/.test(body)) continue;
    const receiver = match[1] || 'page';
    lines.push({ line: text.slice(0, match.index).split('\n').length, receiver, kind: match[2] });
  }
  if (lines.length) counts.set(file, lines);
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
