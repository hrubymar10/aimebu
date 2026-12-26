// Package appconfig resolves aimebu's settings from one place: the
// environment first, then <config root>/config.toml, then the built-in
// default (env > file > default). Every setting that used to be read with a
// direct os.Getenv call is registered here; the source-guard test
// (TestNoDirectEnvReads) fails when a covered variable is read any other way.
//
// The server, the detached supervisor and the CLI are the same aimebu binary:
// each calls Load at startup (a missing file is fine; a malformed one refuses
// to start with the file, line and key named), and the accessors then answer
// for every reader.
package appconfig

import (
	"errors"
	"os"
	"path/filepath"
	"sync"

	"github.com/hrubymar10/aimebu/v2/internal/configroot"
)

// Source says where a setting's effective value came from.
type Source int

const (
	SourceDefault Source = iota
	SourceFile
	SourceEnv
)

func (s Source) String() string {
	switch s {
	case SourceEnv:
		return "env"
	case SourceFile:
		return "file"
	default:
		return "default"
	}
}

// Kind is the TOML type of a setting's file value.
type Kind int

const (
	KindString Kind = iota
	KindBool
	KindInt
	KindFloat
	KindDuration
)

func (k Kind) String() string {
	switch k {
	case KindBool:
		return "bool"
	case KindInt:
		return "integer"
	case KindFloat:
		return "float"
	case KindDuration:
		return "duration"
	default:
		return "string"
	}
}

// Setting is one registered setting: its variable, its file key, its type,
// its documented default and the flags the doctor, the help and the Settings
// page need.
type Setting struct {
	Env   string // the AIMEBU_* variable name
	Table string // the TOML table, without brackets
	Key   string // the TOML key inside the table
	Kind  Kind
	// Default is the documented built-in default, for display and for
	// `config init`. An empty Default means the value is decided downstream
	// when unset (for example the Sentry defaults in internal/telemetry), and
	// the accessors then answer "" exactly like an unset variable did before.
	Default string
	// Secret marks a value that must not be displayed unmasked and that the
	// config file may hold only when the file is mode 0600.
	Secret bool
	// Sensitive marks a key whose save on the Settings page needs the owner's
	// password re-entered.
	Sensitive bool
	// Restart marks a setting a running server reads only at startup.
	Restart bool
	// Doc is the one-line documentation shown by `config init`, the doctor
	// and the Settings page.
	Doc string
	// boolRule says how a bool's environment value parses: "eq1" means only
	// "1" enables, "ne0" means anything but "0" enables, "present" means any
	// non-empty value enables. The file value is a TOML bool either way.
	boolRule string
}

// Table order for the generated file, the Settings page and the doctor.
var tableOrder = []string{"server", "tls", "telemetry", "update", "supervisor", "debug", "tokens", "client"}

