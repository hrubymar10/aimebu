// One menu or popover owns the page at a time. A handle is made by its owner:
// { anchor, contains(node), close(restoreFocus) }. A new claim closes the old
// owner without restoring focus, and a close or release only affects the handle
// that still owns the page, so a stale listener or unmount cannot close a newer
// overlay.
let owner = null;

export function claimPopover(handle) {
  if (!handle || typeof handle.close !== 'function') throw new TypeError('claimPopover needs a handle with close(restoreFocus)');
  if (owner === handle) return handle;
  const previous = owner;
  owner = handle;
  if (previous) previous.close(false);
  return handle;
}

export function releasePopover(handle) {
  if (owner === handle) owner = null;
}

export function closePopover(handle, restoreFocus = false) {
  if (!handle || owner !== handle) return false;
  owner = null;
  handle.close(!!restoreFocus);
  return true;
}

export function currentPopover() { return owner; }
