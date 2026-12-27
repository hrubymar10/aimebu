package server

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

type agentToolContextKey struct{}

func agentToolCaller(r *http.Request) store.AgentToolIdentity {
	caller, _ := r.Context().Value(agentToolContextKey{}).(store.AgentToolIdentity)
	return caller
}

type resumeAgentToolResponse struct {
	store.AgentCard
	Status           string            `json:"status,omitempty"`
	ApprovalID       string            `json:"approval_id,omitempty"`
	RestoredControls []store.AgentCard `json:"restored_controls,omitempty"`
}

func (s *Server) requireAgentTool(next http.Handler) http.Handler {
	return s.requireAgentToolScope(next, true)
}

// requireAgentToolMCP guards the MCP endpoint. During a cache keep-alive ping it is not refused: a ping is the real turn's request, so Codex still
// connects to the toolbox and lists its tools (they are part of the cached prompt prefix), and a 403 there is fatal to Codex's MCP client. Every tool
// call made through it still reaches the REST routes behind requireAgentTool, which refuse it with 403 keep_alive_scope (seen by the model as a tool
// error), so the toolbox is as unusable as before.
func (s *Server) requireAgentToolMCP(next http.Handler) http.Handler {
	return s.requireAgentToolScope(next, false)
}

func (s *Server) requireAgentToolScope(next http.Handler, refuseScoped bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || len(key) != 47 || !strings.HasPrefix(key, "aak_") {
			apiError(w, http.StatusUnauthorized, "unauthorized", "invalid agent credential")
			return
		}
		hashBytes := sha256.Sum256([]byte(key))
		caller, err := s.Store.AgentToolIdentityByKeyHash(r.Context(), hex.EncodeToString(hashBytes[:]))
		if err != nil || s.Auth.VerifyAgentKey(r.Context(), caller.ID, key) != nil {
			apiError(w, http.StatusUnauthorized, "unauthorized", "invalid agent credential")
			return
		}
		s.noteAgentKeySource(caller.ID, s.clientIP(r))
		if caller.Desired == "stopped" {
			apiError(w, http.StatusForbidden, "forbidden", "stopped agent cannot use toolbox")
			return
		}
		if refuseScoped && r.Method != http.MethodGet && caller.Desired == "not_accepting" && !caller.Running {
			apiError(w, http.StatusForbidden, "forbidden", "agent is not accepting toolbox writes")
			return
		}
		if refuseScoped && s.keepAliveScoped(caller.ID) {
			// A cache keep-alive ping is running for this agent: it may not act, whatever it was asked in words.
			refuseKeepAliveScope(w)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), agentToolContextKey{}, caller)))
	})
}

func (s *Server) noteAgentKeySource(agentID, source string) {
	s.agentKeySourceMu.Lock()
	defer s.agentKeySourceMu.Unlock()
	if s.agentKeySources == nil {
		s.agentKeySources = make(map[string]string)
	}
	if previous, seen := s.agentKeySources[agentID]; seen && previous == source {
		return
	}
	s.agentKeySources[agentID] = source
	log.Printf("agent toolbox key source: agent=%s source=%s", agentID, source)
}

// recordToolRoomReads notes, before a toolbox read answers, the rooms whose content the answer carries, against the caller's current turn:
// the conversation log records the tool result, and the server withholds that turn from a log reader who may not read one of those rooms
// (Store.TurnWithheldFrom). When it cannot be recorded the read answers with an error instead of the content, so a turn is never shown
// to such a reader with that content in it. It reports whether the handler may go on.
func (s *Server) recordToolRoomReads(w http.ResponseWriter, r *http.Request, roomIDs ...string) bool {
	if err := s.Store.RecordAgentTurnRoomReads(r.Context(), agentToolCaller(r).ID, roomIDs...); err != nil {
		fail(w, err)
		return false
	}
	return true
}

func (s *Server) agentToolRooms(w http.ResponseWriter, r *http.Request) {
	caller := agentToolCaller(r)
	// An optional room_id narrows the answer to that one room, so a caller can read its lifecycle_rev without the whole list.
	rooms, err := s.Store.RoomsForAgent(r.Context(), caller.ID, caller.ProjectID, r.URL.Query().Get("room_id"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"rooms": rooms})
}

func (s *Server) agentToolReorientation(w http.ResponseWriter, r *http.Request) {
	block, readRooms, err := s.Store.Reorientation(r.Context(), agentToolCaller(r).ID)
	if err != nil {
		fail(w, err)
		return
	}
	if !s.recordToolRoomReads(w, r, readRooms...) {
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte(block))
}

