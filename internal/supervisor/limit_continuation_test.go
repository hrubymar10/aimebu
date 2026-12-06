package supervisor

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
)

// gitCheckout makes a git repository with one commit, for the work-tree description of a limit kill.
func gitCheckout(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-q")
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "a.txt")
	run("commit", "-q", "-m", "feat(test): the committed work")
	return dir
}

func TestWorkTreeStateDescribesTipAndDirtyFiles(t *testing.T) {
	dir := gitCheckout(t)
	got := workTreeState(context.Background(), dir)
	if !strings.HasPrefix(got, "tip ") || !strings.Contains(got, "feat(test): the committed work") || !strings.HasSuffix(got, ", tree clean") {
		t.Fatalf("clean checkout: %q", got)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := workTreeState(context.Background(), dir); !strings.HasSuffix(got, ", 1 dirty file") {
		t.Fatalf("one changed file: %q", got)
	}
	if err := os.WriteFile(filepath.Join(dir, "b.txt"), []byte("new\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := workTreeState(context.Background(), dir); !strings.HasSuffix(got, ", 2 dirty files") {
		t.Fatalf("a changed and an untracked file: %q", got)
	}
	if got := workTreeState(context.Background(), t.TempDir()); got != "" {
		t.Fatalf("not a checkout: %q", got)
	}
	if got := workTreeState(context.Background(), ""); got != "" {
		t.Fatalf("no folder: %q", got)
	}
}

// limitKilledContainerTurn runs one warm turn in a container that the turn-limit watchdog kills, with a launcher that never confirms the end of
// the process in the container: the agent's slot is left stuck, as xio's was. It returns the exit the server was sent.
func limitKilledContainerTurn(t *testing.T, h *warmHarness, checkout string) adapter.ExitInfo {
	t.Helper()
	var mu sync.Mutex
	var exit adapter.ExitInfo
	h.c.processSink = func(_ string, e adapter.ExitInfo) { mu.Lock(); exit = e; mu.Unlock() }
	h.c.TurnLimits = TurnLimitOverrides{Idle: durationPtr(0), Max: durationPtr(80 * time.Millisecond)}
	h.f.runHold = true // the turn ends only when its process does
	h.f.onRun = func() { h.f.sessions[len(h.f.sessions)-1].lingers.Store(true) }
	h.run("agt_a", func(s *adapter.TurnSpec) { s.LauncherContainerized = true; s.CheckoutPath = checkout })
	h.f.runHold, h.f.onRun = false, nil
	h.c.TurnLimits = TurnLimitOverrides{}
	if !h.c.warmStuck("agt_a") {
		t.Fatal("the limit kill must leave the slot stuck (its end in the container is not confirmed)")
	}
	mu.Lock()
	defer mu.Unlock()
	return exit
}

// A turn-limit kill whose end in the container is not confirmed leaves the agent's slot stuck. The automatic continuation that the server sends
// at once waits out the quarantine and then starts, instead of failing in under a second and sending the agent to recovery. The limit kill's
// exit carries the checkout's tip and dirty-file count.
func TestLimitKillContinuationWaitsOutTheQuarantine(t *testing.T) {
	oldRetry, oldQuarantine := warmRetryEvery, warmStuckQuarantine
	warmRetryEvery, warmStuckQuarantine = time.Hour, 400*time.Millisecond
	t.Cleanup(func() { warmRetryEvery, warmStuckQuarantine = oldRetry, oldQuarantine })
	h := newWarmHarness(t)
	h.c.warmStuckWait, h.c.warmStuckPoll = 10*time.Second, 10*time.Millisecond
	h.spawn("agt_a")
	checkout := gitCheckout(t)
	exit := limitKilledContainerTurn(t, h, checkout)
	if !exit.LimitStall || exit.TerminalEvent || exit.CancelIntent {
		t.Fatalf("exit=%+v", exit)
	}
	if !strings.Contains(exit.WorkTree, "feat(test): the committed work") || !strings.HasSuffix(exit.WorkTree, "tree clean") ||
		!strings.Contains(exit.StderrTail, "work tree at the kill: "+exit.WorkTree) {
		t.Fatalf("the limit kill's evidence must describe the checkout: %+v", exit)
	}
	exits, err := h.c.Journal.PendingExits(context.Background())
	if err != nil || len(exits) != 1 || exits[0].Exit.WorkTree != exit.WorkTree {
		t.Fatalf("the description must be journaled for a replay: %+v %v", exits, err)
	}
	began := time.Now()
	h.run("agt_a", func(s *adapter.TurnSpec) { s.LauncherContainerized = true; s.CheckoutPath = checkout }) // fails the test if the start fails
	if h.f.started != 2 {
		t.Fatalf("the continuation must start a new process once the quarantine is over: started=%d", h.f.started)
	}
	if waited := time.Since(began); waited < 100*time.Millisecond {
		t.Fatalf("the continuation did not wait for the quarantine: %v", waited)
	}
	if h.c.warmStuck("agt_a") {
		t.Fatal("the slot is still stuck")
	}
}

// A stop that comes while the continuation waits wins: no process is started, and the wait ends at once rather than at the quarantine's end.
func TestStopDuringTheQuarantineWaitWins(t *testing.T) {
	// The background retry runs often (the launcher keeps saying "unconfirmed" until the test lets it confirm), and the quarantine never ends.
	oldRetry, oldQuarantine := warmRetryEvery, warmStuckQuarantine
	warmRetryEvery, warmStuckQuarantine = 20*time.Millisecond, time.Hour
	t.Cleanup(func() { warmRetryEvery, warmStuckQuarantine = oldRetry, oldQuarantine })
	h := newWarmHarness(t)
	h.c.warmStuckWait, h.c.warmStuckPoll = 10*time.Second, 10*time.Millisecond
	h.spawn("agt_a")
	limitKilledContainerTurn(t, h, "")
	spec := adapter.TurnSpec{TurnID: "turn_continue", Agent: adapter.AgentSpec{ID: "agt_a", Tool: "claude", Variant: "native", Model: "haiku"}, Mode: adapter.ModeNormal, LauncherContainerized: true, NotesJSON: json.RawMessage(`[]`), ContextJSON: json.RawMessage(`{}`)}
	result := make(chan error, 1)
	go func() {
		_, err := h.c.startTurn(context.Background(), spec, nil, h.cred)
		result <- err
	}()
	select {
	case err := <-result:
		t.Fatalf("the continuation must wait for the quarantine: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	if !h.c.handleControl(protocol.Frame{AgentID: "agt_a", Generation: 1, DesiredRev: 2, DesiredState: "stopped"}) {
		t.Fatal("the stop's ack must wait while the process is not confirmed gone")
	}
	select {
	case err := <-result:
		if !errors.Is(err, errStoppedWhileWaiting) {
			t.Fatalf("the stop must win over the waiting turn: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the wait did not end with the stop")
	}
	if h.f.started != 1 || h.f.cold != 0 {
		t.Fatalf("something started after the stop: started=%d cold=%d", h.f.started, h.f.cold)
	}
	// The launcher now confirms the end: the stop completes, and the background goroutines are gone before the globals are restored.
	h.f.sessions[0].lingers.Store(false)
	eventually(t, "the stop completing once the end is confirmed", func() bool { return h.c.keyOf("agt_a") == "" && !h.c.warmStuck("agt_a") })
}

// A stuck slot past the wait's limit still fails the start as before (a process that is provably alive is never released).
func TestQuarantineWaitGivesUpAtItsLimit(t *testing.T) {
	// The background retry runs often (the launcher keeps saying "unconfirmed" until the test lets it confirm), and the quarantine never ends.
	oldRetry, oldQuarantine := warmRetryEvery, warmStuckQuarantine
	warmRetryEvery, warmStuckQuarantine = 20*time.Millisecond, time.Hour
	t.Cleanup(func() { warmRetryEvery, warmStuckQuarantine = oldRetry, oldQuarantine })
	h := newWarmHarness(t)
	h.c.warmStuckWait, h.c.warmStuckPoll = 150*time.Millisecond, 10*time.Millisecond
	h.spawn("agt_a")
	limitKilledContainerTurn(t, h, "")
	spec := adapter.TurnSpec{TurnID: "turn_continue", Agent: adapter.AgentSpec{ID: "agt_a", Tool: "claude", Variant: "native", Model: "haiku"}, Mode: adapter.ModeNormal, LauncherContainerized: true, NotesJSON: json.RawMessage(`[]`), ContextJSON: json.RawMessage(`{}`)}
	began := time.Now()
	if _, err := h.c.startTurn(context.Background(), spec, nil, h.cred); !errors.Is(err, errWarmUnconfirmed) {
		t.Fatalf("err=%v", err)
	}
	if waited := time.Since(began); waited < 150*time.Millisecond {
		t.Fatalf("gave up before the limit: %v", waited)
	}
	h.f.sessions[0].lingers.Store(false)
	eventually(t, "the slot released", func() bool { return !h.c.warmStuck("agt_a") })
}

// The live process's report of a background job's answer between turns reaches the server as a background_job_ended frame for the agent, with
// its generation.
func TestBackgroundResultBetweenTurnsIsReportedForTheAgent(t *testing.T) {
	h := newWarmHarness(t)
	var mu sync.Mutex
	var got []string
	h.c.backgroundEnded = func(agentID string) { mu.Lock(); got = append(got, agentID); mu.Unlock() }
	h.spawn("agt_a")
	h.run("agt_a", nil)
	callback := h.f.lastSpec.OnBackgroundResult
	if callback == nil {
		t.Fatal("a warm process must be started with the background-result callback")
	}
	callback()
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 || got[0] != "agt_a" {
		t.Fatalf("reported=%v", got)
	}
}

func TestBackgroundJobEndedFrameCarriesTheAgentAndGeneration(t *testing.T) {
	encoded, err := encodeMachineFrame(protocol.Frame{V: protocol.Version, Type: protocol.BackgroundJobEndedFrame, AgentID: "agt_a", Generation: 3})
	if err != nil {
		t.Fatal(err)
	}
	var frame protocol.Frame
	if err := json.Unmarshal(encoded, &frame); err != nil {
		t.Fatal(err)
	}
	if frame.Type != "background_job_ended" || frame.AgentID != "agt_a" || frame.Generation != 3 {
		t.Fatalf("frame=%s", encoded)
	}
}

// frameCatcher is the server end of a machine socket that only records what the supervisor sends: handleDeliver is driven directly, with no hello.
func frameCatcher(t *testing.T) (*websocket.Conn, <-chan protocol.Frame) {
	t.Helper()
	frames := make(chan protocol.Frame, 32)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		for {
			frame, err := readFrame(r.Context(), conn)
			if err != nil {
				return
			}
			frames <- frame
		}
	}))
	t.Cleanup(server.Close)
	conn, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.CloseNow() })
	return conn, frames
}

