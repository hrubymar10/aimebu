package supervisor

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/protocol"
)

// stallTestClient is a command test client whose stall watchdog polls fast: the tests pass a stall threshold the server would refuse
// (the supervisor trusts the server's bounds) so an episode can be watched in seconds.
func stallTestClient(t *testing.T) (*Client, chan protocol.CommandStall) {
	t.Helper()
	c, _, _ := commandTestClient(t)
	c.CommandStallInterval = 25 * time.Millisecond
	sink := make(chan protocol.CommandStall, 16)
	c.stallSink = func(stall protocol.CommandStall) { sink <- stall }
	return c, sink
}

func waitStall(t *testing.T, sink chan protocol.CommandStall) protocol.CommandStall {
	t.Helper()
	select {
	case stall := <-sink:
		return stall
	case <-time.After(10 * time.Second):
		t.Fatal("no stall note arrived")
		return protocol.CommandStall{}
	}
}

// assertNoStall proves the sink stays empty for a while: long enough for several polls of a stalled job.
func assertNoStall(t *testing.T, sink chan protocol.CommandStall) {
	t.Helper()
	select {
	case stall := <-sink:
		t.Fatalf("an unexpected stall note: job %s after %ds", stall.JobID, stall.StalledSeconds)
	case <-time.After(400 * time.Millisecond):
	}
}

// endStallJob cancels the job and waits until the runner lets it go, so no watcher outlives the test.
func endStallJob(t *testing.T, c *Client, jobID string) {
	t.Helper()
	if ack := c.commandCancel(jobID); ack.Result != "ok" {
		t.Fatalf("cancel: %+v", ack)
	}
	deadline := time.Now().Add(15 * time.Second)
	for c.commands.has(jobID) {
		if time.Now().After(deadline) {
			t.Fatal("the job did not end")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A job whose output stops growing gets exactly one stall note, however long the episode lasts.
func TestSilentCommandGetsOneStallNote(t *testing.T) {
	c, sink := stallTestClient(t)
	result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_stall", AgentID: "agt_one", Generation: 1,
		CheckoutPath: t.TempDir(), Cmd: "echo 'Bearer aak_secret_value'; sleep 60", TimeoutSeconds: 300, StallSeconds: 1})
	if result.Result != "ok" {
		t.Fatalf("start: %+v", result)
	}
	stall := waitStall(t, sink)
	if stall.JobID != "cmd_stall" || stall.AgentID != "agt_one" || stall.Generation != 1 {
		t.Fatalf("stall %+v", stall)
	}
	if stall.StalledSeconds < 1 {
		t.Fatalf("the note says the output was silent for %ds", stall.StalledSeconds)
	}
	if !strings.Contains(stall.Tail, "Bearer [redacted]") || strings.Contains(stall.Tail, "aak_secret_value") {
		t.Fatalf("the tail is not the redacted log tail: %q", stall.Tail)
	}
	// The same episode stays quiet: several polls later there is still no second note.
	assertNoStall(t, sink)
	endStallJob(t, c, "cmd_stall")
	assertNoStall(t, sink) // the end is a command_finished note, never another stall note
}

// A job that keeps printing is never called stalled.
func TestPrintingCommandGetsNoStallNote(t *testing.T) {
	c, sink := stallTestClient(t)
	result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_print", AgentID: "agt_one", Generation: 1,
		CheckoutPath: t.TempDir(), Cmd: "i=0; while [ $i -lt 200 ]; do echo tick-$i; i=$((i+1)); sleep 0.05; done",
		TimeoutSeconds: 120, StallSeconds: 1})
	if result.Result != "ok" {
		t.Fatalf("start: %+v", result)
	}
	assertNoStall(t, sink)
	assertNoStall(t, sink)
	endStallJob(t, c, "cmd_print")
	assertNoStall(t, sink)
}

// stall_seconds 0 asks for no stall note at all.
func TestStallSecondsZeroDisablesTheWatchdog(t *testing.T) {
	c, sink := stallTestClient(t)
	result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_off", AgentID: "agt_one", Generation: 1,
		CheckoutPath: t.TempDir(), Cmd: "sleep 60", TimeoutSeconds: 300, StallSeconds: 0})
	if result.Result != "ok" {
		t.Fatalf("start: %+v", result)
	}
	assertNoStall(t, sink)
	endStallJob(t, c, "cmd_off")
}

