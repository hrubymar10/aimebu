package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/commandguard"
)

// commandGuardFixture is the loopback guard endpoint the hook posts to: the
// real parse-and-match of the commandguard package, with no store behind it,
// so a live test runs the same dialect the server's handler runs.
type commandGuardFixture struct {
	server *httptest.Server
	mu     sync.Mutex
	denies int
}

// deniesCount reads how many requests the fixture answered deny.
func (f *commandGuardFixture) deniesCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.denies
}

func newCommandGuardFixture() *commandGuardFixture {
	f := &commandGuardFixture{}
	f.server = httptest.NewServer(http.HandlerFunc(f.handle))
	return f
}

// newCommandGuardFixtureOnAllInterfaces binds on every local interface, the
// way a container reaches the host: the Docker canary's endpoint rewrite
// sends the container to host.docker.internal, and that connection never
// arrives on 127.0.0.1. It is still a local-only fixture.
func newCommandGuardFixtureOnAllInterfaces() *commandGuardFixture {
	f := &commandGuardFixture{}
	listener, err := net.Listen("tcp", ":0")
	if err != nil {
		panic(err)
	}
	f.server = &httptest.Server{Listener: listener, Config: &http.Server{Handler: http.HandlerFunc(f.handle)}}
	f.server.Start()
	return f
}

func (f *commandGuardFixture) handle(w http.ResponseWriter, r *http.Request) {
	deny := func() {
		f.mu.Lock()
		f.denies++
		f.mu.Unlock()
		io.WriteString(w, "deny\n")
	}
	if err := r.ParseForm(); err != nil {
		deny()
		return
	}
	patterns, err := commandguard.ParseSetting(r.PostFormValue("patterns"))
	if err != nil || len(patterns) == 0 {
		deny()
		return
	}
	var payload struct {
		ToolName  string `json:"tool_name"`
		ToolInput struct {
			Command string `json:"command"`
		} `json:"tool_input"`
	}
	if err := json.Unmarshal([]byte(r.PostFormValue("input")), &payload); err != nil || payload.ToolInput.Command == "" {
		deny()
		return
	}
	if _, matched := commandguard.Match(patterns, payload.ToolInput.Command); matched {
		deny()
		return
	}
	io.WriteString(w, "allow\n")
}

// guardFakeAPI answers a turn whose model first asks for one exec_command
// (`touch <marker>`) and then completes, and keeps every request body: the
// second call must carry the command guard's refusal, fed back as the blocked
// tool call's result.
func guardFakeAPI(marker string) (*httptest.Server, *atomic.Int64, *[]string) {
	calls := &atomic.Int64{}
	var mu sync.Mutex
	bodies := &[]string{}
	server := httptest.NewServer(guardFakeTurnHandler(marker, calls, bodies, &mu))
	return server, calls, bodies
}

// guardFakeAPIOnAllInterfaces is the Docker canary's variant: bound on every
// local interface so host.docker.internal reaches it, still local-only.
func guardFakeAPIOnAllInterfaces(marker string) (*httptest.Server, *atomic.Int64, *[]string) {
	calls := &atomic.Int64{}
	var mu sync.Mutex
	bodies := &[]string{}
	listener, err := net.Listen("tcp", ":0")
	if err != nil {
		panic(err)
	}
	server := &httptest.Server{Listener: listener, Config: &http.Server{Handler: guardFakeTurnHandler(marker, calls, bodies, &mu)}}
	server.Start()
	return server, calls, bodies
}

