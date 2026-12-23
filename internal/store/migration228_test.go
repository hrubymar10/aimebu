package store

import (
	"context"
	"path/filepath"
	"testing"
)

// Migration 228 adds command_job.inferred and command_job.note_message_id. Existing rows get the flag only where the server had recorded
// the end on its own inference and the error text still says which one: the never-started `failed` and the cancelled-before-start
// `cancelled` ends. Older `lost` rows cannot be told apart from machine-reported ones, so they stay inferred=0 and final — a late
// command_ended for one of them changes nothing, exactly as before the migration.
func TestMigration228MarksOnlyTheInferableEnds(t *testing.T) {
	db := databaseAtVersion(t, filepath.Join(t.TempDir(), "m228.sqlite"), 224)
	defer db.Close()
	for i, statement := range []string{
		`INSERT INTO project(id,name,folder,created_at) VALUES ('p1','one','/tmp/m228','2026-01-01T00:00:00Z')`,
		`INSERT INTO machine(id,name,key_hash,approved) VALUES ('m1','host','hash',1)`,
		`INSERT INTO room(id,project_id,kind,title,depth,created_by,created_at) VALUES ('r1','p1','task','work',1,'owner','2026-01-01T00:00:00Z')`,
		`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('c1','p1','m1','/tmp/m228')`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at)
		 SELECT 'a1','runner','p1',id,'fake','test','test','fake','m1','c1','hash','owner','2026-01-01T00:00:00Z' FROM role WHERE role_key='worker' LIMIT 1`,
		`INSERT INTO command_job(id,agent_id,generation,machine_id,project_id,room_id,cmd,cwd,timeout_seconds,state,error,created_at)
		 VALUES ('j_never','a1',0,'m1','p1','r1','true','.',60,'failed','the machine never started this command','2026-01-01T00:00:00Z')`,
		`INSERT INTO command_job(id,agent_id,generation,machine_id,project_id,room_id,cmd,cwd,timeout_seconds,state,error,created_at)
		 VALUES ('j_before','a1',0,'m1','p1','r1','true','.',60,'cancelled','cancelled before the machine confirmed its start','2026-01-01T00:00:00Z')`,
		`INSERT INTO command_job(id,agent_id,generation,machine_id,project_id,room_id,cmd,cwd,timeout_seconds,state,exit_code,error,created_at)
		 VALUES ('j_lost','a1',0,'m1','p1','r1','true','.',60,'lost',NULL,'the machine''s supervisor no longer knows this command, so its end will never be reported','2026-01-01T00:00:00Z')`,
		`INSERT INTO command_job(id,agent_id,generation,machine_id,project_id,room_id,cmd,cwd,timeout_seconds,state,exit_code,created_at)
		 VALUES ('j_done','a1',0,'m1','p1','r1','true','.',60,'done',0,'2026-01-01T00:00:00Z')`,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("seed %d: %v", i, err)
		}
	}
	var has228 bool
	for _, m := range migrations {
		if m.version == 228 {
			has228 = true
		}
	}
	if !has228 {
		t.Fatal("migration 228 not found")
	}
	// Migration 228's columns are added by ensureCommandInferredColumns
	// (idempotent, so migration replays in tests work); run it the way
	// migrateUpTo does, inside a transaction.
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := ensureCommandInferredColumns(context.Background(), tx); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	// A replay (the columns already present) must not fail.
	tx, err = db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := ensureCommandInferredColumns(context.Background(), tx); err != nil {
		tx.Rollback()
		t.Fatalf("migration 228 replay failed: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id   string
		want int
	}{
		{"j_never", 1}, {"j_before", 1}, {"j_lost", 0}, {"j_done", 0},
	} {
		var got int
		if err := db.QueryRowContext(context.Background(), `SELECT inferred FROM command_job WHERE id=?`, tc.id).Scan(&got); err != nil {
			t.Fatalf("%s: %v", tc.id, err)
		}
		if got != tc.want {
			t.Fatalf("%s: inferred=%d, want %d", tc.id, got, tc.want)
		}
	}
	var notes int
	if err := db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM command_job WHERE note_message_id IS NOT NULL`).Scan(&notes); err != nil {
		t.Fatal(err)
	}
	if notes != 0 {
		t.Fatalf("the migration must not invent completion notes: %d rows carry one", notes)
	}
}
