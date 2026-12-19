package server

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/store"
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

// End to end through a real supervisor.Journal and Client: a journal carrying an exited, unacknowledged turn of an agent
// that was revoked or moved away, plus a healthy bound agent's exited turn. The hello is admitted (no policy close), the
// stale turn is named in unknown_turns and settled in the journal, the healthy exit is replayed and acknowledged, and the
// journal owes nothing — so a drain finishes and a second hello carries nothing and records no event again.
func TestHelloUnboundTurnSettlesInTheJournalEndToEnd(t *testing.T) {
	cases := []struct {
		name   string
		unbind func(t *testing.T, f *fixture, agent store.Agent)
	}{
		{"revoked", func(t *testing.T, f *fixture, agent store.Agent) {
			if err := f.db.RevokeAgent(context.Background(), agent.ID); err != nil {
				t.Fatal(err)
			}
		}},
		{"moved", func(t *testing.T, f *fixture, agent store.Agent) {
			moveAgentOffMachine(t, f, agent.ID)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			healthy, healthyTurn, _, _ := f.execution(t)
			stale, staleTurn := f.unboundAgentTurn(t, "gone", "exited")
			tc.unbind(t, f, stale)
			ctx := context.Background()
			journal, err := supervisor.OpenJournal(ctx, filepath.Join(t.TempDir(), "journal.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			defer journal.Close()
			// The real supervisor says hello with its journal id, so both turns are owned by it (and the stale turn's
			// owner check must pass against that id before it is dropped as an unbound agent's turn).
			if err := f.db.Tx(ctx, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE turn SET journal_id=? WHERE id IN (?,?)`, journal.ID, staleTurn.ID, healthyTurn.ID)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			for _, row := range []struct {
				agentID string
				turnID  string
				exit    adapter.ExitInfo
			}{
				{stale.ID, staleTurn.ID, adapter.ExitInfo{ExitCode: 1}},
				{healthy.ID, healthyTurn.ID, adapter.ExitInfo{ExitCode: 0, TerminalEvent: true}},
			} {
				if _, err := journal.RecordStart(ctx, supervisor.StartRecord{TurnID: row.turnID, AgentID: row.agentID, Generation: 0, Mode: "normal", SpecJSON: json.RawMessage(`{}`)}); err != nil {
					t.Fatal(err)
				}
				if err := journal.RecordExitInfo(ctx, row.turnID, row.exit); err != nil {
					t.Fatal(err)
				}
			}
			fake := adapter.NewFake()
			client := supervisor.NewClient(f.machineID, f.machineKey, f.http.URL, journal, fake)
			ready := make(chan struct{}, 1)
			client.OnReady = func() { ready <- struct{}{} }
			runCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- client.RunOnce(runCtx) }()
			select {
			case <-ready:
			case err := <-done:
				t.Fatalf("the hello was not admitted: %v", err)
			case <-time.After(machineWaitGuard):
				t.Fatal("supervisor did not connect")
			}
			// The healthy exit is replayed on the same connection and acknowledged by the server, so the journal empties.
			deadline := time.Now().Add(machineWaitGuard)
			for {
				open, err := journal.OpenTurns(ctx)
				if err != nil {
					t.Fatal(err)
				}
				exits, err := journal.PendingExits(ctx)
				if err != nil {
					t.Fatal(err)
				}
				answers, err := journal.PendingAnswers(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if len(open) == 0 && len(exits) == 0 && len(answers) == 0 && !journal.Owes(ctx) {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("the journal still owes work after the hello settled the stale turn and the healthy exit was acknowledged: open=%+v exits=%+v answers=%+v owes=%t", open, exits, answers, journal.Owes(ctx))
				}
				time.Sleep(10 * time.Millisecond)
			}
			count := func(kind string) int {
				t.Helper()
				n := 0
				for _, event := range systemEvents(t, f) {
					if event.Kind == kind {
						n++
					}
				}
				return n
			}
			if n := count("supervisor_journal_stale_turn"); n != 1 {
				t.Fatalf("hello 1 recorded %d stale-turn events, want 1", n)
			}
			if n := count("supervisor_journal_unknown_turn"); n != 0 {
				t.Fatalf("a turn the store knows was recorded as unknown: %d", n)
			}
			machine, err := f.srv.machineForID(f.machineID)
			if err != nil {
				t.Fatal(err)
			}
			machine.stop()
			select {
			case <-done:
			case <-time.After(machineWaitGuard):
				t.Fatal("first RunOnce did not end")
			}
			// A second hello over the same, now empty journal carries nothing: no stale turn is named or recorded again.
			fake2 := adapter.NewFake()
			client2 := supervisor.NewClient(f.machineID, f.machineKey, f.http.URL, journal, fake2)
			ready2 := make(chan struct{}, 1)
			client2.OnReady = func() { ready2 <- struct{}{} }
			done2 := make(chan error, 1)
			go func() { done2 <- client2.RunOnce(runCtx) }()
			select {
			case <-ready2:
			case err := <-done2:
				t.Fatalf("the second hello was not admitted: %v", err)
			case <-time.After(machineWaitGuard):
				t.Fatal("supervisor did not connect again")
			}
			open2, err := journal.OpenTurns(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if len(open2) != 0 {
				t.Fatalf("after hello 2 the inventory is not empty: %+v", open2)
			}
			if n := count("supervisor_journal_stale_turn"); n != 1 {
				t.Fatalf("hello 2 recorded the stale turn again: %d events", n)
			}
			cancel()
			select {
			case <-done2:
			case <-time.After(machineWaitGuard):
				t.Fatal("second RunOnce did not stop")
			}
		})
	}
}
