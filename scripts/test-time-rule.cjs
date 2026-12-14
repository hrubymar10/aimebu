// The one-formatter rule for dates and times: every absolute date and time the
// web app renders goes through web/js/time.js, which applies the person's
// settings (account page, stored on the server). Direct Intl date formatting
// elsewhere would ignore those settings, so this counted guard fails on a new
// direct call outside the allowlist, in the style of scripts/test-dom-rule.cjs:
// per-file counts are pinned, a new use or a new file with uses fails, and a
// count that did not fall when a use was removed fails too.
'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const web = path.join(__dirname, '..', 'web', 'js');

// A Date formatting in the person's own zone and locale: toLocaleString and
// its time-only and date-only forms, and a constructed Intl.DateTimeFormat.
// (Intl.NumberFormat and toLocaleLowerCase are not dates and do not match.)
const RULES = [
  [/\btoLocaleString\s*\(/g, 'toLocaleString'],
  [/\btoLocaleTimeString\s*\(/g, 'toLocaleTimeString'],
  [/\btoLocaleDateString\s*\(/g, 'toLocaleDateString'],
  [/\bnew\s+Intl\.DateTimeFormat\b/g, 'new Intl.DateTimeFormat'],
];

const modules = [];
const walk = folder => { for (const entry of fs.readdirSync(folder, { withFileTypes: true })) { const file = path.join(folder, entry.name); if (entry.isDirectory()) walk(file); else if (entry.name.endsWith('.js')) modules.push(file); } };
walk(web);

const uses = new Map(); // relative path -> { count, lines }
for (const file of modules) {
  const rel = path.relative(web, file).split(path.sep).join('/');
  const lines = fs.readFileSync(file, 'utf8').split('\n');
  const found = { count: 0, lines: [] };
  lines.forEach((line, index) => {
    for (const [regex, name] of RULES) {
      regex.lastIndex = 0; let match;
      while ((match = regex.exec(line))) {
        found.count++;
        found.lines.push(`${rel}:${index + 1} ${name}`);
      }
    }
  });
  if (found.count) uses.set(rel, found);
}

// The allowlist: time.js is the one formatter (its own calls implement the
// settings); the machines and schedules pages format in an explicit non-person
// zone on purpose (a machine's quiet hours run in machine time, a schedule in
// the zone its row names — the person's setting must not move those); the v1
// import's three calls format numbers ("1,234"), not dates.
const ALLOWED = {
  'time.js': { count: 3, why: 'the one formatter: applies the person\'s settings to every date and time' },
  'pages/machines/quiet-hours.js': { count: 2, why: 'quiet hours run in the machine\'s own zone, never the person\'s' },
  'pages/room-panel/schedules.js': { count: 2, why: 'a schedule names its own zone; the label converts into it, not into the person\'s' },
  'pages/import-v1/model.js': { count: 3, why: 'number formatting with an explicit locale (thousands separators), not dates' },
};

if (process.env.TIME_RULE_REPORT) {
  for (const [file, found] of [...uses].sort()) console.log(`${file}: ${found.count}`);
  process.exit(0);
}

const problems = [];
for (const [file, found] of uses) {
  const entry = ALLOWED[file];
  if (!entry) problems.push(`no allowlist entry for ${file} (${found.count} direct date/time format calls)\n  ${found.lines.join('\n  ')}`);
  else if (found.count !== entry.count) problems.push(`ALLOWED ${file}: the entry says ${entry.count}, the source has ${found.count}${found.lines.length ? ` — now:\n  ${found.lines.join('\n  ')}` : ' (the uses are gone: lower the count or remove the entry)'}`);
}
for (const file of Object.keys(ALLOWED)) if (!uses.has(file)) problems.push(`ALLOWED ${file} is listed but the source has no uses any more; remove the entry`);

assert.deepEqual(problems, [], `dates and times must render through web/js/time.js:\n${problems.join('\n')}`);
console.log('time rule tests passed');
