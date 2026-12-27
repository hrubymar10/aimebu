const TEXT_INPUT_TYPES = new Set(['text', 'search', 'url', 'tel', 'email', 'password', 'number', 'date', 'datetime-local', 'month', 'time', 'week']);

export function isEditableTarget(target) {
  if (!target) return false;
  if (target.isContentEditable) return true;
  if (target.tagName === 'TEXTAREA') return !target.readOnly && !target.disabled;
  if (target.tagName === 'INPUT') return !target.readOnly && !target.disabled && TEXT_INPUT_TYPES.has(target.type);
  return false;
}

export function shouldPreventKey(event) {
  if (!event || event.defaultPrevented || event.isComposing || event.metaKey || event.ctrlKey || event.altKey) return false;
  if (event.key !== 'Backspace' && event.key !== 'Delete') return false;
  return !isEditableTarget(event.target);
}

document.addEventListener('keydown', event => {
  if (shouldPreventKey(event)) event.preventDefault();
}, { capture: true });
