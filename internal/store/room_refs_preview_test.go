package store

import (
	"context"
	"strings"
	"testing"
)

// The room list's last-message preview reads the way the chat draws its room references: a room the
// reader may see by its title, one they may not as #private-room, and an unknown id as #unknown-room.
// A list without a reader (the project-wide one) keeps the ids.
func TestRoomListPreviewRewritesRoomRefs(t *testing.T) {
	t.Parallel()
	f := newMembersFixture(t)
	ctx := context.Background()
	seen, err := f.s.CreateRoom(ctx, Room{ProjectID: f.project.ID, Kind: "task", Title: "Seen room", CreatedBy: f.alice})
	if err != nil {
		t.Fatal(err)
	}
	hidden, err := f.s.CreateRoom(ctx, Room{ProjectID: f.project.ID, Kind: "task", Title: "Hidden room", CreatedBy: f.alice})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE room SET restricted=1 WHERE id=?`, hidden.ID); err != nil {
		t.Fatal(err)
	}
	body := "See #" + seen.ID + " and #" + hidden.ID + " and #room_zzzzzz none"
	if _, err := f.s.InsertMessage(ctx, Message{RoomID: f.other.ID, AuthorKind: "user", AuthorID: f.alice, Body: body}); err != nil {
		t.Fatal(err)
	}
	rooms, err := f.s.RoomsForUserProject(ctx, f.project.ID, f.bob)
	if err != nil {
		t.Fatal(err)
	}
	var preview string
	for _, room := range rooms {
		if room.ID == f.other.ID {
			preview = room.LastMessageBody
		}
	}
	if want := "See #Seen room and #private-room and #unknown-room none"; preview != want {
		t.Fatalf("preview = %q, want %q", preview, want)
	}
	projectRooms, err := f.s.RoomsForProject(ctx, f.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	var raw string
	for _, room := range projectRooms {
		if room.ID == f.other.ID {
			raw = room.LastMessageBody
		}
	}
	if !strings.Contains(raw, "#"+seen.ID) {
		t.Fatalf("the readerless project list keeps the ids, got %q", raw)
	}
}
