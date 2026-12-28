package pi

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/adapter/adaptertest"
	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

const testSession = "123e4567-e89b-42d3-a456-426614174000"

func TestSessionRecreatedOnANativeStartedTurn(t *testing.T) {
	for name, started := range map[string]bool{"resumed": true, "fresh": false} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "pi")
			script := "#!/bin/sh\ncat >/dev/null\n" +
				"printf '%s\\n' \"Warning: No project session found with id '" + testSession + "'; creating a new session with that id.\" >&2\n" +
				"printf '%s\\n' '{\"type\":\"session\",\"id\":\"" + testSession + "\"}' '{\"type\":\"turn_start\"}'\n"
			if err := testenv.WriteExecutable(path, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			turn, err := (&Adapter{Command: path, AllowNative: true, RuntimeRoot: filepath.Join(root, "runtime")}).Start(context.Background(), adapter.TurnSpec{TurnID: "recreated-" + name, Agent: adapter.AgentSpec{ID: "agt_test", Model: "ollama-cloud/gemma4:31b"}, CheckoutPath: root, AgentTools: testToolsConfig(t, "agt_test"), NativeSessionHandle: testSession, NativeSessionStarted: started, Mode: adapter.ModeNormal, NotesJSON: json.RawMessage(`[]`)})
			if err != nil {
				t.Fatal(err)
			}
			for range turn.Events() {
			}
			exit, err := turn.Wait()
			if err != nil {
				t.Fatal(err)
			}
			if exit.SessionRecreated != started {
				t.Fatalf("session recreated = %t, want %t", exit.SessionRecreated, started)
			}
		})
	}
}

func TestTurnPromptSeparatesInboxAskFromAttention(t *testing.T) {
	prompt, err := turnInput(adapter.TurnSpec{TurnID: "prompt", Agent: adapter.AgentSpec{ID: "agt_prompt"}, NotesJSON: json.RawMessage(`[]`)})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"reply_to":null,"attachments":null`, `"handoff":false,"outcome":null,"visual_plan":null,"appendix_pages":null`, "Every message with handoff true needs outcome: done when the task is complete and verified", `"needs_attention":false,"proposed_answers":null,"open_questions":null`, "a live @slug or @agent_id mention", "after four automatic replies with no human message between them, replies stop waking anyone", "never send acknowledgement-only", "publish the home-room summary"} {
		if !strings.Contains(string(prompt), want) {
			t.Fatalf("missing prompt guidance %q", want)
		}
	}
}

func TestTurnInputIncludesScopedDockerAttachmentAccess(t *testing.T) {
	input, err := turnInput(adapter.TurnSpec{TurnID: "turn_1", Agent: adapter.AgentSpec{Variant: "docker"},
		NotesJSON: json.RawMessage(`[{"attachments":[{"id":"att_1"}]}]`), ContextJSON: json.RawMessage(`{}`),
		AttachmentBaseURL: "http://host.docker.internal:9897/api/agent/turns/turn_1/attachments/", AttachmentBearer: "aat_private"})
	if err != nil || !strings.Contains(string(input), "aat_private") || !strings.Contains(string(input), "host.docker.internal:9897") {
		t.Fatalf("Docker attachment access missing: %s, %v", input, err)
	}
}

func testToolsConfig(t *testing.T, agent string) *adapter.AgentToolsAccess {
	t.Helper()
	return &adapter.AgentToolsAccess{AgentID: agent, ServerURL: "http://127.0.0.1:9897", Key: "aak_test", Command: "/usr/bin/aimebu"}
}

func TestConformance(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("script fixture")
	}
	root := t.TempDir()
	path := filepath.Join(root, "pi")
	marker := filepath.Join(root, "effect")
	script := `#!/bin/sh
prompt=$(cat)
case "$prompt" in
  *turn-events*)
    printf '%s\n' '{"type":"session","id":"SESSION"}' '{"type":"turn_start"}' \
      '{"type":"turn_end","message":{"role":"assistant","content":[{"type":"text","text":"{\"messages\":[]}"}],"usage":{"input":11,"output":7,"cost":{"total":0.01}}}}' \
      '{"type":"compaction_end","result":{"tokensBefore":100,"estimatedTokensAfter":20}}' \
      '{"type":"agent_settled","aborted":false}' ;;
  *turn-no_terminal*) printf '%s\n' '{"type":"session","id":"SESSION"}' '{"type":"turn_start"}' ;;
  *turn-cancel*) exec sleep 30 ;;
  *turn-crash_after_effect*) : > "EFFECT"; exit 17 ;;
