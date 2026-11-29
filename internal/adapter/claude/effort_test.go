package claude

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
		name     string
		effort   *string
		want     string
		notWant  string
		refused  bool
		refusals string
	}{
		{name: "no preference", want: "--model\nhaiku\n", notWant: "--effort"},
		{name: "supported level", effort: strPtr("high"), want: "--effort\nhigh\n"},
		{name: "unsupported level", effort: strPtr("max"), refused: true,
			refusals: `claude does not support reasoning effort "max" (supported: low, medium, high)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			command := filepath.Join(root, "claude")
			argsPath := filepath.Join(root, "args")
			script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + argsPath + "\nprintf '%s\\n' '{\"type\":\"result\",\"result\":\"{\\\"messages\\\":[]}\"}'\n"
			if err := testenv.WriteExecutable(command, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			spec := adapter.TurnSpec{TurnID: "turn-effort", Agent: adapter.AgentSpec{ID: "agt_effort", Tool: "claude", Model: "haiku", Effort: tc.effort},
				CheckoutPath: root, Mode: adapter.ModeNormal, NotesJSON: json.RawMessage(`[]`),
				AgentTools: &adapter.AgentToolsAccess{AgentID: "agt_effort", ServerURL: "http://127.0.0.1:9897", Key: "aak_secret", Command: "/usr/bin/aimebu"}}
			turn, err := (&Adapter{Command: command, AllowNative: true}).Start(context.Background(), spec)
			if tc.refused {
				if err == nil || !strings.Contains(err.Error(), tc.refusals) {
					t.Fatalf("refusal = %v, want %q", err, tc.refusals)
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
			if _, err := turn.Wait(); err != nil {
				t.Fatalf("wait: %v", err)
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
