import { nativeMode } from './native-bridge.js';
import './dialog-focus.js';
import './backdrop-close.js';
import './readonly-key-guard.js';
import { request, setSession, clearSession, currentUser, rights, isNetworkError, onSessionLost, isSessionLost } from './api.js';
import { Sidebar } from './pages/sidebar/page.js';
import { Chat } from './chat.js';
import { setProjectNames } from './sender-identity.js';
import { recoveryKind } from './recovery-state.js';
import { ReadReceipts } from './read-receipts.js';
import { EventStream } from './events.js';
import { Inbox } from './pages/inbox/page.js';
import { createInboxSource } from './inbox-source.js';
import { InboxNotifications } from './inbox-notifications.js';
import { watchingRoom } from './room-notify.js';
import { AgentsPanel } from './pages/agents/page.js';
import { createAgentSource } from './agent-source.js';
import { SettingsPanel } from './settings.js';
import { parsePath } from './pages/shell/registry.js';
import { settingsAddress } from './pages/shell/room-registry.js';
import { TeamFlowHome } from './pages/project/team-flow-home.js';
import { UsagesPopover } from './usages-popover.js';

import { TopbarMenu } from './pages/topbar/page.js';
import { BrandVersion } from './pages/topbar/brand.js';
import { createUsagesSource } from './usages-source.js';
import { currentProjectID } from './pages/usages/context.js';
import { LazyKnowledge, LazyHandbook, LazyHealth, LazyOnboarding, LazyPoolGaps, prefetchWhenIdle } from './lazy-panels.js';
import { onChunkFailure, endLazySession, reportChunkFailure } from './lazy.js';
import { Signin } from './pages/signin/page.js';
import { SystemEvents } from './system-events.js';
import { signal } from './ui.js';
import { retention } from './retention.js';
import { agentIsolation } from './agent-isolation.js';
import { loadPreferences, savedPreference } from './preferences.js';
import { applyTimeSettings, detectedZone } from './time.js';
import { loadQuickReactions, resetQuickReactions } from './quick-reactions.js';
import { RoomMenu } from './pages/room-menu/page.js';
import { MessageDebug } from './message-debug.js';
import { initMobileTabs } from './pages/mobile-tabs/page.js';
import { installSwipePanels } from './swipe-panels.js';
import { swipePanelOpts } from './swipe-wiring.js';
import { initUIVariants } from './ui-variant.js';
import { copyText } from './markdown.js';
import { parseAppRef } from './app-ref.js';
import { LazyImportWizard } from './import-v1-lazy.js';
import { offerHarnessSetup, anyHarnessConfigured, HARNESS_SKIP_PREFERENCE } from './harness-offer.js';
import { showBuildVersion } from './build-version.js';
import { startTelemetry, captureError } from './telemetry.js';
import { askTelemetryConsent } from './telemetry-consent.js';
import { formDialog, cancelAppDialogs } from './dialogs.js';
import { UpdateBar, UpdateBanner, NotificationBanner, BANNER_DISMISSED_PREFERENCE } from './pages/banners/page.js';
import { ColumnResize } from './column-resize.js';
import { trackInputModality } from './input-modality.js';
import { PresenceHeartbeat } from './presence.js';
import { mountShellStatus } from './pages/shell/status.js';
import { mountEmptyState } from './pages/shell/empty-state.js';
import { mountNewProject } from './pages/project/new-project.js';

initUIVariants();

