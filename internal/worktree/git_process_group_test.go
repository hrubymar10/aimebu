package worktree

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

// fakeGitBackgroundChild puts a fake git first on PATH. It answers the filter-config read as "no filters" and, for every other call,
// starts a background sleeper child in the same process group and records both pids. In "wait" mode the fake git stays alive until it is
// killed; in "leave" mode it exits successfully while the sleeper keeps the inherited output pipe open.
func fakeGitBackgroundChild(t *testing.T, mode string) string {
	t.Helper()
	probe := t.TempDir()
	bin := t.TempDir()
	script := "#!/bin/sh\n" +
		"case \" $* \" in\n" +
		"*\" config \"*) exit 1 ;;\n" +
		"esac\n" +
		"echo $$ > \"$FAKE_GIT_PROBE/leader\"\n" +
		"sleep 60 &\n" +
		"echo $! > \"$FAKE_GIT_PROBE/child\"\n"
	if mode == "wait" {
		script += "wait\n"
	} else {
		script += "exit 0\n"
	}
	if err := testenv.WriteExecutable(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_GIT_PROBE", probe)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return probe
}

func waitProbePID(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		data, err := os.ReadFile(path)
		if err == nil {
			if pid, convErr := strconv.Atoi(strings.TrimSpace(string(data))); convErr == nil && pid > 0 {
				return pid
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("fake git did not record %s", filepath.Base(path))
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func killProbePIDs(leader, child int) {
	// Individual pids only: on the unfixed parent the fake git is in the test's own process group.
	for _, pid := range []int{child, leader} {
		if pid > 0 {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
}

func waitProcessGone(t *testing.T, what string, pid int, group bool) {
	t.Helper()
	target := pid
	if group {
		target = -pid
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		err := syscall.Kill(target, 0)
		if errors.Is(err, syscall.ESRCH) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s %d still exists after the git call returned (kill(0) error: %v)", what, pid, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Cancelling or timing out a host-side worktree git call must end the background child the git process started, so the call returns
// promptly even though the child inherited the output pipes.
func TestHostGitProcessGroupIsKilledOnCancelAndDeadline(t *testing.T) {
	for _, tc := range []struct {
		name    string
		timeout time.Duration
	}{
		{"cancel", 0},
		{"deadline", 2 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probe := fakeGitBackgroundChild(t, "wait")
			var ctx context.Context
			var cancel context.CancelFunc
			if tc.timeout > 0 {
				ctx, cancel = context.WithTimeout(context.Background(), tc.timeout)
			} else {
				ctx, cancel = context.WithCancel(context.Background())
			}
			defer cancel()
			cmd := GitCommand(ctx, t.TempDir(), "status", "--porcelain")
			done := make(chan error, 1)
			go func() {
				_, err := cmd.CombinedOutput()
				done <- err
			}()
			leader := waitProbePID(t, filepath.Join(probe, "leader"))
			child := waitProbePID(t, filepath.Join(probe, "child"))
			t.Cleanup(func() { killProbePIDs(leader, child) })
			if tc.timeout == 0 {
				cancel()
			} else {
				<-ctx.Done()
			}
			start := time.Now()
			var err error
			select {
			case err = <-done:
			case <-time.After(3 * time.Second):
				t.Fatalf("git call did not return after its context ended: the background child held the output pipe")
			}
			if err == nil {
				t.Fatalf("git call succeeded after its context ended")
			}
			if elapsed := time.Since(start); elapsed > 2*time.Second {
				t.Fatalf("git call returned %s after its context ended, want a prompt process-group kill", elapsed)
			}
			waitProcessGone(t, "process group", leader, true)
			waitProcessGone(t, "background child", child, false)
		})
	}
}

// A git call that exits successfully must not wait forever for an output pipe held by a background child.
func TestHostGitWaitDelayBoundsOutputHeldByDetachedChild(t *testing.T) {
	probe := fakeGitBackgroundChild(t, "leave")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := GitCommand(ctx, t.TempDir(), "status", "--porcelain")
	start := time.Now()
	done := make(chan error, 1)
	go func() {
		_, err := cmd.CombinedOutput()
		done <- err
	}()
	leader := waitProbePID(t, filepath.Join(probe, "leader"))
	child := waitProbePID(t, filepath.Join(probe, "child"))
	t.Cleanup(func() { killProbePIDs(leader, child) })
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatalf("git call with a successful exit did not return while a background child held its output pipe")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("git call waited %s for a background child's output pipe, want a WaitDelay bound", elapsed)
	}
}
