package providers

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

func keychainFake(t *testing.T, script string) (logPath string) {
	t.Helper()
	t.Setenv("AIMEBU_TESTENV", "")
	dir := t.TempDir()
	logPath = filepath.Join(dir, "calls.log")
	body := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"" + logPath + "\"\n" + script
	path := filepath.Join(dir, "security")
	if err := testenv.WriteExecutable(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	previous := claudeKeychainSecurity
	claudeKeychainSecurity = path
	t.Cleanup(func() {
		claudeKeychainSecurity = previous
		claudeKeychain = claudeKeychainState{}
	})
	return logPath
}

func keychainLog(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		t.Fatal(err)
	}
	return strings.Split(strings.TrimRight(string(data), "\n"), "\n")
}

// assertReadOnlyLookup checks that every logged run is a read-only
// find-generic-password of the Claude Code service: never a write subcommand,
// never an update flag.
func assertReadOnlyLookup(t *testing.T, calls []string) {
	t.Helper()
	for _, call := range calls {
		if !strings.HasPrefix(call, "find-generic-password ") {
			t.Fatalf("non-read invocation: %q", call)
		}
		if !strings.Contains(call, "-s Claude Code-credentials") || !strings.Contains(call, " -w") {
			t.Fatalf("lookup without the service or -w: %q", call)
		}
		for _, write := range []string{"add-generic-password", "delete-generic-password", "set-generic-password", " -U ", " -T "} {
			if strings.Contains(call, write) {
				t.Fatalf("write-shaped invocation: %q", call)
			}
		}
	}
}

func keychainFuture() int64 { return time.Now().Add(time.Hour).UnixMilli() }

// keychainFixture is a well-formed Keychain payload with made-up tokens.
func keychainFixture(expiresAt int64) string {
	return `{"claudeAiOauth":{"accessToken":"kc-access-secret","refreshToken":"kc-refresh-secret","expiresAt":` +
		strconv.Itoa(int(expiresAt)) + `,"subscriptionType":"pro"}}`
}

// The found path: the payload is parsed like a credentials file, only
// find-generic-password is ever run, and the cached login is reused without
// another run until it expires.
func TestClaudeKeychainLoginFound(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir())
	logPath := keychainFake(t, `printf '%s\n' '`+keychainFixture(keychainFuture())+`'`)

	missing := filepath.Join(t.TempDir(), "missing", ".credentials.json")
	login, err := ReadClaudeLogin(missing)
	if err != nil {
		t.Fatalf("ReadClaudeLogin error: %v", err)
	}
	if login.AccessToken != "kc-access-secret" || login.ExpiresAt == nil {
		t.Fatalf("login = %+v", login)
	}
	if again, err := ReadClaudeLogin(filepath.Join(t.TempDir(), "other", ".credentials.json")); err != nil || again.AccessToken != "kc-access-secret" {
		t.Fatalf("second read = %+v err=%v", again, err)
	}
	calls := keychainLog(t, logPath)
	if len(calls) != 1 {
		t.Fatalf("security runs = %v, want one cached read", calls)
	}
	assertReadOnlyLookup(t, calls)
}

// An account the account-state file names filters the lookup with -a; an item
// that does not match it is still found by the plain service lookup.
func TestClaudeKeychainLoginUsesAccountThenFallsBack(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir())
	account := `{"oauthAccount":{"emailAddress":"person@example.com","accountUuid":"uuid-1"}}`
	if err := os.WriteFile(filepath.Join(dir, ".claude.json"), []byte(account), 0o600); err != nil {
		t.Fatal(err)
	}
	logPath := keychainFake(t, `case " $* " in
  *" -a person@example.com "*) exit 44;;
esac
printf '%s\n' '`+keychainFixture(keychainFuture())+`'`)

	login, err := ReadClaudeLogin(filepath.Join(dir, "missing", ".credentials.json"))
	if err != nil {
		t.Fatalf("ReadClaudeLogin error: %v", err)
	}
	if login.AccessToken != "kc-access-secret" {
		t.Fatalf("login = %+v", login)
	}
	calls := keychainLog(t, logPath)
	if len(calls) != 2 {
		t.Fatalf("security runs = %v, want the -a lookup and the plain fallback", calls)
	}
	if !strings.Contains(calls[0], "-a person@example.com") {
		t.Fatalf("first lookup = %q", calls[0])
	}
	if strings.Contains(calls[1], "-a") {
		t.Fatalf("fallback lookup = %q", calls[1])
	}
	assertReadOnlyLookup(t, calls)
}

// A missing item is the ordinary no-login state, worded as before.
func TestClaudeKeychainLoginNotFound(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir())
	keychainFake(t, `exit 44`)

	_, err := ReadClaudeLogin(filepath.Join(t.TempDir(), "missing", ".credentials.json"))
	if err == nil || err.Error() != "Claude credentials not found. Run `claude` to authenticate." {
		t.Fatalf("error = %v", err)
	}
}

