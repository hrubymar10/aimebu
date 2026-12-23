// Import-free: scripts/test-usages-model.cjs runs this module in a vm.

export const toolOf = key => (key === 'claude-code' ? 'claude' : key);
export const isSwitchable = tool => tool === 'claude' || tool === 'codex';
export const sortProviders = list => [...(list || [])].sort((a, b) => (a.order_number || 0) - (b.order_number || 0));
export const providerStatus = provider => (!provider.available ? 'Unavailable' : provider.enabled ? 'Enabled' : 'Not configured');
export const profileKey = (provider, profile) => `${provider}/${profile.profile_name || 'local'}`;

// The affected-agents card. Collapsed, one sentence with the counts (the agents of the projects the viewer may not see are counted there
// too, through the server's hidden tally); expanded, the agents one per line as `slug@project`, grouped by project, the current project first.
export const countWord = (count, word) => `${count} ${word}${count === 1 ? '' : 's'}`;
export function affectedTotals(affected, hidden = {}) {
  const projects = new Set();
  for (const agent of affected) projects.add(agent.project?.id || '');
  return { agents: affected.length + (hidden.agents || 0), projects: projects.size + (hidden.projects || 0) };
}
export const affectedText = (affected, hidden = {}) => {
  if (!affected.length && !(hidden.agents > 0)) return 'No agents use this tool';
  const { agents, projects } = affectedTotals(affected, hidden);
  return `Switch affects ${countWord(agents, 'agent')} in ${countWord(projects, 'project')}`;
};
export const affectedAgentLabel = agent => `${agent.slug || agent.name}@${agent.project?.name?.trim() || 'Unnamed project'}${agent.running ? ' (running)' : ''}`;
export function affectedGroups(affected, currentProjectID = '') {
  const groups = new Map();
  for (const agent of affected) {
    const id = agent.project?.id || '';
    const name = agent.project?.name?.trim() || 'Unnamed project';
    if (!groups.has(id)) groups.set(id, { id, name, agents: [] });
    groups.get(id).agents.push(agent);
  }
  const rank = group => (group.id && group.id === currentProjectID ? 0 : 1);
  return [...groups.values()].sort((a, b) => rank(a) - rank(b) || a.name.localeCompare(b.name));
}
export function impactGroups(affected) {
  if (!affected.length) return [];
  const groups = new Map();
  for (const agent of affected) {
    const room = agent.room || { id: '', name: 'Agents without a room' };
    const key = room.id || 'unassigned';
    const name = room.name?.trim() && !/^(room_|agt_)/.test(room.name) ? room.name.trim() : room.id ? 'Unnamed room' : 'Agents without a room';
    if (!groups.has(key)) groups.set(key, { name, roles: new Map() });
    const roles = groups.get(key).roles;
    const role = agent.role === 'lead' ? 'leader' : (agent.role || 'agent').replaceAll('_', ' ').toLowerCase();
    roles.set(role, (roles.get(role) || 0) + 1);
  }
  const rank = role => role === 'leader' ? 0 : role === 'dispatcher' ? 1 : 2;
  return [...groups.values()].sort((a, b) => a.name.localeCompare(b.name)).map(({ name, roles }) => {
    const counts = [...roles].sort(([a], [b]) => rank(a) - rank(b) || a.localeCompare(b)).map(([role, count]) => {
      if (role === 'leader' && count === 1) return 'leader';
      return `${count} ${role}${count === 1 ? '' : 's'}`;
    });
    return `${name}: ${counts.join(', ')}`;
  });
}
// The hidden projects' share of a confirm dialog: one tally line without names or ids, the same numbers the collapsed card counts.
export const hiddenImpact = (hidden = {}) => (!(hidden.agents > 0) ? '' : `${countWord(hidden.agents, 'agent')} in ${countWord(hidden.projects || 0, 'project')} not visible to you`);
export const impactText = (affected, hidden = {}) => {
  const behind = hiddenImpact(hidden);
  if (!affected.length) return behind ? `Switching will affect ${behind}.` : 'No affected agents.';
  return `Switching will affect ${impactGroups(affected).join('; ')}${behind ? `, and ${behind}` : ''}.`;
};

// A provider can be switched on once it has credentials, or if it is one of the two the server can read itself.
export const canEnable = (provider, configured) => provider.enabled || configured || ['codex', 'claude-code'].includes(provider.provider_name);
export const providerConfigured = provider => !!(provider.token_configured || provider.cookie_configured || provider.api_key_configured);

// Moves a provider one place in the order: the whole new order, or null when it cannot move.
export function movedOrder(providers, index, delta) {
  if (index + delta < 0 || index + delta >= providers.length) return null;
  const keys = providers.map(item => item.provider_name);
  [keys[index], keys[index + delta]] = [keys[index + delta], keys[index]];
  return keys;
}

