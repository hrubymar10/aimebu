package supervisor

import (
	"os"
	"os/exec"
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

// The project's "Environment passed to commands" names (the frame's command_env_names) are added to a native command's environment on top of
// the basic allowlist; a name that says it holds a secret is refused even though the frame carried it; a frame without the field (an older
// supervisor's, or a project that emptied its list) passes nothing beyond the basic allowlist and the pass variable.
func TestProjectCommandEnvNamesReachANativeCommand(t *testing.T) {
	t.Setenv("AIMEBU_OWNER_PASSWORD", "hunter2-owner")
	t.Setenv("MY_TOOLCHAIN_ROOT", "/opt/toolchain")
	t.Setenv("GITHUB_TOKEN", "ghp_leaktest")
	c, _, _ := commandTestClient(t)
	sink := make(chan protocol.CommandExit, 1)
	c.commandSink = func(exit protocol.CommandExit) { sink <- exit }
	checkout := t.TempDir()
	result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_project_env", AgentID: "agt_one", Generation: 1,
		CheckoutPath: checkout, Cmd: "env", TimeoutSeconds: 60, CommandEnvNames: []string{"MY_TOOLCHAIN_ROOT", "GITHUB_TOKEN", "AIMEBU_OWNER_PASSWORD"}})
	if result.Result != "ok" {
		t.Fatalf("start: %+v", result)
	}
	waitCommandExit(t, sink)
	data, err := os.ReadFile(result.LogPath)
	if err != nil {
		t.Fatal(err)
	}
	log := string(data)
	if !strings.Contains(log, "MY_TOOLCHAIN_ROOT=/opt/toolchain") {
		t.Errorf("the project's name was not passed: %q", log)
	}
	for _, leaked := range []string{"ghp_leaktest", "hunter2-owner"} {
		if strings.Contains(log, leaked) {
			t.Errorf("the command saw %q", leaked)
		}
	}
	// Without the field nothing beyond the basic allowlist is added.
	result = c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_project_env_none", AgentID: "agt_one", Generation: 1,
		CheckoutPath: checkout, Cmd: "env", TimeoutSeconds: 60})
	if result.Result != "ok" {
		t.Fatalf("start: %+v", result)
	}
	waitCommandExit(t, sink)
	data, err = os.ReadFile(result.LogPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "MY_TOOLCHAIN_ROOT=") {
		t.Errorf("an unset project list still passed the name: %q", string(data))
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

// Every run_command job says it is one: AIMEBU_RUN_COMMAND=1 is in a native job's environment directly, and in a Docker job's environment
// through the forward list and the export at the start of its command line (harness-docker forwards nothing to a command). An agent key is
// never in either job.
func TestRunCommandMarkerReachesNativeAndDockerJobs(t *testing.T) {
	t.Setenv("AIMEBU_AGENT_KEY", "aak_leaktest")
	c, _, _ := commandTestClient(t)
	sink := make(chan protocol.CommandExit, 1)
	c.commandSink = func(exit protocol.CommandExit) { sink <- exit }
	checkout := t.TempDir()
	result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_run_marker_native", AgentID: "agt_one", Generation: 1,
		CheckoutPath: checkout, Cmd: "env", TimeoutSeconds: 60})
	if result.Result != "ok" {
		t.Fatalf("native start: %+v", result)
	}
	waitCommandExit(t, sink)
	data, err := os.ReadFile(result.LogPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "AIMEBU_RUN_COMMAND=1\n") {
		t.Errorf("the native job lacks AIMEBU_RUN_COMMAND=1: %q", data)
	}
	if strings.Contains(string(data), "AIMEBU_AGENT_KEY=") || strings.Contains(string(data), "aak_leaktest") {
		t.Errorf("the native job saw the agent key: %q", data)
	}

	launcher, dir := fakeDockerLauncher(t, []string{"forward_env", "run_command"}, "scrub")
	c.Launchers = []protocol.LauncherRow{dockerLauncherRow(launcher)}
	result = c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_run_marker_docker", AgentID: "agt_one", Generation: 1,
		LauncherID: "ln_docker", CheckoutPath: t.TempDir(), Cmd: "env", TimeoutSeconds: 60})
	if result.Result != "ok" {
		t.Fatalf("docker start: %+v", result)
	}
	waitCommandExit(t, sink)
	data, err = os.ReadFile(result.LogPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "AIMEBU_RUN_COMMAND=1\n") {
		t.Errorf("the Docker job lacks AIMEBU_RUN_COMMAND=1: %q", data)
	}
	if strings.Contains(string(data), "AIMEBU_AGENT_KEY=") || strings.Contains(string(data), "aak_leaktest") {
		t.Errorf("the Docker job saw the agent key: %q", data)
	}
	record, err := os.ReadFile(filepath.Join(dir, "record"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(record), "AIMEBU_RUN_COMMAND") {
		t.Errorf("the Docker job's forward list does not name AIMEBU_RUN_COMMAND: %q", record)
	}
}

