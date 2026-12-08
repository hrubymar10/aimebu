import { html, useState, useEffect, useRef } from '../../ui.js';
import { SettingsGroup, SettingsRow } from '../../components/settings-row.js';
import { useAlive } from '../../hooks/use-alive.js';
import { request } from '../../api.js';
import { formatSize } from '../../claude-sessions.js';
import { absoluteTime } from '../../time.js';

const DOCS = 'https://github.com/hrubymar10/aimebu/blob/master/docs/backup.md';
const POLL_MS = 1500;
const STOP = 'aimebu server stop --with-supervisor';

// A full backup is what `aimebu backup` writes, made by the server into <data root>/backups/: it holds the server keys and the provider logins,
// so it is the owner's alone, never offered for download, and restoring one stays a command on the host (the server must be stopped).
function Controls() {
  const alive = useAlive();
  const [state, setState] = useState(null);
  const [error, setError] = useState('');
  const [copied, setCopied] = useState('');
  const starting = useRef(false);
  const load = async () => {
    try {
      const body = await request('/api/backups');
      if (alive()) setState(body);
    } catch (failure) { if (alive()) setError(failure.message); }
  };
  useEffect(() => { void load(); }, []);
  const running = !!state?.running;
  useEffect(() => {
    if (!running) return undefined;
    const timer = setInterval(() => { void load(); }, POLL_MS);
    return () => clearInterval(timer);
  }, [running]);
  const start = async () => {
    if (starting.current) return;
    starting.current = true; setError('');
    try { await request('/api/backups', { method: 'POST' }); } catch (failure) { if (failure.code !== 'backup_running' && alive()) setError(failure.message); }
    starting.current = false;
    await load();
  };
  const copy = async (command) => {
    try { await navigator.clipboard.writeText(command); if (alive()) setCopied(command); } catch { if (alive()) setError('Could not copy; select the command and copy it by hand.'); }
  };
  const last = state?.last;
  const archives = state?.archives || [];
  return html`
    <${SettingsGroup} label="Full backup">
      <${SettingsRow} label="Create full backup now" desc="Writes the same archive as aimebu backup into the backups folder of the data root, with the server keys and provider logins in it. One at a time; older archives are never deleted." id="full-backup-create">
        <button type="button" class="btn" disabled=${running} onClick=${start}>${running ? 'Backing up…' : 'Create backup'}</button>
      <//>
    <//>
    <p class="settings-intro" id="full-backup-progress" role="status" hidden=${!running}>${running ? `A full backup is running (started ${absoluteTime(state.started_at)}). This page checks every few seconds.` : ''}</p>
    ${last && !running && html`<div id="full-backup-result" role="status">
      ${last.ok
        ? html`<p class="settings-intro">${`Saved ${last.path} (${formatSize(last.size || 0)}).`}</p>`
        : html`<p class="error" role="alert">${`The backup failed: ${last.error}`}</p>`}
      ${(last.warnings || []).map((line, index) => html`<p class="backup-issue" key=${index}>${line}</p>`)}
    </div>`}
    <h4>Archives</h4>
    <ul class="backup-archives" id="full-backup-archives">
      ${archives.length === 0 && html`<li class="settings-intro">No full backups yet in ${state?.dir || 'the backups folder'}.</li>`}
      ${archives.map(archive => html`<li class="backup-archive" key=${archive.name}>
        <span class="backup-archive-name">${archive.name}</span>
        <span class="settings-desc">${[absoluteTime(archive.created_at), formatSize(archive.size), archive.version].filter(Boolean).join(' · ')}</span>
      </li>`)}
    </ul>
    <h4>Restore</h4>
    <p class="settings-intro" id="full-backup-restore-intro">Restore is done on the host, never here. Stop the server first (<code>${STOP}</code>), then run one of these. <a href=${DOCS} target="_blank" rel="noopener noreferrer">docs/backup.md</a> explains what it replaces and keeps.</p>
    <ul class="backup-archives" id="full-backup-restore">
      ${archives.map(archive => html`<li class="backup-archive" key=${archive.name}>
        <code class="backup-command">${archive.restore_command}</code>
        <button type="button" class="btn" onClick=${() => copy(archive.restore_command)}>${copied === archive.restore_command ? 'Copied' : 'Copy'}</button>
      </li>`)}
    </ul>
    <p class="error" id="full-backup-error" role="alert">${error}</p>
  `;
}

// The owner sees the three parts; an admin sees one line and no controls.
export function FullBackups({ store }) {
  const { owner, admin } = store.rights.value;
  return html`<div class="settings-subsection" id="full-backups" hidden=${!admin}>
    <h3>Full backups</h3>
    ${owner ? html`<${Controls} />` : html`<p class="settings-intro" id="full-backup-owner-note">Full backups are the owner's.</p>`}
  </div>`;
}
