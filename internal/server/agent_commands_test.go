package server

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// dialCommandMachine connects a supervisor that runs commands, with what its hello says it still runs and still owes.
func (f *fixture) dialCommandMachine(t *testing.T, open []protocol.CommandOpen, exits []protocol.CommandExit) *websocket.Conn {
	t.Helper()
	return f.dialCommandMachineCaps(t, open, exits, true)
}

// dialCommandMachineCaps is dialCommandMachine for a supervisor that may predate commands in a container (containers false).
func (f *fixture) dialCommandMachineCaps(t *testing.T, open []protocol.CommandOpen, exits []protocol.CommandExit, containers bool) *websocket.Conn {
	t.Helper()
	header := http.Header{}
	header.Set("X-Machine-ID", f.machineID)
	header.Set("Authorization", "Bearer "+f.machineKey)
	conn, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(f.http.URL, "http")+"/api/machine", &websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	raw, _ := json.Marshal(protocol.Frame{V: protocol.Version, Type: protocol.Hello, MachineID: f.machineID, JournalID: "journal-commands",
		SupportsStopReplay: true, SupportsCommands: true, SupportsContainerCommands: containers, CommandOpen: open, CommandExits: exits})
	if err := conn.Write(ctx, websocket.MessageText, raw); err != nil {
		t.Fatal(err)
	}
	if frame := readCommandFrame(t, conn, func(frame protocol.Frame) bool { return frame.Type == protocol.HelloAck }); frame.Type != protocol.HelloAck {
		t.Fatalf("hello_ack=%+v", frame)
	}
	return conn
}

// readCommandFrame reads until a frame the test waits for, skipping the rest (pings, spawns, controls).
func readCommandFrame(t *testing.T, conn *websocket.Conn, want func(protocol.Frame) bool) protocol.Frame {
	t.Helper()
	// Under full gate load even a frame for a write this test just sent can
	// take past 10 s to be read: wait generously, the frame either arrives or
	// the test fails with the real read error, never on a tight budget.
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	for {
		_, raw, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("waiting for a frame: %v", err)
		}
		var frame protocol.Frame
		if err := json.Unmarshal(raw, &frame); err != nil {
			t.Fatal(err)
		}
		if want(frame) {
			return frame
		}
	}
}

func writeCommandFrame(t *testing.T, conn *websocket.Conn, frame protocol.Frame) {
	t.Helper()
	raw, _ := json.Marshal(frame)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := conn.Write(ctx, websocket.MessageText, raw); err != nil {
		t.Fatal(err)
	}
}

type commandCall struct {
	status int
	body   []byte
}

