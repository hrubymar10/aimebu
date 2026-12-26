import { html, useLayoutEffect, useState } from '../ui.js';
import { request } from '../api.js';
import { SettingsGroup, SettingsRow } from './settings-row.js';
import { agentIsolation } from '../agent-isolation.js';
import { useAlive } from '../hooks/use-alive.js';

const endpoint = '/api/compaction-settings';
const positive = value => /^\d+$/.test(String(value)) && Number.isSafeInteger(Number(value)) && Number(value) > 0;

function OverrideFields({ mode, value, setMode, setValue, id, locked = false, 'aria-describedby': describedBy }) {
  return html`<span class="compaction-choice">
    <select class="settings-select" aria-label="Compaction unit" aria-describedby=${describedBy} value=${mode} disabled=${locked} onChange=${event => setMode(event.currentTarget.value)}>
      <option value="percent">Percent of window</option><option value="tokens">Tokens</option>
    </select>
    <input class="settings-text-input" id=${id} type="number" min="1" max=${mode === 'percent' ? '100' : undefined}
      step="1" value=${value} disabled=${locked} onInput=${event => setValue(event.currentTarget.value)} aria-label="Compaction value" aria-describedby=${describedBy} />
  </span>`;
}

// Used inside the role editor and the agent profile. Each override is saved
// separately so a cleared value immediately restores the less specific layer.
export function CompactionOverride({ scope, itemKey }) {
  const rowID = scope === 'role' ? 'compaction-role' : 'compaction-agent';
  const [mode,setMode] = useState('percent'), [value,setValue] = useState(''), [saved,setSaved] = useState(false);
  const [busy,setBusy] = useState(false), [error,setError] = useState('');
  useLayoutEffect(() => {
    if (!itemKey) return;
    let active = true;
    request(`${endpoint}${scope === 'agent' ? `?scope=agent&key=${encodeURIComponent(itemKey)}` : ''}`).then(items => {
      if (!active) return;
      const item = (Array.isArray(items) ? items : []).find(row => row.scope === scope && row.key === itemKey);
      setSaved(!!item); setMode(item?.tokens ? 'tokens' : 'percent'); setValue(item ? String(item.tokens || item.percent) : '');
    }).catch(failure => { if (active) setError(failure.message); });
    return () => { active = false; };
  }, [scope,itemKey]);
  const save = async remove => {
    if (!itemKey || busy) return;
    if (!remove && (!positive(value) || mode === 'percent' && Number(value) > 100)) { setError('Enter a whole number above zero, or a percentage from 1 to 100.'); return; }
    setBusy(true); setError('');
    try {
      await request(endpoint,{ method: remove ? 'DELETE' : 'PUT', body: { scope, key: itemKey,
        ...(remove ? {} : { [mode]: Number(value) }) } });
      setSaved(!remove); if (remove) setValue('');
    } catch (failure) { setError(failure.message); } finally { setBusy(false); }
  };
  return html`<${SettingsRow} label="Compaction override" id=${rowID} desc="Choose when this role or agent compacts. Clear to inherit the less specific setting." className="settings-row-stack">
    <${OverrideFields} mode=${mode} value=${value} setMode=${setMode} setValue=${setValue} id=${rowID} />
    <button type="button" class="btn btn-primary" disabled=${!itemKey || busy} onClick=${() => save(false)}>Save override</button>
    <button type="button" class="btn" disabled=${!saved || busy} onClick=${() => save(true)}>Clear override</button>
    ${!itemKey && html`<span class="settings-desc">Save the role first to add an override.</span>`}
    ${error && html`<span class="error" role="alert">${error}</span>`}
  <//>`;
}

