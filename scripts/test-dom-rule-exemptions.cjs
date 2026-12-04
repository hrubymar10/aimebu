// The raw-DOM rule's receiver exemptions (scripts/test-dom-rule.cjs, FILE_RECEIVER_EXEMPT and the
// document.title rule) must be narrow: a receiver name is exempt only in the file that names it, and
// only for the state objects the doc sanctions. This test plants writes in a throwaway copy of the
// scanner's tree (the scanner reads `__dirname/../web/js` and `../docs`, so both are copied) and runs
// it there: the exempt receivers in chat.js must not count, while the same receiver names in another
// file, a different receiver in chat.js, and `document.<anything but title>` must all still count and
// fail the scan. It reads the repository only; its writes go to a temporary directory.
'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { execFileSync } = require('node:child_process');

const root = path.join(__dirname, '..');

// The real tree must pass before the plants are reasoned about (the counts the allowlist pins are the
// ones the exemptions produce).
execFileSync(process.execPath, [path.join('scripts', 'test-dom-rule.cjs')], { cwd: root, stdio: 'pipe' });

// The throwaway tree: scripts/test-dom-rule.cjs, docs/design/frontend-preact.md, and two planted modules.
const temp = fs.mkdtempSync(path.join(os.tmpdir(), 'dom-rule-exemptions-'));
try {
  fs.mkdirSync(path.join(temp, 'scripts'));
  fs.mkdirSync(path.join(temp, 'docs', 'design'), { recursive: true });
  fs.mkdirSync(path.join(temp, 'web', 'js'), { recursive: true });
  fs.copyFileSync(path.join(root, 'scripts', 'test-dom-rule.cjs'), path.join(temp, 'scripts', 'test-dom-rule.cjs'));
  fs.copyFileSync(path.join(root, 'docs', 'design', 'frontend-preact.md'), path.join(temp, 'docs', 'design', 'frontend-preact.md'));

  // In chat.js itself: the exempt receivers count nothing, and one real element receiver in the same
  // file still counts.
  fs.writeFileSync(path.join(temp, 'web', 'js', 'chat.js'), [
    '// planted by scripts/test-dom-rule-exemptions.cjs: the exempt receivers and one that must count',
    'export class Planted {',
    '  wire() {',
    '    this.olderStatus.hidden = true;',
    '    this.latestButton.hidden = false;',
    '    this.threadOlderStatus.hidden = true;',
    '    this.threadLatestButton.hidden = false;',
    '    this.threadNewButton.hidden = true;',
    '    this.threadTreeButton.hidden = false;',
    '    this.frameView.threadPin.hidden = true;',
    '    this.frameView.hidden = true;',
    '    this.draft.disabled = true;',
    '  }',
    '}',
  ].join('\n'));

  // In another file the same receiver names must count; `document.title` is the one exempt document
  // write, `document.body.hidden` and an element's `title` are not.
  fs.writeFileSync(path.join(temp, 'web', 'js', 'other.js'), [
    '// planted by scripts/test-dom-rule-exemptions.cjs: the same names outside chat.js must count',
    'export class Planted {',
    '  wire() {',
    '    this.olderStatus.hidden = true;',
    '    this.frameView.threadPin.hidden = true;',
    '    document.title = \'aimebu\';',
    '    document.body.hidden = true;',
    '    button.title = \'Copy\';',
    '  }',
    '}',
  ].join('\n'));

  let failed;
  try {
    execFileSync(process.execPath, [path.join('scripts', 'test-dom-rule.cjs')], { cwd: temp, stdio: 'pipe' });
  } catch (error) {
    failed = `${error.stderr}${error.stdout}`;
  }
  assert.ok(failed, 'the planted uses did not fail the scan: the exemptions are wider than they should be');
  // Each report is one problem entry; read the two the plants produced and judge them separately.
  const problems = failed.split(/\n(?=ALLOWED |no allowlist entry )/);
  const chatProblem = problems.find(line => line.startsWith('ALLOWED chat.js:')) || '';
  const otherProblem = problems.find(line => line.startsWith('no allowlist entry for other.js')) || '';
  // In chat.js the one real element write is reported, the exempt receivers are not.
  assert.ok(chatProblem, `chat.js's real element write did not fail the scan:\n${failed}`);
  assert.ok(chatProblem.includes('chat.js:12 disabled= (this.draft)'), `chat.js's real element write was not counted:\n${failed}`);
  assert.ok(!/olderStatus|frameView/.test(chatProblem), `an exempt chat.js receiver was counted:\n${chatProblem}`);
  // The same names in another file are all counted, in the other file's own report.
  assert.ok(otherProblem.includes('no allowlist entry for other.js (0 tier-1, 4 tier-2)'), `the planted other-file writes were not all counted:\n${failed}`);
  assert.ok(otherProblem.includes('other.js:4 hidden= (this.olderStatus)'), `the same receiver name in another file was exempted:\n${failed}`);
  assert.ok(otherProblem.includes('other.js:5 hidden= (this.frameView.threadPin)'), `the same receiver name in another file was exempted:\n${failed}`);
  assert.ok(otherProblem.includes('other.js:7 hidden= (document.body)'), `document.body.hidden was exempted:\n${failed}`);
  assert.ok(otherProblem.includes('other.js:8 title= (button)'), `a real element's title write was exempted:\n${failed}`);
  // document.title counted nothing anywhere: it is absent from both reports.
  assert.ok(!/title= \(document\)/.test(failed), `document.title was counted:\n${failed}`);
  console.log('dom rule exemption tests passed');
} finally {
  fs.rmSync(temp, { recursive: true, force: true });
}