trackInputModality();
// The presence heartbeat: while the person uses the page it keeps the server
// counting them online (see presence.js); a signed-out page stays silent.
const presence = new PresenceHeartbeat();
const loginView = document.querySelector('#login-view'), appView = document.querySelector('#app-view'), chatOpen = 'chat-open';
const bootView = document.querySelector('#boot-view');
// The shell's standing status pieces (the startup card, the toast and the connection dot) are Preact
// in the static hosts of index.html; app.js only drives them (web/js/pages/shell/status.js).
const shellStatus = mountShellStatus(document.querySelector('#shell-status-host'), document.querySelector('#connection-host'));
function liveEntityContext() {
  try {
    const commands = agents.cards instanceof Map ? [...agents.cards.values()].flatMap(card => card.running_commands || []) : [];
    return { rooms: sidebar.rooms, agents: agents.cards instanceof Map ? [...agents.cards.values()] : [], commands };
  } catch { return {}; }
}
function showToast(message) { shellStatus.toast(message, liveEntityContext()); }
function setStartupState(state) {
  const busy = state === 'loading';
  for (const child of appView.children) if (child.id !== 'shell-status-host' && !child.classList.contains('topbar')) child.inert = busy;
  for (const button of appView.querySelectorAll('.topbar button:not(#logout)')) button.inert = busy;
  if (busy) appView.setAttribute('aria-busy', 'true'); else appView.removeAttribute('aria-busy');
  shellStatus.startup(state);
}
const signin = new Signin({
  view: loginView,
  signedIn: session => signedIn(session),
  afterReset: () => { resetWorkspace(); clearSession(); appView.hidden = true; void signin.show(); },
  resync: () => resync(),
  onError: error => console.error('sign-in page:', error),
});
const chat = new Chat(async room => {
  currentProjectID.value = room?.project_id || ''; // the switch-affected card sorts the project the person has open first
  const generation = sessionGeneration;
  await sidebar.refreshProject(room.project_id);
  if (generation !== sessionGeneration || chat.room?.id !== room.id) return;
  const current = sidebar.rooms.get(room.id) || room;
  chat.setRoomFacts(current); agents.setRoomFacts(current);
});
const receipts = new ReadReceipts(chat);
const sidebar = new Sidebar(document.querySelector('#projects'), (room, messageID) => selectByPerson(room, messageID));
let nativeRoomReady = false;
async function openPendingNativeRoom() {
  if (!nativeRoomReady) return;
  const pending = window.aimebuNativePendingRoom;
  if (!pending) return;
  window.aimebuNativePendingRoom = null;
  const room = sidebar.rooms.get(pending.roomID);
  if (room) await selectByPerson(room, pending.messageID || undefined);
  else showToast('That room is no longer available.');
}
if (nativeMode) document.addEventListener('aimebu:native-open-room', () => { void openPendingNativeRoom(); });
// The shell's tap on an Inbox-item notification: it waits for the workspace, then opens the Inbox on the item.
async function openPendingNativeInboxItem() {
  if (!nativeRoomReady) return;
  const pending = window.aimebuNativePendingInbox;
  if (!pending) return;
  window.aimebuNativePendingInbox = null;
  openInboxItemNotification(pending.itemID);
}
if (nativeMode) document.addEventListener('aimebu:native-open-inbox', () => { void openPendingNativeInboxItem(); });
sidebar.watchPreview();
chat.onOpenRoomRef = id => openReferencedRoom(id, true);
// Pin and hide are set from the room settings; the room lists keep the per-user state.
chat.roomView = id => sidebar.rooms.get(id);
chat.setRoomPreference = (room, field, value) => sidebar.setPreference(room, field, value);
sidebar.bindSort(document.querySelector('#rooms-sort'));
sidebar.bindCollapseAll(document.querySelector('#rooms-fold'));
chat.roomPath = { room: id => sidebar.rooms.get(id), project: id => sidebar.projects.get(id), home: projectID => [...sidebar.rooms.values()].find(item => item.project_id === projectID && item.kind === 'home') };
// The rooms the person can see (the sidebar's list): what a typed `#<title>` may resolve to, and what a room reference links against.
chat.visibleRooms = () => [...sidebar.rooms.values()];
chat.openCrumb = (id, messageID) => { const target = sidebar.rooms.get(id); if (target) void selectByPerson(target, messageID); };
chat.projectRole = projectID => sidebar.projects.get(projectID)?.role;
chat.projectArchived = projectID => !!sidebar.projects.get(projectID)?.archived_at;
setProjectNames(projectID => sidebar.projects.get(projectID)?.name || '');
// On a phone the rooms list and the members panel are drawers that cover the chat while open.
const phoneLayout = matchMedia('(max-width: 700px)');
const drawerCoversChat = () => phoneLayout.matches && (!appView.classList.contains('chat-open') || appView.classList.contains('rooms-open') || agents.panel.classList.contains('mobile-open'));
// The chat is on screen only while the Inbox is closed, no phone drawer covers it, the tab is visible and the window has focus.
const chatNotOnScreen = () => !inbox.view.hidden || drawerCoversChat() || document.visibilityState !== 'visible' || !document.hasFocus();
// A history window hides the room's newest messages, so refreshes while it is shown do not mark the open room read; returning to
// the latest view does. (Entering a room through a jump still marks it read on selection, before the jump.)
sidebar.holdRead = id => chat.room?.id === id && (chat.initialLoading || chat.contextMode || chat.catchingUp || chatNotOnScreen());
sidebar.shownSeq = id => chat.room?.id === id ? chat.newestShownSeq() : 0;
chat.onLatest = room => { if (sidebar.active === room.id) sidebar.markSeen(sidebar.rooms.get(room.id)); };
// The read mark deferred while the chat was off screen is sent once it is back on screen; markSeen itself checks holdRead.
function markOpenRoomRead() {
  const room = chat.room;
  if (room && sidebar.active === room.id) sidebar.markSeen(sidebar.rooms.get(room.id));
}
document.addEventListener('visibilitychange', () => { if (document.visibilityState === 'visible') markOpenRoomRead(); });
window.addEventListener('focus', markOpenRoomRead);
phoneLayout.addEventListener?.('change', () => queueMicrotask(markOpenRoomRead));
// Mark unread from here, from a message's menu: the person's own read position moves to just before the message (the room list holds the open room unread).
chat.markUnreadFrom = (room, seq) => sidebar.markUnread(sidebar.rooms.get(room.id) || room, seq);
// The room row menu's settings, archive and leave are the room settings' own: the room is opened first when it is not the open one.
const throughRoom = action => async room => {
  if (chat.room?.id !== room.id && !(await selectByPerson(sidebar.rooms.get(room.id) || room))) return;
  if (chat.room?.id === room.id) await action();
};
sidebar.roomActions = { settings: throughRoom(() => chat.showRoomInfo()), archive: throughRoom(() => chat.changeRoomLifecycle('archive')), leave: throughRoom(() => chat.leaveChat()) };
let agentsLossReset = '', agentsSourceLoss = '';
function resetAgentsForAccessLoss() {
  const room = chat.room;
  if (!room) return;
  const key = `${sessionGeneration}:${roomSelectionGeneration}:${room.id}`;
  if (agentsLossReset === key) return;
  agentsLossReset = key;
  agents.reset();
}
function invalidateAgentsForAccessLoss(target) {
  const key = `${sessionGeneration}:${target}`;
  if (agentsSourceLoss === key) return;
  agentsSourceLoss = key;
  if (typeof agents.source.reset === 'function') agents.source.reset(); else agents.source.resetOutput?.();
  agents.forgetCache();
  if (chat.room) void agents.refresh().catch(() => {});
}
function agentsLostTarget(roomID, target = `room:${roomID}`) {
  if (chat.room?.id === roomID) resetAgentsForAccessLoss();
  else invalidateAgentsForAccessLoss(target);
}
// A room that was open here is closed: no chat or project content, and no room in the address.
function closeOpenRoom() {
  chat.reset(); teamFlowHome.reset(); knowledge.setRoom(null); handbook.setRoom(null);
  if (!ownsAddress()) history.replaceState(null, '', `${location.pathname}${location.search}`);
}
// A removed room is gone for everyone: refresh its project and, if it was open here, go to the project's home room.
async function roomRemoved(projectID, roomID) {
  const generation = sessionGeneration;
  const removedChat = sidebar.isAgentChatProject(projectID) && chat.room?.id === roomID ? chat.room : null;
  agentsLostTarget(roomID);
  sidebar.forgetRoom(roomID);
  await sidebar.refreshProject(projectID);
  if (generation !== sessionGeneration || chat.room?.id !== roomID) return;
  await chat.panel?.address?.unwinding; // the settings dialog's history walk (it was open on this room) must end first, or selectRoom's replaceState lands before it
  if (generation !== sessionGeneration || chat.room?.id !== roomID) return;
  if (removedChat) { await chat.onChatLeft(removedChat); return; }
  const home = [...sidebar.rooms.values()].find(room => room.project_id === projectID && room.kind === 'home');
  if (home) await selectRoom(home);
}
chat.onRoomRemoved = room => roomRemoved(room.project_id, room.id);
// A room the person opened that the server no longer has: a short notice, then the same way out as a removal seen live.
async function roomGone(room) {
  showToast(`${room.title || 'That room'} no longer exists.`);
  // A chat between agents is filed under a reserved project that is not a project: only that chat goes, never the project.
  if (sidebar.isAgentChatProject(room.project_id)) { await chat.onChatLeft(room); return; }
  try { await roomRemoved(room.project_id, room.id); } catch (error) {
    if ([403, 404].includes(error?.status)) await projectRemoved(room.project_id); else throw error;
  }
}
// Leaving a chat between agents: it drops out of the list, and if it was open the person goes to a project's home room.
chat.onChatLeft = async room => {
  const generation = sessionGeneration;
  agentsLostTarget(room.id);
  sidebar.forgetRoom(room.id);
  try { await sidebar.refreshProject(room.project_id); } catch (error) { captureError(error, 'sidebar.chats'); /* the list is read again with the next event; the chat is already gone from here */ }
  if (generation !== sessionGeneration || chat.room?.id !== room.id) return;
  const home = [...sidebar.rooms.values()].find(item => item.kind === 'home' && (sidebar.isAgentChatProject(room.project_id) || item.project_id === room.project_id));
  if (home) await selectRoom(home); else { chat.reset(); refreshEmptyState(); }
};
// A deleted project: its rooms leave the list, and a room of it that was open gives way to the empty state.
async function projectRemoved(projectID) {
  if (sidebar.isAgentChatProject(projectID)) return; // the reserved project of the chats between agents is never removed
  const generation = sessionGeneration;
  const wasOpen = chat.room?.project_id === projectID;
  if (wasOpen) resetAgentsForAccessLoss(); else invalidateAgentsForAccessLoss(`project:${projectID}`);
  sidebar.forgetProject(projectID);
  if (generation !== sessionGeneration) return;
  if (wasOpen) closeOpenRoom();
  refreshEmptyState();
}
// A "#N" link to a message of another room: open that room on the message (the server told which room holds it).
chat.onOpenMessage = async found => {
  const room = sidebar.rooms.get(found.room_id);
  if (!room) { chat.say(`Message #${found.no} is in a room that is not in your list.`); return; }
  await selectRoom(room, found.id);
};
let pageBuild = ''; // the build that served this page, as the server names it (first read at sign-in; it stays when the person signs in again)
const updateBar = new UpdateBar({ hasDraft: () => chat.hasDraft() });
// A lazily loaded part of the page that cannot be fetched: ask which build the server is. A newer one has replaced the chunks this page was built with, so
// reload (or keep the update bar up when something typed would be lost); the same build is a failed fetch, said briefly and tried again on the next use.
onChunkFailure(async () => {
  let current = '';
  try { current = (await request('/api/buildinfo'))?.version || ''; } catch { /* unreadable: handled below */ }
  if (current && pageBuild && current !== pageBuild) { updateBar.stale(); return; }
  showToast(current ? 'Could not load that part of the page. Try again.' : 'Could not load that part of the page: the server did not answer.');
});
// A notification for an Inbox item opens the Inbox on that item, whatever its room: a pool_change, recovery, usage or delivery item has no card
// in its room to land on. The browser's desktop note and the native shell's tap both end here; the card scrolls into view and flashes, as the
// recovery and health jumps do. The startup has read the items already.
function openInboxItemNotification(itemID) {
  inbox.show();
  requestAnimationFrame(() => inbox.focusItem(itemID));
}
const notifications = new InboxNotifications(item => openInboxItemNotification(item.id), (room, messageID) => { void selectByPerson(sidebar.rooms.get(room.id) || room, messageID); });
// What the server's own update check concluded, as the update banner's adapter reports it: the Health popover counts it as the server's
// warning, so its verdict never says "all fine" while the banner is up.
const serverBinaryState = signal('');
// The bar that offers browser notifications the first time something needs the person's attention; dismissing it is the account's choice.
const notificationBanner = new NotificationBanner({ notifications, saveDismissed: () => request('/api/me/preferences', { method: 'PUT', body: { preferences: { [BANNER_DISMISSED_PREFERENCE]: '1' } } }) });
// The bar that reports the server's own update check to the admins: what the channel's newest release is, or that a restart would pick an applied update up. It sits after the notification banner, so that one keeps its place right under the room header.
const updateBanner = new UpdateBanner({ getStatus: () => request('/api/update-status'), ack: kind => request(`/api/update-status/${kind}`, { method: 'POST' }), anchor: notificationBanner.bar, onState: state => { serverBinaryState.value = state; } });
notifications.onAttention = () => notificationBanner.attention();
notifications.onPermission = () => notificationBanner.sync();
notifications.onToast = message => showToast(message);
const inbox = new Inbox(createInboxSource(), sidebar.projects, sidebar.rooms, async item => {
  const room = sidebar.rooms.get(item.room_id); if (!room) return;
  const generation = sessionGeneration;
  inbox.hide(); if (!await selectRoom(room) || generation !== sessionGeneration) return;
  if (item.message_id) await chat.jumpToMessage(item.message_id); // loads an older message or a thread reply too, then highlights it
}, notifications, items => chat.updateAnswerControls(items), () => queueMicrotask(markOpenRoomRead));
chat.setInbox(inbox);
const agents = new AgentsPanel(createAgentSource(), async agent => {
  const generation = sessionGeneration;
  agents.setMobileOpen(false);
  setRoomsOpen(false);
  inbox.show();
  if (!inbox.items) try { await inbox.refresh({ notify: false }); } catch { if (generation === sessionGeneration) showToast('Could not load Inbox.'); return; }
  if (generation !== sessionGeneration) return;
  const recovery = recoveryKind(agent);
  if (recovery === 'hold' || recovery === 'manager' || recovery === 'orphaned' || !agent.recovery_inbox_id) {
    showToast(recovery === 'hold' ? 'Recovery is in progress; no Inbox item yet.'
      : recovery === 'manager' ? `This recovery is with ${agent.recovery_manager_slug ? `@${agent.recovery_manager_slug}` : 'its manager'}.`
      : 'This recovery has no open Inbox item. The block stays visible until it is cleared or repaired; use Clear block in Health.');
    return;
  }
  const item = inbox.items?.find(entry => entry.id === agent.recovery_inbox_id);
  if (!item) { showToast('That recovery item is no longer in your Inbox.'); return; }
  requestAnimationFrame(() => {
    if (generation !== sessionGeneration || inbox.view.hidden) return;
    inbox.focusItem(item.id);
  });
}, cards => chat.setAgents(cards), async agent => {
  const generation = sessionGeneration;
  try {
    const room = await request(`/api/agents/${encodeURIComponent(agent.id)}/dm`, { method: 'POST' });
    if (generation !== sessionGeneration) return;
    await sidebar.refreshProject(room.project_id);
    if (generation !== sessionGeneration) return;
    await selectRoom(sidebar.rooms.get(room.id) || room);
  } catch (error) { if (generation === sessionGeneration) agents.setError(error.message || 'Could not open private chat'); }
}, async human => {
  const generation = sessionGeneration;
  const projectID = chat.room?.project_id; if (!projectID) return;
  try {
    const room = await request(`/api/projects/${encodeURIComponent(projectID)}/dms`, { method: 'POST', body: { user_id: human.id } });
    if (generation !== sessionGeneration) return;
    await sidebar.refreshProject(room.project_id || projectID);
    if (generation !== sessionGeneration) return;
    await selectRoom(sidebar.rooms.get(room.id) || room);
  } catch (error) { if (generation === sessionGeneration) agents.setError(error.message || 'Could not open private chat'); }
}, () => queueMicrotask(markOpenRoomRead));
if (new URLSearchParams(location.search).has('mock_agents')) window.__mockAgentsPanel = agents;
const health = new LazyHealth(async () => { const [{ Health }, { DiskUsage }] = await Promise.all([import('./pages/health/page.js'), import('./pages/health/disk.js')]); return new Health(sidebar, agents, async (room, agentID) => {
  // Without an Inbox item behind it, a health entry opens the agent: its room, then its profile.
  if (!room) { showToast('That agent’s room is no longer available.'); return; }
  const generation = sessionGeneration;
  if (!await selectRoom(room) || generation !== sessionGeneration) return;
  const selection = roomSelectionGeneration;
  if (!agentID) return;
  const found = await agents.waitForCard(agentID, room.id);
  if (generation !== sessionGeneration || selection !== roomSelectionGeneration) return;
  if (found) agents.openProfile(agentID);
  else showToast('That agent is no longer available in this room.');
}, async (row, flag) => {
  if (flag.owner === 'manager' || flag.code === 'recovery_orphaned') return false;
  if (flag.code !== 'recovery_waiting' && flag.code !== 'held_answer') return false;
  const card = flag.code === 'recovery_waiting' ? agents.cards.get(row.id) : null;
  if (recoveryKind(card) === 'hold') return false;
  const id = flag.inbox_id || card?.recovery_inbox_id;
  if (!id) { showToast('That item is no longer in your Inbox.'); return true; }
  const item = inbox.items?.find(entry => entry.id === id);
  if (!item) { showToast('That item is no longer in your Inbox.'); return true; }
  agents.setMobileOpen(false); setRoomsOpen(false); inbox.show();
  requestAnimationFrame(() => document.querySelector(`[data-inbox-id="${CSS.escape(item.id)}"]`)?.scrollIntoView({ block: 'center' }));
  return true;
}, new DiskUsage(), serverBinaryState); });
const systemEvents = new SystemEvents({ agentName: id => agents.cards.get(id)?.name, roomTitle: id => sidebar.rooms.get(id)?.title });
const messageDebug = new MessageDebug();
chat.setDebugInspector(message => messageDebug.open(message));
// The inspector walks the room's messages (v1's previous and next) and carries the actions the message bubble leaves out in style A.
messageDebug.setContext({ messages: () => chat.orderedMessages(), thread: message => chat.openThread(message), copy: text => copyText(text) });
// Work on a timer that nobody waits for. A refresh the network refused (the server restarting, the link down) is not an error worth a report or a
// message: it is remembered and done again as soon as the event stream is live again, and failing that at the next tick. Any other failure (the
// server refused, a bug) still rejects, as it always did. The health refresh already keeps its own failures to itself.
const backgroundRefreshes = { agents: () => agents.refresh() };
const retryOnLive = new Set();
function refreshInBackground(name) {
  return backgroundRefreshes[name]().catch(error => { if (isSessionLost(error)) return; if (!isNetworkError(error)) throw error; retryOnLive.add(name); });
}
function retryStale() { for (const name of [...retryOnLive]) { retryOnLive.delete(name); void refreshInBackground(name); } }
// A tick is 30 s; a test shortens it.
setInterval(() => {
  if (appView.hidden) return;
  health.refresh();
  void refreshInBackground('agents');
}, globalThis.__backgroundTickMs || 30000);
chat.setSpawnOpener(() => agents.openSpawn());
chat.setLegacyActions(start => agents.openSpawn({ resume: start }), id => { agents.setMobileOpen(true); agents.openProfile(id); });
agents.projectRole = chat.projectRole;
agents.projectName = projectID => sidebar.projects.get(projectID)?.name || '';
agents.projectRooms = projectID => [...sidebar.rooms.values()].filter(room => room.project_id === projectID);
agents.showRoom = room => selectRoom(room);
// A room the server made (a continued Claude Code session's): refresh the project's list so it is there, then open it.
agents.showRoomByID = async (projectID, roomID) => { await sidebar.refreshProject(projectID); const room = sidebar.rooms.get(roomID); if (room) await selectRoom(room); };
const settings = new SettingsPanel(createUsagesSource(), () => ({ projects: [...sidebar.projects.values()], rooms: [...sidebar.rooms.values()], selectedProjectID: chat.room?.project_id }), notifications);
settings.currentRoom = () => chat.room?.id || '';
const teamFlowHome = new TeamFlowHome({
  canEdit: id => ['owner', 'operator'].includes(sidebar.projects.get(id)?.role),
  projectForID: id => sidebar.projects.get(id),
  onSetupChange: pending => chat.setSetupPending(pending),
  onApplied: async projectID => {
    await sidebar.refreshProject(projectID);
    teamFlowHome.refreshIfProject(projectID);
    if (settings.project.store.projectID.peek() === projectID) void settings.project.store.flow.load(projectID);
  },
});
settings.project.onFlowApplied = async projectID => {
  await sidebar.refreshProject(projectID);
  teamFlowHome.refreshIfProject(projectID);
};
chat.projectSettings = settings.project; // the project's settings form, shown in the home room's settings
// Archiving or reopening a project in Settings: take its new state from the server now, as the event that follows would.
settings.project.onLifecycle = async projectID => {
  const generation = sessionGeneration;
  const projects = await request('/api/projects'); if (generation !== sessionGeneration) return;
  const project = projects.find(item => item.id === projectID);
  if (!project) return;
  await sidebar.addProject(project); if (generation !== sessionGeneration) return;
  const open = chat.room && sidebar.rooms.get(chat.room.id);
  if (open && open.project_id === projectID) chat.setRoomFacts(open);
  settings.project.load(projectID);
};
settings.project.onRemoved = async projectID => { await projectRemoved(projectID); };
settings.onRights = () => applyRights();
document.addEventListener('aimebu:open-settings', event => settings.open(event.detail?.section || '', event.detail));
if (nativeMode) window.aimebuNativeOpenSettings = () => { if (settings.userID) void settings.open(''); }; // the shell's menu item: like the Cmd+, shortcut, only with a session
const importWizard = new LazyImportWizard(() => {
  const generation = sessionGeneration;
  return () => generation === sessionGeneration;
});
// No room selected: the composer, members and room controls give way to a card that says what to do next.
// The card's line and button are Preact (web/js/pages/shell/empty-state.js) in the static host of index.html.
const emptyState = mountEmptyState(document.querySelector('#chat-empty-host'), {
  onFirst: () => onboarding.show(),
  onRooms: () => { if (matchMedia('(max-width: 700px)').matches) setRoomsOpen(true); else setRoomsCollapsed(false); },
});
function setChatOpen(open) {
  appView.classList.toggle(chatOpen, open);
}
function refreshEmptyState() {
  const none = !chat.room;
  appView.classList.toggle('no-room', none);
  if (!none) return;
  // With no room open a phone shows the room list, not a chat pane that has nothing to show.
  setChatOpen(false);
  // The button is for reaching a room list that is not already on screen: on a phone the list is what a no-room start shows
  // (the chat slides over it only once a room opens), on a desktop it is the collapsed column.
  const roomsVisible = matchMedia('(max-width: 700px)').matches
    ? !appView.classList.contains(chatOpen) || appView.classList.contains('rooms-open')
    : !appView.classList.contains('rooms-collapsed');
  emptyState.set(sidebar.projects.size === 0, roomsVisible);
}
chat.onEmptyChange = refreshEmptyState;
async function createFirstProject({ name, folder }) {
  const generation = sessionGeneration;
  const project = await request('/api/projects', { method: 'POST', body: { name, folder } });
  if (generation !== sessionGeneration) return;
  // The server creates every project with its home room and a "general" task room beside it. Work starts in the home room: the leader there
  // opens a task room for each request.
  await sidebar.addProject(project);
  if (generation !== sessionGeneration) return;
  const home = [...sidebar.rooms.values()].find(room => room.project_id === project.id && room.kind === 'home');
  if (home) await selectRoom(home);
}
// Whether some approved, connected machine has a harness that can start an agent now and a model to start it with; the onboarding
// offers Spawn only then. The owner and admins read every machine, anyone else the machines of the open room's project.
async function anyHarnessReady() {
  const project = chat.room?.project_id;
  if (!rights.admin && !project) return true;
  const machines = (await request(rights.admin ? '/api/machines' : `/api/machines?project_id=${encodeURIComponent(project)}`)).machines || [];
  for (const machine of machines.filter(item => item.approved && !item.revoked_at && item.connected !== false)) {
    const catalog = await request(`/api/spawn-catalog?machine_id=${encodeURIComponent(machine.id)}`);
    if ((catalog?.tools || []).some(tool => tool.available && (tool.models || []).length)) return true;
  }
  return false;
}
// Skipping the harness step is a preference of the account, so it holds on every browser until a harness exists. `harnessSkipStored` is what
// the server holds for whoever is signed in. `generation` is the session a decision was made in: after a sign-out or another person signing in,
// the answer no longer belongs to the account now signed in, so nothing is sent (as a queued preference save is dropped).
let harnessSkipStored = false;
const setHarnessSkipped = async (skipped, generation = sessionGeneration) => {
  if (generation !== sessionGeneration) return;
  const before = harnessSkipStored; harnessSkipStored = skipped;
  try { await request('/api/me/preferences', { method: 'PUT', body: { preferences: { [HARNESS_SKIP_PREFERENCE]: skipped ? '1' : '0' } } }); } catch (error) { if (generation === sessionGeneration) harnessSkipStored = before; throw error; }
};
// Onboarding or Settings sees a harness that can start an agent: a skip from earlier no longer applies, so it is reset now rather than at the
// next sign-in (a later removal of every harness then offers the step again).
const harnessSeen = () => { if (harnessSkipStored) void setHarnessSkipped(false).catch(() => {}); };
settings.harnessSettings.onReady = harnessSeen;
const onboarding = new LazyOnboarding({ create: createFirstProject, spawn: () => agents.openSpawn(), harnessReady: anyHarnessReady, canSetUp: () => rights.owner, onSkip: () => setHarnessSkipped(true), onReady: harnessSeen });
const resumeStep = () => {
  const step = savedPreference('onboarding_step', currentUser);
  return step === 'how' || (step === 'harnesses' && rights.owner);
};
// The empty-pool popup: checked at login and whenever the server says a room started using a role with an empty pool (pool_gap_detected).
const poolGaps = new LazyPoolGaps(projectID => rights.admin || ['owner', 'operator'].includes(chat.projectRole(projectID)), () => onboarding.open || importWizard.open);
// Skipping or postponing the v1 import closes its dialog; with no project yet, or a saved Harnesses/How step to resume, the onboarding takes its place.
importWizard.onClose(() => { if (!appView.hidden && !onboarding.open && (sidebar.projects.size === 0 || resumeStep())) onboarding.show(); });
const usagesPopover = new UsagesPopover(settings.source, () => settings.open('usages'), () => rights.owner);
// An Inbox usage alert's "Open Usages": leave the Inbox for the chat and show the side panel the top-bar toggle opens.
inbox.openUsages = item => { inbox.hide(); return usagesPopover.show(item && { provider: item.provider, profile: item.profile }); };
inbox.setUsageList(() => settings.source.list());
const brandVersion = new BrandVersion();
const topbarMenu = new TopbarMenu();
new ColumnResize();
const roomMenu = new RoomMenu();
const knowledge = new LazyKnowledge(() => ({ projects: [...sidebar.projects.values()], selectedProjectID: chat.room?.project_id }), () => chat.room, chat.openCrumb);
inbox.store.openMemoryReview = id => knowledge.openRecord('review', '', id);
chat.onOpenAppRef = ref => {
  const target = parseAppRef(ref);
  if (!target) return;
  if (target.kind === 'inbox') { inbox.show(); void inbox.refresh({ notify: false }).then(() => inbox.focusItem(target.id)); }
  else if (target.kind === 'memory') void knowledge.openRecord(target.scope, target.scopeId, target.id, sidebar.rooms.get(target.scopeId), target.rev);
};
const handbook = new LazyHandbook(projectID => sidebar.projects.get(projectID)?.name || '');
chat.openProjectMemory = projectID => knowledge.openProject('project', projectID);
chat.openTaskNotes = () => knowledge.openTask();
let stream;
let startupController;
let sessionGeneration = 0;
let roomSelectionGeneration = 0;
let selectionsInFlight = 0;

