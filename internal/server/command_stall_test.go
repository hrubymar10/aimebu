package server

import (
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

// writeRawMachineFrame writes a machine frame spelled as JSON, so the test compiles (and the behavior fails) on a parent that has no
// struct field for it yet.
func writeRawMachineFrame(t *testing.T, conn *websocket.Conn, frame map[string]any) {
	t.Helper()
	raw, err := json.Marshal(frame)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := conn.Write(ctx, websocket.MessageText, raw); err != nil {
		t.Fatal(err)
	}
}

// readRawMachineFrame reads frames until one the test waits for, spelled as JSON.
func readRawMachineFrame(t *testing.T, conn *websocket.Conn, want func(frame map[string]any) bool) map[string]any {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for {
		_, raw, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("waiting for a frame: %v", err)
		}
		var frame map[string]any
		if err := json.Unmarshal(raw, &frame); err != nil {
			t.Fatal(err)
		}
		if want(frame) {
			return frame
		}
	}
}

func readAllBody(t *testing.T, resp *http.Response) []byte {
	t.Helper()
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// stallBodies are the room's system messages that say a command's output has not changed: one per stall note.
func stallBodies(t *testing.T, f *fixture, roomID string) []string {
	t.Helper()
	messages, err := f.db.ListMessagesLatest(t.Context(), roomID, 100)
	if err != nil {
		t.Fatal(err)
	}
	var bodies []string
	for _, message := range messages {
		if strings.Contains(message.Body, "output has not changed for") {
			bodies = append(bodies, message.Body)
		}
	}
	return bodies
}

// waitForStallBodies polls until the room holds at least want stall notes, so the test does not race the machine frame loop.
func waitForStallBodies(t *testing.T, f *fixture, roomID string, want int) []string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		bodies := stallBodies(t, f, roomID)
		if len(bodies) >= want {
			return bodies
		}
		if time.Now().After(deadline) {
			return bodies
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// The supervisor reports a running job whose output has stopped growing: the job keeps running, and the agent is woken with a stall note
// that names the job, says how long the output has been silent, shows the last lines and says what it can do. The tail is redacted again
// here, and each report the supervisor sends posts one note (the once-per-episode rule is the supervisor's).
func TestCommandStallWakesTheAgent(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	agent, key := f.createToolAgentNamed(t, "role_worker_default", "stallworker")
	conn := f.dialCommandMachine(t, nil, nil)
	answer, run := f.startCommandCall(t, conn, key, "stall")
	writeCommandFrame(t, conn, commandStartedFrame(run))
	if call := waitCommandCall(t, answer); call.status != 201 {
		t.Fatalf("run_command %d %s", call.status, call.body)
	}
	stallFrame := func(seconds int, tail string) map[string]any {
		return map[string]any{"v": 2, "type": "command_stalled", "agent_id": run.AgentID, "generation": run.Generation,
			"job_id": run.JobID, "command_stall": map[string]any{"job_id": run.JobID, "agent_id": run.AgentID,
				"generation": run.Generation, "stalled_seconds": seconds, "tail": tail}}
	}
	writeRawMachineFrame(t, conn, stallFrame(903, "step 40/100\ndeploying with amp_0123456789abcdefABCD"))
	job, err := f.db.CommandJobByAnyAgent(t.Context(), run.JobID)
	if err != nil || job.State != "running" {
		t.Fatalf("a stall changes no job state: %+v err=%v", job, err)
	}
	bodies := waitForStallBodies(t, f, job.RoomID, 1)
	if len(bodies) != 1 {
		t.Fatalf("stall notes %d", len(bodies))
	}
	note, err := f.db.NoteForAgentMessage(t.Context(), agent.ID, latestMessageID(t, f, job.RoomID))
	if err != nil {
		t.Fatalf("nothing woke the agent: %v", err)
	}
	if note.WakeReason != "command_stalled" {
		t.Fatalf("wake reason %q", note.WakeReason)
	}
	for _, want := range []string{"output has not changed for 15 min", "make test", run.JobID, "step 40/100",
		"cancel_command", "full log"} {
		if !strings.Contains(bodies[0], want) {
			t.Fatalf("the stall note is missing %q:\n%s", want, bodies[0])
		}
	}
	if strings.Contains(bodies[0], "amp_0123") {
		t.Fatalf("the stall note carries a secret:\n%s", bodies[0])
	}
	// The supervisor owns the once-per-episode rule and may report again (a restart resets the episode): each frame posts its note.
	writeRawMachineFrame(t, conn, stallFrame(1000, "step 41/100"))
	if bodies := waitForStallBodies(t, f, job.RoomID, 2); len(bodies) != 2 {
		t.Fatalf("stall notes %d", len(bodies))
	}
	// After the end, a late stall report wakes nobody: the end note is the truth.
	writeCommandFrame(t, conn, commandEndedFrame(run, run.Generation, 0))
	waitCommandAck(t, conn, run.JobID)
	writeRawMachineFrame(t, conn, stallFrame(1100, "step 42/100"))
	deadline := time.Now().Add(5 * time.Second)
	for {
		if bodies := stallBodies(t, f, job.RoomID); len(bodies) != 2 {
			if time.Now().After(deadline) {
				t.Fatalf("a stall after the end woke the agent again: %d notes", len(bodies))
			}
			time.Sleep(50 * time.Millisecond)
			continue
		}
		break
	}
}

func latestMessageID(t *testing.T, f *fixture, roomID string) string {
	t.Helper()
	messages, err := f.db.ListMessagesLatest(t.Context(), roomID, 1)
	if err != nil || len(messages) == 0 {
		t.Fatalf("no messages: %v", err)
	}
	return messages[0].ID
}

// run_command bounds its stall watchdog: 0 disables it, anything else is at least a minute, and the default is 15 minutes.
func TestRunCommandStallSecondsIsBounded(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	_, key := f.createToolAgentNamed(t, "role_worker_default", "stallbounds")
	conn := f.dialCommandMachine(t, nil, nil)
	post := func(requestKey string, body map[string]any) chan commandCall {
		answer := make(chan commandCall, 1)
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			req, err := http.NewRequest(http.MethodPost, f.http.URL+"/api/agent/commands", strings.NewReader(string(data)))
			if err != nil {
				answer <- commandCall{0, nil}
				return
			}
			req.Header.Set("Authorization", "Bearer "+key)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Idempotency-Key", requestKey)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				answer <- commandCall{0, nil}
				return
			}
			raw, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			answer <- commandCall{resp.StatusCode, raw}
		}()
		return answer
	}
	for _, tc := range []struct {
		name       string
		stall      any
		wantStatus int
		wantSpec   any
	}{
		{name: "below-the-minimum", stall: 30, wantStatus: http.StatusBadRequest},
		{name: "negative", stall: -5, wantStatus: http.StatusBadRequest},
		{name: "zero-disables", stall: 0, wantStatus: http.StatusCreated, wantSpec: nil},
		{name: "a-minute", stall: 60, wantStatus: http.StatusCreated, wantSpec: float64(60)},
		{name: "the-default", stall: nil, wantStatus: http.StatusCreated, wantSpec: float64(900)},
	} {
		body := map[string]any{"cmd": "make test", "room_id": f.room.ID}
		if tc.stall != nil {
			body["stall_seconds"] = tc.stall
		}
		answer := post("stall-bound-"+tc.name, body)
		if tc.wantStatus == http.StatusBadRequest {
			call := waitCommandCall(t, answer)
			if call.status != tc.wantStatus {
				t.Fatalf("%s: status %d body %s", tc.name, call.status, call.body)
			}
			if !strings.Contains(string(call.body), "invalid_request") || !strings.Contains(string(call.body), "stall_seconds") {
				t.Fatalf("%s: the refusal does not name the parameter: %s", tc.name, call.body)
			}
			continue
		}
		run := readRawMachineFrame(t, conn, func(frame map[string]any) bool { return frame["type"] == "command_run" })
		command, _ := run["command"].(map[string]any)
		stall, ok := command["stall_seconds"]
		// 0 is carried as its absence (the zero value, and what an older server sends): the supervisor then watches nothing.
		if tc.wantSpec == nil {
			if ok {
				t.Fatalf("%s: the frame carries stall_seconds %v", tc.name, stall)
			}
		} else if !ok || stall != tc.wantSpec {
			t.Fatalf("%s: the frame carries stall_seconds %v, want %v", tc.name, stall, tc.wantSpec)
		}
		// The frame is a protocol frame again for the answer helpers.
		rawFrame, err := json.Marshal(run)
		if err != nil {
			t.Fatal(err)
		}
		var typed protocol.Frame
		if err := json.Unmarshal(rawFrame, &typed); err != nil {
			t.Fatal(err)
		}
		writeCommandFrame(t, conn, commandStartedFrame(typed))
		if call := waitCommandCall(t, answer); call.status != 201 {
			t.Fatalf("%s: run_command %d %s", tc.name, call.status, call.body)
		}
		// End the job: the two-command cap would refuse the next case otherwise.
		writeCommandFrame(t, conn, commandEndedFrame(typed, typed.Generation, 0))
		waitCommandAck(t, conn, typed.JobID)
	}
}

