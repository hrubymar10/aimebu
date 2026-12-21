package server

import (
	"errors"
	"net/http"
	"strings"

	"github.com/goccy/go-json"

	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// openDispatcherTrackRequest is the body of POST /api/agent/dispatcher-tracks,
// the open_dispatcher_track tool. It is decoded strictly, so a field the tool
// sends must be here (TestAgentToolBodiesDecodeStrictly checks every tool's
// body against its route's type).
type openDispatcherTrackRequest struct {
	Track      string  `json:"track"`
	Tool       string  `json:"tool"`
	Variant    string  `json:"variant"`
	Model      string  `json:"model"`
	Provider   string  `json:"provider"`
	LauncherID string  `json:"launcher_id"`
	MachineID  string  `json:"machine_id"`
	Effort     *string `json:"effort"`
	Reason     string  `json:"reason"`
	ApprovedBy string  `json:"approved_by"`
}

// agentToolOpenDispatcherTrack is open_dispatcher_track: the active lead opens
// a dispatcher track by spawning a dispatcher seat in a new routing room in the
// same transaction. The pure track validation and the spawn gate run before
// spawnAgentRequest's idempotency replay lookup.
func (s *Server) agentToolOpenDispatcherTrack(w http.ResponseWriter, r *http.Request) {
	caller := agentToolCaller(r)
	if !caller.IsLead || caller.Desired != "active" {
		apiError(w, http.StatusForbidden, "forbidden", "active lead role required")
		return
	}
	var req openDispatcherTrackRequest
	if !readJSON(w, r, &req) {
		return
	}
	if _, ok := toolRequestKey(w, r); !ok {
		return
	}
	track := req.Track
	if _, err := store.NormalizeRuntimeTrack(track); err != nil {
		apiError(w, 400, "invalid_request", err.Error())
		return
	}
	home, err := s.Store.ProjectHomeRoom(r.Context(), caller.ProjectID)
	if err != nil {
		fail(w, err)
		return
	}
	spawnReq := agentSpawnRequest{RoleKey: "dispatcher", Tool: req.Tool, Variant: req.Variant, Model: req.Model,
		Provider: req.Provider, LauncherID: req.LauncherID, MachineID: req.MachineID, Effort: req.Effort,
		Reason: req.Reason, ApprovedBy: req.ApprovedBy}
	prepared, ok := s.prepareSpawnForAgent(w, r, home, caller, &spawnReq)
	if !ok {
		return
	}
	resolved := prepared.req
	normalized, err := store.NormalizeRuntimeTrack(track)
	if err != nil {
		apiError(w, 400, "invalid_request", err.Error())
		return
	}
	s.spawnAgentRequest(w, r, home, spawnRequest{RoleKey: "dispatcher", Tool: resolved.Tool, Variant: resolved.Variant,
		LauncherID: resolved.LauncherID, Model: resolved.Model, Provider: resolved.Provider, MachineID: resolved.MachineID,
		Reason: resolved.Reason, ApprovedBy: prepared.approvedBy, Effort: resolved.Effort,
		askedModel: prepared.askedModel, clientRequest: prepared.sent, roleApproved: prepared.roleApproved, pinFilled: resolved.pinFilled, newRoutingTrack: &normalized}, "agent", caller.ID)
}

// closeDispatcherTrackRequest is the body of
// POST /api/agent/dispatcher-tracks/close, the close_dispatcher_track tool.
type closeDispatcherTrackRequest struct {
	Track          string `json:"track"`
	Target         string `json:"target"`
	CancelCommands bool   `json:"cancel_commands"`
}

func closeDispatcherTrackError(w http.ResponseWriter, err error) {
	var flowRule *store.TeamFlowRuleError
	var several *store.TrackConflictError
	var limit *store.SpawnLimitError
	var open *store.AgentCommandsOpenError
	switch {
	case errors.As(err, &flowRule):
		apiError(w, 409, "team_flow_rule", flowRule.Detail)
	case errors.Is(err, store.ErrTeamFlowRule):
		apiError(w, 409, "team_flow_rule", "this team flow does not allow this track close here by this actor")
	case errors.As(err, &several):
		apiError(w, 409, "track_conflict", several.Error())
	case errors.Is(err, store.ErrTrackNotFound):
		apiError(w, 404, "track_not_found", "dispatcher track not found")
	case errors.Is(err, store.ErrSameTrack):
		apiError(w, 409, "same_track", "the source and target name the same dispatcher track")
	case errors.Is(err, store.ErrTrackUnowned):
		apiError(w, 409, "track_unowned", "the routing room has no single dispatcher owner; close it with close_room first")
	case errors.Is(err, store.ErrLastDispatcher):
		apiError(w, 409, "last_dispatcher", err.Error())
	case errors.As(err, &open):
		apiError(w, 409, "agent_has_running_commands", open.Error())
	case errors.As(err, &limit):
		apiError(w, 429, "spawn_limit", limit.Error())
	case errors.Is(err, store.ErrSpawnLimit):
		apiError(w, 429, "spawn_limit", "dispatcher worker quota reached")
	case errors.Is(err, store.ErrForbidden):
		apiError(w, 403, "forbidden", "an active project lead may close a dispatcher track")
	case errors.Is(err, store.ErrConflict):
		apiError(w, 409, "idempotency_conflict", "key reused with different request; use a new request key")
	default:
		fail(w, err)
	}
}

// agentToolCloseDispatcherTrack is close_dispatcher_track: the active lead
// closes one dispatcher track into another in one request-keyed transaction.
// The stop and room close controls it returns are sent per machine after
// commit and only when the request is not a replay.
func (s *Server) agentToolCloseDispatcherTrack(w http.ResponseWriter, r *http.Request) {
	caller := agentToolCaller(r)
	if !caller.IsLead || caller.Desired != "active" {
		apiError(w, http.StatusForbidden, "forbidden", "active lead role required")
		return
	}
	var req closeDispatcherTrackRequest
	if !readJSON(w, r, &req) {
		return
	}
	key, ok := toolRequestKey(w, r)
	if !ok {
		return
	}
	req.Track, req.Target = strings.TrimSpace(req.Track), strings.TrimSpace(req.Target)
	if req.Track == "" || req.Target == "" {
		apiError(w, 400, "invalid_request", "track and target are required")
		return
	}
	var controls []store.AgentCard
	result, reused, err := s.Store.WithRequestKey(r.Context(), store.RequestKey{ActorKind: "agent", ActorID: caller.ID,
		Kind: "control", Key: "dispatcher_track_close:" + key, Digest: toolDigest(struct {
			Track          string `json:"track"`
			Target         string `json:"target"`
			CancelCommands bool   `json:"cancel_commands"`
		}{req.Track, req.Target, req.CancelCommands})}, func(tx *store.Tx) (string, error) {
		out, err := tx.CloseDispatcherTrack(req.Track, req.Target, caller.ID, req.CancelCommands)
		if err != nil {
			return "", err
		}
		controls = out.Controls
		out.Controls = nil
		encoded, err := json.Marshal(out)
		return string(encoded), err
	})
	if err != nil {
		closeDispatcherTrackError(w, err)
		return
	}
	var response store.DispatcherTrackClose
	if err := json.Unmarshal([]byte(result), &response); err != nil {
		fail(w, err)
		return
	}
	if !reused {
		s.sendRoomControls(r.Context(), controls)
	}
	writeJSON(w, http.StatusOK, response)
}
