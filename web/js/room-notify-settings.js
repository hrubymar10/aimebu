// Room settings → Notifications: how this room speaks to the signed-in person (the level), and a mute that ends by itself. Both are the
// person's own and live on the server with the rest of their view of the room, so they follow them to other devices.
import { html, render } from './ui.js';
import { mountHost } from './pages/mount-host.js';
import { NOTIFY_LEVELS, MUTE_CHOICES, muteUntil, mutedNow } from './room-notify.js';
import { formatDateTime } from './time.js';

function NotifySection({ room, level, muted, busy, saved, levelValue, muteValue, onLevel, onMute }) {
  return html`<h3 id="room-notify-title"><span class="icon-mask icon-mask-bell" aria-hidden="true"></span> Notifications</h3>
    <label>Notify me about <select id="room-notify-level" aria-describedby="room-notify-help" disabled=${busy} value=${levelValue} onChange=${event => onLevel(event.currentTarget.value)}>
      ${NOTIFY_LEVELS.map(item => html`<option key=${item.value} value=${item.value}>${item.label}</option>`)}
    </select></label>
    <p class="settings-intro" id="room-notify-help">${room ? level.help : ''}</p>
    <label>Mute <select id="room-notify-mute" disabled=${busy} value=${muteValue} onChange=${event => onMute(event.currentTarget.value)}>
      ${room && muted && html`<option value="keep">Muted until ${formatDateTime(room.muted_until, { dateStyle: 'medium', timeStyle: 'short' })}</option>`}
      ${room && html`<option value="off">${muted ? 'Unmute' : 'Not muted'}</option>`}
      ${room && MUTE_CHOICES.map(({ value, label }) => html`<option key=${value} value=${value}>${label}</option>`)}
    </select></label>
    <p class="room-notify-status" role="status">${saved ? 'Saved.' : ''}</p>`;
}

export class RoomNotifySettings {
  // `save(field, value)` stores one preference of the room and answers whether it worked; `current()` is the room as the list knows it.
  constructor(before, save, current) {
    this.save = save; this.current = current; this.requestID = 0;
    this.section = mountHost({ tag: 'section', className: 'room-notify-setting', labelledBy: 'room-notify-title', before }).node;
    this.room = null; this.busy = false; this.saved = false; this.pending = null;
    this.draw();
  }
  // Shows the room's current settings; a mute that is running is the first choice of the mute list, so it reads as what is in force.
  render(room = this.current()) {
    if (!room) return;
    this.room = room; this.draw();
  }
  async change(field, value, optionValue = value) {
    const requestID = ++this.requestID;
    this.busy = true; this.saved = false; this.pending = { field, optionValue }; this.draw();
    const done = await this.save(field, value);
    if (requestID !== this.requestID) return;
    this.busy = false; this.saved = done; this.pending = null;
    // The answer's room comes from current(), as the hand-built code re-rendered from it; the room may have been left while the save was
    // under way (current() null), and then the selects are still drawn again, re-enabled, as it re-enabled them directly.
    this.render();
    if (!this.current()) this.draw();
  }
  changeMute(optionValue) {
    if (optionValue === 'keep') return;
    const until = optionValue === 'off' ? null : muteUntil(optionValue);
    this.change('muted_until', until ? until.toISOString() : '', optionValue);
  }
  // A synchronous render on every change, so what a call changed is on the page when it returns; while a save is under way the selects keep
  // the choice that started it, as the hand-built selects did.
  draw() {
    const room = this.room, level = NOTIFY_LEVELS.find(item => item.value === room?.notify) || NOTIFY_LEVELS[0];
    const muted = room ? mutedNow(room) : false;
    const levelValue = this.busy && this.pending.field === 'notify' ? this.pending.optionValue : level.value;
    const muteValue = this.busy && this.pending.field === 'muted_until' ? this.pending.optionValue : (muted ? 'keep' : 'off');
    render(html`<${NotifySection} room=${room} level=${level} muted=${muted} busy=${this.busy} saved=${this.saved} levelValue=${levelValue} muteValue=${muteValue}
      onLevel=${value => this.change('notify', value)} onMute=${optionValue => this.changeMute(optionValue)} />`, this.section);
  }
}
