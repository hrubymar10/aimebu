import { request } from './api.js';
import { html } from './ui.js';

// Draws v1's "Seen by" strip: each member's read position marks the newest
// loaded message they have read, except their own. Humans report their
// stored read cursor; agents report the newest message they took into a turn.
//
// The strip is part of the row (pages/chat/rows.js renders `Receipts`): a node
// Preact owns is never written by other code, so this module only computes the
// per-message receipt lists and asks the chat to draw the rows whose strip
// changed.
export class ReadReceipts {
  constructor(chat) {
    this.chat = chat;
    this.receipts = [];
    this.roomID = '';
    this.timer = 0;
    this.requestID = 0;
    // Messages arrive, prepend and reset through several chat paths; watching
    // the list keeps the strips in step without chat knowing about them.
    this.observer = new MutationObserver(() => this.schedule());
    this.observer.observe(chat.list, { childList: true });
  }
  schedule() {
    clearTimeout(this.timer);
    this.timer = setTimeout(() => this.refresh(), 300);
  }
  async refresh() {
    const room = this.chat.room;
    if (!room) { this.receipts = []; this.roomID = ''; return; }
    const requestID = ++this.requestID;
    let receipts;
    try { receipts = await request(`/api/rooms/${room.id}/read-receipts`); } catch { return; }
    if (requestID !== this.requestID || this.chat.room?.id !== room.id) return;
    this.roomID = room.id;
    this.receipts = Array.isArray(receipts) ? receipts : [];
    this.render();
  }
  // One pass over the loaded messages finds every receipt's target (no sort, no per-receipt scan). A reply in a thread is loaded
  // but has no row in the list: a read mark that reaches it belongs on the last row it did read, not on a row that is not
  // there (the strip of the root vanished when somebody replied in its thread, their own mark then pointing at the reply).
  targets() {
    const targets = this.receipts.map(() => null);
    for (const message of this.chat.messages.values()) {
      if (message.thread_root && !this.chat.nodes.has(message.id)) continue;
      for (let i = 0; i < this.receipts.length; i++) {
        if (message.seq > this.receipts[i].seq) continue;
        if (!targets[i] || message.seq > targets[i].seq) targets[i] = message;
      }
    }
    return targets;
  }
  render() {
    if (this.chat.room?.id !== this.roomID) return;
    const targets = this.targets();
    const byMessage = new Map();
    this.receipts.forEach((receipt, i) => {
      const target = targets[i]; if (!target) return;
      if (!byMessage.has(target.id)) byMessage.set(target.id, []);
      byMessage.get(target.id).push(receipt);
    });
    // Only the rows whose strip changed are drawn again: the ones that had a strip last time and the ones that get one now. What was
    // drawn is the chat's own record (`receiptSigs`, which it clears when it opens or resets a room), so a room opened again, whose rows
    // are new, is drawn in full; only messages with a strip are kept, so the record does not grow with the room.
    const drawn = this.chat.receiptSigs || new Map();
    const next = new Map();
    let changed = false;
    for (const [id, seen] of byMessage) next.set(id, seen.map(receipt => `${receipt.member_kind}:${receipt.member_id}:${receipt.label}`).join('|'));
    for (const id of new Set([...drawn.keys(), ...next.keys()])) if (drawn.get(id) !== next.get(id)) changed = true;
    if (!changed) return;
    this.chat.receiptsChanged(byMessage, new Map(next));
  }
}

// The strip under a message: the avatars of the members whose read position it marks. The row renders it last, as the
// row's own child, so the stylesheet's order and alignment rules keep working unchanged.
export function Receipts({ receipts }) {
  if (!receipts?.length) return null;
  return html`<div class="message-receipts" role="group" aria-label=${`Seen by ${receipts.map(receipt => receipt.label).join(', ')}`}>${receipts.map(receipt => html`<span class="receipt-avatar" key=${receipt.member_id} data-member=${receipt.member_id} title=${`Seen by ${receipt.label}`}>${receipt.label.slice(0, 2).toUpperCase()}</span>`)}</div>`;
}
