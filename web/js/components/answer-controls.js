import { html, render, useState, useRef, useLayoutEffect } from '../ui.js';
import { IconButton } from './icon-button.js';
import { renderMarkdown } from '../markdown.js';
import { renderEntityRefs } from '../entity-refs.js';
import { setTouchGestureBusy } from '../swipe-panels.js';
import { relativeTime, absoluteTime } from '../time.js';

const plainAnswer = body => String(body || '').replace(/^@[a-z0-9][a-z0-9_-]*(?:@[a-z0-9_.-]+)?\s+/i, '').trim();
const answerLabel = (item, body) => item.open_questions?.length
  ? plainAnswer(body).replace(/\n+/g, ' · ')
  : chosenOption(item.proposed_answers, body) || plainAnswer(body);
const Check = () => html`<span class="icon-mask icon-mask-check" aria-hidden="true" title="Answered"></span>`;

// The "by <person> · <time>" of a receipt: the time is the answer message's, read by the page from the server (`at`), and is left out of one the page has not read.
const ByLine = ({ person, at }) => html`<span class="answer-choice-by">by ${person}${at ? html` · <time dateTime=${at} data-time-tip=${absoluteTime(at)}>${relativeTime(at)}</time>` : ''}</span>`;

// What an answered question looks like (docs/design/answers.md, rule 3): its options stay, switched off, never removed. An option that was chosen carries a check mark and who
// chose it and when, with a link to the answer message. A custom (typed or edited) answer marks no option and says "Answered by <person>: “text”" under the options instead.
// A closed question (withdrawn, replaced, expired) draws its options as resolved pills with no history line, so nothing looks answerable (the ask-card-states pin).
function AnsweredChoices({ item, answered, author, replyNo, at, closed = false }) {
  // The body of an answer the page has not read yet is empty: the receipt then says who answered from what it already has (or just "Answered").
  const text = answerLabel(item, answered), person = author || 'someone';
  const label = text || (author ? `Answered by ${author}` : 'Answered');
  // One reply answers every question of a set, so a set of questions is always answered in full.
  const total = item.open_questions?.length || 0;
  const count = total ? html`<span class="answer-choice-count">(${total}/${total})</span>` : null;
  const options = total ? [] : item.proposed_answers || item.options || [], pick = options.length ? chosenOption(options, answered) : '';
  const receipt = text ? `Answered by ${person}${total ? ` (${total}/${total})` : ''}: ${text}` : `${label}${total ? ` (${total}/${total})` : ''}`;
  const link = !closed && replyNo && html`<a class="msg-ref answer-choice-reply answer-history-link" href=${`#${replyNo}`} data-no=${String(replyNo)} aria-label=${`Go to ${person}'s answer`} title="Go to answer"><span class="icon-mask icon-mask-external-link" aria-hidden="true"></span></a>`;
  const custom = text && !pick && options.length > 0;
  return html`<div class="answer-choice-row" aria-label=${closed ? undefined : receipt}>
    ${closed ? options.map(option => html`<button type="button" class="answer-choice-pill" key=${option} disabled>${option}</button>`)
      : options.length ? options.map(option => html`<button type="button" class=${`answer-choice-pill${option === pick ? ' chosen' : ''}`} key=${option} disabled aria-label=${option === pick ? `${option}, chosen by ${person}` : `${option}, not chosen`}>${option === pick && html`<${Check} />`}${option}</button>`)
      : html`<button type="button" class="answer-choice-pill chosen" disabled aria-label=${receipt}><${Check} />${label}</button>`}
    ${!closed && count}${!closed && text && !custom && html`<${ByLine} person=${person} at=${at} />`}${!closed && !text && options.length > 0 && html`<span class="answer-choice-by">${label}</span>`}${!closed && !custom && link}
  </div>
  ${!closed && custom ? html`<p class="answer-custom-line" data-custom-answer="true">Answered by ${person}: “${plainAnswer(answered).replace(/\s+/g, ' ')}”${at ? html` · <time dateTime=${at} data-time-tip=${absoluteTime(at)}>${relativeTime(at)}</time>` : ''} ${link}</p>` : null}
  ${!closed && !custom && html`<div class="answer-history"><span class="answer-history-status">${receipt}</span></div>`}`;
}

