package testenv

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
)

func TestMain(m *testing.M) { Main(m) }

func TestNetworkGuardRejectsRemoteAndAllowsLoopback(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "local")
	}))
	defer server.Close()
	response, err := http.Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("loopback status = %d", response.StatusCode)
	}

	expectBlockedHost(t, "chatgpt.com", func() error {
		_, err := http.Get("https://chatgpt.com/backend-api/wham/usage")
		return err
	})
	expectBlockedHost(t, "8.8.8.8", func() error {
		_, err := http.Get("http://8.8.8.8/")
		return err
	})
}

func TestNetworkGuardCannotUseAnInheritedProxy(t *testing.T) {
	proxy := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("request reached a proxy")
	}))
	defer proxy.Close()
	for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy"} {
		t.Setenv(name, proxy.URL)
	}
	_, cleanup := Isolate()
	defer cleanup()
	expectBlockedHost(t, "chatgpt.com", func() error {
		_, err := http.Get("https://chatgpt.com/")
		return err
	})
}

func expectBlockedHost(t *testing.T, host string, request func() error) {
	t.Helper()
	before := blockedDials.Load()
	err := request()
	if err == nil || !strings.Contains(err.Error(), "test network guard: refusing non-loopback host \""+host+"\"") {
		t.Fatalf("request to %q: error = %v, want host-naming guard error", host, err)
	}
	if got := blockedDials.Load() - before; got != 1 {
		t.Fatalf("request to %q: refusal count = %d, want 1", host, got)
	}
	blockedDials.Add(-1) // The test has verified and accounted for this refusal.
}

func TestNetworkGuardLiveOptInIsPerIsolate(t *testing.T) {
	t.Setenv("AIMEBU_LIVE_NETWORK_TEST", "1")
	_, cleanup := Isolate()
	cleaned := false
	defer func() {
		if !cleaned {
			cleanup()
		}
	}()
	if http.DefaultTransport != originalHTTPTransport {
		t.Error("live opt-in did not restore the normal HTTP transport")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	response, err := http.Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		t.Errorf("live local request status = %d, want 204", response.StatusCode)
	}
	cleaned = true
	cleanup()
	if http.DefaultTransport == originalHTTPTransport {
		t.Error("live opt-in leaked into the parent test")
	}
}

