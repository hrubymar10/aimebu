// The one imperative island of the visual plan (and of the team-flow page): mermaid draws its SVG into a node it is given, so that node is not
// Preact's to diff. `queueMermaid(node, source)` takes a placeholder `<pre class="visual-plan-code-block visual-plan-mermaid-source"><code>source</code></pre>` that a component rendered, and
// swaps it for the picture in place (class, text, `data-processed`, the SVG); on failure it shows the source and the error instead. Callers key the
// component by `source`, so a changed diagram is a new node and Preact never diffs one mermaid has already rewritten. Moved here unchanged from
// visual-plan.js: when the swap runs (a frame after the call, one diagram at a time) is what the chat's scroll anchoring measures against.
let mermaidLoader;
let mermaidQueue = Promise.resolve();
function loadMermaid() {
  if (window.mermaid) return Promise.resolve(window.mermaid);
  if (!mermaidLoader) mermaidLoader = new Promise((resolve, reject) => {
    const script = document.createElement('script');
    script.src = '/vendor/mermaid.min.js';
    script.async = true;
    script.onload = () => window.mermaid ? resolve(window.mermaid) : reject(new Error('Mermaid did not initialize'));
    script.onerror = () => reject(new Error('Mermaid could not load'));
    document.head.append(script);
  }).catch(error => { mermaidLoader = null; throw error; });
  return mermaidLoader;
}
function restoreMermaidSource(node, source, error) {
  const message = document.createElement('span'), code = document.createElement('code');
  message.className = 'visual-plan-render-error'; message.textContent = `Diagram failed to render: ${error.message || error}`;
  code.textContent = source;
  node.classList.remove('mermaid');
  node.classList.add('visual-plan-mermaid-source');
  node.replaceChildren(message, code);
}
// A diagram is a picture: a `click NODE href "…"` line makes mermaid draw the node inside a live <a>, a same-tab link to any address the author
// wrote (a phishing link under a harmless label), which the strict level allows. Every link is taken out and its drawing kept.
function stripDiagramLinks(node) {
  for (const link of [...node.querySelectorAll('a')]) link.replaceWith(...link.childNodes);
}
export function queueMermaid(node, source) {
  requestAnimationFrame(() => {
    if (!node.isConnected) return;
    mermaidQueue = mermaidQueue.catch(() => {}).then(async () => {
      const mermaid = await loadMermaid();
      if (!node.isConnected) return;
      const theme = /(?:^|-)dark$/.test(document.documentElement.dataset.theme || '') ? 'dark' : 'default';
      // Labels are drawn as SVG text, never as HTML (a label's markup is not trusted, however a diagram asks), and a diagram's own %%{init}%% block may not
      // turn that back on: `secure` lists the keys it cannot change, and htmlLabels is one of them.
      mermaid.initialize({ startOnLoad: false, securityLevel: 'strict', theme, htmlLabels: false, flowchart: { htmlLabels: false },
        secure: ['secure', 'securityLevel', 'startOnLoad', 'maxTextSize', 'suppressErrorRendering', 'maxEdges', 'htmlLabels', 'flowchart', 'dompurifyConfig'] });
      // A first render sometimes ends in mermaid's own error graphic; one retry from the original source clears that.
      for (let attempt = 0; ; attempt++) {
        node.classList.add('mermaid');
        node.classList.remove('visual-plan-mermaid-source');
        node.removeAttribute('data-processed');
        node.textContent = source;
        await mermaid.run({ nodes: [node] }).catch(error => { if (attempt) throw error; });
        stripDiagramLinks(node);
        if (node.querySelector('svg') && !node.querySelector('.error-icon, .error-text')) break;
        if (attempt) throw new Error('invalid diagram');
      }
    }).catch(error => { if (node.isConnected) restoreMermaidSource(node, source, error); });
  });
}
