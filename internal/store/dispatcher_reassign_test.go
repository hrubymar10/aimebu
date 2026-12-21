package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

type taskRoomReassigner interface {
	ReassignTaskRoom(ctx context.Context, roomID, targetDispatcherID, actorLeadID string) (RoomReassign, error)
}

func TestReassignTaskRoomRefusesQuotaExceedAndMovesWholeTrack(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()
	reassigner, ok := any(s).(taskRoomReassigner)
	if !ok {
		t.Fatal("store does not implement ReassignTaskRoom")
	}
	// A child task room under roomA, the old owner seated in both, open and superseded stall rounds in both, and
	// open inbox items for the moved workers.
	child, err := s.CreateRoom(ctx, Room{ProjectID: f.projectID, Kind: "task", Title: "track a child", CreatedBy: f.dispA})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE room SET parent_id=?, depth=(SELECT depth+1 FROM room WHERE id=?) WHERE id=?`, f.roomA, f.roomA, child.ID); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{f.roomA, child.ID} {
		if err := s.AddMember(ctx, id, "agent", f.dispA); err != nil {
			t.Fatal(err)
		}
	}
	insertRound := func(roomID, dispatcherID, label string, closed bool) string {
		t.Helper()
		msg, err := s.InsertMessage(ctx, Message{RoomID: roomID, AuthorKind: "agent", AuthorID: dispatcherID, Body: "round " + label})
		if err != nil {
			t.Fatal(err)
		}
		var supersededAt any
		if closed {
			supersededAt = timestamp()
		}
		if _, err := s.db.Exec(`INSERT INTO dispatcher_round(assignment_message_id,project_id,room_id,dispatcher_id,expected_json,created_at,superseded_at) VALUES (?,?,?,?,?,?,?)`,
			msg.ID, f.projectID, roomID, dispatcherID, "[]", timestamp(), supersededAt); err != nil {
			t.Fatal(err)
		}
		return msg.ID
	}
	roundTop := insertRound(f.roomA, f.dispA, "top", false)
	roundChild := insertRound(child.ID, f.dispA, "child", false)
	roundClosed := insertRound(f.roomA, f.dispA, "closed", true)
	if _, err := s.db.Exec(`INSERT INTO inbox_item(id,project_id,room_id,agent_id,requester_kind,requester_id,kind,options_json,state,recovery_lead_id,created_at)
		VALUES ('inb_reassign_top',?,?,?,'agent',?,'recovery','{}','open',?,?),
		       ('inb_reassign_child',?,?,?,'agent',?,'recovery','{}','open',?,?),
		       ('inb_reassign_outside',?,?,?,'agent',?,'recovery','{}','open',?,?)`,
		f.projectID, f.roomA, f.workerA, f.dispA, f.dispA, timestamp(),
		f.projectID, child.ID, f.workerAJoin, f.dispA, f.dispA, timestamp(),
		f.projectID, f.roomB, f.workerA, f.dispA, f.dispA, timestamp()); err != nil {
		t.Fatal(err)
	}
	roundOwner := func(id string) string {
		t.Helper()
		var owner string
		if err := s.db.QueryRow(`SELECT dispatcher_id FROM dispatcher_round WHERE assignment_message_id=?`, id).Scan(&owner); err != nil {
			t.Fatal(err)
		}
		return owner
	}
	inboxLeadAndRev := func(id string) (string, int) {
		t.Helper()
		var lead string
		var rev int
		if err := s.db.QueryRow(`SELECT COALESCE(recovery_lead_id,''),rev FROM inbox_item WHERE id=?`, id).Scan(&lead, &rev); err != nil {
			t.Fatal(err)
		}
		return lead, rev
	}
	activeMember := func(roomID, agentID string) int {
		t.Helper()
		var count int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM room_member WHERE room_id=? AND member_kind='agent' AND member_id=? AND left_at IS NULL`, roomID, agentID).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	// Dispatcher B holds two live owned workers; moving roomA brings two more live workers and one stopped worker.
	if _, err := s.db.Exec(`UPDATE settings_project SET dispatcher_worker_quota=3 WHERE project_id=?`, f.projectID); err != nil {
		t.Fatal(err)
	}
	_, err = reassigner.ReassignTaskRoom(ctx, f.roomA, f.dispB, f.lead)
	if err == nil {
		t.Fatal("track move over the target dispatcher's quota succeeded")
	}
	var limit *SpawnLimitError
	if !errors.As(err, &limit) || limit.Kind != "dispatcher_quota" || limit.DispatcherID != f.dispB || limit.Workers != 4 || limit.Quota != 3 || !limit.WouldExceed {
		t.Fatalf("move refusal = %#v; want SpawnLimitError{Kind: dispatcher_quota, dispatcher %s, 4, 3, move}", err, f.dispB)
	}
	for _, want := range []string{"dispb", "4 live workers", "quota 3"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("move refusal %q missing %q", err.Error(), want)
		}
	}
	// A refused move changes nothing: room and child owners, worker owners, membership, rounds, inbox rows, note and event stay as they were.
	var roomOwner, workerAOwner, childOwner string
	if err := s.db.QueryRow(`SELECT COALESCE(assigner_agent_id,'') FROM room WHERE id=?`, f.roomA).Scan(&roomOwner); err != nil || roomOwner != f.dispA {
		t.Fatalf("roomA owner after refused move = %q, %v; want %s", roomOwner, err, f.dispA)
	}
	if err := s.db.QueryRow(`SELECT COALESCE(assigner_agent_id,'') FROM room WHERE id=?`, child.ID).Scan(&childOwner); err != nil || childOwner != f.dispA {
		t.Fatalf("child owner after refused move = %q, %v; want %s", childOwner, err, f.dispA)
	}
	for _, id := range []string{f.roomA, child.ID} {
		if got := activeMember(id, f.dispA); got != 1 {
			t.Fatalf("dispA member of %s after refused move = %d; want 1", id, got)
		}
		if got := activeMember(id, f.dispB); got != 0 {
			t.Fatalf("dispB member of %s after refused move = %d; want 0", id, got)
		}
	}
	for _, id := range []string{roundTop, roundChild, roundClosed} {
		if got := roundOwner(id); got != f.dispA {
			t.Fatalf("round %s owner after refused move = %q; want %s", id, got, f.dispA)
		}
	}
	for _, id := range []string{"inb_reassign_top", "inb_reassign_child"} {
		if got, rev := inboxLeadAndRev(id); got != f.dispA || rev != 0 {
			t.Fatalf("inbox %s after refused move = lead %q rev %d; want %s rev 0", id, got, rev, f.dispA)
		}
	}
	if err := s.db.QueryRow(`SELECT COALESCE(assigner_agent_id,'') FROM agent WHERE id=?`, f.workerA).Scan(&workerAOwner); err != nil || workerAOwner != f.dispA {
		t.Fatalf("workerA owner after refused move = %q, %v; want %s", workerAOwner, err, f.dispA)
	}
	var members, notes, events int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM room_member WHERE room_id=? AND member_kind='agent' AND member_id=? AND left_at IS NULL`, f.roomA, f.dispB).Scan(&members); err != nil || members != 0 {
		t.Fatalf("dispB member of roomA after refused move = %d, %v; want 0", members, err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM note WHERE agent_id=? AND wake_reason='track_reassigned'`, f.dispB).Scan(&notes); err != nil || notes != 0 {
		t.Fatalf("track_reassigned notes after refused move = %d, %v; want 0", notes, err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='track_reassigned' AND room_id=?`, f.roomA).Scan(&events); err != nil || events != 0 {
		t.Fatalf("track_reassigned events after refused move = %d, %v; want 0", events, err)
	}
	// Raising the quota to exactly the resulting count (4) lets the move through: room, workers (including the
	// stopped one), membership, note and event all move in one transaction.
	if _, err := s.db.Exec(`UPDATE settings_project SET dispatcher_worker_quota=4 WHERE project_id=?`, f.projectID); err != nil {
		t.Fatal(err)
	}
	// A queued note for the old dispatcher is dropped with its membership and leaves a notes_dropped event.
	if _, err := s.InsertMessage(ctx, Message{RoomID: f.roomA, AuthorKind: "agent", AuthorID: f.workerA, Body: "queued for old dispatcher"}); err != nil {
		t.Fatal(err)
	}
	moved, err := reassigner.ReassignTaskRoom(ctx, f.roomA, f.dispB, f.lead)
	if err != nil || moved.Moved != 3 {
		t.Fatalf("move under quota moved=%+v err=%v; want 3", moved, err)
	}
	if moved.RoomID != f.roomA || len(moved.MovedRoomIDs) != 2 || !slices.Contains(moved.MovedRoomIDs, f.roomA) || !slices.Contains(moved.MovedRoomIDs, child.ID) {
		t.Fatalf("move under quota rooms = %+v; want room %s and %s", moved, f.roomA, child.ID)
	}
	if len(moved.MovedAgentIDs) != 3 || !slices.Contains(moved.MovedAgentIDs, f.workerA) || !slices.Contains(moved.MovedAgentIDs, f.workerAJoin) || !slices.Contains(moved.MovedAgentIDs, f.workerAStop) {
		t.Fatalf("move under quota agents = %v; want the three homed workers", moved.MovedAgentIDs)
	}
	if len(moved.MovedItemIDs) != 3 || !slices.Contains(moved.MovedItemIDs, "inb_reassign_top") || !slices.Contains(moved.MovedItemIDs, "inb_reassign_child") || !slices.Contains(moved.MovedItemIDs, "inb_reassign_outside") {
		t.Fatalf("move under quota items = %v; want every open item of the moved workers", moved.MovedItemIDs)
	}
	if err := s.db.QueryRow(`SELECT COALESCE(assigner_agent_id,'') FROM room WHERE id=?`, f.roomA).Scan(&roomOwner); err != nil || roomOwner != f.dispB {
		t.Fatalf("roomA owner after move = %q, %v; want %s", roomOwner, err, f.dispB)
	}
	if err := s.db.QueryRow(`SELECT COALESCE(assigner_agent_id,'') FROM room WHERE id=?`, child.ID).Scan(&childOwner); err != nil || childOwner != f.dispB {
		t.Fatalf("child owner after move = %q, %v; want %s", childOwner, err, f.dispB)
	}
	for _, id := range []string{roundTop, roundChild} {
		if got := roundOwner(id); got != f.dispB {
			t.Fatalf("round %s owner after move = %q; want %s", id, got, f.dispB)
		}
	}
	if got := roundOwner(roundClosed); got != f.dispA {
		t.Fatalf("superseded round owner after move = %q; want %s", got, f.dispA)
	}
	for _, id := range []string{"inb_reassign_top", "inb_reassign_child", "inb_reassign_outside"} {
		if got, rev := inboxLeadAndRev(id); got != f.dispB || rev != 1 {
			t.Fatalf("inbox %s after move = lead %q rev %d; want %s rev 1", id, got, rev, f.dispB)
		}
	}
	for _, id := range []string{f.roomA, child.ID} {
		if got := activeMember(id, f.dispA); got != 0 {
			t.Fatalf("dispA member of %s after move = %d; want 0", id, got)
		}
		if got := activeMember(id, f.dispB); got != 1 {
			t.Fatalf("dispB member of %s after move = %d; want 1", id, got)
		}
	}
	for _, id := range []string{f.workerA, f.workerAJoin, f.workerAStop} {
		var owner string
		if err := s.db.QueryRow(`SELECT COALESCE(assigner_agent_id,'') FROM agent WHERE id=?`, id).Scan(&owner); err != nil || owner != f.dispB {
			t.Fatalf("moved worker %s owner = %q, %v; want %s", id, owner, err, f.dispB)
		}
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM room_member WHERE room_id=? AND member_kind='agent' AND member_id=? AND left_at IS NULL`, f.roomA, f.dispB).Scan(&members); err != nil || members != 1 {
		t.Fatalf("dispB member of roomA after move = %d, %v; want 1", members, err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM note WHERE agent_id=? AND wake_reason='track_reassigned'`, f.dispB).Scan(&notes); err != nil || notes != 1 {
		t.Fatalf("track_reassigned notes after move = %d, %v; want 1", notes, err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='track_reassigned' AND room_id=?`, f.roomA).Scan(&events); err != nil || events != 1 {
		t.Fatalf("track_reassigned events after move = %d, %v; want 1", events, err)
	}
	var eventFrom string
	if err := s.db.QueryRow(`SELECT json_extract(payload_json,'$.from') FROM event WHERE kind='track_reassigned' AND room_id=?`, f.roomA).Scan(&eventFrom); err != nil || eventFrom != f.dispA {
		t.Fatalf("track_reassigned event from = %q, %v; want %s", eventFrom, err, f.dispA)
	}
	// The old dispatcher's membership removal keeps its audit events.
	var leftEvents, dropEvents int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='room_member_left' AND room_id=? AND json_extract(payload_json,'$.member_id')=?`, f.roomA, f.dispA).Scan(&leftEvents); err != nil || leftEvents != 1 {
		t.Fatalf("room_member_left events for old dispatcher = %d, %v; want 1", leftEvents, err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='notes_dropped' AND room_id=? AND agent_id=? AND json_extract(payload_json,'$.reason')='left_room'`, f.roomA, f.dispA).Scan(&dropEvents); err != nil || dropEvents != 1 {
		t.Fatalf("notes_dropped events for old dispatcher = %d, %v; want 1", dropEvents, err)
	}
	// Repeating the same move returns the same shape with the rooms and workers it reconciled (all open items
	// already name the target, so none move again) without another notice or event.
	repeated, err := reassigner.ReassignTaskRoom(ctx, f.roomA, f.dispB, f.lead)
	if err != nil || repeated.Moved != 3 {
		t.Fatalf("idempotent move moved=%+v err=%v; want 3", repeated, err)
	}
	if repeated.RoomID != moved.RoomID || !slices.Equal(repeated.MovedRoomIDs, moved.MovedRoomIDs) || !slices.Equal(repeated.MovedAgentIDs, moved.MovedAgentIDs) || len(repeated.MovedItemIDs) != 0 {
		t.Fatalf("idempotent move answer = %+v; want room %s, rooms %v, agents %v and no moved items", repeated, moved.RoomID, moved.MovedRoomIDs, moved.MovedAgentIDs)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='track_reassigned' AND room_id=?`, f.roomA).Scan(&events); err != nil || events != 1 {
		t.Fatalf("track_reassigned events after repeat = %d, %v; want 1", events, err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM note WHERE agent_id=? AND wake_reason='track_reassigned'`, f.dispB).Scan(&notes); err != nil || notes != 1 {
		t.Fatalf("track_reassigned notes after repeat = %d, %v; want 1", notes, err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='room_member_left' AND room_id=? AND json_extract(payload_json,'$.member_id')=?`, f.roomA, f.dispA).Scan(&leftEvents); err != nil || leftEvents != 1 {
		t.Fatalf("room_member_left events after repeat = %d, %v; want 1", leftEvents, err)
	}
}

func TestReassignTaskRoomMovesRoundsInLeadOwnedRoomAndNamesLeadFrom(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()
	room, err := s.CreateRoom(ctx, Room{ProjectID: f.projectID, Kind: "task", Title: "lead owned reassign", CreatedBy: f.ownerUser})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE room SET assigner_agent_id=NULL WHERE id=?`, room.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO room_member(room_id,member_kind,member_id,joined_at,auto) VALUES (?,'agent',?,?,1)`, room.ID, f.lead, timestamp()); err != nil {
		t.Fatal(err)
	}
	msg, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "agent", AuthorID: f.dispA, Body: "open round in lead owned room"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO dispatcher_round(assignment_message_id,project_id,room_id,dispatcher_id,expected_json,created_at) VALUES (?,?,?,?,?,?)`,
		msg.ID, f.projectID, room.ID, f.dispA, "[]", timestamp()); err != nil {
		t.Fatal(err)
	}
	moved, err := s.ReassignTaskRoom(ctx, room.ID, f.dispB, f.lead)
	if err != nil || moved.Moved != 0 {
		t.Fatalf("lead-owned move moved=%+v err=%v; want 0", moved, err)
	}
	if moved.RoomID != room.ID || len(moved.MovedRoomIDs) != 1 || moved.MovedRoomIDs[0] != room.ID || len(moved.MovedAgentIDs) != 0 || len(moved.MovedItemIDs) != 0 {
		t.Fatalf("lead-owned move answer = %+v; want only room %s", moved, room.ID)
	}
	var roomOwner, roundOwner, eventFrom string
	if err := s.db.QueryRow(`SELECT COALESCE(assigner_agent_id,'') FROM room WHERE id=?`, room.ID).Scan(&roomOwner); err != nil || roomOwner != f.dispB {
		t.Fatalf("lead-owned room owner after move = %q, %v; want %s", roomOwner, err, f.dispB)
	}
	if err := s.db.QueryRow(`SELECT dispatcher_id FROM dispatcher_round WHERE assignment_message_id=?`, msg.ID).Scan(&roundOwner); err != nil || roundOwner != f.dispB {
		t.Fatalf("open round owner in lead-owned room after move = %q, %v; want %s", roundOwner, err, f.dispB)
	}
	if err := s.db.QueryRow(`SELECT json_extract(payload_json,'$.from') FROM event WHERE kind='track_reassigned' AND room_id=?`, room.ID).Scan(&eventFrom); err != nil || eventFrom != "lead" {
		t.Fatalf("track_reassigned event from for lead-owned room = %q, %v; want lead", eventFrom, err)
	}
	var dispB, lead int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM room_member WHERE room_id=? AND member_kind='agent' AND member_id=? AND left_at IS NULL`, room.ID, f.dispB).Scan(&dispB); err != nil || dispB != 1 {
		t.Fatalf("dispB member of lead-owned room after move = %d, %v; want 1", dispB, err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM room_member WHERE room_id=? AND member_kind='agent' AND member_id=? AND left_at IS NULL`, room.ID, f.lead).Scan(&lead); err != nil || lead != 1 {
		t.Fatalf("lead member of lead-owned room after move = %d, %v; want 1", lead, err)
	}
}

