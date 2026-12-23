import { html, render, createContext, useContext, useEffect, useLayoutEffect, useRef, useState } from './ui.js';
import { renderMarkdown } from './markdown.js';
import { renderEntityRefs } from './entity-refs.js';
import { renderDiff } from './code-highlight.js';
import { queueMermaid } from './mermaid-island.js';
import { reportChunkFailure } from './lazy.js';

// A message's visual plan: its blocks (markdown, file tree, data model, endpoint, annotated code, diff, checklist, questions, diagram, canvas, prototype) and
// the collapsed full plan. Every block is a Preact component. Three things are not Preact's and stay islands, each a node a component renders empty or as a
// placeholder and a layout effect fills once: markdown (markdown.js builds DOM), a diff (code-highlight.js) and a diagram (mermaid-island.js).
export { queueMermaid };

const kinds = new Set(['markdown', 'file-tree', 'data-model', 'api-endpoint', 'annotated-code', 'diff', 'checklist', 'question-form', 'diagram', 'canvas', 'prototype', 'chart']);
const object = value => value && typeof value === 'object' && !Array.isArray(value);
const display = value => typeof value === 'string' ? value : JSON.stringify(value, null, 2) ?? String(value);
const Code = ({ value, className = 'visual-plan-code-block' }) => html`<pre class=${className}><code>${display(value)}</code></pre>`;
const Fallback = ({ value }) => html`<${Code} value=${value} className="visual-plan-raw-fallback" />`;
// markdown.js and code-highlight.js build DOM, so each host below is filled in a layout effect (the one place a ref is written), and again only when its
// source changes; Preact renders the host with no children, so it never diffs against what those modules put in it.
// A block whose markdown cannot be drawn shows its raw text block instead of its body (renderBlock's catch in the version before this one): the block gives
// its Markdown hosts `onFail`, which swaps its whole body.
const BlockFail = createContext(null);
let chartModule = null, chartLoading = null;
function ChartLazy({ data, block }) {
  const [loaded, setLoaded] = useState(chartModule);
  useEffect(() => {
    let active = true;
    chartLoading ||= import('./chart.js').then(module => { chartModule = module; return module; }, error => { chartLoading = null; reportChunkFailure(error, 'chart'); return null; });
    chartLoading.then(module => { if (active) setLoaded(module || false); });
    return () => { active = false; };
  }, []);
  if (loaded === false || loaded && !loaded.validChartData(data)) return html`<${Fallback} value=${block} />`;
  return loaded ? html`<${loaded.Chart} data=${data} />` : html`<span class="visual-plan-chart-loading">Loading chart…</span>`;
}
// The failure is kept with the source it happened to, so a new source is tried again.
function Markdown({ source, className, rawOnFail }) {
  const host = useRef(null), onFail = useContext(BlockFail), [failedFor, setFailedFor] = useState(null);
  useLayoutEffect(() => {
    try { host.current.replaceChildren(renderMarkdown(String(source))); renderEntityRefs(host.current, { keepUnresolved: true }); } catch { if (onFail && !rawOnFail) onFail(); else setFailedFor(source); }
  }, [source]);
  return failedFor === source ? html`<div class=${className}><${Code} value=${source} className="visual-plan-raw-fallback" /></div>` : html`<div class=${className} ref=${host}></div>`;
}
function Diff({ text }) {
  const code = useRef(null), [failed, setFailed] = useState(false);
  useLayoutEffect(() => { try { renderDiff(code.current, text); } catch { setFailed(true); } }, []);
  return failed ? html`<${Code} value=${text} className="visual-plan-code-block visual-plan-diff" />` : html`<pre class="visual-plan-code-block visual-plan-diff"><code ref=${code}></code></pre>`;
}
// The placeholder is the text of the diagram; mermaid-island.js swaps it for the picture a frame later.
function Diagram({ source }) {
  const node = useRef(null);
  useLayoutEffect(() => { queueMermaid(node.current, source); }, []);
  return html`<pre class="visual-plan-code-block visual-plan-mermaid-source" ref=${node}><code>${display(source)}</code></pre>`;
}
const dataOf = block => {
  if (!object(block)) return null;
  if (object(block.data)) return block.data;
  // Data given as a bare string is text for the block (markdown, diff, diagram); a string that is a JSON object is that object.
  if (typeof block.data === 'string') {
    try { const parsed = JSON.parse(block.data); if (object(parsed)) return parsed; } catch {}
    return { text: block.data };
  }
  return null;
};
const meaningful = value => value !== undefined && value !== null && (typeof value !== 'string' || value.trim() !== '') && (!Array.isArray(value) || value.length > 0);
const usable = (data, ...keys) => keys.some(key => meaningful(data[key]));
const textField = (data, key) => data[key] === undefined || typeof data[key] === 'string';
const position = data => ['x', 'y', 'w', 'h'].every(key => data[key] === undefined || Number.isFinite(Number(data[key])));
function treeEntry(entry, depth = 0) {
  if (typeof entry === 'string') return true;
  if (!object(entry) || depth > 30 || !['name', 'path', 'type', 'note', 'status', 'description'].every(key => textField(entry, key))) return false;
  return entry.children === undefined || Array.isArray(entry.children) && entry.children.every(child => treeEntry(child, depth + 1));
}
function wellFormedData(type, data) {
  switch (type) {
    case 'chart': return true; // Full bounded validation lives in the lazy chart chunk.
    case 'markdown': return typeof (data.markdown ?? data.text) === 'string';
    case 'diff': return typeof (data.diff ?? data.text) === 'string';
    case 'diagram': return typeof (data.mermaid ?? data.source ?? data.text) === 'string';
    case 'file-tree': return data.root !== undefined ? treeEntry(data.root) :
      ['files', 'children'].some(key => Array.isArray(data[key]) && data[key].every(entry => treeEntry(entry)));
    case 'data-model': {
      const entities = data.entities ?? data.tables;
      return Array.isArray(entities) && entities.every(entity => object(entity) && ['name', 'table'].every(key => textField(entity, key)) &&
        (entity.fields === undefined || Array.isArray(entity.fields) && entity.fields.every(field => typeof field === 'string' ||
          object(field) && ['name', 'type', 'notes', 'description'].every(key => textField(field, key)))));
    }
    case 'api-endpoint': return ['method', 'path', 'url', 'notes', 'description'].every(key => textField(data, key));
    case 'annotated-code': return ['code', 'source'].every(key => textField(data, key)) &&
      (data.annotations === undefined || Array.isArray(data.annotations) && data.annotations.every(note => typeof note === 'string' ||
        object(note) && ['text', 'note'].every(key => textField(note, key))));
    case 'checklist': return Array.isArray(data.items) && data.items.every(item => typeof item === 'string' ||
      object(item) && ['text', 'label'].every(key => textField(item, key)) && (item.checked === undefined || typeof item.checked === 'boolean'));
    case 'question-form': return Array.isArray(data.questions) && data.questions.every(question => object(question) &&
      typeof question.question === 'string' && textField(question, 'description') &&
      (question.options === undefined || Array.isArray(question.options) && question.options.every(option => typeof option === 'string')));
    case 'canvas': return Array.isArray(data.nodes) && data.nodes.every(node => object(node) && position(node) &&
      ['label', 'text', 'id'].every(key => textField(node, key)));
    case 'prototype': return Array.isArray(data.screens) && data.screens.every(screen => object(screen) &&
      ['id', 'title'].every(key => textField(screen, key)) &&
      (screen.elements === undefined || Array.isArray(screen.elements) && screen.elements.every(item => object(item) && position(item) &&
        ['id', 'text', 'label', 'target', 'type'].every(key => textField(item, key)))));
  }
  return false;
}
const Table = ({ rows }) => html`<table class="visual-plan-block-table"><tbody>${rows.map(row => html`<tr>${row.map((cell, index) => index === 0 ? html`<th>${display(cell)}</th>` : html`<td>${display(cell)}</td>`)}</tr>`)}</tbody></table>`;
const percent = (value, fallback) => Number.isFinite(Number(value)) ? `${Math.max(0, Math.min(100, Number(value)))}%` : `${fallback}%`;
const bounds = spec => ({ left: percent(spec.x, 0), top: percent(spec.y, 0), width: percent(spec.w, 20), height: percent(spec.h, 10) });

