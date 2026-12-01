import { signal } from './ui.js';
import { savePreference } from './preferences.js';
import { currentUser } from './api.js';

// Browser-side preferences for the chat view. All default to the v1 defaults:
// system events visible, debug inspector off.
export const chatPreferences = {
  key(name) { return `aimebu2.ui.${name}.${currentUser}`; },
  get showSystemEvents() { try { return localStorage.getItem(this.key('show-system-events')) !== '0'; } catch { return true; } },
  set showSystemEvents(value) { try { localStorage.setItem(this.key('show-system-events'), value ? '1' : '0'); } catch {} savePreference('system_events', value ? '1' : '0'); },
  get debugInspectorChosen() { try { return localStorage.getItem(this.key('debug-inspector')) !== null; } catch { return true; } },
  get debugInspector() { try { return localStorage.getItem(this.key('debug-inspector')) === '1'; } catch { return false; } },
  set debugInspector(value) { try { localStorage.setItem(this.key('debug-inspector'), value ? '1' : '0'); } catch {} savePreference('debug_inspector', value ? '1' : '0'); },
};

export const chatPreferenceState = signal({ showSystemEvents: true, debugInspector: false });

export function applyChatPreferences() {
  chatPreferenceState.value = { showSystemEvents: chatPreferences.showSystemEvents, debugInspector: chatPreferences.debugInspector };
  document.dispatchEvent(new Event('chat-preferences-change'));
  // Standalone settings fixtures still use static controls; the live bell is owned by Preact.
  if (document.querySelector('#system-events-toggle')?.closest('.system-events-host')) {
    document.documentElement.dataset.debugInspector = chatPreferences.debugInspector ? 'on' : 'off';
    return;
  }
  document.querySelector('#system-events-toggle')?.toggleAttribute('hidden', !chatPreferences.showSystemEvents);
  if (!chatPreferences.showSystemEvents) document.querySelector('#system-events-popover')?.setAttribute('hidden', '');
  document.documentElement.dataset.debugInspector = chatPreferences.debugInspector ? 'on' : 'off';
}
