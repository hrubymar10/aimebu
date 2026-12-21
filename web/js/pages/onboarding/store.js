import { batch, signal } from '../../ui.js';
import { currentUser } from '../../api.js';
import { ONBOARDING_STEP_KEY, savePreference, savedPreference } from '../../preferences.js';
import { HARNESS_MISSING, NO_MODEL_NOTE, checkProject, harnessStatusText, howView } from './model.js';
import { captureError } from '../../telemetry.js';

// The first-run onboarding: Create your first project, the Harnesses step, and How aimebu works. Every answer is checked against `ticket`:
// show(), close(), opening or leaving the Harnesses step, and destroy() start a new one, so a creation, a readiness poll, an addition or a
// skip that answers late changes nothing. The host does the effects that leave this page (creating, spawning, recording a skip).
export class OnboardingStore {
  constructor({ create, spawn, harnessReady = async () => true, canSetUp = () => true, onSkip = () => {}, onReady = () => {}, confirm, pollMs = 2000 }) {
    Object.assign(this, { create, spawn, harnessReady, canSetUp, onSkip, onReady, confirm, pollMs });
    this.open = signal(false);
    this.step = signal('project');
    this.error = signal('');
    this.creating = signal(false);
    this.harnessStatus = signal('');
    this.continueDisabled = signal(true);
    this.how = signal({ spawnHidden: true, setupHidden: true, noteHidden: true, noteText: '' });
    this.focus = signal({ n: 0, target: '' });
    this.resetTick = signal(0);
    // 'first': the step after creating the first project (Spawn follows). 'harness-only': opened on its own, for an import that left no
    // harness: there is no new room to spawn into, so both buttons just close it.
    this.mode = 'first';
    this.ticket = 0; this.alive = true; this.watch = null; this.adding = 0; this.harnessNote = ''; this.lastReady = undefined;
    this.harnesses = null; this.flush = () => {};
  }

  current(ticket) { return this.alive && ticket === this.ticket; }

  set(change) { batch(change); this.flush(); }

  focusOn(target) { this.focus.value = { n: this.focus.value.n + 1, target }; }

  // Stops the readiness poll and invalidates what is still waiting; answers the new ticket.
  stopWatching() { clearInterval(this.watch); this.watch = null; this.creating.value = false; return ++this.ticket; }

  // The wizard's step is kept on the server (an onboarding_step preference) and in the cache, so a reload resumes where it was.
  // Closing clears it: the next first-run opens at its first step again.
  remember(step) {
    const user = currentUser;
    if (!user) return;
    try { localStorage.setItem(ONBOARDING_STEP_KEY(user), step); } catch { /* private browsing: the server copy still applies */ }
    savePreference('onboarding_step', step);
  }

  savedStep() {
    const user = currentUser;
    if (!user) return '';
    return savedPreference('onboarding_step', user);
  }

  // true or false; null when the check itself failed, which is neither a reason to offer Spawn nor to record a skip.
  async check() {
    try { return !!(await this.harnessReady()); } catch { return null; }
  }

  status(ready, ticked = this.harnesses.tickedCount()) {
    return harnessStatusText({ ready, unknown: ready === null, ticked, note: this.harnessNote });
  }

  show() {
    this.stopWatching(); this.mode = 'first';
    const saved = this.savedStep(), how = saved === 'how';
    this.set(() => {
      this.error.value = ''; this.resetTick.value++; this.open.value = true;
      if (saved === 'harnesses') return;
      this.step.value = how ? 'how' : 'project';
      this.focusOn(how ? 'done' : 'name');
    });
    if (saved === 'harnesses') { void this.showHarnesses('first'); return; }
    if (how) { void this.offerSpawn(undefined, this.ticket); return; }
    this.remember('project');
  }

  close() { this.stopWatching(); this.set(() => { this.open.value = false; }); this.harnesses.clear(); this.remember(''); }

  // The Harnesses step: the Settings → Harnesses & models component itself, and Continue once a harness with a model exists. It checks that every
  // couple of seconds while it is shown, since the component saves on its own.
  async showHarnesses(mode = this.mode) {
    this.stopWatching();
    const ticket = this.ticket;
    this.mode = mode; this.harnessNote = '';
    if (this.mode === 'first') this.remember('harnesses');
    this.set(() => { this.open.value = true; this.step.value = 'harnesses'; this.continueDisabled.value = true; this.harnessStatus.value = HARNESS_MISSING; this.focusOn('harnesses'); });
    await this.harnesses.open();
    if (!this.current(ticket)) return;
    await this.checkHarness();
    if (!this.current(ticket)) return;
    this.watch = setInterval(() => void this.checkHarness(), this.pollMs);
  }

  // Continue is possible with a harness ready, or with some detected harness ticked (Continue adds it). `quick` skips the server
  // question: ticking a box only changes the count, so the answer last given still holds. While Continue is adding harnesses
  // (`adding`, owned by the ticket of the step it started in), nothing here may re-enable it or rewrite its status: the poll could otherwise let a
  // second click add them again. A step opened afterwards is independent of an older add, and the older one cannot unlock or advance it.
  async checkHarness(quick = false) {
    if (this.adding === this.ticket) return;
    const ticket = this.ticket;
    let ready = this.lastReady;
    if (!quick) {
      ready = await this.check();
      if (!this.current(ticket)) return;
      if (ready !== null) this.lastReady = ready;
    }
    if (this.step.value !== 'harnesses' || this.adding === this.ticket) return;
    const ticked = this.harnesses.tickedCount();
    this.set(() => {
      this.continueDisabled.value = ready !== true && !ticked;
      this.harnessStatus.value = this.status(ready, ticked);
    });
    if (ready === true && !quick) this.onReady();
  }

