package codex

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

func TestColdLaunchPassesAgentEffortPreference(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("script fixture")
	}
	for _, tc := range []struct {
		name    string
		effort  *string
		want    string
		notWant string
		refused string
	}{
		{name: "no preference", want: "exec\n", notWant: "model_reasoning_effort"},
		{name: "supported level", effort: strPtr("high"), want: "-c\nmodel_reasoning_effort=\"high\"\n"},
		{name: "unsupported level", effort: strPtr("max"), refused: `codex does not support reasoning effort "max" (supported: low, medium, high, xhigh)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			command := filepath.Join(root, "codex")
			argsPath := filepath.Join(root, "args")
			script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + argsPath + "\nprintf '%s\\n' '{\"type\":\"thread.started\",\"thread_id\":\"019e0000-0000-7000-8000-000000000001\"}' '{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":\"{\\\"messages\\\":[]}\"}}' '{\"type\":\"turn.completed\"}'\n"
			if err := testenv.WriteExecutable(command, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			a := &Adapter{Command: command, Variant: "docker"}
			spec := adapter.TurnSpec{TurnID: "turn-effort", Agent: adapter.AgentSpec{ID: "agt_effort", Tool: "codex", Variant: "docker", Model: "gpt-6-sol", Effort: tc.effort},
				CheckoutPath: root, VisibleCheckoutPath: "/workspace/project", Mode: adapter.ModeNormal, NotesJSON: json.RawMessage(`[]`),
				AgentTools: &adapter.AgentToolsAccess{AgentID: "agt_effort", ServerURL: "http://127.0.0.1:9897", Key: "aak_secret", Command: "/usr/bin/aimebu"}}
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
				t.Fatalf("exit=%+v err=%v", exit, err)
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
