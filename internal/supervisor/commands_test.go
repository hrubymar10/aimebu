package supervisor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
)

func commandTestClient(t *testing.T) (*Client, *Journal, string) {
	t.Helper()
	dir := t.TempDir()
	j, err := openJournalForTest(t.Context(), filepath.Join(dir, "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = j.Close() })
	c := NewClient("mch_test", "key", "http://127.0.0.1:1", j, adapter.NewFake())
	c.OnError = func(error) {}
	return c, j, dir
}

func TestCommandStartErrorsHideHostPathsFromMappedLauncher(t *testing.T) {
	c, _, _ := commandTestClient(t)
	checkout := canonicalTempDir(t)
	visible := "/workspace/task"
	c.Launchers = []protocol.LauncherRow{{LauncherDefinition: protocol.LauncherDefinition{
		ID: "ln_mapped", Tool: "claude", Enabled: true,
		PathMaps: []protocol.LauncherPathMap{{Host: checkout, Visible: visible}},
	}}}
	// The log path keeps the shape the supervisor requires (<checkout>/.aimebu/commands/<name>); the directory at the path itself is what
	// the open refuses, so the mapped view of the error can still be checked.
	logPath := filepath.Join(checkout, ".aimebu", "commands", "log-dir")
	if err := os.MkdirAll(logPath, 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, launcher string
	}{
		{name: "mapped", launcher: "ln_mapped"},
		{name: "native"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_log_" + tc.name,
				AgentID: "agt_one", Generation: 1, LauncherID: tc.launcher, CheckoutPath: checkout,
				Cwd: ".", Cmd: "true", LogPath: logPath, TimeoutSeconds: 60})
			// The open goes through the os.Root walk of .aimebu/commands, so its error names no host path on either side: a mapped agent
			// learns nothing of the checkout, and a native one is told the same way (it knows its own checkout anyway).
			if result.Result != "error" || strings.Contains(result.Message, checkout) ||
				!strings.Contains(result.Message, "the job log could not be opened") {
				t.Fatalf("log-open refusal: %+v", result)
			}
		})
	}

	// This is the error returned by exec.Cmd.Start after a checked native cwd
	// disappears. The view conversion is shared by the actual Start call.
	startErr := fmt.Errorf("the command could not be started: chdir %s: no such file or directory", filepath.Join(checkout, "work"))
	var local error
	c.OnError = func(err error) { local = err }
	if got := c.commandErrorForView(startErr, "the command could not be started", true).Error(); got != "the command could not be started" {
		t.Fatalf("mapped start refusal disclosed a host path: %q", got)
	}
	if local == nil || !strings.Contains(local.Error(), checkout) {
		t.Fatalf("local log lost start failure detail: %v", local)
	}
	if got := c.commandErrorForView(startErr, "the command could not be started", false).Error(); got != startErr.Error() {
		t.Fatalf("native start refusal lost detail: %q", got)
	}
}

func TestIdleExitWaitsForAdoptedCommand(t *testing.T) {
	c, journal, _ := commandTestClient(t)
	if c.hasActiveWork() {
		t.Fatal("idle supervisor reported work")
	}
	if _, err := journal.RecordCommandStart(t.Context(), CommandStartRecord{JobID: "job_adopted", AgentID: "agt_test", Pid: 1, Cmd: "sleep", LogPath: "log"}); err != nil {
		t.Fatal(err)
	}
	if !c.hasActiveWork() {
		t.Fatal("journaled command was ignored")
	}
	if err := journal.RecordCommandExit(t.Context(), protocol.CommandExit{JobID: "job_adopted", Lost: true}); err != nil {
		t.Fatal(err)
	}
	if c.hasActiveWork() {
		t.Fatal("finished command still held the supervisor")
	}
}

func TestIdleDisconnectExit(t *testing.T) {
	c, _, _ := commandTestClient(t)
	c.IdleDisconnectLimit = 30 * time.Millisecond
	c.ReconnectDelay = 5 * time.Millisecond
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := c.Run(ctx); err != nil || ctx.Err() != nil {
		t.Fatalf("idle disconnect exit: err=%v context=%v", err, ctx.Err())
	}
}

func waitCommandExit(t *testing.T, sink chan protocol.CommandExit) protocol.CommandExit {
	t.Helper()
	return waitCommandExitWithin(t, sink, 30*time.Second)
}

// waitCommandExitWithin waits for the command's end for up to limit. A test whose command
// is itself bounded by a timeout passes a limit above it, so the command's own timeout
// report arrives first and the wait never gives up earlier than the command may run.
func waitCommandExitWithin(t *testing.T, sink chan protocol.CommandExit, limit time.Duration) protocol.CommandExit {
	t.Helper()
	select {
	case exit := <-sink:
		return exit
	case <-time.After(limit):
		t.Fatal("the command's end was never reported")
		return protocol.CommandExit{}
	}
}

// waitCommandReleased waits until the runner lets a reported job go: the supervisor holds a job until its end frame was written, so a
// test that read the end from the sink waits out the write before asserting on the runner or starting another command.
func waitCommandReleased(t *testing.T, c *Client, jobID string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for c.runner().has(jobID) {
		if time.Now().After(deadline) {
			t.Fatal("the job was not released after its end was reported")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A long command runs outside the turn, in the agent's checkout: its end carries the exit code, the tail of its output (redacted) and the
// journal holds the evidence.
func TestCommandRunsOutsideATurnAndReportsItsEnd(t *testing.T) {
	c, j, _ := commandTestClient(t)
	sink := make(chan protocol.CommandExit, 1)
	c.commandSink = func(exit protocol.CommandExit) { sink <- exit }
	checkout := t.TempDir()
	result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_test", AgentID: "agt_one", Generation: 1,
		CheckoutPath: checkout, Cmd: "echo 'Bearer aak_secret_value' && echo done && exit 3", TimeoutSeconds: 60})
	if result.Result != "ok" {
		t.Fatalf("start: %+v", result)
	}
	if result.LogPath != filepath.Join(checkout, ".aimebu", "commands", "cmd_test.log") {
		t.Fatalf("log path %q", result.LogPath)
	}
	exit := waitCommandExit(t, sink)
	if exit.ExitCode == nil || *exit.ExitCode != 3 {
		t.Fatalf("exit %+v", exit)
	}
	if exit.Killed || exit.TimedOut || exit.Lost {
		t.Fatalf("a clean exit is none of those: %+v", exit)
	}
	if strings.Contains(exit.Tail, "aak_secret_value") || !strings.Contains(exit.Tail, "Bearer [redacted]") {
		t.Fatalf("the tail is not redacted: %q", exit.Tail)
	}
	if !strings.Contains(exit.Tail, "done") {
		t.Fatalf("the tail lost the output: %q", exit.Tail)
	}
	data, err := os.ReadFile(result.LogPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "aak_secret_value") {
		t.Fatalf("the log kept the secret: %q", data)
	}
	if _, err := os.Stat(commandExitMarker(result.LogPath)); err != nil {
		t.Fatalf("no exit marker was written: %v", err)
	}
	open, err := j.OpenCommands(t.Context())
	if err != nil || len(open) != 0 {
		t.Fatalf("the journal still lists the command as open: %v %v", open, err)
	}
	exits, err := j.PendingCommandExits(t.Context())
	if err != nil || len(exits) != 1 || exits[0].JobID != "cmd_test" {
		t.Fatalf("pending exits %v %v", exits, err)
	}
}

// A command that never ends is killed at its timeout, and says so.
func TestCommandTimeoutKillsTheProcess(t *testing.T) {
	c, _, _ := commandTestClient(t)
	sink := make(chan protocol.CommandExit, 1)
	c.commandSink = func(exit protocol.CommandExit) { sink <- exit }
	result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_sleep", AgentID: "agt_one", Generation: 1,
		CheckoutPath: t.TempDir(), Cmd: "sleep 60", TimeoutSeconds: 1})
	if result.Result != "ok" {
		t.Fatalf("start: %+v", result)
	}
	exit := waitCommandExit(t, sink)
	if !exit.TimedOut || !exit.Killed {
		t.Fatalf("a timed-out command is a kill: %+v", exit)
	}
}

