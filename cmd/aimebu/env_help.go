package main

import (
	"fmt"
	"io"
	"strings"

	"github.com/hrubymar10/aimebu/v2/internal/secretpattern"
)

// envVar documents environment variables for `aimebu help`. Every variable the
// non-test sources read (or set for a child process) belongs here, and
// TestEnvironmentHelpMatchesSourceAndDocs fails when one is missing or
// undocumented, so the help text cannot drift from the code.
type envVar struct {
	names []string // shown together, joined with " / "
	help  []string // one line per entry
	// file holds, comma-separated and parallel to names, each variable's key
	// in config.toml ("server.port"), or "" for a variable that stays
	// environment-only. It mirrors internal/appconfig's registry; the drift
	// test keeps the two honest.
	file string
}

var environment = []envVar{
	{[]string{"AIMEBU_CONFIG_DIR"}, []string{"Absolute config root directory (default: ~/.aimebu; leading ~ expands to home)"}, ""},
	{[]string{"AIMEBU_BIND"}, []string{"Server bind address (default: 127.0.0.1); also probed for a running v1 server before import"}, "server.bind"},
	{[]string{"AIMEBU_PORT"}, []string{"Server listen port (default: 9997)"}, "server.port"},
	{[]string{"AIMEBU_ALLOW"}, []string{"Comma-separated IPs/CIDRs allowed to connect"}, "server.allow"},
	{[]string{"AIMEBU_TLS_CERT"}, []string{"TLS certificate PEM path; set with AIMEBU_TLS_KEY for HTTPS"}, "tls.cert"},
	{[]string{"AIMEBU_TLS_KEY"}, []string{"TLS private key PEM path; set with AIMEBU_TLS_CERT for HTTPS"}, "tls.key"},
	{[]string{"AIMEBU_TLS_PORT"}, []string{"HTTPS listen port, including with a generated certificate (default: 9996)"}, "tls.port"},
	{[]string{"AIMEBU_TRUSTED_PROXIES"}, []string{
		"Comma-separated proxy IPs/CIDRs whose X-Forwarded-For separates clients",
		"for login throttling only (default: none)"}, "server.trusted_proxies"},
	{[]string{"AIMEBU_ALLOWED_HOSTS"}, []string{
		"Comma-separated host names (besides localhost, IP addresses and the public",
		"URL's host) that sign-in, setup, invite and pairing answer to (default: none)"}, "server.allowed_hosts"},
	{[]string{"AIMEBU_PUBLIC_URL"}, []string{"HTTP(S) origin the server advertises when it sits behind a proxy"}, "server.public_url"},
	{[]string{"AIMEBU_URL"}, []string{"Server URL for the supervisor and agent-tools"}, "client.url"},
	{[]string{"AIMEBU_AGENT_ID", "AIMEBU_AGENT_KEY"}, []string{
		"A managed agent's identity and key for agent-tools; the supervisor sets",
		"them in the agent's MCP config, you normally never do"}, ","},
	{[]string{"AIMEBU_AGENT_WORKDIR"}, []string{
		"The agent's workspace, where agent-tools saves an attachment it cannot",
		"return inline; the supervisor sets it for native Claude Code and Codex"}, ""},
	{[]string{"AIMEBU_GUARD_CHECKOUT"}, []string{
		"Internal: the agent's own checkout, set by the adapter in an agent's process for the git guard that refuses",
		"to move HEAD or a branch in a main checkout that is not its own and protects existing held/* branches (a",
		"rename into held/* is the one gap); a person never sets it (docs/adapter.md)"}, ""},
	{[]string{"AIMEBU_GUARD_SHIMDIR"}, []string{
		"Internal: the directory of the git guard's shim (<checkout>/.aimebu/guard), set by the adapter for a Docker agent;",
		"the supervisor puts it first on the PATH of that agent's run_command jobs; a person never sets it (docs/adapter.md)"}, ""},
	{[]string{"AIMEBU_GUARD_REVIEWER"}, []string{
		"Internal: set to 1 by the adapter in a reviewer's process, so the git guard's shim refuses a reviewer every",
		"working tree of the project's repository but its own; a person never sets it (docs/adapter.md)"}, ""},
	{[]string{"AIMEBU_GUARD_OWN_WORKTREE"}, []string{
		"Internal: the adapter sets it in a guarded process to 1 when the agent's checkout is its own agent-worktree",
		"folder, letting the reviewer's git guard exempt that worktree (unset or exactly 1 grants it; any other value",
		"closes it); a person never sets it (docs/adapter.md)"}, ""},
	{[]string{"AIMEBU_COMMIT_GUARD_PATTERNS"}, []string{
		"Path of the owner's commit-guard pattern file on the server's machine (default: commit-guard-patterns in the config directory):",
		"one case-insensitive regex per line; an agent's commit message or added lines that match are refused (docs/adapter.md)"}, ""},
	{[]string{"AIMEBU_COMMIT_GUARD_URL"}, []string{
		"Internal: the server address an agent's commit hooks ask, set by the adapter in an agent's process; a person never sets it",
		"(docs/adapter.md)"}, ""},
	{[]string{"AIMEBU_OPENCODE_COMPACT_JS"}, []string{"Internal: the in-container compaction driver's source, passed to the Docker launcher by name; the adapter sets it for the driver, a person never sets it"}, ""},
	{[]string{"AIMEBU_OPENCODE_COMPACT_SESSION"}, []string{"Internal: the OpenCode session the in-container compaction driver summarizes; the adapter sets it for the driver, a person never sets it"}, ""},
	{[]string{"AIMEBU_OPENCODE_COMPACT_PROVIDER"}, []string{"Internal: the provider id the in-container compaction driver summarizes with; the adapter sets it for the driver, a person never sets it"}, ""},
	{[]string{"AIMEBU_OPENCODE_COMPACT_MODEL"}, []string{"Internal: the model id the in-container compaction driver summarizes with; the adapter sets it for the driver, a person never sets it"}, ""},
	{[]string{"AIMEBU_OPENCODE_COMPACT_DIRECTORY"}, []string{"Internal: the checkout path as the container sees it for the in-container compaction driver; the adapter sets it for the driver, a person never sets it"}, ""},
	{[]string{"AIMEBU_OWNER_LOGIN", "AIMEBU_OWNER_PASSWORD"}, []string{"Bootstrap the owner account on first start (set both; without them the server prints a one-time setup token)", "AIMEBU_OWNER_PASSWORD stays environment-only: the server clears it after reading it"}, "server.owner_login,"},
	{[]string{"AIMEBU_EMBEDDED_SUPERVISOR"}, []string{"Set 0 to run without the local supervisor; the host machine's Disabled setting also stops it"}, "server.embedded_supervisor"},
	{[]string{"AIMEBU_FORCE_ENABLE_REMOTE_MACHINES"}, []string{"Set 1 on the server to force-enable remote machines, which v2.0 disables (they are experimental and return in v2.1)"}, "server.force_enable_remote_machines"},
	{[]string{"AIMEBU_SUPERVISOR"}, []string{"Ignored: the local supervisor always runs as its own process (a server that has it set says so in its log)"}, ""},
	{[]string{"AIMEBU_ALLOW_NATIVE"}, []string{
		"Set to 1 when migrating a database to enable host-native launchers; has no",
		"effect afterwards"}, "server.allow_native"},
	{[]string{"AIMEBU_SKIP_PREMIGRATE_BACKUP"}, []string{
		"Set to 1 to start once without the automatic pre-migration backup the",
		"server writes before a schema migration; startup logs a warning and",
		"migrates unprotected (for example to free disk space first)"}, ""},
	{[]string{"AIMEBU_SENTRY_DSN"}, []string{
		"Sentry DSN for error and performance reports (server and web UI); \"off\" or",
		"empty disables, and either overrides Settings. See docs/telemetry.md"}, "telemetry.sentry_dsn"},
	{[]string{"AIMEBU_SENTRY_ENV"}, []string{"Sentry environment name (default: dev)"}, "telemetry.sentry_env"},
	{[]string{"AIMEBU_SENTRY_TRACES_SAMPLE_RATE"}, []string{"Share of requests and page loads traced, 0 to 1 (default: 0.1)", "Repeated polling reads (a room's agents and members, the inbox, the limit guard, a project's rooms) are traced at 1% instead, never above this rate"}, "telemetry.sentry_traces_sample_rate"},
	{[]string{"AIMEBU_USAGES"}, []string{"Set to 0 to disable credential reads and provider usage requests"}, "server.usages"},
	{[]string{"AIMEBU_EFFORT"}, []string{
		"Set to 1 to pass an agent's reasoning effort preference to its harness",
		"Off (the v2.0 default) hides every effort control and display, keeps the stored",
		"values in the database, and launches every turn with the harness default"}, "server.effort_enabled"},
	{[]string{"AIMEBU_WEB_BUNDLE"}, []string{
		"Set to off to serve the web UI from its ~240 separate modules instead of the one",
		"bundle the server builds when it starts (for debugging in a browser)"}, ""},
	{[]string{"AIMEBU_TOKEN_LEAD_CLAUDE", "AIMEBU_TOKEN_LEAD_CODEX"}, []string{
		"How long before expiry the token refresher renews a profile (Go durations,",
		"10m to 14d; defaults 60m Claude, 24h Codex); only with the token-copy model"}, "tokens.token_lead_claude,tokens.token_lead_codex"},
	{[]string{"AIMEBU_DEV_IMPORT_V1"}, []string{
		"Set to 1 to enable the offline `import-v1` command for development tests;",
		"normal imports happen only in the first-run wizard"}, ""},
	{[]string{"AIMEBU_DEV_SKIP_V1_PROBE"}, []string{
		"Set to 1 to skip the v1 port 9997 listener probe so a dev instance can",
		"rehearse the cutover on a copy of v1 data; never in production, the v1",
		"daemon pid-file check still runs"}, ""},
	{[]string{"AIMEBU_UPDATE_CHANNEL"}, []string{
		"Release channel the wrapper and the server's update check follow: stable,",
		"prerelease, edge or edge:<branch> (default: computed — prerelease until the",
		"remote has a stable tag of the running major, then stable; a one-word",
		"update-channel file in the config root works too, the variable wins)"}, "update.channel"},
	{[]string{"AIMEBU_UPDATE_CHECK"}, []string{
		"Wrapper update check: 0 turns it and the server's own check off, apply",
		"updates without asking; the server never updates or prompts either way"}, "update.check"},
	{[]string{"AIMEBU_UPDATE_REMOTE"}, []string{"Git remote the update checks follow (default: origin)"}, "update.remote"},
	{[]string{"AIMEBU_DEV_CONFIG_DIR", "AIMEBU_DEV_PORT", "AIMEBU_DEV_TLS_PORT", "AIMEBU_DEV_SENTRY_ENV"}, []string{
		"Overrides for make dev only: config root, HTTP port, HTTPS port, and",
		"telemetry environment. Any AIMEBU_DEV_<name> becomes AIMEBU_<name>",
		"for the dev server (for example BIND, ALLOW, TLS_CERT, or TLS_KEY).",
		"Inherited production AIMEBU_* settings are cleared first."}, ",,,"},
	{[]string{"AIMEBU_DEV_SENTRY_DSN"}, []string{
		"make dev only: the Sentry DSN the dev server reports to; without it",
		"make dev runs with AIMEBU_SENTRY_DSN=off"}, ""},
	{[]string{"AIMEBU_STUCK_MINUTES"}, []string{"Minutes of silence (1-1440, default 10) before a running turn counts as stuck"}, "supervisor.stuck_minutes"},
	{[]string{"AIMEBU_DEBUG"}, []string{"Set to log lookups the server could not answer (a worktree's base drift, for now)"}, "debug.log_lookups"},
	{[]string{"AIMEBU_DEBUG_PPROF"}, []string{"Serve owner and admin profiling endpoints under /api/debug/pprof/ when set to 1"}, "server.debug_pprof"},
	{[]string{"AIMEBU_DB_CHECK_INTERVAL"}, []string{
		"How often the running server runs PRAGMA quick_check on its database (a Go",
		"duration such as 30m; default 1h, 0 disables it); the first check runs two",
		"minutes after start, and a failed one is reported to Sentry and the owner's notices"}, "server.db_check_interval"},
	{[]string{"AIMEBU_COMPACTION_LOOP_LIMIT"}, []string{"Automatic compactions without progress that pause an agent as a compaction loop (default 3)"}, "server.compaction_loop_limit"},
	{[]string{"AIMEBU_COMPACTION_LOOP_WINDOW_MINUTES"}, []string{"Minutes the compaction-loop guard counts automatic compactions over (default 10)"}, "server.compaction_loop_window_minutes"},
	{[]string{"AIMEBU_EVAL"}, []string{
		"Set to 1 to let `make eval` (the live answer-robustness eval) run; without it the",
		"runner refuses, because a live run spends subscription quota. See docs/eval.md"}, ""},
	{[]string{"AIMEBU_EVAL_TASK_LANE"}, []string{
		"Internal: set to 1 inside the eval-lane container so internal/eval/task's toolchain-dependent",
		"tests know they run there; set by the lane container (make test-eval-task), never by hand (docs/eval.md)"}, ""},
	{[]string{"AIMEBU_EVAL_TASK_LANE_HANDOFF"}, []string{
		"Internal: set to 1 by the Makefile's test-race target so internal/eval/task's toolchain-dependent",
		"tests hand themselves to the eval lane when the host lacks a toolchain; never by hand (docs/eval.md)"}, ""},
	{[]string{"AIMEBU_BASE_DRIFT_MIN"}, []string{
		"Commits a room worktree must be behind its base ref before the turn context says so",
		"(default 5, 0 turns it off)"}, "debug.base_drift_min"},
	{[]string{"AIMEBU_COMMAND_ENV_PASS"}, []string{
		"Supervisor: comma-separated names of extra environment variables a native run_command may inherit (it gets a",
		"fixed allowlist otherwise); a name that says it holds a secret (" + strings.Join(secretpattern.SecretNamePatterns(), ", ") + ") is refused"}, "supervisor.command_env_pass"},
	{[]string{"AIMEBU_RUN_COMMAND"}, []string{
		"Internal: set to 1 by the supervisor in every run_command job (native and Docker) so scripts/test-lock.sh",
		"can tell a job from a command run inline in an agent turn; a person never sets it"}, ""},
	{[]string{"AIMEBU_TEST_LOCK_QUIET", "AIMEBU_TEST_LOCK_QUIET_TZ"}, []string{
		"Supervisor: semicolon-separated [days ]HH:MM-HH:MM[/cores] schedules and one IANA time zone;",
		"days are Mon-Sun names, comma sets or inclusive ranges (default every day), cores default to 2;",
		"crossing windows belong to their start day and overlapping windows use the lowest core limit;",
		"each overrides its per-machine setting in Settings -> Agents -> Machines.",
		"New agent turns and run_command jobs receive the effective values."}, "supervisor.quiet_hours_schedule,supervisor.quiet_hours_tz"},
	{[]string{"AIMEBU_TURN_IDLE", "AIMEBU_TURN_MAX", "AIMEBU_TURN_ACK", "AIMEBU_TURN_FIRST_EVENT"}, []string{
		"Supervisor stall deadlines per turn: silence with no tool running (default",
		"30m), the wall-clock cap (default 90m), how long a warm harness may stay",
		"silent before acknowledging it read the prompt (default 90s), and how long a",
		"cold harness may take to emit its first event (default 3m) (Go durations, 0 disables)"}, "supervisor.turn_idle,supervisor.turn_max,supervisor.turn_ack,supervisor.turn_first_event"},
	{[]string{"AIMEBU_WARM_IDLE", "AIMEBU_WARM_MAX_LIFETIME", "AIMEBU_WARM_MIN_FREE_MB", "AIMEBU_WARM_MIN_FREE_PERCENT"}, []string{
		"Warm agents (on by default, 5 minutes): AIMEBU_WARM_IDLE (a Go duration such as 10m) keeps an",
		"agent's harness process up that long after a turn so the next message skips the start; 0 is",
		"off, unset is 5m, and the owner's setting in Settings -> General wins over it when one is saved.",
		"AIMEBU_WARM_MAX_LIFETIME (default 1h) ends a process that old at the end of its turn;",
		"AIMEBU_WARM_MIN_FREE_MB (default 1536) and AIMEBU_WARM_MIN_FREE_PERCENT (default 10) end",
		"the longest-idle process while free memory is below either"}, "supervisor.warm_idle,supervisor.warm_max_lifetime,supervisor.warm_min_free_mb,supervisor.warm_min_free_percent"},
	{[]string{"AIMEBU_TEST_RESTRICT_PATH"}, []string{
		"Set to 1 by the test helpers: harness discovery then reads PATH only, not the",
		"machine-wide install directories, so a test never finds the developer's CLIs;",
		"never set it in production"}, ""},
	{[]string{"AIMEBU_TESTENV"}, []string{
		"Set to 1 by the test helpers in every process a test runs (the test binary, a",
		"server it starts included): the macOS Keychain login lookup stays off the real",
		"machine; never set it in production"}, ""},
	{[]string{"AIMEBU_INSECURE_SKIP_VERIFY"}, []string{"Disable client TLS verification for development self-signed certificates"}, ""},
}

