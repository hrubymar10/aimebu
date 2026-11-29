package store

import (
	"context"
	"path/filepath"
	"testing"
)

// Migration 159 rebuilds scope_control_failure to widen its action CHECK. The
// rebuild must carry the existing rows over: pause and stop failures are live
// retry state, and the new CHECK must accept the 'resume' skip rows after it.
func TestMigration159CarriesTheScopeFailureRows(t *testing.T) {
	db := databaseAtVersion(t, filepath.Join(t.TempDir(), "m159.sqlite"), 158)
	defer db.Close()
	// Seed the pre-159 table the way migrations up to 158 left it (the old CHECK) with a pause and a stop failure row.
	if _, err := db.Exec(`DROP TABLE scope_control_failure`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE scope_control_failure (
  scope_kind TEXT NOT NULL CHECK (scope_kind IN ('room','project')),
  scope_id TEXT NOT NULL,
  agent_id TEXT NOT NULL REFERENCES agent(id),
  action TEXT NOT NULL CHECK (action IN ('pause','stop')),
  error TEXT NOT NULL,
  attempted_at TEXT NOT NULL,
  PRIMARY KEY (scope_kind,scope_id,agent_id)
)`); err != nil {
		t.Fatal(err)
	}
	for i, statement := range []string{
		`INSERT INTO project(id,name,folder,created_at) VALUES ('p1','one','/tmp/m159','2026-01-01T00:00:00Z')`,
		`INSERT INTO machine(id,name,key_hash,approved) VALUES ('m1','host','hash',1)`,
		`INSERT INTO room(id,project_id,kind,title,depth,created_by,created_at) VALUES ('r1','p1','task','work',1,'owner','2026-01-01T00:00:00Z')`,
		`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('c1','p1','m1','/tmp/m159')`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at)
		 SELECT 'a1','first','p1',id,'fake','test','test','fake','m1','c1','hash','owner','2026-01-01T00:00:00Z' FROM role WHERE role_key='worker' LIMIT 1`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at)
		 SELECT 'a2','second','p1',id,'fake','test','test','fake','m1','c1','hash','owner','2026-01-01T00:00:00Z' FROM role WHERE role_key='worker' LIMIT 1`,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("seed %d: %v", i, err)
		}
	}
	var agentID, agentID2, roomID string
	if err := db.QueryRowContext(context.Background(), `SELECT id FROM agent WHERE slug='first'`).Scan(&agentID); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(context.Background(), `SELECT id FROM agent WHERE slug='second'`).Scan(&agentID2); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(context.Background(), `SELECT id FROM room WHERE kind='task' LIMIT 1`).Scan(&roomID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO scope_control_failure(scope_kind,scope_id,agent_id,action,error,attempted_at) VALUES
		('room',?,?,'pause','pause refused','2026-01-01T00:00:00Z'),
		('room',?,?,'stop','stop refused','2026-01-01T00:00:01Z')`, roomID, agentID, roomID, agentID2); err != nil {
		t.Fatal(err)
	}
	var sql159 string
	for _, m := range migrations {
		if m.version == 159 {
			sql159 = m.sql
		}
	}
	if sql159 == "" {
		t.Fatal("migration 159 not found")
	}
	if _, err := db.Exec(sql159); err != nil {
		t.Fatal(err)
	}
	var pause, stop, resume int
	if err := db.QueryRowContext(context.Background(), `SELECT
		EXISTS(SELECT 1 FROM scope_control_failure WHERE action='pause'),
		EXISTS(SELECT 1 FROM scope_control_failure WHERE action='stop'),
		COALESCE((SELECT 1 FROM scope_control_failure WHERE action='pause' AND error='pause refused'),0)`).Scan(&pause, &stop, &resume); err != nil {
		t.Fatal(err)
	}
	if pause != 1 || stop != 1 {
		t.Fatalf("migration 159 lost the failure rows: pause=%d stop=%d", pause, stop)
	}
	// The widened CHECK accepts the 'resume' skip rows: replace the stop row of one agent with one.
	if _, err := db.Exec(`DELETE FROM scope_control_failure WHERE agent_id IN (SELECT id FROM agent WHERE slug='second')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO scope_control_failure(scope_kind,scope_id,agent_id,action,error,attempted_at)
		SELECT 'room',?,id,'resume','not runnable','2026-01-01T00:00:02Z' FROM agent WHERE slug='second'`, roomID); err != nil {
		t.Fatalf("the widened CHECK refuses a resume row: %v", err)
	}
}

