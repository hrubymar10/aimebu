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
	"github.com/hrubymar10/aimebu/v2/internal/adapter/prompt"
	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

func TestTurnCompactionLimitUsesTokensAndDeclaredWindow(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("model_context_window = 1000000\n"), 0600); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(dir, "config.toml")
	spec := adapter.TurnSpec{Compaction: &adapter.CompactionSetting{Percent: 60, CapTokens: 730000, Source: "model"}}
	if got := compactionLimitForTurn(spec, config); got != 600000 {
		t.Fatalf("percentage=%d", got)
	}
	spec.Compaction = &adapter.CompactionSetting{Percent: 90, CapTokens: 730000, Source: "role"}
	if got := compactionLimitForTurn(spec, config); got != 730000 {
		t.Fatalf("cap=%d", got)
	}
	spec.Compaction = &adapter.CompactionSetting{Tokens: 180000, CapTokens: 730000, Source: "agent"}
	if got := compactionLimitForTurn(spec, ""); got != 180000 {
		t.Fatalf("tokens=%d", got)
	}
	if len(compactionArgs(180000)) != 2 {
		t.Fatal("no process override")
	}
	spec.Compaction = &adapter.CompactionSetting{Percent: 80, CapTokens: 730000, Source: "global"}
	if got := compactionLimitForTurn(spec, config); got != 0 {
		t.Fatalf("unchanged default changed the process: %d", got)
	}
}

