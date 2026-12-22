package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/answer"
)

const (
	dispatcherStallWakeReason      = "dispatcher_stall"
	dispatcherStallEventKind       = "dispatcher_stall_notice"
	dispatcherRoundCanceledEvent   = "dispatcher_round_canceled"
	dispatcherRoundCauseRoomClosed = "room_closed"
	dispatcherRoundCauseGone       = "responder_gone"
	dispatcherRoundCauseRevoked    = "responder_revoked"
	dispatcherRoundCauseAgedOut    = "aged_out"
	dispatcherRoundStaleAfter      = 7 * 24 * time.Hour
	dispatcherStallSweepLimit      = 200
	// dispatcherStallHistoryPage bounds one pagination chunk of a round's history; the walk itself is unbounded and reads
	// every chunk, so a long room history can no longer hide a qualifying reply or advance behind a hard cap.
	dispatcherStallHistoryPage = 200
)

// dispatcherRound is one assignment declaration: the assignment message ID is the round key, expected_json lists the
// distinct agent IDs whose replies complete it, and the advance/alert timestamps keep the sweep bounded and idempotent.
type dispatcherRound struct {
	assignmentID   string
	projectID      string
	roomID         string
	dispatcherID   string
	expected       []string
	assignmentSeq  int64
	assignmentNo   int64
	supersededAt   string
	canceledAt     string
	alertedAt      string
	alertedEventID string
	alertedMessage string
}

type dispatcherReplyRef struct {
	agentID   string
	messageID string
	no        int64
	seq       int64
	completes bool
}

// SweepDispatcherStalls notices a declared dispatcher assignment whose expected replies have all arrived, while the
// dispatcher has settled idle without advancing, handing off, reporting to the lead, or recording a durable wait. It is
// bounded per sweep and judges each candidate in its own short transaction, re-reading all state inside it. A round is
// keyed by its assignment message ID and its declaration is persisted in dispatcher_round; replies and waits are
// recomputed from the existing message, note, turn, command_job and inbox_item rows, so no second wait table exists and a
// restart re-detects the same round until the durable dispatcher_stall_notice event records its one alert. now is the
// clock tests pin.
func (s *Store) SweepDispatcherStalls(ctx context.Context, now time.Time) error {
	if err := s.closeStaleDispatcherRounds(ctx, now); err != nil {
		return err
	}
	candidates, err := s.stallCandidates(ctx)
	if err != nil {
		return err
	}
	for _, c := range candidates {
		if err := s.Tx(ctx, func(tx *Tx) error {
			return tx.noticeDispatcherStall(c.assignmentID, c.dispatcherID, c.projectID, now)
		}); err != nil {
			return err
		}
	}
	return nil
}

type stallCandidate struct{ assignmentID, dispatcherID, projectID string }

type staleRoundCandidate struct {
	assignmentID, projectID, roomID, dispatcherID, cause, responderID string
}

