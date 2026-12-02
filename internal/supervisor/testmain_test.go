package supervisor

import (
	"fmt"
	"os"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

// Every test of this package runs with HOME and the data directories in a temporary root, never the real machine's.
func TestMain(m *testing.M) {
	// A test that sets CommandLogger to this binary runs it as the commands' log writer.
	if len(os.Args) > 1 && os.Args[1] == "command-log" {
		os.Exit(CommandLogMain(os.Args[2:], os.Stdin))
	}
	// A test that starts a command whose output must outlive its process group runs this binary as the holder.
	if len(os.Args) > 1 && os.Args[1] == "command-hold" {
		os.Exit(CommandHoldMain(os.Args[2:]))
	}
	home, cleanup := testenv.Isolate()
	// Harness discovery looks tools up on PATH: these tests ran the real claude, codex, opencode, pi and vibe, and their docker launchers, of whoever
	// ran them. A test that needs one puts its own fake on PATH.
	testenv.RestrictPATH(home)
	code := m.Run()
	cleanup()
	os.Exit(code)
}

// CommandHoldMain is `command-hold <pidfile>`: a process in a session of its own (it leaves the command's process group the moment it
// starts, so no group signal reaches it) that keeps the command's output pipe open and writes to it until the pipe is closed under it or
// it is killed: the survivor that holds a native command's end past its process group's death. It records its pid for the test's cleanup
// and stops on its own after a minute, so a failed run leaves nothing behind.
func CommandHoldMain(args []string) int {
	if len(args) != 1 {
		return 2
	}
	if _, err := syscall.Setsid(); err != nil {
		return 1
	}
	pid := os.Getpid()
	if err := os.WriteFile(args[0], []byte(strconv.Itoa(pid)), 0o644); err != nil {
		return 1
	}
	deadline := time.Now().Add(time.Minute)
	for time.Now().Before(deadline) {
		if _, err := fmt.Println("holder", pid); err != nil {
			return 0 // the pipe was closed under it: the supervisor's end moved on
		}
		time.Sleep(200 * time.Millisecond)
	}
	return 0
}
