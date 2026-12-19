package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func countRows(t *testing.T, s *Store, query string, args ...any) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestRemoveRoomRefusesWhatItShouldNotRemove(t *testing.T) {
	t.Parallel()
	s, project, task, _, _ := wakeFixture(t)
	ctx := context.Background()
	if err := s.RemoveRoom(ctx, task.ID); !errors.Is(err, ErrRoomNotClosed) {
		t.Fatalf("an open room must be archived first, got %v", err)
	}
	home, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "home", Title: "home", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE room SET lifecycle='closed' WHERE id=?`, home.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveRoom(ctx, home.ID); !errors.Is(err, ErrHomeRoom) {
		t.Fatalf("a home room is never removed, got %v", err)
	}
	if err := s.RemoveRoom(ctx, "room_missing"); err == nil {
		t.Fatal("a missing room must be an error")
	}
	// A live worktree keeps the room.
	if _, err := s.db.Exec(`UPDATE room SET lifecycle='closed' WHERE id=?`, task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO room_worktree(room_id,base_ref,branch_name,relative_path,state,created_at,updated_at) VALUES (?,'main','b','p','ready','t','t')`, task.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveRoom(ctx, task.ID); !errors.Is(err, ErrRoomNotRemovable) {
		t.Fatalf("a room with a live worktree must stay, got %v", err)
	}
	if countRows(t, s, `SELECT COUNT(*) FROM room WHERE id=?`, task.ID) != 1 {
		t.Fatal("a refused removal deleted the room")
	}
}

// Each machine's own worktree instance decides whether the room may go, not the room's global
// row alone: a second writer's live instance on a machine whose records were already removed
// keeps the room, while a failed instance that kept no path and a fully removed fleet do not.
func TestRemoveRoomRefusesWhenAnyMachineInstanceIsLive(t *testing.T) {
	t.Parallel()
	s, project, _, _, _ := wakeFixture(t)
	ctx := context.Background()
	if _, err := s.db.Exec(`INSERT INTO machine(id,name,key_hash,approved) VALUES ('mch_remote','remote','hash',1)`); err != nil {
		t.Fatal(err)
	}
	seedClosed := func(title string) string {
		t.Helper()
		room, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "task", Title: title, CreatedBy: "owner"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`UPDATE room SET lifecycle='closed' WHERE id=?`, room.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`INSERT INTO room_worktree(room_id,base_ref,branch_name,relative_path,state,created_at,updated_at)
			VALUES (?,'main','b','p','removed','t','t')`, room.ID); err != nil {
			t.Fatal(err)
		}
		return room.ID
	}
	seedInstance := func(roomID, machineID, state, path string) {
		t.Helper()
		if _, err := s.db.Exec(`INSERT INTO room_worktree_instance(room_id,machine_id,canonical_path,state,updated_at) VALUES (?,?,?,?,?)`,
			roomID, machineID, path, state, timestamp()); err != nil {
			t.Fatal(err)
		}
	}
	host := seedClosed("instance live on the host")
	seedInstance(host, "mch_wake", "removed", "/tmp/host-tree")
	seedInstance(host, "mch_remote", "ready", "/tmp/remote-tree")
	if err := s.RemoveRoom(ctx, host); !errors.Is(err, ErrRoomNotRemovable) {
		t.Fatalf("a ready remote instance must keep the room, got %v", err)
	}
	preserved := seedClosed("instance preserved on a remote")
	seedInstance(preserved, "mch_remote", "preserved", "/tmp/preserved-tree")
	if err := s.RemoveRoom(ctx, preserved); !errors.Is(err, ErrRoomNotRemovable) {
		t.Fatalf("a preserved remote instance must keep the room, got %v", err)
	}
	failed := seedClosed("instance failed with a kept path")
	seedInstance(failed, "mch_remote", "failed", "/tmp/failed-tree")
	if err := s.RemoveRoom(ctx, failed); !errors.Is(err, ErrRoomNotRemovable) {
		t.Fatalf("a failed instance that kept its path must keep the room, got %v", err)
	}
	emptyPath := seedClosed("instance failed without a path")
	seedInstance(emptyPath, "mch_remote", "failed", "")
	if err := s.RemoveRoom(ctx, emptyPath); err != nil {
		t.Fatalf("a failed instance without a path must not block the removal: %v", err)
	}
	allRemoved := seedClosed("every instance removed")
	seedInstance(allRemoved, "mch_wake", "removed", "/tmp/host-tree")
	seedInstance(allRemoved, "mch_remote", "removed", "/tmp/remote-tree")
	if err := s.RemoveRoom(ctx, allRemoved); err != nil {
		t.Fatalf("a fully removed fleet must not block the removal: %v", err)
	}
}

