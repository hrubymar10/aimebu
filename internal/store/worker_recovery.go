package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// recoveryEscalationStretchLimit bounds how often one worker recovery's wait may be stretched for a failing manager: four stretches,
// each the configured interval (30 minutes by default), give the manager roughly two hours of real chances to come back before the
// item reaches the people's Inbox for good. A manager whose own turns keep failing on missing resources — the same infrastructure
// class a worker's turn fails with — would otherwise be swept past while it sleeps, and the person behind the project (often asleep
// too) would hold a decision the manager could have made on waking.
const recoveryEscalationStretchLimit = 4

// stretchRecoveryForManagerFailure gives a recovery whose manager is failing on missing resources another tick of the configured
// interval, instead of escalating it to the people's Inbox this sweep. A stretch is credited only to a failure the item has not been
// credited with yet: the failure must sit on one of the manager's own turns and be newer than both the handover to the manager and
// the last stretch this item recorded, so a single burst cannot hold the item past the bound by being seen again and again. It
// reports false — escalate as usual — when routing is off, when the manager cannot act (blocked, stopped or revoked: the ordinary
// sweep conditions already cover it), when there is no uncredited failure, or when the item has had its bounded number of stretches.
func (tx *Tx) stretchRecoveryForManagerFailure(itemID, projectID, agentID, managerID string) (bool, error) {
	if managerID == "" {
		return false, nil
	}
	var enabled bool
	var minutes int
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT worker_recovery_to_lead,worker_recovery_escalate_minutes FROM settings_project WHERE project_id=?`, projectID).Scan(&enabled, &minutes); err != nil {
		return false, err
	}
	if !enabled {
		return false, nil
	}
	var healthy bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=? AND a.project_id=? AND (r.cap_is_lead=1 OR r.cap_can_spawn=1) AND a.desired='active' AND a.recovery_block=0 AND a.revoked_at IS NULL)`, managerID, projectID).Scan(&healthy); err != nil {
		return false, err
	}
	if !healthy {
		return false, nil
	}
	// The manager's own infrastructure failures since the item last moved: a turn that never started (internal/store/reconcile.go),
	// the supervisor's resource retry or continuation (internal/store/recovery.go), or a process exit the harness reported as a
	// failed start (the launcher-unavailable class). Events carry the agent whose turn failed, so matching on the manager's agent id
	// counts everything its own turns left behind; what other agents did does not.
	var failures int
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM event e WHERE e.agent_id=? AND e.seq>COALESCE(
		(SELECT seq FROM event WHERE kind='recovery_escalation_stretched' AND json_extract(payload_json,'$.inbox_item_id')=? ORDER BY seq DESC LIMIT 1),
		(SELECT seq FROM event WHERE kind='recovery_handed_to_lead' AND json_extract(payload_json,'$.inbox_item_id')=? ORDER BY seq DESC LIMIT 1),0)
		AND (e.kind IN ('turn_resource_retry','turn_resource_continuation','turn_never_started')
			OR (e.kind='turn_process_exit' AND json_extract(e.payload_json,'$.start_failure')='1'))`, managerID, itemID, itemID).Scan(&failures); err != nil {
		return false, err
	}
	if failures == 0 {
		return false, nil
	}
	var stretched int
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM event WHERE kind='recovery_escalation_stretched' AND json_extract(payload_json,'$.inbox_item_id')=?`, itemID).Scan(&stretched); err != nil {
		return false, err
	}
	if stretched >= recoveryEscalationStretchLimit {
		return false, nil
	}
	next := time.Now().UTC().Add(time.Duration(minutes) * time.Minute).Format(timestampLayout)
	result, err := tx.Exec(`UPDATE inbox_item SET lead_due_at=?,rev=rev+1 WHERE id=? AND state='open' AND lead_due_at IS NOT NULL`, next, itemID)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if n == 0 {
		return false, nil
	}
	if _, err := tx.AppendEvent(Event{Kind: "recovery_escalation_stretched", ProjectID: projectID, AgentID: agentID,
		PayloadJSON: payloadJSON(map[string]string{"inbox_item_id": itemID, "due_at": next, "stretched": fmt.Sprint(stretched + 1), "failures": fmt.Sprint(failures)})}); err != nil {
		return false, err
	}
	return true, nil
}

