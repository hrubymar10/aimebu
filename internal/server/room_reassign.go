package server

import (
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

type roomReassignRequest struct {
	Dispatcher string `json:"dispatcher"`
}

func reassignError(w http.ResponseWriter, err error) {
	reassignErrorWith(w, err, "an active project lead or a project owner or operator may reassign a task room")
}

func agentReassignError(w http.ResponseWriter, err error) {
	reassignErrorWith(w, err, "an active project lead may reassign a task room")
}

func reassignErrorWith(w http.ResponseWriter, err error, forbiddenText string) {
	var flowRule *store.TeamFlowRuleError
	switch {
	case errors.As(err, &flowRule):
		apiError(w, 409, "team_flow_rule", flowRule.Detail)
	case errors.Is(err, store.ErrTeamFlowRule):
		apiError(w, 409, "team_flow_rule", "this team flow does not allow that role to be reassigned here by this actor")
	case errors.Is(err, store.ErrForbidden):
		apiError(w, 403, "forbidden", forbiddenText)
	case errors.Is(err, store.ErrFlowRoom):
		apiError(w, 409, "flow_room", "flow rooms and non-task rooms cannot be reassigned")
	case errors.Is(err, store.ErrInvalidTransition):
		apiError(w, 409, "invalid_transition", "room is not open")
	case errors.Is(err, store.ErrSpawnLimit):
		var limit *store.SpawnLimitError
		if errors.As(err, &limit) {
			apiError(w, 429, "spawn_limit", limit.Error())
		} else {
			apiError(w, 429, "spawn_limit", "dispatcher worker quota reached")
		}
	case errors.Is(err, store.ErrConflict):
		apiError(w, 409, "idempotency_conflict", "key reused with different request; use a new request key")
	case errors.Is(err, sql.ErrNoRows):
		apiError(w, 404, "not_found", "room not found")
	default:
		fail(w, err)
	}
}

// agentToolReassignRoom handles POST /api/agent/rooms/{room}/reassign, the reassign_room tool.
func (s *Server) agentToolReassignRoom(w http.ResponseWriter, r *http.Request) {
	caller := agentToolCaller(r)
	if !activeLead(w, caller) {
		return
	}
	key, ok := toolRequestKey(w, r)
	if !ok {
		return
	}
	var req roomReassignRequest
	if !readJSON(w, r, &req) {
		return
	}
	req.Dispatcher = strings.TrimSpace(req.Dispatcher)
	if req.Dispatcher == "" {
		apiError(w, 400, "invalid_request", "dispatcher is required")
		return
	}
	roomID := r.PathValue("room")
	result, _, err := s.Store.WithRequestKey(r.Context(), store.RequestKey{ActorKind: "agent", ActorID: caller.ID,
		Kind: "control", Key: "room_reassign:" + key, Digest: toolDigest(struct {
			RoomID     string `json:"room_id"`
			Dispatcher string `json:"dispatcher"`
		}{roomID, req.Dispatcher})}, func(tx *store.Tx) (string, error) {
		out, err := tx.ReassignTaskRoom(roomID, req.Dispatcher, caller.ID)
		if err != nil {
			return "", err
		}
		encoded, err := json.Marshal(out)
		return string(encoded), err
	})
	if err != nil {
		agentReassignError(w, err)
		return
	}
	response, err := decodeRoomReassign(result)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, response)
}

func decodeRoomReassign(result string) (store.RoomReassign, error) {
	var response store.RoomReassign
	if err := json.Unmarshal([]byte(result), &response); err != nil {
		return response, err
	}
	if response.MovedRoomIDs == nil {
		response.MovedRoomIDs = []string{}
	}
	if response.MovedAgentIDs == nil {
		response.MovedAgentIDs = []string{}
	}
	if response.MovedItemIDs == nil {
		response.MovedItemIDs = []string{}
	}
	return response, nil
}

// roomReassign handles POST /api/rooms/{room}/reassign, the room panel's dispatcher move.
func (s *Server) roomReassign(w http.ResponseWriter, r *http.Request) {
	room, ok := s.roomAccess(w, r, r.PathValue("room"))
	if !ok {
		return
	}
	if !s.projectOperator(w, r, room.ProjectID) {
		return
	}
	key := r.Header.Get("Idempotency-Key")
	if key == "" || len(key) > 200 {
		apiError(w, 400, "invalid_request", "Idempotency-Key required (at most 200 characters)")
		return
	}
	var req roomReassignRequest
	if !readJSON(w, r, &req) {
		return
	}
	req.Dispatcher = strings.TrimSpace(req.Dispatcher)
	if req.Dispatcher == "" {
		apiError(w, 400, "invalid_request", "dispatcher is required")
		return
	}
	roomID, actor := room.ID, userID(r)
	digestBytes, _ := json.Marshal(struct {
		RoomID     string `json:"room_id"`
		Dispatcher string `json:"dispatcher"`
	}{roomID, req.Dispatcher})
	result, _, err := s.Store.WithRequestKey(r.Context(), store.RequestKey{ActorKind: "user", ActorID: actor,
		Kind: "control", Key: "room_reassign:" + key, Digest: toolDigest(string(digestBytes))}, func(tx *store.Tx) (string, error) {
		out, err := tx.ReassignTaskRoomByPerson(roomID, req.Dispatcher, actor)
		if err != nil {
			return "", err
		}
		encoded, err := json.Marshal(out)
		return string(encoded), err
	})
	if err != nil {
		reassignError(w, err)
		return
	}
	response, err := decodeRoomReassign(result)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, response)
}