func TestRemoveRoomDeletesItsContentAndKeepsReferencesElsewhere(t *testing.T) {
	t.Parallel()
	s, project, task, one, _ := wakeFixture(t)
	ctx := context.Background()
	other, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "task", Title: "other", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	post := func(roomID, body string) Message {
		m, err := s.InsertMessage(ctx, Message{RoomID: roomID, AuthorKind: "user", AuthorID: "owner", Body: body})
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	first := post(task.ID, "first")
	reply, err := s.InsertMessage(ctx, Message{RoomID: task.ID, AuthorKind: "user", AuthorID: "owner", Body: "reply", ReplyTo: first.ID})
	if err != nil {
		t.Fatal(err)
	}
	keep := post(other.ID, "stays")
	file := filepath.Join(t.TempDir(), "blob.png")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO reaction(message_id,member_kind,member_id,emoji,created_at) VALUES (?,'user','owner','👍','t')`, []any{first.ID}},
		{`INSERT INTO attachment(id,project_id,room_id,message_id,sha256,mime,size,path,created_by,created_at) VALUES ('att_rm',?,?,?,'h','image/png',1,?,'owner','t')`, []any{project.ID, task.ID, first.ID, file}},
		{`INSERT INTO project_memory(id,project_id,body,author_kind,author_id,created_at,updated_at,source_message_id) VALUES ('mem_rm',?,'a fact','user','owner','t','t',?)`, []any{project.ID, first.ID}},
		{`INSERT INTO task_note(id,room_id,body,rev,author_kind,author_id,created_at,updated_at) VALUES ('tn_rm',?,'note',1,'user','owner','t','t')`, []any{task.ID}},
	} {
		if _, err := s.db.Exec(statement.sql, statement.args...); err != nil {
			t.Fatalf("seed %q: %v", statement.sql, err)
		}
	}
	if _, err := s.db.Exec(`UPDATE room SET lifecycle='closed' WHERE id=?`, task.ID); err != nil {
		t.Fatal(err)
	}
	events := countRows(t, s, `SELECT COUNT(*) FROM event WHERE room_id=?`, task.ID)
	if events == 0 {
		t.Log("no events recorded for the room in this fixture")
	}

	if countRows(t, s, `SELECT COUNT(*) FROM note WHERE room_id=?`, task.ID) == 0 {
		t.Fatal("the fixture should have queued notes for the agent")
	}
	if err := s.RemoveRoom(ctx, task.ID); err != nil {
		t.Fatalf("remove: %v", err)
	}
	for _, check := range []struct {
		name, query string
		args        []any
		want        int
	}{
		{"the room", `SELECT COUNT(*) FROM room WHERE id=?`, []any{task.ID}, 0},
		{"its messages", `SELECT COUNT(*) FROM message WHERE id IN (?,?)`, []any{first.ID, reply.ID}, 0},
		{"its reactions", `SELECT COUNT(*) FROM reaction WHERE message_id=?`, []any{first.ID}, 0},
		{"its attachment row", `SELECT COUNT(*) FROM attachment WHERE id='att_rm'`, nil, 0},
		{"its task notes", `SELECT COUNT(*) FROM task_note WHERE room_id=?`, []any{task.ID}, 0},
		{"its queued notes", `SELECT COUNT(*) FROM note WHERE room_id=?`, []any{task.ID}, 0},
		{"its members", `SELECT COUNT(*) FROM room_member WHERE room_id=?`, []any{task.ID}, 0},
		{"events still naming the room", `SELECT COUNT(*) FROM event WHERE room_id=?`, []any{task.ID}, 0},
		{"the other room", `SELECT COUNT(*) FROM room WHERE id=?`, []any{other.ID}, 1},
		{"the other room's message", `SELECT COUNT(*) FROM message WHERE id=?`, []any{keep.ID}, 1},
		{"the memory record", `SELECT COUNT(*) FROM project_memory WHERE id='mem_rm'`, nil, 1},
		{"the memory record's dangling source", `SELECT COUNT(*) FROM project_memory WHERE id='mem_rm' AND source_message_id IS NULL`, nil, 1},
		{"the agent", `SELECT COUNT(*) FROM agent WHERE id=?`, []any{one.ID}, 1},
	} {
		if got := countRows(t, s, check.query, check.args...); got != check.want {
			t.Errorf("%s: %d rows, want %d", check.name, got, check.want)
		}
	}
	if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the attachment file must be removed, stat err = %v", err)
	}
	var violations int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM pragma_foreign_key_check`).Scan(&violations); err != nil || violations != 0 {
		t.Errorf("foreign key violations after removal: %d %v", violations, err)
	}
}

