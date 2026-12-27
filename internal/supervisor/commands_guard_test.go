package supervisor

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/quiet"
	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

// A run_command job gets the same main-checkout git guard a harness turn gets: the reference-transaction hook and the agent's own checkout,
// built by adapter.CheckoutGuardEnv from a turn-like spec, not copied by hand. The commit guard is not part of it: its hooks authenticate as
// the agent, and the command gets none of the agent's keys, so a commit made inside a job is not checked against the prohibited-substring
// list (docs/adapter.md).
func guardTestClient(t *testing.T) {
	t.Helper()
	out, err := exec.Command("git", "--version").Output()
	if err == nil {
		m := gitVersionPattern.FindStringSubmatch(string(out))
		if m != nil {
			major, _ := strconv.Atoi(m[1])
			minor, _ := strconv.Atoi(m[2])
			if major < 2 || (major == 2 && minor < 54) {
				t.Skip("git older than 2.54: no config-based hooks")
			}
		}
	}
	// Whatever the process running the tests holds of these names must not reach the job: the guard values are built, not inherited.
	t.Setenv("AIMEBU_GUARD_CHECKOUT", "")
	t.Setenv("GIT_CONFIG_COUNT", "")
	t.Setenv("AIMEBU_TEST_LOCK_QUIET", "")
	t.Setenv("AIMEBU_TEST_LOCK_QUIET_TZ", "")
	t.Setenv("AIMEBU_AGENT_KEY", "aak_must_not_reach_the_command")
}

var gitVersionPattern = regexp.MustCompile(`(\d+)\.(\d+)`)

// containerGitOK skips the test when the git the fake launcher's container runs cannot carry the guard's config-based hooks. The container
// is PATH=/usr/bin:/bin, the PATH every command guardDockerLauncher runs goes through, so this is the git the guard probe must test (the
// host's PATH can hold a newer git, as the GitHub macOS runners' does: Homebrew's git is in front of the older Apple git at /usr/bin, and
// an older git silently ignores hook.* config, which would leave the guard set and inert). A test that needs the guard to be carried and
// to fire cannot run there; guardTestClient makes the same call for the host's own git.
func containerGitOK(t *testing.T) {
	t.Helper()
	out, err := exec.Command("env", "-i", "PATH=/usr/bin:/bin", "git", "--version").Output()
	if err != nil {
		t.Skipf("the git the container runs could not be probed: %v", err)
	}
	tooOld := true
	if m := gitVersionPattern.FindStringSubmatch(string(out)); m != nil {
		major, _ := strconv.Atoi(m[1])
		minor, _ := strconv.Atoi(m[2])
		tooOld = major < 2 || (major == 2 && minor < 54)
	}
	if tooOld {
		t.Skipf("the git the container runs is %s: no config-based hooks", strings.TrimSpace(string(out)))
	}
}

func TestNativeCommandCarriesTheMainCheckoutGuard(t *testing.T) {
	guardTestClient(t)
	c, _, _ := commandTestClient(t)
	sink := make(chan protocol.CommandExit, 1)
	c.commandSink = func(exit protocol.CommandExit) { sink <- exit }
	checkout := canonicalTempDir(t)
	result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_guard", AgentID: "agt_one", Generation: 1,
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
	for _, want := range []string{
		"AIMEBU_GUARD_CHECKOUT=" + checkout,
		"GIT_CONFIG_KEY_0=hook.aimebu-guard.event",
		"GIT_CONFIG_VALUE_0=reference-transaction",
		"GIT_CONFIG_KEY_1=hook.aimebu-guard.command",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("the job's environment misses %q", want)
		}
	}
	for _, leaked := range []string{"aak_must_not_reach_the_command", "AIMEBU_AGENT_KEY=", "AIMEBU_COMMIT_GUARD_URL="} {
		if strings.Contains(log, leaked) {
			t.Errorf("the command saw %q", leaked)
		}
	}
	if !strings.Contains(log, "GIT_CONFIG_COUNT=") {
		t.Errorf("the job's environment misses the guard's git config count")
	}
}

