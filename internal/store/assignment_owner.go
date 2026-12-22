package store

import (
	"context"
	"database/sql"
	"errors"
)

// migrateAssignerChangedSeq (migration 222) adds room.assigner_changed_seq and
// agent.assigner_changed_seq, the markers the wake-routing resolver reads to
// tell a fresh assignment from a stale one, and the partial message index the
// dispatcher-round sweep reads its first later agent message through. Every
// step is replay-safe: columns are added only when absent, the index uses
// IF NOT EXISTS, and the conservative start value is written only when its
// column was just added. Ownership transfers that predate the counter have an
// unknown order against the assignment messages already stored, so every row
// starts at the sequence's current value: candidates that predate it are stale
// and the durable owner decides, which is the conservative pre-migration
// behavior.
func migrateAssignerChangedSeq(ctx context.Context, tx *sql.Tx) error {
	for _, column := range []struct {
		table, name, definition string
		backfill                string
	}{
		{"room", "assigner_changed_seq", "INTEGER NOT NULL DEFAULT 0",
			`UPDATE room SET assigner_changed_seq=(SELECT value FROM seq_counter WHERE id=1)`},
		{"agent", "assigner_changed_seq", "INTEGER NOT NULL DEFAULT 0",
			`UPDATE agent SET assigner_changed_seq=(SELECT value FROM seq_counter WHERE id=1)`},
	} {
		var present int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info(?) WHERE name=?`, column.table, column.name).Scan(&present); err != nil {
			return err
		}
		if present != 0 {
			continue
		}
		if _, err := tx.ExecContext(ctx, `ALTER TABLE `+column.table+` ADD COLUMN `+column.name+` `+column.definition); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, column.backfill); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS message_room_agent_seq ON message(room_id, author_id, seq) WHERE author_kind='agent'`)
	return err
}

// bumpAssignerChangedSeq records, with the store's sequence, that the durable
// ownership of the rooms or agents a predicate names changed at this moment:
// every assignment message older than this sequence stops routing wakes to
// whoever assigned the work then, and the durable owner decides instead. The
// predicate is the caller's own, re-evaluated right after the ownership update
// it mirrors, so only the rows the update moved are marked.
func (tx *Tx) bumpAssignerChangedSeq(table, where string, args ...any) error {
	seq, err := tx.nextSeq()
	if err != nil {
		return err
	}
	_, err = tx.Exec(`UPDATE `+table+` SET assigner_changed_seq=? WHERE `+where, append([]any{seq}, args...)...)
	return err
}

// assignmentCandidate is one possible assigner of a worker's current work for
// wake routing: the agent to consider, and the sequence of the message that
// evidences the assignment.
type assignmentCandidate struct {
	agentID string
	seq     int64
}

// assignmentReplyCandidate returns the author of the message a handoff replies
// to, when that author is another agent: the strongest evidence of who
// assigned the work the handoff reports on, because the handoff answers them
// directly.
func (tx *Tx) assignmentReplyCandidate(roomID, workerID, replyTo string) (assignmentCandidate, bool, error) {
	if replyTo == "" {
		return assignmentCandidate{}, false, nil
	}
	var kind, author string
	var seq int64
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT author_kind,author_id,seq FROM message WHERE id=? AND room_id=?`, replyTo, roomID).Scan(&kind, &author, &seq)
	if errors.Is(err, sql.ErrNoRows) {
		return assignmentCandidate{}, false, nil
	}
	if err != nil {
		return assignmentCandidate{}, false, err
	}
	if kind != "agent" || author == workerID {
		return assignmentCandidate{}, false, nil
	}
	return assignmentCandidate{agentID: author, seq: seq}, true, nil
}

// assignmentNoteCandidate returns the single unambiguous author of the
// assignment notes the worker's turn consumed: the notes that addressed the
// worker (a mention, a reply or a handoff) whose message another agent wrote.
// Zero authors or several mean the turn's wake cannot be pinned on one agent,
// and the candidate is dropped, like the multi-note reply limit that keeps an
// answer from guessing which of several notes it is about.
func (tx *Tx) assignmentNoteCandidate(turnID, workerID string) (assignmentCandidate, bool, error) {
	if turnID == "" {
		return assignmentCandidate{}, false, nil
	}
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT m.author_id,MAX(m.seq) FROM turn_note tn
		JOIN note n ON n.id=tn.note_id JOIN message m ON m.id=n.message_id
		WHERE tn.turn_id=? AND n.agent_id=? AND m.author_kind='agent' AND m.author_id<>?
		AND n.wake_reason IN ('mention','handoff','reply')
		GROUP BY m.author_id`, turnID, workerID, workerID)
	if err != nil {
		return assignmentCandidate{}, false, err
	}
	defer rows.Close()
	var candidate assignmentCandidate
	for rows.Next() {
		if candidate.agentID != "" {
			return assignmentCandidate{}, false, nil
		}
		if err := rows.Scan(&candidate.agentID, &candidate.seq); err != nil {
			return assignmentCandidate{}, false, err
		}
	}
	if err := rows.Err(); err != nil {
		return assignmentCandidate{}, false, err
	}
	if candidate.agentID == "" {
		return assignmentCandidate{}, false, nil
	}
	return candidate, true, nil
}

