package store

import (
	"context"
	"testing"
)

// A routing-<name> title marks a restricted routing room only in a team flow
// that has a dispatcher role (the rule migration 214 applies to legacy
// titles); in a flow without dispatchers, and in a project with no team flow,
// the same title is an ordinary task room: no stored key, no restriction and
// the ordinary task purpose.
func TestCreateRoomRoutingTitleFollowsTheFlowRule(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	ctx := context.Background()
	plain, _, _ := fixture(t, s)
	withDispatcher, _, _ := fixture(t, s)
	withoutDispatcher, _, _ := fixture(t, s)
	if _, err := s.db.Exec(`UPDATE project SET team_flow_key='leader-dispatcher' WHERE id=?`, withDispatcher.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE project SET team_flow_key='leader-workers' WHERE id=?`, withoutDispatcher.ID); err != nil {
		t.Fatal(err)
	}
	assertRoom := func(stage string, room Room, keyed, restricted bool, purpose string) {
		t.Helper()
		if keyed != (room.TeamFlowRoomKey != "") {
			t.Fatalf("%s: key %q, want keyed=%v", stage, room.TeamFlowRoomKey, keyed)
		}
		if room.Restricted != restricted {
			t.Fatalf("%s: restricted=%v, want %v", stage, room.Restricted, restricted)
		}
		if room.Purpose != purpose {
			t.Fatalf("%s: purpose=%q, want %q", stage, room.Purpose, purpose)
		}
	}
	room, err := s.CreateRoom(ctx, Room{ProjectID: plain.ID, Kind: "task", Title: "routing-notes", CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	assertRoom("no team flow", room, false, false, RoomPurposeTask)
	room, err = s.CreateRoom(ctx, Room{ProjectID: withoutDispatcher.ID, Kind: "task", Title: "routing-notes", CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	assertRoom("leader-workers", room, false, false, RoomPurposeTask)
	room, err = s.CreateRoom(ctx, Room{ProjectID: withDispatcher.ID, Kind: "task", Title: "routing-notes", CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	assertRoom("leader-dispatcher", room, true, true, RoomPurposeGeneral)
}
