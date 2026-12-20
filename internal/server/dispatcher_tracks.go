package server

import (
	"net/http"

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
		askedModel: prepared.askedModel, roleApproved: prepared.roleApproved, newRoutingTrack: &normalized}, "agent", caller.ID)
}
