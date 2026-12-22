package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// RoomReassign is the answer of reassign_room: the reassigned top room, the
// worker count kept for compatibility, and the rooms, workers and open inbox
// items handed to the target dispatcher.
type RoomReassign struct {
	RoomID        string   `json:"room_id"`
	Moved         int      `json:"moved"`
	MovedRoomIDs  []string `json:"moved_room_ids"`
	MovedAgentIDs []string `json:"moved_agent_ids"`
	MovedItemIDs  []string `json:"moved_item_ids"`
}

// ReassignTaskRoom hands a task room and all its workers from one track to another dispatcher. Only an active lead
// may do it: after a failover the lead owns the room, or a lead may rebalance rooms between live dispatchers. The
// room's whole worker set moves in the same transaction (workers are never moved between tracks one by one), open
// inbox items and stall rounds naming the previous owner move with them, and the new owner is woken in the room.
// A move that would exceed the target dispatcher's worker quota is refused before any row changes.
func (s *Store) ReassignTaskRoom(ctx context.Context, roomID, targetDispatcherID, actorLeadID string) (RoomReassign, error) {
	var out RoomReassign
	err := s.Tx(ctx, func(tx *Tx) error {
		var err error
		out, err = tx.ReassignTaskRoom(roomID, targetDispatcherID, actorLeadID)
		return err
	})
	return out, err
}

// ReassignTaskRoomByPerson lets a project owner or operator move a task room's track from the room panel. The
// store checks the person's membership and the room notice names their login, like the agent lead's notice.
func (s *Store) ReassignTaskRoomByPerson(ctx context.Context, roomID, targetDispatcherID, actorUserID string) (RoomReassign, error) {
	var out RoomReassign
	err := s.Tx(ctx, func(tx *Tx) error {
		var err error
		out, err = tx.reassignTaskRoom(roomID, targetDispatcherID, "person", actorUserID)
		return err
	})
	return out, err
}

func (tx *Tx) ReassignTaskRoom(roomID, targetDispatcherID, actorLeadID string) (RoomReassign, error) {
	return tx.reassignTaskRoom(roomID, targetDispatcherID, "agent", actorLeadID)
}

// ReassignTaskRoomByPerson is the person route's transaction form: the actor must be a current owner or operator of the room's project.
func (tx *Tx) ReassignTaskRoomByPerson(roomID, targetDispatcherID, actorUserID string) (RoomReassign, error) {
	return tx.reassignTaskRoom(roomID, targetDispatcherID, "person", actorUserID)
}

func (tx *Tx) reassignTaskRoom(roomID, targetRef, actorKind, actorID string) (RoomReassign, error) {
	return tx.reassignTaskRoomWithQuota(roomID, targetRef, actorKind, actorID, true)
}

// reassignTaskRoomNoQuota is the internal track-close variant: the caller runs
// one aggregate quota check over every worker that moves before changing any
// row, so the per-subtree check here would count the same worker again.
func (tx *Tx) reassignTaskRoomNoQuota(roomID, targetRef, actorKind, actorID string) (RoomReassign, error) {
	return tx.reassignTaskRoomWithQuota(roomID, targetRef, actorKind, actorID, false)
}

