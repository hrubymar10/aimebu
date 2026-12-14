package claude

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

// guardArgs runs one turn with a fake Claude that records its arguments.
func guardArgs(t *testing.T, mode adapter.Mode, patterns []string) []string {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, "claude")
	argsPath := filepath.Join(root, "args")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + argsPath + "\ncat >/dev/null\n" +
		"printf '%s\\n' '{\"type\":\"system\",\"subtype\":\"init\",\"session_id\":\"session-1\"}' '{\"type\":\"result\",\"result\":\"{\\\"messages\\\":[]}\"}'\n"
	if err := testenv.WriteExecutable(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	access := &adapter.AgentToolsAccess{AgentID: "agt_test", ServerURL: "http://127.0.0.1:9897", Key: "aak_test", Command: "/usr/bin/aimebu"}
	spec := adapter.TurnSpec{TurnID: "guard", Agent: adapter.AgentSpec{ID: "agt_test", Tool: "claude", Variant: "native", Model: "haiku", CommandGuardPatterns: patterns},
		CheckoutPath: root, Mode: mode, AgentTools: access, NativeSessionHandle: "session-1", NotesJSON: json.RawMessage(`[]`)}
	turn, err := (&Adapter{Command: path, Variant: "native", AllowNative: true}).Start(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	for range turn.Events() {
	}
	if _, err := turn.Wait(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(argsPath)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
}

// A normal turn carries the project's command guard as `Bash(<pattern>)` entries on the existing --disallowedTools value, so a denied bash call
// never starts; a project with no pattern passes that value unchanged.
func TestNormalTurnCarriesTheProjectCommandGuard(t *testing.T) {
	args := guardArgs(t, adapter.ModeNormal, []string{"*cargo test*", "timeout -k 10 300 *"})
	got := flagValue(t, args, "--disallowedTools")
	want := legacyToolsRule + ",Monitor,Bash(*cargo test*),Bash(timeout -k 10 300 *)"
	if got != want {
		t.Fatalf("--disallowedTools = %q, want %q", got, want)
	}
	if args := guardArgs(t, adapter.ModeNormal, nil); flagValue(t, args, "--disallowedTools") != legacyToolsRule+",Monitor" {
		t.Fatalf("a project with no guard changed --disallowedTools: %q", flagValue(t, args, "--disallowedTools"))
	}
}

// A diagnostic turn denies bash and the editing tools outright and never gets a guard entry, whatever the project's setting says.
func TestDiagnosticTurnCarriesNoGuard(t *testing.T) {
	args := guardArgs(t, adapter.ModeDiagnostic, []string{"*cargo test*"})
	if got := flagValue(t, args, "--disallowedTools"); got != "Bash,Edit,Write" {
		t.Fatalf("--disallowedTools = %q", got)
	}
}
