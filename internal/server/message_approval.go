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
	message, err := s.Store.SetMessageApproval(r.Context(), r.PathValue("message"), userID(r), revoke)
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
