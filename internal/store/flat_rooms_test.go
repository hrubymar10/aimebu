package store

import (
	"context"
	"path/filepath"
	"testing"
)

// Migration 161 makes the room hierarchy flat: every task room of a project with a home room becomes a direct child of that home room at
// depth 1, however deeply it was nested. Homes, private chats, lobby rooms and the rooms of a project with no home room are left alone.
func TestMigration161FlattensTaskRoomsUnderHome(t *testing.T) {
	db := databaseAtVersion(t, filepath.Join(t.TempDir(), "m161.sqlite"), 160)
	defer db.Close()
	ctx := context.Background()
	for i, statement := range []string{
		`INSERT INTO project(id,name,folder,created_at) VALUES ('p1','one','/tmp/m161a','2026-01-01T00:00:00Z'), ('p2','two','/tmp/m161b','2026-01-01T00:00:00Z')`,
		`INSERT INTO room(id,project_id,parent_id,kind,title,depth,created_by,created_at) VALUES
		 ('h1','p1',NULL,'home','one',0,'owner','2026-01-01T00:00:00Z'),
		 ('a','p1','h1','task','a',1,'owner','2026-01-01T00:00:01Z'),
		 ('b','p1','a','task','b',2,'owner','2026-01-01T00:00:02Z'),
		 ('c','p1','b','task','c',3,'owner','2026-01-01T00:00:03Z'),
		 ('d','p1','a','task','d',2,'owner','2026-01-01T00:00:04Z'),
		 ('root','p1',NULL,'task','unparented',0,'owner','2026-01-01T00:00:05Z'),
		 ('lob','p1','h1','lobby','lobby',1,'owner','2026-01-01T00:00:06Z'),
		 ('p2a','p2',NULL,'task','p2a',0,'owner','2026-01-01T00:00:07Z'),
		 ('p2b','p2','p2a','task','p2b',1,'owner','2026-01-01T00:00:08Z')`,
		`INSERT INTO project(id,name,folder,created_at) VALUES ('p3','three','/tmp/m161c','2026-01-01T00:00:00Z')`,
		`INSERT INTO room(id,project_id,parent_id,kind,title,depth,created_by,created_at,lifecycle,closed_at) VALUES
		 ('h3','p3',NULL,'home','three',0,'owner','2026-01-01T00:00:00Z','closed','2026-01-02T00:00:00Z'),
		 ('h3b','p3',NULL,'home','three again',0,'owner','2026-01-01T00:00:00Z','open',NULL),
		 ('t3','p3','h3b','task','t3',1,'owner','2026-01-01T00:00:01Z','open',NULL),
		 ('t3n','p3','t3','task','t3n',2,'owner','2026-01-01T00:00:02Z','closed','2026-01-02T00:00:00Z')`,
		`INSERT INTO room(id,project_id,parent_id,kind,dm_key,title,depth,created_by,created_at) VALUES ('dm1','p1',NULL,'dm','agents:x:y','dm',0,'owner','2026-01-01T00:00:09Z')`,
		`UPDATE room SET lifecycle='closed', closed_at='2026-01-02T00:00:00Z' WHERE id='d'`,
	} {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatalf("seed %d: %v", i, err)
		}
	}
	var sql161 string
	for _, m := range migrations {
		if m.version == 161 {
			sql161 = m.sql
		}
	}
	if sql161 == "" {
		t.Fatal("migration 161 not found")
	}
	// Applying it twice changes nothing the second time.
	for pass := 0; pass < 2; pass++ {
		if _, err := db.ExecContext(ctx, sql161); err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		rows, err := db.QueryContext(ctx, `SELECT id, COALESCE(parent_id,'-')||'/'||depth FROM room ORDER BY id`)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var id, value string
			if err := rows.Scan(&id, &value); err != nil {
				t.Fatal(err)
			}
			got[id] = value
		}
		rows.Close()
		want := map[string]string{
			"h1": "-/0", "a": "h1/1", "b": "h1/1", "c": "h1/1", "d": "h1/1", "root": "h1/1", // every task room of p1 is directly under home
			"lob": "h1/1", "dm1": "-/0", // lobby and dm untouched
			"p2a": "-/0", "p2b": "p2a/1", // a project without a home room keeps its hierarchy
			// A project with two home rows (no code path makes one) uses the earliest by (created_at, id), like CreateRoom; a closed home still parents.
			"h3": "-/0", "h3b": "-/0", "t3": "h3/1", "t3n": "h3/1",
		}
		for id, value := range want {
			if got[id] != value {
				t.Errorf("pass %d: room %s is %q, want %q", pass, id, got[id], value)
			}
		}
	}
}

// Whoever creates a task room, and whatever parent it names, the room is a direct child of the project's home room. A project without a home
// room (a legacy one) keeps the parent the caller names.
func TestCreateRoomAlwaysUnderHome(t *testing.T) {
	t.Parallel()
	s, project, task, _, _ := wakeFixture(t)
	ctx := context.Background()
	nested, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, ParentID: task.ID, Kind: "task", Title: "legacy child", CreatedBy: "owner"})
	if err != nil || nested.ParentID != task.ID {
		t.Fatalf("a project with no home room keeps the named parent: %+v err=%v", nested, err)
	}
	home, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "home", Title: project.Name, CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	for _, parent := range []string{"", home.ID, task.ID, nested.ID} {
		room, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, ParentID: parent, Kind: "task", Title: "child of " + parent, CreatedBy: "owner"})
		if err != nil {
			t.Fatal(err)
		}
		if room.ParentID != home.ID || room.Depth != 1 {
			t.Fatalf("named parent %q: room is under %q at depth %d, want home %q at depth 1", parent, room.ParentID, room.Depth, home.ID)
		}
	}
}

// Closing a task room no longer waits on, refuses over, or reaches a room that was merely created from it: such a room is its sibling under
// home, so a plain close (no cascade) succeeds, the closing sweep finishes it, and the other room stays open.
func TestCloseTaskRoomIgnoresRoomsCreatedFromIt(t *testing.T) {
	t.Parallel()
	s, project, task, _, _ := wakeFixture(t)
	ctx := context.Background()
	if _, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "home", Title: project.Name, CreatedBy: "owner"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES ('usr_flat','flat','hash','{}',?)`, timestamp()); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error { return tx.AddProjectOwner(project.ID, "usr_flat") }); err != nil {
		t.Fatal(err)
	}
	made, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, ParentID: task.ID, Kind: "task", Title: "made from it", CreatedBy: "usr_flat"})
	if err != nil {
		t.Fatal(err)
	}
	room, _, err := s.BeginRoomClose(ctx, task.ID, "usr_flat", 0, false)
	if err != nil {
		t.Fatalf("a plain close of a room another was created from: %v", err)
	}
	if room.Lifecycle != "closing" {
		t.Fatalf("room %+v is not closing", room)
	}
	if _, failures, err := s.AdvanceRoomClosures(ctx, 0); err != nil || len(failures) != 0 {
		t.Fatalf("closing sweep: %v %v", err, failures)
	}
	if closed, err := s.RoomByID(ctx, task.ID); err != nil || closed.Lifecycle != "closed" {
		t.Fatalf("the sweep did not finish the close: %+v %v", closed, err)
	}
	if other, err := s.RoomByID(ctx, made.ID); err != nil || other.Lifecycle != "open" {
		t.Fatalf("closing reached the room created from it: %+v %v", other, err)
	}
}
