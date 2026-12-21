package store

import (
	"context"
	"testing"
)

// A stopped dispatcher keeps the open routing room it owns: failover
// deliberately leaves it, and the sole-dispatcher owner rule only fills NULL
// owners. A second dispatcher joining any room must not take the room over.
func TestEnsureRoutingRoomOwnerNeverTakesAStoppedDispatchersRoom(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()

	// Dispatcher A loses its routing room seat count by losing its room: the
	// project is left with exactly one open routing room, the stopped B's.
	if _, err := s.db.Exec(`UPDATE room SET lifecycle='closed' WHERE id=?`, f.routeA); err != nil {
		t.Fatal(err)
	}
	var rev int64
	if err := s.db.QueryRow(`SELECT desired_rev FROM agent WHERE id=?`, f.dispB).Scan(&rev); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.setAgentDesired(f.dispB, "user", f.ownerUser, "stopped", rev, false, false)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	room, err := s.CreateRoom(ctx, Room{ProjectID: f.projectID, Kind: "task", Title: "track a", Purpose: RoomPurposeTask, CreatedBy: f.dispA})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(ctx, room.ID, "agent", f.dispA); err != nil {
		t.Fatalf("dispatcher A joining its task room: %v", err)
	}

	var owner string
	if err := s.db.QueryRow(`SELECT COALESCE(assigner_agent_id,'') FROM room WHERE id=?`, f.routeB).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	if owner != f.dispB {
		t.Fatalf("stopped dispatcher B's routing room owner after A joined a room = %q, want %s", owner, f.dispB)
	}
}
