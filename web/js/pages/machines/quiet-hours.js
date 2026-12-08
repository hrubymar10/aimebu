import { html, useLayoutEffect, useMemo, useRef } from '../../ui.js';

export const DAYS = ['Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat', 'Sun'];
const formatters = new Map();

function clock(date, zone) {
  const key = zone || 'local';
  if (!formatters.has(key)) formatters.set(key, new Intl.DateTimeFormat('en-GB', { timeZone: zone || undefined, weekday: 'short', hour: '2-digit', minute: '2-digit', hourCycle: 'h23' }));
  const parts = formatters.get(key).formatToParts(date);
  return { day: parts.find(part => part.type === 'weekday').value, minute: Number(parts.find(part => part.type === 'hour').value) * 60 + Number(parts.find(part => part.type === 'minute').value) };
}

function readWindow(window) {
  const match = /^([0-9]{1,2}):([0-5][0-9])-([0-9]{1,2}):([0-5][0-9])$/.exec(window || '');
  if (!match || Number(match[1]) > 23 || Number(match[3]) > 23) return null;
  return [Number(match[1]) * 60 + Number(match[2]), Number(match[3]) * 60 + Number(match[4])];
}

function parseOverride(text) {
  if (!text) return [];
  return text.split(';').map(entry => {
    const match = /^(?:(\S+) )?([0-9]{1,2}:[0-9]{2}-[0-9]{1,2}:[0-9]{2})(?:\/(\d+))?$/.exec(entry);
    if (!match) return null;
    const days = match[1] ? match[1].split(',').flatMap(part => {
      const [first, last] = part.split('-');
      if (!last) return [first];
      return DAYS.slice(DAYS.indexOf(first), DAYS.indexOf(last) + 1);
    }) : DAYS;
    return { days, window: match[2], cores: Number(match[3] || 2) };
  }).filter(Boolean);
}

function effective(machine) {
  const setting = machine.effective_quiet_hours || machine.quiet_hours || {};
  return { schedules: machine.quiet_window_override ? parseOverride(machine.quiet_window_value) : setting.schedules || [],
    time_zone: machine.quiet_zone_override ? machine.quiet_zone_value : setting.time_zone };
}

export function activeQuietSchedule(machine, now = new Date()) {
  const setting = effective(machine);
  let current;
  try { current = clock(now, setting.time_zone); } catch { return null; }
  const previous = DAYS[(DAYS.indexOf(current.day) + 6) % 7];
  return (setting.schedules || []).filter(row => {
    const window = readWindow(row.window);
    if (!window || window[0] === window[1]) return false;
    const [start, end] = window;
    return start < end ? row.days?.includes(current.day) && current.minute >= start && current.minute < end :
      row.days?.includes(current.day) && current.minute >= start || row.days?.includes(previous) && current.minute < end;
  }).sort((a, b) => a.cores - b.cores)[0] || null;
}

export function quietScheduleLabel(row) {
  const days = row.days?.length === 7 ? 'Every day' : row.days?.join(',') || 'No days';
  return `${days} ${row.window}, ${row.cores || 2} cores`;
}

// What the machine card shows beside its clock icon: the active window's end, in the schedule's own wall time ("Quiet hours active until 09:00").
export function quietActiveUntil(machine, now = new Date()) {
  const active = activeQuietSchedule(machine, now);
  if (!active) return '';
  const end = active.window.split('-')[1] || active.window;
  return `Quiet hours active until ${end}`;
}

// Keep the schedule itself in 24-hour time even when the browser's clock is 12-hour.
export function quietScheduleSummary(row) {
  const window = readWindow(row.window);
  const duration = window ? (window[1] - window[0] + 1440) % 1440 : 0;
  const hours = Number((duration / 60).toFixed(2));
  const days = row.days || [];
  const indexes = days.map(day => DAYS.indexOf(day)).sort((a, b) => a - b);
  const contiguous = indexes.length > 1 && indexes.every((index, position) => position === 0 || index === indexes[position - 1] + 1);
  const dayText = days.length === 7 ? 'every day' : contiguous ? `${DAYS[indexes[0]]}-${DAYS[indexes[indexes.length - 1]]}` : days.join(', ') || 'no days';
  return `${row.window} · ${hours} h · ${dayText} · ${row.cores || 2} cores`;
}

export function quietScheduleSummaries(machine) {
  return effective(machine).schedules.map(quietScheduleSummary);
}

