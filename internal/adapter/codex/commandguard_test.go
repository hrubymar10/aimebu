package codex

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

// nativeCodexDir runs one native turn and returns the private CODEX_HOME the turn was started with, and the arguments the turn passed the
// binary: the fake codex dumps them beside its home.
func nativeCodexDir(t *testing.T, patterns []string) (string, string) {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, "codex")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"" + root + "/args\"\ncat >/dev/null\n" +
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
	dir := filepath.Join(root, "runtime", hex.EncodeToString(sum[:]))
	args, err := os.ReadFile(filepath.Join(root, "args"))
	if err != nil {
		t.Fatalf("the fake codex wrote no arguments: %v", err)
	}
	return dir, string(args)
}

// A native turn installs the command guard as a per-turn PreToolUse hook in its private CODEX_HOME — script and pattern snapshot — and passes
// the override that installs the hook with hook trust bypassed, for that turn only. Nothing outside the runtime is touched.
func TestNativeTurnInstallsTheCommandGuardHook(t *testing.T) {
	dir, args := nativeCodexDir(t, []string{"*cargo test*", "timeout -k 10 300 *"})
	patterns, err := os.ReadFile(filepath.Join(dir, "command-guard", "patterns"))
	if err != nil {
		t.Fatalf("the pattern snapshot was not written: %v", err)
	}
	if string(patterns) != "*cargo test*\ntimeout -k 10 300 *\n" {
		t.Fatalf("the snapshot is not the setting one per line: %q", patterns)
	}
	script, err := os.ReadFile(filepath.Join(dir, "command-guard", "hook.sh"))
	if err != nil {
		t.Fatalf("the hook script was not written: %v", err)
	}
	if !strings.Contains(string(script), "http://127.0.0.1:9897/api/agent/command-guard") {
		t.Fatalf("the hook script does not ask the server:\n%s", script)
	}
	if !strings.Contains(string(script), "This command is blocked") {
		t.Fatalf("the hook script lost the shared refusal:\n%s", script)
	}
	info, err := os.Stat(filepath.Join(dir, "command-guard", "hook.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0700 {
		t.Fatalf("the hook script is %#o, want 0700", info.Mode().Perm())
	}
	if !strings.Contains(args, `hooks.PreToolUse=[{matcher="*",hooks=[{type="command",command=`) {
		t.Fatalf("the turn carried no hook override:\n%s", args)
	}
	if !strings.Contains(args, "--dangerously-bypass-hook-trust") {
		t.Fatalf("a guarded turn did not bypass hook trust:\n%s", args)
	}
}

// A project whose guard is emptied loses its hook at the next turn: a stale hook would otherwise keep refusing commands after the person
// switched the guard off.
func TestEmptiedGuardRemovesTheHook(t *testing.T) {
	dir, _ := nativeCodexDir(t, []string{"go test ./..."})
	if _, err := os.Stat(filepath.Join(dir, "command-guard", "hook.sh")); err != nil {
		t.Fatalf("the hook was not written: %v", err)
	}
	a := &Adapter{Variant: "native", AllowNative: true}
	spec := adapter.TurnSpec{TurnID: "guard", Agent: adapter.AgentSpec{ID: "agt_guard", Tool: "codex", Variant: "native", Model: "gpt-6-sol"},
		CheckoutPath: dir, Mode: adapter.ModeNormal, AgentTools: &adapter.AgentToolsAccess{AgentID: "agt_guard"}, NotesJSON: json.RawMessage(`[]`)}
	if _, _, installed, err := a.commandGuard(spec, dir); err != nil || installed {
		t.Fatalf("an emptied guard installed a hook: %t %v", installed, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "command-guard")); !os.IsNotExist(err) {
		t.Fatalf("an emptied guard left the hook directory: %v", err)
	}
}

// A warm Codex reads its hook through the -c override once, at startup like its config, so a changed guard has to end that process: the
// digest of the installed hook and snapshot is part of the warm fingerprint.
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
	spec.AgentTools = &adapter.AgentToolsAccess{AgentID: "agt_warm", ServerURL: "http://127.0.0.1:9897", Key: "aak_test", Command: "/usr/bin/aimebu"}
	second, err := a.WarmFingerprint(spec)
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatal("a changed command guard left the warm fingerprint alone")
	}
	spec.Agent.CommandGuardPatterns = []string{"go test ./... ./internal"}
	third, err := a.WarmFingerprint(spec)
	if err != nil {
		t.Fatal(err)
	}
	if second == third {
		t.Fatal("a changed pattern snapshot left the warm fingerprint alone")
	}
}

