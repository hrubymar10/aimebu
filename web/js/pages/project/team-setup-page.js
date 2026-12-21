import { html, useEffect, useRef, useState } from '../../ui.js';
import { request } from '../../api.js';
import { uuid } from '../../uuid.js';
import { SpawnDefaults } from '../../components/spawn-defaults.js';
import { modelChoiceForMachine } from '../../model-choice.js';
import { TeamFlowCards, TeamFlowPreview } from './team-flow-page.js';
import {
  projectPath, cleanTarget, roleLabel, flowLetter, loadChoices, initialTarget, initialDefaults, describeTarget,
  TargetPicker, DispatcherCard, DispatcherAddButton, StatusBanner, RecommendedModels, KeptAgent, MigrationSummary, MigrationProgress, isModelChange, MIGRATION_TERMINAL, activeAgents, StoppedLine, interruptAgent, dismissMigration, ReviewerTradeoff,
} from './team-wizard-parts.js';
import { ROLE_DEFAULTS_CHANGED } from '../../role-defaults.js';
import { captureError } from '../../telemetry.js';
import { OFFERED_ROLES, LegacyOffer, legacyOptions, legacyTarget, withLegacy, legacyBlocked } from './legacy-offer.js';

const SECOND_ROLES = { 'leader-dispatcher': ['dispatcher', 'Dispatcher'], 'leader-advisor': ['advisor', 'Advisor'], 'leader-advisor-dispatcher': ['dispatcher', 'Dispatcher', 'advisor', 'Advisor'] };
const secondRoleOf = key => (SECOND_ROLES[key] || []).filter((_, index) => index % 2 === 0);
const secondLabelsOf = key => (SECOND_ROLES[key] || []).filter((_, index) => index % 2 === 1);
const CORE = ['leader', 'worker', 'reviewer'];
const TERMINAL = MIGRATION_TERMINAL;

function Summary({ body, flowLabel, preview, options, selectedRemovals, onToggleRemoval }) {
  const describe = target => `${target?.resume_legacy ? `${target.resume_legacy} (continues its v1 session) · ` : target?.name ? `${target.name} · ` : ''}${describeTarget(options, target)}`;
  return html`<div class="team-setup-summary">
    <p><strong>Team flow:</strong> ${flowLabel}</p>
    <p><strong>Leader:</strong> ${describe(body.leader)}</p>
    ${(body.dispatchers || (body.dispatcher ? [{ ...body.dispatcher, track: 'routing' }] : [])).map(item => html`<p key=${item.track || 'routing'}><strong>Dispatcher${item.track && item.track !== 'routing' ? ` (${item.track})` : ''}:</strong> ${describe(item)}</p>`)}
    ${body.advisor && html`<p><strong>Advisor:</strong> ${describe(body.advisor)}</p>`}
    <p><strong>Worker defaults:</strong> ${body.role_defaults.worker.default_agents.length} choice(s)</p>
    ${body.role_defaults.reviewer && html`<p><strong>Reviewer defaults:</strong> ${body.role_defaults.reviewer.default_agents.length} choice(s)</p>`}
    <p><strong>Project:</strong> ${body.settings.worktree_mode === 'auto' ? 'Separate task worktrees' : 'Shared folder'} · Memory ${body.settings.memory_enabled ? 'on' : 'off'} · Up to ${body.settings.max_live_agents} agents</p>
    ${preview?.created_rooms?.length > 0 && html`<p><strong>Rooms to create:</strong> ${preview.created_rooms.map(room => room.title || room.key || room).join(', ')}</p>`}
    ${preview?.conflicts?.length > 0 && html`<div class="team-flow-change-group"><strong>Agents needing action</strong><ul>${preview.conflicts.map(item => html`<li key=${`${item.agent_id}:${item.room_id}`}><label class="team-flow-removal"><input type="checkbox" checked=${selectedRemovals.some(selected => selected.agent_id === item.agent_id && selected.room_id === item.room_id)} onChange=${event => onToggleRemoval(item, event.currentTarget.checked)} />Remove ${item.slug || item.agent_id} (${item.role_label || item.role_key || 'agent'}) from ${item.room_title || 'this room'} when applying</label></li>`)}</ul></div>`}
  </div>`;
}

// The home room shows the wizard until a flow is chosen (or a migrated project keeps its custom setup).
export function TeamSetupPage({ flow, canEditProject, projectForID, onRetry }) {
  const state = flow.state.value;
  if (!state && flow.loading.value) return html`<section class="team-flow-home-card" role="status">Loading team flows…</section>`;
  if (!state && flow.error.value) return html`<section class="team-flow-home-card"><p class="error" role="alert">Could not load team flows: ${flow.error.value}</p><button type="button" class="btn" onClick=${onRetry}>Retry</button></section>`;
  if (!state || !state.review_pending && state.key) return null;
  return html`<${TeamWizard} flow=${flow} canEdit=${canEditProject(flow.projectID)} project=${projectForID(flow.projectID)} />`;
}