function fileTree(data) {
  const roots = Array.isArray(data) ? data : data.root ? [data.root] : Array.isArray(data.files) ? data.files : Array.isArray(data.children) ? data.children : [];
  if (!roots.length) return null;
  const entry = (item, depth) => {
    if (depth > 30) return null;
    const node = typeof item === 'string' ? { name: item } : item;
    if (!object(node)) return null;
    const kind = node.type === 'dir' || node.type === 'directory' || (Array.isArray(node.children) && node.children.length) ? 'dir' : 'file';
    const note = node.note || node.status || node.description;
    const children = Array.isArray(node.children) && node.children.length ? node.children.map(child => entry(child, depth + 1)).filter(Boolean) : null;
    return html`<li><span class=${`visual-plan-file-node ${kind}`}><span class="visual-plan-file-name">${String(node.name || node.path || '')}</span>${note ? html`<span class="visual-plan-file-note">${String(note)}</span>` : null}</span>${children ? html`<ul>${children}</ul>` : null}</li>`;
  };
  const items = roots.map(root => entry(root, 0)).filter(Boolean);
  return items.length ? html`<ul class="visual-plan-file-tree">${items}</ul>` : null;
}

function model(data) {
  const entities = data.entities || data.tables;
  if (!Array.isArray(entities) || !entities.length) return null;
  if (!entities.every(object)) return null;
  return html`<div>${entities.map(entity => {
    const rows = Array.isArray(entity.fields) ? entity.fields.map(field => typeof field === 'string' ? [field, '', ''] : [field?.name || '', field?.type || '', field?.notes || field?.description || '']) : [];
    return html`<div class="visual-plan-model-entity"><div class="visual-plan-model-name">${String(entity.name || entity.table || 'Entity')}</div><${Table} rows=${rows} /></div>`;
  })}</div>`;
}