func (tx *Tx) reassignTaskRoomWithQuota(roomID, targetRef, actorKind, actorID string, checkQuota bool) (RoomReassign, error) {
	var projectID, kind, roomKey, oldAssigner, lifecycle, roomTitle string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT project_id,kind,COALESCE(team_flow_room_key,''),COALESCE(assigner_agent_id,''),lifecycle,COALESCE(title,'') FROM room WHERE id=?`, roomID).Scan(&projectID, &kind, &roomKey, &oldAssigner, &lifecycle, &roomTitle); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return RoomReassign{}, ErrForbidden
		}
		return RoomReassign{}, err
	}
	if kind != "task" || roomKey != "" {
		return RoomReassign{}, ErrFlowRoom
	}
	if lifecycle != "open" {
		return RoomReassign{}, ErrInvalidTransition
	}
	actorName := ""
	if actorKind == "person" {
		var role, login string
		err := tx.tx.QueryRowContext(tx.ctx, `SELECT m.role,u.login FROM membership m JOIN user u ON u.id=m.user_id
			WHERE m.project_id=? AND m.user_id=? AND u.disabled_at IS NULL`, projectID, actorID).Scan(&role, &login)
		if errors.Is(err, sql.ErrNoRows) {
			return RoomReassign{}, ErrForbidden
		}
		if err != nil {
			return RoomReassign{}, err
		}
		if role != "owner" && role != "operator" {
			return RoomReassign{}, ErrForbidden
		}
		actorName = login
	} else {
		var actorLead, actorHealthy bool
		err := tx.tx.QueryRowContext(tx.ctx, `SELECT r.cap_is_lead,a.slug,
			a.desired='active' AND a.recovery_block=0 AND a.revoked_at IS NULL AND a.observed NOT IN ('stopped','lost')
			FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=? AND a.project_id=?`, actorID, projectID).Scan(&actorLead, &actorName, &actorHealthy)
		if errors.Is(err, sql.ErrNoRows) {
			return RoomReassign{}, ErrForbidden
		}
		if err != nil {
			return RoomReassign{}, err
		}
		if !actorLead || !actorHealthy {
			return RoomReassign{}, ErrForbidden
		}
	}
	var targetDispatcherID, targetRole, targetSlug string
	var targetHealthy bool
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT a.id,r.role_key,a.slug,
		CASE WHEN a.desired='active' AND a.recovery_block=0 AND a.revoked_at IS NULL AND a.observed NOT IN ('stopped','lost') THEN 1 ELSE 0 END
		FROM agent a JOIN role r ON r.id=a.role_id
		WHERE a.project_id=? AND a.revoked_at IS NULL AND (a.id=? OR lower(a.slug)=lower(?))
		ORDER BY CASE WHEN a.id=? THEN 0 ELSE 1 END LIMIT 1`, projectID, targetRef, targetRef, targetRef).Scan(&targetDispatcherID, &targetRole, &targetSlug, &targetHealthy)
	if errors.Is(err, sql.ErrNoRows) {
		return RoomReassign{}, &TeamFlowRuleError{Detail: "the target dispatcher does not exist in this project"}
	}
	if err != nil {
		return RoomReassign{}, err
	}
	if targetRole != "dispatcher" {
		return RoomReassign{}, &TeamFlowRuleError{Detail: "only a dispatcher can own a track"}
	}
	if !targetHealthy {
		return RoomReassign{}, &TeamFlowRuleError{Detail: "the target dispatcher is not active and healthy; failover has to settle the track first"}
	}
	var flowKey string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT team_flow_key FROM project WHERE id=?`, projectID).Scan(&flowKey); err != nil {
		return RoomReassign{}, err
	}
	movedRoomIDs, err := tx.movedTrackRoomIDs(roomID, projectID)
	if err != nil {
		return RoomReassign{}, err
	}
	if len(movedRoomIDs) == 0 {
		return RoomReassign{}, ErrFlowRoom
	}
	roomPlaceholders := strings.TrimSuffix(strings.Repeat("?,", len(movedRoomIDs)), ",")
	roomArgs := func(prefix ...any) []any {
		args := append([]any{}, prefix...)
		for _, id := range movedRoomIDs {
			args = append(args, id)
		}
		return args
	}
	// The same moved-room predicate selects the workers, rounds and items that follow the track: a flow-keyed
	// descendant is not part of it, while a nested ordinary child room is.
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT DISTINCT a.id,a.slug,r.role_key,r.cap_is_lead,r.cardinality,a.desired,a.observed
		FROM agent a JOIN role r ON r.id=a.role_id JOIN room rm ON rm.id=a.home_room_id
		WHERE a.project_id=? AND a.revoked_at IS NULL AND rm.id IN (`+roomPlaceholders+`) ORDER BY a.id`, roomArgs(projectID)...)
	if err != nil {
		return RoomReassign{}, err
	}
	movingIDs := map[string]bool{}
	movingLive := 0
	for rows.Next() {
		var id, slug, roleKey, cardinality, desired, observed string
		var lead bool
		if err := rows.Scan(&id, &slug, &roleKey, &lead, &cardinality, &desired, &observed); err != nil {
			rows.Close()
			return RoomReassign{}, err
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
		return RoomReassign{}, err
	}
	repeating := oldAssigner == targetDispatcherID
	if !repeating && checkQuota {
		if err := tx.checkDispatcherWorkerQuotaForMove(projectID, targetDispatcherID, movingLive, movingIDs, flowKey); err != nil {
			return RoomReassign{}, err
		}
	}
	movedIDS := make([]string, 0, len(movingIDs))
	for id := range movingIDs {
		movedIDS = append(movedIDS, id)
	}
	sort.Strings(movedIDS)
	out := RoomReassign{
		RoomID:        roomID,
		Moved:         len(movedIDS),
		MovedRoomIDs:  movedRoomIDs,
		MovedAgentIDs: movedIDS,
		MovedItemIDs:  []string{},
	}
	// Collect the open items this move hands to the target before any update
	// bumps their revision: every open item of a moved worker that names a
	// manager, and every open item in the moved rooms naming the previous
	// owner (a foreign worker's ask keeps its manager).
	movedItemSet := map[string]bool{}
	rows, err = tx.tx.QueryContext(tx.ctx, `SELECT id FROM inbox_item WHERE project_id=? AND state='open' AND recovery_lead_id IS NOT NULL AND recovery_lead_id<>'' AND recovery_lead_id=? AND recovery_lead_id<>? AND room_id IN (`+roomPlaceholders+`) ORDER BY id`,
		roomArgs(projectID, oldAssigner, targetDispatcherID)...)
	if err != nil {
		return RoomReassign{}, err
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return RoomReassign{}, err
		}
		movedItemSet[id] = true
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return RoomReassign{}, err
	}
	if len(movedIDS) > 0 {
		agentMarks := strings.TrimSuffix(strings.Repeat("?,", len(movedIDS)), ",")
		itemArgs := make([]any, 0, 2+len(movedIDS))
		itemArgs = append(itemArgs, projectID, targetDispatcherID)
		for _, id := range movedIDS {
			itemArgs = append(itemArgs, id)
		}
		rows, err = tx.tx.QueryContext(tx.ctx, `SELECT id FROM inbox_item WHERE project_id=? AND state='open' AND recovery_lead_id IS NOT NULL AND recovery_lead_id<>'' AND recovery_lead_id<>? AND agent_id IN (`+agentMarks+`) ORDER BY id`, itemArgs...)
		if err != nil {
			return RoomReassign{}, err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return RoomReassign{}, err
			}
			movedItemSet[id] = true
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return RoomReassign{}, err
		}
	}
	for id := range movedItemSet {
		out.MovedItemIDs = append(out.MovedItemIDs, id)
	}
	sort.Strings(out.MovedItemIDs)
	if _, err := tx.Exec(`UPDATE room SET assigner_agent_id=? WHERE project_id=? AND id IN (`+roomPlaceholders+`)`, roomArgs(targetDispatcherID, projectID)...); err != nil {
		return RoomReassign{}, err
	}
	// The move is an ownership change: assignment evidence older than it stops
	// routing wakes to the previous assigner.
	if err := tx.bumpAssignerChangedSeq("room", `project_id=? AND id IN (`+roomPlaceholders+`)`, roomArgs(projectID)...); err != nil {
		return RoomReassign{}, err
	}
	// Every open stall round in the moved room tree belongs to the track, whatever dispatcher declared it.
	if _, err := tx.Exec(`UPDATE dispatcher_round SET dispatcher_id=? WHERE project_id=? AND room_id IN (`+roomPlaceholders+`) AND superseded_at IS NULL AND canceled_at IS NULL`, roomArgs(targetDispatcherID, projectID)...); err != nil {
		return RoomReassign{}, err
	}
	if len(movedIDS) > 0 {
		agentPlaceholders := strings.TrimSuffix(strings.Repeat("?,", len(movedIDS)), ",")
		agentArgs := func(prefix ...any) []any {
			args := append([]any{}, prefix...)
			for _, id := range movedIDS {
				args = append(args, id)
			}
			return args
		}
		if _, err := tx.Exec(`UPDATE agent SET assigner_agent_id=? WHERE project_id=? AND id IN (`+agentPlaceholders+`)`, agentArgs(targetDispatcherID, projectID)...); err != nil {
			return RoomReassign{}, err
		}
		if err := tx.bumpAssignerChangedSeq("agent", `project_id=? AND id IN (`+agentPlaceholders+`)`, agentArgs(projectID)...); err != nil {
			return RoomReassign{}, err
		}
		// Every open item of a moved worker follows the track: the worker's
		// manager changes, so its ask changes with it, whatever manager it
		// names today (a healing repeat re-owns drifted rows too). An item
		// routed to the people stays there.
		if _, err := tx.Exec(`UPDATE inbox_item SET recovery_lead_id=?,rev=rev+1 WHERE project_id=? AND state='open' AND recovery_lead_id IS NOT NULL AND recovery_lead_id<>'' AND recovery_lead_id<>? AND agent_id IN (`+agentPlaceholders+`)`, agentArgs(targetDispatcherID, projectID, targetDispatcherID)...); err != nil {
			return RoomReassign{}, err
		}
	}
	// Open items in the moved rooms follow the track only when they name the previous owner (the track's old
	// dispatcher, or the lead while the lead owns the track after a failover): a visiting worker's open ask in the
	// room — its manager route is not the previous owner — keeps its answerer. Bump rev only on change.
	if _, err := tx.Exec(`UPDATE inbox_item SET recovery_lead_id=?,rev=rev+1 WHERE project_id=? AND state='open' AND recovery_lead_id IS NOT NULL AND recovery_lead_id<>'' AND recovery_lead_id=? AND recovery_lead_id<>? AND room_id IN (`+roomPlaceholders+`)`, roomArgs(targetDispatcherID, projectID, oldAssigner, targetDispatcherID)...); err != nil {
		return RoomReassign{}, err
	}
	if err := tx.seatTrackOwner(movedRoomIDs, targetDispatcherID); err != nil {
		return RoomReassign{}, err
	}
	if repeating {
		return out, nil
	}
	notice := fmt.Sprintf("Lead %s handed this task room to dispatcher %s; %d worker%s moved with it.", actorName, targetSlug, len(movedIDS), spawnPlural(len(movedIDS)))
	if actorKind == "person" {
		notice = fmt.Sprintf("Person %s handed this task room to dispatcher %s; %d worker%s moved with it.", actorName, targetSlug, len(movedIDS), spawnPlural(len(movedIDS)))
	}
	notice, err = tx.trackHandoffNotice(projectID, oldAssigner, targetDispatcherID, notice, movedRoomIDs)
	if err != nil {
		return RoomReassign{}, err
	}
	message, err := tx.InsertMessage(Message{RoomID: roomID, AuthorKind: "system", AuthorID: "system", OnlyTargets: []string{},
		Body: notice})
	if err != nil {
		return RoomReassign{}, err
	}
	if _, err := tx.InsertNote(Note{AgentID: targetDispatcherID, MessageID: message.ID, RoomID: roomID, WakeReason: "track_reassigned"}); err != nil {
		return RoomReassign{}, err
	}
	if err := tx.noteOldTrackOwner(projectID, oldAssigner, targetDispatcherID, targetSlug, roomID, roomTitle); err != nil {
		return RoomReassign{}, err
	}
	fromOwner := oldAssigner
	if fromOwner == "" {
		fromOwner = "lead"
	}
	if _, err := tx.AppendEvent(Event{Kind: "track_reassigned", ProjectID: projectID, RoomID: roomID,
		PayloadJSON: payloadJSON(map[string]string{"room_id": roomID, "from": fromOwner, "to": targetDispatcherID, "actor_id": actorID, "workers": fmt.Sprint(len(movedIDS))})}); err != nil {
		return RoomReassign{}, err
	}
	return out, nil
}

