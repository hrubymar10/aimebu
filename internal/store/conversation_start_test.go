package store

import (
	"context"
	"testing"
)

// [compile-red / new-contract] AckTurnWithStart records the durable conversation start status on the accepted ack and the read helper
// reports it; replayed acks without the field keep the prior known status, and an ack that carried none reads unknown.
func TestAckTurnWithStartStoresConversationStartStatus(t *testing.T) {
	s, _ := testStore(t, Options{})
	f := seedExecution(t, s)
	ctx := context.Background()
	if err := s.AddMember(ctx, f.room.ID, "agent", f.agent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO turn_note(turn_id,note_id) VALUES (?,?)`, f.turn.ID, f.note.ID); err != nil {
		t.Fatal(err)
	}
	status, err := s.TurnConversationStartStatus(ctx, f.turn.ID)
	if err != nil || status != "unknown" {
		t.Fatalf("before any accepted ack: %q %v", status, err)
	}
	if err := s.AdmitTurn(ctx, Admission{TurnID: f.turn.ID, AgentID: f.agent.ID, MachineID: f.agent.MachineID, Generation: 0, DesiredRev: 0, NoteIDs: []string{f.note.ID}}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"failed", "unavailable", "written"} {
		if err := s.AckTurnWithStart(ctx, f.turn.ID, f.agent.ID, 0, "accepted", want); err != nil {
			t.Fatal(err)
		}
		if got, err := s.TurnConversationStartStatus(ctx, f.turn.ID); err != nil || got != want {
			t.Fatalf("after ack %q: got %q err=%v", want, got, err)
		}
	}
	// A replayed accepted ack without the field (or via the compatibility wrapper) carries the durable status forward.
	if err := s.AckTurnWithStart(ctx, f.turn.ID, f.agent.ID, 0, "accepted", ""); err != nil {
		t.Fatal(err)
	}
	if got, err := s.TurnConversationStartStatus(ctx, f.turn.ID); err != nil || got != "written" {
		t.Fatalf("after an old replay: %q %v", got, err)
	}
	if err := s.AckTurn(ctx, f.turn.ID, f.agent.ID, 0, "accepted"); err != nil {
		t.Fatal(err)
	}
	if got, err := s.TurnConversationStartStatus(ctx, f.turn.ID); err != nil || got != "written" {
		t.Fatalf("after the compatibility wrapper: %q %v", got, err)
	}

	// A turn whose only accepted ack predates the field reads unknown.
	other, _ := testStore(t, Options{})
	of := seedExecution(t, other)
	if err := other.AddMember(ctx, of.room.ID, "agent", of.agent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := other.db.Exec(`INSERT INTO turn_note(turn_id,note_id) VALUES (?,?)`, of.turn.ID, of.note.ID); err != nil {
		t.Fatal(err)
	}
	if err := other.AdmitTurn(ctx, Admission{TurnID: of.turn.ID, AgentID: of.agent.ID, MachineID: of.agent.MachineID, Generation: 0, DesiredRev: 0, NoteIDs: []string{of.note.ID}}); err != nil {
		t.Fatal(err)
	}
	if err := other.AckTurn(ctx, of.turn.ID, of.agent.ID, 0, "accepted"); err != nil {
		t.Fatal(err)
	}
	if got, err := other.TurnConversationStartStatus(ctx, of.turn.ID); err != nil || got != "unknown" {
		t.Fatalf("old supervisor ack: %q %v", got, err)
	}
}
