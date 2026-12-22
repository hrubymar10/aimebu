package store

import (
	"context"
	"database/sql"
	"errors"

	"github.com/goccy/go-json"
)

type JournalTurn struct {
	TurnID, Exec, Digest string
	HasAnswer            bool
	ProcessAlive         bool
	AnswerRev            int
}
type ReceiptRecord struct {
	TurnID                 string
	AnswerRev              int
	Digest, Result, Reason string
}

// ReconcileMachineHello treats an intact journal's missing turn_start as proof
// of non-start. A journaled but unfinished turn remains uncertain, never
// silently requeued after a lost accepted ack.
func (s *Store) ReconcileMachineHello(ctx context.Context, machineID, journalID string, capabilitiesJSON []byte, open map[string]JournalTurn) ([]ReceiptRecord, error) {
	return s.ReconcileMachineHelloWithRole(ctx, machineID, journalID, capabilitiesJSON, open, true)
}

// ReconcileMachineHelloWithRole leaves machine-wide discovery to the active instance.
func (s *Store) ReconcileMachineHelloWithRole(ctx context.Context, machineID, journalID string, capabilitiesJSON []byte, open map[string]JournalTurn, active bool) ([]ReceiptRecord, error) {
	if journalID == "" {
		return nil, errors.New("missing supervisor journal identity")
	}
	if !json.Valid(capabilitiesJSON) {
		return nil, errors.New("invalid machine capabilities")
	}
	receipts := []ReceiptRecord{}
	err := s.Tx(ctx, func(tx *Tx) error {
		var previous sql.NullString
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT journal_id FROM machine WHERE id=?`, machineID).Scan(&previous); err != nil {
			return err
		}
		// A machine can run several supervisor instances, each owning the turns it was sent: this hello speaks for its own journal only
		// (and for the turns that were never given an owner).
		scope, args := ` AND (t.journal_id=? OR t.journal_id IS NULL)`, []any{machineID, journalID}
		rows, err := tx.tx.QueryContext(tx.ctx, `SELECT t.id,t.agent_id,t.room_id,t.exec,t.mode,a.project_id,a.observed,EXISTS(SELECT 1 FROM receipt r WHERE r.turn_id=t.id),COALESCE(t.journal_id,'') FROM turn t JOIN agent a ON a.id=t.agent_id WHERE a.machine_id=?`+scope+` AND t.exec IN ('pending','running') AND EXISTS(SELECT 1 FROM event e WHERE e.turn_id=t.id AND e.kind='turn_dispatch_requested')`, args...)
		if err != nil {
			return err
		}
		items := []openTurnItem{}
		for rows.Next() {
			var item openTurnItem
			if err := rows.Scan(&item.id, &item.agentID, &item.roomID, &item.exec, &item.mode, &item.projectID, &item.observed, &item.hasReceipt, &item.owner); err != nil {
				rows.Close()
				return err
			}
			items = append(items, item)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		// A turn with no recorded owner (from before instances were tracked) keeps the old rule: a journal other than the last accepted one
		// loses it. A turn an instance owns is never lost because another instance said hello.
		ownerless := 0
		for _, item := range items {
			if item.owner == "" {
				ownerless++
			}
		}
		changedAll := previous.Valid && previous.String != journalID || !previous.Valid && ownerless > 0
		for _, item := range items {
			changed := changedAll && item.owner == ""
			journaled, found := open[item.id]
			if !changed && found && item.exec == "pending" && journaled.ProcessAlive {
				if _, err := tx.Exec(`UPDATE turn SET exec='running',started_at=COALESCE(started_at,?) WHERE id=?`, timestamp(), item.id); err != nil {
					return err
				}
				if _, err := tx.Exec(`UPDATE note SET state='in_turn' WHERE id IN(SELECT note_id FROM turn_note WHERE turn_id=?) AND state IN ('queued','dispatched')`, item.id); err != nil {
					return err
				}
				if _, err := tx.Exec(`UPDATE agent SET observed=CASE WHEN desired='stopped' THEN 'interrupting' ELSE 'in_turn' END WHERE id=? AND observed='idle'`, item.agentID); err != nil {
					return err
				}
				continue
			}
			if !changed && item.hasReceipt && found && (journaled.ProcessAlive || journaled.Exec == "exited") {
				// A live process or unacknowledged journaled exit can still
				// report completion. A receipt alone does not prove exit.
				continue
			}
			if !changed && !found && !item.hasReceipt && item.exec == "pending" {
				if item.mode == "correction" || item.mode == "diagnostic" {
					if err := tx.abandonSpecialTurn(item.id, "never_started"); err != nil {
						return err
					}
					if err := tx.confirmStoppedIfQuiescent(item.agentID); err != nil {
						return err
					}
					continue
				}
				if err := TurnExecTransitions.Transition("pending", "killed"); err != nil {
					return err
				}
				if _, err := tx.Exec(`UPDATE turn SET exec='killed',outcome='cancelled',settle='settled',ended_at=? WHERE id=?`, timestamp(), item.id); err != nil {
					return err
				}
				if _, err := tx.Exec(`UPDATE note SET state='queued' WHERE id IN(SELECT note_id FROM turn_note WHERE turn_id=?) AND state='dispatched'`, item.id); err != nil {
					return err
				}
				if _, err := tx.AppendEvent(Event{Kind: "turn_never_started", ProjectID: item.projectID, RoomID: item.roomID, AgentID: item.agentID, TurnID: item.id}); err != nil {
					return err
				}
				var recoveryContinuation bool
				if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM event WHERE turn_id=? AND kind='recovery_decision')`, item.id).Scan(&recoveryContinuation); err != nil {
					return err
				}
				if recoveryContinuation {
					var desired string
					var origin sql.NullString
					if err := tx.tx.QueryRowContext(tx.ctx, `SELECT a.desired,t.parent_turn_id FROM turn t JOIN agent a ON a.id=t.agent_id WHERE t.id=?`, item.id).Scan(&desired, &origin); err != nil {
						return err
					}
					if desired == "active" {
						if err := tx.replaceUnstartedRecoveryContinuation(item.id); err != nil {
							return err
						}
					} else {
						if _, err := tx.Exec(`UPDATE note SET state='aborted' WHERE id IN(SELECT note_id FROM turn_note WHERE turn_id=?) AND state='queued'`, item.id); err != nil {
							return err
						}
						if _, err := tx.AppendEvent(Event{Kind: "recovery_continuation_cancelled", ProjectID: item.projectID, RoomID: item.roomID,
							AgentID: item.agentID, TurnID: item.id, PayloadJSON: payloadJSON(map[string]string{"reason": "no_start_while_not_active"})}); err != nil {
							return err
						}
						if origin.Valid {
							if err := tx.resolveQuiescenceWaitingItems(origin.String, "system (agent not active)", "abandon", "journal_never_started"); err != nil {
								return err
							}
						}
					}
				}
				if err := tx.confirmStoppedIfQuiescent(item.agentID); err != nil {
					return err
				}
				continue
			}
			// An answered turn the journal still lists as running is inside its answer-stop grace, or waits for a process check that
			// could not tell: the supervisor that owns the journal owes its exit — the answer is durable, the grace settles the turn
			// answered — so a hello never loses it while the server has not settled the answer against the agent. A settled receipt
			// (committed, a requested correction or a superseded answer) keeps that grace; a receipt the server closed without
			// settling the answer (a held answer is not a settled one, nor any other non-settled result) ends it: no exit is owed
			// for it, so the ordinary lost path takes the turn and blocks the agent's recovery. A hello whose journal no longer lists
			// the turn (a reset or lost journal) still loses it: the exception holds only while the journal vouches for the turn.
			if !changed && found && journaled.Exec == "running" && journaled.HasAnswer {
				owes, err := tx.answerOwesAnExit(item.id, journaled.AnswerRev)
				if err != nil {
					return err
				}
				if owes {
					continue
				}
			}
			if changed || !found || journaled.Exec == "running" && !journaled.ProcessAlive {
				if err := tx.loseOpenTurn(item, machineID, changed); err != nil {
					return err
				}
			}
		}
		// Every lost turn this hello can vouch for, not only one that already has a continuation: a person or lead usually decides Resume or Retry
		// after the hello that found the turn lost, and the evidence recorded here is what lets that continuation start without a wait.
		lostRows, err := tx.tx.QueryContext(tx.ctx, `SELECT t.id FROM turn t JOIN agent a ON a.id=t.agent_id
			WHERE a.machine_id=? AND t.exec='lost' AND (t.settle<>'settled'
				OR EXISTS(SELECT 1 FROM turn child WHERE child.parent_turn_id=t.id AND child.mode='normal' AND child.exec='pending'))`, machineID)
		if err != nil {
			return err
		}
		lostIDs := []string{}
		for lostRows.Next() {
			var id string
			if err := lostRows.Scan(&id); err != nil {
				lostRows.Close()
				return err
			}
			lostIDs = append(lostIDs, id)
		}
		err = lostRows.Err()
		lostRows.Close()
		if err != nil {
			return err
		}
		for _, id := range lostIDs {
			journaled, found := open[id]
			if found && !journaled.ProcessAlive && (journaled.Exec == "running" || journaled.Exec == "exited" || journaled.Exec == "killed") {
				if err := tx.recordRecoveryQuiescence(id, "supervisor_hello_exit"); err != nil {
					return err
				}
			}
		}
		// A stop that cut a running turn leaves observed 'interrupting' (or
		// 'in_turn' when the exit raced it) and waits for the Process frame's
		// ConfirmAgentProcessExit to settle it. That confirmation is a separate
		// write from the exit itself: when it is lost, the turn is already over,
		// so the turn loop above has nothing left to reconcile and the agent
		// would stay in a state that only a supervisor can end (interrupting has
		// no edge but stopped and lost). A hello that does not report the agent
		// holds nothing open for it, so its stop is final; a reported agent, or
		// one with an open turn of another instance, is left for its exit replay
		// and confirmStoppedIfQuiescent.
		reported := map[string]bool{}
		if len(open) > 0 {
			journalTurnIDs := make([]string, 0, len(open))
			for id := range open {
				journalTurnIDs = append(journalTurnIDs, id)
			}
			raw, err := json.Marshal(journalTurnIDs)
			if err != nil {
				return err
			}
			reportedRows, err := tx.tx.QueryContext(tx.ctx, `SELECT DISTINCT agent_id FROM turn WHERE id IN (SELECT value FROM json_each(?))`, string(raw))
			if err != nil {
				return err
			}
			for reportedRows.Next() {
				var agentID string
				if err := reportedRows.Scan(&agentID); err != nil {
					reportedRows.Close()
					return err
				}
				reported[agentID] = true
			}
			err = reportedRows.Err()
			reportedRows.Close()
			if err != nil {
				return err
			}
		}
		waitingRows, err := tx.tx.QueryContext(tx.ctx, `SELECT id FROM agent WHERE machine_id=? AND desired='stopped'
			AND observed IN ('interrupting','in_turn') AND revoked_at IS NULL ORDER BY id`, machineID)
		if err != nil {
			return err
		}
		waitingIDs := []string{}
		for waitingRows.Next() {
			var id string
			if err := waitingRows.Scan(&id); err != nil {
				waitingRows.Close()
				return err
			}
			waitingIDs = append(waitingIDs, id)
		}
		err = waitingRows.Err()
		waitingRows.Close()
		if err != nil {
			return err
		}
		for _, id := range waitingIDs {
			if reported[id] {
				continue
			}
			if err := tx.confirmStoppedIfQuiescent(id); err != nil {
				return err
			}
		}
		if active {
			if _, err := tx.Exec(`UPDATE machine SET journal_id=?,capabilities_json=? WHERE id=?`, journalID, string(capabilitiesJSON), machineID); err != nil {
				return err
			}
		}
		for _, journaled := range open {
			var resultJSON, digest string
			var answerRev int
			err := tx.tx.QueryRowContext(tx.ctx, `SELECT answer_rev,digest,result_json FROM receipt WHERE turn_id=? AND answer_rev=?`, journaled.TurnID, journaled.AnswerRev).Scan(&answerRev, &digest, &resultJSON)
			if err == sql.ErrNoRows {
				continue
			}
			if err != nil {
				return err
			}
			var body map[string]json.RawMessage
			if err := json.Unmarshal([]byte(resultJSON), &body); err != nil {
				return err
			}
			var status, reason string
			_ = json.Unmarshal(body["result"], &status)
			_ = json.Unmarshal(body["held_reason"], &reason)
			receipts = append(receipts, ReceiptRecord{TurnID: journaled.TurnID, AnswerRev: answerRev, Digest: digest, Result: status, Reason: reason})
		}
		return nil
	})
	return receipts, err
}