// The answers under a question: the proposed answers as buttons, Open Questions, and (in the inbox) a field for an answer of one's own; and what they look like once nothing is
// open for them. `mention` ("@author") is put in front of a proposed answer, as v1 does, so the reply reads as an answer to that person; `compose(text)` puts the text in the
// composer, with the reply link, instead of sending it (Shift-click, or a touch long press). Without it a Shift-click sends like any click. With `freeAnswer` (the inbox, which has
// no composer) a compact "Own answer…" button under the chips opens a small text field. `className` is added to the root (a message list row's slot), `disabled` switches every control
// off from outside, and the rest of the props (data attributes) go on the root.
// `answered` (the answer's text, `''` for one the page has not read yet) draws the saved style's receipt. A question that can no longer be
// answered (`disabled` without `answered`) keeps its controls switched off.
// `closed` draws the unavailable options as resolved pills, with the status beside them (the ask-card-states pin).

// A touch long press on a proposed answer, or on the Open Questions dialog's "Send answers", edits it in the composer, the way Shift+click does
// on the desktop: the hold fires the edit, the tap that ends early (or moves — that is a scroll) still sends. The message's context menu keeps
// off these buttons on such a press (chat.js hands the long press over here), and the browser's own callout is kept off by the buttons' CSS.
// `fired` swallows the one click the lift after the hold would still send (a form send on the dialog's submit button), and the next touch starts
// fresh. While a press is down it holds the swipe gesture off: setTouchGestureBusy(true) when the press starts and false when it ends (a lift, a
// cancel, or a move that turns the press into a scroll), so the phone's panel swipe never takes the touch the long press owns
// (web/js/swipe-panels.js, the long press hook). Both buttons share the one hook below.
const LONG_PRESS_MS = 500, LONG_PRESS_SLOP_PX = 10;

// The one touch long press of the answer controls: a hold runs the button's edit (the Shift-click twin), everything else leaves the button to its
// click, and a button with no edit to hold for gets no touch handlers at all.
function useTouchLongPress() {
  const press = useRef({ fired: false, active: null });
  useLayoutEffect(() => () => { if (press.current.active) clearTimeout(press.current.active.timer); }, []);
  // The click the lift after the hold would still send is swallowed once: on a submit button (the dialog's) the click's default form send goes with it.
  const swallowClick = event => {
    if (!press.current.fired) return false;
    press.current.fired = false;
    event?.preventDefault?.();
    return true;
  };
  // Every way a press ends gives the swipe gesture back. A hold that takes the button away with it (the dialog's edit closes the dialog) ends
  // the press itself: the lift then lands on a detached button no touch handler of ours is on any more, so nothing else would.
  const release = () => {
    if (press.current.active) clearTimeout(press.current.active.timer);
    press.current.active = null;
    setTouchGestureBusy(false);
  };
  const touchProps = onHold => {
    if (!onHold) return {};
    return {
      onTouchStart: event => {
        if (event.touches.length !== 1) return;
        const at = event.touches[0], state = { x: at.clientX, y: at.clientY, timer: 0 };
        press.current.fired = false;
        press.current.active = state;
        setTouchGestureBusy(true);
        state.timer = setTimeout(() => { press.current.fired = true; onHold(); }, LONG_PRESS_MS);
      },
      onTouchMove: event => {
        const state = press.current.active, at = event.touches[0];
        if (state && at && Math.hypot(at.clientX - state.x, at.clientY - state.y) > LONG_PRESS_SLOP_PX) { clearTimeout(state.timer); press.current.active = null; setTouchGestureBusy(false); }
      },
      onTouchEnd: () => { if (press.current.active) clearTimeout(press.current.active.timer); press.current.active = null; setTouchGestureBusy(false); },
      onTouchCancel: () => { if (press.current.active) clearTimeout(press.current.active.timer); press.current.active = null; setTouchGestureBusy(false); },
      onContextMenu: event => { if (press.current.active) { event.preventDefault(); event.stopPropagation(); } },
    };
  };
  return { swallowClick, release, touchProps };
}

