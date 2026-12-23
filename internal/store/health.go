package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/goccy/go-json"
)

type HealthFlag struct {
	Code        string `json:"code"`
	Since       string `json:"since,omitempty"`
	ResetAt     string `json:"reset_at,omitempty"`
	Owner       string `json:"owner,omitempty"`
	InboxID     string `json:"inbox_id,omitempty"`
	ManagerID   string `json:"manager_id,omitempty"`
	ManagerSlug string `json:"manager_slug,omitempty"`
}

type HealthAgent struct {
	ID        string       `json:"id"`
	Name      string       `json:"name"`
	RoomIDs   []string     `json:"room_ids"`
	Flags     []HealthFlag `json:"flags"`
	MachineID string       `json:"-"`
	Desired   string       `json:"-"`
}

// runningToolsSQL is the number of tools a turn has in flight according to its newest normalized supervisor_activity event. A turn with a
// tool running is not called stuck while the tool is silent: the supervisor's synthetic activity start/finish keeps this current.
func runningToolsSQL(turnExpr string) string {
	return `COALESCE((SELECT CAST(COALESCE(json_extract(e.payload_json,'$.tools_running'),0) AS INTEGER) FROM event e
		WHERE e.turn_id=` + turnExpr + ` AND e.kind='supervisor_activity' ORDER BY e.seq DESC LIMIT 1),0)`
}

// HealthForUser reads all visible agents and their durable health evidence in
// one snapshot. Private rooms only contribute when the user is a participant.
//
// The agents come back in the order the per-room composition met them: by project, then by the agent's first room in the room list's
// order (depth, creation, id), then by creation and id, which is the order of a room's cards. Each agent's rooms are in the room list's
// order too. json_group_array(... ORDER BY ...) needs SQLite 3.44 or newer.
func (s *Store) HealthForUser(ctx context.Context, userID string, now time.Time, stuckAfter time.Duration) ([]HealthAgent, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return nil, err
	}
	rows, err := s.readDB.QueryContext(ctx, `SELECT a.id,a.slug,a.machine_id,a.desired,a.recovery_block,json_group_array(rm.room_id ORDER BY r.depth,r.created_at,r.id),
		COALESCE((SELECT t.started_at FROM turn t WHERE t.agent_id=a.id AND t.exec='running' ORDER BY t.started_at DESC LIMIT 1),''),
		COALESCE((SELECT MAX(e.created_at) FROM event e WHERE e.turn_id=(SELECT t.id FROM turn t WHERE t.agent_id=a.id AND t.exec='running' ORDER BY t.started_at DESC LIMIT 1)
			AND e.kind IN ('turn_ack_accepted','supervisor_activity','supervisor_usage','supervisor_compaction')),''),
		`+runningToolsSQL(`(SELECT t.id FROM turn t WHERE t.agent_id=a.id AND t.exec='running' ORDER BY t.started_at DESC LIMIT 1)`)+`,
		COALESCE(p.detected_at,''),COALESCE(p.reset_at,''),
		COALESCE(held_i.id,''),COALESCE(held_i.lead_due_at IS NULL,0),COALESCE(held_i.recovery_lead_id,''),COALESCE(held_m.slug,''),
		COALESCE(rec_i.id,''),COALESCE(rec_i.lead_due_at IS NULL,0),COALESCE(rec_i.recovery_lead_id,''),COALESCE(rec_m.slug,''),
		`+legitimateRecoveryHoldSQL("a.id")+`
		FROM agent a JOIN project proj ON proj.id=a.project_id JOIN membership member ON member.project_id=a.project_id AND member.user_id=?
		JOIN room_member rm ON rm.member_id=a.id AND rm.member_kind='agent' AND rm.left_at IS NULL
		JOIN room r ON r.id=rm.room_id AND r.project_id=a.project_id AND (r.kind!='dm' OR EXISTS(SELECT 1 FROM room_member own
			WHERE own.room_id=r.id AND own.member_kind='user' AND own.member_id=? AND own.left_at IS NULL))
		LEFT JOIN provider_limit p ON p.agent_id=a.id AND p.tool=a.tool
		LEFT JOIN inbox_item held_i ON held_i.id=(SELECT i.id FROM inbox_item i WHERE i.agent_id=a.id AND i.state='open' AND i.kind='delivery_failed' ORDER BY `+recoveryItemOrderSQL+` LIMIT 1)
		LEFT JOIN agent held_m ON held_m.id=held_i.recovery_lead_id
		LEFT JOIN inbox_item rec_i ON rec_i.id=(SELECT i.id FROM inbox_item i WHERE i.agent_id=a.id AND i.state='open' AND i.kind='recovery' ORDER BY `+recoveryItemOrderSQL+` LIMIT 1)
		LEFT JOIN agent rec_m ON rec_m.id=rec_i.recovery_lead_id
		GROUP BY a.id ORDER BY proj.created_at,proj.id,MIN(printf('%d|%s|%s',r.depth,r.created_at,r.id)),a.created_at,a.id`, userID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	agents := []HealthAgent{}
	for rows.Next() {
		var item HealthAgent
		var rooms, started, lastEvent, detected, reset string
		var runningTools int
		var blocked, heldPeople, recoveryPeople, recoveryHeld bool
		var heldID, heldManagerID, heldManagerSlug, recoveryID, recoveryManagerID, recoveryManagerSlug string
		if err := rows.Scan(&item.ID, &item.Name, &item.MachineID, &item.Desired, &blocked, &rooms,
			&started, &lastEvent, &runningTools, &detected, &reset,
			&heldID, &heldPeople, &heldManagerID, &heldManagerSlug,
			&recoveryID, &recoveryPeople, &recoveryManagerID, &recoveryManagerSlug, &recoveryHeld); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(rooms), &item.RoomIDs); err != nil {
			return nil, err
		}
		item.Flags = []HealthFlag{}
		last := started
		if lastEvent > last {
			last = lastEvent
		}
		if started != "" {
			if at, err := time.Parse(time.RFC3339Nano, last); err == nil && now.Sub(at) > stuckAfter && runningTools == 0 {
				item.Flags = append(item.Flags, HealthFlag{Code: "stuck", Since: last})
			}
		}
		if detected != "" && (reset == "" || reset > now.UTC().Format("2006-01-02T15:04:05.000000000Z")) {
			item.Flags = append(item.Flags, HealthFlag{Code: "out_of_quota", Since: detected, ResetAt: reset})
		}
		if heldID != "" {
			item.Flags = append(item.Flags, healthFlagForInbox("held_answer", heldID, heldPeople, heldManagerID, heldManagerSlug))
		}
		if recoveryID != "" {
			item.Flags = append(item.Flags, healthFlagForInbox("recovery_waiting", recoveryID, recoveryPeople, recoveryManagerID, recoveryManagerSlug))
		}
		if orphan := emptyOrphanFlag(blocked, recoveryHeld); len(orphan) > 0 {
			item.Flags = append(item.Flags, orphan...)
		}
		agents = append(agents, item)
	}
	return agents, rows.Err()
}

