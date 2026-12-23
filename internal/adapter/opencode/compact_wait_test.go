package opencode

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/testenv"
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

// The server's end can land in the same select round as the context's
// deadline (the deadline kills the server through exec), so both cases of
// awaitServer's select are ready at once and the winner is random. The
// context's own cause is what the caller classifies, so it must win: over
// enough runs the wait that reports the server's end instead is red.
func TestAwaitServerReportsTheContextOverTheServerEnd(t *testing.T) {
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = read.Close(); _ = write.Close() })
	// An already-closed stdout: the scanner ends at once, so the end and the
	// context are both ready before the first select.
	_ = write.Close()
	var tail adapter.StderrTail
	tail.Write([]byte("opencode: address already in use\n"))
	for i := 0; i < 100; i++ {
		base, err := awaitServer(cancelledContext(t), read, &tail)
		if base != "" {
			t.Fatalf("run %d: base = %q, want none", i, base)
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("run %d: error = %v, want the context's cause", i, err)
		}
		// A fresh pipe reader per run: the drained reader would report EOF
		// forever, which is the state under test anyway, so reuse is fine.
	}
}

// The launcher's end can land in the same select round as the context's
// deadline, so both cases of the driver's wait are ready at once and the
// winner is random. The context's own cause is what the caller classifies, so
// it must win: over enough runs the wait that reports the launcher's exit
// instead is red.
func TestRunCompactDriverReportsTheContextOverTheLauncherEnd(t *testing.T) {
	root := t.TempDir()
	script := filepath.Join(root, "launcher")
	// The launcher ends at once with no result line: its exit is ready in the
	// same round as the already-done context.
	if err := testenv.WriteExecutable(script, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	spec := adapter.TurnSpec{
		TurnID:       "turn_compact_docker",
		Agent:        adapter.AgentSpec{ID: "agt_compact_docker", Tool: "opencode", Variant: "docker", Model: "test/test"},
		CheckoutPath: root,
		Mode:         adapter.ModeNormal,
	}
	env := []string{"PATH=" + os.Getenv("PATH")}
	for i := 0; i < 100; i++ {
		_, err := runCompactDriver(cancelledContext(t), spec, script, env)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("run %d: error = %v, want the context's cause", i, err)
		}
	}
}

// A launcher that fails on its own, with no cause on the context, keeps its
// own failure: the context's cause wins only when there is one.
func TestRunCompactDriverKeepsTheLauncherFailure(t *testing.T) {
	root := t.TempDir()
	script := filepath.Join(root, "launcher")
	if err := testenv.WriteExecutable(script, []byte("#!/bin/sh\nexit 7\n"), 0700); err != nil {
		t.Fatal(err)
	}
	spec := adapter.TurnSpec{
		TurnID:       "turn_compact_docker",
		Agent:        adapter.AgentSpec{ID: "agt_compact_docker", Tool: "opencode", Variant: "docker", Model: "test/test"},
		CheckoutPath: root,
		Mode:         adapter.ModeNormal,
	}
	env := []string{"PATH=" + os.Getenv("PATH")}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err := runCompactDriver(ctx, spec, script, env)
	if err == nil || errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "exit 7") {
		t.Fatalf("error = %v, want the launcher's own failure", err)
	}
}

// The launcher's end can land in the same select round as the context's end,
// and the round's winner is random. When the launcher's end wins, its channel
// is drained — the one value it will ever carry is gone — and the launcher is
// already reaped, so the wait must answer the context's cause at once: a stop
// here could only wait on the drained channel and never return.
func TestWaitCompactLauncherEndReportsTheContextOverAConsumedLauncherEnd(t *testing.T) {
	root := t.TempDir()
	script := filepath.Join(root, "launcher")
	if err := testenv.WriteExecutable(script, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 100; i++ {
		cmd := exec.Command(script)
		// The stop kills the launcher's own process group, never the test's.
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		ended := make(chan struct{})
		go func() { done <- cmd.Wait(); close(ended) }()
		<-ended // the launcher's end now sits in the channel's buffer
		ctx, cancel := context.WithCancel(context.Background())
		// Both cases of the wait's select are ready at once, so the winner is
		// random: over enough runs the launcher's end wins and the drained
		// channel is what a stop would wait on.
		cancel()
		waited := make(chan error, 1)
		go func() { waited <- waitCompactLauncherEnd(ctx, cmd, done, 100*time.Millisecond) }()
		select {
		case err := <-waited:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("run %d: error = %v, want the context's cause", i, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("run %d: the wait did not return; it blocked on the launcher end its select already consumed", i)
		}
	}
}
