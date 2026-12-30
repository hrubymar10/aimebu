package server

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

func activeLead(w http.ResponseWriter, caller store.AgentToolIdentity) bool {
	if (caller.IsLead || caller.CanManage) && caller.Desired == "active" {
		return true
	}
	apiError(w, http.StatusForbidden, "forbidden", "active lead role required")
	return false
}

func toolRequestKey(w http.ResponseWriter, r *http.Request) (string, bool) {
	key := r.Header.Get("Idempotency-Key")
	if key == "" || len(key) > 200 {
		apiError(w, 400, "invalid_request", "Idempotency-Key required (at most 200 characters)")
		return "", false
	}
	return key, true
}

func toolDigest(value any) string {
	data, _ := json.Marshal(value)
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:])
}

// agentCreateRoomRequest is the body of POST /api/agent/rooms, the create_room tool.
type agentCreateRoomRequest struct {
	Title    string          `json:"title"`
	ParentID string          `json:"parent_id"`
	Purpose  string          `json:"purpose,omitempty"`
	Worktree worktreeRequest `json:"worktree"`
}

// agentCloseRoomRequest is the body of POST /api/agent/rooms/{room}/close, the close_room tool.
type agentCloseRoomRequest struct {
	LifecycleRev int64 `json:"lifecycle_rev"`
	Cascade      bool  `json:"cascade"`
	Force        bool  `json:"force"`
}

func (s *Server) agentToolCreateRoom(w http.ResponseWriter, r *http.Request) {
	caller := agentToolCaller(r)
	if !activeLead(w, caller) {
		return
	}
	key, ok := toolRequestKey(w, r)
	if !ok {
		return
	}
	var req agentCreateRoomRequest
	if !readJSON(w, r, &req) {
		return
	}
	if !store.ValidRoomPurpose(req.Purpose) {
		apiError(w, 400, "invalid_request", "purpose must be task, research or general")
		return
	}
	req.Title = strings.TrimSpace(req.Title)
	if req.Title == "" || len(req.Title) > 200 {
		apiError(w, 400, "invalid_request", "title must be 1 to 200 bytes")
		return
	}
	if store.RoutingRoomTitle(req.Title) {
		apiError(w, 400, "invalid_request", "a routing room (routing or routing-<name>) cannot be created with create_room; routing rooms come from team setup or the lead's dispatcher track tools")
		return
	}
	result, _, err := s.Store.WithRequestKey(r.Context(), store.RequestKey{ActorKind: "agent", ActorID: caller.ID,
		Kind: "room_create", Key: key, Digest: toolDigest(req)}, func(tx *store.Tx) (string, error) {
		room, err := tx.CreateTaskRoomAsTool(caller.ID, caller.ProjectID, req.ParentID, req.Title, req.Purpose)
		if err != nil {
			return "", err
		}
		data, err := json.Marshal(room)
		return string(data), err
	})
	if err != nil {
		toolRoomError(w, err)
		return
	}
	var room store.Room
	if err := json.Unmarshal([]byte(result), &room); err != nil {
		fail(w, err)
		return
	}
	if req.Worktree.Enabled {
		host, err := s.Store.HostMachine(r.Context())
		if err != nil {
			fail(w, err)
			return
		}
		item, workErr := s.ensureRoomWorktree(r.Context(), room, host, req.Worktree.BaseRef)
		if workErr != nil {
			item.State, item.Reason = "failed", workErr.Error()
		}
		room.Worktree = &item
	}
	writeJSON(w, 201, room)
}

// closeRoomResponseJSON builds the flat close_room answer: the room's own
// JSON (its marshaler would otherwise be promoted over the wrapper and
// swallow the extra fields) with the grace fields and, for the stored blob
// only, the paused coworkers for the control sender.
func closeRoomResponseJSON(room store.Room, graceSeconds *int, closesAt string, controls []store.AgentCard) ([]byte, error) {
	roomJSON, err := json.Marshal(room)
	if err != nil {
		return nil, err
	}
	flat := map[string]json.RawMessage{}
	if err := json.Unmarshal(roomJSON, &flat); err != nil {
		return nil, err
	}
	if graceSeconds != nil {
		raw, err := json.Marshal(*graceSeconds)
		if err != nil {
			return nil, err
		}
		flat["grace_seconds"] = raw
	}
	if closesAt != "" {
		raw, err := json.Marshal(closesAt)
		if err != nil {
			return nil, err
		}
		flat["closes_at"] = raw
	}
	raw, err := json.Marshal(controls)
	if err != nil {
		return nil, err
	}
	if len(controls) > 0 {
		flat["controls"] = raw
	}
	return json.Marshal(flat)
}

