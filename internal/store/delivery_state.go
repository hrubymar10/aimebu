package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

var ErrStaleGeneration = errors.New("stale_generation")

// ErrAlreadyTerminal is a process exit the server refuses because the turn is already terminal in the OTHER state (the journal says
// `exited`, the server says `killed`, or the reverse): the turn cannot change any more, so the supervisor's journal may settle the exit
// instead of resending it forever. Every other out-of-order transition stays ErrInvalidTransition, which does not say the turn is over.
var ErrAlreadyTerminal = errors.New("already_terminal")
var ErrStaleRev = errors.New("stale_rev")
var ErrAgentNotActive = errors.New("agent_not_active")
var ErrNotMember = errors.New("not_member")

type Admission struct {
	TurnID, AgentID, MachineID string
	Generation                 int
	DesiredRev                 int64
	NoteIDs                    []string
	// HandoffOutcomeRequired is the dispatching supervisor's supports_handoff_outcome. It is recorded on the turn, and the turn's answer
	// is judged by it (AnswerInput), whichever connection later delivers that answer.
	HandoffOutcomeRequired bool
	// SupportsEffort is the dispatching supervisor's supports_effort. A supervisor without it ignores Delivery.Agent.Effort (an unknown
	// JSON field to it), so the server records no effort selection on the turn: the launch uses the harness's own effort and the turn's
	// columns stay unknown, never a launch_explicit the launch did not make.
	SupportsEffort bool
	// JournalID is the supervisor instance the turn is sent to: it owns the turn until the turn ends. Empty takes the machine's last
	// accepted journal.
	JournalID string
	// NativeSessionHandle is the handle the delivery carried: recorded on the
	// turn's turn_dispatch_requested event, so a recreated turn's fresh
	// native_session_started report (the harness recreated the session it was
	// delivered) can be checked against what this turn actually received. Empty
	// from an older server build, whose reports then cannot replace a handle.
	NativeSessionHandle string
}

// dispatchRequestedPayload builds the turn_dispatch_requested event's payload.
// The native session handle the delivery carried rides beside the turn id: a
// recreated turn's fresh native_session_started report may replace the stored
// handle only when it names the handle this turn was delivered. A delivery
// without a stored session, or an older server build, records no key — the
// store then treats the delivered handle as unknown and refuses a replacement.
func dispatchRequestedPayload(turnID, nativeSessionHandle string) string {
	fields := map[string]string{"turn_id": turnID}
	if nativeSessionHandle != "" {
		fields["native_session_handle"] = nativeSessionHandle
	}
	return payloadJSON(fields)
}

