// The API leaves recovery_state empty for a block held only by a pending or running turn, an unresolved lost turn or a provider-limit hold:
// there is no Inbox item to point at yet. Every card surface reads that case here instead of falling back to a people-owned item.
export function recoveryKind(agent) {
  if (!agent?.recovery_block && !agent?.recovery_state) return '';
  if (agent.recovery_block && !agent.recovery_state) return 'hold';
  return agent.recovery_state || '';
}