func (s *Server) agentToolAgents(w http.ResponseWriter, r *http.Request) {
	caller := agentToolCaller(r)
	query := r.URL.Query()
	opts := store.AgentListOptions{}
	if raw := query.Get("include_stopped"); raw != "" {
		// Only the two words: a caller that mistypes the flag is told so instead of being silently given one of the two lists.
		if raw != "true" && raw != "false" {
			apiError(w, 400, "invalid_request", "include_stopped must be true or false")
			return
		}
		opts.IncludeStopped = raw == "true"
	}
	if raw := query.Get("limit"); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 1 || value > 200 {
			apiError(w, 400, "invalid_request", "limit must be between 1 and 200")
			return
		}
		opts.Limit = value
	}
	// The cursor is opaque to the caller: the store mints it and reads its own position back (400 when it is not one of its own).
	opts.Cursor = query.Get("cursor")
	page, err := s.Store.ProjectAgentsForTool(r.Context(), caller.ProjectID, opts)
	if errors.Is(err, store.ErrInvalidAgentCursor) {
		apiError(w, 400, "invalid_request", "cursor is not a list_agents cursor")
		return
	}
	if err != nil {
		fail(w, err)
		return
	}
	out := map[string]any{"agents": page.Agents, "has_more": page.HasMore}
	if page.NextCursor != "" {
		out["next_cursor"] = page.NextCursor
	}
	// An active lead also sees the leads of other projects it may message (dm_agent's own rule); nobody else gets the key.
	if caller.IsLead && caller.Desired == "active" {
		others, err := s.Store.OtherLeadersForTool(r.Context(), caller.ID, caller.ProjectID)
		if err != nil {
			fail(w, err)
			return
		}
		out["other_leaders"] = others
	}
	// Whoever may spawn also sees where: the machines a spawn in this project can name.
	if (caller.IsLead || caller.CanManage) && caller.Desired == "active" {
		machines, err := s.spawnMachineViews(r.Context(), caller.ProjectID)
		if err != nil {
			fail(w, err)
			return
		}
		out["machines"] = machines
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) agentToolRoomHistory(w http.ResponseWriter, r *http.Request) {
	caller := agentToolCaller(r)
	before, limit := int64(0), 50
	if raw := r.URL.Query().Get("before_no"); raw != "" {
		value, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || value < 1 {
			apiError(w, 400, "invalid_request", "before_no must be a positive integer")
			return
		}
		before = value
	}
	if raw := r.URL.Query().Get("limit"); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 1 || value > 100 {
			apiError(w, 400, "invalid_request", "limit must be between 1 and 100")
			return
		}
		limit = value
	}
	page, err := s.Store.AgentRoomHistory(r.Context(), caller.ID, caller.ProjectID, r.PathValue("room"), before, limit)
	if err == store.ErrForbidden {
		apiError(w, 403, "forbidden", "room is not available")
		return
	}
	if err != nil {
		fail(w, err)
		return
	}
	if !s.recordToolRoomReads(w, r, r.PathValue("room")) {
		return
	}
	writeJSON(w, 200, page)
}

// agentSetRoleRequest is the body of POST /api/agent/agents/{id}/role, the set_role tool.
type agentSetRoleRequest struct {
	RoleKey string `json:"role_key"`
	Rev     int64  `json:"rev"`
}

func (s *Server) agentToolSetRole(w http.ResponseWriter, r *http.Request) {
	caller := agentToolCaller(r)
	if (!caller.IsLead && !caller.CanManage) || caller.Desired != "active" {
		apiError(w, 403, "forbidden", "active lead role required")
		return
	}
	var req agentSetRoleRequest
	if !readJSON(w, r, &req) {
		return
	}
	if req.RoleKey == "" || req.Rev < 0 {
		apiError(w, 400, "invalid_request", "role_key and nonnegative rev required")
		return
	}
	key := r.Header.Get("Idempotency-Key")
	if key == "" || len(key) > 200 {
		apiError(w, 400, "invalid_request", "Idempotency-Key required (at most 200 characters)")
		return
	}
	id := r.PathValue("id")
	requestBytes, _ := json.Marshal(struct {
		AgentID string `json:"agent_id"`
		RoleKey string `json:"role_key"`
		Rev     int64  `json:"rev"`
	}{id, req.RoleKey, req.Rev})
	digestBytes := sha256.Sum256(requestBytes)
	result, reused, err := s.Store.WithRequestKey(r.Context(), store.RequestKey{ActorKind: "agent", ActorID: caller.ID, Kind: "control", Key: key, Digest: hex.EncodeToString(digestBytes[:])}, func(tx *store.Tx) (string, error) {
		card, err := tx.SetAgentRoleAsTool(id, caller.ID, req.RoleKey, req.Rev)
		if err != nil {
			return "", err
		}
		encoded, err := json.Marshal(card)
		return string(encoded), err
	})
	if err != nil {
		// The store answers sql.ErrNoRows here for a missing target agent or a missing new role. The agent case is 404 not_found
		// ("agent not found", like the stop and resume routes); the role case keeps spawnError's wording, which names the role.
		if errors.Is(err, sql.ErrNoRows) {
			if _, probeErr := s.Store.AgentRuntimeByID(r.Context(), id); errors.Is(probeErr, sql.ErrNoRows) {
				apiError(w, http.StatusNotFound, "not_found", "agent not found")
				return
			}
		}
		spawnError(w, err)
		return
	}
	var card store.AgentCard
	if err := json.Unmarshal([]byte(result), &card); err != nil {
		fail(w, err)
		return
	}
	if !reused {
		s.sendRoomControls(r.Context(), []store.AgentCard{card})
	}
	writeJSON(w, 200, card)
}

