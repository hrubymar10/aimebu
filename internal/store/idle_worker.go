package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

const workerIdleWakeReason = "worker_idle"

// SweepIdleWorkers notices idle workers structurally, so no dispatcher needs a scheduled check. A watched agent — one spawned by
// another agent that is neither a lead nor a flow coordinator — whose newest committed handoff across its turns is missing or only
// partial (or whose done, failed or legacy handoff a later turn reopened by consuming a note that addressed it in person), with no
// command job of its own queued or running, no open ask to a person, no queued note for it, and that has then
// stayed idle for the project's worker_idle_notice_minutes, gets its manager one note: the agent that spawned it (a lead, or a
// role that can spawn, such as a flow's dispatcher) while it is active and healthy, otherwise an active project lead. The notice
// is one system line in a room the manager belongs to: the room of the worker's last turn while it is open and the manager is
// seated there, else the worker's home room when it is open and the manager is seated there, else the manager's home seat or
// oldest open seat (or an active lead's seat), waking the manager with reason worker_idle. Quiet states are respected: a stopped,
// not-accepting, recovery-blocked or revoked agent, one still in a turn or whose last turn has not settled, a worker whose
// last-turn room and home room are both closing or closed, and a worker of a paused scope give nothing: a paused project gate
// skips the sweep, and a paused gate on the room of the last turn defers the stretch (no fallback around it, and no dedup event,
// so the same stretch notices exactly once after the scope resumes). One notice per idle stretch: the
// event names the turn the stretch ended with, so a new turn starts a new stretch. now is the clock; tests pass a pinned one.
//
// The candidate list is read outside a transaction and each agent is then judged in its own short one: the sweep runs every
// minute, and holding one write transaction across every watched agent would queue other writers behind the whole loop. The
// per-agent transaction re-reads the agent's state, so an agent that changed between the read and its own turn is judged as it is
// then; noticeIdleWorker re-checks every trigger condition inside it.
func (s *Store) SweepIdleWorkers(ctx context.Context, now time.Time) error {
	rows, err := s.db.QueryContext(ctx, `SELECT a.id,a.project_id,COALESCE(a.home_room_id,''),p.team_flow_key,r.role_key,r.cap_is_lead,r.cap_can_spawn,sp.worker_idle_notice_minutes
		FROM agent a JOIN role r ON r.id=a.role_id JOIN project p ON p.id=a.project_id JOIN settings_project sp ON sp.project_id=a.project_id
		WHERE a.desired='active' AND a.observed='idle' AND a.recovery_block=0 AND a.revoked_at IS NULL
		AND (a.assigner_agent_id IS NOT NULL OR EXISTS(SELECT 1 FROM agent spawner WHERE spawner.id=a.created_by))
		AND r.cap_is_lead=0 AND p.gate='open' ORDER BY a.id`)
	if err != nil {
		return err
	}
	type watched struct {
		id, projectID, homeRoom, flowKey, roleKey string
		lead, spawn                               bool
		minutes                                   int
	}
	var agents []watched
	for rows.Next() {
		var item watched
		if err := rows.Scan(&item.id, &item.projectID, &item.homeRoom, &item.flowKey, &item.roleKey, &item.lead, &item.spawn, &item.minutes); err != nil {
			rows.Close()
			return err
		}
		agents = append(agents, item)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, item := range agents {
		if flowManages(item.flowKey, item.roleKey, item.lead, item.spawn) {
			continue
		}
		if err := s.Tx(ctx, func(tx *Tx) error {
			return tx.noticeIdleWorker(item.id, item.projectID, item.homeRoom, item.minutes, now)
		}); err != nil {
			return err
		}
	}
	return nil
}

// noticeIdleWorker runs the whole trigger for one watched agent and posts the notice when every condition holds. It re-reads the
// agent row inside its transaction, so an agent that stopped, started a turn or was revoked between the candidate read and this
// turn is judged as it is now. The stretch is anchored to the agent's latest normal turn: one that has not finished or not settled
// means the agent may still act, so nothing is said; the worker's newest committed handoff across its turns — a done or failed
// outcome, or a handoff from before outcomes, which has no outcome and drew a handoff wake note — ends the work, so nothing is said
// either, unless a later turn was woken by a note that addressed the worker in person, which reopens the work; a partial outcome
// leaves the work open and the notice names that handoff, whichever turn committed it.
func (tx *Tx) noticeIdleWorker(agentID, projectID, homeRoom string, minutes int, now time.Time) error {
	var flowKey, roleKey string
	var lead, spawn bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT p.team_flow_key,r.role_key,r.cap_is_lead,r.cap_can_spawn
		FROM agent a JOIN role r ON r.id=a.role_id JOIN project p ON p.id=a.project_id
		WHERE a.id=? AND a.project_id=? AND a.desired='active' AND a.observed='idle' AND a.recovery_block=0 AND a.revoked_at IS NULL
		AND (a.assigner_agent_id IS NOT NULL OR EXISTS(SELECT 1 FROM agent spawner WHERE spawner.id=a.created_by)) AND r.cap_is_lead=0 AND p.gate='open'`, agentID, projectID).Scan(&flowKey, &roleKey, &lead, &spawn); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil // no longer watched: stopped, in a turn, revoked, paused, or its spawner is gone
		}
		return err
	}
	if flowManages(flowKey, roleKey, lead, spawn) {
		return nil
	}
	var turnID, exec, settle, endedAt, turnRoom string
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT id,exec,settle,COALESCE(ended_at,''),COALESCE(room_id,'') FROM turn
		WHERE agent_id=? AND mode='normal' ORDER BY id DESC LIMIT 1`, agentID).Scan(&turnID, &exec, &settle, &endedAt, &turnRoom)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // never turned: its assignment note, when there is one, is still queued or on its way
	}
	if err != nil {
		return err
	}
	if exec == "pending" || exec == "running" || settle == "pending" || endedAt == "" {
		return nil
	}
	// The cutoff is compared as a string against ended_at, which timestamp() stores in UTC with a literal Z, so the sweep clock is
	// normalized to UTC before it is formatted: a caller passing its local wall clock (the server's dispatcher does) would otherwise
	// format the zone offset into the literal Z and move the cutoff across zones, noticing fresh workers in zones ahead of UTC.
	cutoff := now.UTC().Add(-time.Duration(minutes) * time.Minute).Format(timestampLayout)
	if endedAt > cutoff {
		return nil
	}
	// The worker's newest committed handoff across all of its turns, not only the anchor turn's: a later normal turn that posts
	// nothing becomes the anchor, and the done handoff one turn back must not be lost to it. A handoff that reported done or failed
	// (or one from before outcomes, which has no outcome and was delivered as a handoff wake note) ends the work — unless a later
	// turn was woken by a note that addressed the worker in person, which reopens it. A partial handoff says by definition that work
	// remains, so the normal idle window applies and the notice names it, whichever turn committed it.
	handoffOutcome, handoffNo, handoffTurnID, handoff, err := tx.newestIdleHandoff(agentID)
	if err != nil {
		return err
	}
	if handoff && handoffOutcome != "partial" {
		readdressed, err := tx.idleWorkerReaddressed(agentID, handoffTurnID)
		if err != nil {
			return err
		}
		if !readdressed {
			return nil
		}
		// The later address reopened the work: the notice is the plain no-handoff line, as if the handoff had never ended it.
		handoff = false
	}
	var running bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM command_job WHERE agent_id=? AND state IN ('queued','running'))`, agentID).Scan(&running); err != nil {
		return err
	}
	if running {
		return nil
	}
	// An open ask to a person is a wait the person owes an answer to, not an idle stretch.
	var waiting bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM inbox_item WHERE agent_id=? AND requester_kind='agent' AND requester_id=? AND kind IN ('question','approval') AND state='open')`, agentID, agentID).Scan(&waiting); err != nil {
		return err
	}
	if waiting {
		return nil
	}
	// A queued note in an open room is a wakeup that is still coming.
	var queued bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM note n JOIN room r ON r.id=n.room_id
		WHERE n.agent_id=? AND n.state='queued' AND r.lifecycle='open')`, agentID).Scan(&queued); err != nil {
		return err
	}
	if queued {
		return nil
	}
	// roomDeliverable reads a room's lifecycle and gate: open says the room accepts messages, gateOpen says its scope is running
	// (a project's or room's pause — a usage-limit or manual pause through scope control — sets the gate). A missing row is neither.
	roomDeliverable := func(roomID string) (open, gateOpen bool, err error) {
		if roomID == "" {
			return false, false, nil
		}
		err = tx.tx.QueryRowContext(tx.ctx, `SELECT lifecycle='open',gate='open' FROM room WHERE id=?`, roomID).Scan(&open, &gateOpen)
		if errors.Is(err, sql.ErrNoRows) {
			return false, false, nil
		}
		return open, gateOpen, err
	}
	// Prefer the room of the worker's last turn; fall back to its home room only when that turn room is not open. The open check
	// decides which room is chosen and then guards moving on, so a closing or closed room raises no notice. A paused gate on the
	// turn room is different from a closing one: the stretch waits for the scope instead of looking for another room to say it in,
	// with no dedup event either, so the same stretch notices exactly once after the scope resumes (dispatch delivers a note only
	// from an open, ungated room, so storing one there would shelve it behind the dedup for good).
	workerRoom := turnRoom
	open, gateOpen, err := roomDeliverable(workerRoom)
	if err != nil {
		return err
	}
	if !open {
		workerRoom = homeRoom
		open, gateOpen, err = roomDeliverable(workerRoom)
		if err != nil {
			return err
		}
		if !open {
			return nil
		}
	}
	if !gateOpen {
		return nil
	}
	var already bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM event WHERE agent_id=? AND kind='worker_idle_notice' AND json_extract(payload_json,'$.turn_id')=?)`, agentID, turnID).Scan(&already); err != nil {
		return err
	}
	if already {
		return nil
	}
	lastRoom := turnRoom
	if lastRoom == "" {
		lastRoom = workerRoom
	}
	var lastNo sql.NullInt64
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT MAX(no) FROM message WHERE author_kind='agent' AND author_id=? AND room_id=?`, agentID, lastRoom).Scan(&lastNo); err != nil {
		return err
	}
	managerID, err := tx.workerIdleManager(agentID, projectID, turnID)
	if err != nil || managerID == "" {
		return err
	}
	room, err := tx.idleNoticeRoom(projectID, workerRoom, managerID)
	if err != nil {
		return err
	}
	if room == "" {
		// The manager sits in no open room of the project, so no room would deliver to it: the notice falls through to an active lead a
		// seat can reach (a lead is auto-joined to every open room of its project), still about the same worker.
		managerID, room, err = tx.idleNoticeLead(projectID, agentID)
		if err != nil || managerID == "" {
			return err
		}
	}
	since := "unknown"
	if parsed, err := time.Parse(timestampLayout, endedAt); err == nil {
		since = parsed.UTC().Format("15:04Z")
	}
	var body string
	if handoff {
		body = fmt.Sprintf("worker @%s managed by @%s idle since %s after a partial handoff #%d", agentID, managerID, since, handoffNo.Int64)
	} else {
		body = fmt.Sprintf("worker @%s managed by @%s idle since %s with no handoff", agentID, managerID, since)
		if lastNo.Valid {
			body += fmt.Sprintf(", last message #%d", lastNo.Int64)
		}
	}
	// Reuse the last line only while the worker has written nothing after it in the room of the turn being noticed. A later worker
	// message puts the old line above the new output; a fresh line makes the next notice visible in its proper place.
	var messageID, oldRoom string
	err = tx.tx.QueryRowContext(tx.ctx, `SELECT json_extract(payload_json,'$.message_id'),room_id FROM event
		WHERE agent_id=? AND kind='worker_idle_notice' ORDER BY seq DESC LIMIT 1`, agentID).Scan(&messageID, &oldRoom)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err == nil && oldRoom == room {
		var workerPosted bool
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM message worker JOIN message notice ON notice.id=?
			WHERE worker.room_id=? AND worker.author_kind='agent' AND worker.author_id=? AND worker.seq>notice.seq)`,
			messageID, lastRoom, agentID).Scan(&workerPosted); err != nil {
			return err
		}
		if !workerPosted {
			if _, err := tx.Exec(`UPDATE message SET body=?,edited_at=? WHERE id=? AND room_id=? AND author_kind='system'`,
				body, timestamp(), messageID, room); err != nil {
				return err
			}
			if _, err := tx.AppendEvent(Event{Kind: "message_updated", ProjectID: projectID, RoomID: room,
				PayloadJSON: payloadJSON(map[string]string{"message_id": messageID})}); err != nil {
				return err
			}
		}
		if workerPosted {
			messageID = ""
		}
	} else {
		messageID = ""
	}
	if messageID == "" {
		message, err := tx.InsertMessage(Message{RoomID: room, AuthorKind: "system", AuthorID: "system", Body: body, OnlyTargets: []string{}})
		if err != nil {
			return err
		}
		messageID = message.ID
	}
	if _, err := tx.InsertNote(Note{AgentID: managerID, MessageID: messageID, RoomID: room, WakeReason: workerIdleWakeReason}); err != nil {
		return err
	}
	_, err = tx.AppendEvent(Event{Kind: "worker_idle_notice", ProjectID: projectID, RoomID: room, AgentID: agentID, TurnID: turnID,
		PayloadJSON: payloadJSON(map[string]string{"turn_id": turnID, "since": endedAt, "manager_id": managerID, "message_id": messageID})})
	return err
}

