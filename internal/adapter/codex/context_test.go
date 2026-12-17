package codex

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

func contextInt64(v *int64) any {
	if v == nil {
		return nil
	}
	return *v
}

func coldRuntimeDir(root, agentID string) string {
	sum := sha256.Sum256([]byte(agentID))
	return filepath.Join(root, "runtime", hex.EncodeToString(sum[:]))
}

func coldContextUsage(t *testing.T, docker bool, threadID, completed string, prepare func(root, home string)) *adapter.Usage {
	t.Helper()
	t.Setenv("AIMEBU_ALLOW_NATIVE", "1")
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	root := t.TempDir()
	script := filepath.Join(root, "codex")
	body := "#!/bin/sh\ncat >/dev/null\nprintf '%s\\n' '{\"type\":\"thread.started\",\"thread_id\":\"" + threadID + "\"}' '{\"type\":\"turn.started\"}' '{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":\"{\\\"messages\\\":[]}\"}}' '" + completed + "'\n"
	if err := testenv.WriteExecutable(script, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	const agentID = "agt_context"
	home := coldRuntimeDir(root, agentID)
	a := New(filepath.Join(root, "runtime"))
	if docker {
		home = filepath.Join(root, "docker-codex-home")
		a = NewDocker()
	}
	a.Command, a.AuthPath = script, ""
	if prepare != nil {
		prepare(root, home)
	}
	spec := adapter.TurnSpec{TurnID: "context", Agent: adapter.AgentSpec{ID: agentID, Tool: "codex", Model: "gpt-6-sol"}, Mode: adapter.ModeNormal, CheckoutPath: root, NotesJSON: json.RawMessage(`[]`)}
	if docker {
		spec.Agent.Variant = "docker"
		spec.VisibleCheckoutPath = "/workspace/project"
		spec.LauncherCodexHome = home
		spec.AgentTools = &adapter.AgentToolsAccess{AgentID: agentID, ServerURL: "http://127.0.0.1:9897", Key: "aak_context", Command: "/usr/bin/aimebu"}
	}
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
	if _, err := turn.Wait(); err != nil {
		t.Fatal(err)
	}
	if usage == nil {
		t.Fatal("no usage event")
	}
	return usage
}

func rolloutTokenCount(lastInput, cached int64, window any) string {
	info := map[string]any{
		"total_token_usage": map[string]any{"input_tokens": 9500000, "cached_input_tokens": 8500000, "output_tokens": 7},
		"last_token_usage":  map[string]any{"input_tokens": lastInput, "cached_input_tokens": cached, "output_tokens": 20},
	}
	if window != nil {
		info["model_context_window"] = window
	}
	line, err := json.Marshal(map[string]any{"type": "event_msg", "payload": map[string]any{"type": "token_count", "info": info}})
	if err != nil {
		panic(err)
	}
	return string(line)
}

const rolloutCompactedLine = `{"type":"compacted","payload":{"message":"summary"}}`

func writeRollout(t *testing.T, home, threadID string, lines ...string) string {
	t.Helper()
	dir := filepath.Join(home, "sessions", "2026", "12", "17")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, fmt.Sprintf("rollout-2026-12-17T00-00-00-%s.jsonl", threadID))
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestColdCodexReportsRolloutContext(t *testing.T) {
	const thread = "thread-context"
	completed := `{"type":"turn.completed","usage":{"input_tokens":13960000,"cached_input_tokens":13960000,"output_tokens":7}}`
	for name, tc := range map[string]struct {
		window any
	}{
		"with window":     {int64(258400)},
		"missing window":  {nil},
		"zero window":     {int64(0)},
		"negative window": {int64(-1)},
	} {
		t.Run(name, func(t *testing.T) {
			usage := coldContextUsage(t, false, thread, completed, func(root, home string) {
				writeRollout(t, home, thread, rolloutTokenCount(111, 100, 258400), rolloutTokenCount(246168, 200000, tc.window))
			})
			if got := contextInt64(usage.ContextUsed); got != int64(246168) {
				t.Fatalf("context used = %v, want raw last input 246168", got)
			}
			wantWindow := any(nil)
			if n, ok := tc.window.(int64); ok && n > 0 {
				wantWindow = n
			}
			if got := contextInt64(usage.ContextWindow); got != wantWindow {
				t.Fatalf("context window = %v, want %v", got, wantWindow)
			}
			if got := contextInt64(usage.TokensIn); got != int64(0) {
				t.Fatalf("billing input = %v, want 0", got)
			}
			if got := contextInt64(usage.TokensCacheRead); got != int64(13960000) {
				t.Fatalf("billing cache read = %v, want 13960000", got)
			}
		})
	}
}

func TestColdCodexRolloutContextStopsAtCompaction(t *testing.T) {
	const thread = "thread-compaction"
	completed := `{"type":"turn.completed","usage":{"input_tokens":13960000,"cached_input_tokens":13960000,"output_tokens":7}}`
	for name, tc := range map[string]struct {
		lines      []string
		used, want any
	}{
		"compacted with zero after": {[]string{rolloutTokenCount(200000, 100000, 258400), rolloutCompactedLine, rolloutTokenCount(0, 0, 258400)}, nil, nil},
		"compacted with no newer":   {[]string{rolloutTokenCount(200000, 100000, 258400), rolloutCompactedLine}, nil, nil},
		"good after compaction":     {[]string{rolloutTokenCount(200000, 100000, 258400), rolloutCompactedLine, rolloutTokenCount(30000, 20000, 258400)}, int64(30000), int64(258400)},
	} {
		t.Run(name, func(t *testing.T) {
			usage := coldContextUsage(t, false, thread, completed, func(root, home string) {
				writeRollout(t, home, thread, tc.lines...)
			})
			if got := contextInt64(usage.ContextUsed); got != tc.used {
				t.Fatalf("context used = %v, want %v", got, tc.used)
			}
			if got := contextInt64(usage.ContextWindow); got != tc.want {
				t.Fatalf("context window = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestColdCodexRolloutContextUsesCurrentThreadOnly(t *testing.T) {
	const current = "thread-new"
	completed := `{"type":"turn.completed","usage":{"input_tokens":13960000,"cached_input_tokens":13960000,"output_tokens":7}}`
	t.Run("current rollout", func(t *testing.T) {
		usage := coldContextUsage(t, false, current, completed, func(root, home string) {
			writeRollout(t, home, "thread-old", rolloutTokenCount(50000, 40000, 258400))
			writeRollout(t, home, current, rolloutTokenCount(70000, 60000, 258400))
		})
		if got := contextInt64(usage.ContextUsed); got != int64(70000) {
			t.Fatalf("context used = %v, want current thread 70000", got)
		}
	})
	t.Run("no fallback to an earlier session", func(t *testing.T) {
		usage := coldContextUsage(t, false, current, completed, func(root, home string) {
			writeRollout(t, home, "thread-old", rolloutTokenCount(50000, 40000, 258400))
		})
		if usage.ContextUsed != nil || usage.ContextWindow != nil {
			t.Fatalf("reused another thread's context: %+v", usage)
		}
	})
}

func TestColdCodexRolloutContextMissingOrMalformed(t *testing.T) {
	const thread = "thread-bad"
	completed := `{"type":"turn.completed","usage":{"input_tokens":13960000,"cached_input_tokens":13960000,"output_tokens":7}}`
	for name, prepare := range map[string]func(root, home string){
		"missing rollout": nil,
		"malformed line": func(root, home string) {
			writeRollout(t, home, thread, "not json")
		},
		"malformed after good reading": func(root, home string) {
			writeRollout(t, home, thread, rolloutTokenCount(200000, 100000, 258400), "not json")
		},
		"null info": func(root, home string) {
			writeRollout(t, home, thread, `{"type":"event_msg","payload":{"type":"token_count","info":null}}`)
		},
		"missing usage fields": func(root, home string) {
			writeRollout(t, home, thread, `{"type":"event_msg","payload":{"type":"token_count","info":{}}}`)
		},
	} {
		t.Run(name, func(t *testing.T) {
			usage := coldContextUsage(t, false, thread, completed, prepare)
			if usage.ContextUsed != nil || usage.ContextWindow != nil {
				t.Fatalf("malformed telemetry produced context: %+v", usage)
			}
		})
	}
}

func TestColdCodexRolloutContextBoundsTailRead(t *testing.T) {
	const thread = "thread-bounded"
	completed := `{"type":"turn.completed","usage":{"input_tokens":13960000,"cached_input_tokens":13960000,"output_tokens":7}}`
	usage := coldContextUsage(t, false, thread, completed, func(root, home string) {
		pad := `{"type":"event_msg","payload":{"type":"pad","body":"` + strings.Repeat("x", 5<<20) + `"}}`
		writeRollout(t, home, thread, rolloutTokenCount(246168, 200000, 258400), pad)
	})
	if usage.ContextUsed != nil || usage.ContextWindow != nil {
		t.Fatalf("read beyond the bounded tail: %+v", usage)
	}
}

func TestFindCodexRolloutBoundsDirectoryEnumeration(t *testing.T) {
	dir := t.TempDir()
	for i := 0; i < 64; i++ {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("entry-%03d", i)), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if entries := readRolloutDir(dir, 7); len(entries) != 7 {
		t.Fatalf("read %d entries from an oversized directory, want limit 7", len(entries))
	}
}

func TestFindCodexRolloutHandlesOversizedDirectory(t *testing.T) {
	dir := t.TempDir()
	for i := 0; i < codexRolloutMaxDirEntries+16; i++ {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("rollout-%05d-other.jsonl", i)), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if got := findCodexRollout(dir, "missing-thread"); got != "" {
		t.Fatalf("found %q in an oversized directory without the thread", got)
	}
}

func TestColdDockerCodexReportsRolloutContext(t *testing.T) {
	const thread = "thread-docker"
	completed := `{"type":"turn.completed","usage":{"input_tokens":13960000,"cached_input_tokens":13960000,"output_tokens":7}}`
	t.Run("reported home", func(t *testing.T) {
		usage := coldContextUsage(t, true, thread, completed, func(root, home string) {
			writeRollout(t, home, thread, rolloutTokenCount(42000, 40000, 258400))
		})
		if got := contextInt64(usage.ContextUsed); got != int64(42000) {
			t.Fatalf("context used = %v, want 42000", got)
		}
		if got := contextInt64(usage.ContextWindow); got != int64(258400) {
			t.Fatalf("context window = %v, want 258400", got)
		}
	})
	t.Run("unreadable home", func(t *testing.T) {
		usage := coldContextUsage(t, true, thread, completed, nil)
		if usage.ContextUsed != nil || usage.ContextWindow != nil {
			t.Fatalf("missing Docker rollout produced context: %+v", usage)
		}
	})
}

func warmContextUsage(t *testing.T, mode string, resume bool) *adapter.Usage {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	a, spec := warmSpec(t, warmHelperScript(t, mode))
	if resume {
		spec.NativeSessionStarted, spec.NativeSessionHandle = true, "thread-fake"
	}
	w, err := a.StartWarm(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close(2 * time.Second)
	turn, err := w.Run(spec)
	if err != nil {
		t.Fatal(err)
	}
	var usage *adapter.Usage
	for event := range turn.Events() {
		if event.Kind == adapter.EventUsage {
			usage = event.Usage
		}
	}
	if _, err := turn.Wait(); err != nil {
		t.Fatal(err)
	}
	if usage == nil {
		t.Fatal("no usage event")
	}
	return usage
}

func TestWarmCodexReportsContextUsage(t *testing.T) {
	for name, tc := range map[string]struct {
		mode            string
		resumed         bool
		used, window    any
		in, cached, out any
	}{
		"raw input includes cached share": {"context", false, int64(1000), int64(258400), int64(200), int64(800), int64(100)},
		"resumed thread":                  {"context-resumed", true, int64(1000), int64(258400), int64(200), int64(800), int64(100)},
		"missing window":                  {"context-missing-window", false, int64(400), nil, int64(300), int64(100), int64(50)},
		"malformed window":                {"context-bad-window", false, int64(400), nil, int64(300), int64(100), int64(50)},
		"zero keeps good reading":         {"context-zero-keeps", false, int64(500), int64(258400), int64(400), int64(100), int64(60)},
	} {
		t.Run(name, func(t *testing.T) {
			usage := warmContextUsage(t, tc.mode, tc.resumed)
			if got := contextInt64(usage.ContextUsed); got != tc.used {
				t.Fatalf("context used = %v, want %v", got, tc.used)
			}
			if got := contextInt64(usage.ContextWindow); got != tc.window {
				t.Fatalf("context window = %v, want %v", got, tc.window)
			}
			if got := contextInt64(usage.TokensIn); got != tc.in {
				t.Fatalf("billing input = %v, want %v", got, tc.in)
			}
			if got := contextInt64(usage.TokensCacheRead); got != tc.cached {
				t.Fatalf("billing cache read = %v, want %v", got, tc.cached)
			}
			if got := contextInt64(usage.TokensOut); got != tc.out {
				t.Fatalf("billing output = %v, want %v", got, tc.out)
			}
		})
	}
}

func TestWarmCodexIncompleteUpdatesDoNotPairStaleWindow(t *testing.T) {
	for name, tc := range map[string]struct {
		mode            string
		used, window    any
		in, cached, out any
	}{
		"valid then missing window":   {"context-valid-then-missing-window", int64(700), nil, int64(600), int64(100), int64(70)},
		"valid then malformed window": {"context-valid-then-bad-window", int64(700), nil, int64(600), int64(100), int64(70)},
		"valid then missing input":    {"context-valid-then-missing-input", int64(500), int64(258400), int64(500), int64(100), int64(70)},
	} {
		t.Run(name, func(t *testing.T) {
			usage := warmContextUsage(t, tc.mode, false)
			if got := contextInt64(usage.ContextUsed); got != tc.used {
				t.Fatalf("context used = %v, want %v", got, tc.used)
			}
			if got := contextInt64(usage.ContextWindow); got != tc.window {
				t.Fatalf("context window = %v, want %v", got, tc.window)
			}
			if got := contextInt64(usage.TokensIn); got != tc.in {
				t.Fatalf("billing input = %v, want %v", got, tc.in)
			}
			if got := contextInt64(usage.TokensCacheRead); got != tc.cached {
				t.Fatalf("billing cache read = %v, want %v", got, tc.cached)
			}
			if got := contextInt64(usage.TokensOut); got != tc.out {
				t.Fatalf("billing output = %v, want %v", got, tc.out)
			}
		})
	}
}

func TestWarmCodexCompactionDropsStaleContext(t *testing.T) {
	for name, tc := range map[string]struct {
		mode   string
		used   any
		window any
	}{
		"without new measurement":      {"context-compaction", nil, nil},
		"zero after compaction":        {"context-compaction-zero", nil, nil},
		"re-measured after compaction": {"context-compaction-remeasure", int64(30000), int64(258400)},
	} {
		t.Run(name, func(t *testing.T) {
			usage := warmContextUsage(t, tc.mode, false)
			if got := contextInt64(usage.ContextUsed); got != tc.used {
				t.Fatalf("context used = %v, want %v", got, tc.used)
			}
			if got := contextInt64(usage.ContextWindow); got != tc.window {
				t.Fatalf("context window = %v, want %v", got, tc.window)
			}
		})
	}
}
