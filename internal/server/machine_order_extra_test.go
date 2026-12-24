package server

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// A compaction-loop interrupt send runs in a nested worker that the connection's handler counts in c.workers, so a
// connection stop waits for the recovery update before it returns.
func TestMachineInboundNestedCompactionWorkerIsAwaited(t *testing.T) {
	f, machine, agent, turn, _ := compactionLoopServerFixture(t, true)
	f.srv.turnInterruptWait = 250 * time.Millisecond
	for _, source := range []string{"n1", "n2", "n3"} {
		frame := protocol.Frame{V: protocol.Version, Type: protocol.Compaction, AgentID: agent.ID, Generation: 0, TurnID: turn.ID,
			SourceEventID: source, Compaction: &adapter.Compaction{PreTokens: 9000, PostTokens: 900}}
		if err := f.srv.handleAgentFrame(t.Context(), machine, frame, nil); err != nil {
			t.Fatalf("compaction frame %s: %v", source, err)
		}
	}
	start := time.Now()
	done := make(chan struct{})
	go func() {
		machine.workers.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(waitGuard):
		timedOut(t, "the nested compaction worker finishing", waitGuard)
	}
	if elapsed := time.Since(start); elapsed < 200*time.Millisecond {
		t.Fatalf("connection wait returned after %s, before the nested worker timed out", elapsed)
	}
	if _, options := recoveryOptionsNow(t, f, agent.ID); !strings.Contains(options, "timed out") {
		t.Fatalf("recovery options do not carry the nested worker's update: %s", options)
	}
}

// Unknown frame types fall through to the agent lane when the frame names an agent and to the machine lane otherwise.
func TestMachineInboundUnknownFrameFallsBackByAgentID(t *testing.T) {
	if got := classifyInboundFrame(protocol.Frame{Type: "future_frame", AgentID: "agt_x"}); got != inboundClassFallback {
		t.Fatalf("unknown frame class=%v", got)
	}
	if key := inboundAgentKey(protocol.Frame{Type: "future_frame", AgentID: "agt_x"}); key != "agt_x" {
		t.Fatalf("unknown named frame agent key=%q", key)
	}
	if key := inboundAgentKey(protocol.Frame{Type: "future_frame"}); key != "" {
		t.Fatalf("unknown unnamed frame agent key=%q", key)
	}
	ka := inboundAgentKey(protocol.Frame{Type: protocol.KeepAliveFrame, AgentID: "outer", KeepAlive: &protocol.KeepAliveReport{AgentID: "inner"}})
	if ka != "inner" {
		t.Fatalf("keep_alive agent key=%q, want inner", ka)
	}
}

func orderDBInt(t *testing.T, f *fixture, query string, args ...any) int {
	t.Helper()
	reader, err := sql.Open("sqlite", "file:"+f.db.DBPath()+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	var value int
	if err := reader.QueryRow(query, args...).Scan(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

func orderDBString(t *testing.T, f *fixture, query string, args ...any) string {
	t.Helper()
	reader, err := sql.Open("sqlite", "file:"+f.db.DBPath()+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	var value string
	if err := reader.QueryRow(query, args...).Scan(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

// command_ended, background_job_ended and process reach their lanes in both orders without losing or duplicating a
// job result, a process exit or a wake note.
func TestMachineInboundCommandBackgroundProcessOrders(t *testing.T) {
	for _, tc := range []struct {
		name  string
		order []string
	}{
		{name: "forward", order: []string{"command", "background", "process"}},
		{name: "reverse", order: []string{"process", "background", "command"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.seed()
			agent, key := f.createToolAgent(t, "role_worker_default")
			ctx := context.Background()
			sessionID := "ses_order_" + tc.name
			if err := f.db.Tx(ctx, func(tx *store.Tx) error {
				_, err := tx.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES (?,?,0,'fresh_with_history','2026-10-13T00:00:00.000000000Z')`, sessionID, agent.ID)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			bgTurn, err := f.db.RecordTurn(ctx, store.Turn{AgentID: agent.ID, SessionID: sessionID, Generation: 0, RoomID: f.room.ID, Attempt: 1, Mode: "normal", Exec: "pending"})
			if err != nil {
				t.Fatal(err)
			}
			if err := f.db.Tx(ctx, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE turn SET exec='exited', ended_at='2026-10-13T00:00:01.000000000Z' WHERE id=?`, bgTurn.ID)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			procTurn, err := f.db.RecordTurn(ctx, store.Turn{AgentID: agent.ID, SessionID: sessionID, Generation: 0, RoomID: f.room.ID, Attempt: 2, Mode: "normal", Exec: "pending"})
			if err != nil {
				t.Fatal(err)
			}
			if err := f.db.Tx(ctx, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE turn SET exec='running' WHERE id=?`, procTurn.ID)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			conn := f.dialCommandMachine(t, nil, nil)
			answer, run := f.startCommandCall(t, conn, key, "order-"+tc.name)
			writeCommandFrame(t, conn, commandStartedFrame(run))
			if call := waitCommandCall(t, answer); call.status != 201 {
				t.Fatalf("run_command %d %s", call.status, call.body)
			}
			frames := map[string]protocol.Frame{
				"command":    commandEndedFrame(run, run.Generation, 0),
				"background": {V: protocol.Version, Type: protocol.BackgroundJobEndedFrame, AgentID: agent.ID, Generation: 0},
				"process": {V: protocol.Version, Type: protocol.Process, AgentID: agent.ID, Generation: 0, TurnID: procTurn.ID,
					Exit: &adapter.ExitInfo{ExitCode: 0, TerminalEvent: true}},
			}
			for _, kind := range tc.order {
				writeCommandFrame(t, conn, frames[kind])
				switch kind {
				case "command":
					waitCondition(t, machineWaitGuard, "command finished", func() bool {
						return orderDBString(t, f, `SELECT state FROM command_job WHERE id=?`, run.JobID) == "done"
					})
				case "background":
					waitCondition(t, machineWaitGuard, "background job event", func() bool {
						return orderDBInt(t, f, `SELECT COUNT(*) FROM event WHERE agent_id=? AND kind='background_job_ended'`, agent.ID) == 1
					})
				case "process":
					waitCondition(t, machineWaitGuard, "process exit recorded", func() bool {
						return orderDBString(t, f, `SELECT exec FROM turn WHERE id=?`, procTurn.ID) == "exited"
					})
				}
			}
			if got := orderDBString(t, f, `SELECT state FROM command_job WHERE id=?`, run.JobID); got != "done" {
				t.Fatalf("command state=%q", got)
			}
			if got := orderDBInt(t, f, `SELECT COUNT(*) FROM note WHERE agent_id=? AND wake_reason='command_finished'`, agent.ID); got != 1 {
				t.Fatalf("command wake notes=%d", got)
			}
			if got := orderDBInt(t, f, `SELECT COUNT(*) FROM note WHERE agent_id=? AND wake_reason='background_job'`, agent.ID); got != 1 {
				t.Fatalf("background wake notes=%d", got)
			}
			if got := orderDBInt(t, f, `SELECT COUNT(*) FROM event WHERE agent_id=? AND kind='background_job_ended'`, agent.ID); got != 1 {
				t.Fatalf("background events=%d", got)
			}
			if got := orderDBString(t, f, `SELECT exec FROM turn WHERE id=?`, procTurn.ID); got != "exited" {
				t.Fatalf("process turn exec=%q", got)
			}
		})
	}
}
