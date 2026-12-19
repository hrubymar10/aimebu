package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/answer"
)

const droppedReplyNotePrefix = "Your previous reply was dropped: "

func safeHeldRoom(room string) string {
	if room == "" {
		return "unknown room"
	}
	return answer.SafeToken(room)
}

// heldMessageLine renders one message of a held or dropped reply: its zero-based position, its safe room and the canonical reason.
func heldMessageLine(index int, room, detail string) string {
	return fmt.Sprintf("message %d (%s): %s", index, safeHeldRoom(room), detail)
}

func heldNoteWoken(tx *Tx, turnID string) (bool, error) {
	var woken bool
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM turn_note tn JOIN note n ON n.id=tn.note_id JOIN message m ON m.id=n.message_id
		WHERE tn.turn_id=? AND m.author_kind='system' AND (m.body LIKE ? OR m.body LIKE ? OR m.body LIKE ?))`,
		turnID, heldReplyNotePrefix+"%", partialHeldNotePrefix+"%", droppedReplyNotePrefix+"%").Scan(&woken)
	return woken, err
}

// partialHeldText says which messages of a reply were held alone, for the Inbox card and the room's system row.
func partialHeldText(held []HeldMessage, total int) string {
	parts := make([]string, 0, len(held))
	for _, h := range held {
		parts = append(parts, fmt.Sprintf("message %d of %d (%s): %s", h.Index, total, safeHeldRoom(h.Room), answer.CanonicalHeldReason(h.Error, h.ErrorClass)))
	}
	delivered := total - len(held)
	return fmt.Sprintf("%s held; the other %d delivered", strings.Join(parts, ", "), delivered)
}

// writeHeldMessages lists refused messages without copying their text into room history, which may be readable by people other than the author.
func writeHeldMessages(b *strings.Builder, held []HeldMessage, agentOnly bool) {
	for _, h := range held {
		fmt.Fprintf(b, "\n- %s", heldMessageLine(h.Index, h.Room, answer.CanonicalHeldReason(h.Error, h.ErrorClass)))
		switch {
		case agentOnly:
			b.WriteString(" Send it to that agent with the `dm_agent` tool. If that tool refuses the target, ask your lead or dispatcher to relay it; keep private text out of this room.")
		case IsAgentDMRefusal(h.Error):
			b.WriteString(" dm_agent refused it; send it again when `dm_agent` would accept it, or ask your lead or dispatcher to relay it; keep private text out of the room that woke this turn.")
		case h.Error == outsideProjectDetail:
			b.WriteString(" This room is in another project; to reach an agent there use the `dm_agent` tool, and to reach a person use your own project's rooms.")
		case h.Reason == "room_closed":
			b.WriteString(" That room is closing or closed; use an open room of your project.")
		default:
			b.WriteString(" Send it to a room of your project that you are a member of.")
		}
		b.WriteString(" The original reply remains in your session.")
	}
}

// writeErrorHint ends a held-answer note with the shared error hint when a message was refused for a reason the agent cannot repair by
// correcting its answer (a room it may not post in, a closed room). The class is the held reason, never the text: an invalid_answer or a
// missed_mention is the agent's to fix and gets no hint.
func writeErrorHint(b *strings.Builder, held []HeldMessage) {
	for _, h := range held {
		if h.Reason != "invalid_answer" && h.Reason != "missed_mention" {
			b.WriteString("\n" + answer.ErrorHint)
			return
		}
	}
}

type heldReasonView struct {
	Detail string
	Class  string
	Kind   string
	Reason string
}

func viewHeldReceipt(saved AnswerReceipt) heldReasonView {
	class := saved.ErrorClass
	detail := saved.Error
	if detail != "" && class == "" {
		class = answer.LegacyErrorClass(detail)
	}
	if detail != "" {
		detail = answer.CanonicalHeldReason(detail, class)
	}
	return heldReasonView{Detail: detail, Class: class, Kind: saved.HeldKind, Reason: saved.HeldReason}
}

func candidateRoomList(raw string) []string {
	var shape struct {
		Messages []struct {
			Room string `json:"room"`
		} `json:"messages"`
	}
	if json.Unmarshal([]byte(raw), &shape) != nil || len(shape.Messages) == 0 {
		return nil
	}
	rooms := make([]string, len(shape.Messages))
	for i, message := range shape.Messages {
		rooms[i] = message.Room
	}
	return rooms
}

func droppedReplyAction(saved AnswerReceipt) (summary, action string) {
	if saved.HeldKind == "missed_mention" {
		return "Dropped: mentioned an address that cannot be reached here", "resolve the mentions or contact the agent with dm_agent, then send your final answer again if it is still needed."
	}
	if saved.Error == "dispatch_failed" {
		return "Dropped: the correction could not run", "the correction could not dispatch or run; send your final answer again when the agent is running again."
	}
	if saved.HeldReason == "not_member" || saved.HeldReason == "room_closed" || saved.HeldKind == "not_member" || saved.HeldKind == "room_closed" ||
		saved.Error == "room_closed" || saved.Error == "gate_paused" {
		return "Dropped: the target room refused the reply", "fix the room membership or choose an open room of your project, then send your final answer again if it is still needed."
	}
	return "Dropped: the reply could not be delivered", "send one corrected JSON answer object if you still need to report it."
}

// droppedAnswerNote tells the agent, in a room only it is addressed in, that its reply was dropped after the repair failed. It carries
// the canonical reason and no candidate text, and stays out of rooms the agent can no longer read.
func (tx *Tx) droppedAnswerNote(parent answerTurn, projectID, inboxID string, saved AnswerReceipt, candidateRaw string) error {
	view := viewHeldReceipt(saved)
	summary, action := droppedReplyAction(saved)
	roomID := ""
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT r.id FROM room r JOIN room_member rm ON rm.room_id=r.id AND rm.member_kind='agent' AND rm.member_id=? AND rm.left_at IS NULL
		JOIN agent a ON a.id=? WHERE r.project_id=? AND r.lifecycle='open'
		ORDER BY CASE WHEN r.id=? THEN 0 WHEN r.id=a.home_room_id THEN 1 ELSE 2 END,r.created_at,r.id LIMIT 1`, parent.agentID, parent.agentID, projectID, parent.roomID).Scan(&roomID)
	if errors.Is(err, sql.ErrNoRows) {
		_, err = tx.AppendEvent(Event{Kind: "answer_drop_note_skipped", ProjectID: projectID, RoomID: parent.roomID, AgentID: parent.agentID, TurnID: parent.id,
			PayloadJSON: payloadJSON(map[string]string{"reason": "no_open_member_room", "inbox_item_id": inboxID})})
		return err
	}
	if err != nil {
		return err
	}
	var b strings.Builder
	b.WriteString(droppedReplyNotePrefix)
	b.WriteString("your final answer was not delivered")
	if view.Detail != "" {
		b.WriteString(": ")
		b.WriteString(view.Detail)
	}
	b.WriteString(".")
	rooms := candidateRoomList(candidateRaw)
	if len(saved.HeldMessages) > 0 {
		for _, h := range saved.HeldMessages {
			b.WriteString("\n- " + heldMessageLine(h.Index, h.Room, answer.CanonicalHeldReason(h.Error, h.ErrorClass)))
		}
	} else {
		for i, room := range rooms {
			b.WriteString("\n- " + heldMessageLine(i, room, view.Detail))
		}
	}
	b.WriteString(" " + strings.ToUpper(action[:1]) + action[1:])
	b.WriteString(" The original reply remains in your session.")
	_, err = tx.InsertMessage(Message{RoomID: roomID, AuthorKind: "system", AuthorID: "system", Body: b.String(), Summary: summary, OnlyTargets: []string{parent.agentID}})
	return err
}
