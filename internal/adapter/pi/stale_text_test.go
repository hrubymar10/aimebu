package pi

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

// A reasoning-only final assistant message must be named even when an earlier
// message in the run had text: the stale text of the earlier message must not
// hide the reasoning-only silent exit (the 271 shape).
func TestReasoningOnlyReplyWinsOverStaleText(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "pi")
	script := "#!/bin/sh\ncat >/dev/null\nprintf '%s\\n' " +
		"'{\"type\":\"session\",\"id\":\"" + testSession + "\"}' " +
		"'{\"type\":\"message_end\",\"message\":{\"role\":\"assistant\",\"content\":[{\"type\":\"text\",\"text\":\"stale answer text\"}],\"usage\":{\"input\":11,\"output\":7}}}' " +
		"'{\"type\":\"message_end\",\"message\":{\"role\":\"assistant\",\"content\":[{\"type\":\"thinking\",\"thinking\":\"still deciding\"}],\"stopReason\":\"stop\"}}' " +
		"'{\"type\":\"turn_end\",\"message\":{\"role\":\"assistant\",\"content\":[{\"type\":\"thinking\",\"thinking\":\"still deciding\"}],\"stopReason\":\"stop\"}}' " +
		"'{\"type\":\"agent_settled\",\"aborted\":false}'\n"
	if err := testenv.WriteExecutable(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	turn, err := (&Adapter{Command: path, AllowNative: true, RuntimeRoot: filepath.Join(root, "runtime")}).Start(context.Background(), adapter.TurnSpec{TurnID: "stale-text", Agent: adapter.AgentSpec{ID: "agt_test", Model: "example-model"}, CheckoutPath: root, NativeSessionHandle: testSession, Mode: adapter.ModeNormal, AgentTools: testToolsConfig(t, "agt_test")})
	if err != nil {
		t.Fatal(err)
	}
	for range turn.Events() {
	}
	exit, err := turn.Wait()
	if err != nil || exit.TerminalEvent || exit.ExitCode != 0 {
		t.Fatalf("exit=%+v err=%v, want a non-terminal clean exit", exit, err)
	}
	if !strings.HasPrefix(exit.ErrorEvent, adapter.SilentExitMarker) || !strings.Contains(exit.ErrorEvent, "reasoning-only") {
		t.Fatalf("error event = %q, want the reasoning-only silent exit", exit.ErrorEvent)
	}
}

// The narrow rule's guard: a final message with empty content (no thinking)
// keeps the earlier text deliverable, exactly as before — the stale-text fix
// must not turn that working case into an unexplained exit.
func TestEmptyFinalMessageKeepsTheEarlierText(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "pi")
	script := "#!/bin/sh\ncat >/dev/null\nprintf '%s\\n' " +
		"'{\"type\":\"session\",\"id\":\"" + testSession + "\"}' " +
		"'{\"type\":\"message_end\",\"message\":{\"role\":\"assistant\",\"content\":[{\"type\":\"text\",\"text\":\"{\\\"messages\\\":[]}\"}],\"usage\":{\"input\":11,\"output\":7}}}' " +
		"'{\"type\":\"turn_end\",\"message\":{\"role\":\"assistant\",\"content\":[]}}' " +
		"'{\"type\":\"agent_settled\",\"aborted\":false}'\n"
	if err := testenv.WriteExecutable(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	turn, err := (&Adapter{Command: path, AllowNative: true, RuntimeRoot: filepath.Join(root, "runtime")}).Start(context.Background(), adapter.TurnSpec{TurnID: "empty-final", Agent: adapter.AgentSpec{ID: "agt_test", Model: "example-model"}, CheckoutPath: root, NativeSessionHandle: testSession, Mode: adapter.ModeNormal, AgentTools: testToolsConfig(t, "agt_test")})
	if err != nil {
		t.Fatal(err)
	}
	var answer string
	for event := range turn.Events() {
		if event.Kind == adapter.EventFinalAnswer {
			answer = string(event.Answer)
		}
	}
	exit, err := turn.Wait()
	if err != nil || !exit.TerminalEvent || answer == "" {
		t.Fatalf("exit=%+v err=%v answer=%q, want the earlier text delivered as terminal", exit, err, answer)
	}
	var parsed any
	if err := json.Unmarshal([]byte(answer), &parsed); err != nil {
		t.Fatalf("answer %q does not parse: %v", answer, err)
	}
}