// A second note comes only after the output has grown and stalled again.
func TestStallNoteRepeatsOnlyAfterGrowth(t *testing.T) {
	c, sink := stallTestClient(t)
	checkout := t.TempDir()
	goFile := filepath.Join(checkout, "go")
	result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_twice", AgentID: "agt_one", Generation: 1,
		CheckoutPath:   checkout,
		Cmd:            "while [ ! -e go ]; do sleep 0.05; done; echo woke; sleep 60",
		TimeoutSeconds: 300, StallSeconds: 1})
	if result.Result != "ok" {
		t.Fatalf("start: %+v", result)
	}
	first := waitStall(t, sink) // the job waits for the file, silent
	if first.JobID != "cmd_twice" {
		t.Fatalf("first stall %+v", first)
	}
	if err := os.WriteFile(goFile, []byte("go\n"), 0600); err != nil {
		t.Fatal(err)
	}
	// The echo resets the episode; a second note needs the second silence.
	assertNoStall(t, sink)
	second := waitStall(t, sink)
	if second.JobID != "cmd_twice" || !strings.Contains(second.Tail, "woke") {
		t.Fatalf("second stall %+v", second)
	}
	select {
	case extra := <-sink:
		t.Fatalf("a third note for the same episodes: job %s", extra.JobID)
	case <-time.After(400 * time.Millisecond):
	}
	endStallJob(t, c, "cmd_twice")
}

// A job of a dead predecessor is stall-watched too: the threshold travels in its journal record.
func TestAdoptedCommandIsStallWatched(t *testing.T) {
	c, sink := stallTestClient(t)
	// The adopted job's process must look alive and be its own: a real sleep stands in for the dead predecessor's command, in a group of
	// its own so the cancel's group signals never reach the test, and reaped by a waiter of its own so a signal that lands is SEEN (an
	// unreaped child is a zombie, and a zombie answers a liveness probe as alive forever).
	sleeper := exec.Command("sleep", "60")
	sleeper.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := sleeper.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = sleeper.Process.Wait() }()
	t.Cleanup(func() { _ = sleeper.Process.Kill(); _, _ = sleeper.Process.Wait() })
	checkout := t.TempDir()
	logPath := filepath.Join(checkout, ".aimebu", "commands", "cmd_adopt.log")
	if err := os.MkdirAll(filepath.Dir(logPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logPath, []byte("earlier output\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Journal.RecordCommandStart(t.Context(), CommandStartRecord{JobID: "cmd_adopt", AgentID: "agt_one",
		Generation: 1, Pid: sleeper.Process.Pid, PidStart: c.identityOf(sleeper.Process.Pid), Cmd: "sleep 60",
		LogPath: logPath, StartedAt: time.Now().UTC().Add(-5 * time.Minute).Format(commandTimeLayout),
		TimeoutSeconds: 600, StallSeconds: 1}); err != nil {
		t.Fatal(err)
	}
	c.reconcileCommands(t.Context())
	stall := waitStall(t, sink)
	if stall.JobID != "cmd_adopt" || !strings.Contains(stall.Tail, "earlier output") {
		t.Fatalf("adopted stall %+v", stall)
	}
	endStallJob(t, c, "cmd_adopt") // the pid is signalled, reaped, and the watcher reports the job lost, and the watchdog stops with it
}

// The stall watchdog reads a job's log between polls without flushing the
// partial line: a name that arrives at one poll and its value at the next must
// reach the file only as the whole, redacted line.
func TestStallWatchDoesNotFlushAPartialLine(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".aimebu", "commands"), 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, ".aimebu", "commands", "job.log")
	log, err := openCommandLog(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := log.Write([]byte("db password: ")); err != nil {
		t.Fatal(err)
	}
	before, _ := log.watchSignature()
	_ = log.watchTail()
	if _, err := log.Write([]byte("hunter2hunter2\nnext line\n")); err != nil {
		t.Fatal(err)
	}
	after, _ := log.watchSignature()
	if after <= before {
		t.Fatalf("the signature did not move when the line completed: %d then %d", before, after)
	}
	_, _, _ = log.CloseTail()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "hunter2") || !strings.Contains(string(data), "[redacted]") {
		t.Fatalf("a secret split across two writes reached the log: %q", data)
	}
}

