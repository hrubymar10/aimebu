package codex

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

// A runtime directory an older build prepared can still carry the execpolicy rules file that build wrote into it, and Codex keeps reading
// it: every prepared turn deletes `rules/aimebu-guard.rules` from the agent's CODEX_HOME, whatever the turn's mode or guard setting, and
// removes the `rules` directory when the deletion leaves it empty — while a `rules` directory holding other files stays.
func TestPrepareRuntimeRemovesTheStaleGuardRules(t *testing.T) {
	a := &Adapter{Variant: "native", RuntimeRoot: t.TempDir()}
	spec := adapter.TurnSpec{TurnID: "stale-rules", Agent: adapter.AgentSpec{ID: "agt_stale", Model: "gpt-6-sol"}, Mode: adapter.ModeNormal, NotesJSON: json.RawMessage(`[]`)}
	dir, err := a.prepareRuntime(spec, userMCP{})
	if err != nil {
		t.Fatal(err)
	}
	rules := filepath.Join(dir, "rules")
	if err := os.MkdirAll(rules, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rules, "aimebu-guard.rules"), []byte("old rules\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.prepareRuntime(spec, userMCP{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(rules, "aimebu-guard.rules")); !os.IsNotExist(err) {
		t.Fatalf("the stale rules file survived runtime preparation: %v", err)
	}
	if _, err := os.Stat(rules); !os.IsNotExist(err) {
		t.Fatalf("the emptied rules directory survived runtime preparation: %v", err)
	}
	// A rules directory that holds other files keeps them, and loses only the guard's own file.
	if err := os.MkdirAll(rules, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rules, "aimebu-guard.rules"), []byte("old rules\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rules, "other.rules"), []byte("keep me\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.prepareRuntime(spec, userMCP{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(rules, "aimebu-guard.rules")); !os.IsNotExist(err) {
		t.Fatalf("the stale rules file survived runtime preparation: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(rules, "other.rules"))
	if err != nil || string(data) != "keep me\n" {
		t.Fatalf("an unrelated file in the rules directory was removed: %q %v", data, err)
	}
	// A fresh turn without a rules directory is unaffected: preparation does not create one.
	fresh := &Adapter{Variant: "native", RuntimeRoot: t.TempDir()}
	freshDir, err := fresh.prepareRuntime(spec, userMCP{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(freshDir, "rules")); !os.IsNotExist(err) {
		t.Fatalf("runtime preparation invented a rules directory: %v", err)
	}
}