// closeStaleDispatcherRounds bounds the open-round set before the stall sweep judges alerts: a bounded batch of rounds
// whose room is closed, whose expected responder left the room or was revoked, or whose assignment is older than
// dispatcherRoundStaleAfter is canceled and gets its one dispatcher_round_canceled event. The cause precedence is
// room_closed, responder_gone, responder_revoked, aged_out; every cause applies whether or not the round already
// alerted, and canceling never withdraws a delivered stall notice. Rounds of a stopped, lost or revoked dispatcher stay
// for failover to supersede, except that an aged round is still stale.
func (s *Store) closeStaleDispatcherRounds(ctx context.Context, now time.Time) error {
	cutoff := now.UTC().Add(-dispatcherRoundStaleAfter).Format(timestampLayout)
	rows, err := s.db.QueryContext(ctx, `WITH open_rounds AS (
		SELECT dr.assignment_message_id,dr.project_id,dr.room_id,dr.dispatcher_id,dr.created_at,dr.alerted_at,
			CASE WHEN json_valid(dr.expected_json) THEN dr.expected_json ELSE '[]' END AS expected_json,
			(r.lifecycle='closed') AS room_closed,
			EXISTS(SELECT 1 FROM agent da WHERE da.id=dr.dispatcher_id
				AND da.desired<>'stopped' AND da.observed<>'lost' AND da.revoked_at IS NULL) AS dispatcher_live
		FROM dispatcher_round dr JOIN room r ON r.id=dr.room_id
		WHERE dr.superseded_at IS NULL AND dr.canceled_at IS NULL
	), caused AS (
		SELECT o.*, CASE
			WHEN o.room_closed AND o.dispatcher_live THEN '`+dispatcherRoundCauseRoomClosed+`'
			WHEN o.dispatcher_live AND EXISTS (
				SELECT 1 FROM json_each(o.expected_json) e
				WHERE EXISTS (SELECT 1 FROM room_member rm WHERE rm.room_id=o.room_id
					AND rm.member_kind='agent' AND rm.member_id=e.value AND rm.left_at IS NOT NULL)
				AND NOT EXISTS (SELECT 1 FROM room_member rm WHERE rm.room_id=o.room_id
					AND rm.member_kind='agent' AND rm.member_id=e.value AND rm.left_at IS NULL)
			) THEN '`+dispatcherRoundCauseGone+`'
			WHEN o.dispatcher_live AND EXISTS (
				SELECT 1 FROM json_each(o.expected_json) e JOIN agent ra ON ra.id=e.value
				WHERE ra.revoked_at IS NOT NULL
			) THEN '`+dispatcherRoundCauseRevoked+`'
			WHEN o.created_at < ? THEN '`+dispatcherRoundCauseAgedOut+`'
		END AS cause
		FROM open_rounds o
	)
	SELECT c.assignment_message_id,c.project_id,c.room_id,c.dispatcher_id,c.cause,
		CASE c.cause
			WHEN '`+dispatcherRoundCauseGone+`' THEN COALESCE((SELECT MIN(e.value) FROM json_each(c.expected_json) e
				WHERE NOT EXISTS (SELECT 1 FROM room_member rm WHERE rm.room_id=c.room_id
					AND rm.member_kind='agent' AND rm.member_id=e.value AND rm.left_at IS NULL)),'')
			WHEN '`+dispatcherRoundCauseRevoked+`' THEN COALESCE((SELECT MIN(e.value) FROM json_each(c.expected_json) e
				JOIN agent ra ON ra.id=e.value WHERE ra.revoked_at IS NOT NULL),'')
			ELSE ''
		END
	FROM caused c WHERE c.cause IS NOT NULL
	ORDER BY c.created_at,c.assignment_message_id LIMIT ?`, cutoff, dispatcherStallSweepLimit)
	if err != nil {
		return err
	}
	var candidates []staleRoundCandidate
	for rows.Next() {
		var c staleRoundCandidate
		if err := rows.Scan(&c.assignmentID, &c.projectID, &c.roomID, &c.dispatcherID, &c.cause, &c.responderID); err != nil {
			rows.Close()
			return err
		}
		candidates = append(candidates, c)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, c := range candidates {
		if err := s.Tx(ctx, func(tx *Tx) error {
			_, err := tx.cancelDispatcherRound(c.assignmentID, c.projectID, c.roomID, c.dispatcherID, c.responderID, c.cause, cutoff)
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}

type dispatcherRoundCancelKey struct {
	assignmentID, projectID, roomID, dispatcherID string
}

// cancelDispatcherRound claims one open round with its guarded update and writes its single cancellation event. The
// guard for the non-age causes also keeps a round that belongs to a stopped, lost or revoked dispatcher for failover.
func (tx *Tx) cancelDispatcherRound(assignmentID, projectID, roomID, dispatcherID, responderID, cause string, createdBefore string) (bool, error) {
	query := `UPDATE dispatcher_round SET canceled_at=? WHERE assignment_message_id=? AND superseded_at IS NULL AND canceled_at IS NULL`
	args := []any{timestamp(), assignmentID}
	if cause == dispatcherRoundCauseAgedOut {
		query += ` AND created_at < ?`
		args = append(args, createdBefore)
	} else {
		query += ` AND EXISTS(SELECT 1 FROM agent da WHERE da.id=? AND da.desired<>'stopped' AND da.observed<>'lost' AND da.revoked_at IS NULL)`
		args = append(args, dispatcherID)
	}
	res, err := tx.Exec(query, args...)
	if err != nil {
		return false, err
	}
	claimed, err := res.RowsAffected()
	if err != nil || claimed == 0 {
		return false, err
	}
	payload := map[string]string{
		"assignment_message_id": assignmentID,
		"dispatcher_id":         dispatcherID,
		"room_id":               roomID,
		"cause":                 cause,
	}
	if responderID != "" {
		payload["responder_id"] = responderID
	}
	if _, err := tx.AppendEvent(Event{Kind: dispatcherRoundCanceledEvent, ProjectID: projectID, RoomID: roomID, AgentID: dispatcherID,
		PayloadJSON: payloadJSON(payload)}); err != nil {
		return false, err
	}
	return true, nil
}

func (tx *Tx) selectDispatcherRoundsToCancel(query string, args ...any) ([]dispatcherRoundCancelKey, error) {
	rows, err := tx.tx.QueryContext(tx.ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var keys []dispatcherRoundCancelKey
	for rows.Next() {
		var k dispatcherRoundCancelKey
		if err := rows.Scan(&k.assignmentID, &k.projectID, &k.roomID, &k.dispatcherID); err != nil {
			return nil, err
		}
		keys = append(keys, k)
	}
	return keys, rows.Err()
}

func (tx *Tx) cancelDispatcherRoundKeys(keys []dispatcherRoundCancelKey, responderID, cause string) error {
	for _, k := range keys {
		if _, err := tx.cancelDispatcherRound(k.assignmentID, k.projectID, k.roomID, k.dispatcherID, responderID, cause, ""); err != nil {
			return err
		}
	}
	return nil
}

func (tx *Tx) cancelDispatcherRoundsForClosedRoom(roomID string) error {
	keys, err := tx.selectDispatcherRoundsToCancel(`SELECT dr.assignment_message_id,dr.project_id,dr.room_id,dr.dispatcher_id
		FROM dispatcher_round dr JOIN room r ON r.id=dr.room_id
		WHERE dr.room_id=? AND dr.superseded_at IS NULL AND dr.canceled_at IS NULL AND r.lifecycle='closed'
			AND EXISTS(SELECT 1 FROM agent da WHERE da.id=dr.dispatcher_id
				AND da.desired<>'stopped' AND da.observed<>'lost' AND da.revoked_at IS NULL)`, roomID)
	if err != nil {
		return err
	}
	return tx.cancelDispatcherRoundKeys(keys, "", dispatcherRoundCauseRoomClosed)
}

func (tx *Tx) cancelDispatcherRoundsForRemovedResponder(roomID, responderID string) error {
	keys, err := tx.selectDispatcherRoundsToCancel(`SELECT dr.assignment_message_id,dr.project_id,dr.room_id,dr.dispatcher_id
		FROM dispatcher_round dr
		WHERE dr.room_id=? AND dr.superseded_at IS NULL AND dr.canceled_at IS NULL
			AND EXISTS(SELECT 1 FROM agent da WHERE da.id=dr.dispatcher_id
				AND da.desired<>'stopped' AND da.observed<>'lost' AND da.revoked_at IS NULL)
			AND EXISTS(SELECT 1 FROM json_each(CASE WHEN json_valid(dr.expected_json) THEN dr.expected_json ELSE '[]' END) e
				WHERE e.value=?)`, roomID, responderID)
	if err != nil {
		return err
	}
	return tx.cancelDispatcherRoundKeys(keys, responderID, dispatcherRoundCauseGone)
}

func (tx *Tx) cancelDispatcherRoundsForRevokedResponder(responderID string) error {
	keys, err := tx.selectDispatcherRoundsToCancel(`SELECT dr.assignment_message_id,dr.project_id,dr.room_id,dr.dispatcher_id
		FROM dispatcher_round dr
		WHERE dr.superseded_at IS NULL AND dr.canceled_at IS NULL
			AND EXISTS(SELECT 1 FROM agent da WHERE da.id=dr.dispatcher_id
				AND da.desired<>'stopped' AND da.observed<>'lost' AND da.revoked_at IS NULL)
			AND EXISTS(SELECT 1 FROM json_each(CASE WHEN json_valid(dr.expected_json) THEN dr.expected_json ELSE '[]' END) e
				WHERE e.value=?)`, responderID)
	if err != nil {
		return err
	}
	return tx.cancelDispatcherRoundKeys(keys, responderID, dispatcherRoundCauseRevoked)
}

// stallCandidates picks the next bounded batch of open rounds to judge, fairly: a keyset cursor on the Store rotates
// through the whole open set across sweeps. Each sweep judges the rounds after the cursor and then wraps to the oldest
// ones, so a round beyond the first dispatcherStallSweepLimit window is still judged once the cursor reaches it instead
// of starving behind the same oldest rounds forever.
func (s *Store) stallCandidates(ctx context.Context) ([]stallCandidate, error) {
	s.stallSweepMu.Lock()
	defer s.stallSweepMu.Unlock()
	const open = `FROM dispatcher_round dr JOIN message am ON am.id=dr.assignment_message_id
		WHERE dr.superseded_at IS NULL AND dr.canceled_at IS NULL AND dr.alerted_at IS NULL
		AND NOT EXISTS (SELECT 1 FROM json_each(dr.expected_json) e
			WHERE NOT EXISTS (SELECT 1 FROM message m WHERE m.room_id=dr.room_id AND m.author_kind='agent'
				AND m.author_id=e.value AND m.seq>am.seq))`
	scan := func(rows *sql.Rows) ([]stallCandidate, string, string, error) {
		var out []stallCandidate
		var lastCreated, lastID string
		for rows.Next() {
			var c stallCandidate
			var created string
			if err := rows.Scan(&c.assignmentID, &c.dispatcherID, &c.projectID, &created); err != nil {
				rows.Close()
				return nil, "", "", err
			}
			out = append(out, c)
			lastCreated, lastID = created, c.assignmentID
		}
		return out, lastCreated, lastID, rows.Err()
	}
	rows, err := s.db.QueryContext(ctx, `SELECT dr.assignment_message_id,dr.dispatcher_id,dr.project_id,dr.created_at `+open+`
		AND (dr.created_at,dr.assignment_message_id) > (?,?) ORDER BY dr.created_at,dr.assignment_message_id LIMIT ?`,
		s.stallSweepCreated, s.stallSweepAssignment, dispatcherStallSweepLimit)
	if err != nil {
		return nil, err
	}
	batch, lastCreated, lastID, err := scan(rows)
	rows.Close()
	if err != nil {
		return nil, err
	}
	// Wrap to the oldest rounds at or before the cursor when the window after it left room, so every sweep batch stays
	// full and no round waits for more than one rotation. The cursor is empty only before the first sweep, where the
	// first query already returned the oldest rounds.
	if s.stallSweepAssignment != "" && len(batch) < dispatcherStallSweepLimit {
		rows, err := s.db.QueryContext(ctx, `SELECT dr.assignment_message_id,dr.dispatcher_id,dr.project_id,dr.created_at `+open+`
			AND (dr.created_at,dr.assignment_message_id) <= (?,?) ORDER BY dr.created_at,dr.assignment_message_id LIMIT ?`,
			s.stallSweepCreated, s.stallSweepAssignment, dispatcherStallSweepLimit-len(batch))
		if err != nil {
			return nil, err
		}
		wrapped, wrapCreated, wrapID, err := scan(rows)
		rows.Close()
		if err != nil {
			return nil, err
		}
		batch = append(batch, wrapped...)
		if wrapCreated != "" {
			lastCreated, lastID = wrapCreated, wrapID
		}
	}
	if lastCreated != "" {
		s.stallSweepCreated, s.stallSweepAssignment = lastCreated, lastID
	}
	return batch, nil
}

func (tx *Tx) loadDispatcherRound(assignmentID, dispatcherID, projectID string) (dispatcherRound, bool, error) {
	var r dispatcherRound
	var expectedJSON string
	var superseded, canceled, alerted, eventID, messageID sql.NullString
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT dr.room_id,dr.expected_json,dr.superseded_at,dr.canceled_at,dr.alerted_at,
		dr.alerted_event_id,dr.alerted_message_id,am.seq,am.no
		FROM dispatcher_round dr JOIN message am ON am.id=dr.assignment_message_id
		WHERE dr.assignment_message_id=? AND dr.dispatcher_id=? AND dr.project_id=?`,
		assignmentID, dispatcherID, projectID).Scan(&r.roomID, &expectedJSON, &superseded, &canceled, &alerted, &eventID, &messageID, &r.assignmentSeq, &r.assignmentNo)
	if errors.Is(err, sql.ErrNoRows) {
		return r, false, nil
	}
	if err != nil {
		return r, false, err
	}
	r.assignmentID, r.dispatcherID, r.projectID = assignmentID, dispatcherID, projectID
	r.supersededAt, r.canceledAt, r.alertedAt = superseded.String, canceled.String, alerted.String
	r.alertedEventID, r.alertedMessage = eventID.String, messageID.String
	if r.supersededAt != "" || r.canceledAt != "" || r.alertedAt != "" {
		return r, false, nil
	}
	if err := json.Unmarshal([]byte(expectedJSON), &r.expected); err != nil || len(r.expected) == 0 {
		return r, false, nil
	}
	return r, true, nil
}

// noticeDispatcherStall re-checks every trigger inside one transaction and commits the one alert with its dedupe record.
func (tx *Tx) noticeDispatcherStall(assignmentID, dispatcherID, projectID string, now time.Time) error {
	round, ok, err := tx.loadDispatcherRound(assignmentID, dispatcherID, projectID)
	if err != nil || !ok {
		return err
	}
	// The durable event is the dedupe record; an existing event means this round was already alerted (for example before
	// a crash that left the round row stale), so nothing is said again.
	var already bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM event WHERE kind=? AND agent_id=?
		AND json_extract(payload_json,'$.assignment_message_id')=?)`, dispatcherStallEventKind, dispatcherID, assignmentID).Scan(&already); err != nil {
		return err
	}
	if already {
		return nil
	}
	// The assignment must still be a committed agent message in the round room
	// by a dispatcher of the project. A round that moved with a reassigned
	// track keeps its original author while its dispatcher is the new owner,
	// so the author need not be the round's current dispatcher.
	var authorKind, authorID, messageRoom string
	err = tx.tx.QueryRowContext(tx.ctx, `SELECT author_kind,author_id,room_id FROM message WHERE id=?`, assignmentID).Scan(&authorKind, &authorID, &messageRoom)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (authorKind != "agent" || messageRoom != round.roomID) {
		return nil
	}
	if err != nil {
		return err
	}
	var authorDispatcher int
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=? AND a.project_id=? AND r.role_key='dispatcher')`, authorID, projectID).Scan(&authorDispatcher); err != nil {
		return err
	}
	if authorDispatcher != 1 {
		return nil
	}
	// Active, healthy and settled idle dispatcher: role, desired/observed state, recovery and revocation.
	var roleKey, desired, observed, revokedAt string
	var recoveryBlock int
	err = tx.tx.QueryRowContext(tx.ctx, `SELECT r.role_key,a.desired,a.observed,a.recovery_block,COALESCE(a.revoked_at,'')
		FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=? AND a.project_id=?`, dispatcherID, projectID).Scan(&roleKey, &desired, &observed, &recoveryBlock, &revokedAt)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (roleKey != "dispatcher" || desired != "active" || observed != "idle" || recoveryBlock != 0 || revokedAt != "") {
		return nil
	}
	if err != nil {
		return err
	}
	// Open assignment room, with room and project gates open and not paused/stopped/archived.
	var lifecycle, roomGate, roomControl, roomProject string
	err = tx.tx.QueryRowContext(tx.ctx, `SELECT project_id,lifecycle,gate,control_desired FROM room WHERE id=?`, round.roomID).Scan(&roomProject, &lifecycle, &roomGate, &roomControl)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (roomProject != projectID || lifecycle != "open" || roomGate != "open" || roomControl != "active") {
		return nil
	}
	if err != nil {
		return err
	}
	var projectGate, projectControl, archivedAt string
	err = tx.tx.QueryRowContext(tx.ctx, `SELECT gate,control_desired,COALESCE(archived_at,'') FROM project WHERE id=?`, projectID).Scan(&projectGate, &projectControl, &archivedAt)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (projectGate != "open" || projectControl != "active" || archivedAt != "") {
		return nil
	}
	if err != nil {
		return err
	}
	// Queued or unsettled turns, queued notes in open rooms, relevant queued/running commands, and blocking asks are
	// durable wakes or waits: the dispatcher is not idle or the wait will wake it to reevaluate.
	var busy bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM turn WHERE agent_id=? AND (exec IN ('pending','running') OR settle='pending'))`, dispatcherID).Scan(&busy); err != nil {
		return err
	}
	if busy {
		return nil
	}
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM note n JOIN room r ON r.id=n.room_id WHERE n.agent_id=? AND n.state='queued' AND r.lifecycle='open')`, dispatcherID).Scan(&busy); err != nil {
		return err
	}
	if busy {
		return nil
	}
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM command_job WHERE agent_id=? AND state IN ('queued','running'))`, dispatcherID).Scan(&busy); err != nil {
		return err
	}
	if busy {
		return nil
	}
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM inbox_item i JOIN message m ON m.id=i.message_id
		WHERE i.requester_kind='agent' AND i.requester_id=? AND i.kind IN ('question','approval') AND i.state='open'
		AND COALESCE(m.ask_json,'') NOT IN ('','null','{}'))`, dispatcherID).Scan(&busy); err != nil {
		return err
	}
	if busy {
		return nil
	}
	// Every expected responder needs at least one qualifying committed reply in the assignment room after the assignment.
	// The replies come from exact linkage queries tied to this assignment, so a long room history neither hides one nor
	// caps the scan; the collected reply IDs are the causal seeds an advance must be linked to.
	repliesByResponder, err := tx.dispatcherRoundReplies(nil, round)
	if err != nil {
		return err
	}
	// Every qualifying reply is a causal seed, completing or not: the lead's
	// reply and the advance checks link against the round's whole evidence.
	seeds := map[string]bool{round.assignmentID: true}
	for _, responder := range round.expected {
		for _, ref := range repliesByResponder[responder] {
			seeds[ref.messageID] = true
		}
	}
	// A project lead's linked plain reply closes the round even before every
	// expected responder has completed: the lead answered, so the dispatcher
	// is not stalled waiting on it. Judged before the completeness return so
	// an outstanding responder cannot hide it.
	leadReply, err := tx.dispatcherLeadReplyAfter(round, seeds)
	if err != nil {
		return err
	}
	if leadReply {
		_, err := tx.Exec(`UPDATE dispatcher_round SET canceled_at=? WHERE assignment_message_id=? AND superseded_at IS NULL AND canceled_at IS NULL AND alerted_at IS NULL`, now.UTC().Format(timestampLayout), assignmentID)
		return err
	}
	replies := make([]dispatcherReplyRef, 0, len(round.expected))
	var completeSeq int64
	for _, responder := range round.expected {
		refs := repliesByResponder[responder]
		if len(refs) == 0 {
			return nil
		}
		completing := -1
		for i := range refs {
			if refs[i].completes {
				completing = i
				break
			}
		}
		if completing < 0 {
			return nil
		}
		replies = append(replies, refs[completing])
		if refs[completing].seq > completeSeq {
			completeSeq = refs[completing].seq
		}
	}
	// Once every expected responder has completed, the first later dispatcher
	// message in the round room ends the round whatever it is: a declared
	// successor whose recipients overlap the older round's supersedes it, any
	// other message — a nonoverlapping successor, a plain acknowledgement, an
	// unrelated handoff — cancels it. The lead accepted that an unrelated
	// same-room message after completion can suppress a genuine stall alert.
	ended, superseded, err := tx.dispatcherSameRoomAdvanceAfter(round, completeSeq)
	if err != nil {
		return err
	}
	if ended {
		stamp := now.UTC().Format(timestampLayout)
		set := "canceled_at=?"
		if superseded {
			set = "superseded_at=?"
		}
		_, err := tx.Exec(`UPDATE dispatcher_round SET `+set+` WHERE assignment_message_id=? AND superseded_at IS NULL AND canceled_at IS NULL AND alerted_at IS NULL`, stamp, assignmentID)
		return err
	}
	// A dispatcher action after the replies advances the round only with assignment-specific causal linkage: a linked
	// next assignment supersedes it, and a handoff, explicit outcome or report/escalation to the lead cancels it when
	// the message replies to the assignment or one of the round's replies, or its originating turn was woken by the
	// assignment or one of those replies. An interim acknowledgement reply keeps the round open, and unrelated messages
	// — including handoffs and lead reports about other work in any room — leave it open.
	advanced, superseded, err := tx.dispatcherAdvancedAfter(round, seeds)
	if err != nil {
		return err
	}
	if advanced {
		stamp := now.UTC().Format(timestampLayout)
		set := "canceled_at=?"
		if superseded {
			set = "superseded_at=?"
		}
		_, err := tx.Exec(`UPDATE dispatcher_round SET `+set+` WHERE assignment_message_id=? AND superseded_at IS NULL AND canceled_at IS NULL AND alerted_at IS NULL`, stamp, assignmentID)
		return err
	}
	// Another incomplete declared round by the same dispatcher in the same room is a recorded wait, including one
	// issued before the completing reply: the completed round does not alert while the other still owes a reply, and
	// the wait is durable — the notice is not created at all, not softened. One set-wise query over the open-round
	// index finds such a round; its completing-reply probe mirrors responderRoundReplies' linkage (an explicit
	// reply_to the assignment, or a mention-only reply whose originating turn consumed that assignment note alone in
	// this room) with the targeting carried by the outcome and targets_json, since a handoff outcome targets its
	// coordinator without a prose mention and a mention lists its target.
	waiting, err := tx.dispatcherSameRoomIncompleteRoundWait(round)
	if err != nil {
		return err
	}
	if waiting {
		return nil
	}
	// A lead's hold order is a durable wait while it applies: the dispatcher is not stalled, it is waiting as ordered.
	held, err := tx.dispatcherLeadHoldActive(projectID, dispatcherID, now)
	if err != nil {
		return err
	}
	if held {
		return nil
	}
	leadID, noticeRoom, err := tx.dispatcherStallLead(projectID, round.roomID)
	if err != nil || leadID == "" || noticeRoom == "" {
		return err // no accessible lead seat now: retry later without recording delivery
	}
	// Claim the round and create the targeted lead wake and dedupe event atomically.
	stamp := now.UTC().Format(timestampLayout)
	res, err := tx.Exec(`UPDATE dispatcher_round SET alerted_at=? WHERE assignment_message_id=? AND superseded_at IS NULL AND canceled_at IS NULL AND alerted_at IS NULL`, stamp, assignmentID)
	if err != nil {
		return err
	}
	claimed, err := res.RowsAffected()
	if err != nil || claimed == 0 {
		return err
	}
	body := dispatcherStallBody(round, replies, dispatcherID, noticeRoom)
	message, err := tx.InsertMessage(Message{RoomID: noticeRoom, AuthorKind: "system", AuthorID: "system", Body: body,
		Summary: "Dispatcher stalled after expected replies", OnlyTargets: []string{}})
	if err != nil {
		return err
	}
	if _, err := tx.InsertNote(Note{AgentID: leadID, MessageID: message.ID, RoomID: noticeRoom, WakeReason: dispatcherStallWakeReason}); err != nil {
		return err
	}
	event, err := tx.AppendEvent(Event{Kind: dispatcherStallEventKind, ProjectID: projectID, RoomID: noticeRoom,
		AgentID: dispatcherID, PayloadJSON: payloadJSON(map[string]string{
			"assignment_message_id": assignmentID,
			"assignment_no":         fmt.Sprintf("%d", round.assignmentNo),
			"dispatcher_id":         dispatcherID,
			"room_id":               round.roomID,
			"notice_room_id":        noticeRoom,
			"lead_id":               leadID,
			"message_id":            message.ID,
		})})
	if err != nil {
		return err
	}
	_, err = tx.Exec(`UPDATE dispatcher_round SET alerted_event_id=?,alerted_message_id=? WHERE assignment_message_id=?`,
		event.ID, message.ID, assignmentID)
	return err
}

// dispatcherRoundReplies collects every qualifying committed reply per expected responder after the assignment, in
// message order, with exact linkage queries instead of a capped history scan: an explicit reply_to the assignment
// counts, and a mention-only reply counts when its originating turn was woken by the assignment note and the message
// targets the dispatcher (not a broadcast or group tag). Thread root, reactions, held messages and messages after
// other turns are never enough.
func (tx *Tx) dispatcherRoundReplies(meta *answerMeta, round dispatcherRound) (map[string][]dispatcherReplyRef, error) {
	tokens, err := tx.dispatcherRoundTokens(meta, round.dispatcherID, round.roomID)
	if err != nil {
		return nil, err
	}
	result := make(map[string][]dispatcherReplyRef, len(round.expected))
	for _, responder := range round.expected {
		refs, err := tx.responderRoundReplies(round, responder, tokens)
		if err != nil {
			return nil, err
		}
		result[responder] = refs
	}
	return result, nil
}

func (tx *Tx) responderRoundReplies(round dispatcherRound, responder string, tokens map[string]bool) ([]dispatcherReplyRef, error) {
	// Explicit replies to the assignment message, every one of them.
	bySeq := make(map[int64]dispatcherReplyRef)
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT m.id,m.no,m.seq,COALESCE(m.outcome,''),
		EXISTS(SELECT 1 FROM note hn WHERE hn.message_id=m.id AND hn.wake_reason='handoff')
		FROM message m WHERE m.room_id=? AND m.author_kind='agent' AND m.author_id=? AND m.reply_to=? ORDER BY m.seq`,
		round.roomID, responder, round.assignmentID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var reply dispatcherReplyRef
		var outcome string
		var handoff bool
		if err := rows.Scan(&reply.messageID, &reply.no, &reply.seq, &outcome, &handoff); err != nil {
			rows.Close()
			return nil, err
		}
		reply.agentID = responder
		reply.completes = handoff || outcome != ""
		bySeq[reply.seq] = reply
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	// Mention-only replies: only messages whose originating turn consumed the assignment note, joined exactly instead of
	// scanning a capped window of the responder's history. A turn that also consumed another assignment's note in this
	// room is ambiguous turn-only evidence: its mention-only message must not credit this round (or the other), so the
	// rounds stay independent until a reply names its assignment explicitly.
	rows, err = tx.tx.QueryContext(tx.ctx, `SELECT DISTINCT m.id,m.no,m.seq,m.targets_json,m.body,COALESCE(m.outcome,''),
		EXISTS(SELECT 1 FROM note hn WHERE hn.message_id=m.id AND hn.wake_reason='handoff')
		FROM message m
		JOIN outbox o ON o.id=m.source_out_id
		JOIN turn_note tn ON tn.turn_id=o.turn_id
		JOIN note n ON n.id=tn.note_id
		WHERE m.room_id=? AND m.author_kind='agent' AND m.author_id=? AND m.seq>? AND COALESCE(m.reply_to,'')=''
		AND n.message_id=? AND n.agent_id=? AND n.room_id=?
		AND NOT EXISTS (SELECT 1 FROM turn_note tn2
			JOIN note n2 ON n2.id=tn2.note_id
			JOIN message am2 ON am2.id=n2.message_id
			JOIN dispatcher_round dr2 ON dr2.assignment_message_id=am2.id
			WHERE tn2.turn_id=o.turn_id AND am2.id<>? AND am2.room_id=?)
		ORDER BY m.seq`,
		round.roomID, responder, round.assignmentSeq, round.assignmentID, responder, round.roomID,
		round.assignmentID, round.roomID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var reply dispatcherReplyRef
		var targetsJSON, body, outcome string
		var handoff bool
		if err := rows.Scan(&reply.messageID, &reply.no, &reply.seq, &targetsJSON, &body, &outcome, &handoff); err != nil {
			return nil, err
		}
		reply.agentID = responder
		reply.completes = handoff || outcome != ""
		if _, seen := bySeq[reply.seq]; seen {
			continue
		}
		if replyTargetsDispatcher(body, targetsJSON, outcome, round.dispatcherID, tokens) {
			bySeq[reply.seq] = reply
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	refs := make([]dispatcherReplyRef, 0, len(bySeq))
	for _, seq := range sortedSeqs(bySeq) {
		refs = append(refs, bySeq[seq])
	}
	return refs, nil
}

func sortedSeqs(bySeq map[int64]dispatcherReplyRef) []int64 {
	seqs := make([]int64, 0, len(bySeq))
	for seq := range bySeq {
		seqs = append(seqs, seq)
	}
	sort.Slice(seqs, func(i, j int) bool { return seqs[i] < seqs[j] })
	return seqs
}

func replyTargetsDispatcher(body, targetsJSON, outcome, dispatcherID string, tokens map[string]bool) bool {
	var targets []string
	if json.Unmarshal([]byte(targetsJSON), &targets) != nil {
		return false
	}
	addressed := false
	for _, id := range targets {
		if strings.EqualFold(id, dispatcherID) {
			addressed = true
			break
		}
	}
	if !addressed {
		return false
	}
	// A handoff outcome targets the coordinator it reaches without a prose mention; otherwise require an explicit live mention of
	// the dispatcher (by ID, slug or role key). targets_json also lists every agent a broadcast reaches, so a bare broadcast in the
	// reply turn is not a reply.
	if outcome != "" {
		return true
	}
	for _, token := range proseMentions(body) {
		if tokens[strings.ToLower(token)] {
			return true
		}
	}
	return false
}

// dispatcherSameRoomAdvanceAfter reads the first dispatcher message in the
// round room after the round's last completing reply and reports whether one
// ends the round, and whether that end is a supersession: a declared
// successor whose expected recipients overlap the older round's supersedes it,
// any other message — a nonoverlapping successor, a plain acknowledgement, an
// unrelated handoff — cancels it. One indexed query over
// message(room_id, author_id, seq) left-joining dispatcher_round on the
// assignment key keeps the check bounded; earliest-later-message precedence is
// deliberate, the first evidence that the dispatcher advanced.
func (tx *Tx) dispatcherSameRoomAdvanceAfter(round dispatcherRound, completeSeq int64) (bool, bool, error) {
	var successorID, successorJSON string
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT m.id,COALESCE(dr.expected_json,'')
		FROM message m LEFT JOIN dispatcher_round dr ON dr.assignment_message_id=m.id
		WHERE m.room_id=? AND m.author_kind='agent' AND m.author_id=? AND m.seq>?
		ORDER BY m.seq LIMIT 1`, round.roomID, round.dispatcherID, completeSeq).Scan(&successorID, &successorJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	if successorJSON == "" {
		return true, false, nil
	}
	var successorExpected []string
	if json.Unmarshal([]byte(successorJSON), &successorExpected) != nil {
		return true, false, nil
	}
	for _, old := range round.expected {
		for _, next := range successorExpected {
			if strings.EqualFold(old, next) {
				return true, true, nil
			}
		}
	}
	return true, false, nil
}

// dispatcherAdvancedAfter walks the dispatcher's committed messages after the assignment in complete paginated chunks —
// no cap on the total history — and returns whether one advanced the round and whether that advance was a linked next
// assignment (supersession rather than cancellation). An advance needs assignment-specific causal linkage: a linked
// next assignment, or a handoff, explicit outcome or report/escalation to the lead whose message replies to the
// assignment or one of the round's qualifying replies, or whose originating turn was woken by the assignment or one of
// those replies without evidence of another round. The same-room end of a completed round is judged by
// dispatcherSameRoomAdvanceAfter before the walk; here only linked actions in any room count. An interim acknowledgement
// reply keeps the round open, and unrelated messages — including handoffs
// and lead reports about other work, in the round room or any other — leave it open.
func (tx *Tx) dispatcherAdvancedAfter(round dispatcherRound, seeds map[string]bool) (bool, bool, error) {
	leads, err := tx.projectLeadDirectory(round.projectID)
	if err != nil {
		return false, false, err
	}
	after := round.assignmentSeq
	for {
		rows, err := tx.tx.QueryContext(tx.ctx, `SELECT m.id,m.seq,m.room_id,COALESCE(m.reply_to,''),COALESCE(m.source_out_id,''),
			m.targets_json,m.body,COALESCE(m.outcome,''),
			EXISTS(SELECT 1 FROM note hn WHERE hn.message_id=m.id AND hn.wake_reason='handoff')
			FROM message m WHERE m.author_kind='agent' AND m.author_id=? AND m.seq>? ORDER BY m.seq LIMIT ?`,
			round.dispatcherID, after, dispatcherStallHistoryPage)
		if err != nil {
			return false, false, err
		}
		type candidate struct {
			id, replyTo, sourceOutID, targetsJSON, body, outcome string
			seq                                                  int64
			roomID                                               string
			handoffNote                                          bool
		}
		var messages []candidate
		for rows.Next() {
			var m candidate
			if err := rows.Scan(&m.id, &m.seq, &m.roomID, &m.replyTo, &m.sourceOutID, &m.targetsJSON, &m.body, &m.outcome, &m.handoffNote); err != nil {
				rows.Close()
				return false, false, err
			}
			messages = append(messages, m)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return false, false, err
		}
		for _, m := range messages {
			var isNew bool
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM dispatcher_round WHERE assignment_message_id=?)`, m.id).Scan(&isNew); err != nil {
				return false, false, err
			}
			linked := seeds[m.replyTo]
			turnLinked, err := tx.turnConsumedRoundReplies(nil, m.sourceOutID, m.replyTo, seeds)
			if err != nil {
				return false, false, err
			}
			if isNew && (linked || turnLinked) {
				return true, true, nil
			}
			action := m.outcome != "" || m.handoffNote || leads.targeted(m.targetsJSON, m.body)
			if action && (linked || turnLinked) {
				return true, false, nil
			}
		}
		if len(messages) < dispatcherStallHistoryPage {
			break
		}
		after = messages[len(messages)-1].seq
	}
	return false, false, nil
}

