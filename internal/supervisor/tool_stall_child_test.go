package supervisor

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/adapter/pi"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

// hungToolSession is the server session handle the fake harness is started with (RequireSpecFields wants one).
const hungToolSession = "sess-hung"

// hungToolScript is a fake Pi harness: it reads its prompt, announces one tool call, and then starts a child that inherits its stdout
// and never ends, while the harness itself waits for that child. The tool call stays open with no further events: the hung-tool case,
// with a real process holding the pipe. The docker form adds the launcher sides a Docker turn start asks for (the feature probe and
// the command mode the agent-directory layering runs through); the turn body is the same.
func hungToolScript(pidFile string) string {
	turn := "cat > /dev/null\n" +
		"printf '%s\\n' '{\"type\":\"turn_start\"}' " +
		`'{"type":"tool_execution_start","toolCallId":"call-1","toolName":"bash","args":{"command":"timeout 300 cargo test | tail -8"}}'` + "\n" +
		"sleep 300 & echo $! > '" + pidFile + "'\n" +
		"wait\n"
	return "#!/bin/sh\n" +
		"if [ \"$HARNESS_DOCKER_PRINT_FEATURES\" = 1 ]; then printf '%s\\n' forward_env run_command; exit 0; fi\n" +
		"if [ -n \"${HARNESS_DOCKER_RUN_COMMAND+x}\" ]; then PI_CODING_AGENT_DIR=\"${PI_CODING_AGENT_DIR:-$HOME/.pi/agent}\"; mkdir -p \"$PI_CODING_AGENT_DIR\"; exec sh -c \"$HARNESS_DOCKER_RUN_COMMAND\"; fi\n" +
		turn
}

// quietLastOutput is a real turn whose LastOutput always answers zero, so a fake turn clock (whose now sits in 1970) cannot be
// outrun by the harness's wall-clock stdout times. See runHungToolChildTurn.
type quietLastOutput struct{ adapter.Turn }

func (t quietLastOutput) LastOutput() time.Time { return time.Time{} }

// gone says a process no longer runs: it is not in the process table, or only as a zombie nobody has reaped yet. On Linux
// /proc/<pid>/stat gives the state without depending on the host's ps; other platforms fall back to ps.
func gone(pid int) bool {
	if data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat")); err == nil {
		text := string(data)
		if end := strings.LastIndexByte(text, ')'); end >= 0 && end+1 < len(text) {
			if fields := strings.Fields(text[end+1:]); len(fields) > 0 {
				state := fields[0]
				return strings.HasPrefix(state, "Z") || strings.HasPrefix(state, "X")
			}
		}
	}
	out, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
	state := strings.TrimSpace(string(out))
	return err != nil || state == "" || strings.HasPrefix(state, "Z")
}

