import { html, useEffect, useState } from '../../ui.js';
import { SettingsGroup, SettingsRow } from '../../components/settings-row.js';
import { request } from '../../api.js';

export function TLSSettings({ store }) {
  const [settings, setSettings] = useState(null);
  const [error, setError] = useState('');
  const [saving, setSaving] = useState(false);
  const owner = store.rights.value.owner;
  useEffect(() => {
    if (!owner) return undefined;
    let active = true;
    request('/api/tls/settings').then(value => { if (active) setSettings(value); }).catch(failure => { if (active) setError(failure.message); });
    return () => { active = false; };
  }, [owner]);
  const change = async checked => {
    setSaving(true); setError('');
    try { setSettings(await request('/api/tls/settings', { method: 'PUT', body: { redirect_other_machines: checked } })); }
    catch (failure) { setError(failure.message); }
    finally { setSaving(false); }
  };
  if (!owner) return null;
  return html`<${SettingsGroup} label="HTTPS">
    <${SettingsRow} label="Redirect other machines to HTTPS" desc="Send browser requests from other machines to the HTTPS listener. Off by default for the generated certificate; on by default for a certificate you provide." id="tls-redirect-other-machines" className="settings-row-toggle">
      <input type="checkbox" checked=${!!settings?.redirect_other_machines} disabled=${!settings || saving || !settings.certificate_available} onChange=${event => change(event.currentTarget.checked)} />
    <//>
    <${SettingsRow} label="Download certificate" desc="Download the public certificate to trust this server on your devices. The private key is never included." id="tls-certificate-download">
      <a class="btn" href="/api/tls/certificate" download="aimebu-cert.pem" aria-disabled=${!settings?.certificate_available}>Download certificate</a>
    <//>
    <p class="settings-intro">iPhone: open the downloaded certificate, then enable trust under Settings → General → About → Certificate Trust Settings. Mac: add it to Keychain Access and set it to Always Trust. Renewed certificates need to be trusted again.</p>
    <p class="error" role="alert">${error}</p>
  <//>`;
}
