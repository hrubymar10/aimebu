package supervisor

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/adapter/opencode"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/quiet"
	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

// fakeDockerLauncher writes a launcher that implements harness-docker's side of the contract (docs/design/harness-docker-run-command.md
// and harness-docker's docs/lifecycle.md) without Docker: the feature probe, the command mode with its signal handling, and the activity
// probe. features is what it prints; mode picks how it behaves in command mode:
//
//   - "run": runs the command (in the mapped cwd); a TERM ends it and the launcher exits 143, the confirmed stop;
//   - "scrub": like "run", but the command starts with an empty environment (harness-docker passes no forwarded variable to a command);
//   - "unconfirmed": the same, but the launcher cannot confirm the stop and exits 125;
//   - "old-image": the container's image predates command runs: it refuses with 126 and runs nothing;
//   - "leftover": runs the command, but first leaves a host-side process behind that holds its output (its pids in <dir>/leftover);
//   - "marker-hang": runs the command to its end (the command's own line writes the exit marker) and then lingers, like a `docker run`
//     client stuck on a loaded daemon;
//   - "hang": starts nothing and writes no marker, it just lingers;
//   - "garbage-marker": writes a malformed exit marker and then lingers;
//   - "marker-then-exit-7": the command writes marker 0, and the launcher then exits 7 on its own (its own cleanup status);
//   - "marker-then-exit-125": the command writes marker 0, and the launcher then exits 125 (a docker CLI failure after the fact).
//
// The command mode records what it was given in <dir>/record; every feature probe appends a line to <dir>/probes.
func fakeDockerLauncher(t *testing.T, features []string, mode string) (path, dir string) {
	t.Helper()
	dir = t.TempDir()
	path = filepath.Join(dir, "claude-docker")
	stop := "143"
	if mode == "unconfirmed" {
		stop = "125"
	}
	// The launcher runs with aimebu's control environment, and the tests with their own PATH: neither reaches the host's tools by name.
	pgrep := ""
	for _, candidate := range []string{"/usr/bin/pgrep", "/bin/pgrep"} {
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() {
			pgrep = candidate
			break
		}
	}
	if pgrep == "" {
		t.Fatal("the fake launcher needs pgrep in /usr/bin or /bin")
	}
	refuse, leftover := "", ""
	runLine := `sh -c "$HARNESS_DOCKER_RUN_COMMAND"`
	if mode == "scrub" {
		// harness-docker in command mode: a command gets the session variables and nothing else, so the forward list reaches no command
		// (bin/lib/launch.sh: "A command gets the session variables and nothing else").
		runLine = `env -i PATH="$PATH" sh -c "$HARNESS_DOCKER_RUN_COMMAND"`
	}
	if mode == "leftover" {
		leftover = "  sleep 120 & echo $! >> '" + dir + "/leftover'\n"
	}
	if mode == "old-image" {
		refuse = "echo \"Error: the harness container's session wrapper cannot run commands: rebuild it with bin/harness-docker-ctrl rebuild.\" >&2; exit 126\n"
	}
	source := "#!/bin/sh\n" +
		"if [ \"$HARNESS_DOCKER_PRINT_FEATURES\" = 1 ]; then echo probe >> '" + dir + "/probes'; printf '%s\\n' " + strings.Join(features, " ") + "; exit 0; fi\n" +
		"if [ -n \"${HARNESS_DOCKER_RUN_COMMAND+x}\" ]; then\n" +
		"  [ -n \"$HARNESS_DOCKER_RUN_COMMAND\" ] || { echo 'Error: HARNESS_DOCKER_RUN_COMMAND is empty.' >&2; exit 1; }\n" +
		"  { echo \"CWD=[$HARNESS_DOCKER_CWD]\"; echo \"MARKER=$HARNESS_DOCKER_EXIT_MARKER\"; echo \"TIMEOUT=$HARNESS_DOCKER_TIMEOUT_SECONDS\";" +
		" echo \"KEY=${AIMEBU_AGENT_KEY-<unset>}\"; echo \"FORWARD=${HARNESS_DOCKER_FORWARD_ENV-<unset>}\"; echo \"REPORT=${HARNESS_DOCKER_REPORT_EXEC_ID-<unset>}\";" +
		" echo \"PWD=$(pwd -P)\"; echo \"ARGS=$*\"; } > '" + dir + "/record'\n" +
		"  " + refuse +
		"  case \"$HARNESS_DOCKER_CWD\" in /*|*..*) echo 'Error: bad HARNESS_DOCKER_CWD' >&2; exit 1;; esac\n" +
		"  case \"$HARNESS_DOCKER_EXIT_MARKER\" in \"$(pwd)\"/?*) ;; *) echo 'Error: HARNESS_DOCKER_EXIT_MARKER must be inside the current directory.' >&2; exit 1;; esac\n" +
		"  cd \"./$HARNESS_DOCKER_CWD\" || exit 1\n" +
		// The stop ends the whole session, its command included (each parent before its children), before the launcher exits: a killed
		// command writes no exit marker.
		"  killtree() { kids=$(" + pgrep + " -P \"$1\"); kill -KILL \"$1\" 2>/dev/null; for kid in $kids; do killtree \"$kid\"; done; }\n" +
		leftover +
		"  " + runLine + " </dev/null &\n" +
		"  child=$!\n" +
		"  trap ': > " + dir + "/termed; killtree $child; wait $child 2>/dev/null; : > " + dir + "/confirmed; exit " + stop + "' TERM\n" +
		"  : > '" + dir + "/trapped'\n" +
		"  wait $child\n" +
		"  exit $?\n" +
		"fi\n" +
		"echo 'unexpected: the fake launcher was asked to start a harness' >&2\n" +
		"exit 99\n"
	if mode == "marker-hang" || mode == "hang" || mode == "garbage-marker" || mode == "marker-then-exit-7" || mode == "marker-then-exit-125" {
		run := ""
		switch mode {
		case "marker-hang":
			// The command's own line (the supervisor's wrapper) writes the exit marker before it exits.
			run = "  sh -c \"$HARNESS_DOCKER_RUN_COMMAND\" </dev/null\n"
		case "garbage-marker":
			run = "  printf %s not-a-code > \"$HARNESS_DOCKER_EXIT_MARKER\"\n"
		case "marker-then-exit-7":
			run = "  sh -c \"$HARNESS_DOCKER_RUN_COMMAND\" </dev/null\n  exit 7\n"
		case "marker-then-exit-125":
			run = "  sh -c \"$HARNESS_DOCKER_RUN_COMMAND\" </dev/null\n  exit 125\n"
		}
		source = "#!/bin/sh\n" +
			"if [ \"$HARNESS_DOCKER_PRINT_FEATURES\" = 1 ]; then echo probe >> '" + dir + "/probes'; printf '%s\\n' " + strings.Join(features, " ") + "; exit 0; fi\n" +
			"if [ -n \"${HARNESS_DOCKER_RUN_COMMAND+x}\" ]; then\n" +
			"  [ -n \"$HARNESS_DOCKER_RUN_COMMAND\" ] || { echo 'Error: HARNESS_DOCKER_RUN_COMMAND is empty.' >&2; exit 1; }\n" +
			"  cd \"./$HARNESS_DOCKER_CWD\" || exit 1\n" +
			run +
			"  sleep 120 &\n" +
			"  wait $!\n" +
			"  exit $?\n" +
			"fi\n" +
			"echo 'unexpected: the fake launcher was asked to start a harness' >&2\n" +
			"exit 99\n"
	}
	if err := testenv.WriteExecutable(path, []byte(source), 0700); err != nil {
		t.Fatal(err)
	}
	return path, dir
}

