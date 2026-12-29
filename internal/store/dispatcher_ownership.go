package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// routingRoomKeySQL builds the one SQL predicate for a routing-room key:
// the default routing room or a named track with the required routing- prefix.
// The column is a trusted SQL fragment naming a room.team_flow_room_key column.
func routingRoomKeySQL(column string) string {
	return "(" + column + "='" + routingRoomKey + "' OR substr(" + column + ",1,8)='" + routingRoomKeyPrefix + "')"
}

// projectLeadID picks the project's lead in a stable id order, without
// consulting creation order, activity, or the flow key. Empty when the
// project has no lead agent.
func projectLeadID(ctx context.Context, q rowQuerier, projectID, exclude string) (string, error) {
	var id string
	err := q.QueryRowContext(ctx, `SELECT a.id FROM agent a JOIN role r ON r.id=a.role_id
		WHERE a.project_id=? AND a.id<>? AND (r.cap_is_lead=1 OR r.role_key='leader') AND a.revoked_at IS NULL
		ORDER BY a.id LIMIT 1`, projectID, exclude).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// storedAgentOwner returns an agent's stored assigner_agent_id as it is: empty
// when a person spawned the agent (or the backfill could not pick an owner).
// Management reach still treats NULL as lead-owned through ownerOfAgent, while
// ask/idle routing requires an explicit durable owner.
func storedAgentOwner(ctx context.Context, q rowQuerier, agentID string) (projectID, owner string, err error) {
	err = q.QueryRowContext(ctx, `SELECT project_id,COALESCE(assigner_agent_id,'') FROM agent WHERE id=?`, agentID).Scan(&projectID, &owner)
	return projectID, owner, err
}

// ownerOfAgent returns the durable owner of an agent for management reach: its
// stored assigner_agent_id when set, otherwise the project's lead (NULL is
// owned by the lead). It never consults created_by, the flow key, or dispatcher
// age. Ask and idle routing read storedAgentOwner instead: a person-spawned
// agent has no durable owner.
func ownerOfAgent(ctx context.Context, q rowQuerier, agentID string) (string, error) {
	projectID, owner, err := storedAgentOwner(ctx, q, agentID)
	if err != nil {
		return "", err
	}
	if owner != "" {
		return owner, nil
	}
	return projectLeadID(ctx, q, projectID, agentID)
}

// ownerOfRoom returns the durable owner of a room: its stored
// assigner_agent_id when set, otherwise the project's lead (NULL is owned by
// the lead).
func ownerOfRoom(ctx context.Context, q rowQuerier, roomID string) (string, error) {
	var projectID, owner string
	if err := q.QueryRowContext(ctx, `SELECT project_id,COALESCE(assigner_agent_id,'') FROM room WHERE id=?`, roomID).Scan(&projectID, &owner); err != nil {
		return "", err
	}
	if owner != "" {
		return owner, nil
	}
	return projectLeadID(ctx, q, projectID, "")
}

type managementActor struct {
	projectID, role, flowKey, desired string
	lead, canSpawn, revoked           bool
}

func loadManagementActor(ctx context.Context, q rowQuerier, actorID string) (managementActor, error) {
	var a managementActor
	err := q.QueryRowContext(ctx, `SELECT a.project_id,r.role_key,p.team_flow_key,a.desired,r.cap_is_lead,r.cap_can_spawn,a.revoked_at IS NOT NULL
		FROM agent a JOIN role r ON r.id=a.role_id JOIN project p ON p.id=a.project_id WHERE a.id=?`, actorID).
		Scan(&a.projectID, &a.role, &a.flowKey, &a.desired, &a.lead, &a.canSpawn, &a.revoked)
	if errors.Is(err, sql.ErrNoRows) {
		return a, ErrForbidden
	}
	return a, err
}

// ErrRoomNotOwned is the room-ownership refusal for an active dispatcher (or
// flow coordinator) that acts on a room whose durable assigner_agent_id names
// another coordinator: the lead's, or another track's. It wraps ErrForbidden,
// so every generic forbidden branch and test keeps matching, while the spawn,
// add and close tool handlers can answer with the gate that actually failed
// instead of a bare forbidden.
var ErrRoomNotOwned = fmt.Errorf("room owned by another coordinator: %w", ErrForbidden)

// agentMayManage is the single management predicate for agent and room
// actions: the lead keeps project-wide reach, while every other actor (a
// dispatcher or a flow coordinator) acts only on an agent or room whose
// durable assigner_agent_id is itself. A mismatched project or an inactive,
// revoked or non-managing actor is ErrForbidden.
func (tx *Tx) agentMayManage(actorID, targetKind, targetID, action string) error {
	return agentMayManageQ(tx.ctx, tx.tx, actorID, targetKind, targetID, action)
}

func agentMayManageQ(ctx context.Context, q rowQuerier, actorID, targetKind, targetID, action string) error {
	actor, err := loadManagementActor(ctx, q, actorID)
	if err != nil {
		return err
	}
	if actor.revoked || actor.desired != "active" || (!actor.lead && actor.role != "dispatcher") {
		return ErrForbidden
	}
	var targetProject, owner string
	switch targetKind {
	case "agent":
		if err := q.QueryRowContext(ctx, `SELECT project_id FROM agent WHERE id=?`, targetID).Scan(&targetProject); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return sql.ErrNoRows
			}
			return err
		}
		if targetProject != actor.projectID {
			return ErrForbidden
		}
		if actor.lead {
			return nil
		}
		owner, err = ownerOfAgent(ctx, q, targetID)
	case "room":
		var roomKind, roomKey, roomTitle, roomPurpose string
		if err := q.QueryRowContext(ctx, `SELECT project_id,kind,COALESCE(team_flow_room_key,''),title,COALESCE(purpose,'') FROM room WHERE id=?`, targetID).
			Scan(&targetProject, &roomKind, &roomKey, &roomTitle, &roomPurpose); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return sql.ErrNoRows
			}
			return err
		}
		if targetProject != actor.projectID {
			return ErrForbidden
		}
		if actor.lead {
			return nil
		}
		// Every dispatcher may spawn into the flow's shared general room, even
		// though its durable owner is the lead: the flow's spawn rules admit it.
		if action == "spawn" && flowRoomKind(roomKind, roomKey, roomTitle, roomPurpose) == "general" &&
			flowManages(actor.flowKey, actor.role, actor.lead, actor.canSpawn) {
			return nil
		}
		owner, err = ownerOfRoom(ctx, q, targetID)
	default:
		return ErrForbidden
	}
	if err != nil {
		return err
	}
	if owner == "" || owner != actorID {
		if targetKind == "room" {
			return ErrRoomNotOwned
		}
		return ErrForbidden
	}
	return nil
}