function endpoint(data) {
  const rows = [['Method', data.method], ['Path', data.path || data.url], ['Request', data.request || data.request_body], ['Response', data.response || data.response_body], ['Notes', data.notes || data.description]].filter(row => meaningful(row[1]));
  return rows.length ? html`<${Table} rows=${rows} />` : null;
}

function annotatedCode(data) {
  if (!usable(data, 'code', 'source', 'annotations')) return null;
  const notes = Array.isArray(data.annotations) ? data.annotations : [];
  return html`<div><${Code} value=${data.code || data.source || ''} />${notes.length > 0 ? html`<ol class="visual-plan-annotations">${notes.map(note => html`<li>${object(note) ? html`${note.line ? html`<span>${`L${note.line} `}</span>` : null}${String(note.text || note.note || '')}` : String(note)}</li>`)}</ol>` : null}</div>`;
}

function checklist(data) {
  if (!Array.isArray(data.items) || !data.items.length) return null;
  return html`<div class="visual-plan-checklist">${data.items.map(entry => {
    const item = object(entry) ? entry : { text: entry };
    return html`<div class="visual-plan-check-row"><input type="checkbox" disabled aria-label=${String(item.text || item.label || 'Checklist item')} checked=${Boolean(item.checked)} /><span class=${item.checked ? 'checked' : null}>${String(item.text || item.label || '')}</span></div>`;
  })}</div>`;
}

function questionForm(data) {
  if (!Array.isArray(data.questions) || !data.questions.length) return null;
  const items = data.questions.map((question, index) => !object(question) ? null : html`<div class="visual-plan-question"><div class="visual-plan-question-title">${`Q${index + 1}. ${question.question || ''}`}</div>
    ${question.description ? html`<${Markdown} source=${question.description} className="visual-plan-question-desc" />` : null}
    <div class="visual-plan-question-options">${Array.isArray(question.options) ? question.options.map(option => html`<span>${String(option)}</span>`) : null}</div></div>`).filter(Boolean);
  return items.length ? html`<div class="visual-plan-question-list">${items}</div>` : null;
}

function canvas(data) {
  if (!Array.isArray(data.nodes) || !data.nodes.length) return null;
  const nodes = data.nodes.filter(object);
  return nodes.length ? html`<div class="visual-plan-canvas">${nodes.map(spec => html`<div class="visual-plan-canvas-node" style=${bounds(spec)}>${String(spec.label || spec.text || spec.id || '')}</div>`)}</div>` : null;
}

// The screens are tabs; the shown one is the component's own state (it starts on the first, as the markup did).
function Prototype({ data }) {
  const [picked, show] = useState(0);
  const screens = data.screens.map((screen, index) => object(screen) ? { screen, id: String(screen.id || `screen-${index}`), title: screen.title || screen.id || `Screen ${index + 1}` } : null).filter(Boolean);
  const shown = Math.min(picked, screens.length - 1); // an edited prototype may have fewer screens than the one that was shown
  return html`<div class="visual-plan-prototype">
    <div class="visual-plan-prototype-tabs">${screens.map((item, n) => html`<button class="row-btn visual-plan-prototype-tab" type="button" aria-pressed=${String(n === shown)} onClick=${() => show(n)}>${String(item.title)}</button>`)}</div>
    ${screens.map((item, n) => html`<section class="visual-plan-prototype-screen" data-screen-id=${item.id} hidden=${n !== shown}><strong>${String(item.title)}</strong>
      <div class="visual-plan-canvas">${Array.isArray(item.screen.elements) ? item.screen.elements.filter(object).map(spec => {
        const target = data.screens.some(candidate => object(candidate) && candidate.id === spec.target);
        const kind = target || spec.type === 'button' ? ' visual-plan-prototype-button' : spec.type === 'input' ? ' visual-plan-prototype-input' : '';
        const text = String(spec.text || spec.label || spec.id || '');
        const next = screens.findIndex(candidate => candidate.id === String(spec.target));
        return target ? html`<button class=${`visual-plan-canvas-node${kind}`} type="button" style=${bounds(spec)} onClick=${() => { if (next >= 0) show(next); }}>${text}</button>`
          : html`<div class=${`visual-plan-canvas-node${kind}`} style=${bounds(spec)}>${text}</div>`;
      }) : null}</div></section>`)}
  </div>`;
}