// A refused read is a clear state, and it is remembered: the poller neither
// prompts again on every interval nor backs off.
func TestClaudeKeychainLoginDenied(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir())
	logPath := keychainFake(t, `exit 45`)

	missing := filepath.Join(t.TempDir(), "missing", ".credentials.json")
	_, err := ReadClaudeLogin(missing)
	if err == nil || !strings.HasPrefix(err.Error(), "keychain: access denied") {
		t.Fatalf("error = %v", err)
	}
	_, err = ReadClaudeLogin(missing)
	if err == nil || !strings.HasPrefix(err.Error(), "keychain: access denied") {
		t.Fatalf("second error = %v", err)
	}
	if calls := keychainLog(t, logPath); len(calls) != 1 {
		t.Fatalf("security runs = %v, want the refusal remembered", calls)
	}
}

// A payload that is not the credentials JSON fails the same way a broken file
// does.
func TestClaudeKeychainLoginMalformed(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir())
	keychainFake(t, `printf '%s\n' 'not json'`)

	_, err := ReadClaudeLogin(filepath.Join(t.TempDir(), "missing", ".credentials.json"))
	if err == nil || err.Error() != "Claude credentials could not be decoded." {
		t.Fatalf("error = %v", err)
	}
}

// A credentials file that exists wins: the Keychain is not consulted.
func TestClaudeFileWinsOverKeychain(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("HOME", home)
	t.Setenv("PATH", t.TempDir())
	logPath := keychainFake(t, `exit 1`)
	path := writeClaudeAuthFixture(t, home, `{"claudeAiOauth":{"accessToken":"file-secret","expiresAt":`+strconv.Itoa(int(keychainFuture()))+`}}`)

	login, err := ReadClaudeLogin(path)
	if err != nil {
		t.Fatalf("ReadClaudeLogin error: %v", err)
	}
	if login.AccessToken != "file-secret" {
		t.Fatalf("login = %+v", login)
	}
	if calls := keychainLog(t, logPath); len(calls) != 0 {
		t.Fatalf("security runs = %v, want none", calls)
	}
}

// With the fallback disabled (off darwin, or under testenv) the behaviour is
// the old one, and no binary is run.
func TestClaudeKeychainDisabled(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir())
	logPath := keychainFake(t, `exit 0`)
	t.Setenv("AIMEBU_TESTENV", "1")

	_, err := ReadClaudeLogin(filepath.Join(t.TempDir(), "missing", ".credentials.json"))
	if err == nil || err.Error() != "Claude credentials not found. Run `claude` to authenticate." {
		t.Fatalf("error = %v", err)
	}
	if calls := keychainLog(t, logPath); len(calls) != 0 {
		t.Fatalf("security runs = %v, want none", calls)
	}
}

// A Keychain-sourced login the usage endpoint rejects expires the cache, so
// the next fetch reads the item again: Claude Code may have rotated or
// replaced it.
func TestClaudeKeychainRejectedFetchRereadsItem(t *testing.T) {
	resetClaudeCodeVersionCache(t)
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("HOME", home)
	t.Setenv("PATH", t.TempDir())
	logPath := keychainFake(t, `printf '%s\n' '`+keychainFixture(keychainFuture())+`'`)
	status := http.StatusUnauthorized
	withHTTPTransport(t, func(req *http.Request) (*http.Response, error) {
		return httpJSON(status, `{"error":"expired-secret"}`), nil
	})
	if _, err := NewClaudeCodeProvider().Fetch(context.Background(), NewStore(t.TempDir())); err != nil {
		t.Fatalf("Fetch error: %v", err)
	}
	status = http.StatusOK
	withHTTPTransport(t, func(req *http.Request) (*http.Response, error) {
		return httpJSON(http.StatusOK, `{"five_hour":{"utilization":25,"resets_at":"2030-01-01T00:00:00Z"}}`), nil
	})
	snap, err := NewClaudeCodeProvider().Fetch(context.Background(), NewStore(t.TempDir()))
	if err != nil {
		t.Fatalf("second Fetch error: %v", err)
	}
	if snap.Status != StatusOK {
		t.Fatalf("second status = %s", snap.Status)
	}
	calls := keychainLog(t, logPath)
	if len(calls) != 2 {
		t.Fatalf("security runs = %v, want a reread after the rejection", calls)
	}
	assertReadOnlyLookup(t, calls)
}

// The secret never reaches error text or the snapshot.
func TestClaudeKeychainFetchErrorRedactsSecrets(t *testing.T) {
	resetClaudeCodeVersionCache(t)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir())
	keychainFake(t, `printf '%s\n' '`+keychainFixture(keychainFuture())+`'`)
	withHTTPTransport(t, func(req *http.Request) (*http.Response, error) {
		return httpJSON(http.StatusInternalServerError, `{"message":"raw-live-value"}`), nil
	})
	_, err := NewClaudeCodeProvider().Fetch(context.Background(), NewStore(t.TempDir()))
	var wrapped *SnapshotError
	if !errors.As(err, &wrapped) || wrapped.Snapshot.Status != StatusFetchError {
		t.Fatalf("Fetch error = %v", err)
	}
	assertNotContains(t, jsonString(t, wrapped.Snapshot), "kc-access-secret", "kc-refresh-secret", "raw-live-value")
	assertNotContains(t, err.Error(), "kc-access-secret", "kc-refresh-secret", "raw-live-value")
}