var registry = []Setting{
	{Env: "AIMEBU_BIND", Table: "server", Key: "bind", Kind: KindString, Default: "127.0.0.1", Sensitive: true, Restart: true,
		Doc: "Server bind address (default 127.0.0.1)"},
	{Env: "AIMEBU_PORT", Table: "server", Key: "port", Kind: KindInt, Default: "9997", Restart: true,
		Doc: "Server listen port (default 9997)"},
	{Env: "AIMEBU_ALLOW", Table: "server", Key: "allow", Kind: KindString, Sensitive: true, Restart: true,
		Doc: "Comma-separated IPs/CIDRs allowed to connect"},
	{Env: "AIMEBU_TRUSTED_PROXIES", Table: "server", Key: "trusted_proxies", Kind: KindString, Sensitive: true, Restart: true,
		Doc: "Comma-separated proxy IPs/CIDRs whose X-Forwarded-For separates clients for login throttling only"},
	{Env: "AIMEBU_ALLOWED_HOSTS", Table: "server", Key: "allowed_hosts", Kind: KindString, Sensitive: true, Restart: true,
		Doc: "Comma-separated host names (besides localhost, IP addresses and the public URL's host) that sign-in, setup, invite and pairing answer to"},
	{Env: "AIMEBU_PUBLIC_URL", Table: "server", Key: "public_url", Kind: KindString, Restart: true,
		Doc: "HTTP(S) origin the server advertises when it sits behind a proxy"},
	{Env: "AIMEBU_OWNER_LOGIN", Table: "server", Key: "owner_login", Kind: KindString, Restart: true,
		Doc: "Bootstrap the owner account's login on first start (the password stays environment-only: the server clears it after reading it, and a file would keep it at rest)"},
	{Env: "AIMEBU_EMBEDDED_SUPERVISOR", Table: "server", Key: "embedded_supervisor", Kind: KindBool, Default: "true", boolRule: "ne0", Restart: true,
		Doc: "Unset or set to anything but 0 to run the local supervisor; set 0 to run without it (the host machine's Disabled setting also stops it)"},
	{Env: "AIMEBU_FORCE_ENABLE_REMOTE_MACHINES", Table: "server", Key: "force_enable_remote_machines", Kind: KindBool, Default: "false", boolRule: "eq1", Sensitive: true, Restart: true,
		Doc: "Set 1 to force-enable remote machines, which v2.0 disables (they are experimental and return in v2.1)"},
	{Env: "AIMEBU_ALLOW_NATIVE", Table: "server", Key: "allow_native", Kind: KindBool, Default: "false", boolRule: "eq1", Sensitive: true, Restart: true,
		Doc: "Set 1 when migrating a database to enable host-native launchers; has no effect afterwards"},
	{Env: "AIMEBU_USAGES", Table: "server", Key: "usages", Kind: KindBool, Default: "true", boolRule: "ne0", Restart: true,
		Doc: "Unset or set to anything but 0 to enable credential reads and provider usage requests; set 0 to disable them"},
	{Env: "AIMEBU_EFFORT", Table: "server", Key: "effort_enabled", Kind: KindBool, Default: "false", boolRule: "eq1",
		Doc: "Set 1 to pass an agent's reasoning effort preference to its harness; off (the v2.0 default) hides effort controls and launches every turn with the harness default"},
	{Env: "AIMEBU_DEBUG_PPROF", Table: "server", Key: "debug_pprof", Kind: KindBool, Default: "false", boolRule: "eq1", Sensitive: true, Restart: true,
		Doc: "Serve owner and admin profiling endpoints under /api/debug/pprof/ when set 1"},
	{Env: "AIMEBU_DB_CHECK_INTERVAL", Table: "server", Key: "db_check_interval", Kind: KindDuration, Default: "1h", Restart: true,
		Doc: "How often the server runs PRAGMA quick_check on its database (a Go duration such as 1h; 0 disables it)"},
	{Env: "AIMEBU_COMPACTION_LOOP_LIMIT", Table: "server", Key: "compaction_loop_limit", Kind: KindInt, Default: "3", Restart: true,
		Doc: "Automatic compactions without progress that pause an agent as a compaction loop (default 3)"},
	{Env: "AIMEBU_COMPACTION_LOOP_WINDOW_MINUTES", Table: "server", Key: "compaction_loop_window_minutes", Kind: KindInt, Default: "10", Restart: true,
		Doc: "Minutes the compaction-loop guard counts automatic compactions over (default 10)"},

	{Env: "AIMEBU_TLS_CERT", Table: "tls", Key: "cert", Kind: KindString, Sensitive: true, Restart: true,
		Doc: "TLS certificate PEM path; set with key for HTTPS"},
	{Env: "AIMEBU_TLS_KEY", Table: "tls", Key: "key", Kind: KindString, Secret: true, Sensitive: true, Restart: true,
		Doc: "TLS private key PEM path; set with cert for HTTPS"},
	{Env: "AIMEBU_TLS_PORT", Table: "tls", Key: "port", Kind: KindInt, Default: "9996", Sensitive: true, Restart: true,
		Doc: "HTTPS listen port when TLS is configured (default 9996)"},

	{Env: "AIMEBU_SENTRY_DSN", Table: "telemetry", Key: "sentry_dsn", Kind: KindString, Secret: true, Restart: true,
		Doc: "Sentry DSN for error and performance reports; \"off\" or empty disables. See docs/telemetry.md"},
	{Env: "AIMEBU_SENTRY_ENV", Table: "telemetry", Key: "sentry_env", Kind: KindString, Restart: true,
		Doc: "Sentry environment name"},
	{Env: "AIMEBU_SENTRY_TRACES_SAMPLE_RATE", Table: "telemetry", Key: "sentry_traces_sample_rate", Kind: KindFloat,
		Doc: "Share of requests and page loads traced, 0 to 1"},

	{Env: "AIMEBU_UPDATE_CHANNEL", Table: "update", Key: "channel", Kind: KindString,
		Doc: "Release channel the wrapper and the server's update check follow: stable, prerelease, edge or edge:<branch>"},
	{Env: "AIMEBU_UPDATE_CHECK", Table: "update", Key: "check", Kind: KindString,
		Doc: "Wrapper update check: 0 turns it and the server's own check off, apply updates without asking"},
	{Env: "AIMEBU_UPDATE_REMOTE", Table: "update", Key: "remote", Kind: KindString, Default: "origin",
		Doc: "Git remote the update checks follow (default origin)"},

	{Env: "AIMEBU_STUCK_MINUTES", Table: "supervisor", Key: "stuck_minutes", Kind: KindInt, Default: "10",
		Doc: "Minutes of silence (1-1440, default 10) before a running turn counts as stuck"},
	{Env: "AIMEBU_TURN_IDLE", Table: "supervisor", Key: "turn_idle", Kind: KindDuration,
		Doc: "Silence with no tool running before a turn counts as stuck (a Go duration such as 30m; 0 disables)"},
	{Env: "AIMEBU_TURN_MAX", Table: "supervisor", Key: "turn_max", Kind: KindDuration,
		Doc: "The wall-clock cap for one turn, tools included (a Go duration such as 90m; 0 disables)"},
	{Env: "AIMEBU_TURN_ACK", Table: "supervisor", Key: "turn_ack", Kind: KindDuration,
		Doc: "How long a warm harness may take to acknowledge that it read the turn's prompt (default 90s; 0 disables)"},
	{Env: "AIMEBU_TURN_FIRST_EVENT", Table: "supervisor", Key: "turn_first_event", Kind: KindDuration,
		Doc: "How long a cold harness may take to emit its first event before the start fails (default 3m; 0 disables)"},
	{Env: "AIMEBU_WARM_IDLE", Table: "supervisor", Key: "warm_idle", Kind: KindDuration,
		Doc: "How long a warm agent's harness process stays up after a turn (a Go duration such as 10m; 0 is off)"},
	{Env: "AIMEBU_WARM_MAX_LIFETIME", Table: "supervisor", Key: "warm_max_lifetime", Kind: KindDuration,
		Doc: "Ends a warm process that old at the end of its turn (a Go duration, default 1h)"},
	{Env: "AIMEBU_WARM_MIN_FREE_MB", Table: "supervisor", Key: "warm_min_free_mb", Kind: KindInt,
		Doc: "End the longest-idle warm process while free memory is below this many megabytes (default 1536)"},
	{Env: "AIMEBU_WARM_MIN_FREE_PERCENT", Table: "supervisor", Key: "warm_min_free_percent", Kind: KindFloat,
		Doc: "End the longest-idle warm process while free memory is below this percent (default 10)"},
	{Env: "AIMEBU_TEST_LOCK_QUIET", Table: "supervisor", Key: "quiet_hours_schedule", Kind: KindString,
		Doc: "Semicolon-separated [days ]HH:MM-HH:MM[/cores] test-lock quiet-hours schedules; each overrides its per-machine setting in Settings -> Agents -> Machines"},
	{Env: "AIMEBU_TEST_LOCK_QUIET_TZ", Table: "supervisor", Key: "quiet_hours_tz", Kind: KindString,
		Doc: "One IANA time zone the quiet-hours schedules follow"},
	{Env: "AIMEBU_COMMAND_ENV_PASS", Table: "supervisor", Key: "command_env_pass", Kind: KindString,
		Doc: "Comma-separated names of extra environment variables a native run_command may inherit; a name that says it holds a secret is refused"},

	{Env: "AIMEBU_BASE_DRIFT_MIN", Table: "debug", Key: "base_drift_min", Kind: KindInt, Default: "5",
		Doc: "Commits a room worktree must be behind its base ref before the turn context says so (default 5, 0 turns it off)"},
	{Env: "AIMEBU_DEBUG", Table: "debug", Key: "log_lookups", Kind: KindBool, Default: "false", boolRule: "present",
		Doc: "Log lookups the server could not answer (a worktree's base drift, for now)"},

	{Env: "AIMEBU_TOKEN_LEAD_CLAUDE", Table: "tokens", Key: "token_lead_claude", Kind: KindDuration,
		Doc: "How long before expiry the token refresher renews a Claude profile (a Go duration, 10m to 14d; default 60m); only with the token-copy model"},
	{Env: "AIMEBU_TOKEN_LEAD_CODEX", Table: "tokens", Key: "token_lead_codex", Kind: KindDuration,
		Doc: "How long before expiry the token refresher renews a Codex profile (a Go duration, 10m to 14d; default 24h); only with the token-copy model"},

	{Env: "AIMEBU_URL", Table: "client", Key: "url", Kind: KindString,
		Doc: "Server URL for the supervisor, the CLI and agent-tools; agent processes keep receiving it as their AIMEBU_URL environment variable"},
}