func TestReassignTaskRoomMovedPredicateAndRepeatHealing(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()
	// A nested ordinary child and its worker move with the top task room; a flow-keyed descendant and its worker stay.
	child, err := s.CreateRoom(ctx, Room{ProjectID: f.projectID, Kind: "task", Title: "nested ordinary child", CreatedBy: f.dispA})
	if err != nil {
		t.Fatal(err)
	}
	keyed, err := s.CreateRoom(ctx, Room{ProjectID: f.projectID, Kind: "task", Title: "keyed child", CreatedBy: f.dispA})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE room SET parent_id=?,depth=(SELECT depth+1 FROM room WHERE id=?) WHERE id=?`, f.roomA, f.roomA, child.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE room SET parent_id=?,depth=(SELECT depth+1 FROM room WHERE id=?),team_flow_room_key='routing-keep',restricted=1 WHERE id=?`, f.roomA, f.roomA, keyed.ID); err != nil {
		t.Fatal(err)
	}
	var workerRoleID, checkoutID string
	if err := s.db.QueryRow(`SELECT id FROM role WHERE role_key='worker' AND deleted_at IS NULL`).Scan(&workerRoleID); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT id FROM agent WHERE id=?`, f.workerA).Scan(&workerRoleID); err == nil {
		if err := s.db.QueryRow(`SELECT checkout_id FROM agent WHERE id=?`, f.workerA).Scan(&checkoutID); err != nil {
			t.Fatal(err)
		}
		if err := s.db.QueryRow(`SELECT role_id FROM agent WHERE id=?`, f.workerA).Scan(&workerRoleID); err != nil {
			t.Fatal(err)
		}
	}
	createWorker := func(slug, homeID string) string {
		t.Helper()
		card, err := s.CreateAgent(ctx, Agent{Slug: slug, ProjectID: f.projectID, RoleID: workerRoleID,
			Tool: "pi", Variant: "native", Model: "test", Provider: "test", MachineID: "mch_d",
			CheckoutID: checkoutID, KeyHash: "hash_" + slug, CreatedBy: f.dispA})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`UPDATE agent SET desired='active',observed='idle',home_room_id=?,assigner_agent_id=? WHERE id=?`, homeID, f.dispA, card.ID); err != nil {
			t.Fatal(err)
		}
		return card.ID
	}
	childWorker := createWorker("childworker", child.ID)
	keyedWorker := createWorker("keyedworker", keyed.ID)
	for _, roomID := range []string{f.roomA, child.ID, keyed.ID} {
		if err := s.AddMember(ctx, roomID, "agent", f.dispA); err != nil {
			t.Fatal(err)
		}
	}
	insertRound := func(roomID, dispatcherID, label string) string {
		t.Helper()
		msg, err := s.InsertMessage(ctx, Message{RoomID: roomID, AuthorKind: "agent", AuthorID: dispatcherID, Body: "round " + label})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`INSERT INTO dispatcher_round(assignment_message_id,project_id,room_id,dispatcher_id,expected_json,created_at) VALUES (?,?,?,?,?,?)`,
			msg.ID, f.projectID, roomID, dispatcherID, "[]", timestamp()); err != nil {
			t.Fatal(err)
		}
		return msg.ID
	}
	childRound := insertRound(child.ID, f.dispA, "child")
	keyedRound := insertRound(keyed.ID, f.dispA, "keyed")
	if _, err := s.db.Exec(`INSERT INTO inbox_item(id,project_id,room_id,agent_id,requester_kind,requester_id,kind,options_json,state,recovery_lead_id,created_at)
		VALUES ('inb_child_nested',?,?,?,'agent',?,'recovery','{}','open',?,?),
		       ('inb_keyed_nested',?,?,?,'agent',?,'recovery','{}','open',?,?)`,
		f.projectID, child.ID, childWorker, f.dispA, f.dispA, timestamp(),
		f.projectID, keyed.ID, keyedWorker, f.dispA, f.dispA, timestamp()); err != nil {
		t.Fatal(err)
	}
	moved, err := s.ReassignTaskRoom(ctx, f.roomA, f.dispB, f.lead)
	if err != nil || moved.Moved != 4 {
		t.Fatalf("nested move moved=%+v err=%v; want 4", moved, err)
	}
	if len(moved.MovedRoomIDs) != 2 || !slices.Contains(moved.MovedRoomIDs, f.roomA) || !slices.Contains(moved.MovedRoomIDs, child.ID) || slices.Contains(moved.MovedRoomIDs, keyed.ID) {
		t.Fatalf("nested move rooms = %v; want %s and %s only", moved.MovedRoomIDs, f.roomA, child.ID)
	}
	if len(moved.MovedAgentIDs) != 4 || !slices.Contains(moved.MovedAgentIDs, childWorker) || slices.Contains(moved.MovedAgentIDs, keyedWorker) {
		t.Fatalf("nested move agents = %v; want four moved workers without keyed worker", moved.MovedAgentIDs)
	}
	if len(moved.MovedItemIDs) != 1 || moved.MovedItemIDs[0] != "inb_child_nested" {
		t.Fatalf("nested move items = %v; want [inb_child_nested]", moved.MovedItemIDs)
	}
	roomOwner := func(id string) string {
		t.Helper()
		var owner string
		if err := s.db.QueryRow(`SELECT COALESCE(assigner_agent_id,'') FROM room WHERE id=?`, id).Scan(&owner); err != nil {
			t.Fatal(err)
		}
		return owner
	}
	agentOwner := func(id string) string {
		t.Helper()
		var owner string
		if err := s.db.QueryRow(`SELECT COALESCE(assigner_agent_id,'') FROM agent WHERE id=?`, id).Scan(&owner); err != nil {
			t.Fatal(err)
		}
		return owner
	}
	roundOwner := func(id string) string {
		t.Helper()
		var owner string
		if err := s.db.QueryRow(`SELECT dispatcher_id FROM dispatcher_round WHERE assignment_message_id=?`, id).Scan(&owner); err != nil {
			t.Fatal(err)
		}
		return owner
	}
	inboxLead := func(id string) string {
		t.Helper()
		var lead string
		if err := s.db.QueryRow(`SELECT COALESCE(recovery_lead_id,'') FROM inbox_item WHERE id=?`, id).Scan(&lead); err != nil {
			t.Fatal(err)
		}
		return lead
	}
	activeMember := func(roomID, agentID string) int {
		t.Helper()
		var count int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM room_member WHERE room_id=? AND member_kind='agent' AND member_id=? AND left_at IS NULL`, roomID, agentID).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	if got := roomOwner(child.ID); got != f.dispB {
		t.Fatalf("nested ordinary child owner after move = %q; want %s", got, f.dispB)
	}
	if got := agentOwner(childWorker); got != f.dispB {
		t.Fatalf("nested ordinary child worker owner after move = %q; want %s", got, f.dispB)
	}
	if got := roomOwner(keyed.ID); got != f.dispA {
		t.Fatalf("keyed descendant owner after move = %q; want %s", got, f.dispA)
	}
	if got := agentOwner(keyedWorker); got != f.dispA {
		t.Fatalf("keyed descendant worker owner after move = %q; want %s", got, f.dispA)
	}
	if got := roundOwner(keyedRound); got != f.dispA {
		t.Fatalf("keyed descendant round owner after move = %q; want %s", got, f.dispA)
	}
	if got := inboxLead("inb_keyed_nested"); got != f.dispA {
		t.Fatalf("keyed descendant inbox lead after move = %q; want %s", got, f.dispA)
	}
	if got := activeMember(keyed.ID, f.dispA); got != 1 {
		t.Fatalf("dispA membership in keyed descendant after move = %d; want 1", got)
	}
	if got := activeMember(keyed.ID, f.dispB); got != 0 {
		t.Fatalf("dispB membership in keyed descendant after move = %d; want 0", got)
	}
	// Corrupt only the moved subtree while the top room already belongs to target, then repeat the move by slug:
	// room owners, memberships, open rounds, open inbox items and worker owners heal, with no second notice.
	if _, err := s.db.Exec(`UPDATE room SET assigner_agent_id=? WHERE id=?`, f.dispA, child.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET assigner_agent_id=? WHERE id=?`, f.dispA, childWorker); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE dispatcher_round SET dispatcher_id=? WHERE assignment_message_id=?`, f.dispA, childRound); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE inbox_item SET recovery_lead_id=? WHERE id='inb_child_nested'`, f.dispA); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE room_member SET left_at=? WHERE room_id=? AND member_kind='agent' AND member_id=?`, timestamp(), child.ID, f.dispB); err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(ctx, child.ID, "agent", f.dispA); err != nil {
		t.Fatal(err)
	}
	healed, err := s.ReassignTaskRoom(ctx, f.roomA, "dispb", f.lead)
	if err != nil || healed.Moved != 4 {
		t.Fatalf("healing repeat moved=%+v err=%v; want 4", healed, err)
	}
	if len(healed.MovedRoomIDs) != 2 || !slices.Contains(healed.MovedRoomIDs, child.ID) {
		t.Fatalf("healing repeat rooms = %v; want the top room and child", healed.MovedRoomIDs)
	}
	if len(healed.MovedAgentIDs) != 4 || !slices.Contains(healed.MovedAgentIDs, childWorker) {
		t.Fatalf("healing repeat agents = %v; want the four moved workers", healed.MovedAgentIDs)
	}
	if len(healed.MovedItemIDs) != 1 || healed.MovedItemIDs[0] != "inb_child_nested" {
		t.Fatalf("healing repeat items = %v; want [inb_child_nested] reconciled", healed.MovedItemIDs)
	}
	if got := roomOwner(child.ID); got != f.dispB {
		t.Fatalf("child owner after healing repeat = %q; want %s", got, f.dispB)
	}
	if got := agentOwner(childWorker); got != f.dispB {
		t.Fatalf("child worker owner after healing repeat = %q; want %s", got, f.dispB)
	}
	if got := roundOwner(childRound); got != f.dispB {
		t.Fatalf("child round owner after healing repeat = %q; want %s", got, f.dispB)
	}
	if got := inboxLead("inb_child_nested"); got != f.dispB {
		t.Fatalf("child inbox lead after healing repeat = %q; want %s", got, f.dispB)
	}
	if got := activeMember(child.ID, f.dispA); got != 0 {
		t.Fatalf("dispA membership in healed child = %d; want 0", got)
	}
	if got := activeMember(child.ID, f.dispB); got != 1 {
		t.Fatalf("dispB membership in healed child = %d; want 1", got)
	}
	var events, notes int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='track_reassigned' AND room_id=?`, f.roomA).Scan(&events); err != nil || events != 1 {
		t.Fatalf("track_reassigned events after healing repeat = %d, %v; want 1", events, err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM note WHERE agent_id=? AND wake_reason='track_reassigned'`, f.dispB).Scan(&notes); err != nil || notes != 1 {
		t.Fatalf("track_reassigned notes after healing repeat = %d, %v; want 1", notes, err)
	}
}

