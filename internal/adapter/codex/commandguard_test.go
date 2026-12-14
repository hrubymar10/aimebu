package codex

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

// nativeCodexDir runs one native turn and returns the private CODEX_HOME the turn was started with.
func nativeCodexDir(t *testing.T, patterns []string) string {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, "codex")
	script := "#!/bin/sh\ncat >/dev/null\n" +
		"printf '%s\\n' '{\"type\":\"thread.started\",\"thread_id\":\"thread-1\"}' '{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":\"{\\\"messages\\\":[]}\"}}' '{\"type\":\"turn.completed\"}'\n"
	if err := testenv.WriteExecutable(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	access := &adapter.AgentToolsAccess{AgentID: "agt_guard", ServerURL: "http://127.0.0.1:9897", Key: "aak_test", Command: "/usr/bin/aimebu"}
	a := &Adapter{Command: path, Variant: "native", AllowNative: true, RuntimeRoot: filepath.Join(root, "runtime")}
	spec := adapter.TurnSpec{TurnID: "guard", Agent: adapter.AgentSpec{ID: "agt_guard", Tool: "codex", Variant: "native", Model: "gpt-6-sol", CommandGuardPatterns: patterns},
		CheckoutPath: root, Mode: adapter.ModeNormal, AgentTools: access, NotesJSON: json.RawMessage(`[]`)}
	turn, err := a.Start(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	for range turn.Events() {
	}
	if _, err := turn.Wait(); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("agt_guard"))
	return filepath.Join(root, "runtime", hex.EncodeToString(sum[:]))
}

// A native turn writes the project's command guard into its private CODEX_HOME, where Codex reads its execpolicy rules: the literal leading
// tokens of each pattern, forbidden, and never a pattern that starts with a wildcard (Codex matches prefixes only).
func TestNativeTurnWritesTheCommandGuardRules(t *testing.T) {
	dir := nativeCodexDir(t, []string{"*cargo test*", "timeout -k 10 300 *"})
	rules, err := os.ReadFile(filepath.Join(dir, "rules", "aimebu-guard.rules"))
	if err != nil {
		t.Fatalf("the rules file was not written: %v", err)
	}
	if !strings.Contains(string(rules), `prefix_rule(pattern=["timeout", "-k", "10", "300"], decision="forbidden"`) {
		t.Fatalf("the prefix rule is missing:\n%s", rules)
	}
	if strings.Contains(string(rules), `["cargo"`) {
		t.Fatalf("a wildcard-leading pattern became a prefix rule:\n%s", rules)
	}
	if !strings.Contains(string(rules), "This command is blocked in the bash tool by the project's command guard") {
		t.Fatalf("the refusal is missing from the justification:\n%s", rules)
	}
}

// A project whose guard is emptied loses its rules file at the next turn: a stale rule would otherwise keep refusing commands after the person
// switched the guard off.
func TestEmptiedGuardRemovesTheRulesFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "runtime")
	if err := writeCommandGuardRules(dir, []string{"go test ./..."}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rules", "aimebu-guard.rules")
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the rules file was not written: %v", err)
	}
	if err := writeCommandGuardRules(dir, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("an emptied guard left %q: %v", path, err)
	}
}

// A warm Codex reads the rules file once, at startup like its config, so a changed guard has to end that process: the rules text is part of
// the warm fingerprint.
func TestWarmFingerprintCoversTheCommandGuard(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "sk-test-warm-key")
	root := t.TempDir()
	a := &Adapter{Command: filepath.Join(root, "codex"), Variant: "native", AllowNative: true, RuntimeRoot: filepath.Join(root, "runtime")}
	spec := adapter.TurnSpec{TurnID: "warm", Agent: adapter.AgentSpec{ID: "agt_warm", Tool: "codex", Variant: "native", Model: "gpt-6-sol"},
		CheckoutPath: root, Mode: adapter.ModeNormal, NotesJSON: json.RawMessage(`[]`)}
	first, err := a.WarmFingerprint(spec)
	if err != nil {
		t.Fatal(err)
	}
	spec.Agent.CommandGuardPatterns = []string{"go test ./..."}
	second, err := a.WarmFingerprint(spec)
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatal("a changed command guard left the warm fingerprint alone")
	}
}