func TestRemovePrivateChatUsesRoomDeletionPath(t *testing.T) {
	s, project, _, agent, _ := wakeFixture(t)
	ctx := t.Context()
	if _, err := s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES ('usr_chat','chat','hash','{}','now')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,'usr_chat','viewer')`, project.ID); err != nil {
		t.Fatal(err)
	}
	room, err := s.OpenDM(ctx, "usr_chat", agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	message, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "user", AuthorID: "usr_chat", Body: "private"})
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "dm.png")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, query := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO attachment(id,project_id,room_id,message_id,sha256,mime,size,path,created_by,created_at) VALUES ('att_dm',?,?,?,'h','image/png',1,?,'usr_chat','t')`, []any{project.ID, room.ID, message.ID, file}},
		{`INSERT INTO project_memory(id,project_id,body,author_kind,author_id,created_at,updated_at,source_message_id) VALUES ('mem_dm',?,'fact','user','usr_chat','t','t',?)`, []any{project.ID, message.ID}},
		{`INSERT INTO inbox_item(id,project_id,room_id,message_id,agent_id,requester_kind,requester_id,kind,created_at) VALUES ('inb_dm',?,?,?,?,'agent',?,'question','t')`, []any{project.ID, room.ID, message.ID, agent.ID, agent.ID}},
		{`INSERT OR REPLACE INTO room_read_cursor(user_id,room_id,last_read_seq) VALUES ('usr_chat',?,?)`, []any{room.ID, message.Seq}},
	} {
		if _, err := s.db.Exec(query.sql, query.args...); err != nil {
			t.Fatal(err)
		}
	}
	if countRows(t, s, `SELECT COUNT(*) FROM note WHERE room_id=?`, room.ID) == 0 {
		t.Fatal("expected a queued note")
	}
	if countRows(t, s, `SELECT COUNT(*) FROM inbox_item WHERE room_id=?`, room.ID) == 0 || countRows(t, s, `SELECT COUNT(*) FROM room_read_cursor WHERE room_id=?`, room.ID) == 0 {
		t.Fatal("expected an inbox item and a read cursor")
	}
	if _, err := s.db.Exec(`UPDATE room SET lifecycle='closed' WHERE id=?`, room.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveRoom(ctx, room.ID); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{`SELECT COUNT(*) FROM room WHERE id=?`, `SELECT COUNT(*) FROM message WHERE room_id=?`, `SELECT COUNT(*) FROM note WHERE room_id=?`, `SELECT COUNT(*) FROM attachment WHERE room_id=?`, `SELECT COUNT(*) FROM room_member WHERE room_id=?`, `SELECT COUNT(*) FROM room_read_cursor WHERE room_id=?`, `SELECT COUNT(*) FROM inbox_item WHERE room_id=?`} {
		if got := countRows(t, s, query, room.ID); got != 0 {
			t.Errorf("%s: %d", query, got)
		}
	}
	if got := countRows(t, s, `SELECT COUNT(*) FROM project_memory WHERE id='mem_dm' AND source_message_id IS NULL`); got != 1 {
		t.Errorf("memory reference: %d", got)
	}
	if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("attachment remains: %v", err)
	}
	fresh, err := s.OpenDM(ctx, "usr_chat", agent.ID)
	if err != nil || fresh.ID == room.ID || fresh.MessageCount != 0 {
		t.Fatalf("fresh chat: %+v %v", fresh, err)
	}
}

