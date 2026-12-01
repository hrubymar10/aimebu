// The shared download anchor (web/js/pages/download-anchor.js) in Node's vm over a small document stand-in: the link carries the URL and the
// file name, is clicked, and is gone from the body again. In `make test-web`.
'use strict';
const assert = require('node:assert/strict');
const { pathToFileURL } = require('node:url');
const path = require('node:path');

const seen = [];

class FakeNode {
  constructor(tag) { this.tagName = tag; this.children = []; this.parentNode = null; }
  append(...nodes) { for (const node of nodes) { node.remove(); node.parentNode = this; this.children.push(node); seen.push(`append ${node.tagName}`); } }
  remove() { if (!this.parentNode) return; const at = this.parentNode.children.indexOf(this); if (at >= 0) this.parentNode.children.splice(at, 1); this.parentNode = null; seen.push(`remove ${this.tagName}`); }
  click() { seen.push(`click ${this.tagName}`); }
}

globalThis.document = {
  createElement: tag => { seen.push(`make ${tag}`); return new FakeNode(tag); },
  body: new FakeNode('body'),
};

(async () => {
  const { downloadAnchor } = await import(pathToFileURL(path.join(__dirname, '..', 'web', 'js', 'pages', 'download-anchor.js')));
  const body = document.body;
  downloadAnchor('blob:https://x/1', 'aimebu-settings-backup.json');
  assert.deepEqual(seen, ['make a', 'append a', 'click a', 'remove a'], 'the anchor is made, placed, clicked and removed, in that order');
  assert.equal(body.children.length, 0, 'the anchor is dropped again at once');
  // The anchor itself is gone with it; make one and keep it to read what the helper set on it.
  seen.length = 0;
  let link = null;
  const originalCreate = document.createElement;
  document.createElement = tag => (link = originalCreate(tag));
  downloadAnchor('blob:https://x/2', 'room.md');
  document.createElement = originalCreate;
  assert.deepEqual([link.href, link.download], ['blob:https://x/2', 'room.md'], 'the anchor carries the URL and the file name');
  console.log('download anchor tests passed');
})().catch(error => { console.error(error); process.exit(1); });