// The section's can_edit (the same agent-isolation permission the read-only banner shows) gates this block too: the
// global and model scopes are owner-or-admin on the server (requireUpdateAdmin), so a person without it sees the
// controls disabled and the block makes no request the server would refuse.
export function CompactionDefaults() {
  const alive = useAlive();
  const [, changed] = useState(0);
  const [items,setItems] = useState([]), [percent,setPercent] = useState('80'), [cap,setCap] = useState('730000');
  const [key,setKey] = useState(''), [mode,setMode] = useState('percent'), [value,setValue] = useState('');
  const [busy,setBusy] = useState(false), [error,setError] = useState('');
  const canEdit = agentIsolation.canEdit;
  useLayoutEffect(() => agentIsolation.onChange(() => { if (alive()) changed(count => count + 1); }), []);
  const load = async () => {
    const list = await request(endpoint);
    setItems(Array.isArray(list) ? list : []); const global = (Array.isArray(list) ? list : []).find(item => item.scope === 'global');
    if (global) { setPercent(String(global.percent)); setCap(String(global.cap_tokens)); }
  };
  useLayoutEffect(() => {
    if (!canEdit) return;
    let active = true; request(endpoint).then(list => {
      if (!active) return;
      setItems(Array.isArray(list) ? list : []); const global = (Array.isArray(list) ? list : []).find(item => item.scope === 'global');
      if (global) { setPercent(String(global.percent)); setCap(String(global.cap_tokens)); }
    }).catch(failure => { if (active) setError(failure.message); }); return () => { active = false; };
  }, [canEdit]);
  const write = async (item, remove = false) => {
    if (busy) return;
    setBusy(true); setError('');
    try { await request(endpoint,{ method: remove ? 'DELETE' : 'PUT', body: item }); await load(); if (item.scope === 'model' && !remove) { setKey(''); setValue(''); } }
    catch (failure) { setError(failure.message); } finally { setBusy(false); }
  };
  const saveGlobal = () => {
    if (!positive(percent) || Number(percent)>100 || !positive(cap)) { setError('Use a percentage from 1 to 100 and a positive token cap.'); return; }
    void write({scope:'global',key:'',percent:Number(percent),cap_tokens:Number(cap)});
  };
  const saveModel = () => {
    const model = key.trim();
    if (!model || !positive(value) || mode === 'percent' && Number(value)>100) { setError('Enter a model and a positive value, or a percentage from 1 to 100.'); return; }
    void write({scope:'model',key:model,[mode]:Number(value)});
  };
  return html`<${SettingsGroup} label="Compaction ceiling">
    <${SettingsRow} label="Default window percentage" id="compaction-global-percent" desc="The percentage of a model's context window where compaction starts. Default: 80%.">
      <input class="settings-text-input" type="number" min="1" max="100" step="1" value=${percent} disabled=${!canEdit} onInput=${event => setPercent(event.currentTarget.value)} />
    <//>
    <${SettingsRow} label="Absolute token cap" id="compaction-global-cap" desc="The upper limit for every layer, even an agent override. Default: 730,000 tokens.">
      <input class="settings-text-input" type="number" min="1" step="1" value=${cap} disabled=${!canEdit} onInput=${event => setCap(event.currentTarget.value)} />
    <//>
    <button type="button" class="btn btn-primary" disabled=${busy || !canEdit} onClick=${saveGlobal}>Save default</button>
    <${SettingsRow} label="Model override" id="compaction-model" desc="Use provider/model for one exact model; a bare model id applies where no exact key is saved." className="settings-row-stack">
      <input class="settings-text-input" id="compaction-model" value=${key} disabled=${!canEdit} onInput=${event => setKey(event.currentTarget.value)} placeholder="provider/model" aria-label="Model key" />
      <${OverrideFields} mode=${mode} value=${value} setMode=${setMode} setValue=${setValue} id="compaction-model-value" locked=${!canEdit} />
      <button type="button" class="btn btn-primary" disabled=${busy || !canEdit} onClick=${saveModel}>Save model override</button>
    <//>
    ${items.filter(item => item.scope === 'model').map((item, index) => {
      const descID = `compaction-model-${index}-desc`;
      return html`<div class="settings-row" key=${item.key}>
        <div class="settings-row-info">
          <span class="settings-label">${item.key}: ${item.tokens ? `${String(item.tokens).replace(/\B(?=(\d{3})+(?!\d))/g, ',')} tokens` : `${item.percent}%`}</span>
          <span class="settings-desc" id=${descID}>Saved model override. Remove it to inherit the global setting.</span>
        </div>
        <div class="settings-control">
          <button type="button" class="btn" aria-describedby=${descID} disabled=${busy || !canEdit} onClick=${() => write({scope:'model',key:item.key},true)}>Remove</button>
        </div>
      </div>`;
    })}
    ${error && html`<p class="error" role="alert">${error}</p>`}
  <//>`;
}
