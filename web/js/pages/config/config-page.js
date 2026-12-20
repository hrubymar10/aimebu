import { html, useState, useLayoutEffect } from '../../ui.js';
import { SettingsGroup, SettingsRow } from '../../components/settings-row.js';
import { useAlive } from '../../hooks/use-alive.js';
import { useDirty } from '../../hooks/use-dirty.js';
import { request, rights } from '../../api.js';

// Settings -> Config file. One group per TOML table of <config root>/config.toml; each row shows the setting's effective value and its source
// (env, file or default). A row the environment decides is read-only and says so; secrets are masked. Saving PUTs the changed rows: the server
// validates with the same resolver, regenerates the file in its commented format (hand-written comments are lost, the header says so too) and
// writes it atomically with mode 0600. The answer names the settings whose change needs a restart, and warns about losing access when bind,
// allow or a port changes. A security-sensitive key asks for the owner's password again; only the owner saves at all (an admin reads).
const TABLE_TITLES = {
  server: 'Server', tls: 'TLS', telemetry: 'Telemetry', update: 'Updates',
  supervisor: 'Supervisor', debug: 'Debug', tokens: 'Token refresh', client: 'Client',
};

// "true"/"1" and "false"/"0" are the two spellings of a boolean here.
const boolOf = value => value === '1' || value === 'true';
// A default-sourced checkbox starts from its default; a text field shows it as the placeholder.
const baseOf = setting => setting.value === '' && setting.kind === 'bool' ? setting.default || '' : setting.value;
const sentence = text => /[.!?]$/.test(text) ? text : `${text}.`;