func (s *Store) AdmitTurn(ctx context.Context, input Admission) error {
	return s.Tx(ctx, func(tx *Tx) error {
		var machineID, projectID, desired, observed, tool, variant string
		var generation int
		var desiredRev int64
		var blocked, revoked bool
		err := tx.tx.QueryRowContext(tx.ctx, `SELECT machine_id,project_id,desired,observed,tool,variant,generation,desired_rev,recovery_block,revoked_at IS NOT NULL FROM agent WHERE id=?`, input.AgentID).Scan(&machineID, &projectID, &desired, &observed, &tool, &variant, &generation, &desiredRev, &blocked, &revoked)
		if err != nil {
			return err
		}
		if machineID != input.MachineID || revoked {
			return ErrForbidden
		}
		var approved, machineRevoked, onHost bool
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT approved,revoked_at IS NOT NULL,is_host=1 FROM machine WHERE id=?`, machineID).Scan(&approved, &machineRevoked, &onHost); err != nil {
			return err
		}
		if !approved || machineRevoked {
			return ErrForbidden
		}
		var switchGate string
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COALESCE((SELECT gate FROM dispatch_switch_gate WHERE machine_id=? AND tool=?),'open')`, machineID, tool).Scan(&switchGate); err != nil {
			return err
		}
		if switchGate != "open" {
			return ErrAgentNotActive
		}
		if generation != input.Generation {
			return ErrStaleGeneration
		}
		if desiredRev != input.DesiredRev {
			return ErrStaleRev
		}
		var switchPending bool
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM agent_switch WHERE agent_id=? AND state IN ('starting','failed'))`, input.AgentID).Scan(&switchPending); err != nil {
			return err
		}
		if switchPending {
			return ErrAgentNotActive
		}
		var turnAgent, roomID, exec, mode string
		var parentID sql.NullString
		var turnGeneration int
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT agent_id,generation,room_id,exec,mode,parent_turn_id FROM turn WHERE id=?`, input.TurnID).Scan(&turnAgent, &turnGeneration, &roomID, &exec, &mode, &parentID); err != nil {
			return err
		}
		if desired != "active" || (blocked && mode == "normal") || (observed != "idle" && (mode != "correction" || observed != "in_turn")) {
			return ErrAgentNotActive
		}
		if mode == "correction" {
			if !parentID.Valid {
				return ErrInvalidTransition
			}
			var parentExec, parentSettle, resultJSON string
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT t.exec,t.settle,r.result_json FROM turn t JOIN receipt r ON r.turn_id=t.id AND r.answer_rev=0 WHERE t.id=?`, parentID.String).Scan(&parentExec, &parentSettle, &resultJSON); err != nil {
				return err
			}
			var parentReceipt AnswerReceipt
			if err := json.Unmarshal([]byte(resultJSON), &parentReceipt); err != nil {
				return err
			}
			if (parentExec != "exited" && parentExec != "killed") || parentSettle != "pending" || parentReceipt.Result != "correction_requested" {
				return ErrInvalidTransition
			}
		}
		if turnAgent != input.AgentID || turnGeneration != generation {
			return ErrScopeMismatch
		}
		if exec != "pending" {
			return ErrInvalidTransition
		}
		var other int
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM turn WHERE agent_id=? AND id<>? AND exec IN ('pending','running')`, input.AgentID, input.TurnID).Scan(&other); err != nil {
			return err
		}
		if other != 0 {
			return ErrAgentNotActive
		}
		if mode == "normal" {
			var unsettled int
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM turn WHERE agent_id=? AND id<>? AND settle='pending'`, input.AgentID, input.TurnID).Scan(&unsettled); err != nil {
				return err
			}
			if unsettled != 0 {
				return ErrAgentNotActive
			}
		}
		var roomProject, lifecycle, roomGate, projectGate string
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT r.project_id,r.lifecycle,r.gate,p.gate FROM room r JOIN project p ON p.id=? WHERE r.id=?`, projectID, roomID).Scan(&roomProject, &lifecycle, &roomGate, &projectGate); err != nil {
			return err
		}
		// The pause that counts is the agent's own project's, not the room's: in an agent-to-agent chat they differ.
		if !roomServesAgent(roomProject, projectID) {
			return ErrScopeMismatch
		}
		if lifecycle != "open" || roomGate != "open" || projectGate != "open" {
			return ErrAgentNotActive
		}
		var membership int
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM room_member WHERE room_id=? AND member_kind='agent' AND member_id=? AND left_at IS NULL`, roomID, input.AgentID).Scan(&membership); err != nil {
			return err
		}
		if membership != 1 {
			return ErrNotMember
		}
		rows, err := tx.tx.QueryContext(tx.ctx, `SELECT n.id,n.state FROM turn_note tn JOIN note n ON n.id=tn.note_id WHERE tn.turn_id=?`, input.TurnID)
		if err != nil {
			return err
		}
		state := map[string]string{}
		for rows.Next() {
			var id, value string
			if err := rows.Scan(&id, &value); err != nil {
				rows.Close()
				return err
			}
			state[id] = value
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		// A dedicated handoff carries its request as a synthetic delivery note.
		// It has no note row and must not be counted as a queued source note.
		noteIDs := input.NoteIDs
		var handoff bool
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM switch_handoff_turn WHERE turn_id=?)`, input.TurnID).Scan(&handoff); err != nil {
			return err
		}
		if handoff {
			noteIDs = nil
			for _, id := range input.NoteIDs {
				if id != "handoff:"+input.TurnID {
					noteIDs = append(noteIDs, id)
				}
			}
		}
		if len(state) != len(noteIDs) {
			return ErrScopeMismatch
		}
		seen := map[string]bool{}
		for _, id := range noteIDs {
			if seen[id] || state[id] != "queued" {
				return ErrInvalidTransition
			}
			seen[id] = true
		}
		policy, err := tx.snapshotTurnPolicy(projectID, machineID, tool, variant)
		if err != nil {
			return err
		}
		if mode == "diagnostic" {
			var checked TurnPolicy
			if err := json.Unmarshal([]byte(policy), &checked); err != nil || !checked.Capabilities.ReadonlyVerified {
				return ErrAgentNotActive
			}
		}
		if _, err := tx.Exec(`UPDATE turn SET policy_json=? WHERE id=? AND policy_json IS NULL`, policy, input.TurnID); err != nil {
			return err
		}
		// The login the turn starts on: a provider limit it meets belongs to this login, not to one a switch installs while it runs.
		if onHost {
			if _, err := tx.Exec(`UPDATE turn SET login=? WHERE id=?`, nullable(s.HostLogin(tool)), input.TurnID); err != nil {
				return err
			}
		}
		// Set on every dispatch, so a turn sent again takes the flag of the supervisor it is sent to now.
		if _, err := tx.Exec(`UPDATE turn SET handoff_outcome_required=? WHERE id=?`, input.HandoffOutcomeRequired, input.TurnID); err != nil {
			return err
		}
		if input.SupportsEffort {
			var preference sql.NullString
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT effort_preference FROM agent WHERE id=?`, input.AgentID).Scan(&preference); err != nil {
				return err
			}
			// A nil pointer on a NULL column; a level the harness does not take is refused at the launch, not here.
			if preference.Valid {
				if err := tx.recordTurnEffortSelection(input.TurnID, tool, &preference.String); err != nil {
					return err
				}
			}
		} else {
			// A supervisor without supports_effort ignores Delivery.Agent.Effort (it reads it as an unknown JSON field), so any
			// selection an earlier dispatch of this turn recorded is not what the launch will make: the columns go back to unknown.
			if _, err := tx.Exec(`UPDATE turn SET effort_effective=NULL,effort_source='unknown',effort_provider_value=NULL WHERE id=? AND exec='pending'`, input.TurnID); err != nil {
				return err
			}
		}
		owner := input.JournalID
		if owner == "" {
			var accepted sql.NullString
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT journal_id FROM machine WHERE id=?`, machineID).Scan(&accepted); err != nil {
				return err
			}
			owner = accepted.String
		}
		// Set on every dispatch like the flag above: a turn sent again belongs to the instance it is sent to now.
		if _, err := tx.Exec(`UPDATE turn SET journal_id=? WHERE id=?`, nullable(owner), input.TurnID); err != nil {
			return err
		}
		_, err = tx.AppendEvent(Event{Kind: "turn_dispatch_requested", ProjectID: projectID, RoomID: roomID, AgentID: input.AgentID, TurnID: input.TurnID,
			PayloadJSON: dispatchRequestedPayload(input.TurnID, input.NativeSessionHandle)})
		return err
	})
}

func (s *Store) AckTurn(ctx context.Context, turnID, agentID string, generation int, level string) error {
	return s.AckTurnWithStart(ctx, turnID, agentID, generation, level, "")
}

func (s *Store) AckTurnWithStart(ctx context.Context, turnID, agentID string, generation int, level, conversationStart string) error {
	return s.Tx(ctx, func(tx *Tx) error {
		var projectID, roomID, turnAgent, exec, observed string
		var turnGeneration int
		err := tx.tx.QueryRowContext(tx.ctx, `SELECT a.project_id,t.room_id,t.agent_id,t.generation,t.exec,a.observed FROM turn t JOIN agent a ON a.id=t.agent_id WHERE t.id=?`, turnID).Scan(&projectID, &roomID, &turnAgent, &turnGeneration, &exec, &observed)
		if err != nil {
			return err
		}
		if turnAgent != agentID || turnGeneration != generation {
			return ErrStaleGeneration
		}
		if level != "persisted" && level != "accepted" {
			return fmt.Errorf("unknown ack level %q", level)
		}
		if exec != "pending" && exec != "running" {
			return nil
		}
		if level == "accepted" && exec == "pending" {
			if err := TurnExecTransitions.Transition(exec, "running"); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE turn SET exec='running',started_at=? WHERE id=?`, timestamp(), turnID); err != nil {
				return err
			}
			if observed == "idle" {
				if err := AgentObservedTransitions.Transition("idle", "in_turn"); err != nil {
					return err
				}
				if _, err := tx.Exec(`UPDATE agent SET observed='in_turn' WHERE id=?`, agentID); err != nil {
					return err
				}
			}
			if err := tx.evaluateUsageFor(roomID, projectID); err != nil {
				return err
			}
		}
		rows, err := tx.tx.QueryContext(tx.ctx, `SELECT n.id,n.state FROM turn_note tn JOIN note n ON n.id=tn.note_id WHERE tn.turn_id=?`, turnID)
		if err != nil {
			return err
		}
		type noteState struct{ id, state string }
		notes := []noteState{}
		for rows.Next() {
			var note noteState
			if err := rows.Scan(&note.id, &note.state); err != nil {
				rows.Close()
				return err
			}
			notes = append(notes, note)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		for _, note := range notes {
			target := "dispatched"
			if level == "accepted" {
				target = "in_turn"
			}
			if level == "persisted" && note.state == "in_turn" {
				continue
			}
			if note.state == target {
				continue
			}
			if note.state == "queued" && target == "in_turn" {
				if err := NoteTransitions.Transition("queued", "dispatched"); err != nil {
					return err
				}
				note.state = "dispatched"
			}
			if err := NoteTransitions.Transition(note.state, target); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE note SET state=? WHERE id=?`, target, note.id); err != nil {
				return err
			}
		}
		payload := map[string]string{"turn_id": turnID}
		if level == "accepted" {
			status := ""
			switch conversationStart {
			case "written", "failed", "unavailable":
				status = conversationStart
			default:
				var prior string
				if err := tx.tx.QueryRowContext(tx.ctx, `SELECT payload_json FROM event WHERE turn_id=? AND kind='turn_ack_accepted' ORDER BY seq DESC LIMIT 1`, turnID).Scan(&prior); err == nil {
					var values map[string]string
					if json.Unmarshal([]byte(prior), &values) == nil {
						switch values["conversation_start"] {
						case "written", "failed", "unavailable":
							status = values["conversation_start"]
						}
					}
				} else if !errors.Is(err, sql.ErrNoRows) {
					return err
				}
			}
			if status != "" {
				payload["conversation_start"] = status
			}
		}
		_, err = tx.AppendEvent(Event{Kind: "turn_ack_" + level, ProjectID: projectID, RoomID: roomID, AgentID: agentID, TurnID: turnID, PayloadJSON: payloadJSON(payload)})
		return err
	})
}