// The tail the stall note carries includes the pending partial line, redacted,
// and neither the file nor the log's own tail gains anything from the poll.
func TestStallWatchTailShowsAPartialLineRedacted(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".aimebu", "commands"), 0o755); err != nil {
		t.Fatal(err)
	}
	log, err := openCommandLog(filepath.Join(dir, ".aimebu", "commands", "job.log"))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = log.Write([]byte("done\nAPI_TOKEN=abcdef123456"))
	tail := log.watchTail()
	if !strings.Contains(tail, "done\n") || strings.Contains(tail, "abcdef123456") {
		t.Fatalf("the stall tail is wrong: %q", tail)
	}
	if got := log.watchTail(); got != tail {
		t.Fatalf("a poll changed the tail: %q then %q", tail, got)
	}
	if log.written != int64(len("done\n")) {
		t.Fatalf("the poll wrote the partial line: %d bytes", log.written)
	}
}

// A capped in-process log that keeps printing the same line still grows: the signature must count received bytes, not only what the cap
// let through or the tail's last bytes, or a periodic job is falsely called stalled.
func TestCappedLogSignatureMovesWithRepeatedIdenticalOutput(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".aimebu", "commands"), 0o755); err != nil {
		t.Fatal(err)
	}
	log, err := openCommandLog(filepath.Join(dir, ".aimebu", "commands", "job.log"))
	if err != nil {
		t.Fatal(err)
	}
	line := []byte("tick\n")
	fill := []byte(strings.Repeat("tick\n", commandLogMaxBytes/len(line)))
	if _, err := log.Write(fill); err != nil {
		t.Fatal(err)
	}
	if log.written < commandLogMaxBytes {
		t.Fatalf("the log did not reach its cap: %d", log.written)
	}
	beforeWritten, beforeTail := log.watchSignature()
	if _, err := log.Write(line); err != nil {
		t.Fatal(err)
	}
	afterWritten, afterTail := log.watchSignature()
	if afterWritten == beforeWritten && afterTail == beforeTail {
		t.Fatalf("the signature did not move on repeated output past the cap: %d %q", afterWritten, afterTail)
	}
	_, _, _ = log.CloseTail()
}

// The first watchdog poll compares against the job's starting clock, not against the poll time: a job armed with a threshold already
// elapsed reports on that first poll.
func TestFirstStallPollDoesNotResetTheSilenceClock(t *testing.T) {
	c, _, _ := commandTestClient(t)
	sink := make(chan protocol.CommandStall, 1)
	c.stallSink = func(stall protocol.CommandStall) { sink <- stall }
	result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_clock", AgentID: "agt_one", Generation: 1,
		CheckoutPath: t.TempDir(), Cmd: "sleep 60", TimeoutSeconds: 300, StallSeconds: 0})
	if result.Result != "ok" {
		t.Fatalf("start: %+v", result)
	}
	job := c.runner().get("cmd_clock")
	job.armStall(60, time.Now().Add(-61*time.Second))
	if cont := c.watchCommandStallOnce(job); !cont {
		t.Fatal("the first poll stopped the watch")
	}
	select {
	case stall := <-sink:
		if stall.JobID != "cmd_clock" || stall.StalledSeconds < 60 {
			t.Fatalf("stall %+v", stall)
		}
	default:
		t.Fatal("the first stall poll reset the silence clock instead of reporting the elapsed silence")
	}
	endStallJob(t, c, "cmd_clock")
}

// A frame from a server without the upper bound is clamped in the supervisor too, before it can overflow time.Duration.
func TestSupervisorClampsOversizedStallSeconds(t *testing.T) {
	c, _, _ := commandTestClient(t)
	result := c.commandStart(t.Context(), protocol.CommandSpec{JobID: "cmd_clamp", AgentID: "agt_one", Generation: 1,
		CheckoutPath: t.TempDir(), Cmd: "sleep 60", TimeoutSeconds: 300, StallSeconds: 1 << 40})
	if result.Result != "ok" {
		t.Fatalf("start: %+v", result)
	}
	job := c.runner().get("cmd_clamp")
	if job.spec.StallSeconds != protocol.CommandStallMax {
		t.Fatalf("stall seconds %d, want %d", job.spec.StallSeconds, protocol.CommandStallMax)
	}
	endStallJob(t, c, "cmd_clamp")
}
