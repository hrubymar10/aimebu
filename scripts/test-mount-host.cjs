// The shared mount host (web/js/pages/mount-host.js) in Node's vm over a small document stand-in: what it makes, where it lands, and how it is
// cleared, moved and destroyed. In `make test-web`.
'use strict';
const assert = require('node:assert/strict');
const { pathToFileURL } = require('node:url');
const path = require('node:path');

// The helper only makes elements, sets attributes and places them; a fake node covers exactly that.
class FakeNode {
  constructor(tag) { this.tagName = tag; this.children = []; this.parentNode = null; this.attrs = new Map(); this.id = ''; this.className = ''; }
  setAttribute(name, value) { this.attrs.set(name, String(value)); }
  append(...nodes) { for (const node of nodes) { node.remove(); node.parentNode = this; this.children.push(node); } }
  before(node) { node.remove(); const at = this.parentNode.children.indexOf(this); this.parentNode.children.splice(at, 0, node); node.parentNode = this.parentNode; }
  after(node) { node.remove(); const at = this.parentNode.children.indexOf(this); this.parentNode.children.splice(at + 1, 0, node); node.parentNode = this.parentNode; }
  remove() { if (!this.parentNode) return; const at = this.parentNode.children.indexOf(this); if (at >= 0) this.parentNode.children.splice(at, 1); this.parentNode = null; }
  replaceChildren() { for (const child of this.children) child.parentNode = null; this.children = []; }
}

globalThis.document = { createElement: tag => new FakeNode(tag), body: new FakeNode('body') };

(async () => {
  const { mountHost, clearHost, moveHost } = await import(pathToFileURL(path.join(__dirname, '..', 'web', 'js', 'pages', 'mount-host.js')));
  const body = document.body;
  const at = (parent, index) => parent.children[index < 0 ? parent.children.length + index : index];

  // A host with no place lands last in the body, and destroy takes it out again.
  {
    const host = mountHost();
    assert.equal(host.node.tagName, 'div');
    assert.equal(at(body, -1), host.node, 'a host with no place is appended to the body');
    host.destroy();
    assert.ok(!body.children.includes(host.node), 'destroy removes the host');
  }
  // The identity attributes: tag, id, class, aria-label, aria-labelledby, and extra attributes (false and null make none).
  {
    const host = mountHost({ tag: 'section', id: 'settings-x', className: 'settings-section', label: 'X', labelledBy: 'x-title', attrs: { role: 'region', hidden: '', empty: false, gone: null } });
    assert.deepEqual([host.node.tagName, host.node.id, host.node.className], ['section', 'settings-x', 'settings-section']);
    assert.deepEqual([...host.node.attrs.entries()], [['aria-label', 'X'], ['aria-labelledby', 'x-title'], ['role', 'region'], ['hidden', '']], 'the attributes are set, false and null make none');
    host.destroy();
  }
  // after and before place the host beside a node of the parent it names; parent places it last in that parent.
  {
    const parent = new FakeNode('div');
    const first = new FakeNode('span');
    parent.append(first);
    const after = mountHost({ after: first });
    assert.equal(at(parent, -1), after.node, 'after places the host right after the node');
    const before = mountHost({ before: first });
    assert.equal(at(parent, 0), before.node, 'before places the host right before the node');
    const last = mountHost({ parent });
    assert.equal(at(parent, -1), last.node, 'parent places the host last in it');
    // A placed host moves with place(); it is never in two parents at once.
    const moved = mountHost({ parent: body });
    moved.place({ parent });
    assert.ok(!body.children.includes(moved.node) && parent.children.includes(moved.node), 'place moves the host to the new parent');
    moved.place({ after: first });
    assert.equal(at(parent, parent.children.indexOf(first) + 1), moved.node, 'place moves the host beside a node');
  }
  // clearHost empties a static container before a page is mounted into it.
  {
    const container = new FakeNode('div');
    const child = new FakeNode('p');
    container.append(child);
    clearHost(container);
    assert.deepEqual([container.children.length, child.parentNode], [0, null], 'clearHost detaches the container\'s children');
  }
  // moveHost moves an existing element: into a parent, before a node of another parent.
  {
    const from = new FakeNode('div'), to = new FakeNode('div');
    const body2 = new FakeNode('p'), button = new FakeNode('button');
    from.append(body2);
    to.append(button);
    moveHost(body2, { parent: to });
    assert.deepEqual([from.children.length, at(to, -1)], [0, body2], 'moveHost appends the element to the new parent');
    moveHost(body2, { before: button });
    assert.equal(at(to, 0), body2, 'moveHost places the element before a node');
  }
  console.log('mount host tests passed');
})().catch(error => { console.error(error); process.exit(1); });
