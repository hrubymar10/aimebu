package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/appconfig"
)

const (
	defaultCompactionLoopLimit         = 3
	defaultCompactionLoopWindowMinutes = 10
	compactionLoopReason               = "compaction_loop"
)

// compactionLoopSettings returns the guard's limit and window. Non-positive or unparsable values fall back to the documented
// defaults so a bad setting cannot silently disable the guard.
func compactionLoopSettings() (int, time.Duration) {
	limit := defaultCompactionLoopLimit
	if value := appconfig.Lookup("AIMEBU_COMPACTION_LOOP_LIMIT"); value != "" {
		if parsed, err := strconv.Atoi(value); err == nil && parsed > 0 {
			limit = parsed
		}
	}
	minutes := defaultCompactionLoopWindowMinutes
	if value := appconfig.Lookup("AIMEBU_COMPACTION_LOOP_WINDOW_MINUTES"); value != "" {
		if parsed, err := strconv.Atoi(value); err == nil && parsed > 0 {
			minutes = parsed
		}
	}
	return limit, time.Duration(minutes) * time.Minute
}

// CompactionGuardOutcome is what the server needs after a compaction event's transaction committed. A tripped guard records the
// pause, recovery item and interrupt request atomically; sending the interrupt happens afterwards on the server.
type CompactionGuardOutcome struct {
	Tripped           bool
	RecoveryItemID    string
	ProjectID         string
	RoomID            string
	AgentID           string
	Interrupt         *TurnInterruptTarget
	NoInterruptReason string
}

// OpenProgressCapabilityEpoch resolves the progress epoch for a supervisor hello. A capable reconnect of the same journal keeps
// its epoch; a newly capable machine or a changed journal opens a new epoch; an incapable hello records incapability and gets
// epoch 0. A connection that is not the machine's current journal owner gets epoch 0 and changes nothing.
func (s *Store) OpenProgressCapabilityEpoch(ctx context.Context, machineID, journalID string, capable bool) (int64, error) {
	if machineID == "" || journalID == "" {
		return 0, errors.New("machine and journal are required")
	}
	var epoch int64
	err := s.Tx(ctx, func(tx *Tx) error {
		var storedEpoch int64
		var storedCapable int
		var storedJournal string
		err := tx.tx.QueryRowContext(tx.ctx, `SELECT progress_epoch,progress_capable,progress_journal_id FROM machine WHERE id=?`, machineID).
			Scan(&storedEpoch, &storedCapable, &storedJournal)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if !capable {
			_, err = tx.Exec(`UPDATE machine SET progress_capable=0,progress_journal_id=? WHERE id=?`, journalID, machineID)
			epoch = 0
			return err
		}
		if storedCapable == 1 && storedJournal == journalID && storedEpoch > 0 {
			epoch = storedEpoch
			return nil
		}
		epoch = storedEpoch + 1
		_, err = tx.Exec(`UPDATE machine SET progress_epoch=?,progress_capable=1,progress_journal_id=? WHERE id=?`, epoch, journalID, machineID)
		return err
	})
	return epoch, err
}

