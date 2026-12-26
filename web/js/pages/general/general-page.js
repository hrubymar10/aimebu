import { html } from '../../ui.js';
import { Appearance } from './appearance.js';
import { ChatPreferences } from './chat-preferences.js';
import { MessageRetention } from './message-retention.js';
import { AgentIsolation } from './agent-isolation.js';
import { CompactionDefaults } from '../../components/compaction-setting.js';
import { PromptCache } from './prompt-cache.js';
import { SettingsBackup } from './settings-backup.js';
import { FullBackups } from './full-backups.js';
import { TLSSettings } from './tls-settings.js';

// The sections of Settings -> General, in the order they have always had. Storage & performance's two groups are pages of their own now (registry.js
// names them `subs`): the shell takes the rest out of the page when a sub is open, so each carries its own data-group.
export function GeneralPage({ store, onDirty }) {
  return html`
    <div class="settings-subsection" id="settings-appearance"><${Appearance} appearance=${store} /></div>
    <div class="settings-subsection" id="chat-preferences"><${ChatPreferences} store=${store} /></div>
    <div class="settings-subsection" id="message-retention" data-group="message-retention"><${MessageRetention} onDirty=${onDirty} /></div>
    <div class="settings-subsection" id="agent-isolation"><${AgentIsolation} /><${CompactionDefaults} /></div>
    <div class="settings-subsection" id="tls-settings"><${TLSSettings} store=${store} /></div>
    <div class="settings-subsection" id="prompt-cache" data-group="prompt-cache"><${PromptCache} /></div>
    <${SettingsBackup} store=${store} />
    <${FullBackups} store=${store} />
  `;
}