// A cancel ends the process group and reports the end as killed.
func TestCommandCancelKillsTheProcessGroup(t *testing.T) {
	c, _, _ := commandTestClient(t)
	sink := make(chan protocol.CommandExit, 1)
	c.commandSink = func(exit protocol.CommandExit) { sink <- exit }
	result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_cancel", AgentID: "agt_one", Generation: 1,
		CheckoutPath: t.TempDir(), Cmd: "sleep 60", TimeoutSeconds: 300})
	if result.Result != "ok" {
		t.Fatalf("start: %+v", result)
	}
	ack := c.commandCancel("cmd_cancel")
	if ack.Result != "ok" {
		t.Fatalf("cancel: %+v", ack)
	}
	exit := waitCommandExit(t, sink)
	if !exit.Killed || exit.TimedOut {
		t.Fatalf("a cancel is not a timeout: %+v", exit)
	}
	waitCommandReleased(t, c, "cmd_cancel")
	if c.commands.has("cmd_cancel") {
		t.Fatal("the job is still held as running")
	}
}

// Output beyond the log's cap is dropped with a marker, and the tail the note carries is bounded.
func TestCommandLogCapsHugeOutput(t *testing.T) {
	c, _, _ := commandTestClient(t)
	sink := make(chan protocol.CommandExit, 1)
	c.commandSink = func(exit protocol.CommandExit) { sink <- exit }
	result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_huge", AgentID: "agt_one", Generation: 1,
		CheckoutPath: t.TempDir(), Cmd: "head -c 12000000 /dev/zero | tr '\\0' 'x'", TimeoutSeconds: 120})
	if result.Result != "ok" {
		t.Fatalf("start: %+v", result)
	}
	exit := waitCommandExit(t, sink)
	if !exit.TailTruncated {
		t.Fatalf("the output was not marked truncated: %+v", exit)
	}
	if len(exit.Tail) > commandTailBytes {
		t.Fatalf("the tail is %d bytes", len(exit.Tail))
	}
	info, err := os.Stat(result.LogPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() > commandLogMaxBytes {
		t.Fatalf("the log is %d bytes", info.Size())
	}
}

