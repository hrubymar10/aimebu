// Package testenv keeps the tests of this module off the machine they run on. It is imported by _test.go files only.
//
// Several commands read and write the person's real credentials and state through defaults that start at their home directory: ~/.claude
// and ~/.codex (logins), ~/.vibe (Vibe's config and key), ~/.aimebu and ~/.aimebu2 (the servers' data, the account switcher and its lock). A test that reaches such a
// default without pointing it somewhere else reads those credentials, can overwrite them, and takes the same locks as the running v1
// server, so it can wait for it for as long as the server works, with no deadline and no output. Every package that has tests calls Main
// from its TestMain (a test in this package fails when one does not), and Main refuses to run when the environment it just set up is not
// under the temporary directory.
package testenv

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/freespace"
	"github.com/hrubymar10/aimebu/v2/internal/gitenv"
)

var originalHTTPTransport = http.DefaultTransport
var blockedDials atomic.Int64

// GitLocalEnvVars is the fixed list `git rev-parse --local-env-vars` names; TestGitLocalEnvVarsMatchInstalledGit compares it with the installed git.
var GitLocalEnvVars = gitenv.LocalVars

// Variables names every environment variable a command takes a home or a data directory from.
var Variables = []string{"HOME", "CODEX_HOME", "CLAUDE_CONFIG_DIR", "VIBE_HOME", "AIMEBU_CONFIG_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME", "PI_CODING_AGENT_DIR", "OPENCODE_CONFIG"}

// dropAgentGitGuards removes an agent's own git guards as environment: the checkout guard carried as git config (GIT_CONFIG_COUNT with the numbered
// GIT_CONFIG_KEY_n and GIT_CONFIG_VALUE_n, and GIT_CONFIG_PARAMETERS), plus AIMEBU_GUARD_CHECKOUT and AIMEBU_COMMIT_GUARD_URL, the shim's own
// AIMEBU_GUARD_SHIMDIR and AIMEBU_GUARD_REVIEWER, the shim's recursion counter AIMEBU_GUARD_DEPTH, the guard's own-worktree fact
// AIMEBU_GUARD_OWN_WORKTREE (the server exports it into every job's environment, and the shim and the checkout hook read it as a tri-state: unset
// or exactly 1 grants the reviewer the own-worktree exemption, any other set value closes it), and the shim's directory from PATH. Without removing them, in a live run too, every git a test
// runs in its temporary repository inherits whoever runs the tests' guard: its hooks refuse the commit ("refused: … is a main checkout that is not
// yours") or post to the real server. A set GIT_CONFIG_COUNT would also be read together with the config a test sets itself, breaking the count
// it wrote. An inherited AIMEBU_GUARD_OWN_WORKTREE would tell a test a fact that is not its own: the adapter's reviewer and checkout-guard tests
// expect the exemption the helper's own temporary root never grants, and fail with a guard refusal whenever the caller exports the variable.
func dropAgentGitGuards() {
	shimDir := os.Getenv("AIMEBU_GUARD_SHIMDIR")
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if name == "GIT_CONFIG_COUNT" || name == "GIT_CONFIG_PARAMETERS" || name == "AIMEBU_GUARD_CHECKOUT" || name == "AIMEBU_COMMIT_GUARD_URL" || name == "AIMEBU_GUARD_SHIMDIR" || name == "AIMEBU_GUARD_REVIEWER" || name == "AIMEBU_GUARD_DEPTH" || name == "AIMEBU_GUARD_OWN_WORKTREE" || strings.HasPrefix(name, "GIT_CONFIG_KEY_") || strings.HasPrefix(name, "GIT_CONFIG_VALUE_") {
			if err := os.Unsetenv(name); err != nil {
				panic(err)
			}
		}
	}
	dropGitShimFromPath(shimDir)
}

// dropGitLocalEnv removes every repository-local git variable (GitLocalEnvVars), in a live run too: a git hook exports GIT_DIR (and
// with it the rest of git's local environment), and a test that creates its own temporary repository must not act on the repository the
// hook named. A test that sets GIT_DIR on purpose after Isolate keeps working; this only clears what the process inherited.
func dropGitLocalEnv() {
	for _, name := range GitLocalEnvVars {
		if err := os.Unsetenv(name); err != nil {
			panic(err)
		}
	}
}