func (s *Store) TurnConversationStartStatus(ctx context.Context, turnID string) (string, error) {
	var payload string
	err := s.db.QueryRowContext(ctx, `SELECT payload_json FROM event WHERE turn_id=? AND kind='turn_ack_accepted' ORDER BY seq DESC LIMIT 1`, turnID).Scan(&payload)
	if errors.Is(err, sql.ErrNoRows) {
		return "unknown", nil
	}
	if err != nil {
		return "", err
	}
	var values map[string]string
	if json.Unmarshal([]byte(payload), &values) != nil {
		return "unknown", nil
	}
	switch values["conversation_start"] {
	case "written", "failed", "unavailable":
		return values["conversation_start"], nil
	}
	return "unknown", nil
}

type HeldAnswer struct {
	TurnID     string
	AgentID    string
	Generation int
	AnswerRev  int
	Digest     string
	Candidate  []byte
	Reason     string
}

type DeliveryState struct {
	Exec, Outcome, Settle, NoteState string
	RecoveryBlock                    bool
}

func (s *Store) DeliveryState(ctx context.Context, turnID string) (DeliveryState, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return DeliveryState{}, err
	}
	var state DeliveryState
	err := s.db.QueryRowContext(ctx, `SELECT t.exec,t.outcome,t.settle,COALESCE((SELECT n.state FROM turn_note tn JOIN note n ON n.id=tn.note_id WHERE tn.turn_id=t.id ORDER BY n.id LIMIT 1),''),a.recovery_block FROM turn t JOIN agent a ON a.id=t.agent_id WHERE t.id=?`, turnID).Scan(&state.Exec, &state.Outcome, &state.Settle, &state.NoteState, &state.RecoveryBlock)
	return state, err
}

func (s *Store) ReceiptByTurn(ctx context.Context, turnID string, answerRev int) (digest, resultJSON string, err error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return "", "", err
	}
	err = s.db.QueryRowContext(ctx, `SELECT digest,result_json FROM receipt WHERE turn_id=? AND answer_rev=?`, turnID, answerRev).Scan(&digest, &resultJSON)
	return
}

