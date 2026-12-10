package providers

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/goccy/go-json"
)

// Claude Code on macOS can keep its OAuth login in the login Keychain instead
// of .credentials.json: a generic password with the service name below, holding
// the same JSON shape as the file. When the live credentials file is absent,
// the usage fetch may read that item read-only so a Keychain-native install
// still shows usage. The Keychain is never written and a Keychain-sourced login
// is never refreshed here: Claude Code refreshes it itself.
const claudeKeychainService = "Claude Code-credentials"

// claudeKeychainSecurity is the security(1) binary the read-only lookup runs.
// It is empty off darwin, where no lookup ever runs; tests point it at a fake.
var claudeKeychainSecurity = keychainSecurityDefault()

func keychainSecurityDefault() string {
	if runtime.GOOS != "darwin" {
		return ""
	}
	return "/usr/bin/security"
}

// claudeKeychainEnabled says whether the fallback may run: darwin only, and
// never under testenv (testenv.Main sets AIMEBU_TESTENV=1, which every test
// binary inherits, so no test touches the real Keychain; a test that wants the
// path re-enables it and points claudeKeychainSecurity at a fake).
func claudeKeychainEnabled() bool {
	return claudeKeychainSecurity != "" && os.Getenv("AIMEBU_TESTENV") != "1"
}

// Exit codes of /usr/bin/security for the outcomes that matter here: 44 is a
// missing item, 45 a read the person or the item's ACL refused, 51 a read that
// could not even ask. Anything else behaves like a missing item: the fallback
// is best effort and never masks the no-login state.
const (
	securityExitNotFound = 44
	securityExitDenied   = 45
	securityExitNoDialog = 51
	// keychainReadTimeout bounds one lookup. The first read may wait for the
	// person to answer macOS's access prompt; past the budget the read counts
	// as refused, so an unanswered prompt cannot hang the poller for ever.
	keychainReadTimeout = 2 * time.Minute
)

// keychainOutcome classifies one lookup for the loader.
type keychainOutcome int

const (
	keychainOK keychainOutcome = iota
	keychainDenied
	keychainMissing
	keychainInvalid
)

// errKeychainDeniedText is the profile state a refused Keychain read shows: it
// names the cause and the way out, and never the secret.
const errKeychainDeniedText = "keychain: access denied. macOS refused reading the Claude Code-credentials item; allow it once (Always Allow on the prompt, or in Keychain Access), then restart the server."

var (
	errKeychainNotFound = errors.New("usages/providers: keychain item not found")
	errKeychainDenied   = errors.New("usages/providers: keychain item refused")
	errKeychainInvalid  = errors.New("usages/providers: keychain item could not be decoded")
)

// claudeKeychainState caches the login read from the Keychain, so the poller
// reads the item once when the profile is first shown instead of asking (and
// possibly prompting) on every fetch, and remembers a refused read so a Deny
// never turns into a prompt on every interval. Claude Code rotates its own
// token inside the item, so an expired or rejected cached login is read again.
type claudeKeychainState struct {
	mu     sync.Mutex
	data   []byte // the last payload read; nil until one succeeds
	denied bool   // a read was refused or left unanswered: ask again only after a restart
}

var claudeKeychain claudeKeychainState

// ExpireClaudeKeychainLogin drops the cached Keychain login so the next fetch
// reads the item again. It never touches the Keychain itself.
func ExpireClaudeKeychainLogin() {
	claudeKeychain.mu.Lock()
	claudeKeychain.data = nil
	claudeKeychain.mu.Unlock()
}

// login returns the Keychain payload, or the outcome of trying to read it.
func (k *claudeKeychainState) login() ([]byte, keychainOutcome) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.data != nil && !keychainDataExpired(k.data) {
		return k.data, keychainOK
	}
	if k.data == nil && k.denied {
		return nil, keychainDenied
	}
	data, outcome := k.lookup()
	if k.data != nil {
		// A re-read of an expired cached login: a refusal is remembered, but
		// the cached copy is still what the profile has, and the fetch reports
		// its expiry rather than a denial it did not meet.
		if outcome == keychainDenied {
			k.denied = true
		} else if outcome == keychainOK {
			k.data = data
		}
		return k.data, keychainOK
	}
	switch outcome {
	case keychainOK:
		k.data = data
	case keychainDenied:
		k.denied = true
	}
	return data, outcome
}

