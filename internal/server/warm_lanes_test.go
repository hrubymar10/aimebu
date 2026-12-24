package server

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

func warmHeldCount(f *fixture, machine *machineConn) int {
	f.srv.warmSeenMu.Lock()
	defer f.srv.warmSeenMu.Unlock()
	return f.srv.warmSeen[machine.id].count
}

func warmSavedCount(t *testing.T, f *fixture, machineID string) int {
	t.Helper()
	record, ok := f.srv.Store.WarmSeen(machineID)
	if !ok {
		t.Fatal("no saved warm report")
	}
	return record.Count
}

// storeWarmSeenSave is the default save path through the store's state file,
// for tests that wrap the save seam to count calls.
func storeWarmSeenSave(f *fixture) func(context.Context, string, string) error {
	return func(ctx context.Context, key, value string) error {
		var record warmSeenRecord
		if err := json.Unmarshal([]byte(value), &record); err != nil {
			return err
		}
		return f.srv.Store.SetWarmSeen(ctx, strings.TrimPrefix(key, warmSeenKeyPrefix), record)
	}
}

func TestWarmStateStaleAfterClaimIsIgnoredInFull(t *testing.T) {
	f := newFixture(t)
	f.seed()
	agent, _ := f.createToolAgent(t, "role_worker_default")
	runtime, err := f.db.AgentRuntimeByID(t.Context(), agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	machine := connectHost(t, f, true)
	machine.journalID = "warm-claim"
	machine.helloAcked.Store(true)
	var saves atomic.Int64
	baseSave := storeWarmSeenSave(f)
	f.srv.saveWarmSeen = func(ctx context.Context, key, value string) error {
		saves.Add(1)
		return baseSave(ctx, key, value)
	}
	f.srv.handleWarmClaim(machine, protocol.Frame{ReqID: "claim", WarmSeq: 5, WarmCount: 2})
	if ack := <-machine.sendQueue; ack.Type != protocol.WarmClaimAckFrame || ack.ReqID != "claim" {
		t.Fatalf("claim ack = %+v", ack)
	}
	if saves.Load() != 1 || warmHeldCount(f, machine) != 2 || warmSavedCount(t, f, machine.id) != 2 {
		t.Fatalf("claim count not saved: saves=%d held=%d saved=%d", saves.Load(), warmHeldCount(f, machine), warmSavedCount(t, f, machine.id))
	}
	initial := &protocol.WarmReport{Seq: 5, Processes: 2, Agents: []protocol.WarmAgent{{AgentID: runtime.ID, State: "idle"}}}
	machine.warmMu.Lock()
	machine.warm = initial
	machine.warmMu.Unlock()
	retiring := &machineConn{id: machine.id, journalID: "old", sendQueue: make(chan protocol.Frame, 1), done: make(chan struct{})}
	close(retiring.done)
	retiring.closedAt.Store(time.Now().Add(-time.Hour).UnixNano())
	f.srv.machineMu.Lock()
	f.srv.retiringMachines = map[string]map[string]*machineConn{machine.id: {"old": retiring}}
	f.srv.machineMu.Unlock()
	before := countEvents(t, f, agent.ID, "agent_warm_working")
	stale := &protocol.WarmReport{Seq: 4, Processes: 7, Agents: []protocol.WarmAgent{{AgentID: runtime.ID, State: "busy"}}}
	f.srv.handleWarmState(t.Context(), machine, protocol.Frame{Warm: stale})
	if saves.Load() != 1 || warmHeldCount(f, machine) != 2 || warmSavedCount(t, f, machine.id) != 2 {
		t.Fatalf("stale warm_state changed count: saves=%d held=%d saved=%d", saves.Load(), warmHeldCount(f, machine), warmSavedCount(t, f, machine.id))
	}
	machine.warmMu.Lock()
	snapshot := machine.warm
	machine.warmMu.Unlock()
	if snapshot != initial || snapshot.Seq != 5 {
		t.Fatalf("stale warm_state changed snapshot: %+v", snapshot)
	}
	if got := countEvents(t, f, agent.ID, "agent_warm_working"); got != before {
		t.Fatalf("stale warm_state emitted warm-working event: %d -> %d", before, got)
	}
	f.srv.machineMu.Lock()
	_, retiredStillThere := f.srv.retiringMachines[machine.id]["old"]
	f.srv.machineMu.Unlock()
	if !retiredStillThere {
		t.Fatal("stale warm_state dropped a retiring connection")
	}
	newer := &protocol.WarmReport{Seq: 6, Processes: 1, Agents: []protocol.WarmAgent{{AgentID: runtime.ID, State: "busy"}}}
	f.srv.handleWarmState(t.Context(), machine, protocol.Frame{Warm: newer})
	if saves.Load() != 2 || warmHeldCount(f, machine) != 1 || warmSavedCount(t, f, machine.id) != 1 {
		t.Fatalf("newer warm_state not applied: saves=%d held=%d saved=%d", saves.Load(), warmHeldCount(f, machine), warmSavedCount(t, f, machine.id))
	}
	machine.warmMu.Lock()
	snapshot = machine.warm
	machine.warmMu.Unlock()
	if snapshot != newer || snapshot.Seq != 6 {
		t.Fatalf("newer warm_state snapshot = %+v", snapshot)
	}
	if got := countEvents(t, f, agent.ID, "agent_warm_working"); got != before+1 {
		t.Fatalf("newer warm_state warm-working events = %d, want %d", got, before+1)
	}
	f.srv.machineMu.Lock()
	_, retiredStillThere = f.srv.retiringMachines[machine.id]["old"]
	f.srv.machineMu.Unlock()
	if retiredStillThere {
		t.Fatal("newer warm_state should drop the stale closed retiring connection")
	}
}

func TestWarmStateStaleAfterScopeOnIsIgnored(t *testing.T) {
	f := newFixture(t)
	f.seed()
	agent, _ := f.createToolAgent(t, "role_worker_default")
	runtime, err := f.db.AgentRuntimeByID(t.Context(), agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	machine := connectHost(t, f, true)
	machine.journalID = "warm-scope"
	var saves atomic.Int64
	f.srv.saveWarmSeen = func(context.Context, string, string) error { saves.Add(1); return nil }
	f.srv.handleKeepAliveScope(machine, protocol.Frame{ReqID: "scope", AgentID: runtime.ID, ScopeOn: true, ScopeGen: "g1", WarmSeq: 6}, func(string) bool { return true })
	if ack := <-machine.sendQueue; ack.Type != protocol.KeepAliveScopeAckFrame || ack.ReqID != "scope" {
		t.Fatalf("scope ack = %+v", ack)
	}
	if !f.srv.keepAliveScoped(runtime.ID) || saves.Load() != 1 || warmHeldCount(f, machine) != 1 {
		t.Fatalf("scope-on not applied: scoped=%t saves=%d held=%d", f.srv.keepAliveScoped(runtime.ID), saves.Load(), warmHeldCount(f, machine))
	}
	stale := &protocol.WarmReport{Seq: 5, Processes: 3, Agents: []protocol.WarmAgent{{AgentID: runtime.ID, State: "busy"}}}
	f.srv.handleWarmState(t.Context(), machine, protocol.Frame{Warm: stale})
	if saves.Load() != 1 || warmHeldCount(f, machine) != 1 {
		t.Fatalf("stale state after scope-on changed count: saves=%d held=%d", saves.Load(), warmHeldCount(f, machine))
	}
	machine.warmMu.Lock()
	snapshot := machine.warm
	machine.warmMu.Unlock()
	if snapshot != nil {
		t.Fatalf("stale state after scope-on changed snapshot: %+v", snapshot)
	}
	if got := countEvents(t, f, agent.ID, "agent_warm_working"); got != 0 {
		t.Fatalf("stale state after scope-on emitted %d events", got)
	}
	newer := &protocol.WarmReport{Seq: 7, Processes: 2, Agents: []protocol.WarmAgent{{AgentID: runtime.ID, State: "busy"}}}
	f.srv.handleWarmState(t.Context(), machine, protocol.Frame{Warm: newer})
	if saves.Load() != 2 || warmHeldCount(f, machine) != 2 {
		t.Fatalf("newer state not applied: saves=%d held=%d", saves.Load(), warmHeldCount(f, machine))
	}
	machine.warmMu.Lock()
	snapshot = machine.warm
	machine.warmMu.Unlock()
	if snapshot != newer {
		t.Fatalf("newer state snapshot = %+v", snapshot)
	}
	if got := countEvents(t, f, agent.ID, "agent_warm_working"); got != 1 {
		t.Fatalf("newer state warm-working events = %d", got)
	}
}

func TestWarmLegacyZeroAndReplacementWatermark(t *testing.T) {
	t.Run("legacy zero applies each time", func(t *testing.T) {
		f := newFixture(t)
		f.seed()
		machine := connectHost(t, f, true)
		machine.journalID = "legacy"
		f.srv.handleWarmState(t.Context(), machine, protocol.Frame{Warm: &protocol.WarmReport{Seq: 0, Processes: 2}})
		if machine.warm == nil || machine.warm.Seq != 0 || warmHeldCount(f, machine) != 2 {
			t.Fatalf("legacy state not applied: warm=%+v held=%d", machine.warm, warmHeldCount(f, machine))
		}
		f.srv.handleWarmState(t.Context(), machine, protocol.Frame{Warm: &protocol.WarmReport{Seq: 0, Processes: 3}})
		if machine.warm == nil || machine.warm.Processes != 3 || warmHeldCount(f, machine) != 3 {
			t.Fatalf("legacy state did not apply again: warm=%+v held=%d", machine.warm, warmHeldCount(f, machine))
		}
	})
	t.Run("replacement resets watermark without comparing inherited snapshot", func(t *testing.T) {
		f := newFixture(t)
		f.seed()
		old := connectHost(t, f, true)
		old.journalID = "old-journal"
		old.helloAcked.Store(true)
		inherited := &protocol.WarmReport{Seq: 10, Processes: 1, Agents: []protocol.WarmAgent{{AgentID: "agt_warm", State: "idle"}}}
		f.srv.handleWarmState(t.Context(), old, protocol.Frame{Warm: inherited})
		if old.warm != inherited || warmHeldCount(f, old) != 1 {
			t.Fatalf("old warm state not applied: %+v %d", old.warm, warmHeldCount(f, old))
		}
		next := &machineConn{id: old.id, journalID: "new-journal", supportsWarm: true, helloAcked: atomic.Bool{}, sendQueue: make(chan protocol.Frame, 8), done: make(chan struct{})}
		next.warm = old.warm // replacement copies the snapshot under machineMu/warmMu
		f.srv.machineMu.Lock()
		f.srv.machines[old.id] = next
		f.srv.machineMu.Unlock()
		var saves atomic.Int64
		f.srv.saveWarmSeen = func(context.Context, string, string) error { saves.Add(1); return nil }
		fresh := &protocol.WarmReport{Seq: 1, Processes: 2, Agents: []protocol.WarmAgent{{AgentID: "agt_warm", State: "busy"}}}
		f.srv.handleWarmState(t.Context(), next, protocol.Frame{Warm: fresh})
		if saves.Load() != 1 {
			t.Fatalf("new connection seq 1 did not apply: saves=%d", saves.Load())
		}
		next.warmMu.Lock()
		snapshot := next.warm
		next.warmMu.Unlock()
		if snapshot != fresh || snapshot.Seq != 1 {
			t.Fatalf("new connection snapshot = %+v", snapshot)
		}
		f.srv.warmSeenMu.Lock()
		entry := f.srv.warmByInstance[next.id][next.journalID]
		f.srv.warmSeenMu.Unlock()
		if entry.count != 2 || entry.seq != 1 || entry.conn != next {
			t.Fatalf("new journal watermark = %+v", entry)
		}
		// The old connection's later state cannot change the new snapshot or watermark.
		old.warmMu.Lock()
		beforeOld := old.warm
		old.warmMu.Unlock()
		f.srv.handleWarmState(t.Context(), old, protocol.Frame{Warm: &protocol.WarmReport{Seq: 11, Processes: 9}})
		next.warmMu.Lock()
		afterNext := next.warm
		next.warmMu.Unlock()
		old.warmMu.Lock()
		afterOld := old.warm
		old.warmMu.Unlock()
		if afterNext != fresh || afterOld != beforeOld {
			t.Fatalf("old connection changed snapshots: old=%+v next=%+v", afterOld, afterNext)
		}
		// A claim/state at the new connection's own seq 1 is stale after state seq 1, but still acknowledged.
		f.srv.handleWarmClaim(next, protocol.Frame{ReqID: "new-claim", WarmSeq: 1, WarmCount: 7})
		if ack := <-next.sendQueue; ack.Type != protocol.WarmClaimAckFrame || ack.ReqID != "new-claim" {
			t.Fatalf("stale claim on new connection must still be acknowledged: %+v", ack)
		}
		if saves.Load() != 1 || warmHeldCount(f, next) != 3 {
			t.Fatalf("stale claim saved: saves=%d held=%d", saves.Load(), warmHeldCount(f, next))
		}
	})
}

func TestWarmSaveFailureAndStaleAck(t *testing.T) {
	f := newFixture(t)
	f.seed()
	machine := connectHost(t, f, true)
	machine.journalID = "warm-ack"
	var saves atomic.Int64
	f.srv.saveWarmSeen = func(context.Context, string, string) error { saves.Add(1); return nil }
	f.srv.handleWarmClaim(machine, protocol.Frame{ReqID: "c1", WarmSeq: 5, WarmCount: 1})
	<-machine.sendQueue
	saves.Store(0)
	// Stale claim and scope-on: acknowledged, scope applied, no save.
	f.srv.handleWarmClaim(machine, protocol.Frame{ReqID: "c2", WarmSeq: 4, WarmCount: 9})
	if ack := <-machine.sendQueue; ack.Type != protocol.WarmClaimAckFrame || ack.ReqID != "c2" {
		t.Fatalf("stale claim ack = %+v", ack)
	}
	f.srv.handleKeepAliveScope(machine, protocol.Frame{ReqID: "s1", AgentID: "agt_ping", ScopeOn: true, ScopeGen: "g", WarmSeq: 4}, func(string) bool { return true })
	if ack := <-machine.sendQueue; ack.Type != protocol.KeepAliveScopeAckFrame || ack.ReqID != "s1" {
		t.Fatalf("stale scope ack = %+v", ack)
	}
	if saves.Load() != 0 || warmHeldCount(f, machine) != 1 || !f.srv.keepAliveScoped("agt_ping") {
		t.Fatalf("stale ack saved or failed to scope: saves=%d held=%d scoped=%t", saves.Load(), warmHeldCount(f, machine), f.srv.keepAliveScoped("agt_ping"))
	}
	// Save failure: no claim ack, no scope, and warm_state leaves snapshot alone.
	old := &protocol.WarmReport{Seq: 5, Processes: 1}
	machine.warmMu.Lock()
	machine.warm = old
	machine.warmMu.Unlock()
	f.srv.saveWarmSeen = func(context.Context, string, string) error { return errors.New("disk full") }
	f.srv.handleWarmClaim(machine, protocol.Frame{ReqID: "c3", WarmSeq: 6, WarmCount: 2})
	if len(machine.sendQueue) != 0 {
		t.Fatalf("failed claim was acknowledged: %+v", <-machine.sendQueue)
	}
	failed := connectHost(t, f, true)
	failed.journalID = "warm-fail-2"
	failed.sendQueue = make(chan protocol.Frame, 8)
	failed.warmMu.Lock()
	failed.warm = old
	failed.warmMu.Unlock()
	f.srv.handleKeepAliveScope(failed, protocol.Frame{ReqID: "s2", AgentID: "agt_ping2", ScopeOn: true, ScopeGen: "g", WarmSeq: 6}, func(string) bool { return true })
	if len(failed.sendQueue) != 0 || f.srv.keepAliveScoped("agt_ping2") {
		t.Fatal("failed scope-on was acknowledged or applied")
	}
	f.srv.handleWarmState(t.Context(), failed, protocol.Frame{Warm: &protocol.WarmReport{Seq: 6, Processes: 4}})
	failed.warmMu.Lock()
	snapshot := failed.warm
	failed.warmMu.Unlock()
	if snapshot != old || warmHeldCount(f, failed) != 1 {
		t.Fatalf("failed warm_state changed state: snapshot=%+v held=%d", snapshot, warmHeldCount(f, failed))
	}
}

func TestWarmConcurrentClaimScopeState(t *testing.T) {
	f := newFixture(t)
	f.seed()
	machine := connectHost(t, f, true)
	machine.journalID = "warm-concurrent"
	machine.sendQueue = make(chan protocol.Frame, 512)
	var saves atomic.Int64
	baseSave := storeWarmSeenSave(f)
	f.srv.saveWarmSeen = func(ctx context.Context, key, value string) error {
		saves.Add(1)
		return baseSave(ctx, key, value)
	}
	var wg sync.WaitGroup
	for seq := uint64(1); seq <= 30; seq++ {
		seq := seq
		wg.Add(1)
		go func() {
			defer wg.Done()
			switch seq % 3 {
			case 0:
				f.srv.handleWarmClaim(machine, protocol.Frame{ReqID: fmt.Sprintf("c%d", seq), WarmSeq: seq, WarmCount: int(seq)})
			case 1:
				f.srv.handleKeepAliveScope(machine, protocol.Frame{ReqID: fmt.Sprintf("s%d", seq), AgentID: "agt_ping", ScopeOn: true, ScopeGen: fmt.Sprintf("g-%d", seq), WarmSeq: seq}, func(string) bool { return true })
			case 2:
				f.srv.handleWarmState(t.Context(), machine, protocol.Frame{Warm: &protocol.WarmReport{Seq: seq, Processes: int(seq)}})
			}
		}()
	}
	wg.Wait()
	if warmHeldCount(f, machine) != 30 || warmSavedCount(t, f, machine.id) != 30 {
		t.Fatalf("concurrent result: held=%d saved=%d", warmHeldCount(f, machine), warmSavedCount(t, f, machine.id))
	}
	f.srv.warmSeenMu.Lock()
	entry := f.srv.warmByInstance[machine.id][machine.journalID]
	f.srv.warmSeenMu.Unlock()
	if entry.seq != 30 || entry.count != 30 {
		t.Fatalf("concurrent watermark = %+v", entry)
	}
	if saves.Load() == 0 {
		t.Fatal("no save happened")
	}
}

func TestKeepAliveScopeGenReorder(t *testing.T) {
	f := newFixture(t)
	f.seed()
	machine := connectHost(t, f, true)
	machine.journalID = "scope-gen"
	runsHere := func(string) bool { return true }
	for _, frame := range []protocol.Frame{
		{ReqID: "g1-on", AgentID: "agt_ping", ScopeOn: true, ScopeGen: "G1", WarmSeq: 1},
		{ReqID: "g2-on", AgentID: "agt_ping", ScopeOn: true, ScopeGen: "G2", WarmSeq: 2},
		{ReqID: "g1-off", AgentID: "agt_ping", ScopeOn: false, ScopeGen: "G1"},
	} {
		f.srv.handleKeepAliveScope(machine, frame, runsHere)
		<-machine.sendQueue
	}
	f.srv.kaScopeMu.Lock()
	lease := f.srv.kaScope["agt_ping"]
	f.srv.kaScopeMu.Unlock()
	if lease.gen != "G2" || !f.srv.keepAliveScoped("agt_ping") {
		t.Fatalf("late off G1 cleared newer scope: %+v", lease)
	}
	f.srv.handleKeepAliveScope(machine, protocol.Frame{ReqID: "g2-off", AgentID: "agt_ping", ScopeOn: false, ScopeGen: "G2"}, runsHere)
	<-machine.sendQueue
	if f.srv.keepAliveScoped("agt_ping") {
		t.Fatal("off for current gen did not clear scope")
	}
}

func TestWarmClaimWhileAnswerHeldAndWarmEnded(t *testing.T) {
	f := newFixture(t)
	agent, turn, _, _ := f.execution(t)
	runtime, err := f.db.AgentRuntimeByID(t.Context(), agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	var saves atomic.Int64
	f.srv.saveWarmSeen = func(context.Context, string, string) error { saves.Add(1); return nil }
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	var enteredOnce sync.Once
	f.srv.applyAnswer = func(ctx context.Context, input store.AnswerInput) (store.AnswerReceipt, error) {
		enteredOnce.Do(func() { close(entered) })
		select {
		case <-release:
			return f.db.ApplyAnswer(ctx, input)
		case <-ctx.Done():
			return store.AnswerReceipt{}, ctx.Err()
		}
	}
	conn, _ := dialInstance(t, f, "warm-claim-answer", "v1", nil, []protocol.HelloAgent{{AgentID: agent.ID, Generation: 0}})
	active := activeMachineConn(t, f)
	answerRaw, _ := taskAnswerRaw(t, f, agent.ID, turn.ID, 0)
	writeCtx, cancel := context.WithTimeout(t.Context(), machineWaitGuard)
	if err := conn.Write(writeCtx, websocket.MessageText, answerRaw); err != nil {
		cancel()
		t.Fatal(err)
	}
	cancel()
	select {
	case <-entered:
	case <-time.After(machineWaitGuard):
		t.Fatal("answer did not begin")
	}
	writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.WarmClaimFrame, ReqID: "claim", WarmSeq: 1, WarmCount: 1})
	waitFrameWithin(t, conn, func(frame protocol.Frame) bool {
		return frame.Type == protocol.WarmClaimAckFrame && frame.ReqID == "claim"
	}, 3*time.Second, "warm_claim ack increasing count while answer held")
	if saves.Load() != 1 || warmHeldCount(f, active) != 1 {
		t.Fatalf("increasing warm claim not saved while answer held: saves=%d held=%d", saves.Load(), warmHeldCount(f, active))
	}
	writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.WarmEndedFrame, AgentID: runtime.ID, Generation: 0, Message: "idle window"})
	// warm_process_ended for the same agent is behind the held answer on the agent lane.
	time.Sleep(30 * time.Millisecond)
	if got := countEvents(t, f, agent.ID, "warm_process_ended"); got != 0 {
		t.Fatalf("warm_process_ended overtook the held answer: %d events", got)
	}
	unblock()
	receipt := waitFrameWithin(t, conn, func(frame protocol.Frame) bool { return frame.Type == protocol.Receipt && frame.TurnID == turn.ID }, machineWaitGuard, "receipt")
	if receipt.Result != "committed" {
		t.Fatalf("receipt = %+v", receipt)
	}
	waitCondition(t, machineWaitGuard, "warm_process_ended recorded after receipt", func() bool {
		return countEvents(t, f, agent.ID, "warm_process_ended") == 1
	})
	if warmHeldCount(f, active) != 1 {
		t.Fatalf("warm_process_ended changed warm count: %d", warmHeldCount(f, active))
	}
}

