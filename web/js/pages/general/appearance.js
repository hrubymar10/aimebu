import { html } from '../../ui.js';
import { SettingsGroup, SettingsRow } from '../../components/settings-row.js';
import { THEMES } from './model.js';
import { LAYOUTS } from '../sidebar/layout.js';

export function Appearance({ appearance }) {
  const override = new URLSearchParams(location.search).get('sidebar');
  return html`
    <h3>Appearance</h3>
    <${SettingsGroup} label="Appearance">
      <${SettingsRow} label="Theme" desc="Colour scheme for the web UI. Saved to your account, so it follows you to other devices." id="theme-select">
        <select class="settings-select" value=${appearance.theme.value} onChange=${event => appearance.chooseTheme(event.currentTarget.value)}>
          ${THEMES.map(([value, label]) => html`<option value=${value} key=${value}>${label}</option>`)}
        </select>
      <//>
      <${SettingsRow} label="Show the last message under every room" desc="A one-line preview of the newest message under each room in the room list. Off, only the room that is open shows it. Saved to your account." id="sidebar-preview" className="settings-row-toggle">
        <input type="checkbox" checked=${appearance.preview.value} onChange=${event => appearance.choosePreview(event.currentTarget.checked)} />
      <//>
      <${SettingsRow} label="Winter mode" desc="Show falling snowflakes. They do not appear when animations are reduced in your system's accessibility settings. Saved to your account." id="winter-mode" className="settings-row-toggle">
        <input type="checkbox" checked=${appearance.winter.value} onChange=${event => appearance.chooseWinter(event.currentTarget.checked)} />
      <//>
      <${SettingsRow} label="Sidebar layout (experimental)" desc=${LAYOUTS.includes(override) ? `Choose a room list layout. Saved to your account. This tab is showing ${override === 'asis' ? 'As-is' : override.toUpperCase()} because ?sidebar=${override} overrides your saved choice.` : 'Choose a room list layout. Saved to your account; a sidebar address parameter overrides it in this tab.'} id="sidebar-layout">
        <select class="settings-select" value=${appearance.layout.value} onChange=${event => appearance.chooseLayout(event.currentTarget.value)}>
          <option value="asis">As-is</option><option value="a">A · Compact list</option><option value="b">B · Rail and list</option><option value="c">C · Activity first</option>
        </select>
      <//>
    <//>
  `;
}