func TestNetworkGuardAllowsUnixSocket(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "aimebu-guard-sock-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	listener, err := net.Listen("unix", filepath.Join(dir, "sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	conn, err := guardedDialContext(t.Context(), "unix", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
}

// Every new raw transport or dialer must be reviewed here: either it clones
// the guarded default transport or the source rule must name its exception.
// The scan matches standard import names; an aliased import can evade it.
func TestNoUnguardedNetworkConstructors(t *testing.T) {
	root := moduleRoot(t)
	allowed := map[string]struct {
		count  int
		reason string
	}{
		"cmd/aimebu/migration_v1.go net.DialTimeout":    {1, "production v1 probe retains its original dialer; TestMain replaces it"},
		"internal/server/request_size_test.go net.Dial": {1, "raw HTTP body test dials its own httptest listener"},
		"internal/testenv/testenv.go net.Dialer":        {1, "the guarded dialer checks the resolved peer in Control"},
		"scripts/e2e/driver/main.go net.Dial":           {1, "e2e driver selects its container address with a UDP route probe"},
	}
	seen := map[string]int{}
	cmd := exec.Command("git", "ls-files", "--cached", "--others", "--exclude-standard", "-z", "--", "*.go")
	cmd.Dir = root
	cmd.Env = cleanGitEnvironment()
	output, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, rel := range strings.Split(string(output), "\x00") {
		if !strings.HasSuffix(rel, ".go") || strings.Contains(rel, "/testdata/") {
			continue
		}
		path := filepath.Join(root, rel)
		if _, err := os.Stat(path); err != nil {
			continue
		}
		set := token.NewFileSet()
		file, err := parser.ParseFile(set, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(node ast.Node) bool {
			var selector *ast.SelectorExpr
			switch item := node.(type) {
			case *ast.SelectorExpr:
				if owner, ok := item.X.(*ast.Ident); ok && owner.Name == "net" && strings.HasPrefix(item.Sel.Name, "Dial") && item.Sel.Name != "Dialer" {
					selector = item
				}
			case *ast.CompositeLit:
				if selected, ok := item.Type.(*ast.SelectorExpr); ok && (selected.Sel.Name == "Transport" || selected.Sel.Name == "Dialer") {
					selector = selected
				}
			case *ast.CallExpr:
				if fn, ok := item.Fun.(*ast.Ident); ok && fn.Name == "new" && len(item.Args) == 1 {
					if selected, ok := item.Args[0].(*ast.SelectorExpr); ok && (selected.Sel.Name == "Transport" || selected.Sel.Name == "Dialer") {
						selector = selected
					}
				}
			}
			if selector == nil {
				return true
			}
			owner, ok := selector.X.(*ast.Ident)
			if !ok || owner.Name != "net" && owner.Name != "http" {
				return true
			}
			name := owner.Name + "." + selector.Sel.Name
			if name != "http.Transport" && name != "net.Dialer" && !strings.HasPrefix(name, "net.Dial") {
				return true
			}
			key := filepath.ToSlash(rel) + " " + name
			seen[key]++
			if _, ok := allowed[key]; !ok {
				t.Errorf("unguarded network constructor %s:%d: %s", rel, set.Position(node.Pos()).Line, name)
			}
			return true
		})
	}
	for key, entry := range allowed {
		if entry.reason == "" || seen[key] != entry.count {
			t.Errorf("network constructor exception %s: found %d, want %d; reason %q", key, seen[key], entry.count, entry.reason)
		}
	}
}

func TestTheEnvironmentIsolateSetsUpPassesCheck(t *testing.T) {
	if err := Check(); err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv("AIMEBU_DEV_SKIP_V1_PROBE"); got != "1" {
		t.Errorf("test v1 listener probe setting = %q, want 1", got)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range Variables {
		if name != "HOME" && !strings.HasPrefix(os.Getenv(name), home) {
			t.Errorf("%s = %q, want it under HOME %q", name, os.Getenv(name), home)
		}
	}
}

func TestIsolateScrubsInheritedCredentialsAndXDGPaths(t *testing.T) {
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(name, "AIMEBU_LIVE_") {
			t.Setenv(name, os.Getenv(name))
			if err := os.Unsetenv(name); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, name := range Variables {
		t.Setenv(name, os.Getenv(name))
	}
	for _, name := range []string{"OPENAI_API_KEY", "ANTHROPIC_AUTH_TOKEN", "OLLAMA_HOST", "OPENCODE_AUTH", "AWS_ACCESS_KEY_ID", "CUSTOM_ACCESS_TOKEN", "CUSTOM_KEY"} {
		t.Setenv(name, "host-value")
	}
	root, cleanup := Isolate()
	defer cleanup()
	for _, name := range Variables {
		if value := os.Getenv(name); value == "" || !strings.HasPrefix(value, root+string(filepath.Separator)) && value != root {
			t.Errorf("%s = %q, want a path under %q", name, value, root)
		}
	}
	for _, name := range []string{"OPENAI_API_KEY", "ANTHROPIC_AUTH_TOKEN", "OLLAMA_HOST", "OPENCODE_AUTH", "AWS_ACCESS_KEY_ID", "CUSTOM_ACCESS_TOKEN", "CUSTOM_KEY"} {
		if value, ok := os.LookupEnv(name); ok {
			t.Errorf("%s still inherited %q", name, value)
		}
	}
}

// The test lock applies AIMEBU_TEST_LOCK_QUIET, AIMEBU_TEST_LOCK_QUIET_TZ and AIMEBU_TEST_LOCK_HELD itself (core cap, slot, marker), and since
// per-machine quiet hours the supervisor puts them into a run_command environment; a test that inherited them would run under a window or a marker the
// test never asked for. AIMEBU_RUN_COMMAND says a process is a run_command job, which a test is not. AIMEBU_TEST_LOCK_PROBE_SECONDS is the fallback
// probe's bound in scripts/test-lock.sh: a test child that runs the script must not inherit the agent's override. A live run keeps them out too:
// they are not credentials.
func TestIsolateDropsTheTestLockEnvironment(t *testing.T) {
	for _, name := range Variables {
		t.Setenv(name, os.Getenv(name))
	}
	for _, live := range []bool{false, true} {
		if live {
			t.Setenv("AIMEBU_LIVE_CLAUDE_FORK", "1")
		}
		for name, value := range map[string]string{"AIMEBU_TEST_LOCK_QUIET": "22:00-09:00/2", "AIMEBU_TEST_LOCK_QUIET_TZ": "Europe/Prague", "AIMEBU_TEST_LOCK_HELD": "exclusive", "AIMEBU_TEST_LOCK_PROBE_SECONDS": "2", "AIMEBU_RUN_COMMAND": "1"} {
			t.Setenv(name, value)
		}
		_, cleanup := Isolate()
		for _, name := range []string{"AIMEBU_TEST_LOCK_QUIET", "AIMEBU_TEST_LOCK_QUIET_TZ", "AIMEBU_TEST_LOCK_HELD", "AIMEBU_TEST_LOCK_PROBE_SECONDS", "AIMEBU_RUN_COMMAND"} {
			if value, ok := os.LookupEnv(name); ok {
				t.Errorf("live=%t: %s still inherited %q", live, name, value)
			}
		}
		cleanup()
	}
}

func TestIsolateKeepsCredentialsForAnExplicitLiveRun(t *testing.T) {
	for _, name := range Variables {
		t.Setenv(name, os.Getenv(name))
	}
	t.Setenv("AIMEBU_LIVE_CLAUDE_FORK", "1")
	t.Setenv("AIMEBU_LIVE_CLAUDE_CREDENTIALS", "fixture-login-file")
	t.Setenv("ANTHROPIC_API_KEY", "fixture-key")
	t.Setenv("OLLAMA_HOST", "fixture-host")
	root, cleanup := Isolate()
	defer cleanup()
	for name, want := range map[string]string{
		"AIMEBU_LIVE_CLAUDE_FORK":        "1",
		"AIMEBU_LIVE_CLAUDE_CREDENTIALS": "fixture-login-file",
		"ANTHROPIC_API_KEY":              "fixture-key",
		"OLLAMA_HOST":                    "fixture-host",
	} {
		if got := os.Getenv(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	for _, name := range Variables {
		if value := os.Getenv(name); value == "" || !strings.HasPrefix(value, root+string(filepath.Separator)) && value != root {
			t.Errorf("%s = %q, want a path under %q", name, value, root)
		}
	}
}

func TestCheckRefusesConfiguredServerURL(t *testing.T) {
	t.Setenv("AIMEBU_URL", "http://127.0.0.1:9997")
	if err := Check(); err == nil || !strings.Contains(err.Error(), "AIMEBU_URL") {
		t.Fatalf("Check accepted a configured server URL: %v", err)
	}
}

func TestIsolateCanonicalizesSymlinkedTemporaryDirectory(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	for _, name := range append(append([]string{}, Variables...), "TMPDIR") {
		t.Setenv(name, os.Getenv(name))
	}
	t.Setenv("TMPDIR", link)
	root, cleanup := Isolate()
	defer cleanup()
	if got := os.TempDir(); got != real {
		t.Errorf("temporary directory = %q, want %q", got, real)
	}
	if got := filepath.Dir(root); got != real {
		t.Errorf("test home parent = %q, want %q", got, real)
	}
	if got := os.Getenv("HOME"); got != root {
		t.Errorf("HOME = %q, want %q", got, root)
	}
}

func TestGoCachesArePinnedBeforeHomeChanges(t *testing.T) {
	for _, name := range []string{"GOCACHE", "GOPATH", "GOMODCACHE"} {
		if value := os.Getenv(name); value == "" {
			t.Errorf("%s is empty after Isolate", name)
		}
	}
}

func TestPinGoCacheEnvUsesEffectiveGoSettings(t *testing.T) {
	bin := t.TempDir()
	root := t.TempDir()
	goCommand := filepath.Join(bin, "go")
	script := "#!/bin/sh\n[ \"$*\" = 'env GOCACHE GOPATH GOMODCACHE' ] || exit 2\nprintf '%s\\n%s\\n%s\\n' '" + filepath.Join(root, "build") + "' '" + filepath.Join(root, "path") + "' '" + filepath.Join(root, "modules") + "'\n"
	if err := WriteExecutable(goCommand, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	for _, name := range []string{"GOCACHE", "GOPATH", "GOMODCACHE"} {
		t.Setenv(name, "")
	}
	pinGoCacheEnv()
	for name, want := range map[string]string{"GOCACHE": filepath.Join(root, "build"), "GOPATH": filepath.Join(root, "path"), "GOMODCACHE": filepath.Join(root, "modules")} {
		if got := os.Getenv(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}

func TestRestrictPATHMarksHarnessDiscoveryAsRestricted(t *testing.T) {
	root := t.TempDir()
	t.Setenv("AIMEBU_TEST_RESTRICT_PATH", "")
	t.Setenv("PATH", os.Getenv("PATH")) // RestrictPATH sets PATH itself; this registers its restore
	RestrictPATH(root, "go")
	if got := os.Getenv("PATH"); got != filepath.Join(root, "bin") {
		t.Fatalf("restricted PATH = %q", got)
	}
	if got := os.Getenv("AIMEBU_TEST_RESTRICT_PATH"); got != "1" {
		t.Fatalf("restricted harness discovery = %q", got)
	}
}

func TestCheckRefusesAnythingOutsideTheTemporaryDirectory(t *testing.T) {
	outside := "/" // the root is never under a temporary directory
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		outside = filepath.Dir(home)
	}
	for _, name := range Variables {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, outside)
			if err := Check(); err == nil {
				t.Fatalf("Check accepted %s=%q", name, outside)
			}
		})
	}
	t.Run("unset data directories are fine, they follow HOME", func(t *testing.T) {
		for _, name := range Variables[1:] {
			t.Setenv(name, "")
		}
		if err := Check(); err != nil {
			t.Fatal(err)
		}
	})
}

func TestCheckFollowsSymlinksAndRefusesATemporaryRootItself(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", link)
	if err := Check(); err != nil {
		t.Fatalf("a symlink into the temporary directory was refused: %v", err)
	}
	// A symlink out of it is where the path really is.
	out := filepath.Join(t.TempDir(), "out")
	if err := os.Symlink("/", out); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", out)
	if err := Check(); err == nil {
		t.Fatal("a symlink out of the temporary directory was accepted")
	}
	t.Setenv("CODEX_HOME", os.TempDir())
	if err := Check(); err == nil {
		t.Fatal("the temporary directory itself is shared with everything else and is not an isolated home")
	}
}

// Every package that has tests isolates them: it has a TestMain, and that TestMain calls into this package. A new package without one
// would run its tests against the real home of whoever runs them, which is how a test once waited for the real v1 server's lock.
func TestEveryPackageWithTestsIsolatesThem(t *testing.T) {
	root := moduleRoot(t)
	var missing []string
	dirs := packageTestFiles(t, root)
	if len(dirs) < 10 {
		t.Fatalf("found only %d packages with tests under %s: the walk is broken", len(dirs), root)
	}
	self, _ := os.Getwd() // this package's own TestMain is the one that calls Main without a qualifier
	for dir, files := range dirs {
		if dir != self && !declaresIsolatingTestMain(t, files) {
			rel, _ := filepath.Rel(root, dir)
			missing = append(missing, rel)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Fatalf("packages with tests and no TestMain that calls testenv (add `func TestMain(m *testing.M) { testenv.Main(m) }`, or call testenv.Isolate in your own): %s", strings.Join(missing, ", "))
	}
}

// Git supplies both tracked tests and new, unignored tests. Review checkouts,
// build directories and other ignored files are not packages of this module.
func packageTestFiles(t *testing.T, root string) map[string][]string {
	t.Helper()
	cmd := exec.Command("git", "ls-files", "--cached", "--others", "--exclude-standard", "-z", "--", "*.go")
	cmd.Dir = root
	cmd.Env = cleanGitEnvironment()
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("list module Go files: %v", err)
	}
	dirs := map[string][]string{}
	for _, rel := range strings.Split(string(output), "\x00") {
		if !strings.HasSuffix(rel, "_test.go") {
			continue
		}
		parts := strings.Split(filepath.ToSlash(rel), "/")
		skip := false
		for _, part := range parts[:len(parts)-1] {
			if strings.HasPrefix(part, ".") || part == "testdata" || part == "node_modules" || part == "tmp" {
				skip = true
				break
			}
		}
		if skip {
			continue
		}
		path := filepath.Join(root, rel)
		if _, err := os.Stat(path); err != nil {
			continue // the index can still list a file deleted during local work
		}
		dirs[filepath.Dir(path)] = append(dirs[filepath.Dir(path)], path)
	}
	return dirs
}

func cleanGitEnvironment() []string {
	var env []string
	for _, variable := range os.Environ() {
		if !strings.HasPrefix(variable, "GIT_") {
			env = append(env, variable)
		}
	}
	return env
}

func TestPackageTestFilesSkipsHiddenAndGitIgnoredDirectories(t *testing.T) {
	root := t.TempDir()
	hiddenPath := filepath.Join(".rag"+"nar-cr", "x/internal/foo/foo_test.go")
	t.Setenv("GIT_DIR", filepath.Join(root, "foreign.git"))
	t.Setenv("GIT_INDEX_FILE", filepath.Join(root, "foreign-index"))
	cmd := exec.Command("git", "init", "-q", root)
	cmd.Env = cleanGitEnvironment()
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, output)
	}
	for path, body := range map[string]string{
		".gitignore":                 "ignored/\n",
		"internal/good/good_test.go": "package good\n",
		"internal/gone/gone_test.go": "package gone\n",
		hiddenPath:                   "package foo\n",
		"ignored/hidden_test.go":     "package ignored\n",
	} {
		full := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	add := exec.Command("git", "add", "internal/gone/gone_test.go")
	add.Dir = root
	add.Env = cleanGitEnvironment()
	if output, err := add.CombinedOutput(); err != nil {
		t.Fatalf("git add: %v: %s", err, output)
	}
	if err := os.Remove(filepath.Join(root, "internal/gone/gone_test.go")); err != nil {
		t.Fatal(err)
	}
	dirs := packageTestFiles(t, root)
	if len(dirs) != 1 || len(dirs[filepath.Join(root, "internal/good")]) != 1 {
		t.Fatalf("found test packages %v, want only internal/good", dirs)
	}
}

func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod above the test's directory")
		}
		dir = parent
	}
}