// A job of a dead predecessor is reconciled at startup: the exit marker says how it ended, and one with no marker and no process is lost.
func TestAdoptedCommandIsReconciledFromItsExitMarker(t *testing.T) {
	c, j, _ := commandTestClient(t)
	sink := make(chan protocol.CommandExit, 2)
	c.commandSink = func(exit protocol.CommandExit) { sink <- exit }
	checkout := t.TempDir()
	logPath := filepath.Join(checkout, ".aimebu", "commands", "cmd_old.log")
	if err := os.MkdirAll(filepath.Dir(logPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logPath, []byte("ran\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(commandExitMarker(logPath), []byte("7\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := j.RecordCommandStart(t.Context(), CommandStartRecord{JobID: "cmd_old", AgentID: "agt_one", Generation: 1,
		Pid: 999999, LogPath: logPath}); err != nil {
		t.Fatal(err)
	}
	lostLog := filepath.Join(checkout, ".aimebu", "commands", "cmd_lost.log")
	if err := os.WriteFile(lostLog, []byte("nothing\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := j.RecordCommandStart(t.Context(), CommandStartRecord{JobID: "cmd_lost", AgentID: "agt_one", Generation: 1,
		Pid: 999998, LogPath: lostLog}); err != nil {
		t.Fatal(err)
	}
	c.reconcileCommands(t.Context())
	first := waitCommandExit(t, sink)
	second := waitCommandExit(t, sink)
	exits := map[string]protocol.CommandExit{first.JobID: first, second.JobID: second}
	if code := exits["cmd_old"]; code.ExitCode == nil || *code.ExitCode != 7 || code.Lost {
		t.Fatalf("the marker's exit code was not reported: %+v", code)
	}
	if lost := exits["cmd_lost"]; !lost.Lost || lost.ExitCode == nil || *lost.ExitCode != -1 || lost.Reason != protocol.CommandEndLostInSwap {
		t.Fatalf("a job with no marker and no process is lost in the swap (exit -1): %+v", lost)
	}
	if open, err := j.OpenCommands(t.Context()); err != nil || len(open) != 0 {
		t.Fatalf("the journal still lists them as open: %v %v", open, err)
	}
}

// startPredecessorCommand stands in for a command a dead predecessor started: a live process group this supervisor did not start, and its
// journal record.
func startPredecessorCommand(t *testing.T, c *Client, j *Journal, jobID string, timeoutSeconds int, startedAt time.Time) int {
	t.Helper()
	logPath := filepath.Join(t.TempDir(), ".aimebu", "commands", jobID+".log")
	if err := os.MkdirAll(filepath.Dir(logPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logPath, []byte("still running\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sleep", "60")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	reaped := make(chan struct{})
	go func() { _ = cmd.Wait(); close(reaped) }() // the test reaps its own child, as init would reap a predecessor's
	t.Cleanup(func() { _ = syscall.Kill(-pid, syscall.SIGKILL); <-reaped })
	if _, err := j.RecordCommandStart(t.Context(), CommandStartRecord{JobID: jobID, AgentID: "agt_one", Generation: 1, Pid: pid,
		PidStart: c.identityOf(pid), Cmd: "sleep 60", LogPath: logPath, StartedAt: startedAt.UTC().Format(commandTimeLayout),
		TimeoutSeconds: timeoutSeconds}); err != nil {
		t.Fatal(err)
	}
	return pid
}

// A command adopted after a restart is held like one this supervisor started: a cancel, a stop of its agent and its timeout all reach it,
// and its end says it was killed.
func TestAdoptedCommandIsReachedByCancelStopAndTimeout(t *testing.T) {
	for _, how := range []string{"cancel", "stop", "timeout"} {
		t.Run(how, func(t *testing.T) {
			c, j, _ := commandTestClient(t)
			sink := make(chan protocol.CommandExit, 4)
			c.commandSink = func(exit protocol.CommandExit) { sink <- exit }
			started := time.Now()
			if how == "timeout" {
				started = started.Add(-2 * time.Hour) // its hour ran out while no supervisor watched it
			}
			pid := startPredecessorCommand(t, c, j, "cmd_adopted", 3600, started)
			c.reconcileCommands(t.Context())
			if !c.runner().has("cmd_adopted") {
				t.Fatal("the adopted command is not held")
			}
			switch how {
			case "cancel":
				if result := c.commandCancel("cmd_adopted"); result.Result != "ok" {
					t.Fatalf("cancel: %+v", result)
				}
			case "stop":
				c.killAgentCommands("agt_one")
			}
			exit := waitCommandExit(t, sink)
			if exit.JobID != "cmd_adopted" || !exit.Killed || exit.Lost || exit.TimedOut != (how == "timeout") {
				t.Fatalf("exit %+v", exit)
			}
			if commandProcessAlive(pid) {
				t.Fatal("the adopted process is still running")
			}
			waitCommandReleased(t, c, "cmd_adopted")
			if c.runner().has("cmd_adopted") {
				t.Fatal("the job is still held")
			}
		})
	}
}

// A journaled pid that now belongs to another process (its start time differs) is not the command: it is reported lost and never
// signalled.
func TestAdoptedCommandWithAReusedPidIsLost(t *testing.T) {
	c, j, _ := commandTestClient(t)
	sink := make(chan protocol.CommandExit, 2)
	c.commandSink = func(exit protocol.CommandExit) { sink <- exit }
	logPath := filepath.Join(t.TempDir(), "cmd_reused.log")
	if err := os.WriteFile(logPath, nil, 0600); err != nil {
		t.Fatal(err)
	}
	// This test's own pid is alive, but it was not started at the journaled time.
	if _, err := j.RecordCommandStart(t.Context(), CommandStartRecord{JobID: "cmd_reused", AgentID: "agt_one", Generation: 1,
		Pid: os.Getpid(), PidStart: "Thu Jan  1 00:00:00 1970", LogPath: logPath, TimeoutSeconds: 60}); err != nil {
		t.Fatal(err)
	}
	c.reconcileCommands(t.Context())
	exit := waitCommandExit(t, sink)
	if exit.JobID != "cmd_reused" || !exit.Lost || exit.Killed || exit.ExitCode == nil || *exit.ExitCode != -1 ||
		exit.Reason != protocol.CommandEndLostInSwap {
		t.Fatalf("exit %+v", exit)
	}
	waitCommandReleased(t, c, "cmd_reused")
	if c.runner().has("cmd_reused") {
		t.Fatal("the job is still held")
	}
}

// A cancel that lands while a job's end is being written finds the job still held: it is answered ok and signals nothing — the process
// was already reaped, so its pid may belong to another process by now — and the job is let go once the write returned. On a supervisor
// that released the job before reporting (the old order) the same cancel answers not_running, the server closes the job as an inferred
// lost, and the real end that follows is dropped.
func TestCancelDuringTheEndReportIsAnsweredOkAndSignalsNothing(t *testing.T) {
	c, j, _ := commandTestClient(t)
	checkout := t.TempDir()
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	c.commandSink = func(exit protocol.CommandExit) {
		entered <- struct{}{}
		<-release
	}
	// The command forks a child that outlives it and stays in the process group: a kill of the group would kill it, so a live child
	// after the cancel proves the reaped group was not signalled.
	script := fmt.Sprintf("sleep 300 & echo $! > %s; sleep 0.2", filepath.Join(checkout, "group_child.pid"))
	result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_gap", AgentID: "agt_one", Generation: 1,
		CheckoutPath: checkout, Cmd: script, TimeoutSeconds: 300})
	if result.Result != "ok" {
		t.Fatalf("start: %+v", result)
	}
	<-entered
	// The hold itself is not asserted here: on a supervisor that released the job before reporting (the old order) this same sequence
	// reaches the cancel, so the red is the cancel's answer, not an internal flag.
	child := waitGroupChildPid(t, checkout)
	if !commandProcessAlive(child) {
		t.Fatal("the group child died before the cancel")
	}
	if ack := c.commandCancel("cmd_gap"); ack.Result != "ok" {
		t.Fatalf("a cancel during the end report must be answered ok: %+v", ack)
	}
	// A wrong kill would take the group down within the grace of a signal delivery: the child staying alive for the whole bounded
	// window is the proof that nothing was signalled.
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if !commandProcessAlive(child) {
			t.Fatal("the cancel signalled the reaped job's process group")
		}
		time.Sleep(20 * time.Millisecond)
	}
	unblock()
	waitCommandReleased(t, c, "cmd_gap")
	if ended, err := j.HasCommandExit(t.Context(), "cmd_gap"); err != nil || !ended {
		t.Fatalf("the end must stay journaled: ended=%v err=%v", ended, err)
	}
}

// The hold a cancel waits on is the end frame's write, not the journal: while the write is still in progress the cancel does not answer
// at all — on the old order it answered at once and the server read a still-running row — and once the write returned, the answer goes
// out. The red is the early answer, not the ok.
func TestCancelDuringTheEndReportWaitsForTheEndWrite(t *testing.T) {
	c, _, _ := commandTestClient(t)
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	c.commandSink = func(exit protocol.CommandExit) {
		entered <- struct{}{}
		<-release
	}
	result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_wait", AgentID: "agt_one", Generation: 1,
		CheckoutPath: t.TempDir(), Cmd: "sleep 0.2", TimeoutSeconds: 300})
	if result.Result != "ok" {
		t.Fatalf("start: %+v", result)
	}
	<-entered
	ackCh := make(chan protocol.Frame, 1)
	go func() { ackCh <- c.commandCancel("cmd_wait") }()
	// The end frame's write is still blocked: a cancel that answers here reads a row the end has not landed in yet.
	select {
	case ack := <-ackCh:
		t.Fatalf("the cancel answered while the end frame was still being written: %+v", ack)
	case <-time.After(300 * time.Millisecond):
	}
	unblock()
	select {
	case ack := <-ackCh:
		if ack.Result != "ok" {
			t.Fatalf("the cancel must still be answered ok once the write returned: %+v", ack)
		}
	case <-time.After(commandEndWriteWait + 5*time.Second):
		t.Fatal("the cancel never answered after the end frame's write returned")
	}
	waitCommandReleased(t, c, "cmd_wait")
}

