package store

import (
	"database/sql"
	"errors"
	"slices"
	"strings"
)

// silentTurnEvent is the event kind that records a silent-turn notice; the debounce reads it.
const silentTurnEvent = "silent_turn"

// silentTurnNotice runs after a normal turn committed an answer with no message. A worker that was addressed (a note from an agent or a person
// that is not a broadcast or a group tag) and ended its turn without a word may have left work behind (a harness background job that will
// never wake it), so each room the turn was addressed in gets the system line "<agent> ended its turn without a message", and every agent
// that addressed it is woken (reason silent_turn) to check whether it still owes something, unless it already answered that author after the
// note or reacted to the message that woke it (answeredAfter; the reaction check in the loop). A turn that added a reaction has answered (the
// prompt asks for a reaction instead of an acknowledgement message), so it is not announced. A lead has nobody above it to tell. A turn woken
// only by system notes (a command's end, a scheduled note) owes nobody an answer from this turn — but a worker that still owes work from an
// earlier address must not sit idle unnoticed either (a held reply settled quietly once left a worker idle for hours), so such a turn still
// raises the notice when the worker owes work: it has been addressed since its last handoff, or since it was spawned when it never handed
// off, and has not handed off since; it has no command of its own queued or running (the command's end will wake it); no note is queued
// for it; and it has not answered the address since (after the address a message of its own in that room mentions the author or replies to
// one of the author's messages). That notice goes to whoever addressed it last among the addresses it has not answered, in the room that
// note came from. A turn that carried a broadcast or a group tag
// stays excluded either way. It is said once until the agent next posts a message, so a worker that keeps answering nothing does not wake
// its author again and again; the notice itself is a system note for the author, so the author's own silent answer to it never raises
// another one.
func (tx *Tx) silentTurnNotice(turn answerTurn) error {
	var isLead bool
	var projectID string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT r.cap_is_lead,a.project_id FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=?`, turn.agentID).Scan(&isLead, &projectID); err != nil {
		return err
	}
	if isLead {
		return nil
	}
	// A reaction is how the prompt asks agents to acknowledge, so a turn that reacted to anything has answered: it is not silent. The turn's
	// window starts when it started running, or (for a turn never marked running) when its first note was queued.
	var reacted bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM reaction WHERE member_kind='agent' AND member_id=? AND created_at>=
		COALESCE((SELECT started_at FROM turn WHERE id=?),(SELECT MIN(n.created_at) FROM turn_note tn JOIN note n ON n.id=tn.note_id WHERE tn.turn_id=?),''))`,
		turn.agentID, turn.id, turn.id).Scan(&reacted); err != nil {
		return err
	}
	if reacted {
		return nil
	}
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT n.room_id,m.author_kind,m.author_id,n.wake_reason,m.seq,m.id FROM turn_note tn JOIN note n ON n.id=tn.note_id JOIN message m ON m.id=n.message_id
		WHERE tn.turn_id=? AND m.author_kind IN ('agent','user') AND NOT (m.author_kind='agent' AND m.author_id=?)
		ORDER BY m.seq`, turn.id, turn.agentID)
	if err != nil {
		return err
	}
	type addressed struct {
		roomID, authorKind, authorID, wakeReason, messageID string
		seq                                                 int64 // the addressing message's seq: a post by this worker after it answers the author
	}
	var notes, excluded []addressed
	for rows.Next() {
		var item addressed
		if err := rows.Scan(&item.roomID, &item.authorKind, &item.authorID, &item.wakeReason, &item.seq, &item.messageID); err != nil {
			rows.Close()
			return err
		}
		if item.wakeReason == "broadcast" || item.wakeReason == "group" {
			excluded = append(excluded, item)
		} else {
			notes = append(notes, item)
		}
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(excluded) > 0 {
		// A turn woken by a broadcast or a group tag is not an answer to anybody in particular: it stays excluded even when the worker owes work.
		return nil
	}
	// Debounce: a notice already given since the agent's last message is not repeated. Messages and events share one sequence.
	var lastSeq int64
	var lastAt sql.NullString
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COALESCE(MAX(seq),0),MAX(created_at) FROM message WHERE author_kind='agent' AND author_id=?`, turn.agentID).Scan(&lastSeq, &lastAt); err != nil {
		return err
	}
	var already bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM event WHERE agent_id=? AND created_at>=? AND kind=? AND seq>?)`, turn.agentID, lastAt.String, silentTurnEvent, lastSeq).Scan(&already); err != nil {
		return err
	}
	if already {
		return nil
	}
	lines := map[string]string{} // room → the notice's message ID
	woken := map[string]bool{}
	var authors []string
	if len(notes) == 0 {
		// Woken only by system notes (or by nothing): the worker may still owe work from an earlier address.
		if err := tx.silentTurnOwedNotice(turn, lines, woken, &authors); err != nil {
			return err
		}
	}
	for _, item := range notes {
		var open bool
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT lifecycle='open' FROM room WHERE id=?`, item.roomID).Scan(&open); err != nil {
			return err
		}
		if !open {
			continue
		}
		messageID, ok := lines[item.roomID]
		if !ok {
			// Shown to the room, waking nobody by itself (OnlyTargets empty): only the agents that addressed the worker are woken, below.
			// The notice names the worker by its stored @agt_<id> token (names are reusable); the human view translates it.
			message, err := tx.InsertMessage(Message{RoomID: item.roomID, AuthorKind: "system", AuthorID: "system", Body: "@" + turn.agentID + " ended its turn without a message", OnlyTargets: []string{}})
			if err != nil {
				return err
			}
			messageID = message.ID
			lines[item.roomID] = messageID
		}
		if item.authorKind != "agent" || woken[item.authorID] {
			continue
		}
		// The worker already answered this author after the note, or reacted to the message that woke it: its wake is skipped (the room
		// line above wakes nobody).
		answered, err := tx.answeredAfter(turn.agentID, item.roomID, item.authorID, item.seq)
		if err != nil {
			return err
		}
		if answered {
			continue
		}
		var reacted bool
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM reaction WHERE message_id=? AND member_kind='agent' AND member_id=?)`,
			item.messageID, turn.agentID).Scan(&reacted); err != nil {
			return err
		}
		if reacted {
			continue
		}
		var live bool
		err = tx.tx.QueryRowContext(tx.ctx, `SELECT a.revoked_at IS NULL AND EXISTS(SELECT 1 FROM room_member rm WHERE rm.room_id=? AND rm.member_kind='agent' AND rm.member_id=a.id AND rm.left_at IS NULL)
			FROM agent a WHERE a.id=?`, item.roomID, item.authorID).Scan(&live)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		if !live {
			continue
		}
		if _, err := tx.InsertNote(Note{AgentID: item.authorID, MessageID: messageID, RoomID: item.roomID, WakeReason: silentTurnEvent}); err != nil {
			return err
		}
		woken[item.authorID] = true
		authors = append(authors, item.authorID)
	}
	if len(lines) == 0 {
		return nil
	}
	// notices names the notice messages, so a delivery of one to an agent that addressed the worker can add the end of this turn's output.
	notices := make([]string, 0, len(lines))
	for _, messageID := range lines {
		notices = append(notices, messageID)
	}
	slices.Sort(notices)
	_, err = tx.AppendEvent(Event{Kind: silentTurnEvent, ProjectID: projectID, RoomID: turn.roomID, AgentID: turn.agentID, TurnID: turn.id, PayloadJSON: payloadJSON(map[string]string{"woken": strings.Join(authors, ","), "notices": strings.Join(notices, ",")})})
	return err
}

// answeredAfter is whether the silent agent already posted in the room, after the message at seq by waker, a message that mentions waker or
// replies to one of waker's messages: the answer the waker's note was waiting for, so a silent turn does not wake it again. A mention is the
// stored @agt_<id> token in the body, not targets_json: a message that names nobody is a broadcast, and its targets list every member.
func (tx *Tx) answeredAfter(agentID, roomID, waker string, seq int64) (bool, error) {
	tx.store.answeredAfterQueries.Add(1)
	var answered bool
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM message p WHERE p.room_id=? AND p.author_kind='agent' AND p.author_id=? AND p.seq>?
		AND (instr(p.body,?)>0
		 OR EXISTS(SELECT 1 FROM message r WHERE r.id=p.reply_to AND r.author_kind='agent' AND r.author_id=?)))`,
		roomID, agentID, seq, "@"+waker, waker).Scan(&answered)
	return answered, err
}