func (s *Server) agentToolUsageLeft(w http.ResponseWriter, r *http.Request) {
	caller := agentToolCaller(r)
	headroom, err := s.Store.ProjectToolHeadroom(r.Context(), caller.ProjectID)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"project": headroom, "provider": s.agentProviderQuota(caller)})
}

type agentQuotaWindow struct {
	PercentLeft float64    `json:"percent_left"`
	ResetAt     *time.Time `json:"reset_at,omitempty"`
}

type agentProviderQuota struct {
	Name    string            `json:"name"`
	Status  string            `json:"status"`
	Stale   bool              `json:"stale,omitempty"`
	Session *agentQuotaWindow `json:"session,omitempty"`
	Weekly  *agentQuotaWindow `json:"weekly,omitempty"`
}

func (s *Server) agentProviderQuota(caller store.AgentToolIdentity) agentProviderQuota {
	name := caller.Tool
	if name == "claude" {
		name = "claude-code"
	} else if name != "codex" && name != "claude-code" {
		name = caller.Provider
	}
	quota := agentProviderQuota{Name: name, Status: "unknown"}
	if s.Usages == nil {
		return quota
	}
	for _, provider := range s.Usages.Snapshot().Providers {
		if provider.ProviderName != name {
			continue
		}
		for _, profile := range provider.Profiles {
			if !profile.Active {
				continue
			}
			for _, window := range profile.Windows {
				left := max(0, min(100, 100-window.PercentUsed))
				value := &agentQuotaWindow{PercentLeft: left, ResetAt: window.ResetAt}
				switch window.Key {
				case "session":
					quota.Session = value
				case "weekly":
					quota.Weekly = value
				}
			}
			if quota.Session != nil || quota.Weekly != nil {
				quota.Status = "ok"
				quota.Stale = profile.Stale || profile.Status != "ok"
				if quota.Stale {
					quota.Status = "stale"
				}
			}
			return quota
		}
		return quota
	}
	return quota
}

// agentSpawnRequest is the body of POST /api/agent/agents, the spawn_agent tool. It is decoded strictly, so a field the tool sends must be
// here (TestAgentToolBodiesDecodeStrictly checks every tool's body against its route's type).
type agentSpawnRequest struct {
	Effort  *string `json:"effort"`
	RoomID  string  `json:"room_id"`
	RoleKey string  `json:"role_key"`
	Tool    string  `json:"tool"`
	Variant string  `json:"variant"`
	Model   string  `json:"model"`
	// LauncherID is spawn_agent's launcher_id: the launcher to run the agent on. It is validated like on the person's spawn route (the
	// shared spawnAgentRequest resolves it) and it is one of the harness choices the model-approval gate judges (spawnChoiceInPool).
	LauncherID string `json:"launcher_id"`
	Reason     string `json:"reason"`
	Provider   string `json:"provider"`
	MachineID  string `json:"machine_id"`
	Worktree   bool   `json:"worktree"`
	BaseRef    string `json:"base_ref"`
	// JoinParent is the removed join_parent field, decoded only to refuse a request that still sends it.
	JoinParent *bool `json:"join_parent"`
	// ApprovedBy names the message of a person that approved this exact harness and model choice outside the role's default pool;
	// without it such a choice is refused (409 model_not_approved).
	ApprovedBy string `json:"approved_by"`
	// pinFilled is the pool entry resolveSpawnChoice filled a pinned harness choice from: carried onto the spawnRequest so
	// spawnAgentRequest treats the spawn as the role default without walking the pool a second time.
	pinFilled *roleSpawnSelection
}

