package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// ReassignTaskRoom hands a task room and all its workers from one track to another dispatcher. Only an active lead
// may do it: after a failover the lead owns the room, or a lead may rebalance rooms between live dispatchers. The
// room's whole worker set moves in the same transaction (workers are never moved between tracks one by one), open
// inbox items and stall rounds naming the previous owner move with them, and the new owner is woken in the room.
// A move that would exceed the target dispatcher's worker quota is refused before any row changes.
func (s *Store) ReassignTaskRoom(ctx context.Context, roomID, targetDispatcherID, actorLeadID string) (int, error) {
	moved := 0
	err := s.Tx(ctx, func(tx *Tx) error {
		var err error
		moved, err = tx.ReassignTaskRoom(roomID, targetDispatcherID, actorLeadID)
		return err
	})
	return moved, err
}

func (tx *Tx) ReassignTaskRoom(roomID, targetDispatcherID, actorLeadID string) (int, error) {
	var projectID, kind, roomKey, oldAssigner, lifecycle string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT project_id,kind,COALESCE(team_flow_room_key,''),COALESCE(assigner_agent_id,''),lifecycle FROM room WHERE id=?`, roomID).Scan(&projectID, &kind, &roomKey, &oldAssigner, &lifecycle); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, ErrForbidden
		}
		return 0, err
	}
	if kind != "task" || roomKey != "" {
		return 0, ErrFlowRoom
	}
	if lifecycle != "open" {
		return 0, ErrInvalidTransition
	}
	var actorLead, actorActive, actorRevoked bool
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT r.cap_is_lead,a.desired='active',a.revoked_at IS NOT NULL
		FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=? AND a.project_id=?`, actorLeadID, projectID).Scan(&actorLead, &actorActive, &actorRevoked)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrForbidden
	}
	if err != nil {
		return 0, err
	}
	if !actorLead || !actorActive || actorRevoked {
		return 0, ErrForbidden
	}
	var targetRole, targetSlug string
	var targetHealthy bool
	err = tx.tx.QueryRowContext(tx.ctx, `SELECT r.role_key,a.slug,
		CASE WHEN a.desired='active' AND a.recovery_block=0 AND a.revoked_at IS NULL AND a.observed NOT IN ('stopped','lost') THEN 1 ELSE 0 END
		FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=? AND a.project_id=?`, targetDispatcherID, projectID).Scan(&targetRole, &targetSlug, &targetHealthy)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, &TeamFlowRuleError{Detail: "the target dispatcher does not exist in this project"}
	}
	if err != nil {
		return 0, err
	}
	if targetRole != "dispatcher" {
		return 0, &TeamFlowRuleError{Detail: "only a dispatcher can own a track"}
	}
	if !targetHealthy {
		return 0, &TeamFlowRuleError{Detail: "the target dispatcher is not active and healthy; failover has to settle the track first"}
	}
	if oldAssigner == targetDispatcherID {
		return 0, nil
	}
	var flowKey string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT team_flow_key FROM project WHERE id=?`, projectID).Scan(&flowKey); err != nil {
		return 0, err
	}
	rows, err := tx.tx.QueryContext(tx.ctx, `WITH RECURSIVE descendants(id) AS (
			SELECT id FROM room WHERE id=? UNION ALL
			SELECT r.id FROM room r JOIN descendants d ON r.parent_id=d.id
		)
		SELECT a.id,a.slug,r.role_key,r.cap_is_lead,r.cardinality,a.desired,a.observed FROM agent a JOIN role r ON r.id=a.role_id
		JOIN descendants d ON d.id=a.home_room_id
		WHERE a.project_id=? AND a.revoked_at IS NULL ORDER BY a.id`, roomID, projectID)
	if err != nil {
		return 0, err
	}
	movingIDs := map[string]bool{}
	movingLive := 0
	for rows.Next() {
		var id, slug, roleKey, cardinality, desired, observed string
		var lead bool
		if err := rows.Scan(&id, &slug, &roleKey, &lead, &cardinality, &desired, &observed); err != nil {
			rows.Close()
			return 0, err
		}
		if flowCoreRole(flowKey, roleKey, lead, cardinality) {
			continue
		}
		movingIDs[id] = true
		if desired != "stopped" || observed != "stopped" {
			movingLive++
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return 0, err
	}
	if err := tx.checkDispatcherWorkerQuotaForMove(projectID, targetDispatcherID, movingLive, movingIDs, flowKey); err != nil {
		return 0, err
	}
	movedIDs := make([]string, 0, len(movingIDs))
	for id := range movingIDs {
		movedIDs = append(movedIDs, id)
	}
	sort.Strings(movedIDs)
	if _, err := tx.Exec(`UPDATE room SET assigner_agent_id=? WHERE id=?`, targetDispatcherID, roomID); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(`UPDATE room SET assigner_agent_id=? WHERE project_id=? AND id IN (
		WITH RECURSIVE descendants(id) AS (SELECT id FROM room WHERE id=? UNION ALL SELECT r.id FROM room r JOIN descendants d ON r.parent_id=d.id)
		SELECT id FROM descendants) AND COALESCE(team_flow_room_key,'')=''`, targetDispatcherID, projectID, roomID); err != nil {
		return 0, err
	}
	if len(movedIDs) > 0 {
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(movedIDs)), ",")
		args := []any{targetDispatcherID, projectID}
		for _, id := range movedIDs {
			args = append(args, id)
		}
		if _, err := tx.Exec(`UPDATE agent SET assigner_agent_id=? WHERE project_id=? AND id IN (`+placeholders+`)`, args...); err != nil {
			return 0, err
		}
		if _, err := tx.Exec(`UPDATE inbox_item SET recovery_lead_id=?,rev=rev+1 WHERE project_id=? AND state='open' AND recovery_lead_id IS NOT NULL AND recovery_lead_id<>'' AND agent_id IN (`+placeholders+`)`, args...); err != nil {
			return 0, err
		}
	}
	if oldAssigner != "" {
		if _, err := tx.Exec(`UPDATE dispatcher_round SET dispatcher_id=? WHERE project_id=? AND room_id=? AND dispatcher_id=? AND superseded_at IS NULL AND canceled_at IS NULL`, targetDispatcherID, projectID, roomID, oldAssigner); err != nil {
			return 0, err
		}
	}
	// The new owner joins the room quietly and is woken for the handover in the same transaction.
	if err := tx.addTrackOwnerMember(roomID, targetDispatcherID); err != nil {
		return 0, err
	}
	leadSlug := ""
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT slug FROM agent WHERE id=?`, actorLeadID).Scan(&leadSlug); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	message, err := tx.InsertMessage(Message{RoomID: roomID, AuthorKind: "system", AuthorID: "system", OnlyTargets: []string{},
		Body: fmt.Sprintf("Lead %s handed this task room to dispatcher %s; %d worker%s moved with it.", leadSlug, targetSlug, len(movedIDs), spawnPlural(len(movedIDs)))})
	if err != nil {
		return 0, err
	}
	if _, err := tx.InsertNote(Note{AgentID: targetDispatcherID, MessageID: message.ID, RoomID: roomID, WakeReason: "track_reassigned"}); err != nil {
		return 0, err
	}
	if _, err := tx.AppendEvent(Event{Kind: "track_reassigned", ProjectID: projectID, RoomID: roomID,
		PayloadJSON: payloadJSON(map[string]string{"room_id": roomID, "from": oldAssigner, "to": targetDispatcherID, "actor_id": actorLeadID, "workers": fmt.Sprint(len(movedIDs))})}); err != nil {
		return 0, err
	}
	return len(movedIDs), nil
}

// addTrackOwnerMember seats a track owner in a moved task room even when the flow's ordinary join rule keeps it out,
// quietly so ordinary unaddressed room chatter still belongs to the workers.
func (tx *Tx) addTrackOwnerMember(roomID, agentID string) error {
	var already int
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM room_member WHERE room_id=? AND member_kind='agent' AND member_id=? AND left_at IS NULL`, roomID, agentID).Scan(&already); err != nil {
		return err
	}
	if already > 0 {
		return nil
	}
	_, err := tx.Exec(`INSERT INTO room_member(room_id,member_kind,member_id,joined_at,auto) VALUES (?,'agent',?,?,1)`, roomID, agentID, timestamp())
	return err
}