// dispatcherSameRoomIncompleteRoundWait reports whether another open declared round of the same dispatcher in the
// round's room still owes a reply, whichever round was issued first: one such round is the recorded wait that keeps a
// completed round from alerting. One set-wise query over the dispatcher_round_open partial index walks each round's
// expected responders with json_each and probes a completing reply (a handoff note or a nonempty outcome) with the
// same linkage responderRoundReplies uses, so no candidate round is fetched and re-probed reply by reply.
func (tx *Tx) dispatcherSameRoomIncompleteRoundWait(round dispatcherRound) (bool, error) {
	var waiting bool
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(
		SELECT 1 FROM dispatcher_round r2
		JOIN message am ON am.id=r2.assignment_message_id
		WHERE r2.dispatcher_id=? AND r2.room_id=? AND r2.assignment_message_id<>?
			AND r2.superseded_at IS NULL AND r2.canceled_at IS NULL AND r2.alerted_at IS NULL
			AND json_valid(r2.expected_json) AND json_array_length(r2.expected_json)>0
			AND EXISTS (
				SELECT 1 FROM json_each(r2.expected_json) je
				WHERE NOT EXISTS (
					SELECT 1 FROM message m
					WHERE m.room_id=r2.room_id AND m.author_kind='agent' AND m.author_id=je.value
						AND (COALESCE(m.outcome,'')<>'' OR EXISTS (SELECT 1 FROM note hn WHERE hn.message_id=m.id AND hn.wake_reason='handoff'))
						AND (
							m.reply_to=r2.assignment_message_id
							OR (
								COALESCE(m.reply_to,'')=''
								AND m.seq>am.seq
								AND EXISTS (SELECT 1 FROM json_each(m.targets_json) t WHERE lower(t.value)=lower(?))
								AND EXISTS (
									SELECT 1 FROM outbox o
									JOIN turn_note tn ON tn.turn_id=o.turn_id
									JOIN note n ON n.id=tn.note_id
									WHERE o.id=m.source_out_id
										AND n.message_id=r2.assignment_message_id
										AND n.agent_id=je.value
										AND n.room_id=r2.room_id
										AND NOT EXISTS (
											SELECT 1 FROM turn_note tn2
											JOIN note n2 ON n2.id=tn2.note_id
											JOIN message am2 ON am2.id=n2.message_id
											JOIN dispatcher_round dr3 ON dr3.assignment_message_id=am2.id
											WHERE tn2.turn_id=o.turn_id AND am2.id<>r2.assignment_message_id AND am2.room_id=r2.room_id
										)
								)
							)
						)
				)
			)
	)`, round.dispatcherID, round.roomID, round.assignmentID, round.dispatcherID).Scan(&waiting)
	if err != nil {
		return false, err
	}
	return waiting, nil
}

// dispatcherLeadReplyAfter reports a project lead's reply to the round after its assignment: an explicit reply to the
// assignment or one of its qualifying replies, or a message whose originating turn was woken by one of them. Unlike a
// handoff or report, any plain lead reply closes the round.
func (tx *Tx) dispatcherLeadReplyAfter(round dispatcherRound, seeds map[string]bool) (bool, error) {
	after := round.assignmentSeq
	for {
		rows, err := tx.tx.QueryContext(tx.ctx, `SELECT m.seq,COALESCE(m.reply_to,''),COALESCE(m.source_out_id,'')
			FROM message m JOIN agent a ON a.id=m.author_id JOIN role r ON r.id=a.role_id
			WHERE m.author_kind='agent' AND a.project_id=? AND r.cap_is_lead=1 AND m.seq>?
			ORDER BY m.seq LIMIT ?`, round.projectID, after, dispatcherStallHistoryPage)
		if err != nil {
			return false, err
		}
		type leadMessage struct {
			seq                  int64
			replyTo, sourceOutID string
		}
		var messages []leadMessage
		for rows.Next() {
			var m leadMessage
			if err := rows.Scan(&m.seq, &m.replyTo, &m.sourceOutID); err != nil {
				rows.Close()
				return false, err
			}
			messages = append(messages, m)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return false, err
		}
		for _, m := range messages {
			if seeds[m.replyTo] {
				return true, nil
			}
			turnLinked, err := tx.turnConsumedRoundReplies(nil, m.sourceOutID, m.replyTo, seeds)
			if err != nil {
				return false, err
			}
			if turnLinked {
				return true, nil
			}
		}
		if len(messages) < dispatcherStallHistoryPage {
			return false, nil
		}
		after = messages[len(messages)-1].seq
	}
}

// dispatcherLeadHoldActive reports an active lead hold order addressed to the dispatcher, such as "hold until 08:30Z,
// no new jobs". The newest hold order decides: a parseable time stops counting once it has passed, and an order
// without a parseable time counts as a hold.
func (tx *Tx) dispatcherLeadHoldActive(projectID, dispatcherID string, now time.Time) (bool, error) {
	needle := `"` + dispatcherID + `"`
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT m.body,m.created_at
		FROM message m JOIN agent a ON a.id=m.author_id JOIN role r ON r.id=a.role_id
		WHERE m.author_kind='agent' AND a.project_id=? AND r.cap_is_lead=1
		AND (instr(COALESCE(m.targets_json,''), ?)>0
			OR EXISTS(SELECT 1 FROM message pm WHERE pm.id=m.reply_to AND pm.author_kind='agent' AND pm.author_id=?))
		ORDER BY m.seq DESC`, projectID, needle, dispatcherID)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var body, created string
		if err := rows.Scan(&body, &created); err != nil {
			return false, err
		}
		expires, bounded, hold := leadHoldOrder(body, created, now)
		if !hold {
			continue
		}
		if bounded && !now.UTC().Before(expires.UTC()) {
			return false, nil
		}
		return true, nil
	}
	return false, rows.Err()
}

