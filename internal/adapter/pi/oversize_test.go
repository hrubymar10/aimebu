package pi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

// The oversized-session fixtures: a models.json catalog that declares the turn model's context window, and a stored
// native session whose newest measured prompt (the usage of its last assistant message) is larger than that window.
const (
	oversizeModel      = "test-provider/test-model"
	oversizeWindow     = int64(262144)
	oversizeUsedTokens = int64(300000)
	compactPreTokens   = int64(300000)
	compactPostTokens  = int64(50000)
)

// writeOversizeFixtures writes the catalog and, when usage is not nil, a session file whose newest measured prompt is
// oversizeUsedTokens. A usage of all zeros writes a session file without any usage entry, and a nil usage writes no
// session file at all: the turn's stored size is then unknown.
func writeOversizeFixtures(t *testing.T, root string, usage *[3]int64) {
	t.Helper()
	userDir := filepath.Join(root, "user-agent")
	if err := os.MkdirAll(userDir, 0700); err != nil {
		t.Fatal(err)
	}
	catalog, err := json.Marshal(map[string]any{"providers": map[string]any{
		"test-provider": map[string]any{"models": []any{map[string]any{"id": "test-model", "contextWindow": oversizeWindow}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(userDir, "models.json"), catalog, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PI_CODING_AGENT_DIR", userDir)
	if usage == nil {
		return
	}
	sum := sha256.Sum256([]byte("agt_test"))
	sessionDir := filepath.Join(root, ".aimebu", "pi-sessions", hex.EncodeToString(sum[:]))
	if err := os.MkdirAll(sessionDir, 0700); err != nil {
		t.Fatal(err)
	}
	lines := []any{map[string]any{"type": "session", "id": testSession}}
	if *usage != [3]int64{} {
		lines = append(lines, map[string]any{"type": "message", "id": "m1", "message": map[string]any{
			"role": "assistant", "usage": map[string]any{"input": usage[0], "cacheRead": usage[1], "cacheWrite": usage[2]}}})
	}
	var raw []byte
	for i, line := range lines {
		encoded, err := json.Marshal(line)
		if err != nil {
			t.Fatal(err)
		}
		if i > 0 {
			raw = append(raw, '\n')
		}
		raw = append(raw, encoded...)
	}
	path := filepath.Join(sessionDir, "2026-12-13T11-17-07-149Z_"+testSession+".jsonl")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
}

// oversizeFakePi is a stand-in Pi: an rpc invocation is the explicit Compact operation (it records its arguments,
// reads the RPC request, and answers with the compaction result rpcSuccess asks for), a print invocation is the turn
// itself (it records that it started and prints the events it is given).
func oversizeFakePi(t *testing.T, root string, rpcSuccess bool, events ...map[string]any) string {
	t.Helper()
	var rpcLines []string
	if rpcSuccess {
		rpcLines = append(rpcLines, fmt.Sprintf(`{"type":"compaction_end","result":{"tokensBefore":%d,"estimatedTokensAfter":%d}}`, compactPreTokens, compactPostTokens))
	} else {
		rpcLines = append(rpcLines, `{"type":"response","command":"compact","success":false,"error":"the session cannot be compacted"}`)
	}
	var turnLines []string
	for _, event := range events {
		raw, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		turnLines = append(turnLines, string(raw))
	}
	script := fmt.Sprintf(`#!/bin/sh
case " $* " in
  *" --mode rpc "*)
    printf '%%s\n' "$@" >> %q
    read request
    printf '%%s\n' %s
    exit 0
    ;;
esac
echo started >> %q
cat >/dev/null
`, filepath.Join(root, "rpc-args"), quoteShellLines(rpcLines), filepath.Join(root, "turn-started"))
	if len(turnLines) > 0 {
		script += "printf '%s\\n' " + quoteShellLines(turnLines) + "\n"
	}
	path := filepath.Join(root, "pi")
	if err := testenv.WriteExecutable(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}

func oversizeTurnEvents() []map[string]any {
	reply := map[string]any{"role": "assistant", "stopReason": "stop", "content": []any{map[string]any{"type": "text", "text": "done"}}}
	return []map[string]any{
		{"type": "session", "id": testSession},
		{"type": "message_end", "message": reply},
		{"type": "turn_end", "message": reply},
		{"type": "agent_settled"},
	}
}

// oversizeRpcFakePi is a stand-in Pi whose explicit Compact operation answers with the one RPC line given; a print
// invocation is the turn itself, which records its arguments and prints the successful turn's events.
func oversizeRpcFakePi(t *testing.T, root, rpcLine string) string {
	t.Helper()
	var turnLines []string
	for _, event := range oversizeTurnEvents() {
		raw, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		turnLines = append(turnLines, string(raw))
	}
	script := fmt.Sprintf(`#!/bin/sh
case " $* " in
  *" --mode rpc "*)
    printf '%%s\n' "$@" >> %q
    read request
    printf '%%s\n' %s
    exit 0
    ;;
esac
echo started >> %q
printf '%%s\n' "$@" >> %q
cat >/dev/null
printf '%%s\n' %s
`, filepath.Join(root, "rpc-args"), quoteShellLines([]string{rpcLine}), filepath.Join(root, "turn-started"),
		filepath.Join(root, "turn-args"), quoteShellLines(turnLines))
	path := filepath.Join(root, "pi")
	if err := testenv.WriteExecutable(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}

func startOversizeTurn(t *testing.T, root, path string) (adapter.Turn, error) {
	t.Helper()
	return (&Adapter{Command: path, AllowNative: true, RuntimeRoot: filepath.Join(root, "runtime")}).Start(context.Background(),
		adapter.TurnSpec{TurnID: "oversize", Agent: adapter.AgentSpec{ID: "agt_test", Model: oversizeModel}, CheckoutPath: root,
			NativeSessionHandle: testSession, NativeSessionStarted: true, Mode: adapter.ModeNormal,
			AgentTools: testToolsConfig(t, "agt_test")})
}

// A turn whose stored native session is larger than the model's declared context window is compacted before it starts:
// the explicit Compact operation runs on the stored session while no turn of it runs, the compaction rides the turn as
// its own event, and the turn then completes normally.
func TestOversizedSessionIsCompactedBeforeTheTurn(t *testing.T) {
	root := t.TempDir()
	writeOversizeFixtures(t, root, &[3]int64{oversizeUsedTokens - 250000, 250000, 0}) // uncached input plus cache reads over the window
	rpcArgs := filepath.Join(root, "rpc-args")
	turnMarker := filepath.Join(root, "turn-started")
	path := oversizeFakePi(t, root, true, oversizeTurnEvents()...)
	turn, err := startOversizeTurn(t, root, path)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	var compaction *adapter.Compaction
	var compactionSourceID string
	for event := range turn.Events() {
		if event.Kind == adapter.EventCompaction {
			compaction = event.Compaction
			compactionSourceID = event.SourceEventID
		}
	}
	exit, err := turn.Wait()
	if err != nil {
		t.Fatal(err)
	}
	if !exit.TerminalEvent || exit.ExitCode != 0 {
		t.Fatalf("exit=%+v", exit)
	}
	if compaction == nil || compaction.PreTokens != compactPreTokens || compaction.PostTokens != compactPostTokens {
		t.Fatalf("compaction event=%+v, want %d → %d", compaction, compactPreTokens, compactPostTokens)
	}
	if compactionSourceID != "oversize:precompact" {
		t.Fatalf("forced pre-start compaction source id=%q, want oversize:precompact", compactionSourceID)
	}
	rpc, err := os.ReadFile(rpcArgs)
	if err != nil {
		t.Fatalf("the explicit Compact operation never ran: %v", err)
	}
	if !strings.Contains(string(rpc), "--session-id") || !strings.Contains(string(rpc), testSession) || !strings.Contains(string(rpc), "--session-dir") {
		t.Fatalf("the compact did not target the stored session: %s", rpc)
	}
	if _, err := os.Stat(turnMarker); err != nil {
		t.Fatalf("the turn never started after the compact: %v", err)
	}
}

// A compact that fails leaves the stored session unusable, so the turn is not started: the start fails, and the
// failure's evidence names the stored size and the declared window and classifies as a context overflow, which the
// store continues on a fresh native session with the overflow handoff.
func TestOversizedSessionCompactFailureNeverStartsTheTurn(t *testing.T) {
	root := t.TempDir()
	writeOversizeFixtures(t, root, &[3]int64{oversizeUsedTokens - 250000, 250000, 0})
	turnMarker := filepath.Join(root, "turn-started")
	path := oversizeFakePi(t, root, false, oversizeTurnEvents()...)
	_, err := startOversizeTurn(t, root, path)
	if err == nil {
		t.Fatal("the turn started on a session whose compact failed")
	}
	if !adapter.ContextOverflow(err.Error()) {
		t.Fatalf("the failure is not classified as a context overflow: %q", err)
	}
	if !strings.Contains(err.Error(), fmt.Sprint(oversizeUsedTokens)) || !strings.Contains(err.Error(), fmt.Sprint(oversizeWindow)) {
		t.Fatalf("the failure does not name the stored size and the declared window: %q", err)
	}
	if _, statErr := os.Stat(turnMarker); !os.IsNotExist(statErr) {
		t.Fatalf("the turn's harness was started although the compact failed: %v", statErr)
	}
}

// A session whose size is unknown, or whose model's window is undeclared, cannot be checked: the turn starts as
// before, and if it then ends without an answer the exit evidence still names the reason — an oversized session is
// never a silent exit.
func TestUnknownSessionSizeStillNamesASilentExit(t *testing.T) {
	for name, usage := range map[string]*[3]int64{
		"no session file":   nil,
		"no usage recorded": {0, 0, 0},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			writeOversizeFixtures(t, root, usage)
			rpcArgs := filepath.Join(root, "rpc-args")
			path := oversizeFakePi(t, root, true, map[string]any{"type": "session", "id": testSession})
			turn, err := startOversizeTurn(t, root, path)
			if err != nil {
				t.Fatalf("start: %v", err)
			}
			for range turn.Events() {
			}
			exit, err := turn.Wait()
			if err != nil {
				t.Fatal(err)
			}
			if _, statErr := os.Stat(rpcArgs); !os.IsNotExist(statErr) {
				t.Fatalf("an unchecked session was compacted: %v", statErr)
			}
			if want := adapter.SilentExitMarker + "Pi exited 0 before the end of a model turn (no turn_end event, no provider error)"; exit.TerminalEvent || exit.ErrorEvent != want {
				t.Fatalf("exit=%+v, want error event %q", exit, want)
			}
		})
	}
}

// A session that fits the declared window is not compacted: the check must not spend a compaction on every turn.
func TestFittingSessionIsNotCompacted(t *testing.T) {
	root := t.TempDir()
	writeOversizeFixtures(t, root, &[3]int64{3796, 100000, 0}) // well below the window
	rpcArgs := filepath.Join(root, "rpc-args")
	path := oversizeFakePi(t, root, true, oversizeTurnEvents()...)
	turn, err := startOversizeTurn(t, root, path)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	for range turn.Events() {
	}
	exit, err := turn.Wait()
	if err != nil {
		t.Fatal(err)
	}
	if !exit.TerminalEvent || exit.ExitCode != 0 {
		t.Fatalf("exit=%+v", exit)
	}
	if _, statErr := os.Stat(rpcArgs); !os.IsNotExist(statErr) {
		t.Fatalf("a fitting session was compacted: %v", statErr)
	}
}

// The compact's nothing-left-to-compact refusal (Pi's "Nothing to compact (session too small)", on the RPC response
// and wrapped in the compaction_end error message) is a no-op success: the turn starts on the original stored session
// and completes normally without a precompaction event, and the refusal never fails the start or resets the session.
func TestOversizedSessionNothingToCompactKeepsSession(t *testing.T) {
	for name, rpcLine := range map[string]string{
		"response error":       `{"type":"response","command":"compact","success":false,"error":"Nothing to compact (session too small)"}`,
		"compaction_end error": `{"type":"compaction_end","errorMessage":"Compaction failed: Nothing to compact (session too small)"}`,
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			writeOversizeFixtures(t, root, &[3]int64{oversizeUsedTokens - 250000, 250000, 0})
			rpcArgs := filepath.Join(root, "rpc-args")
			turnArgs := filepath.Join(root, "turn-args")
			turnMarker := filepath.Join(root, "turn-started")
			path := oversizeRpcFakePi(t, root, rpcLine)
			turn, err := startOversizeTurn(t, root, path)
			if err != nil {
				t.Fatalf("start on a nothing-to-compact refusal: %v", err)
			}
			var compactions []adapter.Event
			for event := range turn.Events() {
				if event.Kind == adapter.EventCompaction {
					compactions = append(compactions, event)
				}
			}
			exit, err := turn.Wait()
			if err != nil {
				t.Fatal(err)
			}
			if !exit.TerminalEvent || exit.ExitCode != 0 {
				t.Fatalf("exit=%+v, want a successful terminal exit", exit)
			}
			if len(compactions) != 0 {
				t.Fatalf("the no-op refusal emitted %d compaction events: %+v", len(compactions), compactions)
			}
			rpc, err := os.ReadFile(rpcArgs)
			if err != nil {
				t.Fatalf("the explicit Compact operation never ran: %v", err)
			}
			if got := strings.Count(string(rpc), "--mode\nrpc\n"); got != 1 {
				t.Fatalf("ran %d explicit Compact operations, want one: %q", got, rpc)
			}
			if !strings.Contains(string(rpc), "--session-id\n"+testSession+"\n") {
				t.Fatalf("the compact did not target the stored session: %q", rpc)
			}
			args, err := os.ReadFile(turnArgs)
			if err != nil {
				t.Fatalf("the turn never started: %v", err)
			}
			if got := strings.Count(string(args), "--session-id"); got != 1 {
				t.Fatalf("ran %d turns, want one actual turn: %q", got, args)
			}
			if !strings.Contains(string(args), "--session-id\n"+testSession+"\n") {
				t.Fatalf("the turn did not run on the original session: %q", args)
			}
			started, err := os.ReadFile(turnMarker)
			if err != nil {
				t.Fatalf("the turn's harness never started: %v", err)
			}
			if got := strings.Count(string(started), "started"); got != 1 {
				t.Fatalf("started %d turns, want one: %q", got, started)
			}
		})
	}
}

// The refusal's text is matched exactly, on the message Pi sends: a refusal that says anything else — different
// wording, a changed case, a changed suffix, or the compaction_end prefix around a changed message — is an ordinary
// failed compact, classified as a context overflow by the size evidence but never as an uncompactable session.
func TestOversizedSessionCompactRefusalMatchesExactly(t *testing.T) {
	for name, rpcLine := range map[string]string{
		"different wording": `{"type":"response","command":"compact","success":false,"error":"the session cannot be compacted"}`,
		"changed case":      `{"type":"response","command":"compact","success":false,"error":"nothing to compact (session too small)"}`,
		"changed suffix":    `{"type":"response","command":"compact","success":false,"error":"Nothing to compact (session too small!)"}`,
		"prefix on changed": `{"type":"compaction_end","errorMessage":"Compaction failed: nothing to compact (session too small)"}`,
		"empty error field": `{"type":"response","command":"compact","success":false,"error":""}`,
		"bare refusal text": `{"type":"compaction_end","errorMessage":"Nothing to compact (session too small)"}`,
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			writeOversizeFixtures(t, root, &[3]int64{oversizeUsedTokens - 250000, 250000, 0})
			path := oversizeRpcFakePi(t, root, rpcLine)
			_, err := startOversizeTurn(t, root, path)
			if err == nil {
				t.Fatal("the turn started on a session whose compact failed")
			}
			if errors.Is(err, adapter.ErrSessionUncompactable) {
				t.Fatalf("a non-refusal message classified as an uncompactable session: %q", err)
			}
			if !errors.Is(err, adapter.ErrContextOverflowCompactionFailed) || !adapter.ContextOverflow(err.Error()) {
				t.Fatalf("the failure is not classified as a context overflow: %q", err)
			}
		})
	}
}