// The idle sweep's handoff probe, split into two flat statements the way the dispatcher failover sweep split its candidate query
// into the availability pass and the flat ownership checks. The probe ran as one statement over outbox joined message with the
// outcome arm ORed against the handoff-note arm; no index leads with outbox.agent_id, so SQLite scanned the whole outbox for
// every watched agent, once a minute, on the writer connection other writers queue behind. Both arms here are keyed on the
// worker's own messages instead: every message a committed outbox row produces is inserted by the answer commit with
// author_kind='agent' and author_id set to that row's agent (the insertMessage call in answers_commit.go), so the message set
// keyed by author is the same set the earlier statement keyed by outbox.agent_id, and the outbox conditions stay in both arms,
// so a sourced message pointing at another agent's row or at an uncommitted one is still excluded. The arms cross join, which
// pins the join order the way the machine scope statements do: the outer loop is the worker's own messages through
// message_agent_author_room, the outbox row comes by its primary key through source_out_id, and the note arm probes
// note_message, so neither statement depends on SQLite guessing a join order across the large tables.
const idleHandoffOutcomeSQL = `SELECT COALESCE(m.outcome,''),m.no,o.turn_id,m.created_at,m.seq FROM message m
	CROSS JOIN outbox o ON o.id=m.source_out_id
	WHERE m.author_kind='agent' AND m.author_id=? AND m.outcome<>'' AND o.agent_id=? AND o.state='committed'
	ORDER BY m.created_at DESC,m.seq DESC LIMIT 1`