// waitGroupChildPid reads the pid the command's script wrote for its surviving child, waiting until the file has it.
func waitGroupChildPid(t *testing.T, checkout string) int {
	t.Helper()
	path := filepath.Join(checkout, "group_child.pid")
	deadline := time.Now().Add(10 * time.Second)
	for {
		if data, err := os.ReadFile(path); err == nil && len(data) > 0 {
			pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
			if err != nil {
				t.Fatalf("group child pid %q: %v", data, err)
			}
			return pid
		}
		if time.Now().After(deadline) {
			t.Fatal("the command never wrote its group child's pid")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// The bounded wait has a timeout branch: when the end frame's write never returns within it (a stalled write), the cancel still
// answers ok after the wait instead of hanging, and the end is not dropped — the write, however late, still lands and releases the
// job, and the row the server holds stays an inferred one the real end replaces (store's
// TestAgentStopCancelOfAQueuedJobGivesWayToTheRealEndInPlace, server's TestInferredLostGivesWayToTheRealEndInPlace). The red here is
// a hang: the answer must arrive while the write is still blocked.
func TestCancelDuringAStalledEndWriteStillAnswersAndKeepsTheEnd(t *testing.T) {
	c, j, _ := commandTestClient(t)
	c.endWriteWaitOverride = 400 * time.Millisecond
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	c.commandSink = func(exit protocol.CommandExit) {
		entered <- struct{}{}
		<-release // the end frame's write never returns on its own
	}
	result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_stalled", AgentID: "agt_one", Generation: 1,
		CheckoutPath: t.TempDir(), Cmd: "sleep 0.2", TimeoutSeconds: 300})
	if result.Result != "ok" {
		t.Fatalf("start: %+v", result)
	}
	<-entered
	ackCh := make(chan protocol.Frame, 1)
	go func() { ackCh <- c.commandCancel("cmd_stalled") }()
	// The cancel waits first: an answer this early would be the unbounded read, not the timeout branch.
	select {
	case ack := <-ackCh:
		t.Fatalf("the cancel answered before its wait ran: %+v", ack)
	case <-time.After(200 * time.Millisecond):
	}
	// The write stays blocked past the wait: the answer must still go out (no hang).
	select {
	case ack := <-ackCh:
		if ack.Result != "ok" {
			t.Fatalf("the cancel must still be answered ok after the wait ran out: %+v", ack)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the cancel hung behind the stalled end frame's write")
	}
	// The end is not dropped: the write, released late, still lands, the end stays journaled, and the job is let go.
	unblock()
	waitCommandReleased(t, c, "cmd_stalled")
	if ended, err := j.HasCommandExit(t.Context(), "cmd_stalled"); err != nil || !ended {
		t.Fatalf("the end must stay journaled after the stalled write returned: ended=%v err=%v", ended, err)
	}
}

// The adopted path holds its job the same way: a cancel that lands while finishAdoptedCommand writes the end is answered ok (the
// journal already has the end or is about to), before the adopted pid's ownership check, and signals nothing.
func TestCancelDuringAnAdoptedEndReportIsAnsweredOk(t *testing.T) {
	c, _, _ := commandTestClient(t)
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	c.commandSink = func(exit protocol.CommandExit) {
		entered <- struct{}{}
		<-release
	}
	// A live pid whose journaled start time is wrong: the adopted pid's own guard (markNotOurs) would refuse the kill, and the
	// ending claim must answer the cancel before that check is even reached.
	pid := startLivingForeignProcess(t)
	job := &commandJob{spec: protocol.CommandSpec{JobID: "cmd_gap_adopted", AgentID: "agt_one", Generation: 1, TimeoutSeconds: 300},
		pid: pid, pidStart: "Thu Jan  1 00:00:00 1970", logPath: filepath.Join(t.TempDir(), "cmd_gap_adopted.log"), adopted: true}
	job.started = time.Now()
	if !c.runner().putNew("cmd_gap_adopted", job) {
		t.Fatal("the adopted job was not held")
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.finishAdoptedCommand(t.Context(), job, protocol.CommandExit{JobID: "cmd_gap_adopted", AgentID: "agt_one", Generation: 1, Lost: true})
	}()
	<-entered
	if ack := c.commandCancel("cmd_gap_adopted"); ack.Result != "ok" {
		t.Fatalf("a cancel during an adopted end report must be answered ok: %+v", ack)
	}
	unblock()
	<-done
	waitCommandReleased(t, c, "cmd_gap_adopted")
}

// startLivingForeignProcess starts a process this supervisor did not start and leaves its reaping to the test: a stand-in pid for an
// adopted command whose process now belongs to someone else.
func startLivingForeignProcess(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("sleep", "300")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() })
	return cmd.Process.Pid
}

// Reconciling runs with every connection: a command this supervisor runs itself is not adopted a second time, and its end is reported once,
// with how it ended.
func TestReconcileLeavesTheSupervisorsOwnCommandsAlone(t *testing.T) {
	c, _, _ := commandTestClient(t)
	sink := make(chan protocol.CommandExit, 4)
	c.commandSink = func(exit protocol.CommandExit) { sink <- exit }
	result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_own", AgentID: "agt_one", Generation: 1,
		CheckoutPath: t.TempDir(), Cmd: "sleep 60", TimeoutSeconds: 300})
	if result.Result != "ok" {
		t.Fatalf("start: %+v", result)
	}
	own := c.runner().get("cmd_own")
	c.reconcileCommands(t.Context())
	c.reconcileCommands(t.Context())
	if c.runner().get("cmd_own") != own || own.adopted {
		t.Fatal("the supervisor's own command was adopted")
	}
	if ack := c.commandCancel("cmd_own"); ack.Result != "ok" {
		t.Fatalf("cancel: %+v", ack)
	}
	exit := waitCommandExit(t, sink)
	if !exit.Killed {
		t.Fatalf("exit %+v", exit)
	}
	select {
	case again := <-sink:
		t.Fatalf("the end was reported twice: %+v", again)
	case <-time.After(commandWaitPoll + time.Second):
	}
}

