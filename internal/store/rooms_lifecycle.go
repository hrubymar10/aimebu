package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"
)

var ErrHomeRoom = errors.New("home_room")

// ErrFlowRoom: the room is one of the team flow's own (general, routing, advice); an agent tool cannot close it.
var ErrFlowRoom = errors.New("flow_room")
var ErrOpenChildren = errors.New("open_children")

// StaleRoomRevError is ErrStaleRev carrying the room's current lifecycle_rev,
// read in the same transaction that refused the stale one, so the 409 can hand
// the caller the revision to retry with without a second read.
type StaleRoomRevError struct{ Rev int64 }

func (e *StaleRoomRevError) Error() string { return ErrStaleRev.Error() }

func (e *StaleRoomRevError) Is(target error) bool { return target == ErrStaleRev }

// LeadHomeRoomError refuses a close of a room that is an active lead's or
// dispatcher's home room: the close would stop that agent, and a stopped one
// cannot be resumed. Slugs names the agents the room would strand.
type LeadHomeRoomError struct{ Slugs []string }

func (e *LeadHomeRoomError) Error() string {
	return "this room cannot be closed while it is " + strings.Join(e.Slugs, ", ") +
		"'s home room (an active lead or dispatcher whose resume would be refused)"
}

// RoomBusyWorker names one worker and the other open room that keeps a close
// from proceeding: a pending or running turn, or an open run command, in a
// room that is not itself being closed by the same call.
type RoomBusyWorker struct {
	AgentID   string `json:"agent_id"`
	AgentSlug string `json:"agent_slug"`
	RoomID    string `json:"room_id"`
	RoomTitle string `json:"room_title"`
	Kind      string `json:"kind"`
}

// RoomAgentsBusyError refuses an agent close that would stop a worker busy in
// another open room. Workers lists every blocking worker, room and kind.
type RoomAgentsBusyError struct{ Workers []RoomBusyWorker }

func (e *RoomAgentsBusyError) Error() string {
	parts := make([]string, 0, len(e.Workers))
	for _, worker := range e.Workers {
		parts = append(parts, fmt.Sprintf("%s (%s) in %s (%s): %s", worker.AgentSlug, worker.AgentID, worker.RoomID, worker.RoomTitle, worker.Kind))
	}
	return "closing this room would stop workers busy in other open rooms: " + strings.Join(parts, ", ") +
		"; wait for them to finish and close later, or repeat with force: true to stop them"
}

type RoomCloseFailure struct {
	RoomID string
	Err    error
}

// BeginRoomClose blocks new dispatch before any running turn is interrupted.
// A cascade records every descendant as closing in the same transaction.
func (s *Store) BeginRoomClose(ctx context.Context, id, actor string, rev int64, cascade bool) (Room, []AgentCard, error) {
	controls := []AgentCard{}
	err := s.Tx(ctx, func(tx *Tx) error {
		var closeErr error
		controls, closeErr = tx.beginRoomClose(id, actor, rev, cascade, "")
		return closeErr
	})
	if err != nil {
		return Room{}, nil, err
	}
	room, err := s.RoomByID(ctx, id)
	return room, controls, err
}

// BeginDMCloseForDeletion uses the ordinary close transition after checking
// the broader permission to remove a private chat.
func (s *Store) BeginDMCloseForDeletion(ctx context.Context, id, actor string, rev int64) (Room, []AgentCard, error) {
	controls := []AgentCard{}
	err := s.Tx(ctx, func(tx *Tx) error {
		var closeErr error
		controls, closeErr = tx.beginRoomCloseWithPermission(id, actor, rev, false, true, "")
		return closeErr
	})
	if err != nil {
		return Room{}, nil, err
	}
	room, err := s.RoomByID(ctx, id)
	return room, controls, err
}

// beginRoomClose is shared with the idempotent lead toolbox route.
func (tx *Tx) beginRoomClose(id, actor string, rev int64, cascade bool, closingTurnID string) (controls []AgentCard, err error) {
	return tx.beginRoomCloseWithPermission(id, actor, rev, cascade, false, closingTurnID)
}

func (tx *Tx) beginRoomCloseWithPermission(id, actor string, rev int64, cascade, forDeletion bool, closingTurnID string) (controls []AgentCard, err error) {
	return tx.beginRoomCloseWithOptions(id, actor, rev, cascade, forDeletion, false, false, closingTurnID)
}

