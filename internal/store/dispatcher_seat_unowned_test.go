package store

import (
	"context"
	"testing"
)

// A routing-<slug> room created before its dispatcher exists stays unowned:
// the ordinary task-room owner rule never guesses a creator as its track
// owner, and the dispatcher of that slug claims the room when it spawns.
func TestSeatClaimsUnownedRoutingRoomLeftForLaterDispatcher(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()

	room, err := s.CreateRoom(ctx, Room{ProjectID: f.projectID, Kind: "task", Title: "routing-fresh", CreatedBy: f.lead})
	if err != nil {
		t.Fatal(err)
	}
	if room.TeamFlowRoomKey != "routing-fresh" || room.Purpose != RoomPurposeGeneral {
		t.Fatalf("routing-fresh fields = %+v; want key routing-fresh and general purpose", room)
	}
	var owner string
	if err := s.db.QueryRow(`SELECT COALESCE(assigner_agent_id,'') FROM room WHERE id=?`, room.ID).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	if owner != "" {
		t.Fatalf("routing room created before its dispatcher exists has owner %q, want NULL", owner)
	}

	roleID := mustRoleID(t, s, "dispatcher")
	card, err := s.CreateAgent(ctx, Agent{Slug: "fresh", ProjectID: f.projectID, RoleID: roleID, Tool: "pi", Variant: "native", Model: "test", Provider: "test", MachineID: "mch_d", CheckoutID: f.checkoutID, KeyHash: "hash_fresh", CreatedBy: f.lead})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET desired='active',observed='idle' WHERE id=?`, card.ID); err != nil {
		t.Fatal(err)
	}
	var seated string
	if err := s.Tx(ctx, func(tx *Tx) error {
		var err error
		seated, err = tx.seatNewDispatcherForSpawn(f.projectID, card.ID, "")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if seated != room.ID {
		t.Fatalf("seat of the fresh dispatcher = %q, want the unowned routing room %s", seated, room.ID)
	}
	if err := s.db.QueryRow(`SELECT COALESCE(assigner_agent_id,'') FROM room WHERE id=?`, room.ID).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	if owner != card.ID {
		t.Fatalf("routing room owner after the seat = %q, want %s", owner, card.ID)
	}
}