// AgentMayManageAgent exposes agentMayManage for server handlers that gate a
// cross-agent tool surface before entering their own transaction.
func (s *Store) AgentMayManageAgent(ctx context.Context, actorID, targetID, action string) error {
	return s.Tx(ctx, func(tx *Tx) error {
		return tx.agentMayManage(actorID, "agent", targetID, action)
	})
}

// AgentMayManageRoom exposes agentMayManage for server handlers that gate a
// room tool surface.
func (s *Store) AgentMayManageRoom(ctx context.Context, actorID, roomID, action string) error {
	return s.Tx(ctx, func(tx *Tx) error {
		return tx.agentMayManage(actorID, "room", roomID, action)
	})
}

// dispatcherUnavailableSQL is the one predicate for a dispatcher that cannot
// act for its track right now: its desired state is not active, it is
// recovery-blocked or revoked, or it is observed stopped or lost. It expects
// the agent row aliased as a. The failover sweep, its drain predicate and the
// lead's authority over an unavailable track's workers all share it.
const dispatcherUnavailableSQL = `(a.desired<>'active' OR a.recovery_block<>0 OR a.revoked_at IS NOT NULL OR a.observed IN ('stopped','lost'))`

// healthyManager reports whether owner may currently take a recovery, ask,
// idle or stop notice: active, not recovery-blocked, not revoked, and for the
// idle/stop path not observed stopped or lost. checkObserved selects the
// narrower live predicate.
func (tx *Tx) healthyManager(agentID string, checkObserved bool) (bool, error) {
	if agentID == "" {
		return false, nil
	}
	query := `SELECT EXISTS(SELECT 1 FROM agent a JOIN role r ON r.id=a.role_id
		WHERE a.id=? AND a.desired='active' AND a.recovery_block=0 AND a.revoked_at IS NULL
		AND (r.cap_is_lead=1 OR r.cap_can_spawn=1)`
	if checkObserved {
		query += ` AND a.observed NOT IN ('stopped','lost')`
	}
	query += `)`
	var ok bool
	err := tx.tx.QueryRowContext(tx.ctx, query, agentID).Scan(&ok)
	return ok, err
}