// evaluateCompactionLoop runs the compaction-loop guard inside the transaction that recorded the triggering automatic compaction.
func (tx *Tx) evaluateCompactionLoop(turnID, agentID, projectID, roomID string, triggeringEpoch int64) (CompactionGuardOutcome, error) {
	var outcome CompactionGuardOutcome
	if triggeringEpoch <= 0 {
		return outcome, nil
	}
	var payload string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COALESCE(payload_json,'') FROM event
		WHERE turn_id=? AND agent_id=? AND kind='agent_context_compacted' ORDER BY seq DESC LIMIT 1`, turnID, agentID).Scan(&payload); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return outcome, nil
		}
		return outcome, err
	}
	var fields map[string]any
	if err := json.Unmarshal([]byte(payload), &fields); err != nil {
		return outcome, err
	}
	if trigger, _ := fields["trigger"].(string); trigger != "auto" {
		return outcome, nil
	}
	eventEpoch := int64(0)
	switch value := fields["progress_epoch"].(type) {
	case float64:
		eventEpoch = int64(value)
	case int64:
		eventEpoch = value
	case string:
		eventEpoch, _ = strconv.ParseInt(value, 10, 64)
	}
	if eventEpoch != triggeringEpoch {
		return outcome, nil
	}
	var machineID string
	var persistedEpoch int64
	var desired string
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT COALESCE(a.machine_id,''),COALESCE(m.progress_epoch,0),a.desired
		FROM agent a LEFT JOIN machine m ON m.id=a.machine_id WHERE a.id=?`, agentID).Scan(&machineID, &persistedEpoch, &desired)
	if errors.Is(err, sql.ErrNoRows) {
		return outcome, nil
	}
	if err != nil {
		return outcome, err
	}
	// The triggering connection's epoch must still be the machine's persisted current epoch: a retiring old-journal connection
	// cannot evaluate a stale epoch after a newer capability epoch started.
	if machineID == "" || persistedEpoch != triggeringEpoch {
		return outcome, nil
	}
	var migrating bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM team_flow_migration_agent ma JOIN team_flow_migration m ON m.id=ma.migration_id
		WHERE ma.agent_id=? AND m.state IN ('draining','applying'))`, agentID).Scan(&migrating); err != nil {
		return outcome, err
	}
	if migrating {
		return outcome, nil
	}
	limit, window := compactionLoopSettings()
	var resetSeq int64
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COALESCE(MAX(seq),0) FROM event WHERE agent_id=? AND kind='agent_compaction_loop_reset'`, agentID).Scan(&resetSeq); err != nil {
		return outcome, err
	}
	now := time.Now().UTC()
	cutoff := now.Add(-window).Format(timestampLayout)
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT seq,created_at FROM event
		WHERE agent_id=? AND kind='agent_context_compacted' AND seq>? AND created_at>=?
		AND COALESCE(json_extract(payload_json,'$.trigger'),'auto')='auto'
		AND CAST(COALESCE(json_extract(payload_json,'$.progress_epoch'),'0') AS INTEGER)=?
		ORDER BY seq DESC LIMIT ?`, agentID, resetSeq, cutoff, triggeringEpoch, limit)
	if err != nil {
		return outcome, err
	}
	type stamp struct {
		seq int64
		at  string
	}
	var newestFirst []stamp
	for rows.Next() {
		var item stamp
		if err := rows.Scan(&item.seq, &item.at); err != nil {
			rows.Close()
			return outcome, err
		}
		newestFirst = append(newestFirst, item)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return outcome, err
	}
	if len(newestFirst) < limit {
		return outcome, nil
	}
	// The query is newest-first; reverse it to chronological order for the gap checks.
	compactions := make([]stamp, len(newestFirst))
	for i := range newestFirst {
		compactions[len(newestFirst)-1-i] = newestFirst[i]
	}
	oldest, newest := compactions[0], compactions[len(compactions)-1]
	oldestAt, errOld := time.Parse(timestampLayout, oldest.at)
	newestAt, errNew := time.Parse(timestampLayout, newest.at)
	if errOld == nil && errNew == nil && newestAt.Sub(oldestAt) > window {
		return outcome, nil
	}
	for i := 0; i+1 < len(compactions); i++ {
		var progress bool
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM event p
			WHERE p.seq>? AND p.seq<? AND (
				(p.kind='answer_committed' AND p.agent_id=?)
				OR (p.kind='message_created' AND COALESCE(json_extract(p.payload_json,'$.author_kind'),'')='agent'
					AND COALESCE(json_extract(p.payload_json,'$.author_id'),'')=?)
				OR (p.kind='command_finished' AND p.agent_id=? AND COALESCE(json_extract(p.payload_json,'$.completed'),'')='true')
				OR (p.kind='supervisor_activity' AND p.agent_id=? AND CAST(COALESCE(json_extract(p.payload_json,'$.tools_done'),'0') AS INTEGER)>0)
			))`, compactions[i].seq, compactions[i+1].seq, agentID, agentID, agentID, agentID).Scan(&progress); err != nil {
			return outcome, err
		}
		if progress {
			return outcome, nil
		}
	}

	var openRecovery string
	err = tx.tx.QueryRowContext(tx.ctx, `SELECT id FROM inbox_item WHERE agent_id=? AND kind='recovery' AND state='open' LIMIT 1`, agentID).Scan(&openRecovery)
	if err == nil {
		return outcome, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return outcome, err
	}

	// Inspect the triggering turn before touching the agent.
	var turnExec, turnMode string
	var handoff bool
	turnExists := true
	err = tx.tx.QueryRowContext(tx.ctx, `SELECT t.exec,t.mode,EXISTS(SELECT 1 FROM switch_handoff_turn ht WHERE ht.turn_id=t.id)
		FROM turn t WHERE t.id=? AND t.agent_id=?`, turnID, agentID).Scan(&turnExec, &turnMode, &handoff)
	if errors.Is(err, sql.ErrNoRows) {
		turnExists = false
	} else if err != nil {
		return outcome, err
	}
	turnRunning := turnExists && turnExec == "running"
	if desired != "active" {
		reason := "agent_not_active"
		if !turnRunning {
			reason = "turn_not_running"
		}
		_, err := tx.AppendEvent(Event{Kind: "agent_compaction_loop_reset", ProjectID: projectID, RoomID: roomID, AgentID: agentID,
			PayloadJSON: payloadJSON(map[string]string{"reason": reason})})
		return outcome, err
	}

	outcome.Tripped = true
	outcome.ProjectID = projectID
	outcome.RoomID = roomID
	outcome.AgentID = agentID
	if turnRunning && turnMode == "normal" && !handoff {
		target, interruptErr := tx.requestTurnInterrupt(TurnInterruptRequest{
			TurnID: turnID, ActorKind: "system", ActorID: "system", Purpose: compactionLoopReason,
			Disposition: TurnInterruptRequeue, Yield: true,
		})
		if interruptErr == nil {
			outcome.Interrupt = &target
		} else if !errors.Is(interruptErr, ErrInvalidTransition) {
			return CompactionGuardOutcome{}, interruptErr
		}
	}
	if outcome.Interrupt == nil {
		if !turnRunning {
			outcome.NoInterruptReason = "turn_not_running"
		} else {
			outcome.NoInterruptReason = "non_interruptible"
		}
	}

	if _, err := tx.Exec(`UPDATE agent SET desired='not_accepting',desired_rev=desired_rev+1 WHERE id=? AND desired='active'`, agentID); err != nil {
		return CompactionGuardOutcome{}, err
	}
	id, err := newID("inb")
	if err != nil {
		return CompactionGuardOutcome{}, err
	}
	outcome.RecoveryItemID = id
	text := fmt.Sprintf("Agent paused after %d automatic compactions in %d minutes without progress (compaction loop). resolve_recovery with choice \"continue\" resets the guard and makes it active again; \"abandon\" aborts its queued notes in this room created at or before the pause.",
		limit, int(window.Minutes()))
	switch outcome.NoInterruptReason {
	case "turn_not_running":
		text += " The triggering turn is no longer running, so it was not interrupted; queued notes stay queued and no stop was sent."
	case "non_interruptible":
		text += " The current turn cannot be interrupted and will run to its end; queued notes stay queued and no stop was sent."
	}
	optionsBytes, err := json.Marshal(inboxAsk{Text: text, Options: []string{"Continue", "Abandon"}, Phase: compactionLoopReason})
	if err != nil {
		return CompactionGuardOutcome{}, err
	}
	if _, err := tx.Exec(`INSERT INTO inbox_item(id,project_id,room_id,agent_id,requester_kind,requester_id,kind,options_json,created_at) VALUES (?,?,?,?,'agent',?,'recovery',?,?)`,
		id, projectID, roomID, agentID, agentID, string(optionsBytes), timestamp()); err != nil {
		return CompactionGuardOutcome{}, err
	}
	if _, err := tx.AppendEvent(Event{Kind: "inbox_item_created", ProjectID: projectID, RoomID: roomID, AgentID: agentID,
		PayloadJSON: payloadJSON(map[string]string{"inbox_item_id": id, "kind": "recovery", "reason": compactionLoopReason})}); err != nil {
		return CompactionGuardOutcome{}, err
	}
	if _, err := tx.AppendEvent(Event{Kind: "agent_compaction_loop", ProjectID: projectID, RoomID: roomID, AgentID: agentID,
		PayloadJSON: payloadJSON(map[string]string{"inbox_item_id": id})}); err != nil {
		return CompactionGuardOutcome{}, err
	}
	if _, err := tx.InsertMessage(Message{RoomID: roomID, AuthorKind: "system", AuthorID: "system",
		Body: "Agent paused after repeated automatic compactions without progress (compaction loop); review its queued work.", OnlyTargets: []string{}}); err != nil {
		return CompactionGuardOutcome{}, err
	}
	var roomKind string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT kind FROM room WHERE id=?`, roomID).Scan(&roomKind); err != nil {
		return CompactionGuardOutcome{}, err
	}
	if roomKind != "home" {
		if _, err := tx.handRecoveryToLead(id, projectID, roomID, agentID, "", compactionLoopReason, "", false); err != nil {
			return CompactionGuardOutcome{}, err
		}
	}
	return outcome, nil
}

// UpdateCompactionLoopRecovery appends an outcome sentence to the open compaction-loop recovery item and, when it was already
// handed to a manager, notifies that manager. It is a no-op once the item is no longer open.
func (s *Store) UpdateCompactionLoopRecovery(ctx context.Context, itemID, addition string) error {
	if itemID == "" || addition == "" {
		return nil
	}
	return s.Tx(ctx, func(tx *Tx) error {
		var projectID, roomID, agentID, options, state string
		err := tx.tx.QueryRowContext(tx.ctx, `SELECT project_id,room_id,COALESCE(agent_id,''),COALESCE(options_json,''),state FROM inbox_item WHERE id=?`, itemID).
			Scan(&projectID, &roomID, &agentID, &options, &state)
		if errors.Is(err, sql.ErrNoRows) || state != "open" {
			return nil
		}
		if err != nil {
			return err
		}
		var ask inboxAsk
		if options != "" {
			if err := json.Unmarshal([]byte(options), &ask); err != nil {
				return err
			}
		}
		if !strings.Contains(ask.Text, addition) {
			if ask.Text != "" {
				ask.Text += " "
			}
			ask.Text += addition
		} else {
			return nil
		}
		encoded, err := json.Marshal(ask)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE inbox_item SET options_json=?,rev=rev+1 WHERE id=? AND state='open'`, string(encoded), itemID); err != nil {
			return err
		}
		if _, err := tx.AppendEvent(Event{Kind: "inbox_item_updated", ProjectID: projectID, RoomID: roomID, AgentID: agentID,
			PayloadJSON: payloadJSON(map[string]string{"inbox_item_id": itemID, "outcome": addition})}); err != nil {
			return err
		}
		var leadID sql.NullString
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT recovery_lead_id FROM inbox_item WHERE id=?`, itemID).Scan(&leadID); err != nil {
			return err
		}
		if leadID.Valid && leadID.String != "" {
			leadRoom, err := tx.leadRoomFor(projectID, roomID, leadID.String)
			if err != nil {
				return err
			}
			if leadRoom != "" {
				message, err := tx.InsertMessage(Message{RoomID: leadRoom, AuthorKind: "system", AuthorID: "system",
					Body: fmt.Sprintf("Compaction-loop recovery @%s in room #%s update: %s Item ID: %s.", agentID, roomID, addition, itemID), OnlyTargets: []string{}})
				if err != nil {
					return err
				}
				if _, err := tx.InsertNote(Note{AgentID: leadID.String, MessageID: message.ID, RoomID: leadRoom, WakeReason: "worker_recovery"}); err != nil {
					return err
				}
			}
		}
		return nil
	})
}