export function AnswerControls({ item, submit = null, mention = '', compose = null, freeAnswer = false, disabled = false, answered = null, answerAuthor = '', answerReplyNo = null, answerAt = '', closed = false, className = '', ...rest }) {  const [pending, setPending] = useState(false), [error, setError] = useState(''), [free, setFree] = useState(false), [, refresh] = useState(0);
  const field = useRef(null), form = useRef(null), hold = useTouchLongPress();
  // The newest item and submit of the controls on the page are what an open dialog uses when it sends, and the count is drawn again when the dialog changes an answer.
  useLayoutEffect(() => {
    if (!item.open_questions?.length || !submit) return undefined;
    const key = draftKey(item), entry = { item, submit, compose: compose && (text => compose(mention ? `${mention} ${text}` : text)), refresh: () => refresh(count => count + 1) };
    live.set(key, [...(live.get(key) || []), entry]);
    return () => { live.set(key, (live.get(key) || []).filter(other => other !== entry)); settleLive(key); };
  });
  // The Inbox has no composer: its "Own answer…" opens this small field, and Shift-click on an option puts the option's text in it to edit before sending.
  const ownField = freeAnswer && !compose && item.free_text, [seed, setSeed] = useState('');
  const openOwn = value => { setSeed(value); setFree(true); };
  useLayoutEffect(() => { if (free) { if (seed && field.current) field.current.value = seed; field.current?.focus(); } }, [free, seed]);
  const done = answered !== null, off = pending || disabled || done;
  const send = async value => {
    if (!value || pending || !submit) return;
    setPending(true);
    // Only a sent answer counts: a refusal (false, or a silent undefined from an early exit) clears the local pending
    // and keeps the draft under the fallback copy.
    try { if (await submit(value) !== true) throw new Error('Could not send answer'); }
    catch (failure) { setPending(false); setError(failure.message || 'Could not send answer'); }
  };
  const values = item.proposed_answers || (item.open_questions?.length ? [] : item.options || []);
  // The touch handlers of one proposed-answer button: the hold edits (`compose`), everything else leaves the button to its click.
  const pressProps = value => hold.touchProps(compose ? () => compose(mention ? `${mention} ${value}` : value) : null);
  // The server knows a set of questions only as answered (one reply carries every answer) or not; the count of a draft is this page's own.
  const count = !item.open_questions?.length ? '' : done ? `${item.open_questions.length}/${item.open_questions.length}` : off && !submit ? `0/${item.open_questions.length}` : `${answeredCount(loadAnswers(item))}/${item.open_questions.length}`;
  const chosen = done ? chosenOption(values, answered) : '';
  if (done) return html`<div class=${`answer-controls answer-controls-resolved${className}`} ...${rest}>
    <${AnsweredChoices} item=${item} answered=${answered} author=${answerAuthor || item.answer_author_name} replyNo=${answerReplyNo || item.answer_message_no} at=${answerAt || item.answer_at} closed=${closed} />
  </div>`;
  return html`<div class=${`answer-controls${className}`} ...${rest}>
    ${item.open_questions?.length ? html`<button type="button" class="btn open-questions-open" disabled=${off} onClick=${() => openQuestions(item, !!compose)}><span>Open Questions</span>${' '}<span class="open-questions-count">${count}</span></button>` : null}
    ${values.map(value => {
      const text = mention ? `${mention} ${value}` : value;
      return html`<button type="button" class=${`btn proposed-answer-btn${value === chosen ? ' chosen' : ''}`} key=${value} disabled=${off} aria-pressed=${done ? String(value === chosen) : undefined} title=${compose ? 'Send this answer (Shift-click or touch-and-hold to edit it in the composer first)' : ownField ? 'Send this answer (Shift-click to edit it first)' : 'Send this answer'}
        onClick=${event => { if (hold.swallowClick(event)) return; if (event.shiftKey && compose) compose(text); else if (event.shiftKey && ownField) openOwn(value); else send(text); }}
        ...${pressProps(value)}>${value}</button>`;
    })}
    ${item.free_text && (compose || freeAnswer) ? html`<button type="button" class="btn proposed-answer-btn answer-free-open" aria-expanded=${compose ? undefined : String(free)} title="Write an answer of your own" disabled=${off}
      onClick=${() => { if (compose) compose(mention ? `${mention} ` : ''); else setFree(!free); }}>Own answer…</button>` : null}
    ${ownField ? html`<form class="answer-other" ref=${form} hidden=${!free} onSubmit=${event => { event.preventDefault(); send(field.current.value.trim()); }}>
        <textarea required rows="2" placeholder="Your answer" aria-label="Your answer" ref=${field} disabled=${off} onKeyDown=${event => { if (event.key === 'Enter' && (event.ctrlKey || event.metaKey) && !event.isComposing) { event.preventDefault(); form.current.requestSubmit(); } }}></textarea>
        <button type="submit" class="btn btn-primary" disabled=${off}>Send answer</button></form>` : null}
    ${item.state === 'superseded' ? html`<small class="answer-replaced">Replaced by a newer message</small>` : null}
    ${error ? html`<p class="answer-error" role="alert">${error}</p>` : null}
  </div>`;
}