// Migrations 158 (drop the stored Codex warm opt-in) and 159 (widen the scope_control_failure action CHECK) landed from separate branches. On
// an existing database at 157 holding a scope_control_failure row and a Codex warm setting, applying 158 then 159, and replaying both on top
// of each other, must keep the row and the unrelated warm window, and must leave the opt-in gone.
func TestMigrations158And159ReplayOnAnExistingDatabase(t *testing.T) {
	db := databaseAtVersion(t, filepath.Join(t.TempDir(), "m158-159.sqlite"), 157)
	defer db.Close()
	ctx := context.Background()
	for i, statement := range []string{
		`DROP TABLE scope_control_failure`,
		`CREATE TABLE scope_control_failure (
  scope_kind TEXT NOT NULL CHECK (scope_kind IN ('room','project')),
  scope_id TEXT NOT NULL,
  agent_id TEXT NOT NULL REFERENCES agent(id),
  action TEXT NOT NULL CHECK (action IN ('pause','stop')),
  error TEXT NOT NULL,
  attempted_at TEXT NOT NULL,
  PRIMARY KEY (scope_kind,scope_id,agent_id)
)`,
		`INSERT INTO project(id,name,folder,created_at) VALUES ('p1','one','/tmp/m158-159','2026-01-01T00:00:00Z')`,
		`INSERT INTO machine(id,name,key_hash,approved) VALUES ('m1','host','hash',1)`,
		`INSERT INTO room(id,project_id,kind,title,depth,created_by,created_at) VALUES ('r1','p1','task','work',1,'owner','2026-01-01T00:00:00Z')`,
		`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('c1','p1','m1','/tmp/m158-159')`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at)
		 SELECT 'a1','first','p1',id,'fake','test','test','fake','m1','c1','hash','owner','2026-01-01T00:00:00Z' FROM role WHERE role_key='worker' LIMIT 1`,
		`INSERT INTO scope_control_failure(scope_kind,scope_id,agent_id,action,error,attempted_at) VALUES ('room','r1','a1','pause','pause refused','2026-01-01T00:00:00Z')`,
		`INSERT OR REPLACE INTO global_setting(key,value,updated_at) VALUES ('codex_warm_enabled','1','2026-01-01T00:00:00Z'), ('agents_warm_idle_seconds','600','2026-01-01T00:00:00Z')`,
	} {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatalf("seed %d: %v", i, err)
		}
	}
	var sql158, sql159 string
	for _, m := range migrations {
		switch m.version {
		case 158:
			sql158 = m.sql
		case 159:
			sql159 = m.sql
		}
	}
	if sql158 == "" || sql159 == "" {
		t.Fatalf("migrations missing: 158 %t, 159 %t", sql158 != "", sql159 != "")
	}
	for round := 0; round < 2; round++ {
		for _, sql := range []string{sql158, sql159} {
			if _, err := db.ExecContext(ctx, sql); err != nil {
				t.Fatalf("round %d: %v", round, err)
			}
		}
		var errText string
		if err := db.QueryRowContext(ctx, `SELECT error FROM scope_control_failure WHERE scope_kind='room' AND scope_id='r1' AND agent_id='a1' AND action='pause'`).Scan(&errText); err != nil || errText != "pause refused" {
			t.Fatalf("round %d: the scope_control_failure row did not survive: %q %v", round, errText, err)
		}
		var optIn, window int
		if err := db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM global_setting WHERE key='codex_warm_enabled'),
			(SELECT count(*) FROM global_setting WHERE key='agents_warm_idle_seconds' AND value='600')`).Scan(&optIn, &window); err != nil {
			t.Fatal(err)
		}
		if optIn != 0 || window != 1 {
			t.Fatalf("round %d: opt-in rows %d (want 0), warm window rows %d (want 1)", round, optIn, window)
		}
		if _, err := db.ExecContext(ctx, `INSERT OR REPLACE INTO scope_control_failure(scope_kind,scope_id,agent_id,action,error,attempted_at) VALUES ('room','r1','a1','resume','skipped','2026-01-01T00:00:02Z')`); err != nil {
			t.Fatalf("round %d: the widened CHECK refuses a resume row: %v", round, err)
		}
		if _, err := db.ExecContext(ctx, `UPDATE scope_control_failure SET action='pause', error='pause refused' WHERE agent_id='a1'`); err != nil {
			t.Fatal(err)
		}
	}
}