func TestWarmStateAndWarmEndedBothOrders(t *testing.T) {
	for _, stateFirst := range []bool{true, false} {
		name := "state first"
		if !stateFirst {
			name = "end first"
		}
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.seed()
			agent, _ := f.createToolAgent(t, "role_worker_default")
			runtime, err := f.db.AgentRuntimeByID(t.Context(), agent.ID)
			if err != nil {
				t.Fatal(err)
			}
			machine := connectHost(t, f, true)
			machine.journalID = "warm-ended-order"
			state := protocol.Frame{Warm: &protocol.WarmReport{Seq: 1, Processes: 1, Agents: []protocol.WarmAgent{{AgentID: runtime.ID, State: "idle"}}}}
			ended := protocol.Frame{V: protocol.Version, Type: protocol.WarmEndedFrame, AgentID: runtime.ID, Generation: 0, Message: "idle window"}
			applyState := func() { f.srv.handleWarmState(t.Context(), machine, state) }
			applyEnd := func() { f.srv.handleWarmEnded(t.Context(), machine, ended) }
			if stateFirst {
				applyState()
				applyEnd()
			} else {
				applyEnd()
				applyState()
			}
			if countEvents(t, f, agent.ID, "warm_process_ended") != 1 {
				t.Fatal("warm_process_ended not recorded once")
			}
			if warmHeldCount(f, machine) != 1 || machine.warm == nil || machine.warm.Seq != 1 || machine.warm.Processes != 1 {
				t.Fatalf("state not authoritative: held=%d warm=%+v", warmHeldCount(f, machine), machine.warm)
			}
		})
	}
}