// The option a reply chose: the one whose text the reply is exactly (after the "@agent" mention a click puts in front, whitespace collapsed); '' for any other reply. An edited
// option is a custom answer and marks no option (docs/design/answers.md, rule 3); the server tells the agent the same way (internal/store/inbox_answer_kind.go).
export function chosenOption(values, body) {
  const plain = String(body || '').replace(/^@[a-z0-9][a-z0-9_-]*(?:@[a-z0-9_.-]+)?\s+/i, '').replace(/\s+/g, ' ').trim();
  return (values || []).find(value => plain === String(value).replace(/\s+/g, ' ').trim()) || '';
}

const wrappedReason = reason => String(reason || '').match(/[\s\S]{1,40}/gu)?.map((part, index) => html`${index ? html`<wbr />` : null}${part}`);

// A resolved question points to the person's reply. A closed one has a single quiet status; a superseded ask has no history line.
export function AnswerHistory({ message, answered, className = '' }) {
  if (!answered && message.answer_state === 'superseded') return null;
  if (!answered) {
    const status = message.answer_state === 'expired' ? 'Expired' : message.answer_state === 'withdrawn'
      ? message.answer_withdraw_author_name
        ? html`Withdrawn by ${message.answer_withdraw_author_name}: ${wrappedReason(message.answer_withdraw_reason)}`
        : message.answer_withdraw_reason ? html`Withdrawn: ${wrappedReason(message.answer_withdraw_reason)}` : 'Withdrawn'
      : 'No longer pending';
    return html`<div class=${`answer-history${className}`} data-answered="false"><span class="answer-history-status">${status}</span></div>`;
  }
  const chosen = message.answer_body || '';
  const plain = chosen.replace(/^@[a-z0-9][a-z0-9_-]*(?:@[a-z0-9_.-]+)?\s+/i, '').replace(/\s+/g, ' ').trim();
  const choice = chosenOption(message.proposed_answers, chosen);
  const summary = message.open_questions?.length
    ? `Answered by ${message.answer_author_name || 'someone'} (${message.open_questions.length}/${message.open_questions.length})`
    : `Answered by ${message.answer_author_name || 'someone'}: ${choice || [...plain].slice(0, 60).join('')}${[...plain].length > 60 && !choice ? '…' : ''}`;
  const content = html`<span class="icon-mask icon-mask-check" aria-hidden="true"></span><span>${summary}</span>`;
  const no = message.answer_message_no;
  return html`<div class=${`answer-history${className}`} data-answered="true">
    ${no ? html`<a class="msg-ref answer-history-link" href=${`#${no}`} data-no=${String(no)} title=${`Go to reply #${no}`}>${content}</a>`
      : html`<span class="answer-history-link">${content}</span>`}
  </div>`;
}