esac
`
	script = strings.ReplaceAll(strings.ReplaceAll(script, "SESSION", testSession), "EFFECT", marker)
	if err := testenv.WriteExecutable(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	checkout := t.TempDir()
	config := testToolsConfig(t, "agt_test")
	adaptertest.Run(t, func(t *testing.T, scenario adaptertest.Scenario) (adapter.Adapter, adapter.TurnSpec, <-chan struct{}) {
		effected := make(chan struct{})
		if scenario == adaptertest.ScenarioCrashAfterEffect {
			go func() {
				for {
					if _, err := os.Stat(marker); err == nil {
						close(effected)
						return
					}
					time.Sleep(time.Millisecond)
				}
			}()
		} else {
			close(effected)
		}
		return &Adapter{Command: path, AllowNative: true, RuntimeRoot: filepath.Join(root, "runtime")},
			adapter.TurnSpec{TurnID: "turn-" + string(scenario), Agent: adapter.AgentSpec{ID: "agt_test", Model: "ollama-cloud/gemma4:31b"},
				CheckoutPath: checkout, AgentTools: config, NativeSessionHandle: testSession, Mode: adapter.ModeNormal,
				NotesJSON: json.RawMessage(`[]`)}, effected
	}, adaptertest.ChildProcess())
}

func TestNativeMCPAndDockerIsolation(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "pi")
	argsPath := filepath.Join(root, "args")
	envPath := filepath.Join(root, "env")
	forwardPath := filepath.Join(root, "forward")
	fixture, err := filepath.Abs(filepath.Join("testdata", "print.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(root, "key")
	// The container's own agent directory: what the launcher's command mode sees as PI_CODING_AGENT_DIR, and what the person has natively.
	realDir := filepath.Join(root, "real-agent")
	for name, content := range map[string]string{"models.json": `{"providers":{"mine":{}}}`, "auth.json": `{"mine":{"key":"x"}}`,
		"settings.json": `{"packages":["git:example/pkg"]}`, "mcp.json": `{"mcpServers":{}}`, "git/pkg/index.ts": "export {}", "sessions/old.jsonl": "{}", ".hidden": "h"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(realDir, name)), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(realDir, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PI_CODING_AGENT_DIR", realDir)
	script := "#!/bin/sh\n" +
		`if [ "$HARNESS_DOCKER_PRINT_FEATURES" = 1 ]; then echo forward_env; echo run_command; exit 0; fi` + "\n" +
		// Command mode: the launcher runs the line in the container, whose own variable names its agent directory; nothing is forwarded.
		`if [ -n "${HARNESS_DOCKER_RUN_COMMAND+x}" ]; then printf '%s' "${AIMEBU_AGENT_KEY:-}${HARNESS_DOCKER_FORWARD_ENV:-}" > ` + filepath.Join(root, "command-env") + "; PI_CODING_AGENT_DIR=" + realDir + ` exec sh -c "$HARNESS_DOCKER_RUN_COMMAND"; fi` + "\n" +
		"printf '%s\\n' \"$@\" > " + argsPath + "\nprintf '%s' \"${PI_CODING_AGENT_DIR:-}\" > " + envPath + "\n" +
		"printf '%s' \"${AIMEBU_AGENT_KEY:-}\" > " + keyPath + "\nprintf '%s' \"${HARNESS_DOCKER_FORWARD_ENV:-}\" > " + forwardPath + "\n" +
		"cat " + fixture + "\n"
	if err := testenv.WriteExecutable(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	config := testToolsConfig(t, "agt_test")
	for _, variant := range []string{"native", "docker"} {
		t.Run(variant, func(t *testing.T) {
			checkout := t.TempDir()
			a := &Adapter{Command: path, Variant: variant, AllowNative: true, RuntimeRoot: filepath.Join(root, "runtime")}
			// A real file and a real directory already under the names of linked entries are left as they are; the other links are made.
			realEntries := map[string]bool{}
			if variant == "docker" {
				sumReal := sha256.Sum256([]byte("agt_test"))
				pre := filepath.Join(checkout, ".aimebu", "pi", hex.EncodeToString(sumReal[:]))
				if err := os.MkdirAll(filepath.Join(pre, "git", "mine"), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(pre, "settings.json"), []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
				realEntries["settings.json"], realEntries["git"] = true, true
			}
			turn, err := a.Start(context.Background(), adapter.TurnSpec{TurnID: variant, Agent: adapter.AgentSpec{ID: "agt_test", Model: "ollama-cloud/gemma4:31b"},
				CheckoutPath: checkout, AgentTools: config, NativeSessionHandle: testSession, Mode: adapter.ModeNormal})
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
			envDir, err := os.ReadFile(envPath)
			if err != nil {
				t.Fatal(err)
			}
			forward, err := os.ReadFile(forwardPath)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(args), "--session-id\n"+testSession) || !strings.Contains(string(args), "--session-dir\n"+filepath.Join(checkout, ".aimebu", "pi-sessions")) {
				t.Fatalf("session args=%q", args)
			}
			// The allowlist names every MCP tool: Pi keeps an unmatched MCP tool registered but inactive,
			// so a direct tool is declared to the model only when the allowlist matches it.
			if !strings.Contains(string(args), "mcp__*") || strings.Contains(string(args), "--no-mcp") || strings.Contains(string(args), "--mcp-config") {
				t.Fatalf("%s toolbox args=%q", variant, args)
			}
			// Pi Docker may run with the pi-mcp-adapter package, which names aimebu's tools aimebu_<tool>.
			if hasAdapterNames := strings.Contains(string(args), "aimebu_*"); hasAdapterNames != (variant == "docker") {
				t.Fatalf("%s allowlist must name the adapter's tool spelling only for Docker: %q", variant, args)
			}
			sum := sha256.Sum256([]byte("agt_test"))
			privateDir := filepath.Join(root, "runtime", hex.EncodeToString(sum[:]))
			if variant == "docker" {
				privateDir = filepath.Join(checkout, ".aimebu", "pi", hex.EncodeToString(sum[:]))
			}
			// The private directory replaces Pi's agent directory, so what Pi needs to find its models and login must be linked into it:
			// everything for Docker (the container's own directory, but mcp.json and sessions), and the person's models and login natively.
			wantLinked := map[string]bool{"models.json": true, "auth.json": true}
			if variant == "docker" {
				for _, name := range []string{"settings.json", "git", ".hidden"} {
					wantLinked[name] = true
				}
			}
			entries, err := os.ReadDir(privateDir)
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range entries {
				if entry.Name() == "mcp.json" {
					if entry.Type()&os.ModeSymlink != 0 {
						t.Fatal("the private mcp.json must be the adapter's own file, not a link to the person's")
					}
					continue
				}
				if entry.Name() == commandGuardExtensionFile {
					if entry.Type()&os.ModeSymlink != 0 {
						t.Fatal("the command-guard extension must be the adapter's own file, not a link")
					}
					continue
				}
				if realEntries[entry.Name()] {
					if entry.Type()&os.ModeSymlink != 0 {
						t.Fatalf("a real %s in the private directory must be left alone, not replaced by a link", entry.Name())
					}
					delete(wantLinked, entry.Name())
					continue
				}
				target, err := os.Readlink(filepath.Join(privateDir, entry.Name()))
				if err != nil || target != filepath.Join(realDir, entry.Name()) || !wantLinked[entry.Name()] {
					t.Fatalf("unexpected entry %q in the private agent directory: target=%q err=%v", entry.Name(), target, err)
				}
				delete(wantLinked, entry.Name())
			}
			if variant == "docker" {
				// The real file and the real directory survive unchanged: same type, same content, nothing linked into the directory.
				if data, err := os.ReadFile(filepath.Join(privateDir, "settings.json")); err != nil || string(data) != "{}" {
					t.Fatalf("the real settings.json must be untouched: %q err=%v", data, err)
				}
				if info, err := os.Lstat(filepath.Join(privateDir, "git")); err != nil || !info.IsDir() {
					t.Fatalf("the real git directory must stay a directory: %v err=%v", info, err)
				}
				if inner, err := os.ReadDir(filepath.Join(privateDir, "git")); err != nil || len(inner) != 1 || inner[0].Name() != "mine" {
					t.Fatalf("nothing may be linked into the real git directory: %v err=%v", inner, err)
				}
			}
			if len(wantLinked) != 0 {
				t.Fatalf("missing links in the private agent directory: %v", wantLinked)
			}
			if variant == "docker" {
				// The layering run forwards nothing: no key and no variable list.
				if env, err := os.ReadFile(filepath.Join(root, "command-env")); err != nil || len(env) != 0 {
					t.Fatalf("the layering command must carry no key and forward nothing: %q err=%v", env, err)
				}
			}
			var configPath string
			if variant == "native" {
				if string(envDir) == "" {
					t.Fatal("native Pi config directory was not isolated")
				}
				configPath = filepath.Join(root, "runtime", hex.EncodeToString(sum[:]), "mcp.json")
			} else {
				// The container's config directory is under the mirrored checkout, named by the variable the launcher forwards.
				if !strings.Contains(string(args), "--session-dir\n"+filepath.Join(checkout, ".aimebu", "pi-sessions")) || string(envDir) != filepath.Join(checkout, ".aimebu", "pi", hex.EncodeToString(sum[:])) {
					t.Fatalf("docker Pi config directory=%q args=%q", envDir, args)
				}
				if string(forward) != "PI_CODING_AGENT_DIR,AIMEBU_AGENT_KEY,GIT_CONFIG_COUNT,AIMEBU_GUARD_CHECKOUT,AIMEBU_GUARD_SHIMDIR,AIMEBU_COMMIT_GUARD_URL,GIT_CONFIG_KEY_0,GIT_CONFIG_VALUE_0,GIT_CONFIG_KEY_1,GIT_CONFIG_VALUE_1,GIT_CONFIG_KEY_2,GIT_CONFIG_VALUE_2,GIT_CONFIG_KEY_3,GIT_CONFIG_VALUE_3,GIT_CONFIG_KEY_4,GIT_CONFIG_VALUE_4,GIT_CONFIG_KEY_5,GIT_CONFIG_VALUE_5,GIT_CONFIG_KEY_6,GIT_CONFIG_VALUE_6,GIT_CONFIG_KEY_7,GIT_CONFIG_VALUE_7" {
					t.Fatalf("the launcher is told which variables to forward: %q", forward)
				}
				configPath = filepath.Join(checkout, ".aimebu", "pi", hex.EncodeToString(sum[:]), "mcp.json")
			}
			info, err := os.Stat(configPath)
			if err != nil || info.Mode().Perm() != 0600 {
				t.Fatalf("private Pi config mode=%v err=%v", info, err)
			}
			data, err := os.ReadFile(configPath)
			if err != nil {
				t.Fatal(err)
			}
			wantHost := "127.0.0.1"
			if variant == "docker" {
				wantHost = "host.docker.internal"
			}
			if !strings.Contains(string(data), wantHost+":9897/api/agent/mcp") {
				t.Fatalf("private Pi endpoint=%q err=%v", data, err)
			}
			// The key is not in the file, nor in the arguments: the header names the variable Pi expands, and the key travels in the
			// environment (to the harness directly when native, through the launcher by name when Docker).
			if strings.Contains(string(data), config.Key) || !strings.Contains(string(data), "Bearer ${AIMEBU_AGENT_KEY}") || strings.Contains(string(args), config.Key) {
				t.Fatalf("the key must not be in the private Pi config or the arguments: %s / %q", data, args)
			}
			if key, err := os.ReadFile(keyPath); err != nil || string(key) != config.Key {
				t.Fatalf("the key reaches the launcher only in its environment: %q err=%v", key, err)
			}
		})
	}
}

// A Docker launcher that cannot forward environment variables would start Pi without its configuration and toolbox: the turn is refused
// before anything starts, naming the way out.
func TestDockerTurnRefusesALauncherWithoutForwardEnv(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "pi-docker")
	script := "#!/bin/sh\necho 1.1.0\n"
	if err := testenv.WriteExecutable(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	a := &Adapter{Command: path, Variant: "docker"}
	_, err := a.Start(context.Background(), adapter.TurnSpec{TurnID: "old-launcher", Agent: adapter.AgentSpec{ID: "agt_test", Model: "ollama-cloud/gemma4:31b"},
		CheckoutPath: t.TempDir(), AgentTools: testToolsConfig(t, "agt_test"), NativeSessionHandle: testSession, Mode: adapter.ModeNormal})
	if err == nil || !strings.Contains(err.Error(), "forward environment variables") {
		t.Fatalf("an old launcher must be refused with the way out: %v", err)
	}
}

func TestLargeTurnPromptUsesStdin(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("script fixture")
	}
	root := t.TempDir()
	command := filepath.Join(root, "pi")
	argsPath := filepath.Join(root, "args")
	inputPath := filepath.Join(root, "input")
	fixture, err := filepath.Abs(filepath.Join("testdata", "print.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + argsPath + "\ncat > " + inputPath + "\ncat " + fixture + "\n"
	if err := testenv.WriteExecutable(command, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	longNote := strings.Repeat("x", 160*1024)
	notes, err := json.Marshal([]map[string]string{{"body": longNote}})
	if err != nil {
		t.Fatal(err)
	}
	a := &Adapter{Command: command, Variant: "native", AllowNative: true, RuntimeRoot: filepath.Join(root, "runtime")}
	turn, err := a.Start(context.Background(), adapter.TurnSpec{TurnID: "pi-large", Agent: adapter.AgentSpec{ID: "agt_large_pi", Model: "ollama-cloud/gemma4:31b"},
		CheckoutPath: t.TempDir(), AgentTools: testToolsConfig(t, "agt_large_pi"), NativeSessionHandle: testSession,
		Mode: adapter.ModeNormal, NotesJSON: notes})
	if err != nil {
		t.Fatal(err)
	}
	for range turn.Events() {
	}
	if exit, err := turn.Wait(); err != nil || !exit.TerminalEvent {
		t.Fatalf("exit=%+v error=%v", exit, err)
	}
	args, err := os.ReadFile(argsPath)
	if err != nil || strings.Contains(string(args), longNote[:100]) {
		t.Fatalf("large prompt appeared in argv: error=%v", err)
	}
	input, err := os.ReadFile(inputPath)
	if err != nil || !strings.Contains(string(input), longNote) {
		t.Fatalf("large prompt absent from stdin: bytes=%d error=%v", len(input), err)
	}
}

func TestParserRequiresMatchingSessionAndSettledRun(t *testing.T) {
	for _, scenario := range []struct{ name, lines string }{
		{"wrong session", `'{"type":"session","id":"wrong"}' '{"type":"turn_end","message":{"role":"assistant","content":[{"type":"text","text":"{\"messages\":[]}"}]}}' '{"type":"agent_settled","aborted":false}'`},
		{"missing turn end", `'{"type":"session","id":"` + testSession + `"}' '{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"{\"messages\":[]}"}]}}' '{"type":"agent_settled","aborted":false}'`},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "pi")
			script := "#!/bin/sh\nprintf '%s\\n' " + scenario.lines + "\n"
			if err := testenv.WriteExecutable(path, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			turn, err := (&Adapter{Command: path, AllowNative: true}).Start(context.Background(), adapter.TurnSpec{TurnID: "incomplete", Agent: adapter.AgentSpec{ID: "agt_test", Model: "ollama-cloud/gemma4:31b"}, CheckoutPath: root, NativeSessionHandle: testSession, Mode: adapter.ModeCorrection})
			if err != nil {
				t.Fatal(err)
			}
			for range turn.Events() {
			}
			exit, err := turn.Wait()
			if err != nil || exit.TerminalEvent {
				t.Fatalf("incomplete Pi turn exit=%+v err=%v", exit, err)
			}
		})
	}
}

func TestCorrectionAndDiagnosticDisableActionTools(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "pi")
	argsPath := filepath.Join(root, "args")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + argsPath + "\nprintf '%s\\n' '{\"type\":\"session\",\"id\":\"" + testSession + "\"}'\n"
	if err := testenv.WriteExecutable(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []adapter.Mode{adapter.ModeCorrection, adapter.ModeDiagnostic} {
		turn, err := (&Adapter{Command: path, AllowNative: true}).Start(context.Background(), adapter.TurnSpec{TurnID: string(mode),
			Agent: adapter.AgentSpec{ID: "agt_test", Model: "ollama-cloud/gemma4:31b"}, CheckoutPath: root,
			NativeSessionHandle: testSession, Mode: mode})
		if err != nil {
			t.Fatal(err)
		}
		for range turn.Events() {
		}
		if _, err := turn.Wait(); err != nil {
			t.Fatal(err)
		}
		args, err := os.ReadFile(argsPath)
		if err != nil || !strings.Contains(string(args), "--tools\nread,grep,find,ls\n") || !strings.Contains(string(args), "--no-mcp\n") || strings.Contains(string(args), "--mcp-config") {
			t.Fatalf("%s args=%q err=%v", mode, args, err)
		}
	}
}

func TestPrintFixtureParsesSessionAnswerUsageAndCompaction(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "pi")
	fixture, err := filepath.Abs(filepath.Join("testdata", "print.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if err := testenv.WriteExecutable(path, []byte("#!/bin/sh\ncat "+fixture+"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	turn, err := (&Adapter{Command: path, AllowNative: true}).Start(context.Background(), adapter.TurnSpec{TurnID: "fixture", Agent: adapter.AgentSpec{ID: "agt_test", Model: "ollama-cloud/gemma4:31b"}, CheckoutPath: root, NativeSessionHandle: testSession, Mode: adapter.ModeCorrection})
	if err != nil {
		t.Fatal(err)
	}
	var handle, answer string
	var usage *adapter.Usage
	var compact *adapter.Compaction
	for event := range turn.Events() {
		switch event.Kind {
		case adapter.EventNativeSessionStarted:
			handle = event.NativeSessionHandle
		case adapter.EventFinalAnswer:
			answer = string(event.Answer)
		case adapter.EventUsage:
			usage = event.Usage
		case adapter.EventCompaction:
			compact = event.Compaction
		}
	}
	exit, err := turn.Wait()
	if err != nil || !exit.TerminalEvent || handle != testSession || !strings.Contains(answer, "BLUE-314") ||
		usage == nil || usage.TokensIn == nil || *usage.TokensIn != 11 || usage.CostEstimate == nil || *usage.CostEstimate != 0.01 ||
		compact == nil || compact.PreTokens != 2125 || compact.PostTokens != 2033 {
		t.Fatalf("fixture handle=%q answer=%q usage=%+v compact=%+v exit=%+v err=%v", handle, answer, usage, compact, exit, err)
	}
}

// Once Pi exits, a descendant that inherited stdout must not keep the turn from reporting ProcessExit and finishing: the
// turn used to scan stdout to EOF before it reaped the harness, so a background child that kept the pipe open held the turn —
// and the agent — open forever. The scan now runs beside the wait and is drained under a grace once the process is reaped.
func TestTurnEndsWhenDescendantHoldsStdout(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("script fixture")
	}
	run := func(t *testing.T, output string) (gotExit, gotAnswer bool) {
		t.Helper()
		root := t.TempDir()
		pidFile := filepath.Join(root, "descendant.pid")
		path := filepath.Join(root, "pi")
		script := "#!/bin/sh\ncat >/dev/null\n" + output + "\nsleep 30 2>/dev/null &\nprintf '%s' \"$!\" > " + pidFile + "\nexit 0\n"
		if err := testenv.WriteExecutable(path, []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
		turn, err := (&Adapter{Command: path, AllowNative: true}).Start(context.Background(), adapter.TurnSpec{TurnID: "held-stdout",
			Agent: adapter.AgentSpec{ID: "agt_test", Model: "ollama-cloud/gemma4:31b"}, CheckoutPath: root, Mode: adapter.ModeCorrection,
			NativeSessionHandle: testSession, NotesJSON: json.RawMessage(`[]`)})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			data, err := os.ReadFile(pidFile)
			if err != nil {
				return
			}
			if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		})
		done := make(chan struct{})
		go func() {
			defer close(done)
			for event := range turn.Events() {
				switch event.Kind {
				case adapter.EventFinalAnswer:
					gotAnswer = true
				case adapter.EventProcessExit:
					gotExit = true
				}
			}
			_, _ = turn.Wait()
		}()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			_ = turn.Cancel()
			t.Fatal("the turn did not finish when a descendant held stdout open")
		}
		return gotExit, gotAnswer
	}
	t.Run("a terminal answer survives the drain", func(t *testing.T) {
		gotExit, gotAnswer := run(t, "cat "+func() string { p, _ := filepath.Abs(filepath.Join("testdata", "print.jsonl")); return p }())
		if !gotExit || !gotAnswer {
			t.Fatalf("process exit emitted=%t final answer emitted=%t", gotExit, gotAnswer)
		}
	})
	t.Run("a turn without a terminal answer still closes", func(t *testing.T) {
		gotExit, gotAnswer := run(t, `printf '%s\n' '{"type":"session","id":"`+testSession+`"}' '{"type":"turn_start"}'`)
		if !gotExit || gotAnswer {
			t.Fatalf("process exit emitted=%t final answer emitted=%t", gotExit, gotAnswer)
		}
	})
}

// A slow consumer of the turn's events is the turn's own progress, not a stalled stream: a consumer that starts late
// (the supervisor busy journaling) still gets every event — the terminal record included — from a turn whose harness
// wrote all of its output before a normal exit. The scan is not cut while a line's handling is still running, however
// far past the grace that runs.
func TestTurnSurvivesASlowEventConsumer(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("script fixture")
	}
	root := t.TempDir()
	path := filepath.Join(root, "pi")
	fixture, err := filepath.Abs(filepath.Join("testdata", "print.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	// Far more activity events than the turn's event channel holds, so the scan blocks in a handler while the consumer
	// is still not draining.
	var b strings.Builder
	b.WriteString("#!/bin/sh\ncat >/dev/null\n")
	for i := 0; i < 1000; i++ {
		b.WriteString("printf '%s\\n' '{\"type\":\"tool_execution_start\",\"toolCallId\":\"x\",\"toolName\":\"bash\"}'\n")
	}
	b.WriteString("cat " + fixture + "\n")
	if err := testenv.WriteExecutable(path, []byte(b.String()), 0700); err != nil {
		t.Fatal(err)
	}
	turn, err := (&Adapter{Command: path, AllowNative: true}).Start(context.Background(), adapter.TurnSpec{TurnID: "slow-consumer",
		Agent: adapter.AgentSpec{ID: "agt_test", Model: "ollama-cloud/gemma4:31b"}, CheckoutPath: root, Mode: adapter.ModeCorrection,
		NativeSessionHandle: testSession, NotesJSON: json.RawMessage(`[]`)})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(600 * time.Millisecond)
	var gotAnswer, gotExit bool
	done := make(chan struct{})
	go func() {
		defer close(done)
		for event := range turn.Events() {
			if event.Kind == adapter.EventFinalAnswer {
				gotAnswer = true
			}
			if event.Kind == adapter.EventProcessExit {
				gotExit = true
			}
		}
		_, _ = turn.Wait()
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		_ = turn.Cancel()
		t.Fatal("the turn did not finish for a late consumer")
	}
	if !gotExit || !gotAnswer {
		t.Fatalf("a normal exit lost its terminal record: process exit emitted=%t final answer emitted=%t", gotExit, gotAnswer)
	}
}

func TestCompactUsesRPC(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "pi")
	requestPath := filepath.Join(root, "request")
	script := "#!/bin/sh\nread request\nprintf '%s' \"$request\" > " + requestPath + "\nprintf '%s\\n' '{\"type\":\"compaction_start\",\"reason\":\"manual\"}' '{\"type\":\"compaction_end\",\"result\":{\"tokensBefore\":2125,\"estimatedTokensAfter\":2033}}'\n"
	if err := testenv.WriteExecutable(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	compact, err := (&Adapter{Command: path, AllowNative: true}).Compact(context.Background(), adapter.TurnSpec{
		Agent: adapter.AgentSpec{ID: "agt_test", Model: "ollama-cloud/gemma4:31b"}, CheckoutPath: root, NativeSessionHandle: testSession})
	if err != nil || compact.PreTokens != 2125 || compact.PostTokens != 2033 {
		t.Fatalf("compact=%+v err=%v", compact, err)
	}
	request, err := os.ReadFile(requestPath)
	if err != nil || string(request) != `{"type":"compact"}` {
		t.Fatalf("RPC request=%q err=%v", request, err)
	}
}

func TestLiveCanary(t *testing.T) {
	docker := os.Getenv("AIMEBU_LIVE_PI_DOCKER") == "1"
	if !docker && os.Getenv("AIMEBU_LIVE_PI") != "1" {
		t.Skip("set AIMEBU_LIVE_PI=1 or AIMEBU_LIVE_PI_DOCKER=1 for the two-turn Pi canary")
	}
	checkout := t.TempDir()
	a := New(filepath.Join(t.TempDir(), "runtime"))
	variant := "native"
	if docker {
		cwd, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		base := filepath.Join(cwd, "..", "..", "..", "tmp")
		if err := os.MkdirAll(base, 0700); err != nil {
			t.Fatal(err)
		}
		checkout, err = os.MkdirTemp(base, "pi-docker-canary-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(checkout) })
		a, variant = NewDocker(), "docker"
	} else {
		a.AllowNative = true
	}
	var random [8]byte
	if _, err := rand.Read(random[:]); err != nil {
		t.Fatal(err)
	}
	nonce := hex.EncodeToString(random[:])
	config := testToolsConfig(t, "agt_live_pi")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	run := func(id, note string, started bool) (string, bool) {
		notes, _ := json.Marshal([]map[string]string{{"body": note}})
		turn, err := a.Start(ctx, adapter.TurnSpec{TurnID: id, Agent: adapter.AgentSpec{ID: "agt_live_pi", Variant: variant, Model: "ollama-cloud/gemma4:31b"},
			CheckoutPath: checkout, AgentTools: config, NativeSessionHandle: testSession, NativeSessionStarted: started,
			Mode: adapter.ModeNormal, NotesJSON: notes, ContextJSON: json.RawMessage(`{"rooms":[{"room_id":"canary"}]}`)})
		if err != nil {
			t.Fatal(err)
		}
		var answer string
		confirmed := false
		for event := range turn.Events() {
			if event.Kind == adapter.EventNativeSessionStarted {
				confirmed = event.NativeSessionHandle == testSession
			}
			if event.Kind == adapter.EventFinalAnswer {
				answer = string(event.Answer)
			}
		}
		exit, err := turn.Wait()
		if err != nil || !exit.TerminalEvent || answer == "" {
			t.Fatalf("Pi canary exit=%+v err=%v answer=%q", exit, err, answer)
		}
		return answer, confirmed
	}
	_, confirmed := run("pi-first", "Remember nonce "+nonce+". Reply with valid JSON in room canary.", false)
	if !confirmed {
		t.Fatal("Pi did not confirm its server-issued session ID")
	}
	answer, _ := run("pi-second", "Recall the nonce from the previous turn and reply with it in room canary as JSON.", true)
	if !strings.Contains(answer, nonce) {
		t.Fatalf("Pi did not recall nonce: %q", answer)
	}
}

func TestToolExecutionEventsCarryToolIDs(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "pi")
	script := "#!/bin/sh\ncat >/dev/null\nprintf '%s\\n' '{\"type\":\"turn_start\"}' '{\"type\":\"tool_execution_start\",\"toolCallId\":\"call-1\",\"toolName\":\"bash\",\"args\":{\"command\":\"timeout 300 cargo test | tail -8 aak_secret\"}}' '{\"type\":\"tool_execution_end\",\"toolCallId\":\"call-1\"}'\n"
	if err := testenv.WriteExecutable(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	turn, err := (&Adapter{Command: path, AllowNative: true}).Start(context.Background(), adapter.TurnSpec{TurnID: "tool-ids", Agent: adapter.AgentSpec{ID: "agt_test", Model: "ollama-cloud/gemma4:31b"}, CheckoutPath: root, NativeSessionHandle: testSession, Mode: adapter.ModeCorrection})
	if err != nil {
		t.Fatal(err)
	}
	var got [][]adapter.ToolEvent
	for event := range turn.Events() {
		if event.Kind == adapter.EventActivity {
			got = append(got, event.Tools)
		}
	}
	_, _ = turn.Wait()
	if lo, ok := turn.(interface{ LastOutput() time.Time }); !ok || time.Since(lo.LastOutput()) > time.Minute {
		t.Fatalf("turn must report raw output liveness, got %v", turn)
	}
	want := [][]adapter.ToolEvent{nil, {{ID: "call-1", Name: "bash", Command: "timeout 300 cargo test | tail -8 [redacted]"}}, {{ID: "call-1", Done: true}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("tool events = %+v, want %+v", got, want)
	}
}

func TestRetriesExhaustedExitNamesTheProviderError(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "pi")
	failed := `{"type":"turn_end","message":{"role":"assistant","content":[],"stopReason":"error","errorMessage":"429 weekly limit"}}`
	script := "#!/bin/sh\ncat >/dev/null\n" +
		"printf '%s\\n' \"Warning: No project session found with id '" + testSession + "'; creating a new session with that id.\" \"real launcher noise\" >&2\n" +
		"printf '%s\\n' '{\"type\":\"session\",\"id\":\"" + testSession + "\"}' '{\"type\":\"turn_start\"}' '" + failed + "' " +
		"'{\"type\":\"auto_retry_start\",\"attempt\":1,\"maxAttempts\":3,\"delayMs\":2000,\"errorMessage\":\"429 weekly limit\"}' " +
		"'{\"type\":\"turn_start\"}' '" + failed + "' " +
		"'{\"type\":\"auto_retry_end\",\"success\":false,\"attempt\":3,\"finalError\":\"429 weekly usage limit, try again in 3 hours\"}'\n"
	if err := testenv.WriteExecutable(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	turn, err := (&Adapter{Command: path, AllowNative: true, RuntimeRoot: filepath.Join(root, "runtime")}).Start(context.Background(), adapter.TurnSpec{TurnID: "retries", Agent: adapter.AgentSpec{ID: "agt_test", Model: "ollama-cloud/gemma4:31b"}, CheckoutPath: root, AgentTools: testToolsConfig(t, "agt_test"), NativeSessionHandle: testSession, Mode: adapter.ModeNormal, NotesJSON: json.RawMessage(`[]`)})
	if err != nil {
		t.Fatal(err)
	}
	for range turn.Events() {
	}
	exit, err := turn.Wait()
	if err != nil || exit.TerminalEvent || exit.ExitCode != 0 {
		t.Fatalf("exhausted retries must be a non-terminal clean exit: exit=%+v err=%v", exit, err)
	}
	if want := "Pi provider error: 429 weekly usage limit, try again in 3 hours"; exit.ErrorEvent != want {
		t.Fatalf("error event = %q, want %q", exit.ErrorEvent, want)
	}
	if strings.Contains(exit.StderrTail, "No project session found") || !strings.Contains(exit.StderrTail, "real launcher noise") {
		t.Fatalf("stderr must drop only the session notice: %q", exit.StderrTail)
	}
}

func TestSuccessfulRetryLeavesNoProviderError(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "pi")
	script := "#!/bin/sh\ncat >/dev/null\nprintf '%s\\n' " +
		"'{\"type\":\"turn_end\",\"message\":{\"role\":\"assistant\",\"content\":[],\"stopReason\":\"error\",\"errorMessage\":\"503 overloaded\"}}' " +
		"'{\"type\":\"auto_retry_end\",\"success\":true,\"attempt\":1}'\n"
	if err := testenv.WriteExecutable(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	turn, err := (&Adapter{Command: path, AllowNative: true, RuntimeRoot: filepath.Join(root, "runtime")}).Start(context.Background(), adapter.TurnSpec{TurnID: "recovered", Agent: adapter.AgentSpec{ID: "agt_test", Model: "ollama-cloud/gemma4:31b"}, CheckoutPath: root, AgentTools: testToolsConfig(t, "agt_test"), NativeSessionHandle: testSession, Mode: adapter.ModeNormal, NotesJSON: json.RawMessage(`[]`)})
	if err != nil {
		t.Fatal(err)
	}
	for range turn.Events() {
	}
	exit, _ := turn.Wait()
	if exit.ErrorEvent != "" {
		t.Fatalf("a retry that succeeded left an error behind: %q", exit.ErrorEvent)
	}
}

func TestPiUsageCarriesCacheTokensWhenReported(t *testing.T) {
	var usage piUsage
	if err := json.Unmarshal([]byte(`{"input":11,"output":3,"cacheRead":40,"cacheWrite":6,"cost":{"total":0.01}}`), &usage); err != nil {
		t.Fatal(err)
	}
	if usage.CacheRead == nil || *usage.CacheRead != 40 || usage.CacheWrite == nil || *usage.CacheWrite != 6 {
		t.Fatalf("cache: %+v", usage)
	}
	if err := json.Unmarshal([]byte(`{"input":11,"output":3}`), &usage); err != nil {
		t.Fatal(err)
	}
}

// Without command mode the launcher cannot build the container's agent directory: Pi would start with no model, so the turn is refused first.
func TestDockerTurnRefusesALauncherWithoutRunCommand(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "pi-docker")
	script := "#!/bin/sh\necho forward_env\n"
	if err := testenv.WriteExecutable(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	a := &Adapter{Command: path, Variant: "docker"}
	_, err := a.Start(context.Background(), adapter.TurnSpec{TurnID: "no-run-command", Agent: adapter.AgentSpec{ID: "agt_test", Model: "ollama-cloud/gemma4:31b"},
		CheckoutPath: t.TempDir(), AgentTools: testToolsConfig(t, "agt_test"), NativeSessionHandle: testSession, Mode: adapter.ModeNormal})
	if err == nil || !strings.Contains(err.Error(), "support run_command") {
		t.Fatalf("a launcher without command mode must be refused with the way out: %v", err)
	}
}

// A stale link from an earlier turn is followed to the container's current entries: one that vanished is dropped, one that appeared is added.
func TestLinkUserFilesReplacesStaleLinks(t *testing.T) {
	root := t.TempDir()
	source, dir := filepath.Join(root, "user"), filepath.Join(root, "private")
	for _, d := range []string{source, dir} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(source, "models.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "gone"), filepath.Join(dir, "auth.json")); err != nil {
		t.Fatal(err)
	}
	if err := linkUserFiles(dir, source, "models.json", "auth.json"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "auth.json")); err == nil {
		t.Fatal("a stale link to a file the person no longer has must be dropped")
	}
	if got, err := os.Readlink(filepath.Join(dir, "models.json")); err != nil || got != filepath.Join(source, "models.json") {
		t.Fatalf("models.json link=%q err=%v", got, err)
	}
}

// A launcher that refuses the layering run with 126 and no exit marker is a container image from before command runs: the way out is named.
func TestDockerLayeringRefusedByAnOldImageNamesTheRebuild(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "pi-docker")
	script := "#!/bin/sh\n" +
		`if [ "$HARNESS_DOCKER_PRINT_FEATURES" = 1 ]; then echo forward_env; echo run_command; exit 0; fi` + "\n" +
		`if [ -n "${HARNESS_DOCKER_RUN_COMMAND+x}" ]; then [ -n "$HARNESS_DOCKER_EXIT_MARKER" ] || exit 99; echo refused >&2; exit 126; fi` + "\n"
	if err := testenv.WriteExecutable(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	a := &Adapter{Command: path, Variant: "docker"}
	_, err := a.Start(context.Background(), adapter.TurnSpec{TurnID: "old-image", Agent: adapter.AgentSpec{ID: "agt_test", Model: "ollama-cloud/gemma4:31b"},
		CheckoutPath: t.TempDir(), AgentTools: testToolsConfig(t, "agt_test"), NativeSessionHandle: testSession, Mode: adapter.ModeNormal})
	if err == nil || !strings.Contains(err.Error(), "rebuild the harness image") {
		t.Fatalf("an old image must be refused with the rebuild hint: %v", err)
	}
}

// probeRetryTiming shrinks the turn-start feature probe's budget for one test (internal/adapter, ProbedDockerFeatures).
func probeRetryTiming(t *testing.T, attempt, backoff, backoffMax, budget time.Duration, maxAttempts int) {
	t.Helper()
	oldAttempt, oldBackoff, oldBackoffMax, oldBudget, oldMaxAttempts := adapter.LauncherProbeAttempt, adapter.LauncherProbeBackoff, adapter.LauncherProbeBackoffMax, adapter.LauncherProbeBudget, adapter.LauncherProbeMaxAttempts
	adapter.LauncherProbeAttempt, adapter.LauncherProbeBackoff, adapter.LauncherProbeBackoffMax, adapter.LauncherProbeBudget, adapter.LauncherProbeMaxAttempts = attempt, backoff, backoffMax, budget, maxAttempts
	t.Cleanup(func() {
		adapter.LauncherProbeAttempt, adapter.LauncherProbeBackoff, adapter.LauncherProbeBackoffMax, adapter.LauncherProbeBudget, adapter.LauncherProbeMaxAttempts = oldAttempt, oldBackoff, oldBackoffMax, oldBudget, oldMaxAttempts
	})
}

// A host whose disk I/O a heavy run saturates delays the launcher's feature probe past the first attempt's deadline:
// the turn start retries the probe within its budget instead of failing, and the turn starts.
func TestDockerTurnStartSurvivesAProbeThatAnswersAfterItsFirstDeadline(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("script fixture")
	}
	root := t.TempDir()
	path := filepath.Join(root, "pi-docker")
	count := filepath.Join(root, "count")
	fixture, err := filepath.Abs(filepath.Join("testdata", "print.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\n" +
		`if [ "$HARNESS_DOCKER_PRINT_FEATURES" = 1 ]; then` + "\n" +
		"  sleep 0.3\n" +
		"  n=$(cat " + count + " 2>/dev/null || echo 0); n=$((n+1)); echo $n > " + count + "\n" +
		"  if [ \"$n\" = 1 ]; then sleep 30; fi\n" +
		"  echo forward_env; echo run_command; exit 0\n" +
		"fi\n" +
		`if [ -n "${HARNESS_DOCKER_RUN_COMMAND+x}" ]; then exec sh -c "$HARNESS_DOCKER_RUN_COMMAND"; fi` + "\n" +
		"cat " + fixture + "\n"
	if err := testenv.WriteExecutable(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	// The layer's command mode runs inside the "container": it needs the container's own Pi agent directory.
	realDir := filepath.Join(root, "real-agent")
	for name, content := range map[string]string{"models.json": `{"providers":{"mine":{}}}`, "settings.json": `{}`} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(realDir, name)), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(realDir, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PI_CODING_AGENT_DIR", realDir)
	script = strings.Replace(script, `exec sh -c "$HARNESS_DOCKER_RUN_COMMAND"`, "PI_CODING_AGENT_DIR="+realDir+` exec sh -c "$HARNESS_DOCKER_RUN_COMMAND"`, 1)
	if err := testenv.WriteExecutable(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	probeRetryTiming(t, 2*time.Second, 20*time.Millisecond, 40*time.Millisecond, time.Minute, 4)
	a := &Adapter{Command: path, Variant: "docker"}
	turn, err := a.Start(context.Background(), adapter.TurnSpec{TurnID: "slow-probe", Agent: adapter.AgentSpec{ID: "agt_test", Model: "ollama-cloud/gemma4:31b"},
		CheckoutPath: t.TempDir(), AgentTools: testToolsConfig(t, "agt_test"), NativeSessionHandle: testSession, Mode: adapter.ModeNormal})
	if err != nil {
		t.Fatal(err)
	}
	for range turn.Events() {
	}
	if exit, err := turn.Wait(); err != nil || !exit.TerminalEvent {
		t.Fatalf("exit=%+v err=%v", exit, err)
	}
	data, err := os.ReadFile(count)
	if err != nil || strings.TrimSpace(string(data)) != "2" {
		t.Fatalf("the probe ran %q times, want 2: %v", data, err)
	}
}

// A launcher that never answers its probe: the budget runs out, the turn start fails once with the sentinel whose
// text names the slow host and the elapsed time, and the harness is never started.
func TestDockerTurnStartFailsWithTheProbeSentinelWhenTheProbeNeverAnswers(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("script fixture")
	}
	root := t.TempDir()
	path := filepath.Join(root, "pi-docker")
	script := "#!/bin/sh\n" +
		`if [ "$HARNESS_DOCKER_PRINT_FEATURES" = 1 ]; then sleep 30; fi` + "\n" +
		"echo started-the-harness\n"
	if err := testenv.WriteExecutable(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	probeRetryTiming(t, 2*time.Second, 10*time.Millisecond, 20*time.Millisecond, time.Minute, 2)
	a := &Adapter{Command: path, Variant: "docker"}
	_, err := a.Start(context.Background(), adapter.TurnSpec{TurnID: "hanging-probe", Agent: adapter.AgentSpec{ID: "agt_test", Model: "ollama-cloud/gemma4:31b"},
		CheckoutPath: t.TempDir(), AgentTools: testToolsConfig(t, "agt_test"), NativeSessionHandle: testSession, Mode: adapter.ModeNormal})
	if err == nil || !errors.Is(err, adapter.ErrLauncherProbeTimeout) {
		t.Fatalf("err=%v", err)
	}
	if !strings.Contains(err.Error(), "too slow") || !strings.Contains(err.Error(), "attempts") {
		t.Fatalf("the failure does not say why: %v", err)
	}
}

// A consumer that stops draining leaves the turn's event channel full, and the scan's handler blocked mid-emit once the
// harness has been reaped: the handler is inside Emit, queueing the turn's own output, so it is waited for — the cap
// does not cut it — and once a consumer returns, the whole backlog it had held up is delivered, the process exit last.
// The turn's own cancel is what would end such a wait without a consumer (the helper's own tests cover that cut).
func TestFullEventChannelAfterTheReapStillDeliversTheWholeBacklog(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("script fixture")
	}
	root := t.TempDir()
	path := filepath.Join(root, "pi")
	// Far more activity events than the turn's event channel holds (cap 128), so the scan blocks in a handler with the
	// rest of the backlog still unread, and the harness's own exit follows.
	var b strings.Builder
	b.WriteString("#!/bin/sh\n")
	for i := 0; i < 200; i++ {
		b.WriteString("printf '%s\\n' '{\"type\":\"tool_execution_start\",\"toolCallId\":\"x\",\"toolName\":\"bash\"}'\n")
	}
	if err := testenv.WriteExecutable(path, []byte(b.String()), 0700); err != nil {
		t.Fatal(err)
	}
	turn, err := (&Adapter{Command: path, AllowNative: true}).Start(context.Background(), adapter.TurnSpec{TurnID: "blocked-after-reap",
		Agent: adapter.AgentSpec{ID: "agt_test", Model: "ollama-cloud/gemma4:31b"}, CheckoutPath: root, Mode: adapter.ModeCorrection,
		NativeSessionHandle: testSession, NotesJSON: json.RawMessage(`[]`)})
	if err != nil {
		t.Fatal(err)
	}
	// No consumer: the channel fills, the handler blocks, the harness exits and is reaped, and the cap passes.
	time.Sleep(4 * time.Second)
	var events []adapter.Event
	done := make(chan struct{})
	go func() {
		defer close(done)
		for event := range turn.Events() {
			events = append(events, event)
		}
		_, _ = turn.Wait()
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		_ = turn.Cancel()
		t.Fatal("the turn did not close once the cap had passed and a consumer returned")
	}
	// The handler blocked in Emit is waited for, not cut: once the consumer drains, the whole backlog — every line
	// the harness wrote, plus the exit record — is delivered, and the exit record is last.
	if len(events) != 201 {
		t.Fatalf("the turn delivered %d events once the consumer returned: the backlog the stalled consumer held up was not delivered in full", len(events))
	}
	if events[len(events)-1].Kind != adapter.EventProcessExit {
		t.Fatalf("the process exit is not the turn's last event: last=%v", events[len(events)-1].Kind)
	}
}

// A cancel that arrives after the harness has been reaped but before the turn has ended still closes the turn's cancel
// channel: Cancel closes it before the reaped early-return, so the scan's wait inside Emit — a handler queueing the
// turn's output into a full event channel with no consumer — is bounded by the turn's own cancel whatever the order of
// the reap and the cancel. On a tree whose Cancel returns before closing the channel, this fails: the channel stays
// open after the cancel.
func TestCancelAfterTheReapClosesTheCancelChannel(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("script fixture")
	}
	root := t.TempDir()
	path := filepath.Join(root, "pi")
	// Far more activity events than the turn's event channel holds (cap 128), so the scan blocks in a handler inside
	// Emit with no consumer, and the harness's own exit follows — reaped, but the turn not yet ended.
	var b strings.Builder
	b.WriteString("#!/bin/sh\n")
	for i := 0; i < 200; i++ {
		b.WriteString("printf '%s\\n' '{\"type\":\"tool_execution_start\",\"toolCallId\":\"x\",\"toolName\":\"bash\"}'\n")
	}
	if err := testenv.WriteExecutable(path, []byte(b.String()), 0700); err != nil {
		t.Fatal(err)
	}
	// Hold the turn in the gap between the reap and the end: the hook, not a sleep, sets the window the cancel lands
	// in, so the test cannot pass with the cancel arriving before the process was reaped.
	reached, release := make(chan struct{}), make(chan struct{})
	var holdOnce sync.Once
	restore := adapter.HoldAfterReap(func() {
		holdOnce.Do(func() { close(reached) })
		<-release
	})
	defer restore()
	tr, err := (&Adapter{Command: path, AllowNative: true}).Start(context.Background(), adapter.TurnSpec{TurnID: "cancel-after-reap-chan",
		Agent: adapter.AgentSpec{ID: "agt_test", Model: "ollama-cloud/gemma4:31b"}, CheckoutPath: root, Mode: adapter.ModeCorrection,
		NativeSessionHandle: testSession, NotesJSON: json.RawMessage(`[]`)})
	if err != nil {
		t.Fatal(err)
	}
	pt := tr.(*turn)
	select {
	case <-reached:
	case <-time.After(30 * time.Second):
		t.Fatal("the process was not reaped")
	}
	if err := tr.Cancel(); err != nil {
		t.Fatalf("cancel after the reap: %v", err)
	}
	select {
	case <-pt.cancelCh:
	default:
		t.Fatal("a cancel after the reap did not close the turn's cancel channel: a handler stuck in Emit would be unbounded")
	}
	close(release)
	var events []adapter.Event
	done := make(chan struct{})
	go func() {
		defer close(done)
		for event := range tr.Events() {
			events = append(events, event)
		}
		_, _ = tr.Wait()
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the turn never ended")
	}
	if len(events) == 0 || events[len(events)-1].Kind != adapter.EventProcessExit {
		t.Fatalf("the process exit is not the turn's last event: last=%v", events[len(events)-1])
	}
}

// answerLineGate holds the stdout scan at the harness's final answer line until released, after signalling that the
// line reached the capture. The scan writes each line to stdoutCapture before parsing it, so the answer is not yet
// handled when the test cancels.
type answerLineGate struct {
	reached chan struct{}
	release chan struct{}
	once    sync.Once
}

func (g *answerLineGate) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte("BLUE-314")) {
		g.once.Do(func() {
			close(g.reached)
			<-g.release
		})
	}
	return len(p), nil
}

// A cancel that lands in the gap between the reap and the end is a no-op for the drain: the turn ends as the successful
// one it was, and the final answer the harness wrote — unhandled when the cancel lands, because the scan is held at the
// answer line before parsing it — is kept. The scan is held there by a channel, not a sleep, and the cancel lands while
// no handler is inside Emit: a consumer paused under load cannot make an ordinary drain cross the stuck-emission
// threshold and lose its tail. On a tree whose Cancel closes the turn's cancel channel before the reaped early-return
// and whose Finish cuts on an already-closed cancel, this fails: the drain is abandoned at entry before the answer is
// handled, and the answer is dropped.
func TestCancelInTheReapWindowKeepsTheFinishedAnswer(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("script fixture")
	}
	root := t.TempDir()
	path := filepath.Join(root, "pi")
	fixture, err := filepath.Abs(filepath.Join("testdata", "print.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	// Two thousand activity lines and then the answer, so the answer is the last thing the harness writes: at the reap
	// it is still in the pipe, and a cut the cancel triggered on entry would drop exactly it.
	var b strings.Builder
	b.WriteString("#!/bin/sh\n")
	b.WriteString("i=0\nwhile [ $i -lt 2000 ]; do\n  printf '%s\\n' '{\"type\":\"tool_execution_start\",\"toolCallId\":\"x\",\"toolName\":\"bash\"}'\n  i=$((i+1))\ndone\n")
	b.WriteString("cat " + fixture + "\n")
	if err := testenv.WriteExecutable(path, []byte(b.String()), 0700); err != nil {
		t.Fatal(err)
	}
	reached, release := make(chan struct{}), make(chan struct{})
	var holdOnce sync.Once
	restore := adapter.HoldAfterReap(func() {
		holdOnce.Do(func() { close(reached) })
		<-release
	})
	defer restore()
	answerReached, answerRelease := make(chan struct{}), make(chan struct{})
	tr, err := (&Adapter{Command: path, AllowNative: true, stdoutCapture: &answerLineGate{reached: answerReached, release: answerRelease}}).Start(context.Background(), adapter.TurnSpec{TurnID: "cancel-reap-window-answer",
		Agent: adapter.AgentSpec{ID: "agt_test", Model: "ollama-cloud/gemma4:31b"}, CheckoutPath: root, Mode: adapter.ModeCorrection,
		NativeSessionHandle: testSession, NotesJSON: json.RawMessage(`[]`)})
	if err != nil {
		t.Fatal(err)
	}
	// The consumer drains from the start, so the event channel never fills and no emission is stuck: the drain this
	// cancel must not abandon is an ordinary one.
	var events []adapter.Event
	consumed := make(chan struct{})
	go func() {
		defer close(consumed)
		for event := range tr.Events() {
			events = append(events, event)
		}
	}()
	select {
	case <-reached:
	case <-time.After(30 * time.Second):
		t.Fatal("the process was not reaped")
	}
	select {
	case <-answerReached:
	case <-time.After(30 * time.Second):
		t.Fatal("the scan never reached the final answer line")
	}
	if err := tr.Cancel(); err != nil {
		t.Fatalf("cancel in the reap window: %v", err)
	}
	close(release)
	close(answerRelease)
	exit, err := tr.Wait()
	if err != nil {
		t.Fatalf("wait after a cancel in the reap window: %v", err)
	}
	<-consumed
	if !exit.TerminalEvent || exit.ExitCode != 0 {
		t.Fatalf("a cancel in the reap window changed how the turn ended: %+v", exit)
	}
	var answer string
	for _, event := range events {
		if event.Kind == adapter.EventFinalAnswer {
			answer = string(event.Answer)
		}
	}
	if !strings.Contains(answer, "BLUE-314") {
		t.Fatalf("cancel in the reap window dropped the written final answer: %q", answer)
	}
}

// A consumer that stalls past the absolute drain cap must not cost the turn its answer: the handler queueing the final
// answer is inside Emit, waited for — the cap does not cut it — so the answer survives a consumer that sleeps longer
// than the cap and then drains, and the process exit stays the last event. On a tree that still cut the wait at the
// cap this fails: the scan is abandoned mid-backlog, and the final answer is never read at all.
func TestTurnSurvivesAConsumerStalledPastTheCap(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("script fixture")
	}
	root := t.TempDir()
	path := filepath.Join(root, "pi")
	fixture, err := filepath.Abs(filepath.Join("testdata", "print.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	// Far more activity events than the turn's event channel holds, then the final answer, so the scan is still draining
	// the backlog through a full channel when the harness exits, and the answer line sits behind the stall.
	var b strings.Builder
	b.WriteString("#!/bin/sh\ncat >/dev/null\n")
	for i := 0; i < 200; i++ {
		b.WriteString("printf '%s\\n' '{\"type\":\"tool_execution_start\",\"toolCallId\":\"x\",\"toolName\":\"bash\"}'\n")
	}
	b.WriteString("cat " + fixture + "\n")
	if err := testenv.WriteExecutable(path, []byte(b.String()), 0700); err != nil {
		t.Fatal(err)
	}
	turn, err := (&Adapter{Command: path, AllowNative: true}).Start(context.Background(), adapter.TurnSpec{TurnID: "stalled-consumer",
		Agent: adapter.AgentSpec{ID: "agt_test", Model: "ollama-cloud/gemma4:31b"}, CheckoutPath: root, Mode: adapter.ModeCorrection,
		NativeSessionHandle: testSession, NotesJSON: json.RawMessage(`[]`)})
	if err != nil {
		t.Fatal(err)
	}
	// The consumer sleeps past the absolute drain cap before it starts draining: a wait cut at the cap would abandon the
	// scan mid-backlog and drop the answer behind it.
	time.Sleep(3 * time.Second)
	var gotAnswer, gotExit bool
	var events []adapter.Event
	done := make(chan struct{})
	go func() {
		defer close(done)
		for event := range turn.Events() {
			events = append(events, event)
			if event.Kind == adapter.EventFinalAnswer {
				gotAnswer = true
			}
			if event.Kind == adapter.EventProcessExit {
				gotExit = true
			}
		}
		_, _ = turn.Wait()
	}()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		_ = turn.Cancel()
		t.Fatal("the turn did not finish for a consumer that stalled past the cap")
	}
	if !gotAnswer {
		t.Fatal("a consumer that stalled past the drain cap cost the turn its final answer")
	}
	if !gotExit || events[len(events)-1].Kind != adapter.EventProcessExit {
		kinds := make([]string, 0, len(events))
		for _, event := range events {
			kinds = append(kinds, string(event.Kind))
		}
		t.Fatalf("the process exit is not the turn's last event: kinds=%v", kinds)
	}
}

// A handler the cap cut loose can still be running when the run reports the process exit — blocked outside Emit, in a
// slow conversation record: the run waits for the scan's own end before it classifies anything, so the handler finishes
// first and its emission lands before the seal, and the exit record stays the last event the consumer sees whatever the
// handler does afterwards (adapter.StdoutScan.Seal).
func TestProcessExitStaysLastWhenAHandlerIsCutLoose(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("script fixture")
	}
	root := t.TempDir()
	path := filepath.Join(root, "pi")
	script := "#!/bin/sh\ncat >/dev/null\nprintf '%s\\n' '{\"type\":\"tool_execution_start\",\"toolCallId\":\"x\",\"toolName\":\"bash\"}'\n"
	if err := testenv.WriteExecutable(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	// The conversation record takes longer than the settle (2.5s against 100ms), so the handler that read the
	// line is still inside it when the cap passes, Finish gives up on it — and the run waits for the scan's own
	// end before it classifies anything, so that handler finishes, its emission lands before the seal, and the
	// exit record stays last.
	sink := &slowConversationSink{}
	turn, err := (&Adapter{Command: path, AllowNative: true}).Start(context.Background(), adapter.TurnSpec{TurnID: "late-after-exit",
		Agent: adapter.AgentSpec{ID: "agt_test", Model: "ollama-cloud/gemma4:31b"}, CheckoutPath: root, Mode: adapter.ModeCorrection,
		NativeSessionHandle: testSession, NotesJSON: json.RawMessage(`[]`), ConversationSink: sink})
	if err != nil {
		t.Fatal(err)
	}
	var events []adapter.Event
	done := make(chan struct{})
	go func() {
		defer close(done)
		for event := range turn.Events() {
			events = append(events, event)
		}
		_, _ = turn.Wait()
	}()
	select {
	case <-done:
	case <-time.After(8 * time.Second):
		_ = turn.Cancel()
		t.Fatal("the turn did not finish within 8s")
	}
	if len(events) == 0 || events[len(events)-1].Kind != adapter.EventProcessExit {
		kinds := make([]string, 0, len(events))
		for _, event := range events {
			kinds = append(kinds, string(event.Kind))
		}
		t.Fatalf("an event landed after the process exit: kinds=%v", kinds)
	}
}

// slowConversationSink stalls its first record past the cap's settle, so the handler holding the line is cut loose
// while still inside it.
type slowConversationSink struct {
	mu    sync.Mutex
	first bool
	got   int
}

func (s *slowConversationSink) Record(kind adapter.ConversationKind, text string) {
	s.mu.Lock()
	first := !s.first
	s.first = true
	s.mu.Unlock()
	if first {
		time.Sleep(2500 * time.Millisecond)
	}
	s.mu.Lock()
	s.got++
	s.mu.Unlock()
}

// A handler the cap cut loose can still be writing the state the exit is classified from when the run reads it: the
// handler here is blocked in a slow conversation record for longer than the cap, the cut abandons the scan, and only
// then does the handler write the turn-end state and return. The run waits for the scan's own end right after Finish
// (adapter.StdoutScan.Done), before it reads any of it — so the late turn-end state is still classified, the final
// answer is delivered, and the process exit stays last. Without that wait the run reads the state mid-write: under
// -race this fails with a data race, and the answer the handler wrote after the cut is lost.
func TestTurnWaitsForTheScanToEndBeforeItClassifiesTheExit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("script fixture")
	}
	root := t.TempDir()
	path := filepath.Join(root, "pi")
	// The session, turn framing and settle are handled at once; the turn_end line's conversation record is the sink's
	// first, and it stalls past the cap — so the handler that writes sawTurnEnd and the candidate is still inside it
	// when the cap cuts the scan, and it writes the state only after the cut has landed.
	script := "#!/bin/sh\n" +
		"printf '%s\\n' '{\"type\":\"session\",\"id\":\"" + testSession + "\"}'\n" +
		"printf '%s\\n' '{\"type\":\"turn_start\"}'\n" +
		"printf '%s\\n' '{\"type\":\"agent_settled\",\"aborted\":false}'\n" +
		"printf '%s\\n' '{\"type\":\"turn_end\",\"message\":{\"role\":\"assistant\",\"content\":[{\"type\":\"text\",\"text\":\"{\\\"messages\\\":[{\\\"room\\\":\\\"canary\\\",\\\"body\\\":\\\"nonce BLUE-314\\\"}]}\"}],\"usage\":{\"input\":11,\"output\":7,\"cost\":{\"total\":0.01}}}}'\n"
	if err := testenv.WriteExecutable(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	sink := &slowConversationSink{}
	turn, err := (&Adapter{Command: path, AllowNative: true}).Start(context.Background(), adapter.TurnSpec{TurnID: "late-state-write",
		Agent: adapter.AgentSpec{ID: "agt_test", Model: "ollama-cloud/gemma4:31b"}, CheckoutPath: root, Mode: adapter.ModeCorrection,
		NativeSessionHandle: testSession, NotesJSON: json.RawMessage(`[]`), ConversationSink: sink})
	if err != nil {
		t.Fatal(err)
	}
	var gotAnswer bool
	var answer string
	var events []adapter.Event
	done := make(chan struct{})
	go func() {
		defer close(done)
		for event := range turn.Events() {
			events = append(events, event)
			if event.Kind == adapter.EventFinalAnswer {
				gotAnswer = true
				answer = string(event.Answer)
			}
		}
		_, _ = turn.Wait()
	}()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		_ = turn.Cancel()
		t.Fatal("the turn did not finish after its abandoned handler returned")
	}
	if !gotAnswer {
		t.Fatal("the turn-end state the abandoned handler wrote after the cut was not classified: the final answer was lost")
	}
	if !strings.Contains(answer, "BLUE-314") {
		t.Fatalf("the final answer is not the one the handler wrote after the cut: %q", answer)
	}
	if len(events) == 0 || events[len(events)-1].Kind != adapter.EventProcessExit {
		kinds := make([]string, 0, len(events))
		for _, event := range events {
			kinds = append(kinds, string(event.Kind))
		}
		t.Fatalf("the process exit is not the turn's last event: kinds=%v", kinds)
	}
}