// A delivery that waits for the quarantine runs in a goroutine of its own, so a busy machine may hold it until the quarantine has released the
// slot and the supervisor has begun stopping (as a retire-at-idle request does). When it then resumes, the wait's first look finds nothing to
// wait for: the stop must still win, so the stop is checked again where the wait would have ended.
func TestStopThatLandedBeforeTheWaitResumesWins(t *testing.T) {
	oldRetry, oldQuarantine := warmRetryEvery, warmStuckQuarantine
	warmRetryEvery, warmStuckQuarantine = 20*time.Millisecond, 40*time.Millisecond
	t.Cleanup(func() { warmRetryEvery, warmStuckQuarantine = oldRetry, oldQuarantine })
	h := newWarmHarness(t)
	h.c.warmStuckWait, h.c.warmStuckPoll = 10*time.Second, 5*time.Millisecond
	h.spawn("agt_a")
	limitKilledContainerTurn(t, h, "")
	eventually(t, "the quarantine released the slot", func() bool { return !h.c.warmStuck("agt_a") })
	// The delivery resumes only now; everything the stop's own path does has already happened.
	h.c.retireRequested.Store(true)
	h.c.mu.Lock()
	h.c.stopping = true
	h.c.mu.Unlock()
	spec := adapter.TurnSpec{TurnID: "turn_continue", Agent: adapter.AgentSpec{ID: "agt_a", Tool: "claude", Variant: "native", Model: "haiku"}, Mode: adapter.ModeNormal, LauncherContainerized: true, NotesJSON: json.RawMessage(`[]`), ContextJSON: json.RawMessage(`{}`)}
	if _, err := h.c.startTurn(context.Background(), spec, nil, h.cred); !errors.Is(err, errStoppedWhileWaiting) {
		t.Fatalf("the stop must win over a turn that has not started: %v", err)
	}
	if h.f.started != 1 || h.f.cold != 0 {
		t.Fatalf("something started after the stop: started=%d cold=%d", h.f.started, h.f.cold)
	}
}