export function ConfigPage({ onDirty = () => {} }) {
  const alive = useAlive();
  const [view, setView] = useState(null);
  const [edits, setEdits] = useState({});
  const [password, setPassword] = useState('');
  const [saving, setSaving] = useState(false);
  const [message, setMessage] = useState({ status: '', error: '' });
  const [restart, setRestart] = useState([]);
  const [filter, setFilter] = useState('');
  const report = (status = '', error = '') => setMessage({ status, error });
  const initialOf = next => Object.fromEntries(next.tables.flatMap(table => table.settings.map(setting => [setting.key, baseOf(setting)])));
  const applyView = next => { setView(next); setEdits(initialOf(next)); };
  // Read when Settings first opens, not when the page loads: this page is mounted before sign-in, and a signed-out request would be a 401.
  useLayoutEffect(() => {
    const dialog = document.querySelector('#settings-dialog');
    let started = false, observer = null;
    const load = () => {
      if (started || !alive()) return;
      started = true; observer?.disconnect();
      if (!rights.owner && !rights.admin) return;
      request('/api/settings/config').then(next => { if (alive()) applyView(next); })
        .catch(failure => { if (alive()) report('', failure.message || 'Could not load the config file'); });
    };
    if (dialog?.open) load();
    else if (dialog) { observer = new MutationObserver(() => { if (dialog.open) load(); }); observer.observe(dialog, { attributes: true, attributeFilter: ['open'] }); }
    return () => observer?.disconnect();
  }, []);
  const changedKeys = view ? view.tables.flatMap(table => table.settings.filter(setting => (edits[setting.key] ?? '') !== baseOf(setting)).map(setting => setting.key)) : [];
  const changedSensitive = view ? changedKeys.some(key => view.tables.some(table => table.settings.some(setting => setting.key === key && setting.sensitive))) : false;
  const dirty = changedKeys.length > 0;
  useDirty(onDirty, 'config', dirty);
  const editOf = (key, value) => setEdits({ ...edits, [key]: value });
  const discard = () => { setEdits(initialOf(view)); setPassword(''); report(); };
  const counts = { env: 0, file: 0, default: 0 };
  if (view) for (const table of view.tables) for (const setting of table.settings) counts[setting.source]++;
  const save = async () => {
    if (!changedKeys.length) return;
    if (changedSensitive && !password) { report('', 'Enter your password to save a security-sensitive setting.'); return; }
    report(); setSaving(true);
    const values = {};
    for (const key of changedKeys) values[key] = edits[key];
    try {
      const answer = await request('/api/settings/config', { method: 'PUT', body: { values, password } });
      if (!alive()) return;
      setPassword('');
      setRestart(answer.restart || []);
      const next = await request('/api/settings/config');
      if (!alive()) return;
      applyView(next);
      const names = (answer.restart || []).join(', ');
      report(`Saved ${(answer.saved || []).length} setting(s) to ${answer.file_path}.${names ? ` Restart the server to apply: ${names}.` : ''}${answer.access_warning ? ` ${answer.access_warning}.` : ''}`);
    } catch (failure) { if (alive()) report('', failure.message || 'Could not save'); } finally { if (alive()) setSaving(false); }
  };
  const canEdit = !!view && rights.owner && !saving;
  const drawRow = setting => {
    const edit = edits[setting.key] ?? '';
    const locked = setting.source === 'env';
    const readOnly = locked || !canEdit;
    const badge = html`<span class=${`config-badge config-badge-${setting.source}`}>${locked ? setting.env : setting.source}</span>`;
    const desc = html`${sentence(setting.doc)}${setting.restart ? ' A change needs a restart.' : ''}${locked ? ' The environment decides this value; a change here has no effect.' : ''}${setting.file_value != null && html`<span class="config-note">file value ${setting.file_value || '(empty)'} is ignored while the env override is set</span>`}`;
    const control = setting.kind === 'bool'
      ? html`<input type="checkbox" checked=${boolOf(edit)} disabled=${readOnly} class=${locked ? 'config-locked' : undefined} onChange=${event => editOf(setting.key, event.currentTarget.checked ? 'true' : 'false')} />`
      : html`<input class=${`settings-text-input${locked ? ' config-locked' : ''}`} type=${setting.secret ? 'password' : 'text'} autocomplete="off" spellcheck="false" value=${edit} placeholder=${setting.default || undefined} disabled=${readOnly} title=${locked ? setting.value : undefined}
          onInput=${event => editOf(setting.key, event.currentTarget.value)} onKeyDown=${event => { if (event.key === 'Enter') { event.preventDefault(); save(); } }} />`;
    return html`<${SettingsRow} key=${setting.key} id=${`config-${setting.key.replace('.', '-')}`} label=${html`${setting.key} ${badge}`} desc=${desc} className=${locked ? 'config-row-locked' : ''}>${control}<//>`;
  };
  const sources = [['env', `${counts.env} from env`], ['file', `${counts.file} from the file`], ['default', `${counts.default} ${counts.default === 1 ? 'default' : 'defaults'}`]];
  const barOn = dirty || !!(message.status || message.error) || restart.length > 0;
  return html`<${SettingsGroup} label="Config file">
    ${!view && html`<p class="settings-intro">Loading…</p>`}
    ${view && view.load_error && html`<p class="settings-intro error" id="config-load-error" role="alert">The config file does not parse: ${view.load_error}. The rows below show the last values the server could read from it; saving is refused until the file is fixed.</p>`}
    ${view && html`<p class="settings-intro" id="config-summary">Each value comes from the environment, then this file, then its default. ${sources.map(([source, text]) => html`<button type="button" key=${source} class=${`config-filter config-badge-${source}`} aria-pressed=${filter === source} onClick=${() => setFilter(filter === source ? '' : source)}>${text}</button>`)}</p>`}
    ${view && view.tables.flatMap(table => {
      // The rows sit directly in the group (each row's parent is the .settings-group element, what the ui audit and the h3 style both
      // expect), so a table contributes its heading and its rows as siblings instead of a wrapper around them.
      const rows = table.settings.filter(setting => !filter || setting.source === filter);
      return rows.length === 0 ? [] : [html`<h3 key=${table.table}>${TABLE_TITLES[table.table] || table.table}</h3>`, ...rows.map(drawRow)];
    })}
    ${view && !rights.owner && html`<p class="settings-intro" id="config-readonly-note">Only the owner saves this file; you are looking at it.</p>`}
  <//>
  <div class="config-savebar" id="config-savebar" hidden=${!barOn}>
    <p class="settings-intro" id="config-status" role="status">${message.status}</p>
    <p id="config-error" class="error" role="alert">${message.error}</p>
    ${restart.length > 0 && html`<p class="settings-intro" id="config-restart">A restart applies: ${restart.join(', ')}</p>`}
    ${dirty && rights.owner && html`
      <div class="config-savebar-row">
        <strong id="config-changed">${changedKeys.length} ${changedKeys.length === 1 ? 'setting' : 'settings'} changed</strong>
        ${changedSensitive && html`<label id="config-save-password" class="config-password">Password <input class="settings-text-input" type="password" autocomplete="off" value=${password} disabled=${saving} onInput=${event => setPassword(event.currentTarget.value)} /></label>`}
        <button type="button" id="config-discard" class="btn" disabled=${saving} onClick=${discard}>Discard</button>
        <button type="button" id="config-save" class="btn btn-primary" disabled=${saving || (changedSensitive && !password)} onClick=${save}>Save</button>
      </div>
      ${changedSensitive && html`<p class="config-small">A security-sensitive setting changed (bind, allow, the hosts and proxies, TLS, the runtime switches): enter your password to save.</p>`}
      <p class="config-small" id="config-file-note">Saving regenerates ${view.file_path} in aimebu's commented format — hand-written comments are lost. The file is written with mode 0600.</p>
    `}
  </div>`;
}