function blockBody(block) {
  const data = dataOf(block);
  if (!data || !kinds.has(block.type) || !wellFormedData(block.type, data)) return html`<${Fallback} value=${block} />`;
  let rendered = null;
  switch (block.type) {
    case 'chart': rendered = html`<${ChartLazy} data=${data} block=${block} />`; break;
    case 'markdown': if (usable(data, 'markdown', 'text')) rendered = html`<${Markdown} source=${data.markdown || data.text} />`; break;
    case 'file-tree': rendered = fileTree(data); break;
    case 'data-model': rendered = model(data); break;
    case 'api-endpoint': rendered = endpoint(data); break;
    case 'annotated-code': rendered = annotatedCode(data); break;
    case 'diff': if (usable(data, 'diff', 'text')) { const text = String(data.diff || data.text); rendered = html`<${Diff} text=${text} key=${text} />`; } break;
    case 'checklist': rendered = checklist(data); break;
    case 'question-form': rendered = questionForm(data); break;
    case 'diagram': { const source = data.mermaid || data.source || data.text; if (typeof source === 'string' && source.trim()) rendered = html`<${Diagram} source=${source} key=${source} />`; break; }
    case 'canvas': rendered = canvas(data); break;
    case 'prototype': rendered = Array.isArray(data.screens) && data.screens.length && data.screens.some(object) ? html`<${Prototype} data=${data} />` : null; break;
  }
  return rendered || html`<${Fallback} value=${block} />`;
}

function Block({ block }) {
  const [failedBlock, setFailedBlock] = useState(null);
  let body;
  try { body = failedBlock === block ? html`<${Fallback} value=${block} />` : blockBody(block); } catch { body = html`<${Fallback} value=${block} />`; }
  return html`<section class="visual-plan-block"><div class="visual-plan-block-header"><span class="visual-plan-block-type">${String(object(block) ? block.type || 'block' : 'block')}</span>${object(block) && block.title ? html`<span class="visual-plan-block-title">${String(block.title)}</span>` : null}</div><div class="visual-plan-block-body"><${BlockFail.Provider} value=${() => setFailedBlock(block)}>${body}</${BlockFail.Provider}></div></section>`;
}

export const VISUAL_PLAN_ROOT = { tag: 'div', class: 'visual-plan' };

export function hasVisualPlan(message) {
  const blocks = message.visual_plan, pages = message.appendix_pages;
  return !((blocks == null || (Array.isArray(blocks) && !blocks.length)) && (pages == null || (Array.isArray(pages) && !pages.length)));
}

// What goes inside the `.visual-plan` root: the blocks in order, then the full plan.
export function VisualPlanBody({ message }) {
  const blocks = message.visual_plan, pages = message.appendix_pages;
  return html`${Array.isArray(blocks) ? [...blocks].sort((a, b) => (Number(a?.order) || 0) - (Number(b?.order) || 0)).map((block, index) => html`<${Block} block=${block} key=${index} />`) : blocks != null ? html`<${Fallback} value=${blocks} />` : null}
    ${Array.isArray(pages) && pages.length ? html`<details class="visual-plan-block visual-plan-appendix"><summary>${`Full plan (${pages.length} page${pages.length === 1 ? '' : 's'})`}</summary>
      <div class="visual-plan-block-body">${pages.map((page, index) => html`<section class="visual-plan-appendix-page"><h4>${String(object(page) ? page.title || `Page ${index + 1}` : `Page ${index + 1}`)}</h4>
        ${object(page) && typeof page.body === 'string' ? html`<${Markdown} source=${page.body} className="visual-plan-appendix-body" rawOnFail=${true} />` : html`<div class="visual-plan-appendix-body"><${Fallback} value=${page} /></div>`}</section>`)}</div></details>`
      : pages != null ? html`<${Fallback} value=${pages} />` : null}`;
}

export const VisualPlan = ({ message }) => html`<${VISUAL_PLAN_ROOT.tag} class=${VISUAL_PLAN_ROOT.class}><${VisualPlanBody} message=${message} /></${VISUAL_PLAN_ROOT.tag}>`;

// Fills a root the caller owns (the chat row's `.visual-plan` div) with the plan. Called again with a changed message it updates in place: a diagram whose
// source did not change keeps its picture.
export function fillVisualPlan(wrap, message) { render(html`<${VisualPlanBody} message=${message} />`, wrap); }

// The plan as a detached node (null when the message has none), for the fixtures and tests that mount it themselves. The page draws plans with fillVisualPlan.
export function renderVisualPlan(message) {
  if (!hasVisualPlan(message)) return null;
  const host = new DocumentFragment();
  render(html`<${VisualPlan} message=${message} />`, host);
  return host.firstChild;
}
