// Import-free: scripts/test-settings-registry.cjs runs this module in a vm.
//
// The one list Settings is built from: the navigation (sections -> categories -> subcategories), the URLs, and search all read it. A setting is added here
// once and shows up in all three. scripts/test-settings-registry.cjs fails when a row a page draws has no entry (or an entry points at nothing).

// Where a person's settings live: what is theirs, what is the server's, what is about agents. A section is shown while one of its categories is.
export const SECTIONS = [
  { id: 'personal', title: 'Personal', description: 'How this browser looks and behaves for you' },
  { id: 'server', title: 'Server', description: 'People, accounts, limits and storage for the whole server' },
  { id: 'agents', title: 'Agents', description: 'The roles, prompts, harnesses and machines agents run on' },
];

// page: the section element the category's content is drawn in (one of today's ten pages; see model.js TABS), rights: the TABS key whose tabHidden
// says who sees the category (page by default), blocks: for a page shared by several categories (General), the ids of the blocks this category shows,
// subs: groups inside the category. A category with subs does not draw them on its own page: it shows the rows that belong to no group, then one
// navigation row per group, and each group becomes its own page (`group`: the group caption the page draws, `lead`: an intro line above its rows).
export const CATEGORIES = [
  { id: 'appearance', section: 'personal', title: 'Appearance', icon: 'palette', page: 'general', blocks: ['settings-appearance'], description: 'Theme, Winter mode and the room list preview' },
  { id: 'chat', section: 'personal', title: 'Chat', icon: 'message', page: 'general', blocks: ['chat-preferences'], description: 'System events, the debug inspector and quick reactions' },
  { id: 'notifications', section: 'personal', title: 'Notifications', icon: 'bell', page: 'notifications', description: 'Sound and browser notifications for the inbox and chat' },
  { id: 'account', section: 'personal', title: 'Account', icon: 'shield', page: 'account', description: 'Your password, where you are signed in, and how dates and times show',
    subs: [{ id: 'password', title: 'Password', group: 'Password', anchor: 'account-current-password' }, { id: 'sessions', title: 'Sessions', group: 'Sessions', anchor: 'account-sessions' }, { id: 'time', title: 'Date and time', group: 'Date and time', anchor: 'account-time-zone' }] },
  { id: 'users', section: 'server', title: 'Users & invites', icon: 'users', page: 'users', description: 'Who has access to a project and the invitations' },
  { id: 'network', section: 'server', title: 'Network & HTTPS', icon: 'globe-lock', page: 'general', rights: 'owner', blocks: ['tls-settings'], description: 'HTTPS certificate and network redirects' },
  { id: 'usages', section: 'server', title: 'Accounts', icon: 'chart', page: 'usages', description: 'Tool accounts, usage limits and automatic switching',
    subs: [{ id: 'refresh', title: 'Refresh and alerts', group: 'Refresh and alerts', anchor: 'usage-refresh-interval' }, { id: 'daily-limits', title: 'Daily limits per project', group: 'Daily limits per project', anchor: 'default-cost-cap' }] },
  { id: 'usage', section: 'server', title: 'Usage', icon: 'coins', page: 'usage', description: 'What every project\u2019s turns spent on the whole instance, with the Insights charts' },
  { id: 'telemetry', section: 'server', title: 'Telemetry', icon: 'activity', page: 'telemetry', description: 'What error and performance data is sent, and where' },
  { id: 'config', section: 'server', title: 'Config file', icon: 'scroll-text', page: 'config', rights: 'config', description: 'The settings file at ~/.aimebu/config.toml: every value, where it came from, and saving' },
  { id: 'storage', section: 'server', title: 'Storage & performance', icon: 'database', page: 'general', rights: 'general', blocks: ['message-retention', 'prompt-cache'],
    description: 'How long messages reach agents, and keeping the prompt cache warm',
    subs: [{ id: 'message-retention', title: 'Message expiry', group: 'Messages', anchor: 'message-expiry-amount' }, { id: 'prompt-cache', title: 'Prompt cache', group: 'Prompt cache', anchor: 'agent-keepalive-enabled' }] },
  { id: 'backup', section: 'server', title: 'Backup & restore', icon: 'archive', page: 'general', rights: 'backup', blocks: ['settings-backup', 'full-backups'], description: 'Export the instance settings and import them again, and the owner\'s full backups' },
  { id: 'roles', section: 'agents', title: 'Roles', icon: 'badge', page: 'roles', description: 'The roles an agent can hold and their instructions' },
  { id: 'prompts', section: 'agents', title: 'Prompts', icon: 'text', page: 'prompts', description: 'The wording agents get around their role instructions' },
  { id: 'macros', section: 'agents', title: 'Macros', icon: 'zap', page: 'macros', description: 'Short keys that expand into longer messages' },
  { id: 'harnesses', section: 'agents', title: 'Harnesses & models', icon: 'terminal', page: 'harnesses', description: 'The tools each machine runs, their providers and models' },
  { id: 'machines', section: 'agents', title: 'Machines', icon: 'server', page: 'machines', description: 'The computers agents run on, and pairing a new one' },
  { id: 'isolation', section: 'agents', title: 'Agent runtime', icon: 'shield', page: 'general', rights: 'general', blocks: ['agent-isolation'], description: 'Reviewer agents, compaction, and agent processes' },
];

