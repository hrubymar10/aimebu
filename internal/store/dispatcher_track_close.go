package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// ErrTrackNotFound refuses a track or target that names no open routing room
// of the caller's project.
var ErrTrackNotFound = errors.New("track_not_found")

// ErrSameTrack refuses closing a track into itself.
var ErrSameTrack = errors.New("same_track")

// ErrTrackUnowned refuses a track whose assigner is not a non-revoked
// dispatcher (close_dispatcher_track has no member fallback).
var ErrTrackUnowned = errors.New("track_unowned")

// ErrTrackConflict refuses closing one track of a dispatcher that still owns
// another open routing room.
var ErrTrackConflict = errors.New("track_conflict")

// TrackConflictError lists the extra open routing rooms of the closing
// dispatcher so the lead can close them first with close_room.
type TrackConflictError struct{ Rooms []string }

func (e *TrackConflictError) Error() string {
	return "this dispatcher owns other open routing rooms (" + strings.Join(e.Rooms, ", ") + "); close the extra ones with close_room first"
}

func (e *TrackConflictError) Is(target error) bool {
	return target == ErrTrackConflict
}

// DispatcherTrackClose is the answer of close_dispatcher_track: the closed
// dispatcher and routing room, the target track and everything handed over.
type DispatcherTrackClose struct {
	DispatcherID        string      `json:"dispatcher_id"`
	RoutingRoomID       string      `json:"routing_room_id"`
	TargetDispatcherID  string      `json:"target_dispatcher_id"`
	TargetRoutingRoomID string      `json:"target_routing_room_id"`
	MovedRoomIDs        []string    `json:"moved_room_ids"`
	MovedAgentIDs       []string    `json:"moved_agent_ids"`
	MovedItemIDs        []string    `json:"moved_item_ids"`
	MovedRoundIDs       []string    `json:"moved_round_ids"`
	SupersededRoundIDs  []string    `json:"superseded_round_ids"`
	Controls            []AgentCard `json:"-"`
}

// trackCloseInfo lets closeDispatcherPairLocked replace its lead failover
// notice with the target-aware track close notice and counts.
type trackCloseInfo struct {
	targetID     string
	targetRoomID string
	rooms        int
	agents       int
	items        int
	rounds       int
}

// CloseDispatcherTrack closes one dispatcher track into another open track of
// the same project, in one transaction, as its active lead. It moves the
// dispatcher's ordinary task rooms and workers to the target, hands open
// recovery items to the target (settling items about the dispatcher and
// routing-room asks as on a stop and room close), hands open stall rounds to
// the target or supersedes those in its routing room, then closes the pair
// without a lead failover. The returned Controls (the stop card and any room
// close cards) are sent by the server after commit and only when not replayed.
func (s *Store) CloseDispatcherTrack(ctx context.Context, trackRef, targetRef, actorLeadID string, cancelCommands bool) (DispatcherTrackClose, error) {
	var out DispatcherTrackClose
	err := s.Tx(ctx, func(tx *Tx) error {
		var err error
		out, err = tx.CloseDispatcherTrack(trackRef, targetRef, actorLeadID, cancelCommands)
		return err
	})
	return out, err
}