func TestReassignTaskRoomLeavesAForeignWorkersAskWithItsManager(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()
	// A lead-seated worker (the lead spawned it and owns it; its home is the lead's own track) joins roomA to ask a
	// question there. The reassignment moves the room's track to dispatcher B but not this worker, and its open ask
	// keeps the manager it was handed to: only open items naming the previous owner follow the track.
	if err := s.AddMember(ctx, f.roomA, "agent", f.leadWorker); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO inbox_item(id,project_id,room_id,agent_id,requester_kind,requester_id,kind,options_json,state,recovery_lead_id,created_at)
		VALUES ('inb_foreign_ask',?,?,?,'agent',?,'question','{}','open',?,?),
		       ('inb_moved_ask',?,?,?,'agent',?,'question','{}','open',?,?)`,
		f.projectID, f.roomA, f.leadWorker, f.leadWorker, f.lead, timestamp(),
		f.projectID, f.roomA, f.workerA, f.workerA, f.dispA, timestamp()); err != nil {
		t.Fatal(err)
	}
	moved, err := s.ReassignTaskRoom(ctx, f.roomA, f.dispB, f.lead)
	if err != nil {
		t.Fatal(err)
	}
	if len(moved.MovedItemIDs) != 1 || moved.MovedItemIDs[0] != "inb_moved_ask" {
		t.Fatalf("foreign-ask move items = %v; want only [inb_moved_ask]", moved.MovedItemIDs)
	}
	var owner string
	if err := s.db.QueryRow(`SELECT COALESCE(assigner_agent_id,'') FROM room WHERE id=?`, f.roomA).Scan(&owner); err != nil || owner != f.dispB {
		t.Fatalf("roomA owner after move = %q, %v; want %s", owner, err, f.dispB)
	}
	var foreignLead string
	if err := s.db.QueryRow(`SELECT COALESCE(recovery_lead_id,'') FROM inbox_item WHERE id='inb_foreign_ask'`).Scan(&foreignLead); err != nil {
		t.Fatal(err)
	}
	if foreignLead != f.lead {
		t.Fatalf("foreign worker's ask after move names %q; want its manager %s (untouched)", foreignLead, f.lead)
	}
	var movedLead string
	if err := s.db.QueryRow(`SELECT COALESCE(recovery_lead_id,'') FROM inbox_item WHERE id='inb_moved_ask'`).Scan(&movedLead); err != nil {
		t.Fatal(err)
	}
	if movedLead != f.dispB {
		t.Fatalf("moved worker's ask after move names %q; want the new owner %s", movedLead, f.dispB)
	}
}

func TestReassignTaskRoomHandoffListsRecentMessagesOpenItemsAndOldTrackNote(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()
	if err := s.AddMember(ctx, f.roomA, "agent", f.dispA); err != nil {
		t.Fatal(err)
	}
	const recentLimit = 20
	var addressed []string
	for i := 0; i < recentLimit+2; i++ {
		msg, err := s.InsertMessage(ctx, Message{RoomID: f.roomA, AuthorKind: "agent", AuthorID: f.workerA, Body: fmt.Sprintf("addressed %d", i), OnlyTargets: []string{f.dispA}})
		if err != nil {
			t.Fatal(err)
		}
		addressed = append(addressed, msg.ID)
	}
	other, err := s.InsertMessage(ctx, Message{RoomID: f.roomA, AuthorKind: "agent", AuthorID: f.workerA, Body: "for the lead", OnlyTargets: []string{f.lead}})
	if err != nil {
		t.Fatal(err)
	}
	child, err := s.CreateRoom(ctx, Room{ProjectID: f.projectID, Kind: "task", Title: "track a child", CreatedBy: f.dispA})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE room SET parent_id=?, depth=(SELECT depth+1 FROM room WHERE id=?) WHERE id=?`, f.roomA, f.roomA, child.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(ctx, child.ID, "agent", f.dispA); err != nil {
		t.Fatal(err)
	}
	childMsg, err := s.InsertMessage(ctx, Message{RoomID: child.ID, AuthorKind: "agent", AuthorID: f.workerA, Body: "child blocker", OnlyTargets: []string{f.dispA}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO inbox_item(id,project_id,room_id,agent_id,requester_kind,requester_id,kind,options_json,state,recovery_lead_id,created_at)
		VALUES ('inb_handoff_top',?,?,?,'agent',?,'recovery','{}','open',?,?),
		       ('inb_handoff_child',?,?,?,'agent',?,'recovery','{}','open',?,?),
		       ('inb_handoff_done',?,?,?,'agent',?,'recovery','{}','resolved',?,?)`,
		f.projectID, f.roomA, f.workerA, f.dispA, f.dispA, timestamp(),
		f.projectID, child.ID, f.workerA, f.dispA, f.dispA, timestamp(),
		f.projectID, f.roomA, f.workerA, f.dispA, f.dispA, timestamp()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReassignTaskRoom(ctx, f.roomA, f.dispB, f.lead); err != nil {
		t.Fatal(err)
	}
	noteBody := func(agentID, roomID string) string {
		t.Helper()
		var body string
		if err := s.db.QueryRow(`SELECT m.body FROM note n JOIN message m ON m.id=n.message_id WHERE n.agent_id=? AND n.room_id=? AND n.wake_reason='track_reassigned' ORDER BY n.id DESC LIMIT 1`, agentID, roomID).Scan(&body); err != nil {
			t.Fatalf("note for %s in %s: %v", agentID, roomID, err)
		}
		return body
	}
	targetBody := noteBody(f.dispB, f.roomA)
	for _, id := range append(append([]string{}, addressed[3:]...), childMsg.ID) {
		if !strings.Contains(targetBody, id) {
			t.Errorf("target handoff body missing recent message %s:\n%s", id, targetBody)
		}
	}
	for _, id := range []string{addressed[0], addressed[1], other.ID, "inb_handoff_done"} {
		if strings.Contains(targetBody, id) {
			t.Errorf("target handoff body includes excluded %s:\n%s", id, targetBody)
		}
	}
	for _, id := range []string{"inb_handoff_top", "inb_handoff_child"} {
		if !strings.Contains(targetBody, id) {
			t.Errorf("target handoff body missing open item %s:\n%s", id, targetBody)
		}
	}
	var oldBody, oldRoom string
	if err := s.db.QueryRow(`SELECT n.room_id,m.body FROM note n JOIN message m ON m.id=n.message_id WHERE n.agent_id=? AND n.wake_reason='track_reassigned' ORDER BY n.id DESC LIMIT 1`, f.dispA).Scan(&oldRoom, &oldBody); err != nil {
		t.Fatalf("old dispatcher left-track note: %v", err)
	}
	if oldRoom == f.roomA || !strings.Contains(oldBody, f.roomA) || !strings.Contains(oldBody, "left") || !strings.Contains(oldBody, "track") {
		t.Errorf("old dispatcher note room=%q body=%q; want a note outside the moved room saying it left the track", oldRoom, oldBody)
	}
	if _, err := s.ReassignTaskRoom(ctx, f.roomA, f.dispB, f.lead); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		agent, room string
	}{{f.dispB, f.roomA}, {f.dispA, oldRoom}} {
		var count int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM note WHERE agent_id=? AND room_id=? AND wake_reason='track_reassigned'`, tc.agent, tc.room).Scan(&count); err != nil || count != 1 {
			t.Errorf("track_reassigned notes for %s in %s after repeat = %d, %v; want 1", tc.agent, tc.room, count, err)
		}
	}
}
