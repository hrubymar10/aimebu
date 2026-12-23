package opencode

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

// cancelledContext is a context whose cause is already set, the way a
// deadline the caller armed is set by the time the wait observes an end that
// the deadline itself caused.
func cancelledContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

// The server's end can be observed while the context is already done (an
// exec.CommandContext deadline kills the server), and the two can be observed
// at once: the context's own cause is what the caller classifies, so it wins
// over the end in every branch of the wait.
func TestAwaitServerWaitReportsTheContextOverTheServerEnd(t *testing.T) {
	tail := &adapter.StderrTail{}
	found := make(chan string, 1)
	found <- ""
	done := make(chan struct{})
	close(done)
	base, err := awaitServerWait(cancelledContext(t), found, done, tail)
	if base != "" {
		t.Fatalf("base = %q, want none", base)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want the context's cause", err)
	}
}

func TestAwaitServerWaitKeepsTheServerEndWithoutACause(t *testing.T) {
	tail := &adapter.StderrTail{}
	tail.Write([]byte("opencode: address already in use\n"))
	found := make(chan string, 1)
	found <- ""
	done := make(chan struct{})
	close(done)
	// The server's end lands in both end branches (the scanner that reports
	// the address is also what observes the end), so either wording is the
	// server's own failure; the context's cause is what must not appear.
	_, err := awaitServerWait(context.Background(), found, done, tail)
	if err == nil || errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "OpenCode compaction server") {
		t.Fatalf("error = %v, want the server's own failure", err)
	}
}

func TestAwaitServerWaitReportsTheContextWhenTheServerEnds(t *testing.T) {
	tail := &adapter.StderrTail{}
	done := make(chan struct{})
	close(done)
	_, err := awaitServerWait(cancelledContext(t), make(chan string, 1), done, tail)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want the context's cause", err)
	}
}

// The launcher's end can be observed while the context is already done: the
// context's own cause is what the caller classifies, so it wins over the
// launcher's exit.
func TestWaitCompactLauncherEndReportsTheContextOverTheLauncherEnd(t *testing.T) {
	done := make(chan error, 1)
	done <- errors.New("exit status 3")
	err := waitCompactLauncherEnd(cancelledContext(t), &exec.Cmd{}, done, time.Second)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want the context's cause", err)
	}
}

func TestWaitCompactLauncherEndKeepsTheLauncherEnd(t *testing.T) {
	done := make(chan error, 1)
	done <- errors.New("exit status 3")
	err := waitCompactLauncherEnd(context.Background(), &exec.Cmd{}, done, time.Second)
	if err == nil || !strings.Contains(err.Error(), "exit status 3") {
		t.Fatalf("error = %v, want the launcher's own exit", err)
	}
}

func TestWaitCompactLauncherEndReportsTheContextAndStopsTheLauncher(t *testing.T) {
	cmd := exec.Command("sleep", "30")
	// The launcher's group is its own (Setpgid, in runCompactDriver): the
	// stop signals the group, not this test's group.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Skipf("sleep is unavailable: %v", err)
	}
	done := make(chan error, 1)
	waited := make(chan struct{})
	go func() {
		done <- cmd.Wait()
		close(waited)
	}()
	err := waitCompactLauncherEnd(cancelledContext(t), cmd, done, 5*time.Second)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want the context's cause", err)
	}
	select {
	case <-waited:
	case <-time.After(5 * time.Second):
		t.Fatal("the launcher was not stopped")
	}
}