// commandGuardServer runs one generated hook script against a loopback answer of the given body and status, with the stdin JSON a PreToolUse
// hook receives, and returns what the script printed.
func commandGuardServer(t *testing.T, status int, body string, stdin string) (string, string, string) {
	t.Helper()
	var seenInput, seenPatterns string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("the hook posted an unparseable form: %v", err)
		}
		seenInput = r.PostFormValue("input")
		seenPatterns = r.PostFormValue("patterns")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	dir := t.TempDir()
	scriptPath := filepath.Join(dir, "hook.sh")
	patternPath := filepath.Join(dir, "patterns")
	if err := os.WriteFile(patternPath, []byte("*cargo test*\n"), 0600); err != nil {
		t.Fatal(err)
	}
	script := commandGuardScript(server.URL, patternPath,
		`{"decision":"block","reason":"matched"}`,
		`{"decision":"block","reason":"failed"}`)
	if err := testenv.WriteExecutable(scriptPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(scriptPath)
	cmd.Stdin = strings.NewReader(stdin)
	cmd.Env = append(os.Environ(), "AIMEBU_AGENT_KEY=aak_hook_test")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("the hook exited with an error: %v\n%s", err, out)
	}
	return string(out), seenInput, seenPatterns
}

// The hook asks the server with the turn's key and the snapshot, answers an allow with silence, a deny with the PreToolUse deny JSON, an
// `unparseable: <reason>` answer with the parse failure and its reason, and every other answer — including a server it cannot reach — with
// its own deny: the guard fails closed.
func TestCommandGuardHookRefusesWhenItCannotAllow(t *testing.T) {
	stdin := `{"tool_name":"Bash","tool_input":{"command":"cargo test"}}`
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"allow", http.StatusOK, "allow", ""},
		{"deny", http.StatusOK, "deny", `"decision":"block"`},
		{"unparseable", http.StatusOK, "unparseable: a quote does not close", `"reason":"The command guard could not parse the command: a quote does not close"`},
		{"error", http.StatusInternalServerError, "boom", `"reason":"failed"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, input, patterns := commandGuardServer(t, tc.status, tc.body, stdin)
			if tc.name == "allow" {
				if strings.TrimSpace(out) != "" {
					t.Fatalf("an allowed command was not silent: %q", out)
				}
			} else if !strings.Contains(out, tc.want) {
				t.Fatalf("the hook printed %q, without %q", out, tc.want)
			}
			var payload struct {
				ToolName string `json:"tool_name"`
				Tool     struct {
					Command string `json:"command"`
				} `json:"tool_input"`
			}
			if err := json.Unmarshal([]byte(input), &payload); err != nil {
				t.Fatalf("the hook posted no hook stdin JSON: %v", err)
			}
			if payload.ToolName != "Bash" || payload.Tool.Command != "cargo test" {
				t.Fatalf("the hook posted %q", input)
			}
			if patterns != "*cargo test*\n" {
				t.Fatalf("the hook posted the snapshot %q", patterns)
			}
		})
	}
}

// Without the turn's key the hook cannot authenticate, so it refuses: a hook that let a command through unasked would guard nothing.
func TestCommandGuardHookRefusesWithoutAKey(t *testing.T) {
	stdin := `{"tool_name":"Bash","tool_input":{"command":"cargo test"}}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("allow"))
	}))
	t.Cleanup(server.Close)
	dir := t.TempDir()
	scriptPath := filepath.Join(dir, "hook.sh")
	script := commandGuardScript(server.URL, filepath.Join(dir, "patterns"),
		`{"deny":"matched"}`, `{"deny":"failed"}`)
	if err := testenv.WriteExecutable(scriptPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(scriptPath)
	cmd.Stdin = strings.NewReader(stdin)
	cmd.Env = append(os.Environ(), "AIMEBU_AGENT_KEY=")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("the hook exited with an error: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "failed") {
		t.Fatalf("a keyless hook did not refuse: %q", out)
	}
}

