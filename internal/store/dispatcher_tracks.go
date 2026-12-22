package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// routingRoomKey is the flow key of the default routing room. Additional tracks
// use routing-<name>.
const (
	routingRoomKey       = "routing"
	routingRoomKeyPrefix = "routing-"
)

// backfillCandidates is one project's preferred dispatcher and lead sets for
// the ownership backfill. Preference is not recency: a project with a live
// dispatcher prefers it over a stopped one, and a project with an active lead
// prefers it over a non-active one. Ambiguity is never resolved by picking the
// oldest row.
type backfillCandidates struct {
	dispatchers map[string]bool
	leads       map[string]bool
	dispatcherN int
	leadN       int
}

type backfillAgentRow struct {
	id, slug, createdBy, homeRoomID, roleKey, assigner string
	desired                                            string
	isLead, createdByIsAgent                           bool
}

type backfillRoomRow struct {
	id, kind, title, teamFlowRoomKey, purpose, lifecycle, createdBy, assigner string
	projectID                                                                 string
}

// isRoutingRoomKey reports whether key names a routing room: routing itself,
// or a named track with the required routing- prefix.
func isRoutingRoomKey(key string) bool {
	return key == routingRoomKey || strings.HasPrefix(key, routingRoomKeyPrefix)
}

// migrateDispatcherTracks (migration 212) adds the nullable durable owner
// columns room.assigner_agent_id and agent.assigner_agent_id, their lookup
// indexes, and backfills the owner of existing rows. Every step is replay-safe:
// columns are added only when absent, indexes use IF NOT EXISTS, and the
// backfill never overwrites an owner already stored.
func migrateDispatcherTracks(ctx context.Context, tx *sql.Tx) ([]string, error) {
	// Fill legacy routing keys before classifying rooms, so a title-only
	// routing-<name> room becomes keyed and is backfilled as routing, not as
	// an ordinary task room. Migration 214 repeats this for databases that
	// already applied 212/213 before the key step existed.
	keyFacts, err := migrateLegacyRoutingRoomKeys(ctx, tx)
	if err != nil {
		return nil, err
	}
	for _, column := range []struct{ table, name, definition string }{
		{"room", "assigner_agent_id", "TEXT"},
		{"agent", "assigner_agent_id", "TEXT"},
	} {
		var present int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info(?) WHERE name=?`, column.table, column.name).Scan(&present); err != nil {
			return nil, err
		}
		if present > 0 {
			continue
		}
		if _, err := tx.ExecContext(ctx, `ALTER TABLE `+column.table+` ADD COLUMN `+column.name+` `+column.definition); err != nil {
			return nil, err
		}
	}
	for _, statement := range []string{
		`CREATE INDEX IF NOT EXISTS room_assigner ON room(project_id, assigner_agent_id)`,
		`CREATE INDEX IF NOT EXISTS agent_assigner ON agent(project_id, assigner_agent_id)`,
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return nil, err
		}
	}
	ownerFacts, err := backfillDispatcherOwnership(ctx, tx)
	if err != nil {
		return nil, err
	}
	return append(keyFacts, ownerFacts...), nil
}

// migrateTrackCloseClosedRoomSeats (migration 226) repairs the room_member
// seats of non-routing task rooms in lifecycle closing or closed that a track
// close handed to a dispatcher owner without seating it, while a stopped or
// track-closed dispatcher still holds an active seat there. For each matching
// room the assigner is seated quietly (auto=1) and every stale dispatcher seat
// other than the assigner is ended; non-dispatcher members stay untouched.
// The condition requires both the missing assigner seat and a stale dispatcher
// seat, so legacy owner-never-member rooms without a stale seat, open rooms,
// flow-keyed rooms and rooms with only an active track dispatcher leave
// nothing to change. Replay-safe: the seated assigner and ended stale seats
// no longer match.
func migrateTrackCloseClosedRoomSeats(ctx context.Context, tx *sql.Tx) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT r.id,r.project_id,r.assigner_agent_id
		FROM room r
		JOIN agent a ON a.id=r.assigner_agent_id
		JOIN role ro ON ro.id=a.role_id
		WHERE r.kind='task' AND COALESCE(r.team_flow_room_key,'')=''
			AND r.lifecycle IN ('closing','closed')
			AND r.assigner_agent_id IS NOT NULL
			AND ro.role_key='dispatcher'
			AND NOT EXISTS (SELECT 1 FROM room_member own
				WHERE own.room_id=r.id AND own.member_kind='agent'
					AND own.member_id=r.assigner_agent_id AND own.left_at IS NULL)
			AND EXISTS (SELECT 1 FROM room_member m
				JOIN agent ma ON ma.id=m.member_id
				JOIN role mr ON mr.id=ma.role_id
				WHERE m.room_id=r.id AND m.member_kind='agent' AND m.left_at IS NULL
					AND mr.role_key='dispatcher' AND m.member_id<>r.assigner_agent_id
					AND (ma.desired='stopped' OR NOT EXISTS (
						SELECT 1 FROM room rr
						WHERE rr.project_id=r.project_id AND rr.kind='task' AND rr.lifecycle='open'
							AND `+routingRoomKeySQL("rr.team_flow_room_key")+`
							AND rr.assigner_agent_id=m.member_id)))
		ORDER BY r.id`)
	if err != nil {
		return nil, err
	}
	type seatRepair struct{ roomID, projectID, assignerID string }
	var repairs []seatRepair
	for rows.Next() {
		var item seatRepair
		if err := rows.Scan(&item.roomID, &item.projectID, &item.assignerID); err != nil {
			rows.Close()
			return nil, err
		}
		repairs = append(repairs, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	now := timestamp()
	repaired, seated, ended := 0, 0, 0
	for _, item := range repairs {
		result, err := tx.ExecContext(ctx, `UPDATE room_member SET left_at=?
			WHERE room_id=? AND member_kind='agent' AND left_at IS NULL AND member_id<>?
				AND member_id IN (
					SELECT ma.id FROM agent ma JOIN role mr ON mr.id=ma.role_id
					WHERE mr.role_key='dispatcher'
						AND (ma.desired='stopped' OR NOT EXISTS (
							SELECT 1 FROM room rr
							WHERE rr.project_id=? AND rr.kind='task' AND rr.lifecycle='open'
								AND `+routingRoomKeySQL("rr.team_flow_room_key")+`
								AND rr.assigner_agent_id=ma.id)))`,
			now, item.roomID, item.assignerID, item.projectID)
		if err != nil {
			return nil, err
		}
		if n, err := result.RowsAffected(); err != nil {
			return nil, err
		} else {
			ended += int(n)
		}
		result, err = tx.ExecContext(ctx, `INSERT INTO room_member(room_id,member_kind,member_id,joined_at,auto)
			SELECT ?, 'agent', ?, ?, 1
			WHERE NOT EXISTS (SELECT 1 FROM room_member
				WHERE room_id=? AND member_kind='agent' AND member_id=? AND left_at IS NULL)`,
			item.roomID, item.assignerID, now, item.roomID, item.assignerID)
		if err != nil {
			return nil, err
		}
		if n, err := result.RowsAffected(); err != nil {
			return nil, err
		} else {
			seated += int(n)
		}
		repaired++
	}
	if repaired == 0 {
		return nil, nil
	}
	return []string{fmt.Sprintf("track-close closed room seats: %d room(s) repaired; %d target seat(s) added; %d stale dispatcher seat(s) ended", repaired, seated, ended)}, nil
}

// migrateLegacyRoutingRoomKeys (migration 214) fills the stored routing key of
// open task rooms in a project whose flow has a dispatcher role and that
// predate routing keys and still have only the hard routing-<name> title. A
// room whose target key is already used by another room in the project keeps
// its empty key and is reported. Replay-safe: filled rooms no longer have an
// empty key, and conflicts stay untouched.
func migrateLegacyRoutingRoomKeys(ctx context.Context, tx *sql.Tx) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT r.id,r.project_id,r.title,p.team_flow_key
		FROM room r JOIN project p ON p.id=r.project_id
		WHERE p.system=0
			AND r.kind='task' AND r.lifecycle='open'
			AND COALESCE(r.team_flow_room_key,'')=''
			AND LOWER(TRIM(r.title)) LIKE 'routing-%'
		ORDER BY r.project_id,r.id`)
	if err != nil {
		return nil, err
	}
	type legacyRoom struct{ id, projectID, title string }
	var rooms []legacyRoom
	for rows.Next() {
		var r legacyRoom
		var flowKey string
		if err := rows.Scan(&r.id, &r.projectID, &r.title, &flowKey); err != nil {
			rows.Close()
			return nil, err
		}
		if !flowHasCoreRole(flowKey, "dispatcher") {
			continue
		}
		rooms = append(rooms, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	var lines []string
	filled, conflicts := 0, 0
	for _, r := range rooms {
		key, ok := routingRoomKeyFromTitle(r.title)
		if !ok {
			continue
		}
		var used int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM room WHERE project_id=? AND team_flow_room_key=? AND id<>?`, r.projectID, key, r.id).Scan(&used); err != nil {
			return nil, err
		}
		if used > 0 {
			conflicts++
			lines = append(lines, fmt.Sprintf("room %s titled %q left without routing key %s: the project already uses that key", r.id, r.title, key))
			continue
		}
		res, err := tx.ExecContext(ctx, `UPDATE room SET team_flow_room_key=? WHERE id=? AND COALESCE(team_flow_room_key,'')=''`, key, r.id)
		if err != nil {
			return nil, err
		}
		if n, err := res.RowsAffected(); err != nil {
			return nil, err
		} else if n == 1 {
			filled++
		}
	}
	if filled+conflicts > 0 {
		lines = append(lines, fmt.Sprintf("legacy routing room keys: %d filled; %d left over a key conflict", filled, conflicts))
	}
	return lines, nil
}

