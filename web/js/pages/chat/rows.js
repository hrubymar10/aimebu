import { html, Component, Fragment, useCallback, useEffect, useLayoutEffect, useRef, useState } from '../../ui.js';
import { teamFlowSource } from '../../team-flow-source.js';
import { EXPIRED_HOURGLASS } from '../../usage-expiry.js';
import { clearMessageActions, drawMessageActions, messageActionsProps, messageActionsBuilt, actionsBuiltVersion } from '../../message-actions.js';
import { stampTime, clockTime } from '../../time.js';
import { handoffOutcome, treeLayout } from './model.js';
import { fillVisualPlan, hasVisualPlan, VISUAL_PLAN_ROOT } from '../../visual-plan.js';
import { AnswerControls, AnswerHistory } from '../../components/answer-controls.js';
import { copyText } from '../../markdown.js';
import { Markdown } from '../../markdown-leaf.js';
import { renderEntityRefs } from '../../entity-refs.js';
import { roomRefSegments } from '../../room-refs-text.js';
import { Receipts } from '../../read-receipts.js';
import { usageOpenID } from '../../message-usage.js';
import { openActionsID } from '../../message-actions.js';

export const rowRenders = { count: 0, thread: 0, main: 0 };


// A row re-renders only when its record or one of the keys the page computes for it changes.
export class Row extends Component {
  shouldComponentUpdate(next) {
    const now = this.props;
    return next.message !== now.message || next.view.key !== now.view.key;
  }
  render({ message, view, host, kind, children }) {
    rowRenders.count++; rowRenders[kind]++;
    return children();
  }
}

const usageButton = (view, message, kind) => message.usage && html`<button type="button" class="row-btn quiet-glyph chat-msg-usage-toggle" title=${view.usageTitle} aria-label=${view.usageTitle} aria-haspopup="dialog" aria-expanded=${String(usageOpenID.value === `${kind}:${message.id}`)}><span class="icon-mask icon-mask-chart-column" aria-hidden="true"></span></button>`;

function Presence({ identity }) {
  return html`<span class="msg-sender-presence"><img class="msg-sender-icon" src=${identity.icon} alt=${identity.alt} title=${identity.title} width="14" height="14" /><span class=${identity.dot ? `msg-sender-dot ${identity.dot.cls}` : 'msg-sender-dot'} title=${identity.dot?.title} hidden=${!identity.dot} /></span>`;
}

function Stamp({ createdAt }) {
  const root = useRef(null);
  useLayoutEffect(() => { stampTime(root.current, createdAt); }, [createdAt]);
  return html`<time class="chat-msg-time" ref=${root} />`;
}

const ExpiredMark = () => html`<span class="chat-msg-expired-icon" title="Older than the expiry window: AI room chatter this old is not delivered to agents. Still shown here." role="img" aria-label="Expired from AI context" dangerouslySetInnerHTML=${{ __html: EXPIRED_HOURGLASS }} />`;

// A handoff's outcome next to its sender: the word is the label, the glyph is decoration.
function OutcomeBadge({ message }) {
  const badge = handoffOutcome(message);
  return badge && html`<span class=${badge.className} data-outcome=${badge.outcome} title=${badge.title}><span aria-hidden="true">${badge.glyph}</span> ${badge.label}</span>`;
}

// The author's "Make standing" button on the message itself, beside the message menu's item: shown only while the message view says it carries a
// well-formed approve-model marker (`approval_marker`, the server's parser) and is neither standing nor revoked; the standing badge replaces it once the grant is saved.
const standingButton = (host, message, view) => /\bself\b/.test(view.articleClass || '') && message.approval_marker
  && message.approval_scope !== 'standing' && !message.approval_revoked_at
  && html`<button type="button" class="standing-grant" title="Make this approval standing" onClick=${() => import('./approval-action.js').then(({ changeApproval }) => changeApproval(host, message, false))}><span class="icon-mask icon-mask-key" aria-hidden="true"></span>Make standing</button>`;