// startCommandCall calls run_command in the background and returns the run frame the machine receives. A rejected call fails at once with
// its answer instead of waiting out the frame deadline, so a server-side refusal is never reported as a missing machine frame.
func (f *fixture) startCommandCall(t *testing.T, conn *websocket.Conn, key, requestKey string) (chan commandCall, protocol.Frame) {
	t.Helper()
	answer := make(chan commandCall, 1)
	go func() {
		resp := f.toolPost(t, "/api/agent/commands", key, requestKey, map[string]any{"cmd": "make test", "room_id": f.room.ID})
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		answer <- commandCall{resp.StatusCode, body}
	}()
	type frameResult struct {
		frame protocol.Frame
		err   error
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	frames := make(chan frameResult, 1)
	go func() {
		for {
			_, raw, err := conn.Read(ctx)
			if err != nil {
				frames <- frameResult{err: err}
				return
			}
			var frame protocol.Frame
			if err := json.Unmarshal(raw, &frame); err != nil {
				frames <- frameResult{err: err}
				return
			}
			if frame.Type == protocol.CommandRun {
				frames <- frameResult{frame: frame}
				return
			}
		}
	}()
	var early *commandCall
	for {
		var calls <-chan commandCall
		if early == nil {
			calls = answer
		}
		select {
		case result := <-frames:
			if result.err != nil {
				t.Fatalf("waiting for a frame: %v", result.err)
			}
			run := result.frame
			if run.Command == nil || run.JobID == "" {
				t.Fatalf("run frame %+v", run)
			}
			if early != nil {
				ready := make(chan commandCall, 1)
				ready <- *early
				answer = ready
			}
			return answer, run
		case call := <-calls:
			if call.status >= 400 {
				t.Fatalf("run_command %d %s", call.status, call.body)
			}
			early = &call
		}
	}
}

func waitCommandCall(t *testing.T, answer chan commandCall) commandCall {
	t.Helper()
	select {
	case call := <-answer:
		return call
	case <-time.After(20 * time.Second):
		t.Fatal("run_command never answered")
		return commandCall{}
	}
}

func commandStartedFrame(run protocol.Frame) protocol.Frame {
	return protocol.Frame{V: protocol.Version, Type: protocol.CommandStarted, ReqID: run.ReqID, JobID: run.JobID, AgentID: run.AgentID,
		Generation: run.Generation, Result: "ok", VisibleLogPath: run.Command.LogPath, VisibleCwd: run.Command.CheckoutPath}
}

func commandEndedFrame(run protocol.Frame, generation, code int) protocol.Frame {
	exit := protocol.CommandExit{JobID: run.JobID, AgentID: run.AgentID, Generation: generation, ExitCode: &code,
		StartedAt: "2026-11-19T10:00:00.000000000Z", EndedAt: "2026-11-19T10:00:01.000000000Z", Tail: "ok"}
	return protocol.Frame{V: protocol.Version, Type: protocol.CommandEnded, AgentID: run.AgentID, Generation: generation, JobID: run.JobID, CommandExit: &exit}
}

func waitCommandAck(t *testing.T, conn *websocket.Conn, jobID string) {
	t.Helper()
	frame := readCommandFrame(t, conn, func(frame protocol.Frame) bool {
		return (frame.Type == protocol.Ack && frame.Level == "command_exit") || (frame.Type == protocol.Error && frame.JobID == jobID)
	})
	if frame.Type != protocol.Ack || frame.JobID != jobID {
		t.Fatalf("the end was not acknowledged: %+v", frame)
	}
}

// A supervisor that has received its hello_ack is dispatchable at once: the server queues the acknowledgement and marks the connection ready
// together, so a run_command racing the rest of the handshake reaches the machine instead of failing 503 machine_unavailable. Tests hold the
// handshake after the acknowledgement is queued to make that race deterministic.
func TestRunCommandAfterHelloAckDoesNotWaitForTheRestOfTheHandshake(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	_, key := f.createToolAgent(t, "role_worker_default")
	handshake := make(chan struct{})
	release := make(chan struct{})
	released := false
	releaseHandshake := func() {
		if !released {
			released = true
			close(release)
		}
	}
	defer releaseHandshake()
	f.srv.machineMu.Lock()
	f.srv.machineHelloAckQueued = func() {
		close(handshake)
		<-release
	}
	f.srv.machineMu.Unlock()
	conn := f.dialCommandMachine(t, nil, nil)
	select {
	case <-handshake:
	case <-time.After(5 * time.Second):
		t.Fatal("the handshake never queued its hello acknowledgement")
	}
	answer := make(chan commandCall, 1)
	go func() {
		resp := f.toolPost(t, "/api/agent/commands", key, "after-ack", map[string]any{"cmd": "make test", "room_id": f.room.ID})
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		answer <- commandCall{resp.StatusCode, body}
	}()
	readCtx, cancelRead := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelRead()
	run := make(chan protocol.Frame, 1)
	readErr := make(chan error, 1)
	go func() {
		for {
			_, raw, err := conn.Read(readCtx)
			if err != nil {
				readErr <- err
				return
			}
			var frame protocol.Frame
			if err := json.Unmarshal(raw, &frame); err != nil {
				readErr <- err
				return
			}
			if frame.Type == protocol.CommandRun {
				run <- frame
				return
			}
		}
	}()
	select {
	case call := <-answer:
		t.Fatalf("run_command answered before the machine received its run frame: %d %s", call.status, call.body)
	case err := <-readErr:
		t.Fatalf("waiting for the run frame: %v", err)
	case frame := <-run:
		if frame.Command == nil || frame.JobID == "" {
			t.Fatalf("run frame %+v", frame)
		}
		releaseHandshake()
		writeCommandFrame(t, conn, commandStartedFrame(frame))
		call := waitCommandCall(t, answer)
		if call.status != 201 || !strings.Contains(string(call.body), `"state":"running"`) {
			t.Fatalf("run_command %d %s", call.status, call.body)
		}
	}
}

func commandNotes(t *testing.T, f *fixture, agentID string) int {
	t.Helper()
	var count int64
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		// The store's transaction offers Exec only: a no-op update counts the rows it matches.
		result, err := tx.Exec(`UPDATE note SET wake_reason=wake_reason WHERE agent_id=? AND wake_reason='command_finished'`, agentID)
		if err != nil {
			return err
		}
		count, err = result.RowsAffected()
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return int(count)
}

// A context clear or a harness switch moves the agent's generation on while its command keeps running. The command's end still belongs to
// that agent and this machine, so it is recorded and wakes the agent, instead of being refused as stale forever (the job would stay
// running, count against the agent's cap and be impossible to cancel).
func TestCommandEndIsAcceptedAfterAGenerationChange(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	agent, key := f.createToolAgent(t, "role_worker_default")
	conn := f.dialCommandMachine(t, nil, nil)
	answer, run := f.startCommandCall(t, conn, key, "gen-change")
	writeCommandFrame(t, conn, commandStartedFrame(run))
	call := waitCommandCall(t, answer)
	if call.status != 201 || !strings.Contains(string(call.body), `"state":"running"`) {
		t.Fatalf("run_command %d %s", call.status, call.body)
	}
	if _, err := f.exec(`UPDATE agent SET generation=generation+1 WHERE id=?`, agent.ID); err != nil {
		t.Fatal(err)
	}
	writeCommandFrame(t, conn, commandEndedFrame(run, run.Generation, 0))
	waitCommandAck(t, conn, run.JobID)
	job, err := f.db.CommandJobByAnyAgent(t.Context(), run.JobID)
	if err != nil || job.State != "done" || job.ExitCode == nil || *job.ExitCode != 0 {
		t.Fatalf("job %+v err=%v", job, err)
	}
	if commandNotes(t, f, agent.ID) != 1 {
		t.Fatal("the agent was not woken by its command's end")
	}
}

// Another machine cannot report the end of a job that is not its own.
func TestCommandEndFromAnotherMachineIsRefused(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	agent, key := f.createToolAgent(t, "role_worker_default")
	conn := f.dialCommandMachine(t, nil, nil)
	answer, run := f.startCommandCall(t, conn, key, "other-machine")
	writeCommandFrame(t, conn, commandStartedFrame(run))
	if call := waitCommandCall(t, answer); call.status != 201 {
		t.Fatalf("run_command %d %s", call.status, call.body)
	}
	if _, err := f.exec(`UPDATE command_job SET machine_id='mch_elsewhere' WHERE id=?`, run.JobID); err != nil {
		t.Fatal(err)
	}
	writeCommandFrame(t, conn, commandEndedFrame(run, run.Generation, 0))
	frame := readCommandFrame(t, conn, func(frame protocol.Frame) bool {
		return (frame.Type == protocol.Ack && frame.Level == "command_exit") || frame.Type == protocol.Error
	})
	if frame.Type != protocol.Error || frame.Code != "forbidden" {
		t.Fatalf("a foreign job's end must be refused: %+v", frame)
	}
	if job, err := f.db.CommandJobByAnyAgent(t.Context(), run.JobID); err != nil || job.State != "running" || commandNotes(t, f, agent.ID) != 0 {
		t.Fatalf("job %+v err=%v", job, err)
	}
}

// A very fast command can end before its start is recorded: the supervisor's wait goroutine reports the end before the frame loop answers
// the run. The call still succeeds, with the job as it is now.
func TestFastCommandEndBeforeItsStartStillSucceeds(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	agent, key := f.createToolAgent(t, "role_worker_default")
	conn := f.dialCommandMachine(t, nil, nil)
	answer, run := f.startCommandCall(t, conn, key, "fast")
	writeCommandFrame(t, conn, commandEndedFrame(run, run.Generation, 0))
	waitCommandAck(t, conn, run.JobID)
	writeCommandFrame(t, conn, commandStartedFrame(run))
	call := waitCommandCall(t, answer)
	if call.status != 201 {
		t.Fatalf("run_command %d %s", call.status, call.body)
	}
	var job store.CommandJob
	if err := json.Unmarshal(call.body, &job); err != nil || job.State != "done" || job.VisibleLogPath == "" {
		t.Fatalf("job %+v err=%v", job, err)
	}
	if commandNotes(t, f, agent.ID) != 1 {
		t.Fatal("the agent was not woken by its command's end")
	}
}

// A run the machine never answered (it went away) is not a refusal: the job stays queued, the call says the start is unconfirmed, and the
// machine's next hello settles it. A job the machine runs becomes running and its end is still recorded; one it never started fails and
// wakes the agent; a running job it knows nothing of is lost.
func TestUnansweredCommandStartIsSettledByTheNextHello(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	agent, key := f.createToolAgent(t, "role_worker_default")
	conn := f.dialCommandMachine(t, nil, nil)
	answer, ran := f.startCommandCall(t, conn, key, "ran")
	answerNever, never := f.startCommandCall(t, conn, key, "never")
	_ = conn.Close(websocket.StatusNormalClosure, "")
	for _, pending := range []chan commandCall{answer, answerNever} {
		call := waitCommandCall(t, pending)
		if call.status != 202 || !strings.Contains(string(call.body), `"start_unconfirmed":true`) || !strings.Contains(string(call.body), `"state":"queued"`) {
			t.Fatalf("an unanswered start must not be a refusal: %d %s", call.status, call.body)
		}
	}
	conn = f.dialCommandMachine(t, []protocol.CommandOpen{{JobID: ran.JobID, AgentID: agent.ID, Pid: 42, StartedAt: "2026-11-19T10:00:00.000000000Z"},
		{JobID: never.JobID, AgentID: agent.ID, Pid: 43}}, nil)
	for _, id := range []string{ran.JobID, never.JobID} {
		if job, err := f.db.CommandJobByAnyAgent(t.Context(), id); err != nil || job.State != "running" {
			t.Fatalf("a job the machine runs is running: %+v err=%v", job, err)
		}
	}
	// Then its supervisor loses one of them (a new journal, say): that running job can never be reported now.
	_ = conn.Close(websocket.StatusNormalClosure, "")
	conn = f.dialCommandMachine(t, []protocol.CommandOpen{{JobID: ran.JobID, AgentID: agent.ID, Pid: 42}}, nil)
	if job, err := f.db.CommandJobByAnyAgent(t.Context(), never.JobID); err != nil || job.State != "lost" {
		t.Fatalf("a running job the machine no longer knows is lost: %+v err=%v", job, err)
	}
	writeCommandFrame(t, conn, commandEndedFrame(ran, ran.Generation, 3))
	waitCommandAck(t, conn, ran.JobID)
	if job, err := f.db.CommandJobByAnyAgent(t.Context(), ran.JobID); err != nil || job.State != "done" || job.ExitCode == nil || *job.ExitCode != 3 {
		t.Fatalf("the late end was not recorded: %+v err=%v", job, err)
	}

	answer, unknown := f.startCommandCall(t, conn, key, "unknown")
	_ = conn.Close(websocket.StatusNormalClosure, "")
	if call := waitCommandCall(t, answer); call.status != 202 {
		t.Fatalf("run_command %d %s", call.status, call.body)
	}
	// Old enough that its run request cannot still be in flight.
	backdateCommand(t, f, unknown.JobID, 2*time.Minute)
	f.dialCommandMachine(t, nil, nil)
	if job, err := f.db.CommandJobByAnyAgent(t.Context(), unknown.JobID); err != nil || job.State != "failed" || job.Error == "" {
		t.Fatalf("a job the machine never started fails: %+v err=%v", job, err)
	}
	if got := commandNotes(t, f, agent.ID); got != 3 {
		t.Fatalf("each settled job wakes the agent once: %d notes", got)
	}
}

// A job cancelled while its start was unconfirmed is killed when the machine turns out to run it: on a late start, and on the next hello.
func TestCommandCancelledBeforeItsConfirmedStartIsKilled(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	_, key := f.createToolAgent(t, "role_worker_default")
	conn := f.dialCommandMachine(t, nil, nil)
	answer, run := f.startCommandCall(t, conn, key, "cancel-late")
	cancelResp := f.toolPost(t, "/api/agent/commands/"+run.JobID+"/cancel", key, "cancel-1", map[string]any{})
	cancelResp.Body.Close()
	if cancelResp.StatusCode != 200 {
		t.Fatalf("cancel %d", cancelResp.StatusCode)
	}
	writeCommandFrame(t, conn, commandStartedFrame(run))
	kill := readCommandFrame(t, conn, func(frame protocol.Frame) bool { return frame.Type == protocol.CommandCancel })
	if kill.JobID != run.JobID {
		t.Fatalf("cancel frame %+v", kill)
	}
	if call := waitCommandCall(t, answer); call.status != 201 || !strings.Contains(string(call.body), `"state":"cancelled"`) {
		t.Fatalf("run_command %d %s", call.status, call.body)
	}
	_ = conn.Close(websocket.StatusNormalClosure, "")
	conn = f.dialCommandMachine(t, []protocol.CommandOpen{{JobID: run.JobID, AgentID: run.AgentID, Pid: 42}}, nil)
	kill = readCommandFrame(t, conn, func(frame protocol.Frame) bool { return frame.Type == protocol.CommandCancel })
	if kill.JobID != run.JobID {
		t.Fatalf("cancel frame after hello %+v", kill)
	}
}

func backdateCommand(t *testing.T, f *fixture, jobID string, age time.Duration) {
	t.Helper()
	created := time.Now().UTC().Add(-age).Format(commandTimeLayout)
	if _, err := f.exec(`UPDATE command_job SET created_at=? WHERE id=?`, created, jobID); err != nil {
		t.Fatal(err)
	}
}

// A hello that arrives while a run request is still in flight on the connection it replaces does not fail that young job: the machine
// may be starting it right now. Its reported end is recorded as usual.
func TestHelloDuringAnInFlightRunLeavesTheJobQueued(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	agent, key := f.createToolAgent(t, "role_worker_default")
	old := f.dialCommandMachine(t, nil, nil)
	answer, run := f.startCommandCall(t, old, key, "in-flight")
	conn := f.dialCommandMachine(t, nil, nil) // the old connection's run is unanswered, and the hello does not list it
	if call := waitCommandCall(t, answer); call.status != 202 {
		t.Fatalf("run_command %d %s", call.status, call.body)
	}
	if job, err := f.db.CommandJobByAnyAgent(t.Context(), run.JobID); err != nil || job.State != "queued" {
		t.Fatalf("a job whose run may still be in flight must not be failed: %+v err=%v", job, err)
	}
	writeCommandFrame(t, conn, commandEndedFrame(run, run.Generation, 0))
	waitCommandAck(t, conn, run.JobID)
	if job, err := f.db.CommandJobByAnyAgent(t.Context(), run.JobID); err != nil || job.State != "done" {
		t.Fatalf("job %+v err=%v", job, err)
	}
	if commandNotes(t, f, agent.ID) != 1 {
		t.Fatal("the agent was not woken")
	}
}

// The sweep fails an unconfirmed job once its run request went out on a connection since replaced, or once it is older than any request
// could be. The failure is inferred, so a late end from the machine still replaces it with the real outcome.
func TestSweepFailsAnUnconfirmedJobAndAReportedEndCorrectsIt(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	agent, key := f.createToolAgent(t, "role_worker_default")
	old := f.dialCommandMachine(t, nil, nil)
	answer, run := f.startCommandCall(t, old, key, "swept")
	conn := f.dialCommandMachine(t, nil, nil)
	if call := waitCommandCall(t, answer); call.status != 202 {
		t.Fatalf("run_command %d %s", call.status, call.body)
	}
	if err := f.srv.sweepUnconfirmedCommands(t.Context()); err != nil {
		t.Fatal(err)
	}
	if job, _ := f.db.CommandJobByAnyAgent(t.Context(), run.JobID); job.State != "queued" {
		t.Fatalf("a job inside the window is left alone: %+v", job)
	}
	backdateCommand(t, f, run.JobID, 2*time.Minute)
	if err := f.srv.sweepUnconfirmedCommands(t.Context()); err != nil {
		t.Fatal(err)
	}
	if job, _ := f.db.CommandJobByAnyAgent(t.Context(), run.JobID); job.State != "failed" {
		t.Fatalf("a job sent on a replaced connection fails: %+v", job)
	}
	writeCommandFrame(t, conn, commandEndedFrame(run, run.Generation, 4))
	waitCommandAck(t, conn, run.JobID)
	if job, _ := f.db.CommandJobByAnyAgent(t.Context(), run.JobID); job.State != "done" || job.ExitCode == nil || *job.ExitCode != 4 || job.Error != "" {
		t.Fatalf("the reported end must replace the inferred failure: %+v", job)
	}
	// The inferred failure woke the agent once with a note that said the command was never started: the real end rewrites that one
	// note in place and wakes nobody again.
	if got := commandNotes(t, f, agent.ID); got != 1 {
		t.Fatalf("the inferred failure wakes the agent once and the real end amends its note in place: %d", got)
	}
	amended, _ := f.db.CommandJobByAnyAgent(t.Context(), run.JobID)
	if amended.NoteMessageID == "" {
		t.Fatal("the amended completion note is missing")
	}
	var body string
	if err := f.db.DoctorReadDB().QueryRow(`SELECT body FROM message WHERE id=?`, amended.NoteMessageID).Scan(&body); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, "finished (exit 4") || strings.Contains(body, "was never started") {
		t.Fatalf("the real end must rewrite the inferred note in place: %q", body)
	}

	// On the connection it was sent on, a job is failed only past the longest any request could take.
	answer, slow := f.startCommandCall(t, conn, key, "slow")
	f.srv.machineMu.Lock()
	machine := f.srv.machines[f.machineID]
	f.srv.machineMu.Unlock()
	machine.connectedAt.Store(time.Now().Add(-time.Hour).UnixNano())
	backdateCommand(t, f, slow.JobID, 2*time.Minute)
	if err := f.srv.sweepUnconfirmedCommands(t.Context()); err != nil {
		t.Fatal(err)
	}
	if job, _ := f.db.CommandJobByAnyAgent(t.Context(), slow.JobID); job.State != "queued" {
		t.Fatalf("a job still on its own connection waits: %+v", job)
	}
	backdateCommand(t, f, slow.JobID, store.CommandUnconfirmedMax+time.Minute)
	if err := f.srv.sweepUnconfirmedCommands(t.Context()); err != nil {
		t.Fatal(err)
	}
	if job, _ := f.db.CommandJobByAnyAgent(t.Context(), slow.JobID); job.State != "failed" {
		t.Fatalf("a job past the longest wait fails: %+v", job)
	}
	writeCommandFrame(t, conn, commandStartedFrame(slow))
	if call := waitCommandCall(t, answer); call.status != 201 || !strings.Contains(string(call.body), `"state":"running"`) {
		t.Fatalf("a late start revives the job: %d %s", call.status, call.body)
	}
}

