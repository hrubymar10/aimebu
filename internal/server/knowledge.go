package server

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// errUserProfileScopeKey refines store.ErrInvalidScope for the agent memory routes: only knowledgeError turns it into a message that says what the caller is missing.
var errUserProfileScopeKey = errors.New("user_profile requires the person's usr_ id as scope_key")
var errForeignProjectScope = errors.New("a project memory scope_key names another project")

func knowledgeError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrMemoryDisabled):
		apiError(w, 409, "memory_disabled", "enable project memory before adding or editing it")
	case errors.Is(err, store.ErrKnowledgeLimit):
		message := "memory exceeds its size limit; shorten or delete a note, then retry"
		var limit *store.KnowledgeLimitError
		if errors.As(err, &limit) {
			scope := map[string]string{"user_profile": "profile", "agent_shared_notes": "shared notes", "project": "project", "task": "task"}[limit.Scope]
			if limit.BodyLimit {
				message = fmt.Sprintf("%s memory body has %d characters; each record allows at most 2000 characters and the scope cap is %d bytes; shorten this note, then retry", scope, limit.BodyRunes, limit.CapBytes)
			} else {
				kind := "memory"
				if limit.Pending {
					kind = "pending memory"
				}
				message = fmt.Sprintf("%s %s uses %d of %d bytes; shorten or delete a note, then retry", scope, kind, limit.UsedBytes, limit.CapBytes)
			}
		}
		apiError(w, 413, "knowledge_limit", message)
	case errors.Is(err, store.ErrStaleRev):
		apiError(w, 409, "stale_rev", "record changed; reload it")
	case errors.Is(err, store.ErrAlreadyResolved):
		apiError(w, 409, "already_resolved", "memory proposal is no longer waiting")
	case errors.Is(err, sql.ErrNoRows):
		apiError(w, 404, "not_found", "memory record no longer exists")
	case errors.Is(err, errUserProfileScopeKey):
		apiError(w, 409, "invalid_scope", "user_profile requires the person's usr_ id as scope_key")
	case errors.Is(err, errForeignProjectScope):
		apiError(w, 403, "forbidden", "a project memory read names only the caller's own project")
	case errors.Is(err, store.ErrInvalidScope):
		apiError(w, 409, "invalid_scope", "knowledge scope must be a project or task room")
	case errors.Is(err, store.ErrInvalidTransition):
		apiError(w, 400, "invalid_request", "invalid knowledge body or revision")
	case errors.Is(err, store.ErrMemorySource):
		apiError(w, 400, "invalid_memory_source", "source message must be in a joined, memory-enabled room of this project")
	case errors.Is(err, store.ErrSharedNoteAuthorOnly):
		apiError(w, 403, "forbidden", "only the author agent or a person can change this shared note; ask a person in Settings → Memory & notes")
	case errors.Is(err, store.ErrForbidden):
		apiError(w, 403, "forbidden", "not allowed to manage knowledge")
	default:
		fail(w, err)
	}
}