// SweepWorkerRecoveries hands overdue or unowned worker recoveries to people.
// The conditional update makes repeated ticks and concurrent decisions harmless.
func (s *Store) SweepWorkerRecoveries(ctx context.Context) error {
	return s.Tx(ctx, func(tx *Tx) error {
		rows, err := tx.tx.QueryContext(tx.ctx, `SELECT i.id FROM inbox_item i LEFT JOIN agent lead ON lead.id=i.recovery_lead_id LEFT JOIN settings_project sp ON sp.project_id=i.project_id
			WHERE i.kind IN ('recovery','delivery_failed') AND i.state='open' AND i.lead_due_at IS NOT NULL
			AND (i.lead_due_at<=? OR lead.id IS NULL OR lead.desired!='active' OR lead.recovery_block=1 OR lead.revoked_at IS NOT NULL OR sp.worker_recovery_to_lead=0) LIMIT 100`, timestamp())
		if err != nil {
			return err
		}
		ids := []string{}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			ids = append(ids, id)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		for _, id := range ids {
			var projectID, roomID, agentID, turnID, managerID string
			err := tx.tx.QueryRowContext(tx.ctx, `SELECT project_id,room_id,agent_id,COALESCE(turn_id,''),COALESCE(recovery_lead_id,'') FROM inbox_item WHERE id=? AND state='open' AND lead_due_at IS NOT NULL`, id).Scan(&projectID, &roomID, &agentID, &turnID, &managerID)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			// A manager that is failing on resources itself keeps the item for another interval, instead of the sweep handing it
			// to people while the manager sleeps (see stretchRecoveryForManagerFailure).
			stretched, err := tx.stretchRecoveryForManagerFailure(id, projectID, agentID, managerID)
			if err != nil {
				return err
			}
			if stretched {
				continue
			}
			result, err := tx.Exec(`UPDATE inbox_item SET lead_due_at=NULL,rev=rev+1 WHERE id=? AND state='open' AND lead_due_at IS NOT NULL`, id)
			if err != nil {
				return err
			}
			n, err := result.RowsAffected()
			if err != nil {
				return err
			}
			if n == 0 {
				continue
			}
			if _, err := tx.AppendEvent(Event{Kind: "inbox_item_created", ProjectID: projectID, RoomID: roomID, AgentID: agentID, TurnID: turnID, PayloadJSON: payloadJSON(map[string]string{"inbox_item_id": id, "kind": "recovery", "reason": "lead_escalation"})}); err != nil {
				return err
			}
		}
		return nil
	})
}

type LeadRecovery struct {
	ID           string `json:"item_id"`
	AgentID      string `json:"agent_id"`
	RoomID       string `json:"room_id"`
	TurnID       string `json:"turn_id"`
	Reason       string `json:"reason"`
	Evidence     string `json:"evidence"`
	EvidenceLink string `json:"evidence_link"`
	Rev          int    `json:"rev"`
}

func (s *Store) ListLeadRecoveries(ctx context.Context, leadID, projectID string) ([]LeadRecovery, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT i.id,i.agent_id,i.room_id,COALESCE(i.turn_id,''),COALESCE((SELECT json_extract(e.payload_json,'$.reason') FROM event e WHERE e.kind='recovery_handed_to_lead' AND json_extract(e.payload_json,'$.inbox_item_id')=i.id ORDER BY e.seq DESC LIMIT 1),''),
		COALESCE(
			(SELECT json_extract(e.payload_json,'$.evidence') FROM event e WHERE e.kind='turn_process_exit' AND e.turn_id=i.turn_id ORDER BY e.seq DESC LIMIT 1),
			CASE WHEN i.kind='delivery_failed' THEN COALESCE(
				NULLIF((SELECT json_extract(r.result_json,'$.error') FROM receipt r WHERE r.turn_id=i.turn_id AND r.answer_rev=0),''),
				(SELECT json_extract(r.result_json,'$.error') FROM turn child JOIN receipt r ON r.turn_id=child.id
					WHERE child.parent_turn_id=i.turn_id AND child.mode='correction' ORDER BY r.answer_rev DESC LIMIT 1),
				'') ELSE '' END,
			''),i.rev FROM inbox_item i WHERE i.project_id=? AND i.recovery_lead_id=? AND i.state='open' ORDER BY i.created_at,i.id`, projectID, leadID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []LeadRecovery{}
	for rows.Next() {
		var x LeadRecovery
		if err := rows.Scan(&x.ID, &x.AgentID, &x.RoomID, &x.TurnID, &x.Reason, &x.Evidence, &x.Rev); err != nil {
			return nil, err
		}
		x.EvidenceLink = "/api/rooms/" + x.RoomID + "/agents/" + x.AgentID + "/output"
		out = append(out, x)
	}
	return out, rows.Err()
}

func (s *Store) RecoveryItemRevision(ctx context.Context, itemID string) (int, error) {
	var rev int
	err := s.readDB.QueryRowContext(ctx, `SELECT rev FROM inbox_item WHERE id=?`, itemID).Scan(&rev)
	return rev, err
}