// guardedEnvCodexDir runs one native turn and dumps the environment the turn gave the codex process: the hook is spawned by that process
// and inherits its environment (probed against 0.180.0), so the codex process carrying AIMEBU_AGENT_KEY is what puts the key in the
// hook's environment, and the hook authenticates with it (never an argument, which ps shows to every local user).
func guardedEnvCodexDir(t *testing.T, patterns []string, key string) (string, string) {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, "codex")
	script := "#!/bin/sh\nprintf '%s\\n' \"$AIMEBU_AGENT_KEY\" > \"" + root + "/env\"\nprintf '%s\\n' \"$@\" > \"" + root + "/args\"\ncat >/dev/null\n" +
		"printf '%s\\n' '{\"type\":\"thread.started\",\"thread_id\":\"thread-1\"}' '{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":\"{\\\"messages\\\":[]}\"}}' '{\"type\":\"turn.completed\"}'\n"
	if err := testenv.WriteExecutable(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	a := &Adapter{Command: path, Variant: "native", AllowNative: true, RuntimeRoot: filepath.Join(root, "runtime")}
	spec := adapter.TurnSpec{TurnID: "guard-env", Agent: adapter.AgentSpec{ID: "agt_guard", Tool: "codex", Variant: "native", Model: "gpt-6-sol", CommandGuardPatterns: patterns},
		CheckoutPath: root, Mode: adapter.ModeNormal, AgentTools: &adapter.AgentToolsAccess{AgentID: "agt_guard", ServerURL: "http://127.0.0.1:9897", Key: key, Command: "/usr/bin/aimebu"}, NotesJSON: json.RawMessage(`[]`)}
	turn, err := a.Start(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	for range turn.Events() {
	}
	if _, err := turn.Wait(); err != nil {
		t.Fatal(err)
	}
	env, err := os.ReadFile(filepath.Join(root, "env"))
	if err != nil {
		t.Fatalf("the fake codex wrote no environment: %v", err)
	}
	args, err := os.ReadFile(filepath.Join(root, "args"))
	if err != nil {
		t.Fatalf("the fake codex wrote no arguments: %v", err)
	}
	return string(env), string(args)
}

// The turn that installs the hook also hands the hook its key: a native turn starts codex with AIMEBU_AGENT_KEY in its environment, a
// Docker turn hands the launcher the key with a forwarding list that names it, and neither carries the key as an argument.
func TestGuardedTurnCarriesTheAgentKeyInItsEnvironment(t *testing.T) {
	env, args := guardedEnvCodexDir(t, []string{"*cargo test*"}, "aak_guard_env")
	if env != "aak_guard_env\n" {
		t.Fatalf("the codex process the hook inherits from lacks the key: %q", env)
	}
	if strings.Contains(args, "aak_guard_env") {
		t.Fatalf("the agent key is in the argument list, which ps shows to every local user: %q", args)
	}

	root := t.TempDir()
	config := &adapter.AgentToolsAccess{AgentID: "agt_test", ServerURL: "http://127.0.0.1:9897", Key: "aak_secret", Command: "/usr/bin/aimebu"}
	path := filepath.Join(root, "codex-docker")
	argsPath, envPath := filepath.Join(root, "args"), filepath.Join(root, "env")
	script := "#!/bin/sh\nprintf '%s\\n' \"$AIMEBU_AGENT_KEY\" \"$HARNESS_DOCKER_FORWARD_ENV\" > " + envPath + "\nprintf '%s\\n' \"$CODEX_LAUNCH_FLAGS\" \"$@\" > " + argsPath + "\ncat >/dev/null\n" +
		"printf '%s\\n' '{\"type\":\"thread.started\",\"thread_id\":\"thread-1\"}' '{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":\"{\\\"messages\\\":[]}\"}}' '{\"type\":\"turn.completed\"}'\n"
	if err := testenv.WriteExecutable(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	a := &Adapter{Command: path, Variant: "docker"}
	spec := adapter.TurnSpec{TurnID: "docker-guard", Agent: adapter.AgentSpec{ID: "agt_test", Tool: "codex", Variant: "docker", Model: "gpt-6-sol", CommandGuardPatterns: []string{"*cargo test*"}},
		CheckoutPath: root, VisibleCheckoutPath: "/workspace/project", Mode: adapter.ModeNormal, AgentTools: config, NotesJSON: json.RawMessage(`[]`)}
	turn, err := a.Start(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	for range turn.Events() {
	}
	if _, err := turn.Wait(); err != nil {
		t.Fatal(err)
	}
	dockerEnv, err := os.ReadFile(envPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(string(dockerEnv), "\n"), "\n")
	if len(lines) != 2 || lines[0] != "aak_secret" || !strings.Contains(lines[1], "AIMEBU_AGENT_KEY") {
		t.Fatalf("the Docker launcher must get the key first and a forwarding list that names it, got %q", dockerEnv)
	}
	dockerArgs, err := os.ReadFile(argsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(dockerArgs), `hooks.PreToolUse=[{matcher="*",hooks=[{type="command",command=`) {
		t.Fatalf("the guarded Docker turn carried no hook override:\n%s", dockerArgs)
	}
	if strings.Contains(string(dockerArgs), "aak_secret") {
		t.Fatalf("the agent key is in the argument list, which ps shows to every local user: %q", dockerArgs)
	}
}
