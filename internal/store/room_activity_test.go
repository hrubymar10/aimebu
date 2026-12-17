package store

import (
	"context"
	"testing"
)

// last_activity_at (the newest message a person or agent wrote, else the room's creation) orders the room list: a system
// notice, routine or not, never moves it.
func TestRoomListReportsLastActivity(t *testing.T) {
	t.Parallel()
	f := newMembersFixture(t)
	ctx := context.Background()
	rooms, err := f.s.RoomsForUserProject(ctx, f.project.ID, f.alice)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]Room{}
	for _, room := range rooms {
		byID[room.ID] = room
		if room.LastActivityAt == "" {
			t.Fatalf("room %s has no activity time", room.ID)
		}
	}
	before := byID[f.other.ID].LastActivityAt
	// The home room holds only the fixture's system line so far; give it a message somebody wrote to move.
	if _, err := f.s.InsertMessage(ctx, Message{RoomID: f.home.ID, AuthorKind: "user", AuthorID: f.alice, Body: "home said"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE message SET created_at='2999-01-01T00:00:00.000Z' WHERE room_id=?`, f.home.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.InsertMessage(ctx, Message{RoomID: f.other.ID, AuthorKind: "user", AuthorID: f.alice, Body: "later"}); err != nil {
		t.Fatal(err)
	}
	rooms, err = f.s.RoomsForUserProject(ctx, f.project.ID, f.alice)
	if err != nil {
		t.Fatal(err)
	}
	for _, room := range rooms {
		switch room.ID {
		case f.home.ID:
			if room.LastActivityAt != "2999-01-01T00:00:00.000Z" {
				t.Fatalf("home activity = %q", room.LastActivityAt)
			}
		case f.other.ID:
			if room.LastActivityAt <= before || room.LastMessageBody != "later" {
				t.Fatalf("other activity %q (was %q), body %q", room.LastActivityAt, before, room.LastMessageBody)
			}
		}
	}
}

// A routine notice (the one a compaction posts in every open room of an agent, DMs included) never counts as unread, so it must
// not move the room in the sidebar either: the room's activity stays at its newest message a person or agent wrote.
func TestRoutineNoticeDoesNotBumpRoomActivity(t *testing.T) {
	t.Parallel()
	f := newMembersFixture(t)
	ctx := context.Background()
	first, err := f.s.CreateRoom(ctx, Room{ProjectID: f.project.ID, Kind: "task", Title: "First", CreatedBy: f.alice})
	if err != nil {
		t.Fatal(err)
	}
	second, err := f.s.CreateRoom(ctx, Room{ProjectID: f.project.ID, Kind: "task", Title: "Second", CreatedBy: f.alice})
	if err != nil {
		t.Fatal(err)
	}
	for _, spec := range []struct {
		roomID string
		at     string
	}{{first.ID, "2026-01-05T00:00:00.000Z"}, {second.ID, "2026-01-02T00:00:00.000Z"}} {
		if _, err := f.s.InsertMessage(ctx, Message{RoomID: spec.roomID, AuthorKind: "user", AuthorID: f.alice, Body: "said something"}); err != nil {
			t.Fatal(err)
		}
		// Everything the room holds (its creation notice included) sits at its real message's time.
		if _, err := f.s.db.Exec(`UPDATE message SET created_at=? WHERE room_id=?`, spec.at, spec.roomID); err != nil {
			t.Fatal(err)
		}
	}
	// A fresh routine notice lands in the older room, as postAgentContextNotice writes one (context_notice.go).
	if _, err := f.s.InsertMessage(ctx, Message{RoomID: second.ID, AuthorKind: "system", AuthorID: "system", Body: "compacted", OnlyTargets: []string{}, Routine: true}); err != nil {
		t.Fatal(err)
	}
	check := func(label string, rooms []Room) {
		t.Helper()
		byID := map[string]Room{}
		for _, room := range rooms {
			byID[room.ID] = room
		}
		if got := byID[second.ID].LastActivityAt; got != "2026-01-02T00:00:00.000Z" {
			t.Fatalf("%s: the routine notice moved the room's activity to %q", label, got)
		}
		if byID[second.ID].LastActivityAt > byID[first.ID].LastActivityAt {
			t.Fatalf("%s: the routine notice moved the older room past the newer one (%q > %q)", label, byID[second.ID].LastActivityAt, byID[first.ID].LastActivityAt)
		}
	}
	userRooms, err := f.s.RoomsForUserProject(ctx, f.project.ID, f.alice)
	if err != nil {
		t.Fatal(err)
	}
	check("the person's room list", userRooms)
	projectRooms, err := f.s.RoomsForProject(ctx, f.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	check("the project's room list", projectRooms)
}

// The sidebar's one-line preview is the newest message somebody wrote: a system notice (a join, a role change, "stopped") is not shown there, and no
// system notice counts as the room's activity either. A room with only notices has no preview.
func TestRoomPreviewSkipsSystemMessages(t *testing.T) {
	t.Parallel()
	f := newMembersFixture(t)
	ctx := context.Background()
	if _, err := f.s.InsertMessage(ctx, Message{RoomID: f.other.ID, AuthorKind: "user", AuthorID: f.alice, Body: "what somebody said"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.InsertMessage(ctx, Message{RoomID: f.other.ID, AuthorKind: "system", AuthorID: "system", Body: "wren stopped"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`DELETE FROM message WHERE room_id=? AND author_kind!='system'`, f.home.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.InsertMessage(ctx, Message{RoomID: f.home.ID, AuthorKind: "system", AuthorID: "system", Body: "alice joined"}); err != nil {
		t.Fatal(err)
	}
	// A room whose newest message from a person has no text (it carries only an attachment) still has messages from people: the count says so, the preview is empty.
	attachmentOnly, err := f.s.CreateRoom(ctx, Room{ProjectID: f.project.ID, Kind: "task", Title: "pictures", CreatedBy: f.alice})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.InsertMessage(ctx, Message{RoomID: attachmentOnly.ID, AuthorKind: "user", AuthorID: f.alice, Body: ""}); err != nil {
		t.Fatal(err)
	}
	check := func(label string, list func() ([]Room, error)) {
		t.Helper()
		rooms, err := list()
		if err != nil {
			t.Fatal(err)
		}
		for _, room := range rooms {
			switch room.ID {
			case f.other.ID:
				if room.LastMessageBody != "what somebody said" || room.UserMessageCount != 1 {
					t.Fatalf("%s: a room whose newest message is a notice shows %q (not notices %d)", label, room.LastMessageBody, room.UserMessageCount)
				}
			case attachmentOnly.ID:
				if room.LastMessageBody != "" || room.UserMessageCount != 1 || room.MessageCount < 1 {
					t.Fatalf("%s: a room whose only message from a person has no text shows %q (messages %d, not notices %d)", label, room.LastMessageBody, room.MessageCount, room.UserMessageCount)
				}
			case f.home.ID:
				if room.LastMessageBody != "" || room.MessageCount == 0 || room.UserMessageCount != 0 {
					t.Fatalf("%s: a room with only notices shows %q (messages %d, not notices %d)", label, room.LastMessageBody, room.MessageCount, room.UserMessageCount)
				}
			}
		}
	}
	check("project list", func() ([]Room, error) { return f.s.RoomsForProject(ctx, f.project.ID) })
	check("user list", func() ([]Room, error) { return f.s.RoomsForUserProject(ctx, f.project.ID, f.alice) })
}

// A server-written system notice that is not routine (an operational alert such as the disk-space line, a recovery handoff,
// a scheduled-note line) still counts as unread for whoever it targets, but it must not move the room's activity either: the
// room's activity stays at its newest message a person or agent wrote, and a room with only system notices keeps its creation time.
func TestSystemNoticeDoesNotBumpRoomActivity(t *testing.T) {
	t.Parallel()
	f := newMembersFixture(t)
	ctx := context.Background()
	newer, err := f.s.CreateRoom(ctx, Room{ProjectID: f.project.ID, Kind: "task", Title: "Newer", CreatedBy: f.alice})
	if err != nil {
		t.Fatal(err)
	}
	older, err := f.s.CreateRoom(ctx, Room{ProjectID: f.project.ID, Kind: "task", Title: "Older", CreatedBy: f.alice})
	if err != nil {
		t.Fatal(err)
	}
	alertsOnly, err := f.s.CreateRoom(ctx, Room{ProjectID: f.project.ID, Kind: "task", Title: "Alerts", CreatedBy: f.alice})
	if err != nil {
		t.Fatal(err)
	}
	// The alert-only room's creation time is fixed, so the fallback is asserted exactly.
	if _, err := f.s.db.Exec(`UPDATE room SET created_at='2026-01-01T00:00:00.000Z' WHERE id=?`, alertsOnly.ID); err != nil {
		t.Fatal(err)
	}
	for _, spec := range []struct {
		roomID string
		at     string
	}{{newer.ID, "2026-01-05T00:00:00.000Z"}, {older.ID, "2026-01-02T00:00:00.000Z"}} {
		if _, err := f.s.InsertMessage(ctx, Message{RoomID: spec.roomID, AuthorKind: "user", AuthorID: f.alice, Body: "said something"}); err != nil {
			t.Fatal(err)
		}
		if _, err := f.s.db.Exec(`UPDATE message SET created_at=? WHERE room_id=?`, spec.at, spec.roomID); err != nil {
			t.Fatal(err)
		}
	}
	// A non-routine system notice (the disk-space line is one) lands in the older room, as the disk watcher posts one.
	if _, err := f.s.InsertMessage(ctx, Message{RoomID: older.ID, AuthorKind: "system", AuthorID: "system", Body: "Volume / is low on space"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.InsertMessage(ctx, Message{RoomID: alertsOnly.ID, AuthorKind: "system", AuthorID: "system", Body: "Volume / is low on space"}); err != nil {
		t.Fatal(err)
	}
	check := func(label string, rooms []Room, withUnread bool) {
		t.Helper()
		byID := map[string]Room{}
		for _, room := range rooms {
			byID[room.ID] = room
		}
		if got := byID[older.ID].LastActivityAt; got != "2026-01-02T00:00:00.000Z" {
			t.Fatalf("%s: the system notice moved the older room's activity to %q", label, got)
		}
		if byID[older.ID].LastActivityAt > byID[newer.ID].LastActivityAt {
			t.Fatalf("%s: the system notice moved the older room past the newer one (%q > %q)", label, byID[older.ID].LastActivityAt, byID[newer.ID].LastActivityAt)
		}
		// The alert still counts as unread: the room reads as holding something new, it just does not jump the list.
		// Only the person's list carries per-person unread counts; the project's list does not.
		if withUnread {
			if byID[older.ID].UnreadCount < 1 {
				t.Fatalf("%s: the system notice stopped counting as unread (%+v)", label, byID[older.ID])
			}
			if got := byID[alertsOnly.ID].LastActivityAt; got != "2026-01-01T00:00:00.000Z" {
				t.Fatalf("%s: a room with only system notices reports activity %q, not its creation", label, got)
			}
			if byID[alertsOnly.ID].UnreadCount < 1 {
				t.Fatalf("%s: the alert-only room stopped counting its alert as unread (%+v)", label, byID[alertsOnly.ID])
			}
		}
	}
	userRooms, err := f.s.RoomsForUserProject(ctx, f.project.ID, f.alice)
	if err != nil {
		t.Fatal(err)
	}
	check("the person's room list", userRooms, true)
	projectRooms, err := f.s.RoomsForProject(ctx, f.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	check("the project's room list", projectRooms, false)
	single, err := f.s.RoomForUserProject(ctx, f.project.ID, f.alice, older.ID)
	if err != nil {
		t.Fatal(err)
	}
	if single.LastActivityAt != "2026-01-02T00:00:00.000Z" {
		t.Fatalf("the single-room view reports activity %q", single.LastActivityAt)
	}
	// The same notice fanned out into the newer room too: neither room moves.
	if _, err := f.s.InsertMessage(ctx, Message{RoomID: newer.ID, AuthorKind: "system", AuthorID: "system", Body: "Volume / is low on space"}); err != nil {
		t.Fatal(err)
	}
	userRooms, err = f.s.RoomsForUserProject(ctx, f.project.ID, f.alice)
	if err != nil {
		t.Fatal(err)
	}
	check("the fanned-out lists", userRooms, true)
	// A real message in the older room advances its activity and moves it past the newer one.
	if _, err := f.s.InsertMessage(ctx, Message{RoomID: older.ID, AuthorKind: "agent", AuthorID: "agt_example", Body: "answered"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE message SET created_at='2026-01-07T00:00:00.000Z' WHERE room_id=? AND body='answered'`, older.ID); err != nil {
		t.Fatal(err)
	}
	userRooms, err = f.s.RoomsForUserProject(ctx, f.project.ID, f.alice)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]Room{}
	for _, room := range userRooms {
		byID[room.ID] = room
	}
	if got := byID[older.ID].LastActivityAt; got != "2026-01-07T00:00:00.000Z" {
		t.Fatalf("the agent reply did not advance the room's activity: %q", got)
	}
	if byID[older.ID].LastActivityAt <= byID[newer.ID].LastActivityAt {
		t.Fatalf("the conversation did not move the older room past the newer one (%q <= %q)", byID[older.ID].LastActivityAt, byID[newer.ID].LastActivityAt)
	}
}
