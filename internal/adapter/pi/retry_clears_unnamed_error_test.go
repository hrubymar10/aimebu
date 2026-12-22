package pi

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

// A successful retry recovers from an unnamed provider error too: with no
// later assistant message, the exit must not keep the generic provider-error
// label the unnamed error had earned.
func TestASuccessfulRetryClearsTheUnnamedProviderError(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "pi")
	script := "#!/bin/sh\ncat >/dev/null\nprintf '%s\\n' " +
		"'{\"type\":\"session\",\"id\":\"" + testSession + "\"}' " +
		"'{\"type\":\"message_end\",\"message\":{\"role\":\"assistant\",\"content\":[],\"stopReason\":\"error\"}}' " +
		"'{\"type\":\"auto_retry_end\",\"success\":true,\"attempt\":1}' " +
		"'{\"type\":\"turn_end\",\"message\":{\"role\":\"user\"}}' " +
		"'{\"type\":\"agent_settled\",\"aborted\":false}'\n"
	if err := testenv.WriteExecutable(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	turn, err := (&Adapter{Command: path, AllowNative: true, RuntimeRoot: filepath.Join(root, "runtime")}).Start(context.Background(), adapter.TurnSpec{TurnID: "retry-unnamed", Agent: adapter.AgentSpec{ID: "agt_test", Model: "example-model"}, CheckoutPath: root, NativeSessionHandle: testSession, Mode: adapter.ModeNormal, AgentTools: testToolsConfig(t, "agt_test")})
	if err != nil {
		t.Fatal(err)
	}
	for range turn.Events() {
	}
	exit, err := turn.Wait()
	if err != nil || exit.TerminalEvent || exit.ExitCode != 0 {
		t.Fatalf("a recovered turn must stay non-terminal and clean: exit=%+v err=%v", exit, err)
	}
	if strings.HasPrefix(exit.ErrorEvent, "Pi provider error:") {
		t.Fatalf("a successful retry left the unnamed provider-error label behind: %q", exit.ErrorEvent)
	}
}
