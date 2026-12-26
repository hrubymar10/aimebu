package claude

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/goccy/go-json"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

// The sources are read in the order the configuration names them: the per-model /autocompact window of settings.json, its
// top-level window, then the per-model window Claude Code was served (its .claude.json cache), then that cache's default.
func TestCompactionThresholdForModelFollowsTheSourceOrder(t *testing.T) {
	sources := &compactionSources{
		configured: map[string]*int64{"claude-haiku-4-5": ip(400)},
		topLevel:   ip(300),
		served:     map[string]*int64{"claude-haiku-4-5": ip(200), "default": ip(100)},
	}
	if got := sources.thresholdFor("claude-haiku-4-5"); got == nil || *got != 400 {
		t.Fatalf("the per-model configuration wins: %v", got)
	}
	if got := sources.thresholdFor("claude-sonnet-5-5"); got == nil || *got != 300 {
		t.Fatalf("the top-level configuration is next: %v", got)
	}
	sources.configured, sources.topLevel = nil, nil
	if got := sources.thresholdFor("claude-haiku-4-5"); got == nil || *got != 200 {
		t.Fatalf("the served per-model window is next: %v", got)
	}
	if got := sources.thresholdFor("claude-sonnet-5-5"); got == nil || *got != 100 {
		t.Fatalf("the served default is last: %v", got)
	}
	sources.served = nil
	if got := sources.thresholdFor("claude-sonnet-5-5"); got != nil {
		t.Fatalf("nothing left names a threshold: %v", got)
	}
	var none *compactionSources
	if got := none.thresholdFor("claude-haiku-4-5"); got != nil {
		t.Fatalf("no configuration names no threshold: %v", got)
	}
}

// A value that is not a positive integer names nothing, and a file that cannot be read contributes nothing.
func TestCompactionSourcesIgnoreWhatNamesNoWindow(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("settings.json", `{"autoCompactWindow":0,"modelSettings":{"claude-haiku-4-5":{"autoCompactWindow":"auto"}}}`)
	write(".claude.json", `{"autoCompactWindowsCache":{"claude-haiku-4-5":1.5,"claude-sonnet-5-5":400000}}`)
	sources := readCompactionSources(dir, filepath.Join(dir, ".claude.json"))
	if sources == nil || sources.thresholdFor("claude-haiku-4-5") != nil {
		t.Fatalf("a fraction and a zero name no window: %+v", sources)
	}
	if got := sources.thresholdFor("claude-sonnet-5-5"); got == nil || *got != 400000 {
		t.Fatalf("the served window is read: %v", got)
	}
	write("settings.json", "{not json")
	write(".claude.json", "{not json")
	if sources := readCompactionSources(dir, filepath.Join(dir, ".claude.json")); sources != nil {
		t.Fatalf("an unparsable file contributes nothing: %+v", sources)
	}
	if sources := readCompactionSources(filepath.Join(dir, "missing"), filepath.Join(dir, "missing", ".claude.json")); sources != nil {
		t.Fatalf("a missing config dir contributes nothing: %+v", sources)
	}
	write("settings.json", `{"modelSettings":{"claude-haiku-4-5":{"autoCompactWindow":400000}}}`)
	if sources := readCompactionSources(dir, filepath.Join(dir, ".claude.json")); sources == nil || sources.thresholdFor("claude-haiku-4-5") == nil || *sources.configured["claude-haiku-4-5"] != 400000 {
		t.Fatalf("a whole configuration is read beside an unparsable .claude.json: %+v", sources)
	}
}

