package store

import (
	"context"
	"errors"
	"testing"
)

func TestDispatcherSeatPredicateCountsStoppedOwnerOfOpenRoutingRoom(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()
	countSeats := func() int {
		t.Helper()
		var count int
		if err := s.Tx(ctx, func(tx *Tx) error {
			var err error
			count, err = dispatcherCountQ(tx.ctx, tx.tx, f.projectID, "")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return count
	}
	if got := countSeats(); got != 2 {
		t.Fatalf("seats with two active dispatchers = %d; want 2", got)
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
	// A stopped dispatcher that still owns an open routing room keeps its seat.
	if got := countSeats(); got != 2 {
		t.Fatalf("seats with a stopped dispatcher owning an open routing room = %d; want 2", got)
	}
	if blocked, err := s.DispatcherLastBlocked(ctx, f.dispA); err != nil || blocked {
		t.Fatalf("last blocked while stopped dispatcher B holds its open track = %t, %v; want false", blocked, err)
	}
	// Closing its pair drops the seat: the stopped dispatcher owns no open room.
	if _, err := s.CloseDispatcherPairForRoom(ctx, f.routeB, f.lead, roomRev(t, s, f.routeB)); err != nil {
		t.Fatal(err)
	}
	if got := countSeats(); got != 1 {
		t.Fatalf("seats after the stopped dispatcher's track closed = %d; want 1", got)
	}
	if blocked, err := s.DispatcherLastBlocked(ctx, f.dispA); err != nil || !blocked {
		t.Fatalf("last blocked with only the stopped seatless dispatcher left = %t, %v; want true", blocked, err)
	}
	// Seats fill to the bound; a stopped seatless dispatcher does not count, so
	// seven live dispatchers plus dispA reach eight and the next one is refused.
	roleID := mustRoleID(t, s, "dispatcher")
	for i := 0; i < 7; i++ {
		slug := "seatextra" + string(rune('a'+i))
		if _, err := s.CreateAgent(ctx, Agent{Slug: slug, ProjectID: f.projectID, RoleID: roleID, Tool: "pi", Variant: "native", Model: "test", Provider: "test", MachineID: "mch_d", CheckoutID: f.checkoutID, KeyHash: "hash_" + slug, CreatedBy: f.lead}); err != nil {
			t.Fatalf("extra dispatcher %d: %v", i, err)
		}
	}
	if got := countSeats(); got != DispatcherLimit {
		t.Fatalf("seats at bound = %d; want %d", got, DispatcherLimit)
	}
	err := s.Tx(ctx, func(tx *Tx) error { return tx.dispatcherCreationAllowed(f.projectID) })
	var limit *DispatcherLimitError
	if !errors.As(err, &limit) || limit.Limit != DispatcherLimit || limit.Count != DispatcherLimit {
		t.Fatalf("ninth seat err = %#v; want DispatcherLimitError count=%d", err, DispatcherLimit)
	}
}

func TestCreateRoomRoutingRoomExplicitOwnerAndPurpose(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()
	// An explicit owner wins even when the key's suffix names another dispatcher's slug.
	explicit, err := s.CreateRoom(ctx, Room{ProjectID: f.projectID, Kind: "task", Title: "routing-dispa", CreatedBy: f.lead, AssignerAgentID: f.dispB})
	if err != nil {
		t.Fatal(err)
	}
	if explicit.TeamFlowRoomKey != "routing-dispa" || explicit.Purpose != RoomPurposeGeneral {
		t.Fatalf("explicit routing room = %+v", explicit)
	}
	var owner, purpose string
	if err := s.db.QueryRow(`SELECT COALESCE(assigner_agent_id,''),purpose FROM room WHERE id=?`, explicit.ID).Scan(&owner, &purpose); err != nil {
		t.Fatal(err)
	}
	if owner != f.dispB || purpose != RoomPurposeGeneral {
		t.Fatalf("explicit routing room owner/purpose = %q/%q; want %q/%q", owner, purpose, f.dispB, RoomPurposeGeneral)
	}
	// A routing room created without an explicit owner and without a matching
	// dispatcher slug stays unowned: the purpose is general before the owner rule,
	// so the creator is never guessed as its track owner.
	unowned, err := s.CreateRoom(ctx, Room{ProjectID: f.projectID, Kind: "task", Title: "routing-newtrack", CreatedBy: f.dispA})
	if err != nil {
		t.Fatal(err)
	}
	if unowned.Purpose != RoomPurposeGeneral {
		t.Fatalf("unowned routing room purpose = %q; want general", unowned.Purpose)
	}
	if err := s.db.QueryRow(`SELECT COALESCE(assigner_agent_id,'') FROM room WHERE id=?`, unowned.ID).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	if owner != "" {
		t.Fatalf("routing room without explicit owner or slug match owner = %q; want unowned", owner)
	}
}