// A cold Docker turn has no host AuthPath: its percentage resolves against the config.toml in the launcher-reported
// Codex home, the same mounted home warm Docker processes read.
func TestDockerColdTurnCompactionSettingReadsLauncherCodexHome(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	root := t.TempDir()
	home := filepath.Join(root, "docker-codex-home")
	if err := os.MkdirAll(home, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte("model_context_window = 1000000\n"), 0600); err != nil {
		t.Fatal(err)
	}
	argsPath := filepath.Join(root, "args")
	script := filepath.Join(root, "codex-docker")
	body := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + argsPath + "\ncat >/dev/null\nprintf '%s\\n' " +
		`'{"type":"thread.started","thread_id":"thread-1"}' ` +
		`'{"type":"item.completed","item":{"type":"agent_message","text":"{\"messages\":[]}"}}' ` +
		`'{"type":"turn.completed","usage":{"input_tokens":120000,"cached_input_tokens":0,"output_tokens":7}}'` + "\n"
	if err := testenv.WriteExecutable(script, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	a := NewDocker()
	a.Command = script
	spec := adapter.TurnSpec{TurnID: "docker-compaction", Agent: adapter.AgentSpec{ID: "agt_test", Tool: "codex", Variant: "docker", Model: "gpt-6-sol"},
		CheckoutPath: root, VisibleCheckoutPath: "/workspace/project", Mode: adapter.ModeNormal, NotesJSON: json.RawMessage(`[]`),
		AgentTools:        &adapter.AgentToolsAccess{AgentID: "agt_test", ServerURL: "http://127.0.0.1:9897", Key: "aak_test", Command: "/usr/bin/aimebu"},
		LauncherCodexHome: home, Compaction: &adapter.CompactionSetting{Percent: 60, CapTokens: 730000, Source: "model"}}
	turn, err := a.Start(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	var usage *adapter.Usage
	for event := range turn.Events() {
		if event.Kind == adapter.EventUsage {
			usage = event.Usage
		}
	}
	if exit, err := turn.Wait(); err != nil || !exit.TerminalEvent {
		t.Fatalf("exit=%+v err=%v", exit, err)
	}
	args, err := os.ReadFile(argsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(args), "model_auto_compact_token_limit=600000") {
		t.Fatalf("cold Docker turn did not pass the percentage ceiling: %q", args)
	}
	if usage == nil || usage.CompactionThreshold == nil || *usage.CompactionThreshold != 600000 || usage.CompactionThresholdSource != "setting_model" {
		t.Fatalf("cold Docker usage = %+v", usage)
	}
}

// The person's config.toml is where Codex's auto-compact limit is configured; a value that is not a positive integer names
// nothing, and a config that cannot be read is not guessed at.
func TestCodexAutoCompactLimit(t *testing.T) {
	if codexAutoCompactLimit("") != nil {
		t.Fatal("no auth file names no limit")
	}
	dir := t.TempDir()
	write := func(content string) string {
		path := filepath.Join(dir, "auth.json")
		if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
		if content != "" {
			if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(content), 0600); err != nil {
				t.Fatal(err)
			}
		}
		return path
	}
	if codexAutoCompactLimit(write("")) != nil {
		t.Fatal("no config.toml names no limit")
	}
	if got := codexAutoCompactLimit(write("model_auto_compact_token_limit = 272000")); got == nil || *got != 272000 {
		t.Fatalf("the configured limit is read: %v", got)
	}
	for _, content := range []string{"model_auto_compact_token_limit = 0", "model_auto_compact_token_limit = -4", "other_key = 5"} {
		if codexAutoCompactLimit(write(content)) != nil {
			t.Fatalf("%q names no limit", content)
		}
	}
	if codexAutoCompactLimit(write("not toml ][")) != nil {
		t.Fatal("an unparsable config names no limit")
	}
}

// A warm session's usage carries the limit of the config its process runs with: a containerized session's app-server reads the
// person's mounted config.toml, so its turns count the limit; a native session runs a private CODEX_HOME whose generated
// config.toml never carries it, and a cold native turn does not load the person's config.toml either — a native turn reports no
// threshold from it, and the card falls back.
func TestUsageCarriesTheConfiguredCompactionLimit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	t.Setenv("AIMEBU_ALLOW_NATIVE", "1")
	root := t.TempDir()
	home := filepath.Join(root, "codex-home")
	if err := os.MkdirAll(home, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "auth.json"), []byte(`{"auth_mode":"chatgpt"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte("model_auto_compact_token_limit = 272000\n"), 0600); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(root, "codex")
	body := "#!/bin/sh\ncat >/dev/null\nprintf '%s\\n' '{\"type\":\"thread.started\",\"thread_id\":\"thread-1\"}' '{\"type\":\"turn.started\"}' '{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":\"{\\\"messages\\\":[]}\"}}' '{\"type\":\"turn.completed\",\"usage\":{\"input_tokens\":11,\"output_tokens\":7}}'\n"
	if err := testenv.WriteExecutable(script, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	a := New(filepath.Join(root, "runtime"))
	a.Command = script
	usage := func(authPath string) *adapter.Usage {
		t.Helper()
		a.AuthPath = authPath
		turn, err := a.Start(context.Background(), adapter.TurnSpec{TurnID: "usage", Agent: adapter.AgentSpec{ID: "agt_usage", Model: "gpt-6-luna"}, Mode: adapter.ModeNormal, CheckoutPath: root, NotesJSON: json.RawMessage(`[]`)})
		if err != nil {
			t.Fatal(err)
		}
		var usage *adapter.Usage
		for event := range turn.Events() {
			if event.Kind == adapter.EventUsage {
				usage = event.Usage
			}
		}
		turn.Wait()
		if usage == nil {
			t.Fatal("no usage event")
		}
		return usage
	}
	// A native turn's Codex runs with a private CODEX_HOME and never loads the person's config.toml (user_mcp.go), so the
	// limit it names must not be reported: the card would divide by a value the process never applies.
	if got := usage(filepath.Join(home, "auth.json")); got.CompactionThreshold != nil {
		t.Fatalf("a native turn reports no threshold from a config.toml its process never loads: %+v", got)
	}
	if got := usage(""); got.CompactionThreshold != nil {
		t.Fatalf("no config names no threshold: %+v", got)
	}
	// The warm session's limit follows the config its process runs with, not the person's own file.
	session := &codexWarmSession{authPath: filepath.Join(home, "auth.json")}
	if got := session.autoCompactLimit(); got != nil {
		t.Fatalf("a native warm session reports no threshold: %v", got)
	}
	session.containerized = true
	if got := session.autoCompactLimit(); got == nil || *got != 272000 {
		t.Fatalf("a containerized warm session counts the limit its mounted config names: %v", got)
	}
}

func TestCompactionInstructionAndWarmEvent(t *testing.T) {
	config, err := codexConfig(adapter.TurnSpec{Mode: adapter.ModeNormal, CheckoutPath: t.TempDir(), Agent: adapter.AgentSpec{ID: "agt_compact"},
		AgentTools: &adapter.AgentToolsAccess{AgentID: "agt_compact", ServerURL: "http://127.0.0.1:9897", Key: "aak_test", Command: "/usr/bin/aimebu"}})
	if err != nil || !strings.Contains(string(config), `compact_prompt = "`) || !strings.Contains(string(config), "pending send and owed reply") {
		t.Fatalf("private config = %q, err=%v", config, err)
	}
	turn := &codexWarmTurn{id: "turn_compact", events: make(chan adapter.Event, 1)}
	turn.handleNotification("thread/compacted", []byte(`{}`))
	event := <-turn.events
	if event.Kind != adapter.EventCompaction || event.Compaction == nil || event.SourceEventID == "" {
		t.Fatalf("compaction event = %+v", event)
	}
	if !strings.Contains(prompt.CompactInstructions, "every room, agent, person, message, turn, and command ID verbatim") ||
		!strings.Contains(prompt.CompactInstructions, "pending send and owed reply") {
		t.Fatalf("compaction instruction = %q", prompt.CompactInstructions)
	}
}