// anchor: the id of the row (or control) in the page, template: the same id as the page's source writes it when it is built from a variable (a quota row is
// one per tool); group/description are what search and the category show. keywords are words a person may type that the name does not hold.
// hidden: a rights key (a TABS key) when a setting is shown to fewer people than its category.
export const SETTINGS = [
  { anchor: 'theme-select', category: 'appearance', group: 'Appearance', name: 'Theme', description: 'Colour scheme for the web UI, saved to your account.', keywords: ['dark', 'light', 'colour', 'color', 'high contrast', 'mode'] },
  { anchor: 'long-code-lines', category: 'appearance', group: 'Appearance', name: 'Long code lines', description: 'Scroll sideways or wrap long lines in code blocks.', keywords: ['code', 'wrap', 'scroll', 'markdown'] },
  { anchor: 'sidebar-preview', category: 'appearance', group: 'Appearance', name: 'Show the last message under every room', description: 'A one-line preview of the newest message under each room.', keywords: ['preview', 'room list', 'sidebar'] },
  { anchor: 'winter-mode', category: 'appearance', group: 'Appearance', name: 'Winter mode', description: 'Show falling snowflakes unless the system requests reduced motion.', keywords: ['snow', 'flakes', 'animation', 'motion'] },
  { anchor: 'pref-system-events', category: 'chat', group: 'Messages', name: 'Show system events', description: 'A bell in the top bar with a feed of joins, spawns, recoveries and quota limits.', keywords: ['bell', 'events', 'feed', 'joins'] },
  { anchor: 'pref-debug-inspector', category: 'chat', group: 'Messages', name: 'Message debug inspector', description: 'A debug button on each message with its raw record.', keywords: ['debug', 'raw', 'inspect', 'developer'] },
  { anchor: 'pref-join-agent-chats', category: 'chat', group: 'Messages', name: 'Join agent chats automatically', description: 'Join every chat between agents you may join, now and as new ones start.', keywords: ['agent chats', 'join', 'automatic', 'direct messages'] },
  { anchor: 'pref-quick-reaction-1', category: 'chat', group: 'Messages', name: 'Quick reactions', description: 'The three emoji in the message toolbar, one click to react.', keywords: ['emoji', 'react', 'reaction', 'quick', 'toolbar', 'favourite'] },
  { anchor: 'notification-muted', category: 'notifications', group: 'Sound and alerts', name: 'Mute inbox sound', description: 'A chime for new inbox items and messages that address you.', keywords: ['sound', 'chime', 'audio', 'mute', 'silent'] },
  { anchor: 'notification-permission', category: 'notifications', group: 'Sound and alerts', name: 'Browser notifications', description: 'Operating-system notifications for new inbox items while the tab is in the background.', keywords: ['desktop', 'push', 'permission', 'os'] },
  { anchor: 'notification-text', category: 'notifications', group: 'Sound and alerts', name: 'Show message text in notifications', description: 'Put the start of a chat message in the notification.', keywords: ['privacy', 'lock screen', 'preview'] },
  { anchor: 'account-current-password', category: 'account', group: 'Password', name: 'Change password', description: 'Give your current password and a new one; your other sessions are signed out.', keywords: ['password', 'credentials', 'security', 'change'] },
  { anchor: 'account-sessions', category: 'account', group: 'Sessions', name: 'Sessions', description: 'Where you are signed in; sign one out, or all the others.', keywords: ['devices', 'sign out', 'log out', 'logout', 'revoke', 'browsers'] },
  { anchor: 'account-time-zone', category: 'account', group: 'Date and time', name: 'Time zone', description: 'The zone every date and time in the app shows in, saved to your account.', keywords: ['time zone', 'zone', 'clock', 'utc', 'gmt', 'iana'] },
  { anchor: 'account-time-format', category: 'account', group: 'Date and time', name: 'Time format', description: 'The regional format dates and times read in, with a 12 or 24-hour override.', keywords: ['locale', 'format', '12-hour', '24-hour', 'am pm', 'czech', 'regional'] },
  { anchor: 'users-project', category: 'users', group: 'People and project access', name: 'Project', description: 'The project whose members and invitations are shown.', keywords: ['members', 'access', 'people'] },
  { anchor: 'tls-redirect-other-machines', category: 'network', group: 'HTTPS', name: 'Redirect other machines to HTTPS', description: 'Send browser requests from other machines to the HTTPS listener.', keywords: ['redirect', 'tls', 'certificate'] },
  { anchor: 'tls-certificate-download', category: 'network', group: 'HTTPS', name: 'Download certificate', description: 'Download the public TLS certificate for device trust.', keywords: ['pem', 'trust', 'iphone', 'mac'] },
  { anchor: 'users-invite-role', category: 'users', group: 'Invitation', name: 'Invite as', description: 'The access an invited person gets: viewer, operator or owner.', keywords: ['invite', 'invitation', 'link', 'viewer', 'operator', 'owner', 'admin', 'accounts'] },
  { anchor: 'usage-warmup-mode', category: 'usages', group: 'Accounts', name: 'Warm idle Claude and Codex accounts', description: 'Start a five-hour session window for eligible inactive profiles.', keywords: ['warm', 'session window', 'profile'] },
  { anchor: 'usage-refresh-interval', category: 'usages', group: 'Refresh and alerts', name: 'Refresh interval (seconds)', description: 'How often the server re-reads provider limits.', keywords: ['poll', 'refresh', 'limits'] },
  { anchor: 'usage-percent-display', category: 'usages', group: 'Refresh and alerts', name: 'Percentages', description: 'Show usage bars as the share still left or already used.', keywords: ['left', 'used', 'bars'] },
  { anchor: 'usage-alert-warning', category: 'usages', group: 'Refresh and alerts', name: 'Usage warning (% remaining)', description: 'One inbox alert per provider window when this much quota remains.', keywords: ['alert', 'threshold', 'quota'] },
  { anchor: 'usage-alert-critical', category: 'usages', group: 'Refresh and alerts', name: 'Usage critical (% remaining)', description: 'A stronger alert at this lower remaining percentage.', keywords: ['alert', 'threshold', 'quota'] },
  { anchor: 'usage-alert-pace', category: 'usages', group: 'Refresh and alerts', name: 'Predictive pace alerts', description: 'Warn in the Inbox when a session or weekly window is projected to run out before it resets.', keywords: ['alert', 'pace', 'eta', 'runs out'] },
  { anchor: 'usage-alert-reset', category: 'usages', group: 'Refresh and alerts', name: 'Reset notices', description: 'An Inbox note when a usage window resets and its allowance starts over.', keywords: ['alert', 'reset', 'notice'] },
  { anchor: 'usage-alert-expiry', category: 'usages', group: 'Refresh and alerts', name: 'Credential expiry alerts', description: 'Alert when a stored Claude or Codex credential is close to expiry or has expired.', keywords: ['alert', 'token', 'expiry', 'credential'] },
  { anchor: 'default-cost-cap', category: 'usages', group: 'Daily limits per project', name: 'Cost cap ($)', description: 'Reported cost per project per day.', keywords: ['budget', 'money', 'spend', 'limit'] },
  { anchor: 'default-turn-cap', category: 'usages', group: 'Daily limits per project', name: 'Turn cap', description: 'Turns per project per day.', keywords: ['limit', 'turns'] },
  { template: 'quota-${tool}-enabled', category: 'usages', group: 'Automatic account switching', name: 'Switch accounts automatically', description: 'Move a tool to the first usable profile when the active one runs out of quota.', keywords: ['switch', 'failover', 'quota', 'claude', 'codex', 'profile'] },
  { template: 'quota-${tool}-new-profile-limit', category: 'usages', group: 'Automatic account switching', name: 'Default for new profiles', description: 'Set the session and weekly limit for accounts added later.', keywords: ['quota', 'limit', 'profile', 'default'] },
  { template: 'quota-${tool}-warmup', category: 'usages', group: 'Automatic account switching', name: 'Warm-up (seconds)', description: 'How long every usable profile must report fresh usage before the server acts.', keywords: ['delay'] },
  { template: 'quota-${tool}-dwell', category: 'usages', group: 'Automatic account switching', name: 'Minimum time between switches (minutes)', description: 'The wait after any switch or import before an automatic switch.', keywords: ['cooldown', 'interval'] },
  { template: 'quota-${tool}-protect-${index}', category: 'usages', group: 'Automatic account switching', name: 'Protect a profile', description: 'Keep a profile out of the automatic order.', keywords: ['exclude', 'order'] },
  { template: 'quota-${tool}-after-reset', category: 'usages', group: 'Automatic account switching', name: 'Use a different order after a reset', description: 'Another profile order once the weekly usage resets.', keywords: ['weekly', 'order'] },
  { template: 'quota-${tool}-watched', category: 'usages', group: 'Automatic account switching', name: 'Watched profile', description: 'The profile whose weekly usage is watched for a reset.', keywords: ['weekly'] },
  { template: 'quota-${tool}-drop', category: 'usages', group: 'Automatic account switching', name: 'Drop (points)', description: 'How far the weekly usage must fall to count as a reset.', keywords: ['weekly', 'reset'] },
  { anchor: 'telemetry-enabled', category: 'telemetry', group: 'Telemetry', name: 'Send telemetry', description: 'Errors and performance traces to Sentry.', keywords: ['sentry', 'errors', 'crash', 'privacy', 'analytics'] },
  { anchor: 'telemetry-dsn', category: 'telemetry', group: 'Telemetry', name: 'Sentry DSN', description: 'Where reports go.', keywords: ['sentry', 'endpoint', 'url'] },
  { anchor: 'telemetry-fingerprint', category: 'telemetry', group: 'Identity', name: 'Fingerprint', description: 'The random id that groups your reports, which you can roll.', keywords: ['identity', 'anonymous', 'id', 'roll'] },
  { anchor: 'telemetry-send-name', category: 'telemetry', group: 'Identity', name: 'Send my name', description: 'Attach your login to the reports you send.', keywords: ['privacy', 'login', 'identity'] },
  { anchor: 'telemetry-facts', category: 'telemetry', group: 'Volume', name: 'Volume', description: 'The trace sample rate and what is not traced.', keywords: ['sample rate', 'spans', 'traces'] },
  { template: 'config-${setting.key}', category: 'config', group: 'Config file', name: 'Config file setting', description: 'A setting in ~/.aimebu/config.toml with its value and where it came from (env, file or default).', keywords: ['config.toml', 'file', 'environment', 'override', 'port', 'bind', 'allow', 'tls', 'sentry', 'update', 'warm', 'quiet hours', 'duration'] },
  { anchor: 'config-save-password', category: 'config', group: 'Config file', name: 'Password', description: 'Saving a security-sensitive setting asks for the owner\'s password again.', keywords: ['password', 'confirm', 'security', 'save'] },
  { anchor: 'message-expiry-amount', category: 'storage', group: 'Messages', name: 'Message expiry', description: 'Messages older than this are hidden from what AI agents are given; they are never deleted.', keywords: ['retention', 'expire', 'hourglass', 'delete', 'history'] },
  { template: 'agent-keepalive-${field}', anchor: 'agent-keepalive-enabled', category: 'storage', group: 'Prompt cache', name: 'Keep the prompt cache warm', description: 'Ping idle agents so their provider prompt cache stays warm.', keywords: ['cache', 'ping', 'keepalive', 'tokens', 'cost', 'claude', 'codex'] },
  { anchor: 'agent-keepalive-claude-minutes', category: 'storage', group: 'Prompt cache', name: 'Claude Code: ping every (minutes)', description: 'The ping interval for Claude Code agents.', keywords: ['cache', 'ping'] },
  { anchor: 'agent-keepalive-codex-minutes', category: 'storage', group: 'Prompt cache', name: 'Codex: ping every (minutes)', description: 'The ping interval for Codex agents.', keywords: ['cache', 'ping'] },
  { anchor: 'agent-keepalive-stop-after-hours', category: 'storage', group: 'Prompt cache', name: 'Stop pinging after (hours without work)', description: 'How long an idle agent is kept warm before the pings stop.', keywords: ['cache', 'idle'] },
  { anchor: 'settings-backup-export', category: 'backup', group: 'Settings backup', name: 'Export settings', description: 'Download the instance settings as a file.', keywords: ['download', 'json', 'save', 'migrate'] },
  { anchor: 'full-backup-create', category: 'backup', group: 'Full backups', name: 'Create full backup now', description: 'The owner writes the same archive as aimebu backup into the backups folder; the list and the restore commands are below it.', keywords: ['archive', 'tar', 'restore', 'aimebu backup', 'keys'] },
  { anchor: 'settings-backup-file', category: 'backup', group: 'Settings backup', name: 'Import settings', description: 'Choose a backup file, review what it changes, and apply it.', keywords: ['upload', 'restore', 'json', 'migrate'] },
  { anchor: 'agent-reviewer-enabled', category: 'isolation', group: 'Agents', name: 'Reviewer agents', description: 'Allow new reviewer agents by default.', keywords: ['review', 'default'] },
  { anchor: 'agent-docker-only', category: 'isolation', group: 'Agents', name: 'Only run agents in Docker', description: 'Refuse agents that would run directly on a machine.', keywords: ['container', 'sandbox', 'security', 'isolate'] },
  { anchor: 'compaction-global-percent', category: 'isolation', group: 'Compaction ceiling', name: 'Default window percentage', description: 'Compaction percentage for agents without an override.', keywords: ['context', 'memory', 'tokens'] },
  { anchor: 'compaction-global-cap', category: 'isolation', group: 'Compaction ceiling', name: 'Absolute token cap', description: 'The maximum compaction point for every override.', keywords: ['context', 'memory', 'tokens'] },
  { anchor: 'compaction-model', category: 'isolation', group: 'Compaction ceiling', name: 'Model override', description: 'Compaction for an exact or bare model key.', keywords: ['context', 'memory', 'tokens'] },
  { anchor: 'agent-warm-idle', category: 'isolation', group: 'Agents', name: 'Keep agents warm (minutes)', description: 'How long an idle agent stays running.', keywords: ['idle', 'timeout', 'warm'] },
  { anchor: 'roles-list', category: 'roles', group: 'Roles', name: 'Roles', description: 'Add, edit or remove the roles an agent can hold.', keywords: ['role', 'leader', 'worker', 'reviewer', 'cardinality', 'extends', 'emoji', 'instructions'] },
  { anchor: 'compaction-role', category: 'roles', group: 'Role definition', name: 'Compaction override', description: 'Set a compaction point for a role.', keywords: ['context', 'memory', 'tokens'] },
  { anchor: 'prompt-scope', category: 'prompts', group: 'Prompt scope', name: 'Scope', description: 'Whose prompts you are looking at: global or a project.', keywords: ['global', 'project', 'override'] },
  { anchor: 'prompt-inline-plan', category: 'prompts', group: 'Inline plans', name: 'Inline plans', description: 'Whether the lead always attaches the full plan under a visual plan.', keywords: ['plan', 'visual plan', 'lead'] },
  { anchor: 'prompt-identity', category: 'prompts', group: 'Prompts', name: 'Identity and roster', description: 'Where the agent finds its identity, role and team roster.', keywords: ['prompt', 'wording'] },
  { anchor: 'prompt-retry_notice', category: 'prompts', group: 'Prompts', name: 'Retry notice', description: 'What an interrupted-attempt note means.', keywords: ['prompt', 'wording', 'retry'] },
  { anchor: 'prompt-inbox_ask', category: 'prompts', group: 'Prompts', name: 'Asking a human', description: 'How to ask the human for an answer through the inbox.', keywords: ['prompt', 'wording', 'question'] },
  { anchor: 'prompt-mentions', category: 'prompts', group: 'Prompts', name: 'Mentions', description: 'How to address another agent so it wakes.', keywords: ['prompt', 'wording', 'broadcast'] },
  { anchor: 'prompt-human_reply', category: 'prompts', group: 'Prompts', name: 'Toward people', description: 'When to message a person, and how to answer one who addresses the agent.', keywords: ['prompt', 'wording'] },
  { anchor: 'prompt-tail', category: 'prompts', group: 'Prompts', name: 'Closing guidance', description: 'The last shared sentence before the adapter\'s own closing.', keywords: ['prompt', 'wording'] },
  { anchor: 'prompt-preview', category: 'prompts', group: 'Preview', name: 'Preview', description: 'The assembled prompt a turn would get.', keywords: ['prompt', 'assembled'] },
  { anchor: 'macros-list', category: 'macros', group: 'Macros', name: 'Macros', description: 'Short keys that expand into longer messages; import, export and search them.', keywords: ['macro', 'snippet', 'shortcut', 'canned', 'quick command', 'import', 'copy all'] },
  { anchor: 'harness-machine', category: 'harnesses', group: 'Harnesses & models', name: 'Machine', description: 'The supervisor whose harnesses and recent changes are shown.', keywords: ['supervisor', 'providers', 'models', 'claude', 'codex', 'cursor', 'role defaults'] },
  { anchor: 'machines-list', category: 'machines', group: 'Machines', name: 'Machines', description: 'The computers agents run on; pair, approve or revoke one.', keywords: ['pair', 'supervisor', 'approve', 'revoke', 'host', 'computer'] },
];