// agentStopRequest is the body of POST /api/agent/agents/{id}/stop, the stop_agent tool.
type agentStopRequest struct {
	Rev int64 `json:"rev"`
	// CancelCommands accepts the ending of the agent's open run_command jobs: without it a stop of an agent that still has one is
	// refused with 409 agent_has_running_commands, naming the jobs.
	CancelCommands bool `json:"cancel_commands"`
}

type agentCompactRequest struct {
	Rev int64 `json:"rev"`
}

func (s *Server) agentToolCompact(w http.ResponseWriter, r *http.Request) {
	caller := agentToolCaller(r)
	id := r.PathValue("id")
	if id == "self" {
		id = caller.ID
	}
	if caller.Desired != "active" || (id != caller.ID && !caller.IsLead && !caller.CanManage) {
		apiError(w, http.StatusForbidden, "forbidden", "only an active leader or dispatcher may compact another agent")
		return
	}
	var req agentCompactRequest
	if !readJSON(w, r, &req) {
		return
	}
	key := r.Header.Get("Idempotency-Key")
	if key == "" || len(key) > 200 {
		apiError(w, http.StatusBadRequest, "invalid_request", "Idempotency-Key required (at most 200 characters)")
		return
	}
	requestBytes, _ := json.Marshal(struct {
		AgentID string `json:"agent_id"`
		Rev     int64  `json:"rev"`
	}{id, req.Rev})
	digest := sha256.Sum256(requestBytes)
	supportsCompactRequest := false
	if target, err := s.Store.AgentRuntimeByID(r.Context(), id); err == nil {
		if machine, err := s.machineForID(target.MachineID); err == nil {
			supportsCompactRequest = machine.supportsCompactRequest
		}
	}
	result, _, err := s.Store.WithRequestKey(r.Context(), store.RequestKey{ActorKind: "agent", ActorID: caller.ID,
		Kind: "compact_agent", Key: key, Digest: hex.EncodeToString(digest[:])}, func(tx *store.Tx) (string, error) {
		card, err := tx.RequestAgentCompact(id, caller.ID, req.Rev, supportsCompactRequest)
		if err != nil {
			return "", err
		}
		encoded, err := json.Marshal(card)
		return string(encoded), err
	})
	if err != nil {
		var unsupported *store.UnsupportedCompactionError
		if errors.As(err, &unsupported) {
			apiError(w, http.StatusConflict, "compaction_unsupported", unsupported.Error())
			return
		}
		var oldSupervisor *store.UnsupportedCompactSupervisorError
		if errors.As(err, &oldSupervisor) {
			apiError(w, http.StatusConflict, "compact_unsupported", oldSupervisor.Error())
			return
		}
		spawnError(w, err)
		return
	}
	var card store.AgentCard
	if err := json.Unmarshal([]byte(result), &card); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, card)
}

type agentResumeRequest struct {
	Reason string `json:"reason"`
}

// preparedAgentSpawn is what prepareSpawnForAgent resolved for one agent
// spawn_agent call: the request after launcher, machine and role-default
// resolution, with the gate's approval outcome.
type preparedAgentSpawn struct {
	req          agentSpawnRequest
	approvedBy   string
	roleApproved bool
	askedModel   string
	sent         *spawnRequest
}