// movedTrackRoomIDs lists the task room and its descendants that a track move re-owns (rooms with no flow key).
func (tx *Tx) movedTrackRoomIDs(roomID, projectID string) ([]string, error) {
	rows, err := tx.tx.QueryContext(tx.ctx, `WITH RECURSIVE descendants(id) AS (
			SELECT id FROM room WHERE id=? AND project_id=? UNION ALL
			SELECT r.id FROM room r JOIN descendants d ON r.parent_id=d.id WHERE r.project_id=?
		)
		SELECT d.id FROM descendants d JOIN room r ON r.id=d.id
		WHERE r.project_id=? AND COALESCE(r.team_flow_room_key,'')='' ORDER BY d.id`, roomID, projectID, projectID, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// seatTrackOwner gives every listed room the same hand-over seating: every other
// dispatcher still actively seated leaves (RemoveMember keeps its room_member_left
// and notes_dropped audit events), then the target joins quietly as a track owner.
// Duplicate room IDs are ignored and an empty list is a no-op.
func (tx *Tx) seatTrackOwner(roomIDs []string, targetID string) error {
	if len(roomIDs) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(roomIDs))
	unique := make([]string, 0, len(roomIDs))
	for _, id := range roomIDs {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		unique = append(unique, id)
	}
	if len(unique) == 0 {
		return nil
	}
	sort.Strings(unique)
	roomPlaceholders := strings.TrimSuffix(strings.Repeat("?,", len(unique)), ",")
	args := make([]any, 0, 1+len(unique))
	args = append(args, targetID)
	for _, id := range unique {
		args = append(args, id)
	}
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT DISTINCT m.room_id,m.member_id FROM room_member m
		JOIN agent a ON a.id=m.member_id JOIN role r ON r.id=a.role_id
		WHERE m.member_kind='agent' AND m.left_at IS NULL AND r.role_key='dispatcher' AND m.member_id<>?
		AND m.room_id IN (`+roomPlaceholders+`) ORDER BY m.room_id,m.member_id`, args...)
	if err != nil {
		return err
	}
	type staleMember struct{ roomID, agentID string }
	var stale []staleMember
	for rows.Next() {
		var item staleMember
		if err := rows.Scan(&item.roomID, &item.agentID); err != nil {
			rows.Close()
			return err
		}
		stale = append(stale, item)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, item := range stale {
		if err := tx.RemoveMember(item.roomID, "agent", item.agentID); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	for _, roomID := range unique {
		if err := tx.addTrackOwnerMember(roomID, targetID); err != nil {
			return err
		}
	}
	return nil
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

const dispatcherHandoffRecentMessages = 20

// trackHandoffNotice appends the bounded hand-off context to the moved-room notice: the latest messages addressed to
// the outgoing owner in the moved rooms, and every open inbox item of those rooms.
func (tx *Tx) trackHandoffNotice(projectID, oldAssigner, targetDispatcherID, notice string, movedRoomIDs []string) (string, error) {
	oldOwner := oldAssigner
	if oldOwner == "" {
		lead, err := projectLeadID(tx.ctx, tx.tx, projectID, "")
		if err != nil {
			return "", err
		}
		oldOwner = lead
	}
	var recent []string
	if oldOwner != "" && len(movedRoomIDs) > 0 {
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(movedRoomIDs)), ",")
		args := []any{oldOwner}
		for _, id := range movedRoomIDs {
			args = append(args, id)
		}
		args = append(args, oldOwner, dispatcherHandoffRecentMessages)
		rows, err := tx.tx.QueryContext(tx.ctx, `SELECT m.id FROM message m
			WHERE EXISTS (SELECT 1 FROM json_each(m.targets_json) t WHERE t.value=?)
			AND m.room_id IN (`+placeholders+`) AND COALESCE(m.author_id,'')<>?
			ORDER BY m.seq DESC, m.id DESC LIMIT ?`, args...)
		if err != nil {
			return "", err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return "", err
			}
			recent = append(recent, id)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return "", err
		}
	}
	items := []string{}
	if len(movedRoomIDs) > 0 {
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(movedRoomIDs)), ",")
		args := []any{projectID}
		for _, id := range movedRoomIDs {
			args = append(args, id)
		}
		rows, err := tx.tx.QueryContext(tx.ctx, `SELECT id FROM inbox_item WHERE project_id=? AND state='open' AND room_id IN (`+placeholders+`) ORDER BY id`, args...)
		if err != nil {
			return "", err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return "", err
			}
			items = append(items, id)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return "", err
		}
	}
	var b strings.Builder
	b.WriteString(notice)
	fmt.Fprintf(&b, "\n\nRecent messages in the moved rooms whose frozen targets name the previous owner %s (latest %d by sequence):", oldOwner, dispatcherHandoffRecentMessages)
	if len(recent) > 0 {
		for _, id := range recent {
			b.WriteString("\n- " + id)
		}
	} else {
		b.WriteString(" none.")
	}
	if len(items) > 0 {
		b.WriteString("\n\nOpen inbox items in the moved rooms: " + strings.Join(items, ", "))
	} else {
		b.WriteString("\n\nOpen inbox items in the moved rooms: none.")
	}
	return b.String(), nil
}

// noteOldTrackOwner records a left-track note for the outgoing dispatcher in a room it still receives from: its open
// routing room, else its home or another open room it is an active member of.
func (tx *Tx) noteOldTrackOwner(projectID, oldAssigner, targetDispatcherID, targetSlug, roomID, roomTitle string) error {
	if oldAssigner == "" || oldAssigner == targetDispatcherID {
		return nil
	}
	var roleKey string
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT r.role_key FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=? AND a.project_id=?`, oldAssigner, projectID).Scan(&roleKey)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if roleKey != "dispatcher" {
		return nil
	}
	noteRoom, err := tx.dispatcherTrackNoteRoom(projectID, oldAssigner)
	if err != nil {
		return err
	}
	if noteRoom == "" {
		return nil
	}
	body := fmt.Sprintf("Task room %s (%s) has left your track and now belongs to dispatcher %s.", roomID, roomTitle, targetSlug)
	message, err := tx.InsertMessage(Message{RoomID: noteRoom, AuthorKind: "system", AuthorID: "system", OnlyTargets: []string{}, Body: body})
	if err != nil {
		return err
	}
	_, err = tx.InsertNote(Note{AgentID: oldAssigner, MessageID: message.ID, RoomID: noteRoom, WakeReason: "track_reassigned"})
	return err
}

