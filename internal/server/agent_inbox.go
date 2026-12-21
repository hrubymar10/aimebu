package server

import (
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// agentAnswerAskRequest is the body of POST /api/agent/inbox/{item}/answer, the answer_ask tool: a body answers the ask,
// escalate hands it to the people's Inbox instead.
type agentAnswerAskRequest struct {
	Body     string `json:"body"`
	Escalate bool   `json:"escalate"`
}

func (s *Server) agentToolAnswerAsk(w http.ResponseWriter, r *http.Request) {
	caller := agentToolCaller(r)
	// The same gate as the recovery decisions: whoever manages the asking agent answers or escalates its ask; the store
	// re-checks that the caller is the manager the item was assigned to.
	if !((caller.IsLead || caller.CanManage || caller.CanSpawn) && caller.Desired == "active") {
		apiError(w, 403, "forbidden", "active lead role required")
		return
	}
	key, ok := toolRequestKey(w, r)
	if !ok {
		return
	}
	var req agentAnswerAskRequest
	if !readJSON(w, r, &req) {
		return
	}
	if !req.Escalate && (!utf8.ValidString(req.Body) || strings.TrimSpace(req.Body) == "" || len(req.Body) > 32<<10) {
		apiError(w, 400, "invalid_request", "body required to answer")
		return
	}
	itemID := r.PathValue("item")
	if !strings.HasPrefix(itemID, "inb_") {
		apiError(w, 400, "invalid_request", "invalid item id")
		return
	}
	rev, err := s.Store.RecoveryItemRevision(r.Context(), itemID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			apiError(w, 404, "not_found", "inbox item not found")
		} else {
			fail(w, err)
		}
		return
	}
	answer, reused, err := s.Store.AnswerAskAsAgent(r.Context(), itemID, caller.ID, key, req.Body, req.Escalate, rev)
	if err != nil {
		var handed *store.HandedToPeopleError
		var assigned *store.AssignedToManagerError
		switch {
		case errors.As(err, &handed):
			message := "the ask was handed to the people's Inbox; a person decides it there"
			if handed.At != "" {
				message = "the ask was handed to the people's Inbox at " + handed.At + "; a person decides it there"
			}
			apiError(w, 409, "handed_to_people", message)
		case errors.As(err, &assigned):
			apiError(w, 403, "forbidden", "the ask is assigned to "+assigned.ManagerID)
		case errors.Is(err, store.ErrAskNotFound), errors.Is(err, sql.ErrNoRows):
			apiError(w, 404, "not_found", "inbox item not found")
		case errors.Is(err, store.ErrNotAnAsk):
			apiError(w, 400, "invalid_request", "item is not a question or approval")
		case errors.Is(err, store.ErrForbidden):
			apiError(w, 403, "forbidden", "project lead required")
		case errors.Is(err, store.ErrConflict):
			apiError(w, 409, "conflict", "request key reused with different answer")
		case errors.Is(err, store.ErrAlreadyResolved):
			apiError(w, 409, "already_resolved", "ask already resolved")
		case errors.Is(err, store.ErrAlreadySuperseded):
			apiError(w, 409, "already_superseded", "ask is already superseded")
		case errors.Is(err, store.ErrAlreadyWithdrawn):
			apiError(w, 409, "already_withdrawn", "ask already withdrawn")
		case errors.Is(err, store.ErrStaleInboxRev):
			apiError(w, 409, "stale_rev", "inbox item revision changed")
		case errors.Is(err, store.ErrInvalidTransition):
			apiError(w, 409, "room_closed", "room is closed")
		default:
			spawnError(w, err)
		}
		return
	}
	status := 201
	if reused {
		status = 200
	}
	writeJSON(w, status, answer)
}