  // Continue adds the ticked harnesses (with their models) first, then goes on once one can start an agent. It is one run at a time.
  async continueHarnesses() {
    if (this.continueDisabled.value) return;
    const ticket = this.ticket;
    this.adding = ticket; this.harnessNote = '';
    this.set(() => { this.continueDisabled.value = true; });
    let proceed = false;
    try {
      if (this.harnesses.tickedCount()) {
        const added = await this.harnesses.addTicked();
        if (!this.current(ticket)) return;
        if (!added) { this.harnessNote = ''; return; }
        let ready = await this.check();
        if (!this.current(ticket)) return;
        if (ready !== null) this.lastReady = ready;
        if (ready === false) { this.harnessNote = NO_MODEL_NOTE; return; }
        if (ready === null) { this.set(() => { this.harnessStatus.value = this.status(null); }); return; }
      }
      // Whether Continue added harnesses or one was already ready (set up by hand, or reported by the poll), what there is is shown, with its models and
      // the role defaults, before the step is left: going on at once, or closing, looks like a failure.
      clearInterval(this.watch); this.watch = null;
      this.set(() => { this.step.value = 'result'; this.harnessStatus.value = ''; this.continueDisabled.value = false; this.focusOn('harnesses'); });
      this.harnesses.showResult?.(true);
      proceed = true;
      return;
    } finally {
      if (this.adding === ticket) this.adding = 0;
      // The status and the button follow what is true now, with the note kept until the person does something about it.
      if (!proceed && this.current(ticket) && this.step.value === 'harnesses') await this.checkHarness();
    }
  }

  // Continue on the result step: check again before going on, since the harness may have been removed while the result was open.
  async finishResult() {
    if (this.step.value !== 'result') return;
    await this.leaveHarnesses(null);
  }

  async skipHarnesses() {
    const ticket = this.ticket;
    if (!await this.confirm('Skip harness setup? Agents need a harness with a model to run on. You can set one up later in Settings → Harnesses & models.', { title: 'Skip harness setup', confirm: 'Skip for now' })) return;
    if (this.current(ticket)) await this.leaveHarnesses(false, true);
  }

  async leaveHarnesses(ready, intentionalSkip = false) {
    const ticket = this.stopWatching();
    this.harnesses.clear(); this.harnesses.showResult?.(false); this.harnessNote = '';
    // A harness may have become ready (or gone) while this step was open (it saves on its own): look again before calling this a skip, so a
    // person who set one up is neither recorded as having skipped nor told to set one up first. A failed check is unknown, not unavailable.
    if (ready !== true) { ready = await this.check(); if (!this.current(ticket)) return; }
    // Skipping the step is remembered by the app (on the person's account), so it is not offered again until a harness exists. Only an
    // intentional skip with confirmed unavailability is recorded: a failed check or Continue on the result is not a decision to skip.
    if (intentionalSkip && ready === false) {
      try { await this.onSkip(this.mode); } catch (error) { captureError(error, 'onboarding.skip'); /* the offer may come back on the next sign-in */ }
      if (!this.current(ticket)) return;
    }
    if (this.mode === 'harness-only') { this.close(); return; }
    this.set(() => { this.step.value = 'how'; this.focusOn('done'); }); // until offerSpawn knows which button leads, focus stays on one that is there
    this.remember('how');
    await this.offerSpawn(ready, ticket);
  }

  // The last step offers to spawn only when something can be spawned. `known` is true/false from a check just made, null when that check
  // failed, or undefined to ask now: a failed check offers neither a Spawn nor claims there is no harness, and leaves the setup path.
  async offerSpawn(known, ticket) {
    const ready = known === undefined ? await this.check() : known;
    if (known === undefined && !this.current(ticket)) return;
    const view = howView(ready, this.canSetUp());
    this.set(() => { this.how.value = view; this.focusOn(view.focus); });
  }

  async submit(name, folder) {
    if (this.creating.value) return;
    const checked = checkProject(name, folder);
    this.set(() => { this.error.value = checked.error; if (checked.error) this.focusOn(checked.focus); });
    if (checked.error) return;
    const ticket = this.ticket;
    this.set(() => { this.creating.value = true; });
    try {
      await this.create({ name: checked.name, folder: checked.folder });
      if (!this.current(ticket)) return;
      const ready = await this.check();
      if (!this.current(ticket)) return;
      if (ready !== true && this.canSetUp()) await this.showHarnesses('first');
      else { this.set(() => { this.step.value = 'how'; this.focusOn('done'); }); this.remember('how'); await this.offerSpawn(ready === false ? undefined : ready, ticket); }
    } catch (error) { if (this.current(ticket)) this.set(() => { this.error.value = error.message; }); }
    finally { if (this.current(ticket)) this.set(() => { this.creating.value = false; }); }
  }

  spawnNow() { this.close(); this.spawn(); }

  destroy() { this.alive = false; this.stopWatching(); }
}
