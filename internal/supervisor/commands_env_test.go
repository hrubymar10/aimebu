package supervisor

import (
	"os"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/protocol"
)

// A native command gets what a harness turn gets of this process's environment, not all of it: the owner's bootstrap password, provider keys
// and any other secret this process holds stay out of a command the agent (or a prompt-injected agent) writes.
func TestNativeCommandDoesNotInheritTheSupervisorsSecrets(t *testing.T) {
	t.Setenv("AIMEBU_OWNER_PASSWORD", "hunter2-owner")
	t.Setenv("AIMEBU_OWNER_LOGIN", "owner-login")
	t.Setenv("GITHUB_TOKEN", "ghp_leaktest")
	t.Setenv("OPENAI_API_KEY", "sk-leaktest")
	t.Setenv("AIMEBU_COMMAND_ENV_KEEP", "kept-by-nothing")
	c, _, _ := commandTestClient(t)
	sink := make(chan protocol.CommandExit, 1)
	c.commandSink = func(exit protocol.CommandExit) { sink <- exit }
	checkout := t.TempDir()
	result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_env", AgentID: "agt_one", Generation: 1,
		CheckoutPath: checkout, Cmd: "env", TimeoutSeconds: 60})
	if result.Result != "ok" {
		t.Fatalf("start: %+v", result)
	}
	waitCommandExit(t, sink)
	data, err := os.ReadFile(result.LogPath)
	if err != nil {
		t.Fatal(err)
	}
	log := string(data)
	for _, leaked := range []string{"hunter2-owner", "owner-login", "ghp_leaktest", "sk-leaktest", "kept-by-nothing"} {
		if strings.Contains(log, leaked) {
			t.Errorf("the command saw %q", leaked)
		}
	}
	if !strings.Contains(log, "PATH=") {
		t.Fatalf("the command lost PATH: %q", log)
	}
}