// Open Questions drafts live per inbox item (or per question set when the item has no id) so closing the dialog, or the card being drawn again, never loses answers. They are
// mirrored to sessionStorage so a reload keeps them too, and dropped once the answers are sent or the questions change.
const drafts = new Map();

function draftKey(item) { return String(item.id ?? 'questions'); }
function signature(item) { return item.open_questions.map(question => `${question.question}\u0000${(question.options || []).join('\u0001')}`).join('\u0002'); }

function loadAnswers(item) {
  const key = draftKey(item), sig = signature(item);
  let draft = drafts.get(key);
  if (!draft) {
    try { draft = JSON.parse(sessionStorage.getItem(`aimebu2.oq.${key}`) || 'null') || undefined; } catch { draft = undefined; }
  }
  if (!draft || draft.sig !== sig || !Array.isArray(draft.answers) || draft.answers.length !== item.open_questions.length) {
    draft = { sig, answers: item.open_questions.map(() => ({ choice: null, text: '' })) };
  }
  drafts.set(key, draft);
  return draft.answers;
}

function saveAnswers(item) {
  const draft = drafts.get(draftKey(item));
  if (!draft) return;
  try { sessionStorage.setItem(`aimebu2.oq.${draftKey(item)}`, JSON.stringify(draft)); } catch { /* storage unavailable: keep the in-memory draft */ }
}

function clearAnswers(item) {
  drafts.delete(draftKey(item));
  try { sessionStorage.removeItem(`aimebu2.oq.${draftKey(item)}`); } catch { /* ignore */ }
}

function isAnswered(answer) {
  return answer.choice !== null && (answer.choice !== 'other' || answer.text.trim() !== '');
}

function answeredCount(answers) { return answers.filter(isAnswered).length; }

function answerLine(question, index, answer) {
  if (answer.choice === 'other') return `Q${index + 1}) other) ${answer.text.trim()}`;
  const optionIndex = Number(answer.choice);
  return `Q${index + 1}) ${String.fromCharCode(97 + optionIndex)}) ${question.options[optionIndex]}`;
}

// A question's description is Markdown, drawn by the one renderer the chat uses.
function Description({ source }) {
  const host = useRef(null);
  useLayoutEffect(() => { host.current.replaceChildren(renderMarkdown(source)); renderEntityRefs(host.current, { keepUnresolved: true }); }, [source]);
  return html`<div class="answer-description" ref=${host}></div>`;
}

// The dialog is a root of its own on the page body, keyed by the item, not a child of the controls: the controls are drawn again by live things (a reaction, a receipt, a
// new revision of the item) and a person filling in the questions must not lose the dialog under their hands. What it needs from the controls is looked up when it needs it.
const live = new Map(), dialogs = new Map();
const latest = key => (live.get(key) || []).at(-1);
const changedFor = key => { for (const entry of live.get(key) || []) entry.refresh(); };
// When the last controls of an item are gone for good (answered, removed, the row left the page) the dialog goes with them, and the key is forgotten: it could only send through
// controls that no longer exist, and an old revision's. A row drawn again unmounts and mounts its controls in one go, so this looks again once the page has drawn.
function settleLive(key) {
  requestAnimationFrame(() => {
    if ((live.get(key) || []).length) return;
    live.delete(key);
    dialogs.get(key)?.close();
  });
}