// A cwd may not leave the checkout, however it is spelled.
func TestCommandCwdMayNotLeaveTheCheckout(t *testing.T) {
	c, _, _ := commandTestClient(t)
	checkout := t.TempDir()
	for i, cwd := range []string{"..", "./..", "a/../..", "../x", "/tmp"} {
		result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_cwd" + strconv.Itoa(i), AgentID: "agt_one", Generation: 1,
			CheckoutPath: checkout, Cmd: "true", Cwd: cwd, TimeoutSeconds: 60})
		if result.Result != "error" || !strings.Contains(result.Message, "cwd") {
			t.Fatalf("cwd %q: %+v", cwd, result)
		}
	}
	sink := make(chan protocol.CommandExit, 1)
	c.commandSink = func(exit protocol.CommandExit) { sink <- exit }
	result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_cwd_ok", AgentID: "agt_one", Generation: 1,
		CheckoutPath: checkout, Cmd: "true", Cwd: "./sub/..", TimeoutSeconds: 60})
	if result.Result != "ok" || result.VisibleCwd != checkout {
		t.Fatalf("a cwd inside the checkout: %+v", result)
	}
	waitCommandExit(t, sink)
	result = c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_cwd_absolute", AgentID: "agt_one", Generation: 1,
		CheckoutPath: checkout, Cmd: "true", Cwd: checkout, TimeoutSeconds: 60})
	if result.Result != "ok" || result.VisibleCwd != checkout {
		t.Fatalf("the absolute checkout cwd: %+v", result)
	}
	waitCommandExit(t, sink)
}

func TestResolveCommandCwdInNativeAndMappedViews(t *testing.T) {
	base := t.TempDir()
	base, err := filepath.EvalSymlinks(base)
	if err != nil {
		t.Fatal(err)
	}
	project := filepath.Join(base, "project")
	checkout := filepath.Join(project, "task")
	if err := os.MkdirAll(filepath.Join(checkout, "sub"), 0700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(base, "alias")
	if err := os.Symlink(checkout, alias); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(".", filepath.Join(checkout, "root_alias")); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(base, "outside")
	if err := os.Mkdir(outside, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(checkout, "escape")); err != nil {
		t.Fatal(err)
	}
	resolvedRoot, err := filepath.EvalSymlinks(checkout)
	if err != nil {
		t.Fatal(err)
	}
	definition := protocol.LauncherDefinition{PathMaps: []protocol.LauncherPathMap{{Host: project, Visible: "/workspace/project"}}}
	mappedProject, err := launcherCheckout(definition, project)
	if err != nil {
		t.Fatal(err)
	}
	mappedTask, err := launcherCheckout(definition, checkout)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, root, visible, cwd, want string
		refuse                         bool
	}{
		{"native project checkout", project, project, project, ".", false},
		{"native task worktree", checkout, checkout, checkout, ".", false},
		{"native subdir", checkout, checkout, filepath.Join(checkout, "sub"), "sub", false},
		{"native alias", checkout, checkout, alias, ".", false},
		{"native alias inside", checkout, checkout, filepath.Join(checkout, "root_alias"), ".", false},
		{"native escape", checkout, checkout, filepath.Join(checkout, "escape"), "", true},
		{"native dot escape", checkout, checkout, "../outside", "", true},
		{"native missing", checkout, checkout, filepath.Join(checkout, "missing"), "", true},
		{"mapped project checkout", project, mappedProject, mappedProject, ".", false},
		{"mapped task worktree", checkout, mappedTask, mappedTask, ".", false},
		{"mapped root alias", checkout, mappedTask, filepath.Join(mappedTask, "root_alias"), ".", false},
		{"mapped subdir", checkout, mappedTask, filepath.Join(mappedTask, "sub"), "sub", false},
		{"mapped escape", checkout, mappedTask, filepath.Join(mappedTask, "escape"), "", true},
		{"mapped dot escape", checkout, mappedTask, filepath.Join(mappedTask, "../other"), "", true},
		{"mapped missing", checkout, mappedTask, filepath.Join(mappedTask, "missing"), "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveCommandCwd(tc.root, tc.visible, tc.cwd)
			if tc.refuse {
				if err == nil || !strings.Contains(err.Error(), resolvedRoot) {
					t.Fatalf("got %q, %v; want refusal naming root", got, err)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("got %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

// A directory symlink in the checkout that points outside it does not carry a native command out: containment is checked on the resolved
// path, and the command starts in the directory that was checked. A symlink that stays inside is fine.
func TestCommandCwdSymlinkMayNotLeaveTheCheckout(t *testing.T) {
	c, _, _ := commandTestClient(t)
	checkout, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(checkout, "out")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(checkout, "real"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real", filepath.Join(checkout, "in")); err != nil {
		t.Fatal(err)
	}
	for i, cwd := range []string{"out", "out/.", "in/../out"} {
		result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_link" + strconv.Itoa(i), AgentID: "agt_one", Generation: 1,
			CheckoutPath: checkout, Cmd: "true", Cwd: cwd, TimeoutSeconds: 60})
		if result.Result != "error" || !strings.Contains(result.Message, "cwd") {
			t.Fatalf("cwd %q through a symlink to outside: %+v", cwd, result)
		}
	}
	sink := make(chan protocol.CommandExit, 1)
	c.commandSink = func(exit protocol.CommandExit) { sink <- exit }
	result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_link_ok", AgentID: "agt_one", Generation: 1,
		CheckoutPath: checkout, Cmd: "pwd -P > where", Cwd: "in", TimeoutSeconds: 60})
	if result.Result != "ok" {
		t.Fatalf("a symlink that stays inside the checkout: %+v", result)
	}
	waitCommandExit(t, sink)
	want, _ := filepath.EvalSymlinks(filepath.Join(checkout, "real"))
	if got, err := os.ReadFile(filepath.Join(checkout, "real", "where")); err != nil || strings.TrimSpace(string(got)) != want {
		t.Fatalf("the command ran in %q (%v), want %q", got, err, want)
	}
}

func TestCommandCwdSwapBeforeStartIsRefused(t *testing.T) {
	c, _, _ := commandTestClient(t)
	checkout, outside := t.TempDir(), t.TempDir()
	work := filepath.Join(checkout, "work")
	if err := os.Mkdir(work, 0755); err != nil {
		t.Fatal(err)
	}
	c.commandBeforeStart = func() {
		if err := os.Rename(work, filepath.Join(checkout, "held")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, work); err != nil {
			t.Fatal(err)
		}
		// The former pathname-only start follows the replacement symlink.
		old := exec.Command("sh", "-c", "pwd -P > old_escape")
		old.Dir = work
		if err := old.Run(); err != nil {
			t.Fatal(err)
		}
	}
	result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_swap", AgentID: "agt_one", Generation: 1,
		CheckoutPath: checkout, Cmd: "pwd -P > new_escape", Cwd: "work", TimeoutSeconds: 60})
	if result.Result != "error" || !strings.Contains(result.Message, "cwd") {
		t.Fatalf("swapped cwd was accepted: %+v", result)
	}
	if _, err := os.Stat(filepath.Join(outside, "old_escape")); err != nil {
		t.Fatalf("the previous pathname start did not escape: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outside, "new_escape")); !os.IsNotExist(err) {
		t.Fatalf("the new command ran outside: %v", err)
	}
}

// A supervisor that is being replaced does not wait for a long command: its exit ends the command and reports the end with exit code -1
// and the reason supervisor_replaced (journaled, so a replacement replays it if this connection is gone), which wakes the agent.
func TestReplacedSupervisorEndsItsCommandsAsSupervisorReplaced(t *testing.T) {
	c, j, _ := commandTestClient(t)
	sink := make(chan protocol.CommandExit, 1)
	c.commandSink = func(exit protocol.CommandExit) { sink <- exit }
	result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_gate", AgentID: "agt_one", Generation: 1,
		CheckoutPath: t.TempDir(), Cmd: "sleep 600", TimeoutSeconds: 7200})
	if result.Result != "ok" {
		t.Fatalf("start: %+v", result)
	}
	c.MarkRestartInterruption()
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	began := time.Now()
	if err := c.StopAcceptingAndDrain(ctx); err != nil {
		t.Fatalf("drain: %v", err)
	}
	if waited := time.Since(began); waited > 20*time.Second {
		t.Fatalf("the exit waited %s for the command", waited)
	}
	exit := waitCommandExit(t, sink)
	if exit.JobID != "cmd_gate" || exit.ExitCode == nil || *exit.ExitCode != -1 || exit.Reason != protocol.CommandEndSupervisorReplaced ||
		!exit.Killed || exit.TimedOut || exit.Lost {
		t.Fatalf("exit %+v", exit)
	}
	if c.hasActiveWork() {
		t.Fatal("the command still holds the supervisor")
	}
	exits, err := j.PendingCommandExits(t.Context())
	if err != nil || len(exits) != 1 || exits[0].Reason != protocol.CommandEndSupervisorReplaced || exits[0].ExitCode == nil || *exits[0].ExitCode != -1 {
		t.Fatalf("journaled exits %+v %v", exits, err)
	}
}