func (tx *Tx) beginRoomCloseWithOptions(id, actor string, rev int64, cascade, forDeletion, checkBusy, force bool, closingTurnID string) (controls []AgentCard, err error) {
	controls = []AgentCard{}
	err = func() error {
		var projectID, kind, lifecycle string
		var currentRev int64
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT project_id,kind,lifecycle,lifecycle_rev FROM room WHERE id=?`, id).Scan(&projectID, &kind, &lifecycle, &currentRev); err != nil {
			return err
		}
		if forDeletion {
			if kind != "dm" {
				return ErrInvalidTransition
			}
			allowed, err := dmRemovalAllowed(tx.ctx, tx.tx, id, actor)
			if err != nil {
				return err
			}
			if !allowed {
				return ErrForbidden
			}
		} else if err := tx.roomClosePermission(projectID, id, kind, actor); err != nil {
			return err
		}
		var agentActor bool
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM agent WHERE id=?)`, actor).Scan(&agentActor); err != nil {
			return err
		}
		if kind == "home" {
			return ErrHomeRoom
		}
		if rev != currentRev {
			return &StaleRoomRevError{Rev: currentRev}
		}
		if lifecycle != "open" {
			return nil
		}
		rows, err := tx.tx.QueryContext(tx.ctx, `WITH RECURSIVE descendants(id,depth) AS (
			SELECT id,depth FROM room WHERE id=? UNION ALL
			SELECT r.id,r.depth FROM room r JOIN descendants d ON r.parent_id=d.id
		) SELECT r.id,r.lifecycle FROM descendants d JOIN room r ON r.id=d.id ORDER BY d.depth DESC`, id)
		if err != nil {
			return err
		}
		type target struct{ id, lifecycle string }
		targets := []target{}
		for rows.Next() {
			var x target
			if err := rows.Scan(&x.id, &x.lifecycle); err != nil {
				rows.Close()
				return err
			}
			targets = append(targets, x)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		if !cascade {
			for _, x := range targets {
				if x.id != id && x.lifecycle != "closed" {
					return ErrOpenChildren
				}
			}
		}
		closingIDs := make([]string, 0, len(targets))
		for _, x := range targets {
			if x.lifecycle == "open" && (cascade || x.id == id) {
				closingIDs = append(closingIDs, x.id)
			}
		}
		if checkBusy && !force {
			busy, err := tx.roomCloseBusyWorkers(closingIDs)
			if err != nil {
				return err
			}
			if len(busy) > 0 {
				return &RoomAgentsBusyError{Workers: busy}
			}
		}
		var stopped []stoppedSchedule
		for _, x := range targets {
			if x.lifecycle != "open" || !cascade && x.id != id {
				continue
			}
			if _, err := tx.Exec(`UPDATE room SET lifecycle='closing',lifecycle_rev=lifecycle_rev+1 WHERE id=?`, x.id); err != nil {
				return err
			}
			found, err := tx.roomEnabledSchedules(x.id)
			if err != nil {
				return err
			}
			stopped = append(stopped, found...)
			if _, err := tx.Exec(`UPDATE schedule SET enabled=0,rev=rev+1,updated_at=? WHERE room_id=? AND enabled=1`, timestamp(), x.id); err != nil {
				return err
			}
			pendingRows, err := tx.tx.QueryContext(tx.ctx, `SELECT b.agent_id FROM boundary_pending b JOIN inbox_item i ON i.id=b.inbox_id
				WHERE i.room_id=? AND b.state='open'`, x.id)
			if err != nil {
				return err
			}
			var pendingAgents []string
			for pendingRows.Next() {
				var agentID string
				if err := pendingRows.Scan(&agentID); err != nil {
					pendingRows.Close()
					return err
				}
				pendingAgents = append(pendingAgents, agentID)
			}
			err = pendingRows.Err()
			pendingRows.Close()
			if err != nil {
				return err
			}
			for _, agentID := range pendingAgents {
				if err := tx.withdrawBoundaryPending(agentID); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(`UPDATE inbox_item SET state='withdrawn',rev=rev+1,resolved_at=? WHERE room_id=? AND state='open' AND kind IN ('question','approval')`, timestamp(), x.id); err != nil {
				return err
			}
			actorKind := "user"
			if agentActor {
				actorKind = "agent"
			}
			closingPayload := map[string]string{"room_id": x.id, "actor_kind": actorKind, "actor_id": actor}
			// The closing agent's running turn rides in the payload, so the
			// answer of that same turn may still commit into the closing room
			// (validateAnswer); a person close and a turnless agent close
			// record no turn.
			if agentActor && closingTurnID != "" {
				closingPayload["turn_id"] = closingTurnID
			}
			if _, err := tx.AppendEvent(Event{Kind: "room_closing", ProjectID: projectID, RoomID: x.id, PayloadJSON: payloadJSON(closingPayload)}); err != nil {
				return err
			}
			cards, err := tx.roomHomeAgents(x.id)
			if err != nil {
				return err
			}
			for _, card := range cards {
				if card.Desired != "active" {
					continue
				}
				var updated AgentCard
				if agentActor {
					updated, err = tx.SetAgentDesiredByAgent(card.ID, actor, "not_accepting", card.DesiredRev)
				} else {
					updated, err = tx.SetAgentDesired(card.ID, actor, "not_accepting", card.DesiredRev)
				}
				if err != nil {
					return err
				}
				if _, err := tx.AppendEvent(Event{Kind: "room_close_agent_paused", ProjectID: projectID, RoomID: x.id, AgentID: card.ID,
					PayloadJSON: payloadJSON(map[string]string{"desired_rev": fmt.Sprint(updated.DesiredRev)})}); err != nil {
					return err
				}
				controls = append(controls, updated)
			}
		}
		// Every closing room is out of the way by now, so the notice lands in a room that stays open.
		for _, item := range stopped {
			if err := tx.noticeScheduleStopped(projectID, item); err != nil {
				return err
			}
		}
		return nil
	}()
	return controls, err
}

// stoppedSchedule is a schedule that closing its room disabled, with who should hear about it: the agents among its creator and its target
// (for a lead-targeted schedule, the room's lead).
type stoppedSchedule struct {
	id, body, roomTitle string
	// private is a restricted room or a private chat: fewer people may read it than the room the notice lands in.
	private bool
	agents  []string
}

// roomEnabledSchedules lists the room's enabled schedules before closing it disables them.
func (tx *Tx) roomEnabledSchedules(roomID string) ([]stoppedSchedule, error) {
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT s.id,s.body,r.title,r.restricted=1 OR r.kind='dm',s.creator_kind,s.creator_id,COALESCE(s.target_agent_id,''),s.target_lead
		FROM schedule s JOIN room r ON r.id=s.room_id WHERE s.room_id=? AND s.enabled=1 ORDER BY s.created_at,s.id`, roomID)
	if err != nil {
		return nil, err
	}
	type row struct {
		item                         stoppedSchedule
		creatorKind, creator, target string
		lead                         bool
	}
	var found []row
	for rows.Next() {
		var x row
		if err := rows.Scan(&x.item.id, &x.item.body, &x.item.roomTitle, &x.item.private, &x.creatorKind, &x.creator, &x.target, &x.lead); err != nil {
			rows.Close()
			return nil, err
		}
		found = append(found, x)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	out := make([]stoppedSchedule, 0, len(found))
	for _, x := range found {
		if x.lead {
			err := tx.tx.QueryRowContext(tx.ctx, `SELECT a.id FROM agent a JOIN role role ON role.id=a.role_id JOIN room_member rm ON rm.member_id=a.id AND rm.member_kind='agent' AND rm.left_at IS NULL
				WHERE rm.room_id=? AND role.cap_is_lead=1 AND a.revoked_at IS NULL ORDER BY a.desired='active' DESC,a.id LIMIT 1`, roomID).Scan(&x.target)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return nil, err
			}
		}
		seen := map[string]bool{}
		for _, id := range []string{x.creator, x.target} {
			if id == "" || seen[id] || id == x.creator && x.creatorKind != "agent" {
				continue
			}
			seen[id] = true
			x.item.agents = append(x.item.agents, id)
		}
		out = append(out, x.item)
	}
	return out, nil
}

// noticeScheduleStopped tells a stopped schedule's creator and target that it stopped, so a reminder someone relies on does not go quiet without
// a word. The note goes, once, into an open room they all share (routing first, then general, then the home room, then the oldest); with no
// shared room each agent gets it in an open room it is a member of, and an agent in no open room is skipped with a log line (a line in a room
// it is not in would wake nobody). A schedule a person made for nobody in particular has no agent to tell: the person sees the room close.
//
// The destination is usually more widely read than a restricted room or a private chat (general is open to every project member), so for
// such a room the note names only the schedule ID: the schedule's text and the room's title stay out (the host log still names the room).
func (tx *Tx) noticeScheduleStopped(projectID string, item stoppedSchedule) error {
	if len(item.agents) == 0 {
		return nil
	}
	body := fmt.Sprintf("Schedule %s (%q) stopped because its room %s closed. Create it again in an open room if it is still needed.", item.id, excerptRunes(item.body, 80), item.roomTitle)
	if item.private {
		body = fmt.Sprintf("Schedule %s stopped because its room closed. Create it again in an open room if it is still needed.", item.id)
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(item.agents)), ",")
	args := []any{projectID}
	for _, id := range item.agents {
		args = append(args, id)
	}
	args = append(args, len(item.agents))
	var shared string
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT r.id FROM room r JOIN room_member m ON m.room_id=r.id AND m.member_kind='agent' AND m.left_at IS NULL
		WHERE r.project_id=? AND r.lifecycle='open' AND m.member_id IN (`+placeholders+`)
		GROUP BY r.id HAVING COUNT(DISTINCT m.member_id)=?
		ORDER BY CASE WHEN `+routingRoomKeySQL("r.team_flow_room_key")+` THEN 0 WHEN r.team_flow_room_key='general' THEN 1 WHEN r.kind='home' THEN 2 ELSE 3 END,r.created_at,r.id LIMIT 1`, args...).Scan(&shared)
	if err == nil {
		_, err = tx.InsertMessage(Message{RoomID: shared, AuthorKind: "system", AuthorID: "system", Body: body, OnlyTargets: item.agents})
		return err
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	for _, agentID := range item.agents {
		var roomID string
		err := tx.tx.QueryRowContext(tx.ctx, `SELECT r.id FROM room r JOIN room_member m ON m.room_id=r.id AND m.member_kind='agent' AND m.member_id=? AND m.left_at IS NULL
			WHERE r.project_id=? AND r.lifecycle='open'
			ORDER BY CASE WHEN r.team_flow_room_key='general' THEN 0 WHEN r.kind='task' THEN 1 ELSE 2 END,r.created_at,r.id LIMIT 1`, agentID, projectID).Scan(&roomID)
		if errors.Is(err, sql.ErrNoRows) {
			log.Printf("schedule %s stopped with its room %s; agent %s is in no open room, so it gets no notice", item.id, item.roomTitle, agentID)
			continue
		}
		if err != nil {
			return err
		}
		if _, err := tx.InsertMessage(Message{RoomID: roomID, AuthorKind: "system", AuthorID: "system", Body: body, OnlyTargets: []string{agentID}}); err != nil {
			return err
		}
	}
	return nil
}

// roomCloseBusyWorkers lists workers this close would stop that are busy in
// another open room: a pending or running turn, or an open run command. Rooms
// in closingIDs are closing in this same call and do not count.
func (tx *Tx) roomCloseBusyWorkers(closingIDs []string) ([]RoomBusyWorker, error) {
	if len(closingIDs) == 0 {
		return nil, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(closingIDs)), ",")
	type worker struct{ id, slug string }
	seen := map[string]bool{}
	workers := []worker{}
	for _, roomID := range closingIDs {
		rows, err := tx.tx.QueryContext(tx.ctx, `SELECT DISTINCT a.id,a.slug FROM agent a
			JOIN room_member m ON m.member_kind='agent' AND m.member_id=a.id AND m.room_id=? AND m.left_at IS NULL
			WHERE a.home_room_id=? AND a.desired<>'stopped' ORDER BY a.id`, roomID, roomID)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var item worker
			if err := rows.Scan(&item.id, &item.slug); err != nil {
				rows.Close()
				return nil, err
			}
			if !seen[item.id] {
				seen[item.id] = true
				workers = append(workers, item)
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	excludeArgs := make([]any, len(closingIDs))
	for i, id := range closingIDs {
		excludeArgs[i] = id
	}
	busy := []RoomBusyWorker{}
	for _, item := range workers {
		turnRows, err := tx.tx.QueryContext(tx.ctx, `SELECT t.room_id,r.title FROM turn t JOIN room r ON r.id=t.room_id
			WHERE t.agent_id=? AND t.exec IN ('pending','running') AND r.lifecycle='open'
			AND t.room_id NOT IN (`+placeholders+`) ORDER BY t.room_id`, append([]any{item.id}, excludeArgs...)...)
		if err != nil {
			return nil, err
		}
		for turnRows.Next() {
			var roomID, title string
			if err := turnRows.Scan(&roomID, &title); err != nil {
				turnRows.Close()
				return nil, err
			}
			busy = append(busy, RoomBusyWorker{AgentID: item.id, AgentSlug: item.slug, RoomID: roomID, RoomTitle: title, Kind: "turn"})
		}
		err = turnRows.Err()
		turnRows.Close()
		if err != nil {
			return nil, err
		}
		commandRows, err := tx.tx.QueryContext(tx.ctx, `SELECT DISTINCT c.room_id,r.title FROM command_job c JOIN room r ON r.id=c.room_id
			WHERE c.agent_id=? AND c.state IN ('queued','running') AND r.lifecycle='open'
			AND c.room_id NOT IN (`+placeholders+`) ORDER BY c.room_id`, append([]any{item.id}, excludeArgs...)...)
		if err != nil {
			return nil, err
		}
		for commandRows.Next() {
			var roomID, title string
			if err := commandRows.Scan(&roomID, &title); err != nil {
				commandRows.Close()
				return nil, err
			}
			busy = append(busy, RoomBusyWorker{AgentID: item.id, AgentSlug: item.slug, RoomID: roomID, RoomTitle: title, Kind: "command"})
		}
		err = commandRows.Err()
		commandRows.Close()
		if err != nil {
			return nil, err
		}
	}
	sort.SliceStable(busy, func(i, j int) bool {
		if busy[i].AgentID != busy[j].AgentID {
			return busy[i].AgentID < busy[j].AgentID
		}
		if busy[i].Kind != busy[j].Kind {
			return busy[i].Kind == "turn"
		}
		return busy[i].RoomID < busy[j].RoomID
	})
	return busy, nil
}

func (tx *Tx) CloseTaskRoomAsTool(id, actor string, rev int64, cascade bool, closingTurnID string) (Room, []AgentCard, error) {
	return tx.closeTaskRoomAsTool(id, actor, rev, cascade, false, closingTurnID)
}

// CloseTaskRoomAsToolWithForce is CloseTaskRoomAsTool with the force choice:
// true closes as before and stops workers busy in other open rooms.
func (tx *Tx) CloseTaskRoomAsToolWithForce(id, actor string, rev int64, cascade, force bool, closingTurnID string) (Room, []AgentCard, error) {
	return tx.closeTaskRoomAsTool(id, actor, rev, cascade, force, closingTurnID)
}

func (tx *Tx) closeTaskRoomAsTool(id, actor string, rev int64, cascade, force bool, closingTurnID string) (Room, []AgentCard, error) {
	var wasOpen bool
	var kind, flowKey, projectID, title, purpose string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT lifecycle='open',kind,team_flow_room_key,project_id,title,COALESCE(purpose,'') FROM room WHERE id=?`, id).Scan(&wasOpen, &kind, &flowKey, &projectID, &title, &purpose); err != nil {
		return Room{}, nil, err
	}
	if kind == "home" {
		// The home-room guard comes after the permission check, so a caller with no right to the room learns nothing about it.
		if err := tx.roomClosePermission(projectID, id, kind, actor); err != nil {
			return Room{}, nil, err
		}
		return Room{}, nil, ErrHomeRoom
	}
	if flowRoomKind(kind, flowKey, title, purpose) == "routing" {
		// Closing a routing room closes its dispatcher pair in one transaction
		// (F3): ownership, open items and stall rounds fail over, the room is
		// closed with its history kept and the durable audit/notice written.
		closed, err := tx.closeDispatcherPairForRoomLocked(id, actor, rev)
		if err != nil {
			return Room{}, nil, err
		}
		var room Room
		var parent, dm, closedAt sql.NullString
		var memory sql.NullBool
		err = tx.tx.QueryRowContext(tx.ctx, `SELECT r.id,r.project_id,r.parent_id,r.depth,r.kind,r.dm_key,r.title,r.created_by,r.lifecycle,r.gate,r.lifecycle_rev,r.closed_at,r.purpose,r.team_flow_room_key,r.restricted,r.memory_enabled,
			`+roomMemberCountSQL+`,
			(SELECT COUNT(*) FROM message m WHERE m.room_id=r.id),(SELECT COUNT(*) FROM message m WHERE m.room_id=r.id AND m.author_kind!='system')
			FROM room r WHERE r.id=?`, id).
			Scan(&room.ID, &room.ProjectID, &parent, &room.Depth, &room.Kind, &dm, &room.Title, &room.CreatedBy, &room.Lifecycle, &room.Gate, &room.LifecycleRev, &closedAt,
				&room.Purpose, &room.TeamFlowRoomKey, &room.Restricted, &memory, &room.MemberCount, &room.MessageCount, &room.UserMessageCount)
		if err != nil {
			return Room{}, nil, err
		}
		room.ParentID, room.DMKey, room.ClosedAt = parent.String, dm.String, closedAt.String
		if memory.Valid {
			room.MemoryEnabled = &memory.Bool
		}
		return room, closed.Controls, nil
	}
	// The home and flow-room guards come after the permission check, so a caller with no right to the room learns nothing about it.
	if err := tx.roomClosePermission(projectID, id, kind, actor); err != nil {
		return Room{}, nil, err
	}
	if kind == "home" {
		return Room{}, nil, ErrHomeRoom
	}
	if flowKey != "" {
		return Room{}, nil, ErrFlowRoom
	}
	// Closing stops every agent whose home room is the requested room or,
	// with cascade, one of its descendants. A stopped worker can be resumed,
	// but a stopped lead or dispatcher cannot (ResumeAgentAsTool refuses
	// those roles), so a close would strand it: the refusal names the agents
	// and their rooms. A person closing is unaffected.
	type homeLead struct{ slug, role, roomID string }
	var leadQuery *sql.Rows
	var leadErr error
	if cascade {
		leadQuery, leadErr = tx.tx.QueryContext(tx.ctx, `WITH RECURSIVE descendants(id) AS (
			SELECT id FROM room WHERE id=? UNION ALL
			SELECT r.id FROM room r JOIN descendants d ON r.parent_id=d.id
		) SELECT a.slug,ro.role_key,d.id FROM agent a JOIN role ro ON ro.id=a.role_id
		JOIN descendants d ON d.id=a.home_room_id
		WHERE a.project_id=? AND a.revoked_at IS NULL AND a.desired<>'stopped'
		AND ro.role_key IN ('leader','dispatcher') ORDER BY a.slug,d.id`, id, projectID)
	} else {
		leadQuery, leadErr = tx.tx.QueryContext(tx.ctx, `SELECT a.slug,ro.role_key,? FROM agent a JOIN role ro ON ro.id=a.role_id
		WHERE a.home_room_id=? AND a.project_id=? AND a.revoked_at IS NULL AND a.desired<>'stopped'
		AND ro.role_key IN ('leader','dispatcher') ORDER BY a.slug`, id, id, projectID)
	}
	if leadErr != nil {
		return Room{}, nil, leadErr
	}
	var leadHomes []homeLead
	for leadQuery.Next() {
		var item homeLead
		if err := leadQuery.Scan(&item.slug, &item.role, &item.roomID); err != nil {
			leadQuery.Close()
			return Room{}, nil, err
		}
		leadHomes = append(leadHomes, item)
	}
	leadErr = leadQuery.Err()
	leadQuery.Close()
	if leadErr != nil {
		return Room{}, nil, leadErr
	}
	if len(leadHomes) > 0 {
		slugs := make([]string, 0, len(leadHomes))
		for _, item := range leadHomes {
			slugs = append(slugs, item.slug)
		}
		return Room{}, nil, &LeadHomeRoomError{Slugs: slugs}
	}
	controls, err := tx.beginRoomCloseWithOptions(id, actor, rev, cascade, false, true, force, closingTurnID)
	if err != nil {
		return Room{}, nil, err
	}
	var room Room
	var parent, dm, closed sql.NullString
	var memory sql.NullBool
	err = tx.tx.QueryRowContext(tx.ctx, `SELECT r.id,r.project_id,r.parent_id,r.depth,r.kind,r.dm_key,r.title,r.created_by,r.lifecycle,r.gate,r.lifecycle_rev,r.closed_at,r.purpose,r.team_flow_room_key,r.restricted,r.memory_enabled,
		`+roomMemberCountSQL+`,
		(SELECT COUNT(*) FROM message m WHERE m.room_id=r.id),(SELECT COUNT(*) FROM message m WHERE m.room_id=r.id AND m.author_kind!='system')
		FROM room r WHERE r.id=?`, id).
		Scan(&room.ID, &room.ProjectID, &parent, &room.Depth, &room.Kind, &dm, &room.Title, &room.CreatedBy, &room.Lifecycle, &room.Gate, &room.LifecycleRev, &closed,
			&room.Purpose, &room.TeamFlowRoomKey, &room.Restricted, &memory, &room.MemberCount, &room.MessageCount, &room.UserMessageCount)
	if err != nil {
		return Room{}, nil, err
	}
	room.ParentID, room.DMKey, room.ClosedAt = parent.String, dm.String, closed.String
	if memory.Valid {
		room.MemoryEnabled = &memory.Bool
	}
	if wasOpen && room.Lifecycle == "closing" && room.ParentID != "" {
		// The notice names the closer and the closed room by their stored tokens (an agent name or a title is reusable);
		// the human view translates them.
		if _, err := tx.InsertMessage(Message{RoomID: room.ParentID, AuthorKind: "system", AuthorID: "system",
			Body: fmt.Sprintf("@%s archived task room #%s", actor, room.ID), OnlyTargets: []string{}, Routine: true}); err != nil {
			return Room{}, nil, err
		}
	}
	return room, controls, nil
}

func (tx *Tx) roomLifecyclePermission(projectID, actor string) error {
	var role string
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT role FROM membership WHERE project_id=? AND user_id=?`, projectID, actor).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrForbidden
	}
	if err != nil {
		return err
	}
	if role != "owner" && role != "operator" {
		return ErrForbidden
	}
	return nil
}

