import { html, render } from './ui.js';

let enabled = false;
let media;
let host;

function Flake({ index }) {
  const style = {
    '--flake-x': `${(index * 37 + 11) % 97}%`,
    '--flake-drift': `${(index % 3 - 1) * 28}px`,
    '--flake-duration': `${17 + index % 6 * 3}s`,
    '--flake-delay': `${-index * 2.7}s`,
  };
  return html`<span class="winter-flake" style=${style}><svg viewBox="0 0 32 32" aria-hidden="true"><path d="M16 2v28M2 16h28M6 6l20 20M26 6 6 26M12 5l4 4 4-4M12 27l4-4 4 4M5 12l4 4-4 4M27 12l-4 4 4 4" fill="none" stroke="currentColor" stroke-width="1.3" stroke-linecap="round" stroke-linejoin="round"/></svg></span>`;
}

function draw() {
  if (!host) host = document.querySelector('#winter-mode-host');
  if (!host) return;
  render(enabled && !media?.matches ? html`<div class=${`winter-overlay${document.hidden ? ' winter-paused' : ''}`} aria-hidden="true">${Array.from({ length: 12 }, (_, index) => html`<${Flake} key=${index} index=${index} />`)}</div>` : null, host);
}

export function setWinterMode(on) {
  if (on === enabled) return;
  enabled = on;
  if (on) {
    media = matchMedia('(prefers-reduced-motion: reduce)');
    media.addEventListener('change', draw);
    document.addEventListener('visibilitychange', draw);
    draw();
  } else {
    media?.removeEventListener('change', draw);
    document.removeEventListener('visibilitychange', draw);
    draw();
    media = null;
  }
}