func (s *Server) roomMemoryEnabled(w http.ResponseWriter, r *http.Request) {
	room, ok := s.roomAccess(w, r, r.PathValue("room"))
	if !ok {
		return
	}
	var req struct {
		Enabled json.RawMessage `json:"enabled"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.Enabled == nil {
		apiError(w, 400, "invalid_request", "enabled is required")
		return
	}
	var enabled *bool
	if err := json.Unmarshal(req.Enabled, &enabled); err != nil {
		apiError(w, 400, "invalid_request", "enabled must be false or null")
		return
	}
	value, err := s.Store.SetRoomMemoryEnabled(r.Context(), room.ID, userID(r), enabled)
	if err != nil {
		knowledgeError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"memory_enabled": value})
}

func (s *Server) projectMemory(w http.ResponseWriter, r *http.Request) {
	projectID := r.PathValue("project")
	role, err := s.Store.UserProjectRole(r.Context(), userID(r), projectID)
	if err != nil {
		fail(w, err)
		return
	}
	if r.Method == http.MethodGet {
		enabled, err := s.Store.ProjectMemoryEnabled(r.Context(), projectID)
		if err != nil {
			fail(w, err)
			return
		}
		records, err := s.Store.ListKnowledge(r.Context(), "project", projectID)
		if err != nil {
			fail(w, err)
			return
		}
		for i := range records {
			records[i].CanHistory = true
		}
		writeJSON(w, 200, map[string]any{"enabled": enabled, "can_edit": role != "viewer", "records": records, "cap_bytes": 4096})
		return
	}
	var req struct {
		Body string `json:"body"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	item, err := s.Store.ManageKnowledge(r.Context(), "project", projectID, "user", userID(r), "", 0, req.Body, false)
	if err != nil {
		knowledgeError(w, err)
		return
	}
	writeJSON(w, 201, item)
}

func (s *Server) projectMemoryEnabled(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.Enabled == nil {
		apiError(w, 400, "invalid_request", "enabled is required")
		return
	}
	enabled, err := s.Store.SetProjectMemoryEnabled(r.Context(), r.PathValue("project"), userID(r), *req.Enabled)
	if err != nil {
		knowledgeError(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"enabled": enabled})
}

func (s *Server) projectMemoryRecord(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Body string `json:"body"`
		Rev  int64  `json:"rev"`
	}
	if r.Method == http.MethodDelete {
		rev, err := strconv.ParseInt(r.URL.Query().Get("rev"), 10, 64)
		if err != nil {
			apiError(w, 400, "invalid_request", "rev is required")
			return
		}
		req.Rev = rev
	} else if !readJSON(w, r, &req) {
		return
	}
	item, err := s.Store.ManageKnowledge(r.Context(), "project", r.PathValue("project"), "user", userID(r), r.PathValue("id"), req.Rev, req.Body, r.Method == http.MethodDelete)
	if err != nil {
		knowledgeError(w, err)
		return
	}
	writeJSON(w, 200, item)
}

func knowledgeHistoryError(w http.ResponseWriter, err error) {
	if errors.Is(err, sql.ErrNoRows) {
		apiError(w, 404, "not_found", "memory record or revision not found")
		return
	}
	knowledgeError(w, err)
}

func parseHistoryRev(w http.ResponseWriter, r *http.Request) (int64, bool) {
	raw := r.PathValue("rev")
	if raw == "" {
		return 0, true
	}
	rev, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || rev < 1 {
		apiError(w, 400, "invalid_request", "rev must be positive")
		return 0, false
	}
	return rev, true
}