function openQuestions(item, canCompose) {
  const key = draftKey(item);
  if (dialogs.has(key)) return;
  const host = document.createElement('div'); document.body.append(host);
  const close = () => { if (dialogs.get(key)?.host !== host) return; render(null, host); host.remove(); dialogs.delete(key); changedFor(key); };
  dialogs.set(key, { host, close });
  render(html`<${OpenQuestions} item=${item} submit=${text => latest(key)?.submit(text) ?? false}
    composer=${() => (live.get(key) || []).findLast(control => control.compose)?.compose}
    canCompose=${canCompose} onChange=${() => changedFor(key)} onClose=${close} />`, host);
}

function OpenQuestions({ item, submit, composer, canCompose, onChange, onClose }) {
  const hold = useTouchLongPress();
  const questions = item.open_questions, total = questions.length;
  const answersRef = useRef(null);
  if (!answersRef.current) answersRef.current = loadAnswers(item);
  const answers = answersRef.current;
  // Resume at the first unanswered question, or on the review step when done.
  const [index, setIndex] = useState(() => { const first = answers.findIndex(answer => !isAnswered(answer)); return first < 0 ? total : first; });
  const [error, setError] = useState(''), [pending, setPending] = useState(false), [, bump] = useState(0);
  const dialog = useRef(null), arrowing = useRef(false), others = useRef([]);
  useLayoutEffect(() => { dialog.current.showModal(); }, []);
  const go = target => { setIndex(Math.max(0, Math.min(total, target))); setError(''); };
  const changed = () => { saveAnswers(item); onChange?.(); bump(count => count + 1); };
  // Moving between the options with the arrow keys changes the choice too, but that is looking around, not answering: only a click, Enter or Space picks and moves on.
  const choose = (qIndex, choice) => {
    answers[qIndex].choice = choice;
    if (choice === 'other') { others.current[qIndex]?.focus(); changed(); return; }
    saveAnswers(item); onChange?.();
    if (arrowing.current) { bump(count => count + 1); return; }
    // Picking an option moves on: to the next question, and from the last one to the review once every question has an answer.
    if (qIndex < total - 1) go(qIndex + 1);
    else if (answeredCount(answers) === total) go(total);
    else bump(count => count + 1);
  };
  const count = answeredCount(answers), all = count === total, onReview = index === total;
  const submitAll = async (event, edit = false) => {
    event.preventDefault();
    if (pending) return;
    const missing = answers.findIndex(answer => !isAnswered(answer));
    if (missing >= 0) { go(missing); setError(`Answer question ${missing + 1} before sending.`); return; }
    const text = questions.map((question, qIndex) => answerLine(question, qIndex, answers[qIndex])).join('\n');
    if (edit) {
      const compose = composer();
      if (!compose) setError('The room composer is no longer available.');
      else {
        dialog.current.addEventListener('close', () => compose(text), { once: true });
        dialog.current.close();
      }
      return;
    }
    setPending(true);
    try {
      // Only a sent answer counts: a refusal clears the local pending and keeps the draft under the fallback copy.
      if (await submit(text) !== true) throw new Error('Could not send answers');
      clearAnswers(item);
      dialog.current.close();
    } catch (failure) { setPending(false); setError(failure.message || 'Could not send answers'); }
  };
  return html`<dialog class="answer-dialog open-questions-dialog dialog-card dialog-card-primary" id="open-questions-dialog" ref=${dialog} onClose=${onClose}>
    <form noValidate onSubmit=${submitAll}>
      <h2>Open Questions</h2>
      <p class="open-questions-subtitle" aria-live="polite">${onReview ? `Review ${count}/${total} answers` : `Question ${index + 1} of ${total}`}</p>
      <div class="open-questions-steps">
        ${questions.map((_, stepIndex) => html`<button type="button" key=${stepIndex} class=${['row-btn', 'open-questions-step', stepIndex === index ? 'active' : '', isAnswered(answers[stepIndex]) ? 'answered' : ''].filter(Boolean).join(' ')} aria-label=${`Question ${stepIndex + 1}`} aria-current=${stepIndex === index ? 'step' : 'false'} onClick=${() => go(stepIndex)}>${String(stepIndex + 1)}</button>`)}
        <button type="button" class=${['row-btn', 'open-questions-step', 'open-questions-review-step', onReview ? 'active' : '', all ? 'answered' : ''].filter(Boolean).join(' ')} aria-label="Review and send answers" disabled=${!all} onClick=${() => go(total)}>Send</button>
      </div>
      ${questions.map((question, qIndex) => html`<fieldset class="open-question-sheet" key=${qIndex} hidden=${qIndex !== index}
        onKeyDown=${event => { arrowing.current = event.key.startsWith('Arrow'); }} onKeyUp=${() => { arrowing.current = false; }}>
        <legend>${`Q${qIndex + 1}) ${question.question}`}</legend>
        ${question.description ? html`<${Description} source=${question.description} />` : null}
        ${question.options.map((option, optionIndex) => html`<label key=${optionIndex}><input type="radio" name=${`question-${qIndex}`} value=${String(optionIndex)} checked=${answers[qIndex].choice === String(optionIndex)} onChange=${() => choose(qIndex, String(optionIndex))} />
          <span class="open-question-option"><strong>${`${String.fromCharCode(97 + optionIndex)})`}</strong>${` ${option}`}</span></label>`)}
        <label><input type="radio" name=${`question-${qIndex}`} value="other" checked=${answers[qIndex].choice === 'other'} onChange=${() => choose(qIndex, 'other')} />
          <span class="open-question-option">Other</span>
          <input type="text" placeholder="Your answer" aria-label=${`Other answer for question ${qIndex + 1}`} value=${answers[qIndex].text} ref=${node => { others.current[qIndex] = node; }}
            onFocus=${() => { if (answers[qIndex].choice !== 'other') choose(qIndex, 'other'); }}
            onInput=${event => { answers[qIndex].text = event.currentTarget.value; if (answers[qIndex].choice !== 'other') choose(qIndex, 'other'); else changed(); }}
            onKeyDown=${event => { if (event.key === 'Enter') { event.preventDefault(); if (isAnswered(answers[qIndex])) go(qIndex + 1); } }} /></label>
      </fieldset>`)}
      <div class="open-questions-review" hidden=${!onReview}><ol>${questions.map((question, qIndex) => html`<li key=${qIndex}><strong>${`Q${qIndex + 1}) ${question.question} `}</strong>${isAnswered(answers[qIndex]) ? answerLine(question, qIndex, answers[qIndex]).replace(/^Q\d+\) /, '') : 'Not answered'}${' '}<${IconButton} name="edit" label=${`Edit question ${qIndex + 1}`} className="open-questions-edit" onClick=${() => go(qIndex)} /></li>`)}</ol></div>
      <p class="answer-error" role="alert" hidden=${!error}>${error}</p>
      <div class="answer-dialog-actions open-questions-actions">
        <button type="button" class="btn open-questions-close" title="Your answers are kept" onClick=${() => dialog.current.close()}>Close</button>
        <button type="button" class="btn open-questions-back" disabled=${index === 0} onClick=${() => go(index - 1)}>Back</button>
        <span class="open-questions-progress">${`${count}/${total} answered`}</span>
        <button type="button" class="btn btn-primary open-questions-next" hidden=${onReview} disabled=${index === total - 1 && !all} onClick=${() => go(index + 1)}>Next</button>
        <button type="submit" class="btn btn-primary open-questions-send" hidden=${!onReview} disabled=${!all || pending}
          title=${canCompose ? 'Send answers (Shift-click or touch-and-hold to edit them in the composer first)' : 'Send answers'}
          onClick=${event => { if (hold.swallowClick(event)) return; if (event.shiftKey && canCompose) void submitAll(event, true); }}
          ...${hold.touchProps(canCompose ? () => { hold.release(); void submitAll({ preventDefault() {} }, true); } : null)}>Send answers</button>
      </div>
    </form>
  </dialog>`;
}