// resolveManagerOwner returns the durable owner of a worker when it is a
// healthy manager, otherwise the project's healthy active lead (failover); a
// NULL stored owner falls through to the healthy active lead. Recovery uses
// this; ask and idle routing use resolveDurableManagerOwner, where a person-
// spawned agent with no durable owner gets no manager.
// For the idle and stop paths observed stopped/lost also disqualifies the
// owner, per checkObserved.
func (tx *Tx) resolveManagerOwner(projectID, workerID string, checkObserved bool) (string, error) {
	_, owner, err := storedAgentOwner(tx.ctx, tx.tx, workerID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		return "", err
	}
	return tx.resolveManagerOwnerFrom(projectID, workerID, owner, checkObserved)
}

// resolveDurableManagerOwner is resolveManagerOwner for ask and idle routing: an
// agent with no stored durable owner (a person spawned it, or the backfill left
// it ambiguous) has no manager and gets no handover or idle notice, even when
// the project has an active lead. An agent another agent spawned, or one a
// failover handed to the lead, has an explicit durable owner and falls back to
// the project's healthy active lead when that owner is unavailable.
func (tx *Tx) resolveDurableManagerOwner(projectID, workerID string, checkObserved bool) (string, error) {
	_, owner, err := storedAgentOwner(tx.ctx, tx.tx, workerID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		return "", err
	}
	if owner == "" {
		return "", nil
	}
	return tx.resolveManagerOwnerFrom(projectID, workerID, owner, checkObserved)
}

func (tx *Tx) resolveManagerOwnerFrom(projectID, workerID, owner string, checkObserved bool) (string, error) {
	if owner != "" && owner != workerID {
		ok, err := tx.healthyManager(owner, checkObserved)
		if err != nil {
			return "", err
		}
		if ok {
			return owner, nil
		}
	}
	var leadID string
	query := `SELECT a.id FROM agent a JOIN role r ON r.id=a.role_id
		WHERE a.project_id=? AND a.id<>? AND (r.cap_is_lead=1 OR r.role_key='leader') AND a.desired='active'
		AND a.recovery_block=0 AND a.revoked_at IS NULL`
	if checkObserved {
		query += ` AND a.observed NOT IN ('stopped','lost')`
	}
	query += ` ORDER BY a.id LIMIT 1`
	err := tx.tx.QueryRowContext(tx.ctx, query, projectID, workerID).Scan(&leadID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return leadID, err
}

func (tx *Tx) backfillCandidateIDs(projectID string) (map[string]bool, map[string]bool, error) {
	c, err := loadBackfillCandidates(tx.ctx, tx.tx, projectID)
	return c.dispatchers, c.leads, err
}

// inferAgentOwner chooses the assigner_agent_id for a newly created agent: an
// agent creator owns it directly (the lead when a dispatcher is created by the
// lead, that dispatcher when it spawns a worker); a person-created agent has no
// durable owner and stays NULL, so its asks go to people and no idle notice
// fires. Leads and advisors stay NULL.
func (tx *Tx) inferAgentOwner(projectID, createdBy, roleKey string, isLead bool) (string, error) {
	var system int
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT system FROM project WHERE id=?`, projectID).Scan(&system); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		return "", err
	}
	if system == 1 || projectID == AgentDMProjectID || isLead || roleKey == "advisor" {
		return "", nil
	}
	if createdBy != "" {
		var isAgent int
		err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM agent WHERE id=? AND project_id=?)`, createdBy, projectID).Scan(&isAgent)
		if err != nil {
			return "", err
		}
		if isAgent == 1 {
			return createdBy, nil
		}
	}
	return "", nil
}

