package store

import (
	"database/sql"
	"strings"

	"github.com/goccy/go-json"
)

// inThreadSQL is whether the message being written (the named reply_to and thread_root) belongs to the card message's thread.
const inThreadSQL = `(:reply_to<>'' AND (:reply_to=ask.id OR :thread_root=COALESCE(NULLIF(ask.thread_root,''),ask.id)))`

// onlyOpenAttentionSQL is whether the card is the only open attention card of its room (the alias i is the card).
const onlyOpenAttentionSQL = `(SELECT COUNT(*) FROM inbox_item o JOIN message om ON om.id=o.message_id
	WHERE o.room_id=i.room_id AND o.state='open' AND o.kind IN ('question','approval') AND o.requester_kind='agent' AND om.ask_json IS NULL)=1`

// structuredAnswersSQL is whether the card message (alias ask) offers structured answers: proposed answers or open questions.
const structuredAnswersSQL = `(COALESCE(TRIM(ask.proposed_answers_json),'') NOT IN ('','null','[]','{}')
	OR COALESCE(TRIM(ask.open_questions_json),'') NOT IN ('','null','[]','{}'))`

// supersedeAsks closes an agent's older open cards when a later message of
// theirs makes them moot. It runs in InsertMessage's transaction so inbox
// state and message history cannot disagree.
//
// An explicit ask (a card carrying an ask object: an approval, a question with
// options, or a free-text question) waits for its answer through the ask
// itself — a person picking an option, or answering a free-text question, by
// the Inbox answer route. No message of a person's supersedes it, threaded or
// plain: a threaded reply that does not go through the ask leaves the ask and
// its answer controls in place, so an approval can still be decided after it.
// The asking agent's own messages supersede it only when they say so: the same
// question asked again (a later ask whose text is the same — the re-ask after
// an edit replaces the older form), or an explicit replacement (a later ask
// posted as a reply to the ask's card). Any other message of theirs — a plain
// status line, a newer attention card, a different question — leaves the ask
// open beside the agent's other asks: independent asks of one agent stay open
// side by side in the Inbox, and an ask the agent no longer wants is closed
// explicitly, with withdraw_ask.
//
// A question that carries no structured ask (a message flagged needs_attention
// or offering proposed answers) is a message in a conversation rather than a
// form, so a person answers it by talking. A person's reply in the card's
// thread settles it. A plain message in the room (the usual answer is typed in
// the chat, not on the card) settles it only when it is the room's only open
// card of this kind and it offers no structured answers (proposed answers or
// open questions wait for their answer); a message that replies to something
// else, such as another card's answer, is not a plain one, and with two or more
// cards open a plain message cannot tell which it answers and settles none. This
// room rule is decided here, when the message is written, and never by the sweep
// (which cannot tell a card that was unanswered when the message came from one
// answered since). The asking agent closes such a card with its own newer
// message replying to it, or with any newer card of its own (an ask or an
// attention message): its latest card replaces the older ones, structured
// answers or not. A newer attention card does not reach an older card that
// carries an explicit ask: that one follows the ask rule above.
func (tx *Tx) supersedeAsks(message Message) error {
	if message.AuthorKind != "user" && message.AuthorKind != "agent" {
		return nil
	}
	newCard := 0
	if message.AuthorKind == "agent" && asksAPerson(message) {
		newCard = 1
	}
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT i.id,i.project_id,i.agent_id,
		CASE WHEN :author_kind='agent' AND :new_card=1 THEN 'newer card'
			WHEN `+inThreadSQL+` THEN 'answered in thread'
			ELSE 'answered in room' END
		FROM inbox_item i
		JOIN message ask ON ask.id=i.message_id
		WHERE i.room_id=:room_id AND i.state='open' AND i.kind IN ('question','approval')
		AND i.requester_kind='agent' AND ask.seq<:seq
		AND ask.ask_json IS NULL AND (
			:author_kind='user' AND NOT `+structuredAnswersSQL+` AND (`+inThreadSQL+` OR :reply_to='' AND `+onlyOpenAttentionSQL+`)
			OR :author_kind='agent' AND i.requester_id=:author_id AND (:new_card=1 OR :reply_to<>'' AND :reply_to=ask.id))
		ORDER BY i.id`,
		sql.Named("reply_to", message.ReplyTo), sql.Named("thread_root", message.ThreadRoot),
		sql.Named("room_id", message.RoomID), sql.Named("seq", message.Seq),
		sql.Named("author_kind", message.AuthorKind), sql.Named("author_id", message.AuthorID),
		sql.Named("new_card", newCard))
	if err != nil {
		return err
	}
	type item struct{ id, projectID, agentID, reason string }
	var items []item
	for rows.Next() {
		var it item
		if err := rows.Scan(&it.id, &it.projectID, &it.agentID, &it.reason); err != nil {
			rows.Close()
			return err
		}
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	// An explicit ask is superseded only by an ask of the same agent: the same
	// question asked again, or an ask posted as a reply to the ask's card (an
	// explicit replacement). The texts are compared here, in Go, so a stored
	// ask JSON that does not parse can only fail to match, never fail the
	// message that carries it.
	if message.AuthorKind == "agent" && filledJSON(message.AskJSON) {
		askRows, err := tx.tx.QueryContext(tx.ctx, `SELECT i.id,i.project_id,i.agent_id,ask.id,ask.ask_json
			FROM inbox_item i JOIN message ask ON ask.id=i.message_id
			WHERE i.room_id=? AND i.state='open' AND i.kind IN ('question','approval')
			AND i.requester_kind='agent' AND i.requester_id=? AND ask.ask_json IS NOT NULL AND ask.seq<?
			ORDER BY i.id`, message.RoomID, message.AuthorID, message.Seq)
		if err != nil {
			return err
		}
		newText := askText(message.AskJSON)
		for askRows.Next() {
			var it item
			var askID, askJSON string
			if err := askRows.Scan(&it.id, &it.projectID, &it.agentID, &askID, &askJSON); err != nil {
				askRows.Close()
				return err
			}
			if newText != "" && askText(askJSON) == newText || message.ReplyTo != "" && message.ReplyTo == askID {
				it.reason = "newer message"
				items = append(items, it)
			}
		}
		if err := askRows.Err(); err != nil {
			askRows.Close()
			return err
		}
		if err := askRows.Close(); err != nil {
			return err
		}
	}
	for _, it := range items {
		if err := tx.supersedeOneAsk(it.id, it.projectID, it.agentID, message.RoomID, message.ID,
			message.AuthorID, message.CreatedAt, it.reason); err != nil {
			return err
		}
	}
	return nil
}

// supersedeAskItem is the UPDATE both supersede paths run (supersedeOneAsk at message time, closeAnsweredQuestion in the
// settle sweep), so they cannot drift: state, the resolved fields and the rev bump land together with lead_due_at=NULL.
// A superseded routed ask waits for nobody: supersession ends the manager wait, so the item lists in the people's Inbox
// again and answers there like any superseded ask, while the manager's later answer still resolves it (AnswerAskAsAgent).
// recovery_lead_id stays as historical attribution; the message views read it only while the item is open.
func (tx *Tx) supersedeAskItem(itemID, by, at string) error {
	_, err := tx.Exec(`UPDATE inbox_item SET state='superseded',lead_due_at=NULL,rev=rev+1,resolved_by=?,resolved_at=? WHERE id=? AND state='open'`, by, at, itemID)
	return err
}

// supersedeOneAsk sets one open ask `open → superseded` and emits its event, in the caller's transaction.
func (tx *Tx) supersedeOneAsk(itemID, projectID, agentID, roomID, messageID, by, at, reason string) error {
	if err := tx.supersedeAskItem(itemID, by, at); err != nil {
		return err
	}
	_, err := tx.AppendEvent(Event{Kind: "inbox_item_resolved", ProjectID: projectID, RoomID: roomID, AgentID: agentID,
		PayloadJSON: payloadJSON(map[string]string{"inbox_item_id": itemID, "message_id": messageID, "resolution": "superseded", "reason": reason})})
	return err
}

// askText reads an ask card's text out of its stored JSON; an ask JSON that does not parse has no text.
func askText(raw string) string {
	var ask struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal([]byte(raw), &ask); err != nil {
		return ""
	}
	return strings.TrimSpace(ask.Text)
}

// reanswerableSQL is whether a withdrawn card (alias i, its message ask) can still be answered: an agent's question or approval that offers structured
// answers (proposed answers or open questions, no explicit ask), asked by an agent that still exists, in a room that is open, withdrawn by someone
// other than the system (a person's dismissal keeps it answerable; a system withdrawal, one with no resolver or a system resolver, is final), and not
// withdrawn by its own author (an author withdraw_ask records a reason and is final). A card with structured choices keeps them until a person picks
// one (the chat shows them for as long as the answer can be sent), however the card left the Inbox: dismissed, or withdrawn by a restart. A closed
// room or a removed agent cannot receive an answer, so those stay final.
const reanswerableSQL = `i.state='withdrawn' AND i.kind IN ('question','approval') AND i.requester_kind='agent' AND ask.ask_json IS NULL
	AND ` + structuredAnswersSQL + `
	AND COALESCE(i.resolved_by,'')<>'' AND i.resolved_by NOT LIKE 'system%'
	AND COALESCE(json_extract(i.options_json,'$.withdraw_reason'),'')=''
	AND NOT EXISTS(SELECT 1 FROM boundary_pending b WHERE b.inbox_id=i.id)
	AND NOT EXISTS(SELECT 1 FROM agent ag WHERE ag.id=i.agent_id AND ag.revoked_at IS NOT NULL)
	AND EXISTS(SELECT 1 FROM room rm WHERE rm.id=i.room_id AND rm.lifecycle='open')`

// reanswerableListSQL is reanswerableSQL for the inbox listing, whose message alias is msg.
const reanswerableListSQL = `(` + `EXISTS(SELECT 1 FROM message ask WHERE ask.id=i.message_id AND ` + reanswerableSQL + `))`
