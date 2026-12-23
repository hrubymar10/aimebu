package main

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/freespace"
	"github.com/hrubymar10/aimebu/v2/internal/supervisor"
	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

var packageTestRoot string

// TestMain keeps every test of this package off the real machine (see internal/testenv). Most tests set their own environment, but one
// that does not would read and write the person's real ~/.aimebu, ~/.claude and ~/.codex, take the blocking lock on the real v1 switcher
// (which a running v1 server holds for as long as it works, and the test then waits for it, at 0% CPU, with nothing printed), and read
// their credentials.
func TestMain(m *testing.M) {
	// Helper processes run main() before testenv.Isolate, so they need the
	// test-only roomy disk seam set here.
	freespace.UseRoomyTestVolume()
	// A long command a supervisor of this test binary runs writes its log through the binary (`command-log`): that, and nothing else.
	if len(os.Args) > 1 && os.Args[1] == "command-log" {
		os.Exit(supervisor.CommandLogMain(os.Args[2:], os.Stdin))
	}
	// `server start` runs this test binary as the detached server (see daemon_test.go): it already has the parent test's isolated
	// environment, so it runs the command line it was given and nothing else.
	if os.Getenv(daemonHelperEnv) == "1" {
		// The test that started this server may die without cleaning up (a timeout kills the whole test binary); a server left behind keeps
		// whatever it inherited and its port, so it goes when its test process does.
		if watched, err := strconv.Atoi(os.Getenv(daemonWatchEnv)); err == nil && watched > 0 {
			go func() {
				for {
					time.Sleep(500 * time.Millisecond)
					if err := syscall.Kill(watched, 0); errors.Is(err, syscall.ESRCH) {
						os.Exit(1)
					}
				}
			}()
		}
		main()
		return
	}
	root, cleanup := testenv.Isolate()
	legacyDialTimeout = testenv.GuardedDialTimeout
	// A server a test starts in this process runs no local supervisor unless the test asks for one (useLocalSupervisor): the supervisor is a
	// process of its own, and without that helper it would be this test binary run again.
	_ = os.Unsetenv("AIMEBU_SUPERVISOR")
	_ = os.Setenv("AIMEBU_EMBEDDED_SUPERVISOR", "0")
	// A test that turns the local supervisor on without useLocalSupervisor or daemonFixture would start this test binary again as the
	// supervisor, running the whole suite in a process nobody waits for: it fails instead.
	daemonExecutable = func() (string, error) {
		return "", errors.New("this test starts a local supervisor or server process without useLocalSupervisor or daemonFixture")
	}
	packageTestRoot = root
	// The tests that start a server run its supervisor's harness discovery: without this they ran the real claude, codex, opencode, pi and vibe
	// of whoever ran them, their docker launchers and docker itself. A test that needs a tool puts its own fake on PATH.
	testenv.RestrictPATH(root)
	// Docker is never contacted by a test unless it replaces this itself: the check runs `docker info`, which on a machine with Docker
	// Desktop stopped can take a long time, and which tells nothing about the code under test.
	dockerReachable = func() bool { return false }
	code := m.Run()
	cleanup()
	os.Exit(code)
}

// The defaults every command falls back to (no variable set by the test) stay under the temporary root.
func TestDefaultPathsStayUnderTemporaryRoot(t *testing.T) {
	root, err := filepath.EvalSymlinks(packageTestRoot)
	if err != nil {
		t.Fatal(err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	config, err := resolveServerConfig()
	if err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{"home": home, "server root": config.root, "CODEX_HOME": os.Getenv("CODEX_HOME"), "CLAUDE_CONFIG_DIR": os.Getenv("CLAUDE_CONFIG_DIR"), "AIMEBU_CONFIG_DIR": os.Getenv("AIMEBU_CONFIG_DIR")} {
		abs, err := filepath.Abs(path)
		if err != nil {
			t.Fatal(err)
		}
		if resolved, err := filepath.EvalSymlinks(filepath.Dir(abs)); err == nil {
			abs = filepath.Join(resolved, filepath.Base(abs))
		}
		if rel, err := filepath.Rel(root, abs); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			t.Fatalf("%s escaped the test root: %q (root %q)", name, path, root)
		}
	}
}