// prepareSpawnForAgent resolves a spawn_agent call's harness choice and runs
// the approval gate: launcher_id validation, the keyed-replay lookup, the
// disabled-role gate, machine resolution, the role's default pool, and the
// model-approval gate. It is shared by spawn_agent and open_dispatcher_track.
// A keyed replay (keyKnown) skips every check that could refuse a request the
// spawn that already happened accepted.
func (s *Server) prepareSpawnForAgent(w http.ResponseWriter, r *http.Request, room store.Room, caller store.AgentToolIdentity, req *agentSpawnRequest) (preparedAgentSpawn, bool) {
	// A keyed retry is a replay: spawnAgentRequest returns the stored result of the spawn that already happened, so none of the checks below may
	// refuse it (the launcher was disabled, the model left the harness's list, the role's pool changed, the approval expired). The digest is
	// taken over the request as the caller sent it; the resolved choice is only kept for matching rows stored under the older digest.
	sent := spawnRequest{RoleKey: req.RoleKey, Tool: req.Tool, Variant: req.Variant, LauncherID: req.LauncherID, Model: req.Model,
		Provider: req.Provider, MachineID: req.MachineID, Worktree: req.Worktree, BaseRef: req.BaseRef, Reason: strings.TrimSpace(req.Reason),
		ApprovedBy: req.ApprovedBy, Effort: req.Effort}
	askedModel := req.Model
	keyKnown := false
	if key := r.Header.Get("Idempotency-Key"); key != "" && len(key) <= 200 {
		var err error
		if keyKnown, err = s.Store.SpawnRequestKeyKnown(r.Context(), "agent", caller.ID, key); err != nil {
			fail(w, err)
			return preparedAgentSpawn{}, false
		}
	}
	if req.LauncherID != "" {
		launcher, err := s.Store.SpawnDefaultLauncher(r.Context(), req.LauncherID)
		if !keyKnown {
			if err != nil || !launcher.Enabled {
				apiError(w, http.StatusConflict, "launcher_unavailable", "launcher_id is not an enabled launcher")
				return preparedAgentSpawn{}, false
			}
			alias := launcherAlias(launcher.Name)
			if req.Tool != "" && req.Tool != launcher.Tool || req.Variant != "" && req.Variant != launcher.Name && req.Variant != alias {
				apiError(w, http.StatusConflict, "launcher_unavailable", "tool or variant does not match launcher_id")
				return preparedAgentSpawn{}, false
			}
			// The approval must name the launcher's actual tool and variant even when
			// the caller supplied only launcher_id.
			req.Tool, req.Variant = launcher.Tool, alias
		} else if err == nil {
			// Reconstruct the canonical choice the stored digest holds, even when
			// the launcher is now disabled.
			req.Tool, req.Variant = launcher.Tool, launcherAlias(launcher.Name)
		}
	}
	// The role-approval gate: a role the project has disabled (reviewer agents off) needs a person's approve-role message as approved_by. It
	// comes before the machine and the pool are resolved, as the plain refusal does; a keyed replay is answered from the stored result.
	roleApproved := false
	if !keyKnown && req.RoleKey != "" {
		disabled, err := s.Store.ReviewerSpawnDisabled(r.Context(), room.ProjectID, req.RoleKey)
		if err != nil {
			fail(w, err)
			return preparedAgentSpawn{}, false
		}
		if disabled {
			if req.ApprovedBy == "" {
				apiError(w, http.StatusConflict, "reviewer_agents_disabled", roleApprovalDisabledText(req.RoleKey))
				return preparedAgentSpawn{}, false
			}
			if _, err := s.validatedRoleApproval(r.Context(), room.ProjectID, caller.ID, req.ApprovedBy, req.RoleKey); err != nil {
				standing := ""
				var refusal *approvalRefusal
				if errors.As(err, &refusal) {
					standing = refusal.standing
				}
				apiError(w, http.StatusConflict, "reviewer_agents_disabled", err.Error()+": "+roleApprovalRuleText(req.RoleKey, standing))
				return preparedAgentSpawn{}, false
			}
			roleApproved = true
		}
	}
	// A machine given by name becomes its id here, before the model is resolved on it; a keyed replay is answered from the stored result.
	if !keyKnown && !s.resolveSpawnMachine(w, r.Context(), room.ProjectID, &req.MachineID) {
		return preparedAgentSpawn{}, false
	}
	// Validate and resolve the harness choice before the model-approval gate: a person is asked to approve only a choice the spawn accepts,
	// and the marker names the canonical tool, variant and model slug the gate compares. A keyed replay is answered from the stored result,
	// so it is never refused here; its model is resolved only where it still can be, so the digest can also be taken the way older rows stored
	// it (askedModel).
	if !s.resolveSpawnChoice(w, r, room.ProjectID, req.RoleKey, req, !keyKnown) {
		return preparedAgentSpawn{}, false
	}
	// The model-approval gate: a harness choice outside the role's default pool needs a person's message as approved_by. A person's own
	// spawn (the other route into spawnAgentRequest) is never gated and records no approval.
	approvedBy := ""
	if keyKnown {
		// A replay: the approval message only names the id the stored digest holds.
		if req.ApprovedBy != "" {
			if id, err := s.Store.ResolveMessageRef(r.Context(), req.ApprovedBy); err == nil {
				approvedBy = id
			}
		}
	} else if req.RoleKey != "" && (req.Tool != "" || req.Variant != "" || req.Model != "" || req.LauncherID != "" || req.ApprovedBy != "") {
		inPool, err := s.spawnChoiceInPool(r.Context(), room.ProjectID, req.RoleKey, *req)
		if err != nil {
			fail(w, err)
			return preparedAgentSpawn{}, false
		}
		if !inPool && req.ApprovedBy == "" {
			apiError(w, http.StatusConflict, "model_not_approved", "the harness or model is not in the role's default pool; send the marker to a person and cite their reply as approved_by: "+approvalRuleText(*req, ""))
			return preparedAgentSpawn{}, false
		}
		if req.ApprovedBy != "" {
			id, err := s.validatedApprovalMessage(r.Context(), room.ProjectID, caller.ID, req.ApprovedBy, *req, !inPool)
			if err != nil {
				standing := ""
				var refusal *approvalRefusal
				if errors.As(err, &refusal) {
					standing = refusal.standing
				}
				apiError(w, http.StatusConflict, "model_not_approved", err.Error()+": "+approvalRuleText(*req, standing))
				return preparedAgentSpawn{}, false
			}
			approvedBy = id
		}
	}
	return preparedAgentSpawn{req: *req, approvedBy: approvedBy, roleApproved: roleApproved, askedModel: askedModel, sent: &sent}, true
}