// AgentHealth derives current flags from durable turn, inbox, and provider
// evidence. Machine connectivity is owned by the server and added there.
func (s *Store) AgentHealth(ctx context.Context, agentID string, now time.Time, stuckAfter time.Duration) ([]HealthFlag, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return nil, err
	}
	flags := []HealthFlag{}
	var started, lastEvent string
	var runningTools int
	err := s.readDB.QueryRowContext(ctx, `SELECT COALESCE(t.started_at,''),COALESCE((SELECT MAX(e.created_at) FROM event e
		WHERE e.turn_id=t.id AND e.kind IN ('turn_ack_accepted','supervisor_activity','supervisor_usage','supervisor_compaction')),''),
		`+runningToolsSQL(`t.id`)+`
		FROM turn t WHERE t.agent_id=? AND t.exec='running' ORDER BY t.started_at DESC LIMIT 1`, agentID).Scan(&started, &lastEvent, &runningTools)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if err == nil {
		last := started
		if lastEvent > last {
			last = lastEvent
		}
		if at, parseErr := time.Parse(time.RFC3339Nano, last); parseErr == nil && now.Sub(at) > stuckAfter && runningTools == 0 {
			flags = append(flags, HealthFlag{Code: "stuck", Since: last})
		}
	}
	var reset sql.NullString
	var detected string
	err = s.readDB.QueryRowContext(ctx, `SELECT p.reset_at,p.detected_at FROM provider_limit p JOIN agent a ON a.id=p.agent_id
		WHERE p.agent_id=? AND p.tool=a.tool`, agentID).Scan(&reset, &detected)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if err == nil && (!reset.Valid || reset.String > now.UTC().Format("2006-01-02T15:04:05.000000000Z")) {
		flags = append(flags, HealthFlag{Code: "out_of_quota", Since: detected, ResetAt: reset.String})
	}
	rows, err := s.readDB.QueryContext(ctx, `SELECT i.kind,i.id,i.lead_due_at IS NULL,COALESCE(i.recovery_lead_id,''),COALESCE(m.slug,'')
		FROM inbox_item i LEFT JOIN agent m ON m.id=i.recovery_lead_id
		WHERE i.agent_id=? AND i.state='open' AND i.kind IN ('recovery','delivery_failed')
		ORDER BY i.kind,`+recoveryItemOrderSQL, agentID)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for rows.Next() {
		var kind, id, managerID, managerSlug string
		var people bool
		if err := rows.Scan(&kind, &id, &people, &managerID, &managerSlug); err != nil {
			rows.Close()
			return nil, err
		}
		if seen[kind] {
			continue
		}
		seen[kind] = true
		if kind == "recovery" {
			flags = append(flags, healthFlagForInbox("recovery_waiting", id, people, managerID, managerSlug))
		} else {
			flags = append(flags, healthFlagForInbox("held_answer", id, people, managerID, managerSlug))
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	var blocked, recoveryHeld bool
	if err := s.readDB.QueryRowContext(ctx, `SELECT a.recovery_block,`+legitimateRecoveryHoldSQL("a.id")+` FROM agent a WHERE a.id=?`, agentID).Scan(&blocked, &recoveryHeld); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if orphan := emptyOrphanFlag(blocked, recoveryHeld); len(orphan) > 0 {
		flags = append(flags, orphan...)
	}
	return flags, nil
}