// dropGitShimFromPath removes every PATH entry that is an aimebu git shim directory (gitshim.go, internal/adapter): the one AIMEBU_GUARD_SHIMDIR
// named (passed here, because the loop above has already dropped it from the environment), and any directory whose git is the shim, told by the `aimebu_git_shim()` marker line of the shim script (gitShimScript). An agent process
// has the shim first on PATH (gitShimEnv, internal/adapter/checkoutguard.go), so a test's git — in its temporary repository or anywhere else —
// would run the shim, which without its guard environment (dropped just above) now refuses, and the test fails with a guard message that names no
// line of the test. With the directory gone the test's git is the real one.
func dropGitShimFromPath(shimDir string) {
	path := os.Getenv("PATH")
	if path == "" {
		return
	}
	if resolved, err := filepath.EvalSymlinks(shimDir); err == nil {
		shimDir = resolved
	}
	kept := make([]string, 0, 16)
	for _, dir := range filepath.SplitList(path) {
		if isGitShimDir(dir, shimDir) {
			continue
		}
		kept = append(kept, dir)
	}
	if err := os.Setenv("PATH", strings.Join(kept, string(filepath.ListSeparator))); err != nil {
		panic(err)
	}
}

// isGitShimDir says whether dir is a git shim directory: the directory AIMEBU_GUARD_SHIMDIR named (the caller passes its value), or one whose git script carries the shim's marker line. A directory with no git, or a real git binary (not a
// script with the marker), stays.
func isGitShimDir(dir, shimDir string) bool {
	if dir == "" {
		return false
	}
	if shimDir != "" {
		if resolved, err := filepath.EvalSymlinks(dir); err == nil {
			dir = resolved
		}
		if filepath.Clean(dir) == filepath.Clean(shimDir) {
			return true
		}
	}
	data, err := os.ReadFile(filepath.Join(dir, "git"))
	if err != nil {
		return false
	}
	return strings.Contains(string(data), "aimebu_git_shim()")
}

