package pi

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

func TestLaunchPassesAgentEffortPreference(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("script fixture")
	}
	for _, tc := range []struct {
		name      string
		effort    *string
		want      string
		notWant   string
		refused   string
		switchEnv string
	}{
		{name: "no preference", want: "--model\n", notWant: "--thinking"},
		{name: "supported level", effort: strPtr("high"), want: "--thinking\nhigh\n"},
		{name: "unsupported level", effort: strPtr("ultra"), refused: `pi does not support reasoning effort "ultra" (supported: off, minimal, low, medium, high, xhigh, max)`},
		// The switch is the server's alone: a supervisor whose own environment
		// says off still passes the effort its delivery carries, because
		// dropping it there would silently run at another level (contract 4.1).
		{name: "supervisor switch off still passes the delivery's effort", effort: strPtr("high"), switchEnv: "0", want: "--thinking\nhigh\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.switchEnv != "" {
				t.Setenv("AIMEBU_EFFORT", tc.switchEnv)
			}
			root := t.TempDir()
			command := filepath.Join(root, "pi")
			argsPath := filepath.Join(root, "args")
			fixture, err := filepath.Abs(filepath.Join("testdata", "print.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + argsPath + "\ncat >/dev/null\ncat " + fixture + "\n"
			if err := testenv.WriteExecutable(command, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			a := &Adapter{Command: command, Variant: "native", AllowNative: true, RuntimeRoot: filepath.Join(root, "runtime")}
			spec := adapter.TurnSpec{TurnID: "turn-effort", Agent: adapter.AgentSpec{ID: "agt_effort", Tool: "pi", Model: "ollama-cloud/gemma4:31b", Effort: tc.effort},
				CheckoutPath: root, AgentTools: testToolsConfig(t, "agt_effort"), NativeSessionHandle: testSession,
				Mode: adapter.ModeNormal, NotesJSON: json.RawMessage(`[]`)}
			turn, err := a.Start(context.Background(), spec)
			if tc.refused != "" {
				if err == nil || !strings.Contains(err.Error(), tc.refused) {
					t.Fatalf("refusal = %v, want %q", err, tc.refused)
				}
				if _, statErr := os.Stat(argsPath); !os.IsNotExist(statErr) {
					t.Fatalf("the harness was started despite the refusal: %v", statErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			for range turn.Events() {
			}
			if exit, err := turn.Wait(); err != nil || !exit.TerminalEvent {
				t.Fatalf("exit=%+v error=%v", exit, err)
			}
			args, err := os.ReadFile(argsPath)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(args), tc.want) {
				t.Fatalf("missing %q in %q", tc.want, args)
			}
			if tc.notWant != "" && strings.Contains(string(args), tc.notWant) {
				t.Fatalf("unexpected %q in %q", tc.notWant, args)
			}
		})
	}
}

func strPtr(value string) *string { return &value }