// backfillDispatcherOwnership derives the durable owner of every existing open
// task room, open routing room and non-core agent in each non-system project.
// It returns one report line for each row left NULL because no unique owner
// candidate exists, followed by a summary line; NULL is owned by the lead.
func backfillDispatcherOwnership(ctx context.Context, tx *sql.Tx) ([]string, error) {
	projectRows, err := tx.QueryContext(ctx, `SELECT id FROM project WHERE system=0 AND id<>? ORDER BY id`, AgentDMProjectID)
	if err != nil {
		return nil, err
	}
	var projectIDs []string
	for projectRows.Next() {
		var id string
		if err := projectRows.Scan(&id); err != nil {
			projectRows.Close()
			return nil, err
		}
		projectIDs = append(projectIDs, id)
	}
	if err := projectRows.Err(); err != nil {
		projectRows.Close()
		return nil, err
	}
	if err := projectRows.Close(); err != nil {
		return nil, err
	}

	var lines []string
	assignedRooms, assignedAgents, unowned := 0, 0, 0
	for _, projectID := range projectIDs {
		candidates, err := loadBackfillCandidates(ctx, tx, projectID)
		if err != nil {
			return nil, err
		}

		roomRows, err := tx.QueryContext(ctx, `SELECT id,kind,title,COALESCE(team_flow_room_key,''),COALESCE(purpose,'task'),
			lifecycle,created_by,COALESCE(assigner_agent_id,'')
			FROM room WHERE project_id=? ORDER BY id`, projectID)
		if err != nil {
			return nil, err
		}
		var rooms []backfillRoomRow
		for roomRows.Next() {
			var row backfillRoomRow
			row.projectID = projectID
			if err := roomRows.Scan(&row.id, &row.kind, &row.title, &row.teamFlowRoomKey, &row.purpose, &row.lifecycle, &row.createdBy, &row.assigner); err != nil {
				roomRows.Close()
				return nil, err
			}
			rooms = append(rooms, row)
		}
		if err := roomRows.Err(); err != nil {
			roomRows.Close()
			return nil, err
		}
		if err := roomRows.Close(); err != nil {
			return nil, err
		}

		roomOwners := make(map[string]string, len(rooms))
		for _, row := range rooms {
			kind := backfillRoomKind(row)
			if kind == "" {
				continue
			}
			if row.assigner != "" {
				roomOwners[row.id] = row.assigner
				continue
			}
			owner, reason, err := backfillRoomOwner(ctx, tx, projectID, row, kind, candidates)
			if err != nil {
				return nil, err
			}
			if owner == "" {
				unowned++
				lines = append(lines, fmt.Sprintf("room %s left NULL (owned by the lead): %s", row.id, reason))
				continue
			}
			result, err := tx.ExecContext(ctx, `UPDATE room SET assigner_agent_id=? WHERE id=? AND assigner_agent_id IS NULL`, owner, row.id)
			if err != nil {
				return nil, err
			}
			if n, err := result.RowsAffected(); err == nil && n > 0 {
				assignedRooms++
			}
			roomOwners[row.id] = owner
		}

		agentRows, err := tx.QueryContext(ctx, `SELECT a.id,a.slug,a.created_by,COALESCE(a.home_room_id,''),r.role_key,r.cap_is_lead,a.desired,COALESCE(a.assigner_agent_id,''),
			EXISTS (SELECT 1 FROM agent creator WHERE creator.id=a.created_by AND creator.project_id=a.project_id)
			FROM agent a JOIN role r ON r.id=a.role_id
			WHERE a.project_id=? AND a.revoked_at IS NULL ORDER BY a.id`, projectID)
		if err != nil {
			return nil, err
		}
		var agents []backfillAgentRow
		for agentRows.Next() {
			var row backfillAgentRow
			if err := agentRows.Scan(&row.id, &row.slug, &row.createdBy, &row.homeRoomID, &row.roleKey, &row.isLead, &row.desired, &row.assigner, &row.createdByIsAgent); err != nil {
				agentRows.Close()
				return nil, err
			}
			agents = append(agents, row)
		}
		if err := agentRows.Err(); err != nil {
			agentRows.Close()
			return nil, err
		}
		if err := agentRows.Close(); err != nil {
			return nil, err
		}

		for _, row := range agents {
			if row.assigner != "" {
				continue
			}
			owner, reason := backfillAgentOwner(row, roomOwners, candidates)
			if owner == "" && reason == "" {
				continue
			}
			if owner == "" {
				unowned++
				lines = append(lines, fmt.Sprintf("agent %s left NULL (owned by the lead): %s", row.id, reason))
				continue
			}
			result, err := tx.ExecContext(ctx, `UPDATE agent SET assigner_agent_id=? WHERE id=? AND assigner_agent_id IS NULL`, owner, row.id)
			if err != nil {
				return nil, err
			}
			if n, err := result.RowsAffected(); err == nil && n > 0 {
				assignedAgents++
			}
		}
	}

	lines = append(lines, fmt.Sprintf("dispatcher ownership backfill: %d rooms and %d agents assigned; %d rows left NULL (owned by the lead)", assignedRooms, assignedAgents, unowned))
	return lines, nil
}