func (tx *Tx) CloseDispatcherTrack(trackRef, targetRef, actorLeadID string, cancelCommands bool) (DispatcherTrackClose, error) {
	out := DispatcherTrackClose{MovedRoomIDs: []string{}, MovedAgentIDs: []string{}, MovedItemIDs: []string{}, MovedRoundIDs: []string{}, SupersededRoundIDs: []string{}}
	var projectID string
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT a.project_id FROM agent a JOIN role r ON r.id=a.role_id
		WHERE a.id=? AND r.cap_is_lead=1 AND a.revoked_at IS NULL AND a.desired='active' AND a.recovery_block=0 AND a.observed NOT IN ('stopped','lost')`, actorLeadID).Scan(&projectID)
	if errors.Is(err, sql.ErrNoRows) {
		return out, ErrForbidden
	}
	if err != nil {
		return out, err
	}
	routeID, _, routeOwner, err := tx.trackRoomForClose(projectID, trackRef)
	if err != nil {
		return out, err
	}
	dispatcherID := ""
	if routeOwner != "" {
		var isDispatcher int
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM agent a JOIN role r ON r.id=a.role_id
			WHERE a.id=? AND a.project_id=? AND r.role_key='dispatcher' AND a.revoked_at IS NULL)`, routeOwner, projectID).Scan(&isDispatcher); err != nil {
			return out, err
		}
		if isDispatcher == 1 {
			dispatcherID = routeOwner
		}
	}
	if dispatcherID == "" {
		return out, ErrTrackUnowned
	}
	out.DispatcherID, out.RoutingRoomID = dispatcherID, routeID

	seats, err := dispatcherCountQ(tx.ctx, tx.tx, projectID, dispatcherID)
	if err != nil {
		return out, err
	}
	if seats == 0 {
		return out, &LastDispatcherError{}
	}

	targetRoomID, _, targetOwner, err := tx.trackRoomForClose(projectID, targetRef)
	if err != nil {
		return out, err
	}
	if targetRoomID == routeID {
		return out, ErrSameTrack
	}
	if targetOwner == "" {
		return out, &TeamFlowRuleError{Detail: "the target track has no dispatcher owner; close it with close_room first"}
	}
	var targetRole, targetSlug string
	var targetHealthy bool
	err = tx.tx.QueryRowContext(tx.ctx, `SELECT r.role_key,a.slug,
		a.desired='active' AND a.recovery_block=0 AND a.revoked_at IS NULL AND a.observed NOT IN ('stopped','lost')
		FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=? AND a.project_id=? AND a.revoked_at IS NULL`, targetOwner, projectID).Scan(&targetRole, &targetSlug, &targetHealthy)
	if errors.Is(err, sql.ErrNoRows) {
		return out, &TeamFlowRuleError{Detail: "the target track has no dispatcher owner; close it with close_room first"}
	}
	if err != nil {
		return out, err
	}
	if targetRole != "dispatcher" {
		return out, &TeamFlowRuleError{Detail: "only a dispatcher can own a track"}
	}
	if targetOwner == dispatcherID {
		return out, &TeamFlowRuleError{Detail: "the target track belongs to the closing dispatcher; name another track"}
	}
	if !targetHealthy {
		return out, &TeamFlowRuleError{Detail: "the target dispatcher is not active and healthy; failover has to settle the track first"}
	}
	out.TargetDispatcherID, out.TargetRoutingRoomID = targetOwner, targetRoomID

	routingIDs, err := tx.routingRoomsForDispatcher(dispatcherID)
	if err != nil {
		return out, err
	}
	routingSet := map[string]bool{routeID: true}
	var extraRouting []string
	for _, id := range routingIDs {
		routingSet[id] = true
		if id != routeID {
			extraRouting = append(extraRouting, id)
		}
	}
	if !routingSet[routeID] {
		routingSet[routeID] = true
	}
	if len(extraRouting) > 0 {
		sort.Strings(extraRouting)
		return out, &TrackConflictError{Rooms: extraRouting}
	}

	jobs, err := tx.OpenAgentCommands(dispatcherID)
	if err != nil {
		return out, err
	}
	if len(jobs) > 0 {
		if !cancelCommands {
			return out, &AgentCommandsOpenError{Jobs: jobs}
		}
		if err := tx.CancelAgentQueuedCommands(dispatcherID, CommandCancelledBeforeStart); err != nil {
			return out, err
		}
	}

	var flowKey string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT team_flow_key FROM project WHERE id=?`, projectID).Scan(&flowKey); err != nil {
		return out, err
	}
	roots, err := tx.trackCloseRoots(projectID, dispatcherID)
	if err != nil {
		return out, err
	}
	reassignRooms := map[string]bool{}
	for _, root := range roots {
		ids, err := tx.movedTrackRoomIDs(root, projectID)
		if err != nil {
			return out, err
		}
		for _, id := range ids {
			reassignRooms[id] = true
		}
	}
	ownedRooms, err := tx.trackCloseOwnedOrdinaryRooms(projectID, dispatcherID)
	if err != nil {
		return out, err
	}
	movedRoomSet := map[string]bool{}
	for id := range reassignRooms {
		movedRoomSet[id] = true
	}
	for _, id := range ownedRooms {
		movedRoomSet[id] = true
	}

	type closeAgent struct {
		id, assigner, home, desired, observed, roleKey, cardinality string
		lead, revoked                                               bool
		hasAssigner, hasHome                                        bool
	}
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT a.id,a.assigner_agent_id,a.home_room_id,a.desired,a.observed,a.revoked_at IS NOT NULL,r.role_key,r.cap_is_lead,r.cardinality
		FROM agent a JOIN role r ON r.id=a.role_id WHERE a.project_id=? AND a.id<>? ORDER BY a.id`, projectID, dispatcherID)
	if err != nil {
		return out, err
	}
	var agents []closeAgent
	for rows.Next() {
		var a closeAgent
		var assigner, home sql.NullString
		if err := rows.Scan(&a.id, &assigner, &home, &a.desired, &a.observed, &a.revoked, &a.roleKey, &a.lead, &a.cardinality); err != nil {
			rows.Close()
			return out, err
		}
		a.assigner, a.hasAssigner = assigner.String, assigner.Valid && assigner.String != ""
		a.home, a.hasHome = home.String, home.Valid && home.String != ""
		agents = append(agents, a)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return out, err
	}
	quotaSkip := map[string]bool{}
	movingLive := 0
	movedAgentSet := map[string]bool{}
	for _, a := range agents {
		owned := a.hasAssigner && a.assigner == dispatcherID
		if owned {
			movedAgentSet[a.id] = true
		}
		if a.revoked {
			continue
		}
		core := flowCoreRole(flowKey, a.roleKey, a.lead, a.cardinality)
		inMovedHome := a.hasHome && reassignRooms[a.home]
		if inMovedHome && !core {
			movedAgentSet[a.id] = true
		}
		if (owned || inMovedHome) && !core {
			quotaSkip[a.id] = true
			if a.desired != "stopped" || a.observed != "stopped" {
				movingLive++
			}
		}
	}
	if err := tx.checkDispatcherWorkerQuotaForMove(projectID, targetOwner, movingLive, quotaSkip, flowKey); err != nil {
		return out, err
	}

	// Settle what the dispatcher itself holds first so reassignTaskRoom can
	// never hand an item about the dispatcher to the target.
	if err := tx.settleAgentInbox(dispatcherID); err != nil {
		return out, err
	}

	// Collect the open items handed to the target before any reassign bumps
	// their revision, so moved_item_ids reports every one: the dispatcher's
	// own non-routing items, and every open item of a moved worker that names
	// a manager (items routed to the people keep it).
	routingList := make([]string, 0, len(routingSet))
	for id := range routingSet {
		routingList = append(routingList, id)
	}
	sort.Strings(routingList)
	routeMarks := strings.TrimSuffix(strings.Repeat("?,", len(routingList)), ",")
	movedWorkerList := sortedKeys(movedAgentSet)
	itemSQL := `SELECT id FROM inbox_item WHERE project_id=? AND state='open' AND recovery_lead_id IS NOT NULL AND recovery_lead_id<>'' AND recovery_lead_id<>?
		AND room_id NOT IN (` + routeMarks + `)
		AND ((recovery_lead_id=? AND COALESCE(agent_id,'')<>?)`
	itemArgs := make([]any, 0, 5+len(routingList)+len(movedWorkerList))
	itemArgs = append(itemArgs, projectID, targetOwner)
	for _, id := range routingList {
		itemArgs = append(itemArgs, id)
	}
	itemArgs = append(itemArgs, dispatcherID, dispatcherID)
	if len(movedWorkerList) > 0 {
		workerMarks := strings.TrimSuffix(strings.Repeat("?,", len(movedWorkerList)), ",")
		itemSQL += ` OR agent_id IN (` + workerMarks + `)`
		for _, id := range movedWorkerList {
			itemArgs = append(itemArgs, id)
		}
	}
	itemSQL += `) ORDER BY id`
	rows, err = tx.tx.QueryContext(tx.ctx, itemSQL, itemArgs...)
	if err != nil {
		return out, err
	}
	var movedItems []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return out, err
		}
		movedItems = append(movedItems, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return out, err
	}
	out.MovedItemIDs = append(out.MovedItemIDs, movedItems...)
	if len(movedItems) > 0 {
		args := []any{targetOwner, projectID, targetOwner}
		for _, id := range movedItems {
			args = append(args, id)
		}
		if _, err := tx.Exec(`UPDATE inbox_item SET recovery_lead_id=?,rev=rev+1 WHERE project_id=? AND state='open' AND recovery_lead_id IS NOT NULL AND recovery_lead_id<>'' AND recovery_lead_id<>? AND id IN (`+marks(len(movedItems))+`)`, args...); err != nil {
			return out, err
		}
	}

	// Collect open rounds before reassign moves the ones in a moved room, so
	// moved_round_ids reports every round handed to the target.
	rows, err = tx.tx.QueryContext(tx.ctx, `SELECT assignment_message_id,room_id FROM dispatcher_round
		WHERE project_id=? AND dispatcher_id=? AND superseded_at IS NULL AND canceled_at IS NULL ORDER BY assignment_message_id`, projectID, dispatcherID)
	if err != nil {
		return out, err
	}
	type openRound struct{ id, roomID string }
	var openRounds []openRound
	for rows.Next() {
		var r openRound
		if err := rows.Scan(&r.id, &r.roomID); err != nil {
			rows.Close()
			return out, err
		}
		openRounds = append(openRounds, r)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return out, err
	}
	for _, r := range openRounds {
		if routingSet[r.roomID] {
			out.SupersededRoundIDs = append(out.SupersededRoundIDs, r.id)
		} else {
			out.MovedRoundIDs = append(out.MovedRoundIDs, r.id)
		}
	}

	for _, root := range roots {
		if _, err := tx.reassignTaskRoomNoQuota(root, targetOwner, "agent", actorLeadID); err != nil {
			return out, err
		}
	}

	// Hand over every remaining non-routing task room (closing/closed, any
	// leftover, including a non-routing flow-keyed descendant) owned by the
	// dispatcher, so failover finds no room work. Marking the ownership change
	// before each hand-over keeps the predicate exact: the rows that still name
	// the closing dispatcher are the rows the hand-over takes. The moved trees
	// already seated the target through reassignTaskRoom; these leftovers get
	// the same seating after the owner update.
	remainingHandover, err := tx.trackCloseRemainingHandoverRooms(projectID, dispatcherID)
	if err != nil {
		return out, err
	}
	leftoverRoomIDs := make([]string, 0, len(remainingHandover))
	for _, id := range remainingHandover {
		if !reassignRooms[id] {
			leftoverRoomIDs = append(leftoverRoomIDs, id)
		}
	}
	if err := tx.bumpAssignerChangedSeq("room", `project_id=? AND kind='task' AND NOT `+routingRoomKeySQL("team_flow_room_key")+` AND assigner_agent_id=?`, projectID, dispatcherID); err != nil {
		return out, err
	}
	if _, err := tx.Exec(`UPDATE room SET assigner_agent_id=? WHERE project_id=? AND kind='task' AND NOT `+routingRoomKeySQL("team_flow_room_key")+` AND assigner_agent_id=?`, targetOwner, projectID, dispatcherID); err != nil {
		return out, err
	}
	if err := tx.seatTrackOwner(leftoverRoomIDs, targetOwner); err != nil {
		return out, err
	}
	if err := tx.bumpAssignerChangedSeq("agent", `project_id=? AND assigner_agent_id=? AND id<>?`, projectID, dispatcherID, dispatcherID); err != nil {
		return out, err
	}
	if _, err := tx.Exec(`UPDATE agent SET assigner_agent_id=? WHERE project_id=? AND assigner_agent_id=? AND id<>?`, targetOwner, projectID, dispatcherID, dispatcherID); err != nil {
		return out, err
	}

	// Open stall rounds: those in a routing room are superseded; the rest move
	// to the target (reassignTaskRoom already moved those inside a moved room).
	if len(out.SupersededRoundIDs) > 0 {
		args := []any{timestamp(), dispatcherID}
		for _, id := range routingList {
			args = append(args, id)
		}
		if _, err := tx.Exec(`UPDATE dispatcher_round SET superseded_at=? WHERE dispatcher_id=? AND superseded_at IS NULL AND canceled_at IS NULL AND room_id IN (`+marks(len(routingList))+`)`, args...); err != nil {
			return out, err
		}
	}
	if len(out.MovedRoundIDs) > 0 {
		if _, err := tx.Exec(`UPDATE dispatcher_round SET dispatcher_id=? WHERE project_id=? AND dispatcher_id=? AND superseded_at IS NULL AND canceled_at IS NULL`, targetOwner, projectID, dispatcherID); err != nil {
			return out, err
		}
	}

	// Routing-room items settle or withdraw before failover runs, so a recovery
	// or question held there never moves to the target or the lead.
	for _, roomID := range routingList {
		if err := tx.settleRoomInbox(roomID); err != nil {
			return out, err
		}
		if _, err := tx.Exec(`UPDATE inbox_item SET state='withdrawn',rev=rev+1,resolved_at=? WHERE room_id=? AND state='open' AND kind IN ('question','approval')`, timestamp(), roomID); err != nil {
			return out, err
		}
	}
	if err := tx.settleAgentInbox(dispatcherID); err != nil {
		return out, err
	}

	out.MovedRoomIDs = sortedKeys(movedRoomSet)
	out.MovedAgentIDs = sortedKeys(movedAgentSet)

	// A close of a track with no open root room would otherwise never wake the
	// target; one track_reassigned note in its routing room names the counts.
	if len(roots) == 0 {
		body := fmt.Sprintf("Lead %s closed dispatcher track %s into %s: %d task room(s), %d worker(s), %d open item(s) and %d stall round(s) moved.",
			actorLeadID, dispatcherID, targetSlug, len(out.MovedRoomIDs), len(out.MovedAgentIDs), len(out.MovedItemIDs), len(out.MovedRoundIDs))
		message, err := tx.InsertMessage(Message{RoomID: targetRoomID, AuthorKind: "system", AuthorID: "system", Body: body, OnlyTargets: []string{}})
		if err != nil {
			return out, err
		}
		if _, err := tx.InsertNote(Note{AgentID: targetOwner, MessageID: message.ID, RoomID: targetRoomID, WakeReason: "track_reassigned"}); err != nil {
			return out, err
		}
	}

	trackClose := &trackCloseInfo{targetID: targetOwner, targetRoomID: targetRoomID,
		rooms: len(out.MovedRoomIDs), agents: len(out.MovedAgentIDs), items: len(out.MovedItemIDs), rounds: len(out.MovedRoundIDs)}
	closed, err := tx.closeDispatcherPairLocked(dispatcherID, actorLeadID, true, routeID, trackClose)
	if err != nil {
		return out, err
	}
	out.Controls = closed.Controls
	if closed.RoutingRoomID != "" {
		out.RoutingRoomID = closed.RoutingRoomID
	}
	return out, nil
}

