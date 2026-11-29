package supervisor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/quiet"
	"github.com/hrubymar10/aimebu/v2/internal/testenv"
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

func TestChangedQuietHoursReachTestLockCommand(t *testing.T) {
	t.Setenv("AIMEBU_TEST_LOCK_QUIET", "")
	t.Setenv("AIMEBU_TEST_LOCK_QUIET_TZ", "")
	c, _, _ := commandTestClient(t)
	c.quietWindowExplicit = false
	c.quietZoneExplicit = false
	c.applyQuietHours(protocol.QuietHoursSettings{Schedules: []quiet.Schedule{{Days: quiet.Weekdays, Window: "22:00-09:00", Cores: 2}}, TimeZone: "UTC"})
	checkout := t.TempDir()
	if err := os.MkdirAll(filepath.Join(checkout, "scripts"), 0700); err != nil {
		t.Fatal(err)
	}
	source, err := os.ReadFile("../../scripts/test-lock.sh")
	if err != nil {
		t.Fatal(err)
	}
	if err := testenv.WriteExecutable(filepath.Join(checkout, "scripts", "test-lock.sh"), source, 0700); err != nil {
		t.Fatal(err)
	}
	sink := make(chan protocol.CommandExit, 1)
	c.commandSink = func(exit protocol.CommandExit) { sink <- exit }
	cmd := "PATH=/usr/bin:/bin AIMEBU_TEST_LOCK=./test.lock AIMEBU_TEST_QUEUE=./test.queue sh scripts/test-lock.sh env"
	result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_quiet", AgentID: "agt_one", Generation: 1, CheckoutPath: checkout, Cmd: cmd, TimeoutSeconds: 60})
	if result.Result != "ok" {
		t.Fatalf("start: %+v", result)
	}
	if exit := waitCommandExit(t, sink); exit.ExitCode == nil || *exit.ExitCode != 0 {
		t.Fatalf("exit: %+v", exit)
	}
	log, err := os.ReadFile(result.LogPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"AIMEBU_TEST_LOCK_QUIET=22:00-09:00", "AIMEBU_TEST_LOCK_QUIET_TZ=UTC"} {
		if !strings.Contains(string(log), want) {
			t.Errorf("%s absent from command output", want)
		}
	}
}