// The guard hooks the job's environment carries refuse the real thing too: a git commit in the agent's main checkout is refused and names
// the agent's own worktree, while the same in the worktree goes through.
func TestCommandGuardEnvRefusesAMainCheckoutCommit(t *testing.T) {
	guardTestClient(t)
	c, _, _ := commandTestClient(t)
	sink := make(chan protocol.CommandExit, 1)
	c.commandSink = func(exit protocol.CommandExit) { sink <- exit }
	root := canonicalTempDir(t)
	main := filepath.Join(root, "main")
	worktree := filepath.Join(main, ".aimebu", "wt")
	for _, args := range [][]string{{"init", "-q", "-b", "master"}, {"commit", "-q", "--allow-empty", "-m", "one"}, {"worktree", "add", "-q", "-b", "task", worktree}} {
		if out, err := runGit(t, main, args...); err != nil {
			t.Fatalf("git %v: %s %v", args, out, err)
		}
	}
	c.noteReviewer(protocol.Delivery{AgentID: "agt_one"}, adapterSpecForRole("worker"))
	cmd := "cd " + main + " && GIT_AUTHOR_NAME=test GIT_AUTHOR_EMAIL=test@example.invalid GIT_COMMITTER_NAME=test GIT_COMMITTER_EMAIL=test@example.invalid git commit -q --allow-empty -m x; echo rc=$?"
	result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_guard_refuse", AgentID: "agt_one", Generation: 1,
		CheckoutPath: worktree, Cmd: cmd, TimeoutSeconds: 60})
	if result.Result != "ok" {
		t.Fatalf("start: %+v", result)
	}
	waitCommandExit(t, sink)
	// The job itself ends 0 (its last line echoes the code); the refusal is in its output.
	data, err := os.ReadFile(result.LogPath)
	if err != nil {
		t.Fatal(err)
	}
	log := string(data)
	for _, want := range []string{"aimebu: refused", "is a main checkout that is not yours", "Work in your task worktree: " + worktree, "rc=128"} {
		if !strings.Contains(log, want) {
			t.Errorf("the refusal does not say %q: %q", want, log)
		}
	}
	for _, gone := range []string{"rc=0"} {
		if strings.Contains(log, gone) {
			t.Errorf("the commit was not refused: %q", log)
		}
	}
}