// declaresIsolatingTestMain parses the test files of one package directory for a TestMain whose body calls a function of this package.
func declaresIsolatingTestMain(t *testing.T, files []string) bool {
	t.Helper()
	fset := token.NewFileSet()
	for _, file := range files {
		parsed, err := parser.ParseFile(fset, file, nil, 0)
		if err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		alias := ""
		for _, spec := range parsed.Imports {
			if strings.Trim(spec.Path.Value, `"`) == "github.com/hrubymar10/aimebu/v2/internal/testenv" {
				alias = "testenv"
				if spec.Name != nil {
					alias = spec.Name.Name
				}
			}
		}
		for _, decl := range parsed.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Name.Name != "TestMain" || fn.Recv != nil || fn.Body == nil || alias == "" {
				continue
			}
			found := false
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				if call, ok := node.(*ast.CallExpr); ok {
					if selector, ok := call.Fun.(*ast.SelectorExpr); ok {
						if ident, ok := selector.X.(*ast.Ident); ok && ident.Name == alias && (selector.Sel.Name == "Main" || selector.Sel.Name == "Isolate") {
							found = true
						}
					}
				}
				return !found
			})
			if found {
				return true
			}
		}
	}
	return false
}

func TestPackageGuardRequiresAnIsolationCall(t *testing.T) {
	path := filepath.Join(t.TempDir(), "testmain_test.go")
	for _, tc := range []struct {
		call string
		want bool
	}{
		{"testenv.RestrictPATH(\"root\")", false},
		{"testenv.Main(m)", true},
		{"testenv.Isolate()", true},
	} {
		source := "package sample\nimport \"github.com/hrubymar10/aimebu/v2/internal/testenv\"\nfunc TestMain(m *testing.M) { " + tc.call + " }\n"
		if err := os.WriteFile(path, []byte(source), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := declaresIsolatingTestMain(t, []string{path}); got != tc.want {
			t.Errorf("TestMain call %q: guard = %v, want %v", tc.call, got, tc.want)
		}
	}
}

func TestIsolateForcesErrorReportingOff(t *testing.T) {
	if got := os.Getenv("AIMEBU_SENTRY_DSN"); got != "off" {
		t.Fatalf("the test environment must force AIMEBU_SENTRY_DSN=off, got %q", got)
	}
	t.Setenv("AIMEBU_SENTRY_DSN", "https://k@h.example/1")
	if Check() == nil {
		t.Fatal("Check must refuse a test environment where error reporting is not off")
	}
}

// A test that writes a file to run with os.WriteFile and an executable mode can fail with "text file busy" whenever another goroutine forks while the file is
// open for writing (or when it rewrites a launcher a process is running): it writes with WriteExecutable instead.
func TestNoTestWritesAnExecutableWithWriteFile(t *testing.T) {
	if found := executableWriteFileUses(moduleRoot(t)); len(found) > 0 {
		t.Fatalf("use testenv.WriteExecutable instead of os.WriteFile with an executable mode (it fails with ETXTBSY under parallel forks): %s", strings.Join(found, ", "))
	}
}

// executableWriteFileUses reports tracked test files that write an executable
// with os.WriteFile. If git is unavailable, it scans the module directory.
func executableWriteFileUses(root string) []string {
	pattern := regexp.MustCompile(`os\.WriteFile\([^\n]*, 0o?7(00|55)\)`)
	var found []string
	check := func(path string) {
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return
		}
		for number, line := range strings.Split(string(data), "\n") {
			if pattern.MatchString(line) {
				rel, _ := filepath.Rel(root, path)
				found = append(found, fmt.Sprintf("%s:%d", rel, number+1))
			}
		}
	}
	cmd := exec.Command("git", "ls-files", "--cached", "-z", "--", "*_test.go")
	cmd.Dir = root
	cmd.Env = cleanGitEnvironment()
	if output, err := cmd.Output(); err == nil {
		for _, rel := range strings.Split(string(output), "\x00") {
			if strings.HasSuffix(rel, "_test.go") {
				check(filepath.Join(root, rel))
			}
		}
		return found
	}
	_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if entry.IsDir() {
			if path != root && (strings.HasPrefix(entry.Name(), ".") || entry.Name() == "node_modules" || entry.Name() == "__others") {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(path, "_test.go") {
			check(path)
		}
		return nil
	})
	return found
}

