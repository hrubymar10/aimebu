import { html, signal, batch, useState, useEffect } from '../../ui.js';
import { request, currentUser } from '../../api.js';
import { timeSettings, formatDate } from '../../time.js';
import { RANGES, DEFAULT_RANGE, insightsPath, isEmpty, normalizeInsights, METRIC_KEYS, DEFAULT_METRIC, readMetric, saveMetric } from './insights-model.js';
import { InsightsView } from './insights-view.js';

// The tab's data: one read of GET /api/usages/insights for the chosen range, normalized into the view's model.
// The panel is busy from its first paint, not from the first effect. A range change aborts the request still in
// flight (so the server stops its query through the request context) and starts a new generation, so an answer
// that arrives after a newer request is dropped. The store is injectable (a test passes its own fetchInsights)
// and the person's saved zone is sent as tz (the browser's zone only when none is saved).
export const browserTimeZone = () => { try { return Intl.DateTimeFormat().resolvedOptions().timeZone || ''; } catch { return ''; } };

// The zone the figures are bucketed in: the person's saved profile zone, and the browser's only when no zone is saved.
export const insightsZone = () => timeSettings().zone || browserTimeZone();

export class InsightsStore {
  constructor({ fetchInsights = null, tz = insightsZone() } = {}) {
    this.fetchInsights = fetchInsights || ((path, options) => request(path, options));
    this.tz = tz;
    // The range the person asked for (wanted) and the range the figures on screen belong to (range). A range change
    // starts the read at once but moves the highlight only when its answer lands: while the old range's figures are
    // still shown, the old pill stays lit, so the numbers never read as if they were the new range's.
    this.range = signal(DEFAULT_RANGE);
    this.wanted = signal(DEFAULT_RANGE);
    this.model = signal(null);
    this.error = signal('');
    this.loading = signal(true);
    this.generation = 0;
    this.controller = null;
    this.alive = true;
  }

  async load() {
    if (!this.alive) return;
    const generation = ++this.generation;
    this.controller?.abort();
    const controller = new AbortController();
    this.controller = controller;
    batch(() => { this.loading.value = true; this.error.value = ''; });
    try {
      const raw = await this.fetchInsights(insightsPath(this.wanted.peek(), this.tz), { signal: controller.signal });
      if (!this.alive || generation !== this.generation) return;
      const model = normalizeInsights(raw);
      batch(() => { this.range.value = this.wanted.peek(); this.model.value = model; this.loading.value = false; this.controller = null; });
    } catch (failure) {
      if (!this.alive || generation !== this.generation) return;
      this.controller = null;
      batch(() => { this.error.value = failure?.message || 'Could not load the insights'; this.loading.value = false; });
    }
  }

  setRange(range) {
    if (!RANGES.some(([key]) => key === range)) return this.load();
    this.wanted.value = range;
    return this.load();
  }

  destroy() { this.alive = false; this.generation++; this.controller?.abort(); this.controller = null; }
}

function RangeButtons({ range, onRange, firstRecord = '' }) {
  return html`<span class="insights-range" role="group" aria-label="Range">
    ${RANGES.map(([key, label]) => html`<button type="button" class=${`btn insights-range-button${range === key ? ' is-active' : ''}`} aria-pressed=${String(range === key)} onClick=${() => onRange(key)}>${label}</button>`)}
    ${firstRecord ? html`<span class="insights-range-since">Data since ${formatDate(firstRecord)}</span>` : null}
  </span>`;
}

// The panel keeps the range selector outside the view, so a range with no data (or a failed read) still offers the
// other ranges; the selector stays usable while a read is in flight, so a person can switch windows and abort it.
// The panel starts busy and shows the loading state before the first answer; the view is replaced by the loading,
// empty and error states.
export function InsightsPanel({ store: given = null, fetchInsights = null, tz = insightsZone(), user = '' }) {
  const [own] = useState(() => given || new InsightsStore({ fetchInsights, tz }));
  const store = given || own;
  const [metric, setMetric] = useState(() => METRIC_KEYS.has(readMetric(user)) ? readMetric(user) : DEFAULT_METRIC);
  const chooseMetric = next => {
    if (!METRIC_KEYS.has(next)) return;
    setMetric(next);
    saveMetric(user, next);
  };
  useEffect(() => { void store.load(); return () => { if (!given) store.destroy(); }; }, []);
  const model = store.model.value, error = store.error.value, loading = store.loading.value, range = store.range.value;
  return html`<div class="insights-panel" aria-busy=${String(loading)}>
    <div class="insights-toolbar">
      <${RangeButtons} range=${range} onRange=${next => store.setRange(next)} firstRecord=${model?.firstRecord || ''} />
      ${loading && model ? html`<span class="insights-status" role="status">Loading…</span>` : null}
    </div>
    <p id="insights-error" class="error" role="alert">${error}</p>
    ${error && !model ? html`<button type="button" class="btn" onClick=${() => store.load()}>Try again</button>` : null}
    ${!model && loading ? html`<p class="settings-desc insights-loading" role="status">Loading insights…</p>` : null}
    ${model && !error ? (isEmpty(model)
      ? html`<div class="insights-empty-wrap" role="note"><p>No data in this range yet.</p></div>`
      : html`<${InsightsView} model=${model} metric=${metric} onMetric=${chooseMetric} />`) : null}
  </div>`;
}