func runGit(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.invalid", "GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.invalid")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// guardDockerLauncher is a command-mode launcher that also answers the guard's git probe (a RUN_COMMAND without an exit marker) and records
// what the job's launcher was told to forward. It models the container boundary on the host: it takes one --map argument (host=visible),
// keeps only the names HARNESS_DOCKER_FORWARD_ENV lists inside the "container", unsets the rest (PWD included), and runs the command in
// the directory the checkout's visible spelling names, so the command's environment holds only what the launcher forwarded, with every
// path in it spelled as the container sees it. With --no-forward it models harness-docker's command mode, which hands a command no forwarded
// variable at all (bin/lib/launch.sh: "A command gets the session variables and nothing else"): nothing but the command line crosses.
// The probe runs the way every command this launcher runs does, under env -i PATH=/usr/bin:/bin: the git version it reports is the git a
// job will run, not the host's (the real harness-docker runs the probe in the container, docs/design/harness-docker-run-command.md).
func guardDockerLauncher(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "guard-docker")
	source := "#!/bin/sh\n" +
		"if [ \"$HARNESS_DOCKER_PRINT_FEATURES\" = 1 ]; then printf '%s\\n' forward_env run_command; exit 0; fi\n" +
		"MAP=; REQUIRE_GUARD=; NO_FORWARD=\n" +
		"while [ \"$#\" -gt 0 ]; do case \"$1\" in --map) MAP=\"$2\"; shift 2 ;; --require-guard) REQUIRE_GUARD=1; shift ;; --no-forward) NO_FORWARD=1; shift ;; *) shift ;; esac; done\n" +
		"MAP_HOST=${MAP%%=*}; MAP_VISIBLE=${MAP#*=}\n" +
		"if [ -n \"${HARNESS_DOCKER_RUN_COMMAND+x}\" ]; then\n" +
		"  if [ -z \"${HARNESS_DOCKER_EXIT_MARKER+x}\" ]; then\n" +
		"    env -i PATH=/usr/bin:/bin sh -c \"$HARNESS_DOCKER_RUN_COMMAND\"; exit $?\n" +
		"  fi\n" +
		"  { echo \"FORWARD=$HARNESS_DOCKER_FORWARD_ENV\"; echo \"KEY=${AIMEBU_AGENT_KEY-<unset>}\"; } > '" + dir + "/record'\n" +
		"  case \",$HARNESS_DOCKER_FORWARD_ENV,\" in *,AIMEBU_AGENT_KEY,*) exit 96;; esac\n" +
		"  if [ -n \"$REQUIRE_GUARD\" ]; then case \",$HARNESS_DOCKER_FORWARD_ENV,\" in *,AIMEBU_GUARD_CHECKOUT,*) ;; *) exit 95;; esac; fi\n" +
		// The container: only the names the launcher was told to forward cross its boundary, nothing else of the launcher's environment
		// does, and the command runs in the mapped working directory.
		"  ROOT=$(pwd -P)\n" +
		"  [ -z \"$NO_FORWARD\" ] && for name in $(env | cut -d= -f1); do\n" +
		"    case \",$HARNESS_DOCKER_FORWARD_ENV,\" in *,\"$name\",*) ;; *) unset \"$name\" ;; esac\n" +
		"  done\n" +
		"  case \"$HARNESS_DOCKER_CWD\" in \"\"|.) ROOT=$MAP_VISIBLE ;; *) ROOT=$MAP_VISIBLE/$HARNESS_DOCKER_CWD ;; esac\n" +
		"  cd \"$ROOT\" || exit 1\n" +
		"  PATH=/usr/bin:/bin\n" +
		"  unset PWD OLDPWD\n" +
		"  echo \"PWD=$(pwd -P)\" >> '" + dir + "/record'\n" +
		"  if [ -n \"$NO_FORWARD\" ]; then env -i PATH=/usr/bin:/bin sh -c \"$HARNESS_DOCKER_RUN_COMMAND\" </dev/null; exit $?; fi\n" +
		"  sh -c \"$HARNESS_DOCKER_RUN_COMMAND\" </dev/null\n" +
		"  exit $?\n" +
		"fi\n" +
		"echo 'unexpected: the fake launcher was asked to start a harness' >&2\n" +
		"exit 99\n"
	if err := testenv.WriteExecutable(path, []byte(source), 0700); err != nil {
		t.Fatal(err)
	}
	return path, dir
}

// A Docker job's launcher is told by name to forward the guard's variables into the container, under the same rule a turn's is, and the
// checkout the hook guards is the one the container sees: the host path never crosses, and no agent key travels with the job.
func TestDockerCommandForwardsTheMainCheckoutGuard(t *testing.T) {
	guardTestClient(t)
	containerGitOK(t)
	c, _, _ := commandTestClient(t)
	sink := make(chan protocol.CommandExit, 1)
	c.commandSink = func(exit protocol.CommandExit) { sink <- exit }
	checkout := canonicalTempDir(t)
	visible := filepath.Join(t.TempDir(), "workspace", "task")
	if err := os.MkdirAll(visible, 0700); err != nil {
		t.Fatal(err)
	}
	row := dockerLauncherRow("-")
	launcherPath, launcherDir := guardDockerLauncher(t)
	row.ResolvedCommand = launcherPath
	row.Args = []string{"--map", checkout + "=" + visible, "--require-guard"}
	row.PathMaps = []protocol.LauncherPathMap{{Host: checkout, Visible: visible}}
	c.Launchers = []protocol.LauncherRow{row}
	result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_guard_docker", AgentID: "agt_one", Generation: 1,
		LauncherID: "ln_docker", CheckoutPath: checkout, Cmd: "env", TimeoutSeconds: 90})
	if result.Result != "ok" {
		t.Fatalf("start: %+v", result)
	}
	exit := waitCommandExit(t, sink)
	if exit.ExitCode == nil || *exit.ExitCode != 0 {
		t.Fatalf("exit: %+v", exit)
	}
	data, err := os.ReadFile(result.LogPath)
	if err != nil {
		t.Fatal(err)
	}
	log := string(data)
	for _, want := range []string{
		"AIMEBU_GUARD_CHECKOUT=" + visible,
		"GIT_CONFIG_KEY_0=hook.aimebu-guard.event",
		"GIT_CONFIG_VALUE_0=reference-transaction",
		"GIT_CONFIG_KEY_1=hook.aimebu-guard.command",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("the job's output misses %q", want)
		}
	}
	for _, leaked := range []string{"aak_must_not_reach_the_command", "AIMEBU_AGENT_KEY=", checkout, "AIMEBU_COMMIT_GUARD_URL="} {
		if strings.Contains(log, leaked) {
			t.Errorf("the command saw %q", leaked)
		}
	}
	record := readRecord(t, launcherDir)
	if record["KEY"] != "<unset>" {
		t.Errorf("the launcher itself saw an agent key: %q", record["KEY"])
	}
	if record["PWD"] != visible {
		t.Errorf("the command did not run in the mapped checkout: PWD %q", record["PWD"])
	}
	forward := record["FORWARD"]
	for _, want := range []string{"AIMEBU_GUARD_CHECKOUT", "GIT_CONFIG_COUNT", "GIT_CONFIG_KEY_0", "GIT_CONFIG_VALUE_0"} {
		if !strings.Contains(forward, want) {
			t.Errorf("FORWARD misses %s: %q", want, forward)
		}
	}
	if strings.Contains(forward, "AIMEBU_AGENT_KEY") {
		t.Errorf("FORWARD carries the agent key: %q", forward)
	}
}