func (s *Server) agentToolSpawn(w http.ResponseWriter, r *http.Request) {
	caller := agentToolCaller(r)
	if (!caller.IsLead && !caller.CanManage) || caller.Desired != "active" {
		apiError(w, http.StatusForbidden, "forbidden", "active lead role required")
		return
	}
	var req agentSpawnRequest
	if !readJSON(w, r, &req) || refuseJoinParent(w, req.JoinParent) {
		return
	}
	room, err := s.Store.RoomByID(r.Context(), req.RoomID)
	if err != nil {
		fail(w, err)
		return
	}
	if room.ProjectID != caller.ProjectID {
		apiError(w, http.StatusForbidden, "forbidden", "room belongs to another project")
		return
	}
	prepared, ok := s.prepareSpawnForAgent(w, r, room, caller, &req)
	if !ok {
		return
	}
	req = prepared.req
	s.spawnAgentRequest(w, r, room, spawnRequest{RoleKey: req.RoleKey, Tool: req.Tool,
		Variant: req.Variant, LauncherID: req.LauncherID, Model: req.Model, Provider: req.Provider, MachineID: req.MachineID, Worktree: req.Worktree, BaseRef: req.BaseRef, Reason: req.Reason, ApprovedBy: prepared.approvedBy, Effort: req.Effort, askedModel: prepared.askedModel, clientRequest: prepared.sent, roleApproved: prepared.roleApproved, pinFilled: req.pinFilled}, "agent", caller.ID)
}