// A command adopted from a dead predecessor is not this process's to end when it is replaced in turn: it is left running, still open in
// the journal, for the next supervisor to adopt.
func TestReplacedSupervisorLeavesAnAdoptedCommandRunning(t *testing.T) {
	c, j, _ := commandTestClient(t)
	sink := make(chan protocol.CommandExit, 1)
	c.commandSink = func(exit protocol.CommandExit) { sink <- exit }
	pid := startPredecessorCommand(t, c, j, "cmd_adopted", 3600, time.Now())
	c.reconcileCommands(t.Context())
	c.MarkRestartInterruption()
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	if err := c.StopAcceptingAndDrain(ctx); err != nil {
		t.Fatalf("drain: %v", err)
	}
	select {
	case exit := <-sink:
		t.Fatalf("a command left to the replacement was reported: %+v", exit)
	case <-time.After(3 * commandWaitPoll):
	}
	if !commandProcessAlive(pid) {
		t.Fatal("the adopted process was ended")
	}
	if open, err := j.OpenCommands(t.Context()); err != nil || len(open) != 1 {
		t.Fatalf("the command is not open in the journal: %v %v", open, err)
	}
}

// A descendant that left the command's process group (a daemon that called setsid) survives the replace kill but still holds the
// command's output pipe: the drain must not wait for what only it still writes. The end is the main process's own exit, reported once
// the supervisor stops reading the survivor's output, so a supervisor being replaced is never held by a process it cannot reach.
func TestReplacedSupervisorDrainDoesNotWaitForAGroupEscapedOutputHolder(t *testing.T) {
	c, j, _ := commandTestClient(t)
	sink := make(chan protocol.CommandExit, 1)
	c.commandSink = func(exit protocol.CommandExit) { sink <- exit }
	checkout := t.TempDir()
	pidFile := filepath.Join(checkout, "holder.pid")
	result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_escape", AgentID: "agt_one", Generation: 1,
		CheckoutPath: checkout,
		Cmd:          fmt.Sprintf("%s command-hold %q & sleep 1; echo foreground-done", os.Args[0], pidFile), TimeoutSeconds: 7200})
	if result.Result != "ok" {
		t.Fatalf("start: %+v", result)
	}
	holder := 0
	for deadline := time.Now().Add(10 * time.Second); holder == 0 && time.Now().Before(deadline); {
		if data, err := os.ReadFile(pidFile); err == nil {
			holder, _ = strconv.Atoi(strings.TrimSpace(string(data)))
		}
		time.Sleep(50 * time.Millisecond)
	}
	if holder == 0 {
		t.Fatal("the output holder did not record its pid")
	}
	t.Cleanup(func() {
		_ = syscall.Kill(holder, syscall.SIGKILL)
		for i := 0; i < 50 && commandProcessAlive(holder); i++ {
			time.Sleep(100 * time.Millisecond)
		}
	})
	c.MarkRestartInterruption()
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	began := time.Now()
	if err := c.StopAcceptingAndDrain(ctx); err != nil {
		t.Fatalf("drain: %v", err)
	}
	if waited := time.Since(began); waited > 20*time.Second {
		t.Fatalf("the exit waited %s for the command", waited)
	}
	exit := waitCommandExit(t, sink)
	if exit.JobID != "cmd_escape" || exit.ExitCode == nil || *exit.ExitCode != -1 || exit.Reason != protocol.CommandEndSupervisorReplaced ||
		!exit.Killed || exit.TimedOut || exit.Lost {
		t.Fatalf("exit %+v", exit)
	}
	if c.hasActiveWork() {
		t.Fatal("the command still holds the supervisor")
	}
	exits, err := j.PendingCommandExits(t.Context())
	if err != nil || len(exits) != 1 || exits[0].Reason != protocol.CommandEndSupervisorReplaced || exits[0].ExitCode == nil || *exits[0].ExitCode != -1 {
		t.Fatalf("journaled exits %+v %v", exits, err)
	}
}

