package server

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

func (s *Server) agentSwitchPreview(w http.ResponseWriter, r *http.Request) {
	var req struct {
		RoomID      string  `json:"room_id"`
		Tool        string  `json:"tool"`
		Variant     string  `json:"variant"`
		LauncherID  string  `json:"launcher_id"`
		Model       string  `json:"model"`
		MachineID   string  `json:"machine_id"`
		SessionPlan string  `json:"session_plan"`
		Effort      *string `json:"effort"`
		Rev         int64   `json:"rev"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	id := r.PathValue("id")
	if err := s.Store.AuthorizeAgentControl(r.Context(), id, userID(r)); err != nil {
		spawnError(w, err)
		return
	}
	card, err := s.Store.AgentCardByID(r.Context(), id)
	if err != nil {
		fail(w, err)
		return
	}
	if req.Rev != card.DesiredRev {
		apiError(w, 409, "stale_rev", "agent changed; reload it")
		return
	}
	if req.RoomID == "" || req.Tool == "" || req.Model == "" {
		apiError(w, 400, "invalid_request", "room_id, tool, and model are required")
		return
	}
	listed, err := s.listedAdapter(r.Context(), spawnRequest{Tool: req.Tool, Variant: req.Variant, Model: req.Model})
	if err != nil {
		fail(w, err)
		return
	}
	if !listed {
		apiError(w, 400, "adapter_unlisted", "tool is not listed by an adapter")
		return
	}
	machineID := req.MachineID
	if machineID == "" {
		machineID = card.MachineID
	}
	selectedConn, machineInfo, err := s.selectedMachineForProject(r.Context(), card.ProjectID, machineID, req.Tool, req.Variant, req.LauncherID)
	if err != nil {
		machineSelectionError(w, machineInfo, err)
		return
	}
	launcherID := ""
	var switchLauncher *store.Launcher
	if selectedConn.supportsLaunchers && req.Tool != "fake" {
		launcher, err := s.resolveLauncher(r.Context(), machineID, req.Tool, req.Variant, req.LauncherID)
		if err != nil {
			launcherSelectionError(w, err)
			return
		}
		launcherID = launcher.ID
		req.Variant = launcherAlias(launcher.Name)
		switchLauncher = &launcher
	}
	if refused, err := s.refusedNative(r.Context(), req.Tool, req.Variant, switchLauncher); err != nil {
		fail(w, err)
		return
	} else if refused {
		apiError(w, 409, "docker_only", errDockerOnly.Error())
		return
	}
	model, ok, err := s.checkSpawnModel(r.Context(), machineID, req.Tool, req.Variant, launcherID, req.Model)
	if _, ambiguous := err.(ambiguousModelError); ambiguous {
		s.writeSpawnModelRefusal(w, r.Context(), launcherID, err, false)
		return
	}
	if errors.Is(err, errModelRequired) {
		s.writeSpawnModelRefusal(w, r.Context(), launcherID, err, false)
		return
	}
	if err != nil {
		fail(w, err)
		return
	}
	if !ok {
		s.writeSpawnModelRefusal(w, r.Context(), launcherID, nil, false)
		return
	}
	// The web's dialog sends effort with every preview and switch
	// (web/js/pages/agents/switch-store.js params()), so the preview checks it
	// the way the switch route does and echoes what it accepted in the target,
	// so the confirm step sends what was previewed. An absent field (keep the
	// stored preference) is echoed as absent.
	if refuseInvalidEffort(w, req.Tool, req.Effort) {
		return
	}
	// The machine's supervisor decides whether a kept session is possible at all: a supervisor without the model-resume
	// capability always starts a fresh session, and the preview says so.
	canKeepCapability := true
	if !selectedConn.supportsModelResume {
		canKeepCapability = false
	}
	preview, err := s.Store.AgentSwitchPreview(r.Context(), id, userID(r), req.RoomID, req.Tool, req.Variant, model, machineID, launcherID, req.SessionPlan, canKeepCapability)
	if err != nil {
		spawnError(w, err)
		return
	}
	target := map[string]string{"tool": req.Tool, "variant": req.Variant, "model": model, "machine_id": machineID, "launcher_id": launcherID}
	if req.Effort != nil {
		target["effort"] = *req.Effort
	}
	out := map[string]any{"handoff_status": preview.HandoffStatus, "history_window": preview.HistoryWindow, "room_id": req.RoomID, "handbook_included": preview.HandbookIncluded, "can_cancel": preview.CanCancel, "can_retry": preview.CanRetry, "can_continue": preview.CanContinue, "force_handoff": preview.ForceHandoff, "can_force_handoff": preview.CanForceHandoff, "session_plan": preview.SessionPlan, "keep_possible": preview.KeepPossible, "target": target}
	// A requested plan needs no reason; only a fallback the preview chose itself carries one.
	if preview.SessionPlanReason != "" {
		out["session_plan_reason"] = preview.SessionPlanReason
	}
	if preview.KeepBlockedReason != "" {
		out["keep_blocked_reason"] = preview.KeepBlockedReason
	}
	writeJSON(w, 200, out)
}

func (s *Server) agentSwitchProgress(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.Store.AuthorizeAgentControl(r.Context(), id, userID(r)); err != nil {
		spawnError(w, err)
		return
	}
	card, err := s.Store.AgentCardByID(r.Context(), id)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"switch": card.Switch, "desired_rev": card.DesiredRev})
}

func (s *Server) agentSwitchAction(w http.ResponseWriter, r *http.Request) {
	action := r.PathValue("action")
	if action != "cancel" && action != "retry-handoff" && action != "continue" && action != "force-handoff" {
		apiError(w, 404, "not_found", "unknown switch action")
		return
	}
	var req struct {
		Rev int64 `json:"rev"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	key := r.Header.Get("Idempotency-Key")
	if key == "" || len(key) > 200 {
		apiError(w, 400, "invalid_request", "Idempotency-Key required (at most 200 characters)")
		return
	}
	id := r.PathValue("id")
	digest := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%d", id, action, req.Rev)))
	request := store.RequestKey{ActorKind: "user", ActorID: userID(r), Kind: "switch", Key: key, Digest: hex.EncodeToString(digest[:])}
	result, reused, err := s.Store.WithRequestKey(r.Context(), request, func(tx *store.Tx) (string, error) {
		card, err := tx.SwitchContinuityAction(id, userID(r), action, req.Rev)
		if err != nil {
			return "", err
		}
		encoded, err := json.Marshal(card)
		return string(encoded), err
	})
	if err != nil {
		spawnError(w, err)
		return
	}
	var card store.AgentCard
	if err := json.Unmarshal([]byte(result), &card); err != nil {
		fail(w, err)
		return
	}
	if !reused && action != "force-handoff" {
		_ = s.sendMachineControl(card.MachineID, protocol.Frame{V: protocol.Version, Type: protocol.Control, AgentID: id, Generation: card.Generation, DesiredRev: card.DesiredRev, DesiredState: card.Desired})
	}
	writeJSON(w, 200, card)
}
