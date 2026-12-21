package pi

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

// An assistant message that ends with a provider error is never an answer,
// even when partial streamed text reached it: the truncated text must not
// become the turn's final answer, and the provider failure must stay the
// exit's evidence.
func TestProviderErrorWithPartialTextIsNotTheAnswer(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "pi")
	script := "#!/bin/sh\ncat >/dev/null\nprintf '%s\\n' " +
		"'{\"type\":\"session\",\"id\":\"" + testSession + "\"}' " +
		"'{\"type\":\"message_end\",\"message\":{\"role\":\"assistant\",\"content\":[{\"type\":\"text\",\"text\":\"{\\\"mess\\\"\"}],\"stopReason\":\"error\",\"errorMessage\":\"provider cut the stream\"}}' " +
		"'{\"type\":\"turn_end\",\"message\":{\"role\":\"assistant\",\"content\":[{\"type\":\"text\",\"text\":\"{\\\"mess\\\"\"}],\"stopReason\":\"error\",\"errorMessage\":\"provider cut the stream\"}}' " +
		"'{\"type\":\"agent_settled\",\"aborted\":false}'\n"
	if err := testenv.WriteExecutable(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	turn, err := (&Adapter{Command: path, AllowNative: true, RuntimeRoot: filepath.Join(root, "runtime")}).Start(context.Background(), adapter.TurnSpec{TurnID: "partial-error", Agent: adapter.AgentSpec{ID: "agt_test", Model: "example-model"}, CheckoutPath: root, NativeSessionHandle: testSession, Mode: adapter.ModeNormal, AgentTools: testToolsConfig(t, "agt_test")})
	if err != nil {
		t.Fatal(err)
	}
	for range turn.Events() {
	}
	exit, err := turn.Wait()
	if err != nil || exit.TerminalEvent || exit.ExitCode != 0 {
		t.Fatalf("a provider-error message must not become a terminal answer: exit=%+v err=%v", exit, err)
	}
	if want := "Pi provider error: provider cut the stream"; exit.ErrorEvent != want {
		t.Fatalf("error event = %q, want %q", exit.ErrorEvent, want)
	}
}

// A successful retry recovers: the next good assistant message sets a fresh
// candidate, so the turn still ends with its answer.
func TestAnswerAfterARecoveredProviderErrorStillWins(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "pi")
	script := "#!/bin/sh\ncat >/dev/null\nprintf '%s\\n' " +
		"'{\"type\":\"session\",\"id\":\"" + testSession + "\"}' " +
		"'{\"type\":\"message_end\",\"message\":{\"role\":\"assistant\",\"content\":[{\"type\":\"text\",\"text\":\"partial\"}],\"stopReason\":\"error\",\"errorMessage\":\"503 overloaded\"}}' " +
		"'{\"type\":\"auto_retry_end\",\"success\":true,\"attempt\":1}' " +
		"'{\"type\":\"turn_end\",\"message\":{\"role\":\"assistant\",\"content\":[{\"type\":\"text\",\"text\":\"{\\\"messages\\\":[]}\"}],\"usage\":{\"input\":11,\"output\":7}}}' " +
		"'{\"type\":\"agent_settled\",\"aborted\":false}'\n"
	if err := testenv.WriteExecutable(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	turn, err := (&Adapter{Command: path, AllowNative: true, RuntimeRoot: filepath.Join(root, "runtime")}).Start(context.Background(), adapter.TurnSpec{TurnID: "retry-answer", Agent: adapter.AgentSpec{ID: "agt_test", Model: "example-model"}, CheckoutPath: root, NativeSessionHandle: testSession, Mode: adapter.ModeNormal, AgentTools: testToolsConfig(t, "agt_test")})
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
	if err != nil || !exit.TerminalEvent || !strings.Contains(answer, "messages") {
		t.Fatalf("answer=%q exit=%+v err=%v, want the post-retry answer as terminal", answer, exit, err)
	}
	if exit.ErrorEvent != "" {
		t.Fatalf("a recovered retry left an error behind: %q", exit.ErrorEvent)
	}
}
