package server

import (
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