// A lead's run_command job is exempt from the main-checkout guard exactly as the lead's turns are (the server tells the supervisor with
// agent_is_lead on the command spec, from cap_is_lead): the release gate's own job moves worktrees in the main checkout. A job with no
// flag — a worker's, a dispatcher's, or one from an older server — stays guarded (fail closed).
func TestLeadCommandCarriesNoMainCheckoutGuard(t *testing.T) {
	guardTestClient(t)
	c, _, _ := commandTestClient(t)
	sink := make(chan protocol.CommandExit, 1)
	c.commandSink = func(exit protocol.CommandExit) { sink <- exit }
	checkout := canonicalTempDir(t)
	result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_lead", AgentID: "agt_one", Generation: 1,
		AgentIsLead: true, CheckoutPath: checkout, Cmd: "env", TimeoutSeconds: 60})
	if result.Result != "ok" {
		t.Fatalf("start: %+v", result)
	}
	waitCommandExit(t, sink)
	data, err := os.ReadFile(result.LogPath)
	if err != nil {
		t.Fatal(err)
	}
	log := string(data)
	for _, absent := range []string{"AIMEBU_GUARD_CHECKOUT=", "GIT_CONFIG_KEY_0=hook.aimebu-guard.event"} {
		if strings.Contains(log, absent) {
			t.Errorf("a lead's job carries %q", absent)
		}
	}
	if !strings.Contains(log, "PATH=") {
		t.Errorf("the job lost PATH: %q", log)
	}
}

func TestLeadDockerCommandCarriesNoMainCheckoutGuard(t *testing.T) {
	guardTestClient(t)
	c, _, _ := commandTestClient(t)
	sink := make(chan protocol.CommandExit, 1)
	c.commandSink = func(exit protocol.CommandExit) { sink <- exit }
	checkout := canonicalTempDir(t)
	visible := filepath.Join(t.TempDir(), "workspace", "task")
	if err := os.MkdirAll(visible, 0700); err != nil {
		t.Fatal(err)
	}
	row := dockerLauncherRow("-")
	launcherPath, launcherDir := guardDockerLauncher(t)
	row.ResolvedCommand = launcherPath
	row.Args = []string{"--map", checkout + "=" + visible}
	row.PathMaps = []protocol.LauncherPathMap{{Host: checkout, Visible: visible}}
	c.Launchers = []protocol.LauncherRow{row}
	result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_lead_docker", AgentID: "agt_one", Generation: 1,
		AgentIsLead: true, LauncherID: "ln_docker", CheckoutPath: checkout, Cmd: "env", TimeoutSeconds: 90})
	if result.Result != "ok" {
		t.Fatalf("start: %+v", result)
	}
	exit := waitCommandExit(t, sink)
	if exit.ExitCode == nil || *exit.ExitCode != 0 {
		t.Fatalf("exit: %+v", exit)
	}
	data, err := os.ReadFile(result.LogPath)
	if err != nil {
		t.Fatal(err)
	}
	log := string(data)
	for _, absent := range []string{"AIMEBU_GUARD_CHECKOUT=", "GIT_CONFIG_KEY_0=hook.aimebu-guard.event"} {
		if strings.Contains(log, absent) {
			t.Errorf("a lead's Docker job carries %q", absent)
		}
	}
	record := readRecord(t, launcherDir)
	if strings.Contains(record["FORWARD"], "AIMEBU_GUARD_CHECKOUT") || strings.Contains(record["FORWARD"], "GIT_CONFIG") {
		t.Errorf("the launcher was told to forward guard variables for a lead's job: %q", record["FORWARD"])
	}
	if strings.Contains(record["FORWARD"], "AIMEBU_AGENT_KEY") {
		t.Errorf("the launcher was told to forward the agent key: %q", record["FORWARD"])
	}
}

