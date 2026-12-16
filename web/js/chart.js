import { html, useEffect, useRef, useState } from './ui.js';

const object = value => value !== null && typeof value === 'object' && !Array.isArray(value);
const text = (value, limit) => typeof value === 'string' && Array.from(value).length <= limit;
// The series colours, in draw order. The default list is the one every chart has always drawn with; a caller may pass
// its own palette (the Insights charts pass categorical colours only, so no series reads as disabled text) without
// touching the chat plan charts, which pass none and keep this list.
const colors = ['var(--accent)', 'var(--green-text)', 'var(--orange)', 'var(--purple)', 'var(--red)', 'var(--text-primary)', 'var(--accent-hover)', 'var(--text-secondary)'];

// Match the answer validator: old messages and messages from another server still need a safe fallback here.
export function validChartData(data) {
  if (!object(data) || !['bar', 'line', 'stacked_bar'].includes(data.kind)) return false;
  if (!['title', 'x_label', 'y_label', 'unit'].every(key => data[key] === undefined || text(data[key], 160))) return false;
  if (!Array.isArray(data.labels) || !data.labels.length || data.labels.length > 200 ||
      !data.labels.every(label => text(label, 80) && label.trim())) return false;
  if (!Array.isArray(data.series) || !data.series.length || data.series.length > 8 ||
      data.labels.length * data.series.length > 200) return false;
  if (!data.series.every(series => object(series) && text(series.name, 80) && series.name.trim() &&
      Array.isArray(series.values) && series.values.length === data.labels.length &&
      series.values.every(value => typeof value === 'number' && Number.isFinite(value)))) return false;
  try { return new TextEncoder().encode(JSON.stringify(data)).length <= 64000 && scaleFor(data) !== null; } catch { return false; }
}

const maxWidth = 640, height = 250;
const plot = { left: 70, right: 20, top: 18, bottom: 36 };
const plotHeight = height - plot.top - plot.bottom;
const tickText = value => new Intl.NumberFormat(undefined, { maximumSignificantDigits: 3 }).format(value);

// A null (or undefined) value is a hole: a day without a reading. It bounds nothing, stacks nothing, and the
// drawing leaves it out. The chat plan's validator never lets a null through, so holes are drawing-only for
// callers that pass one.
const isReal = value => value !== null && value !== undefined;

function scaleFor(data) {
  let low = 0, high = 0;
  const real = isReal;
  if (data.kind === 'stacked_bar') {
    for (let index = 0; index < data.labels.length; index++) {
      let positive = 0, negative = 0;
      for (const series of data.series) {
        const value = series.values[index];
        if (!real(value)) continue;
        if (value >= 0) positive += value; else negative += value;
      }
      if (!Number.isFinite(positive) || !Number.isFinite(negative)) return null;
      low = Math.min(low, negative); high = Math.max(high, positive);
    }
  } else {
    for (const series of data.series) for (const value of series.values) {
      if (!real(value)) continue;
      low = Math.min(low, value); high = Math.max(high, value);
    }
  }
  if (low === high) { low = Math.min(low, -1); high = Math.max(high, 1); }
  const span = high - low;
  if (!Number.isFinite(span) || span <= 0) return null;
  const rough = span / 5, power = 10 ** Math.floor(Math.log10(rough));
  const step = [1, 2, 5, 10].map(factor => factor * power).find(candidate => span / candidate <= 6) || 10 * power;
  const minimum = Math.floor(low / step) * step, maximum = Math.ceil(high / step) * step;
  if (!Number.isFinite(minimum) || !Number.isFinite(maximum) || minimum === maximum) return null;
  const ticks = [];
  for (let value = minimum; value <= maximum + step / 2 && ticks.length < 9; value += step) ticks.push(Math.abs(value) < step / 1e6 ? 0 : value);
  return { minimum, maximum, ticks, y: value => plot.top + (maximum - value) / (maximum - minimum) * plotHeight };
}

const shorten = label => Array.from(label).length > 15 ? `${Array.from(label).slice(0, 14).join('')}…` : label;

