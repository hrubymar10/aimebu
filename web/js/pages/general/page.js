import { html, signal } from '../../ui.js';
import { PREFERENCE_KEYS, savePreference } from '../../preferences.js';
import { retention } from '../../retention.js';
import { agentIsolation } from '../../agent-isolation.js';
import { chatPreferences } from '../../chat-preferences.js';
import { setRootState } from '../../root-state.js';
import { mountPreactPage } from '../mount-page.js';
import { GeneralPage } from './general-page.js';
import { knownTheme, themeAttribute, themeKey, previewKey, winterKey } from './model.js';
import { setWinterMode } from '../../winter-mode.js';

// Settings -> General: the theme and room-preview choices, the chat switches, the message-expiry window and the settings backup. The shell
// sets who is signed in and what they may do from outside the page, so this object keeps those as signals the components read. The theme and
// the preview switch are the account's: kept in the browser per person and on the server.
export class GeneralSettings {
  constructor(section = document.querySelector('#settings-general')) {
    this.section = section;
    this.userID = '';
    this.theme = signal(document.documentElement.dataset.theme || 'dark');
    this.preview = signal(false);
    this.winter = signal(false);
    this.longCodeLines = signal('scroll');
    this.chat = signal({ systemEvents: true, debugInspector: false, joinAgentChats: false });
    this.rights = signal({ owner: false, admin: false });
    this.page = mountPreactPage(section, ({ onDirty }) => html`<${GeneralPage} store=${this} onDirty=${onDirty} />`);
  }

  apply(theme) {
    // The theme is documentElement state (the CSS keys on html[data-theme]): it goes through the one root-state helper.
    setRootState('theme', themeAttribute(theme));
  }

  // What the chat switches hold now, for the person this browser is signed in as.
  readChat() { this.chat.value = { systemEvents: chatPreferences.showSystemEvents, debugInspector: chatPreferences.debugInspector, joinAgentChats: chatPreferences.joinAgentChats }; }

  // Reads what this person chose in this browser and applies the theme.
  setUser(userID) {
    this.userID = userID;
    let theme = 'dark', preview = false, winter = false, codeLines = 'scroll';
    try {
      theme = localStorage.getItem(themeKey(userID)) || theme;
      preview = localStorage.getItem(previewKey(userID)) === '1';
      winter = localStorage.getItem(winterKey(userID)) === '1';
      codeLines = localStorage.getItem(PREFERENCE_KEYS.long_code_lines(userID)) || codeLines;
      localStorage.setItem('aimebu2.ui.last-user', userID);
    } catch { /* storage is off: the defaults stand */ }
    theme = knownTheme(theme);
    this.theme.value = theme;
    this.preview.value = preview;
    this.winter.value = winter;
    this.longCodeLines.value = codeLines === 'wrap' ? 'wrap' : 'scroll';
    setRootState('longCodeLines', this.longCodeLines.value === 'wrap' ? 'wrap' : null);
    setWinterMode(winter);
    this.apply(theme);
    this.readChat();
  }

  setRights({ owner, admin }) { this.rights.value = { owner: !!owner, admin: !!admin }; }

  // Each time General is shown: the window may have been changed elsewhere, and so may the chat switches.
  open() {
    this.readChat();
    retention.load();
    agentIsolation.load();
  }

  chooseTheme(theme) {
    this.theme.value = theme;
    this.apply(theme);
    try { if (this.userID) localStorage.setItem(themeKey(this.userID), theme); } catch { /* the server copy is what counts */ }
    savePreference('theme', theme);
  }

  chooseLongCodeLines(value) {
    if (value !== 'scroll' && value !== 'wrap') return;
    this.longCodeLines.value = value;
    setRootState('longCodeLines', value === 'wrap' ? 'wrap' : null);
    try { if (this.userID) localStorage.setItem(PREFERENCE_KEYS.long_code_lines(this.userID), value); } catch { /* server copy still applies */ }
    savePreference('long_code_lines', value);
  }

  choosePreview(checked) {
    this.preview.value = checked;
    const value = checked ? '1' : '0';
    try { if (this.userID) localStorage.setItem(previewKey(this.userID), value); } catch { /* the server copy is what counts */ }
    savePreference('sidebar_preview', value);
    document.dispatchEvent(new CustomEvent('aimebu:sidebar-preview'));
  }

  chooseWinter(checked) {
    this.winter.value = checked;
    const value = checked ? '1' : '0';
    try { if (this.userID) localStorage.setItem(winterKey(this.userID), value); } catch { /* the server copy is what counts */ }
    setWinterMode(checked);
    savePreference('winter_mode', value);
  }

  hasUnsavedChanges() { return this.page.hasUnsavedChanges(); }
  destroy() { this.page.destroy(); }
}