// A reviewer's run_command job gets the reviewer's hook, as its turns do: the job frame carries no role, so the supervisor takes it from the
// agent's last delivery (noteReviewer). From the reviewer's own checkout the job may commit there but not in the worker's linked worktree;
// a known worker's job is not refused in a linked worktree (the ordinary hook), and an agent with no delivery on this supervisor is guarded as a reviewer.
func TestReviewerCommandCannotMoveTheWorkersWorktree(t *testing.T) {
	guardTestClient(t)
	c, _, _ := commandTestClient(t)
	sink := make(chan protocol.CommandExit, 1)
	c.commandSink = func(exit protocol.CommandExit) { sink <- exit }
	root := canonicalTempDir(t)
	main := filepath.Join(root, "main")
	workerTree := filepath.Join(main, ".aimebu", "worker")
	reviewerTree := filepath.Join(main, ".aimebu", "reviewer")
	for _, args := range [][]string{{"init", "-q", "-b", "master"}, {"commit", "-q", "--allow-empty", "-m", "one"}, {"worktree", "add", "-q", "-b", "task", workerTree}, {"worktree", "add", "-q", "--detach", reviewerTree}} {
		if out, err := runGit(t, main, args...); err != nil {
			t.Fatalf("git %v: %s %v", args, out, err)
		}
	}
	c.noteReviewer(protocol.Delivery{AgentID: "agt_rev", AgentIsReviewer: true}, adapterSpecForRole("custom-qa"))
	identity := "GIT_AUTHOR_NAME=test GIT_AUTHOR_EMAIL=test@example.invalid GIT_COMMITTER_NAME=test GIT_COMMITTER_EMAIL=test@example.invalid "
	run := func(id, agent, checkout, cmd string) string {
		t.Helper()
		result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: id, AgentID: agent, Generation: 1, CheckoutPath: checkout, Cmd: cmd, TimeoutSeconds: 60})
		if result.Result != "ok" {
			t.Fatalf("start %s: %+v", id, result)
		}
		waitCommandExit(t, sink)
		data, err := os.ReadFile(result.LogPath)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	inWorker := "cd " + workerTree + " && " + identity + "git commit -q --allow-empty -m x; echo rc=$?"
	if log := run("cmd_rev_worker", "agt_rev", reviewerTree, inWorker); !strings.Contains(log, "a reviewer never changes another checkout's files or index") || !strings.Contains(log, "rc=128") || strings.Contains(log, "rc=0") {
		t.Errorf("a reviewer's job committed in the worker's worktree: %q", log)
	}
	if log := run("cmd_rev_own", "agt_rev", reviewerTree, identity+"git commit -q --allow-empty -m own; echo rc=$?"); !strings.Contains(log, "rc=0") {
		t.Errorf("a reviewer's job could not commit in its own checkout: %q", log)
	}
	// A worker whose last delivery here said so keeps the ordinary hook; an agent with no delivery on this supervisor (its turn began on the
	// instance a swap replaced) is guarded as a reviewer until its first one, so a reviewer cannot slip through that gap.
	c.noteReviewer(protocol.Delivery{AgentID: "agt_other"}, adapterSpecForRole("worker"))
	if log := run("cmd_other_worker", "agt_other", reviewerTree, inWorker); !strings.Contains(log, "rc=0") {
		t.Errorf("a known worker is refused in a linked worktree: %q", log)
	}
	if log := run("cmd_swap_unknown", "agt_swap", reviewerTree, inWorker); !strings.Contains(log, "a reviewer never changes another checkout's files or index") || !strings.Contains(log, "rc=128") {
		t.Errorf("an agent with no delivery on this supervisor committed in the worker's worktree: %q", log)
	}
	c.reviewerAgents.Store("agt_gone", true)
	c.forgetAgentKey("agt_gone")
	if _, still := c.reviewerAgents.Load("agt_gone"); still {
		t.Error("forgetting an agent keeps its reviewer flag")
	}
}

