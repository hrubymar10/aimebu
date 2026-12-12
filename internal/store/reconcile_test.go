package store

import (
	"context"
	"testing"
)

// A stop that cut a running turn waits for the supervisor's process exit. The
// exit and the stop confirmation are two writes; when the confirmation is lost,
// the turn is already settled and only a reconnect can settle the agent. A hello
// that does not report the agent holds nothing for it, so the stop is final.
func TestReconnectSettlesAStopWhoseConfirmationWasLost(t *testing.T) {
	t.Parallel()
	s, f, owner := recoveryFixture(t, false)
	ctx := context.Background()
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.SetAgentDesired(f.agent.ID, owner, "stopped", 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var observed string
	if err := s.db.QueryRow(`SELECT observed FROM agent WHERE id=?`, f.agent.ID).Scan(&observed); err != nil || observed != "interrupting" {
		t.Fatalf("after the stop observed=%q err=%v", observed, err)
	}
	// The exit reaches the server, but the separate stop confirmation does not.
	if err := s.RecordProcess(ctx, f.turn.ID, f.agent.ID, 0, 143, false, true); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT observed FROM agent WHERE id=?`, f.agent.ID).Scan(&observed); err != nil || observed != "interrupting" {
		t.Fatalf("lost confirmation observed=%q err=%v", observed, err)
	}
	var openTurns int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM turn WHERE agent_id=? AND exec IN ('pending','running')`, f.agent.ID).Scan(&openTurns); err != nil || openTurns != 0 {
		t.Fatalf("open turns=%d err=%v", openTurns, err)
	}
	// The supervisor reconnects with a journal that holds nothing for the agent.
	if _, err := s.ReconcileMachineHello(ctx, f.agent.MachineID, "replacement-journal", []byte(`[]`), nil); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT observed FROM agent WHERE id=?`, f.agent.ID).Scan(&observed); err != nil || observed != "stopped" {
		t.Fatalf("after the reconnect observed=%q err=%v", observed, err)
	}
	var stopped int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE agent_id=? AND kind='agent_stopped'`, f.agent.ID).Scan(&stopped); err != nil || stopped != 1 {
		t.Fatalf("agent_stopped events=%d err=%v", stopped, err)
	}
}

// The journal is the authority on a live process: a hello that still reports the
// agent leaves the stop waiting, whatever the server already recorded.
func TestReconnectLeavesAReportedAgentThatMayStillRun(t *testing.T) {
	t.Parallel()
	s, f, owner := recoveryFixture(t, false)
	ctx := context.Background()
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.SetAgentDesired(f.agent.ID, owner, "stopped", 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordProcess(ctx, f.turn.ID, f.agent.ID, 0, 143, false, true); err != nil {
		t.Fatal(err)
	}
	open := map[string]JournalTurn{f.turn.ID: {TurnID: f.turn.ID, Exec: "running", ProcessAlive: true}}
	if _, err := s.ReconcileMachineHello(ctx, f.agent.MachineID, "same-journal", []byte(`[]`), open); err != nil {
		t.Fatal(err)
	}
	var observed string
	if err := s.db.QueryRow(`SELECT observed FROM agent WHERE id=?`, f.agent.ID).Scan(&observed); err != nil || observed != "interrupting" {
		t.Fatalf("a reported live process settled the stop: observed=%q err=%v", observed, err)
	}
}