// The note of a job whose owner is gone reaches the room's manager: the agent that spawned it, else an active lead.
func TestCommandStallOfAGoneOwnerReachesItsManager(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	worker, key := f.createToolAgentNamed(t, "role_worker_default", "stallgone")
	manager, _ := f.createToolAgentNamed(t, "role_leader_default", "stalllead")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE agent SET created_by=?,assigner_agent_id=? WHERE id=?`, manager.ID, manager.ID, worker.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	conn := f.dialCommandMachine(t, nil, nil)
	answer, run := f.startCommandCall(t, conn, key, "stall-gone")
	writeCommandFrame(t, conn, commandStartedFrame(run))
	if call := waitCommandCall(t, answer); call.status != 201 {
		t.Fatalf("run_command %d %s", call.status, call.body)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE agent SET desired='stopped' WHERE id=?`, worker.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	writeRawMachineFrame(t, conn, map[string]any{"v": 2, "type": "command_stalled", "agent_id": run.AgentID,
		"generation": run.Generation, "job_id": run.JobID, "command_stall": map[string]any{
			"job_id": run.JobID, "agent_id": run.AgentID, "generation": run.Generation, "stalled_seconds": 910, "tail": "still here"}})
	deadline := time.Now().Add(10 * time.Second)
	for {
		if bodies := stallBodies(t, f, f.room.ID); len(bodies) >= 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the manager was not woken")
		}
		time.Sleep(50 * time.Millisecond)
	}
	// The stopped owner's note count stays zero: the note went to the manager.
	if notes, err := f.db.NoteForAgentMessage(t.Context(), worker.ID, latestMessageID(t, f, f.room.ID)); err == nil && notes.ID != "" {
		t.Fatal("the stopped owner was woken anyway")
	}
}