func dockerLauncherRow(path string) protocol.LauncherRow {
	return protocol.LauncherRow{LauncherDefinition: protocol.LauncherDefinition{ID: "ln_docker", Tool: "claude", Name: "harness-docker",
		Command: path, Containerized: true, Enabled: true}, ResolvedCommand: path, Available: true}
}

func readRecord(t *testing.T, dir string) map[string]string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "record"))
	if err != nil {
		t.Fatal(err)
	}
	record := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		name, value, _ := strings.Cut(line, "=")
		record[name] = value
	}
	return record
}

// The command launcher receives only the two named quiet settings and passes
// them into a real container. The lock script there applies its own core cap.
func TestDockerRunCommandQuietHoursApplyInsideContainer(t *testing.T) {
	// This one integration test explicitly needs the host Docker client; the
	// package TestMain hides host tools from ordinary tests.
	t.Setenv("PATH", "/usr/bin:/bin:"+os.Getenv("PATH"))
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("Docker unavailable")
	}
	if out, err := exec.Command("docker", "images", "-q", "harness-docker:latest").CombinedOutput(); err != nil || strings.TrimSpace(string(out)) == "" {
		t.Skipf("harness-docker image unavailable: %v %s", err, out)
	}
	t.Setenv("AIMEBU_TEST_LOCK_QUIET", "")
	t.Setenv("AIMEBU_TEST_LOCK_QUIET_TZ", "")
	c, _, _ := commandTestClient(t)
	c.quietWindowExplicit, c.quietZoneExplicit = false, false
	c.applyQuietHours(protocol.QuietHoursSettings{Schedules: []quiet.Schedule{{Days: quiet.Weekdays, Window: "22:00-09:00", Cores: 2}}, TimeZone: "UTC"})
	checkout, err := os.MkdirTemp(".", "docker-quiet-proof-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(checkout)
	checkout, err = filepath.Abs(checkout)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(checkout, "scripts"), 0700); err != nil {
		t.Fatal(err)
	}
	script, err := os.ReadFile("../../scripts/test-lock.sh")
	if err != nil {
		t.Fatal(err)
	}
	if err := testenv.WriteExecutable(filepath.Join(checkout, "scripts", "test-lock.sh"), script, 0700); err != nil {
		t.Fatal(err)
	}
	launcher := filepath.Join(checkout, "docker-quiet-launcher")
	// The image carries harness-docker's compose labels; a stray container with them breaks every harness start (bin/lib/launch.sh picks
	// the first match), so this throwaway container overrides them all, takes a unique name, and is removed by t.Cleanup even if the
	// launcher hangs. `docker run --rm` removes it on a normal end; the cleanup is for the cut-loose path.
	name := "aimebu-test-quiet-" + strconv.FormatUint(uint64(time.Now().UnixNano()), 10)
	wrapped := `#!/bin/sh
if [ "${HARNESS_DOCKER_PRINT_FEATURES:-}" = 1 ]; then printf 'forward_env\nrun_command\n'; exit 0; fi
case ",$HARNESS_DOCKER_FORWARD_ENV," in *,AIMEBU_TEST_LOCK_QUIET,*) ;; *) exit 95;; esac
case ",$HARNESS_DOCKER_FORWARD_ENV," in *,AIMEBU_TEST_LOCK_QUIET_TZ,*) ;; *) exit 96;; esac
exec docker run --rm --name ` + name + ` \
  --label com.docker.compose.project=aimebu-test-quiet \
  --label com.docker.compose.service=quiet \
  --label com.docker.compose.project.working_dir="$PWD" \
  --label com.docker.compose.project.config_files=/dev/null \
  -v "$PWD:$PWD" -w "$PWD" -e AIMEBU_TEST_LOCK_QUIET -e AIMEBU_TEST_LOCK_QUIET_TZ --entrypoint sh harness-docker:latest -c "$HARNESS_DOCKER_RUN_COMMAND"
`
	if err := testenv.WriteExecutable(launcher, []byte(wrapped), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := exec.LookPath("docker"); err == nil {
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			_ = exec.CommandContext(ctx, "docker", "rm", "-f", "--", name).Run()
		})
	}
	c.Launchers = []protocol.LauncherRow{dockerLauncherRow(launcher)}
	sink := make(chan protocol.CommandExit, 1)
	c.commandSink = func(exit protocol.CommandExit) { sink <- exit }
	cmd := "PATH=/usr/local/go/bin:/usr/bin:/bin AIMEBU_TEST_LOCK_NOW='Mon 23:00' AIMEBU_TEST_LOCK=./test.lock AIMEBU_TEST_QUEUE=./test.queue sh scripts/test-lock.sh env"
	result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_docker_quiet", AgentID: "agt_one", Generation: 1, LauncherID: "ln_docker", CheckoutPath: checkout, Cmd: cmd, TimeoutSeconds: 120})
	if result.Result != "ok" {
		t.Fatalf("start: %+v", result)
	}
	// A container start under a loaded host can take far longer than 30 s; the command's own
	// TimeoutSeconds (120) is the bound, so wait past it and let that timeout report first.
	if exit := waitCommandExitWithin(t, sink, 150*time.Second); exit.ExitCode == nil || *exit.ExitCode != 0 {
		t.Fatalf("container command: %+v", exit)
	}
	log, err := os.ReadFile(result.LogPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"AIMEBU_TEST_LOCK_QUIET=22:00-09:00", "AIMEBU_TEST_LOCK_QUIET_TZ=UTC", "GOMAXPROCS=2", "GOFLAGS=-p=2"} {
		if !strings.Contains(string(log), want) {
			t.Errorf("container missed %s: %s", want, log)
		}
		t.Logf("inside Docker run_command: %s", want)
	}
	// No stray container of this test may be left behind: a labelled one breaks every harness start. The command ends on
	// its exit marker while the launcher's `docker run --rm` client can still be winding down, and the daemon retires the
	// container only after that client: a single ps read right after the command races the removal (the gate flake under
	// load). Remove the container here — the t.Cleanup above stays as the backstop for a hang — and then wait for the
	// removal to finish before the check gives up. Bounded in time, and skipped only where docker is unavailable (as the
	// test itself is).
	if _, err := exec.LookPath("docker"); err == nil {
		rmCtx, rmCancel := context.WithTimeout(context.Background(), 10*time.Second)
		_ = exec.CommandContext(rmCtx, "docker", "rm", "-f", "--", name).Run()
		rmCancel()
		deadline := time.Now().Add(20 * time.Second)
		for {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			out, err := exec.CommandContext(ctx, "docker", "ps", "-a", "--filter", "name=^/"+name+"$", "--format", "{{.Names}}").Output()
			cancel()
			if err != nil {
				t.Logf("the stray-container check could not run: %v", err)
				break
			}
			if strings.TrimSpace(string(out)) == "" {
				break
			}
			if time.Now().After(deadline) {
				t.Errorf("a container of this test is still listed after the cleanup: %s", strings.TrimSpace(string(out)))
				break
			}
			time.Sleep(250 * time.Millisecond)
		}
	}
}