// A delivery held in the wait for the quarantine of the agent's last warm process ends as the stop's cancel when the agent is stopped, or when the
// supervisor begins stopping the way a retire-at-idle request does, during the wait: the server gets the exit frame (130, a cancel), and no
// harness is started.
func TestDeliveryHeldInTheQuarantineWaitEndsAsTheStopsCancel(t *testing.T) {
	for _, name := range []string{"agent stopped", "supervisor stopping"} {
		t.Run(name, func(t *testing.T) {
			oldRetry, oldQuarantine := warmRetryEvery, warmStuckQuarantine
			warmRetryEvery, warmStuckQuarantine = 20*time.Millisecond, time.Hour
			t.Cleanup(func() { warmRetryEvery, warmStuckQuarantine = oldRetry, oldQuarantine })
			h := newWarmHarness(t)
			h.c.warmStuckWait, h.c.warmStuckPoll = 10*time.Second, 10*time.Millisecond
			h.spawn("agt_a")
			limitKilledContainerTurn(t, h, "")
			conn, frames := frameCatcher(t)
			delivery := protocol.Delivery{AgentID: "agt_a", TurnID: "turn_continue", Generation: 1, DesiredRev: 1, Mode: adapter.ModeNormal,
				Agent: adapter.AgentSpec{ID: "agt_a", Tool: "fake", Variant: "native", Model: "haiku"}, Context: json.RawMessage(`{}`),
				Notes: []protocol.DeliveryNote{{NoteID: "note_continue", RoomID: "room", MessageID: "msg", Body: "continue", From: "server"}}}
			result := make(chan error, 1)
			go func() { result <- h.c.handleDeliver(context.Background(), conn, delivery) }()
			// See the delivery enter the wait before issuing the stop. A fixed
			// delay can expire while the delivery goroutine is still unscheduled.
			slot := h.c.pool().slot("agt_a")
			eventually(t, "the delivery entering the quarantine wait", func() bool {
				slot.mu.Lock()
				defer slot.mu.Unlock()
				return slot.stuck != nil && slot.stuck.waitReported.Load()
			})
			select {
			case err := <-result:
				t.Fatalf("the delivery must wait for the quarantine: %v", err)
			default:
			}
			if !h.c.warmStuck("agt_a") {
				t.Fatal("the slot must still be stuck while the delivery waits")
			}
			switch name {
			case "agent stopped":
				if !h.c.handleControl(protocol.Frame{AgentID: "agt_a", Generation: 1, DesiredRev: 2, DesiredState: "stopped"}) {
					t.Fatal("the stop's ack must wait while the process is not confirmed gone")
				}
			case "supervisor stopping": // as protocol.RetireAtIdle does in the read loop
				h.c.retireRequested.Store(true)
				h.c.mu.Lock()
				h.c.stopping = true
				h.c.mu.Unlock()
			}
			// The wait has its own limit and returns an error if the stop was
			// missed. A second wall clock limit here only measures scheduling.
			if err := <-result; err != nil {
				t.Fatalf("the stopped delivery must be settled, not fail the connection: %v", err)
			}
			var exit *adapter.ExitInfo
			for exit == nil {
				select {
				case frame := <-frames:
					if frame.Type == protocol.Process && frame.TurnID == "turn_continue" {
						exit = frame.Exit
						if exit == nil {
							t.Fatalf("a process frame without an exit: %+v", frame)
						}
					}
				case <-time.After(5 * time.Second):
					t.Fatal("no exit frame for the stopped delivery")
				}
			}
			if exit.ExitCode != 130 || !exit.CancelIntent || exit.StartFailure || exit.DefiniteFailure || exit.StderrTail != errStoppedWhileWaiting.Error() {
				t.Fatalf("the exit must be the stop's cancel: %+v", exit)
			}
			if h.f.started != 1 || h.f.cold != 0 {
				t.Fatalf("a harness started after the stop: started=%d cold=%d", h.f.started, h.f.cold)
			}
			h.c.mu.Lock()
			active := h.c.active["agt_a"]
			h.c.mu.Unlock()
			if active != "" {
				t.Fatalf("the agent is still marked busy with %q", active)
			}
			h.f.sessions[0].lingers.Store(false)
			// Lifting the fake launcher's uncertainty is not a watcher event.
			// Nudge the watcher now instead of assuming its backoff has elapsed.
			slot.mu.Lock()
			if slot.stuck != nil {
				select {
				case slot.stuck.stuckNudge <- struct{}{}:
				default:
				}
			}
			slot.mu.Unlock()
			h.c.pool().watchers.Wait()
			if h.c.warmStuck("agt_a") {
				t.Fatal("the confirmed process still holds the quarantine")
			}
		})
	}
}