func adapterSpecForRole(role string) adapter.TurnSpec {
	return adapter.TurnSpec{ContextJSON: []byte(`{"you_are":{"role":"` + role + `"}}`)}
}

// harness-docker's command mode forwards no variable, so the job's environment must travel in the command line: every name the forward list
// carries (the guard's variables and git config, the quiet-hours schedule) is there inside the job. Names only: a value can hold a token.
func TestDockerCommandEnvironmentTravelsInTheCommandLine(t *testing.T) {
	guardTestClient(t)
	containerGitOK(t)
	c, _, _ := commandTestClient(t)
	c.quietWindowExplicit, c.quietZoneExplicit = false, false
	c.applyQuietHours(protocol.QuietHoursSettings{Schedules: []quiet.Schedule{{Days: quiet.Weekdays, Window: "22:00-09:00", Cores: 2}}, TimeZone: "UTC"})
	sink := make(chan protocol.CommandExit, 1)
	c.commandSink = func(exit protocol.CommandExit) { sink <- exit }
	checkout := canonicalTempDir(t)
	row := dockerLauncherRow("-")
	launcherPath, _ := guardDockerLauncher(t)
	row.ResolvedCommand = launcherPath
	row.Args = []string{"--map", checkout + "=" + checkout, "--no-forward"}
	row.PathMaps = []protocol.LauncherPathMap{{Host: checkout, Visible: checkout}}
	c.Launchers = []protocol.LauncherRow{row}
	result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_guard_docker_names", AgentID: "agt_one", Generation: 1,
		LauncherID: "ln_docker", CheckoutPath: checkout, Cmd: "env | cut -d= -f1", TimeoutSeconds: 90})
	if result.Result != "ok" {
		t.Fatalf("start: %+v", result)
	}
	if exit := waitCommandExit(t, sink); exit.ExitCode == nil || *exit.ExitCode != 0 {
		t.Fatalf("exit: %+v", exit)
	}
	data, err := os.ReadFile(result.LogPath)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, name := range strings.Fields(string(data)) {
		names[name] = true
	}
	for _, want := range []string{"AIMEBU_GUARD_CHECKOUT", "GIT_CONFIG_COUNT", "GIT_CONFIG_KEY_0", "GIT_CONFIG_VALUE_0", "GIT_CONFIG_KEY_1", "GIT_CONFIG_VALUE_1",
		"AIMEBU_TEST_LOCK_QUIET", "AIMEBU_TEST_LOCK_QUIET_TZ"} {
		if !names[want] {
			t.Errorf("the job's environment misses %s", want)
		}
	}
	for _, gone := range []string{"AIMEBU_AGENT_KEY", "AIMEBU_COMMIT_GUARD_URL"} {
		if names[gone] {
			t.Errorf("the job's environment holds %s", gone)
		}
	}
}