// lookup runs one read-only lookup (with the account filter, then plain) and
// classifies the result.
func (k *claudeKeychainState) lookup() ([]byte, keychainOutcome) {
	account := claudeKeychainAccount()
	data, err := runClaudeKeychainLookup(account)
	if errors.Is(err, errKeychainNotFound) && account != "" {
		// The item may be stored under a different account attribute than the
		// account-state file names: fall back to the plain service lookup.
		data, err = runClaudeKeychainLookup("")
	}
	switch {
	case err == nil:
		return data, keychainOK
	case errors.Is(err, errKeychainDenied):
		return nil, keychainDenied
	case errors.Is(err, errKeychainInvalid):
		return nil, keychainInvalid
	default:
		return nil, keychainMissing
	}
}

// runClaudeKeychainLookup runs `security find-generic-password -s <service>
// [-a <account>] -w` and parses the payload. Only find-generic-password is
// ever run: nothing here writes the Keychain. The command's output and stderr
// are never logged or echoed: the payload is parsed or dropped.
func runClaudeKeychainLookup(account string) ([]byte, error) {
	args := []string{"find-generic-password", "-s", claudeKeychainService}
	if account != "" {
		args = append(args, "-a", account)
	}
	args = append(args, "-w")
	ctx, cancel := context.WithTimeout(context.Background(), keychainReadTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, claudeKeychainSecurity, args...).Output()
	if err != nil {
		if ctx.Err() != nil {
			return nil, errKeychainDenied
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			switch exit.ExitCode() {
			case securityExitNotFound:
				return nil, errKeychainNotFound
			case securityExitDenied, securityExitNoDialog:
				return nil, errKeychainDenied
			}
		}
		return nil, errKeychainNotFound
	}
	data := strings.TrimRight(string(out), "\r\n")
	if _, _, parseErr := parseClaudeAuthData([]byte(data)); parseErr != nil {
		return nil, errKeychainInvalid
	}
	return []byte(data), nil
}

// keychainDataExpired says whether a cached payload is past its own expiry (or
// unreadable, which is as good as none), so the item is read again.
func keychainDataExpired(data []byte) bool {
	creds, _, err := parseClaudeAuthData(data)
	if err != nil {
		return true
	}
	return creds.ExpiresAt != nil && !creds.ExpiresAt.After(time.Now())
}

// claudeKeychainAccount names the account the live Claude profile maps to, read
// from the account-state file (.claude.json beside the credentials: inside
// CLAUDE_CONFIG_DIR when that variable is set, else the home directory, the
// same rule the usages package uses). Empty when the file is missing or names
// no account.
func claudeKeychainAccount() string {
	var path string
	if dir := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR")); dir != "" {
		path = filepath.Join(dir, ".claude.json")
	} else if home, err := os.UserHomeDir(); err == nil {
		path = filepath.Join(home, ".claude.json")
	} else {
		return ""
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var raw struct {
		OAuthAccount struct {
			EmailAddress string `json:"emailAddress"`
			AccountUUID  string `json:"accountUuid"`
		} `json:"oauthAccount"`
	}
	if json.Unmarshal(data, &raw) != nil {
		return ""
	}
	return firstNonEmpty(strings.TrimSpace(raw.OAuthAccount.EmailAddress), strings.TrimSpace(raw.OAuthAccount.AccountUUID))
}

// ClaudeKeychainAccountIdentity names the account the Keychain-native Claude
// login belongs to, as the account-state file records it: the e-mail address,
// else the account UUID. It reads only that file, never the Keychain, so a
// caller that must tell the Keychain login's account from a stored profile's
// needs no extra Keychain read — and raises no prompt. "" when the file is
// missing or names no account: the caller then cannot tell which account the
// Keychain login is.
func ClaudeKeychainAccountIdentity() string {
	return claudeKeychainAccount()
}
