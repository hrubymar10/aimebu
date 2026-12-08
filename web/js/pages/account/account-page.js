import { html, useState, useRef, useLayoutEffect } from '../../ui.js';
import { useAlive } from '../../hooks/use-alive.js';
import { request } from '../../api.js';
import { passwordProblem, changedText, orderedSessions, othersCount, revokedText } from './model.js';

const when = stamp => { const date = new Date(stamp); return Number.isNaN(date.getTime()) ? '' : date.toLocaleString(); };

// Settings -> Personal -> Account: the signed-in person changes their password (the others sessions are signed out, this one stays) and sees
// where they are signed in, with a way to end one session or all the others.
export function AccountPage({ openToken }) {
  const alive = useAlive();
  const generation = useRef(0);
  const [current, setCurrent] = useState('');
  const [next, setNext] = useState('');
  const [confirm, setConfirm] = useState('');
  const [password, setPassword] = useState({ status: '', error: '', busy: false });
  const [sessions, setSessions] = useState(null);
  const [list, setList] = useState({ status: '', error: '', busy: false });
  useLayoutEffect(() => () => { generation.current++; }, []);

  const load = async () => {
    const ticket = ++generation.current;
    try {
      const answer = await request('/api/me/sessions');
      if (alive() && ticket === generation.current) setSessions(answer.sessions);
    } catch (failure) { if (alive() && ticket === generation.current) setList(state => ({ ...state, error: failure.message || 'Could not load your sessions' })); }
  };
  useLayoutEffect(() => {
    if (!openToken) return;
    setPassword({ status: '', error: '', busy: false }); setList({ status: '', error: '', busy: false });
    setCurrent(''); setNext(''); setConfirm('');
    load();
  }, [openToken]);

  const change = async event => {
    event.preventDefault();
    const problem = passwordProblem({ current, next, confirm });
    if (problem) { setPassword({ status: '', error: problem, busy: false }); return; }
    setPassword({ status: '', error: '', busy: true });
    try {
      const answer = await request('/api/me/password', { method: 'POST', body: { current_password: current, new_password: next } });
      if (!alive()) return;
      setCurrent(''); setNext(''); setConfirm('');
      setPassword({ status: changedText(answer.revoked_sessions), error: '', busy: false });
      load();
    } catch (failure) {
      if (alive()) setPassword({ status: '', error: failure.status === 409 && failure.code === 'stale_credential' ? 'Your password was changed elsewhere; sign in again.' : failure.status === 429 ? 'Too many attempts; wait a moment and try again.' : failure.message || 'Could not change the password', busy: false });
    }
  };
  const act = async (run, done) => {
    setList({ status: '', error: '', busy: true });
    try { const text = await run(); if (alive()) { setList({ status: text || done, error: '', busy: false }); load(); } }
    catch (failure) { if (alive()) setList({ status: '', error: failure.message || 'Could not sign out', busy: false }); }
  };
  const revoke = session => act(async () => { await request(`/api/me/sessions/${encodeURIComponent(session.id)}`, { method: 'DELETE' }); return 'Signed out that session.'; });
  const revokeOthers = () => act(async () => revokedText((await request('/api/me/sessions/revoke-others', { method: 'POST' })).revoked));

  const rows = sessions ? orderedSessions(sessions) : [];
  return html`
    <p class="settings-intro" data-group="password">Change your password and see where you are signed in</p>
    <form id="account-password-form" class="settings-group" role="group" aria-label="Password" data-group="password" onSubmit=${change}>
        <div class="settings-row">
          <div class="settings-row-info"><label class="settings-label" for="account-current-password">Current password</label><span class="settings-desc" id="account-current-password-desc">Needed to change it.</span></div>
          <div class="settings-control"><input class="settings-text-input" id="account-current-password" aria-describedby="account-current-password-desc" type="password" autocomplete="current-password" value=${current} disabled=${password.busy} onInput=${event => setCurrent(event.currentTarget.value)} /></div>
        </div>
        <div class="settings-row">
          <div class="settings-row-info"><label class="settings-label" for="account-new-password">New password</label><span class="settings-desc" id="account-new-password-desc">At least 12 characters. Changing it signs out every other session of yours.</span></div>
          <div class="settings-control"><input class="settings-text-input" id="account-new-password" aria-describedby="account-new-password-desc" type="password" autocomplete="new-password" value=${next} disabled=${password.busy} onInput=${event => setNext(event.currentTarget.value)} /></div>
        </div>
        <div class="settings-row">
          <div class="settings-row-info"><label class="settings-label" for="account-confirm-password">Confirm new password</label><span class="settings-desc" id="account-confirm-password-desc">The same again.</span></div>
          <div class="settings-control"><input class="settings-text-input" id="account-confirm-password" aria-describedby="account-confirm-password-desc" type="password" autocomplete="new-password" value=${confirm} disabled=${password.busy} onInput=${event => setConfirm(event.currentTarget.value)} /></div>
        </div>
        <div class="settings-row">
          <div class="settings-row-info"><span class="settings-desc">Your other sessions are signed out when it changes.</span></div>
          <div class="settings-control"><button type="submit" id="account-password-save" class="btn btn-primary" disabled=${password.busy}>Change password</button></div>
        </div>
    </form>
    <p class="settings-intro" data-group="password" id="account-password-status" role="status">${password.status}</p>
    <p id="account-password-error" class="error" role="alert" data-group="password">${password.error}</p>
    <div class="settings-group" data-group="sessions" role="group" aria-label="Sessions">
      <div class="settings-row" id="account-sessions">
        <div class="settings-row-info"><label class="settings-label" id="account-sessions-label" for="account-revoke-others">Where you are signed in</label><span class="settings-desc" id="account-sessions-desc">A session that is signed out stops working at its next request, and a page it has open disconnects within half a minute.</span></div>
        <div class="settings-control"><button type="button" id="account-revoke-others" class="btn" aria-describedby="account-sessions-desc" disabled=${list.busy || !sessions || othersCount(sessions) === 0} onClick=${revokeOthers}>Sign out everywhere else</button></div>
      </div>
      <ul class="account-session-list" id="account-session-list" aria-labelledby="account-sessions-label">
        ${rows.map(session => html`<li class="account-session" data-session-id=${session.id} key=${session.id}>
          <span class="account-session-device">${session.device}${session.current ? html` <strong class="account-session-current">This device</strong>` : ''}</span>
          <span class="settings-desc">${session.ip || 'unknown address'} · signed in ${when(session.created_at)} · last seen ${when(session.last_seen_at)}</span>
          ${!session.current && html`<button type="button" class="btn btn-danger" aria-label=${`Sign out ${session.device} from ${session.ip || 'an unknown address'}`} disabled=${list.busy} onClick=${() => revoke(session)}>Sign out</button>`}
        </li>`)}
      </ul>
    </div>
    <p class="settings-intro" data-group="sessions" id="account-sessions-status" role="status">${list.status}</p>
    <p id="account-sessions-error" class="error" role="alert" data-group="sessions">${list.error}</p>
  `;
}
