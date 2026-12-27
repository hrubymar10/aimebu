package server

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/hrubymar10/aimebu/v2/internal/store"
)

type agentJoinRequest struct {
	AgentID string `json:"agent_id"`
}

func (s *Server) agentToolAddAgentToRoom(w http.ResponseWriter, r *http.Request) {
	caller := agentToolCaller(r)
	var req agentJoinRequest
	if !readJSON(w, r, &req) {
		return
	}
	req.AgentID = strings.TrimSpace(req.AgentID)
	if !strings.HasPrefix(req.AgentID, "agt_") {
		apiError(w, 400, "invalid_request", "agent_id is required")
		return
	}
	roomID := r.PathValue("room")
	if !strings.HasPrefix(roomID, "room_") {
		apiError(w, 400, "invalid_request", "room_id is required")
		return
	}
	if refusal := s.reviewerAddRefusal(r.Context(), caller.ID, roomID, req.AgentID); refusal != "" {
		apiError(w, 409, "reviewer_checkout_required", refusal)
		return
	}
	card, joined, err := s.Store.AddExistingAgentToTaskRoom(r.Context(), caller.ID, roomID, req.AgentID)
	var foreignAgent *store.ForeignAgentError
	if err != nil {
		switch {
		case errors.Is(err, store.ErrAgentJoinRoomNotFound):
			apiError(w, 404, "room_not_found", "room not found")
		case errors.Is(err, store.ErrAgentJoinAgentNotFound):
			apiError(w, 404, "agent_not_found", "agent not found")
		case errors.Is(err, store.ErrAgentJoinInvalidKind):
			apiError(w, 409, "invalid_kind", err.Error())
		case errors.Is(err, store.ErrAgentJoinRoomClosed):
			apiError(w, 409, "room_closed", err.Error())
		case errors.Is(err, store.ErrAgentJoinAgentStopped):
			apiError(w, 409, "agent_stopped", err.Error())
		case errors.As(err, &foreignAgent):
			apiError(w, 403, "forbidden", foreignAgent.Error())
		case errors.Is(err, store.ErrRoomNotOwned):
			apiError(w, 403, "room_not_owned", "this room is owned by another coordinator; add agents in a room your track owns, or ask the project leader to reassign it to your track")
		default:
			fail(w, err)
		}
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Agent  store.AgentCard `json:"agent"`
		Joined bool            `json:"joined"`
	}{card, joined})
}

// reviewerAddRefusal says why a reviewer must not be added to a task room as it is, or "" when the add may go on: adding an
// agent to a room never moves its checkout (it keeps the one it was spawned with), so a reviewer whose checkout is the
// project's main checkout would keep working there in a room whose agents work in a worktree — the state a spawn refuses to
// create. The refusal covers a reviewer only: a worker, researcher, dispatcher or lead on the main checkout joins as before
// (a worker there is covered by the resume refusal where its room's decision is a worktree, and by the git guard). The
// caller's own project is checked first, and a room or agent of another project returns "" — the ordinary join path answers
// those with its 404 or 403, so no cross-project caller learns a reviewer's slug or checkout state from this refusal. Every
// other lookup that cannot decide (an unknown agent the store refuses anyway, a gone machine, a room that is not a task
// room) returns "" and leaves the decision to the ordinary join path.
func (s *Server) reviewerAddRefusal(ctx context.Context, callerID, roomID, agentID string) string {
	caller, err := s.Store.AgentCardByID(ctx, callerID)
	if err != nil || caller.ProjectID == "" {
		return ""
	}
	card, err := s.Store.AgentCardByID(ctx, agentID)
	if err != nil || card.ProjectID == "" {
		return ""
	}
	isReviewer, err := s.Store.RoleIsReviewer(ctx, card.RoleKey)
	if err != nil || !isReviewer {
		return ""
	}
	room, err := s.Store.RoomByID(ctx, roomID)
	if err != nil || room.Kind != "task" || room.ProjectID != card.ProjectID || room.ProjectID != caller.ProjectID {
		return ""
	}
	machine, err := s.Store.MachineByID(ctx, card.MachineID)
	if err != nil || machine.RevokedAt.Valid {
		return ""
	}
	if item, found, err := s.Store.RoomWorktree(ctx, roomID, card.MachineID); err != nil || !found || item.State != "ready" || item.Path == "" {
		return ""
	}
	root, err := s.selectedMachinePath(ctx, card.ProjectID, machine)
	if err != nil {
		return ""
	}
	checkout, err := s.Store.AgentCheckoutPath(ctx, card.ID)
	if err != nil || !sameMachinePath(machine, checkout, root) {
		return ""
	}
	return "agent " + card.Slug + " works in the project's main checkout, and this room works in a worktree: adding it would seat a reviewer in the main checkout, and adding an agent never moves its checkout. Spawn a fresh reviewer in this room instead (it gets a worktree of its own)"
}