// waitJournalEvent polls the journal until an event row whose summary matches has been written, so the test knows the turn loop has
// taken the adapter event in (it journals before it rearms the watchdog around it).
func waitJournalEvent(t *testing.T, journal *Journal, summary string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var count int
		if err := journal.db.QueryRow(`SELECT COUNT(*) FROM journal_event WHERE summary=?`, summary).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count > 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("no %q event was journaled", summary)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// waitJournaledAnswer polls the journal until the turn's answer is in.
func waitJournaledAnswer(t *testing.T, journal *Journal) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		answers, err := journal.PendingAnswers(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if len(answers) > 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the answer was never journaled")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A fake harness whose tool is a real child process that holds the turn's stdout open and never ends: advancing the fake turn clock
// past the hung-tool threshold produces exactly one tool_stalled report naming the tool and its command, and nothing kills the child or
// the turn — the report is a notice only, in both the native and the Docker variant. The Docker variant runs the same harness through
// the launcher path a containerized turn uses, where the tool's process is out of the host's reach and only the announced call arms the
// report.
func TestRunTurnHungToolChildIsReportedAndLeftRunning(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	for _, variant := range []string{"native", "docker"} {
		t.Run(variant, func(t *testing.T) { runHungToolChildTurn(t, variant) })
	}
}

func runHungToolChildTurn(t *testing.T, variant string) {
	t.Helper()
	root := t.TempDir()
	pidFile := filepath.Join(root, "tool.pid")
	harness := filepath.Join(root, "pi")
	if err := testenv.WriteExecutable(harness, []byte(hungToolScript(pidFile)), 0700); err != nil {
		t.Fatal(err)
	}
	checkout := t.TempDir()
	if variant == "docker" {
		checkout = canonicalTempDir(t)
	}
	a := &pi.Adapter{Command: harness, AllowNative: true, RuntimeRoot: filepath.Join(root, "runtime"), Variant: variant}
	spec := adapter.TurnSpec{TurnID: "turn-hung-child", Agent: adapter.AgentSpec{ID: "agt_test", Model: "ollama-cloud/gemma4:31b"},
		CheckoutPath: checkout, NativeSessionHandle: hungToolSession, Mode: adapter.ModeNormal, NotesJSON: json.RawMessage(`[]`),
		AgentTools: &adapter.AgentToolsAccess{AgentID: "agt_test", ServerURL: "http://127.0.0.1:9897", Key: "aak_test", Command: "/usr/bin/aimebu"}}
	turn, err := a.Start(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	// The fake clock's now sits in 1970, but the real harness writes its stdout at wall-clock time: LastOutput would push the watch's
	// last (and the hung-tool deadline with it) far past anything the fake clock reaches. The wrapper holds LastOutput at zero, the
	// eventTurn convention, so the fake clock alone decides when the silence began; everything else is the real turn.
	turn = quietLastOutput{Turn: turn}
	t.Cleanup(func() {
		_ = turn.Cancel()
		_, _ = turn.Wait()
		if data, err := os.ReadFile(pidFile); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
				_ = exec.Command("kill", "-9", strconv.Itoa(pid)).Run()
			}
		}
	})

	ctx := context.Background()
	journal, err := openJournalForTest(ctx, filepath.Join(t.TempDir(), "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	if _, err := journal.RecordStart(ctx, StartRecord{TurnID: spec.TurnID, AgentID: "agent", Mode: "normal", SpecJSON: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	clock := newFakeTurnClock()
	client := NewClient("machine", "key", "http://127.0.0.1:1", journal, adapter.NewFake())
	client.OnError = func(error) {}
	// Idle and the wall-clock cap are disabled: nothing but the hung-tool report may act on this turn.
	client.TurnLimits = TurnLimitOverrides{Idle: durationPtr(0), Max: durationPtr(0)}
	client.turnClockNow = clock.Now
	client.turnClockAfter = clock.After
	reports := make(chan protocol.ToolStall, 4)
	client.toolStallSink = func(stall protocol.ToolStall) { reports <- stall }
	client.active["agent"] = spec.TurnID
	client.running["agent"] = turn
	client.turns.Add(1)
	go client.runTurn(ctx, protocol.Delivery{AgentID: "agent", TurnID: spec.TurnID, Mode: adapter.ModeNormal, Agent: spec.Agent}, turn)
	finished := make(chan struct{})
	go func() { client.turns.Wait(); close(finished) }()

	// The harness announced its tool call and then went silent; the child holds the stdout pipe.
	waitJournalEvent(t, journal, "tool_execution_start")
	stall := waitToolStallReport(t, clock, reports)
	if stall.AgentID != "agent" || stall.TurnID != spec.TurnID || stall.Tool != "bash" || !strings.Contains(stall.Command, "cargo test") {
		t.Fatalf("report %+v", stall)
	}
	if stall.StalledSeconds < 900 {
		t.Fatalf("stalled seconds %d", stall.StalledSeconds)
	}
	child := hungToolChild(t, pidFile)
	if gone(child) {
		t.Fatal("the hung-tool report killed the tool's child process")
	}
	select {
	case <-finished:
		t.Fatal("the hung-tool report killed the turn")
	default:
	}
	// The same episode reports once, and the child and the turn are still alive after it.
	clock.advance(15 * time.Minute)
	select {
	case stall := <-reports:
		t.Fatalf("a second report in one episode: %+v", stall)
	case <-time.After(200 * time.Millisecond):
	}
	if gone(child) {
		t.Fatal("the tool's child process did not survive the report window")
	}
	select {
	case <-finished:
		t.Fatal("the turn did not survive the report window")
	default:
	}
}

// hungToolChild reads the child pid the fake harness wrote and fails when it is not there.
func hungToolChild(t *testing.T, pidFile string) int {
	t.Helper()
	data, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("the fake harness wrote no tool pid: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatalf("tool pid %q: %v", data, err)
	}
	return pid
}