// detachableClient is a supervisor whose long commands write their own log through this test binary (TestMain runs it as
// `command-log`), as the aimebu binary does for a real supervisor.
func detachableClient(t *testing.T, journalPath string) (*Client, *Journal, chan protocol.CommandExit) {
	t.Helper()
	j, err := openJournalForTest(t.Context(), journalPath)
	if err != nil {
		t.Fatal(err)
	}
	c := NewClient("mch_test", "key", "http://127.0.0.1:1", j, adapter.NewFake())
	c.OnError = func(error) {}
	c.CommandLogger = func() (string, error) { return filepath.Abs(os.Args[0]) }
	sink := make(chan protocol.CommandExit, 4)
	c.commandSink = func(exit protocol.CommandExit) { sink <- exit }
	return c, j, sink
}

// A command run in its own session, with its own log writer, still reports its end, the redacted tail and the log to the supervisor that
// started it.
func TestDetachableCommandReportsItsEnd(t *testing.T) {
	c, j, sink := detachableClient(t, filepath.Join(t.TempDir(), "journal.sqlite"))
	defer j.Close()
	result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_own", AgentID: "agt_one", Generation: 1,
		CheckoutPath: t.TempDir(), Cmd: "echo 'Bearer aak_secret_value'; echo done; exit 3", TimeoutSeconds: 60})
	if result.Result != "ok" {
		t.Fatalf("start: %+v", result)
	}
	exit := waitCommandExit(t, sink)
	if exit.ExitCode == nil || *exit.ExitCode != 3 || exit.Killed || exit.Lost || !strings.Contains(exit.Tail, "done") {
		t.Fatalf("exit %+v", exit)
	}
	data, err := os.ReadFile(result.LogPath)
	if err != nil || strings.Contains(string(data), "aak_secret_value") || !strings.Contains(string(data), "Bearer [redacted]") {
		t.Fatalf("log %q %v", data, err)
	}
	if code, ok := readExitMarker(commandExitMarker(result.LogPath)); !ok || code != 3 {
		t.Fatalf("exit marker %d %t", code, ok)
	}
}

// A detachable native job's own log writer must obey the same 5 s output grace as a job this process waits for: a descendant that
// escaped the process group and still holds stdout must not hold the job to its hard timeout.
func TestDetachableCommandEndsAfterTheOutputGraceNotTheTimeout(t *testing.T) {
	c, j, sink := detachableClient(t, filepath.Join(t.TempDir(), "journal.sqlite"))
	defer j.Close()
	checkout := t.TempDir()
	pidFile := filepath.Join(checkout, "holder.pid")
	result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_grace", AgentID: "agt_one", Generation: 1,
		CheckoutPath:   checkout,
		Cmd:            fmt.Sprintf("%s command-hold %q & sleep 1; echo foreground-done", os.Args[0], pidFile),
		TimeoutSeconds: 10})
	if result.Result != "ok" {
		t.Fatalf("start: %+v", result)
	}
	job := c.runner().get("cmd_grace")
	t.Cleanup(func() {
		if job != nil && job.pid > 0 {
			_ = syscall.Kill(-job.pid, syscall.SIGKILL)
		}
		if data, err := os.ReadFile(pidFile); err == nil {
			if holder, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && holder > 0 {
				_ = syscall.Kill(holder, syscall.SIGKILL)
			}
		}
	})
	began := time.Now()
	exit := waitCommandExitWithin(t, sink, 12*time.Second)
	waited := time.Since(began)
	if exit.JobID != "cmd_grace" || exit.ExitCode == nil || *exit.ExitCode != 0 || exit.TimedOut || exit.Killed {
		t.Fatalf("exit %+v after %s", exit, waited)
	}
	if waited < commandOutputGrace || waited > 9*time.Second {
		t.Fatalf("the command ended after %s, want about the %s output grace", waited, commandOutputGrace)
	}
	if !strings.Contains(exit.Tail, "foreground-done") {
		t.Fatalf("the tail lost the main output: %q", exit.Tail)
	}
}

// The swap: a command started on supervisor A survives A's exit for its replacement (it is not ended, and A reports nothing), and B,
// opening the same journal, adopts it and reports its real end, exit code and output, which wakes the agent. A cancel reaches a command B
// adopted.
func TestCommandSurvivesTheSwapAndIsAdoptedByTheReplacement(t *testing.T) {
	for _, how := range []string{"finishes", "cancelled"} {
		t.Run(how, func(t *testing.T) {
			journalPath := filepath.Join(t.TempDir(), "journal.sqlite")
			a, ja, sinkA := detachableClient(t, journalPath)
			script := "sleep 2; echo 'output after the swap'; exit 7"
			if how == "cancelled" {
				script = "sleep 600"
			}
			result := a.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_gate", AgentID: "agt_one", Generation: 1,
				CheckoutPath: t.TempDir(), Cmd: script, TimeoutSeconds: 3600})
			if result.Result != "ok" {
				t.Fatalf("start: %+v", result)
			}
			pid := a.runner().get("cmd_gate").pid
			t.Cleanup(func() { _ = syscall.Kill(-pid, syscall.SIGKILL) })
			a.MarkRestartInterruption()
			ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
			defer cancel()
			began := time.Now()
			if err := a.StopAcceptingAndDrain(ctx); err != nil {
				t.Fatalf("drain: %v", err)
			}
			if waited := time.Since(began); waited > 20*time.Second {
				t.Fatalf("A's exit waited %s for the command", waited)
			}
			if a.hasRetireBlockingWork() {
				t.Fatal("the command still holds A")
			}
			if err := ja.Close(); err != nil {
				t.Fatal(err)
			}
			if !commandProcessAlive(pid) {
				t.Fatal("the command did not survive A's exit")
			}
			b, jb, sinkB := detachableClient(t, journalPath)
			defer jb.Close()
			b.reconcileCommands(t.Context())
			if !b.runner().has("cmd_gate") {
				t.Fatal("B did not adopt the command")
			}
			if how == "cancelled" {
				if r := b.commandCancel("cmd_gate"); r.Result != "ok" {
					t.Fatalf("cancel: %+v", r)
				}
			}
			exit := waitCommandExit(t, sinkB)
			switch how {
			case "finishes":
				if exit.ExitCode == nil || *exit.ExitCode != 7 || exit.Lost || exit.Killed || exit.Reason != "" ||
					!strings.Contains(exit.Tail, "output after the swap") {
					t.Fatalf("exit %+v", exit)
				}
			case "cancelled":
				if !exit.Killed || exit.Lost || exit.Reason != "" {
					t.Fatalf("exit %+v", exit)
				}
				if commandProcessAlive(pid) {
					t.Fatal("the cancelled command still runs")
				}
			}
			select {
			case got := <-sinkA:
				t.Fatalf("A reported the command it left: %+v", got)
			default:
			}
		})
	}
}