var byEnv = func() map[string]Setting {
	m := make(map[string]Setting, len(registry))
	for _, s := range registry {
		if _, dup := m[s.Env]; dup {
			panic("appconfig: duplicate env " + s.Env)
		}
		m[s.Env] = s
	}
	return m
}()

var byTable = func() map[string]Setting {
	m := make(map[string]Setting, len(registry))
	for _, s := range registry {
		if _, dup := m[s.Table+"."+s.Key]; dup {
			panic("appconfig: duplicate file key " + s.Table + "." + s.Key)
		}
		m[s.Table+"."+s.Key] = s
	}
	return m
}()

// ByTable returns the registry entry for a "table.key" file key.
func ByTable(key string) (Setting, bool) {
	s, ok := byTable[key]
	return s, ok
}

// ByEnv returns the registry entry for a variable.
func ByEnv(env string) (Setting, bool) {
	s, ok := byEnv[env]
	return s, ok
}

// Registry returns every file-backed setting, in table order.
func Registry() []Setting {
	out := make([]Setting, 0, len(registry))
	for _, table := range tableOrder {
		for _, s := range registry {
			if s.Table == table {
				out = append(out, s)
			}
		}
	}
	return out
}

// Tables returns the table names in their canonical order.
func Tables() []string { return append([]string(nil), tableOrder...) }

