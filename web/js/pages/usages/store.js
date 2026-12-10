import { signal, batch } from '../../ui.js';
import { tokenStatesPending, flowExpired, pollDelay } from './model.js';
import { captureError } from '../../telemetry.js';

const sleep = ms => new Promise(resolve => setTimeout(resolve, ms));

// What the Usages page shows and does. The shell, the event stream and the page's two Preact trees (the account switcher above the
// automatic-switching blocks, and the provider list below them) all reach it, so it is an object of signals made once per page, not a hook.
// A read carries a generation: only the latest answer draws.
export class UsagesStore {
  constructor({ source, section, isOpen, isShown, afterLoad = async () => {} }) {
    this.source = source;
    this.section = section;
    this.isOpen = isOpen;
    this.isShown = isShown;
    this.afterLoad = afterLoad;
    // Only the owner has the switcher and what it holds; an admin reads the limits alone (the server answers it a view without account names).
    this.owner = signal(false);
    this.usage = signal(null);
    // The last refused profile removal, by `tool/name`: its reason shows on that profile's row until the next try.
    this.removeFailed = signal({});
    this.switcher = signal(null);
    this.error = signal('');
    this.flow = signal(null);
    // Counts the answers that were drawn: the forms rebuild from the server's values each time, as a page redraw always did.
    this.revision = signal(0);
    // A choice made in a provider's setup form and not saved yet (the Ollama mode, the Copilot host). The forms rebuild on every read, and
    // a read can come between choosing and saving (a push, another provider's save): the rebuilt form starts from the draft, not the stored
    // value. A save that goes through, a clear, or a sign-out drops it.
    this.drafts = {};
    this.generation = 0;
    this.flowToken = 0;
    this.pushLoading = false;
    this.pushDirty = false;
    this.alive = true;
  }

  async load() {
    if (!this.alive) return;
    const ticket = ++this.generation;
    const [usage, state] = await Promise.all([this.source.list(), this.owner.peek() ? this.source.switcher() : null]);
    if (!this.alive || ticket !== this.generation) return;
    batch(() => { this.usage.value = usage; this.switcher.value = state; this.revision.value++; });
    await this.afterLoad(state);
  }

  setError(text) { this.error.value = text; }

  // Nothing of the owner's snapshot (e-mails, alerts, profiles) stays for whoever signs in next on this tab, or for an owner who became an admin.
  forget() { this.generation++; this.drafts = {}; batch(() => { this.usage.value = null; this.switcher.value = null; this.error.value = ''; this.flow.value = null; this.revision.value++; }); }

  async mutate(action, failed) {
    this.error.value = '';
    try {
      await action();
      if (this.alive) await this.load();
    } catch (failure) { if (this.alive) this.error.value = failure.message || failed; }
  }
  async removeProfile(tool, name) {
    this.removeFailed.value = {};
    try { await this.source.remove(tool, name); } catch (failure) { if (this.alive) this.removeFailed.value = { [`${tool}/${name}`]: failure.message }; return; }
    if (this.alive) await this.load();
  }
  mutateSwitcher(action) { return this.mutate(action, 'Account switch failed'); }
  mutateUsage(action) { return this.mutate(action, 'Usage settings could not be saved'); }

  async startCopilot(host) {
    this.error.value = '';
    try {
      const flow = await this.source.copilotStart(host);
      if (!this.alive) return;
      this.flowToken++;
      this.flow.value = flow;
      await this.load();
      this.pollCopilot();
    } catch (failure) { if (this.alive) this.error.value = failure.message || 'GitHub sign-in could not start'; }
  }

  async pollCopilot() {
    const flow = this.flow.peek(), token = this.flowToken;
    if (!this.alive || !flow || flowExpired(flow)) return;
    try {
      const result = await this.source.copilotPoll(flow.flow_id);
      if (!this.alive || token !== this.flowToken) return;
      if (result.status === 'success') { this.flowToken++; this.flow.value = null; delete this.drafts.copilotHost; await this.load(); return; }
      this.flow.value = { ...flow, status: result.status };
      if (result.status === 'denied' || result.status === 'expired') { await this.load(); return; }
      this.pollTimer = setTimeout(() => { if (this.alive && token === this.flowToken) this.pollCopilot(); }, pollDelay(result, flow) * 1000);
    } catch (failure) { if (this.alive) this.error.value = failure.message || 'GitHub sign-in polling failed'; }
  }

  // The server converts the logins in the background and answers "pending": read again until it settles, as long as Settings is open.
  async saveTokenAutoRefresh(value) {
    this.error.value = '';
    try {
      await this.source.settings({ token_auto_refresh: value });
      if (!this.alive) return;
      await this.load();
      for (let attempt = 0; attempt < 120 && tokenStatesPending(this.usage.peek()); attempt++) {
        await sleep(500);
        if (!this.alive || !this.isOpen()) return;
        await this.load();
      }
    } catch (failure) {
      if (!this.alive) return;
      this.error.value = failure.message || `Could not ${value ? 'enable' : 'disable'} token auto-refresh`;
      await this.load().catch(() => {});
    }
  }

  // A push from the event stream reloads the open page in place. One that cannot be applied right away (a read is running, or a field
  // in the page has focus and a redraw would drop what is being typed) is remembered and applied once the read finishes or focus leaves.
  async changed() {
    if (!this.alive || !this.isShown()) return;
    if (this.pushLoading) { this.pushDirty = true; return; }
    const focused = document.activeElement;
    if (focused && this.section.contains(focused) && focused.matches('input, select, textarea')) {
      this.pushDirty = true;
      if (!this.focusWatch) {
        this.focusWatch = () => { if (this.pushDirty) setTimeout(() => { if (this.pushDirty) this.changed(); }, 0); }; // focusout fires before the next element takes focus
        this.section.addEventListener('focusout', this.focusWatch);
      }
      return;
    }
    this.pushDirty = false;
    this.pushLoading = true;
    try { await this.load(); } catch (error) { captureError(error, 'usages.load'); /* the next push or open reads again */ } finally {
      this.pushLoading = false;
      if (this.pushDirty) this.changed();
    }
  }

  destroy() {
    this.alive = false;
    clearTimeout(this.pollTimer);
    if (this.focusWatch) this.section.removeEventListener('focusout', this.focusWatch);
  }
}