// `highlight` shades whole label groups (the hours a range treats as night); `reference` draws a dashed line at a value
// (a 100% quota ceiling); `caption` false skips the figure's figcaption for a caller whose own heading already says the
// title (the aria label keeps it). All three are drawing-only and optional, so the visual-plan charts draw exactly as
// before.
export function Chart({ data, highlight = null, reference = null, palette = null, caption = true }) {
  const seriesColors = Array.isArray(palette) && palette.length ? palette : colors;
  const [active, setActive] = useState(null);
  const figure = useRef(null);
  const [width, setWidth] = useState(maxWidth);
  useEffect(() => {
    const observer = new ResizeObserver(entries => {
      setWidth(Math.min(maxWidth, Math.max(1, Math.floor(entries[0].contentRect.width))));
    });
    observer.observe(figure.current);
    return () => observer.disconnect();
  }, []);
  const scale = scaleFor(data);
  if (!scale) return null;
  const plotWidth = Math.max(1, width - plot.left - plot.right);
  const groupWidth = plotWidth / data.labels.length;
  const seriesNames = data.series.map((series, index) => data.series.some((other, otherIndex) => otherIndex !== index && other.name === series.name) ? `${series.name} (${index + 1})` : series.name);
  const summary = `${data.title || 'Chart'}: ${data.kind.replace('_', ' ')}, ${data.labels.length} labels, ${seriesNames.join(', ')}; values ${tickText(scale.minimum)} to ${tickText(scale.maximum)}${data.unit ? ` ${data.unit}` : ''}`;
  const marks = [];
  const point = (series, seriesIndex, labelIndex, x, y, value, shape) => {
    const label = `${seriesNames[seriesIndex]}, ${data.labels[labelIndex]}: ${String(value)}${data.unit ? ` ${data.unit}` : ''}`;
    const attrs = { tabIndex: 0, role: 'img', 'aria-label': label,
      onMouseEnter: () => setActive({ label, x, y }), onMouseLeave: () => setActive(null),
      onFocus: () => setActive({ label, x, y }), onBlur: () => setActive(null) };
    marks.push(shape(attrs, seriesColors[seriesIndex % seriesColors.length], label));
  };
  data.series.forEach((series, seriesIndex) => {
    if (data.kind === 'line') {
      // A null breaks the line: each run of real values is its own polyline, and a hole draws no point.
      let run = [];
      const flush = () => {
        if (run.length > 1) {
          const points = run.map(([x, y]) => `${x},${y}`).join(' ');
          marks.push(html`<polyline class=${`visual-plan-chart-line visual-plan-chart-series-${seriesIndex}`} points=${points} fill="none" stroke=${seriesColors[seriesIndex % seriesColors.length]} stroke-width="2.5" />`);
        }
        run = [];
      };
      series.values.forEach((value, index) => {
        if (!isReal(value)) { flush(); return; }
        run.push([plot.left + groupWidth * (index + .5), scale.y(value)]);
        const x = plot.left + groupWidth * (index + .5), y = scale.y(value);
        point(series, seriesIndex, index, x, y, value, (attrs, color, label) => html`<circle class=${`visual-plan-chart-mark visual-plan-chart-series-${seriesIndex}`} cx=${x} cy=${y} r="5" fill=${color} ...${attrs}><title>${label}</title></circle>`);
      });
      flush();
    } else {
      series.values.forEach((value, index) => {
        if (!isReal(value)) return; // a hole: no bar, no tooltip, the axis slot stays empty
        let start = 0;
        if (data.kind === 'stacked_bar') for (let before = 0; before < seriesIndex; before++) {
          const previous = data.series[before].values[index];
          if (Math.sign(previous) === Math.sign(value)) start += previous;
        }
        const barWidth = data.kind === 'bar' ? groupWidth * .72 / data.series.length : groupWidth * .72;
        const x = plot.left + groupWidth * (index + .14) + (data.kind === 'bar' ? seriesIndex * barWidth : 0);
        const y = Math.min(scale.y(start), scale.y(start + value));
        const barHeight = Math.max(1, Math.abs(scale.y(start + value) - scale.y(start)));
        point(series, seriesIndex, index, x + barWidth / 2, y, value, (attrs, color, label) => html`<rect class=${`visual-plan-chart-mark visual-plan-chart-series-${seriesIndex}`} x=${x} y=${y} width=${barWidth} height=${barHeight} fill=${color} ...${attrs}><title>${label}</title></rect>`);
      });
    }
  });
  // The x ticks: one every `every` labels, spaced so even the widest label fits between the tick centres — the old
  // fixed 90px budget ignored the label's own width, so ten-character dates drew on top of each other on a phone —
  // and the last label is always drawn: when it would sit on the regular tick before it, it takes that slot instead.
  const widest = Math.max(...data.labels.map(label => Array.from(label).length)) * 9 + 8;
  const every = Math.max(1, Math.ceil(data.labels.length / Math.max(2, Math.floor(plotWidth / Math.max(90, widest)))));
  const lastLabel = data.labels.length - 1;
  const tickAt = [];
  for (let index = 0; index <= lastLabel; index += every) tickAt.push(index);
  if (lastLabel % every !== 0) {
    const previous = tickAt[tickAt.length - 1];
    if ((lastLabel - previous) * groupWidth >= widest) tickAt.push(lastLabel);
    else tickAt.splice(-1, 1, lastLabel);
  }
  return html`<figure class="visual-plan-chart" data-kind=${data.kind} ref=${figure}>
    ${data.title && caption ? html`<figcaption>${data.title}</figcaption>` : null}
    <svg width=${width} height=${height} role="img" aria-label=${summary}>
      <title>${summary}</title>
      ${Array.isArray(highlight) ? highlight.filter(index => index >= 0 && index < data.labels.length).map(index => html`<rect class="visual-plan-chart-highlight" x=${plot.left + groupWidth * index} y=${plot.top} width=${groupWidth} height=${plotHeight} />`) : null}
      ${scale.ticks.map(value => html`<g><line class="visual-plan-chart-grid" x1=${plot.left} x2=${width - plot.right} y1=${scale.y(value)} y2=${scale.y(value)} /><text class="visual-plan-chart-y-tick" x=${plot.left - 10} y=${scale.y(value) + 4} text-anchor="end">${tickText(value)}${data.unit || ''}</text></g>`)}
      ${reference && Number.isFinite(Number(reference.value)) && Number(reference.value) >= scale.minimum && Number(reference.value) <= scale.maximum ? html`<g class="visual-plan-chart-reference"><line class="visual-plan-chart-reference-line" x1=${plot.left} x2=${width - plot.right} y1=${scale.y(Number(reference.value))} y2=${scale.y(Number(reference.value))} /><text class="visual-plan-chart-reference-label" x=${width - plot.right} y=${scale.y(Number(reference.value)) - 5} text-anchor="end">${reference.label || `${tickText(Number(reference.value))}${data.unit || ''}`}</text></g>` : null}
      <line class="visual-plan-chart-axis" x1=${plot.left} x2=${plot.left} y1=${plot.top} y2=${height - plot.bottom} />
      <line class="visual-plan-chart-axis" x1=${plot.left} x2=${width - plot.right} y1=${scale.y(0)} y2=${scale.y(0)} />
      ${data.labels.map((label, index) => tickAt.includes(index) ? html`<text class="visual-plan-chart-x-tick" x=${plot.left + groupWidth * (index + .5)} y=${height - plot.bottom + 18} text-anchor="middle" aria-label=${label}><title>${label}</title>${shorten(label)}</text>` : null)}
      ${data.x_label ? html`<text class="visual-plan-chart-axis-label" x=${plot.left + plotWidth / 2} y=${height - 4} text-anchor="middle">${data.x_label}</text>` : null}
      ${data.y_label && width >= 400 ? html`<text class="visual-plan-chart-axis-label" transform=${`translate(16 ${plot.top + plotHeight / 2}) rotate(-90)`} text-anchor="middle">${data.y_label}</text>` : null}
      ${marks}
    </svg>
    ${data.series.length > 1 ? html`<div class="visual-plan-chart-legend">${data.series.map((series, index) => html`<span><i style=${{ backgroundColor: seriesColors[index % seriesColors.length] }}></i>${seriesNames[index]}</span>`)}</div>` : null}
    ${active ? html`<div class="visual-plan-chart-tooltip" role="status" style=${{ left: `${active.x / width * 100}%`, top: `${active.y / height * 100}%` }}>${active.label}</div>` : null}
  </figure>`;
}