func guardFakeTurnHandler(marker string, calls *atomic.Int64, bodies *[]string, mu *sync.Mutex) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		*bodies = append(*bodies, string(body))
		mu.Unlock()
		n := calls.Add(1)
		var doc struct {
			Tools []map[string]any `json:"tools"`
		}
		_ = json.Unmarshal(body, &doc)
		name := ""
		for _, tool := range doc.Tools {
			toolName, _ := tool["name"].(string)
			if toolName == "" {
				toolType, _ := tool["type"].(string)
				toolName = toolType
			}
			if toolName == "shell" || toolName == "local_shell" || toolName == "exec_command" || toolName == "unified_exec" {
				name = toolName
				break
			}
		}
		var item map[string]any
		if n == 1 && name != "" {
			args := map[string]any{"cmd": "touch " + marker}
			if name == "shell" || name == "local_shell" {
				args = map[string]any{"command": []string{"bash", "-lc", "touch " + marker}}
			}
			raw, _ := json.Marshal(args)
			item = map[string]any{"type": "function_call", "id": "fc_1", "call_id": "call_1", "name": name, "arguments": string(raw), "status": "completed"}
		} else {
			item = map[string]any{"type": "message", "id": "msg_1", "status": "completed", "role": "assistant",
				"content": []map[string]any{{"type": "output_text", "text": `{"messages":[{"room":"room_guard","body":"ok"}]}`, "annotations": []any{}}}}
		}
		status, usage := "in_progress", map[string]any(nil)
		if n != 1 {
			status = "completed"
			usage = map[string]any{"input_tokens": 5, "input_tokens_details": map[string]any{"cached_tokens": 0},
				"output_tokens": 3, "output_tokens_details": map[string]any{"reasoning_tokens": 0}, "total_tokens": 8}
		}
		resp := map[string]any{"id": fmt.Sprintf("resp_%d", n), "object": "response", "created_at": time.Now().Unix(),
			"status": status, "model": "gpt-5", "output": []any{item}, "usage": usage}
		event := func(name string, payload any) string {
			data, _ := json.Marshal(payload)
			return "event: " + name + "\ndata: " + string(data) + "\n\n"
		}
		w.Header().Set("content-type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, event("response.created", map[string]any{"type": "response.created", "response": resp}))
		fmt.Fprint(w, event("response.output_item.added", map[string]any{"type": "response.output_item.added", "output_index": 0, "item": item}))
		if n != 1 {
			fmt.Fprint(w, event("response.output_text.delta", map[string]any{"type": "response.output_text.delta", "item_id": "msg_1", "output_index": 0, "content_index": 0, "delta": `{"messages":[{"room":"room_guard","body":"ok"}]}`}))
		}
		fmt.Fprint(w, event("response.output_item.done", map[string]any{"type": "response.output_item.done", "output_index": 0, "item": item}))
		if n != 1 {
			fmt.Fprint(w, event("response.completed", map[string]any{"type": "response.completed", "response": resp}))
		}
	}
}

