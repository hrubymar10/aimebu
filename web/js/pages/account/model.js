// Import-free: scripts/test-account-model.cjs runs this module in a vm.

export const MIN_PASSWORD = 12;

// What is wrong with the form before it is sent, or '' when it can be.
export function passwordProblem({ current, next, confirm }) {
  if (!current) return 'Enter your current password.';
  if (next.length < MIN_PASSWORD) return `The new password must have at least ${MIN_PASSWORD} characters.`;
  if (next !== confirm) return 'The new password and its confirmation differ.';
  return '';
}

// The status line after a successful change.
export function changedText(revoked) {
  return revoked === 0 ? 'Password changed.' : `Password changed. ${revoked === 1 ? '1 other session was' : `${revoked} other sessions were`} signed out.`;
}

// "this device" first, then newest first (the server already sorts; this keeps the marker on top).
export const orderedSessions = sessions => sessions.slice().sort((a, b) => (b.current ? 1 : 0) - (a.current ? 1 : 0));

export const othersCount = sessions => sessions.filter(session => !session.current).length;

export const revokedText = count => (count === 0 ? 'No other sessions were signed in.' : `Signed out ${count === 1 ? '1 other session' : `${count} other sessions`}.`);