// answerOwesAnExit reports whether the server still owes an answered turn its exit: the answer's receipt has not landed
// yet, or it settled under a result the answer endpoint reports as settled for the submitted candidate — committed, or a
// held-for-delivery or requested-correction settlement (correction_requested, superseded) whose later step still owes the
// exit. A receipt the server closed without settling — a held answer is not a settled one — ends the answer-stop grace,
// so the turn may be lost.
func (tx *Tx) answerOwesAnExit(turnID string, answerRev int) (bool, error) {
	var resultJSON string
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT result_json FROM receipt WHERE turn_id=? AND answer_rev=?`, turnID, answerRev).Scan(&resultJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal([]byte(resultJSON), &body); err != nil {
		return false, err
	}
	var result string
	_ = json.Unmarshal(body["result"], &result)
	return result == "" || result == "committed" || result == "correction_requested" || result == "superseded", nil
}

// openTurnItem is a dispatched turn that is still open on a machine.
type openTurnItem struct {
	id, agentID, roomID, exec, mode, projectID, observed string
	hasReceipt                                           bool
	owner                                                string // the journal of the supervisor instance that holds it, "" when none was recorded
}

// loseOpenTurn ends an open turn as lost, blocks its agent's recovery and records why. journalChanged adds the supervisor_journal_changed event.
func (tx *Tx) loseOpenTurn(item openTurnItem, machineID string, journalChanged bool) error {
	if item.exec == "pending" {
		if err := TurnExecTransitions.Transition("pending", "running"); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE turn SET exec='running' WHERE id=?`, item.id); err != nil {
			return err
		}
	}
	if err := TurnExecTransitions.Transition("running", "lost"); err != nil {
		return err
	}
	if err := TurnOutcomeTransitions.Transition("none", "unknown"); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE turn SET exec='lost',outcome='unknown' WHERE id=?`, item.id); err != nil {
		return err
	}
	resolved, err := tx.turnRecoveryResolved(item.id)
	if err != nil {
		return err
	}
	if !resolved {
		if _, err := tx.Exec(`UPDATE note SET state='unknown' WHERE id IN(SELECT note_id FROM turn_note WHERE turn_id=?) AND state IN ('queued','dispatched','in_turn')`, item.id); err != nil {
			return err
		}
		var lost bool
		if err := tx.tx.QueryRowContext(tx.ctx, `UPDATE agent SET recovery_block=1,observed=CASE WHEN observed='in_turn' AND EXISTS(SELECT 1 FROM turn other WHERE other.agent_id=agent.id AND other.id<>? AND other.exec IN ('pending','running')) THEN observed ELSE 'lost' END WHERE id=? RETURNING observed='lost'`, item.id, item.agentID).Scan(&lost); err != nil {
			return err
		}
		if lost {
			var roleKey string
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT r.role_key FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=?`, item.agentID).Scan(&roleKey); err != nil {
				return err
			}
			if roleKey == "dispatcher" {
				if _, err := tx.failoverDispatcherLocked(item.agentID, "lost", ""); err != nil {
					return err
				}
			}
		}
	}
	if _, err := tx.AppendEvent(Event{Kind: "turn_lost", ProjectID: item.projectID, RoomID: item.roomID, AgentID: item.agentID, TurnID: item.id}); err != nil {
		return err
	}
	if !resolved {
		if err := tx.ensureRecoveryPath(item.id); err != nil {
			return err
		}
	}
	if journalChanged {
		if _, err := tx.AppendEvent(Event{Kind: "supervisor_journal_changed", ProjectID: item.projectID, RoomID: item.roomID, AgentID: item.agentID, TurnID: item.id,
			PayloadJSON: payloadJSON(map[string]string{"machine_id": machineID, "turn_id": item.id})}); err != nil {
			return err
		}
	}
	return nil
}
