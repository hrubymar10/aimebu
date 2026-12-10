package providers

import (
	"net/http"
	"strings"
	"time"
)

// Login is the part of a live harness login that usage polling needs to decide
// whether to call the usage endpoint at all. It carries the access token so a
// caller can redact it from error text; never persist or log it.
type Login struct {
	AccessToken string
	// StableAccountID is an account claim, never an access or refresh token.
	// It is empty when the credential does not expose a durable identity.
	StableAccountID string
	// ExpiresAt is when the access token stops working, when the credentials
	// say so (Claude: expiresAt; Codex: the access token's JWT exp claim).
	ExpiresAt *time.Time
}

// ReadClaudeLogin reads a Claude Code .credentials.json without modifying it.
// The returned error text is safe to show: it never contains credential
// content.
func ReadClaudeLogin(path string) (Login, error) {
	creds, _, err := loadClaudeAuth(path)
	if err != nil {
		return Login{}, err
	}
	return Login{AccessToken: creds.AccessToken, ExpiresAt: creds.ExpiresAt}, nil
}

// ReadClaudeLoginSourced is ReadClaudeLogin plus where the login came from:
// "keychain" when the macOS Keychain fallback supplied it (or refused it),
// "file" when the credentials file did, and "" when neither applies (off
// darwin, or under testenv). The source is display state: the token itself is
// never carried anywhere by it.
func ReadClaudeLoginSourced(path string) (login Login, source string, err error) {
	creds, _, err, keychain := loadClaudeAuthTracked(path)
	if keychain {
		source = "keychain"
	} else {
		source = "file"
	}
	if err != nil {
		return Login{}, source, err
	}
	return Login{AccessToken: creds.AccessToken, ExpiresAt: creds.ExpiresAt}, source, nil
}

// ReadCodexLogin reads a Codex auth.json without modifying it. The returned
// error text is safe to show: it never contains credential content.
func ReadCodexLogin(path string) (Login, error) {
	creds, _, err := loadCodexAuth(path)
	if err != nil {
		return Login{}, err
	}
	login := Login{AccessToken: creds.AccessToken, StableAccountID: codexStableAccountID(creds)}
	if exp, ok := codexJWTClaims(creds.AccessToken)["exp"].(float64); ok && exp > 0 {
		t := time.Unix(int64(exp), 0).UTC()
		login.ExpiresAt = &t
	}
	return login, nil
}

// ParseClaudeLogin reads the same facts from credentials bytes the caller
// already read (a stored switcher profile, read under the switcher lock).
func ParseClaudeLogin(data []byte) (Login, error) {
	creds, _, err := parseClaudeAuthData(data)
	if err != nil {
		return Login{}, err
	}
	return Login{AccessToken: creds.AccessToken, ExpiresAt: creds.ExpiresAt}, nil
}

// ParseCodexLogin is ParseClaudeLogin for a Codex auth.json.
func ParseCodexLogin(data []byte) (Login, error) {
	creds, _, err := parseCodexAuthData(data)
	if err != nil {
		return Login{}, err
	}
	login := Login{AccessToken: creds.AccessToken, StableAccountID: codexStableAccountID(creds)}
	if exp, ok := codexJWTClaims(creds.AccessToken)["exp"].(float64); ok && exp > 0 {
		t := time.Unix(int64(exp), 0).UTC()
		login.ExpiresAt = &t
	}
	return login, nil
}

func codexStableAccountID(creds codexCredentials) string {
	if accountID := codexAccountIDFromJWT(creds.IDToken); accountID != "" {
		return accountID
	}
	if subject, ok := codexJWTClaims(creds.IDToken)["sub"].(string); ok {
		if subject = strings.TrimSpace(subject); subject != "" {
			return subject
		}
	}
	return creds.FileAccountID
}

// NewUsageHTTPClient returns an HTTP client for usage endpoints that strips
// credential headers from cross-origin redirects.
func NewUsageHTTPClient(timeout time.Duration) *http.Client {
	client := newUsageHTTPClient()
	client.Timeout = timeout
	return client
}