// turnOfMessage is the turn whose answer a committed message was, through its
// outbox row; empty when the message did not come from a turn.
func (tx *Tx) turnOfMessage(sourceOutID string) (string, error) {
	if sourceOutID == "" {
		return "", nil
	}
	var turnID string
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT turn_id FROM outbox WHERE id=?`, sourceOutID).Scan(&turnID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return turnID, err
}

// freshAssignment reports whether an assignment candidate postdates every
// ownership change recorded for the worker and, for a wake a room routes, the
// room: an ownership change after the assignment message makes the stored
// owner the truth, and the candidate stale — the reply or note evidence
// described an owner the agent no longer has.
func (tx *Tx) freshAssignment(candidate assignmentCandidate, workerID, roomID string) (bool, error) {
	var agentSeq int64
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT assigner_changed_seq FROM agent WHERE id=?`, workerID).Scan(&agentSeq); err != nil {
		return false, err
	}
	if candidate.seq <= agentSeq {
		return false, nil
	}
	if roomID == "" {
		return true, nil
	}
	var roomSeq int64
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT assigner_changed_seq FROM room WHERE id=?`, roomID).Scan(&roomSeq); err != nil {
		return false, err
	}
	return candidate.seq > roomSeq, nil
}

// handoffOwner resolves who a worker's handoff should wake: whoever assigned
// the handoff's current work, when the evidence is fresh and the assigner is
// still a healthy manager — the author of the message the handoff replies to
// first, then the one unambiguous author of the assignment notes the handoff's
// turn consumed — else the room's durable owner. The caller's failover to the
// healthy lead stands behind that, so an unavailable durable owner reaches the
// lead exactly as before.
func (tx *Tx) handoffOwner(roomID, workerID, replyTo, sourceOutID string) (string, error) {
	turnID, err := tx.turnOfMessage(sourceOutID)
	if err != nil {
		return "", err
	}
	reply, hasReply, err := tx.assignmentReplyCandidate(roomID, workerID, replyTo)
	if err != nil {
		return "", err
	}
	note, hasNote, err := tx.assignmentNoteCandidate(turnID, workerID)
	if err != nil {
		return "", err
	}
	for _, candidate := range []struct {
		candidate assignmentCandidate
		has       bool
	}{{reply, hasReply}, {note, hasNote}} {
		if !candidate.has {
			continue
		}
		fresh, err := tx.freshAssignment(candidate.candidate, workerID, roomID)
		if err != nil {
			return "", err
		}
		if !fresh {
			continue
		}
		healthy, err := tx.healthyManager(candidate.candidate.agentID, true)
		if err != nil {
			return "", err
		}
		if healthy {
			return candidate.candidate.agentID, nil
		}
	}
	return ownerOfRoom(tx.ctx, tx.tx, roomID)
}

// assignedIdleManager is the idle-notice twin of handoffOwner: the one
// unambiguous author of the assignment notes the worker's settled turn
// consumed, while that assignment is fresh and its author is a healthy
// manager, else the worker's durable owner with its healthy-lead fallback. A
// person-spawned worker with no fresh assignment candidate still has no
// manager and raises no notice, as before.
func (tx *Tx) assignedIdleManager(projectID, workerID, turnID string) (string, error) {
	if candidate, ok, err := tx.assignmentNoteCandidate(turnID, workerID); err != nil {
		return "", err
	} else if ok {
		fresh, err := tx.freshAssignment(candidate, workerID, "")
		if err != nil {
			return "", err
		}
		if fresh {
			healthy, err := tx.healthyManager(candidate.agentID, true)
			if err != nil {
				return "", err
			}
			if healthy {
				return candidate.agentID, nil
			}
		}
	}
	return tx.resolveDurableManagerOwner(projectID, workerID, true)
}
