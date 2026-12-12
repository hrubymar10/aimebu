package server

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/supervisor"
)

// End to end through a real supervisor.Journal and Client: a journal whose hello carries one turn the store does not know
// (a database restored beside a journal that survived) plus one valid turn is admitted, the unknown turn is named in the
// ack's unknown_turns, and the supervisor settles it in its journal — so the next hello carries nothing for it (the
// server's event count stays at one, no repeat), the turn leaves OpenTurns, and a journal that owed only that turn owes
// nothing more.
func TestHelloUnknownTurnSettlesInTheJournalEndToEnd(t *testing.T) {
	f := newFixture(t)
	f.seed()
	agent, turn, _, _ := f.execution(t)
	const unknownTurn = "trn_the_store_never_recorded"
	journal, err := supervisor.OpenJournal(context.Background(), filepath.Join(t.TempDir(), "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	// The journal's own inventory: the valid turn and the unknown one, both running as a surviving journal would carry them.
	if _, err := journal.RecordStart(context.Background(), supervisor.StartRecord{TurnID: turn.ID, AgentID: agent.ID, Generation: 0, Mode: "normal", SpecJSON: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	if _, err := journal.RecordStart(context.Background(), supervisor.StartRecord{TurnID: unknownTurn, AgentID: agent.ID, Generation: 0, Mode: "normal", SpecJSON: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	fake := adapter.NewFake()
	client := supervisor.NewClient(f.machineID, f.machineKey, f.http.URL, journal, fake)
	ready := make(chan struct{}, 1)
	client.OnReady = func() { ready <- struct{}{} }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- client.RunOnce(ctx) }()
	select {
	case <-ready:
	case <-time.After(machineWaitGuard):
		t.Fatal("supervisor did not connect")
	}
	// After one hello: the unknown turn left the inventory (the settle in the ack), the valid one is still held.
	open, err := journal.OpenTurns(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(open) != 1 || len(open[0].OpenTurns) != 1 || open[0].OpenTurns[0].TurnID != turn.ID {
		t.Fatalf("after hello 1 the inventory is not exactly the valid turn: %+v", open)
	}
	count := func() int {
		t.Helper()
		n := 0
		for _, event := range systemEvents(t, f) {
			if event.Kind == "supervisor_journal_unknown_turn" {
				n++
			}
		}
		return n
	}
	if n := count(); n != 1 {
		t.Fatalf("hello 1 recorded %d unknown-turn events, want 1", n)
	}
	// A second hello (the reconnect runs RunOnce again with the same journal): the unknown turn is gone from the journal, so
	// nothing is named again and the event count stays at one.
	machine, err := f.srv.machineForID(f.machineID)
	if err != nil {
		t.Fatal(err)
	}
	machine.stop()
	select {
	case err := <-done:
		// A stop closes the socket under the supervisor, so RunOnce ends with a read error; what matters is that it ended.
		_ = err
	case <-time.After(machineWaitGuard):
		t.Fatal("first RunOnce did not end")
	}
	fake2 := adapter.NewFake()
	ready2 := make(chan struct{}, 1)
	client2 := supervisor.NewClient(f.machineID, f.machineKey, f.http.URL, journal, fake2)
	client2.OnReady = func() { ready2 <- struct{}{} }
	done2 := make(chan error, 1)
	go func() { done2 <- client2.RunOnce(ctx) }()
	select {
	case <-ready2:
	case <-time.After(machineWaitGuard):
		t.Fatal("supervisor did not connect again")
	}
	// Let the second connection's hello land (the first client's socket is closed by RunOnce returning): the ack carried no
	// unknown turns, so no second event can be recorded. Read the feed after the connection is up.
	open2, err := journal.OpenTurns(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(open2) != 1 || len(open2[0].OpenTurns) != 1 || open2[0].OpenTurns[0].TurnID != turn.ID {
		t.Fatalf("after hello 2 the inventory is not exactly the valid turn: %+v", open2)
	}
	if n := count(); n != 1 {
		t.Fatalf("hello 2 recorded unknown-turn events again: %d", n)
	}
	// A journal that owed only the unknown turn owes nothing now: settle the valid turn the way the server's own ack of its
	// exit would, and Owes goes false.
	if err := journal.RecordExitInfo(context.Background(), turn.ID, adapter.ExitInfo{ExitCode: 0, TerminalEvent: true}); err != nil {
		t.Fatal(err)
	}
	if err := journal.AcknowledgeExit(context.Background(), turn.ID); err != nil {
		t.Fatal(err)
	}
	if journal.Owes(context.Background()) {
		t.Fatal("the journal still owes work after the unknown turn settled and the valid turn's exit was acknowledged")
	}
	cancel()
	for _, ch := range []chan error{done2} {
		select {
		case <-ch:
		case <-time.After(machineWaitGuard):
			t.Fatal("second RunOnce did not stop")
		}
	}
}