// Directories that are not part of the module are not scanned, however many of them sit under the root; a real offender under internal/ still is.
func TestExecutableWriteScanSkipsDotDirectories(t *testing.T) {
	root := t.TempDir()
	bad := "package x\nfunc f() { _ = os.Write" + "File(p, b, 0" + "700) }\n"
	for _, dir := range []string{".review-cache/review/internal/x", ".aimebu/worktrees/x/internal/y", "web/node_modules/z"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, dir, "old_test.go"), []byte(bad), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if found := executableWriteFileUses(root); len(found) != 0 {
		t.Fatalf("skipped directories were scanned: %v", found)
	}
	if err := os.MkdirAll(filepath.Join(root, "internal/real"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "internal/real/bad_test.go"), []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	if found := executableWriteFileUses(root); len(found) != 1 || found[0] != filepath.Join("internal", "real", "bad_test.go")+":2" {
		t.Fatalf("found %v, want the one under internal/", found)
	}
}

func TestExecutableWriteScanOnlyChecksTrackedFiles(t *testing.T) {
	root := t.TempDir()
	init := exec.Command("git", "init", "-q", root)
	init.Env = cleanGitEnvironment()
	if output, err := init.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, output)
	}
	bad := "package x\nfunc f() { _ = os.Write" + "File(p, b, 0" + "700) }\n"
	for path, body := range map[string]string{
		".gitignore":                 "ignored/\n",
		"ignored/hidden_test.go":     bad,
		"internal/good/good_test.go": "package good\n",
		"internal/bad/bad_test.go":   bad,
	} {
		full := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if found := executableWriteFileUses(root); len(found) != 0 {
		t.Fatalf("untracked files were scanned: %v", found)
	}
	add := exec.Command("git", "add", "internal/bad/bad_test.go")
	add.Dir = root
	add.Env = cleanGitEnvironment()
	if output, err := add.CombinedOutput(); err != nil {
		t.Fatalf("git add: %v: %s", err, output)
	}
	if found := executableWriteFileUses(root); len(found) != 1 || found[0] != filepath.Join("internal", "bad", "bad_test.go")+":2" {
		t.Fatalf("found %v, want the tracked test", found)
	}
}