// state is what Load read: the raw presence map and the values rendered as
// the env-comparable strings the accessors answer.
type state struct {
	path    string
	present map[string]map[string]bool // table -> key -> set
	values  map[string]string          // "table.key" -> value as the env-comparable string
}

// File returns the file's own value for a setting and whether the file set
// it, for the doctor and the Settings page.
func (st *state) File(s Setting) (string, bool) {
	if st == nil {
		return "", false
	}
	if !st.present[s.Table][s.Key] {
		return "", false
	}
	return st.values[s.Table+"."+s.Key], true
}

var (
	mu      sync.RWMutex
	loaded  *state
	loadErr error
	lazy    sync.Once
)

// Load reads <config root>/config.toml and swaps it in as the file source. A
// missing file clears the file source; a malformed one returns an error that
// names the file, line and key, and keeps the last state a successful Load
// read, so the server goes on answering from the file as it last was while
// the file is broken. Load is called at every process entry (server,
// supervisor, CLI); an accessor that runs before any Load falls back to a
// lazy load, so a test or a code path that skips the entry point still
// resolves the file.
func Load() error {
	st, err := read()
	mu.Lock()
	defer mu.Unlock()
	if err != nil && !os.IsNotExist(err) {
		loadErr = err
		// The last good state survives only while it belongs to the same
		// file: the failure that keeps it is a hand edit of the file the
		// state was read from. A failure in another config root says
		// nothing about that state — building on it would answer one root
		// with another's values, so it is dropped and the accessors answer
		// as if there were no file.
		if st == nil {
			if path, pathErr := Path(); pathErr != nil || loaded == nil || loaded.path != path {
				loaded = nil
			}
		}
		return err
	}
	loaded, loadErr = st, nil
	return nil
}

// LoadError returns the error of the last Load, if it failed.
func LoadError() error {
	mu.RLock()
	defer mu.RUnlock()
	return loadErr
}

// LoadErrorText returns the last load failure in its sanitized form: one
// line that names the file, its line and column, the key and the parser's
// reason, without quoting the file's contents — the text the web shows. An
// empty string means the last Load did not fail.
func LoadErrorText() string {
	mu.RLock()
	defer mu.RUnlock()
	if loadErr == nil {
		return ""
	}
	var failure *loadFailure
	if errors.As(loadErr, &failure) {
		return failure.sanitized
	}
	return loadErr.Error()
}

// current returns the loaded state, loading lazily on the first accessor use
// when the process entry has not run Load yet. A load error keeps the last
// state a successful Load read (the file as it last was), or nil when no
// load has succeeded yet: the accessors then answer as if there were no
// file, which matches the pre-file behavior, while LoadError still names
// the problem.
func current() *state {
	lazy.Do(func() { _ = Load() })
	mu.RLock()
	defer mu.RUnlock()
	return loaded
}

