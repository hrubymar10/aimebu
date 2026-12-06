package server

import (
	"errors"
	"net/http"
	"strings"

	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// dmReplyInRooms returns open project rooms shared by the person and the agent
// in their private chat. Each room still passes the person's normal read rule.
func (s *Server) dmReplyInRooms(w http.ResponseWriter, r *http.Request) {
	room, ok := s.roomAccess(w, r, r.PathValue("room"))
	if !ok {
		return
	}
	prefix := "user:" + userID(r) + ":agent:"
	if room.Kind != "dm" || !strings.HasPrefix(room.DMKey, prefix) {
		apiError(w, 400, "invalid_request", "choose a private chat with an agent")
		return
	}
	agentID := strings.TrimPrefix(room.DMKey, prefix)
	card, err := s.Store.AgentCardByID(r.Context(), agentID)
	if err != nil {
		fail(w, err)
		return
	}
	joined, err := s.Store.AgentInRoom(r.Context(), agentID, room.ID)
	if err != nil {
		fail(w, err)
		return
	}
	if !joined {
		apiError(w, 403, "forbidden", "agent is no longer in this chat")
		return
	}
	rooms, err := s.Store.RoomsForAgent(r.Context(), agentID, card.ProjectID, "")
	if err != nil {
		fail(w, err)
		return
	}
	choices := make([]map[string]string, 0, len(rooms))
	for _, candidate := range rooms {
		if candidate.Kind == "dm" || candidate.Lifecycle != "open" || s.Store.UserRoomAccess(r.Context(), userID(r), candidate.ID) != nil {
			continue
		}
		choices = append(choices, map[string]string{"id": candidate.ID, "title": candidate.Title})
	}
	writeJSON(w, 200, map[string]any{"rooms": choices})
}

func (s *Server) roomWriteAccess(w http.ResponseWriter, r *http.Request, room store.Room) bool {
	if store.IsAgentDM(room) {
		allowed, err := s.Store.AgentDMWriteAllowed(r.Context(), userID(r), room.ID)
		if err != nil {
			fail(w, err)
			return false
		}
		if !allowed {
			apiError(w, 403, "forbidden", "owner or operator of one of the agents' projects required")
		}
		return allowed
	}
	if room.Kind == "dm" && strings.HasPrefix(room.DMKey, "users:") {
		allowed, err := s.Store.PeopleDMWriteAllowed(r.Context(), room.ProjectID, room.ID)
		if err != nil {
			fail(w, err)
			return false
		}
		if allowed {
			return true
		}
	}
	return s.projectOperator(w, r, room.ProjectID)
}

func (s *Server) dmPeers(w http.ResponseWriter, r *http.Request) {
	projectID := r.PathValue("project")
	peers, err := s.Store.DMPeers(r.Context(), projectID, userID(r))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, peers)
}

func (s *Server) openUserDM(w http.ResponseWriter, r *http.Request) {
	var req struct {
		UserID string `json:"user_id"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	room, err := s.Store.OpenUserDM(r.Context(), r.PathValue("project"), userID(r), req.UserID)
	if errors.Is(err, store.ErrInvalidTransition) {
		apiError(w, http.StatusBadRequest, "invalid_request", "choose another person")
		return
	}
	if err != nil {
		fail(w, err)
		return
	}
	if room, err = s.Store.RoomForViewer(r.Context(), room, userID(r)); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, room)
}
