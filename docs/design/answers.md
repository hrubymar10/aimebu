# Answers: how a question is asked, answered, closed and shown

This is the single source of the answer rules. The code, the tests and the
agent prompt follow it; when they disagree, this file wins and the other is
fixed. The wire and state contract is in `docs/contract.md` (Inbox items);
this file says what a person sees and what an agent is told.

## 1. Kinds

| Kind | Who it is for | Blocks the agent | Shape |
| --- | --- | --- | --- |
| `ask` | a person, through the Inbox | yes | a question or approval with `options` and, when `free_text` is true, a free answer |
| `proposed_answers` | a person, in the chat | no | 2 to 4 quick choices on a message that needs attention |
| `open_questions` | a person, in the chat or the Inbox | no | a questionnaire, answered only through its form |

An `ask` and a `proposed_answers` set are answered the same way (rules 2 and 3).
Open Questions are answered through their dialog only; a reply never answers
them, and a draft that the dialog's Shift-click or touch long press puts in
the composer is the one exception, because the dialog started it.

## 2. While the question is open

- The options render identically under the message in the chat and on the
  Inbox card (both draw `AnswerControls`, `web/js/components/answer-controls.js`).
- **Click or tap** an option: it answers with that option's exact text, as a
  reply to the question.
- **Shift+click or long press** an option: the option's text goes into the
  composer in **answer mode**, labelled "Answer:" in the reply chip. Sending
  that draft answers the question and closes it. The Inbox card has no
  composer, so there the same gesture puts the text in the card's own answer
  field.
- When `free_text` is allowed an **"Own answer…"** button opens an empty
  composer in answer mode (an empty field on the Inbox card).
- Shift+click, long press and "Own answer…" all enter answer mode through one
  function (`Chat.enterAnswerMode`, `web/js/chat.js`), so a new gesture only
  has to call it.
- **An ordinary reply to the question never closes it.** It is a
  clarification: it goes to the agent as a normal message, and the options stay
  active. Only a draft that answer mode started answers
  (`answersThroughInbox`, `web/js/pages/chat/model.js`). The server agrees: no
  message of a person supersedes an explicit ask or one with structured
  answers (`supersedeAsks`, `internal/store/inbox_supersede.go`), and the
  agent's own unrelated messages do not either: an explicit ask is superseded
  only by the same question asked again, or by a later ask posted as a reply
  to the ask's card.

## 3. Once answered

- The options stay visible but disabled; they are never removed.
- A **chosen option** (the answer is exactly that option's text, mention aside)
  gets a check mark and "by <person> · <time>", with a link to the answer message.
- A **custom or edited answer** marks no option. Under the options it shows
  "Answered by <person>: “…”", with a link to the answer message. An edited
  option is custom: only the exact text of an option is a chosen option.
- The answer is an ordinary chat message, shown once, as a reply to the question.
- The Inbox card closes on every device.
- The agent gets the answer once, as a note whose `why` says "an answer to your
  question" and whether "it is one of the options you offered" or "it is the
  person's own answer, not one of your options"
  (`answerKindNote`, `internal/store/inbox_answer_kind.go`).

## 4. Several people

The first answer wins. Another person's answer is refused with
`already_resolved`, and everybody sees who answered and what (rule 3).

## 5. Withdrawal

A withdrawn question greys its options out with "Withdrawn" (and the reason).
A dismissed or system-withdrawn question with structured choices, in an open
room whose agent exists, stays in `GET /api/inbox` and keeps its answer
controls in the chat, like a replaced ask; an author `withdraw_ask` and a
withdrawn explicit ask are final and leave the Inbox. When a person's reply was
in fact the decision, the agent withdraws the question with `withdraw_ask`; the
agent prompt says so.

## 6. A replacing question

When an agent asks the same question again (the same ask text), or replaces an
ask with a newer one posted as a reply to the ask's card, the old question
shows "Replaced by a newer message" and leaves the Inbox; the agent's other
messages leave an ask open beside its other asks, and the agent closes an ask
it no longer wants with `withdraw_ask`. A replaced ask's options stay usable,
as the contract says for a superseded ask (`docs/contract.md`, Inbox items,
"Supersede").

## Where the tests are

| Rule | Test |
| --- | --- |
| 2, chat | `scripts/test-chat-model.cjs` (answersThroughInbox), `scripts/test-chat-page.cjs` (answer mode, Own answer…, reply first) |
| 2, Inbox card | `scripts/test-inbox-page.cjs` |
| 3, 4, 5, 6 in the chat | `scripts/test-chat-page.cjs` |
| 2 to 6, server | `internal/store/answers_rules_test.go` |
| the owner's sequence in a browser | `scripts/test-ui.cjs` ("reply first, then pick an option") |
