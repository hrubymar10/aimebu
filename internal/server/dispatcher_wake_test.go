package server

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/goccy/go-json"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/store"
	"github.com/hrubymar10/aimebu/v2/internal/supervisor"
)

// wakeScene is an idle agent with a live fake supervisor and a running
// dispatcher whose fallback tick is an hour: after the startup passes, only a
// wake can make the dispatcher deliver a new message.
type wakeScene struct {
	f       *fixture
	agentID string
	d       *Dispatcher
	cancel  context.CancelFunc
	stop    func()
}

// waitQuiescent waits until the dispatcher has run a pass and then stays still
// for the settle window. With the fallback tick far away, a still pass counter
// means the loop is blocked on its wake channel: any signal a committed change
// sent has long been consumed, so a pass that starts after this point was
// caused by whatever the test does next, not by the queue draining late.
func waitQuiescent(t *testing.T, d *Dispatcher, settle time.Duration) {
	t.Helper()
	deadline := time.Now().Add(machineWaitGuard)
	for d.passes.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("the dispatcher ran no pass within %s", machineWaitGuard)
		}
		time.Sleep(5 * time.Millisecond)
	}
	for {
		before := d.passes.Load()
		time.Sleep(settle)
		if d.passes.Load() == before {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the dispatcher kept running passes for %s: it never went quiet", machineWaitGuard)
		}
	}
}

