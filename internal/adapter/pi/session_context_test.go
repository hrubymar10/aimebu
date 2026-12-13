package pi

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

// The stored size is the newest measured prompt in the session file: the uncached input plus the cache reads and
// writes of the last assistant message that carries usage.
func TestStoredSessionTokensReadsTheNewestUsage(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "2026-12-13T11-17-07-149Z_"+testSession+".jsonl")
	lines := []string{
		`{"type":"session","version":3,"id":"` + testSession + `"}`,
		`{"type":"model_change","id":"84b7367e","provider":"example","modelId":"example-model"}`,
		`{"type":"message","id":"b848053d","message":{"role":"system","content":""}}`,
		`{"type":"message","id":"m1","message":{"role":"assistant","usage":{"input":19529,"output":230,"cacheRead":0,"cacheWrite":0}}}`,
		`{"type":"message","id":"m2","message":{"role":"assistant","usage":{"input":716,"output":131,"cacheRead":64512,"cacheWrite":4096}}}`,
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	used, ok := storedSessionTokens(dir, testSession)
	if !ok || used != 716+64512+4096 {
		t.Fatalf("used=%d ok=%t, want %d", used, ok, 716+64512+4096)
	}
}

// A session file without a measured prompt, an unreadable one, and a missing one are all unknown: the check cannot run.
func TestStoredSessionTokensUnknownSizes(t *testing.T) {
	dir := t.TempDir()
	if _, ok := storedSessionTokens(dir, testSession); ok {
		t.Fatal("a directory without a session file is not a size")
	}
	path := filepath.Join(dir, "2026-12-13T11-17-07-149Z_"+testSession+".jsonl")
	if err := os.WriteFile(path, []byte("{\"type\":\"session\"}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, ok := storedSessionTokens(dir, testSession); ok {
		t.Fatal("a session without usage is not a size")
	}
	if err := os.WriteFile(path, []byte("{\"type\":\"message\",\"message\":{\"role\":\"assistant\",\"usage\":{\"input\":0,\"cacheRead\":0,\"cacheWrite\":0}}}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, ok := storedSessionTokens(dir, testSession); ok {
		t.Fatal("a session whose usage is all zeros is not a size")
	}
	if err := os.WriteFile(path, []byte("not json\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, ok := storedSessionTokens(dir, testSession); ok {
		t.Fatal("an unreadable session is not a size")
	}
	// A handle with a glob metacharacter must not widen the search.
	if _, ok := storedSessionTokens(dir, "*"); ok {
		t.Fatal("a metacharacter handle must not match")
	}
}

// The declared window is the matched model entry's contextWindow: an exact provider/model id wins over a bare id.
func TestDeclaredModelWindow(t *testing.T) {
	catalog := []byte(`{"providers":{"prov-a":{"models":[{"id":"small","contextWindow":262144},{"id":"big","contextWindow":900000}]},"prov-b":{"models":[{"id":"big","contextWindow":1000}]}}}`)
	if window, key, ok := declaredModel(catalog, "prov-a/big"); !ok || window != 900000 || key != "prov-a/big" {
		t.Fatalf("exact match: window=%d key=%q ok=%t", window, key, ok)
	}
	if window, key, ok := declaredModel(catalog, "big"); !ok || window != 900000 || key != "prov-a/big" {
		t.Fatalf("bare match: window=%d key=%q ok=%t", window, key, ok)
	}
	if window, key, ok := declaredModel(catalog, "prov-b/big"); !ok || window != 1000 || key != "prov-b/big" {
		t.Fatalf("other exact match: window=%d key=%q ok=%t", window, key, ok)
	}
	if _, _, ok := declaredModel(catalog, "absent"); ok {
		t.Fatal("an unknown model is not a window")
	}
	if _, _, ok := declaredModel([]byte(`{"providers":{}}`), "prov-a/big"); ok {
		t.Fatal("an empty catalog is not a window")
	}
	if _, _, ok := declaredModel([]byte("not json"), "prov-a/big"); ok {
		t.Fatal("an unreadable catalog is not a window")
	}
	// A matching entry whose window is undeclared is found, with a zero window.
	if window, _, ok := declaredModel([]byte(`{"providers":{"p":{"models":[{"id":"m"}]}}}`), "p/m"); !ok || window != 0 {
		t.Fatalf("undeclared window: window=%d ok=%t", window, ok)
	}
}

// The failed pre-turn compaction's evidence is classified as a context overflow, so the store continues the agent on a
// fresh native session with the overflow handoff, and it names both sizes.
func TestOversizeSessionErrorIsAClassifiedOverflow(t *testing.T) {
	err := oversizeSessionError(300000, 262144, os.ErrNotExist)
	if !adapter.ContextOverflow(err.Error()) {
		t.Fatalf("not classified: %q", err)
	}
	for _, want := range []string{"300000", "262144", "exceeds the model's context window", "compaction failed"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("%q lacks %q", err, want)
		}
	}
}
