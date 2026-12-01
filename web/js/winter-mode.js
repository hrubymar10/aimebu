// The overlay exists only while this account enables it and motion is allowed.
let enabled = false;
let media;
let overlay;

const flake = '<svg viewBox="0 0 32 32" aria-hidden="true"><path d="M16 2v28M2 16h28M6 6l20 20M26 6 6 26M12 5l4 4 4-4M12 27l4-4 4 4M5 12l4 4-4 4M27 12l-4 4 4 4" fill="none" stroke="currentColor" stroke-width="1.3" stroke-linecap="round" stroke-linejoin="round"/></svg>';

function visible() {
  if (!enabled) return;
  if (media.matches) {
    overlay?.remove();
    overlay = null;
    return;
  }
  if (overlay) return;
  overlay = document.createElement('div');
  overlay.className = 'winter-overlay';
  overlay.setAttribute('aria-hidden', 'true');
  for (let i = 0; i < 12; i++) {
    const item = document.createElement('span');
    item.className = 'winter-flake';
    item.style.setProperty('--flake-x', `${(i * 37 + 11) % 97}%`);
    item.style.setProperty('--flake-drift', `${(i % 3 - 1) * 28}px`);
    item.style.setProperty('--flake-duration', `${17 + i % 6 * 3}s`);
    item.style.setProperty('--flake-delay', `${-i * 2.7}s`);
    item.innerHTML = flake;
    overlay.append(item);
  }
  document.body.append(overlay);
  pauseWhenHidden();
}

function pauseWhenHidden() {
  overlay?.classList.toggle('winter-paused', document.hidden);
}

export function setWinterMode(on) {
  if (on === enabled) return;
  enabled = on;
  if (on) {
    media = matchMedia('(prefers-reduced-motion: reduce)');
    media.addEventListener('change', visible);
    document.addEventListener('visibilitychange', pauseWhenHidden);
    visible();
  } else {
    media?.removeEventListener('change', visible);
    document.removeEventListener('visibilitychange', pauseWhenHidden);
    media = null;
    overlay?.remove();
    overlay = null;
  }
}
