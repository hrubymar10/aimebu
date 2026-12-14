package store

import (
	"context"
	"testing"
)

// TestCompactQueuedWhileInTurnRidesNextDelivery reproduces the reported
// sequence: a person queues a manual compaction while the agent is in its
// turn, the turn ends, and a note wakes the next turn.
func TestCompactQueuedWhileInTurnRidesNextDelivery(t *testing.T) {
	t.Parallel()
	s, _, room, makeAgent := selfCompactFixture(t)
	ctx := context.Background()
	lead := makeAgent("queuedlead", "role_lead")
	if _, err := s.db.Exec(`UPDATE agent SET observed='in_turn' WHERE id=?`, lead.ID); err != nil {
		t.Fatal(err)
	}
	card, err := s.AgentCardByID(ctx, lead.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.RequestPersonAgentCompact(lead.ID, "owner", card.DesiredRev, true)
		return err
	}); err != nil {
		t.Fatalf("queue while in turn: %v", err)
	}
	var rowGeneration int
	if err := s.db.QueryRow(`SELECT generation FROM agent_context_compact WHERE agent_id=?`, lead.ID).Scan(&rowGeneration); err != nil {
		t.Fatal(err)
	}
	var agentGeneration int
	if err := s.db.QueryRow(`SELECT generation FROM agent WHERE id=?`, lead.ID).Scan(&agentGeneration); err != nil {
		t.Fatal(err)
	}
	if rowGeneration != agentGeneration {
		t.Fatalf("queued generation=%d agent generation=%d", rowGeneration, agentGeneration)
	}
	if _, err := s.db.Exec(`UPDATE agent SET observed='idle' WHERE id=?`, lead.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "user", AuthorID: "owner", Body: "@" + lead.ID + " next part"}); err != nil {
		t.Fatal(err)
	}
	delivery, ready, err := s.PrepareDispatch(ctx, lead.ID, "")
	if err != nil || !ready || delivery.CompactRequestID == "" {
		t.Fatalf("next turn: ready=%t compact=%q err=%v", ready, delivery.CompactRequestID, err)
	}
	if err := s.CancelPreparedDispatch(ctx, delivery.TurnID); err != nil {
		t.Fatal(err)
	}
}