// A Docker launcher without run_command is refused exactly as before, with what to update; the launcher is never asked to run anything.
func TestDockerCommandWithoutTheFeatureIsRefused(t *testing.T) {
	c, _, _ := commandTestClient(t)
	path, dir := fakeDockerLauncher(t, []string{"forward_env", "stop_on_signal"}, "run")
	c.Launchers = []protocol.LauncherRow{dockerLauncherRow(path)}
	result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_nofeature", AgentID: "agt_one", Generation: 1,
		LauncherID: "ln_docker", CheckoutPath: t.TempDir(), Cmd: "true", TimeoutSeconds: 60})
	if result.Result != "error" || result.Message != ErrCommandDockerUnsupported.Error() {
		t.Fatalf("a Docker launcher without the feature must be refused: %+v", result)
	}
	if !strings.Contains(result.Message, "update harness-docker") || !strings.Contains(result.Message, "run_command") {
		t.Fatalf("the refusal does not say what to update: %q", result.Message)
	}
	if _, err := os.Stat(filepath.Join(dir, "record")); err == nil {
		t.Fatal("the launcher was asked to run the command")
	}
	// A launcher record this machine does not have is refused too: a command never falls back to the host.
	result = c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_nolauncher", AgentID: "agt_one", Generation: 1,
		LauncherID: "ln_gone", CheckoutPath: t.TempDir(), Cmd: "true", TimeoutSeconds: 60})
	if result.Result != "error" || !strings.Contains(result.Message, "not configured") {
		t.Fatalf("an unknown launcher must be refused: %+v", result)
	}
}

// With run_command the command runs through the launcher's command mode: the cwd relative to the checkout, the exit marker inside it, no
// agent key and nothing forwarded; the exit code passes through and the command writes its marker.
func TestDockerCommandRunsThroughTheLauncherAndEnds(t *testing.T) {
	t.Setenv("AIMEBU_AGENT_KEY", "aak_must_not_reach_the_command")
	c, j, _ := commandTestClient(t)
	sink := make(chan protocol.CommandExit, 1)
	c.commandSink = func(exit protocol.CommandExit) { sink <- exit }
	path, dir := fakeDockerLauncher(t, []string{"forward_env", "stop_on_signal", "run_command", "turn_activity"}, "run")
	row := dockerLauncherRow(path)
	row.Args = []string{"--launcher-arg"}
	c.Launchers = []protocol.LauncherRow{row}
	checkout := canonicalTempDir(t)
	if err := os.Mkdir(filepath.Join(checkout, "sub"), 0700); err != nil {
		t.Fatal(err)
	}
	result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_docker", AgentID: "agt_one", Generation: 1,
		LauncherID: "ln_docker", CheckoutPath: checkout, Cwd: "sub",
		Cmd: `echo "in $(basename "$PWD")"; echo "it's quoted"; exit 7`, TimeoutSeconds: 90})
	if result.Result != "ok" {
		t.Fatalf("start: %+v", result)
	}
	exit := waitCommandExit(t, sink)
	if exit.ExitCode == nil || *exit.ExitCode != 7 || exit.Killed || exit.Unconfirmed || exit.Refused != "" || exit.Lost {
		t.Fatalf("exit %+v", exit)
	}
	if !strings.Contains(exit.Tail, "in sub") || !strings.Contains(exit.Tail, "it's quoted") {
		t.Fatalf("the output did not stream into the log: %q", exit.Tail)
	}
	record := readRecord(t, dir)
	marker := commandExitMarker(filepath.Join(checkout, ".aimebu", "commands", "cmd_docker.log"))
	// The command's launcher is told by name to forward the main-checkout guard's variables into the container (and never the agent key).
	forward := record["FORWARD"]
	if !strings.Contains(forward, "AIMEBU_GUARD_CHECKOUT") || !strings.Contains(forward, "GIT_CONFIG_COUNT") || strings.Contains(forward, "AIMEBU_AGENT_KEY") {
		t.Errorf("FORWARD = %q, want the guard names and no agent key", forward)
	}
	want := map[string]string{"CWD": "[sub]", "MARKER": marker, "TIMEOUT": "90", "KEY": "<unset>",
		"REPORT": "<unset>", "PWD": checkout, "ARGS": "--launcher-arg"}
	for name, value := range want {
		if record[name] != value {
			t.Errorf("%s = %q, want %q", name, record[name], value)
		}
	}
	if code, found := readExitMarker(marker); !found || code != 7 {
		t.Fatalf("the command did not write its marker: %d %v", code, found)
	}
	start, err := j.CommandStart(t.Context(), "cmd_docker")
	if err != nil || !start.Container {
		t.Fatalf("the journal does not say the command runs in a container: %+v %v", start, err)
	}
}