// A private chat belongs to its human peer. The project owner may also
// archive or reopen it, but other project members may not manage it.
func (tx *Tx) roomClosePermission(projectID, roomID, kind, actor string) error {
	// A chat between agents hangs off the reserved agent-chat project, which neither an agent nor a person is a member of: a member agent, or
	// a person who may write in it, may archive or reopen it.
	if projectID == AgentDMProjectID && kind == "dm" {
		var allowed bool
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM room_member m JOIN agent a ON a.id=m.member_id AND a.revoked_at IS NULL
				WHERE m.room_id=? AND m.member_kind='agent' AND m.member_id=? AND m.left_at IS NULL)
			OR EXISTS(SELECT 1 FROM room r WHERE r.id=? AND `+agentDMWriterSQL+`)`, roomID, actor, roomID, actor).Scan(&allowed); err != nil {
			return err
		}
		if !allowed {
			return ErrForbidden
		}
		return nil
	}
	// An agent manages a task room through the durable ownership predicate:
	// the lead project-wide, a dispatcher only a room its assigner owns.
	var active bool
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT a.desired='active' AND a.revoked_at IS NULL
		FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=? AND a.project_id=?`, actor, projectID).Scan(&active)
	if err == nil {
		if kind == "task" && active {
			if err := tx.agentMayManage(actor, "room", roomID, "close"); err != nil {
				if errors.Is(err, ErrRoomNotOwned) {
					return err
				}
				if errors.Is(err, ErrForbidden) {
					return ErrForbidden
				}
				return err
			}
			return nil
		}
		return ErrForbidden
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if kind != "dm" {
		return tx.roomLifecyclePermission(projectID, actor)
	}
	var role string
	err = tx.tx.QueryRowContext(tx.ctx, `SELECT role FROM membership WHERE project_id=? AND user_id=?`, projectID, actor).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrForbidden
	}
	if err != nil {
		return err
	}
	if role == "owner" {
		return nil
	}
	var peer bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM room_member
		WHERE room_id=? AND member_kind='user' AND member_id=? AND left_at IS NULL)`, roomID, actor).Scan(&peer); err != nil {
		return err
	}
	if !peer {
		return ErrForbidden
	}
	return nil
}

func (tx *Tx) roomHomeAgents(roomID string) ([]AgentCard, error) {
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT DISTINCT a.id,a.desired,a.desired_rev,a.generation FROM agent a
		JOIN room_member m ON m.member_kind='agent' AND m.member_id=a.id AND m.room_id=? AND m.left_at IS NULL
		WHERE a.home_room_id=? ORDER BY a.id`, roomID, roomID)
	if err != nil {
		return nil, err
	}
	cards := []AgentCard{}
	for rows.Next() {
		var card AgentCard
		if err := rows.Scan(&card.ID, &card.Desired, &card.DesiredRev, &card.Generation); err != nil {
			rows.Close()
			return nil, err
		}
		cards = append(cards, card)
	}
	err = rows.Err()
	rows.Close()
	return cards, err
}