func (s *Store) HoldAnswer(ctx context.Context, answer HeldAnswer) (resultJSON string, reused bool, err error) {
	err = s.Tx(ctx, func(tx *Tx) error {
		var owner string
		var generation int
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT agent_id,generation FROM turn WHERE id=?`, answer.TurnID).Scan(&owner, &generation); err != nil {
			return err
		}
		if owner != answer.AgentID {
			return ErrForbidden
		}
		if generation != answer.Generation {
			return ErrStaleGeneration
		}
		var oldDigest string
		lookup := tx.tx.QueryRowContext(tx.ctx, `SELECT digest,result_json FROM receipt WHERE turn_id=? AND answer_rev=?`, answer.TurnID, answer.AnswerRev).Scan(&oldDigest, &resultJSON)
		if lookup == nil {
			if oldDigest != answer.Digest {
				return ErrConflict
			}
			reused = true
			return nil
		}
		if !errors.Is(lookup, sql.ErrNoRows) {
			return lookup
		}
		var projectID, roomID, agentID, exec string
		var terminal bool
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT a.project_id,t.room_id,t.agent_id,t.exec,t.terminal_event FROM turn t JOIN agent a ON a.id=t.agent_id WHERE t.id=?`, answer.TurnID).Scan(&projectID, &roomID, &agentID, &exec, &terminal); err != nil {
			return err
		}
		data, _ := json.Marshal(map[string]any{"result": "held", "held_reason": answer.Reason, "candidate_raw": string(answer.Candidate)})
		resultJSON = string(data)
		receiptID, err := newID("rcv")
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO receipt(id,turn_id,answer_rev,digest,result_json,created_at) VALUES (?,?,?,?,?,?)`, receiptID, answer.TurnID, answer.AnswerRev, answer.Digest, resultJSON, timestamp()); err != nil {
			return err
		}
		var settle string
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT settle FROM turn WHERE id=?`, answer.TurnID).Scan(&settle); err != nil {
			return err
		}
		if err := TurnSettleTransitions.Transition(settle, "settled"); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE turn SET settle='settled' WHERE id=? AND settle='pending'`, answer.TurnID); err != nil {
			return err
		}
		if terminal && (exec == "exited" || exec == "killed") {
			if err := tx.finishCompletedTurn(answer.TurnID, agentID); err != nil {
				return err
			}
		}
		_, err = tx.AppendEvent(Event{Kind: "answer_held", ProjectID: projectID, RoomID: roomID, AgentID: agentID, TurnID: answer.TurnID, PayloadJSON: payloadJSON(map[string]string{"held_reason": answer.Reason})})
		return err
	})
	return
}

func (tx *Tx) finishCompletedTurn(turnID, agentID string) error {
	var outcome string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT outcome FROM turn WHERE id=?`, turnID).Scan(&outcome); err != nil {
		return err
	}
	if outcome == "none" {
		if err := TurnOutcomeTransitions.Transition("none", "completed"); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE turn SET outcome='completed' WHERE id=?`, turnID); err != nil {
			return err
		}
	}
	_, err := tx.Exec(`UPDATE note SET state='done' WHERE id IN(SELECT note_id FROM turn_note WHERE turn_id=?) AND state='in_turn'`, turnID)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM provider_limit_retry WHERE note_id IN(SELECT note_id FROM turn_note WHERE turn_id=?)
		AND note_id IN(SELECT id FROM note WHERE state='done')`, turnID); err != nil {
		return err
	}
	var resultJSON string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT result_json FROM receipt WHERE turn_id=? AND answer_rev=0`, turnID).Scan(&resultJSON); err == nil {
		var receipt AnswerReceipt
		if err := json.Unmarshal([]byte(resultJSON), &receipt); err != nil {
			return err
		}
		if receipt.Result == "committed" {
			if _, err := tx.Exec(`DELETE FROM provider_limit_auto_retry WHERE agent_id=? AND retry_turn_id=?`, agentID, turnID); err != nil {
				return err
			}
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	_, err = tx.Exec(`UPDATE agent SET observed='idle' WHERE id=? AND observed='in_turn'
		AND NOT EXISTS(SELECT 1 FROM turn WHERE agent_id=? AND id<>? AND exec IN ('pending','running'))`, agentID, agentID, turnID)
	return err
}

func (s *Store) RecordProcess(ctx context.Context, turnID, agentID string, generation int, exitCode int, terminal, cancel bool) error {
	return s.RecordProcessInfo(ctx, turnID, agentID, generation, adapter.ExitInfo{ExitCode: exitCode, TerminalEvent: terminal, CancelIntent: cancel})
}

func (s *Store) RecordProcessInfo(ctx context.Context, turnID, agentID string, generation int, info adapter.ExitInfo) error {
	exitCode, terminal, cancel := info.ExitCode, info.TerminalEvent, info.CancelIntent
	stderr := adapter.SanitizeStderr(info.StderrTail)
	errorEvent := adapter.SanitizeStderr(info.ErrorEvent)
	workTree := adapter.SanitizeStderr(info.WorkTree)
	if len(workTree) > 200 {
		workTree = strings.ToValidUTF8(workTree[:200], "")
	}
	return s.Tx(ctx, func(tx *Tx) error {
		var projectID, roomID, turnAgent, exec, settle, tool, mode, desired string
		var turnGeneration int
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT a.project_id,t.room_id,t.agent_id,t.generation,t.exec,t.settle,a.tool,t.mode,a.desired FROM turn t JOIN agent a ON a.id=t.agent_id WHERE t.id=?`, turnID).Scan(&projectID, &roomID, &turnAgent, &turnGeneration, &exec, &settle, &tool, &mode, &desired); err != nil {
			return err
		}
		if turnAgent != agentID || turnGeneration != generation {
			return ErrStaleGeneration
		}
		target := "exited"
		if cancel {
			target = "killed"
		}
		if exec == target {
			return nil
		}
		// A resolved recovery's late exit is evidence only: the turn's own
		// override/quiescence already decided its recovery, so this report
		// must neither re-open the block nor overwrite newer observed state or
		// recovered notes. It still records the process evidence and confirms
		// quiescence for any waiting continuation.
		resolvedOrigin := false
		if exec == "lost" {
			var err error
			resolvedOrigin, err = tx.turnRecoveryResolved(turnID)
			if err != nil {
				return err
			}
		}
		if exec == "pending" {
			if err := TurnExecTransitions.Transition("pending", "running"); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE turn SET exec='running',started_at=? WHERE id=?`, timestamp(), turnID); err != nil {
				return err
			}
			if err := tx.advanceNotesToInTurn(turnID); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE agent SET observed='in_turn' WHERE id=? AND observed='idle'`, agentID); err != nil {
				return err
			}
			if err := tx.evaluateUsageFor(roomID, projectID); err != nil {
				return err
			}
			exec = "running"
		}
		// Past the pending handling above, exec is running or lost and the edge to exited or killed is allowed, so the only refusal this
		// call can produce leaves the turn already terminal in the other state: the server's answer is its own code, so a supervisor's
		// journal settles the refused exit instead of resending it forever (the invalid_transition variant of the A14-4 drain bug).
		if err := TurnExecTransitions.Transition(exec, target); err != nil {
			return fmt.Errorf("%w: turn.exec %q -> %q", ErrAlreadyTerminal, exec, target)
		}
		if _, err := tx.Exec(`UPDATE turn SET exec=?,terminal_event=?,cancel_intent=?,ended_at=? WHERE id=?`, target, terminal, cancel, timestamp(), turnID); err != nil {
			return err
		}
		if resolvedOrigin {
			payload := map[string]string{"exit_code": fmt.Sprint(exitCode)}
			if !terminal {
				payload["evidence"] = fmt.Sprintf("Process exited with code %d.", exitCode)
				if stderr != "" {
					payload["evidence"] += "\n" + stderr
				}
				if errorEvent != "" {
					payload["evidence"] += "\n" + errorEvidenceLabel(tool) + ": " + errorEvent
				}
				if adapter.ContextOverflow(errorEvent, info.ErrorSummary, stderr) {
					payload["context_overflow"] = "1"
					if workTree != "" {
						payload["work_tree"] = workTree
					}
				}
				if !cancel && mode == "normal" && DiskFullEvidence(errorEvent, stderr) {
					payload["disk_full"] = "1"
				}
				if summary := adapter.SanitizeStderr(info.ErrorSummary); summary != "" {
					payload["result_text"] = summary
					if info.DefiniteFailure {
						payload["definite_failure"] = "1"
					}
					if info.StartFailure {
						payload["start_failure"] = "1"
					}
				}
			}
			kind := "turn_process_exit"
			if info.ProcessAlive && terminal && !cancel {
				kind = "turn_finished"
				payload = map[string]string{"process": "kept"}
			}
			if _, err := tx.AppendEvent(Event{Kind: kind, ProjectID: projectID, RoomID: roomID, AgentID: agentID, TurnID: turnID, PayloadJSON: payloadJSON(payload)}); err != nil {
				return err
			}
			return tx.recordRecoveryQuiescence(turnID, "supervisor_process_exit")
		}
		resetAt, providerLimited := providerLimitEvidence(tool, stderr, errorEvent, time.Now())
		// A cap the harness carried in its evidence ends the turn as provider-limited whatever the process exit was, and whatever order the
		// exit report and the answer receipt arrive in (docs/contract.md:2016-2017 allows either): a turn that answers with a
		// receipt and exits 0 after repeated 429 "session usage limit" errors must not count as answered (the harness answered, the provider
		// refused the work behind the answer). A settled turn is rerouted at the settlement below; a pending one takes the provider-limited
		// path directly, and its receipt — arriving later — settles nothing (settleAnswerTurn returns early on an already-settled turn,
		// internal/store/answers_settle.go), so finishCompletedTurn never runs.
		answeredThroughLimit := providerLimited && mode == "normal" && !cancel
		providerLimited = providerLimited && !cancel && mode == "normal"
		// A limit-stall exit is the supervisor's watchdog doing its job (marked by the supervisor, never guessed from the evidence
		// text): the turn may simply have been long, so it is continued once on its own instead of blocking the agent behind a
		// recovery card. Only a normal turn continues; a provider limit or a lost thread is classified first, and anything that
		// cannot continue falls back to the ordinary failure path below.
		limitStall := info.LimitStall && !terminal && !cancel && mode == "normal"
		// A disk that ran out of space kills writes anywhere in the stack, so the death is classified from the failure's own text only (the
		// harness's error event or stderr tail, each sanitized above): a summary is the turn's result text too, and an agent that merely
		// talked about a full disk would be classified and refused a resume for it. The card names the cause and the room left, and no
		// automatic continuation runs, because writing anything would fail the same way until a person frees space.
		diskFull := !terminal && !cancel && mode == "normal" && !providerLimited && !limitStall &&
			DiskFullEvidence(errorEvent, stderr)
		interrupted := info.Interrupted && !limitStall && !terminal && !cancel && !providerLimited && !diskFull && mode == "normal"
		resourceExhausted := info.ResourceExhausted && !limitStall && !terminal && !cancel && !providerLimited && !diskFull && mode == "normal"
		// A cancel the supervisor reports for an agent whose desired state is already stopped is the deliberate stop working: a person,
		// the lead or the dispatcher asked the agent to stop (or its room closed, which stops its agents), and the stop killed the turn.
		// The turn is recorded as cancelled-by-stop and nothing is recovered: a genuine crash, OOM or unrequested kill (no cancel intent,
		// or a cancel while the agent is still desired active) keeps the ordinary recovery path. A turn that carries a turn interrupt
		// request keeps today's path whatever the stop did: a request whose turn then ends another way changes nothing (see turn_interrupt.go).
		var interruptRequested bool
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM event WHERE turn_id=? AND kind='turn_interrupt_requested')`, turnID).Scan(&interruptRequested); err != nil {
			return err
		}
		stoppedByStop := cancel && desired == "stopped" && !interruptRequested
		limitContinued := false
		keepAliveStopped := false
		if limitStall {
			// The stopped turn is classified from its authoritative turn row and notes before any recovery or
			// continuation: a keep-alive (empty-answer / non-work) turn is dropped silently, with neither notice
			// nor continuation, while an ordinary or scheduled turn gets the descriptor-named stop notice.
			stopped, err := tx.classifyStoppedTurn(turnID)
			if err != nil {
				return err
			}
			if stopped.Kind == stoppedTurnKeepAlive {
				keepAliveStopped = true
			} else {
				continued, err := tx.createLimitContinuation(turnID, errorEvent, workTree, stopped)
				if err != nil {
					return err
				}
				limitContinued = continued
			}
		}
		if providerLimited {
			var hasReceipt bool
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM receipt WHERE turn_id=?)`, turnID).Scan(&hasReceipt); err != nil {
				return err
			}
			providerLimited = !hasReceipt
		}
		// An answered turn whose evidence carries the provider's cap wording takes the provider-limited settlement instead of the
		// completed one: the receipt records what the harness said, but the provider refused the work behind the answer, so the notes go
		// back to the queue and the person is told the agent waits for the limit to clear.
		if answeredThroughLimit {
			var settled bool
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT settle='settled' FROM turn WHERE id=?`, turnID).Scan(&settled); err != nil {
				return err
			}
			answeredThroughLimit = settled
		}
		// The provider's uncached-tokens refusal is its own kind: it matches no cap wording, so providerLimitEvidence does not see
		// it, and a plain Retry would be refused the same way. The first refusal of a cool-down is continued once on its own (the
		// session compacted for Pi, fresh for OpenCode, see createUncachedLimitContinuation); a repeat inside the cool-down takes the
		// provider-limit gate with a reset when the cool-down ends, which lifts on its own.
		uncachedRefused := !terminal && !cancel && mode == "normal" && uncachedTokensLimitRefusal(tool, errorEvent)
		if uncachedRefused && !providerLimited {
			recent, err := tx.uncachedRefusalRecentlyContinued(agentID)
			if err != nil {
				return err
			}
			if recent {
				providerLimited = true
				resetAt = tx.store.uncachedLimitClock().Add(uncachedLimitWindow).Format(timestampLayout)
			}
		}
		// Pi can recreate a missing session and still finish the turn. Its adapter
		// reports that separately from stderr, which is stripped for fresh turns.
		// OpenCode joins it with the session-directory evidence: the delivery named
		// the directory the session was started in, and a resumed turn whose stored
		// directory was gone started fresh (docs/adapter.md, the OpenCode native
		// adapter). OpenCode's evidence survives a killed or cancelled turn, whose
		// exit frame still carries it: the evidence-only form below feeds the
		// session reset and its room notice, while the continuation form keeps the
		// no-cancel rule, so a cancelled turn is never also continued. Pi keeps the
		// no-cancel rule on both forms: its adapter reports the warning on every
		// resumed turn it could not finish, a cancelled or killed one included, so
		// the evidence-only form is OpenCode's alone.
		sessionRecreated := info.SessionRecreated && (tool == "pi" || tool == "opencode") && mode == "normal" && !cancel
		// The evidence-only form drops the no-cancel rule for OpenCode: a turn that was
		// killed, stalled or stopped while it ran still says whether the session it was
		// given was lost, and that evidence feeds the reset and its notice without
		// touching how the turn itself settles.
		recreatedEvidence := info.SessionRecreated && tool == "opencode" && mode == "normal"
		threadMissing := !providerLimited && !terminal && !cancel && mode == "normal" && nativeSessionMissingEvidence(tool, stderr, errorEvent)
		if threadMissing || sessionRecreated || recreatedEvidence {
			var started sql.NullString
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT s.native_session_started_at FROM turn t JOIN session s ON s.id=t.session_id WHERE t.id=?`, turnID).Scan(&started); err != nil {
				return err
			}
			var hasReceipt bool
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM receipt WHERE turn_id=?)`, turnID).Scan(&hasReceipt); err != nil {
				return err
			}
			// A turn that opened its own thread and then lost it is not a stale
			// handle; resetting again would loop, so it takes ordinary recovery.
			var ownThread bool
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM event WHERE turn_id=? AND kind='native_session_started')`, turnID).Scan(&ownThread); err != nil {
				return err
			}
			threadMissing = threadMissing && started.Valid && !hasReceipt && !ownThread
			// The ownThread guard has no work on OpenCode's marker: it is set only for a turn that was
			// delivered a stored session — a turn that started fresh never carries it — and the reset
			// clears the handle, so nothing can mark again. A downgraded turn that reported its fresh
			// session still resets and posts its notice.
			recreated := started.Valid && (tool == "opencode" || !ownThread)
			sessionRecreated = sessionRecreated && recreated
			recreatedEvidence = recreatedEvidence && recreated
		}
		threadMissing = threadMissing || (sessionRecreated && !terminal && !providerLimited)
		if recreatedEvidence && !terminal && !threadMissing {
			// A killed, stalled or stopped turn whose exit still says the session it was given was
			// lost: the handle is forgotten and the notice posted, and the turn settles below the
			// way it died.
			if err := tx.resetNativeSessionState(turnID, agentID, projectID, roomID, nativeSessionMissingReason(tool), true); err != nil {
				return err
			}
		}
		// An interrupted turn (the harness process was cut off and said nothing about why) is continued once too, unless the evidence
		// shows a lost thread, which has its own handling; a repeat falls back to the ordinary recovery card.
		// An interrupt the server asked for (a turn_interrupt_requested event on the turn) says itself what becomes of the turn: continued
		// outside the chain's allowance, or its notes put back in the queue with no turn made for them.
		requeued := false
		if interrupted && !threadMissing {
			disposition, err := tx.turnInterruptDisposition(turnID)
			if err != nil {
				return err
			}
			switch disposition {
			case TurnInterruptRequeue:
				requeued = true
			case TurnInterruptContinue:
				limitContinued, err = tx.createRequestedContinuation(turnID, errorEvent, exitCode)
			default:
				limitContinued, err = tx.createInterruptedContinuation(turnID, errorEvent, exitCode)
			}
			if err != nil {
				return err
			}
		}
		if resourceExhausted && !threadMissing {
			var err error
			detail := errorEvent
			if detail == "" {
				detail = stderr
			}
			if detail == "" {
				detail = adapter.SanitizeStderr(info.ErrorSummary)
			}
			if len(detail) > 200 {
				detail = strings.ToValidUTF8(detail[:200], "")
			}
			if info.ResourceNeverStarted {
				limitContinued, err = tx.createResourceRetry(turnID, detail, exitCode)
			} else {
				limitContinued, err = tx.createResourceContinuation(turnID, detail, exitCode)
			}
			if err != nil {
				return err
			}
		}
		// A context-length error kills the native session itself: Resume and Retry would fail the same way at once. The first overflow
		// of a session is continued on its own (a fresh native session with the overflow handoff), the way a limit stall is; a second
		// one in the same chain raises the recovery item as before.
		overflowContinued := false
		if !terminal && !cancel && mode == "normal" && !limitStall && !limitContinued && !requeued && !threadMissing && !providerLimited &&
			!diskFull && adapter.ContextOverflow(errorEvent, info.ErrorSummary, stderr) {
			continued, err := tx.createOverflowContinuation(turnID, workTree)
			if err != nil {
				return err
			}
			overflowContinued = continued
		}
		// The first refusal of the cool-down continues on its own (the session compacted for Pi, fresh for OpenCode); a refusal this
		// path does not continue — the agent is not active, or the turn already has a child — falls to the ordinary recovery path.
		uncachedContinued := false
		if uncachedRefused && !providerLimited && !limitStall && !limitContinued && !requeued && !threadMissing && !overflowContinued {
			continued, err := tx.createUncachedLimitContinuation(turnID)
			if err != nil {
				return err
			}
			uncachedContinued = continued
		}
		// The failed first turn of a session a model-only switch kept falls back on its own, once: the kept native session is
		// reset and a fresh one starts with a handoff naming the reason, the way an overflow continues. A provider limit, a
		// cancel, an interrupt, a resource exhaustion or any other path above owns its failure — only an unclaimed failure
		// falls back here, and only before any receipt (the session did nothing the new model could keep).
		keptFallbackContinued := false
		if !terminal && !cancel && mode == "normal" && !limitStall && !limitContinued && !requeued && !threadMissing && !providerLimited &&
			!diskFull && !resourceExhausted && !interrupted && !overflowContinued && !uncachedContinued && !adapter.ContextOverflow(errorEvent, info.ErrorSummary, stderr) {
			continued, err := tx.createKeptFallbackContinuation(turnID, workTree, info.ErrorSummary, stderr, errorEvent)
			if err != nil {
				return err
			}
			keptFallbackContinued = continued
		}
		if (sessionRecreated || recreatedEvidence) && terminal {
			// The answer receipt may arrive after the process exit. Reset the
			// lost native context now without changing that answer's outcome:
			// pi's own recreated report keeps its parent path here, OpenCode's
			// rides the evidence-only form.
			if err := tx.resetNativeSessionState(turnID, agentID, projectID, roomID, nativeSessionMissingReason(tool), true); err != nil {
				return err
			}
		}
		if terminal && settle == "settled" {
			if answeredThroughLimit {
				// The answered-but-limited settlement: the provider-limited path (requeued notes, notice, provider_limit row) after the
				// receipt already settled the turn.
				if err := tx.recordProviderLimit(turnID, agentID, projectID, roomID, tool, resetAt, func() string { return s.HostLogin(tool) }); err != nil {
					return err
				}
			} else if err := tx.finishCompletedTurn(turnID, agentID); err != nil {
				return err
			}
		} else if threadMissing {
			if err := tx.recordNativeSessionReset(turnID, agentID, projectID, roomID, tool); err != nil {
				return err
			}
		} else if providerLimited {
			if err := tx.recordProviderLimit(turnID, agentID, projectID, roomID, tool, resetAt, func() string { return s.HostLogin(tool) }); err != nil {
				return err
			}
		} else if requeued {
			if err := TurnOutcomeTransitions.Transition("none", "cancelled"); err != nil {
				return err
			}
			if err := tx.requeueTurnNotes(turnID, agentID, "cancelled"); err != nil {
				return err
			}
		} else if limitContinued {
			if err := TurnOutcomeTransitions.Transition("none", "unknown"); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE turn SET outcome='unknown' WHERE id=?`, turnID); err != nil {
				return err
			}
		} else if overflowContinued {
			if err := TurnOutcomeTransitions.Transition("none", "unknown"); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE turn SET outcome='unknown' WHERE id=?`, turnID); err != nil {
				return err
			}
		} else if uncachedContinued {
			if err := TurnOutcomeTransitions.Transition("none", "unknown"); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE turn SET outcome='unknown' WHERE id=?`, turnID); err != nil {
				return err
			}
		} else if keptFallbackContinued {
			if err := TurnOutcomeTransitions.Transition("none", "unknown"); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE turn SET outcome='unknown' WHERE id=?`, turnID); err != nil {
				return err
			}
		} else if keepAliveStopped {
			// A stopped keep-alive/non-work turn completes silently: no notice, no continuation, no recovery card.
			if err := tx.finishCompletedTurn(turnID, agentID); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE turn SET settle='settled' WHERE id=? AND settle='pending'`, turnID); err != nil {
				return err
			}
		} else if stoppedByStop {
			if err := TurnOutcomeTransitions.Transition("none", "cancelled"); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE turn SET outcome='cancelled',settle='settled' WHERE id=? AND settle='pending'`, turnID); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE note SET state='aborted' WHERE id IN(SELECT note_id FROM turn_note WHERE turn_id=?) AND state IN ('dispatched','in_turn','unknown')`, turnID); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE agent SET recovery_block=0 WHERE id=?`, agentID); err != nil {
				return err
			}
		} else if !terminal {
			if err := TurnOutcomeTransitions.Transition("none", "unknown"); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE turn SET outcome='unknown' WHERE id=?`, turnID); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE note SET state='unknown' WHERE id IN(SELECT note_id FROM turn_note WHERE turn_id=?) AND state IN ('dispatched','in_turn')`, turnID); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE agent SET recovery_block=1,observed='idle' WHERE id=?`, agentID); err != nil {
				return err
			}
		}
		payload := map[string]string{"exit_code": fmt.Sprint(exitCode)}
		if requeued {
			payload["interrupt"] = TurnInterruptRequeue
		}
		if stoppedByStop {
			payload["cancel_reason"] = "agent stopped"
		}
		if !terminal && !providerLimited && !threadMissing {
			payload["evidence"] = fmt.Sprintf("Process exited with code %d.", exitCode)
			if stderr != "" {
				payload["evidence"] += "\n" + stderr
			}
			if errorEvent != "" {
				payload["evidence"] += "\n" + errorEvidenceLabel(tool) + ": " + errorEvent
			}
			// What the harness said, readable, and whether the turn failed before doing anything: the recovery card shows the sentence and
			// folds the raw evidence away, and a definite failure is offered Retry alone (a diagnostic or Resume has nothing to find).
			if adapter.ContextOverflow(errorEvent, info.ErrorSummary, stderr) {
				// The conversation outgrew the model's context: Resume and Retry would fail the same way at once, so recovery offers a fresh
				// session (see contextOverflowRecovery).
				payload["context_overflow"] = "1"
				if workTree != "" {
					payload["work_tree"] = workTree
				}
			}
			if diskFull {
				// The disk-full mark the recovery path reads (see diskFullExit): the card names the cause and the room left, and the
				// decision refuses a Resume while the volume is still too full.
				payload["disk_full"] = "1"
			}
			if summary := adapter.SanitizeStderr(info.ErrorSummary); summary != "" {
				payload["result_text"] = summary
				if info.DefiniteFailure {
					payload["definite_failure"] = "1"
				}
				if info.StartFailure {
					payload["start_failure"] = "1"
				}
			}
			// A claude turn that ended on a rejected login is the person's account state, not a defect: the owner's credential_alert feed
			// is told, once per agent and hour whatever the retry chain does, beside the recovery card the agent's room gets.
			if tool == "claude" && mode == "normal" && !cancel && adapter.ClaudeAuthRejected(errorEvent, info.ErrorSummary, stderr) {
				if err := tx.recordClaudeLoginAlert(agentID, info.ErrorSummary); err != nil {
					return err
				}
			}
		}
		kind := "turn_process_exit"
		if info.ProcessAlive && terminal && !cancel {
			// The turn ended cleanly and its process did not: a warm process kept for the next turn. That is a finished turn, not an exited
			// process (nothing exited); the process's own end is recorded when it comes (warm_process_ended).
			kind = "turn_finished"
			payload = map[string]string{"process": "kept"}
		}
		_, err := tx.AppendEvent(Event{Kind: kind, ProjectID: projectID, RoomID: roomID, AgentID: agentID, TurnID: turnID, PayloadJSON: payloadJSON(payload)})
		if err != nil {
			return err
		}
		if exec == "lost" {
			if err := tx.recordRecoveryQuiescence(turnID, "supervisor_process_exit"); err != nil {
				return err
			}
		}
		if limitContinued || requeued || overflowContinued || uncachedContinued || keptFallbackContinued || keepAliveStopped {
			// The continuation turn carries the notes (or they are queued again) and the recovery path is not taken: there is no card to resolve; a stopped keep-alive turn is dropped silently.
		} else if stoppedByStop {
			// The deliberate stop cancelled the turn: no recovery item, no Inbox card, no lead note.
		} else if !terminal && !providerLimited && !threadMissing {
			if err := tx.ensureRecoveryPath(turnID); err != nil {
				return err
			}
		} else {
			var mode string
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT mode FROM turn WHERE id=?`, turnID).Scan(&mode); err != nil {
				return err
			}
			if mode == "diagnostic" {
				if err := tx.completeDiagnostic(turnID); err != nil {
					return err
				}
			}
		}
		if terminal {
			var resultJSON string
			err := tx.tx.QueryRowContext(tx.ctx, `SELECT result_json FROM receipt WHERE turn_id=? AND answer_rev=0`, turnID).Scan(&resultJSON)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if err == nil {
				var receipt AnswerReceipt
				if err := json.Unmarshal([]byte(resultJSON), &receipt); err != nil {
					return err
				}
				if receipt.Result == "correction_requested" {
					parent, err := tx.answerTurn(turnID)
					if err != nil {
						return err
					}
					return tx.ensureCorrectionTurn(parent)
				}
			}
		}
		return nil
	})
}

