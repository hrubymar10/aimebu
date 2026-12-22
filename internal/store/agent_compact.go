package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

type UnsupportedCompactionError struct{ Tool string }

func (e *UnsupportedCompactionError) Error() string {
	return fmt.Sprintf("%s does not support explicit compaction", e.Tool)
}

type UnsupportedCompactSupervisorError struct{}

func (*UnsupportedCompactSupervisorError) Error() string { return "needs a newer supervisor" }

type AgentCompactState struct {
	Status        string `json:"status"`
	RequestedByID string `json:"requested_by_id"`
	Error         string `json:"error,omitempty"`
	ExpiresInMS   *int64 `json:"expires_in_ms,omitempty"` // milliseconds left in the card line window, for done and failed
}

type AgentCompactCardInfo struct {
	CanRequest bool
	State      *AgentCompactState
}

// AgentCompactStatesForRoom reads one pending or most recent person request
// result per card without a query for each agent. A queued request whose turn
// has already been dispatched (its compaction runs before that turn starts) is
// not reported as pending: the card must not claim "queued for the next turn"
// next to a turn that is already on its way. A done or failed result stays only
// within the card line window and goes once a newer turn of the agent has been
// dispatched after the result was recorded.
func (s *Store) AgentCompactStatesForRoom(ctx context.Context, roomID, userID string) (map[string]AgentCompactCardInfo, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return nil, err
	}
	now := s.resourceNow()
	rows, err := s.readDB.QueryContext(ctx, `SELECT a.id,
		EXISTS(SELECT 1 FROM membership mb WHERE mb.project_id=a.project_id AND mb.user_id=? AND mb.role IN ('owner','operator'))
		OR EXISTS(SELECT 1 FROM room_member own WHERE own.room_id=m.room_id AND own.member_kind='user' AND own.member_id=? AND own.left_at IS NULL),
		CASE WHEN c.id IS NOT NULL AND EXISTS(SELECT 1 FROM turn st WHERE st.agent_id=a.id AND st.exec IN ('pending','running')
				AND EXISTS(SELECT 1 FROM event se WHERE se.turn_id=st.id AND se.kind='turn_dispatch_requested' AND se.created_at>c.requested_at)) THEN ''
			WHEN c.id IS NOT NULL THEN 'pending' WHEN e.kind='agent_compact_done' THEN 'done' WHEN e.kind='agent_compact_failed' THEN 'failed' ELSE '' END,
		CASE WHEN c.id IS NOT NULL AND EXISTS(SELECT 1 FROM turn st WHERE st.agent_id=a.id AND st.exec IN ('pending','running')
				AND EXISTS(SELECT 1 FROM event se WHERE se.turn_id=st.id AND se.kind='turn_dispatch_requested' AND se.created_at>c.requested_at)) THEN ''
			WHEN c.id IS NOT NULL THEN c.requested_by_id ELSE COALESCE(json_extract(e.payload_json,'$.requested_by_id'),'') END,
		CASE WHEN c.id IS NOT NULL AND EXISTS(SELECT 1 FROM turn st WHERE st.agent_id=a.id AND st.exec IN ('pending','running')
				AND EXISTS(SELECT 1 FROM event se WHERE se.turn_id=st.id AND se.kind='turn_dispatch_requested' AND se.created_at>c.requested_at)) THEN ''
			WHEN c.id IS NOT NULL THEN '' ELSE COALESCE(json_extract(e.payload_json,'$.error'),'') END,
		COALESCE(e.created_at,''),
		EXISTS(SELECT 1 FROM event se WHERE se.agent_id=a.id AND se.kind='turn_dispatch_requested' AND se.rowid>e.rowid)
		FROM agent a JOIN room_member m ON m.member_kind='agent' AND m.member_id=a.id AND m.left_at IS NULL
		LEFT JOIN agent_context_compact c ON c.agent_id=a.id
		LEFT JOIN event e ON e.rowid=(SELECT e2.rowid FROM event e2 WHERE e2.agent_id=a.id AND e2.kind IN ('agent_compact_done','agent_compact_failed') ORDER BY e2.rowid DESC LIMIT 1)
		WHERE m.room_id=?`, userID, userID, roomID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	states := map[string]AgentCompactCardInfo{}
	for rows.Next() {
		var agentID, resultAt string
		var state AgentCompactState
		var allowed, newerTurn bool
		if err := rows.Scan(&agentID, &allowed, &state.Status, &state.RequestedByID, &state.Error, &resultAt, &newerTurn); err != nil {
			return nil, err
		}
		if state.Status == "done" || state.Status == "failed" {
			remaining, visible := cardLineRemaining(resultAt, now)
			if newerTurn || !visible {
				state = AgentCompactState{}
			} else {
				ms := remaining.Milliseconds()
				state.ExpiresInMS = &ms
			}
		}
		info := AgentCompactCardInfo{CanRequest: allowed}
		if state.Status != "" {
			info.State = &state
		}
		states[agentID] = info
	}
	return states, rows.Err()
}