function cancelStartup() {
  startupController?.abort();
  startupController = null;
  importWizard.close();
}
function resetWorkspace() {
  resetQuickReactions();
  nativeRoomReady = false;
  delete appView.dataset.harnessOffer; // the next sign-in's offer is not yet decided
  endLazySession(); // calls queued for the session that ends (an Onboarding to show, a refresh) are dropped
  cancelStartup();
  sessionGeneration++;
  agentsLossReset = ''; agentsSourceLoss = '';
  stream?.stop(); stream = null;
  presence.stop();
  sidebar.reset(); chat.reset(); teamFlowHome.reset(); inbox.reset(); agents.reset(); knowledge.setRoom(null); handbook.setRoom(null);
  health.ticket++;
  systemEvents.reset(); messageDebug.reset();
  onboarding.close(); // its card covers the viewport, so it must not outlive the session (it would sit over the sign-in page)
  closeEverythingOpen();
}

// Signing out (or a 401 that sends the person to the sign-in page) leaves nothing of the session on screen: a modal dialog (Settings, a form) would stay
// :modal over the sign-in view and keep showing signed-in content, and an open popover, menu or drawer is part of the session too. The shared question
// dialog is answered "no" (closing it from outside would leave its promise pending), and Settings pages are cleared, unsaved edits included.
function closeEverythingOpen() {
  cancelAppDialogs();
  for (const dialog of document.querySelectorAll('dialog[open]')) dialog.close();
  usagesPopover.close(false); usagesPopover.reset();
  health.setOpen(false, false);
  topbarMenu.store.setOpen(false);
  roomMenu.store.close();
  setChatOpen(false);
  setRoomsOpen(false);
  agents.setMobileOpen(false);
  settings.resetSession();
}

