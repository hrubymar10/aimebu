package pi

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

// An assistant message that ends with a provider error but reports no error
// message, with no retry naming one either, must still leave the exit a
// provider-error label: a generic one when the message carries no text.
func TestProviderErrorWithoutAMessageStillNamesAProviderError(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "pi")
	script := "#!/bin/sh\ncat >/dev/null\nprintf '%s\\n' " +
		"'{\"type\":\"session\",\"id\":\"" + testSession + "\"}' " +
		"'{\"type\":\"message_end\",\"message\":{\"role\":\"assistant\",\"content\":[],\"stopReason\":\"error\"}}' " +
		"'{\"type\":\"turn_end\",\"message\":{\"role\":\"assistant\",\"content\":[],\"stopReason\":\"error\"}}' " +
		"'{\"type\":\"agent_settled\",\"aborted\":false}'\n"
	if err := testenv.WriteExecutable(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	turn, err := (&Adapter{Command: path, AllowNative: true, RuntimeRoot: filepath.Join(root, "runtime")}).Start(context.Background(), adapter.TurnSpec{TurnID: "error-no-message", Agent: adapter.AgentSpec{ID: "agt_test", Model: "example-model"}, CheckoutPath: root, NativeSessionHandle: testSession, Mode: adapter.ModeNormal, AgentTools: testToolsConfig(t, "agt_test")})
	if err != nil {
		t.Fatal(err)
	}
	for range turn.Events() {
	}
	exit, err := turn.Wait()
	if err != nil || exit.TerminalEvent || exit.ExitCode != 0 {
		t.Fatalf("an unnamed provider error must not become a terminal answer: exit=%+v err=%v", exit, err)
	}
	if want := "Pi provider error: the provider ended the assistant message with an error but reported no error message"; exit.ErrorEvent != want {
		t.Fatalf("error event = %q, want %q", exit.ErrorEvent, want)
	}
}

// The same unnamed provider error on a message that carries partial text: the
// label stays a provider-error one and says the partial text is not the answer.
func TestUnnamedProviderErrorWithPartialTextKeepsTheEvidence(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "pi")
	script := "#!/bin/sh\ncat >/dev/null\nprintf '%s\\n' " +
		"'{\"type\":\"session\",\"id\":\"" + testSession + "\"}' " +
		"'{\"type\":\"message_end\",\"message\":{\"role\":\"assistant\",\"content\":[{\"type\":\"text\",\"text\":\"{\\\"mess\\\"\"}],\"stopReason\":\"error\"}}' " +
		"'{\"type\":\"turn_end\",\"message\":{\"role\":\"assistant\",\"content\":[{\"type\":\"text\",\"text\":\"{\\\"mess\\\"\"}],\"stopReason\":\"error\"}}' " +
		"'{\"type\":\"agent_settled\",\"aborted\":false}'\n"
	if err := testenv.WriteExecutable(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	turn, err := (&Adapter{Command: path, AllowNative: true, RuntimeRoot: filepath.Join(root, "runtime")}).Start(context.Background(), adapter.TurnSpec{TurnID: "error-no-message-text", Agent: adapter.AgentSpec{ID: "agt_test", Model: "example-model"}, CheckoutPath: root, NativeSessionHandle: testSession, Mode: adapter.ModeNormal, AgentTools: testToolsConfig(t, "agt_test")})
	if err != nil {
		t.Fatal(err)
	}
	for range turn.Events() {
	}
	exit, err := turn.Wait()
	if err != nil || exit.TerminalEvent || exit.ExitCode != 0 {
		t.Fatalf("an unnamed provider error must not become a terminal answer: exit=%+v err=%v", exit, err)
	}
	if !strings.HasPrefix(exit.ErrorEvent, "Pi provider error: ") || !strings.Contains(exit.ErrorEvent, "partial text is not the answer") {
		t.Fatalf("error event = %q, want a provider-error label naming the unadopted partial text", exit.ErrorEvent)
	}
}