// harness-docker hands a command no forwarded variable, so a Docker job must carry the saved quiet-hours values in its own command line:
// what the job prints is what scripts/test-lock.sh inside the container sees.
func TestChangedQuietHoursReachDockerCommandInsideLauncher(t *testing.T) {
	t.Setenv("AIMEBU_TEST_LOCK_QUIET", "")
	t.Setenv("AIMEBU_TEST_LOCK_QUIET_TZ", "")
	c, _, _ := commandTestClient(t)
	c.quietWindowExplicit, c.quietZoneExplicit = false, false
	c.applyQuietHours(protocol.QuietHoursSettings{Schedules: []quiet.Schedule{{Days: quiet.Weekdays, Window: "22:00-09:00", Cores: 2}}, TimeZone: "Europe/Prague"})
	launcher, _ := fakeDockerLauncher(t, []string{"forward_env", "run_command"}, "scrub")
	c.Launchers = []protocol.LauncherRow{dockerLauncherRow(launcher)}
	sink := make(chan protocol.CommandExit, 1)
	c.commandSink = func(exit protocol.CommandExit) { sink <- exit }
	result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_docker_quiet_env", AgentID: "agt_one", Generation: 1, LauncherID: "ln_docker",
		CheckoutPath: t.TempDir(), Cmd: "env | grep AIMEBU_TEST_LOCK", TimeoutSeconds: 60})
	if result.Result != "ok" {
		t.Fatalf("start: %+v", result)
	}
	waitCommandExit(t, sink)
	log, err := os.ReadFile(result.LogPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"AIMEBU_TEST_LOCK_QUIET=22:00-09:00", "AIMEBU_TEST_LOCK_QUIET_TZ=Europe/Prague"} {
		if !strings.Contains(string(log), want) {
			t.Errorf("%s absent from the job's output: %q", want, log)
		}
	}
}

// The values the forward list names are exported through sh, so a space, a quote or a `$` in one arrives as it was: nothing is split, closed
// early or expanded. A failure reports lengths only (a value can hold a token).
func TestExportForwardedEnvQuotesValues(t *testing.T) {
	value := "a b'c \"d\" $HOME `x` \\ end"
	env := []string{"HARNESS_DOCKER_FORWARD_ENV=WEIRD,UNSET,HARNESS_DOCKER_CWD,bad-name", "WEIRD=" + value, "HARNESS_DOCKER_CWD=zz", "bad-name=nope",
		"HARNESS_DOCKER_RUN_COMMAND=printf %s \"$WEIRD\""}
	got := exportForwardedEnv(env)
	var command string
	for _, item := range got {
		if v, ok := strings.CutPrefix(item, "HARNESS_DOCKER_RUN_COMMAND="); ok {
			command = v
		}
	}
	if strings.Contains(command, "HARNESS_DOCKER_CWD") || strings.Contains(command, "bad-name") || strings.Contains(command, "UNSET") {
		t.Errorf("a name the launcher refuses or a name with no value was exported")
	}
	out, err := exec.Command("/bin/sh", "-c", command).Output()
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != value {
		t.Errorf("the value did not arrive intact: got %d bytes, want %d", len(out), len(value))
	}
	if env[len(env)-1] != "HARNESS_DOCKER_RUN_COMMAND=printf %s \"$WEIRD\"" {
		t.Errorf("the caller's slice was changed")
	}
}

// The git guard's shim reaches a Docker job as a PATH prefix on the command line, quoting the directory and keeping the container's own
// PATH behind it, so the shim finds the container's git by searching PATH with its own directory removed.
func TestExportForwardedEnvPrefixesTheShimPath(t *testing.T) {
	env := []string{"HARNESS_DOCKER_FORWARD_ENV=AIMEBU_GUARD_SHIMDIR", "AIMEBU_GUARD_SHIMDIR=/box/wt/.aimebu guard",
		"HARNESS_DOCKER_RUN_COMMAND=sh -c 'command -v git'"}
	var command string
	for _, item := range exportForwardedEnv(env) {
		if v, ok := strings.CutPrefix(item, "HARNESS_DOCKER_RUN_COMMAND="); ok {
			command = v
		}
	}
	if !strings.Contains(command, `export PATH='/box/wt/.aimebu guard':"$PATH"`) {
		t.Fatalf("no quoted PATH prefix in %q", command)
	}
	// Without the shim directory in the forward list the command line is unchanged.
	plain := []string{"HARNESS_DOCKER_FORWARD_ENV=AIMEBU_AGENT_KEY", "HARNESS_DOCKER_RUN_COMMAND=true"}
	for _, item := range exportForwardedEnv(plain) {
		if strings.Contains(item, "PATH=") {
			t.Fatalf("PATH exported without the shim directory: %q", item)
		}
	}
}