func (tx *Tx) advanceNotesToInTurn(turnID string) error {
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT n.id,n.state FROM turn_note tn JOIN note n ON n.id=tn.note_id WHERE tn.turn_id=?`, turnID)
	if err != nil {
		return err
	}
	type note struct{ id, state string }
	notes := []note{}
	for rows.Next() {
		var item note
		if err := rows.Scan(&item.id, &item.state); err != nil {
			rows.Close()
			return err
		}
		notes = append(notes, item)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, item := range notes {
		if item.state == "in_turn" {
			continue
		}
		if item.state == "queued" {
			if err := NoteTransitions.Transition("queued", "dispatched"); err != nil {
				return err
			}
			item.state = "dispatched"
		}
		if err := NoteTransitions.Transition(item.state, "in_turn"); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE note SET state='in_turn' WHERE id=?`, item.id); err != nil {
			return err
		}
	}
	return nil
}

// RecordTurnEvent dedupes supervisor event IDs inside the server transaction. It is the compatibility path for callers without
// a progress-capable supervisor connection: progress epoch 0 means the compaction-loop guard does not evaluate its events.
func (s *Store) RecordTurnEvent(ctx context.Context, turnID, agentID, sourceID, kind, summary string, payload []byte) error {
	_, err := s.RecordTurnEventWithProgress(ctx, turnID, agentID, sourceID, kind, summary, payload, 0)
	return err
}

