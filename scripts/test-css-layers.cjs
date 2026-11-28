// The stylesheet structure (CONTRIBUTING.md, UI conventions): every file under web/css is linked once by index.html, in the order that makes the cascade,
// layers.css first; every rule of every other file sits inside a named @layer that layers.css declares; and the layers that only carry custom properties
// (tokens, themes) hold nothing else.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const web = path.join(__dirname, '..', 'web');
const dir = path.join(web, 'css');

// A top-level splitter that, unlike a browser, refuses what a browser would silently drop (a stray "}" swallows the next rule).
function topLevel(text, file) {
  const items = []; let depth = 0, start = 0, i = 0;
  const strip = s => s.replace(/\/\*[\s\S]*?\*\//g, '').trim();
  while (i < text.length) {
    const c = text[i];
    if (c === '/' && text[i + 1] === '*') { const e = text.indexOf('*/', i + 2); assert.ok(e >= 0, `${file}: unterminated comment`); i = e + 2; continue; }
    if (c === '"' || c === "'") { i++; while (i < text.length && text[i] !== c) { if (text[i] === '\\') i++; i++; } i++; continue; }
    if (c === '{') depth++;
    else if (c === '}') { assert.ok(depth > 0, `${file}: stray "}" at offset ${i}: a browser drops the rule after it`); depth--; if (depth === 0) { items.push(strip(text.slice(start, i + 1))); start = i + 1; } }
    else if (c === ';' && depth === 0) { items.push(strip(text.slice(start, i + 1))); start = i + 1; }
    i++;
  }
  assert.equal(depth, 0, `${file}: unbalanced braces`);
  assert.equal(strip(text.slice(start)), '', `${file}: text after the last rule`);
  return items.filter(Boolean);
}
const inner = block => block.slice(block.indexOf('{') + 1, block.lastIndexOf('}'));

const index = fs.readFileSync(path.join(web, 'index.html'), 'utf8');
const linked = [...index.matchAll(/<link rel="stylesheet" href="\/css\/([\w.-]+\.css)">/g)].map(match => match[1]);
const files = fs.readdirSync(dir).filter(name => name.endsWith('.css')).sort();
assert.deepEqual(linked.slice().sort(), files, 'index.html links every file of web/css, once');
assert.equal(new Set(linked).size, linked.length, 'no stylesheet is linked twice');
assert.equal(linked[0], 'layers.css', 'layers.css loads first: it names the order of the layers');
assert.ok(!/href="\/(v1|style|theme-v1|v2-only)\.css"/.test(index), 'the old stylesheets are gone');

const declared = new Set();
const layerNames = topLevel(fs.readFileSync(path.join(dir, 'layers.css'), 'utf8'), 'layers.css');
for (const item of layerNames) {
  const match = /^@layer\s+([^{;]+);$/.exec(item);
  assert.ok(match, `layers.css only declares layers, found: ${item.slice(0, 60)}`);
  for (const name of match[1].split(',')) declared.add(name.trim());
}
for (const top of ['reset', 'tokens', 'base', 'layout', 'components', 'themes', 'utilities']) assert.ok(declared.has(top), `layer ${top} is declared`);
assert.deepEqual([...declared].filter(name => !name.includes('.')).slice(0, 7), ['reset', 'tokens', 'base', 'layout', 'components', 'themes', 'utilities'], 'the layers come in this order');

const used = new Set();
for (const file of files.filter(name => name !== 'layers.css')) {
  const items = topLevel(fs.readFileSync(path.join(dir, file), 'utf8'), file);
  assert.ok(items.length > 0, `${file}: has rules`);
  for (const item of items) {
    const match = /^@layer\s+([\w.-]+)\s*\{/.exec(item);
    assert.ok(match, `${file}: a rule outside a layer: ${item.slice(0, 70)}`);
    assert.ok(declared.has(match[1]), `${file}: layer ${match[1]} is not declared in layers.css`);
    used.add(match[1]);
    if (match[1] === 'tokens' || match[1] === 'themes') {
      for (const rule of topLevel(inner(item), file)) {
        assert.ok(!rule.startsWith('@'), `${file}: ${match[1]} holds style rules only: ${rule.slice(0, 60)}`);
        const body = inner(rule).replace(/\/\*[\s\S]*?\*\//g, '');
        for (const declaration of body.split(';').map(part => part.trim()).filter(Boolean)) {
          assert.match(declaration, /^(--[\w-]+|color-scheme)\s*:/, `${file}: ${match[1]} sets tokens only, found "${declaration.slice(0, 50)}" in ${rule.split('{')[0].trim()}`);
        }
      }
    }
  }
}
for (const name of used) assert.ok(declared.has(name), `layer ${name} is declared`);
console.log(`css layers ok: ${files.length} files, ${used.size} layers in use`);