// inferTaskRoomOwner chooses the assigner_agent_id for a newly created open
// task room: an agent creator owns it directly — in a research room only a
// non-lead one, so a dispatcher track owns the research rooms it opens while
// a lead-created research room stays NULL and follows whoever is lead later.
// A person-created research room stays NULL too. A person-created task room
// in a single-dispatcher project goes to that dispatcher, else the sole lead,
// else stays NULL. Home, general, dm and flow rooms stay NULL until their
// owner is installed.
func (tx *Tx) inferTaskRoomOwner(projectID, createdBy, kind, purpose, title string) (string, error) {
	if kind != "task" || purpose == RoomPurposeGeneral || title == GeneralRoomTitle {
		return "", nil
	}
	var system int
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT system FROM project WHERE id=?`, projectID).Scan(&system); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		return "", err
	}
	if system == 1 || projectID == AgentDMProjectID {
		return "", nil
	}
	if createdBy != "" {
		var isAgent int
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM agent WHERE id=? AND project_id=?)`, createdBy, projectID).Scan(&isAgent); err != nil {
			return "", err
		}
		if isAgent == 1 {
			if purpose == RoomPurposeResearch {
				var leadCap bool
				if err := tx.tx.QueryRowContext(tx.ctx, `SELECT r.cap_is_lead FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=?`, createdBy).Scan(&leadCap); err != nil {
					return "", err
				}
				if leadCap {
					return "", nil
				}
			}
			return createdBy, nil
		}
	}
	if purpose == RoomPurposeResearch {
		return "", nil
	}
	dispatchers, leads, err := tx.backfillCandidateIDs(projectID)
	if err != nil {
		return "", err
	}
	if len(dispatchers) == 1 {
		for id := range dispatchers {
			return id, nil
		}
	}
	if len(leads) == 1 {
		for id := range leads {
			return id, nil
		}
	}
	return "", nil
}

// adoptUnownedTrack assigns legacy unowned open task rooms (and the routing
// room) and workers to the project's first and only dispatcher when it takes
// its seat. With more than one dispatcher it does nothing: ambiguity stays
// lead-owned until a track is chosen explicitly.
func (tx *Tx) adoptUnownedTrack(projectID, dispatcherID string) error {
	var count int
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM agent a JOIN role r ON r.id=a.role_id
		WHERE a.project_id=? AND r.role_key='dispatcher' AND a.revoked_at IS NULL`, projectID).Scan(&count); err != nil {
		return err
	}
	if count != 1 {
		return tx.ensureRoutingRoomOwnerFor(projectID)
	}
	if err := tx.ensureRoutingRoomOwnerFor(projectID); err != nil {
		return err
	}
	// Marking the ownership change before the claim keeps the predicate exact:
	// the rows still unowned are the rows the claim below takes.
	if err := tx.bumpAssignerChangedSeq("room", `project_id=? AND assigner_agent_id IS NULL
		AND lifecycle='open' AND kind='task' AND team_flow_room_key='' AND purpose=?`,
		projectID, RoomPurposeTask); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE room SET assigner_agent_id=? WHERE project_id=? AND assigner_agent_id IS NULL
		AND lifecycle='open' AND kind='task' AND team_flow_room_key='' AND purpose=?`,
		dispatcherID, projectID, RoomPurposeTask); err != nil {
		return err
	}
	// Only agents an agent created follow the sole dispatcher: a person-spawned
	// agent has no durable owner and stays with the people (inferAgentOwner).
	if err := tx.bumpAssignerChangedSeq("agent", `project_id=? AND assigner_agent_id IS NULL
		AND EXISTS (SELECT 1 FROM role r WHERE r.id=agent.role_id AND r.cap_is_lead=0 AND r.role_key NOT IN ('dispatcher','advisor'))
		AND EXISTS (SELECT 1 FROM agent creator WHERE creator.id=agent.created_by AND creator.project_id=agent.project_id)`,
		projectID); err != nil {
		return err
	}
	_, err := tx.Exec(`UPDATE agent SET assigner_agent_id=? WHERE project_id=? AND assigner_agent_id IS NULL
		AND EXISTS (SELECT 1 FROM role r WHERE r.id=agent.role_id AND r.cap_is_lead=0 AND r.role_key NOT IN ('dispatcher','advisor'))
		AND EXISTS (SELECT 1 FROM agent creator WHERE creator.id=agent.created_by AND creator.project_id=agent.project_id)`,
		dispatcherID, projectID)
	return err
}

