// The raw-DOM rule (docs/design/frontend-preact.md, "How it ships" and the
// raw-DOM list): web/js draws with Preact, and the raw DOM APIs are banned
// outside the counted allowlist this test enforces. The allowlist has two
// parts: the uses the design doc sanctions, quoted per entry, and a clearly
// marked PENDING block of proposed new entries the leader still has to
// approve (each pinned, so a new use fails here either way). A use outside
// the allowlist, a new file with uses, a grown count or a count that did not
// fall when a use was removed all fail.
'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const web = path.join(__dirname, '..', 'web', 'js');

// Tier 1 — a node is made, moved or destroyed. These names exist only on
// nodes, so every match counts.
const TIER1 = [
  [/\bdocument\.createElement\s*\(/g, 'document.createElement'],
  [/\bcreateElementNS\s*\(/g, 'createElementNS'],
  [/\bimportNode\s*\(/g, 'importNode'],
  [/\.cloneNode\s*\(/g, 'cloneNode'],
  [/\.innerHTML\s*=[^=]/g, 'innerHTML='],
  [/\.outerHTML\s*=[^=]/g, 'outerHTML='],
  [/\.append\s*\(/g, 'append'],
  [/\.appendChild\s*\(/g, 'appendChild'],
  [/\.prepend\s*\(/g, 'prepend'],
  [/\.insertBefore\s*\(/g, 'insertBefore'],
  [/\.insertAdjacentHTML\s*\(/g, 'insertAdjacentHTML'],
  [/\.replaceWith\s*\(/g, 'replaceWith'],
  [/\.replaceChildren\s*\(/g, 'replaceChildren'],
  [/\.before\s*\(/g, 'before'],
  [/\.after\s*\(/g, 'after'],
  [/\.remove\s*\(\s*\)/g, 'remove()'],
];
// Tier 2, certain — a node's content, class, attribute or inline style is
// written. Every match counts.
const TIER2_SURE = [
  [/\.textContent\s*=[^=]/g, 'textContent='],
  [/\.className\s*=[^=]/g, 'className='],
  [/\.classList\.(?:add|remove|toggle|replace)\s*\(/g, 'classList'],
  [/\.setAttribute\s*\(/g, 'setAttribute'],
  [/\.removeAttribute\s*\(/g, 'removeAttribute'],
  [/\.dataset\.[a-zA-Z]+\s*=[^=]/g, 'dataset='],
  [/\.style\.[a-zA-Z]+\s*=[^=]/g, 'style='],
  [/\.style\.(?:setProperty|removeProperty)\s*\(/g, 'style'],
];
// Tier 2, state-ish — hidden, disabled, title and the onevent= handlers. The
// same syntax writes a plain object's field (a store's record, a signal's
// owner), so a match counts only when its receiver reads as a page element;
// the receivers that are known not to be one are listed below. `.value` is
// not enforced: it is signals' state mechanism (`store.x.value = …`) and a
// form field's value alike, indistinguishable by syntax.
const TIER2_STATE = [
  [/\.hidden\s*=[^=]/g, 'hidden='],
  [/\.disabled\s*=[^=]/g, 'disabled='],
  [/\.title\s*=[^=]/g, 'title='],
  [/\bon(?:click|change|input|submit|keydown|keyup|keypress|blur|focus|focusin|pointer[a-z]+|mouse[a-z]+|touch[a-z]+|drag[a-z]*|drop|wheel|scroll|load|error)\s*=/g, 'onevent='],
];
// Receivers that are not page elements: the class's own fields of a state
// object (`this.hidden = …` in a model or store), and the plain records and
// objects the modules pass around. `.value` is not enforced at all: it is
// signals' state mechanism (`store.x.value = …`) and a form field's value
// alike, indistinguishable by syntax.
// Per-file receiver exemptions, scoped to the declarations that justify them:
// `note` in inbox-notifications.js is a `new Notification(...)` instance; `status` in
// pages/banners/model.js is the Permissions API's answer object. A bare-name exemption
// must not hide DOM writes through the same names elsewhere (carol's round-3 check).
const FILE_RECEIVER_EXEMPT = {
  'inbox-notifications.js': /^(?:this\.|)note\.?$/,
  'pages/banners/model.js': /^status\.?$/,
};
// Receivers that are not page elements anywhere: the class's own fields of a state
// object (`this.hidden = …` in a model or store), and the plain records and objects
// the modules pass around. `.value` is not enforced at all: it is signals' state
// mechanism (`store.x.value = …`) and a form field's value alike, indistinguishable by syntax.
const NOT_DOM_RECEIVER = /^(?:this|room|spec)\.?$/;
// The same for the three tier-1 calls a plain object may also carry as its own
// methods: a store's `remove()`, a suggester's `before()` cursor helper.
const NOT_DOM_METHOD = /^(?:this|store)$|\.store$/;

const modules = [];
const walk = folder => { for (const entry of fs.readdirSync(folder, { withFileTypes: true })) { const file = path.join(folder, entry.name); if (entry.isDirectory()) walk(file); else if (entry.name.endsWith('.js')) modules.push(file); } };
walk(web);

const uses = new Map(); // relative path -> { tier1: n, tier2: n, lines: [...] }
for (const file of modules) {
  const rel = path.relative(web, file).split(path.sep).join('/');
  const lines = fs.readFileSync(file, 'utf8').split('\n');
  const found = { tier1: 0, tier2: 0, lines: [] };
  lines.forEach((line, index) => {
    if (/new\s+FormData|new\s+URLSearchParams|searchParams|DataTransfer/.test(line)) return; // form and query builds, not DOM
    const count = (regex, tier, name) => { regex.lastIndex = 0; let match; while ((match = regex.exec(line))) { found[tier]++; found.lines.push(`${rel}:${index + 1} ${name}`); } };
    for (const [regex, name] of TIER1) {
      regex.lastIndex = 0; let match;
      while ((match = regex.exec(line))) {
        if (['remove()', 'before', 'after'].includes(name)) {
          const receiver = (line.slice(0, match.index).match(/([\w$.]+)\s*$/) || [])[1] || '';
          if (NOT_DOM_METHOD.test(receiver)) continue;
        }
        found.tier1++; found.lines.push(`${rel}:${index + 1} ${name}`);
      }
    }
    for (const [regex, name] of TIER2_SURE) count(regex, 'tier2', name);
    for (const [regex, name] of TIER2_STATE) {
      regex.lastIndex = 0; let match;
      while ((match = regex.exec(line))) {
        const receiver = (line.slice(0, match.index).match(/([\w$.]+)\s*$/) || [])[1] || '';
        const exempt = FILE_RECEIVER_EXEMPT[rel] && FILE_RECEIVER_EXEMPT[rel].test(receiver);
        if (NOT_DOM_RECEIVER.test(receiver) || exempt) continue;
        found.tier2++; found.lines.push(`${rel}:${index + 1} ${name} (${receiver || 'no receiver'})`);
      }
    }
  });
  if (found.tier1 || found.tier2) uses.set(rel, found);
}

// The allowlist. Each entry: the file, its tier-1 and tier-2 counts, and the
// line of docs/design/frontend-preact.md that sanctions it. An entry exists
// only for a use the doc lists; anything else belongs in PENDING below.
const ALLOWED = {
  // Each entry: the per-file tier counts and the sanction — for the doc-sanctioned files the section
  // heading plus a quoted key phrase the test verifies exists in docs/design/frontend-preact.md; for
  // the leader-approved classes the approval itself. The test fails when a quoted phrase is not in the
  // doc (outside the tables), or when the doc's own tables disagree with the counts here.
  'app.js': { tier1: 0, tier2: 32, section: 'Step 7: the shell', quote: 'remains imperative orchestration', line: 622 },
  'chat.js': { tier1: 11, tier2: 73, section: 'Raw-DOM files the Preact rule allows + Step 6: chat', quote: 'sets an attribute on', quote2: 'gives the store the DOM work as host methods', line: 429, line2: 574 },
  'code-highlight.js': { tier1: 8, tier2: 8, section: 'Step 6: chat (message content)', quote: 'diff highlighter fill in a layout effect', line: 557 },
  'markdown.js': { tier1: 87, tier2: 35, section: 'Step 6: chat (message content)', quote: 'diff highlighter fill in a layout effect', line: 557 },
  'mermaid-island.js': { tier1: 6, tier2: 11, section: 'Step 6: chat (message content)', quote: 'mermaid draws its SVG', line: 557 },
  'mentions-highlight.js': { tier1: 6, tier2: 5, section: 'Step 6: chat (composer pickers)', quote: 'still raw DOM under the allowlist', line: 587 },
  'room-refs-highlight.js': { tier1: 5, tier2: 5, section: 'Step 6: chat (composer pickers)', quote: 'still raw DOM under the allowlist', line: 587 },
  'visual-plan.js': { tier1: 1, tier2: 0, section: 'Step 6: chat (message content)', quote: 'fillVisualPlan(root, message)', line: 557 },
  'message-usage.js': { tier1: 3, tier2: 1, section: 'Step 6: chat (row decorators)', quote: 'usage popover is a Preact root at the body', line: 578 },
  'composer.js': { tier1: 17, tier2: 10, section: 'Raw-DOM files the Preact rule allows', quote: 'builds the two composer forms', line: 427 },
  'composer-editor.js': { tier1: 9, tier2: 3, section: 'Raw-DOM files the Preact rule allows + Step 6', quote: 'remains the ProseMirror island', line: 585 },
  'composer-input.js': { tier1: 0, tier2: 2, section: 'Step 6: chat (message box)', quote: 'unchanged bridge over the page', line: 585 },
  'live-region.js': { tier1: 0, tier2: 3, section: 'Raw-DOM files the Preact rule allows', quote: 'screen-reader announcer', line: 428 },
  'picker.js': { tier1: 2, tier2: 7, section: 'Step 6: chat (composer pickers)', quote: 'mount host in the composer', line: 587 },
  'ui-variant.js': { tier1: 2, tier2: 12, section: 'Step 7: the shell (top bar widgets)', quote: 'static pill adapter controls', line: 612 },
  'dialogs.js': { tier1: 2, tier2: 2, section: 'Step 7: the shell (shared in-app dialog)', quote: 'which it makes on the first call', line: 620 },
  'folder-field.js': { tier1: 0, tier2: 21, section: 'Step 7: the shell (v1 import wizard)', quote: 'folder field stays an island', line: 619 },
  'import-v1.js': { tier1: 2, tier2: 3, section: 'Step 7: the shell (v1 import wizard)', quote: 'keeps `ImportV1Wizard` as an adapter', line: 619 },
  'lazy-panels.js': { tier1: 0, tier2: 3, section: 'Step 7: the shell (top bar widgets)', quote: 'bridged by the other lazy', line: 610 },
  'settings.js': { tier1: 0, tier2: 4, section: 'Step 2: the other Settings sections', quote: 'keeps the open flow', line: 469 },
  'components/answer-controls.js': { tier1: 4, tier2: 0, section: 'Step 3: Health, Knowledge, Inbox', quote: 'held in an island inside the card', line: 476 },
  'components/context-menu.js': { tier1: 2, tier2: 2, section: 'Step 5: sidebar and navigation (context menus)', quote: 'body-level Preact root holding', line: 538 },
  'pages/mount-host.js': { tier1: 9, tier2: 4, section: '4. UI architecture / Hosts', quote: 'raw-DOM helper a page adapter may use', line: 72 },
  'pages/download-anchor.js': { tier1: 3, tier2: 0, section: '4. UI architecture / Hosts', quote: 'raw-DOM helper a download may use', line: 74 },
  'pages/agents/page.js': { tier1: 0, tier2: 22, section: 'Step 4: agents and members', quote: 'Spawn button stay in', line: 487 },
  'pages/banners/page.js': { tier1: 3, tier2: 3, section: 'Step 7: the shell (three bars)', quote: 'makes its bar', line: 621 },
  'pages/health/page.js': { tier1: 0, tier2: 12, section: 'Step 3: Health, Knowledge, Inbox', quote: 'toggle and count stay in', line: 476 },
  'pages/inbox/page.js': { tier1: 0, tier2: 15, section: 'Step 3: Health, Knowledge, Inbox', quote: 'unsubscribe it returns', line: 476 },
  'pages/knowledge/page.js': { tier1: 0, tier2: 5, section: 'Step 3: Health, Knowledge, Inbox', quote: "the room's one written by the adapter", line: 476 },
  'pages/onboarding/page.js': { tier1: 0, tier2: 1, section: 'Step 7: the shell (onboarding)', quote: 'keeps the `Onboarding` API', line: 596 },
  'pages/room-panel/page.js': { tier1: 1, tier2: 30, section: 'Step 6: chat (room panel)', quote: "writes the header's elements from an effect", line: 565 },
  'pages/setup/page.js': { tier1: 0, tier2: 2, section: 'Step 7: the shell (first-run setup)', quote: "write only that view's", line: 595 },
  'pages/setup/welcome.js': { tier1: 0, tier2: 1, section: 'Step 7: the shell (first-run setup)', quote: "welcome's store and component", line: 595 },
  'pages/shell/page.js': { tier1: 1, tier2: 6, section: 'Step 2: the other Settings sections (settings shell)', quote: 'header and nav are now Preact', line: 468 },
  'pages/shell/highlight.js': { tier1: 0, tier2: 2, section: 'Step 2: the other Settings sections (settings shell)', quote: 'header and nav are now Preact', line: 468 },
  'pages/signin/page.js': { tier1: 0, tier2: 1, section: 'Step 7: the shell (sign-in)', quote: "the dialog's open state", line: 594 },
  'pages/sidebar/page.js': { tier1: 0, tier2: 17, section: 'Step 5: sidebar and navigation', quote: 'adapter that keeps the `Sidebar` API', line: 528 },
  'pages/sidebar/sidebar-list.js': { tier1: 0, tier2: 5, section: 'Step 5: sidebar and navigation', quote: 'adapter that keeps the `Sidebar` API', line: 528 },
  'pages/topbar/page.js': { tier1: 0, tier2: 8, section: 'Step 7: the shell (top bar menu)', quote: 'owns what stays outside the items', line: 598 },
  'pages/chat/rows.js': { tier1: 0, tier2: 3, section: 'Step 6: chat (thread panel)', quote: 'The imperative leaves', line: 576 },
  // Leader-approved 2026-12-02, permanently: legitimate root or third-party writes, not Preact-migratable UI.
  'input-modality.js': { tier1: 0, tier2: 1, section: 'The raw-DOM rule (leader-approved 2026-12-02)', quote: 'leader-approved 2026-12-02', line: 0, approved: 'leader-approved 2026-12-02: dataset.input on documentElement' },
  'pages/general/page.js': { tier1: 0, tier2: 1, section: 'The raw-DOM rule (leader-approved 2026-12-02)', quote: 'leader-approved 2026-12-02', line: 0, approved: 'leader-approved 2026-12-02: dataset.theme on documentElement' },
  'native-bridge.js': { tier1: 0, tier2: 2, section: 'The raw-DOM rule (leader-approved 2026-12-02)', quote: 'leader-approved 2026-12-02', line: 0, approved: 'leader-approved 2026-12-02: the native classes on body and documentElement at boot' },
  'build-version.js': { tier1: 0, tier2: 2, section: 'The raw-DOM rule (leader-approved 2026-12-02)', quote: 'leader-approved 2026-12-02', line: 0, approved: 'leader-approved 2026-12-02: the #build-version text and tooltip' },
  'time.js': { tier1: 0, tier2: 4, section: 'The raw-DOM rule (leader-approved 2026-12-02)', quote: 'leader-approved 2026-12-02', line: 0, approved: 'leader-approved 2026-12-02: the <time> tips\u2019 text and data-time-tip' },
  'telemetry.js': { tier1: 2, tier2: 2, section: 'The raw-DOM rule (leader-approved 2026-12-02)', quote: 'leader-approved 2026-12-02', line: 0, approved: 'leader-approved 2026-12-02: injects the Sentry browser script into head (createElement, append, onload/onerror)' },
  'lazy.js': { tier1: 0, tier2: 1, section: 'The raw-DOM rule (leader-approved 2026-12-02)', quote: 'leader-approved 2026-12-02', line: 0, approved: 'leader-approved 2026-12-02: the lazy chunk bridge\u2019s onclick' },
  'column-resize.js': { tier1: 0, tier2: 8, section: 'The raw-DOM rule (leader-approved 2026-12-02)', quote: 'leader-approved 2026-12-02', line: 0, approved: 'leader-approved 2026-12-02: the col-grips and col-resizing drag classes on documentElement' },
  // Leader-approved 2026-12-02 as DEBT for alpha.21: static index.html bridges, to be migrated into
  // Preact-owned elements in alpha.22 together with shrinking the chat.js and app.js tier-2 counts.
  'usages-popover.js': { tier1: 1, tier2: 20, section: 'The raw-DOM rule (leader-approved 2026-12-02 as debt)', quote: 'leader-approved 2026-12-02', line: 0, debt: 'migrate in a.22: the popover\u2019s place in .chat, the toggle\u2019s attributes and the usages-open class' },
  'system-events.js': { tier1: 0, tier2: 2, section: 'The raw-DOM rule (leader-approved 2026-12-02 as debt)', quote: 'leader-approved 2026-12-02', line: 0, debt: 'migrate in a.22: the static bell toggle\u2019s hidden and aria-expanded' },
  'settings-dialog.js': { tier1: 0, tier2: 1, section: 'The raw-DOM rule (leader-approved 2026-12-02 as debt)', quote: 'leader-approved 2026-12-02', line: 0, debt: 'migrate in a.22: the usages toggle\u2019s hidden in the lazy settings chunk\u2019s bridge' },
  'emoji-picker.js': { tier1: 0, tier2: 2, section: 'The raw-DOM rule (leader-approved 2026-12-02 as debt)', quote: 'leader-approved 2026-12-02', line: 0, debt: 'migrate in a.22: the opener\u2019s aria-expanded' },
  'pages/project/handbook-view.js': { tier1: 1, tier2: 2, section: 'The raw-DOM rule (leader-approved 2026-12-02 as debt)', quote: 'leader-approved 2026-12-02', line: 0, debt: 'migrate in a.22: the room handbook button\u2019s bridge (onclick, hidden, remove)' },
  'pages/project/team-flow-home.js': { tier1: 0, tier2: 2, section: 'The raw-DOM rule (leader-approved 2026-12-02 as debt)', quote: 'leader-approved 2026-12-02', line: 0, debt: 'migrate in a.22: the team-flow home view\u2019s host hidden' },
  'pages/room-panel/schedules.js': { tier1: 0, tier2: 3, section: 'The raw-DOM rule (leader-approved 2026-12-02 as debt)', quote: 'leader-approved 2026-12-02', line: 0, debt: 'migrate in a.22: the schedules section\u2019s host hidden' },
  'pages/prompts/prompts-page.js': { tier1: 0, tier2: 1, section: 'The raw-DOM rule (leader-approved 2026-12-02 as debt)', quote: 'leader-approved 2026-12-02', line: 0, debt: 'migrate in a.22: aria-busy removed from the section when a read settles' },
  'pages/members/page.js': { tier1: 0, tier2: 1, section: 'The raw-DOM rule (leader-approved 2026-12-02 as debt)', quote: 'leader-approved 2026-12-02', line: 0, debt: 'migrate in a.22: the members status line\u2019s text' },
  'pages/project/room-panels.js': { tier1: 0, tier2: 1, section: 'The raw-DOM rule (leader-approved 2026-12-02 as debt)', quote: 'leader-approved 2026-12-02', line: 0, debt: 'migrate in a.22: dataset.desired on the room panels\u2019 static section' },
  'components/chat-controls.js': { tier1: 1, tier2: 1, section: 'The raw-DOM rule (leader-approved 2026-12-02 as debt)', quote: 'leader-approved 2026-12-02', line: 0, debt: 'migrate in a.22: the display:contents host box a Control makes' },
  'notice.js': { tier1: 2, tier2: 1, section: 'The raw-DOM rule (leader-approved 2026-12-02 as debt)', quote: 'leader-approved 2026-12-02', line: 0, debt: 'migrate in a.22: the composer notice\u2019s host box after an anchor' },
  'chat-preferences.js': { tier1: 0, tier2: 3, section: 'The raw-DOM rule (leader-approved 2026-12-02 as debt)', quote: 'leader-approved 2026-12-02', line: 0, debt: 'migrate in a.22: the static-control bridge\u2019s attributes for standalone settings fixtures' },
  'pages/topbar/brand.js': { tier1: 0, tier2: 7, section: 'The raw-DOM rule (leader-approved 2026-12-02 as debt)', quote: 'leader-approved 2026-12-02', line: 0, debt: 'migrate in a.22: the version pill\u2019s label, tooltip and aria state on the brand toggle' },
  'pages/knowledge/knowledge-page.js': { tier1: 0, tier2: 2, section: 'The raw-DOM rule (leader-approved 2026-12-02 as debt)', quote: 'leader-approved 2026-12-02', line: 0, debt: 'migrate in a.22: the memory viewer\u2019s markdown leaf fill' },
  'pages/inbox/inbox-page.js': { tier1: 1, tier2: 0, section: 'The raw-DOM rule (leader-approved 2026-12-02 as debt)', quote: 'leader-approved 2026-12-02', line: 0, debt: 'migrate in a.22: the inbox card\u2019s markdown leaf fill (replaceChildren of the rendered answer body)' },
  'pages/project/handbook-page.js': { tier1: 1, tier2: 0, section: 'The raw-DOM rule (leader-approved 2026-12-02 as debt)', quote: 'leader-approved 2026-12-02', line: 0, debt: 'migrate in a.22: the handbook viewer\u2019s markdown leaf fill' },
  'pages/sidebar/project-status.js': { tier1: 0, tier2: 2, section: 'The raw-DOM rule (leader-approved 2026-12-02 as debt)', quote: 'leader-approved 2026-12-02', line: 0, debt: 'migrate in a.22: the project status row\u2019s tooltip and text' },
};

// Proposed new allowlist entries, pending the leader's approval (carol's round-2 moves: no doc
// sanction found). The design doc does not list these files or uses; each is pinned so a new use
// still fails, and the leader approves or rejects each (docs/design/frontend-preact.md carries the
// same table as "pending approval").
const PENDING = { // empty since 2026-12-02: every entry moved up or excluded; the block stays for a future entry
};

if (process.env.DOM_RULE_REPORT) {
  for (const [file, found] of [...uses].sort()) console.log(`${file}: t1=${found.tier1} t2=${found.tier2}`);
  process.exit(0);
}

const problems = [];
const tables = [['ALLOWED', ALLOWED], ['PENDING', PENDING]];
const listed = new Map();
for (const [name, table] of tables) for (const [file, entry] of Object.entries(table)) {
  if (listed.has(file)) problems.push(`${name}: ${file} is listed twice`);
  listed.set(file, { ...entry, table: name });
}
for (const [file, entry] of listed) if (!entry.tier1 && !entry.tier2) problems.push(`${entry.table}: ${file} is listed with no uses; remove the entry`);
for (const file of uses.keys()) if (!listed.has(file)) problems.push(`no allowlist entry for ${file} (${uses.get(file).tier1} tier-1, ${uses.get(file).tier2} tier-2)\n  ${uses.get(file).lines.join('\n  ')}`);
for (const [file, entry] of listed) {
  const found = uses.get(file) || { tier1: 0, tier2: 0, lines: [] };
  if (found.tier1 !== entry.tier1 || found.tier2 !== entry.tier2) {
    problems.push(`${entry.table} ${file}: the entry says tier1=${entry.tier1} tier2=${entry.tier2}, the source has tier1=${found.tier1} tier2=${found.tier2}${found.lines.length ? ` — now:\n  ${found.lines.join('\n  ')}` : ' (the uses are gone: lower the count or remove the entry)'}`);
  }
}
// The doc agreement: every ALLOWED entry's sanction phrase must be found in
// docs/design/frontend-preact.md outside the tables (a stale citation fails), and the doc's own
// allowlist and PENDING tables must agree with the entries here (file and tier counts).
const docLines = fs.readFileSync(path.join(__dirname, '..', 'docs', 'design', 'frontend-preact.md'), 'utf8').split('\n');
const inProse = quote => docLines.some(line => line.includes(quote) && !line.trim().startsWith('|'));
const docTable = new Map(); // file -> { tier1, tier2, table }
let currentTable = null;
for (const line of docLines) {
  if (line.startsWith('| File | T1 | T2 |')) { currentTable = line.includes('What it does') ? 'PENDING' : 'ALLOWED'; continue; } // the header decides: the pending table's third column is "What it does"
  if (!currentTable) continue;
  const row = /^\| `([^`]+)` \| (\d+) \| (\d+) \|/.exec(line);
  if (row) { docTable.set(row[1], { tier1: Number(row[2]), tier2: Number(row[3]), table: currentTable }); continue; }
  if (line.trim() === '' || /^#/.test(line.trim())) currentTable = null; // a blank line or a heading ends a table; wrapped prose between the header and its table continues it
}
for (const [file, entry] of Object.entries(ALLOWED)) {
  for (const [name, quote] of [['quote', entry.quote], ['quote2', entry.quote2]]) {
    if (quote && !inProse(quote)) problems.push(`ALLOWED ${file}: the ${name} citation "${quote}" is not in docs/design/frontend-preact.md prose any more — find the sentence that sanctions this file and quote it`);
  }
  const row = docTable.get(file);
  if (!row) problems.push(`ALLOWED ${file}: the doc's allowlist table has no row for it`);
  else {
    if (row.table !== 'ALLOWED') problems.push(`ALLOWED ${file}: the doc lists it under ${row.table}, not the allowlist table`);
    if (row.tier1 !== entry.tier1 || row.tier2 !== entry.tier2) problems.push(`ALLOWED ${file}: the doc's row says ${row.tier1}/${row.tier2}, the test pins ${entry.tier1}/${entry.tier2}`);
  }
}
for (const [file, entry] of Object.entries(PENDING)) {
  const row = docTable.get(file);
  if (!row) problems.push(`PENDING ${file}: the doc's pending table has no row for it`);
  else {
    if (row.table !== 'PENDING') problems.push(`PENDING ${file}: the doc lists it under ${row.table}, not the pending table`);
    if (row.tier1 !== entry.tier1 || row.tier2 !== entry.tier2) problems.push(`PENDING ${file}: the doc's row says ${row.tier1}/${row.tier2}, the test pins ${entry.tier1}/${entry.tier2}`);
  }
}
for (const file of docTable.keys()) if (!listed.has(file)) problems.push(`the doc lists ${file} (${docTable.get(file).table}) but the test has no entry for it`);

assert.deepEqual(problems, [], `the raw-DOM rule's allowlist does not match the source:\n${problems.join('\n')}`);
console.log('dom rule tests passed');