// trackRoomForClose resolves a routing key or routing room id to an open
// routing room of the project.
func (tx *Tx) trackRoomForClose(projectID, ref string) (id, key, owner string, err error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", "", "", ErrTrackNotFound
	}
	trackRef := ref
	if normalized, normErr := normalizeRuntimeTrack(ref); normErr == nil && normalized != "" {
		trackRef = normalized
	}
	err = tx.tx.QueryRowContext(tx.ctx, `SELECT id,COALESCE(team_flow_room_key,''),COALESCE(assigner_agent_id,'')
		FROM room WHERE project_id=? AND kind='task' AND lifecycle='open' AND `+routingRoomKeySQL("team_flow_room_key")+`
		AND (id=? OR lower(team_flow_room_key)=lower(?))
		ORDER BY CASE WHEN id=? THEN 0 ELSE 1 END LIMIT 1`, projectID, ref, trackRef, ref).Scan(&id, &key, &owner)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", "", ErrTrackNotFound
	}
	return id, key, owner, err
}

// trackCloseRoots lists the open ordinary task rooms owned by the dispatcher
// whose parent is not another open ordinary task room owned by it: lifecycle-
// safe roots for the reassign pass (an open child of a closing parent is a root).
func (tx *Tx) trackCloseRoots(projectID, dispatcherID string) ([]string, error) {
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT r.id FROM room r
		WHERE r.project_id=? AND r.kind='task' AND COALESCE(r.team_flow_room_key,'')='' AND r.assigner_agent_id=? AND r.lifecycle='open'
		AND NOT EXISTS (SELECT 1 FROM room p WHERE p.id=r.parent_id AND p.project_id=r.project_id AND p.kind='task'
			AND COALESCE(p.team_flow_room_key,'')='' AND p.assigner_agent_id=? AND p.lifecycle='open')
		ORDER BY r.id`, projectID, dispatcherID, dispatcherID)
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

// trackCloseRemainingHandoverRooms lists the task rooms the bulk hand-over
// update matches before it runs: every non-routing task room owned by the
// dispatcher, closing/closed leftovers and non-routing flow-keyed descendants
// included (ownedOrdinaryRooms excludes the latter). The caller subtracts the
// reassign moved trees, whose rooms were seated by reassignTaskRoom.
func (tx *Tx) trackCloseRemainingHandoverRooms(projectID, dispatcherID string) ([]string, error) {
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT id FROM room WHERE project_id=? AND kind='task' AND NOT `+routingRoomKeySQL("team_flow_room_key")+` AND assigner_agent_id=? ORDER BY id`, projectID, dispatcherID)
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

func (tx *Tx) trackCloseOwnedOrdinaryRooms(projectID, dispatcherID string) ([]string, error) {
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT id FROM room WHERE project_id=? AND kind='task' AND COALESCE(team_flow_room_key,'')='' AND assigner_agent_id=? ORDER BY id`, projectID, dispatcherID)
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

func sortedKeys(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for key := range set {
		out = append(out, key)
	}
	sort.Strings(out)
	return out
}
