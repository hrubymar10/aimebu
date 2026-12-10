package auth

import (
	"context"
	"errors"
	"strings"

	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// Client is what a request says about where it came from, kept on the session it opens so the person can tell their sessions apart.
type Client struct {
	RemoteIP  string
	UserAgent string
}

type clientContextKey struct{}

// ContextWithClient carries the sign-in request's client to StartSession.
func ContextWithClient(ctx context.Context, client Client) context.Context {
	if len(client.UserAgent) > maxUserAgentBytes {
		client.UserAgent = client.UserAgent[:maxUserAgentBytes]
	}
	return context.WithValue(ctx, clientContextKey{}, client)
}

// ClientFromContext is the client ContextWithClient carried, or the zero value.
func ClientFromContext(ctx context.Context) Client {
	client, _ := ctx.Value(clientContextKey{}).(Client)
	return client
}

const maxUserAgentBytes = 512

type sessionIDKey struct{}

// SessionIDFromContext is the id of the session that authenticated the request (the row id, never the token).
func SessionIDFromContext(ctx context.Context) string {
	id, _ := ctx.Value(sessionIDKey{}).(string)
	return id
}

// MinPasswordLength is the shortest password setup, invitations, resets and a password change accept.
const MinPasswordLength = 12

// ErrWeakPassword: the new password does not meet the policy.
var ErrWeakPassword = errors.New("the password must have at least 12 characters")

// SessionInfo is one active session as the person sees it. ID is opaque.
type SessionInfo struct {
	ID        string
	CreatedAt string
	LastSeen  string
	Device    string
	IP        string
	Current   bool
}

// Sessions lists the user's active sessions, newest first, marking currentID. A session past its absolute lifetime is not active.
func (service *Service) Sessions(ctx context.Context, userID, currentID string) ([]SessionInfo, error) {
	now := service.Now().UTC()
	rows, err := service.Store.ListAuthSessions(ctx, userID, now.Format(sessionTimeFormat))
	if err != nil {
		return nil, err
	}
	out := []SessionInfo{}
	for _, row := range rows {
		if service.MaxSessionAge > 0 {
			created, ok := service.sessionCreated(row)
			if !ok || !created.Add(service.MaxSessionAge).After(now) {
				continue
			}
		}
		seen := row.LastSeenAt
		if seen == "" {
			seen = row.CreatedAt
		}
		out = append(out, SessionInfo{ID: row.ID, CreatedAt: row.CreatedAt, LastSeen: seen,
			Device: SummarizeUserAgent(row.UserAgent), IP: row.RemoteIP, Current: row.ID == currentID})
	}
	return out, nil
}

// RevokeUserSession ends one of the user's other sessions. An id that is not theirs is store's sql.ErrNoRows.
func (service *Service) RevokeUserSession(ctx context.Context, userID, sessionID string) error {
	return service.Store.RevokeUserSession(ctx, userID, sessionID)
}

// RevokeOtherSessions ends every session of the user but currentID and returns how many.
func (service *Service) RevokeOtherSessions(ctx context.Context, userID, currentID string) (int, error) {
	return service.Store.RevokeOtherAuthSessions(ctx, userID, currentID)
}

// ChangePassword checks the current password under the sign-in throttle (the same login and client keys, so guessing it through a session
// costs what guessing it at the sign-in does), sets the new one and revokes the user's other sessions, keeping currentID. It returns how
// many sessions it revoked. ErrInvalidCredentials is a wrong current password, ErrRateLimited a throttled attempt, ErrWeakPassword a new
// password under the policy.
func (service *Service) ChangePassword(ctx context.Context, userID, currentID, current, next, remoteIP string) (int, error) {
	user, err := service.Store.UserByID(ctx, userID)
	if err != nil {
		return 0, err
	}
	key := strings.ToLower(strings.TrimSpace(user.Login))
	now := service.Now().UTC()
	if !service.Throttle.reserve(key, remoteIP, now) {
		return 0, ErrRateLimited
	}
	defer service.Throttle.release(key, remoteIP)
	if current == "" {
		service.Throttle.fail(key, remoteIP, service.Now().UTC())
		return 0, ErrInvalidCredentials
	}
	if len(next) < MinPasswordLength {
		return 0, ErrWeakPassword
	}
	maxIterations, err := service.Store.MaxPasswordIterations(ctx)
	if err != nil {
		return 0, err
	}
	if maxIterations < service.Policy.Iterations {
		maxIterations = service.Policy.Iterations
	}
	if maxIterations > 10_000_000 {
		maxIterations = 10_000_000
	}
	stored, err := service.Store.UserByLogin(ctx, user.Login)
	if err != nil {
		return 0, err
	}
	matched, _, err := verifyPasswordAtCost(current, stored.PWHash, stored.PWParams, service.Policy, maxIterations)
	if err != nil || !matched || stored.DisabledAt.Valid {
		service.Throttle.fail(key, remoteIP, service.Now().UTC())
		return 0, ErrInvalidCredentials
	}
	service.Throttle.reset(key, remoteIP)
	hash, params, err := HashPassword(next, service.Policy)
	if err != nil {
		return 0, err
	}
	revoked, err := service.Store.ChangeUserPassword(ctx, userID, currentID, stored.PWHash, hash, params)
	if errors.Is(err, store.ErrStaleCredential) {
		return 0, ErrStaleCredential
	}
	return revoked, err
}

// CheckCurrentPassword verifies one password against the account's stored
// hash, with the same throttle a sign-in and a password change answer to:
// ErrRateLimited when the retries are spent, ErrInvalidCredentials when it
// is wrong. A dangerous save (the config file's security-sensitive keys)
// asks for the password again, and this is the check it gets.
func (service *Service) CheckCurrentPassword(ctx context.Context, userID, current, remoteIP string) error {
	user, err := service.Store.UserByID(ctx, userID)
	if err != nil {
		return err
	}
	key := strings.ToLower(strings.TrimSpace(user.Login))
	now := service.Now().UTC()
	if !service.Throttle.reserve(key, remoteIP, now) {
		return ErrRateLimited
	}
	defer service.Throttle.release(key, remoteIP)
	if current == "" {
		service.Throttle.fail(key, remoteIP, service.Now().UTC())
		return ErrInvalidCredentials
	}
	maxIterations, err := service.Store.MaxPasswordIterations(ctx)
	if err != nil {
		return err
	}
	if maxIterations < service.Policy.Iterations {
		maxIterations = service.Policy.Iterations
	}
	if maxIterations > 10_000_000 {
		maxIterations = 10_000_000
	}
	stored, err := service.Store.UserByLogin(ctx, user.Login)
	if err != nil {
		return err
	}
	matched, _, err := verifyPasswordAtCost(current, stored.PWHash, stored.PWParams, service.Policy, maxIterations)
	if err != nil || !matched || stored.DisabledAt.Valid {
		service.Throttle.fail(key, remoteIP, service.Now().UTC())
		return ErrInvalidCredentials
	}
	service.Throttle.reset(key, remoteIP)
	return nil
}

// SummarizeUserAgent reduces a User-Agent header to "Browser on System" ("Chrome on macOS"), or "Unknown device" when it says nothing usable.
// It looks only for the common names, in the order that tells browsers apart (Edge and Opera carry Chrome's name, Chrome carries Safari's).
func SummarizeUserAgent(agent string) string {
	if strings.TrimSpace(agent) == "" {
		return "Unknown device"
	}
	browser := ""
	for _, candidate := range []struct{ token, name string }{
		{"Edg/", "Edge"}, {"EdgA/", "Edge"}, {"OPR/", "Opera"}, {"Firefox/", "Firefox"}, {"FxiOS/", "Firefox"}, {"CriOS/", "Chrome"},
		{"Chrome/", "Chrome"}, {"Safari/", "Safari"}, {"curl/", "curl"},
	} {
		if strings.Contains(agent, candidate.token) {
			browser = candidate.name
			break
		}
	}
	system := ""
	for _, candidate := range []struct{ token, name string }{
		{"Android", "Android"}, {"iPhone", "iOS"}, {"iPad", "iPadOS"}, {"Windows", "Windows"}, {"Mac OS X", "macOS"}, {"Macintosh", "macOS"},
		{"CrOS", "ChromeOS"}, {"Linux", "Linux"},
	} {
		if strings.Contains(agent, candidate.token) {
			system = candidate.name
			break
		}
	}
	switch {
	case browser != "" && system != "":
		return browser + " on " + system
	case browser != "":
		return browser
	case system != "":
		return "Browser on " + system
	}
	return "Unknown device"
}