func TestPrivateChatRemovalRequiresCurrentProjectMembership(t *testing.T) {
	t.Parallel()
	s, project, _, agent, _ := wakeFixture(t)
	ctx := context.Background()
	if _, err := s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at,admin) VALUES ('usr_dm_member','dm_member','hash','{}','b',0),('usr_dm_admin','dm_admin','hash','{}','c',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,'usr_dm_member','viewer')`, project.ID); err != nil {
		t.Fatal(err)
	}
	room, err := s.OpenDM(ctx, "usr_dm_member", agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	check := func(user string, want bool) {
		t.Helper()
		got, err := s.DMRemovalAllowed(ctx, room.ID, user)
		if err != nil || got != want {
			t.Fatalf("removal by %s = %t, %v; want %t", user, got, err, want)
		}
	}
	check("usr_dm_member", true)
	check("usr_dm_admin", false)
	if _, err := s.db.Exec(`DELETE FROM membership WHERE project_id=? AND user_id='usr_dm_member'`, project.ID); err != nil {
		t.Fatal(err)
	}
	check("usr_dm_member", false)
	if _, err := s.db.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,'usr_dm_admin','viewer')`, project.ID); err != nil {
		t.Fatal(err)
	}
	check("usr_dm_admin", true)
}

func TestRemovePrivateAndRestrictedRoomsDeletesTheirEvents(t *testing.T) {
	t.Parallel()
	s, project, _, agent, _ := wakeFixture(t)
	ctx := context.Background()
	if _, err := s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES ('usr_event_dm','event_dm','hash','{}','now')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,'usr_event_dm','viewer')`, project.ID); err != nil {
		t.Fatal(err)
	}
	dm, err := s.OpenDM(ctx, "usr_event_dm", agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	restricted, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "task", Title: "restricted", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE room SET restricted=1 WHERE id=?`, restricted.ID); err != nil {
		t.Fatal(err)
	}
	for _, room := range []Room{dm, restricted} {
		rows, err := s.db.Query(`SELECT id FROM event WHERE room_id=?`, room.ID)
		if err != nil {
			t.Fatal(err)
		}
		var eventIDs []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			eventIDs = append(eventIDs, id)
		}
		if err := rows.Close(); err != nil {
			t.Fatal(err)
		}
		if len(eventIDs) == 0 {
			t.Fatalf("no event to test removal for %s", room.ID)
		}
		if _, err := s.db.Exec(`UPDATE room SET lifecycle='closed' WHERE id=?`, room.ID); err != nil {
			t.Fatal(err)
		}
		if err := s.RemoveRoom(ctx, room.ID); err != nil {
			t.Fatal(err)
		}
		for _, id := range eventIDs {
			if count := countRows(t, s, `SELECT COUNT(*) FROM event WHERE id=?`, id); count != 0 {
				t.Fatalf("removed room event %s remains", id)
			}
		}
	}
}

func TestRemoveRoomSucceedsEvenIfAnAttachmentFileCannotBeRemoved(t *testing.T) {
	t.Parallel()
	s, project, task, _, _ := wakeFixture(t)
	ctx := context.Background()
	msg, err := s.InsertMessage(ctx, Message{RoomID: task.ID, AuthorKind: "user", AuthorID: "owner", Body: "with a file"})
	if err != nil {
		t.Fatal(err)
	}
	// A non-empty directory cannot be removed with os.Remove: stands in for a file that is stuck.
	stuck := t.TempDir()
	if err := os.WriteFile(filepath.Join(stuck, "keep"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO attachment(id,project_id,room_id,message_id,sha256,mime,size,path,created_by,created_at) VALUES ('att_stuck',?,?,?,'h','image/png',1,?,'owner','t')`, project.ID, task.ID, msg.ID, stuck); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE room SET lifecycle='closed' WHERE id=?`, task.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveRoom(ctx, task.ID); err != nil {
		t.Fatalf("the room is gone, so a leftover file must not fail the removal: %v", err)
	}
	if countRows(t, s, `SELECT COUNT(*) FROM room WHERE id=?`, task.ID) != 0 {
		t.Fatal("the room should be removed")
	}
}