// The same boundary, end to end: a git commit in the agent's main checkout, from a Docker job whose launcher forwards nothing, is refused.
func TestDockerCommandGuardRefusesAMainCheckoutCommit(t *testing.T) {
	guardTestClient(t)
	containerGitOK(t)
	c, _, _ := commandTestClient(t)
	sink := make(chan protocol.CommandExit, 1)
	c.commandSink = func(exit protocol.CommandExit) { sink <- exit }
	root := canonicalTempDir(t)
	main := filepath.Join(root, "main")
	worktree := filepath.Join(main, ".aimebu", "wt")
	for _, args := range [][]string{{"init", "-q", "-b", "master"}, {"commit", "-q", "--allow-empty", "-m", "one"}, {"worktree", "add", "-q", "-b", "task", worktree}} {
		if out, err := runGit(t, main, args...); err != nil {
			t.Fatalf("git %v: %s %v", args, out, err)
		}
	}
	row := dockerLauncherRow("-")
	launcherPath, _ := guardDockerLauncher(t)
	row.ResolvedCommand = launcherPath
	row.Args = []string{"--map", worktree + "=" + worktree, "--no-forward"}
	row.PathMaps = []protocol.LauncherPathMap{{Host: worktree, Visible: worktree}}
	c.Launchers = []protocol.LauncherRow{row}
	c.noteReviewer(protocol.Delivery{AgentID: "agt_one"}, adapterSpecForRole("worker"))
	cmd := "cd " + main + " && GIT_AUTHOR_NAME=test GIT_AUTHOR_EMAIL=test@example.invalid GIT_COMMITTER_NAME=test GIT_COMMITTER_EMAIL=test@example.invalid git commit -q --allow-empty -m x; echo rc=$?"
	result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_guard_docker_refuse", AgentID: "agt_one", Generation: 1,
		LauncherID: "ln_docker", CheckoutPath: worktree, Cmd: cmd, TimeoutSeconds: 90})
	if result.Result != "ok" {
		t.Fatalf("start: %+v", result)
	}
	waitCommandExit(t, sink)
	data, err := os.ReadFile(result.LogPath)
	if err != nil {
		t.Fatal(err)
	}
	log := string(data)
	if !strings.Contains(log, "aimebu: refused") || !strings.Contains(log, "rc=128") || strings.Contains(log, "rc=0") {
		t.Errorf("the commit in the main checkout was not refused: %q", log)
	}
}

// The run_command job's guard environment names whether the agent's checkout is its own agent-worktree folder, and keeps the
// fact a tri-state: the frame's field wins, the agent's last admitted delivery is the fallback, and a delivery from an older
// server (which sends no field) or an agent with no delivery on this supervisor leaves the variable unset — the hook's
// permissive fallback, the state an older supervisor always ran its jobs in. Only a present value is forwarded.
func TestCommandJobGuardEnvNamesTheOwnWorktreeFact(t *testing.T) {
	guardTestClient(t)
	c, _, _ := commandTestClient(t)
	sink := make(chan protocol.CommandExit, 1)
	c.commandSink = func(exit protocol.CommandExit) { sink <- exit }
	checkout := canonicalTempDir(t)
	run := func(id, agent string, frameOwn *bool) string {
		t.Helper()
		spec := protocol.CommandSpec{JobID: id, AgentID: agent, Generation: 1, CheckoutPath: checkout,
			Cmd: "sh -c 'echo own=${AIMEBU_GUARD_OWN_WORKTREE-unset}'", TimeoutSeconds: 60}
		if frameOwn != nil {
			spec.AgentOwnWorktree = frameOwn
		}
		result := c.commandStart(t.Context(), spec)
		if result.Result != "ok" {
			t.Fatalf("start %s: %+v", id, result)
		}
		waitCommandExit(t, sink)
		data, err := os.ReadFile(result.LogPath)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	one, zero := true, false
	c.noteReviewer(protocol.Delivery{AgentID: "agt_own", AgentIsReviewer: true, AgentOwnWorktree: &one}, adapterSpecForRole("reviewer"))
	if log := run("cmd_own_yes", "agt_own", nil); !strings.Contains(log, "own=1") {
		t.Errorf("the last delivery said the checkout is the agent's own worktree: %q", log)
	}
	if log := run("cmd_own_frame_no", "agt_own", &zero); !strings.Contains(log, "own=0") {
		t.Errorf("the frame's own field must win over the remembered delivery: %q", log)
	}
	c.noteReviewer(protocol.Delivery{AgentID: "agt_oldserver"}, adapterSpecForRole("worker"))
	if log := run("cmd_own_older", "agt_oldserver", nil); !strings.Contains(log, "own=unset") {
		t.Errorf("a delivery from an older server (no field) leaves the variable unset, not 0: %q", log)
	}
	// An agent this supervisor has no delivery for (its turn began on the instance a swap replaced) is in the same state: the
	// variable is left unset, the hook's permissive fallback — the state an older supervisor always ran its jobs in.
	if log := run("cmd_own_unset", "agt_unknown", nil); !strings.Contains(log, "own=unset") {
		t.Errorf("an agent with no delivery on this supervisor leaves the variable unset: %q", log)
	}
}
