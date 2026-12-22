package server

import (
	"net/http"
	"testing"

	"github.com/goccy/go-json"

	"github.com/hrubymar10/aimebu/v2/internal/store"
)

func TestRoomAPIExcludesRoutineNoticeFromUnread(t *testing.T) {
	f := newFixture(t)
	f.seed()
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO message(id,seq,room_id,author_kind,author_id,body,targets_json,created_at,counts_unread)
			VALUES ('msg_routine_api',3000,?,'system','system','routine notice','[]','2026-10-16T00:00:00Z',0)`, f.room.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	read := func(path string) store.Room {
		t.Helper()
		resp := f.request(http.MethodGet, path, nil, false)
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("GET %s: %d", path, resp.StatusCode)
		}
		if path == "/api/rooms/"+f.room.ID {
			var room store.Room
			if err := json.NewDecoder(resp.Body).Decode(&room); err != nil {
				t.Fatal(err)
			}
			return room
		}
		var rooms []store.Room
		if err := json.NewDecoder(resp.Body).Decode(&rooms); err != nil {
			t.Fatal(err)
		}
		for _, room := range rooms {
			if room.ID == f.room.ID {
				return room
			}
		}
		t.Fatal("room absent from list")
		return store.Room{}
	}
	for _, path := range []string{"/api/rooms/" + f.room.ID, "/api/projects/" + f.project.ID + "/rooms"} {
		room := read(path)
		if room.UnreadCount != 0 || room.UnreadAddressed != 0 || room.AttentionCount != 0 || room.FinishedUnseen {
			t.Fatalf("%s: %+v", path, room)
		}
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO message(id,seq,room_id,author_kind,author_id,body,targets_json,created_at)
			VALUES ('msg_agent_api',3001,?,'agent','agt_routine_api','agent result','[]','2026-10-16T00:00:01Z')`, f.room.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if room := read("/api/projects/" + f.project.ID + "/rooms"); room.UnreadCount != 1 || room.UnreadAddressed != 0 {
		t.Fatalf("agent message counts: %+v", room)
	}
	resp := f.request(http.MethodPost, "/api/rooms/"+f.room.ID+"/read", map[string]any{}, true)
	defer resp.Body.Close()
	var state store.ReadState
	if err := json.NewDecoder(resp.Body).Decode(&state); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 || state.ReadCursor != 3001 || state.UnreadCount != 0 || state.AttentionCount != 0 {
		t.Fatalf("read status=%d state=%+v", resp.StatusCode, state)
	}
}

// A server-written system notice that is not routine (an operational alert such as the disk-space line) stays visible in
// history and never counts as unread, and it must not move the room's `last_activity_at`: the list and the detail agree,
// and a later message a person or agent wrote advances both.
func TestRoomAPIKeepsSystemNoticeOutOfActivity(t *testing.T) {
	f := newFixture(t)
	f.seed()
	read := func(path string) store.Room {
		t.Helper()
		resp := f.request(http.MethodGet, path, nil, false)
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("GET %s: %d", path, resp.StatusCode)
		}
		if path == "/api/rooms/"+f.room.ID {
			var room store.Room
			if err := json.NewDecoder(resp.Body).Decode(&room); err != nil {
				t.Fatal(err)
			}
			return room
		}
		var rooms []store.Room
		if err := json.NewDecoder(resp.Body).Decode(&rooms); err != nil {
			t.Fatal(err)
		}
		for _, room := range rooms {
			if room.ID == f.room.ID {
				return room
			}
		}
		t.Fatal("room absent from list")
		return store.Room{}
	}
	before := read("/api/projects/" + f.project.ID + "/rooms").LastActivityAt
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO message(id,seq,room_id,author_kind,author_id,body,targets_json,created_at,counts_unread)
			VALUES ('msg_alert_api',3000,?,'system','system','volume / is low on space','[]','2999-01-01T00:00:00.000Z',1)`, f.room.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/rooms/" + f.room.ID, "/api/projects/" + f.project.ID + "/rooms"} {
		room := read(path)
		if room.LastActivityAt != before {
			t.Fatalf("%s: the system notice moved last_activity_at from %q to %q", path, before, room.LastActivityAt)
		}
		if room.UnreadCount != 0 {
			t.Fatalf("%s: the system alert counted as unread (%+v)", path, room)
		}
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO message(id,seq,room_id,author_kind,author_id,body,targets_json,created_at,counts_unread)
			VALUES ('msg_agent_alert_api',3001,?,'agent','agt_alert_api','agent result','[]','2999-01-01T00:00:01.000Z',1)`, f.room.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/rooms/" + f.room.ID, "/api/projects/" + f.project.ID + "/rooms"} {
		room := read(path)
		if room.LastActivityAt != "2999-01-01T00:00:01.000Z" {
			t.Fatalf("%s: the agent message did not advance last_activity_at: %q", path, room.LastActivityAt)
		}
		if room.UnreadCount != 1 {
			t.Fatalf("%s: the agent message is not counted as unread (%+v)", path, room)
		}
	}
}