// Where an old address lands now: the Insights view moved from the Accounts category to Usage, so a link that named
// it under the old route follows it (the Accounts route itself stays where it was).
export const REDIRECTS = { 'server/usages/insights': 'server/usage' };

// Settings.open(section) took one of the ten page names; they keep working and land on the category that now holds the page.
export const ALIASES = {
  general: 'personal/appearance', usages: 'server/usages', usage: 'server/usage', notifications: 'personal/notifications', telemetry: 'server/telemetry', account: 'personal/account', roles: 'agents/roles',
  users: 'server/users', prompts: 'agents/prompts', macros: 'agents/macros', machines: 'agents/machines', harnesses: 'agents/harnesses', config: 'server/config',
};

// The ids a page's rows may have without being a setting of their own: the editors and dialogs a category opens (a role, a macro, an import box).
export const TRANSIENT_ID_PREFIXES = ['role-', 'macro-', 'macros-'];

// A registry is one scope's list (the global Settings, a room's settings, a project's): its navigation, its addresses and its search read the same object.
// `sectionInPath` says whether an address names the section (global: settings/<section>/<category>[/<sub>]) or only the category (room and project: the address
// layer adds the room or project, and a category id is unique across the two sections of one dialog, so the category tells the section).
export function createRegistry({ sections, categories, settings, aliases = {}, sectionInPath = true }) {
  const categoryOf = id => categories.find(category => category.id === id);
  const sectionOf = id => sections.find(section => section.id === id);
  const categoryPath = (category, sub = '') => `settings/${sectionInPath ? `${category.section}/` : ''}${category.id}${sub ? `/${sub}` : ''}`;
  const settingCategory = setting => categoryOf(setting.category);
  const settingPath = setting => `${sectionOf(settingCategory(setting).section).title} › ${settingCategory(setting).title} › ${setting.name}`;
  // The hash (or path) a person typed or followed, as {section, category, sub} -- each '' when it is not there; null when it is not a settings path at all.
  const parsePath = value => {
    const text = String(value || '').replace(/^#/, '');
    if (text !== 'settings' && !text.startsWith('settings/')) return null;
    const parts = text.split('/').slice(1).map(part => { try { return decodeURIComponent(part); } catch { return ''; } });
    if (!sectionInPath) {
      const [categoryId = '', sub = ''] = parts, category = categoryOf(categoryId);
      return category ? { section: category.section, category: categoryId, sub } : { section: '', category: '', sub: '' };
    }
    const [sectionId = '', categoryId = '', sub = ''] = parts, category = categoryOf(categoryId);
    if (!category || category.section !== sectionId) return { section: sectionOf(sectionId) ? sectionId : '', category: '', sub: '' };
    return { section: sectionId, category: categoryId, sub };
  };
  // A page name from an old call (settings.open('usages')) or a path, as {section, category, sub}.
  const resolveTarget = value => {
    const parsed = parsePath(value);
    if (parsed) {
      const moved = REDIRECTS[`${parsed.section}/${parsed.category}${parsed.sub ? `/${parsed.sub}` : ''}`];
      return moved ? parsePath(`settings/${moved}`) : parsed;
    }
    const alias = aliases[value];
    return alias ? parsePath(`settings/${alias}`) : { section: '', category: '', sub: '' };
  };
  return {
    sections, categories, settings, aliases, redirects: REDIRECTS, sectionInPath, categoryById: categoryOf, sectionOf, categoriesOf: section => categories.filter(category => category.section === section),
    categoryPath, settingCategory, settingPath, parsePath, resolveTarget,
  };
}

const GLOBAL = createRegistry({ sections: SECTIONS, categories: CATEGORIES, settings: SETTINGS, aliases: ALIASES });
export const categoryById = GLOBAL.categoryById;
export const sectionOf = GLOBAL.sectionOf;
export const categoriesOf = GLOBAL.categoriesOf;
export const categoryRights = category => category.rights || category.page;
export const categoryPath = GLOBAL.categoryPath;
export const settingCategory = GLOBAL.settingCategory;
export const settingPath = GLOBAL.settingPath;
export const parsePath = GLOBAL.parsePath;
export const resolveTarget = GLOBAL.resolveTarget;
export const GLOBAL_REGISTRY = GLOBAL;