const idleHandoffNoteSQL = `SELECT COALESCE(m.outcome,''),m.no,o.turn_id,m.created_at,m.seq FROM message m
	CROSS JOIN outbox o ON o.id=m.source_out_id
	CROSS JOIN note n ON n.message_id=m.id AND n.wake_reason='handoff'
	WHERE m.author_kind='agent' AND m.author_id=? AND o.agent_id=? AND o.state='committed'
	ORDER BY m.created_at DESC,m.seq DESC LIMIT 1`

// newestIdleHandoff runs both arms of the handoff probe and returns the worker's newest committed handoff: the row with the
// greater (created_at, seq), the same order the earlier single statement sorted by, which timestamp() writes at nanosecond
// precision in UTC, so the key orders the same as time. found is false when neither arm has a row; the two arms name the same
// row when a handoff carries both an outcome and a wake note, so no tie can disagree on the content.
func (tx *Tx) newestIdleHandoff(agentID string) (outcome string, no sql.NullInt64, turnID string, found bool, err error) {
	type hit struct {
		outcome   string
		no        sql.NullInt64
		turnID    string
		createdAt string
		seq       int64
	}
	arm := func(query string) (hit, bool, error) {
		var h hit
		err := tx.tx.QueryRowContext(tx.ctx, query, agentID, agentID).Scan(&h.outcome, &h.no, &h.turnID, &h.createdAt, &h.seq)
		if errors.Is(err, sql.ErrNoRows) {
			return h, false, nil
		}
		if err != nil {
			return h, false, err
		}
		return h, true, nil
	}
	a, aOK, err := arm(idleHandoffOutcomeSQL)
	if err != nil {
		return "", sql.NullInt64{}, "", false, err
	}
	b, bOK, err := arm(idleHandoffNoteSQL)
	if err != nil {
		return "", sql.NullInt64{}, "", false, err
	}
	switch {
	case !aOK && !bOK:
		return "", sql.NullInt64{}, "", false, nil
	case aOK && (!bOK || a.createdAt > b.createdAt || (a.createdAt == b.createdAt && a.seq >= b.seq)):
		return a.outcome, a.no, a.turnID, true, nil
	default:
		return b.outcome, b.no, b.turnID, true, nil
	}
}