// leadHoldOrder recognizes a lead's hold instruction and, when it names a time, when the hold ends.
func leadHoldOrder(body, createdAt string, now time.Time) (time.Time, bool, bool) {
	lower := strings.ToLower(body)
	idx := strings.Index(lower, "hold until")
	if idx < 0 {
		if strings.Contains(lower, "hold") && strings.Contains(lower, "no new jobs") {
			return time.Time{}, false, true
		}
		return time.Time{}, false, false
	}
	rest := strings.TrimSpace(body[idx+len("hold until"):])
	if end := strings.IndexAny(rest, " \t\r\n,;"); end >= 0 {
		rest = rest[:end]
	}
	token := strings.Trim(rest, ".,;:()[]")
	if token == "" {
		return time.Time{}, false, true
	}
	if until, err := time.Parse(time.RFC3339Nano, token); err == nil {
		return until, true, true
	}
	clock := token
	upper := strings.ToUpper(clock)
	if strings.HasSuffix(upper, "Z") {
		clock = clock[:len(clock)-1]
	} else if strings.HasSuffix(upper, "UTC") {
		clock = strings.TrimSpace(clock[:len(clock)-3])
	}
	base := now.UTC()
	if created, err := time.Parse(time.RFC3339Nano, createdAt); err == nil {
		base = created.UTC()
	}
	for _, layout := range []string{"15:04:05", "15:04"} {
		if parsed, err := time.Parse(layout, clock); err == nil {
			until := time.Date(base.Year(), base.Month(), base.Day(), parsed.Hour(), parsed.Minute(), parsed.Second(), 0, time.UTC)
			if !until.After(base) {
				until = until.Add(24 * time.Hour)
			}
			return until, true, true
		}
	}
	return time.Time{}, false, true
}

