package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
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

func TestNormalizeRuntimeTrack(t *testing.T) {
	t.Parallel()
	valid := map[string]string{
		"":              "",
		"routing":       "routing",
		"routing-Alpha": "routing-alpha",
		" Beta-2 ":      "routing-beta-2",
		"my_track":      "routing-my_track",
	}
	for in, want := range valid {
		got, err := NormalizeRuntimeTrack(in)
		if err != nil || got != want {
			t.Errorf("NormalizeRuntimeTrack(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"routing-", "routing--x", "routing-x-", "bad/slug", "x y", "routing-" + strings.Repeat("a", 33)} {
		if _, err := NormalizeRuntimeTrack(bad); !errors.Is(err, ErrInvalidTrack) {
			t.Errorf("NormalizeRuntimeTrack(%q) err = %v; want ErrInvalidTrack", bad, err)
		}
	}
}

// TestSpawnAgentOpenDispatcherTrackCreatesOwnedRoomAndEvent opens a track
// whose key suffix names an existing dispatcher's slug: the new room must
// belong to the new dispatcher (the seat claims it), not to the dispatcher the
// slug matches; on the parent CreateRoom assigned that existing dispatcher.
// The event, the omitted-track default and the closing/uniqueness predicates
// are checked in the same transaction surface.
func TestSpawnAgentOpenDispatcherTrackCreatesOwnedRoomAndEvent(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()
	if _, err := s.db.Exec(`UPDATE settings_project SET max_live_agents=100,spawn_rate_per_min=100 WHERE project_id=?`, f.projectID); err != nil {
		t.Fatal(err)
	}
	var path string
	if err := s.db.QueryRow(`SELECT canonical_path FROM checkout WHERE id=?`, f.checkoutID).Scan(&path); err != nil {
		t.Fatal(err)
	}
	spawn := func(track string, slug string) (AgentCard, error) {
		var card AgentCard
		err := s.Tx(ctx, func(tx *Tx) error {
			var err error
			card, err = tx.SpawnAgent(SpawnInput{RoomID: f.homeID, ActorKind: "agent", ActorID: f.lead,
				MachineID: "mch_d", Path: path, RoleKey: "dispatcher", Tool: "fake", Variant: "test", Model: "test",
				Provider: "fake", Slug: slug, KeyHash: "key_" + slug, Reason: "open a test track", NewRoutingTrack: &track})
			return err
		})
		return card, err
	}
	card, err := spawn("dispa", "tracklead")
	if err != nil {
		t.Fatalf("open track: %v", err)
	}
	if card.RoutingRoomID == "" || card.Track != "routing-dispa" || card.RoomID != card.RoutingRoomID || card.RoleKey != "dispatcher" {
		t.Fatalf("open track card = %+v; want routing room routing-dispa", card)
	}
	var title, key, purpose string
	var restricted, parentOK, ownerOK int
	if err := s.db.QueryRow(`SELECT title,COALESCE(team_flow_room_key,''),purpose,restricted,(parent_id=?),COALESCE(assigner_agent_id,'')=? FROM room WHERE id=?`,
		f.homeID, card.ID, card.RoutingRoomID).Scan(&title, &key, &purpose, &restricted, &parentOK, &ownerOK); err != nil {
		t.Fatal(err)
	}
	if title != "routing-dispa" || key != "routing-dispa" || purpose != RoomPurposeGeneral || restricted != 1 || parentOK != 1 || ownerOK != 1 {
		t.Fatalf("new routing room title=%q key=%q purpose=%q restricted=%d parent=%d ownedByNew=%d; want routing-dispa/general/restricted/under-home/owned-by-new", title, key, purpose, restricted, parentOK, ownerOK)
	}
	for _, member := range []string{card.ID, f.lead} {
		var memberOK int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM room_member WHERE room_id=? AND member_kind='agent' AND member_id=? AND left_at IS NULL`, card.RoutingRoomID, member).Scan(&memberOK); err != nil || memberOK != 1 {
			t.Fatalf("new routing room member %s count=%d err=%v; want 1", member, memberOK, err)
		}
	}
	var payloadJSONText string
	if err := s.db.QueryRow(`SELECT payload_json FROM event WHERE project_id=? AND kind='dispatcher_track_opened' AND agent_id=? ORDER BY id DESC LIMIT 1`, f.projectID, card.ID).Scan(&payloadJSONText); err != nil {
		t.Fatalf("dispatcher_track_opened event: %v", err)
	}
	var payload map[string]string
	if err := json.Unmarshal([]byte(payloadJSONText), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["dispatcher_id"] != card.ID || payload["routing_room_id"] != card.RoutingRoomID || payload["track"] != "routing-dispa" || payload["actor"] != f.lead {
		t.Fatalf("dispatcher_track_opened payload = %v", payload)
	}
	// A duplicate open (even while closing) is refused with ErrRoutingRoomExists;
	// no second room is left behind.
	if _, err := spawn("dispa", "tracklead2"); !errors.Is(err, ErrRoutingRoomExists) {
		t.Fatalf("duplicate open err = %v; want ErrRoutingRoomExists", err)
	}
	if _, err := s.db.Exec(`UPDATE room SET lifecycle='closing' WHERE id=?`, card.RoutingRoomID); err != nil {
		t.Fatal(err)
	}
	if _, err := spawn("dispa", "tracklead3"); !errors.Is(err, ErrRoutingRoomExists) {
		t.Fatalf("open while closing err = %v; want ErrRoutingRoomExists", err)
	}
	// An omitted track means plain routing while it is free, then track_required
	// when a routing room exists.
	plain, err := spawn("", "plaintrack")
	if err != nil || plain.Track != "routing" || plain.RoutingRoomID == "" {
		t.Fatalf("omitted track first open = %+v, %v; want routing", plain, err)
	}
	if _, err := spawn("", "plaintrack2"); !errors.Is(err, ErrTrackRequired) {
		t.Fatalf("omitted track second open err = %v; want ErrTrackRequired", err)
	}
	// The non-dispatcher track is refused by the store gate too.
	err = s.Tx(ctx, func(tx *Tx) error {
		bad := "nope"
		_, err := tx.SpawnAgent(SpawnInput{RoomID: f.homeID, ActorKind: "agent", ActorID: f.dispA, MachineID: "mch_d", Path: path, RoleKey: "dispatcher", Tool: "fake", Variant: "test", Model: "test", Provider: "fake", Reason: "not a lead", NewRoutingTrack: &bad})
		return err
	})
	if !errors.Is(err, ErrForbidden) {
		t.Fatalf("non-lead open err = %v; want ErrForbidden", err)
	}
}

func TestSpawnAgentOpenDispatcherTrackLimitRollsBack(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()
	if _, err := s.db.Exec(`UPDATE settings_project SET max_live_agents=100,spawn_rate_per_min=100 WHERE project_id=?`, f.projectID); err != nil {
		t.Fatal(err)
	}
	var path string
	if err := s.db.QueryRow(`SELECT canonical_path FROM checkout WHERE id=?`, f.checkoutID).Scan(&path); err != nil {
		t.Fatal(err)
	}
	roleID := mustRoleID(t, s, "dispatcher")
	for i := 0; i < 6; i++ {
		slug := "limitdisp" + string(rune('a'+i))
		if _, err := s.CreateAgent(ctx, Agent{Slug: slug, ProjectID: f.projectID, RoleID: roleID, Tool: "fake", Variant: "test", Model: "test", Provider: "fake", MachineID: "mch_d", CheckoutID: f.checkoutID, KeyHash: "key_" + slug, CreatedBy: f.lead}); err != nil {
			t.Fatal(err)
		}
	}
	_, agentsBefore := countAgentsInProject(t, s, f.projectID)
	_, roomsBefore := countRoutingRooms(t, s, f.projectID)
	track := "ninth"
	err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.SpawnAgent(SpawnInput{RoomID: f.homeID, ActorKind: "agent", ActorID: f.lead, MachineID: "mch_d", Path: path,
			RoleKey: "dispatcher", Tool: "fake", Variant: "test", Model: "test", Provider: "fake", Reason: "ninth seat", NewRoutingTrack: &track})
		return err
	})
	var limit *DispatcherLimitError
	if !errors.As(err, &limit) || limit.Count != DispatcherLimit || limit.Limit != DispatcherLimit {
		t.Fatalf("ninth open err = %#v; want DispatcherLimitError", err)
	}
	_, agentsAfter := countAgentsInProject(t, s, f.projectID)
	_, roomsAfter := countRoutingRooms(t, s, f.projectID)
	if agentsAfter != agentsBefore || roomsAfter != roomsBefore {
		t.Fatalf("failed open changed rows: agents %d->%d rooms %d->%d; want rollback", agentsBefore, agentsAfter, roomsBefore, roomsAfter)
	}
}

func countAgentsInProject(t *testing.T, s *Store, projectID string) (int, int) {
	t.Helper()
	var all, dispatchers int
	if err := s.db.QueryRow(`SELECT COUNT(*),SUM(CASE WHEN role_id=(SELECT id FROM role WHERE role_key='dispatcher' AND project_id IS NULL AND deleted_at IS NULL LIMIT 1) THEN 1 ELSE 0 END)
		FROM agent WHERE project_id=? AND revoked_at IS NULL`, projectID).Scan(&all, &dispatchers); err != nil {
		t.Fatal(err)
	}
	return all, dispatchers
}

func countRoutingRooms(t *testing.T, s *Store, projectID string) (int, int) {
	t.Helper()
	var all, routing int
	if err := s.db.QueryRow(`SELECT COUNT(*),SUM(CASE WHEN `+routingRoomKeySQL("team_flow_room_key")+` THEN 1 ELSE 0 END) FROM room WHERE project_id=?`, projectID).Scan(&all, &routing); err != nil {
		t.Fatal(err)
	}
	return all, routing
}