// idleWorkerReaddressed is whether a turn of the worker after its handoff turn consumed a note that addressed it in person: a note
// from another agent or from a person whose wake reason is neither a broadcast nor a group tag, the same addressing predicate the
// silent-turn owed-work path reads (addressingNoteWhere). Such a wake reopens work a done, failed or legacy handoff had ended, so a
// worker that sits silent since is an idle stretch again even though it handed off once.
func (tx *Tx) idleWorkerReaddressed(agentID, handoffTurnID string) (bool, error) {
	var readdressed bool
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM turn_note tn JOIN note n ON n.id=tn.note_id
		JOIN message m ON m.id=n.message_id JOIN turn t ON t.id=tn.turn_id
		WHERE t.agent_id=? AND t.id>? AND `+addressingNoteWhere+` AND n.agent_id=?)`, agentID, handoffTurnID, agentID, agentID).Scan(&readdressed)
	return readdressed, err
}

// workerIdleManager is whoever manages the worker: whoever assigned the
// work its settled turn was doing, when the assignment's evidence is fresh
// (the one unambiguous author of the assignment notes that turn consumed,
// through assignedIdleManager), else its durable owner (assigner_agent_id)
// while that owner is an active healthy manager able to lead or spawn,
// otherwise an active healthy project lead, through resolveDurableManagerOwner.
// An agent a person spawned has no durable owner and no idle notice is raised
// for it unless a fresh assignment names its assigner. Healthy means not in an
// error state: observed is not stopped or lost (the schema's observed values
// are idle, in_turn, interrupting, stopped, lost — a manager mid-turn
// (in_turn, interrupting) still gets the notice, its note queues behind its
// turn), plus not recovery-blocked and not revoked. The same rule
// workerRecoveryLead applies, without its settings gate: the idle notice has
// its own interval and no off switch.
func (tx *Tx) workerIdleManager(workerID, projectID, turnID string) (string, error) {
	return tx.assignedIdleManager(projectID, workerID, turnID)
}

// idleNoticeRoom is the room an idle-worker notice reaches its manager in: the worker's room when the manager is seated there, else the
// manager's home room while it is an open room of the project the manager is seated in, else the manager's oldest open seat in the project.
// Dispatch delivers a note only to a current member of its room (the note query joins room_member), so a notice stored in a room the
// manager never joined — the project home room a plain fall-back used to name — would sit unread forever, and the worker_idle_notice event
// dedupes the stretch, so the stretch would never be noticed at all. The seats it may fall back to are open and ungated ones, for the
// same reason: a note in a gated room waits for the gate, while the dedup would call the stretch noticed already. Empty when no seat
// reaches the manager.
func (tx *Tx) idleNoticeRoom(projectID, workerRoom, managerID string) (string, error) {
	var joined bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM room_member WHERE room_id=? AND member_kind='agent' AND member_id=? AND left_at IS NULL)`, workerRoom, managerID).Scan(&joined); err != nil {
		return "", err
	}
	if joined {
		return workerRoom, nil
	}
	var room string
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT r.id FROM room r
		JOIN room_member mb ON mb.room_id=r.id AND mb.member_kind='agent' AND mb.member_id=? AND mb.left_at IS NULL
		WHERE r.project_id=? AND r.lifecycle='open' AND r.gate='open' AND r.kind<>'dm'
		ORDER BY (r.id=(SELECT home_room_id FROM agent WHERE id=?)) DESC, r.created_at, r.id LIMIT 1`, managerID, projectID, managerID).Scan(&room)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return room, nil
}

// idleNoticeLead is the active lead of the project that a seat can reach, for the notice a manager with no seat of its own falls through to:
// the oldest active, healthy lead seated in an open, ungated room of the project. Empty when no such lead exists.
func (tx *Tx) idleNoticeLead(projectID, workerID string) (string, string, error) {
	var managerID, room string
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT a.id,mb.room_id FROM agent a JOIN role r ON r.id=a.role_id
		JOIN room_member mb ON mb.member_kind='agent' AND mb.member_id=a.id AND mb.left_at IS NULL
		JOIN room rr ON rr.id=mb.room_id AND rr.project_id=? AND rr.lifecycle='open' AND rr.gate='open' AND rr.kind<>'dm'
		WHERE a.project_id=? AND a.id<>? AND r.cap_is_lead=1 AND a.desired='active' AND a.recovery_block=0 AND a.revoked_at IS NULL
		AND a.observed NOT IN ('stopped','lost')
		ORDER BY a.created_at,a.id,mb.room_id LIMIT 1`, projectID, projectID, workerID).Scan(&managerID, &room)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	return managerID, room, nil
}