// ensureRoutingRoomOwnerFor gives the project's single open routing room its
// sole dispatcher as owner when the project has exactly one; with several
// dispatchers the rooms' existing assigners are left untouched for explicit
// track assignment.
func (tx *Tx) ensureRoutingRoomOwnerFor(projectID string) error {
	c, err := loadBackfillCandidates(tx.ctx, tx.tx, projectID)
	if err != nil || c.dispatcherN != 1 {
		return err
	}
	var owner string
	for id := range c.dispatchers {
		owner = id
	}
	// A room a dispatcher already owns stays with it: a stopped dispatcher's
	// routing room keeps its owner (failover deliberately leaves it), so the
	// sole-dispatcher rule only fills NULL owners.
	// With several tracks open the sole dispatcher must not be guessed onto
	// them: each track is claimed explicitly by its own dispatcher (the seat
	// preferred room, or a flow migration target). Only a single routing room
	// is adopted by the project's sole dispatcher.
	var open int
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM room WHERE project_id=? AND lifecycle='open' AND `+routingRoomKeySQL("room.team_flow_room_key"), projectID).Scan(&open); err != nil {
		return err
	}
	if open != 1 {
		return nil
	}
	// Marking the ownership change before the adoption keeps the predicate
	// exact: the rooms still unowned are the rooms the adoption takes.
	if err := tx.bumpAssignerChangedSeq("room", `project_id=? AND lifecycle='open' AND assigner_agent_id IS NULL AND `+routingRoomKeySQL("room.team_flow_room_key"), projectID); err != nil {
		return err
	}
	_, err = tx.Exec(`UPDATE room SET assigner_agent_id=? WHERE project_id=? AND lifecycle='open' AND assigner_agent_id IS NULL AND `+routingRoomKeySQL("room.team_flow_room_key"), owner, projectID)
	return err
}

// leadActsForUnavailableTrack reports whether an active healthy lead may act
// on a worker whose stored owner (or home-room owner) is a dispatcher that is
// currently unavailable: desired not active, recovery-blocked, revoked, or
// observed stopped or lost (dispatcherUnavailableSQL). A lost or stopped
// dispatcher keeps its rooms and agents, so without this case the lead could
// no longer stop, resume or pause that track's workers.
func (tx *Tx) leadActsForUnavailableTrack(projectID, actorID, owner, homeOwner string) (bool, error) {
	var lead int
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM agent a JOIN role r ON r.id=a.role_id
		WHERE a.id=? AND a.project_id=? AND (r.cap_is_lead=1 OR r.role_key='leader')
		AND a.desired='active' AND a.recovery_block=0 AND a.revoked_at IS NULL
		AND a.observed NOT IN ('stopped','lost'))`, actorID, projectID).Scan(&lead); err != nil {
		return false, err
	}
	if lead == 0 {
		return false, nil
	}
	for _, candidate := range []string{owner, homeOwner} {
		if candidate == "" || candidate == actorID {
			continue
		}
		var unavailable int
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM agent a JOIN role r ON r.id=a.role_id
			WHERE a.id=? AND r.role_key='dispatcher' AND `+dispatcherUnavailableSQL+`)`, candidate).Scan(&unavailable); err != nil {
			return false, err
		}
		if unavailable == 1 {
			return true, nil
		}
	}
	return false, nil
}

// soleHealthyDispatcher returns the project's only active healthy dispatcher.
// Empty when none or more than one: a second dispatcher is never guessed by
// age or by flow key. It exists for single-dispatcher parity on notice copies
// whose worker is still lead-owned from before the flow switch.
func (tx *Tx) soleHealthyDispatcher(projectID string) (string, error) {
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT a.id FROM agent a JOIN role r ON r.id=a.role_id
		WHERE a.project_id=? AND r.role_key='dispatcher' AND a.desired='active'
		AND a.recovery_block=0 AND a.revoked_at IS NULL AND a.observed NOT IN ('stopped','lost')`, projectID)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return "", err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	if len(ids) != 1 {
		return "", nil
	}
	return ids[0], nil
}

// agentIsLead reports whether the agent holds a role with cap_is_lead.
func (tx *Tx) agentIsLead(agentID string) (bool, error) {
	var lead bool
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT r.cap_is_lead FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=?`, agentID).Scan(&lead)
	return lead, err
}

// routeRoomIDs returns every open routing room of a project, ordered by id,
// never picking the first one as a stand-in for the only one.
func routeRoomIDs(tx *Tx, projectID string) ([]string, error) {
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT id FROM room WHERE project_id=? AND `+routingRoomKeySQL("room.team_flow_room_key")+` AND lifecycle='open' ORDER BY id`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
