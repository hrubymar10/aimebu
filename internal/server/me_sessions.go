package server

import (
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/auth"
)

// POST /api/me/password {current_password, new_password}: the signed-in person changes their own password. A wrong current password is 403
// invalid_credentials and counts against the same throttle as a sign-in (429 with Retry-After when it is spent); a new password under the
// policy is 400 invalid_password. On success every other session of theirs is revoked and this one stays: {revoked_sessions: n}.
func (s *Server) changePassword(w http.ResponseWriter, r *http.Request) {
	var req struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	host := s.clientIP(r)
	revoked, err := s.Auth.ChangePassword(r.Context(), userID(r), auth.SessionIDFromContext(r.Context()), req.CurrentPassword, req.NewPassword, host)
	switch {
	case err == nil:
		// The change revoked every other session of the account, so their open event sockets close now, not at their next
		// session check.
		s.kickEventSockets(userID(r), auth.SessionIDFromContext(r.Context()), "")
		writeJSON(w, 200, map[string]any{"revoked_sessions": revoked})
	case errors.Is(err, auth.ErrRateLimited):
		user, _ := s.Store.UserByID(r.Context(), userID(r))
		seconds := int((s.Auth.LoginRetryAfter(user.Login, host) + time.Second - 1) / time.Second)
		if seconds < 1 {
			seconds = 1
		}
		w.Header().Set("Retry-After", strconv.Itoa(seconds))
		apiError(w, 429, "rate_limited", "rate limited")
	case errors.Is(err, auth.ErrInvalidCredentials):
		apiError(w, 403, "invalid_credentials", "the current password is wrong")
	case errors.Is(err, auth.ErrStaleCredential):
		apiError(w, 409, "stale_credential", "the password was changed elsewhere; sign in again")
	case errors.Is(err, auth.ErrWeakPassword):
		apiError(w, 400, "invalid_password", err.Error())
	default:
		fail(w, err)
	}
}

// GET /api/me/sessions: the signed-in person's active sessions, newest first. Each has an opaque id, never the token or its hash.
func (s *Server) listSessions(w http.ResponseWriter, r *http.Request) {
	list, err := s.Auth.Sessions(r.Context(), userID(r), auth.SessionIDFromContext(r.Context()))
	if err != nil {
		fail(w, err)
		return
	}
	out := make([]map[string]any, 0, len(list))
	for _, session := range list {
		out = append(out, map[string]any{"id": session.ID, "created_at": session.CreatedAt, "last_seen_at": session.LastSeen,
			"device": session.Device, "ip": session.IP, "current": session.Current})
	}
	writeJSON(w, 200, map[string]any{"sessions": out})
}

// DELETE /api/me/sessions/{id}: ends one of the person's other sessions (204). Another person's id and an unknown one are the same 404; the
// session the request is made from is a 400 (signing out is POST /api/logout).
func (s *Server) revokeSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == auth.SessionIDFromContext(r.Context()) {
		apiError(w, 400, "current_session", "this is the session you are using; sign out instead")
		return
	}
	if err := s.Auth.RevokeUserSession(r.Context(), userID(r), id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			apiError(w, 404, "not_found", "no such session")
			return
		}
		fail(w, err)
		return
	}
	s.kickEventSockets(userID(r), "", id)
	w.WriteHeader(204)
}

// POST /api/me/sessions/revoke-others: ends every session of the person but this one: {revoked: n}.
func (s *Server) revokeOtherSessions(w http.ResponseWriter, r *http.Request) {
	n, err := s.Auth.RevokeOtherSessions(r.Context(), userID(r), auth.SessionIDFromContext(r.Context()))
	if err != nil {
		fail(w, err)
		return
	}
	s.kickEventSockets(userID(r), auth.SessionIDFromContext(r.Context()), "")
	writeJSON(w, 200, map[string]any{"revoked": n})
}
