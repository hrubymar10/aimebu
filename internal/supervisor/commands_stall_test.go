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