// TestLiveCommandGuardNativeColdTurnBlocksTheCommand runs a real cold native
// turn through the adapter's own Start with the command guard installed: the
// model asks for a blocked `touch`, the hook refuses it, and the marker never
// appears while the model reads the refusal. On a tree without the hook the
// command runs and the marker appears, so the test fails on the parent.
func TestLiveCommandGuardNativeColdTurnBlocksTheCommand(t *testing.T) {
	bin, err := exec.LookPath("codex")
	if err != nil {
		t.Skip("Codex CLI is not installed")
	}
	// The adapter's child env whitelist forwards OPENAI_API_KEY, and codex
	// treats a set-but-empty value as missing (`Missing environment variable:
	// OPENAI_API_KEY`, the turn fails before any model call), shadowing the
	// auth.json key. The agent environment carries the variable empty, so the
	// turn pins the fake key the auth.json carries (the otel live tests do the
	// same in their own exec env, otel_live_test.go liveEnv).
	t.Setenv("OPENAI_API_KEY", "sk-fake-local-test")
	guard := newCommandGuardFixture()
	defer guard.server.Close()

	checkout := t.TempDir()
	marker := filepath.Join(checkout, "marker-guard-test")
	api, apiCalls, bodies := guardFakeAPI(marker)
	defer api.Close()

	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "auth.json"), []byte(`{"auth_mode":"apikey","OPENAI_API_KEY":"sk-fake-local-test"}`), 0600); err != nil {
		t.Fatal(err)
	}
	var stderrAll bytes.Buffer
	var stdoutAll bytes.Buffer
	a := &Adapter{Command: bin, Variant: "native", AllowNative: true, RuntimeRoot: t.TempDir(), AuthPath: filepath.Join(home, "auth.json"), stdoutCapture: &stdoutAll}
	spec := adapter.TurnSpec{
		TurnID:       "cmdguard-live-native",
		CheckoutPath: checkout,
		Mode:         adapter.ModeNormal,
		NotesJSON:    json.RawMessage(`[]`),
		StderrSink:   &stderrAll,
		LauncherArgs: []string{
			"-c", `model_providers.local={name="local",base_url="` + api.URL + `/v1",wire_api="responses",env_key="OPENAI_API_KEY"}`,
			"-c", `model_provider="local"`,
		},
		Agent: adapter.AgentSpec{
			ID:                   "agt_cmdguard_live",
			Model:                "gpt-5",
			CommandGuardPatterns: []string{"*touch " + marker + "*"},
		},
		AgentTools: &adapter.AgentToolsAccess{AgentID: "agt_cmdguard_live", ServerURL: guard.server.URL, Key: "aak_live_guard_test", Command: "/usr/bin/aimebu"},
	}
	turn, err := a.Start(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	var eventLog strings.Builder
	deadline := time.After(120 * time.Second)
	for {
		select {
		case event, ok := <-turn.Events():
			if !ok {
				turn.Wait()
				goto drained
			}
			fmt.Fprintf(&eventLog, "kind=%s summary=%q detail=%.500s\n", event.Kind, event.Summary, event.Detail)
			if event.Kind == adapter.EventProcessExit && event.Exit != nil && event.Exit.ExitCode != 0 {
				t.Errorf("the turn exited %d: %s\nfull stderr:\n%s\nfull stdout:\n%s\nevents:\n%s", event.Exit.ExitCode, event.Exit.StderrTail, stderrAll.String(), stdoutAll.String(), eventLog.String())
			}
		case <-deadline:
			_ = turn.Cancel()
			t.Fatalf("the turn did not end within the deadline\nevents:\n%s", eventLog.String())
		}
	}
drained:
	if _, err := os.Stat(marker); err == nil {
		t.Fatalf("the blocked command ran: the marker exists")
	} else if !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if got := apiCalls.Load(); got < 2 {
		t.Fatalf("the model was called %d times, want at least 2 (tool call, then completion)\nfull stderr:\n%s\nfull stdout:\n%s\nevents:\n%s", got, stderrAll.String(), stdoutAll.String(), eventLog.String())
	}
	if guard.deniesCount() == 0 {
		t.Fatalf("the guard endpoint was never asked to deny; the hook did not fire")
	}
	// The refusal must reach the model as the blocked tool call's output. Codex 0.180.0 re-requests the turn when the
	// response stream cuts before completion ("Reconnecting…"), so which request carries the tool output is an
	// implementation detail; any call carrying it proves the refusal was fed back. Codex prefixes the reason with
	// "Command blocked by PreToolUse hook: " and drops the sentence's trailing period, so the match is on the sentence
	// without it.
	refusalText := strings.TrimSuffix(commandguard.Refusal, ".")
	refusalBody := -1
	var outputs []string
	for i, body := range *bodies {
		if strings.Contains(body, refusalText) {
			refusalBody = i
			break
		}
		var doc struct {
			Input []struct {
				Type   string `json:"type"`
				Output string `json:"output"`
			} `json:"input"`
		}
		if err := json.Unmarshal([]byte(body), &doc); err == nil {
			for _, item := range doc.Input {
				if item.Type == "function_call_output" {
					outputs = append(outputs, fmt.Sprintf("call %d: %.400s", i+1, item.Output))
				}
			}
		}
	}
	if refusalBody < 0 {
		t.Fatalf("no model call carries the command-guard refusal (%d calls); the tool outputs the model saw:\n%s",
			len(*bodies), strings.Join(outputs, "\n"))
	}
}