export const usageSettingsBody = form => ({ refresh_interval_sec: Number(form.interval), percent_display: form.display, alert_warning_remaining: Number(form.warning), alert_critical_remaining: Number(form.critical) });
export const refreshMessage = error => (error.status === 429 && error.retryAfter ? `Refreshed moments ago; try again in ${error.retryAfter}s` : error.message);

export const WARMUP_MODES = [['off', 'Off'], ['force', 'Warm every idle account'], ['scheduled', 'Scheduled'], ['smart', 'Spread across five hours']];
export const warmupBody = (mode, settings) => ({ warmup_mode: mode, warmup_schedule: mode === 'scheduled' ? (settings?.warmup_schedule || '0 9 * * *') : (settings?.warmup_schedule || '') });
export const warmupDisabled = settings => !settings?.warmup_available && (settings?.warmup_mode || 'off') === 'off';

export const tokenAutoRefreshOn = settings => !!settings?.token_auto_refresh;
export const tokenAutoRefreshAvailable = settings => !!settings?.token_auto_refresh_available;
export const tokenStatesPending = usage => Object.values(usage?.settings?.token_auto_refresh_state || {}).some(item => item?.status === 'pending');
export function tokenStateLine(tool, state) {
  const status = ['migrated', 'waiting', 'pending', 'n/a'].includes(state?.status) ? state.status : 'off';
  return `${tool[0].toUpperCase()}${tool.slice(1)}: ${status}${status === 'waiting' && state?.reason ? `: ${state.reason}` : ''}`;
}

export const alertKind = kind => String(kind || '').replace(/[^a-z_]/g, '');

export const ollamaBody = (mode, cookie, apiKey) => {
  const body = { auth_mode: mode };
  if (cookie.trim()) body.cookie = cookie;
  if (apiKey.trim()) body.api_key = apiKey;
  return body;
};

export const flowText = flow => `Code: ${flow.user_code} · ${flow.status || 'Waiting for GitHub'}`;
// Seconds to wait before asking GitHub again.
export const pollDelay = (result, flow) => Math.max(1, result.retry_after || result.interval || flow.interval || 5);
export const flowExpired = (flow, now = Date.now()) => now >= new Date(flow.expires_at).getTime();

// Why a profile is not refreshing, and when it tries again when that is known, from the server's error_kind and retry_at (an admin's response has no error text).
export function staleReason(profile, time) {
  const kind = profile.error_kind || (profile.status === 'token_expired' ? 'token_expired' : '');
  if (kind !== 'rate_limited' && kind !== 'fetch_failed') return '';
  const at = profile.retry_at ? new Date(profile.retry_at) : null;
  const retry = at && !Number.isNaN(at.getTime()) ? `, retrying at ${time(at)}` : '';
  const status = httpStatus(profile);
  const why = kind === 'rate_limited' ? `Rate limited by the provider${status ? ` (HTTP ${status})` : ''}` : `Last fetch failed${status ? ` (HTTP ${status})` : ''}`;
  return `${why}${retry}`;
}

// The HTTP status a failed fetch reported, from the server's error_detail
// ("<provider>.http_status": "http_429"); 0 when it named none.
export function httpStatus(profile) {
  const fields = profile.error_detail?.fields || {};
  const entry = Object.entries(fields).find(([key, value]) => key.endsWith('.http_status') && /^http_\d+$/.test(value));
  return entry ? Number(entry[1].slice(5)) : 0;
}

export function profileStatusLine(profile, time) {
  const refreshed = profile.last_refresh_at ? `Updated ${time(new Date(profile.last_refresh_at))}` : '';
  // A refused Keychain read is its own state, not a bare "auth missing": the row says so in the server's own first phrase.
  const keychain = typeof profile.error === 'string' && profile.error.startsWith('keychain:') ? profile.error.split('. ')[0] : '';
  // A backing-off row names its cause and its next try right in the label: the stale line that also carries them is hidden while the last
  // snapshot is young enough to pass as fresh.
  const backing = profile.status === 'backing_off' ? ['backing off', staleReason(profile, time)].filter(Boolean).join(': ') : '';
  const detail = profile.status === 'token_expired' ? 'Stale – token expired' : backing ? backing : profile.stale ? 'Stale snapshot' : profile.status === 'ok' ? '' : (keychain || (profile.status || 'No snapshot').replaceAll('_', ' '));
  return detail && refreshed ? `${detail} · ${refreshed}` : detail + refreshed;
}

// How a profile's Switch button looks and whether it can be pressed.
export function switchView({ switchable, enabled, owner, configured, profile, hasActive, eligible }) {
  const hidden = !switchable || !enabled || !owner || !configured || !!profile.active;
  const disabled = !hasActive || (!eligible?.eligible && !eligible?.absent);
  return { hidden, disabled, title: !hasActive ? 'Import the current login first' : disabled ? (eligible?.reason || 'Tool is not eligible') : '' };
}
