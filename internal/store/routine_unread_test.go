package store

import (
	"context"
	"testing"
)

func TestRoutineRoomNoticesDoNotCountAsUnread(t *testing.T) {
	f := newMembersFixture(t)
	ctx := context.Background()
	lead := f.agent(t, "routinelead", "role_leader_default", &f.home)
	worker := f.agent(t, "routineworker", "role_worker_default", nil)
	if _, err := f.s.MarkRoomRead(ctx, f.alice, f.home.ID, 0); err != nil {
		t.Fatal(err)
	}

	var task Room
	if err := f.s.Tx(ctx, func(tx *Tx) error {
		var err error
		task, err = tx.CreateTaskRoomAsTool(lead.ID, f.project.ID, f.home.ID, "routine child", "")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	check := func(roomID string, count, addressed, attention int) {
		t.Helper()
		rooms, err := f.s.RoomsForUserProject(ctx, f.project.ID, f.alice)
		if err != nil {
			t.Fatal(err)
		}
		for _, room := range rooms {
			if room.ID != roomID {
				continue
			}
			if room.UnreadCount != count || room.UnreadAddressed != addressed || room.AttentionCount != attention || room.FinishedUnseen {
				t.Fatalf("room %s counts=%d/%d/%d finished=%v; want %d/%d/%d/false", roomID, room.UnreadCount, room.UnreadAddressed, room.AttentionCount, room.FinishedUnseen, count, addressed, attention)
			}
			return
		}
		t.Fatalf("room %s missing", roomID)
	}
	checkRoutine := func(roomID string, want int) {
		t.Helper()
		var got int
		if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM message WHERE room_id=? AND author_kind='system' AND counts_unread=0 AND targets_json='[]'`, roomID).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("room %s routine notices=%d, want %d", roomID, got, want)
		}
	}
	check(f.home.ID, 0, 0, 0) // created task room
	checkRoutine(f.home.ID, 1)
	if _, joined, err := f.s.AddExistingAgentToTaskRoom(ctx, lead.ID, task.ID, worker.ID); err != nil || !joined {
		t.Fatalf("join=%v err=%v", joined, err)
	}
	check(task.ID, 0, 0, 0) // membership notice
	checkRoutine(task.ID, 1)
	if err := f.s.Tx(ctx, func(tx *Tx) error {
		_, _, err := tx.CloseTaskRoomAsTool(task.ID, lead.ID, task.LifecycleRev, false, "")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	check(f.home.ID, 0, 0, 0) // archived task room
	checkRoutine(f.home.ID, 2)
	message, err := f.s.InsertMessage(ctx, Message{RoomID: f.home.ID, AuthorKind: "agent", AuthorID: lead.ID, Body: "result for owner"})
	if err != nil {
		t.Fatal(err)
	}
	check(f.home.ID, 1, 0, 0)
	alert, err := f.s.InsertMessage(ctx, Message{RoomID: f.home.ID, AuthorKind: "system", AuthorID: "system", Body: "Worker needs help"})
	if err != nil {
		t.Fatal(err)
	}
	check(f.home.ID, 1, 0, 0) // the system alert never counts; only the agent's message does
	state, err := f.s.MarkRoomRead(ctx, f.alice, f.home.ID, 0)
	if err != nil || state.ReadCursor != alert.Seq || state.ReadCursor <= message.Seq || state.UnreadCount != 0 {
		t.Fatalf("read state=%+v err=%v", state, err)
	}
}