// A container command ends on its own exit marker even when its launcher lingers: the command writes the marker before it exits, and a
// launcher stuck after that (a `docker run` client on a loaded daemon, the gate's quiet-hours flake) must not hold the command to the
// launcher's exit or the command's timeout.
func TestDockerCommandEndsOnItsMarkerWhileTheLauncherLingers(t *testing.T) {
	c, _, _ := commandTestClient(t)
	path, _ := fakeDockerLauncher(t, []string{"forward_env", "run_command"}, "marker-hang")
	c.Launchers = []protocol.LauncherRow{dockerLauncherRow(path)}
	sink := make(chan protocol.CommandExit, 1)
	c.commandSink = func(exit protocol.CommandExit) { sink <- exit }
	checkout := canonicalTempDir(t)
	// The linger budget (10 s past the marker) and the kill grace together stay far inside the 30 s wait, itself far inside the
	// command's 60 s timeout: an end reported through the timeout here is the bug.
	result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_marker_linger", AgentID: "agt_one", Generation: 1,
		LauncherID: "ln_docker", CheckoutPath: checkout, Cmd: `echo linger-output-marker; exit 0`, TimeoutSeconds: 60})
	if result.Result != "ok" {
		t.Fatalf("start: %+v", result)
	}
	exit := waitCommandExitWithin(t, sink, 30*time.Second)
	if exit.ExitCode == nil || *exit.ExitCode != 0 || exit.Killed || exit.TimedOut || exit.Unconfirmed || exit.Lost {
		t.Fatalf("the command must end on its own exit marker, not on its lingering launcher: %+v", exit)
	}
	if !strings.Contains(exit.Tail, "linger-output-marker") {
		t.Fatalf("the command's own output must be in the log up to the marker: %q", exit.Tail)
	}
}

// A marker this run did not write ends nothing: one left at the marker path by an earlier run of the same job id (stale) and one with
// no code in it (malformed) are both ignored, and the command still ends on its timeout.
func TestDockerCommandDoesNotEndOnAStaleOrMalformedMarker(t *testing.T) {
	c, _, _ := commandTestClient(t)
	sink := make(chan protocol.CommandExit, 2)
	c.commandSink = func(exit protocol.CommandExit) { sink <- exit }
	checkout := canonicalTempDir(t)
	logDir := filepath.Join(checkout, ".aimebu", "commands")
	if err := os.MkdirAll(logDir, 0700); err != nil {
		t.Fatal(err)
	}
	// Stale: the marker path holds a code from an earlier run before this one starts; the launcher never runs the command, so no fresh
	// marker can appear.
	path, _ := fakeDockerLauncher(t, []string{"forward_env", "run_command"}, "hang")
	c.Launchers = []protocol.LauncherRow{dockerLauncherRow(path)}
	stale := filepath.Join(logDir, "cmd_marker_stale.log")
	if err := os.WriteFile(commandExitMarker(stale), []byte("7"), 0600); err != nil {
		t.Fatal(err)
	}
	result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_marker_stale", AgentID: "agt_one", Generation: 1,
		LauncherID: "ln_docker", CheckoutPath: checkout, Cmd: `true`, TimeoutSeconds: 25})
	if result.Result != "ok" {
		t.Fatalf("start: %+v", result)
	}
	exit := waitCommandExitWithin(t, sink, 40*time.Second)
	if !exit.Killed || !exit.TimedOut || (exit.ExitCode != nil && *exit.ExitCode == 7) {
		t.Fatalf("a stale marker must not end the command: %+v", exit)
	}
	if code, found := readExitMarker(commandExitMarker(stale)); found && code == 7 {
		t.Fatalf("the stale marker survived the run: %d %v", code, found)
	}
	// Malformed: a marker with no code in it, written while this run is going, is not the command's end either.
	gpath, _ := fakeDockerLauncher(t, []string{"forward_env", "run_command"}, "garbage-marker")
	c.Launchers = []protocol.LauncherRow{dockerLauncherRow(gpath)}
	result = c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_marker_garbage", AgentID: "agt_one", Generation: 1,
		LauncherID: "ln_docker", CheckoutPath: checkout, Cmd: `true`, TimeoutSeconds: 25})
	if result.Result != "ok" {
		t.Fatalf("start: %+v", result)
	}
	exit = waitCommandExitWithin(t, sink, 40*time.Second)
	if !exit.Killed || !exit.TimedOut || (exit.ExitCode != nil && *exit.ExitCode == 7) {
		t.Fatalf("a malformed marker must not end the command: %+v", exit)
	}
}

