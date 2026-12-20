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
	// Dispatcher B holds two live owned workers; moving roomA brings two more live workers and one stopped worker.
	if _, err := s.db.Exec(`UPDATE settings_project SET dispatcher_worker_quota=3 WHERE project_id=?`, f.projectID); err != nil {
		t.Fatal(err)
	}
	_, err := reassigner.ReassignTaskRoom(ctx, f.roomA, f.dispB, f.lead)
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
	// A refused move changes nothing: room owner, worker owners, membership, note and event stay as they were.
	var roomOwner, workerAOwner string
	if err := s.db.QueryRow(`SELECT COALESCE(assigner_agent_id,'') FROM room WHERE id=?`, f.roomA).Scan(&roomOwner); err != nil || roomOwner != f.dispA {
		t.Fatalf("roomA owner after refused move = %q, %v; want %s", roomOwner, err, f.dispA)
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
	// Repeating the same move is a no-op.
	moved, err = reassigner.ReassignTaskRoom(ctx, f.roomA, f.dispB, f.lead)
	if err != nil || moved != 0 {
		t.Fatalf("idempotent move moved=%d err=%v; want 0", moved, err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='track_reassigned' AND room_id=?`, f.roomA).Scan(&events); err != nil || events != 1 {
		t.Fatalf("track_reassigned events after repeat = %d, %v; want 1", events, err)
	}
}
