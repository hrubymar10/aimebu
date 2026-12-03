import { request } from '../../api.js';

// Keep the request and its response handling in the chat's lazy page chunk.
export async function changeApproval(chat, message, revoke) {
  const generation = chat.store.openGeneration;
  try {
    const changed = await request(`/api/messages/${encodeURIComponent(message.id)}/${revoke ? 'revoke-approval' : 'standing-approval'}`, { method: 'POST' });
    if (generation !== chat.store.openGeneration || chat.room?.id !== message.room_id) return;
    const current = chat.store.messages.get(message.id);
    if (current) chat.store.add({ ...current, ...changed });
  } catch (error) {
    if (generation === chat.store.openGeneration && chat.room?.id === message.room_id) chat.say(error.message);
  }
}
