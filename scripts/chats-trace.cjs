// Diagnostics for a smoke click that waits for a chat row (scripts/ui-smoke-lib.cjs domClick): what the server last answered for the chats list and
// which rows the sidebar draws at that moment, so a gate failure names the cause. It only listens to the page's network responses (no request of
// its own, no wait), so a passing run is not changed.
'use strict';

// Starts listening on `page`; returns { last }, where `last` is the latest observed /api/agent-dms answer as { status, ids } (ids: the room ids it listed, or
// the joinable ones as `offer:<id>`) or null before any.
function traceChats(page) {
  const trace = { last: null };
  page.on('response', response => {
    let path; try { path = new URL(response.url()).pathname; } catch { return; }
    if (path !== '/api/agent-dms' || response.request().method() !== 'GET') return;
    const entry = { status: response.status(), ids: null };
    trace.last = entry;
    response.text().then(text => {
      try { const body = JSON.parse(text); entry.ids = [...(body.rooms || []).map(room => room.id), ...(body.joinable || []).map(offer => `offer:${offer.id}`)]; } catch { entry.ids = `unreadable: ${String(text).slice(0, 200)}`; }
    }, () => { entry.ids = 'body unavailable'; });
  });
  return trace;
}

// The sidebar's rooms as drawn: id and kind (the kind is the row icon's data-room-type) of every row.
const drawnRooms = () => [...document.querySelectorAll('[data-room-id]')].map(group => `${group.dataset.roomId}:${group.querySelector('.room-item-icon')?.dataset.roomType ?? '?'}`);

async function chatsReport(trace, page) {
  const last = trace.last ? `${trace.last.status} ${Array.isArray(trace.last.ids) ? `[${trace.last.ids.join(', ')}]` : trace.last.ids ?? 'body pending'}` : 'none seen';
  let rooms; try { rooms = (await page.evaluate(drawnRooms)).join(', '); } catch (error) { rooms = `could not be read: ${error}`; }
  return [`last /api/agent-dms answer observed on the network (a faked fetch in the page leaves none): ${last}`, `rooms drawn (id:kind): ${rooms}`].join('\n');
}

module.exports = { traceChats, chatsReport, drawnRooms };
