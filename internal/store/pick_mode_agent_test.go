package store

import (
	"path/filepath"
	"testing"
)

// Migration 185 rebuilds role with foreign keys off. An agent references its role without a cascade, so a rebuild run with foreign keys
// on would fail the migration on the DROP (or, with a cascade, delete rows), and a rebuild that copied the table wrongly would change the
// agent's role. This test keeps an agent on its role through the migration: the agent row survives, its role_id still names the same
// worker role, the foreign keys are clean, and that role still takes a write of the widened mode.
//
// It would fail if the rebuild ran with foreign keys on (the DROP of role would error or cascade), if the INSERT ... SELECT lost or
// reordered rows, or if the renamed table lost its pick_mode widening (the final UPDATE would then be refused).
func TestMigration185KeepsAnAgentOnItsRole(t *testing.T) {
	db := databaseAtVersion(t, filepath.Join(t.TempDir(), "m185-agent.sqlite"), 184)
	defer db.Close()
	for i, statement := range []string{
		`INSERT INTO project(id,name,folder,created_at) VALUES ('p1','one','/tmp/m185-agent','2026-01-01T00:00:00Z')`,
		`INSERT INTO machine(id,name,key_hash,approved) VALUES ('m1','host','hash',1)`,
		`INSERT INTO room(id,project_id,kind,title,depth,created_by,created_at) VALUES ('r1','p1','task','work',1,'owner','2026-01-01T00:00:00Z')`,
		`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('c1','p1','m1','/tmp/m185-agent')`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at)
		 SELECT 'a1','bound','p1',id,'fake','test','test','fake','m1','c1','hash','owner','2026-01-01T00:00:00Z'
		 FROM role WHERE role_key='worker' AND project_id IS NULL`,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("seed %d: %v", i, err)
		}
	}
	var workerID string
	if err := db.QueryRow(`SELECT id FROM role WHERE role_key='worker' AND project_id IS NULL`).Scan(&workerID); err != nil {
		t.Fatal(err)
	}
	if err := migrateUpTo(t.Context(), db, 0); err != nil {
		t.Fatal(err)
	}
	var agents int
	var roleID string
	if err := db.QueryRow(`SELECT COUNT(*), COALESCE(MAX(role_id),'') FROM agent WHERE id='a1'`).Scan(&agents, &roleID); err != nil {
		t.Fatal(err)
	}
	if agents != 1 || roleID != workerID {
		t.Fatalf("agent a1 after migration 185: rows=%d role=%q, want 1 row on role %q", agents, roleID, workerID)
	}
	rows, err := db.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatal(err)
	}
	violations := 0
	for rows.Next() {
		violations++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	if violations != 0 {
		t.Fatalf("foreign key violations after migration 185: %d", violations)
	}
	var mode string
	if err := db.QueryRow(`SELECT spawn_pick_mode FROM role WHERE id=?`, roleID).Scan(&mode); err != nil || (mode != "in_turn" && mode != "randomly") {
		t.Fatalf("the agent's role must still read a valid pick mode: %q %v", mode, err)
	}
	if _, err := db.Exec(`UPDATE role SET spawn_pick_mode='priority' WHERE id=?`, roleID); err != nil {
		t.Fatalf("the agent's role must take the widened mode: %v", err)
	}
}