// Isolate points HOME and the tool and server data directories at a new temporary root, so every default that starts at the home directory
// lands there, and returns the root and the function that removes it. Go's own caches stay where they were: a test that runs the go tool
// (the install wrapper's) must not start from an empty build cache. Inherited credentials are removed unless an AIMEBU_LIVE_ variable
// explicitly opts into a live run; the home directories remain isolated in either mode. It panics when the result is not isolated.
func Isolate() (root string, cleanup func()) {
	priorBlockedDials := blockedDials.Load()
	live := liveRun()
	scrubCredentials()
	pinGoCacheEnv()
	temp, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		panic(fmt.Errorf("resolve temporary directory: %w", err))
	}
	if err := os.Setenv("TMPDIR", temp); err != nil {
		panic(err)
	}
	root, err = os.MkdirTemp("", "aimebu-v2-test-home-")
	if err != nil {
		panic(err)
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		panic(fmt.Errorf("resolve test home: %w", err))
	}
	// Do not inherit runtime settings from a real installation. In particular,
	// the host's AIMEBU_URL may point at a live bus on another machine. The test lock's own variables go too: the lock has already applied
	// the quiet window and holds the marker, so a test must not run under them a second time (the supervisor puts them into a run_command
	// environment). AIMEBU_RUN_COMMAND goes too: a test is not a run_command job itself and must not tell scripts/test-lock.sh it is one.
	// AIMEBU_TEST_LOCK_PROBE_SECONDS goes too: a test child that runs scripts/test-lock.sh must not inherit the agent's probe
	// override, or a small or mistyped value would fail its macOS python3 fallback the way the CI failure this variable fixes did.
	for _, name := range []string{"AIMEBU_URL", "AIMEBU_PORT", "AIMEBU_TLS_PORT", "AIMEBU_BIND", "AIMEBU_ALLOW", "AIMEBU_ALLOWED_HOSTS", "AIMEBU_TLS_CERT", "AIMEBU_TLS_KEY", "AIMEBU_PUBLIC_URL", "AIMEBU_AGENT_DEBUG", "AIMEBU_FORCE_BUILD", "AIMEBU_UPDATE_RESTARTED", "AIMEBU_OWNER_LOGIN", "AIMEBU_OWNER_PASSWORD", "AIMEBU_FORCE_ENABLE_REMOTE_MACHINES", "AIMEBU_TEST_LOCK_QUIET", "AIMEBU_TEST_LOCK_QUIET_TZ", "AIMEBU_TEST_LOCK_HELD", "AIMEBU_TEST_LOCK_PROBE_SECONDS", "AIMEBU_RUN_COMMAND"} {
		if err := os.Unsetenv(name); err != nil {
			panic(err)
		}
	}
	if !live {
		for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "all_proxy", "no_proxy"} {
			if err := os.Unsetenv(name); err != nil {
				panic(err)
			}
		}
	}
	for name, value := range map[string]string{
		"HOME":                     root,
		"CODEX_HOME":               filepath.Join(root, ".codex"),
		"CLAUDE_CONFIG_DIR":        filepath.Join(root, ".claude"),
		"VIBE_HOME":                filepath.Join(root, ".vibe"),
		"XDG_CONFIG_HOME":          filepath.Join(root, ".config"),
		"XDG_DATA_HOME":            filepath.Join(root, ".local", "share"),
		"XDG_CACHE_HOME":           filepath.Join(root, ".cache"),
		"XDG_STATE_HOME":           filepath.Join(root, ".local", "state"),
		"PI_CODING_AGENT_DIR":      filepath.Join(root, ".pi", "agent"),
		"OPENCODE_CONFIG":          filepath.Join(root, ".config", "opencode", "opencode.json"),
		"AIMEBU_CONFIG_DIR":        filepath.Join(root, ".aimebu"),
		"AIMEBU_DEV_SKIP_V1_PROBE": "1",
		// Marks every process a test runs (this binary included, a server it
		// starts included) so the macOS Keychain login lookup stays off the
		// real machine.
		"AIMEBU_TESTENV": "1",
		// Error reporting is forced off: a test must never send anything to Sentry, whatever DSN the machine or a default ships.
		"AIMEBU_SENTRY_DSN": "off",
	} {
		if err := os.Setenv(name, value); err != nil {
			panic(err)
		}
	}
	// The roomy disk volume is a Go seam set here, in test code, rather than
	// an environment variable read by production code.
	restoreFreespace := freespace.UseRoomyTestVolume()
	// Git reads a system and a global config too, and a runner's system config can carry filters (git-lfs) that win over the ones a test
	// sets in a repository. Every git a test runs, or a server it starts runs, skips the system config and reads an empty global one.
	gitGlobal := filepath.Join(root, "gitconfig")
	if err := os.WriteFile(gitGlobal, nil, 0o600); err != nil {
		panic(err)
	}
	for name, value := range map[string]string{"GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": gitGlobal} {
		if err := os.Setenv(name, value); err != nil {
			panic(err)
		}
	}
	// An agent process carries its own guards as environment; drop them, in a live run too (see dropAgentGitGuards).
	dropAgentGitGuards()
	// Git exports its local environment to hooks (GIT_DIR and the rest); a test must not act on the repository the hook named.
	dropGitLocalEnv()
	previousTransport := http.DefaultTransport
	if live {
		http.DefaultTransport = originalHTTPTransport
	} else {
		http.DefaultTransport = guardedHTTPTransport()
	}
	if err := Check(); err != nil {
		http.DefaultTransport = previousTransport
		restoreFreespace()
		_ = os.RemoveAll(root)
		panic(err)
	}
	return root, func() {
		// The outer TestMain exits immediately after cleanup. Leave its transport
		// installed: asynchronous test work may still be finishing a request.
		if previousTransport != originalHTTPTransport {
			http.DefaultTransport = previousTransport
		}
		restoreFreespace()
		_ = os.RemoveAll(root)
		if blocked := blockedDials.Load() - priorBlockedDials; blocked != 0 {
			panic(fmt.Errorf("test network guard: %d non-loopback dial(s) were refused; inspect the host-naming errors and use a local fixture", blocked))
		}
	}
}

func liveRun() bool {
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(name, "AIMEBU_LIVE_") {
			return true
		}
	}
	return false
}

func guardedHTTPTransport() *http.Transport {
	transport := originalHTTPTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DialContext = guardedDialContext
	return transport
}

func guardedDialContext(ctx context.Context, network, address string) (net.Conn, error) {
	if strings.HasPrefix(network, "unix") {
		var dialer net.Dialer
		return dialer.DialContext(ctx, network, address)
	}
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return nil, fmt.Errorf("test network guard: invalid address %q: %w", address, err)
	}
	if !loopbackHost(host) {
		return nil, refusedDial(host, "")
	}
	dialer := net.Dialer{Control: func(_, peer string, _ syscall.RawConn) error {
		ipHost, _, err := net.SplitHostPort(peer)
		if err != nil {
			return fmt.Errorf("test network guard: invalid resolved address for %q: %w", host, err)
		}
		ip := net.ParseIP(ipHost)
		if ip == nil || !ip.IsLoopback() {
			return refusedDial(host, ipHost)
		}
		return nil
	}}
	return dialer.DialContext(ctx, network, address)
}

