import { html, useRef } from '../../ui.js';
import { openEmojiPicker, emojiPickerAnchor } from '../../emoji-picker-lazy.js';
import { quickReactions, chooseQuickReaction } from '../../quick-reactions.js';
import { SettingsGroup, SettingsRow } from '../../components/settings-row.js';
import { chatPreferences, applyChatPreferences } from '../../chat-preferences.js';

export function ChatPreferences({ store }) {
  const chat = store.chat.value;
  const slots = useRef([]);
  const toggle = (id, label, desc, checked, set) => html`
    <${SettingsRow} label=${label} desc=${desc} id=${id} className="settings-row-toggle">
      <input type="checkbox" checked=${checked} onChange=${event => { set(event.currentTarget.checked); applyChatPreferences(); store.readChat(); }} />
    <//>`;
  return html`
    <h3>Chat</h3>
    <${SettingsGroup} label="Chat">
      ${toggle('pref-system-events', 'Show system events', 'Adds a bell to the top bar with a feed of joins, spawns, recoveries, quota limits, and machine changes.', chat.systemEvents, value => { chatPreferences.showSystemEvents = value; })}
      ${toggle('pref-debug-inspector', 'Message debug inspector', 'Adds a debug button to each message that shows its raw record, who it addressed, and what happened to each agent it woke.', chat.debugInspector, value => { chatPreferences.debugInspector = value; })}
      ${toggle('pref-join-agent-chats', 'Join agent chats automatically', 'Joins you to every chat between agents you may join, now and as new ones start, so \u201cAgent chats you can join\u201d stays empty. Turning it off keeps the chats you already joined; you can leave any of them.', chat.joinAgentChats, value => { chatPreferences.joinAgentChats = value; })}
    <//>
    <${SettingsGroup} label="Quick reactions">
      <${SettingsRow} label="Quick reactions" desc="The three emoji in the message toolbar (and in a message's menu on a phone), one click to react. Saved to your account, so they follow you to other devices." id="pref-quick-reaction-1">
          ${quickReactions.value.map((emoji, index) => html`<button type="button" key=${index} ref=${node => slots.current[index] = node} id=${`pref-quick-reaction-${index + 1}`} class="btn quick-reaction-slot" data-slot=${index} title=${`Quick reaction ${index + 1}: ${emoji} (change)`} aria-label=${`Quick reaction ${index + 1}: ${emoji}, change`} aria-haspopup="dialog" aria-expanded=${String(emojiPickerAnchor.value === slots.current[index])} aria-describedby=${index === 0 ? 'pref-quick-reaction-1-desc' : undefined}
            onClick=${event => openEmojiPicker({ anchor: event.currentTarget, onPick: glyph => chooseQuickReaction(index, glyph) })}><span aria-hidden="true">${emoji}</span></button>`)}
      <//>
    <//>
  `;
}
