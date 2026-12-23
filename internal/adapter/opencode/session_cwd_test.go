package opencode

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

// A stored session directory that still names the checkout resumes; one that
// is gone, or that resolves somewhere else, cannot: the turn starts fresh
// without -s and says so in its exit, which the server answers with the
// native_session_reset notice.

func sessionCwdSpec(t *testing.T, checkout, stored string) adapter.TurnSpec {
	t.Helper()
	s := spec(t, checkout)
	s.NativeSessionStarted, s.NativeSessionHandle, s.NativeSessionCWD = true, testSession, stored
	return s
}

func TestSessionCwdAliasResumes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink fixture")
	}
	root := t.TempDir()
	path, record := script(t, root, "cat "+fixture(t, "ok.jsonl")+"\n")
	checkout := t.TempDir()
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(checkout, alias); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	a := &Adapter{Command: path, RuntimeRoot: filepath.Join(root, "runtime")}
	_, exit, err := drain(t, mustStart(t, a, sessionCwdSpec(t, checkout, alias)))
	if err != nil || !exit.TerminalEvent {
		t.Fatalf("exit=%+v err=%v", exit, err)
	}
	if exit.SessionRecreated {
		t.Fatalf("an alias of the same directory must resume: exit=%+v", exit)
	}
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "[-s]["+testSession+"]") {
		t.Fatalf("resumed turn lost -s:\n%s", data)
	}
}

func TestSessionCwdLostStartsFreshAndSaysSo(t *testing.T) {
	root := t.TempDir()
	path, record := script(t, root, "cat "+fixture(t, "ok.jsonl")+"\n")
	checkout := t.TempDir()
	for _, tc := range []struct {
		name   string
		stored func() string
	}{
		{"gone", func() string { return filepath.Join(root, "vanished") }},
		{"elsewhere", func() string { return t.TempDir() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := &Adapter{Command: path, RuntimeRoot: filepath.Join(root, "runtime")}
			events, exit, err := drain(t, mustStart(t, a, sessionCwdSpec(t, checkout, tc.stored())))
			if err != nil || !exit.TerminalEvent {
				t.Fatalf("exit=%+v err=%v", exit, err)
			}
			if !exit.SessionRecreated {
				t.Fatalf("exit must say the session was recreated: %+v", exit)
			}
			var started int
			var recreated bool
			for _, event := range events {
				if event.Kind == adapter.EventNativeSessionStarted {
					started++
					recreated = event.NativeSessionRecreated
				}
			}
			if started != 1 {
				t.Fatalf("fresh turn reported its session %d times", started)
			}
			if !recreated {
				t.Fatal("the recreated turn's fresh report must carry the recreated marker")
			}
			data, err := os.ReadFile(record)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(data), "[-s]") {
				t.Fatalf("fresh turn must not resume:\n%s", data)
			}
		})
	}
}

// The reactive safety net: a started turn that dies before the harness said
// anything about a session gets the same treatment, once, from its exit; a
// signal exit or a fresh turn's failure does not.
func TestStartedTurnDyingQuietlySaysTheSessionWasLost(t *testing.T) {
	root := t.TempDir()
	checkout := t.TempDir()
	for _, tc := range []struct {
		name    string
		body    string
		started bool
		want    bool
	}{
		{"exit 1 quietly", "exit 1", true, true},
		{"killed", "kill -9 $$", true, false},
		{"exit 1 after output", "printf '%s\\n' '{\"type\":\"step_start\",\"sessionID\":\"" + testSession + "\"}'; exit 1", true, false},
		{"fresh turn fails", "exit 1", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, _ := script(t, root, tc.body+"\n")
			a := &Adapter{Command: path, RuntimeRoot: filepath.Join(root, "runtime")}
			s := spec(t, checkout)
			if tc.started {
				s.NativeSessionStarted, s.NativeSessionHandle, s.NativeSessionCWD = true, testSession, checkout
			}
			_, exit, err := drain(t, mustStart(t, a, s))
			if err != nil {
				t.Fatal(err)
			}
			if exit.SessionRecreated != tc.want {
				t.Fatalf("exit=%+v, session_recreated want %t", exit, tc.want)
			}
		})
	}
}

func mustStart(t *testing.T, a *Adapter, s adapter.TurnSpec) adapter.Turn {
	t.Helper()
	turn, err := a.Start(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	return turn
}