func loadBackfillCandidates(ctx context.Context, tx *sql.Tx, projectID string) (backfillCandidates, error) {
	c := backfillCandidates{dispatchers: map[string]bool{}, leads: map[string]bool{}}
	rows, err := tx.QueryContext(ctx, `SELECT a.id,a.desired FROM agent a JOIN role r ON r.id=a.role_id
		WHERE a.project_id=? AND a.revoked_at IS NULL AND r.role_key='dispatcher'
		AND (r.project_id IS NULL OR r.project_id=?) ORDER BY a.id`, projectID, projectID)
	if err != nil {
		return c, err
	}
	var allDispatchers, liveDispatchers []string
	for rows.Next() {
		var id, desired string
		if err := rows.Scan(&id, &desired); err != nil {
			rows.Close()
			return c, err
		}
		allDispatchers = append(allDispatchers, id)
		if desired != "stopped" {
			liveDispatchers = append(liveDispatchers, id)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return c, err
	}
	if err := rows.Close(); err != nil {
		return c, err
	}
	dispatchers := allDispatchers
	if len(liveDispatchers) > 0 {
		dispatchers = liveDispatchers
	}
	for _, id := range dispatchers {
		c.dispatchers[id] = true
	}
	c.dispatcherN = len(dispatchers)

	rows, err = tx.QueryContext(ctx, `SELECT a.id,a.desired FROM agent a JOIN role r ON r.id=a.role_id
		WHERE a.project_id=? AND a.revoked_at IS NULL AND r.cap_is_lead=1
		AND (r.project_id IS NULL OR r.project_id=?) ORDER BY a.id`, projectID, projectID)
	if err != nil {
		return c, err
	}
	var allLeads, activeLeads []string
	for rows.Next() {
		var id, desired string
		if err := rows.Scan(&id, &desired); err != nil {
			rows.Close()
			return c, err
		}
		allLeads = append(allLeads, id)
		if desired == "active" {
			activeLeads = append(activeLeads, id)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return c, err
	}
	if err := rows.Close(); err != nil {
		return c, err
	}
	leads := allLeads
	if len(activeLeads) > 0 {
		leads = activeLeads
	}
	for _, id := range leads {
		c.leads[id] = true
	}
	c.leadN = len(leads)
	return c, nil
}

func backfillRoomKind(row backfillRoomRow) string {
	if row.lifecycle != "open" || row.kind != "task" {
		return ""
	}
	if isRoutingRoomKey(row.teamFlowRoomKey) {
		return "routing"
	}
	if flowRoomKind(row.kind, row.teamFlowRoomKey, row.title, row.purpose) != "task" {
		return ""
	}
	return "task"
}

func (c backfillCandidates) creatorEligible(creator string) bool {
	return c.dispatchers[creator] || c.leads[creator]
}

func (c backfillCandidates) candidateCounts() string {
	return fmt.Sprintf("dispatchers=%d leads=%d", c.dispatcherN, c.leadN)
}

func backfillRoomOwner(ctx context.Context, tx *sql.Tx, projectID string, row backfillRoomRow, kind string, c backfillCandidates) (owner, reason string, err error) {
	if kind == "routing" {
		rows, err := tx.QueryContext(ctx, `SELECT m.member_id FROM room_member m
			JOIN agent a ON a.id=m.member_id
			WHERE m.room_id=? AND m.member_kind='agent' AND m.left_at IS NULL
			AND a.project_id=? AND a.revoked_at IS NULL ORDER BY m.member_id`, row.id, projectID)
		if err != nil {
			return "", "", err
		}
		var residents []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return "", "", err
			}
			if c.dispatchers[id] {
				residents = append(residents, id)
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return "", "", err
		}
		if err := rows.Close(); err != nil {
			return "", "", err
		}
		switch {
		case len(residents) == 1:
			return residents[0], "", nil
		case len(residents) > 1:
			return "", fmt.Sprintf("multiple resident dispatchers=%d; %s", len(residents), c.candidateCounts()), nil
		}
	}
	if c.creatorEligible(row.createdBy) {
		return row.createdBy, "", nil
	}
	switch {
	case c.dispatcherN == 1:
		for id := range c.dispatchers {
			return id, "", nil
		}
	case c.leadN == 1:
		for id := range c.leads {
			return id, "", nil
		}
	}
	return "", fmt.Sprintf("no eligible creator; %s", c.candidateCounts()), nil
}

// backfillAgentOwner chooses an existing agent's durable owner. A lead and an
// advisor have no track owner (reason "" means intentionally left NULL, not an
// anomaly); every other agent follows its creating lead or dispatcher, then an
// owned home room, then the sole dispatcher or sole lead, else stays NULL and
// is reported. A person-spawned agent has no durable owner and stays NULL on
// every path, so its asks keep going to the people (inferAgentOwner).
func backfillAgentOwner(row backfillAgentRow, roomOwners map[string]string, c backfillCandidates) (owner, reason string) {
	if row.isLead || row.roleKey == "advisor" {
		return "", ""
	}
	if row.roleKey == "dispatcher" {
		if c.leads[row.createdBy] {
			return row.createdBy, ""
		}
		if c.leadN == 1 {
			for id := range c.leads {
				return id, ""
			}
		}
		return "", fmt.Sprintf("no unique lead; %s", c.candidateCounts())
	}
	if c.dispatchers[row.createdBy] || c.leads[row.createdBy] {
		return row.createdBy, ""
	}
	if !row.createdByIsAgent {
		return "", ""
	}
	if row.homeRoomID != "" && roomOwners[row.homeRoomID] != "" {
		return roomOwners[row.homeRoomID], ""
	}
	switch {
	case c.dispatcherN == 1:
		for id := range c.dispatchers {
			return id, ""
		}
	case c.leadN == 1:
		for id := range c.leads {
			return id, ""
		}
	}
	return "", fmt.Sprintf("no eligible creator or owner; %s", c.candidateCounts())
}