// The launcher's own exit status stands whenever it exits by itself, whatever the marker says: the marker's code is the end only on
// the cut-loose path (the launcher had to be cut loose after its linger window, so it never reports). A launcher that exits 7 after
// the command wrote marker 0 reports 7; a launcher that exits 125 after marker 0 reports 125 (its status stands, it is not turned
// into success); the 126 "rebuild the harness image" refusal with no marker still stands.
func TestDockerCommandLauncherExitStandsOverTheMarker(t *testing.T) {
	c, _, _ := commandTestClient(t)
	sink := make(chan protocol.CommandExit, 3)
	c.commandSink = func(exit protocol.CommandExit) { sink <- exit }
	checkout := canonicalTempDir(t)
	// Exit 7 after marker 0: the launcher's own status stands.
	path, _ := fakeDockerLauncher(t, []string{"forward_env", "run_command"}, "marker-then-exit-7")
	c.Launchers = []protocol.LauncherRow{dockerLauncherRow(path)}
	result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_marker_launcher7", AgentID: "agt_one", Generation: 1,
		LauncherID: "ln_docker", CheckoutPath: checkout, Cmd: `exit 0`, TimeoutSeconds: 60})
	if result.Result != "ok" {
		t.Fatalf("start: %+v", result)
	}
	exit := waitCommandExitWithin(t, sink, 30*time.Second)
	if exit.ExitCode == nil || *exit.ExitCode != 7 {
		t.Fatalf("the launcher's own exit must stand over the marker: %+v", exit)
	}
	if exit.Killed || exit.TimedOut {
		t.Fatalf("an end the launcher reported itself must not be a kill: %+v", exit)
	}
	// Exit 125 after marker 0: the launcher's status stands, the job is not reported success (125 is a docker CLI failure, not a
	// marker-correctable cleanup code).
	gpath, _ := fakeDockerLauncher(t, []string{"forward_env", "run_command"}, "marker-then-exit-125")
	c.Launchers = []protocol.LauncherRow{dockerLauncherRow(gpath)}
	result = c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_marker_launcher125", AgentID: "agt_one", Generation: 1,
		LauncherID: "ln_docker", CheckoutPath: checkout, Cmd: `exit 0`, TimeoutSeconds: 60})
	if result.Result != "ok" {
		t.Fatalf("start: %+v", result)
	}
	exit = waitCommandExitWithin(t, sink, 30*time.Second)
	if exit.ExitCode == nil || *exit.ExitCode != 125 {
		t.Fatalf("a launcher failure after the command finished must stand, not be corrected to the marker: %+v", exit)
	}
	if !exit.Killed && exit.ExitCode != nil && *exit.ExitCode == 0 {
		t.Fatalf("the job must not report success: %+v", exit)
	}
	// Exit 126 with no marker: the old-image refusal rule is unchanged (the job ends failed with the rebuild message).
	opath, _ := fakeDockerLauncher(t, []string{"forward_env", "run_command"}, "old-image")
	c.Launchers = []protocol.LauncherRow{dockerLauncherRow(opath)}
	result = c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_marker_oldimage", AgentID: "agt_one", Generation: 1,
		LauncherID: "ln_docker", CheckoutPath: checkout, Cmd: `true`, TimeoutSeconds: 60})
	if result.Result != "ok" {
		t.Fatalf("start: %+v", result)
	}
	exit = waitCommandExitWithin(t, sink, 30*time.Second)
	if exit.ExitCode != nil || exit.Refused == "" {
		t.Fatalf("the 126 refusal with no marker must stand: %+v", exit)
	}
}

func TestMappedCommandCwdRefusalDoesNotRevealHostPaths(t *testing.T) {
	c, _, _ := commandTestClient(t)
	launcher, _ := fakeDockerLauncher(t, []string{"run_command"}, "run")
	row := dockerLauncherRow(launcher)
	checkout := canonicalTempDir(t)
	visible := "/workspace/task"
	row.PathMaps = []protocol.LauncherPathMap{{Host: checkout, Visible: visible}}
	c.Launchers = []protocol.LauncherRow{row}
	outside := t.TempDir()
	targets := map[string]string{
		"existing": outside,
		"missing":  filepath.Join(outside, "missing"),
	}
	for name, target := range targets {
		if err := os.Symlink(target, filepath.Join(checkout, name)); err != nil {
			t.Fatal(err)
		}
	}
	var refusal string
	for _, name := range []string{"existing", "missing"} {
		result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_private_" + name, AgentID: "agt_one", Generation: 1,
			LauncherID: "ln_docker", CheckoutPath: checkout, Cwd: filepath.Join(visible, name), Cmd: "true", TimeoutSeconds: 60})
		if result.Result != "error" || !strings.Contains(result.Message, visible) || strings.Contains(result.Message, checkout) ||
			strings.Contains(result.Message, outside) || strings.Contains(result.Message, targets[name]) {
			t.Fatalf("mapped %s refusal: %+v", name, result)
		}
		if refusal != "" && result.Message != refusal {
			t.Fatalf("mapped refusals differ: %q and %q", refusal, result.Message)
		}
		refusal = result.Message
	}
	native := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_native_private", AgentID: "agt_one", Generation: 1,
		CheckoutPath: checkout, Cwd: filepath.Join(checkout, "existing"), Cmd: "true", TimeoutSeconds: 60})
	if native.Result != "error" || !strings.Contains(native.Message, checkout) || !strings.Contains(native.Message, outside) {
		t.Fatalf("native refusal lost resolved host detail: %+v", native)
	}
}

// The feature answer is kept per launcher and binary: a second command does not ask again, a replaced launcher is asked anew.
func TestDockerCommandFeatureProbeIsCachedPerBinary(t *testing.T) {
	c, _, _ := commandTestClient(t)
	sink := make(chan protocol.CommandExit, 2)
	c.commandSink = func(exit protocol.CommandExit) { sink <- exit }
	path, dir := fakeDockerLauncher(t, []string{"forward_env", "run_command"}, "run")
	c.Launchers = []protocol.LauncherRow{dockerLauncherRow(path)}
	probes := func() int {
		data, _ := os.ReadFile(filepath.Join(dir, "probes"))
		return strings.Count(string(data), "probe")
	}
	for _, id := range []string{"cmd_first", "cmd_second"} {
		if result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: id, AgentID: "agt_one", Generation: 1, LauncherID: "ln_docker",
			CheckoutPath: canonicalTempDir(t), Cmd: "true", TimeoutSeconds: 60}); result.Result != "ok" {
			t.Fatalf("start %s: %+v", id, result)
		}
		waitCommandExit(t, sink)
	}
	if probes() != 1 {
		t.Fatalf("the launcher was probed %d times for two commands", probes())
	}
	// An update that drops the feature is noticed at once.
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := testenv.WriteExecutable(path, []byte(strings.Replace(string(data), " run_command;", ";", 1)+"\n# updated\n"), 0700); err != nil {
		t.Fatal(err)
	}
	result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_third", AgentID: "agt_one", Generation: 1, LauncherID: "ln_docker",
		CheckoutPath: canonicalTempDir(t), Cmd: "true", TimeoutSeconds: 60})
	if result.Result != "error" || result.Message != ErrCommandDockerUnsupported.Error() || probes() != 2 {
		t.Fatalf("a replaced launcher must be asked again: %+v, %d probes", result, probes())
	}
}

