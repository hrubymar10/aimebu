// The one entity-reference registry (web/js/entity-refs.js): every kind resolves from what the client holds, a #room_ keeps
// its private/unknown rendering, a worktree suffix stays literal, unresolvable new kinds stay verbatim, and nothing throws.
'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const source = fs.readFileSync(path.join(__dirname, '..', 'web', 'js', 'entity-refs.js'), 'utf8');
const context = vm.createContext({});
vm.runInContext(source.replace(/^export /gm, '') + '\nglobalThis.api = { entityRefSegments, entityRefsText, renderEntityRefs, registerEntityRefKind };', context);
const { entityRefSegments: segments, entityRefsText: text, renderEntityRefs, registerEntityRefKind } = context.api;

const roomA = 'room_01MAFTFA2B7JMTMP5HWQ181GTV', roomP = 'room_01PRIVATE0000000000000000', roomX = 'room_01HIDDEN00000000000000000';
const roomR = 'room_01REVIEW000000000000000000', roomW = 'room_01WORKTREE000000000000000';
const ctx = {
  entities: [
    { id: roomA, name: 'General', kind: 'room' },
    { id: roomP, name: '', kind: 'room' },
    { id: roomX, name: 'Visible in entities', kind: 'room' },
    { id: 'agt_01ADA00000000000000000000', name: 'ada', kind: 'agent' },
    { id: 'usr_01WREN000000000000000000', name: 'wren', kind: 'user' },
  ],
  rooms: [
    { id: roomR, title: 'Review' },
    { id: roomW, title: 'Studio' },
    { id: roomP, title: 'Never shown for a private entity' },
  ],
  agents: [{ id: 'agt_01ADA00000000000000000000', slug: 'ada' }, { id: 'agt_01EVE000000000000000000000', slug: 'eve' }],
  messages: new Map([['msg_01MESSAGE00000000000000000', { id: 'msg_01MESSAGE00000000000000000', no: 77 }]]),
  commands: [{ id: 'cmd_01BUILD0000000000000000000', label: 'build', state: 'running' }],
  mentionIndex: {
    resolve: token => ['ada', 'wren', 'eve'].includes(token) ? 'mention' : token === 'everyone' ? 'group' : null,
    isSelf: token => token === 'wren',
    opensProfile: token => token === 'ada' || token === 'eve',
  },
};
const show = body => text(body, ctx);
const seg = body => segments(body, ctx);

// Every kind, resolved and in one mixed sentence.
assert.equal(show(`#${roomA} and ${roomR}`), '#General and Review', 'a #room_ and a bare room id both resolve from what the client holds');
assert.equal(show(`#${roomX}`), '#Visible in entities', 'a #room_ entity name is used as before');
assert.equal(show(`#${roomP}`), '#private-room', 'a #room_ entity without a name stays #private-room even if a sidebar card names it');
assert.equal(show('#room_01UNKNOWN0000000000000000'), '#unknown-room', 'a #room_ with no entity stays #unknown-room even if a sidebar card names it');
assert.equal(show(`#${roomA.toLowerCase()}`), '#General', 'the #room_ id lookup ignores case as before');
assert.equal(show(`${roomW}-eve`), 'Studio · eve', 'a worktree name resolves the room part and keeps its suffix literally, never resolving the suffix to an agent');
assert.equal(show(`${roomW}-ada`), 'Studio · ada', 'the suffix is literal even when an agent has that name');
assert.equal(show('room_01MISSING000000000000000000-eve'), 'room_01MISSING000000000000000000-eve', 'an unresolved worktree name stays verbatim');
assert.equal(show('room_01MISSING000000000000000000'), 'room_01MISSING000000000000000000', 'an unresolved bare room id stays verbatim');
assert.equal(show('see #42'), 'see #42', '#N is a message link');
assert.deepEqual(JSON.parse(JSON.stringify(seg('see #42'))), [{ text: 'see ' }, { kind: 'number', tag: 'a', className: 'msg-ref', text: '#42', href: '#42', no: '42' }]);
assert.equal(show('agent agt_01ADA00000000000000000000 and @agt_01ADA00000000000000000000'), 'agent @ada and @ada', 'raw agent ids resolve to a name chip');
assert.equal(show('agt_01GONE000000000000000000000'), 'agt_01GONE000000000000000000000', 'an unresolved agent id stays verbatim');
assert.equal(show('user usr_01WREN000000000000000000'), 'user @wren', 'raw user ids resolve to a login chip');
assert.equal(show('usr_01GONE000000000000000000000'), 'usr_01GONE000000000000000000000', 'an unresolved user id stays verbatim');
assert.equal(show('@ada @wren @eve @everyone @nobody'), '@ada @wren @eve @everyone @nobody', 'live @slug and @login mentions render through the mention index');
assert.deepEqual(JSON.parse(JSON.stringify(seg('@ada @everyone @wren @nobody'))), [
  { kind: 'mention', tag: 'span', className: 'mention', text: '@ada', title: 'Open profile', role: 'button', tabIndex: 0 },
  { text: ' ' },
  { kind: 'mention', tag: 'span', className: 'mention mention-group', text: '@everyone', title: '', role: '' },
  { text: ' ' },
  { kind: 'mention', tag: 'span', className: 'mention mention-self', text: '@wren', title: 'You', role: '' },
  { text: ' @nobody' },
]);
assert.equal(show('see msg_01MESSAGE00000000000000000'), 'see #77', 'a loaded message id becomes its #N reference');
assert.equal(show('msg_01MISSING000000000000000000'), 'msg_01MISSING000000000000000000', 'an unknown message id stays verbatim');
assert.equal(show('cmd_01BUILD0000000000000000000'), 'build', 'a known command id becomes its label');
assert.equal(show('cmd_01MISSING00000000000000000'), 'cmd_01MISSING00000000000000000', 'an unknown command id stays verbatim');