func refusedDial(host, peer string) error {
	blockedDials.Add(1)
	message := fmt.Sprintf("test network guard: refusing non-loopback host %q", host)
	if peer != "" {
		message += fmt.Sprintf(" at %q", peer)
	}
	fmt.Fprintln(os.Stderr, message)
	return errors.New(message)
}

// GuardedDialTimeout is for a test's explicit TCP probe. Production keeps its
// original dial function; TestMain installs this only in the test process.
func GuardedDialTimeout(network, address string, timeout time.Duration) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return guardedDialContext(ctx, network, address)
}

func loopbackHost(host string) bool {
	if strings.EqualFold(strings.TrimSuffix(host, "."), "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// scrubCredentials removes inherited provider logins before any ordinary test
// or Go subprocess runs. An AIMEBU_LIVE_ variable explicitly opts into a live
// run and keeps credentials available while Isolate still redirects homes.
func scrubCredentials() {
	environment := os.Environ()
	if liveRun() {
		return
	}
	for _, entry := range environment {
		name, _, _ := strings.Cut(entry, "=")
		if credentialName(name) {
			if err := os.Unsetenv(name); err != nil {
				panic(err)
			}
		}
	}
}

func credentialName(name string) bool {
	for _, suffix := range []string{"_KEY", "_TOKEN", "_SECRET", "_PASSWORD", "_CREDENTIALS"} {
		if strings.HasSuffix(name, suffix) {
			return true
		}
	}
	for _, prefix := range []string{"OLLAMA_", "OPENAI_", "ANTHROPIC_", "MISTRAL_", "GEMINI_", "XAI_", "OPENROUTER_", "OPENCODE_", "AZURE_", "AWS_", "GOOGLE_", "GCP_"} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

func pinGoCacheEnv() {
	// Read the go command's effective values before HOME changes. They may
	// come from `go env -w`, rather than the usual home-based defaults.
	out, err := exec.Command("go", "env", "GOCACHE", "GOPATH", "GOMODCACHE").Output()
	if err != nil {
		panic(fmt.Errorf("read effective Go cache paths: %w", err))
	}
	values := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(values) != 3 {
		panic(fmt.Errorf("go env returned %d cache paths, want 3", len(values)))
	}
	setDefault("GOCACHE", values[0])
	setDefault("GOPATH", values[1])
	setDefault("GOMODCACHE", values[2])
}

func setDefault(name, value string) {
	if os.Getenv(name) == "" {
		_ = os.Setenv(name, value)
	}
}

// Main is a TestMain for a package that needs nothing else: it isolates the environment, runs the tests and removes the root.
func Main(m *testing.M) {
	_, cleanup := Isolate()
	code := m.Run()
	cleanup()
	os.Exit(code)
}

// Check reports an environment in which the home directory, or a data directory that is set, is outside the temporary directory.
func Check() error {
	if got := os.Getenv("AIMEBU_URL"); got != "" {
		return fmt.Errorf("AIMEBU_URL is set in the test environment: a test must never contact a configured server")
	}
	if got := os.Getenv("AIMEBU_SENTRY_DSN"); got != "off" {
		return fmt.Errorf("AIMEBU_SENTRY_DSN is %q in the test environment, want \"off\": a test must never send error reports", got)
	}
	if os.Getenv("GIT_CONFIG_NOSYSTEM") != "1" {
		return fmt.Errorf("GIT_CONFIG_NOSYSTEM is not 1 in the test environment: the machine's system git config (git-lfs filters) would reach the tests")
	}
	if os.Getenv("GIT_CONFIG_GLOBAL") == "" {
		return fmt.Errorf("GIT_CONFIG_GLOBAL is not set in the test environment: the person's global git config would reach the tests")
	}
	for _, name := range GitLocalEnvVars {
		if value := os.Getenv(name); value != "" {
			return fmt.Errorf("%s is set in the test environment: a test must not inherit a repository-local git environment", name)
		}
	}
	temp, err := resolve(os.TempDir())
	if err != nil {
		return err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("the test environment has no home directory: %w", err)
	}
	paths := map[string]string{"the home directory (os.UserHomeDir)": home}
	paths["GIT_CONFIG_GLOBAL"] = os.Getenv("GIT_CONFIG_GLOBAL")
	for _, name := range Variables {
		if value := os.Getenv(name); value != "" {
			paths[name] = value
		}
	}
	for name, path := range paths {
		resolved, err := resolve(path)
		if err != nil {
			return err
		}
		if !under(temp, resolved) {
			return fmt.Errorf("%s is %q, outside the temporary directory %q: a test run here would use the real machine's credentials and data", name, path, temp)
		}
	}
	return nil
}

// resolve makes a path absolute and follows the symlinks of its existing part (/var is /private/var on macOS), so two spellings of one
// place compare equal.
func resolve(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	rest := ""
	for dir := abs; ; dir = filepath.Dir(dir) {
		if real, err := filepath.EvalSymlinks(dir); err == nil {
			return filepath.Join(real, rest), nil
		}
		if filepath.Dir(dir) == dir {
			return abs, nil
		}
		rest = filepath.Join(filepath.Base(dir), rest)
	}
}

func under(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && rel != "."
}

// findTool locates the tool on PATH without exec.LookPath's first-match rule when the first match is the agent's own git guard shim: an
// agent session runs with the shim's directory first on PATH, and a link to the shim inside the restricted bin would refuse every git the
// test runs (inside the restricted PATH the shim finds no real git besides itself). The scan skips the shim's directory and any entry whose
// link target resolves into it; everyone else sees the same tools exec.LookPath would find.
func findTool(tool string) (string, bool) {
	shimDir := os.Getenv("AIMEBU_GUARD_SHIMDIR")
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if dir == "" || (shimDir != "" && dir == shimDir) {
			continue
		}
		path := filepath.Join(dir, tool)
		if info, err := os.Stat(path); err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
			continue
		}
		if shimDir != "" {
			if resolved, err := filepath.EvalSymlinks(path); err == nil && under(shimDir, resolved) {
				continue
			}
		}
		return path, true
	}
	return "", false
}

// BasicTools are the commands a test needs when it runs a shell script or builds with the go tool.
var BasicTools = []string{"sh", "bash", "env", "sleep", "uname", "tr", "mktemp", "rm", "dirname", "basename", "readlink", "cat", "ls", "ps", "kill",
	"chmod", "mkdir", "cp", "mv", "touch", "head", "tail", "date", "grep", "sed", "awk", "wc", "sort", "tee", "git", "go"}

// RestrictPATH makes the tools a test may run the only ones on PATH: a directory of links to the named tools (the BasicTools when none are
// named; a tool that is not installed is left out), so the tests stop running the harness CLIs of whoever runs them. Before this, the
// tests that start a server ran its supervisor's discovery against the real PATH: the person's own claude, codex, opencode, pi and vibe, their
// docker launchers, and docker, as real processes with the person's configuration, on every run. A test that wants a tool on PATH puts
// its own fake there, as it already does.
func RestrictPATH(root string, tools ...string) {
	if len(tools) == 0 {
		tools = BasicTools
	}
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		panic(err)
	}
	for _, tool := range tools {
		path, ok := findTool(tool)
		if !ok {
			continue
		}
		_ = os.Symlink(path, filepath.Join(bin, tool))
	}
	if err := os.Setenv("PATH", bin); err != nil {
		panic(err)
	}
	if err := os.Setenv("AIMEBU_TEST_RESTRICT_PATH", "1"); err != nil {
		panic(err)
	}
}

// WriteExecutable writes a file a test is going to run, so that running it cannot fail with "text file busy" (ETXTBSY).
//
// Two things cause that failure and a plain os.WriteFile has both. While the file is open for writing, a process forked by another goroutine inherits
// the descriptor and keeps it until its exec, and an exec of the file in that window is refused. And opening for writing a file that a process is
// executing is refused, which a test that rewrites its launcher between two runs does. So the contents go to a temporary file in the same directory,
// written while holding the read side of syscall.ForkLock (os/exec takes the write side around every fork, so none happens while the descriptor is open),
// and the file is renamed over the target: the target is never open for writing, and replacing one that is running is allowed.
func WriteExecutable(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".exec-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name) // a no-op once the rename has moved it
	syscall.ForkLock.RLock()
	_, err = tmp.Write(data)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return err
	}
	if err := os.Chmod(name, perm); err != nil {
		return err
	}
	return os.Rename(name, path)
}