// RoomCloseGrace is how long a closing room keeps its running turns and its
// resumable workers before the close advances: the period a repeated
// close-driven delete has to wait out.
const RoomCloseGrace = 30 * time.Second

// RoomCloseRetryAfter reports the seconds left of a closing room's grace
// period, measured from its latest close-start event: the earliest a repeated
// close-driven delete may find the room closed. It answers at least 1, so a
// caller whose grace is already over still leaves time for one advance.
func (s *Store) RoomCloseRetryAfter(ctx context.Context, id string, grace time.Duration) (int, error) {
	var started string
	if err := s.db.QueryRowContext(ctx, `SELECT created_at FROM event WHERE room_id=? AND kind='room_closing' ORDER BY seq DESC LIMIT 1`, id).Scan(&started); err != nil {
		return 0, err
	}
	begin, err := time.Parse(timestampLayout, started)
	if err != nil {
		return 0, err
	}
	seconds := int(time.Until(begin.Add(grace)).Seconds()) + 1
	if seconds < 1 {
		seconds = 1
	}
	return seconds, nil
}

// RoomCloseDeadline reports when a closing room becomes closed: the start of
// its latest close plus the grace period. found is false when the room has no
// close-start event (an open or never-closed room).
func (tx *Tx) RoomCloseDeadline(roomID string, grace time.Duration) (time.Time, bool, error) {
	var started string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT created_at FROM event WHERE room_id=? AND kind='room_closing' ORDER BY seq DESC LIMIT 1`, roomID).Scan(&started); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return time.Time{}, false, nil
		}
		return time.Time{}, false, err
	}
	begin, err := time.Parse(timestampLayout, started)
	if err != nil {
		return time.Time{}, false, err
	}
	return begin.Add(grace), true, nil
}

// AdvanceRoomClosures is safe to repeat after a restart. The close-start event
// supplies the grace-period clock, and the ordinary Stop transition handles
// pending and running turns and their recovery state.
func (s *Store) AdvanceRoomClosures(ctx context.Context, grace time.Duration) ([]AgentCard, []RoomCloseFailure, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM room WHERE lifecycle='closing' ORDER BY depth DESC,created_at,id`)
	if err != nil {
		return nil, nil, err
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, nil, err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, nil, err
	}
	controls := []AgentCard{}
	failures := []RoomCloseFailure{}
	for _, id := range ids {
		roomControls := []AgentCard{}
		err := s.Tx(ctx, func(tx *Tx) error {
			var projectID, kind, lifecycle, started string
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT project_id,kind,lifecycle FROM room WHERE id=?`, id).Scan(&projectID, &kind, &lifecycle); err != nil {
				return err
			}
			if lifecycle != "closing" {
				return nil
			}
			var children int
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM room WHERE parent_id=? AND lifecycle!='closed'`, id).Scan(&children); err != nil {
				return err
			}
			if children != 0 {
				return nil
			}
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT created_at FROM event WHERE room_id=? AND kind='room_closing' ORDER BY seq DESC LIMIT 1`, id).Scan(&started); err != nil {
				return err
			}
			begin, err := time.Parse(timestampLayout, started)
			if err != nil {
				return err
			}
			cards, err := tx.roomHomeAgents(id)
			if err != nil {
				return err
			}
			var actor string
			if len(cards) > 0 {
				if err := tx.tx.QueryRowContext(tx.ctx, `SELECT user_id FROM membership WHERE project_id=? AND role='owner' ORDER BY user_id LIMIT 1`, projectID).Scan(&actor); err != nil {
					return err
				}
			}
			withinGrace := time.Since(begin) < grace
			waiting := false
			if withinGrace {
				var roomRunning int
				if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM turn WHERE room_id=? AND exec='running'`, id).Scan(&roomRunning); err != nil {
					return err
				}
				waiting = roomRunning > 0
				// A task room must remain resumable throughout the grace period,
				// including when its workers had no turn running at close time.
				waiting = waiting || kind == "task" && len(cards) > 0
			}
			blocked := false
			for _, card := range cards {
				if card.Desired == "stopped" {
					continue
				}
				if withinGrace {
					var agentRunning int
					if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM turn WHERE agent_id=? AND exec='running'`, card.ID).Scan(&agentRunning); err != nil {
						return err
					}
					if agentRunning > 0 {
						waiting = true
						continue
					}
				}
				updated, err := tx.SetAgentDesired(card.ID, actor, "stopped", card.DesiredRev)
				if err != nil {
					if errors.Is(err, ErrInvalidTransition) {
						blocked = true
						var already bool
						if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM event WHERE kind='room_close_blocked' AND room_id=? AND agent_id=?)`, id, card.ID).Scan(&already); err != nil {
							return err
						}
						if !already {
							if _, err := tx.AppendEvent(Event{Kind: "room_close_blocked", ProjectID: projectID, RoomID: id, AgentID: card.ID,
								PayloadJSON: payloadJSON(map[string]string{"agent_id": card.ID, "reason": "agent_stop_invalid_transition"})}); err != nil {
								return err
							}
						}
						continue
					}
					return err
				}
				roomControls = append(roomControls, updated)
				if kind == "task" {
					if _, err := tx.InsertMessage(Message{RoomID: id, AuthorKind: "system", AuthorID: "system",
						Body: fmt.Sprintf("@%s stopped because the room closed; resume with `resume_agent`", card.ID)}); err != nil {
						return err
					}
				}
			}
			if blocked || waiting {
				return nil
			}
			if _, err := tx.Exec(`UPDATE outbox SET state='held',held_reason='room_closed' WHERE room_id=? AND state IN ('proposed','validated')`, id); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE room SET lifecycle='closed',lifecycle_rev=lifecycle_rev+1,closed_at=? WHERE id=?`, timestamp(), id); err != nil {
				return err
			}
			if err := tx.settleRoomInbox(id); err != nil {
				return err
			}
			if _, err := tx.AppendEvent(Event{Kind: "room_closed", ProjectID: projectID, RoomID: id, PayloadJSON: payloadJSON(map[string]string{"room_id": id})}); err != nil {
				return err
			}
			return tx.cancelDispatcherRoundsForClosedRoom(id)
		})
		if err != nil {
			failures = append(failures, RoomCloseFailure{RoomID: id, Err: err})
			continue
		}
		controls = append(controls, roomControls...)
	}
	return controls, failures, nil
}

// RoomClosePermissionAllowed reports whether the actor may close or reopen the
// room (the check roomClosePermission runs inside its own transactions), for a
// refusal text that can name the action the caller can take. It writes nothing.
func (s *Store) RoomClosePermissionAllowed(ctx context.Context, id, actor string) (bool, error) {
	var projectID, kind string
	err := s.db.QueryRowContext(ctx, `SELECT project_id,kind FROM room WHERE id=?`, id).Scan(&projectID, &kind)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	allowed := false
	err = s.Tx(ctx, func(tx *Tx) error {
		if err := tx.roomClosePermission(projectID, id, kind, actor); err != nil {
			if errors.Is(err, ErrForbidden) {
				return nil
			}
			return err
		}
		allowed = true
		return nil
	})
	return allowed, err
}

func (s *Store) ReopenRoom(ctx context.Context, id, actor string, rev int64) (Room, error) {
	err := s.Tx(ctx, func(tx *Tx) error {
		var projectID, kind, lifecycle, key, title, purpose string
		var parentID sql.NullString
		var currentRev int64
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT project_id,parent_id,kind,lifecycle,lifecycle_rev,COALESCE(team_flow_room_key,''),title,COALESCE(purpose,'') FROM room WHERE id=?`, id).Scan(&projectID, &parentID, &kind, &lifecycle, &currentRev, &key, &title, &purpose); err != nil {
			return err
		}
		if err := tx.roomClosePermission(projectID, id, kind, actor); err != nil {
			return err
		}
		if flowRoomKind(kind, key, title, purpose) == "routing" {
			// A closed routing room is a closed dispatcher pair: reopening it
			// would revive a track whose dispatcher resume is refused.
			return ErrTrackClosed
		}
		if rev != currentRev {
			return &StaleRoomRevError{Rev: currentRev}
		}
		if lifecycle == "open" {
			return nil
		}
		if lifecycle != "closed" {
			return ErrInvalidTransition
		}
		if parentID.Valid {
			var parentLifecycle string
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT lifecycle FROM room WHERE id=?`, parentID.String).Scan(&parentLifecycle); err != nil {
				return err
			}
			if parentLifecycle != "open" {
				return ErrInvalidTransition
			}
		}
		// Daily limits are per project now, so no room is paused by a budget of its own.
		if _, err := tx.Exec(`UPDATE room SET lifecycle='open',gate=CASE WHEN control_desired='active' THEN 'open' ELSE 'paused' END,
			lifecycle_rev=lifecycle_rev+1,closed_at=NULL WHERE id=?`, id); err != nil {
			return err
		}
		// A closed room gets no automatic lead, so a lead that arrived or was backfilled meanwhile is put in now.
		if kind != "dm" {
			if err := tx.joinLeadsToRoom(id, projectID); err != nil {
				return err
			}
		}
		_, err := tx.AppendEvent(Event{Kind: "room_reopened", ProjectID: projectID, RoomID: id, PayloadJSON: payloadJSON(map[string]string{"room_id": id})})
		return err
	})
	if err != nil {
		return Room{}, err
	}
	return s.RoomByID(ctx, id)
}

// sharedTaskRoomAccess reports whether a flow coordinator (or the project lead) may act on an open, unkeyed task room directly under
// the home or a flow's general room, one it may not be a member of, such as a room made before a flow switch. With join set it also
// joins the room, to brief there, unless it already has an active membership (an existing, possibly quiet, membership is left alone) or
// the flow's join rules refuse the role (the lead): the actor still has access, it just stays outside. For any other room or actor it
// does nothing and reports false.
func (tx *Tx) sharedTaskRoomAccess(projectID, roomID, actor string, join bool) (bool, error) {
	var shared bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT x.kind='task' AND x.lifecycle='open' AND x.team_flow_room_key='' AND (p.kind='home' OR p.team_flow_room_key='general')
		FROM room x JOIN room p ON p.id=x.parent_id WHERE x.id=? AND x.project_id=?`, roomID, projectID).Scan(&shared); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	if !shared {
		return false, nil
	}
	if err := tx.authorizeSpawnActor(projectID, "agent", actor, false); err != nil {
		if errors.Is(err, ErrForbidden) {
			return false, nil
		}
		return false, err
	}
	if err := tx.agentMayManage(actor, "room", roomID, "join"); err != nil {
		if errors.Is(err, ErrForbidden) {
			return false, nil
		}
		return false, err
	}
	if !join {
		return true, nil
	}
	var member bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM room_member WHERE room_id=? AND member_kind='agent' AND member_id=? AND left_at IS NULL)`, roomID, actor).Scan(&member); err != nil {
		return false, err
	}
	if member {
		return true, nil
	}
	if err := tx.AddMember(roomID, "agent", actor); err != nil && !errors.Is(err, ErrTeamFlowRule) {
		return false, err
	}
	return true, nil
}
