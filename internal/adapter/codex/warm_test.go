package codex

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

func warmHelperScript(t *testing.T, mode string) string {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "codex")
	body := "#!/bin/sh\nexport AIMEBU_CODEX_WARM_FAKE_MODE=" + strconv.Quote(mode) + "\nexec " + strconv.Quote(binary) + " -test.run=TestCodexWarmHelper -- \"$@\"\n"
	if err := testenv.WriteExecutable(path, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestWarmContainerEndEvidenceAfterTerm(t *testing.T) {
	w := &codexWarmSession{containerized: true, termSent: true, exitCode: 0}
	if err := w.confirmed(); err != nil {
		t.Fatalf("launcher completed EOF cleanup after TERM: %v", err)
	}
	w.exitCode = 125
	if err := w.confirmed(); err == nil {
		t.Fatal("unknown launcher outcome released the session")
	}
	w.exitCode = 143
	if err := w.confirmed(); err != nil {
		t.Fatalf("verified TERM path: %v", err)
	}
}

// killGroup records the kill under the session's lock: EndEvidence reports kill_sent=true, and confirmed() no longer
// accepts a zero exit once the escalation timer (the 2 s one in warmTurn) has fired — a killed process that still
// reports a clean exit is not a confirmed end.
func TestWarmKillGroupRecordsTheKill(t *testing.T) {
	w := &codexWarmSession{containerized: true, cmd: &exec.Cmd{}, exited: make(chan struct{})}
	w.killGroup()
	w.mu.Lock()
	hardKilled := w.hardKilled
	w.mu.Unlock()
	if !hardKilled {
		t.Fatal("killGroup did not record the kill: EndEvidence would report kill_sent=false")
	}
	if ev := w.EndEvidence(); !strings.Contains(ev, "kill_sent=true") {
		t.Fatalf("EndEvidence after killGroup = %q, want kill_sent=true", ev)
	}
	w.exitCode = 0
	if err := w.confirmed(); err == nil {
		t.Fatal("confirmed() accepted a zero exit after the kill fired")
	}
}

func TestWarmContainerEndReportOverridesLauncherStatus(t *testing.T) {
	identity := &adapter.ContainerIdentity{}
	identity.EnableEndReport()
	filter := identity.Filter(io.Discard)
	token := strings.Repeat("a", 64) + ":42-7-99"
	_, _ = filter.Write([]byte(adapter.DockerExecIDPrefix + token + "\n"))
	_ = filter.Close()
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { identity.ReadEndReport(read); close(done) }()
	_, _ = write.WriteString(adapter.DockerSessionEndPrefix + token + " killed\n")
	_ = write.Close()
	<-done
	w := &codexWarmSession{containerized: true, container: identity, termSent: true, exitCode: 125}
	if err := w.confirmed(); err != nil {
		t.Fatalf("matching end report: %v", err)
	}
}

func TestWarmSessionEndFDLauncherFailureIsNotWarmFallback(t *testing.T) {
	path := filepath.Join(t.TempDir(), "codex-docker")
	if err := testenv.WriteExecutable(path, []byte("#!/bin/sh\n[ \"$HARNESS_DOCKER_SESSION_END_FD\" = 3 ] || exit 9\nexit 2\n"), 0700); err != nil {
		t.Fatal(err)
	}
	a, spec := warmSpec(t, path)
	spec.LauncherContainerized = true
	spec.LauncherReportsContainer = true
	spec.LauncherReportsSessionEnd = true
	_, err := a.StartWarm(context.Background(), spec)
	if !errors.Is(err, adapter.ErrWarmLaunch) {
		t.Fatalf("launcher exit 2 must be a start failure: %v", err)
	}
}

// Exit 2 after the launcher reported its exec ID is the harness's own exit (a container ran), not a rejected fd.
func TestWarmExitTwoAfterTheExecIDIsNotALaunchFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "codex-docker")
	script := "#!/bin/sh\nprintf 'HARNESS_DOCKER_EXEC_ID=%s\\n' " + "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef:42-7-99" + " >&2\nexit 2\n"
	if err := testenv.WriteExecutable(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	a, spec := warmSpec(t, path)
	spec.LauncherContainerized = true
	spec.LauncherReportsContainer = true
	spec.LauncherReportsSessionEnd = true
	_, err := a.StartWarm(context.Background(), spec)
	if err == nil || errors.Is(err, adapter.ErrWarmLaunch) {
		t.Fatalf("exit 2 after the exec ID is an ordinary harness exit: %v", err)
	}
}