func (tx *Tx) dispatcherTrackNoteRoom(projectID, agentID string) (string, error) {
	queries := []string{
		`SELECT id FROM room WHERE project_id=? AND kind='task' AND lifecycle='open' AND ` + routingRoomKeySQL("team_flow_room_key") + ` AND assigner_agent_id=? ORDER BY id LIMIT 1`,
		`SELECT r.id FROM room r JOIN agent a ON a.home_room_id=r.id WHERE a.id=? AND a.project_id=? AND r.lifecycle='open' ORDER BY r.id LIMIT 1`,
		`SELECT r.id FROM room r JOIN room_member m ON m.room_id=r.id AND m.member_kind='agent' AND m.member_id=? AND m.left_at IS NULL WHERE r.project_id=? AND r.lifecycle='open' ORDER BY r.id LIMIT 1`,
		`SELECT id FROM room WHERE project_id=? AND kind='task' AND ` + routingRoomKeySQL("team_flow_room_key") + ` AND assigner_agent_id=? ORDER BY id LIMIT 1`,
		`SELECT home_room_id FROM agent WHERE id=? AND project_id=? AND home_room_id IS NOT NULL`,
	}
	args := [][2]string{{projectID, agentID}, {agentID, projectID}, {agentID, projectID}, {projectID, agentID}, {agentID, projectID}}
	for i, query := range queries {
		var roomID string
		err := tx.tx.QueryRowContext(tx.ctx, query, args[i][0], args[i][1]).Scan(&roomID)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return "", err
		}
		return roomID, nil
	}
	return "", nil
}