// FileValues returns the config file's own values as "table.key" -> the
// env-comparable string, for the Settings page's save: it edits the file's
// values, not the effective ones. Nothing loaded answers an empty map.
func FileValues() map[string]string {
	st := current()
	if st == nil {
		return map[string]string{}
	}
	out := make(map[string]string, len(st.values))
	for key, value := range st.values {
		out[key] = value
	}
	return out
}

// Path returns the config file's path for the current config root.
func Path() (string, error) {
	root, err := configroot.FromEnv()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "config.toml"), nil
}

// Exists says whether a config file is present.
func Exists() bool {
	path, err := Path()
	if err != nil {
		return false
	}
	_, err = os.Stat(path)
	return err == nil
}

// Lookup returns the setting's effective value with the env > file >
// default precedence. Nothing set anywhere answers "" — the same answer an
// unset variable gave before the file existed, so a call site keeps its own
// downstream defaulting. An environment variable that is present but empty
// wins with its empty value, exactly like os.LookupEnv said "set".
func Lookup(env string) string {
	value, _ := lookup(env)
	return value
}

// LookupSet returns the effective value and whether any source (environment
// or file) set it.
func LookupSet(env string) (string, bool) {
	return lookup(env)
}

// SourceOf says which source a setting's effective value came from.
func SourceOf(env string) Source {
	s, ok := byEnv[env]
	if !ok {
		return SourceDefault
	}
	if _, set := os.LookupEnv(env); set {
		return SourceEnv
	}
	if st := current(); st != nil {
		if _, ok := st.File(s); ok {
			return SourceFile
		}
	}
	return SourceDefault
}

// FileValue returns the config file's own value for a setting, whatever the
// environment decides, and whether the file sets it. The Settings page shows
// it as ignored while an environment variable overrides the key.
func FileValue(env string) (string, bool) {
	s, ok := byEnv[env]
	if !ok {
		return "", false
	}
	return current().File(s)
}

func lookup(env string) (string, bool) {
	s, ok := byEnv[env]
	if !ok {
		// An unregistered variable keeps plain environment semantics.
		return os.LookupEnv(env)
	}
	if value, set := os.LookupEnv(env); set {
		return value, true
	}
	if st := current(); st != nil {
		if value, ok := st.File(s); ok {
			return value, true
		}
	}
	return "", false
}

// CanonicalBool spells the effective value of a bool setting as the
// canonical "true"/"false" the web and `help env` show: the environment
// value parses by the setting's rule (only "1" enables, anything but "0"
// enables, or any non-empty value enables), a file value is the TOML bool
// the file holds, and nothing set answers the documented default. The value
// argument passes through only for a setting that is not a registered bool;
// the spelling always follows the source the resolver picked, so a caller
// holding a raw value from one source must not feed it here. For the file's
// own value use CanonicalFileBool, which never consults the environment.
func CanonicalBool(env, value string) string {
	if s, ok := byEnv[env]; !ok || s.Kind != KindBool {
		return value
	}
	return boolText(Bool(env))
}

// CanonicalFileBool spells a bool setting's file value as the canonical
// "true"/"false" from the file's own TOML spelling (the "1"/"0" FileValue
// renders), whatever the environment says. The envKey argument is the
// setting's registry key name, used only to find the registered kind; the
// process environment is never read. A key that is not a registered bool
// passes its value through unchanged.
func CanonicalFileBool(envKey, value string) string {
	if s, ok := byEnv[envKey]; !ok || s.Kind != KindBool {
		return value
	}
	return boolText(value == "1")
}

// Bool answers a registered bool setting: the environment value parses by the
// setting's rule (only "1" enables, anything but "0" enables, or any
// non-empty value enables), a file value is the TOML bool, and nothing set
// anywhere answers the documented default.
func Bool(env string) bool {
	s, ok := byEnv[env]
	if !ok || s.Kind != KindBool {
		return false
	}
	if value, set := os.LookupEnv(env); set {
		switch s.boolRule {
		case "eq1":
			return value == "1"
		case "present":
			return value != ""
		default: // "ne0"
			return value != "0"
		}
	}
	if st := current(); st != nil {
		if value, ok := st.File(s); ok {
			return value == "1"
		}
	}
	return s.Default == "true"
}