// RequestAgentCompact queues an explicit native-session compaction. The
// request is consumed by a supervisor event, so a server restart keeps it.
func (tx *Tx) RequestAgentCompact(agentID, actorID string, rev int64, supervisorSupportsRequest bool) (AgentCard, error) {
	var actorProject, actorRole, actorDesired, flow string
	var lead, spawn bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT a.project_id,r.role_key,a.desired,r.cap_is_lead,r.cap_can_spawn,p.team_flow_key
		FROM agent a JOIN role r ON r.id=a.role_id JOIN project p ON p.id=a.project_id
		WHERE a.id=? AND a.revoked_at IS NULL`, actorID).
		Scan(&actorProject, &actorRole, &actorDesired, &lead, &spawn, &flow); err != nil {
		return AgentCard{}, ErrForbidden
	}
	if agentID != actorID {
		if actorDesired != "active" || (!lead && (actorRole != "dispatcher" || !flowManages(flow, actorRole, lead, spawn))) {
			return AgentCard{}, ErrForbidden
		}
	} else if actorDesired != "active" {
		return AgentCard{}, ErrForbidden
	}
	return tx.requestAgentCompact(agentID, "agent", actorID, actorProject, actorRole, lead, rev, supervisorSupportsRequest)
}

// RequestPersonAgentCompact uses the same queue and transition checks as the
// agent tool. A project owner or operator, or a person currently sharing a
// room with the target, may request it.
func (tx *Tx) RequestPersonAgentCompact(agentID, userID string, rev int64, supervisorSupportsRequest bool) (AgentCard, error) {
	var projectID string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT project_id FROM agent WHERE id=? AND revoked_at IS NULL`, agentID).Scan(&projectID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return AgentCard{}, ErrForbidden
		}
		return AgentCard{}, err
	}
	var allowed bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT
		EXISTS(SELECT 1 FROM membership WHERE project_id=? AND user_id=? AND role IN ('owner','operator'))
		OR EXISTS(SELECT 1 FROM room_member own JOIN room_member target ON target.room_id=own.room_id AND target.member_kind='agent' AND target.member_id=? AND target.left_at IS NULL
			WHERE own.member_kind='user' AND own.member_id=? AND own.left_at IS NULL)`, projectID, userID, agentID, userID).Scan(&allowed); err != nil {
		return AgentCard{}, err
	}
	if !allowed {
		return AgentCard{}, ErrForbidden
	}
	return tx.requestAgentCompact(agentID, "user", userID, projectID, "", false, rev, supervisorSupportsRequest)
}

func (tx *Tx) requestAgentCompact(agentID, actorKind, actorID, actorProject, actorRole string, lead bool, rev int64, supervisorSupportsRequest bool) (AgentCard, error) {
	var projectID, targetRole, desired, observed, tool, variant string
	var generation int
	var currentRev int64
	var targetLead, blocked bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT a.project_id,r.role_key,a.desired,a.observed,a.tool,a.variant,a.generation,a.desired_rev,r.cap_is_lead,a.recovery_block
		FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=? AND a.revoked_at IS NULL`, agentID).
		Scan(&projectID, &targetRole, &desired, &observed, &tool, &variant, &generation, &currentRev, &targetLead, &blocked); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return AgentCard{}, ErrForbidden
		}
		return AgentCard{}, err
	}
	// An agent compacting its own session skips the managed-target and flow checks: any active agent may queue
	// compaction of itself, whatever its role. Every other agent target keeps the manager and flow rules.
	self := actorKind == "agent" && agentID == actorID
	if projectID != actorProject || (actorKind == "agent" && !self && (targetLead || targetRole == "advisor" || (!lead && targetRole == "dispatcher"))) {
		return AgentCard{}, ErrForbidden
	}
	if actorKind == "agent" && !lead && !self {
		if err := tx.flowActorMayTargetAgent(projectID, actorID, agentID, targetRole, "compact"); err != nil {
			return AgentCard{}, err
		}
		if err := tx.agentMayManage(actorID, "agent", agentID, "compact"); err != nil {
			return AgentCard{}, err
		}
	}
	if rev != currentRev {
		return AgentCard{}, ErrStaleRev
	}
	if !adapter.SupportsExplicitCompaction(tool, variant) {
		return AgentCard{}, &UnsupportedCompactionError{Tool: tool}
	}
	if !supervisorSupportsRequest {
		return AgentCard{}, &UnsupportedCompactSupervisorError{}
	}
	if desired != "active" || blocked || observed == "stopped" {
		return AgentCard{}, ErrInvalidTransition
	}
	if observed != "in_turn" && observed != "interrupting" {
		var sessionReady bool
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM session WHERE agent_id=? AND generation=? AND native_session_started_at IS NOT NULL AND ended_at IS NULL)`, agentID, generation).Scan(&sessionReady); err != nil {
			return AgentCard{}, err
		}
		if !sessionReady {
			return AgentCard{}, ErrInvalidTransition
		}
	}
	var staleID string
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT id FROM agent_context_compact WHERE agent_id=? AND generation<>?`, agentID, generation).Scan(&staleID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return AgentCard{}, err
	}
	if staleID != "" {
		if err := tx.settleAgentCompact(staleID, agentID, "failed", "agent generation changed before compaction ran", ""); err != nil {
			return AgentCard{}, err
		}
	}
	var pending bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM agent_context_compact WHERE agent_id=?) OR EXISTS(SELECT 1 FROM agent_context_clear WHERE agent_id=?) OR EXISTS(SELECT 1 FROM agent_switch WHERE agent_id=? AND state IN ('draining','starting','stopping'))`, agentID, agentID, agentID).Scan(&pending); err != nil {
		return AgentCard{}, err
	}
	if pending {
		return AgentCard{}, ErrInvalidTransition
	}
	if err := tx.refuseArchived(projectID); err != nil {
		return AgentCard{}, err
	}
	id, err := newID("cmp")
	if err != nil {
		return AgentCard{}, err
	}
	if _, err := tx.Exec(`INSERT INTO agent_context_compact(id,agent_id,generation,requested_by_kind,requested_by_id,requested_at) VALUES (?,?,?,?,?,?)`, id, agentID, generation, actorKind, actorID, timestamp()); err != nil {
		return AgentCard{}, err
	}
	return tx.agentCardByID(agentID)
}

func (tx *Tx) pendingCompactRequest(agentID string, generation int) (string, error) {
	var id string
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT id FROM agent_context_compact WHERE agent_id=? AND generation=?`, agentID, generation).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// A queued request belongs to one native session generation. If that
// generation ends before dispatch, report the failure to its requester and
// remove the row so the next generation can accept a new request.
func (tx *Tx) failPendingAgentCompact(agentID, reason string) error {
	var id string
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT id FROM agent_context_compact WHERE agent_id=?`, agentID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return tx.settleAgentCompact(id, agentID, "failed", reason, "")
}

// SettleAgentCompact records the result before removing a pending request.
// A stale result after an agent switch or a replay has no side effects.
func (s *Store) SettleAgentCompact(ctx context.Context, requestID, agentID, status, reason string) error {
	return s.Tx(ctx, func(tx *Tx) error {
		return tx.settleAgentCompact(requestID, agentID, status, reason, "")
	})
}

func (tx *Tx) settleAgentCompact(requestID, agentID, status, reason, turnID string) error {
	if status != "done" && status != "failed" {
		return ErrInvalidTransition
	}
	var requesterKind, requesterID, projectID string
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT c.requested_by_kind,c.requested_by_id,a.project_id FROM agent_context_compact c JOIN agent a ON a.id=c.agent_id WHERE c.id=? AND c.agent_id=?`, requestID, agentID).Scan(&requesterKind, &requesterID, &projectID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM agent_context_compact WHERE id=? AND agent_id=?`, requestID, agentID); err != nil {
		return err
	}
	var roomID string
	if requesterKind == "agent" {
		err = tx.tx.QueryRowContext(tx.ctx, `SELECT r.id FROM room r JOIN room_member m ON m.room_id=r.id AND m.member_kind='agent' AND m.member_id=? AND m.left_at IS NULL
			WHERE r.project_id=? AND r.lifecycle='open' ORDER BY CASE WHEN r.id=(SELECT room_id FROM turn WHERE id=?) THEN 0 ELSE 1 END,r.created_at LIMIT 1`, requesterID, projectID, turnID).Scan(&roomID)
	} else {
		err = tx.tx.QueryRowContext(tx.ctx, `SELECT r.id FROM room r JOIN room_member m ON m.room_id=r.id AND m.member_kind='agent' AND m.member_id=? AND m.left_at IS NULL
			WHERE r.project_id=? AND r.lifecycle='open' ORDER BY CASE WHEN EXISTS(SELECT 1 FROM room_member own WHERE own.room_id=r.id AND own.member_kind='user' AND own.member_id=? AND own.left_at IS NULL) THEN 0 ELSE 1 END,r.created_at LIMIT 1`, agentID, projectID, requesterID).Scan(&roomID)
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	kind := "agent_context_compact_result"
	if requesterKind == "user" {
		kind = "agent_compact_" + status
	}
	if _, err := tx.AppendEvent(Event{Kind: kind, ProjectID: projectID, RoomID: roomID, AgentID: agentID, TurnID: turnID,
		PayloadJSON: payloadJSON(map[string]string{"request_id": requestID, "requested_by_kind": requesterKind, "requested_by_id": requesterID, "status": status, "error": reason})}); err != nil {
		return err
	}
	if status == "done" {
		return nil
	}
	return tx.postAgentContextNotice(agentID, fmt.Sprintf("Compaction of @%s failed: %s", agentID, strings.TrimSpace(reason)))
}