// A container on an image from before command runs makes the launcher refuse with 126 before anything ran: the job ends refused, with
// the rebuild named, and not with an exit code of the person's command.
func TestDockerCommandRefusedByAnOldImageAsksForARebuild(t *testing.T) {
	c, _, _ := commandTestClient(t)
	sink := make(chan protocol.CommandExit, 1)
	c.commandSink = func(exit protocol.CommandExit) { sink <- exit }
	path, _ := fakeDockerLauncher(t, []string{"forward_env", "run_command"}, "old-image")
	c.Launchers = []protocol.LauncherRow{dockerLauncherRow(path)}
	result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_old_image", AgentID: "agt_one", Generation: 1,
		LauncherID: "ln_docker", CheckoutPath: canonicalTempDir(t), Cmd: "exit 3", TimeoutSeconds: 60})
	if result.Result != "ok" {
		t.Fatalf("start: %+v", result)
	}
	exit := waitCommandExit(t, sink)
	if exit.Refused != ErrCommandDockerImageTooOld.Error() || exit.ExitCode != nil {
		t.Fatalf("a refusal by an old image is not the command's exit: %+v", exit)
	}
	if !strings.Contains(exit.Refused, "rebuild the harness image") {
		t.Fatalf("the refusal does not ask for the rebuild: %q", exit.Refused)
	}
}

// A cancel sends the launcher a TERM: 143 is the confirmed stop, 125 says the command may still run in the container.
func TestDockerCommandCancelIsConfirmedOnlyBy143(t *testing.T) {
	for _, tc := range []struct {
		mode        string
		unconfirmed bool
	}{{"run", false}, {"unconfirmed", true}} {
		t.Run(tc.mode, func(t *testing.T) {
			c, j, _ := commandTestClient(t)
			sink := make(chan protocol.CommandExit, 1)
			c.commandSink = func(exit protocol.CommandExit) { sink <- exit }
			path, dir := fakeDockerLauncher(t, []string{"forward_env", "run_command"}, tc.mode)
			c.Launchers = []protocol.LauncherRow{dockerLauncherRow(path)}
			result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_cancel", AgentID: "agt_one", Generation: 1,
				LauncherID: "ln_docker", CheckoutPath: canonicalTempDir(t), Cmd: "sleep 60", TimeoutSeconds: 300})
			if result.Result != "ok" {
				t.Fatalf("start: %+v", result)
			}
			// The launcher traps TERM only once it runs the command (a TERM before that kills it before it started anything).
			deadline := time.Now().Add(20 * time.Second)
			for _, err := os.Stat(filepath.Join(dir, "trapped")); err != nil; _, err = os.Stat(filepath.Join(dir, "trapped")) {
				if time.Now().After(deadline) {
					t.Fatal("the launcher never started the command")
				}
				time.Sleep(20 * time.Millisecond)
			}
			if ack := c.commandCancel("cmd_cancel"); ack.Result != "ok" {
				t.Fatalf("cancel: %+v", ack)
			}
			exit := waitCommandExit(t, sink)
			if !exit.Killed || exit.Unconfirmed != tc.unconfirmed {
				t.Fatalf("exit %+v", exit)
			}
			exits, err := j.PendingCommandExits(t.Context())
			if err != nil || len(exits) != 1 || exits[0].Unconfirmed != tc.unconfirmed {
				t.Fatalf("journaled %+v %v", exits, err)
			}
		})
	}
}

// The launcher's exit is the command's end, even when a host-side process it left behind still holds its output: the end is reported
// within the output grace, with the launcher's exit code.
func TestDockerCommandEndIsNotHeldByALeftoverProcess(t *testing.T) {
	c, _, _ := commandTestClient(t)
	sink := make(chan protocol.CommandExit, 1)
	c.commandSink = func(exit protocol.CommandExit) { sink <- exit }
	path, dir := fakeDockerLauncher(t, []string{"forward_env", "run_command"}, "leftover")
	c.Launchers = []protocol.LauncherRow{dockerLauncherRow(path)}
	t.Cleanup(func() {
		if data, err := os.ReadFile(filepath.Join(dir, "leftover")); err == nil {
			for _, field := range strings.Fields(string(data)) {
				if pid, err := strconv.Atoi(field); err == nil && pid > 0 {
					_ = syscall.Kill(pid, syscall.SIGKILL)
				}
			}
		}
	})
	for _, tc := range []struct {
		job  string
		cmd  string
		code int
	}{{"cmd_leftover_ok", "echo done", 0}, {"cmd_leftover_fail", "exit 5", 5}} {
		started := time.Now()
		if result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: tc.job, AgentID: "agt_one", Generation: 1, LauncherID: "ln_docker",
			CheckoutPath: canonicalTempDir(t), Cmd: tc.cmd, TimeoutSeconds: 300}); result.Result != "ok" {
			t.Fatalf("start: %+v", result)
		}
		exit := waitCommandExit(t, sink)
		if exit.ExitCode == nil || *exit.ExitCode != tc.code || exit.Lost || exit.Killed {
			t.Fatalf("%s: exit %+v", tc.job, exit)
		}
		if elapsed := time.Since(started); elapsed > commandOutputGrace+10*time.Second {
			t.Fatalf("%s: the end took %s", tc.job, elapsed)
		}
	}
}