// WriteExecutable's file runs straight away, rewriting it while it runs works, and doing both from many goroutines that also start processes never fails.
func TestWriteExecutableNeverRaces(t *testing.T) {
	dir := t.TempDir()
	var wg sync.WaitGroup
	errs := make(chan error, 64)
	for worker := 0; worker < 16; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			path := filepath.Join(dir, fmt.Sprintf("script-%d", worker))
			for round := 0; round < 25; round++ {
				if err := WriteExecutable(path, []byte(fmt.Sprintf("#!/bin/sh\necho %d\n", round)), 0700); err != nil {
					errs <- err
					return
				}
				out, err := exec.Command(path).Output()
				if err != nil || strings.TrimSpace(string(out)) != fmt.Sprint(round) {
					errs <- fmt.Errorf("worker %d round %d: %q %v", worker, round, out, err)
					return
				}
			}
		}(worker)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

func TestIsolateDropsTheSystemAndGlobalGitConfig(t *testing.T) {
	if os.Getenv("GIT_CONFIG_NOSYSTEM") != "1" || os.Getenv("GIT_CONFIG_GLOBAL") == "" {
		t.Fatalf("git config is not isolated: NOSYSTEM=%q GLOBAL=%q", os.Getenv("GIT_CONFIG_NOSYSTEM"), os.Getenv("GIT_CONFIG_GLOBAL"))
	}
	t.Setenv("GIT_CONFIG_NOSYSTEM", "")
	if err := Check(); err == nil {
		t.Fatal("Check accepted an environment that reads the system git config")
	}
}