func TestWarmClaimSurvivesAnswerEndAndSpawnOrder(t *testing.T) {
	// Same-agent pairs: warm_claim is ordered on the control lane; the agent lane's answer/end/spawn_result do not alter the durable warm count.
	f := newFixture(t)
	agent, turn, _, _ := f.execution(t)
	f.srv.saveWarmSeen = func(context.Context, string, string) error { return nil }
	conn, _ := dialInstance(t, f, "warm-pair", "v1", nil, []protocol.HelloAgent{{AgentID: agent.ID, Generation: 0}})
	active := activeMachineConn(t, f)
	writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.WarmClaimFrame, ReqID: "claim-a", WarmSeq: 1, WarmCount: 2})
	waitFrameWithin(t, conn, func(frame protocol.Frame) bool {
		return frame.Type == protocol.WarmClaimAckFrame && frame.ReqID == "claim-a"
	}, machineWaitGuard, "warm claim ack")
	answerRaw, _ := taskAnswerRaw(t, f, agent.ID, turn.ID, 0)
	writeCtx, cancel := context.WithTimeout(t.Context(), machineWaitGuard)
	if err := conn.Write(writeCtx, websocket.MessageText, answerRaw); err != nil {
		cancel()
		t.Fatal(err)
	}
	cancel()
	waitFrameWithin(t, conn, func(frame protocol.Frame) bool { return frame.Type == protocol.Receipt && frame.TurnID == turn.ID }, machineWaitGuard, "answer receipt with warm count")
	if warmHeldCount(f, active) != 2 {
		t.Fatalf("warm count after answer = %d", warmHeldCount(f, active))
	}
	// A later warm_process_ended on the agent lane does not undo the claim's count.
	writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.WarmEndedFrame, AgentID: agent.ID, Generation: 0, Message: "ended"})
	waitCondition(t, machineWaitGuard, "warm end after claim", func() bool { return countEvents(t, f, agent.ID, "warm_process_ended") == 1 })
	if warmHeldCount(f, active) != 2 {
		t.Fatalf("warm_process_ended changed warm count: %d", warmHeldCount(f, active))
	}
}
