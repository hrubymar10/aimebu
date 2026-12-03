package server

import (
	"database/sql"
	"errors"
	"net/http"
	"strings"

	"github.com/hrubymar10/aimebu/v2/internal/store"
)

func (s *Server) messageApproval(w http.ResponseWriter, r *http.Request) {
	revoke := strings.HasSuffix(r.URL.Path, "/revoke-approval")
	message, err := s.Store.MessageByID(r.Context(), r.PathValue("message"))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			apiError(w, 404, "not_found", "message not found")
		} else {
			fail(w, err)
		}
		return
	}
	// Granting or revoking writes into the message's room, so the route asks the same access its sibling reactions route does (server.go):
	// read for the room, then write — a project owner or operator, the agent-chat rule for a chat between agents — for EVERY actor, the
	// author included. A person the project dropped or demoted keeps a working login and must not keep a working approval grant on an old
	// message; the store's author and owner rules below still decide who may grant (the author) and who may revoke (the author or a
	// project owner).
	room, ok := s.roomAccess(w, r, message.RoomID)
	if !ok {
		return
	}
	if !s.roomWriteAccess(w, r, room) {
		return
	}
	message, err = s.Store.SetMessageApproval(r.Context(), r.PathValue("message"), userID(r), revoke)
	if err != nil {
		switch {
		case errors.Is(err, sql.ErrNoRows):
			apiError(w, 404, "not_found", "message not found")
		case errors.Is(err, store.ErrForbidden):
			apiError(w, 403, "forbidden", "only the message author may grant standing approval; the author or a project owner may revoke it")
		case errors.Is(err, store.ErrInvalidTransition):
			apiError(w, 409, "approval_state", "the standing approval is already revoked or was never granted; post a new message to renew it")
		default:
			fail(w, err)
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"message_id": message.ID, "approval_scope": message.ApprovalScope,
		"approval_revoked_at": message.ApprovalRevokedAt})
}