// Cancelling a job whose start is unconfirmed sends the machine a cancel too, and when the command had already finished, its real end
// replaces the cancel.
func TestCancelOfAnUnconfirmedJobKeepsItsRealEnd(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	agent, key := f.createToolAgent(t, "role_worker_default")
	conn := f.dialCommandMachine(t, nil, nil)
	answer, run := f.startCommandCall(t, conn, key, "finished-first")
	cancelResp := f.toolPost(t, "/api/agent/commands/"+run.JobID+"/cancel", key, "cancel-1", map[string]any{})
	cancelResp.Body.Close()
	if cancelResp.StatusCode != 200 {
		t.Fatalf("cancel %d", cancelResp.StatusCode)
	}
	if kill := readCommandFrame(t, conn, func(frame protocol.Frame) bool { return frame.Type == protocol.CommandCancel }); kill.JobID != run.JobID {
		t.Fatalf("cancel frame %+v", kill)
	}
	// The command had ended before the cancel reached it: its end arrives first, then its (late) start.
	writeCommandFrame(t, conn, commandEndedFrame(run, run.Generation, 0))
	waitCommandAck(t, conn, run.JobID)
	writeCommandFrame(t, conn, commandStartedFrame(run))
	if call := waitCommandCall(t, answer); call.status != 201 {
		t.Fatalf("run_command %d %s", call.status, call.body)
	}
	job, err := f.db.CommandJobByAnyAgent(t.Context(), run.JobID)
	if err != nil || job.State != "done" || job.ExitCode == nil || *job.ExitCode != 0 || job.Error != "" {
		t.Fatalf("the real end must replace the cancel: %+v err=%v", job, err)
	}
	if commandNotes(t, f, agent.ID) != 1 {
		t.Fatal("the real end must wake the agent")
	}
}

// A Docker agent whose launcher lacks run_command: the machine refuses the start, and run_command answers 409 command_refused with the
// machine's message (what to update), the job failed and nobody woken. The run frame names the agent's tool and variant, so an agent
// without a launcher record still runs through its Docker harness.
func TestDockerCommandRefusedByTheMachineIs409(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	agent, key := f.createToolAgent(t, "role_worker_default")
	conn := f.dialCommandMachine(t, nil, nil)
	answer, run := f.startCommandCall(t, conn, key, "docker-refused")
	if run.Command.Tool == "" || run.Command.Variant == "" {
		t.Fatalf("the run frame does not name the agent's harness: %+v", run.Command)
	}
	refusal := "a command outside a turn for an agent in Docker needs a Docker launcher with the run_command feature"
	writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.CommandStarted, ReqID: run.ReqID, JobID: run.JobID,
		AgentID: run.AgentID, Generation: run.Generation, Result: "error", Message: refusal})
	call := waitCommandCall(t, answer)
	if call.status != 409 || !strings.Contains(string(call.body), `"command_refused"`) || !strings.Contains(string(call.body), "run_command feature") {
		t.Fatalf("run_command %d %s", call.status, call.body)
	}
	if job, err := f.db.CommandJobByAnyAgent(t.Context(), run.JobID); err != nil || job.State != "failed" || commandNotes(t, f, agent.ID) != 0 {
		t.Fatalf("job %+v err=%v", job, err)
	}
}

// How a Docker command's end is recorded: a launcher refusal (an old image) fails the job with its message and no exit code, and a kill
// the launcher could not confirm is cancelled_unconfirmed even when the kill was the timeout.
func TestDockerCommandEndsRefusedAndUnconfirmed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		exit  func(*protocol.CommandExit)
		state string
		error string
	}{
		{"refused", func(e *protocol.CommandExit) { e.Refused = "the command never ran: rebuild the harness image" }, "failed", "rebuild the harness image"},
		{"unconfirmed cancel", func(e *protocol.CommandExit) { e.Killed, e.Unconfirmed = true, true }, "cancelled_unconfirmed", ""},
		{"unconfirmed timeout", func(e *protocol.CommandExit) { e.Killed, e.TimedOut, e.Unconfirmed = true, true, true }, "cancelled_unconfirmed", "timeout"},
		{"confirmed cancel", func(e *protocol.CommandExit) { e.Killed = true }, "cancelled", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			f.seed()
			agent, key := f.createToolAgent(t, "role_worker_default")
			conn := f.dialCommandMachine(t, nil, nil)
			answer, run := f.startCommandCall(t, conn, key, "docker-end")
			writeCommandFrame(t, conn, commandStartedFrame(run))
			if call := waitCommandCall(t, answer); call.status != 201 {
				t.Fatalf("run_command %d %s", call.status, call.body)
			}
			frame := commandEndedFrame(run, run.Generation, 126)
			tc.exit(frame.CommandExit)
			writeCommandFrame(t, conn, frame)
			waitCommandAck(t, conn, run.JobID)
			job, err := f.db.CommandJobByAnyAgent(t.Context(), run.JobID)
			if err != nil || job.State != tc.state || !strings.Contains(job.Error, tc.error) {
				t.Fatalf("job %+v err=%v", job, err)
			}
			if tc.name == "refused" && job.ExitCode != nil {
				t.Fatalf("a refusal is not the command's exit code: %+v", job)
			}
			if commandNotes(t, f, agent.ID) != 1 {
				t.Fatal("the agent was not woken")
			}
		})
	}
}