function setRoomsOpen(open) {
  appView.classList.toggle('rooms-open', open);
  document.querySelector('#rooms-toggle').setAttribute('aria-expanded', String(open));
  document.querySelector('#back').setAttribute('aria-expanded', String(open));
  if (open) agents.setMobileOpen(false);
  else queueMicrotask(markOpenRoomRead);
  refreshEmptyState(); // the empty card's button follows the list it would open
}
// The room the address names, or '' when it names none (or is not a valid escape sequence).
const TURN_STATE_EVENTS = new Set(['turn_dispatch_requested', 'turn_dispatch_cancelled', 'turn_never_started', 'turn_process_exit', 'turn_finished', 'turn_lost']);
// Settings, a room's settings and a project's settings each own an address of their own (#settings/..., #room/<id>/settings/..., #project/<id>/settings/...).
function ownsAddress(room = chat.room) {
  if (parsePath(location.hash)) return true;
  const address = settingsAddress(location.hash);
  return !!(address && room && (address.kind === 'room' ? address.id === room.id : room.kind === 'home' && address.id === room.project_id));
}
// History can return to another room's settings after the person has switched rooms. Keep the address in step with the room on screen.
window.addEventListener('popstate', () => {
  if (settingsAddress(location.hash) && chat.room && !ownsAddress(chat.room)) {
    history.replaceState(null, '', `${location.pathname}${location.search}#${encodeURIComponent(chat.room.id)}`);
    return;
  }
  if (ownsAddress()) return;
  const id = roomInAddress();
  if (id && id !== chat.room?.id) void openReferencedRoom(id, false);
  else if (!id && chat.room) history.replaceState(null, '', `${location.pathname}${location.search}#${encodeURIComponent(chat.room.id)}`);
});
function roomInAddress() {
  const room = settingsAddress(location.hash);
  if (room) return room.kind === 'room' ? room.id : ''; // a project's settings address names its home room, found once the rooms are listed (addressProjectHome)
  try { const hash = decodeURIComponent(location.hash.slice(1)); return parsePath(hash) ? '' : hash; } catch { return ''; } // a settings address is not a room
}
function addressProjectHome() {
  const address = settingsAddress(location.hash);
  return address?.kind === 'project' ? [...sidebar.rooms.values()].find(room => room.project_id === address.id && room.kind === 'home') : undefined;
}
function rememberedRoom() { try { return localStorage.getItem('aimebu2.lastRoom') || ''; } catch { return ''; } }
async function openReferencedRoom(id, push) {
  const target = sidebar.rooms.get(id);
  if (!target) { chat.say('That room is no longer available.'); if (!push && chat.room) history.replaceState(null, '', `${location.pathname}${location.search}#${encodeURIComponent(chat.room.id)}`); return false; }
  const previous = chat.room, selection = roomSelectionGeneration;
  if (push) history.pushState(null, '', `${location.pathname}${location.search}#${encodeURIComponent(id)}`);
  try {
    if (await selectByPerson(target, undefined, { keepShown: true })) return true;
  } catch (error) { captureError(error, 'room reference'); }
  // Another selection began while this one ran (a click, a history step, a second link): it owns the screen and the address now, so putting the
  // previous room back or closing would undo it.
  if (roomSelectionGeneration !== selection + 1) return false;
  if (previous && chat.room?.id !== previous.id) {
    try { await selectByPerson(previous); } catch (error) { captureError(error, 'room reference restore'); }
  }
  if (!previous || chat.room?.id !== previous.id) closeOpenRoom();
  else { sidebar.setActive(previous.id); history.replaceState(null, '', `${location.pathname}${location.search}#${encodeURIComponent(previous.id)}`); }
  chat.say('That room could not be opened. Try again.');
  return false;
}
// A person's click on a room (the list, a breadcrumb, a notification). A room that cannot be opened because the server cannot be reached says so on the
// chat's error line, in words, and the person tries again; left to reject, it would be an unhandled error and no message at all.
function selectByPerson(room, messageID, options) {
  return selectRoom(room, messageID, options).catch(error => {
    if (!isNetworkError(error)) throw error;
    chat.say('The server cannot be reached. Try again in a moment.');
    return false;
  });
}
async function selectRoom(room, messageID, options) {
  selectionsInFlight++;
  try { return await openRoom(room, messageID, options); } finally { selectionsInFlight--; }
}
// `listed`: the project's rooms were read a moment ago (the sign-in snapshot just did), so reading them again would only add a round trip.
// `keepShown`: a room that cannot be opened is dropped from the list with a notice, and nothing else moves (the caller puts the room that was shown back).
async function openRoom(room, messageID, { listed = false, keepShown = false } = {}) {
  const generation = sessionGeneration;
  const selection = ++roomSelectionGeneration;
  const current = () => generation === sessionGeneration && selection === roomSelectionGeneration;
  inbox.hide();
  setRoomsOpen(false);
  // The roster of the destination reads alongside its project list, so the cached cards can give way to fresh ones before the
  // room has even set up, and a room not seen this session starts loading with no cards.
  agents.prefetch(room);
  try { if (!listed) await sidebar.refreshProject(room.project_id); } catch (error) {
    // The project itself is gone (or no longer reachable): it leaves the list, as when its removal arrives live. A chat between agents
    // belongs to no project, so a failed read of their list proves nothing about it: the room opens from what is already known.
    if (!sidebar.isAgentChatProject(room.project_id)) {
      if (![403, 404].includes(error?.status) || !current()) throw error;
      await projectRemoved(room.project_id);
      return false;
    }
  }
  if (!current()) return false;
  room = sidebar.rooms.get(room.id) || room;
  handbook.setRoom(room);
  sidebar.setActive(room.id);
  inbox.setRoom(room);
  // An older agent-list request must not restore spawn controls for the
  // previous room while this room's messages are still loading.
  agents.setRoomFacts(room);
  if (!ownsAddress(room)) history.replaceState(null, '', `${location.pathname}${location.search}#${encodeURIComponent(room.id)}`); // settings of this room own the address
  try { localStorage.setItem('aimebu2.lastRoom', room.id); } catch { /* private mode: nothing to remember */ }
  teamFlowHome.setRoom(room);
  // Chat establishes the destination before the agent list starts in the same turn: the roster read must not hold up
  // the messages, the room switch or a message jump, and its failures belong to the panel, not to room access.
  const chatOpening = chat.open(room);
  const rosterOpening = agents.setRoom(room);
  rosterOpening.catch(error => { if (current()) captureError(error, 'room.open.agents'); });
  try { await chatOpening; } catch (error) {
    // Take only the failed selection's work away: a newer selection owns the screen and keeps its roster.
    if (!current()) { agents.abandonRoom(room.id); return false; }
    agentsLostTarget(room.id);
    // The room was removed (or taken away) after the list was read, in another tab or by another person: say so and go to the project's home
    // room. A 403 is the same: the person no longer reaches it.
    if (![403, 404].includes(error?.status)) throw error;
    handbook.setRoom(null);
    if (keepShown) { showToast(`${room.title || 'That room'} no longer exists.`); sidebar.forgetRoom(room.id); sidebar.refreshProject(room.project_id).catch(() => {}); return false; }
    await roomGone(room);
    return false;
  }
  if (!current() || chat.room?.id !== room.id) return false;
  knowledge.setRoom(room);
  setChatOpen(true);
  queueMicrotask(markOpenRoomRead);
  if (messageID) await chat.jumpToMessage(messageID);
  if (!current()) return false;
  return true;
}
// Brings the open room up to date in place (see Chat.syncInPlace). False when it cannot be read any more, which the caller answers by opening it
// the ordinary way.
// Resolves 'synced', 'gone' (the room cannot be read any more: open it the ordinary way, which says so) or 'stale' (the session it began in ended
// meanwhile: nothing more is done for it).
async function syncOpenRoom(room, generation = sessionGeneration) {
  const selection = roomSelectionGeneration;
  const current = () => generation === sessionGeneration && selection === roomSelectionGeneration && chat.room?.id === room.id;
  chat.setRoomFacts(room); agents.setRoomFacts(room); inbox.setRoom(room); knowledge.setRoom(room); handbook.setRoom(room);
  const chatSync = chat.syncInPlace();
  const rosterSync = Promise.resolve(agents.refresh()).catch(error => { if (current()) captureError(error, 'room.sync.agents'); return false; });
  try { await chatSync; } catch (error) {
    if (!current()) return 'stale';
    if ([403, 404].includes(error?.status)) return 'gone';
    throw error;
  }
  void rosterSync;
  return current() ? 'synced' : 'stale';
}
async function snapshot(generation = sessionGeneration, cursor = request('/api/events/cursor')) {
  // Take the cursor before the HTTP snapshots. Events committed while those
  // reads run are caught by the socket; its replay is coalesced on ready.
  // (A sign-in asks for it earlier still, beside the preferences, which only saves a round trip.)
  const { seq } = await cursor;
  if (generation !== sessionGeneration) return null;
  // A room the reader opens while the snapshot loads is newer than the room this snapshot would restore. Re-selecting
  // the old one would bump the selection generation and silently cancel the reader's navigation (a new private chat
  // stayed on the previous room when a resync landed in the same moment).
  const selection = roomSelectionGeneration;
  sidebar.expect(roomInAddress(), rememberedRoom());
  await sidebar.load();
  if (generation !== sessionGeneration) return null;
  if (selection === roomSelectionGeneration && selectionsInFlight === 0) {
    const remembered = rememberedRoom();
    // A room that is open here but gone from the lists gives way to its project's home room.
    const open = chat.room;
    const home = open && !sidebar.rooms.has(open.id) ? [...sidebar.rooms.values()].find(room => room.project_id === open.project_id && room.kind === 'home') : null;
    const selected = home || sidebar.rooms.get(chat.room?.id || roomInAddress()) || addressProjectHome() || (sidebar.rooms.get(remembered)?.hidden ? undefined : sidebar.rooms.get(remembered));
    // A room that is open and still listed is brought up to date where it is, not opened again: opening it again throws away the reader's place,
    // the history they loaded and the thread they have open. If it can no longer be read (removed, or taken away), the reopen below says so.
    const synced = selected && chat.room?.id === selected.id && !home ? await syncOpenRoom(selected, generation) : '';
    if (synced === 'stale') return null;
    if (synced === 'synced') { /* done */ }
    else if (selected) await selectRoom(selected, undefined, { listed: true });
    else if (chat.room && !sidebar.rooms.has(chat.room.id)) closeOpenRoom(); // the last project is gone: nothing is left to show
    // With nothing to restore (no address, and the remembered room gone or never set) no room opens: the empty state says to pick one.
  }
  if (generation !== sessionGeneration) return null;
  sidebar.releaseFolds(); // a room was opened above if there was one: only now may the projects fold (the one holding the open room does not)
  refreshEmptyState();
  return seq;
}
async function resync(generation = sessionGeneration) {
  const seq = await snapshot(generation);
  if (generation !== sessionGeneration || seq === null) return null;
  await Promise.all([inbox.refresh({ notify: false }), health.refresh()]);
  if (generation !== sessionGeneration) return null;
  return seq;
}
async function signedIn(session) {
  resetWorkspace();
  const generation = sessionGeneration;
  let startupExpired = false;
  let preStreamTimedOut = false;
  const active = () => generation === sessionGeneration;
  const startupAbort = new AbortController();
  const startupActive = () => active() && !startupExpired && !startupAbort.signal.aborted;
  let harnessOffer = Promise.resolve(); // the sign-in's Harnesses offer, which is decided after the page is shown (see data-harness-offer below)
  startupController = startupAbort;
  // The reads the sign-in is about to make one after another start now beside the preferences: the event cursor (it only has to be taken before the
  // project and room lists, which come after), and the newest page of the room the page will most likely open (the one in the address, else the last).
  // The page is read only once the cursor is in: whatever changes in that room after the cursor comes through the event stream, which a page read
  // before it could miss. (The first sign-in waits behind the welcome, which can take long, so it starts nothing early.)
  const cursor = session.first_run ? undefined : request('/api/events/cursor');
  cursor?.then(() => chat.prefetchLatest(roomInAddress() || rememberedRoom()), () => {});
  setSession(session); void showBuildVersion(request, document.querySelector('#build-version'), info => void startTelemetry(info?.sentry)).then(version => { if (!pageBuild) pageBuild = version; }); void retention.load(); void agentIsolation.load(); presence.start(); const storedPreferences = await loadPreferences(session.id || session.user_id); if (!active()) return;
  // The person's date and time settings go to the one formatter before anything renders, so every absolute time from the first paint on follows them.
  applyTimeSettings({ zone: storedPreferences?.time_zone, locale: storedPreferences?.time_format, hour12: storedPreferences?.time_hour12 });
  // The browser's zone is reported for the agents (their fallback when the person has chosen none): one save when it differs from the last report.
  const zone = detectedZone();
  if (zone && storedPreferences?.browser_time_zone !== zone) { void request('/api/me/preferences', { method: 'PUT', body: { preferences: { browser_time_zone: zone } } }).catch(() => {}); } void loadQuickReactions(); harnessSkipStored = storedPreferences?.[HARNESS_SKIP_PREFERENCE] === '1'; settings.setUser(session.id || session.user_id); settings.setRights(rights); applyRights(); systemEvents.setUser(); chat.applyMarkdownMode(); notificationBanner.reset(storedPreferences?.[BANNER_DISMISSED_PREFERENCE] === '1'); void updateBanner.setAccount(rights); document.title = 'aimebu'; signin.hide(); void poolGaps.check();
  // The owner's first sign-in on an install shows the welcome once; the app waits behind it.
  if (session.first_run) { try { await (await import('./pages/setup/welcome.js')).showWelcome(() => request('/api/welcome/seen', { method: 'POST', body: {} })); } catch (error) { reportChunkFailure(error, 'welcome'); /* the welcome is skipped, not the sign-in */ } if (!active()) return; }
  // The owner is asked about error reports once (after the welcome on a new install, or on the first sign-in after an update brought them).
  if (session.telemetry_prompt) { await askTelemetryConsent(request, formDialog); if (!active()) return; }
  setStartupState('loading'); appView.hidden = false;
  const expireStartup = () => {
    if (!startupActive()) return;
    startupExpired = true; startupAbort.abort(); setStartupState('timeout');
  };
  // HTTP snapshots and inbox reads run before the stream exists. Bound that
  // phase separately so a stuck read still exposes Retry.
  const preStreamDeadline = setTimeout(() => {
    if (!active()) return;
    preStreamTimedOut = true;
    setStartupState('timeout');
  }, 30000);
  let startupDeadline;
  let startupSucceeded = false;
  try {
    const seq = await snapshot(generation, cursor);
    if (!active() || seq === null) return;
    if (['mock_inbox', 'mock_delivery', 'mock_resolved'].some(key => new URLSearchParams(location.search).has(key))) {
      const room = (new URLSearchParams(location.search).has('mock_delivery') && chat.room) || (rooms => rooms.find(item => item.kind === 'task' && item.title !== 'general') || rooms.find(item => item.kind === 'task'))([...sidebar.rooms.values()]); // the mocks point at a room with work in it, not the empty general every project starts with
      if (room) { const messages = await request(`/api/rooms/${room.id}/messages?after=0&limit=1`); if (!active()) return; inbox.source.setLocation(room.project_id, room.id, messages[0]?.id || ''); }
    }
    // Independent reads, so they run together rather than one after the other.
    await Promise.all([inbox.refresh({ notify: false }), health.refresh()]);
    if (!active()) return;
    systemEvents.load();
    stream = new EventStream(async event => {
      if (!active()) return;
      const agentsEpoch = agents.source.epoch;
      if (event.kind === 'snapshot_required') { await resync(generation); return; }
      if (event.kind === 'pool_gap_detected') void poolGaps.check();
      let payload = {}; try { payload = JSON.parse(event.payload_json); } catch {}
      if (event.kind === 'project_created' || event.kind === 'project_updated' || event.kind === 'project_archived' || event.kind === 'project_reopened') { const projects = await request('/api/projects'); if (!active()) return; const project = projects.find(p => p.id === event.project_id); if (project) { await sidebar.addProject(project); if (!active()) return; refreshEmptyState(); const open = chat.room && sidebar.rooms.get(chat.room.id); if (open && open.project_id === event.project_id && event.kind !== 'project_created') { chat.title.textContent = open.title; chat.setRoomFacts(open); teamFlowHome.refreshIfProject(event.project_id); } if (event.kind === 'project_updated' && settings.project.store.projectID.peek() === event.project_id) void settings.project.store.flow.load(event.project_id); } }
      // The person's own read position moved (a mark here, or in another tab or device; the server sends this event to that person's sessions only):
      // read the counts, without marking the open room read again, which would undo a Mark unread made elsewhere.
      else if (event.kind === 'read_cursor_moved' && payload.user_id === currentUser) { sidebar.scheduleRefresh(event.project_id, 1000, { mark: false }); if (active() && event.room_id && event.room_id === chat.room?.id) void agents.refresh(); } // the agent cards' "finished, not yet seen" follows this person's cursor
      else if (event.kind === 'room_preference_changed' && payload.user_id === currentUser) sidebar.scheduleRefresh(event.project_id);
      else if (event.kind === 'room_removed') await roomRemoved(event.project_id, payload.room_id);
      else if (event.kind === 'project_removed') await projectRemoved(payload.project_id);
      else if (event.kind === 'room_created' || ['room_renamed', 'room_closing', 'room_closed', 'room_reopened', 'room_close_cancelled', 'room_close_blocked'].includes(event.kind)) {
        sidebar.scheduleRefresh(event.project_id, 1000, { after: () => {
          if (!active()) return;
          if (event.kind === 'room_close_blocked') chat.showCloseBlocked(event.room_id, payload.reason);
          // A rename of any room of the open room's project redraws it too: the header's path names the rooms above it.
          if (chat.room?.id === event.room_id || (event.kind === 'room_renamed' && chat.room?.project_id === event.project_id)) {
            const room = sidebar.rooms.get(chat.room.id) || chat.room;
            chat.setRoomFacts(room); agents.setRoomFacts(room);
          }
        } });
        if (!active()) return;
        if (event.kind !== 'room_created') await inbox.refresh();
      }
      else if (event.kind === 'message_created' || event.kind === 'room_member_joined' || event.kind === 'room_member_left') {
        // The room's own level decides before the list refreshes; the room being read, in a focused tab, needs no alert.
        if (event.kind === 'message_created') notifications.message(payload, sidebar.rooms.get(event.room_id), sidebar.projects, currentUser, watchingRoom({ openRoomID: chat.room?.id, roomID: event.room_id, inboxOpen: !inbox.view.hidden, visible: document.visibilityState === 'visible', focused: document.hasFocus(), covered: drawerCoversChat() }));
        sidebar.scheduleRefresh(event.project_id, 1000, { after: () => {
          if (!active()) return;
          if (chat.room?.id === event.room_id) chat.setRoomFacts(sidebar.rooms.get(event.room_id) || chat.room);
        } });
        if (!active()) return;
        if (event.kind !== 'message_created' && chat.room?.id === event.room_id) agents.refreshPresence(); // the member list on show follows who is in the room
        if (chat.room?.id === event.room_id) {
          chat.setRoomFacts(sidebar.rooms.get(event.room_id) || chat.room);
          if (event.kind === 'message_created') await chat.fetchMessage(payload.message_id);
        }
      }
      // A system notice rewritten in place never changes the room's last non-system message, which is all the sidebar preview shows.
      else if (event.kind === 'message_updated' && chat.room?.id === event.room_id) await chat.syncInPlace();
      // A task room's status says whether an agent is working in it, so a turn starting or ending redraws that project's rooms — and so does a long command starting or ending, which counts as work too.
      else if ((TURN_STATE_EVENTS.has(event.kind) || event.kind === 'command_started' || event.kind === 'command_finished') && event.project_id && (!event.room_id || sidebar.rooms.get(event.room_id)?.kind === 'task')) sidebar.scheduleRefresh(event.project_id);
      else if (event.kind === 'reaction_changed' && (chat.nodes.has(payload.message_id) || chat.threadEntryIDs.has(payload.message_id))) await chat.refreshReactions(payload.message_id);
      else if (event.kind === 'human_presence_changed') agents.refreshPresence();
      if ((event.kind === 'project_member_changed' || event.kind === 'user_invite_redeemed') && chat.room && chat.room.project_id === event.project_id) { chat.loadMentionLogins(chat.room, true); if (event.kind === 'project_member_changed') agents.refreshPresence(); } // a role change shows on the open member cards
      if (!active()) return;
      if (event.room_id && event.room_id === chat.room?.id && ['room_read_changed', 'message_created', 'turn_recorded', 'turn_process_exit', 'turn_finished'].includes(event.kind)) receipts.schedule();
      if (event.kind.startsWith('inbox_item_')) { await inbox.source.changed?.(); if (active() && event.project_id) sidebar.scheduleRefresh(event.project_id); }
      if (['limit_guard_soft', 'limit_guard_hard', 'limit_guard_clear', 'limit_guard_reached'].includes(event.kind)) {
        await inbox.refresh().catch(() => {});
        void health.refreshLimits();
      }
      if (event.kind === 'update_status') void updateBanner.refresh();
      if (!active()) return;
      if ((event.agent_id && agents.cards.has(event.agent_id)) || event.kind.startsWith('inbox_item_') || event.kind.startsWith('machine_')) health.schedule();
      knowledge.onEvent(event);
      systemEvents.onEvent(event);
      await agents.source.onEvent?.(event, agentsEpoch);
    }, () => resync(generation), state => {
      if (!active()) return;
      if (state === 'Live') retryStale();
      shellStatus.connection(state === 'Live' ? 'Connected' : 'Disconnected');
    }, seq);
    stream.baseline = () => pageBuild; stream.onVersionChange = () => updateBar.show();
    stream.onUsagesUpdated = () => { if (active()) { settings.usagesChanged(); usagesPopover.changed(); void inbox.usagesChanged(); } };
    const refreshInboxAlerts = () => {
      if (!active()) return;
      inbox.refresh().catch(() => {});
      if (rights.owner) void health.refreshLimits();
    };
    stream.onInboxAlertsUpdated = refreshInboxAlerts;
    stream.onReconnect = refreshInboxAlerts;
    stream.start();
    clearTimeout(preStreamDeadline);
    // A slow read can still recover; the first-run import decision remains
    // part of startup even after the Retry state becomes visible.
    if (!preStreamTimedOut) startupDeadline = setTimeout(expireStartup, 10000);
    // The v1 import is the owner's; nobody else asks (a 403 on every sign-in).
    if (rights.owner) try { await importWizard.maybeOpen(startupAbort.signal, active); } catch (error) { if (startupActive()) { console.error('v1 import status:', error); captureError(error, 'startup.import-status'); } }
    if (!startupActive()) return;
    refreshEmptyState();
    // The last step of the first run: with no project yet (nothing imported, or the import skipped) the owner makes the first one. A saved
    // Harnesses or How step is resumed even when a project already exists; an import still goes first.
    const resume = resumeStep();
    if (!importWizard.open && (sidebar.projects.size === 0 || resume)) { onboarding.show(); poolGaps.yield(); }
    if (signin.pendingInvite) signin.openDialog();
    startupSucceeded = true;
    // Once the page is up, the screens a session is likely to open are fetched when the browser is idle, so opening one is instant in practice.
    prefetchWhenIdle([() => import('./settings-dialog.js'), () => import('./pages/knowledge/page.js'), () => import('./pages/project/handbook-view.js'), () => import('./pages/project/team-setup-page.js')]);
    // Items already waiting for the person are something that needs them too: the bar is offered once, the first time.
    if (inbox.items?.length) notificationBanner.attention();
    // The owner, with no harness that has a model, is offered the Harnesses step (after a v1 import, which carries no harness over; on
    // a first sign-in from another browser; when every harness was removed): nothing can be spawned without one. The answer comes from the
    // server, and so does a skip. Outside the startup deadline: a slow supervisor must not turn a loaded workspace into a timeout.
    if (!importWizard.open && !onboarding.open && sidebar.projects.size > 0 && !resume) {
      if (rights.owner) onboarding.preload(); // only the owner is offered the Harnesses step, so only the owner's page has a use for its chunk
      harnessOffer = offerHarnessSetup({
        user: currentUser, canSetUp: rights.owner, skipped: harnessSkipStored, configured: () => anyHarnessConfigured(request),
        show: async () => { if (active() && !onboarding.open) { await onboarding.showHarnesses('harness-only'); poolGaps.yield(); } }, setSkipped: value => setHarnessSkipped(value, generation),
      }).catch(error => { if (active()) { console.error('harness setup:', error); captureError(error, 'startup.harness-setup'); } });
      poolGaps.yield(); // the offer's card, like the onboarding, sits over the page: the empty-pool popup waits
    }
  } catch (error) {
    if (!active()) return;
    if (error.status === 401 || error.status === 403) {
      resetWorkspace(); clearSession(); document.title = 'aimebu';
      appView.hidden = true; void signin.show();
      return;
    }
    console.error('workspace startup:', error);
    captureError(error, 'startup');
    setStartupState('timeout');
  } finally {
    clearTimeout(preStreamDeadline);
    clearTimeout(startupDeadline);
    if (startupSucceeded && startupActive()) { setStartupState('ready'); nativeRoomReady = true; void openPendingNativeRoom(); void openPendingNativeInboxItem(); }
    // The page is ready before the Harnesses offer is decided (it asks the server, then the step's chunk is fetched): data-harness-offer="settled" says that
    // the card, if there is one, is on screen by now, so a script that clears the card on sign-in (the UI tests) does not race its arrival.
    if (startupSucceeded && startupActive()) void harnessOffer.finally(() => { if (active()) appView.dataset.harnessOffer = 'settled'; });
  }
}
const projectDialog = document.querySelector('#project-dialog');
// The dialog's form is Preact (web/js/pages/project/new-project.js); the adapter keeps the open state and the error line.
const newProject = mountNewProject(projectDialog, {
  onHome: () => rights.hostHome,
  onCreate: async (form, createFolder) => {
    const generation = sessionGeneration;
    newProject.say('');
    const name = form.elements.name.value.trim();
    const folder = form.elements.folder.value.trim();
    if (!name || !folder) {
      newProject.say('Enter a project name and folder path.');
      (name ? form.elements.folder : form.elements.name).focus();
      return;
    }
    try {
      const project = await request('/api/projects', { method: 'POST', body: { name, folder, create_folder: !!createFolder } });
      if (generation !== sessionGeneration) return;
      newProject.reset(); newProject.close();
      const rooms = await sidebar.addProject(project); if (rooms[0]) await selectRoom(rooms[0]);
    } catch (error) { if (generation === sessionGeneration) newProject.say(error.message, error.code === 'folder_missing'); }
  },
});
// Creating a project is the owner's and the admins'; for anyone else the button is off, with the reason, instead of ending in a 403.
function applyRights() {
  const button = document.querySelector('#project-open'), allowed = rights.owner || rights.admin, label = allowed ? 'New project' : 'Only the owner or an admin can create projects';
  button.disabled = !allowed; button.title = label; button.setAttribute('aria-label', label);
}
document.querySelector('#project-open').addEventListener('click', () => newProject.open());
// A call that finds the session gone (a 401 while signed in) sends the page to sign-in once, as signing out does; the timers that poll stop with the app view
// (they only run while it is shown), and the event stream is stopped by the reset. The rejection that reaches a caller nobody waits for is not an error to report.
onSessionLost(() => { if (appView.hidden && !currentUser) return; resetWorkspace(); clearSession(); document.title = 'aimebu'; appView.hidden = true; void signin.show(); });
window.addEventListener('unhandledrejection', event => { if (isSessionLost(event.reason)) { event.preventDefault(); event.stopImmediatePropagation(); } });
document.querySelector('#logout').addEventListener('click', async () => { cancelStartup(); try { await request('/api/logout', { method: 'POST' }); } finally { resetWorkspace(); clearSession(); document.title = 'aimebu'; appView.hidden = true; void signin.show(); } });
document.querySelector('#inbox-toggle').addEventListener('click', () => { setRoomsOpen(false); agents.setMobileOpen(false); if (!inbox.view.hidden) inbox.hide(); else inbox.show(); });
document.querySelector('#rooms-toggle').addEventListener('click', () => { inbox.hide(); if (matchMedia('(max-width: 700px)').matches) { setChatOpen(true); setRoomsOpen(!appView.classList.contains('rooms-open')); } else { setRoomsCollapsed(!appView.classList.contains('rooms-collapsed')); } });
// Desktop left-panel collapse persists under the v1 localStorage key.
// On a touch tablet (701-900px) only one side panel is open at a time; the panel one closes to make room is not remembered as a choice, but a
// person's own expand or collapse is (see pages/agents/page.js).
const TABLET = matchMedia('(min-width: 701px) and (max-width: 900px) and (pointer: coarse)');
function setRoomsCollapsed(collapsed, remember = true) {
  appView.classList.toggle('rooms-collapsed', collapsed);
  document.querySelector('#rooms-toggle').setAttribute('aria-expanded', String(!collapsed));
  document.querySelector('#edge-rooms').setAttribute('aria-expanded', String(!collapsed));
  if (remember) localStorage.setItem('aimebu_left_collapsed', String(collapsed));
  if (!collapsed && TABLET.matches) document.dispatchEvent(new CustomEvent('side-panel-open', { detail: 'rooms' }));
  refreshEmptyState(); // the empty card's button follows the list it would open
}
document.addEventListener('side-panel-open', event => { if (event.detail === 'agents' && TABLET.matches) setRoomsCollapsed(true, false); });
// With no choice of its own, a narrow window (701-900px) starts with the rooms column collapsed, and that default is not stored; whoever expands
// it keeps it expanded, and a stored choice always wins. (A phone has its rooms panel as an overlay, closed until it is opened.)
const storedLeft = localStorage.getItem('aimebu_left_collapsed');
if (storedLeft === 'true') setRoomsCollapsed(true);
else if (storedLeft === null && matchMedia('(min-width: 701px) and (max-width: 900px)').matches) setRoomsCollapsed(true, false);
document.querySelector('#edge-rooms').addEventListener('click', () => setRoomsCollapsed(true));
document.querySelector('#rooms-close').addEventListener('click', () => setRoomsOpen(false)); // the drawer's own close, on a phone
document.querySelector('#edge-rooms-expand').addEventListener('click', () => setRoomsCollapsed(false));
document.querySelector('#back').addEventListener('click', () => setRoomsOpen(!appView.classList.contains('rooms-open')));
document.querySelector('#rooms-scrim').addEventListener('click', () => setRoomsOpen(false));
document.addEventListener('keydown', event => { if (event.key === 'Escape') { setRoomsOpen(false); agents.setMobileOpen(false); } });
installSwipePanels(swipePanelOpts({
  appView, agents, inbox, setRoomsOpen, setRoomsCollapsed,
}));
document.querySelector('#boot-retry').addEventListener('click', () => location.reload());
try {
  // The first-run owner setup (welcome, setup token, Create owner, theme) runs on /setup, and also on / while the server has no owner and
  // is waiting for its setup token: no session exists yet, and it ends signed in as the new owner.
  const runSetup = async () => {
    let setup;
    try { setup = await import('./pages/setup/page.js'); } catch (error) { reportChunkFailure(error, 'setup'); bootView.hidden = false; throw error; } // the boot view with Retry (the catch below), not a blank page
    return setup.ownerSetup({ views: { token: document.querySelector('#setup-token-view'), owner: document.querySelector('#setup-view'), theme: document.querySelector('#theme-view') } });
  };
  let session = null;
  if (location.pathname === '/setup') { bootView.hidden = true; session = await runSetup(); }
  if (!session) {
    try {
      session = await request('/api/session'); // 200 either way: a 401 here would be a console error on every visit to the sign-in page
      if (session.signed_in === false) throw Object.assign(new Error('not signed in'), { status: 401 });
    } catch (error) {
      if (error.status !== 401) throw error;
      // Not signed in. With no owner yet the page is the setup, not a login that cannot work.
      const status = await request('/api/setup/status').catch(() => null);
      if (!status?.open) throw error;
      bootView.hidden = true; session = await runSetup();
    }
  }
  bootView.hidden = true;
  // The effort switch (AIMEBU_EFFORT, off by default): every control and display checks this one value, which the session carries.
  globalThis.__aimebuEffortEnabled = session?.effort_enabled === true;
  await signedIn(session);
} catch (error) {
  if (error.status === 401) { bootView.hidden = true; void signin.show(); }
  else if (!bootView.hidden) {
    document.querySelector('#boot-status').textContent = 'Could not load workspace.';
    document.querySelector('#boot-retry').hidden = false;
  } else chat.say(error.message);
}
initMobileTabs();
