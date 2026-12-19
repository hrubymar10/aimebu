// The one parser for in-app links the server writes into message bodies
// (`aimebu:memory:<scope>:<scope_id>:<knw_id>[:<rev>]` and
// `aimebu:inbox:<inb_id>`). Only the forms here become links; anything else
// stays plain text, and old memory links without a revision stay valid.
const MEMORY_SCOPES = ['project', 'task', 'user_profile', 'agent_shared_notes'];
const SAFE_ID = /^[A-Za-z0-9_]+$/;
const REV = /^[1-9]\d*$/;

export function parseAppRef(value) {
  const address = String(value ?? '').replace(/^#/, '');
  if (!address.startsWith('aimebu:')) return null;
  const parts = address.split(':');
  if (parts[1] === 'inbox' && parts.length === 3 && /^inb_[A-Za-z0-9]+$/.test(parts[2])) {
    return { kind: 'inbox', id: parts[2], address };
  }
  if (parts[1] === 'memory' && (parts.length === 5 || parts.length === 6) && MEMORY_SCOPES.includes(parts[2])
    && SAFE_ID.test(parts[3]) && /^knw_[A-Za-z0-9]+$/.test(parts[4])
    && (parts.length === 5 || REV.test(parts[5]))) {
    const rev = parts.length === 6 ? Number(parts[5]) : null;
    return { kind: 'memory', scope: parts[2], scopeId: parts[3], id: parts[4], rev, address };
  }
  return null;
}

export function isAppRef(value) { return parseAppRef(value) !== null; }
