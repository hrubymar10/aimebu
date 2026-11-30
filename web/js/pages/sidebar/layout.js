import { currentUser } from '../../api.js';

export const LAYOUTS = ['asis', 'a', 'b', 'c'];
export const layoutKey = user => `aimebu2.ui.sidebar_layout.${user}`;

// The existing room list limits count bubbles to homes and DMs. Compact layouts
// give each room its own count while keeping the open room and closed rooms read.
export function layoutUnread(room, viewUnread, layout, counted) {
  if (layout === 'asis' || room.kind === 'home' || room.kind === 'dm') return viewUnread;
  if (room.id === counted || room.lifecycle === 'closed') return 0;
  return Math.max(0, room.unread_count || 0);
}

export function sidebarLayout() {
  const override = new URLSearchParams(location.search).get('sidebar');
  if (LAYOUTS.includes(override)) return override;
  try {
    const stored = localStorage.getItem(layoutKey(currentUser));
    if (LAYOUTS.includes(stored)) return stored;
  } catch { /* Private browsing keeps the default layout. */ }
  return 'asis';
}