// RecordTurnEventWithProgress is RecordTurnEvent for a machine connection carrying a progress capability epoch. It returns the
// compaction guard outcome so the server can send a committed turn interrupt and report its fallbacks.
func (s *Store) RecordTurnEventWithProgress(ctx context.Context, turnID, agentID, sourceID, kind, summary string, payload []byte, progressEpoch int64) (CompactionGuardOutcome, error) {
	var outcome CompactionGuardOutcome
	if sourceID == "" || !json.Valid(payload) {
		return outcome, fmt.Errorf("invalid supervisor event")
	}
	err := s.Tx(ctx, func(tx *Tx) error {
		var projectID, roomID, turnAgent string
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT a.project_id,t.room_id,t.agent_id FROM turn t JOIN agent a ON a.id=t.agent_id WHERE t.id=?`, turnID).Scan(&projectID, &roomID, &turnAgent); err != nil {
			return err
		}
		if turnAgent != agentID {
			return ErrForbidden
		}
		var oldKind, oldPayload, oldHash string
		err := tx.tx.QueryRowContext(tx.ctx, `SELECT kind,payload_json,COALESCE(raw_hash,'') FROM event WHERE turn_id=? AND json_extract(payload_json,'$.source_event_id')=? AND kind LIKE 'supervisor_%' LIMIT 1`, turnID, sourceID).Scan(&oldKind, &oldPayload, &oldHash)
		if err == nil {
			if oldHash != "" {
				// The row was written with a hash of its raw frame: the replay is the same event when the kind and that hash match.
				if oldKind != "supervisor_"+kind || eventRawHash(payload) != oldHash {
					return ErrConflict
				}
				return nil
			}
			// An older row has no hash and still carries the frame in its payload's event_raw: compare against that copy, as before.
			var old struct {
				EventRaw string `json:"event_raw"`
			}
			if json.Unmarshal([]byte(oldPayload), &old) != nil || oldKind != "supervisor_"+kind || old.EventRaw != string(payload) {
				return ErrConflict
			}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		// A usage frame replayed after its event row was trimmed finds no row above, but its spend is already recorded: the trim drops
		// supervisor event rows, never usage_record ones (internal/store/cleanup.go). A usage record for this source id is proof the
		// frame was processed once; stop here, before any side effect — the event append below would move the agent's last activity
		// and the report would consume the session's cost-reset marker again (internal/store/usage.go, clearCostResetMarker) — and
		// answer the way the dedupe above answers a replay it recognizes.
		if kind == "usage" {
			var recorded bool
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM usage_record WHERE source_event_id=?)`, sourceID).Scan(&recorded); err != nil {
				return err
			}
			if recorded {
				return nil
			}
		}
		normalized := map[string]any{"source_event_id": sourceID, "summary": summary}
		if kind == "activity" {
			var activity struct {
				Tools []struct {
					ID   string `json:"id"`
					Done bool   `json:"done"`
				} `json:"tools"`
			}
			if json.Unmarshal(payload, &activity) == nil {
				done := 0
				var open []string
				since := ""
				var previous string
				err := tx.tx.QueryRowContext(tx.ctx, `SELECT payload_json FROM event WHERE turn_id=? AND kind='supervisor_activity' ORDER BY seq DESC LIMIT 1`, turnID).Scan(&previous)
				if err == nil {
					var prior struct {
						IDs   []string `json:"running_tool_ids"`
						Since string   `json:"tools_running_since"`
					}
					if json.Unmarshal([]byte(previous), &prior) == nil {
						open = append(open, prior.IDs...)
						since = prior.Since
					}
				} else if !errors.Is(err, sql.ErrNoRows) {
					return err
				}
				hadOpen := len(open) > 0
				for _, tool := range activity.Tools {
					if tool.Done {
						if !strings.HasPrefix(tool.ID, "probe:") {
							done++
						}
						if tool.ID != "" {
							for i, id := range open {
								if id == tool.ID {
									open = append(open[:i], open[i+1:]...)
									break
								}
							}
						}
						continue
					}
					if tool.ID == "" {
						continue
					}
					found := false
					for _, id := range open {
						if id == tool.ID {
							found = true
							break
						}
					}
					if !found {
						open = append(open, tool.ID)
					}
				}
				if len(open) > 0 && (since == "" || !hadOpen) {
					since = timestamp()
				}
				if len(open) == 0 {
					since = ""
				}
				if done > 0 {
					normalized["tools_done"] = done
				}
				normalized["tools_running"] = len(open)
				if len(open) > 0 {
					normalized["running_tool_ids"] = open
					normalized["tools_running_since"] = since
				}
			}
		}
		data, _ := json.Marshal(normalized)
		if _, err := tx.AppendEvent(Event{Kind: "supervisor_" + kind, ProjectID: projectID, RoomID: roomID, AgentID: agentID, TurnID: turnID, PayloadJSON: string(data), RawHash: eventRawHash(payload)}); err != nil {
			return err
		}
		// A usage event proves the turn got far enough for its harness to have taken the context in: the turn's full context
		// deliveries count as seen, and a later wake may carry the unchanged marker. An early activity event (a turn that
		// started and died before anything was measured or saved) proves nothing about the session's persistence, so it
		// confirms nothing. The process exit is settled by RecordProcessInfo, not here, so usage is the only confirming kind. A background
		// usage (the spend of a result that is not the turn's answer, which the Claude CLI can report before it has read the turn's input)
		// proves nothing about the input either: its spend is recorded, but it confirms nothing.
		if kind == "usage" && !backgroundUsage(payload) {
			if err := tx.confirmContextDelivery(turnID); err != nil {
				return err
			}
		}
		var guard CompactionGuardOutcome
		if err := tx.recordUsageOrCompaction(turnID, agentID, projectID, roomID, sourceID, kind, payload, progressEpoch, &guard); err != nil {
			return err
		}
		outcome = guard
		if kind == "compaction" && strings.HasPrefix(sourceID, "manual-") {
			var result struct {
				Compaction *adapter.Compaction `json:"compaction"`
				Message    string              `json:"message"`
			}
			if err := json.Unmarshal(payload, &result); err != nil {
				return err
			}
			status, reason := "done", ""
			if result.Compaction == nil {
				status, reason = "failed", result.Message
				if reason == "" {
					reason = "no compaction result recorded"
				}
			}
			return tx.settleAgentCompact(strings.TrimPrefix(sourceID, "manual-"), agentID, status, reason, turnID)
		}
		return nil
	})
	return outcome, err
}

// errorEvidenceLabel names the harness a process's error event came from, for the evidence a person reads: the event is whatever that
// harness reported, so it is labelled by it. The harnesses whose adapters already open their message with their own name ("OpenCode
// error: ...") are not named twice.
func errorEvidenceLabel(tool string) string {
	switch tool {
	case "claude":
		return "Claude Code error result"
	case "codex":
		return "Codex error event"
	}
	return "Harness error event"
}

// eventRawHash is the sha256 of a supervisor frame's exact bytes, what the replay-conflict check compares against a row's raw_hash.
func eventRawHash(payload []byte) string {
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

// backgroundUsage says whether a usage frame reports the spend of a result that is not the turn's answer (usage.background).
func backgroundUsage(payload []byte) bool {
	var frame struct {
		Usage struct {
			Background bool `json:"background"`
		} `json:"usage"`
	}
	return json.Unmarshal(payload, &frame) == nil && frame.Usage.Background
}