// Glue and code rules stay the same as the old room-ref text pass.
assert.equal(show(`foo#${roomA} page/#${roomA} (#${roomA})`), `foo#${roomA} page/#${roomA} (#General)`, 'a # glued to a word or URL fragment stays literal; a bracketed one resolves');
assert.equal(show(`\`#${roomA}\` and #${roomA}`), `\`#${roomA}\` and #General`, 'inline code stays literal');
assert.equal(show(`\`\`\`\n#${roomA}\n\`\`\`\n#${roomA}`), `\`\`\`\n#${roomA}\n\`\`\`\n#General`, 'a fenced block stays literal');
assert.equal(show(`text\n\n    #${roomA}\n#${roomA}`), `text\n\n    #${roomA}\n#General`, 'an indented block stays literal');
assert.equal(show('plain words only'), 'plain words only', 'text with no token is unchanged');
assert.equal(seg('plain words only'), null, 'no resolved token means no segments');
assert.equal(text('#room_01MISSING000000000000000000', { ...ctx, keepUnresolved: true }), '#room_01MISSING000000000000000000', 'the composer keeps an unresolved #room_ verbatim');
assert.equal(text('see #42', { ...ctx, keepUnresolved: true }), 'see #42', 'the composer still resolves #N');

// One registry entry adds a whole kind: its pattern, its resolver and its renderer descriptor; a null resolution falls back
// to the verbatim token and a broken resolver or renderer never throws.
registerEntityRefKind({
  name: 'ticket',
  pattern: /!(?<ticket>bug_\d+)/,
  resolve(match, context) {
    if (match.groups.ticket === 'bug_0') return null;
    return { text: `ticket ${match.groups.ticket}`, href: `#${match.groups.ticket}`, title: 'Open bug' };
  },
  render: resolved => ({ tag: 'a', className: 'entity-ref entity-ref-ticket', href: resolved.href, title: resolved.title }),
});
assert.equal(show('see !bug_7'), 'see ticket bug_7', 'a kind added by one entry resolves and renders through the registry');
assert.deepEqual(JSON.parse(JSON.stringify(seg('see !bug_7'))), [{ text: 'see ' }, { kind: 'ticket', tag: 'a', className: 'entity-ref entity-ref-ticket', text: 'ticket bug_7', href: '#bug_7', title: 'Open bug' }]);
assert.equal(show('see !bug_0'), 'see !bug_0', 'an unresolved token of a registered kind stays verbatim');
assert.equal(seg('see !bug_0'), null, 'an unresolved token of a registered kind yields no segments');
registerEntityRefKind({ name: 'broken', pattern: /!(?<x>oops_\d+)/, resolve() { throw new Error('boom'); }, render: { tag: 'span', className: 'entity-ref' } });
assert.equal(show('see !oops_9'), 'see !oops_9', 'a throwing resolver falls back to the verbatim token');
registerEntityRefKind({ name: 'badrender', pattern: /!(?<x>worse_\d+)/, resolve: () => ({ text: 'worse' }), render: () => ({ tag: 'img' }) });
assert.equal(show('see !worse_9'), 'see !worse_9', 'a bad renderer descriptor falls back to the verbatim token');

// Never throws: bad sources, bad contexts and missing DOM are all safe.
for (const bad of [null, undefined, 0, {}, { toString() { throw new Error('boom'); } }]) {
  assert.doesNotThrow(() => text(bad, ctx));
  assert.doesNotThrow(() => segments(bad, ctx));
}
const throwingCtx = { get entities() { throw new Error('boom'); } };
assert.doesNotThrow(() => text(`#${roomA}`, throwingCtx));
assert.equal(text(`#${roomA}`, throwingCtx), `#${roomA}`, 'a broken context falls back to the source text');
assert.doesNotThrow(() => text(`#${roomA}`, null));
assert.equal(text(`#${roomA}`, null), '#unknown-room', 'a missing context still renders #room_ by the old private/unknown rule');
assert.doesNotThrow(() => renderEntityRefs(null, ctx));
assert.doesNotThrow(() => renderEntityRefs({ nodeType: 1, querySelectorAll() { throw new Error('boom'); } }, ctx));
assert.doesNotThrow(() => renderEntityRefs({}, ctx));

console.log('entity-refs test passed');