func (s *Server) projectMemoryHistory(w http.ResponseWriter, r *http.Request) {
	projectID := r.PathValue("project")
	if _, err := s.Store.UserProjectRole(r.Context(), userID(r), projectID); err != nil {
		knowledgeHistoryError(w, err)
		return
	}
	rev, ok := parseHistoryRev(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if rev > 0 {
		revision, err := s.Store.KnowledgeRevisionAt(r.Context(), "project", projectID, "user", userID(r), id, rev)
		if err != nil {
			knowledgeHistoryError(w, err)
			return
		}
		writeJSON(w, 200, revision)
		return
	}
	history, err := s.Store.KnowledgeRevisions(r.Context(), "project", projectID, "user", userID(r), id)
	if err != nil {
		knowledgeHistoryError(w, err)
		return
	}
	writeJSON(w, 200, history)
}

func (s *Server) globalMemory(w http.ResponseWriter, r *http.Request) {
	scope := r.PathValue("scope")
	if scope != "user_profile" && scope != "agent_shared_notes" {
		apiError(w, 404, "not_found", "unknown global knowledge scope")
		return
	}
	projectID, err := s.Store.GlobalKnowledgeAccess(r.Context(), userID(r))
	if err != nil {
		knowledgeError(w, err)
		return
	}
	owner, err := s.Store.IsGlobalAdmin(r.Context(), userID(r))
	if err != nil {
		knowledgeError(w, err)
		return
	}
	if r.Method == http.MethodGet {
		var items []store.KnowledgeRecord
		if owner {
			items, err = s.Store.ListAllGlobalKnowledge(r.Context(), scope)
		} else {
			items, err = s.Store.ListVisibleGlobalKnowledge(r.Context(), scope, userID(r))
			if err == nil && scope == "user_profile" {
				own, ownErr := s.Store.ListGlobalKnowledge(r.Context(), scope, userID(r))
				if ownErr != nil {
					err = ownErr
				} else {
					kept := items[:0]
					for _, item := range items {
						if item.ScopeID != userID(r) {
							kept = append(kept, item)
						}
					}
					items = append(kept, own...)
				}
			}
		}
		if err != nil {
			knowledgeError(w, err)
			return
		}
		for i := range items {
			if !owner && (scope != "user_profile" || items[i].ScopeID != userID(r)) {
				// A reader who may not review the waiting change sees neither the proposed state nor the
				// proposal room: the room's id and title travel with the review read only.
				items[i].PendingAction = ""
				items[i].ApprovedBody = ""
				items[i].ProposalRoomID = ""
				items[i].ProposalRoomTitle = ""
			}
			items[i].CanReview = items[i].PendingAction != "" && (owner || scope == "user_profile" && items[i].ScopeID == userID(r))
			items[i].CanHistory = owner || scope == "agent_shared_notes" || (scope == "user_profile" && items[i].ScopeID == userID(r))
			if err := s.visibleMemoryProposalRoom(r, &items[i]); err != nil {
				fail(w, err)
				return
			}
		}
		cap := 4096
		if scope == "user_profile" {
			cap = 2048
		}
		writeJSON(w, 200, map[string]any{"records": items, "can_edit": owner, "cap_bytes": cap})
		return
	}
	var req struct {
		ScopeKey string `json:"scope_key"`
		Body     string `json:"body"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	item, err := s.Store.ManageGlobalKnowledge(r.Context(), scope, req.ScopeKey, projectID, "user", userID(r), "", 0, req.Body, false)
	if err != nil {
		knowledgeError(w, err)
		return
	}
	writeJSON(w, 201, item)
}

func (s *Server) globalMemoryHistory(w http.ResponseWriter, r *http.Request) {
	scope := r.PathValue("scope")
	if scope != "user_profile" && scope != "agent_shared_notes" {
		apiError(w, 404, "not_found", "unknown global knowledge scope")
		return
	}
	key := r.URL.Query().Get("scope_key")
	if scope == "agent_shared_notes" && key == "" {
		key = "global"
	}
	if key == "" {
		apiError(w, 400, "invalid_request", "scope_key is required")
		return
	}
	rev, ok := parseHistoryRev(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if rev > 0 {
		revision, err := s.Store.GlobalKnowledgeRevisionAt(r.Context(), scope, key, userID(r), id, rev)
		if err != nil {
			knowledgeHistoryError(w, err)
			return
		}
		writeJSON(w, 200, revision)
		return
	}
	history, err := s.Store.GlobalKnowledgeRevisions(r.Context(), scope, key, userID(r), id)
	if err != nil {
		knowledgeHistoryError(w, err)
		return
	}
	writeJSON(w, 200, history)
}

func (s *Server) globalMemoryRecord(w http.ResponseWriter, r *http.Request) {
	projectID, err := s.Store.GlobalKnowledgeAccess(r.Context(), userID(r))
	if err != nil {
		knowledgeError(w, err)
		return
	}
	var req struct {
		ScopeKey string `json:"scope_key"`
		Body     string `json:"body"`
		Rev      int64  `json:"rev"`
	}
	if r.Method == http.MethodDelete {
		req.ScopeKey = r.URL.Query().Get("scope_key")
		req.Rev, err = strconv.ParseInt(r.URL.Query().Get("rev"), 10, 64)
		if err != nil {
			apiError(w, 400, "invalid_request", "rev is required")
			return
		}
	} else if !readJSON(w, r, &req) {
		return
	}
	item, err := s.Store.ManageGlobalKnowledge(r.Context(), r.PathValue("scope"), req.ScopeKey, projectID, "user", userID(r), r.PathValue("id"), req.Rev, req.Body, r.Method == http.MethodDelete)
	if err != nil {
		knowledgeError(w, err)
		return
	}
	writeJSON(w, 200, item)
}

func (s *Server) globalMemoryActivation(w http.ResponseWriter, r *http.Request) {
	if _, err := s.Store.GlobalKnowledgeAccess(r.Context(), userID(r)); err != nil {
		knowledgeError(w, err)
		return
	}
	var req struct {
		ScopeKey string `json:"scope_key"`
		Rev      int64  `json:"rev"`
		Active   *bool  `json:"active"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.Active == nil {
		apiError(w, 400, "invalid_request", "active is required")
		return
	}
	item, err := s.Store.SetGlobalKnowledgeActive(r.Context(), r.PathValue("scope"), req.ScopeKey, userID(r), r.PathValue("id"), req.Rev, *req.Active)
	if err != nil {
		knowledgeError(w, err)
		return
	}
	writeJSON(w, 200, item)
}

// globalMemoryReview gives an approver the accepted and proposed versions of
// one global note. Decisions use the same revision check as memory writes.
func (s *Server) globalMemoryReview(w http.ResponseWriter, r *http.Request) {
	scope, key, id := r.PathValue("scope"), r.URL.Query().Get("scope_key"), r.PathValue("id")
	if scope != "user_profile" && scope != "agent_shared_notes" {
		apiError(w, 404, "not_found", "unknown global knowledge scope")
		return
	}
	admin, err := s.Store.IsGlobalAdmin(r.Context(), userID(r))
	if err != nil {
		fail(w, err)
		return
	}
	if !admin && (scope != "user_profile" || key != userID(r)) {
		apiError(w, 403, "forbidden", "owner or admin required")
		return
	}
	if key == "" {
		apiError(w, 400, "invalid_request", "scope_key is required")
		return
	}
	items, err := s.Store.ListGlobalKnowledge(r.Context(), scope, key)
	if err != nil {
		knowledgeError(w, err)
		return
	}
	var current *store.KnowledgeRecord
	for i := range items {
		if items[i].ID == id {
			current = &items[i]
			break
		}
	}
	if current == nil {
		apiError(w, 404, "not_found", "memory record no longer exists")
		return
	}
	if current.PendingAction == "" {
		apiError(w, 409, "already_resolved", "memory proposal is no longer waiting")
		return
	}
	if err := s.visibleMemoryProposalRoom(r, current); err != nil {
		fail(w, err)
		return
	}
	if r.Method == http.MethodGet {
		writeJSON(w, 200, current)
		return
	}
	var req struct {
		Action string `json:"action"`
		Rev    int64  `json:"rev"`
		Reason string `json:"reason"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.Rev != current.Rev {
		knowledgeError(w, store.ErrStaleRev)
		return
	}
	if len([]rune(req.Reason)) > 1000 {
		apiError(w, 400, "invalid_request", "reason must be at most 1000 characters")
		return
	}
	switch req.Action {
	case "approve":
		item, err := s.Store.SetGlobalKnowledgeActive(r.Context(), scope, key, userID(r), id, req.Rev, true)
		if err != nil {
			knowledgeError(w, err)
			return
		}
		writeJSON(w, 200, item)
	case "reject":
		if err := s.Store.RejectGlobalKnowledgeProposal(r.Context(), scope, key, userID(r), id, req.Rev, req.Reason); err != nil {
			knowledgeError(w, err)
			return
		}
		writeJSON(w, 200, map[string]string{"state": "rejected"})
	default:
		apiError(w, 400, "invalid_request", "action must be approve or reject")
	}
}

func (s *Server) visibleMemoryProposalRoom(r *http.Request, item *store.KnowledgeRecord) error {
	if item.ProposalRoomID == "" {
		return nil
	}
	if err := s.Store.UserRoomAccess(r.Context(), userID(r), item.ProposalRoomID); err != nil {
		if errors.Is(err, store.ErrForbidden) || errors.Is(err, sql.ErrNoRows) {
			item.ProposalRoomID = ""
			return nil
		}
		return err
	}
	room, err := s.Store.RoomByID(r.Context(), item.ProposalRoomID)
	if errors.Is(err, sql.ErrNoRows) {
		item.ProposalRoomID = ""
		return nil
	}
	if err != nil {
		return err
	}
	item.ProposalRoomTitle = room.Title
	return nil
}

func (s *Server) taskNotes(w http.ResponseWriter, r *http.Request) {
	room, ok := s.roomAccess(w, r, r.PathValue("room"))
	if !ok {
		return
	}
	if room.Kind != "task" {
		apiError(w, 409, "invalid_scope", "task notes belong to task rooms")
		return
	}
	role, err := s.Store.UserProjectRole(r.Context(), userID(r), room.ProjectID)
	if err != nil {
		fail(w, err)
		return
	}
	if r.Method == http.MethodGet {
		records, err := s.Store.ListKnowledge(r.Context(), "task", room.ID)
		if err != nil {
			fail(w, err)
			return
		}
		for i := range records {
			records[i].CanHistory = true
		}
		writeJSON(w, 200, map[string]any{"can_edit": role != "viewer", "records": records, "cap_bytes": 4096})
		return
	}
	var req struct {
		Body string `json:"body"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	item, err := s.Store.ManageKnowledge(r.Context(), "task", room.ID, "user", userID(r), "", 0, req.Body, false)
	if err != nil {
		knowledgeError(w, err)
		return
	}
	writeJSON(w, 201, item)
}

func (s *Server) taskNoteHistory(w http.ResponseWriter, r *http.Request) {
	room, ok := s.roomAccess(w, r, r.PathValue("room"))
	if !ok {
		return
	}
	if room.Kind != "task" {
		apiError(w, 409, "invalid_scope", "task notes belong to task rooms")
		return
	}
	rev, ok := parseHistoryRev(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if rev > 0 {
		revision, err := s.Store.KnowledgeRevisionAt(r.Context(), "task", room.ID, "user", userID(r), id, rev)
		if err != nil {
			knowledgeHistoryError(w, err)
			return
		}
		writeJSON(w, 200, revision)
		return
	}
	history, err := s.Store.KnowledgeRevisions(r.Context(), "task", room.ID, "user", userID(r), id)
	if err != nil {
		knowledgeHistoryError(w, err)
		return
	}
	writeJSON(w, 200, history)
}

func (s *Server) taskNote(w http.ResponseWriter, r *http.Request) {
	room, ok := s.roomAccess(w, r, r.PathValue("room"))
	if !ok {
		return
	}
	if room.Kind != "task" {
		apiError(w, 409, "invalid_scope", "task notes belong to task rooms")
		return
	}
	var req struct {
		Body string `json:"body"`
		Rev  int64  `json:"rev"`
	}
	if r.Method == http.MethodDelete {
		rev, err := strconv.ParseInt(r.URL.Query().Get("rev"), 10, 64)
		if err != nil {
			apiError(w, 400, "invalid_request", "rev is required")
			return
		}
		req.Rev = rev
	} else if !readJSON(w, r, &req) {
		return
	}
	item, err := s.Store.ManageKnowledge(r.Context(), "task", room.ID, "user", userID(r), r.PathValue("id"), req.Rev, req.Body, r.Method == http.MethodDelete)
	if err != nil {
		knowledgeError(w, err)
		return
	}
	writeJSON(w, 200, item)
}

// agentMemoryAddRequest is the body of POST /api/agent/memory, the memory_add tool.
type agentMemoryAddRequest struct {
	Scope           string `json:"scope"`
	ScopeKey        string `json:"scope_key"`
	RoomID          string `json:"room_id"`
	Body            string `json:"body"`
	SourceMessageID string `json:"source_message_id"`
}

func (s *Server) agentToolMemoryAdd(w http.ResponseWriter, r *http.Request) {
	caller := agentToolCaller(r)
	noticeRoom, err := s.Store.RunningTurnRoom(r.Context(), caller.ID)
	if errors.Is(err, sql.ErrNoRows) {
		apiError(w, 409, "no_running_turn", "memory changes require a running agent turn")
		return
	}
	if err != nil {
		fail(w, err)
		return
	}
	var req agentMemoryAddRequest
	if !readJSON(w, r, &req) {
		return
	}
	scopeID := caller.ProjectID
	if req.Scope == "task" {
		scopeID = req.RoomID
	} else if req.Scope == "user_profile" || req.Scope == "agent_shared_notes" {
		item, err := s.Store.ManageGlobalKnowledgeWithSource(r.Context(), req.Scope, req.ScopeKey, caller.ProjectID, "agent", caller.ID, "", 0, req.Body, false, req.SourceMessageID, noticeRoom)
		if err != nil {
			knowledgeError(w, err)
			return
		}
		writeJSON(w, 201, item)
		return
	} else if req.Scope != "project" {
		apiError(w, 400, "invalid_request", "scope must be project, task, user_profile, or agent_shared_notes")
		return
	}
	item, err := s.Store.ManageKnowledgeWithSource(r.Context(), req.Scope, scopeID, "agent", caller.ID, "", 0, req.Body, false, req.SourceMessageID, noticeRoom)
	if err != nil {
		knowledgeError(w, err)
		return
	}
	writeJSON(w, 201, item)
}

// agentMemoryScope resolves the scope of every agent memory route: list, update and remove. It keeps the base
// semantics: a project scope always means the caller's own project, and a missing user_profile or shared-notes
// scope_key is a plain invalid scope.
func agentMemoryScope(r *http.Request) (string, string, error) {
	caller := agentToolCaller(r)
	scope := r.URL.Query().Get("scope")
	switch scope {
	case "project":
		return scope, caller.ProjectID, nil
	case "task":
		roomID := r.URL.Query().Get("room_id")
		if roomID == "" {
			return "", "", store.ErrInvalidScope
		}
		return scope, roomID, nil
	case "user_profile", "agent_shared_notes":
		key := r.URL.Query().Get("scope_key")
		if key == "" || scope == "agent_shared_notes" && key != "global" {
			return "", "", store.ErrInvalidScope
		}
		return scope, key, nil
	default:
		return "", "", store.ErrInvalidScope
	}
}

// agentMemoryListScope layers the list-only rules on agentMemoryScope: a foreign project scope_key is refused
// instead of quietly answering the caller's own project, an omitted agent_shared_notes scope_key defaults to the
// global bucket, and a missing user_profile scope_key names itself. The update and remove routes keep base
// behavior exactly.
func agentMemoryListScope(r *http.Request) (string, string, error) {
	caller := agentToolCaller(r)
	scope := r.URL.Query().Get("scope")
	if scope == "project" {
		if key := r.URL.Query().Get("scope_key"); key != "" && key != caller.ProjectID {
			return "", "", errForeignProjectScope
		}
	}
	if scope == "agent_shared_notes" && r.URL.Query().Get("scope_key") == "" {
		// The shared notes scope is global for every project, so an omitted scope_key is unambiguous.
		q := r.URL.Query()
		q.Set("scope_key", "global")
		r.URL.RawQuery = q.Encode()
	}
	if scope == "user_profile" && r.URL.Query().Get("scope_key") == "" {
		return "", "", errUserProfileScopeKey
	}
	return agentMemoryScope(r)
}

func (s *Server) agentToolMemoryList(w http.ResponseWriter, r *http.Request) {
	scope, key, err := agentMemoryListScope(r)
	if err != nil {
		knowledgeError(w, err)
		return
	}
	caller := agentToolCaller(r)
	if scope == "project" || scope == "task" {
		if err := s.Store.KnowledgeAgentAccess(r.Context(), scope, key, caller.ID); err != nil {
			if scope == "project" && errors.Is(err, store.ErrMemoryDisabled) {
				// The list is read-only: a memory-disabled project answers an empty scope that says memory is off, not an error; writes keep the 409.
				writeJSON(w, 200, map[string]any{"records": []store.KnowledgeRecord{}, "cap_bytes": 4096, "project_memory_enabled": false})
				return
			}
			knowledgeError(w, err)
			return
		}
		items, err := s.Store.ListKnowledge(r.Context(), scope, key)
		if err != nil {
			knowledgeError(w, err)
			return
		}
		// A task room's notes are that room's content.
		if scope == "task" && !s.recordToolRoomReads(w, r, key) {
			return
		}
		if scope == "project" {
			active := make([]store.KnowledgeRecord, 0, len(items))
			for _, item := range items {
				if item.Active {
					active = append(active, item)
				}
			}
			items = active
		}
		writeJSON(w, 200, map[string]any{"records": items, "cap_bytes": 4096})
		return
	}
	if enabled, err := s.Store.ProjectMemoryEnabled(r.Context(), caller.ProjectID); err != nil {
		knowledgeError(w, err)
		return
	} else if !enabled {
		knowledgeError(w, store.ErrMemoryDisabled)
		return
	}
	// A person's profile is read by the agents of the projects that person belongs to, and by no others.
	if scope == "user_profile" {
		if member, err := s.Store.IsProjectMember(r.Context(), caller.ProjectID, key); err != nil {
			knowledgeError(w, err)
			return
		} else if !member {
			knowledgeError(w, store.ErrForbidden)
			return
		}
	}
	items, err := s.Store.ListActiveGlobalKnowledge(r.Context(), scope)
	if err != nil {
		knowledgeError(w, err)
		return
	}
	active := make([]store.KnowledgeRecord, 0, len(items))
	for _, item := range items {
		if item.ScopeID == key {
			item.PendingAction = ""
			item.ApprovedBody = ""
			item.ProposalRoomID = ""
			item.ProposalRoomTitle = ""
			active = append(active, item)
		}
	}
	cap := 4096
	if scope == "user_profile" {
		cap = 2048
	}
	writeJSON(w, 200, map[string]any{"records": active, "cap_bytes": cap})
}

// agentMemoryRecordRequest is the body of PUT /api/agent/memory/{id}, the memory_update tool; memory_remove (DELETE) sends its rev in the
// query instead.
type agentMemoryRecordRequest struct {
	Body string `json:"body"`
	Rev  int64  `json:"rev"`
}

func (s *Server) agentToolMemoryRecord(w http.ResponseWriter, r *http.Request) {
	scope, key, err := agentMemoryScope(r)
	if err != nil {
		knowledgeError(w, err)
		return
	}
	caller := agentToolCaller(r)
	noticeRoom, err := s.Store.RunningTurnRoom(r.Context(), caller.ID)
	if errors.Is(err, sql.ErrNoRows) {
		apiError(w, 409, "no_running_turn", "memory changes require a running agent turn")
		return
	}
	if err != nil {
		fail(w, err)
		return
	}
	var req agentMemoryRecordRequest
	if r.Method == http.MethodDelete {
		req.Rev, err = strconv.ParseInt(r.URL.Query().Get("rev"), 10, 64)
		if err != nil {
			apiError(w, 400, "invalid_request", "rev is required")
			return
		}
	} else if !readJSON(w, r, &req) {
		return
	}
	var item store.KnowledgeRecord
	if scope == "project" || scope == "task" {
		item, err = s.Store.ManageKnowledgeWithSource(r.Context(), scope, key, "agent", caller.ID, r.PathValue("id"), req.Rev, req.Body, r.Method == http.MethodDelete, "", noticeRoom)
	} else {
		item, err = s.Store.ManageGlobalKnowledgeWithSource(r.Context(), scope, key, caller.ProjectID, "agent", caller.ID, r.PathValue("id"), req.Rev, req.Body, r.Method == http.MethodDelete, "", noticeRoom)
	}
	if errors.Is(err, store.ErrStaleRev) {
		var records []store.KnowledgeRecord
		if scope == "project" || scope == "task" {
			records, _ = s.Store.ListKnowledge(r.Context(), scope, key)
		} else {
			records, _ = s.Store.ListGlobalKnowledge(r.Context(), scope, key)
		}
		for _, current := range records {
			if current.ID == r.PathValue("id") {
				// The note's latest body is that room's content, as it is for memory_list.
				if scope == "task" && !s.recordToolRoomReads(w, r, key) {
					return
				}
				// The agent-visible record is the accepted one: another agent's waiting text, action and
				// proposal room are not the caller's to read, the way the list hides them. A waiting add
				// has no accepted version at all, so it answers the plain stale error without a record.
				if scope != "project" && scope != "task" {
					if current.ApprovedBody == "" {
						break
					}
					current.Body, current.PendingAction, current.ApprovedBody, current.ProposalRoomID, current.ProposalRoomTitle = current.ApprovedBody, "", "", "", ""
				}
				writeJSON(w, 409, map[string]any{"error": "stale_rev", "current": current})
				return
			}
		}
	}
	if err != nil {
		knowledgeError(w, err)
		return
	}
	// The answer echoes the note: on a removal the deleted record itself (flat, inactive, marked deleted), the stored row otherwise.
	if scope == "task" && !s.recordToolRoomReads(w, r, key) {
		return
	}
	if r.Method == http.MethodDelete {
		item.Active = false
		writeJSON(w, 200, deletedKnowledgeRecord{KnowledgeRecord: item, Deleted: true})
		return
	}
	writeJSON(w, 200, item)
}

// deletedKnowledgeRecord is the memory_remove answer: the removed record's own fields, flat, so callers that read
// the record fields keep working, with active:false and deleted:true instead of the pre-delete live row.
type deletedKnowledgeRecord struct {
	store.KnowledgeRecord
	Deleted bool `json:"deleted"`
}

func (s *Server) agentToolRecall(w http.ResponseWriter, r *http.Request) {
	limit := 10
	if raw := r.URL.Query().Get("limit"); raw != "" {
		var err error
		limit, err = strconv.Atoi(raw)
		if err != nil {
			apiError(w, 400, "invalid_request", "limit must be an integer")
			return
		}
	}
	hits, err := s.Store.RecallKnowledge(r.Context(), agentToolCaller(r).ID, r.URL.Query().Get("query"), limit)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			apiError(w, 401, "unauthorized", "agent not found")
		} else {
			knowledgeError(w, err)
		}
		return
	}
	// A message or task note hit is its room's content.
	rooms := make([]string, 0, len(hits))
	for _, hit := range hits {
		rooms = append(rooms, hit.RoomID)
	}
	if !s.recordToolRoomReads(w, r, rooms...) {
		return
	}
	writeJSON(w, 200, map[string]any{"results": hits})
}