// Isolate clears the server policy switches a shell may export, so the tests
// that assume the default mode (remote machines disabled) are not disturbed.
func TestIsolateClearsTheRemoteMachinesSwitch(t *testing.T) {
	t.Setenv("AIMEBU_FORCE_ENABLE_REMOTE_MACHINES", "1")
	root, cleanup := Isolate()
	defer cleanup()
	if value := os.Getenv("AIMEBU_FORCE_ENABLE_REMOTE_MACHINES"); value != "" {
		t.Errorf("AIMEBU_FORCE_ENABLE_REMOTE_MACHINES = %q after Isolate, want unset", value)
	}
	if root == "" {
		t.Fatal("Isolate returned no root")
	}
}

// Isolate removes an agent's git guards (the checkout guard as environment git
// config and the commit guard's URL), in a live run too: with them, a test that
// commits in its temporary repository inherits whoever runs the tests' guard,
// whose hooks refuse the commit or post to the real server.
func TestIsolateDropsTheAgentGitGuards(t *testing.T) {
	t.Setenv("GIT_CONFIG_COUNT", "2")
	t.Setenv("GIT_CONFIG_KEY_0", "hook.aimebu-guard.event")
	t.Setenv("GIT_CONFIG_VALUE_0", "reference-transaction")
	t.Setenv("GIT_CONFIG_KEY_1", "hook.aimebu-guard.checkout")
	t.Setenv("GIT_CONFIG_VALUE_1", "/box/wt")
	t.Setenv("GIT_CONFIG_PARAMETERS", "'hook.aimebu-guard.event=reference-transaction'")
	t.Setenv("AIMEBU_GUARD_CHECKOUT", "/box/wt")
	t.Setenv("AIMEBU_COMMIT_GUARD_URL", "http://127.0.0.1:9997")
	t.Setenv("AIMEBU_GUARD_DEPTH", "99")
	Isolate()
	for _, name := range []string{"GIT_CONFIG_COUNT", "GIT_CONFIG_KEY_0", "GIT_CONFIG_VALUE_0", "GIT_CONFIG_KEY_1", "GIT_CONFIG_VALUE_1", "GIT_CONFIG_KEY_9", "GIT_CONFIG_VALUE_9", "GIT_CONFIG_PARAMETERS", "AIMEBU_GUARD_CHECKOUT", "AIMEBU_COMMIT_GUARD_URL", "AIMEBU_GUARD_DEPTH"} {
		if value := os.Getenv(name); value != "" {
			t.Errorf("%s = %q after Isolate, want unset", name, value)
		}
	}
}