// A config dir that cannot be named contributes nothing: readCompactionSources("") is nil (a relative settings.json in the
// process's working directory is never mistaken for the agent's configuration), and a Docker turn's launch carries no config
// dir, since the container's config home has no host path map — so a Docker Claude turn reports no threshold, like a Docker
// Codex turn, whatever the configuration inside the container names.
func TestADockerTurnReportsNoThreshold(t *testing.T) {
	if readCompactionSources("", "") != nil {
		t.Fatal("an unnamed config dir contributes nothing")
	}
	if runtime.GOOS == "windows" {
		t.Skip("script fixture")
	}
	root := t.TempDir()
	config := &adapter.AgentToolsAccess{AgentID: "agt_test", ServerURL: "http://127.0.0.1:9897", Key: "aak_secret", Command: "/usr/bin/aimebu"}
	if err := os.WriteFile(filepath.Join(root, "settings.json"), []byte(`{"modelSettings":{"claude-haiku-4-5":{"autoCompactWindow":400000}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	a := &Adapter{Command: filepath.Join(root, "claude-docker"), Variant: "docker"}
	spec := adapter.TurnSpec{TurnID: "docker", Agent: adapter.AgentSpec{ID: "agt_test", Tool: "claude", Variant: "docker", Model: "claude-haiku-4-5"}, CheckoutPath: root, Mode: adapter.ModeNormal, AgentTools: config, NotesJSON: json.RawMessage(`[]`)}
	l, err := a.prepare(spec, false)
	if err != nil {
		t.Fatal(err)
	}
	if l.configDir != "" {
		t.Fatalf("a Docker turn's config dir cannot be named on the host: %q", l.configDir)
	}
}

// A default-only install: Claude Code computes its auto-compact default in-process and does not persist it, so the served-window
// cache in .claude.json can be null (the owner's own 2.1.334 install reads `autoCompactWindowsCache: null`), and with no
// settings.json window the usage carries no threshold. The card then divides by the model window and labels it "model window"
// until the agent's first observed compaction teaches the learned threshold (the store's TestAgentUsageCompactionThresholdSources
// covers that order; the web model test covers the label). No default is hard-coded here: the adapter reports only what a
// configuration file actually names. This relies on Claude Code not persisting its in-process default: if a newer CLI starts
// writing the served cache for a default-only install, the behaviour correctly becomes that served value, and "default-only"
// then means the value the CLI serves rather than none.
func TestADefaultOnlyInstallNamesNoThreshold(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("script fixture")
	}
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	result := `{"type":"result","result":"{\"messages\":[]}","usage":{"input_tokens":5,"output_tokens":7},"modelUsage":{"claude-haiku-4-5":{"contextWindow":1000000,"costUSD":0.002172}}}`
	if err := os.WriteFile(filepath.Join(dir, ".claude.json"), []byte(`{"autoCompactWindowsCache":null}`), 0600); err != nil {
		t.Fatal(err)
	}
	got := usageEvents(t, result)
	if len(got) != 1 || got[0].CompactionThreshold != nil {
		t.Fatalf("a default-only install names no threshold; the card shows the model window, labelled as such: %+v", got)
	}
}

// A default install sets no CLAUDE_CONFIG_DIR: Claude Code keeps its account-state .claude.json beside the home directory
// itself (~/.claude.json), not inside ~/.claude — the same rule usages.ClaudeAccountFile defines for the usage email label,
// which reads the same file. The served window cache must be found there.
func TestAServedWindowIsReadFromTheDefaultHomeLayout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("script fixture")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	account := filepath.Join(home, ".claude.json")
	if err := os.WriteFile(account, []byte(`{"autoCompactWindowsCache":{"claude-haiku-4-5":400000}}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(account) })
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	result := `{"type":"result","result":"{\"messages\":[]}","usage":{"input_tokens":5,"output_tokens":7},"modelUsage":{"claude-haiku-4-5":{"contextWindow":1000000,"costUSD":0.002172}}}`
	got := usageEvents(t, result)
	if len(got) != 1 || got[0].CompactionThreshold == nil || *got[0].CompactionThreshold != 400000 {
		t.Fatalf("the served window is read from the home's own .claude.json: %+v", got)
	}
}

// A result's usage carries the auto-compact window the agent's own configuration names, read read-only from the isolated
// CLAUDE_CONFIG_DIR the turn runs with.
func TestResultCarriesTheConfiguredCompactionThreshold(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("script fixture")
	}
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	result := `{"type":"result","result":"{\"messages\":[]}","usage":{"input_tokens":5,"output_tokens":7},"modelUsage":{"claude-haiku-4-5":{"contextWindow":1000000,"costUSD":0.002172}}}`
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("settings.json", `{"modelSettings":{"claude-haiku-4-5":{"autoCompactWindow":400000}}}`)
	got := usageEvents(t, result)
	if len(got) != 1 || got[0].CompactionThreshold == nil || *got[0].CompactionThreshold != 400000 {
		t.Fatalf("the configured per-model window is the threshold: %+v", got)
	}
	if err := os.Remove(filepath.Join(dir, "settings.json")); err != nil {
		t.Fatal(err)
	}
	write(".claude.json", `{"autoCompactWindowsCache":{"claude-haiku-4-5":400000}}`)
	got = usageEvents(t, result)
	if len(got) != 1 || got[0].CompactionThreshold == nil || *got[0].CompactionThreshold != 400000 {
		t.Fatalf("the served window is the threshold when nothing is configured: %+v", got)
	}
	if err := os.Remove(filepath.Join(dir, ".claude.json")); err != nil {
		t.Fatal(err)
	}
	got = usageEvents(t, result)
	if len(got) != 1 || got[0].CompactionThreshold != nil {
		t.Fatalf("no configuration names no threshold: %+v", got)
	}
}

func TestTurnSettingLeavesNativeCompactionSource(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("script fixture")
	}
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"autoCompactWindow":400000}`), 0600); err != nil {
		t.Fatal(err)
	}
	setting := &adapter.CompactionSetting{Percent: 50, CapTokens: 730000, Source: "agent"}
	got := usageEventsWithSetting(t, setting, `{"type":"result","result":"{\"messages\":[]}","usage":{"input_tokens":5,"output_tokens":7},"modelUsage":{"model-a":{"contextWindow":1000000,"costUSD":0.002172}}}`)
	if len(got) != 1 || got[0].CompactionThreshold == nil || *got[0].CompactionThreshold != 400000 || got[0].CompactionThresholdSource != "" {
		t.Fatalf("the harness retains its own threshold: %+v", got)
	}
}

// ip is a positive int64 for the source fixtures.
func ip(value int64) *int64 { return &value }