const envNameColumn = 22

// printEnvironment writes the Environment section of `aimebu help`. A single
// short name shares a line with its text; anything else puts the text on the
// lines below, indented under the names. A variable with a config-file key
// gains one "Config file:" line naming it.
func printEnvironment(w io.Writer) {
	fmt.Fprintln(w, "Environment:")
	pad := strings.Repeat(" ", envNameColumn+2)
	for _, entry := range environment {
		names := strings.Join(entry.names, " / ")
		help := entry.help
		if keys := fileKeyLines(entry); len(keys) > 0 {
			help = append(append([]string(nil), entry.help...), keys...)
		}
		if len(entry.names) == 1 && len(names) <= envNameColumn-2 {
			fmt.Fprintf(w, "  %-*s%s\n", envNameColumn, names, help[0])
			for _, line := range help[1:] {
				fmt.Fprintf(w, "%s%s\n", pad, line)
			}
			continue
		}
		fmt.Fprintf(w, "  %s\n", names)
		for _, line := range help {
			fmt.Fprintf(w, "%s%s\n", pad, line)
		}
	}
}

// fileKeyLines renders the entry's config-file keys, one line per variable
// that has one.
func fileKeyLines(entry envVar) []string {
	parts := strings.Split(entry.file, ",")
	var lines []string
	for i := range entry.names {
		key := ""
		if i < len(parts) {
			key = strings.TrimSpace(parts[i])
		}
		if key == "" {
			continue
		}
		table, keyName, _ := strings.Cut(key, ".")
		lines = append(lines, fmt.Sprintf("Config file: [%s] %s (aimebu config init)", table, keyName))
	}
	return lines
}