func (s *Server) agentToolCloseRoom(w http.ResponseWriter, r *http.Request) {
	caller := agentToolCaller(r)
	if !activeLead(w, caller) {
		return
	}
	key, ok := toolRequestKey(w, r)
	if !ok {
		return
	}
	var req agentCloseRoomRequest
	if !readJSON(w, r, &req) {
		return
	}
	roomID := r.PathValue("room")
	target, err := s.Store.RoomByID(r.Context(), roomID)
	if err != nil {
		toolRoomError(w, err)
		return
	}
	// A chat between agents belongs to no project; the store checks that the caller is in it.
	if target.ProjectID != caller.ProjectID && !store.IsAgentDM(target) {
		apiError(w, http.StatusForbidden, "forbidden", "room belongs to another project")
		return
	}
	// The caller's running turn rides into the room_closing event, so the
	// final answer of the very turn that closed the room may still commit
	// into it; a close from outside a turn records no turn.
	closingTurnID, err := s.Store.RunningTurnID(r.Context(), caller.ID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		toolRoomError(w, err)
		return
	}
	if errors.Is(err, sql.ErrNoRows) {
		closingTurnID = ""
	}
	result, reused, err := s.Store.WithRequestKey(r.Context(), store.RequestKey{ActorKind: "agent", ActorID: caller.ID,
		Kind: "room_close", Key: key, Digest: toolDigest(struct {
			RoomID       string `json:"room_id"`
			LifecycleRev int64  `json:"lifecycle_rev"`
			Cascade      bool   `json:"cascade"`
			Force        bool   `json:"force"`
		}{roomID, req.LifecycleRev, req.Cascade, req.Force})}, func(tx *store.Tx) (string, error) {
		room, controls, err := tx.CloseTaskRoomAsToolWithForce(roomID, caller.ID, req.LifecycleRev, req.Cascade, req.Force, closingTurnID)
		if err != nil {
			return "", err
		}
		// The answer carries the grace: when this room's closing state turns
		// into closed unless a running turn or a resumable worker holds the
		// close, or resume_agent cancels it. The room's fields sit at the top
		// level, like before the grace was added; the paused coworkers go to
		// the control sender and are stripped before the answer is written.
		graceSeconds := int(store.RoomCloseGrace / time.Second)
		closesAt := ""
		if deadline, found, err := tx.RoomCloseDeadline(roomID, store.RoomCloseGrace); err != nil {
			return "", err
		} else if found {
			closesAt = deadline.UTC().Format(time.RFC3339)
		}
		data, err := closeRoomResponseJSON(room, &graceSeconds, closesAt, controls)
		if err != nil {
			return "", err
		}
		return string(data), err
	})
	if err != nil {
		toolRoomError(w, err)
		return
	}
	var response struct {
		store.Room
		GraceSeconds *int   `json:"grace_seconds,omitempty"`
		ClosesAt     string `json:"closes_at,omitempty"`
	}
	if err := json.Unmarshal([]byte(result), &response); err != nil {
		fail(w, err)
		return
	}
	if response.ID == "" {
		// A row stored by an older build holds the nested shape
		// {"room":{...},"controls":[...]}; the flat decode above leaves the
		// room empty, so the replay falls back to it.
		var legacy struct {
			Room struct {
				store.Room
				GraceSeconds *int   `json:"grace_seconds,omitempty"`
				ClosesAt     string `json:"closes_at,omitempty"`
			} `json:"room"`
			Controls []store.AgentCard `json:"controls"`
		}
		if err := json.Unmarshal([]byte(result), &legacy); err != nil {
			fail(w, err)
			return
		}
		response.Room = legacy.Room.Room
		response.GraceSeconds, response.ClosesAt = legacy.Room.GraceSeconds, legacy.Room.ClosesAt
		if !reused {
			s.sendRoomControls(r.Context(), legacy.Controls)
		}
	} else if !reused {
		var stored struct {
			Controls []store.AgentCard `json:"controls"`
		}
		if err := json.Unmarshal([]byte(result), &stored); err != nil {
			fail(w, err)
			return
		}
		s.sendRoomControls(r.Context(), stored.Controls)
	}
	answer, err := closeRoomResponseJSON(response.Room, response.GraceSeconds, response.ClosesAt, nil)
	if err != nil {
		fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_, _ = w.Write(answer)
}

func toolRoomError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrRoomNotOwned):
		apiError(w, 403, "room_not_owned", "this room is owned by another coordinator; ask the project leader to close it or reassign it to your track")
	case errors.Is(err, store.ErrForbidden):
		apiError(w, 403, "forbidden", "you must belong to the parent or task room, or have created the task room")
	case errors.Is(err, store.ErrLastDispatcher):
		apiError(w, 409, "last_dispatcher", err.Error())
	case errors.As(err, new(*store.LeadHomeRoomError)):
		var leadHome *store.LeadHomeRoomError
		errors.As(err, &leadHome)
		apiError(w, 409, "lead_home_room", leadHome.Error())
	case errors.Is(err, sql.ErrNoRows):
		apiError(w, 404, "not_found", "room not found")
	case errors.Is(err, store.ErrConflict):
		apiError(w, 409, "idempotency_conflict", "key reused with different request")
	case errors.Is(err, store.ErrDepthExceeded):
		apiError(w, 400, "depth_exceeded", "room depth exceeded")
	default:
		roomLifecycleError(w, err)
	}
}