// roundTurnEvidence is the per-message turn evidence a dispatcher advance
// check compares with each older round's seeds: the messages whose notes the
// originating turn consumed, and the dispatcher rounds those notes plus the
// committed message's own reply_to evidence, independent of any one round.
// Loaded once per committed message, it answers consumed for every older round
// without repeating the outbox, turn_note and owned-round queries.
type roundTurnEvidence struct {
	enabled bool
	notes   []string
	rounds  map[string]bool
}

// readRoundTurnEvidence loads one dispatcher message's turn evidence on the
// transaction: the message IDs of the notes its turn consumed and the rounds
// they and its explicit reply_to own. A message with no source outbox carries
// no turn evidence and runs no query; the sweep passes a nil meta and reads
// fresh, an answer commit reuses its cache.
func (tx *Tx) readRoundTurnEvidence(meta *answerMeta, sourceOutID, replyTo string) (*roundTurnEvidence, error) {
	evidence := &roundTurnEvidence{rounds: map[string]bool{}}
	if sourceOutID == "" {
		return evidence, nil
	}
	evidence.enabled = true
	tx.store.dispatcherTurnEvidenceLoads.Add(1)
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT nm.id FROM outbox o
		JOIN turn_note tn ON tn.turn_id=o.turn_id
		JOIN note n ON n.id=tn.note_id JOIN message nm ON nm.id=n.message_id
		WHERE o.id=?`, sourceOutID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		evidence.notes = append(evidence.notes, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	// The committed message's own explicit reply is evidence of its round too, so an explicit reply to one assignment
	// plus turn-only consumption for another stays ambiguous for the other round.
	if replyTo != "" {
		owned, err := tx.ownedDispatcherRounds(meta, replyTo)
		if err != nil {
			return nil, err
		}
		for _, round := range owned {
			evidence.rounds[round] = true
		}
	}
	for _, id := range evidence.notes {
		owned, err := tx.ownedDispatcherRounds(meta, id)
		if err != nil {
			return nil, err
		}
		for _, round := range owned {
			evidence.rounds[round] = true
		}
	}
	return evidence, nil
}

// consumed says the message's originating turn was woken by a seed message of
// the round (the assignment itself or one of its qualifying replies) and its
// evidence names no other dispatcher round. Evidence spanning two assignments
// is ambiguous: it advances neither round. Explicit reply linkage takes
// precedence and is judged by the caller before this.
func (e *roundTurnEvidence) consumed(seeds map[string]bool) bool {
	if e == nil || !e.enabled || len(seeds) == 0 {
		return false
	}
	seeded := false
	for _, id := range e.notes {
		if seeds[id] {
			seeded = true
			break
		}
	}
	return seeded && len(e.rounds) <= 1
}

// turnConsumedRoundReplies reads one message's turn evidence and tests it
// against the round's seeds; the sweep calls it with a nil meta.
func (tx *Tx) turnConsumedRoundReplies(meta *answerMeta, sourceOutID, replyTo string, seeds map[string]bool) (bool, error) {
	evidence, err := tx.readRoundTurnEvidence(meta, sourceOutID, replyTo)
	if err != nil {
		return false, err
	}
	return evidence.consumed(seeds), nil
}

// dispatcherRoundTokens lists the tokens that address a round's dispatcher in live prose: its agent ID and slug, plus its role key
// only when it is the project's only dispatcher or the owner of the round's room (so a multi-dispatcher project's generic
// @dispatcher in a track room still names that track's dispatcher and never another track's).
func (tx *Tx) dispatcherRoundTokens(meta *answerMeta, dispatcherID, roomID string) (map[string]bool, error) {
	return meta.roundTokensFor(tx, dispatcherID, roomID)
}

func (tx *Tx) loadDispatcherRoundTokens(dispatcherID, roomID string) (map[string]bool, error) {
	tx.store.dispatcherTokenLoads.Add(1)
	tokens := map[string]bool{strings.ToLower(dispatcherID): true}
	var slug, roleKey, projectID string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT a.slug,r.role_key,a.project_id FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=?`, dispatcherID).Scan(&slug, &roleKey, &projectID); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if slug != "" {
		tokens[strings.ToLower(slug)] = true
	}
	if roleKey != "" {
		// The bare role token is a round token only while exactly one
		// dispatcher is active in the project, or in a room this dispatcher
		// owns; with several active dispatchers it is ambiguous elsewhere.
		var count int
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM agent a JOIN role r ON r.id=a.role_id
			WHERE a.project_id=? AND r.role_key='dispatcher' AND a.revoked_at IS NULL AND a.desired='active'`, projectID).Scan(&count); err != nil {
			return nil, err
		}
		allowRole := count <= 1
		if !allowRole && roomID != "" {
			owner, err := ownerOfRoom(tx.ctx, tx.tx, roomID)
			if err != nil {
				return nil, err
			}
			allowRole = strings.EqualFold(owner, dispatcherID)
		}
		// With several dispatchers the bare role token names only the room's
		// owner dispatcher; elsewhere it is ambiguous and matches no round.
		if allowRole {
			tokens[strings.ToLower(roleKey)] = true
		}
	}
	return tokens, nil
}

// ownedDispatcherRounds names the dispatcher rounds one message evidences: the round it assigns, the round of the
// assignment it explicitly replies to, or — for a mention-only message — the one assignment note its own turn consumed
// for its author in its room, when the message is a qualified reply of that round (expected author, posted after the
// assignment, addressing the round's dispatcher). A turn that consumed several assignments' notes evidences nothing, so
// batched turns cannot advance the rounds they touched. Every seed of a round owns that round, so turn consumption of a
// seed always evidences it.
func (tx *Tx) ownedDispatcherRounds(meta *answerMeta, messageID string) ([]string, error) {
	var roomID, authorID, replyTo, targetsJSON, body, outcome string
	var seq int64
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT room_id,author_id,COALESCE(reply_to,''),targets_json,body,COALESCE(outcome,''),seq
		FROM message WHERE id=?`, messageID).Scan(&roomID, &authorID, &replyTo, &targetsJSON, &body, &outcome, &seq)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var assignment bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM dispatcher_round WHERE assignment_message_id=?)`, messageID).Scan(&assignment); err != nil {
		return nil, err
	}
	if assignment {
		return []string{messageID}, nil
	}
	if replyTo != "" {
		var replyOfAssignment bool
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM dispatcher_round WHERE assignment_message_id=?)`, replyTo).Scan(&replyOfAssignment); err != nil {
			return nil, err
		}
		if replyOfAssignment {
			return []string{replyTo}, nil
		}
		return nil, nil
	}
	// Mention-only: the single assignment note the message's own turn consumed for its author in its room; two or none
	// is ambiguous batched consumption and evidences no round.
	var count int
	var assignmentID string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(DISTINCT am.id),COALESCE(MIN(am.id),'')
		FROM message m
		JOIN outbox o ON o.id=m.source_out_id
		JOIN turn_note tn ON tn.turn_id=o.turn_id
		JOIN note n ON n.id=tn.note_id
		JOIN message am ON am.id=n.message_id
		JOIN dispatcher_round dr ON dr.assignment_message_id=am.id
		WHERE m.id=? AND n.agent_id=m.author_id AND am.room_id=m.room_id`, messageID).Scan(&count, &assignmentID); err != nil {
		return nil, err
	}
	if count != 1 {
		return nil, nil
	}
	var dispatcherID, expectedJSON string
	var assignmentSeq int64
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT d.dispatcher_id,d.expected_json,am.seq
		FROM dispatcher_round d JOIN message am ON am.id=d.assignment_message_id
		WHERE d.assignment_message_id=?`, assignmentID).Scan(&dispatcherID, &expectedJSON, &assignmentSeq); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	if seq <= assignmentSeq {
		return nil, nil
	}
	var expected []string
	if json.Unmarshal([]byte(expectedJSON), &expected) != nil {
		return nil, nil
	}
	expectedMember := false
	for _, id := range expected {
		if strings.EqualFold(id, authorID) {
			expectedMember = true
			break
		}
	}
	if !expectedMember {
		return nil, nil
	}
	tokens, err := tx.dispatcherRoundTokens(meta, dispatcherID, roomID)
	if err != nil {
		return nil, err
	}
	if !replyTargetsDispatcher(body, targetsJSON, outcome, dispatcherID, tokens) {
		return nil, nil
	}
	return []string{assignmentID}, nil
}