func (s *Server) agentToolStop(w http.ResponseWriter, r *http.Request) {
	caller := agentToolCaller(r)
	if (!caller.IsLead && !caller.CanManage) || caller.Desired != "active" {
		apiError(w, http.StatusForbidden, "forbidden", "active lead role required")
		return
	}
	var req agentStopRequest
	if !readJSON(w, r, &req) {
		return
	}
	key := r.Header.Get("Idempotency-Key")
	if key == "" || len(key) > 200 {
		apiError(w, http.StatusBadRequest, "invalid_request", "Idempotency-Key required (at most 200 characters)")
		return
	}
	id := r.PathValue("id")
	requestBytes, _ := json.Marshal(struct {
		AgentID        string `json:"agent_id"`
		Rev            int64  `json:"rev"`
		CancelCommands bool   `json:"cancel_commands"`
	}{id, req.Rev, req.CancelCommands})
	digestBytes := sha256.Sum256(requestBytes)
	result, reused, err := s.Store.WithRequestKey(r.Context(), store.RequestKey{ActorKind: "agent", ActorID: caller.ID,
		Kind: "control", Key: key, Digest: hex.EncodeToString(digestBytes[:])}, func(tx *store.Tx) (string, error) {
		// Who may stop this agent is decided first (AuthorizeAgentStopAsTool), so a caller who may not gets the refusal it got before
		// the guard existed; the guard then runs inside the stop's own transaction, so a job that starts between the check and the
		// stop cannot slip past it.
		if err := tx.AuthorizeAgentStopAsTool(id, caller.ID); err != nil {
			return "", err
		}
		if jobs, err := tx.OpenAgentCommands(id); err != nil {
			return "", err
		} else if len(jobs) > 0 {
			if !req.CancelCommands {
				return "", &store.AgentCommandsOpenError{Jobs: jobs}
			}
			if err := tx.CancelAgentQueuedCommands(id, store.CommandCancelledBeforeStart); err != nil {
				return "", err
			}
		}
		updated, err := tx.StopAgentAsTool(id, caller.ID, req.Rev)
		if err != nil {
			return "", err
		}
		encoded, err := json.Marshal(updated)
		return string(encoded), err
	})
	if err != nil {
		// The store's stop authorization answers sql.ErrNoRows for a target that does not exist; the shared spawnError fallback
		// would word it "role or room does not exist", which names no agent. An unknown agent is 404 not_found, like the
		// resume route answers.
		if errors.Is(err, sql.ErrNoRows) {
			apiError(w, http.StatusNotFound, "not_found", "agent not found")
			return
		}
		var open *store.AgentCommandsOpenError
		if errors.As(err, &open) {
			apiError(w, http.StatusConflict, "agent_has_running_commands", open.Error())
			return
		}
		spawnError(w, err)
		return
	}
	var updated store.AgentCard
	if err := json.Unmarshal([]byte(result), &updated); err != nil {
		fail(w, err)
		return
	}
	if !reused {
		s.sendRoomControls(r.Context(), []store.AgentCard{updated})
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *Server) agentToolResume(w http.ResponseWriter, r *http.Request) {
	caller := agentToolCaller(r)
	if (!caller.IsLead && !caller.CanManage) || caller.Desired != "active" {
		apiError(w, http.StatusForbidden, "forbidden", "only an active lead or the flow coordinator can resume agents; ask one of them")
		return
	}
	var req agentResumeRequest
	if !readJSON(w, r, &req) {
		return
	}
	if len(req.Reason) > 500 {
		apiError(w, http.StatusBadRequest, "invalid_request", "reason is too long")
		return
	}
	key := r.Header.Get("Idempotency-Key")
	if key == "" || len(key) > 200 {
		apiError(w, http.StatusBadRequest, "invalid_request", "Idempotency-Key required (at most 200 characters)")
		return
	}
	id := r.PathValue("id")
	// The resume activates the agent like person control does, so it holds the agent's own worktree lock from before the
	// checkout refusal below to after the transaction that activates: an agent worktree sweep that is removing the worktree
	// cannot interleave between the last-look guard and the activation. It is a no-op for an agent without a ready own
	// worktree, so an unknown agent's 404 below is unaffected.
	defer s.lockOwnWorktree(r.Context(), id)()
	// The spawn refuses to seat an agent in the project's main checkout where a worktree could be held; an activation must not
	// put one back there either, so the same refusal guards a lead's resume here (and a person's control resume in its own
	// handler), under the lock taken above. An unknown agent skips the check: the transaction below answers 404 as before. The
	// check also runs only for an agent of the caller's project — the transaction answers another project's agent with its
	// 404, and the refusal must not tell a lead of another project more than that.
	if card, cardErr := s.Store.AgentCardByID(r.Context(), id); cardErr == nil && card.ProjectID == caller.ProjectID {
		if code, title, message, refused := s.agentActivationCheckoutRefusal(r.Context(), card); refused {
			apiError(w, code, title, message)
			return
		}
	}
	requestBytes, _ := json.Marshal(struct {
		AgentID string `json:"agent_id"`
		Reason  string `json:"reason"`
	}{id, req.Reason})
	digestBytes := sha256.Sum256(requestBytes)
	result, reused, err := s.Store.WithRequestKey(r.Context(), store.RequestKey{ActorKind: "agent", ActorID: caller.ID,
		Kind: "control", Key: key, Digest: hex.EncodeToString(digestBytes[:])}, func(tx *store.Tx) (string, error) {
		// Resuming starts the agent again on the machine it was spawned on: a machine that is not the host is refused while remote
		// machines are disabled, like a spawn there would be. The guard runs after the store's own existence, project, revocation
		// and authority checks inside ResumeAgentAsTool, so an unknown or another project's agent (or a revoked one) keeps the 404
		// or transition refusal it would get without the mode, and nothing discloses machine types by id. Inside the request key, so
		// an idempotent retry replays the stored response even after the switch goes off.
		updated, restored, err := tx.ResumeAgentAsTool(id, caller.ID, req.Reason)
		if err != nil {
			return "", err
		}
		isHost, err := tx.AgentMachineIsHostByID(id)
		if err != nil {
			return "", err
		} else if !isHost && !remoteMachinesEnabled() {
			return "", errRemoteMachinesDisabled
		}
		response := resumeAgentToolResponse{AgentCard: updated, RestoredControls: restored}
		if updated.BoundaryPending != "" {
			response.Status = "pending_approval"
			response.ApprovalID = updated.BoundaryPending
		}
		encoded, err := json.Marshal(response)
		return string(encoded), err
	})
	if err != nil {
		if errors.Is(err, errRemoteMachinesDisabled) {
			apiError(w, http.StatusConflict, "remote_machines_disabled", err.Error())
		} else if errors.Is(err, store.ErrResumeRoomGone) {
			apiError(w, http.StatusConflict, "room_removed", "the agent's task room no longer exists; spawn a new worker")
		} else if errors.Is(err, store.ErrResumeWorktreeGone) {
			apiError(w, http.StatusConflict, "room_worktree_removed", "the room's worktree was removed, so the worker has no checkout to return to; spawn a new worker")
		} else if errors.Is(err, store.ErrRoomClosingByPerson) {
			apiError(w, http.StatusConflict, "room_closing_by_person", "a person closed this room; ask them in your home room to reopen it, or spawn a new worker")
		} else if errors.Is(err, store.ErrRoomClosingActorUnknown) {
			apiError(w, http.StatusConflict, "room_closing_actor_unknown", "room closure has no recorded actor; ask a person to reopen the room")
		} else if errors.Is(err, store.ErrTrackClosed) {
			apiError(w, http.StatusConflict, "track_closed", "this dispatcher's track was closed; it cannot be resumed")
		} else if errors.Is(err, sql.ErrNoRows) {
			apiError(w, http.StatusNotFound, "not_found", "agent not found")
		} else {
			spawnError(w, err)
		}
		return
	}
	var response resumeAgentToolResponse
	if err := json.Unmarshal([]byte(result), &response); err != nil {
		fail(w, err)
		return
	}
	if !reused {
		controls := response.RestoredControls
		if response.Status != "pending_approval" {
			controls = append(controls, response.AgentCard)
		}
		s.sendRoomControls(r.Context(), controls)
	}
	response.RestoredControls = nil
	writeJSON(w, http.StatusOK, response)
}

func (s *Server) agentToolReact(w http.ResponseWriter, r *http.Request) {
	caller := agentToolCaller(r)
	id := r.PathValue("message")
	emoji := r.PathValue("emoji")
	if r.Method == http.MethodPut && !validReactionEmoji(emoji) || r.Method == http.MethodDelete && !validReactionRemoval(emoji) {
		apiError(w, http.StatusBadRequest, "invalid_request", "invalid emoji")
		return
	}
	// A message the agent may not react to, one in a room it has not joined and one that does not exist, gets the same answer: the status and
	// the text must not tell which message ids or numbers exist in rooms the agent is not in.
	notAvailable := func() { apiError(w, http.StatusForbidden, "forbidden", "message is not available") }
	id, err := s.Store.ResolveMessageRef(r.Context(), id) // a message may be named by its number ("#12") as well as its id
	if errors.Is(err, sql.ErrNoRows) {
		notAvailable()
		return
	}
	if err != nil {
		fail(w, err)
		return
	}
	message, err := s.Store.MessageByID(r.Context(), id)
	if errors.Is(err, sql.ErrNoRows) {
		notAvailable()
		return
	}
	if err != nil {
		fail(w, err)
		return
	}
	rooms, err := s.Store.RoomsForAgent(r.Context(), caller.ID, caller.ProjectID, "")
	if err != nil {
		fail(w, err)
		return
	}
	joined := false
	for _, room := range rooms {
		if room.ID == message.RoomID {
			joined = true
			break
		}
	}
	if !joined {
		notAvailable()
		return
	}
	if !s.requireReactionRoom(w, r, message.RoomID) {
		return
	}
	err = s.Store.Tx(r.Context(), func(tx *store.Tx) error {
		return tx.SetReaction(id, "agent", caller.ID, emoji, r.Method == http.MethodPut)
	})
	if err != nil {
		fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// GET /api/agent/message-numbers/{no}: the message_get tool. A message is returned only from a room of the agent's own project (and a
// private chat only to a member of it); any other number, one that does not exist included, answers the same "not available" with nothing else.
func (s *Server) agentToolMessageByNo(w http.ResponseWriter, r *http.Request) {
	caller := agentToolCaller(r)
	no, err := strconv.ParseInt(r.PathValue("no"), 10, 64)
	if err != nil || no < 1 {
		apiError(w, http.StatusBadRequest, "invalid_request", "message number must be a positive integer")
		return
	}
	message, err := s.Store.AgentMessageByNo(r.Context(), caller.ID, caller.ProjectID, no)
	if err != nil {
		fail(w, err)
		return
	}
	if message.Available && !s.recordToolRoomReads(w, r, message.RoomID) {
		return
	}
	writeJSON(w, http.StatusOK, message)
}
