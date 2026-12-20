// The item an arrow key or Home/End moves to among `count` visible items, from the one at `at`; -1 when there is nowhere to go.
export function nextIndex(count, at, key) {
  if (!count) return -1;
  if (key === 'Home') return 0;
  if (key === 'End') return count - 1;
  return (at + (key === 'ArrowDown' ? 1 : count - 1)) % count;
}

export const MOVE_KEYS = ['ArrowDown', 'ArrowUp', 'Home', 'End'];

export const visibleIndexes = items => items.flatMap((item, index) => (item.hidden ? [] : [index]));

// The menu's items in the order the bar gives them up when a phone is too narrow for every control: Sign out, System events, Memory, then Health,
// then Usages (indexes into the host's items).
export const TUCK_ORDER = [3, 0, 2, 1, 4];

// What a phone gives up before measuring (the beta.4 review's Q11): Health, Memory, Usages and Sign out live in the ⋯ menu; the bar keeps the
// Inbox, the bell, Settings and the rooms drawer. Indexes into the host's items.
export const PHONE_TUCK = [1, 2, 4, 3];
// Which items move from the bar into the menu so that the bar fits `available` pixels. `entries` are the bar's shown controls, each with its
// width and the index of the menu item it stands for (-1 for one that is never tucked); `gap` separates neighbours and `moreWidth` is the menu's
// own button, which only takes room once something is tucked. Returns the tucked item indexes in the order they went, none when everything fits.
export function planTuck({ available, gap, moreWidth, entries, order = TUCK_ORDER }) {
  const need = (list, withMore) => list.reduce((sum, entry) => sum + entry.width, withMore ? moreWidth : 0) + Math.max(0, list.length + (withMore ? 1 : 0) - 1) * gap;
  if (need(entries, false) <= available + 0.5) return [];
  const tucked = [];
  let rest = entries;
  for (const index of order) {
    if (!rest.some(entry => entry.item === index)) continue;
    tucked.push(index);
    rest = rest.filter(entry => entry.item !== index);
    if (need(rest, true) <= available + 0.5) break;
  }
  return tucked;
}

// The number the overflow button carries: the sum of the badges on offer in its menu. A hidden item, a hidden badge, a badge that is not a
// number and a number that is not positive all add nothing.
export function badgeTotal(items) {
  return items.reduce((total, item) => {
    if (item.hidden || !item.badge || item.badge.hidden) return total;
    const count = parseInt(String(item.badge.text ?? '').trim(), 10);
    return Number.isFinite(count) && count > 0 ? total + count : total;
  }, 0);
}

// The overflow button's tooltip and accessible name: the count while it carries badges, the plain label otherwise.
export function moreLabel(total) {
  return total > 0 ? `More, ${total} hidden` : 'More';
}
