// The room-ref highlighter wrapper over the one entity-reference registry: kept for the existing imports and tests.
// It stays raw DOM through entity-refs.js (the allowlist names that module); this file holds no pattern of its own.
import { renderEntityRefs } from './entity-refs.js';

export function renderRoomRefs(root, entities, ordinals, extra) {
  renderEntityRefs(root, { ...(extra && typeof extra === 'object' ? extra : {}), entities: Array.isArray(entities) ? entities : [], ordinals });
}