// One wizard for both jobs. Setup (a project with no flow yet) starts a fresh team; a switch (the project already has a flow) keeps
// the leader, adds or hands off the other core roles, and asks the server for a plan before it changes anything.
export function TeamWizard({ flow, canEdit, project, embedded = false, onClose = () => {}, onBackground = null }) {
  const state = flow.state.value, templates = flow.templates.value, selected = flow.selected.value;
  // The store is emptied while another project loads and this component may render once more before its parent removes it, so state can be null.
  const setupMode = !state?.key;
  const [step, setStep] = useState(1), [choices, setChoices] = useState(null), [loadError, setLoadError] = useState('');
  const [leader, setLeader] = useState(null), [dispatcher, setDispatcher] = useState(null), [advisor, setAdvisor] = useState(null);
  const [dispatcherTrack, setDispatcherTrack] = useState('routing'), [dispatcherExtras, setDispatcherExtras] = useState([]);
  const dispatcherExtraSeq = useRef(0);
  const [worker, setWorker] = useState(null), [reviewer, setReviewer] = useState(null);
  // null: not asked for yet; '' is a name the person cleared (the server then picks one).
  const [names, setNames] = useState({}), [nameBusy, setNameBusy] = useState({}), [nameErrors, setNameErrors] = useState({}), nameRequests = useRef({});
  // The freshest names for code that runs after an await (the suggestion chain below): a render
  // closure can be a step behind the answers that have already been applied.
  const namesRef = useRef(names);
  namesRef.current = names;
  const nameInFlight = useRef({});
  // The names the extra dispatcher cards already show (typed or suggested), by extra id, and the chain the extras' name requests run
  // on: the chain serializes those requests, so a later extra waits for every earlier one and, its answer applied, reads the names
  // that have settled by then — one `exclude` value cannot name several, so the request names them all (the endpoint takes repeated
  // `exclude` values). Without the chain a second extra added in a row excluded only the first dispatcher and could be suggested the
  // first extra's name, or one the first extra's still-in-flight suggestion was about to apply.
  const extraNames = useRef({}), extraNameChain = useRef(Promise.resolve());
  const [settings, setSettings] = useState({ worktree_mode: 'auto', memory_enabled: false, max_live_agents: 10, reviewer_agents: 'inherit', reviewer_agents_global_enabled: true });
  const [preview, setPreview] = useState(null), [busy, setBusy] = useState(false), [error, setError] = useState('');
  const [plan, setPlan] = useState(null), [changes, setChanges] = useState({}), [recommended, setRecommended] = useState([]);
  const [migration, setMigration] = useState(null), [cancelling, setCancelling] = useState(false), [interrupting, setInterrupting] = useState(false);
  // The v1 agents that held a core role and are not started yet, by role; what the person picked for the role ('new' or a v1 id; nothing yet means the first); whether v1 no longer runs it.
  const [legacy, setLegacy] = useState({}), [legacyPick, setLegacyPick] = useState({}), [legacyConfirmed, setLegacyConfirmed] = useState({});
  const commitKey = useRef(''), generation = useRef(0), settingsTouched = useRef(false);
  // Which drafts the person has edited: a role-defaults change that arrives while the wizard is open (the instance pools were set in
  // Settings, say) refreshes only the untouched ones, so an edit is never overwritten (the flow screen reads the current pools live).
  const draftsTouched = useRef({});
  const reviewerAgentsLoaded = useRef(false), reviewerAgentsTouched = useRef(false);
  useEffect(() => {
    const id = flow.projectID, turn = ++generation.current;
    draftsTouched.current = {};
    setStep(1); setChoices(null); setLeader(null); setDispatcher(null); setAdvisor(null); setDispatcherTrack('routing'); setDispatcherExtras([]); setNames({}); setNameBusy({}); setNameErrors({}); nameRequests.current = {}; extraNames.current = {}; setWorker(null); setReviewer(null);
    setSettings({ worktree_mode: 'auto', memory_enabled: false, max_live_agents: 10, reviewer_agents: 'inherit', reviewer_agents_global_enabled: true });
    setLoadError(''); setPreview(null); setBusy(false); setError(''); commitKey.current = ''; settingsTouched.current = false; reviewerAgentsLoaded.current = false; reviewerAgentsTouched.current = false;
    setPlan(null); setChanges({}); setMigration(null); setCancelling(false); setLegacy({}); setLegacyPick({}); setLegacyConfirmed({});
    // The role pools changed elsewhere (Settings saved them): refresh the drafts the person has not touched, live.
    const onDefaultsChanged = () => {
      if (turn !== generation.current || !id) return;
      loadChoices(id).then(result => {
        if (turn !== generation.current) return;
        setChoices(result);
        if (!draftsTouched.current.leader) setLeader(initialTarget(result.options, result.defaults, 'leader'));
        if (!draftsTouched.current.dispatcher) setDispatcher(initialTarget(result.options, result.defaults, 'dispatcher'));
        if (!draftsTouched.current.advisor) setAdvisor(initialTarget(result.options, result.defaults, 'advisor'));
        if (!draftsTouched.current.worker) setWorker(initialDefaults(result.options, result.defaults, 'worker'));
        if (!draftsTouched.current.reviewer) setReviewer(initialDefaults(result.options, result.defaults, 'reviewer'));
      }, () => {});
    };
    window.addEventListener(ROLE_DEFAULTS_CHANGED, onDefaultsChanged);
    if (!id) return () => window.removeEventListener(ROLE_DEFAULTS_CHANGED, onDefaultsChanged);
    request(`${projectPath(id)}/settings`).then(answer => {
      if (turn !== generation.current || !answer?.reviewer_agents) return;
      reviewerAgentsLoaded.current = true;
      if (!reviewerAgentsTouched.current) setSettings(previous => ({ ...previous, reviewer_agents: answer.reviewer_agents, reviewer_agents_global_enabled: answer.reviewer_agents_global_enabled !== false }));
    }, () => {});
    // Only an owner or operator may start a v1 agent; the others are not offered one (and the server would refuse the list).
    if (canEdit) for (const role of OFFERED_ROLES) request(`${projectPath(id)}/legacy-agents?role=${role}`).then(answer => {
      if (turn === generation.current && answer?.agents?.length) setLegacy(old => ({ ...old, [role]: answer.agents }));
    }, () => {});
    Promise.resolve(flow.source.recommendedModels?.()).then(answer => { if (turn === generation.current) setRecommended(Array.isArray(answer?.rows) ? answer.rows : []); }, () => {});
    // A change already under way keeps its progress on screen, whoever started it.
    if (state?.key && canEdit) Promise.resolve(flow.source.migration?.(id)).then(answer => {
      const running = answer?.migration || answer;
      if (turn === generation.current && running?.id && !TERMINAL.includes(running.state)) setMigration(running);
    }, () => {});
    loadChoices(id).then(result => {
      if (turn !== generation.current) return;
      setChoices(result);
      setLeader(initialTarget(result.options, result.defaults, 'leader'));
      setDispatcher(initialTarget(result.options, result.defaults, 'dispatcher'));
      setAdvisor(initialTarget(result.options, result.defaults, 'advisor'));
      setWorker(initialDefaults(result.options, result.defaults, 'worker'));
      setReviewer(initialDefaults(result.options, result.defaults, 'reviewer'));
      const key = flow.selected.peek(), current = flow.state.peek();
      // The store may have been reset (another project opened) while the choices loaded, which leaves no flow state to preview against.
      if (current && !current.key && key !== 'custom' && result.options.length) {
        request(`${projectPath(id)}/team-setup/preview`, { method: 'POST', body: {
          flow_key: key, flow_rev: current.rev,
          leader: initialTarget(result.options, result.defaults, 'leader'),
          ...(secondRoleOf(key).includes('dispatcher') ? { dispatcher: initialTarget(result.options, result.defaults, 'dispatcher') } : {}),
          ...(secondRoleOf(key).includes('advisor') ? { advisor: initialTarget(result.options, result.defaults, 'advisor') } : {}),
          role_defaults: {
            worker: { default_agents: initialDefaults(result.options, result.defaults, 'worker').items, pick_mode: initialDefaults(result.options, result.defaults, 'worker').mode },
          },
        } }).then(answer => {
          if (turn !== generation.current || !answer.settings) return;
          if (answer.settings.reviewer_agents) reviewerAgentsLoaded.current = true;
          if (!settingsTouched.current) setSettings(previous => ({ ...previous, ...answer.settings }));
          else if (!reviewerAgentsTouched.current && answer.settings.reviewer_agents) setSettings(previous => ({ ...previous, reviewer_agents: answer.settings.reviewer_agents, reviewer_agents_global_enabled: answer.settings.reviewer_agents_global_enabled !== false }));
        }, () => {});
      }
    }, failure => { if (turn === generation.current) setLoadError(failure.message); });
    return () => { window.removeEventListener(ROLE_DEFAULTS_CHANGED, onDefaultsChanged); generation.current++; };
  }, [flow.projectID]);
  // Following a running change: ask for its progress until it ends; a finished change reloads the flow, a cancelled or failed one stays on screen.
  useEffect(() => {
    if (!migration?.id || TERMINAL.includes(migration.state)) return undefined;
    const id = flow.projectID, turn = generation.current;
    const timer = setInterval(async () => {
      try {
        const answer = await flow.source.migration(id), latest = answer?.migration || answer;
        if (turn !== generation.current || !latest?.id) return;
        setMigration(latest);
      } catch (error) { captureError(error, 'team-setup.poll'); /* the next poll tries again */ }
    }, 2000);
    return () => clearInterval(timer);
  }, [migration?.id, migration?.state]);
  const roleEntries = plan?.roles || [];
  const entryOf = role => roleEntries.find(item => item.role_key === role);
  const secondRoles = roleEntries.filter(item => !CORE.includes(item.role_key));
  const setupSeconds = secondLabelsOf(selected);
  const reviewersEnabled = settings.reviewer_agents === 'on' || (settings.reviewer_agents !== 'off' && settings.reviewer_agents_global_enabled !== false);
  const staffingStep = reviewersEnabled ? 'Workers and reviewers' : 'Workers';
  const steps = setupMode
    ? (setupSeconds.length ? ['Team flow', 'Leader', ...setupSeconds, staffingStep, 'Reviewer agents', 'Project settings', 'Summary'] : ['Team flow', 'Leader', staffingStep, 'Reviewer agents', 'Project settings', 'Summary'])
    : selected === 'custom' || !plan ? ['Team flow'] : ['Team flow', 'Leader', ...secondRoles.map(item => roleLabel(item.role_key)), staffingStep, 'Summary'];
  const stepLabel = steps[step - 1], isLast = step === steps.length && steps.length > 1;
  const roleKey = { Leader: 'leader', Dispatcher: 'dispatcher', Advisor: 'advisor' }[stepLabel] || '';
  const roleStatus = setupMode ? 'new' : entryOf(roleKey)?.status || '';
  const needsTarget = !!roleKey && roleStatus === 'new';
  // A stopped agent of a role the new flow needs is started again, with its own name, rather than a new one being created.
  const reuse = roleStatus === 'new' && !setupMode ? entryOf(roleKey)?.agents?.[0] : null;
  // A free name from the server (the same pool as Spawn), asked for when a new agent's step first opens and again by the dice. Nothing is
  // reserved, so a name taken meanwhile is refused when the team is created. A late answer for a replaced request or another project is dropped.
  const suggestName = (role, exclude) => {
    const promise = (async () => {
      const id = flow.projectID, roomID = flow.roomID, turn = generation.current, ticket = nameRequests.current[role] = (nameRequests.current[role] || 0) + 1;
      if (!roomID) return;
      setNameBusy(old => ({ ...old, [role]: true }));
      try {
        const answer = await request(`/api/rooms/${encodeURIComponent(roomID)}/agent-name${exclude ? `?exclude=${encodeURIComponent(exclude)}` : ''}`);
        if (turn === generation.current && flow.projectID === id && ticket === nameRequests.current[role] && answer.name) { setNames(old => ({ ...old, [role]: answer.name })); setNameErrors(old => ({ ...old, [role]: '' })); }
      } catch (failure) { if (turn === generation.current && ticket === nameRequests.current[role]) setNameErrors(old => ({ ...old, [role]: `Could not get a name: ${failure.message}` })); }
      finally { if (turn === generation.current && ticket === nameRequests.current[role]) setNameBusy(old => ({ ...old, [role]: false })); }
    })();
    nameInFlight.current[role] = promise;
    return promise;
  };
  const typeName = (role, value) => { nameRequests.current[role] = (nameRequests.current[role] || 0) + 1; setNames(old => ({ ...old, [role]: value })); setNameErrors(old => ({ ...old, [role]: '' })); setNameBusy(old => ({ ...old, [role]: false })); };
  // The dice asks for another free name. Under load the role's own suggestion — and, for a
  // non-leader role, the leader's it chains on — can still be in flight when the dice is clicked,
  // and the render closure's names are a step behind, so the reroll used to go out without an
  // exclude and could be suggested a name another role already got. It waits for the in-flight
  // suggestion to settle first and reads the freshest names instead.
  const diceName = async role => {
    const projectID = flow.projectID, turn = generation.current;
    await Promise.resolve(nameInFlight.current[role]);
    if (turn !== generation.current || flow.projectID !== projectID) return;
    await Promise.resolve(nameInFlight.current.leader);
    if (turn !== generation.current || flow.projectID !== projectID) return;
    // The waits above can resume in the gap between the role's own suggestion starting and its
    // name being applied (the click can land before the step registered its chain, and the
    // leader's wait releases as the suggestion starts): if the name still has not landed, wait
    // for the suggestion that is in flight now, or the exclude falls back and races it.
    if (namesRef.current[role] == null) {
      await Promise.resolve(nameInFlight.current[role]);
      if (turn !== generation.current || flow.projectID !== projectID) return;
    }
    void suggestName(role, namesRef.current[role] || namesRef.current.leader || '');
  };
  // A role that is new asks for a free name when its step first opens and again by the dice. A
  // non-leader role waits for the leader's own suggestion to settle first: the steps' effects can
  // flush in one batch under load, and asking before the leader's answer has been applied sends no
  // exclude, so two roles could be suggested the same name.
  useEffect(() => {
    if (needsTarget && !reuse && choices && names[roleKey] == null) {
      if (roleKey === 'leader') { void suggestName('leader', ''); return undefined; }
      const role = roleKey;
      let live = true;
      // The whole chain is registered now, before the leader's suggestion has settled, so the dice
      // and the extra dispatcher's filter can await it and never miss the in-flight request.
      nameInFlight.current[role] = Promise.resolve(nameInFlight.current.leader).then(() => {
        if (live && namesRef.current[role] == null) return suggestName(role, namesRef.current.leader || '');
      });
      return () => { live = false; };
    }
    return undefined;
  }, [roleKey, needsTarget, choices]);
  const options = choices?.options || [];
  const setters = { leader: setLeader, dispatcher: setDispatcher, advisor: setAdvisor };
  const candidatesOf = role => (needsTarget && roleKey === role && !reuse && legacy[role]) || [];
  const pickOf = role => legacyPick[role] ?? candidatesOf(role)[0]?.legacy_id;
  const continuing = role => candidatesOf(role).find(item => item.legacy_id === pickOf(role));
  // The offer starts on continuing the v1 agent, with the choice a session it can be continued with.
  useEffect(() => {
    for (const role of OFFERED_ROLES) {
      const first = legacy[role]?.[0];
      if (!first || legacyPick[role] !== undefined || !options.length) continue;
      setLegacyPick(old => ({ ...old, [role]: first.legacy_id }));
      setters[role](current => legacyTarget(options, first, current) || current);
    }
  }, [legacy, choices]);
  const pickLegacy = (role, value) => {
    setLegacyPick(old => ({ ...old, [role]: value }));
    const candidate = legacy[role]?.find(item => item.legacy_id === value);
    if (candidate) setters[role](current => legacyTarget(options, candidate, current) || current);
  };
  const usedDispatcherTracks = () => new Set([
    dispatcherTrack,
    ...dispatcherExtras.map(item => item.track),
    ...(plan?.roles || []).filter(role => role.role_key === 'dispatcher').flatMap(role => (role.agents || []).map(item => item.track).filter(Boolean)),
  ]);
  const nextDispatcherTrack = () => {
    const used = usedDispatcherTracks();
    if (!used.has('routing-2')) return 'routing-2';
    for (let n = 3; n < 100; n++) if (!used.has(`routing-${n}`)) return `routing-${n}`;
    return 'routing-2';
  };
  const updateDispatcherExtra = (id, patch) => setDispatcherExtras(old => old.map(item => item.id === id ? { ...item, ...patch } : item));
  const filterExtraName = id => {
    const projectID = flow.projectID, roomID = flow.roomID, turn = generation.current;
    if (!roomID) return;
    updateDispatcherExtra(id, { nameBusy: true, nameError: '' });
    const chained = Promise.resolve(extraNameChain.current).then(async () => {
      try {
        // The dice can be clicked while the leader's or the first dispatcher's own suggestion is still
        // in flight and the render closure's names are a step behind, so wait for those requests — the
        // first dispatcher's only starts once the leader's has settled — and read the freshest names,
        // or the extra is suggested a name another role already got.
        await Promise.resolve(nameInFlight.current.leader);
        if (turn !== generation.current || flow.projectID !== projectID) return;
        await Promise.resolve(nameInFlight.current.dispatcher);
        if (turn !== generation.current || flow.projectID !== projectID) return;
        const excludes = [...new Set([namesRef.current.leader, namesRef.current.dispatcher, ...Object.values(extraNames.current)].filter(Boolean))];
        const query = excludes.map(name => `exclude=${encodeURIComponent(name)}`).join('&');
        const answer = await request(`/api/rooms/${encodeURIComponent(roomID)}/agent-name${query ? `?${query}` : ''}`);
        if (turn === generation.current && flow.projectID === projectID && answer.name) {
          extraNames.current[id] = answer.name;
          updateDispatcherExtra(id, { name: answer.name, nameBusy: false, nameError: '' });
        }
      } catch (failure) { if (turn === generation.current && flow.projectID === projectID) updateDispatcherExtra(id, { nameBusy: false, nameError: `Could not get a name: ${failure.message}` }); }
    });
    extraNameChain.current = chained;
    return chained;
  };
  const addDispatcherExtra = () => {
    const id = `x${++dispatcherExtraSeq.current}`;
    const target = initialTarget(options, choices?.defaults || [], 'dispatcher');
    setDispatcherExtras(old => [...old, { id, track: nextDispatcherTrack(), target, name: '', nameBusy: false, nameError: '' }]);
    if (options.length) void filterExtraName(id);
  };
  if (!state) return null;
  const flowLabel = (key = selected) => { const index = templates.findIndex(item => item.key === key); return index < 0 ? '' : `${flowLetter(templates, key)} · ${templates[index].label}`; };
  const minimumAgents = 1;
  const coreRoles = templates.find(item => item.key === selected)?.core_roles || [];
  const coreNames = coreRoles.map((role, index) => index ? role : role.charAt(0).toUpperCase() + role.slice(1)).join(' and ');
  const coreHint = coreNames ? `${coreNames} ${coreRoles.length === 1 ? 'is' : 'are'} not counted.` : '';
  // A role that continues a v1 agent keeps its name and carries the Spawn's v1 parameters; any other new agent is named as typed.
  const chosenLegacy = role => legacy[role]?.find(item => item.legacy_id === (legacyPick[role] ?? legacy[role][0].legacy_id));
  const named = (target, role) => {
    const candidate = target && chosenLegacy(role);
    if (candidate) return withLegacy(target, candidate, legacyConfirmed[role]);
    return target && (names[role]?.trim() ? { ...target, name: names[role].trim() } : target);
  };
  const roleTargets = { leader, dispatcher, advisor };
  const defaults = { worker: { default_agents: worker?.items || [], pick_mode: worker?.mode || 'in_turn' }, ...(reviewersEnabled ? { reviewer: { default_agents: reviewer?.items || [], pick_mode: reviewer?.mode || 'in_turn' } } : {}) };
  const removals = flow.removals.value.length ? { remove_memberships: flow.removals.value } : {};
  // Only a pick that differs from what the agent runs is a change: an opened but untouched "Change model or harness" must not become a switch the server refuses after the drain.
  const planAgents = roleEntries.flatMap(item => item.agents || []);
  const realChanges = Object.fromEntries(Object.entries(changes).filter(([id, target]) => isModelChange(planAgents.find(agent => agent.agent_id === id), target)));
  const newRoles = ['leader', 'advisor'].filter(role => entryOf(role)?.status === 'new');
  const newTargets = Object.fromEntries(newRoles.map(role => [role, entryOf(role)?.agents?.length ? roleTargets[role] : named(roleTargets[role], role)]));
  const extraDispatcherPayload = dispatcherExtras.filter(item => item.target).map(item => ({ ...(item.name?.trim() ? { ...item.target, name: item.name.trim() } : item.target), track: item.track.trim() }));
  const firstDispatcherPayload = named(dispatcher, 'dispatcher');
  const dispatcherListPayload = [{ ...firstDispatcherPayload, track: dispatcherTrack.trim() || 'routing' }, ...extraDispatcherPayload];
  const dispatcherEntryStatus = !setupMode ? entryOf('dispatcher')?.status || '' : '';
  const wantsDispatcher = setupMode ? secondRoleOf(selected).includes('dispatcher') : !!dispatcherEntryStatus && dispatcherEntryStatus !== 'leaving';
  const dispatcherPayload = !wantsDispatcher ? {}
    : setupMode ? ((dispatcherListPayload.length > 1 || (dispatcherTrack.trim() || 'routing') !== 'routing') ? { dispatchers: dispatcherListPayload } : { dispatcher: firstDispatcherPayload })
      : dispatcherEntryStatus === 'new' ? ((dispatcherListPayload.length > 1 || (dispatcherTrack.trim() || 'routing') !== 'routing') ? { dispatchers: dispatcherListPayload } : { dispatcher: firstDispatcherPayload })
        : extraDispatcherPayload.length ? { dispatchers: extraDispatcherPayload } : {};
  const migrationDispatcherTargets = dispatcherEntryStatus === 'new' ? dispatcherListPayload : extraDispatcherPayload;
  const settingsPayload = { worktree_mode: settings.worktree_mode, memory_enabled: settings.memory_enabled, max_live_agents: settings.max_live_agents, ...(reviewerAgentsLoaded.current || reviewerAgentsTouched.current ? { reviewer_agents: settings.reviewer_agents || 'inherit' } : {}) };
  const body = setupMode
    ? { flow_key: selected, flow_rev: state.rev, leader: named(leader, 'leader'), ...dispatcherPayload, ...(secondRoleOf(selected).includes('advisor') ? { advisor: named(advisor, 'advisor') } : {}), role_defaults: defaults, settings: settingsPayload, ...removals }
    : { flow_key: selected, flow_rev: state.rev, ...newTargets, ...dispatcherPayload, changes: Object.entries(realChanges).map(([agent_id, target]) => ({ agent_id, target })), role_defaults: defaults, ...removals };
  const run = async (work, fail = true) => {
    const projectID = flow.projectID, turn = generation.current;
    setBusy(true);
    try { const done = await work(); if (turn === generation.current && flow.projectID === projectID) return done; }
    catch (failure) { if (fail && turn === generation.current && flow.projectID === projectID) setError(failure.message); }
    finally { if (turn === generation.current && flow.projectID === projectID) setBusy(false); }
    return undefined;
  };
  const go = async next => {
    const projectID = flow.projectID;
    setError(''); setPreview(null); commitKey.current = '';
    if (!setupMode && step === 1 && next === 2) {
      const answer = await run(() => request(`${projectPath(projectID)}/team-flow/migration/preview`, { method: 'POST', body: { flow_key: selected, flow_rev: state.rev } }));
      if (answer) {
        setPlan(answer); setChanges({}); setDispatcherExtras([]);
        const stopped = (answer.roles || []).find(item => item.role_key === 'dispatcher' && item.status === 'new')?.agents?.find(agent => agent.state === 'stopped');
        setDispatcherTrack(stopped?.track || 'routing');
        setStep(2);
      }
    } else if (next === steps.length) {
      const answer = await run(() => request(`${projectPath(projectID)}/${setupMode ? 'team-setup' : 'team-flow/migration'}/preview`, { method: 'POST', body }));
      if (answer) { setPreview(answer); setStep(next); }
    } else setStep(next);
  };
  const create = async () => {
    if (busy || (setupMode ? !preview?.can_create : !preview?.can_apply)) return;
    const projectID = flow.projectID;
    if (!commitKey.current) commitKey.current = uuid();
    setError('');
    const result = await run(() => request(`${projectPath(projectID)}/${setupMode ? 'team-setup' : 'team-flow/migrate'}`, { method: 'POST', headers: { 'Idempotency-Key': commitKey.current }, body }));
    if (!result) return;
    if (setupMode) { await flow.completeTeamSetup(projectID, result); return; }
    const started = result.migration || result;
    setMigration(started);
  };
  const finishMigration = async () => {
    if (migration?.state !== 'done' || busy) return;
    setBusy(true); setError('');
    try { await flow.completeMigration(flow.projectID, migration); dismissMigration(flow.projectID, migration.id); onClose(); }
    catch (failure) { setError(failure.message); }
    finally { setBusy(false); }
  };
  const cancel = async () => {
    const projectID = flow.projectID;
    setCancelling(true); setError('');
    try { const answer = await flow.source.cancelMigration(projectID); setMigration(answer?.migration || answer); }
    catch (failure) { setError(failure.message); }
    finally { setCancelling(false); }
  };
  const interrupt = async agent => {
    const projectID = flow.projectID;
    setInterrupting(true); setError('');
    try { const latest = await interruptAgent(flow.source, projectID, agent); if (latest?.id && projectID === flow.projectID) setMigration(latest); }
    catch (failure) { setError(failure.message); }
    finally { setInterrupting(false); }
  };
  const finishCustom = async () => { await flow.apply(); if (!flow.error.peek()) onClose(); };
  const optionsList = options.map(item => { const choice = modelChoiceForMachine(item.model, item.model_label, item.tool, '', item.machine_name, choices?.machines?.length || 0); return { launcher_id: item.launcher_id, model: item.model, label: `${item.tool_label} · ${choice.text}`, title: choice.title, effort_levels: item.effort_levels || [], group: `${item.tool_label}${(choices?.machines?.length || 0) > 1 ? ` — ${item.machine_name}` : ''}` }; });
  const from = state.key, fromLetter = flowLetter(templates, from), toLetter = flowLetter(templates, selected);
  const keptOf = role => (entryOf(role)?.status === 'kept' || role === 'worker' || role === 'reviewer') ? entryOf(role)?.agents || [] : [];
  // The harness and machine a role's panel is about: the new agent's pick, else the kept agent as it will be (current, or the model change chosen).
  const keptAgent = roleStatus === 'new' ? null : entryOf(roleKey)?.agents?.[0];
  const stepTarget = roleStatus === 'new' ? roleTargets[roleKey] : keptAgent && (changes[keptAgent.agent_id] || cleanTarget(keptAgent));
  const renderKept = (agent, prefix) => html`<${KeptAgent} key=${agent.agent_id} agent=${agent} options=${options} changed=${changes[agent.agent_id]} prefix=${prefix}
    onChange=${target => setChanges(old => ({ ...old, [agent.agent_id]: target }))} onReset=${() => setChanges(old => { const next = { ...old }; delete next[agent.agent_id]; return next; })} />`;
  const switching = !setupMode && migration;
  const heading = setupMode ? 'Project setup' : 'Team flow change';
  const dispatcherExtrasInvalid = roleKey === 'dispatcher' && dispatcherExtras.some(item => !item.target || !item.track.trim());
  const nextDisabled = busy || needsTarget && !roleTargets[roleKey] || needsTarget && !reuse && legacyBlocked(continuing(roleKey), options, legacyConfirmed[roleKey]) || dispatcherExtrasInvalid || stepLabel === 'Project settings' && (!Number.isInteger(settings.max_live_agents) || settings.max_live_agents < minimumAgents || settings.max_live_agents > 100);
  const sameFlow = !setupMode && selected === from;
  const liveDispatchers = (entryOf('dispatcher')?.agents || []).filter(agent => agent.state !== 'stopped').length;
  const dispatcherTotal = setupMode || roleStatus === 'new' ? 1 + dispatcherExtras.length : liveDispatchers + dispatcherExtras.length;
  const dispatcherAddAllowed = roleKey === 'dispatcher' && roleStatus !== 'leaving' && !(!setupMode && !roleStatus) && (roleStatus === 'new' || roleStatus === 'kept');
  const dispatcherAtLimit = dispatcherTotal >= 8;
  const firstDispatcherLabel = dispatcherExtras.length === 0 ? 'Dispatcher' : 'Dispatcher 1';
  const renderDispatcherExtraCards = () => dispatcherExtras.map((item, index) => html`<${DispatcherCard} key=${item.id} extraID=${item.id}
    label=${`Dispatcher ${index + (roleStatus === 'new' ? 2 : liveDispatchers + 1)}`} prefix=${`team-setup-dispatcher-${item.id}`} options=${options} value=${item.target} withName=${true}
    name=${item.name} nameBusy=${item.nameBusy} nameError=${item.nameError} onChange=${target => updateDispatcherExtra(item.id, { target })} onName=${value => { extraNames.current[item.id] = value; updateDispatcherExtra(item.id, { name: value, nameError: '' }); }} onDice=${() => filterExtraName(item.id)}
    track=${item.track} onTrack=${value => updateDispatcherExtra(item.id, { track: value })} trackID=${`team-setup-dispatcher-${item.id}-track`} hintID=${`team-setup-dispatcher-${item.id}-track-hint`}
    removeID=${`team-setup-dispatcher-${item.id}-remove`} onRemove=${() => { delete extraNames.current[item.id]; setDispatcherExtras(old => old.filter(entry => entry.id !== item.id)); }} />`);
  const renderDispatcherAdd = () => dispatcherAddAllowed && html`<${DispatcherAddButton} disabled=${dispatcherAtLimit} onClick=${addDispatcherExtra} />`;
  return html`<section class=${`team-flow-home-card team-setup-wizard${embedded ? ' team-setup-embedded' : ''}`} aria-labelledby="team-flow-home-title">
    <div class="team-flow-heading"><small>${heading}${step > 1 && !switching ? ` · Step ${step} of ${steps.length}` : ''}</small><h2 id="team-flow-home-title">${switching ? migration.state === 'done' ? 'Team flow changed' : 'Changing your team flow' : step === 1 ? (setupMode ? 'Choose how your AI team works' : 'Choose a team flow') : stepLabel}</h2>
      ${step === 1 && !switching && html`<p>${state.key === 'custom' && state.review_pending ? 'Your existing setup is kept. Choose another flow, or keep the current custom setup.' : setupMode ? 'Pick a starting team flow. You can change it later in Project settings.' : 'Switching keeps the leader and your rooms and messages; other agents are kept, added, or hand off and stop.'}</p>`}</div>
    ${switching ? html`<${MigrationProgress} migration=${migration} onCancel=${cancel} cancelling=${cancelling} onInterrupt=${interrupt} interrupting=${interrupting} onBackground=${embedded && onBackground ? () => onBackground(migration) : null} />${migration.state === 'done' ? html`<div class="team-flow-actions"><button type="button" class="btn btn-primary" disabled=${busy} onClick=${finishMigration}>${busy ? 'Closing…' : 'Done'}</button></div>` : TERMINAL.includes(migration.state) && html`<div class="team-flow-actions"><button type="button" class="btn" onClick=${() => { dismissMigration(flow.projectID, migration.id); setMigration(null); setStep(1); setPlan(null); }}>Back to the wizard</button></div>`}` : html`
    ${step === 1 && html`<${TeamFlowCards} templates=${templates} selected=${selected} currentKey=${state.key} onSelect=${key => flow.select(key)} disabled=${flow.applying.value || !canEdit} />
      <${TeamFlowPreview} preview=${flow.preview.value} busy=${flow.previewing.value} selectedRemovals=${flow.removals.value} onToggleRemoval=${(item, checked) => flow.toggleRemoval(item, checked)} />`}
    ${step > 1 && roleKey && html`${!setupMode && roleStatus && html`<${StatusBanner} status=${roleStatus} role=${roleKey} from=${fromLetter} to=${toLetter} reactivate=${!!reuse} />`}
      ${!choices && html`<p role="status">Loading machines and tools…</p>`}${loadError && html`<p class="error" role="alert">${loadError}</p>`}
      ${roleStatus === 'new' && html`${choices && !options.length && html`<p class="error" role="alert">No available machine, tool, and model combination is ready for this project.</p>`}
        ${roleKey === 'advisor' && html`<p class="team-setup-hint">Pick a stronger model than the leader's.</p>`}
        ${reuse && html`<p class="team-wizard-current">${reuse.slug || reuse.agent_id} keeps its name; pick the model it should run now.</p>`}
        ${candidatesOf(roleKey).length > 0 && html`<${LegacyOffer} role=${roleKey} label=${stepLabel} candidates=${candidatesOf(roleKey)} picked=${pickOf(roleKey)} onPick=${value => pickLegacy(roleKey, value)}
          confirmed=${legacyConfirmed[roleKey]} onConfirm=${value => setLegacyConfirmed(old => ({ ...old, [roleKey]: value }))} options=${options} />`}
        ${options.length > 0 && (roleKey === 'dispatcher'
          ? html`<div class="team-setup-dispatcher-cards">
            <${DispatcherCard} label=${firstDispatcherLabel} prefix="team-setup-dispatcher" options=${continuing(roleKey)?.resumable ? legacyOptions(options, continuing(roleKey)) : options} value=${roleTargets[roleKey]} withName=${!reuse && !continuing(roleKey)}
              onChange=${next => { draftsTouched.current[roleKey] = true; setters[roleKey](next); }} name=${names[roleKey]} nameBusy=${!!nameBusy[roleKey]} nameError=${nameErrors[roleKey] || ''} onName=${value => typeName(roleKey, value)} onDice=${() => diceName(roleKey)}
              track=${dispatcherTrack} onTrack=${value => { draftsTouched.current.dispatcher = true; setDispatcherTrack(value); }} trackID="team-setup-dispatcher-track" hintID="team-setup-dispatcher-track-hint" />
            ${renderDispatcherExtraCards()}
            ${renderDispatcherAdd()}
          </div>`
          : html`<${TargetPicker} label=${stepLabel} prefix=${`team-setup-${roleKey}`} options=${continuing(roleKey)?.resumable ? legacyOptions(options, continuing(roleKey)) : options} value=${roleTargets[roleKey]} withName=${!reuse && !continuing(roleKey)} onChange=${next => { draftsTouched.current[roleKey] = true; setters[roleKey](next); }}
            name=${names[roleKey]} nameBusy=${!!nameBusy[roleKey]} nameError=${nameErrors[roleKey] || ''} onName=${value => typeName(roleKey, value)} onDice=${() => diceName(roleKey)} />`)}`}
      ${roleStatus === 'kept' && html`<div class="team-wizard-kept-list">${activeAgents(entryOf(roleKey)?.agents).map(agent => renderKept(agent, `team-setup-${roleKey}`))}<${StoppedLine} agents=${entryOf(roleKey)?.agents} /></div>${roleKey === 'dispatcher' && html`<div class="team-setup-dispatcher-cards team-setup-dispatcher-extras">${renderDispatcherExtraCards()}${renderDispatcherAdd()}</div>`}`}
      ${roleStatus === 'leaving' && html`<ul class="team-wizard-leaving">${activeAgents(entryOf(roleKey)?.agents).map(agent => html`<li key=${agent.agent_id}><strong>${agent.slug || agent.agent_id}</strong> · ${describeTarget(options, agent)}</li>`)}</ul><${StoppedLine} agents=${entryOf(roleKey)?.agents} />`}
      <${RecommendedModels} rows=${recommended} role=${roleKey} flowKey=${selected} options=${options} target=${stepTarget} />`}
    ${(stepLabel === 'Workers and reviewers' || stepLabel === 'Workers') && html`${!setupMode && (keptOf('worker').length > 0 || reviewersEnabled && keptOf('reviewer').length > 0) && html`<${StatusBanner} status="kept" role="workers" plural=${true} from=${fromLetter} to=${toLetter} />
        <div class="team-wizard-kept-list">${(reviewersEnabled ? ['worker', 'reviewer'] : ['worker']).map(role => keptOf(role).length > 0 && html`<div key=${role}><h3>${roleLabel(role)}s</h3>${activeAgents(keptOf(role)).map(agent => renderKept(agent, `team-setup-${role}`))}<${StoppedLine} agents=${keptOf(role)} /></div>`)}</div>`}
      ${choices && html`<p>${setupMode ? 'These defaults are saved for future spawns. No agents start now.' : 'Defaults for workers started from now on.'}</p><div class="team-setup-defaults"><div><h3>${setupMode ? 'Workers' : 'Default for new workers'}</h3><${SpawnDefaults} items=${worker?.items || []} mode=${worker?.mode || 'in_turn'} options=${optionsList} onChange=${next => { draftsTouched.current.worker = true; setWorker(next); }} /></div>${reviewersEnabled && html`<div><h3>${setupMode ? 'Reviewers' : 'Default for new reviewers'}</h3><${SpawnDefaults} items=${reviewer?.items || []} mode=${reviewer?.mode || 'in_turn'} options=${optionsList} onChange=${next => { draftsTouched.current.reviewer = true; setReviewer(next); }} /></div>`}</div>`}
      ${(reviewersEnabled ? [['worker', worker, 'workers'], ['reviewer', reviewer, 'reviewers']] : [['worker', worker, 'workers']]).map(([role, picked, label]) => html`<${RecommendedModels} key=${role} rows=${recommended} role=${role} flowKey=${selected} label=${label} target=${options.find(item => item.launcher_id === picked?.items?.[0]?.launcher_id && item.model === picked.items[0].model)} options=${options} />`)}`}
    ${stepLabel === 'Reviewer agents' && html`<div class="team-setup-reviewer-step">
      <p class="settings-intro">Reviewer agents check the work a second pair of eyes should see before you rely on it. They are off unless you turn them on.</p>
      <div role="radiogroup" aria-label="Reviewer agents">
        <label class="team-setup-reviewer-choice"><input type="radio" name="reviewer-agents" value="off" checked=${(settings.reviewer_agents || 'off') !== 'on'} onChange=${event => { settingsTouched.current = true; reviewerAgentsTouched.current = true; setSettings({ ...settings, reviewer_agents: event.currentTarget.value }); }} /> Keep reviewer agents off <span class="team-flow-current-badge" data-recommended>(recommended)</span></label>
        <label class="team-setup-reviewer-choice"><input type="radio" name="reviewer-agents" value="on" checked=${(settings.reviewer_agents || 'off') === 'on'} onChange=${event => { settingsTouched.current = true; reviewerAgentsTouched.current = true; setSettings({ ...settings, reviewer_agents: event.currentTarget.value }); }} /> Turn reviewer agents on</label>
      </div>
      <${ReviewerTradeoff} />
    </div>`}
    ${stepLabel === 'Project settings' && html`<div class="team-setup-settings">
      <label>Project folder<input value=${project?.folder || ''} readonly aria-label="Project folder" /></label>
      <label><input type="checkbox" checked=${settings.worktree_mode === 'auto'} onChange=${event => { settingsTouched.current = true; setSettings({ ...settings, worktree_mode: event.currentTarget.checked ? 'auto' : 'off' }); }} /> Separate Git worktree for each task room</label>
      <label><input type="checkbox" checked=${settings.memory_enabled} onChange=${event => { settingsTouched.current = true; setSettings({ ...settings, memory_enabled: event.currentTarget.checked }); }} /> Enable project memory</label>
      <label>Reviewer agents<select id="team-setup-reviewer-agents" value=${settings.reviewer_agents || 'inherit'} onChange=${event => { settingsTouched.current = true; reviewerAgentsTouched.current = true; setSettings({ ...settings, reviewer_agents: event.currentTarget.value }); }}><option value="inherit">Inherit (${settings.reviewer_agents_global_enabled === false ? 'off' : 'on'})</option><option value="on">On</option><option value="off">Off</option></select></label>
      <label>Maximum workers and reviewers<input type="number" min=${minimumAgents} max="100" value=${settings.max_live_agents} onInput=${event => { settingsTouched.current = true; setSettings({ ...settings, max_live_agents: Number(event.currentTarget.value) }); }} />${coreHint && html`<small class="team-setup-limit-hint">${coreHint}</small>`}</label>
    </div>`}
    ${stepLabel === 'Summary' && (setupMode
      ? html`<${Summary} body=${body} flowLabel=${flowLabel()} preview=${preview} options=${options} selectedRemovals=${flow.removals.value} onToggleRemoval=${(item, checked) => { flow.toggleRemoval(item, checked); commitKey.current = ''; }} />`
      : html`<${MigrationSummary} plan=${plan} preview=${preview} options=${options} changes=${realChanges} newTargets=${newTargets} dispatcherTargets=${migrationDispatcherTargets} flowLabel=${flowLabel()} fromLabel=${flowLabel(from)} selectedRemovals=${flow.removals.value} onToggleRemoval=${(item, checked) => { flow.toggleRemoval(item, checked); commitKey.current = ''; }} />`)}
    <div class="team-flow-actions">
      ${step > 1 && html`<button type="button" class="btn" disabled=${busy} onClick=${() => go(step - 1)}>Back</button>`}
      ${embedded && step === 1 && html`<button type="button" class="btn" onClick=${onClose}>Close</button>`}
      ${step === 1 && selected === 'custom' && html`<button type="button" class="btn btn-primary" disabled=${!canEdit || flow.applying.value || flow.previewing.value || !flow.preview.value || sameFlow && !state.review_pending} onClick=${embedded || !setupMode ? finishCustom : () => flow.apply()}>${flow.applying.value ? 'Saving…' : setupMode || state.key === 'custom' ? 'Keep current' : 'Use Custom'}</button>`}
      ${step === 1 && selected !== 'custom' && html`<button type="button" class="btn btn-primary" disabled=${busy || !canEdit || !selected || sameFlow || !flow.preview.value || flow.previewing.value || !choices?.options.length} onClick=${() => go(2)}>Next</button>`}
      ${step > 1 && !isLast && html`<button type="button" class="btn btn-primary" disabled=${nextDisabled} onClick=${() => go(step + 1)}>Next</button>`}
      ${isLast && html`<button type="button" class="btn btn-primary" disabled=${busy || !(setupMode ? preview?.can_create : preview?.can_apply)} onClick=${create}>${busy ? (setupMode ? 'Creating…' : 'Starting…') : setupMode ? 'Create team' : 'Apply team flow'}</button>`}
      ${!canEdit && html`<span>Ask a project owner or operator to choose a flow.</span>`}
    </div>`}
    <p class="error" role="alert">${error || flow.error.value}</p>
  </section>`;
}