// Isolate drops the own-worktree fact of the git guard's environment: the server exports AIMEBU_GUARD_OWN_WORKTREE into every job's
// environment (ownworktree.go, internal/adapter), and the shim and the checkout hook read it as a tri-state — unset or exactly 1 grants
// the reviewer the own-worktree exemption, any other set value (a 0, an empty one, garbage) closes it (gitshim.go, internal/adapter). A
// test that inherits the runner's value sees a fact that is not its own: the adapter's reviewer and checkout-guard tests expect the
// exemption the helper's own temporary root never grants, and fail with a guard refusal that names no line of the test, whenever the
// caller exports the variable — every gate script therefore had to unset it by hand.
func TestIsolateDropsTheOwnWorktreeGuardFact(t *testing.T) {
	t.Setenv("AIMEBU_GUARD_OWN_WORKTREE", "0")
	Isolate()
	if value := os.Getenv("AIMEBU_GUARD_OWN_WORKTREE"); value != "" {
		t.Errorf("AIMEBU_GUARD_OWN_WORKTREE = %q after Isolate, want unset", value)
	}
}

// Isolate strips the agent's git shim from PATH: an agent process has the shim first on PATH (gitShimEnv, internal/adapter/checkoutguard.go),
// so a test that runs git in its temporary repository would run the shim, which without its guard environment (dropped by Isolate) refuses —
// a failure with a guard message that names no line of the test. The failure mode itself: a fake shim directory first on PATH (the real shim
// carries the same `aimebu_git_shim()` marker line), a git command after Isolate must run the real git and succeed. The directory SHIMDIR
// names and one found by the marker alone both go.
func TestIsolateStripsTheGitShimFromPath(t *testing.T) {
	root := t.TempDir()
	shimDir := filepath.Join(root, "shimdir")
	markerDir := filepath.Join(root, "markerdir")
	for _, dir := range []string{shimDir, markerDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		script := "#!/bin/sh\naimebu_git_shim() {\necho 'fake shim refused' >&2\nexit 97\n}\naimebu_git_shim \"$@\"\n"
		if err := WriteExecutable(filepath.Join(dir, "git"), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", shimDir+string(filepath.ListSeparator)+markerDir+string(filepath.ListSeparator)+os.Getenv("PATH"))
	t.Setenv("AIMEBU_GUARD_SHIMDIR", shimDir)
	t.Setenv("AIMEBU_GUARD_REVIEWER", "1")
	Isolate()
	for _, name := range []string{"AIMEBU_GUARD_SHIMDIR", "AIMEBU_GUARD_REVIEWER"} {
		if value := os.Getenv(name); value != "" {
			t.Errorf("%s = %q after Isolate, want unset", name, value)
		}
	}
	for _, dir := range []string{shimDir, markerDir} {
		for _, entry := range filepath.SplitList(os.Getenv("PATH")) {
			if entry == dir {
				t.Errorf("the shim directory %s is still on PATH after Isolate", dir)
			}
		}
	}
	out, err := exec.Command("git", "version").CombinedOutput()
	if err != nil {
		t.Fatalf("git version after Isolate: %v: %s", err, out)
	}
}

// The fixed list of repository-local git variables matches what the installed git names, so an upgrade that adds one fails here.
func TestGitLocalEnvVarsMatchInstalledGit(t *testing.T) {
	out, err := exec.Command("git", "rev-parse", "--local-env-vars").CombinedOutput()
	if err != nil {
		t.Fatalf("git rev-parse --local-env-vars: %v: %s", err, out)
	}
	installed := strings.Fields(string(out))
	want := append([]string(nil), GitLocalEnvVars...)
	sort.Strings(installed)
	sort.Strings(want)
	if strings.Join(installed, "\n") != strings.Join(want, "\n") {
		t.Fatalf("GitLocalEnvVars = %v, installed git names %v", want, installed)
	}
}

// Isolate removes every repository-local git variable, including in a live run: a git hook exports GIT_DIR to the test process and a
// temporary repository test must not write into the repository the hook named.
func TestIsolateDropsGitLocalEnvVars(t *testing.T) {
	for _, live := range []bool{false, true} {
		name := "ordinary"
		if live {
			name = "live"
		}
		t.Run(name, func(t *testing.T) {
			if live {
				t.Setenv("AIMEBU_LIVE_TEST", "1")
			}
			for _, variable := range GitLocalEnvVars {
				t.Setenv(variable, "/box/foreign-git")
			}
			_, cleanup := Isolate()
			defer cleanup()
			for _, variable := range GitLocalEnvVars {
				if value := os.Getenv(variable); value != "" {
					t.Errorf("%s = %q after Isolate, want unset", variable, value)
				}
			}
		})
	}
}