func TestCodexWarmHelper(t *testing.T) {
	mode := os.Getenv("AIMEBU_CODEX_WARM_FAKE_MODE")
	if mode == "" {
		return
	}
	reader := bufio.NewScanner(os.Stdin)
	writer := json.NewEncoder(os.Stdout)
	turn := 0
	sendAnswer := func() {
		_ = writer.Encode(map[string]any{"method": "item/completed", "params": map[string]any{"item": map[string]string{"id": "answer", "type": "agentMessage", "text": `{"messages":[]}`, "phase": "final_answer"}}})
	}
	completeTurn := func() {
		_ = writer.Encode(map[string]any{"method": "turn/completed", "params": map[string]any{"turn": map[string]string{"id": fmt.Sprintf("turn-%d", turn), "status": "completed"}}})
	}
	sendTokenUsage := func(total, last, window any) {
		usage := map[string]any{"total": total, "last": last}
		if window != nil {
			usage["modelContextWindow"] = window
		}
		_ = writer.Encode(map[string]any{"method": "thread/tokenUsage/updated", "params": map[string]any{"tokenUsage": usage}})
	}
	sendSuccess := func() {
		sendAnswer()
		total := map[string]int{"inputTokens": turn * 100, "outputTokens": turn * 20, "cachedInputTokens": turn * 10}
		if mode == "resume-usage" || mode == "resume-usage-multi" {
			total = map[string]int{"inputTokens": 1000, "outputTokens": 200, "cachedInputTokens": 100}
		}
		if mode == "long-delta" {
			total = map[string]int{"inputTokens": 280000, "outputTokens": 1000, "cachedInputTokens": 0}
		}
		sendTokenUsage(total, map[string]int{"inputTokens": 100, "outputTokens": 20, "cachedInputTokens": 10}, nil)
		if mode == "resume-usage-multi" {
			sendTokenUsage(map[string]int{"inputTokens": 1120, "outputTokens": 230, "cachedInputTokens": 120}, map[string]int{"inputTokens": 120, "outputTokens": 30, "cachedInputTokens": 20}, nil)
		}
		completeTurn()
	}
	for reader.Scan() {
		var frame struct {
			ID     int64           `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
			Result json.RawMessage `json:"result"`
		}
		if json.Unmarshal(reader.Bytes(), &frame) != nil {
			continue
		}
		switch frame.Method {
		case "initialize":
			home := os.Getenv("CODEX_HOME")
			if mode == "bad-home" || mode == "bad-home-hold" {
				home = "/wrong/home"
			}
			_ = writer.Encode(map[string]any{"id": frame.ID, "result": map[string]any{"codexHome": home}})
		case "model/list":
			if mode == "effort-preference-skip" {
				// The launch with an effort preference must never round-trip
				// model/list: an error here fails StartWarm, so the test sees
				// the regression instead of a silent extra call.
				_ = writer.Encode(map[string]any{"id": frame.ID, "error": map[string]any{"code": -1, "message": "model/list must be skipped when the agent has an effort preference"}})
				continue
			}
			_ = writer.Encode(map[string]any{"id": frame.ID, "result": map[string]any{"data": []map[string]string{{"id": "gpt-6-sol", "defaultReasoningEffort": "medium"}, {"id": "gpt-6.1-sol", "defaultReasoningEffort": "low"}}, "nextCursor": nil}})
		case "thread/start", "thread/resume":
			if mode == "require-defaults" {
				var params map[string]any
				_ = json.Unmarshal(frame.Params, &params)
				if _, set := params["personality"]; set {
					_ = writer.Encode(map[string]any{"id": frame.ID, "error": map[string]any{"code": -1, "message": "thread personality overrode the cold default"}})
					continue
				}
			}
			id := "thread-fake"
			if mode == "resume-mismatch" && frame.Method == "thread/resume" {
				id = "different"
			}
			_ = writer.Encode(map[string]any{"id": frame.ID, "result": map[string]any{"thread": map[string]string{"id": id}}})
		case "turn/start":
			if mode == "require-effort-preference" || mode == "effort-preference-skip" {
				var params map[string]any
				_ = json.Unmarshal(frame.Params, &params)
				if params["effort"] != "high" {
					_ = writer.Encode(map[string]any{"id": frame.ID, "error": map[string]any{"code": -1, "message": "turn effort was not the agent's preference"}})
					continue
				}
			}
			if mode == "require-defaults" {
				var params map[string]any
				_ = json.Unmarshal(frame.Params, &params)
				want := "medium"
				if params["model"] == "gpt-6.1-sol" {
					want = "low"
				}
				_, personalitySet := params["personality"]
				if params["effort"] != want || personalitySet {
					_ = writer.Encode(map[string]any{"id": frame.ID, "error": map[string]any{"code": -1, "message": "turn defaults were not explicit"}})
					continue
				}
			}
			turn++
			_ = writer.Encode(map[string]any{"id": frame.ID, "result": map[string]any{"turn": map[string]any{"id": fmt.Sprintf("turn-%d", turn), "status": "inProgress"}}})
			if mode == "stale" && turn > 1 {
				_ = writer.Encode(map[string]any{"method": "item/completed", "params": map[string]any{"turnId": "turn-1", "item": map[string]string{"type": "agentMessage", "text": `{"wrong":true}`, "phase": "final_answer"}}})
				_ = writer.Encode(map[string]any{"method": "turn/completed", "params": map[string]any{"turn": map[string]string{"id": "turn-1", "status": "completed"}}})
			}
			_ = writer.Encode(map[string]any{"method": "turn/started", "params": map[string]any{"turn": map[string]string{"id": fmt.Sprintf("turn-%d", turn)}}})
			switch mode {
			case "hold":
				// The next request can observe a live turn still in progress.
			case "failed":
				_ = writer.Encode(map[string]any{"method": "turn/completed", "params": map[string]any{"turn": map[string]any{"id": fmt.Sprintf("turn-%d", turn), "status": "failed", "error": map[string]string{"message": "usage limit, try again at 20:00"}}}})
			case "missing-answer":
				_ = writer.Encode(map[string]any{"method": "turn/completed", "params": map[string]any{"turn": map[string]string{"id": fmt.Sprintf("turn-%d", turn), "status": "completed"}}})
			case "usage-failed", "usage-interrupted", "usage-missing-answer":
				sendTokenUsage(map[string]any{"inputTokens": 300, "outputTokens": 40, "cachedInputTokens": 50}, map[string]any{"inputTokens": 300, "outputTokens": 40, "cachedInputTokens": 50}, nil)
				status := "failed"
				if mode == "usage-interrupted" {
					status = "interrupted"
				}
				if mode == "usage-missing-answer" {
					status = "completed"
				}
				completed := map[string]any{"id": fmt.Sprintf("turn-%d", turn), "status": status}
				if status == "failed" {
					completed["error"] = map[string]string{"message": "usage limit, try again at 20:00"}
				}
				_ = writer.Encode(map[string]any{"method": "turn/completed", "params": map[string]any{"turn": completed}})
			case "usage-exit":
				sendTokenUsage(map[string]any{"inputTokens": 300, "outputTokens": 40, "cachedInputTokens": 50}, map[string]any{"inputTokens": 300, "outputTokens": 40, "cachedInputTokens": 50}, nil)
				return
			case "approval":
				_ = writer.Encode(map[string]any{"id": 900, "method": "item/commandExecution/requestApproval", "params": map[string]any{"command": "echo hello"}})
			case "tools":
				_ = writer.Encode(map[string]any{"method": "item/started", "params": map[string]any{"item": map[string]any{"id": "c1", "type": "commandExecution", "command": "sleep 900 aak_secret"}}})
				_ = writer.Encode(map[string]any{"method": "item/started", "params": map[string]any{"item": map[string]any{"id": "p1", "type": "planUpdate", "text": "step one"}}})
				_ = writer.Encode(map[string]any{"method": "item/completed", "params": map[string]any{"item": map[string]any{"id": "c1", "type": "commandExecution"}}})
				_ = writer.Encode(map[string]any{"method": "item/completed", "params": map[string]any{"item": map[string]any{"id": "p1", "type": "planUpdate"}}})
				sendSuccess()
			case "context":
				sendAnswer()
				sendTokenUsage(map[string]any{"inputTokens": 1000, "outputTokens": 100, "cachedInputTokens": 800}, map[string]any{"inputTokens": 1000, "outputTokens": 100, "cachedInputTokens": 800}, int64(258400))
				completeTurn()
			case "context-resumed":
				sendAnswer()
				sendTokenUsage(map[string]any{"inputTokens": 9000, "outputTokens": 300, "cachedInputTokens": 7000}, map[string]any{"inputTokens": 1000, "outputTokens": 100, "cachedInputTokens": 800}, int64(258400))
				completeTurn()
			case "context-missing-window":
				sendAnswer()
				sendTokenUsage(map[string]any{"inputTokens": 400, "outputTokens": 50, "cachedInputTokens": 100}, map[string]any{"inputTokens": 400, "outputTokens": 50, "cachedInputTokens": 100}, nil)
				completeTurn()
			case "context-bad-window":
				sendAnswer()
				sendTokenUsage(map[string]any{"inputTokens": 400, "outputTokens": 50, "cachedInputTokens": 100}, map[string]any{"inputTokens": 400, "outputTokens": 50, "cachedInputTokens": 100}, "not-a-number")
				completeTurn()
			case "context-zero-keeps":
				sendAnswer()
				sendTokenUsage(map[string]any{"inputTokens": 500, "outputTokens": 50, "cachedInputTokens": 100}, map[string]any{"inputTokens": 500, "outputTokens": 50, "cachedInputTokens": 100}, int64(258400))
				sendTokenUsage(map[string]any{"inputTokens": 500, "outputTokens": 60, "cachedInputTokens": 100}, map[string]any{"inputTokens": 0, "outputTokens": 10, "cachedInputTokens": 0}, int64(999999))
				completeTurn()
			case "context-valid-then-missing-window":
				sendAnswer()
				sendTokenUsage(map[string]any{"inputTokens": 500, "outputTokens": 50, "cachedInputTokens": 100}, map[string]any{"inputTokens": 500, "outputTokens": 50, "cachedInputTokens": 100}, int64(258400))
				sendTokenUsage(map[string]any{"inputTokens": 700, "outputTokens": 70, "cachedInputTokens": 100}, map[string]any{"inputTokens": 700, "outputTokens": 70, "cachedInputTokens": 100}, nil)
				completeTurn()
			case "context-valid-then-bad-window":
				sendAnswer()
				sendTokenUsage(map[string]any{"inputTokens": 500, "outputTokens": 50, "cachedInputTokens": 100}, map[string]any{"inputTokens": 500, "outputTokens": 50, "cachedInputTokens": 100}, int64(258400))
				sendTokenUsage(map[string]any{"inputTokens": 700, "outputTokens": 70, "cachedInputTokens": 100}, map[string]any{"inputTokens": 700, "outputTokens": 70, "cachedInputTokens": 100}, "not-a-number")
				completeTurn()
			case "context-valid-then-missing-input":
				sendAnswer()
				sendTokenUsage(map[string]any{"inputTokens": 500, "outputTokens": 50, "cachedInputTokens": 100}, map[string]any{"inputTokens": 500, "outputTokens": 50, "cachedInputTokens": 100}, int64(258400))
				sendTokenUsage(map[string]any{"inputTokens": 600, "outputTokens": 70, "cachedInputTokens": 100}, map[string]any{"outputTokens": 70, "cachedInputTokens": 100}, int64(200000))
				completeTurn()
			case "context-compaction", "context-compaction-zero", "context-compaction-remeasure":
				sendAnswer()
				sendTokenUsage(map[string]any{"inputTokens": 200000, "outputTokens": 100, "cachedInputTokens": 0}, map[string]any{"inputTokens": 200000, "outputTokens": 100, "cachedInputTokens": 0}, int64(258400))
				_ = writer.Encode(map[string]any{"method": "thread/compacted", "params": map[string]any{"threadId": "thread-fake"}})
				if mode == "context-compaction-zero" {
					sendTokenUsage(map[string]any{"inputTokens": 200000, "outputTokens": 100, "cachedInputTokens": 0}, map[string]any{"inputTokens": 0, "outputTokens": 0, "cachedInputTokens": 0}, int64(258400))
				}
				if mode == "context-compaction-remeasure" {
					sendTokenUsage(map[string]any{"inputTokens": 230000, "outputTokens": 120, "cachedInputTokens": 0}, map[string]any{"inputTokens": 30000, "outputTokens": 20, "cachedInputTokens": 0}, int64(258400))
				}
				completeTurn()
			case "descendant-hold":
				// An item the turn would read as its answer, then a crash: no turn/completed follows, so the turn can only
				// end once the session's own read has reaped the process. The sleep inherits the pipe the process wrote to,
				// so what holds stdout open past the exit is not the process itself.
				_ = writer.Encode(map[string]any{"method": "item/completed", "params": map[string]any{"item": map[string]string{"id": "answer", "type": "agentMessage", "text": `{"messages":[]}`, "phase": "final_answer"}}})
				descendant := exec.Command("sh", "-c", "sleep 30")
				descendant.Stdout = os.Stdout
				if err := descendant.Start(); err == nil && os.Getenv("AIMEBU_DESCENDANT_PID_FILE") != "" {
					_ = os.WriteFile(os.Getenv("AIMEBU_DESCENDANT_PID_FILE"), []byte(strconv.Itoa(descendant.Process.Pid)), 0600)
				}
				return
			default:
				sendSuccess()
			}
		case "":
			if mode == "approval" && frame.ID == 900 {
				if !strings.Contains(string(frame.Result), `"decline"`) {
					return
				}
				sendSuccess()
			}
		}
	}
	if mode == "bad-home-hold" {
		// Hold past every grace after the handshake fails: the launch's close
		// must signal the process, not wait for an exit that never comes, so
		// the failure path's duration stays the caller's grace plus the term
		// grace, never the otel flush grace.
		time.Sleep(2 * time.Minute)
	}
}

func warmSpec(t *testing.T, command string) (*Adapter, adapter.TurnSpec) {
	t.Helper()
	dir := t.TempDir()
	authPath := filepath.Join(dir, "auth.json")
	if err := os.WriteFile(authPath, []byte(`{"auth_mode":"chatgptAuthTokens","tokens":{"access_token":"test-access","refresh_token":"","account_id":"test-account"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	a := &Adapter{Command: command, Variant: "native", AllowNative: true, RuntimeRoot: filepath.Join(dir, "runtime"), AuthPath: authPath}
	spec := adapter.TurnSpec{TurnID: "turn-one", Agent: adapter.AgentSpec{ID: "agent-one", Tool: "codex", Model: "gpt-6-sol"}, CheckoutPath: dir, Mode: adapter.ModeNormal}
	return a, spec
}

func TestWarmAppServerReusesThreeTurns(t *testing.T) {
	a, spec := warmSpec(t, warmHelperScript(t, "stale"))
	fp, err := a.WarmFingerprint(spec)
	if err != nil || fp == "" {
		t.Fatalf("fingerprint %q %v", fp, err)
	}
	w, err := a.StartWarm(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close(2 * time.Second)
	for n := 0; n < 3; n++ {
		spec.TurnID = fmt.Sprintf("turn-%d", n)
		if n > 0 {
			spec.NativeSessionStarted = true
			spec.NativeSessionHandle = "thread-fake"
		}
		turn, err := w.Run(spec)
		if err != nil {
			t.Fatal(err)
		}
		var native, answer, usage bool
		for event := range turn.Events() {
			switch event.Kind {
			case adapter.EventNativeSessionStarted:
				native = event.NativeSessionHandle == "thread-fake"
			case adapter.EventFinalAnswer:
				answer = string(event.Answer) == `{"messages":[]}`
			case adapter.EventUsage:
				usage = event.Usage != nil && event.Usage.TokensIn != nil && *event.Usage.TokensIn == 90 && event.Usage.TokensCacheWrite == nil
			}
		}
		exit, err := turn.Wait()
		if err != nil || !exit.TerminalEvent || exit.ExitCode != 0 || !answer || !usage || (n == 0 && !native) || !w.Alive() {
			t.Fatalf("turn %d: exit=%+v err=%v native=%t answer=%t usage=%t alive=%t", n, exit, err, native, answer, usage, w.Alive())
		}
	}
	if err := w.Close(2 * time.Second); err != nil {
		t.Fatal(err)
	}
}

// A warm turn's tool item names the call on its start and only the id on its end, and an app-server item kind that is not a tool
// (planUpdate here) opens no tool: the warm allowlist, not toolDetail's denylist, decides what counts as a tool, so an item kind
// the adapter cannot name never suspends the idle deadline.
func TestWarmToolItemsCarryNameAndCommandAndNonToolsOpenNone(t *testing.T) {
	a, spec := warmSpec(t, warmHelperScript(t, "tools"))
	fp, err := a.WarmFingerprint(spec)
	if err != nil || fp == "" {
		t.Fatalf("fingerprint %q %v", fp, err)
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
	var got [][]adapter.ToolEvent
	for event := range turn.Events() {
		if event.Kind == adapter.EventActivity && strings.HasPrefix(event.Summary, "item.") {
			got = append(got, event.Tools)
		}
	}
	exit, err := turn.Wait()
	if err != nil || !exit.TerminalEvent || exit.ExitCode != 0 {
		t.Fatalf("exit=%+v err=%v", exit, err)
	}
	want := [][]adapter.ToolEvent{
		{{ID: "c1", Name: "shell", Command: "sleep 900 [redacted]"}},
		nil,
		{{ID: "c1", Done: true}},
		nil,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("tool events = %+v, want %+v", got, want)
	}
}

func TestWarmAppServerHandshakeAndResumeMismatchFallBack(t *testing.T) {
	for _, mode := range []string{"bad-home", "resume-mismatch"} {
		t.Run(mode, func(t *testing.T) {
			a, spec := warmSpec(t, warmHelperScript(t, mode))
			if mode == "resume-mismatch" {
				spec.NativeSessionStarted = true
				spec.NativeSessionHandle = "expected"
			}
			w, err := a.StartWarm(context.Background(), spec)
			if mode == "bad-home" {
				if err == nil || !strings.Contains(err.Error(), "home") {
					t.Fatalf("handshake %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer w.Close(2 * time.Second)
			if _, err := w.Run(spec); err == nil || !strings.Contains(err.Error(), "thread ID") {
				t.Fatalf("resume mismatch %v", err)
			}
		})
	}
}

func TestWarmAppServerUsesExplicitColdTurnDefaults(t *testing.T) {
	for _, model := range []string{"gpt-6-sol", "gpt-6.1-sol"} {
		t.Run(model, func(t *testing.T) {
			a, spec := warmSpec(t, warmHelperScript(t, "require-defaults"))
			spec.Agent.Model = model
			w, err := a.StartWarm(context.Background(), spec)
			if err != nil {
				t.Fatal(err)
			}
			defer w.Close(2 * time.Second)
			turn, err := w.Run(spec)
			if err != nil {
				t.Fatal(err)
			}
			for range turn.Events() {
			}
			if exit, err := turn.Wait(); err != nil || !exit.TerminalEvent {
				t.Fatalf("explicit defaults: exit=%+v err=%v", exit, err)
			}
		})
	}
}

func TestWarmAppServerFailureEndsProcessAndApprovalIsDeclined(t *testing.T) {
	for _, mode := range []string{"failed", "missing-answer", "approval"} {
		t.Run(mode, func(t *testing.T) {
			a, spec := warmSpec(t, warmHelperScript(t, mode))
			w, err := a.StartWarm(context.Background(), spec)
			if err != nil {
				t.Fatal(err)
			}
			defer w.Close(2 * time.Second)
			turn, err := w.Run(spec)
			if err != nil {
				t.Fatal(err)
			}
			for range turn.Events() {
			}
			exit, err := turn.Wait()
			if err != nil {
				t.Fatal(err)
			}
			if mode == "approval" {
				if !exit.TerminalEvent || !w.Alive() {
					t.Fatalf("declined approval did not allow controlled completion: %+v", exit)
				}
			} else if exit.TerminalEvent || w.Alive() {
				t.Fatalf("abnormal result kept process: %+v", exit)
			}
			if mode == "failed" && !strings.Contains(exit.ErrorEvent, "usage limit") {
				t.Fatalf("lost error wording: %+v", exit)
			}
		})
	}
}

func TestWarmFailedTurnReportsObservedUsageAsPartial(t *testing.T) {
	for _, tc := range []struct {
		mode     string
		reported bool
	}{
		{"usage-failed", true},
		{"usage-interrupted", true},
		{"usage-missing-answer", true},
		{"usage-exit", true},
		{"failed", false},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			a, spec := warmSpec(t, warmHelperScript(t, tc.mode))
			w, err := a.StartWarm(context.Background(), spec)
			if err != nil {
				t.Fatal(err)
			}
			defer w.Close(2 * time.Second)
			turn, err := w.Run(spec)
			if err != nil {
				t.Fatal(err)
			}
			var reports []*adapter.Usage
			for event := range turn.Events() {
				if event.Kind == adapter.EventUsage && event.Usage != nil {
					reports = append(reports, event.Usage)
				}
			}
			exit, err := turn.Wait()
			if err != nil {
				t.Fatal(err)
			}
			if exit.TerminalEvent {
				t.Fatalf("failed turn reported a successful terminal result: %+v", exit)
			}
			if !tc.reported {
				if len(reports) != 0 {
					t.Fatalf("turn with no observed usage emitted %d usage reports: %+v", len(reports), reports[0])
				}
				return
			}
			if len(reports) != 1 {
				t.Fatalf("failed turn emitted %d usage reports, want 1", len(reports))
			}
			usage := reports[0]
			if !usage.Partial {
				t.Fatalf("failed turn usage was not marked partial: %+v", usage)
			}
			if usage.TokensIn == nil || *usage.TokensIn != 250 || usage.TokensOut == nil || *usage.TokensOut != 40 || usage.TokensCacheRead == nil || *usage.TokensCacheRead != 50 {
				t.Fatalf("failed turn lost observed usage: %+v", usage)
			}
		})
	}
}

func TestWarmAppServerBusyAndGone(t *testing.T) {
	a, spec := warmSpec(t, warmHelperScript(t, "hold"))
	w, err := a.StartWarm(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	turn, err := w.Run(spec)
	if err != nil {
		t.Fatal(err)
	}
	spec.TurnID = "second"
	if _, err := w.Run(spec); !errors.Is(err, adapter.ErrWarmBusy) {
		t.Fatalf("second turn while first is live: %v", err)
	}
	if err := w.Close(2 * time.Second); err != nil {
		t.Fatal(err)
	}
	for range turn.Events() {
	}
	if _, err := w.Run(spec); !errors.Is(err, adapter.ErrWarmGone) {
		t.Fatalf("turn after process exit: %v", err)
	}
}

func TestWarmRefusesFullCredentialsBeforeLaunchAndReuse(t *testing.T) {
	a, spec := warmSpec(t, warmHelperScript(t, "success"))
	if _, err := a.WarmFingerprint(spec); err != nil {
		t.Fatal(err)
	}
	full := []byte(`{"auth_mode":"chatgptAuthTokens","tokens":{"access_token":"test-access","refresh_token":"test-refresh","account_id":"test-account"}}`)
	if err := os.WriteFile(a.AuthPath, full, 0600); err != nil {
		t.Fatal(err)
	}
	for _, run := range []func() error{
		func() error { _, err := a.WarmFingerprint(spec); return err },
		func() error { _, err := a.StartWarm(context.Background(), spec); return err },
	} {
		err := run()
		if !errors.Is(err, adapter.ErrNoWarm) || !strings.Contains(err.Error(), "Codex warm needs token-only credentials") {
			t.Fatalf("full credentials allowed warm process: %v", err)
		}
	}
}

func TestWarmFingerprintTracksProcessInputsButNotSession(t *testing.T) {
	a, spec := warmSpec(t, warmHelperScript(t, "success"))
	first, err := a.WarmFingerprint(spec)
	if err != nil {
		t.Fatal(err)
	}
	spec.NativeSessionStarted, spec.NativeSessionHandle, spec.TurnID = true, "thread-fake", "next-turn"
	resumed, err := a.WarmFingerprint(spec)
	if err != nil || resumed != first {
		t.Fatalf("session changed fingerprint: %q %q %v", first, resumed, err)
	}
	spec.Agent.Model = "gpt-6-luna"
	changed, err := a.WarmFingerprint(spec)
	if err != nil || changed == first {
		t.Fatalf("model did not change fingerprint: %q %q %v", first, changed, err)
	}
	launch, err := a.prepareWarm(spec)
	if err != nil {
		t.Fatal(err)
	}
	launch.config = append(launch.config, '\n')
	if launch.fingerprint() == changed {
		t.Fatal("changed private MCP config did not change fingerprint")
	}
	launch, err = a.prepareWarm(spec)
	if err != nil {
		t.Fatal(err)
	}
	launch.key = "AIMEBU_AGENT_KEY=one"
	launch.env = append(launch.env, launch.key)
	keyOne := launch.fingerprint()
	launch.env[len(launch.env)-1] = "AIMEBU_AGENT_KEY=two"
	launch.key = "AIMEBU_AGENT_KEY=two"
	if launch.fingerprint() == keyOne {
		t.Fatal("agent key did not change fingerprint")
	}
	beforeAuthPath := launch.fingerprint()
	launch.authPath += ".other"
	if launch.fingerprint() == beforeAuthPath {
		t.Fatal("changed auth path did not change fingerprint")
	}
}

func TestWarmResumedThreadDoesNotChargePreviousTurns(t *testing.T) {
	a, spec := warmSpec(t, warmHelperScript(t, "resume-usage"))
	spec.NativeSessionStarted, spec.NativeSessionHandle = true, "thread-fake"
	w, err := a.StartWarm(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close(2 * time.Second)
	turn, err := w.Run(spec)
	if err != nil {
		t.Fatal(err)
	}
	var input int64 = -1
	for event := range turn.Events() {
		if event.Kind == adapter.EventUsage && event.Usage != nil && event.Usage.TokensIn != nil {
			input = *event.Usage.TokensIn
		}
	}
	if _, err := turn.Wait(); err != nil {
		t.Fatal(err)
	}
	if input != 90 {
		t.Fatalf("resumed turn charged earlier history: fresh input %d", input)
	}
}

func TestCodexTokenUsageMinusPreservesOptionalCacheWrite(t *testing.T) {
	beforeWrite, afterWrite := int64(3), int64(8)
	after := codexTokenUsage{Input: 100, Cached: 70, Written: &afterWrite}
	before := codexTokenUsage{Input: 20, Cached: 10, Written: &beforeWrite}
	spent := after.minus(before)
	if spent.Input != 80 || spent.Cached != 60 || spent.Written == nil || *spent.Written != 5 {
		t.Fatalf("cache write is a separate input share: %+v", spent)
	}
	after.Written = nil
	if spent := after.minus(before); spent.Written != nil {
		t.Fatalf("unreported cache write became a count: %+v", spent)
	}
}

func TestWarmResumedThreadCountsEveryUsageUpdate(t *testing.T) {
	a, spec := warmSpec(t, warmHelperScript(t, "resume-usage-multi"))
	spec.NativeSessionStarted, spec.NativeSessionHandle = true, "thread-fake"
	w, err := a.StartWarm(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close(2 * time.Second)
	turn, err := w.Run(spec)
	if err != nil {
		t.Fatal(err)
	}
	var input, output int64 = -1, -1
	for event := range turn.Events() {
		if event.Kind == adapter.EventUsage && event.Usage != nil {
			if event.Usage.TokensIn != nil {
				input = *event.Usage.TokensIn
			}
			if event.Usage.TokensOut != nil {
				output = *event.Usage.TokensOut
			}
		}
	}
	if _, err := turn.Wait(); err != nil {
		t.Fatal(err)
	}
	if input != 190 || output != 50 {
		t.Fatalf("resumed turn usage from two updates = input %d output %d", input, output)
	}
}

// A warm Codex process in a container whose launcher can say so is asked which container it starts the harness in, and its session knows the
// ID; the launcher's line is not part of what starts the process, so the fingerprint is the same either way.
func TestWarmAppServerKnowsItsContainer(t *testing.T) {
	const container = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	helper := warmHelperScript(t, "stale")
	launcher := filepath.Join(t.TempDir(), "codex-docker")
	body := "#!/bin/sh\nif [ \"$HARNESS_DOCKER_REPORT_EXEC_ID\" = 1 ]; then echo 'HARNESS_DOCKER_EXEC_ID=" + container + ":7-8-9' >&2; fi\nexec " + strconv.Quote(helper) + " \"$@\"\n"
	if err := testenv.WriteExecutable(launcher, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	a, spec := warmSpec(t, launcher)
	spec.LauncherContainerized = true
	plain, err := a.WarmFingerprint(spec)
	if err != nil {
		t.Fatal(err)
	}
	w, err := a.StartWarm(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	_ = w.Close(2 * time.Second)
	if id, never := w.(adapter.ContainerSession).Container(); id != "" || never {
		t.Fatalf("a launcher that was not asked: id %q never started %t", id, never)
	}
	spec.LauncherReportsContainer = true
	if asked, err := a.WarmFingerprint(spec); err != nil || asked != plain {
		t.Fatalf("asking the launcher for its container changed the fingerprint: %v", err)
	}
	w, err = a.StartWarm(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close(2 * time.Second)
	// The line comes before the handshake the start waited for.
	if id, never := w.(adapter.ContainerSession).Container(); id != container || never {
		t.Fatalf("id %q never started %t", id, never)
	}
}

// A warm turn carries the agent's effort preference in turn/start, not the
// model/list default, and refuses a level the harness cannot pass.
func TestWarmTurnStartCarriesTheAgentEffortPreference(t *testing.T) {
	a, spec := warmSpec(t, warmHelperScript(t, "require-effort-preference"))
	w, err := a.StartWarm(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close(2 * time.Second)
	spec.Agent.Effort = strPtr("high")
	turn, err := w.Run(spec)
	if err != nil {
		t.Fatal(err)
	}
	for range turn.Events() {
	}
	if exit, err := turn.Wait(); err != nil || !exit.TerminalEvent {
		t.Fatalf("exit=%+v err=%v", exit, err)
	}
	spec.TurnID = "turn-effort-refused"
	spec.NativeSessionStarted = true
	spec.NativeSessionHandle = "thread-fake"
	spec.Agent.Effort = strPtr("max")
	if _, err := w.Run(spec); err == nil || !strings.Contains(err.Error(), `codex does not support reasoning effort "max"`) {
		t.Fatalf("refusal = %v", err)
	}
}

// The launch skips the model/list default-effort round-trip when the agent has
// an effort preference: the preference wins on every turn/start anyway
// (warm_turn.go), so the lookup is a round-trip the launch never needs, and a
// model the installed Codex cannot describe offline still warms.
func TestWarmLaunchSkipsModelListWhenTheAgentHasAnEffortPreference(t *testing.T) {
	a, spec := warmSpec(t, warmHelperScript(t, "effort-preference-skip"))
	spec.Agent.Effort = strPtr("high")
	w, err := a.StartWarm(context.Background(), spec)
	if err != nil {
		t.Fatalf("a launch with an effort preference must not round-trip model/list: %v", err)
	}
	defer w.Close(2 * time.Second)
	warm, ok := w.(*codexWarmSession)
	if !ok || warm.defaultEffort != "high" {
		t.Fatalf("the session's default effort must be the preference, got %#v (ok=%t)", warm, ok)
	}
	turn, err := w.Run(spec)
	if err != nil {
		t.Fatal(err)
	}
	for range turn.Events() {
	}
	if exit, err := turn.Wait(); err != nil || !exit.TerminalEvent {
		t.Fatalf("exit=%+v err=%v", exit, err)
	}
}

// The launch refuses an effort the harness cannot pass before the process is
// kept warm, the same refusal the turn start makes (warm_turn.go): a warm
// process whose every turn would fail the effort is a process kept for
// nothing, and the refusal names the supported levels.
func TestWarmLaunchRefusesAnEffortTheHarnessCannotPass(t *testing.T) {
	a, spec := warmSpec(t, warmHelperScript(t, "stale"))
	spec.Agent.Effort = strPtr("max")
	_, err := a.StartWarm(context.Background(), spec)
	if err == nil || !strings.Contains(err.Error(), `codex does not support reasoning effort "max"`) {
		t.Fatalf("the launch must refuse an unsupported effort before the process is kept warm: %v", err)
	}
}

// A failed launch closes before any turn ran, so Codex's exporter has nothing
// to flush: the close must keep the caller's grace, not extend to
// otelFlushGrace (warm_session.go's Close extends it only while no turn is
// running) and hold the cold fallback for a flush that cannot exist. The
// helper holds past every grace, so the launch fails once the close's own
// grace has passed; the bound asserted below is what the code fixes it to.
func TestWarmLaunchFailureCloseDoesNotWaitTheOtelFlushGrace(t *testing.T) {
	a, spec := warmSpec(t, warmHelperScript(t, "bad-home-hold"))
	if err := os.WriteFile(filepath.Join(filepath.Dir(a.AuthPath), "config.toml"), []byte("[otel]\nlog_user_prompt = false\n"), 0600); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	_, err := a.StartWarm(context.Background(), spec)
	elapsed := time.Since(started)
	if err == nil || !strings.Contains(err.Error(), "home") {
		t.Fatalf("handshake %v", err)
	}
	if elapsed >= otelFlushGrace {
		t.Fatalf("a failed handshake held the launch for %v: the close must not extend the grace to the otel flush grace when no turn ran", elapsed)
	}
}

// A warm app-server that dies inside a turn while a descendant inherited stdout must still end its turn: the session's
// scan runs beside the process wait, so once the process has been reaped the scan is bounded by the grace and the turn
// ends with the process's own exit — not held open by the descendant's pipe.
func TestWarmTurnEndsWhenADescendantHoldsStdout(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "descendant.pid")
	t.Setenv("AIMEBU_DESCENDANT_PID_FILE", pidFile)
	a, spec := warmSpec(t, warmHelperScript(t, "descendant-hold"))
	session, err := a.StartWarm(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close(2 * time.Second)
	turn, err := session.Run(spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		data, err := os.ReadFile(pidFile)
		if err != nil {
			return
		}
		if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && pid != 0 {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	started := time.Now()
	done := make(chan struct{})
	go func() {
		for range turn.Events() {
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("the turn did not end")
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("the turn took %v to end once the app-server died, want a grace-bounded end", elapsed)
	}
	exit, err := turn.Wait()
	if err != nil {
		t.Fatal(err)
	}
	if exit.TerminalEvent || exit.ExitCode != 0 {
		t.Fatalf("exit = %+v, want the app-server's own exit without a terminal event", exit)
	}
}