// A docker-variant agent's command is never sent to a supervisor that does not run commands in a container: an older one would ignore the
// variant and run it on the host. run_command answers 409 command_refused with the update to make; a current supervisor gets the frame.
func TestDockerVariantCommandNeedsAContainerCapableSupervisor(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	agent, key := f.createToolAgent(t, "role_worker_default")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE agent SET variant='docker',launcher_id=NULL WHERE id=?`, agent.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	conn := f.dialCommandMachineCaps(t, nil, nil, false)
	resp := f.toolPost(t, "/api/agent/commands", key, "docker-old-supervisor", map[string]any{"cmd": "make test", "room_id": f.room.ID})
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 409 || !strings.Contains(string(body), `"command_refused"`) || !strings.Contains(string(body), "supports_container_commands") {
		t.Fatalf("run_command %d %s", resp.StatusCode, body)
	}
	if commandNotes(t, f, agent.ID) != 0 {
		t.Fatal("a refused start woke the agent")
	}
	_ = conn.CloseNow()
	// The same agent on a supervisor that runs commands in a container gets the run frame, naming its variant.
	conn = f.dialCommandMachineCaps(t, nil, nil, true)
	answer, run := f.startCommandCall(t, conn, key, "docker-new-supervisor")
	if run.Command.Variant != "docker" {
		t.Fatalf("run frame %+v", run.Command)
	}
	writeCommandFrame(t, conn, commandStartedFrame(run))
	if call := waitCommandCall(t, answer); call.status != 201 {
		t.Fatalf("run_command %d %s", call.status, call.body)
	}
}

// A command its supervisor ended on its way out, being replaced, is recorded cancelled with exit code -1 and the reason, and wakes its
// agent, which can run it again on the new supervisor.
func TestCommandEndedBySupervisorReplacementWakesTheAgent(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	agent, key := f.createToolAgent(t, "role_worker_default")
	conn := f.dialCommandMachine(t, nil, nil)
	answer, run := f.startCommandCall(t, conn, key, "replaced")
	writeCommandFrame(t, conn, commandStartedFrame(run))
	if call := waitCommandCall(t, answer); call.status != 201 {
		t.Fatalf("run_command %d %s", call.status, call.body)
	}
	frame := commandEndedFrame(run, run.Generation, -1)
	frame.CommandExit.Killed, frame.CommandExit.Reason = true, protocol.CommandEndSupervisorReplaced
	writeCommandFrame(t, conn, frame)
	waitCommandAck(t, conn, run.JobID)
	job, err := f.db.CommandJobByAnyAgent(t.Context(), run.JobID)
	if err != nil || job.State != "cancelled" || job.ExitCode == nil || *job.ExitCode != -1 ||
		!strings.HasPrefix(job.Error, protocol.CommandEndSupervisorReplaced+": ") {
		t.Fatalf("job %+v err=%v", job, err)
	}
	if commandNotes(t, f, agent.ID) != 1 {
		t.Fatal("the agent was not woken by its command's end")
	}
}

// The tail of a command's end is redacted again here: a supervisor older than this server (or one with a shorter list) may have let a
// secret through, and the tail is stored and shown in the agent's wake note.
func TestCommandEndTailIsRedactedAgainOnTheServer(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	_, key := f.createToolAgent(t, "role_worker_default")
	conn := f.dialCommandMachine(t, nil, nil)
	answer, run := f.startCommandCall(t, conn, key, "tail-redaction")
	writeCommandFrame(t, conn, commandStartedFrame(run))
	if call := waitCommandCall(t, answer); call.status != 201 {
		t.Fatalf("run_command %d %s", call.status, call.body)
	}
	frame := commandEndedFrame(run, run.Generation, 0)
	frame.CommandExit.Tail = "deployed with amp_0123456789abcdefABCD and STRIPE_KEY=stripe-live-value-1"
	writeCommandFrame(t, conn, frame)
	waitCommandAck(t, conn, run.JobID)
	job, err := f.db.CommandJobByAnyAgent(t.Context(), run.JobID)
	if err != nil {
		t.Fatal(err)
	}
	messages, err := f.db.ListMessagesLatest(t.Context(), job.RoomID, 10)
	if err != nil {
		t.Fatal(err)
	}
	seen := false
	for _, message := range messages {
		if strings.Contains(message.Body, "deployed with") {
			seen = true
			if strings.Contains(message.Body, "amp_0123") || strings.Contains(message.Body, "stripe-live-value-1") {
				t.Fatalf("the wake note carries a secret: %s", message.Body)
			}
		}
	}
	if !seen {
		t.Fatal("no wake note carried the tail")
	}
}

// A command whose process the supervisor that took over found gone without an exit marker is recorded lost, with exit code -1 and the
// lost_in_swap reason, and wakes its agent.
func TestCommandLostInASwapWakesTheAgent(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	agent, key := f.createToolAgent(t, "role_worker_default")
	conn := f.dialCommandMachine(t, nil, nil)
	answer, run := f.startCommandCall(t, conn, key, "lost-in-swap")
	writeCommandFrame(t, conn, commandStartedFrame(run))
	if call := waitCommandCall(t, answer); call.status != 201 {
		t.Fatalf("run_command %d %s", call.status, call.body)
	}
	frame := commandEndedFrame(run, run.Generation, -1)
	frame.CommandExit.Lost, frame.CommandExit.Reason = true, protocol.CommandEndLostInSwap
	writeCommandFrame(t, conn, frame)
	waitCommandAck(t, conn, run.JobID)
	job, err := f.db.CommandJobByAnyAgent(t.Context(), run.JobID)
	if err != nil || job.State != "lost" || job.ExitCode == nil || *job.ExitCode != -1 ||
		!strings.HasPrefix(job.Error, protocol.CommandEndLostInSwap+": ") {
		t.Fatalf("job %+v err=%v", job, err)
	}
	if commandNotes(t, f, agent.ID) != 1 {
		t.Fatal("the agent was not woken by its command's end")
	}
}

// A turn served from one of the agent's chats (between agents) may start a command: it runs in the agent's own checkout, and its end wakes
// the agent in that chat.
func TestCommandFromAnAgentChatTurnRunsInTheCheckout(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	agent, key := f.createToolAgent(t, "role_worker_default")
	peer, _ := f.createToolAgentNamed(t, "role_worker_default", "chatpeer")
	var chat store.Room
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		var err error
		chat, _, err = tx.OpenAgentDM(agent.ID, peer.ID, agent.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES ('ses_cmd',?,0,'fresh_with_history',?)`,
			agent.ID, "2026-01-01T00:00:00.000Z"); err != nil {
			return err
		}
		_, err := tx.RecordTurn(store.Turn{AgentID: agent.ID, SessionID: "ses_cmd", Generation: 0, RoomID: chat.ID,
			Attempt: 1, Mode: "normal", Exec: "running"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	conn := f.dialCommandMachine(t, nil, nil)
	answer := make(chan commandCall, 1)
	go func() {
		resp := f.toolPost(t, "/api/agent/commands", key, "cmd-dm-1", map[string]any{"cmd": "go test ./..."})
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		answer <- commandCall{resp.StatusCode, body}
	}()
	run := readCommandFrame(t, conn, func(frame protocol.Frame) bool { return frame.Type == protocol.CommandRun })
	if run.Command == nil || run.AgentID != agent.ID || run.Command.CheckoutPath != "/tmp/toolbox" {
		t.Fatalf("run frame %+v", run)
	}
	writeCommandFrame(t, conn, commandStartedFrame(run))
	call := waitCommandCall(t, answer)
	if call.status != 201 {
		t.Fatalf("run_command %d %s", call.status, call.body)
	}
	var job store.CommandJob
	if err := json.Unmarshal(call.body, &job); err != nil {
		t.Fatal(err)
	}
	if job.RoomID != chat.ID || job.ProjectID != f.project.ID {
		t.Fatalf("job room/project %s/%s", job.RoomID, job.ProjectID)
	}
	writeCommandFrame(t, conn, commandEndedFrame(run, 0, 0))
	waitCommandAck(t, conn, job.ID)
	if commandNotes(t, f, agent.ID) != 1 {
		t.Fatal("the agent was not woken by its command's end")
	}
	var inChat int64
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		result, err := tx.Exec(`UPDATE message SET body=body WHERE room_id=? AND author_kind='system'`, chat.ID)
		if err != nil {
			return err
		}
		inChat, err = result.RowsAffected()
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if inChat != 1 {
		t.Fatalf("the wake note did not land in the chat: %d system messages", inChat)
	}
}

// A private chat of another project is refused, with what is wrong and what to do.
func TestCommandFromAnotherProjectsChatIsRefused(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	_, key := f.createToolAgent(t, "role_worker_default")
	project, _ := f.otherProjectAgent(t)
	var theirChat store.Room
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		var err error
		theirChat, err = tx.CreateRoom(store.Room{ProjectID: project.ID, Kind: "dm", DMKey: "users:usr_owner:usr_nobody",
			Title: "theirs", CreatedBy: "test"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	resp := f.toolPost(t, "/api/agent/commands", key, "cmd-foreign-1", map[string]any{"cmd": "go test ./...", "room_id": theirChat.ID})
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 403 || !strings.Contains(string(body), "not a member") || !strings.Contains(string(body), "your project's chats") {
		t.Fatalf("a chat of another project must be refused with what to do: %d %s", resp.StatusCode, body)
	}
}

// A real chat between agents of two projects (lead to lead, worker to another project's lead) is refused: the completion note would move one
// project's output into a room the other project's agent reads.
func TestCommandFromACrossProjectAgentChatIsRefused(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	agent, key := f.createToolAgent(t, "role_worker_default")
	_, peer := f.otherProjectAgent(t)
	var chat store.Room
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		var err error
		chat, _, err = tx.OpenAgentDM(agent.ID, peer.ID, agent.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	resp := f.toolPost(t, "/api/agent/commands", key, "cmd-cross-1", map[string]any{"cmd": "go test ./...", "room_id": chat.ID})
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 403 || !strings.Contains(string(body), "another project's agent") {
		t.Fatalf("a cross-project agent chat must be refused with why: %d %s", resp.StatusCode, body)
	}
}

// The run frame tells the supervisor whether the calling agent's role holds cap_is_lead (the same source a turn's delivery names), so a
// lead's run_command job can be exempt from the main-checkout git guard the way its turns are; a worker's or dispatcher's job carries no
// flag and stays guarded.
func TestCommandRunCarriesTheLeadFlagFromTheRole(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	lead, leadKey := f.createToolAgentNamed(t, "role_leader_default", "cmdlead")
	worker, workerKey := f.createToolAgentNamed(t, "role_worker_default", "cmdworker")
	conn := f.dialCommandMachine(t, nil, nil)
	leadAnswer, leadRun := f.startCommandCall(t, conn, leadKey, "lead-flag")
	if leadRun.Command == nil || !leadRun.Command.AgentIsLead {
		t.Fatalf("a lead's run frame carries no lead flag: %+v", leadRun.Command)
	}
	writeCommandFrame(t, conn, commandStartedFrame(leadRun))
	if call := waitCommandCall(t, leadAnswer); call.status != 201 {
		t.Fatalf("lead run_command %d %s", call.status, call.body)
	}
	workerAnswer, workerRun := f.startCommandCall(t, conn, workerKey, "worker-flag")
	if workerRun.Command == nil || workerRun.Command.AgentIsLead {
		t.Fatalf("a worker's run frame carries the lead flag: %+v", workerRun.Command)
	}
	writeCommandFrame(t, conn, commandStartedFrame(workerRun))
	if call := waitCommandCall(t, workerAnswer); call.status != 201 {
		t.Fatalf("worker run_command %d %s", call.status, call.body)
	}
	_ = lead
	_ = worker
}

// A running job its supervisor does not know (its end was lost on a live connection) is closed as lost by a cancel: the agent is woken and the
// job no longer counts toward its two-command limit. A supervisor that still answers a plain error keeps the old 409.
func TestCancelOfAJobTheSupervisorDoesNotKnowClosesItAsLost(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	agent, key := f.createToolAgent(t, "role_worker_default")
	conn := f.dialCommandMachine(t, nil, nil)
	jobs := make([]protocol.Frame, 0, 2)
	for _, name := range []string{"ghost-1", "ghost-2"} {
		answer, run := f.startCommandCall(t, conn, key, name)
		writeCommandFrame(t, conn, commandStartedFrame(run))
		if call := waitCommandCall(t, answer); call.status != 201 {
			t.Fatalf("run_command %d %s", call.status, call.body)
		}
		jobs = append(jobs, run)
	}
	resp := f.toolPost(t, "/api/agent/commands", key, "over-limit", map[string]any{"cmd": "make test", "room_id": f.room.ID})
	resp.Body.Close()
	if resp.StatusCode != 409 {
		t.Fatalf("a third command must hit the limit: %d", resp.StatusCode)
	}
	cancel := func(job protocol.Frame, requestKey, result string) int {
		status := make(chan int, 1)
		go func() {
			resp := f.toolPost(t, "/api/agent/commands/"+job.JobID+"/cancel", key, requestKey, map[string]any{})
			resp.Body.Close()
			status <- resp.StatusCode
		}()
		frame := readCommandFrame(t, conn, func(frame protocol.Frame) bool { return frame.Type == protocol.CommandCancel })
		writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.CommandCancelResult, ReqID: frame.ReqID, JobID: job.JobID,
			Result: result, Message: "no such command is running here"})
		return <-status
	}
	// An older supervisor says "error": the job stays as it is.
	if got := cancel(jobs[0], "cancel-old", "error"); got != 409 {
		t.Fatalf("plain error cancel %d", got)
	}
	if job, _ := f.db.CommandJobByAnyAgent(t.Context(), jobs[0].JobID); job.State != "running" {
		t.Fatalf("job %+v", job)
	}
	if got := cancel(jobs[0], "cancel-new", protocol.CommandCancelNotRunning); got != 200 {
		t.Fatalf("not_running cancel %d", got)
	}
	job, err := f.db.CommandJobByAnyAgent(t.Context(), jobs[0].JobID)
	if err != nil || job.State != "lost" || job.ExitCode != nil || job.Error == "" {
		t.Fatalf("job %+v err=%v", job, err)
	}
	if commandNotes(t, f, agent.ID) != 1 {
		t.Fatal("the owner must be woken")
	}
	// The command had just ended when the supervisor said it was not running: its end arrives late, replaces the inferred lost with the
	// real outcome, rewrites the one completion note in place and wakes the agent no second time.
	writeCommandFrame(t, conn, commandEndedFrame(jobs[0], jobs[0].Generation, 0))
	waitCommandAck(t, conn, jobs[0].JobID)
	job, _ = f.db.CommandJobByAnyAgent(t.Context(), jobs[0].JobID)
	if job.State != "done" || job.ExitCode == nil || *job.ExitCode != 0 {
		t.Fatalf("a late end must replace the inferred lost with the real outcome: %+v", job)
	}
	if commandNotes(t, f, agent.ID) != 1 {
		t.Fatal("a late end must not wake the agent again")
	}
	// A replay of the cancel call (the same request key) finds the job terminal first: it returns the live row instead of hunting for a
	// supervisor answer that will never come, and the machine sees no second cancel frame.
	retryBody, _ := json.Marshal(map[string]any{})
	retry, err := http.NewRequest(http.MethodPost, f.http.URL+"/api/agent/commands/"+jobs[0].JobID+"/cancel", bytes.NewReader(retryBody))
	if err != nil {
		t.Fatal(err)
	}
	retry.Header.Set("Authorization", "Bearer "+key)
	retry.Header.Set("Content-Type", "application/json")
	retry.Header.Set("Idempotency-Key", "cancel-new")
	resp, err = http.DefaultClient.Do(retry)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"state":"done"`) {
		t.Fatalf("the retry must return the live terminal row: %d %s", resp.StatusCode, body)
	}
	answer, run := f.startCommandCall(t, conn, key, "after-free")
	writeCommandFrame(t, conn, commandStartedFrame(run))
	if call := waitCommandCall(t, answer); call.status != 201 {
		t.Fatalf("the freed slot must take a command: %d %s", call.status, call.body)
	}
}

// A `lost` the machine itself reported is as final as any other reported end: the row reads inferred=false and a later end for the job
// changes nothing and wakes nobody.
func TestMachineReportedLostStaysTerminal(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	agent, key := f.createToolAgent(t, "role_worker_default")
	conn := f.dialCommandMachine(t, nil, nil)
	answer, run := f.startCommandCall(t, conn, key, "gone")
	writeCommandFrame(t, conn, commandStartedFrame(run))
	if call := waitCommandCall(t, answer); call.status != 201 {
		t.Fatalf("run_command %d %s", call.status, call.body)
	}
	lost := commandEndedFrame(run, run.Generation, 1)
	lost.CommandExit.Lost = true
	writeCommandFrame(t, conn, lost)
	waitCommandAck(t, conn, run.JobID)
	job, err := f.db.CommandJobByAnyAgent(t.Context(), run.JobID)
	if err != nil || job.State != "lost" || job.Inferred {
		t.Fatalf("a machine-reported lost must not read inferred: %+v err=%v", job, err)
	}
	late := commandEndedFrame(run, run.Generation, 0)
	late.CommandExit.Lost = false
	writeCommandFrame(t, conn, late)
	waitCommandAck(t, conn, run.JobID)
	if job, _ = f.db.CommandJobByAnyAgent(t.Context(), run.JobID); job.State != "lost" || job.Inferred {
		t.Fatalf("a later end must not replace a machine-reported lost: %+v", job)
	}
	if commandNotes(t, f, agent.ID) != 1 {
		t.Fatal("the replacement must not wake the agent again")
	}
}

// A lead or dispatcher may cancel any job of its project and the room is told who did; a worker may not cancel another worker's job.
func TestLeadOrDispatcherCancelsAnotherAgentsCommand(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	// The dispatcher owns the stuck worker it spawned; a person-spawned
	// worker has no durable owner and only the lead or the people manage it.
	dispatcher, dispatcherKey := f.createToolAgentNamed(t, "role_dispatcher_default", "thedispatcher")
	owner, ownerKey := f.createToolAgentNamed(t, "role_worker_default", "stuckworker", dispatcher.ID)
	_, otherKey := f.createToolAgentNamed(t, "role_worker_default", "otherworker")
	_, leadKey := f.createToolAgentNamed(t, "role_leader_default", "thelead")
	if _, err := f.exec(`UPDATE project SET team_flow_key='leader-dispatcher' WHERE id=?`, f.project.ID); err != nil {
		t.Fatal(err)
	}
	conn := f.dialCommandMachine(t, nil, nil)
	cancelBy := func(key, jobID, requestKey string) (int, string) {
		resp := f.toolPost(t, "/api/agent/commands/"+jobID+"/cancel", key, requestKey, map[string]any{})
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body)
	}
	notices := func(slug string) int {
		var count int
		rows, err := f.db.ListMessagesLatest(t.Context(), f.room.ID, 200)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range rows {
			if m.AuthorKind == "system" && strings.Contains(m.Body, "was cancelled by "+slug) {
				count++
			}
		}
		return count
	}
	_, run := f.startCommandCall(t, conn, ownerKey, "stuck-1")
	if status, body := cancelBy(otherKey, run.JobID, "c-worker"); status != 404 {
		t.Fatalf("a worker cancelling another worker's job: %d %s", status, body)
	}
	if job, _ := f.db.CommandJobByAnyAgent(t.Context(), run.JobID); job.State == "cancelled" {
		t.Fatal("the refused cancel ended the job")
	}
	if notices("otherworker") != 0 {
		t.Fatal("a refused cancel posted a notice")
	}
	if status, body := cancelBy(leadKey, run.JobID, "c-lead"); status != 200 || !strings.Contains(body, `"state":"cancelled"`) {
		t.Fatalf("lead cancel: %d %s", status, body)
	}
	if notices("thelead") != 1 {
		t.Fatal("the room notice must name the lead who cancelled")
	}
	_, run2 := f.startCommandCall(t, conn, ownerKey, "stuck-2")
	if status, body := cancelBy(dispatcherKey, run2.JobID, "c-disp"); status != 200 || !strings.Contains(body, `"state":"cancelled"`) {
		t.Fatalf("dispatcher cancel: %d %s", status, body)
	}
	if notices("thedispatcher") != 1 {
		t.Fatal("the room notice must name the dispatcher who cancelled")
	}
	_, run3 := f.startCommandCall(t, conn, ownerKey, "own-1")
	if status, _ := cancelBy(ownerKey, run3.JobID, "c-own"); status != 200 {
		t.Fatalf("own cancel %d", status)
	}
	if notices("stuckworker") != 0 {
		t.Fatal("cancelling one's own job posts no notice")
	}
	_ = owner
}

// A lead cancelling a job its supervisor does not know closes it as lost, wakes its owner and posts no notice: an inferred lost is not
// a cancel kill, and a cancelled job that really finished (its late end replaces the inference) keeps only its completion note.
func TestLeadCancelOfAGhostJobPostsNoNotice(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	owner, ownerKey := f.createToolAgentNamed(t, "role_worker_default", "ghostowner")
	_, leadKey := f.createToolAgentNamed(t, "role_leader_default", "ghostlead")
	conn := f.dialCommandMachine(t, nil, nil)
	answer, run := f.startCommandCall(t, conn, ownerKey, "ghost-notice")
	writeCommandFrame(t, conn, commandStartedFrame(run))
	if call := waitCommandCall(t, answer); call.status != 201 {
		t.Fatalf("run_command %d %s", call.status, call.body)
	}
	status := make(chan int, 1)
	go func() {
		resp := f.toolPost(t, "/api/agent/commands/"+run.JobID+"/cancel", leadKey, "ghost-cancel", map[string]any{})
		resp.Body.Close()
		status <- resp.StatusCode
	}()
	frame := readCommandFrame(t, conn, func(frame protocol.Frame) bool { return frame.Type == protocol.CommandCancel })
	writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.CommandCancelResult, ReqID: frame.ReqID, JobID: run.JobID,
		Result: protocol.CommandCancelNotRunning, Message: "no such command is running here"})
	if got := <-status; got != 200 {
		t.Fatalf("lead cancel %d", got)
	}
	if job, _ := f.db.CommandJobByAnyAgent(t.Context(), run.JobID); job.State != "lost" || !job.Inferred {
		t.Fatalf("job %+v", job)
	}
	if commandNotes(t, f, owner.ID) != 1 {
		t.Fatal("the owner must be woken once")
	}
	msgs, err := f.db.ListMessagesLatest(t.Context(), f.room.ID, 200)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range msgs {
		if m.AuthorKind == "system" && strings.Contains(m.Body, "was cancelled by ghostlead") {
			t.Fatal("an inferred lost must not post a cancel notice")
		}
	}
}

// dialReportingMachine connects a supervisor whose hello says whether it sends command reports.
func (f *fixture) dialReportingMachine(t *testing.T, reports bool) (*websocket.Conn, *machineConn) {
	t.Helper()
	return f.dialReportingInstance(t, "journal-commands", reports)
}

// dialReportingInstance is dialReportingMachine for a named supervisor instance (journal).
func (f *fixture) dialReportingInstance(t *testing.T, journal string, reports bool) (*websocket.Conn, *machineConn) {
	t.Helper()
	header := http.Header{}
	header.Set("X-Machine-ID", f.machineID)
	header.Set("Authorization", "Bearer "+f.machineKey)
	conn, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(f.http.URL, "http")+"/api/machine", &websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.Hello, MachineID: f.machineID, JournalID: journal,
		SupportsStopReplay: true, SupportsCommands: true, SupportsContainerCommands: true, SupportsCommandReport: reports})
	readCommandFrame(t, conn, func(frame protocol.Frame) bool { return frame.Type == protocol.HelloAck })
	f.srv.machineMu.Lock()
	machine := f.srv.machines[f.machineID]
	f.srv.machineMu.Unlock()
	return conn, machine
}

// sendCommandReport sends a report and waits until the server holds it.
func sendCommandReport(t *testing.T, conn *websocket.Conn, machine *machineConn, running ...protocol.Frame) {
	t.Helper()
	machine.commandReport.Store(nil)
	open := []protocol.CommandOpen{}
	for _, run := range running {
		open = append(open, protocol.CommandOpen{JobID: run.JobID, AgentID: run.AgentID, Generation: run.Generation, Pid: 42})
	}
	writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.CommandReport, MachineID: machine.id, CommandOpen: open})
	for deadline := time.Now().Add(5 * time.Second); machine.commandReport.Load() == nil; {
		if time.Now().After(deadline) {
			t.Fatal("the server never took the report")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (f *fixture) startRunningCommand(t *testing.T, conn *websocket.Conn, key, requestKey string) protocol.Frame {
	t.Helper()
	answer, run := f.startCommandCall(t, conn, key, requestKey)
	writeCommandFrame(t, conn, commandStartedFrame(run))
	if call := waitCommandCall(t, answer); call.status != 201 {
		t.Fatalf("run_command %d %s", call.status, call.body)
	}
	backdateCommand(t, f, run.JobID, 10*time.Minute)
	return run
}

// A supervisor that reports its commands loses one: after the grace window the job a fresh report does not list is closed as lost, its agent
// woken once and its slot freed, while the job the report lists stays running.
func TestReportedCommandsSweepClosesAJobTheSupervisorLost(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	agent, key := f.createToolAgent(t, "role_worker_default")
	conn, machine := f.dialReportingMachine(t, true)
	live := f.startRunningCommand(t, conn, key, "live")
	ghost := f.startRunningCommand(t, conn, key, "ghost")
	resp := f.toolPost(t, "/api/agent/commands", key, "over-limit", map[string]any{"cmd": "make test", "room_id": f.room.ID})
	resp.Body.Close()
	if resp.StatusCode != 409 {
		t.Fatalf("the ghost must hold a slot: %d", resp.StatusCode)
	}
	sendCommandReport(t, conn, machine, live)
	if err := f.srv.sweepLostCommands(t.Context()); err != nil {
		t.Fatal(err)
	}
	if job, _ := f.db.CommandJobByAnyAgent(t.Context(), live.JobID); job.State != "running" {
		t.Fatalf("a listed job stays untouched: %+v", job)
	}
	job, err := f.db.CommandJobByAnyAgent(t.Context(), ghost.JobID)
	if err != nil || job.State != "lost" || job.ExitCode != nil || job.Error == "" {
		t.Fatalf("job %+v err=%v", job, err)
	}
	if commandNotes(t, f, agent.ID) != 1 {
		t.Fatal("the owner must be woken once")
	}
	if err := f.srv.sweepLostCommands(t.Context()); err != nil || commandNotes(t, f, agent.ID) != 1 {
		t.Fatalf("a second sweep changes nothing: %v", err)
	}
	answer, run := f.startCommandCall(t, conn, key, "after-free")
	writeCommandFrame(t, conn, commandStartedFrame(run))
	if call := waitCommandCall(t, answer); call.status != 201 {
		t.Fatalf("the freed slot must take a command: %d %s", call.status, call.body)
	}
}

// The sweep is additive: a supervisor that did not announce reports in hello is never swept, a report too old to speak for the connection
// decides nothing, and a job younger than the grace window is left alone.
func TestReportedCommandsSweepLeavesWhatItCannotJudge(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	_, key := f.createToolAgent(t, "role_worker_default")
	// An older supervisor: its hello has no support flag, and a report it sent anyway is ignored.
	conn, machine := f.dialReportingMachine(t, false)
	old := f.startRunningCommand(t, conn, key, "old-build")
	writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.CommandReport, MachineID: machine.id})
	time.Sleep(200 * time.Millisecond)
	if err := f.srv.sweepLostCommands(t.Context()); err != nil {
		t.Fatal(err)
	}
	if job, _ := f.db.CommandJobByAnyAgent(t.Context(), old.JobID); job.State != "running" {
		t.Fatalf("an older supervisor is never swept: %+v", job)
	}
	// A reporting supervisor whose last report is stale, then whose job is younger than the grace window.
	conn2, machine2 := f.dialReportingMachine(t, true)
	stale := f.startRunningCommand(t, conn2, key, "stale")
	machine2.commandReport.Store(&commandReportSnapshot{at: time.Now().Add(-time.Hour), ids: map[string]bool{}})
	if err := f.srv.sweepLostCommands(t.Context()); err != nil {
		t.Fatal(err)
	}
	if job, _ := f.db.CommandJobByAnyAgent(t.Context(), stale.JobID); job.State != "running" {
		t.Fatalf("a stale report decides nothing: %+v", job)
	}
	sendCommandReport(t, conn2, machine2)
	backdateCommand(t, f, stale.JobID, 30*time.Second)
	if err := f.srv.sweepLostCommands(t.Context()); err != nil {
		t.Fatal(err)
	}
	if job, _ := f.db.CommandJobByAnyAgent(t.Context(), stale.JobID); job.State != "running" {
		t.Fatalf("a job younger than the grace window is left alone: %+v", job)
	}
}

// Two supervisor instances on one machine (a new one connected beside an old one still draining): the new instance's report does not list the
// old instance's job, and that job stays running, as does a job no instance owns.
func TestReportedCommandsSweepJudgesOnlyTheReportingInstancesJobs(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	_, key := f.createToolAgent(t, "role_worker_default")
	oldConn, _ := f.dialReportingInstance(t, "journal-old", true)
	oldJob := f.startRunningCommand(t, oldConn, key, "old-instance")
	unowned := f.startRunningCommand(t, oldConn, key, "unowned")
	newConn, newMachine := f.dialReportingInstance(t, "journal-new", true)
	// The new instance's hello settled what it could; only now does a job lose its owner (a hello would settle one that never had one).
	if _, err := f.exec(`UPDATE command_job SET journal_id=NULL WHERE id=?`, unowned.JobID); err != nil {
		t.Fatal(err)
	}
	sendCommandReport(t, newConn, newMachine) // the new instance runs nothing
	if err := f.srv.sweepLostCommands(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, run := range []protocol.Frame{oldJob, unowned} {
		if job, _ := f.db.CommandJobByAnyAgent(t.Context(), run.JobID); job.State != "running" {
			t.Fatalf("a report of another instance must not close this job: %+v", job)
		}
	}
}

// A cancel that arrives after the job ended on its own must not post "was cancelled by": whether the machine answers ok (it saw the
// cancel while still finishing) or not running (its end already reached the server), the room hears nothing.
func TestCancelDoesNotPostANoticeForAJobThatEndedOnItsOwn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		result string
	}{
		{"cancel_ok_after_end", "ok"},
		{"cancel_not_running_after_end", protocol.CommandCancelNotRunning},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			f.seed()
			_, ownerKey := f.createToolAgentNamed(t, "role_worker_default", "ownendowner")
			_, leadKey := f.createToolAgentNamed(t, "role_leader_default", "ownendlead")
			conn := f.dialCommandMachine(t, nil, nil)
			answer, run := f.startCommandCall(t, conn, ownerKey, "own-end-"+tc.name)
			writeCommandFrame(t, conn, commandStartedFrame(run))
			if call := waitCommandCall(t, answer); call.status != 201 {
				t.Fatalf("run_command %d %s", call.status, call.body)
			}
			cancelDone := make(chan commandCall, 1)
			go func() {
				resp := f.toolPost(t, "/api/agent/commands/"+run.JobID+"/cancel", leadKey, "cancel-own-end-"+tc.name, map[string]any{})
				defer resp.Body.Close()
				body, _ := io.ReadAll(resp.Body)
				cancelDone <- commandCall{resp.StatusCode, body}
			}()
			cancelFrame := readCommandFrame(t, conn, func(frame protocol.Frame) bool { return frame.Type == protocol.CommandCancel })
			writeCommandFrame(t, conn, commandEndedFrame(run, run.Generation, 0))
			waitCommandAck(t, conn, run.JobID)
			writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.CommandCancelResult, ReqID: cancelFrame.ReqID,
				JobID: run.JobID, Result: tc.result, Message: "the command ended while the cancel was on its way"})
			select {
			case call := <-cancelDone:
				if call.status != 200 || !strings.Contains(string(call.body), `"state":"done"`) {
					t.Fatalf("cancel %d %s", call.status, call.body)
				}
			case <-time.After(20 * time.Second):
				t.Fatal("cancel never answered")
			}
			if job, _ := f.db.CommandJobByAnyAgent(t.Context(), run.JobID); job.State != "done" {
				t.Fatalf("job %+v", job)
			}
			msgs, err := f.db.ListMessagesLatest(t.Context(), f.room.ID, 200)
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range msgs {
				if m.AuthorKind == "system" && strings.Contains(m.Body, "was cancelled by ownendlead") {
					t.Fatalf("a job that ended on its own got a false cancel notice: %q", m.Body)
				}
			}
		})
	}
}

// A cancel the machine answered ok for a job whose natural end had not reached the server yet must not post "was cancelled by": the
// cancel answer is attributed to the caller, and the job's own end posts no cancel notice.
func TestCancelOkBeforeNaturalEndPostsNoNotice(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	_, ownerKey := f.createToolAgentNamed(t, "role_worker_default", "okbeforeowner")
	_, leadKey := f.createToolAgentNamed(t, "role_leader_default", "okbeforelead")
	conn := f.dialCommandMachine(t, nil, nil)
	answer, run := f.startCommandCall(t, conn, ownerKey, "cancel-ok-before-end")
	writeCommandFrame(t, conn, commandStartedFrame(run))
	if call := waitCommandCall(t, answer); call.status != 201 {
		t.Fatalf("run_command %d %s", call.status, call.body)
	}
	cancelDone := make(chan commandCall, 1)
	go func() {
		resp := f.toolPost(t, "/api/agent/commands/"+run.JobID+"/cancel", leadKey, "cancel-ok-before-end", map[string]any{})
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		cancelDone <- commandCall{resp.StatusCode, body}
	}()
	cancelFrame := readCommandFrame(t, conn, func(frame protocol.Frame) bool { return frame.Type == protocol.CommandCancel })
	writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.CommandCancelResult, ReqID: cancelFrame.ReqID,
		JobID: run.JobID, Result: "ok", Message: "the command is being cancelled"})
	select {
	case call := <-cancelDone:
		if call.status != 200 || !strings.Contains(string(call.body), `"state":"running"`) {
			t.Fatalf("cancel %d %s", call.status, call.body)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("cancel never answered")
	}
	// The process ended on its own; its end reaches the server only after the cancel result was handled.
	writeCommandFrame(t, conn, commandEndedFrame(run, run.Generation, 0))
	waitCommandAck(t, conn, run.JobID)
	if job, _ := f.db.CommandJobByAnyAgent(t.Context(), run.JobID); job.State != "done" {
		t.Fatalf("job %+v", job)
	}
	msgs, err := f.db.ListMessagesLatest(t.Context(), f.room.ID, 200)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range msgs {
		if m.AuthorKind == "system" && strings.Contains(m.Body, "was cancelled by okbeforelead") {
			t.Fatalf("a cancel answer that raced the job's own end posted a false cancel notice: %q", m.Body)
		}
	}
}

// The mirror order still posts the notice once: a cancel ok whose job's killed end was already recorded posts the notice in the cancel's
// transaction.
func TestCancelOkAfterKilledEndStillPostsTheNotice(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	_, ownerKey := f.createToolAgentNamed(t, "role_worker_default", "okafterowner")
	_, leadKey := f.createToolAgentNamed(t, "role_leader_default", "okafterlead")
	conn := f.dialCommandMachine(t, nil, nil)
	answer, run := f.startCommandCall(t, conn, ownerKey, "cancel-ok-after-killed-end")
	writeCommandFrame(t, conn, commandStartedFrame(run))
	if call := waitCommandCall(t, answer); call.status != 201 {
		t.Fatalf("run_command %d %s", call.status, call.body)
	}
	cancelDone := make(chan commandCall, 1)
	go func() {
		resp := f.toolPost(t, "/api/agent/commands/"+run.JobID+"/cancel", leadKey, "cancel-ok-after-killed-end", map[string]any{})
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		cancelDone <- commandCall{resp.StatusCode, body}
	}()
	cancelFrame := readCommandFrame(t, conn, func(frame protocol.Frame) bool { return frame.Type == protocol.CommandCancel })
	killed := commandEndedFrame(run, run.Generation, 0)
	killed.CommandExit.Killed = true
	writeCommandFrame(t, conn, killed)
	waitCommandAck(t, conn, run.JobID)
	if job, _ := f.db.CommandJobByAnyAgent(t.Context(), run.JobID); job.State != "cancelled" {
		t.Fatalf("job %+v", job)
	}
	writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.CommandCancelResult, ReqID: cancelFrame.ReqID,
		JobID: run.JobID, Result: "ok", Message: "the command is being cancelled"})
	select {
	case call := <-cancelDone:
		if call.status != 200 || !strings.Contains(string(call.body), `"state":"cancelled"`) {
			t.Fatalf("cancel %d %s", call.status, call.body)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("cancel never answered")
	}
	msgs, err := f.db.ListMessagesLatest(t.Context(), f.room.ID, 200)
	if err != nil {
		t.Fatal(err)
	}
	notices := 0
	for _, m := range msgs {
		if m.AuthorKind == "system" && strings.Contains(m.Body, "was cancelled by okafterlead") {
			notices++
		}
	}
	if notices != 1 {
		t.Fatalf("a cancel whose killed end arrived first posted %d notices, want 1", notices)
	}
}

// A late cancel ok posts the notice only when the end already recorded is a cancel kill with an empty error: a supervisor
// replacement and an unconfirmed timeout record an error and post nothing, while an unconfirmed cancel kill still posts.
func TestCancelOkAfterRecordedEndMatchesCancelKill(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		exit       func(*protocol.CommandExit)
		wantState  string
		wantError  string
		wantNotice int
	}{
		{"supervisor_replaced", func(e *protocol.CommandExit) { e.Killed, e.Reason = true, protocol.CommandEndSupervisorReplaced }, "cancelled", protocol.CommandEndSupervisorReplaced, 0},
		{"timeout_unconfirmed", func(e *protocol.CommandExit) { e.Killed, e.TimedOut, e.Unconfirmed = true, true, true }, "cancelled_unconfirmed", "timeout", 0},
		{"unconfirmed_cancel_kill", func(e *protocol.CommandExit) { e.Killed, e.Unconfirmed = true, true }, "cancelled_unconfirmed", "", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			f.seed()
			_, ownerKey := f.createToolAgentNamed(t, "role_worker_default", "okrecordedowner")
			_, leadKey := f.createToolAgentNamed(t, "role_leader_default", "okrecordedlead")
			conn := f.dialCommandMachine(t, nil, nil)
			answer, run := f.startCommandCall(t, conn, ownerKey, "cancel-ok-recorded-end")
			writeCommandFrame(t, conn, commandStartedFrame(run))
			if call := waitCommandCall(t, answer); call.status != 201 {
				t.Fatalf("run_command %d %s", call.status, call.body)
			}
			cancelDone := make(chan commandCall, 1)
			go func() {
				resp := f.toolPost(t, "/api/agent/commands/"+run.JobID+"/cancel", leadKey, "cancel-ok-recorded-end", map[string]any{})
				defer resp.Body.Close()
				body, _ := io.ReadAll(resp.Body)
				cancelDone <- commandCall{resp.StatusCode, body}
			}()
			cancelFrame := readCommandFrame(t, conn, func(frame protocol.Frame) bool { return frame.Type == protocol.CommandCancel })
			endFrame := commandEndedFrame(run, run.Generation, 0)
			tc.exit(endFrame.CommandExit)
			writeCommandFrame(t, conn, endFrame)
			waitCommandAck(t, conn, run.JobID)
			job, err := f.db.CommandJobByAnyAgent(t.Context(), run.JobID)
			if err != nil || job.State != tc.wantState || !strings.Contains(job.Error, tc.wantError) {
				t.Fatalf("job %+v err=%v", job, err)
			}
			writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.CommandCancelResult, ReqID: cancelFrame.ReqID,
				JobID: run.JobID, Result: "ok", Message: "the command is being cancelled"})
			select {
			case call := <-cancelDone:
				if call.status != 200 || !strings.Contains(string(call.body), `"state":"`+tc.wantState+`"`) {
					t.Fatalf("cancel %d %s", call.status, call.body)
				}
			case <-time.After(20 * time.Second):
				t.Fatal("cancel never answered")
			}
			msgs, err := f.db.ListMessagesLatest(t.Context(), f.room.ID, 200)
			if err != nil {
				t.Fatal(err)
			}
			notices := 0
			for _, m := range msgs {
				if m.AuthorKind == "system" && strings.Contains(m.Body, "was cancelled by okrecordedlead") {
					notices++
				}
			}
			if notices != tc.wantNotice {
				t.Fatalf("late cancel ok after a %s end posted %d notices, want %d", tc.name, notices, tc.wantNotice)
			}
		})
	}
}

// A queued job whose CommandStarted lands between the cancel handler's read and its keyed transaction still gets the machine cancel
// frame: the row stays running, but this call is not a replay, so the frame must go out and the running job is stored as its result.
func TestQueuedCancelSendsTheCancelFrameWhenTheJobStartsBeforeTheTransaction(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	_, ownerKey := f.createToolAgentNamed(t, "role_worker_default", "cancelraceowner")
	lead, leadKey := f.createToolAgentNamed(t, "role_leader_default", "cancelracelead")
	conn := f.dialCommandMachine(t, nil, nil)
	answer, run := f.startCommandCall(t, conn, ownerKey, "cancel-race-run")
	if job, err := f.db.CommandJobByAnyAgent(t.Context(), run.JobID); err != nil || job.State != "queued" {
		t.Fatalf("the job must be queued before the cancel read: %+v err=%v", job, err)
	}
	hookErr := make(chan error, 1)
	f.srv.commandCancelAfterRead = func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		raw, _ := json.Marshal(commandStartedFrame(run))
		if err := conn.Write(ctx, websocket.MessageText, raw); err != nil {
			hookErr <- err
			return
		}
		for {
			job, err := f.db.CommandJobByAnyAgent(ctx, run.JobID)
			if err != nil {
				hookErr <- err
				return
			}
			if job.State == "running" {
				hookErr <- nil
				return
			}
			select {
			case <-ctx.Done():
				hookErr <- ctx.Err()
				return
			case <-time.After(5 * time.Millisecond):
			}
		}
	}
	cancelFrame := make(chan protocol.Frame, 1)
	readErr := make(chan error, 1)
	go func() {
		for {
			_, raw, err := conn.Read(context.Background())
			if err != nil {
				readErr <- err
				return
			}
			var frame protocol.Frame
			if err := json.Unmarshal(raw, &frame); err != nil {
				readErr <- err
				return
			}
			if frame.Type == protocol.CommandCancel {
				cancelFrame <- frame
				return
			}
		}
	}()
	resp := f.toolPost(t, "/api/agent/commands/"+run.JobID+"/cancel", leadKey, "cancel-race-key", map[string]any{})
	body := readAllBody(t, resp)
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"state":"running"`) {
		t.Fatalf("cancel %d %s", resp.StatusCode, body)
	}
	if err := <-hookErr; err != nil {
		t.Fatalf("starting the job before the cancel transaction: %v", err)
	}
	select {
	case frame := <-cancelFrame:
		if frame.JobID != run.JobID {
			t.Fatalf("cancel frame %+v", frame)
		}
	case err := <-readErr:
		t.Fatalf("reading the cancel frame: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("no CommandCancel frame was sent when the job started before the cancel transaction")
	}
	stored, found, err := f.db.RequestResult(t.Context(), store.RequestKey{ActorKind: "agent", ActorID: lead.ID, Kind: "control",
		Key: "command_cancel:cancel-race-key", Digest: toolDigest(struct {
			JobID string `json:"job_id"`
		}{run.JobID})})
	if err != nil || !found || !strings.Contains(stored, run.JobID) || !strings.Contains(stored, `"state":"running"`) {
		t.Fatalf("the cancel result must be stored: found=%v stored=%q err=%v", found, stored, err)
	}
	if job, err := f.db.CommandJobByAnyAgent(t.Context(), run.JobID); err != nil || job.State != "running" {
		t.Fatalf("the job must stay running until its end arrives: %+v err=%v", job, err)
	}
	msgs, err := f.db.ListMessagesLatest(t.Context(), f.room.ID, 200)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range msgs {
		if m.AuthorKind == "system" && strings.Contains(m.Body, "was cancelled by cancelracelead") {
			t.Fatalf("a cancel that changed no row posted a notice: %q", m.Body)
		}
	}
	if call := waitCommandCall(t, answer); call.status != 201 {
		t.Fatalf("run_command %d %s", call.status, call.body)
	}
}

// The cancel route stores its Idempotency-Key in request_key: a retry returns the recorded result without a second notice or machine
// cancel, and the same key on another job is a conflict.
func TestCommandCancelIdempotencyKeyIsStoredAndReplayed(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	_, ownerKey := f.createToolAgentNamed(t, "role_worker_default", "cancelkeyowner")
	_, leadKey := f.createToolAgentNamed(t, "role_leader_default", "cancelkeylead")
	conn := f.dialCommandMachine(t, nil, nil)
	_, runA := f.startCommandCall(t, conn, ownerKey, "cancel-idem-a")
	_, runB := f.startCommandCall(t, conn, ownerKey, "cancel-idem-b")
	cancel := func(jobID, requestKey string) (int, string) {
		resp := f.toolPost(t, "/api/agent/commands/"+jobID+"/cancel", leadKey, requestKey, map[string]any{})
		body := readAllBody(t, resp)
		return resp.StatusCode, string(body)
	}
	notices := func() int {
		rows, err := f.db.ListMessagesLatest(t.Context(), f.room.ID, 200)
		if err != nil {
			t.Fatal(err)
		}
		count := 0
		for _, m := range rows {
			if m.AuthorKind == "system" && strings.Contains(m.Body, "was cancelled by cancelkeylead") {
				count++
			}
		}
		return count
	}
	status, body := cancel(runA.JobID, "cancel-key-1")
	if status != 200 || !strings.Contains(body, `"state":"cancelled"`) {
		t.Fatalf("first cancel %d %s", status, body)
	}
	if got := notices(); got != 1 {
		t.Fatalf("first cancel posted %d notices", got)
	}
	status, body = cancel(runA.JobID, "cancel-key-1")
	if status != 200 || !strings.Contains(body, runA.JobID) || !strings.Contains(body, `"state":"cancelled"`) {
		t.Fatalf("replayed cancel %d %s", status, body)
	}
	if got := notices(); got != 1 {
		t.Fatalf("a replayed cancel posted another notice: %d", got)
	}
	status, body = cancel(runB.JobID, "cancel-key-1")
	if status != 409 || !strings.Contains(body, "conflict") {
		t.Fatalf("same key on another job %d %s", status, body)
	}
	if job, _ := f.db.CommandJobByAnyAgent(t.Context(), runB.JobID); job.State != "queued" {
		t.Fatalf("the conflicting cancel touched its job: %+v", job)
	}
	if got := notices(); got != 1 {
		t.Fatalf("the conflicting cancel posted a notice: %d", got)
	}
}