export function nextQuietWindow(machine, now = new Date()) {
  const setting = effective(machine);
  if (!setting.schedules?.some(row => row.days?.length && readWindow(row.window)?.[0] !== readWindow(row.window)?.[1])) return 'Off';
  const active = !!activeQuietSchedule(machine, now);
  const origin = Math.ceil(now.getTime() / 60000) * 60000;
  let first = null, second = null;
  for (let offset = 0; offset <= 8 * 24 * 60; offset++) {
    const date = new Date(origin + offset * 60000);
    const on = !!activeQuietSchedule(machine, date);
    if (!first && on !== active) first = date;
    else if (first && on === active) { second = date; break; }
  }
  const label = date => date ? new Intl.DateTimeFormat(undefined, { timeZone: setting.time_zone || undefined, dateStyle: 'medium', timeStyle: 'short' }).format(date) : 'unknown';
  return active ? `Current window ends ${label(first)}; next starts ${label(second)}` : `Next starts ${label(first)}; ends ${label(second)}`;
}

export function QuietHoursDialog({ store, dialog }) {
  const machine = store.quietMachine.value;
  const first = useRef(null);
  useLayoutEffect(() => {
    const closed = () => { if (!dialog.open) store.quietMachine.value = null; };
    dialog.addEventListener('close', closed);
    return () => dialog.removeEventListener('close', closed);
  }, [dialog, store]);
  useLayoutEffect(() => {
    if (machine && !dialog.open) { dialog.showModal(); first.current?.focus(); }
    else if (!machine && dialog.open) dialog.close();
  }, [machine, dialog]);
  const next = useMemo(() => machine ? nextQuietWindow(machine) : '', [machine]);
  if (!machine) return null;
  return html`<h2 id="machine-quiet-title">Quiet hours · ${machine.name}</h2>
    <form onSubmit=${event => { event.preventDefault(); store.saveQuiet(); }}>
      <p>Add schedules for this machine. Active schedules run one test at a time; the lowest overlapping core limit wins. Weekday subsets, custom core limits or multiple schedules need a checkout with the current scripts/test-lock.sh.</p>
      <label>Time zone (IANA name)<input ref=${first} class="settings-text-input machine-quiet-zone" value=${store.quietZone.value} placeholder="Europe/Prague" required onInput=${event => store.quietZone.value = event.currentTarget.value} /></label>
      <div class="machine-quiet-rows">${store.quietSchedules.value.map((row, index) => html`<fieldset class="machine-quiet-row" key=${index}>
        <legend>Schedule ${index + 1}</legend>
        <div class="machine-quiet-days" role="group" aria-label=${`Days for schedule ${index + 1}`}>
          ${DAYS.map(day => html`<label key=${day}><input type="checkbox" checked=${row.days.includes(day)} onChange=${event => store.toggleQuietDay(index, day, event.currentTarget.checked)} />${day}</label>`)}
        </div>
        <div class="machine-quiet-fields">
          <label>Start<input type="time" required value=${row.window.split('-')[0] || ''} onInput=${event => store.updateQuietTime(index, 0, event.currentTarget.value)} /></label>
          <label>End<input type="time" required value=${row.window.split('-')[1] || ''} onInput=${event => store.updateQuietTime(index, 1, event.currentTarget.value)} /></label>
          <label>Cores<input type="number" min="1" step="1" required value=${row.cores} onInput=${event => store.updateQuiet(index, { cores: Number(event.currentTarget.value) })} /></label>
        </div>
        <p class="settings-desc machine-quiet-summary">${quietScheduleSummary(row)}</p>
        <button type="button" class="btn machine-quiet-remove" aria-label=${`Remove schedule ${index + 1}`} onClick=${() => store.removeQuiet(index)}>Remove</button>
      </fieldset>`)}</div>
      <button type="button" class="btn machine-quiet-add" onClick=${() => store.addQuiet()}>Add schedule</button>
      <p class="settings-desc machine-quiet-next">${next} · ${machine.effective_quiet_hours?.time_zone || machine.quiet_hours?.time_zone || 'Local time'}</p>
      ${(machine.quiet_window_override || machine.quiet_zone_override) && html`<p class="settings-desc machine-quiet-override">The supervisor's environment overrides ${[machine.quiet_window_override && 'the schedules', machine.quiet_zone_override && 'the time zone'].filter(Boolean).join(' and ')}.</p>`}
      <p class="error" role="alert">${store.quietError.value}</p>
      <div class="dialog-actions"><button type="button" class="btn" onClick=${() => store.closeQuiet()}>Cancel</button><button type="submit" class="btn btn-primary" disabled=${store.quietBusy.value}>Save quiet hours</button></div>
    </form>`;
}