func startWakeScene(t *testing.T, removeWake bool) *wakeScene {
	f := newFixture(t)
	f.seed()
	ctx := context.Background()
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT OR REPLACE INTO role(id,key,label,body,role_key,spawn_defaults_json) VALUES ('role_wake','worker','Worker','worker','worker',COALESCE((SELECT spawn_defaults_json FROM role WHERE role_key='worker'),'[]'))`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('chk_wake',?,?,?)`, f.project.ID, f.machineID, "/tmp/wake")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	agent, err := f.db.CreateAgent(ctx, store.Agent{Slug: "wake", ProjectID: f.project.ID, RoleID: "role_wake", Tool: "fake", Variant: "test", Model: "test", Provider: "test", MachineID: f.machineID, CheckoutID: "chk_wake", KeyHash: "key", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.AddMember(ctx, f.room.ID, "agent", agent.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES ('ses_wake',?,0,'fresh_with_history','2026-11-24T00:00:00.000000000Z')`, agent.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	journal, err := supervisor.OpenJournal(ctx, filepath.Join(t.TempDir(), "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	fake := adapter.NewFake()
	fake.ScriptDefault(adapter.Step{Kind: adapter.StepEmit, Event: adapter.Event{Kind: adapter.EventFinalAnswer, Answer: json.RawMessage(`{"messages":[]}`)}}, adapter.Step{Kind: adapter.StepExit, Exit: adapter.ExitInfo{TerminalEvent: true}})
	client := supervisor.NewClient(f.machineID, f.machineKey, f.http.URL, journal, fake)
	ready := make(chan struct{}, 1)
	client.OnReady = func() { ready <- struct{}{} }
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- client.RunOnce(runCtx) }()
	select {
	case <-ready:
	case <-t.Context().Done():
		t.Fatal(t.Context().Err())
	}
	dispatcher := NewDispatcher(f.srv)
	dispatchDone := make(chan struct{})
	go func() {
		defer close(dispatchDone)
		dispatcher.Run(runCtx, time.Hour, nil)
	}()
	// Wait for the startup sweeps and their passes to be over (a still pass
	// counter, not a guess at how long they take), so the message the test
	// posts is the only thing left to do and nothing else can wake the pass.
	waitQuiescent(t, dispatcher, time.Second)
	if removeWake {
		f.db.SetDispatchWake(nil)
		f.srv.setDispatchWake(nil)
	}
	return &wakeScene{f: f, agentID: agent.ID, d: dispatcher, cancel: cancel, stop: func() {
		cancel()
		<-dispatchDone
		<-done
		journal.Close()
	}}
}

// post sends a message to the room and returns its id.
func (w *wakeScene) post(t *testing.T) string {
	response := w.f.request("POST", "/api/rooms/"+w.f.room.ID+"/messages", map[string]string{"body": "please wake"}, true)
	defer response.Body.Close()
	if response.StatusCode != 201 {
		t.Fatalf("post status=%d", response.StatusCode)
	}
	var message struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(response.Body).Decode(&message); err != nil {
		t.Fatal(err)
	}
	return message.ID
}

// A committed change that can create dispatch work wakes the pass, so a new
// message to an idle agent is dispatched without waiting for the fallback
// tick. The tick here is an hour, so only the wake can deliver the message:
// the test proves the dispatch was caused by the wake (see the counter-test
// below, where the wake is removed and the message stays queued), not that it
// was fast. The bound is a generous failure cutoff, not a latency claim.
func TestWakeDispatchesANewMessageWithoutTheFallbackTick(t *testing.T) {
	scene := startWakeScene(t, false)
	defer scene.stop()
	ctx := context.Background()
	id := scene.post(t)
	start := time.Now()
	for {
		note, err := scene.f.db.NoteForAgentMessage(ctx, scene.agentID, id)
		if err != nil {
			t.Fatalf("note for message: %v", err)
		}
		if note.State != "queued" {
			return
		}
		if time.Since(start) > 10*time.Second {
			t.Fatalf("message still queued after %s (note state %q): the wake did not dispatch it", time.Since(start), note.State)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// The counter-test: with the wake removed and the fallback tick an hour away,
// nothing dispatches the message, so it stays queued. Together with the test
// above this shows the wake is what delivers it.
func TestWithoutTheWakeANewMessageStaysQueued(t *testing.T) {
	scene := startWakeScene(t, true)
	defer scene.stop()
	ctx := context.Background()
	id := scene.post(t)
	// The bound is a generous failure cutoff, not a latency claim. With the wake
	// gone and the fallback tick an hour away the dispatcher must not run at all,
	// so the pass counter itself is the assertion: any pass in the window is
	// already a failure, whether or not it reached the message.
	before := scene.d.passes.Load()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if now := scene.d.passes.Load(); now != before {
			t.Fatalf("a pass ran after the wake was removed (%d passes before, %d now): something dispatches without a wake", before, now)
		}
		note, err := scene.f.db.NoteForAgentMessage(ctx, scene.agentID, id)
		if err != nil {
			t.Fatalf("note for message: %v", err)
		}
		if note.State != "queued" {
			t.Fatalf("message left the queue without a wake or a tick (note state %q): something else dispatches it", note.State)
		}
		if time.Now().After(deadline) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// An idle server passes at most about once per fallback interval: writes wake
// it, but nothing writes while it is idle, so the counter crawls with the
// fallback tick instead of the old 100 ms busy pass.
func TestIdleServerPassesAtTheFallbackCadence(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	ctx := context.Background()
	dispatcher := NewDispatcher(f.srv)
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	dispatchDone := make(chan struct{})
	go func() {
		defer close(dispatchDone)
		dispatcher.Run(runCtx, 250*time.Millisecond, nil)
	}()
	// The startup sweep passes first; count only after the loop is cycling on
	// the fallback tick (two passes on the counter), not after a guess at how
	// long the startup takes.
	deadline := time.Now().Add(machineWaitGuard)
	for dispatcher.passes.Load() < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("the dispatcher ran %d passes within %s, want the fallback tick to cycle", dispatcher.passes.Load(), machineWaitGuard)
		}
		time.Sleep(5 * time.Millisecond)
	}
	before := dispatcher.passes.Load()
	time.Sleep(1 * time.Second)
	after := dispatcher.passes.Load()
	// One pass per 250 ms fallback tick, plus slack for the pass that was
	// running when the window opened and the one its own writes woke.
	if ran := after - before; ran > 8 {
		t.Fatalf("idle server ran %d passes in 1 s (fallback 250 ms would run 4): it is not driven by the fallback tick alone", ran)
	}
	if ran := after - before; ran < 2 {
		t.Fatalf("idle server ran %d passes in 1 s: the fallback tick did not run", ran)
	}
	// With no team-flow change under way the pass skips the step entirely.
	if runs := f.db.FlowMigrationAdvanceRuns(); runs != 0 {
		t.Fatalf("idle server advanced team flow migrations %d times", runs)
	}
	if f.db.TeamFlowMigrationBusy() {
		t.Fatal("no team flow change is under way, but the store says one is")
	}
	cancel()
	<-dispatchDone
}

// An idle server commits no write transaction: no pass step, sweep, or
// keep-alive bookkeeping may write when nothing changed. The counter sees the
// transactions the store commits; the unchanged WAL file sees any other write.
func TestIdleServerCommitsNoWrites(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	ctx := context.Background()
	// Scheduled cleanup is a legitimate write during its daily window. Keep
	// this test about the idle dispatch loop regardless of the wall clock.
	off := false
	if _, err := f.db.SetCleanupSettings(ctx, &off, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	dispatcher := NewDispatcher(f.srv)
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	dispatchDone := make(chan struct{})
	go func() {
		defer close(dispatchDone)
		dispatcher.Run(runCtx, 2*time.Second, nil)
	}()
	// The startup sweeps and their passes end before the loop's second pass: wait
	// for two passes on the counter instead of guessing how long the startup takes.
	deadline := time.Now().Add(machineWaitGuard)
	for dispatcher.passes.Load() < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("the dispatcher ran %d passes within %s, want the fallback tick to cycle", dispatcher.passes.Load(), machineWaitGuard)
		}
		time.Sleep(5 * time.Millisecond)
	}
	before := f.db.WriteCommits()
	walBefore := walBytes(t, f.db.DBPath())
	// Long enough for the ten-second sweeps to have run inside the window.
	time.Sleep(12 * time.Second)
	if after := f.db.WriteCommits(); after != before {
		t.Fatalf("an idle server committed %d write transactions in 12 s", after-before)
	}
	if walAfter := walBytes(t, f.db.DBPath()); walAfter != walBefore {
		t.Fatalf("the WAL grew by %d bytes while the server was idle", walAfter-walBefore)
	}
	cancel()
	<-dispatchDone
}

func walBytes(t *testing.T, dbPath string) int64 {
	t.Helper()
	info, err := os.Stat(dbPath + "-wal")
	if err != nil {
		return 0
	}
	return info.Size()
}