// A Docker command whose start cannot be journaled is ended through the launcher, before the start is reported failed: the launcher gets the
// TERM that ends the command in the container, not only a host SIGKILL that would leave it running there.
func TestDockerCommandUnjournaledStartIsStoppedThroughTheLauncher(t *testing.T) {
	c, j, _ := commandTestClient(t)
	path, dir := fakeDockerLauncher(t, []string{"forward_env", "run_command"}, "run")
	c.Launchers = []protocol.LauncherRow{dockerLauncherRow(path)}
	checkout := canonicalTempDir(t)
	// The job is journaled already, so the start's own record is refused; the command is running in the "container" by then.
	if _, err := j.RecordCommandStart(t.Context(), CommandStartRecord{JobID: "cmd_unjournaled", AgentID: "agt_one", Generation: 1,
		Cmd: "true", LogPath: filepath.Join(checkout, "other.log")}); err != nil {
		t.Fatal(err)
	}
	c.ProcessStart = func(int) string {
		deadline := time.Now().Add(20 * time.Second)
		for _, err := os.Stat(filepath.Join(dir, "inner")); err != nil && time.Now().Before(deadline); _, err = os.Stat(filepath.Join(dir, "inner")) {
			time.Sleep(20 * time.Millisecond)
		}
		return "start"
	}
	result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_unjournaled", AgentID: "agt_one", Generation: 1,
		LauncherID: "ln_docker", CheckoutPath: checkout, Cmd: "echo $$ > '" + dir + "/inner.tmp'; mv '" + dir + "/inner.tmp' '" + dir +
			"/inner'; exec sleep 60", TimeoutSeconds: 300})
	if result.Result != "error" || !strings.Contains(result.Message, "already journaled") {
		t.Fatalf("start: %+v", result)
	}
	if _, err := os.Stat(filepath.Join(dir, "termed")); err != nil {
		t.Fatal("the launcher was not sent the TERM that ends the command in the container")
	}
	if _, err := os.Stat(filepath.Join(dir, "confirmed")); err != nil {
		t.Fatal("the launcher did not finish ending its command")
	}
	data, err := os.ReadFile(filepath.Join(dir, "inner"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	// Killed, it may stay a zombie for a moment until whoever inherited it reaps it.
	for deadline := time.Now().Add(5 * time.Second); commandProcessAlive(pid) && time.Now().Before(deadline); {
		time.Sleep(20 * time.Millisecond)
	}
	if commandProcessAlive(pid) {
		_ = syscall.Kill(pid, syscall.SIGKILL)
		t.Fatalf("the command in the container still runs (pid %d)", pid)
	}
}

// An agent without a launcher record but on the Docker variant runs its command through that tool's Docker harness, never on the host.
func TestDockerVariantWithoutALauncherRecordUsesItsHarness(t *testing.T) {
	c, _, _ := commandTestClient(t)
	sink := make(chan protocol.CommandExit, 1)
	c.commandSink = func(exit protocol.CommandExit) { sink <- exit }
	path, dir := fakeDockerLauncher(t, []string{"forward_env", "run_command"}, "run")
	spec := protocol.CommandSpec{JobID: "cmd_variant", AgentID: "agt_one", Generation: 1, Tool: "claude", Variant: "docker",
		CheckoutPath: canonicalTempDir(t), Cmd: "exit 4", TimeoutSeconds: 60}
	if result := c.commandStart(t.Context(), spec); result.Result != "error" || !strings.Contains(result.Message, "Docker harness is unavailable") {
		t.Fatalf("an unavailable Docker harness must refuse, not run on the host: %+v", result)
	}
	c.Harnesses = []protocol.HarnessRow{{HarnessSetting: protocol.HarnessSetting{Tool: "claude", Variant: "docker"}, LauncherPath: path, Available: true}}
	if !c.commandInContainer(spec) {
		t.Fatal("a Docker variant's command is not answered aside")
	}
	spec.JobID = "cmd_variant2"
	if result := c.commandStart(t.Context(), spec); result.Result != "ok" {
		t.Fatalf("start: %+v", result)
	}
	exit := waitCommandExit(t, sink)
	if exit.ExitCode == nil || *exit.ExitCode != 4 {
		t.Fatalf("exit %+v", exit)
	}
	if _, err := os.Stat(filepath.Join(dir, "record")); err != nil {
		t.Fatal("the command did not run through the Docker harness")
	}
}

// A Docker command a restarted supervisor adopts and kills has no launcher exit status to read: without the command's marker, the kill is
// unconfirmed.
func TestAdoptedDockerCommandKillIsUnconfirmed(t *testing.T) {
	c, j, _ := commandTestClient(t)
	sink := make(chan protocol.CommandExit, 1)
	c.commandSink = func(exit protocol.CommandExit) { sink <- exit }
	startPredecessorCommand(t, c, j, "cmd_adopted_docker", 3600, time.Now())
	if _, err := j.db.ExecContext(t.Context(), `UPDATE command_start SET container=1 WHERE job_id='cmd_adopted_docker'`); err != nil {
		t.Fatal(err)
	}
	c.reconcileCommands(t.Context())
	if result := c.commandCancel("cmd_adopted_docker"); result.Result != "ok" {
		t.Fatalf("cancel: %+v", result)
	}
	exit := waitCommandExit(t, sink)
	if !exit.Killed || !exit.Unconfirmed {
		t.Fatalf("exit %+v", exit)
	}
}

func canonicalTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// runSilentDockerTurn starts an OpenCode turn through a fake Docker launcher whose harness says nothing for a minute, under a supervisor
// with a short idle limit. The launcher prints the given features; with turn_activity it prints its exec ID on request and its probe
// answers busy for that ID. It returns the probe log and a channel closed when the turn has ended.
func runSilentDockerTurn(t *testing.T, features string) (probeLog string, stderr *syncBuffer, finished <-chan struct{}) {
	t.Helper()
	root := t.TempDir()
	launcher := filepath.Join(root, "opencode-docker")
	probeLog = filepath.Join(root, "probes")
	source := "#!/bin/sh\n" +
		"if [ \"$HARNESS_DOCKER_PRINT_FEATURES\" = 1 ]; then printf '%s\\n' " + features + "; exit 0; fi\n" +
		"if [ -n \"${HARNESS_DOCKER_PROBE+x}\" ]; then\n" +
		"  echo \"$HARNESS_DOCKER_PROBE $HARNESS_DOCKER_SINCE ${AIMEBU_AGENT_KEY-nokey}\" >> '" + probeLog + "'\n" +
		"  [ \"$HARNESS_DOCKER_PROBE\" = ctr1:sess-1 ] || { echo 'Error: no running session for this token.' >&2; exit 1; }\n" +
		"  echo busy; exit 0\n" +
		"fi\n" +
		"[ \"$HARNESS_DOCKER_REPORT_EXEC_ID\" = 1 ] && echo 'HARNESS_DOCKER_EXEC_ID=ctr1:sess-1' >&2\n" +
		"cat > /dev/null\n" +
		"exec sleep 60\n"
	if err := testenv.WriteExecutable(launcher, []byte(source), 0700); err != nil {
		t.Fatal(err)
	}
	checkout := canonicalTempDir(t)
	a := &opencode.Adapter{Command: launcher, Variant: "docker"}
	stderr = &syncBuffer{}
	spec := adapter.TurnSpec{TurnID: "turn-docker-activity", Agent: adapter.AgentSpec{ID: "agt_test", Tool: "opencode", Variant: "docker",
		Model: "ollama-cloud/gemma4:31b"}, CheckoutPath: checkout, Mode: adapter.ModeNormal, NotesJSON: json.RawMessage(`[]`),
		AgentTools: &adapter.AgentToolsAccess{AgentID: "agt_test", ServerURL: "http://127.0.0.1:9897", Key: "aak_test", Command: "/usr/bin/aimebu"},
		StderrSink: stderr}
	turn, err := a.Start(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = turn.Cancel(); _, _ = turn.Wait() })

	ctx := context.Background()
	journal, err := openJournalForTest(ctx, filepath.Join(t.TempDir(), "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := journal.RecordStart(ctx, StartRecord{TurnID: spec.TurnID, AgentID: "agent", Mode: "normal", SpecJSON: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	client := NewClient("machine", "key", "http://127.0.0.1:1", journal, adapter.NewFake())
	client.OnError = func(error) {}
	client.TurnLimits = TurnLimitOverrides{Idle: durationPtr(150 * time.Millisecond), Max: durationPtr(0)}
	client.active["agent"] = spec.TurnID
	client.running["agent"] = turn
	client.turns.Add(1)
	go client.runTurn(ctx, protocol.Delivery{AgentID: "agent", TurnID: spec.TurnID, Mode: adapter.ModeNormal, Agent: spec.Agent}, turn)
	done := make(chan struct{})
	go func() { client.turns.Wait(); close(done) }()
	t.Cleanup(func() { _ = turn.Cancel(); <-done; journal.Close() })
	return probeLog, stderr, done
}

// A silent OpenCode turn in Docker is kept past its idle deadline while its launcher's probe says a tool runs in its session, and the
// launcher is handed back the exec ID it printed; the same turn on a launcher without turn_activity dies as idle, as before.
func TestDockerTurnActivityKeepsASilentTurnAlive(t *testing.T) {
	t.Run("turn_activity", func(t *testing.T) {
		probeLog, stderr, finished := runSilentDockerTurn(t, "forward_env stop_on_signal run_command turn_activity")
		// The proof that the turn stays alive is anchored to the launcher's asks, not to a fixed sleep: each ask is one 150 ms idle
		// cycle, so ten asks mean the turn lived ten cycles past its first deadline, whatever the machine's speed. A turn killed as
		// idle fails at the ask that never came, not after a fixed wait.
		start := time.Now()
		waitProbeAsks(t, probeLog, 10, 15*time.Second, finished, "a Docker turn whose launcher says a tool runs was killed as idle")
		// Asked when the idle deadline fell due, then again at each poll while the answer is busy: every 30 seconds, or every idle
		// limit when that is shorter (150 ms here), never more often.
		if asks, elapsed := probeAsks(t, probeLog), time.Since(start); asks > int(elapsed/(150*time.Millisecond))+2 {
			t.Fatalf("the probe was asked %d times in %v at a 150 ms idle limit", asks, elapsed)
		}
		// Still alive: one bounded moment more, not a fraction of the machine's speed.
		select {
		case <-finished:
			t.Fatal("a Docker turn whose launcher says a tool runs was killed as idle")
		case <-time.After(300 * time.Millisecond):
		}
		data, _ := os.ReadFile(probeLog)
		lines := strings.Split(strings.TrimSpace(string(data)), "\n")
		if len(lines) == 0 || !strings.HasPrefix(lines[0], "ctr1:sess-1 ") || !strings.HasSuffix(lines[0], " nokey") {
			t.Fatalf("the launcher was not handed back the exec ID it printed (and nothing else): %q", data)
		}
		if strings.Contains(stderr.String(), "HARNESS_DOCKER_EXEC_ID") {
			t.Fatalf("the exec ID line reached the agent's output log: %q", stderr.String())
		}
	})
	t.Run("without turn_activity", func(t *testing.T) {
		probeLog, _, finished := runSilentDockerTurn(t, "forward_env stop_on_signal run_command")
		select {
		case <-finished:
		case <-time.After(15 * time.Second):
			t.Fatal("a silent Docker turn without turn_activity was not killed as idle")
		}
		if _, err := os.Stat(probeLog); err == nil {
			t.Fatal("a launcher without turn_activity was probed")
		}
	})
}

// probeAsks counts the activity asks in the launcher's probe log: complete lines only, so a line still being written is never counted.
func probeAsks(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			t.Fatal(err)
		}
		return 0
	}
	return strings.Count(string(data), "\n")
}

// waitProbeAsks polls a probe log until the launcher has been asked n times, and fails when the turn ends first or the limit passes:
// the wait follows the asks, so a turn that dies fails at the ask that never came instead of after a fixed sleep.
func waitProbeAsks(t *testing.T, path string, n int, limit time.Duration, ended <-chan struct{}, endedWhat string) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for {
		if probeAsks(t, path) >= n {
			return
		}
		select {
		case <-ended:
			t.Fatal(endedWhat)
		case <-time.After(5 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			t.Fatalf("the launcher was asked fewer than %d times in %v", n, limit)
		}
	}
}

// syncBuffer is an output log a turn writes to while the test reads it.
type syncBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
