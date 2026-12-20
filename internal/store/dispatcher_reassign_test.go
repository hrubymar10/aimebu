package store

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type taskRoomReassigner interface {
	ReassignTaskRoom(ctx context.Context, roomID, targetDispatcherID, actorLeadID string) (int, error)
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
		       ('inb_reassign_child',?,?,?,'agent',?,'recovery','{}','open',?,?)`,
		f.projectID, f.roomA, f.workerA, f.dispA, f.dispA, timestamp(),
		f.projectID, child.ID, f.workerAJoin, f.dispA, f.dispA, timestamp()); err != nil {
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
	moved, err := reassigner.ReassignTaskRoom(ctx, f.roomA, f.dispB, f.lead)
	if err != nil || moved != 3 {
		t.Fatalf("move under quota moved=%d err=%v; want 3", moved, err)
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
	for _, id := range []string{"inb_reassign_top", "inb_reassign_child"} {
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
	// Repeating the same move is a no-op.
	moved, err = reassigner.ReassignTaskRoom(ctx, f.roomA, f.dispB, f.lead)
	if err != nil || moved != 0 {
		t.Fatalf("idempotent move moved=%d err=%v; want 0", moved, err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='track_reassigned' AND room_id=?`, f.roomA).Scan(&events); err != nil || events != 1 {
		t.Fatalf("track_reassigned events after repeat = %d, %v; want 1", events, err)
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
	if err != nil || moved != 0 {
		t.Fatalf("lead-owned move moved=%d err=%v; want 0", moved, err)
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