// The header line of a message, in the list and in the thread panel alike: sender, (bell), #number, bug, time.
export function MessageMeta({ message, view, kind, host }) {
  const author = view.author;
  return html`<div class="chat-msg-header"><span class="chat-msg-from">
    ${message.author_kind !== 'system' && html`<${Presence} identity=${author.identity} />`}
    <strong class=${author.link ? 'chat-msg-from-name agent-profile-link' : 'chat-msg-from-name'} data-sender-kind=${author.kind} tabindex=${author.link ? 0 : undefined} role=${author.link ? 'button' : undefined} title=${author.link ? author.title : undefined}>${author.name}</strong>
    <span class="message-role" title=${author.roleTitle} hidden=${!author.roleEmoji}>${author.roleEmoji}</span>
  </span>
  ${message.needs_attention && html`<span class="chat-msg-attention-icon" role="img" title="Needs human attention" aria-label="Needs human attention"><span class="icon-mask icon-mask-bell" aria-hidden="true"></span></span>`}
  <${OutcomeBadge} message=${message} />
  ${message.approval_scope === 'standing' && html`<span class="handoff-outcome" title=${message.approval_revoked_at ? 'This standing approval was revoked' : 'This approval remains valid until revoked'}>${message.approval_revoked_at ? 'Approval revoked' : 'Standing approval'}</span>`}
  ${standingButton(host, message, view)}
  <button type="button" class=${`row-btn quiet-glyph chat-msg-id${view.copy === 'copied' ? ' copied' : ''}`} title=${view.copy === 'failed' ? 'Copy failed' : 'Click to copy'}>${`#${message.no}`}</button>
  ${usageButton(view, message, kind)}
  ${view.canDebug && html`<button type="button" class="row-btn quiet-glyph chat-msg-debug-toggle" title="Open debug inspector" aria-label="Open debug inspector"><span class="icon-mask icon-mask-bug" aria-hidden="true"></span></button>`}
  ${view.expired && html`<${ExpiredMark} />`}<${Stamp} createdAt=${message.created_at} /></div>`;
}

export function Body({ message, view, host }) {
  const root = useRef(null);
  useLayoutEffect(() => { host.renderBody(root.current, message); }, [message, view.bodyKey]);
  return html`<div class=${view.raw ? 'chat-msg-body' : 'chat-msg-body md-rendered'} ref=${root} />`;
}

// A reference grant reveals one message, never its room's history. The card
// contains plain text, so references inside the borrowed body do not become
// navigation links into a restricted room.
export function ReferencedMessages({ message }) {
  const numbers = [...new Set([...String(message.body || '').matchAll(/(?:^|[^\w])#([1-9]\d*)\b/g)].map(match => match[1]))].slice(0, 10);
  const [found, setFound] = useState([]);
  useEffect(() => {
    let current = true;
    setFound([]);
    if (numbers.length) Promise.all(numbers.map(no => teamFlowSource.referenced(no, message.id).catch(() => null))).then(items => {
      if (current) setFound(items.filter(item => item?.available));
    });
    return () => { current = false; };
  }, [message.id, message.body]);
  return found.length > 0 && html`<div class="chat-references" aria-label="Referenced messages">${found.map(item => html`<aside class="chat-reference" key=${item.no}>
    <header><strong>${`#${item.no}`}</strong><span>${item.room || ''}</span><span>${item.from || ''}</span></header>
    <pre>${item.body || ''}</pre>
  </aside>`)}</div>`;
}

export function Plan({ message }) {
  const root = useRef(null);
  useLayoutEffect(() => { if (root.current) fillVisualPlan(root.current, message); }, [message]);
  return hasVisualPlan(message) && html`<${VISUAL_PLAN_ROOT.tag} class=${VISUAL_PLAN_ROOT.class} ref=${root} />`;
}

// The controls, the history or the "Answered" marker under a question; which one follows from the page's answer view.
// `listed` keeps the slot under the message bubble and above its seen-by strip (`self`: the viewer's own).
export function AnswerSlot({ message, view, host, listed = '' }) {
  const answer = view.answer;
  // An ask waiting for the manager it was routed to: a status line, no answer controls (a click would answer 409 with_manager).
  if (answer.kind === 'routed') return html`<div key=${answer.key} class=${`answer-history${listed}`} data-answered="false" data-ask-manager=${answer.manager.name}>
    <span class="answer-history-status">With ${answer.manager.name}${answer.manager.lead ? ' (lead)' : ''}, escalates at ${clockTime(answer.manager.escalates_at) || 'the deadline'}</span></div>`;
  if (answer.kind === 'controls') return html`<${AnswerControls} key=${answer.key} className=${listed} data-inbox-id=${answer.item.id} data-rev=${String(answer.item.rev)} item=${answer.item} submit=${value => host.answer(answer.item, value)} ...${host.answerOptions(answer.parent)} />`;
  // A resolved question draws one of the three compact receipts. A closed question still keeps its unavailable choices and status.
  if (answer.kind === 'kept') return html`<${Fragment}><${AnswerControls} key=${`${answer.key}:c`} className=${listed} item=${message.ask?.options?.length ? { ...message, options: message.ask.options } : message} answered=${answer.answered ? message.answer_body || '' : ''} answerAuthor=${message.answer_author_name} answerReplyNo=${message.answer_message_no} answerAt=${message.answer_at} closed=${!answer.answered} disabled data-kept=${answer.answered ? 'answered' : 'closed'} />
    ${answer.line && !answer.answered ? html`<${AnswerHistory} key=${`${answer.key}:h`} className=${listed} message=${message} answered=${false} />` : null}<//>`;
  if (answer.kind === 'history') return html`<${AnswerHistory} key=${answer.key} className=${listed} message=${message} answered=${answer.answered} />`;
  if (answer.kind === 'done') return html`<div key=${answer.key} class=${`answer-done${listed}`}><span class="answer-history-status">${answer.label}</span></div>`;  return null;
}

export function ThreadEntry({ message, view, host, tree }) {
  return html`<${Row} kind="thread" message=${message} view=${view} host=${host}>${() => html`<article class=${[view.articleClass, 'thread-entry', view.needsAttention ? 'needs-attention' : '', openActionsID.value === `thread:${message.id}` ? 'actions-open' : '', view.flash ? 'message-flash' : ''].filter(Boolean).join(' ')} data-message-id=${message.id} data-seq=${String(message.seq)} data-no=${String(message.no)} data-tree=${String(tree.shown)} style=${`--tree-levels:${tree.shown}`}>
    <${TreeGutter} tree=${tree} host=${host} message=${message} />
    <${MessageMeta} message=${message} view=${view} kind="thread" host=${host} /><div class="chat-msg-bubble">${view.quote && html`<${Quote} quote=${view.quote} />`}<${Body} message=${message} view=${view} host=${host} /><${ReferencedMessages} message=${message} /><${Plan} message=${message} /><${Actions} message=${message} host=${host} label=${view.threadLabel} /><${Pills} pills=${view.pills} disabled=${view.reactionsOff} /></div><${AnswerSlot} message=${message} view=${view} host=${host} listed="" />
  </article>`}<//>`;
}

// The guide lines of a row of the tree: one cell per level, a vertical line where the ancestor has replies still to come and nothing where it was the last, and the
// row's own connector (a tee when more replies to its parent follow, an elbow when it is the last). The lines are drawn by the stylesheet; the words are for a screen reader
// (the structure is otherwise only in the picture) and, for a row too deep to show another step or one whose parent is not loaded, for everybody.
function TreeGutter({ tree, host, message }) {
  const parent = tree.parent || host.entryMessage?.(message.reply_to), number = parent?.no;
  const words = tree.orphan ? (number ? `from #${number}` : 'from an earlier message') : tree.branch && number ? `to #${number}` : '';
  return html`<${Fragment}>
    <div class="tree-gutter" aria-hidden="true">${tree.guides.map((on, index) => html`<span key=${index} class=${on ? 'tree-pipe' : 'tree-blank'} style=${`--i:${index}`}></span>`)}${tree.branch && html`<span class=${tree.last ? 'tree-elbow' : 'tree-tee'} style=${`--i:${tree.guides.length}`}></span>`}</div>
    ${words && html`<div class=${tree.deep || tree.orphan ? 'tree-label' : 'tree-label sr-only'}>${`\u21b3 ${words}`}</div>`}
  <//>`;
}

// A scroll correction belongs to the one update that carried it. The page's props are merged, so a stale `restore` would stay and run again on every
// later render (a selection signal re-renders the list): it is run once per function.
function useRestoreOnce(restore) {
  const done = useRef(null);
  useLayoutEffect(() => { if (restore && done.current !== restore) { done.current = restore; restore(); } });
}

export function ThreadList({ entries = [], host, viewOf, restore }) {
  useRestoreOnce(restore);
  // The conversation as `tree` prints it: the rows depth first, each with its guide lines.
  const { order, info } = treeLayout(entries);
  return order.map(message => {
    const shape = info.get(message.id), view = viewOf(message);
    // The place in the tree is part of what the row draws, so a row whose place changed (an older reply arriving) is drawn again.
    const placed = { ...view, key: `${view.key}|tree.${shape.shown}.${shape.guides.map(Number).join('')}.${shape.last}.${shape.deep}.${shape.orphan}.${shape.parent?.no || ''}` };
    return html`<${ThreadEntry} key=${message.id} message=${message} view=${placed} host=${host} tree=${shape} />`;
  });
}

function Actions({ message, host, label, thread }) {
  const root = useRef(null), props = messageActionsProps(message);
  // The toolbar is its own Preact root (message-actions.js): the placeholder until the row is reached (Chat.wakeActions), then the buttons, which follow the message and label.
  useLayoutEffect(() => { drawMessageActions(root.current, { chat: host, message, label, thread }); }, [message, label]);
  useLayoutEffect(() => () => clearMessageActions(root.current), []);
  // data-built says the real toolbar is in the bar (the stylesheet keeps an unmade one invisible by it); its state is message-actions.js',
  // read again whenever a bar's made state changed (the version signal also subscribes this component to it).
  actionsBuiltVersion.value;
  return html`<${props.tag} class=${props.class} role=${props.role} aria-label=${props['aria-label']} data-built=${messageActionsBuilt(root.current) ? '1' : null} ref=${root} />`;
}

const Pills = ({ pills, disabled }) => pills.length > 0 && html`<span class="reaction-pills">${pills.map(pill => html`<button type="button" class="row-btn reaction-pill" title=${disabled ? `${pill.title} · Reactions are off in this room` : pill.title} aria-pressed=${String(pill.pressed)} data-emoji=${pill.emoji} disabled=${!!disabled}>${`${pill.emoji} ${pill.count}`}</button>`)}</span>`;

const Quote = ({ quote }) => html`<button type="button" class="row-btn quote" title=${quote.title}>${quote.text}</button>`;

// A notice shows its text as it is; a change of the Markdown mode draws it like any body, and a new mention index only highlights it.
// Even drawn as plain text a notice renders the ids-are-truth tokens its body carries: the mention names the server already rewrote are
// highlighted, and the room references become links from the entities table, under the same rules as any drawn body.
function NoticeBody({ message, view, host }) {
  // Short notices render safe inline Markdown and in-app links; raw mode keeps the source text as written.
  if (view.raw) return html`<span class="chat-msg-body">${message.body}</span>`;
  return html`<${Markdown} source=${message.body} inline as="span" className="chat-msg-body" fillKey=${view.bodyKey} onFill=${node => renderEntityRefs(node, host.refContext(message))} />`;
}

function SystemMessagePopup({ message, view, host, title, preview, link = false }) {
  const dialog = useRef(null), content = useRef(null), show = useRef(null);
  // The copy button's answer is component state, not a patched label.
  const [copied, setCopied] = useState(null);
  useLayoutEffect(() => { host.renderBody(content.current, message); }, [message, view.bodyKey]);
  const open = event => { event.preventDefault(); dialog.current.showModal(); };
  const close = () => { dialog.current.close(); show.current.focus(); };
  const copy = async () => {
    try { await copyText(message.body || ''); setCopied('Copied'); }
    catch { setCopied('Copy failed'); }
    setTimeout(() => setCopied(null), 1500);
  };
  const followDialogLink = event => { if (!event.button && event.target.closest?.('a.app-ref, a[href^="#aimebu:"], a.msg-ref, .mention[role=button]')) dialog.current.close(); };
  const followDialogKey = event => { if ((event.key === 'Enter' || event.key === ' ') && event.target.closest?.('a.app-ref, a[href^="#aimebu:"], a.msg-ref, .mention[role=button]')) dialog.current.close(); };
  // A plain-text preview renders the ids-are-truth tokens its line carries, under the same rules as any drawn body: the segments
  // room-refs-text.js splits become Preact anchors from the entities table, with the highlighter's ordinals, and no raw write here.
  // Raw mode keeps the source text as written; a summary preview arrives as markup (its own anchor) and is passed through.
  const refPreview = typeof preview === 'string' && !view.raw ? roomRefSegments(preview, message.entities, host.roomOrdinals, host.refContext(message)) : null;
  // The disclosure is the row's quiet icon button (the bug glyph's convention: an SVG mask with a tooltip and a name, no text link),
  // so a long notice reads like the other system lines; it opens the same dialog, from the keyboard too.
  return html`<span class="system-popup-trigger"><span class="system-notice-preview">${refPreview
    ? refPreview.map((segment, i) => segment.tag === 'a' ? html`<a key=${i} class=${segment.className || 'room-ref'} href=${segment.href} title=${segment.title} data-no=${segment.no} data-entity-ref="">${segment.text}</a>`
      : segment.kind ? html`<span key=${i} class=${segment.className} title=${segment.title || undefined} role=${segment.role || undefined} tabIndex=${segment.tabIndex} data-entity-ref="">${segment.text}</span>` : segment.text)
    : preview}</span>${link
    ? html`<button type="button" class="row-btn quiet-glyph system-popup-link" title="Show the whole notice" aria-label="Show the whole notice" ref=${show} onClick=${open}><span class="icon-mask icon-mask-chevron-right" aria-hidden="true"></span></button>`
    : html`<button type="button" class="row-btn system-popup-show" ref=${show} onClick=${open}>Show</button>`}
    <dialog class="system-message-dialog" aria-label=${title} ref=${dialog} onClick=${followDialogLink} onKeyDown=${followDialogKey}><header><h2>${title}</h2><button type="button" class="btn" onClick=${copy}>${copied || 'Copy'}</button><button type="button" class="btn" onClick=${close}>Close</button></header><div class=${view.raw ? 'chat-msg-body system-message-dialog-body' : 'chat-msg-body md-rendered system-message-dialog-body'} ref=${content} /></dialog>
  </span>`;
}

function SystemRow({ message, view, host, classes, register }) {
  const handoff = message.switch_handoff;
  const legacyHandoff = !handoff && /^@agt_[^\s]+\s+Switch handoff\b/.test(message.body || '');
  if (handoff) {
    const runtime = (tool, model) => model?.startsWith(`${tool}-`) ? model : [tool, model].filter(Boolean).join('-');
    const from = runtime(handoff.old_tool, handoff.old_model), to = runtime(handoff.new_tool, handoff.new_model);
    const source = handoff.source === 'automatic' ? 'automatic summary' : 'written by the agent';
    const title = `Switch handoff: ${handoff.agent_slug || 'agent'} · ${from} → ${to} (${source})`;
    const content = { ...message, body: String(message.body || '').replace(/^@agt_[^\s]+\s*/, '') };
    return html`<article class=${`${classes} chat-msg-switch-handoff`} data-message-id=${message.id} data-seq=${String(message.seq)} data-no=${String(message.no)} ref=${register}>
      <${SystemMessagePopup} message=${content} view=${view} host=${host} title="Switch handoff" preview=${title} />
      <div class="switch-handoff-meta"><${Stamp} createdAt=${message.created_at} />${view.canDebug && html`<button type="button" class="row-btn quiet-glyph chat-msg-debug-toggle" title="Open debug inspector" aria-label="Open debug inspector"><span class="icon-mask icon-mask-bug" aria-hidden="true"></span></button>`}</div>
    </article>`;
  }
  const content = legacyHandoff ? { ...message, body: message.body.replace(/^@agt_[^\s]+\s+/, '') } : message;
  // A system note that carries a server-written human summary shows people that, with its one server-relative link when the path is
  // one (it starts with "/" and not "//": a client never renders another scheme as a link); the agent-facing body stays whole behind
  // the disclosure. Rows without a summary render as before. The link is a real anchor; the summary text itself is plain.
  const summary = typeof message.summary === 'string' && message.summary ? message.summary : null;
  const link = summary && typeof message.summary_link === 'string' && message.summary_link.startsWith('/') && !message.summary_link.startsWith('//') ? message.summary_link : null;
  const long = !!summary || String(content.body || '').length > 160 || String(content.body || '').includes('\n');
  const preview = summary || String(content.body || '').trim().split('\n', 1)[0];
  const title = summary ? 'System note' : 'System message';
  return html`<article class=${classes} data-message-id=${message.id} data-seq=${String(message.seq)} data-no=${String(message.no)} ref=${register}>
    <div class="chat-msg-system-row">${long ? html`<${SystemMessagePopup} message=${content} view=${view} host=${host} title=${title} preview=${summary ? html`${preview}${link && html` <a href=${link}>Worker output</a>`}` : preview} link=${true} />` : html`<${NoticeBody} message=${content} view=${view} host=${host} />`}${view.expired && html`<${ExpiredMark} />`}<${Stamp} createdAt=${message.created_at} />${view.canDebug && html`<button type="button" class="row-btn quiet-glyph chat-msg-debug-toggle" title="Open debug inspector" aria-label="Open debug inspector"><span class="icon-mask icon-mask-bug" aria-hidden="true"></span></button>`}</div>
    <${Plan} message=${message} />${view.receipts?.length ? html`<${Receipts} receipts=${view.receipts} />` : null}
  </article>`;
}

export function MessageRow({ message, view, host }) {
  const register = useCallback(element => host.registerNode(message.id, element), [message.id]);
  const classes = [view.articleClass, view.needsAttention ? 'needs-attention' : '', view.expired ? 'chat-msg-expired' : '', view.boundary ? 'expiry-boundary' : '', openActionsID.value === `main:${message.id}` ? 'actions-open' : '', view.flash ? 'message-flash' : ''].filter(Boolean).join(' ');
  return html`<${Row} kind="main" message=${message} view=${view} host=${host}>${() => message.author_kind === 'system' ? html`<${SystemRow} message=${message} view=${view} host=${host} classes=${classes} register=${register} />` : html`<${Fragment}><article class=${classes} data-message-id=${message.id} data-seq=${String(message.seq)} data-no=${String(message.no)} ref=${register}>
    ${view.boundary && html`<span class="expiry-label">Older AI chatter won't reach agents automatically</span>`}
    <${MessageMeta} message=${message} view=${view} kind="main" host=${host} />
    <div class=${`chat-msg-bubble${view.flash ? ' message-flash' : ''}`}>${view.quote && html`<${Quote} quote=${view.quote} />`}<${Body} message=${message} view=${view} host=${host} /><${ReferencedMessages} message=${message} /><${Plan} message=${message} /><${Actions} message=${message} host=${host} label=${view.threadLabel} /><${Pills} pills=${view.pills} disabled=${view.reactionsOff} />${!view.chip.hidden && html`<button type="button" class="row-btn thread-chip" title="Open the replies" aria-label=${view.chip.label}>${view.chip.text}</button>`}</div>
    <${AnswerSlot} message=${message} view=${view} host=${host} listed=${/\bself\b/.test(view.articleClass || '') ? ' answer-row answer-row-self' : ' answer-row'} />
    <${Receipts} receipts=${view.receipts} />
  </article><//>`}<//>`;
}

export function MessageList({ entries = [], host, viewOf, restore }) {
  useRestoreOnce(restore);
  return entries.map(message => html`<${MessageRow} key=${message.id} message=${message} view=${viewOf(message)} host=${host} />`);
}
