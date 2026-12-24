package server

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

func compactionLoopServerFixture(t *testing.T, supportsTurnInterrupt bool) (*fixture, *machineConn, store.Agent, store.Turn, int64) {
	t.Helper()
	f := newFixture(t)
	agent, turn, _, _ := f.execution(t)
	ctx := context.Background()
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE turn SET exec='running' WHERE id=?`, turn.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	machine := &machineConn{id: f.machineID, journalID: "journal-loop", sendQueue: make(chan protocol.Frame, 32),
		done: make(chan struct{}), bound: map[string]int{}, pathPending: make(map[string]chan protocol.Frame),
		supportsToolProgress:  true,
		supportsTurnInterrupt: supportsTurnInterrupt,
		capabilities:          []protocol.CapabilityReport{{Tool: "fake", Environment: adapter.Environment{Variant: "test"}}}}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = machine
	f.srv.machineMu.Unlock()
	t.Cleanup(func() {
		machine.stopOnce.Do(func() { close(machine.done) })
	})
	epoch, err := f.db.OpenProgressCapabilityEpoch(ctx, f.machineID, "journal-loop", true)
	if err != nil || epoch <= 0 {
		t.Fatalf("epoch=%d err=%v", epoch, err)
	}
	machine.progressEpoch = epoch
	return f, machine, agent, turn, epoch
}

func sendCompactionFrame(t *testing.T, f *fixture, machine *machineConn, agent store.Agent, turn store.Turn, source string) {
	t.Helper()
	frame := protocol.Frame{V: protocol.Version, Type: protocol.Compaction, AgentID: agent.ID, Generation: 0, TurnID: turn.ID,
		SourceEventID: source, Compaction: &adapter.Compaction{PreTokens: 9000, PostTokens: 900}}
	if err := f.srv.handleAgentFrame(context.Background(), machine, frame, nil); err != nil {
		t.Fatalf("compaction frame %s: %v", source, err)
	}
}

func recordThreeCompactionsDirectly(t *testing.T, f *fixture, agent store.Agent, turn store.Turn, epoch int64) store.CompactionGuardOutcome {
	t.Helper()
	ctx := context.Background()
	payload := []byte(`{"type":"compaction","compaction":{"pre_tokens":9000,"post_tokens":900}}`)
	var out store.CompactionGuardOutcome
	for _, source := range []string{"d1", "d2", "d3"} {
		next, err := f.db.RecordTurnEventWithProgress(ctx, turn.ID, agent.ID, source, "compaction", "", payload, epoch)
		if err != nil {
			t.Fatal(err)
		}
		out = next
	}
	if !out.Tripped || out.RecoveryItemID == "" || out.Interrupt == nil {
		t.Fatalf("direct trip outcome=%+v", out)
	}
	return out
}

func collectMachineFrames(machine *machineConn, answer string) <-chan protocol.Frame {
	frames := make(chan protocol.Frame, 32)
	go func() {
		for {
			select {
			case frame := <-machine.sendQueue:
				frames <- frame
				if frame.Type == protocol.TurnInterrupt && answer != "" {
					machine.harnessMu.Lock()
					waiter := machine.pathPending[frame.ReqID]
					machine.harnessMu.Unlock()
					if waiter != nil {
						waiter <- protocol.Frame{V: protocol.Version, Type: protocol.TurnInterruptResult, ReqID: frame.ReqID, Result: answer}
					}
				}
			case <-machine.done:
				return
			}
		}
	}()
	return frames
}

func waitRecoveryOptions(t *testing.T, f *fixture, agentID, want string) string {
	t.Helper()
	reader, err := sql.Open("sqlite", "file:"+f.db.DBPath()+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	deadline := time.Now().Add(waitGuard)
	last := ""
	for {
		var options string
		err := reader.QueryRow(`SELECT COALESCE(options_json,'') FROM inbox_item WHERE agent_id=? AND kind='recovery' AND state='open'`, agentID).Scan(&options)
		if err == nil {
			last = options
			if strings.Contains(options, want) {
				return options
			}
		} else if err != sql.ErrNoRows {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			dumpGoroutines(fmt.Sprintf("recovery options missing %q", want))
			t.Fatalf("recovery options never contained %q within %s (the goroutines are on stderr): %s", want, waitGuard, last)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func recoveryOptionsNow(t *testing.T, f *fixture, agentID string) (id, options string) {
	t.Helper()
	reader, err := sql.Open("sqlite", "file:"+f.db.DBPath()+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if err := reader.QueryRow(`SELECT id,COALESCE(options_json,'') FROM inbox_item WHERE agent_id=? AND kind='recovery' AND state='open'`, agentID).Scan(&id, &options); err != nil {
		t.Fatal(err)
	}
	return id, options
}

func loopAgentDesired(t *testing.T, f *fixture, agentID string) string {
	t.Helper()
	var desired string
	if err := f.db.Tx(context.Background(), func(tx *store.Tx) error {
		rows, err := tx.QueryContextRows(`SELECT desired FROM agent WHERE id=?`, agentID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			return rows.Scan(&desired)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return desired
}

func assertNoControlFrames(t *testing.T, frames <-chan protocol.Frame) {
	t.Helper()
	for {
		select {
		case frame := <-frames:
			if frame.Type == protocol.Control {
				t.Fatalf("unexpected stop/control frame after compaction pause: %+v", frame)
			}
		default:
			return
		}
	}
}

func waitNoMachineFrames(t *testing.T, frames <-chan protocol.Frame, window time.Duration) {
	t.Helper()
	deadline := time.After(window)
	for {
		select {
		case frame := <-frames:
			t.Fatalf("unexpected frame sent to the machine: %+v", frame)
		case <-deadline:
			return
		}
	}
}

func TestCompactionLoopGuardFallbacks(t *testing.T) {
	t.Parallel()
	t.Run("missing supports_turn_interrupt", func(t *testing.T) {
		t.Parallel()
		f, machine, agent, turn, _ := compactionLoopServerFixture(t, false)
		frames := collectMachineFrames(machine, "")
		for _, source := range []string{"u1", "u2", "u3"} {
			sendCompactionFrame(t, f, machine, agent, turn, source)
		}
		options := waitRecoveryOptions(t, f, agent.ID, "does not report supports_turn_interrupt")
		if !strings.Contains(options, "queued notes stay queued and no stop was sent") {
			t.Fatalf("options=%s", options)
		}
		if desired := loopAgentDesired(t, f, agent.ID); desired != "not_accepting" {
			t.Fatalf("desired=%q", desired)
		}
		waitNoMachineFrames(t, frames, 100*time.Millisecond)
	})
	for name, tc := range map[string]struct{ answer, want string }{
		"unsupported mode": {"unsupported_mode", "answered unsupported_mode"},
		"not running":      {"not_running", "answered not_running"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, machine, agent, turn, _ := compactionLoopServerFixture(t, true)
			frames := collectMachineFrames(machine, tc.answer)
			for _, source := range []string{"m1", "m2", "m3"} {
				sendCompactionFrame(t, f, machine, agent, turn, source)
			}
			options := waitRecoveryOptions(t, f, agent.ID, tc.want)
			if !strings.Contains(options, "queued notes stay queued and no stop was sent") {
				t.Fatalf("options=%s", options)
			}
			select {
			case frame := <-frames:
				if frame.Type != protocol.TurnInterrupt || frame.AgentID != agent.ID || frame.TurnID != turn.ID || frame.Reason != "compaction loop" {
					t.Fatalf("frame=%+v", frame)
				}
			case <-time.After(waitGuard):
				timedOut(t, "the turn_interrupt frame reaching the machine", waitGuard)
			}
			time.Sleep(50 * time.Millisecond)
			assertNoControlFrames(t, frames)
			if desired := loopAgentDesired(t, f, agent.ID); desired != "not_accepting" {
				t.Fatalf("desired=%q", desired)
			}
			if _, options := recoveryOptionsNow(t, f, agent.ID); !strings.Contains(options, tc.want) {
				t.Fatalf("recovery not preserved: %s", options)
			}
		})
	}
	t.Run("timeout", func(t *testing.T) {
		t.Parallel()
		f, machine, agent, turn, _ := compactionLoopServerFixture(t, true)
		f.srv.turnInterruptWait = 100 * time.Millisecond
		frames := collectMachineFrames(machine, "")
		for _, source := range []string{"t1", "t2", "t3"} {
			sendCompactionFrame(t, f, machine, agent, turn, source)
		}
		waitRecoveryOptions(t, f, agent.ID, "timed out; queued notes stay queued and no stop was sent")
		select {
		case frame := <-frames:
			if frame.Type != protocol.TurnInterrupt || frame.TurnID != turn.ID {
				t.Fatalf("frame=%+v", frame)
			}
		case <-time.After(waitGuard):
			timedOut(t, "the turn_interrupt frame reaching the machine", waitGuard)
		}
		assertNoControlFrames(t, frames)
		if desired := loopAgentDesired(t, f, agent.ID); desired != "not_accepting" {
			t.Fatalf("desired=%q", desired)
		}
		if _, options := recoveryOptionsNow(t, f, agent.ID); !strings.Contains(options, "timed out") {
			t.Fatalf("recovery not preserved: %s", options)
		}
	})
	t.Run("send failure", func(t *testing.T) {
		t.Parallel()
		f, machine, agent, turn, epoch := compactionLoopServerFixture(t, true)
		outcome := recordThreeCompactionsDirectly(t, f, agent, turn, epoch)
		f.srv.machineMu.Lock()
		delete(f.srv.machines, f.machineID)
		f.srv.machineMu.Unlock()
		f.srv.finishCompactionLoopGuard(context.Background(), machine, outcome)
		if _, options := recoveryOptionsNow(t, f, agent.ID); !strings.Contains(options, "interrupt send failed") {
			t.Fatalf("send failure not recorded: %s", options)
		}
	})
	t.Run("interrupt refused as unsupported", func(t *testing.T) {
		t.Parallel()
		f, machine, agent, turn, epoch := compactionLoopServerFixture(t, true)
		outcome := recordThreeCompactionsDirectly(t, f, agent, turn, epoch)
		f.srv.machineMu.Lock()
		f.srv.machines[f.machineID] = &machineConn{id: f.machineID, done: make(chan struct{}), sendQueue: make(chan protocol.Frame, 8),
			bound: map[string]int{}, pathPending: make(map[string]chan protocol.Frame)}
		f.srv.machineMu.Unlock()
		f.srv.finishCompactionLoopGuard(context.Background(), machine, outcome)
		if _, options := recoveryOptionsNow(t, f, agent.ID); !strings.Contains(options, "could not interrupt the current turn; queued notes stay queued and no stop was sent") {
			t.Fatalf("unsupported refusal not recorded: %s", options)
		}
	})
}
