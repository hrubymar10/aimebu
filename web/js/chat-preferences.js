import { signal } from './ui.js';
import { savePreference } from './preferences.js';
import { currentUser } from './api.js';
import { setRootState } from './root-state.js';

// Browser-side preferences for the chat view. All default to the v1 defaults:
// system events visible, debug inspector off.
export const chatPreferences = {
  key(name) { return `aimebu2.ui.${name}.${currentUser}`; },
  get showSystemEvents() { try { return localStorage.getItem(this.key('show-system-events')) !== '0'; } catch { return true; } },
  set showSystemEvents(value) { try { localStorage.setItem(this.key('show-system-events'), value ? '1' : '0'); } catch {} savePreference('system_events', value ? '1' : '0'); },
  get debugInspectorChosen() { try { return localStorage.getItem(this.key('debug-inspector')) !== null; } catch { return true; } },
  get debugInspector() { try { return localStorage.getItem(this.key('debug-inspector')) === '1'; } catch { return false; } },
  set debugInspector(value) { try { localStorage.setItem(this.key('debug-inspector'), value ? '1' : '0'); } catch {} savePreference('debug_inspector', value ? '1' : '0'); },
  // Joining every chat between agents one may join is the server's doing; this browser only keeps a copy to draw the switch (off until chosen).
  get joinAgentChats() { try { return localStorage.getItem(this.key('join_agent_chats')) === '1'; } catch { return false; } },
  set joinAgentChats(value) { try { localStorage.setItem(this.key('join_agent_chats'), value ? '1' : '0'); } catch {} savePreference('join_agent_chats', value ? '1' : '0'); },
};

export const chatPreferenceState = signal({ showSystemEvents: true, debugInspector: false });

export function applyChatPreferences() {
  chatPreferenceState.value = { showSystemEvents: chatPreferences.showSystemEvents, debugInspector: chatPreferences.debugInspector };
  document.dispatchEvent(new Event('chat-preferences-change'));
  // The debug inspector is documentElement state (base.css keys on html[data-debug-inspector]): it goes through the one root-state helper. The
  // live bell needs no bridge; standalone settings fixtures bridge the event to their static controls themselves (see test-general-page.cjs).
  setRootState('debugInspector', chatPreferences.debugInspector ? 'on' : 'off');
}