// silentTurnOwedNotice raises the silent-turn notice for a worker whose silent turn carried no note from an agent or a person at all — it was
// woken only by system notes (a command's end, a scheduled note), or by nothing. Such a turn owes nobody an answer from itself, but a worker
// that still owes work from an earlier address must not sit idle unnoticed. The worker owes work when all four hold: it has been addressed
// by an agent or a person since its last handoff (or since it was spawned, when it never handed off) and has not handed off since; it has no
// command of its own queued or running (the command's end will wake it); no note is queued for it; and it has not already answered the
// address (after the address a message of its own in that room mentions the author or replies to one of the author's messages). The notice
// goes to whoever addressed it last among the addresses it has not answered, in the room that note came from: the same line, wake reason and
// debounce as the notice for an addressed turn; a person author reads the line, an agent author is woken only while still a live member there.
func (tx *Tx) silentTurnOwedNotice(turn answerTurn, lines map[string]string, woken map[string]bool, authors *[]string) error {
	// The worker's last handoff: a handoff wake note (reason handoff, written for the lead or the coordinator the handoff reached) on a
	// message the worker authored; before that, its spawn.
	var since string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COALESCE((SELECT MAX(n.created_at) FROM note n JOIN message m ON m.id=n.message_id
		WHERE n.wake_reason='handoff' AND m.author_kind='agent' AND m.author_id=?),(SELECT created_at FROM agent WHERE id=?))`,
		turn.agentID, turn.agentID).Scan(&since); err != nil {
		return err
	}
	var addressed bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM note n JOIN message m ON m.id=n.message_id
		WHERE n.agent_id=? AND m.author_kind IN ('agent','user') AND NOT (m.author_kind='agent' AND m.author_id=?)
		AND n.wake_reason NOT IN ('broadcast','group') AND n.created_at>=?)`, turn.agentID, turn.agentID, since).Scan(&addressed); err != nil {
		return err
	}
	if !addressed {
		return nil
	}
	var running bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM command_job WHERE agent_id=? AND state IN ('queued','running'))`, turn.agentID).Scan(&running); err != nil {
		return err
	}
	if running {
		return nil
	}
	// A note queued for the worker is a wakeup that is still coming — but not the notes this very turn is serving: they were dispatched
	// with it, and it has just answered them.
	var queued bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM note n JOIN room r ON r.id=n.room_id
		WHERE n.agent_id=? AND n.state='queued' AND r.lifecycle='open'
		AND NOT EXISTS(SELECT 1 FROM turn_note tn WHERE tn.note_id=n.id AND tn.turn_id=?))`, turn.agentID, turn.id).Scan(&queued); err != nil {
		return err
	}
	if queued {
		return nil
	}
	// Only the newest address per author and room can be owed: an answer after it is after every older address from that author there, so the
	// same rule answers those too. Grouping keeps the lookup count to one per author and room, not one per note, however far back a worker's
	// addresses reach (a dispatcher never hands off, so its list reaches back to its spawn). The direct path above uses the same rule for a
	// note this very turn served.
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT m.author_kind,m.author_id,n.room_id,MAX(m.seq) FROM note n JOIN message m ON m.id=n.message_id
		WHERE n.agent_id=? AND m.author_kind IN ('agent','user') AND NOT (m.author_kind='agent' AND m.author_id=?)
		AND n.wake_reason NOT IN ('broadcast','group') AND n.created_at>=?
		GROUP BY m.author_kind,m.author_id,n.room_id ORDER BY MAX(m.seq) DESC`,
		turn.agentID, turn.agentID, since)
	if err != nil {
		return err
	}
	var authorKind, authorID, roomID string
	var owed bool
	for rows.Next() {
		var kind, id, room string
		var seq int64
		if err := rows.Scan(&kind, &id, &room, &seq); err != nil {
			rows.Close()
			return err
		}
		answered, err := tx.answeredAfter(turn.agentID, room, id, seq)
		if err != nil {
			rows.Close()
			return err
		}
		if answered {
			continue
		}
		authorKind, authorID, roomID, owed = kind, id, room, true
		break
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if !owed {
		return nil
	}
	var open bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT lifecycle='open' FROM room WHERE id=?`, roomID).Scan(&open); err != nil {
		return err
	}
	if !open {
		return nil
	}
	messageID, ok := lines[roomID]
	if !ok {
		message, err := tx.InsertMessage(Message{RoomID: roomID, AuthorKind: "system", AuthorID: "system", Body: "@" + turn.agentID + " ended its turn without a message", OnlyTargets: []string{}})
		if err != nil {
			return err
		}
		messageID = message.ID
		lines[roomID] = messageID
	}
	if authorKind != "agent" || woken[authorID] {
		return nil
	}
	var live bool
	err = tx.tx.QueryRowContext(tx.ctx, `SELECT a.revoked_at IS NULL AND EXISTS(SELECT 1 FROM room_member rm WHERE rm.room_id=? AND rm.member_kind='agent' AND rm.member_id=a.id AND rm.left_at IS NULL)
		FROM agent a WHERE a.id=?`, roomID, authorID).Scan(&live)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if !live {
		return nil
	}
	if _, err := tx.InsertNote(Note{AgentID: authorID, MessageID: messageID, RoomID: roomID, WakeReason: silentTurnEvent}); err != nil {
		return err
	}
	woken[authorID] = true
	*authors = append(*authors, authorID)
	return nil
}