// run_command's idempotency digest covers stall_seconds: reusing a key with another stall threshold is a conflict, not a replay of the
// first job. The same key with the same resolved value still replays the first job.
func TestRunCommandIdempotencyDigestCoversStallSeconds(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	_, key := f.createToolAgentNamed(t, "role_worker_default", "stalldigest")
	conn := f.dialCommandMachine(t, nil, nil)
	post := func(stall int) chan commandCall {
		answer := make(chan commandCall, 1)
		data, err := json.Marshal(map[string]any{"cmd": "make test", "room_id": f.room.ID, "stall_seconds": stall})
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			req, err := http.NewRequest(http.MethodPost, f.http.URL+"/api/agent/commands", strings.NewReader(string(data)))
			if err != nil {
				answer <- commandCall{0, nil}
				return
			}
			req.Header.Set("Authorization", "Bearer "+key)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Idempotency-Key", "stall-digest-key")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				answer <- commandCall{0, nil}
				return
			}
			raw, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			answer <- commandCall{resp.StatusCode, raw}
		}()
		return answer
	}
	answer := post(60)
	run := readRawMachineFrame(t, conn, func(frame map[string]any) bool { return frame["type"] == "command_run" })
	rawFrame, err := json.Marshal(run)
	if err != nil {
		t.Fatal(err)
	}
	var typed protocol.Frame
	if err := json.Unmarshal(rawFrame, &typed); err != nil {
		t.Fatal(err)
	}
	writeCommandFrame(t, conn, commandStartedFrame(typed))
	if call := waitCommandCall(t, answer); call.status != http.StatusCreated {
		t.Fatalf("first run_command %d %s", call.status, call.body)
	}
	replay := waitCommandCall(t, post(60))
	if replay.status != http.StatusOK || !strings.Contains(string(replay.body), typed.JobID) {
		t.Fatalf("same-key same-stall replay %d %s", replay.status, replay.body)
	}
	conflict := waitCommandCall(t, post(120))
	if conflict.status != http.StatusConflict || !strings.Contains(string(conflict.body), "conflict") {
		t.Fatalf("same key with another stall_seconds: %d %s", conflict.status, conflict.body)
	}
}

// stall_seconds has an upper bound too: a value past the maximum command timeout (and anything that would overflow time.Duration) is
// refused before a machine is asked to run it.
func TestRunCommandStallSecondsUpperBoundIsRefused(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	_, key := f.createToolAgentNamed(t, "role_worker_default", "stallupper")
	for _, tc := range []struct {
		name  string
		stall any
	}{
		{"one-past-the-maximum", 21601},
		{"four-billion", int64(1) << 40},
	} {
		data, err := json.Marshal(map[string]any{"cmd": "make test", "room_id": f.room.ID, "stall_seconds": tc.stall})
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequest(http.MethodPost, f.http.URL+"/api/agent/commands", strings.NewReader(string(data)))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "stall-upper-"+tc.name)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body := readAllBody(t, resp)
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "stall_seconds") || !strings.Contains(string(body), "21600") {
			t.Fatalf("%s: %d %s", tc.name, resp.StatusCode, body)
		}
	}
}
