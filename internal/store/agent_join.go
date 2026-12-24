package store

import (
	"context"
	"database/sql"
	"errors"
)

var (
	ErrAgentJoinRoomNotFound  = errors.New("room not found")
	ErrAgentJoinAgentNotFound = errors.New("agent not found")
	ErrAgentJoinInvalidKind   = errors.New("only task rooms accept agents")
	ErrAgentJoinRoomClosed    = errors.New("room is closed")
	ErrAgentJoinAgentStopped  = errors.New("agent is stopped")
)

// ForeignAgentError is the own-both refusal: a non-lead coordinator tried to
// seat an existing agent that another coordinator owns in a task room its own
// track owns. It wraps ErrForbidden, so every generic forbidden branch and
// test keeps matching, while the add-agent tool handler can answer with the
// agent, its owner and the next step instead of a bare forbidden.
type ForeignAgentError struct {
	Agent string // the target agent's slug
	Owner string // the owning coordinator's slug, or "the project leader"
}

func (e *ForeignAgentError) Error() string {
	return "agent " + e.Agent + " is owned by " + e.Owner + "; spawn your own agent in a room your track owns, or ask the project leader to reassign it to your track"
}

// Unwrap keeps every generic ErrForbidden check matching the refusal.
func (e *ForeignAgentError) Unwrap() error { return ErrForbidden }

// foreignAgentErrorFor resolves the owner's slug (or the project leader) so
// the refusal names who holds the agent; any lookup failure keeps the bare
// forbidden rather than masking it as the typed refusal.
func foreignAgentErrorFor(ctx context.Context, q rowQuerier, agentSlug, ownerID string) error {
	if ownerID == "" {
		return &ForeignAgentError{Agent: agentSlug, Owner: "the project leader"}
	}
	var ownerSlug string
	var ownerLead bool
	if err := q.QueryRowContext(ctx, `SELECT a.slug,r.cap_is_lead FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=?`, ownerID).Scan(&ownerSlug, &ownerLead); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return &ForeignAgentError{Agent: agentSlug, Owner: "the project leader"}
		}
		return err
	}
	if ownerLead {
		return &ForeignAgentError{Agent: agentSlug, Owner: "the project leader"}
	}
	return &ForeignAgentError{Agent: agentSlug, Owner: ownerSlug}
}

// AddExistingAgentToTaskRoom checks the coordinator, room and agent in the
// same transaction as the membership and its one-time notice.
func (s *Store) AddExistingAgentToTaskRoom(ctx context.Context, actorID, roomID, agentID string) (AgentCard, bool, error) {
	var card AgentCard
	var joined bool
	err := s.Tx(ctx, func(tx *Tx) error {
		var actorProject, actorSlug, actorRole, actorDesired string
		var actorLead bool
		var actorRevoked bool
		err := tx.tx.QueryRowContext(tx.ctx, `SELECT a.project_id,a.slug,r.role_key,r.cap_is_lead,a.desired,a.revoked_at IS NOT NULL
			FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=?`, actorID).
			Scan(&actorProject, &actorSlug, &actorRole, &actorLead, &actorDesired, &actorRevoked)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrForbidden
		}
		if err != nil {
			return err
		}
		if actorRevoked || actorDesired != "active" || (!actorLead && actorRole != "dispatcher") {
			return ErrForbidden
		}
		var roomProject, roomKind, lifecycle string
		err = tx.tx.QueryRowContext(tx.ctx, `SELECT project_id,kind,lifecycle FROM room WHERE id=?`, roomID).
			Scan(&roomProject, &roomKind, &lifecycle)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrAgentJoinRoomNotFound
		}
		if err != nil {
			return err
		}
		if roomKind == "dm" {
			var own int
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM room_member WHERE room_id=? AND member_kind='agent' AND member_id=? AND left_at IS NULL`, roomID, actorID).Scan(&own); err != nil {
				return err
			}
			if own == 0 {
				return ErrAgentJoinRoomNotFound
			}
			return ErrAgentJoinInvalidKind
		}
		if roomProject != actorProject {
			return ErrAgentJoinRoomNotFound
		}
		if roomKind != "task" {
			return ErrAgentJoinInvalidKind
		}
		if lifecycle != "open" {
			return ErrAgentJoinRoomClosed
		}
		var agentProject, agentSlug, desired string
		var revoked bool
		err = tx.tx.QueryRowContext(tx.ctx, `SELECT project_id,slug,desired,revoked_at IS NOT NULL FROM agent WHERE id=?`, agentID).
			Scan(&agentProject, &agentSlug, &desired, &revoked)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrAgentJoinAgentNotFound
		}
		if err != nil {
			return err
		}
		if agentProject != actorProject {
			return ErrAgentJoinAgentNotFound
		}
		if desired == "stopped" || revoked {
			return ErrAgentJoinAgentStopped
		}
		roomOwner, err := ownerOfRoom(tx.ctx, tx.tx, roomID)
		if err != nil {
			return err
		}
		agentOwner, err := ownerOfAgent(tx.ctx, tx.tx, agentID)
		if err != nil {
			return err
		}
		if err := tx.agentMayManage(actorID, "room", roomID, "join"); err != nil {
			// The typed room-ownership refusal keeps its own shape so the
			// handler can name the gate; it still matches ErrForbidden.
			return err
		}
		// The own-both rule binds non-lead actors only: a lead may seat any
		// project agent in any open task room of its project.
		if !actorLead && agentOwner != roomOwner {
			return foreignAgentErrorFor(tx.ctx, tx.tx, agentSlug, agentOwner)
		}
		var already, wasAuto int
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*),COALESCE(MAX(auto),0) FROM room_member WHERE room_id=? AND member_kind='agent' AND member_id=? AND left_at IS NULL`, roomID, agentID).Scan(&already, &wasAuto); err != nil {
			return err
		}
		if already == 0 {
			if err := tx.AddMember(roomID, "agent", agentID); err != nil {
				return err
			}
			if _, err := tx.InsertMessage(Message{RoomID: roomID, AuthorKind: "system", AuthorID: "system", Body: actorSlug + " added " + agentSlug + " to this task room.", OnlyTargets: []string{}, Routine: true}); err != nil {
				return err
			}
			joined = true
		} else if wasAuto == 1 {
			if err := tx.AddMember(roomID, "agent", agentID); err != nil {
				return err
			}
		}
		card, err = tx.agentCardByID(agentID)
		return err
	})
	return card, joined, err
}