// recordDispatcherCommit persists a new assignment round atomically with its message and updates older rounds this
// dispatcher message explicitly advances or supersedes. Ordinary messages never create a round.
func (tx *Tx) recordDispatcherCommit(meta *answerMeta, turn answerTurn, item answer.Message, message Message) error {
	var roleKey string
	if meta != nil {
		author, err := meta.agent(tx, turn.agentID)
		if err != nil {
			return err
		}
		roleKey = author.roleKey
	} else if err := tx.tx.QueryRowContext(tx.ctx, `SELECT r.role_key FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=?`, turn.agentID).Scan(&roleKey); !errors.Is(err, sql.ErrNoRows) {
		if err != nil {
			return err
		}
	} else {
		return nil
	}
	if roleKey != "dispatcher" {
		return nil
	}
	if len(item.ExpectsReplies) > 0 {
		expected, err := json.Marshal(item.ExpectsReplies)
		if err != nil {
			return err
		}
		var projectID string
		if meta != nil {
			room, err := meta.room(tx, message.RoomID)
			if err != nil {
				return err
			}
			projectID = room.projectID
		} else if err := tx.tx.QueryRowContext(tx.ctx, `SELECT project_id FROM room WHERE id=?`, message.RoomID).Scan(&projectID); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO dispatcher_round(assignment_message_id,project_id,room_id,dispatcher_id,expected_json,created_at)
			VALUES (?,?,?,?,?,?)`, message.ID, projectID, message.RoomID, turn.agentID, string(expected), timestamp()); err != nil {
			return err
		}
	}
	return tx.advanceOlderDispatcherRounds(meta, turn, item, message)
}

// advanceOlderDispatcherRounds marks rounds this dispatcher message ends once the older round is complete: a later
// same-room message ends a completed round whatever it is (an overlapping declared successor supersedes it, any other
// message cancels it), a linked next assignment in any room supersedes it, and a handoff, explicit outcome or
// report/escalation to the lead tied to the round by assignment-specific causal linkage cancels it. A round with an
// outstanding responder stays open even after a linked successor; interim acknowledgement replies, unrelated
// cross-room messages and independent overlapping assignments leave older rounds open, and the sweep re-checks every
// condition, including the same-room end for ordinary messages this early-returning commit path never sees.
func (tx *Tx) advanceOlderDispatcherRounds(meta *answerMeta, turn answerTurn, item answer.Message, message Message) error {
	var projectID string
	if meta != nil {
		room, err := meta.room(tx, message.RoomID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return err
		}
		projectID = room.projectID
	} else if err := tx.tx.QueryRowContext(tx.ctx, `SELECT project_id FROM room WHERE id=?`, message.RoomID).Scan(&projectID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	leads, err := meta.leadDirectoryFor(tx, projectID)
	if err != nil {
		return err
	}
	newAssignment := len(item.ExpectsReplies) > 0
	handoff := message.Outcome != "" || tx.messageHasHandoffNote(message.ID)
	report := leads.targeted(message.TargetsJSON, message.Body)
	// No older round can change on this message: supersession needs a new
	// assignment and cancellation needs a handoff/outcome or a lead report.
	if !newAssignment && !handoff && !report {
		return nil
	}
	evidence, err := tx.readRoundTurnEvidence(meta, message.SourceOutID, message.ReplyTo)
	if err != nil {
		return err
	}
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT assignment_message_id,room_id,expected_json
		FROM dispatcher_round WHERE dispatcher_id=? AND assignment_message_id<>?
		AND superseded_at IS NULL AND canceled_at IS NULL AND alerted_at IS NULL`, turn.agentID, message.ID)
	if err != nil {
		return err
	}
	type older struct{ id, roomID, expectedJSON string }
	var rounds []older
	for rows.Next() {
		var r older
		if err := rows.Scan(&r.id, &r.roomID, &r.expectedJSON); err != nil {
			rows.Close()
			return err
		}
		rounds = append(rounds, r)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	stamp := timestamp()
	for _, r := range rounds {
		var assignmentSeq int64
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT seq FROM message WHERE id=?`, r.id).Scan(&assignmentSeq); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			return err
		}
		var expected []string
		if err := json.Unmarshal([]byte(r.expectedJSON), &expected); err != nil || len(expected) == 0 {
			continue
		}
		repliesByResponder, err := tx.dispatcherRoundReplies(meta, dispatcherRound{
			assignmentID: r.id, roomID: r.roomID, dispatcherID: turn.agentID, expected: expected, assignmentSeq: assignmentSeq,
		})
		if err != nil {
			return err
		}
		seeds := map[string]bool{r.id: true}
		complete := true
		var completeSeq int64
		for _, responder := range expected {
			refs := repliesByResponder[responder]
			completing := -1
			for i := range refs {
				if refs[i].completes {
					completing = i
					break
				}
			}
			if completing < 0 {
				complete = false
			} else if refs[completing].seq > completeSeq {
				completeSeq = refs[completing].seq
			}
			for _, ref := range refs {
				seeds[ref.messageID] = true
			}
		}
		linked := seeds[message.ReplyTo]
		turnLinked := evidence.consumed(seeds)
		// A later dispatcher message in the same room ends a completed round
		// whatever it is: an overlapping declared successor supersedes it, any
		// other message — a nonoverlapping successor, an unlinked handoff or
		// lead report — cancels it. A round with an outstanding responder
		// stays open even after a linked successor; the sweep reevaluates the
		// successor once the last responder completes.
		completeAfter := complete && r.roomID == message.RoomID && message.Seq > completeSeq
		if newAssignment {
			if completeAfter {
				end := "canceled_at"
				if overlapsExpected(expected, item.ExpectsReplies) {
					end = "superseded_at"
				}
				if _, err := tx.Exec(`UPDATE dispatcher_round SET `+end+`=? WHERE assignment_message_id=? AND superseded_at IS NULL AND canceled_at IS NULL AND alerted_at IS NULL`, stamp, r.id); err != nil {
					return err
				}
				continue
			}
			if (linked || turnLinked) && complete {
				if _, err := tx.Exec(`UPDATE dispatcher_round SET superseded_at=? WHERE assignment_message_id=? AND superseded_at IS NULL AND canceled_at IS NULL AND alerted_at IS NULL`, stamp, r.id); err != nil {
					return err
				}
			}
			continue
		}
		if (handoff || report) && ((linked || turnLinked) || completeAfter) {
			if _, err := tx.Exec(`UPDATE dispatcher_round SET canceled_at=? WHERE assignment_message_id=? AND superseded_at IS NULL AND canceled_at IS NULL AND alerted_at IS NULL`, stamp, r.id); err != nil {
				return err
			}
		}
	}
	return nil
}

// overlapsExpected reports whether a successor assignment's declared
// recipients overlap an older round's: one shared responder supersedes the
// older round, none cancels it.
func overlapsExpected(old, next []string) bool {
	for _, a := range old {
		for _, b := range next {
			if strings.EqualFold(a, b) {
				return true
			}
		}
	}
	return false
}

func (tx *Tx) messageHasHandoffNote(messageID string) bool {
	tx.store.dispatcherHandoffProbes.Add(1)
	var found bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM note WHERE message_id=? AND wake_reason='handoff')`, messageID).Scan(&found); err != nil {
		return false
	}
	return found
}

// projectLeadDirectory lists the project's leads by ID, slug and slug@project so a report or escalation mention is
// recognized in the message targets or its live prose, including a cross-room report.
type leadDirectory struct {
	projectID string
	ids       map[string]bool
	tokens    map[string]bool
}

func (tx *Tx) projectLeadDirectory(projectID string) (leadDirectory, error) {
	d := leadDirectory{projectID: projectID, ids: map[string]bool{}, tokens: map[string]bool{}}
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT a.id,a.slug,p.name,r.role_key FROM agent a JOIN role r ON r.id=a.role_id
		JOIN project p ON p.id=a.project_id WHERE a.project_id=? AND r.cap_is_lead=1`, projectID)
	if err != nil {
		return d, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, slug, projectName, roleKey string
		if err := rows.Scan(&id, &slug, &projectName, &roleKey); err != nil {
			return d, err
		}
		d.ids[strings.ToLower(id)] = true
		d.tokens[strings.ToLower(id)] = true
		d.tokens[strings.ToLower(slug)] = true
		if roleKey != "" {
			d.tokens[strings.ToLower(roleKey)] = true
		}
		if projectName != "" {
			d.tokens[strings.ToLower(slug+"@"+projectName)] = true
		}
	}
	return d, rows.Err()
}

func (d leadDirectory) targeted(targetsJSON, body string) bool {
	if len(d.ids) == 0 {
		return false
	}
	// Only an explicit live mention of a lead in the prose is a report/escalation; an unaddressed broadcast that reaches the lead in
	// targets_json is not. Stored mentions are by agent ID, and slugs/slug@project are accepted for robustness.
	_ = targetsJSON
	for _, token := range proseMentions(body) {
		if d.tokens[strings.ToLower(token)] {
			return true
		}
	}
	return false
}

// dispatcherStallLead chooses an active, healthy lead with an open seat. A lead seated in the assignment room is
// preferred; otherwise the lead's home or oldest open project seat is used, and an empty result means no accessible
// seat exists now, so the caller retries without recording delivery.
func (tx *Tx) dispatcherStallLead(projectID, assignmentRoom string) (string, string, error) {
	var seated string
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT a.id FROM agent a JOIN role r ON r.id=a.role_id
		JOIN room_member mb ON mb.room_id=? AND mb.member_kind='agent' AND mb.member_id=a.id AND mb.left_at IS NULL
		JOIN room rr ON rr.id=mb.room_id AND rr.project_id=? AND rr.lifecycle='open' AND rr.gate='open'
		AND rr.control_desired='active' AND rr.kind<>'dm'
		WHERE a.project_id=? AND r.cap_is_lead=1 AND a.desired='active' AND a.recovery_block=0 AND a.revoked_at IS NULL
		AND a.observed NOT IN ('stopped','lost')
		ORDER BY a.created_at,a.id LIMIT 1`, assignmentRoom, projectID, projectID).Scan(&seated)
	if err == nil {
		return seated, assignmentRoom, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", "", err
	}
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT a.id FROM agent a JOIN role r ON r.id=a.role_id
		WHERE a.project_id=? AND r.cap_is_lead=1 AND a.desired='active' AND a.recovery_block=0 AND a.revoked_at IS NULL
		AND a.observed NOT IN ('stopped','lost') ORDER BY a.created_at,a.id`, projectID)
	if err != nil {
		return "", "", err
	}
	var leads []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return "", "", err
		}
		leads = append(leads, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return "", "", err
	}
	for _, leadID := range leads {
		var room string
		err := tx.tx.QueryRowContext(tx.ctx, `SELECT r.id FROM room r
			JOIN room_member mb ON mb.room_id=r.id AND mb.member_kind='agent' AND mb.member_id=? AND mb.left_at IS NULL
			WHERE r.project_id=? AND r.lifecycle='open' AND r.gate='open' AND r.control_desired='active' AND r.kind<>'dm'
			ORDER BY (r.id=(SELECT home_room_id FROM agent WHERE id=?)) DESC, r.created_at, r.id LIMIT 1`,
			leadID, projectID, leadID).Scan(&room)
		if err == nil {
			return leadID, room, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return "", "", err
		}
	}
	return "", "", nil
}

func dispatcherStallBody(round dispatcherRound, replies []dispatcherReplyRef, dispatcherID, noticeRoom string) string {
	expected := make([]string, 0, len(round.expected))
	for _, id := range round.expected {
		expected = append(expected, "@"+safeReplyRef(id))
	}
	replyRefs := make([]string, 0, len(replies))
	sameRoom := noticeRoom == round.roomID
	if sameRoom {
		for _, r := range replies {
			replyRefs = append(replyRefs, fmt.Sprintf("#%d @%s", r.no, safeReplyRef(r.agentID)))
		}
		return fmt.Sprintf("dispatcher @%s stalled in #%s after expected replies to assignment #%d (message %s); expected %s; replies %s; settled idle without advancing or recording a wait. To record a wait, keep a declared assignment open in this room, ask a blocking question, or obtain a lead hold.",
			safeReplyRef(dispatcherID), safeReplyRef(round.roomID), round.assignmentNo, safeReplyRef(round.assignmentID),
			strings.Join(expected, ", "), strings.Join(replyRefs, ", "))
	}
	for _, r := range replies {
		replyRefs = append(replyRefs, fmt.Sprintf("message %s from @%s in #%s", safeReplyRef(r.messageID), safeReplyRef(r.agentID), safeReplyRef(round.roomID)))
	}
	return fmt.Sprintf("dispatcher @%s stalled in #%s after expected replies to assignment message %s in #%s; expected %s; replies %s; settled idle without advancing or recording a wait. To record a wait, keep a declared assignment open in this room, ask a blocking question, or obtain a lead hold.",
		safeReplyRef(dispatcherID), safeReplyRef(noticeRoom), safeReplyRef(round.assignmentID), safeReplyRef(round.roomID),
		strings.Join(expected, ", "), strings.Join(replyRefs, ", "))
}

// validMentionSuffix appends the room's current mention candidates to an
// expects_replies recipient refusal, reusing the missed-mention marker, so a
// dispatcher can repair a typo'd id in the same turn; a candidate-list
// failure leaves the refusal without the suffix.
func (tx *Tx) validMentionSuffix(roomID string) string {
	candidates, err := tx.mentionCandidates(roomID)
	if err != nil {
		return ""
	}
	return unresolvedMentionMarker + candidates
}

// validateExpectsReplies enforces the dispatcher-only assignment declaration: distinct, current, non-self agent
// recipients actually addressed by this message in its room. Invalid declarations hold/reject the answer instead of
// creating a round; an ordinary message carries no expects_replies and never creates one.
func (tx *Tx) validateExpectsReplies(turn answerTurn, item answer.Message, index int, projectID string) (string, error) {
	if len(item.ExpectsReplies) == 0 {
		return "", nil
	}
	var roleKey string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT r.role_key FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=?`, turn.agentID).Scan(&roleKey); err != nil {
		return "", err
	}
	if roleKey != "dispatcher" {
		return fmt.Sprintf("message %d: expects_replies is only allowed on a dispatcher's assignment message", index), nil
	}
	// Assignments are track-scoped: a dispatcher may not open a round in a
	// room owned by another dispatcher. The owner check re-reads the room in
	// this transaction so a handoff between validation and commit cannot let
	// the round land on another dispatcher's track.
	roomOwner, err := ownerOfRoom(tx.ctx, tx.tx, item.Room)
	if err != nil {
		return "", err
	}
	if roomOwner != "" && !strings.EqualFold(roomOwner, turn.agentID) {
		var ownerRole string
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT r.role_key FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=?`, roomOwner).Scan(&ownerRole); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", err
		}
		if ownerRole == "dispatcher" {
			return fmt.Sprintf("message %d: expects_replies is not allowed in a room owned by another dispatcher's track (%s)", index, answer.SafeToken(roomOwner)), nil
		}
	}
	seen := make(map[string]bool, len(item.ExpectsReplies))
	for _, id := range item.ExpectsReplies {
		if id == "" || strings.TrimSpace(id) != id {
			return fmt.Sprintf("message %d: expects_replies has an empty or malformed agent id", index), nil
		}
		key := strings.ToLower(id)
		if seen[key] {
			return fmt.Sprintf("message %d: expects_replies repeats recipient %s", index, answer.SafeToken(id)), nil
		}
		seen[key] = true
		if id == turn.agentID {
			return fmt.Sprintf("message %d: expects_replies cannot name the dispatcher itself", index), nil
		}
		var recipientProject, revokedAt, desired string
		var member, isLead int
		err := tx.tx.QueryRowContext(tx.ctx, `SELECT a.project_id,COALESCE(a.revoked_at,''),a.desired,r.cap_is_lead,
			(SELECT COUNT(*) FROM room_member rm WHERE rm.room_id=? AND rm.member_kind='agent' AND rm.member_id=a.id AND rm.left_at IS NULL)
			FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=?`, item.Room, id).Scan(&recipientProject, &revokedAt, &desired, &isLead, &member)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Sprintf("message %d: expects_replies recipient %s is not a current agent of this room%s", index, answer.SafeToken(id), tx.validMentionSuffix(item.Room)), nil
		}
		if err != nil {
			return "", err
		}
		if recipientProject != projectID || revokedAt != "" || desired != "active" || member != 1 {
			return fmt.Sprintf("message %d: expects_replies recipient %s is not a current active member of this room%s", index, answer.SafeToken(id), tx.validMentionSuffix(item.Room)), nil
		}
		if isLead == 1 {
			return fmt.Sprintf("message %d: expects_replies cannot name the project lead %s; report to the lead instead", index, answer.SafeToken(id)), nil
		}
		// A round is track-scoped: a dispatcher may not open a round expecting
		// a worker another dispatcher's track owns, even in a shared room.
		owner, err := ownerOfAgent(tx.ctx, tx.tx, id)
		if err != nil {
			return "", err
		}
		if !strings.EqualFold(owner, turn.agentID) {
			return fmt.Sprintf("message %d: expects_replies recipient %s is not in this dispatcher's track", index, answer.SafeToken(id)), nil
		}
	}
	targetMessage := Message{RoomID: item.Room, AuthorKind: "agent", AuthorID: turn.agentID, Body: item.Body, ReplyTo: item.ReplyTo, Handoff: item.Handoff}
	if item.Ask != nil {
		if data, err := json.Marshal(item.Ask); err == nil {
			targetMessage.AskJSON = string(data)
		}
	}
	if item.NeedsAttention {
		targetMessage.NeedsAttention = true
	}
	_, targets, _, err := tx.resolveMessageTargets(nil, targetMessage)
	if err != nil {
		return "", err
	}
	for _, id := range item.ExpectsReplies {
		reason, ok := targets[id]
		if !ok || reason == "" || reason == "broadcast" {
			return fmt.Sprintf("message %d: expects_replies recipient %s is not addressed in this message; mention them in the body", index, answer.SafeToken(id)), nil
		}
	}
	return "", nil
}