// A component swapped for a symlink after the final check cannot carry the
// command out either: the child starts from the pinned descriptor, not from
// the pathname, so it lands in the directory that was checked.
func TestCommandCwdSwapAfterVerifyRunsInside(t *testing.T) {
	if !fdCwdUsable() {
		t.Skip("fd directory cannot serve as a cwd here")
	}
	c, _, _ := commandTestClient(t)
	checkout, outside := t.TempDir(), t.TempDir()
	work := filepath.Join(checkout, "work")
	if err := os.Mkdir(work, 0o755); err != nil {
		t.Fatal(err)
	}
	c.commandAfterVerify = func() {
		if err := os.Rename(work, filepath.Join(checkout, "held")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, work); err != nil {
			t.Fatal(err)
		}
	}
	sink := make(chan protocol.CommandExit, 1)
	c.commandSink = func(exit protocol.CommandExit) { sink <- exit }
	result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_swap_late", AgentID: "agt_one", Generation: 1,
		CheckoutPath: checkout, Cmd: "pwd -P > escape", Cwd: "work", TimeoutSeconds: 60})
	if result.Result != "ok" {
		t.Fatalf("the pinned start was refused: %+v", result)
	}
	exit := waitCommandExit(t, sink)
	if exit.ExitCode == nil || *exit.ExitCode != 0 {
		t.Fatalf("exit %+v", exit)
	}
	if _, err := os.Stat(filepath.Join(outside, "escape")); !os.IsNotExist(err) {
		t.Fatalf("the command ran outside: %v", err)
	}
	want, err := filepath.EvalSymlinks(filepath.Join(checkout, "held"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(checkout, "held", "escape"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(got)) != want {
		t.Fatalf("the command ran in %q, want the pinned %q", got, want)
	}
}

func TestOpenCommandDirReportsMissingCwd(t *testing.T) {
	_, _, err := openCommandDir(t.TempDir(), "missing")
	if err == nil || !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), `cwd "missing" cannot be opened`) {
		t.Fatalf("missing cwd: %v", err)
	}
}

// On a platform whose fd directory cannot serve as a cwd (macOS refuses to
// chdir into it) the child starts from the pathname instead. The fallback is
// forced here so Linux CI exercises it too: a plain start still runs inside
// the checked directory, and a component swapped for a symlink after the
// final check is refused by the pathname re-check immediately before the
// start.
func TestCommandCwdPathnameFallback(t *testing.T) {
	usable := fdCwdUsable
	fdCwdUsable = func() bool { return false }
	t.Cleanup(func() { fdCwdUsable = usable })

	checkout, outside := t.TempDir(), t.TempDir()
	work := filepath.Join(checkout, "work")
	if err := os.Mkdir(work, 0o755); err != nil {
		t.Fatal(err)
	}
	sink := make(chan protocol.CommandExit, 2)

	// A plain start runs inside the checked directory.
	c, _, _ := commandTestClient(t)
	c.commandSink = func(exit protocol.CommandExit) { sink <- exit }
	result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_fallback_plain", AgentID: "agt_one", Generation: 1,
		CheckoutPath: checkout, Cmd: "pwd -P > where", Cwd: "work", TimeoutSeconds: 60})
	if result.Result != "ok" {
		t.Fatalf("the pathname fallback was refused: %+v", result)
	}
	exit := waitCommandExit(t, sink)
	if exit.ExitCode == nil || *exit.ExitCode != 0 {
		t.Fatalf("exit %+v", exit)
	}
	want, err := filepath.EvalSymlinks(work)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(work, "where"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(got)) != want {
		t.Fatalf("the command ran in %q, want %q", got, want)
	}

	// A component swapped for a symlink between the final check and the start
	// is refused: the pathname is re-resolved and checked against the pinned
	// descriptor right before the child starts.
	c2, _, _ := commandTestClient(t)
	c2.commandSink = func(exit protocol.CommandExit) { sink <- exit }
	c2.commandAfterVerify = func() {
		if err := os.Rename(work, filepath.Join(checkout, "held")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, work); err != nil {
			t.Fatal(err)
		}
	}
	result = c2.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_fallback_swap", AgentID: "agt_one", Generation: 1,
		CheckoutPath: checkout, Cmd: "pwd -P > escape", Cwd: "work", TimeoutSeconds: 60})
	if result.Result != "error" || !strings.Contains(result.Message, "cwd") {
		t.Fatalf("the swapped cwd was accepted: %+v", result)
	}
	if _, err := os.Stat(filepath.Join(outside, "escape")); !os.IsNotExist(err) {
		t.Fatalf("the command ran outside: %v", err)
	}
}

// The report lists a running command, and keeps listing it as owed once it ended until the server acknowledges its end.
func TestCommandReportListsRunningAndOwedCommands(t *testing.T) {
	c, _, _ := commandTestClient(t)
	sink := make(chan protocol.CommandExit, 1)
	c.commandSink = func(exit protocol.CommandExit) { sink <- exit }
	result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_report", AgentID: "agt_one", Generation: 1,
		CheckoutPath: t.TempDir(), Cmd: "sleep 60", TimeoutSeconds: 300})
	if result.Result != "ok" {
		t.Fatalf("start: %+v", result)
	}
	frame, err := c.commandReportFrame(t.Context())
	if err != nil || frame.Type != protocol.CommandReport || len(frame.CommandOpen) != 1 || frame.CommandOpen[0].JobID != "cmd_report" || len(frame.CommandExits) != 0 {
		t.Fatalf("a running command is listed as open: %+v err=%v", frame, err)
	}
	if ack := c.commandCancel("cmd_report"); ack.Result != "ok" {
		t.Fatalf("cancel: %+v", ack)
	}
	waitCommandExit(t, sink)
	frame, err = c.commandReportFrame(t.Context())
	if err != nil || len(frame.CommandOpen) != 0 || len(frame.CommandExits) != 1 || frame.CommandExits[0].JobID != "cmd_report" {
		t.Fatalf("an unacknowledged end is listed as owed: %+v err=%v", frame, err)
	}
}
