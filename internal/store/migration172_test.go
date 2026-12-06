package store

import (
	"context"
	"path/filepath"
	"testing"
)

// Migration 172 adds the agent key binding columns (key_machine_id,
// key_generation). Existing keys get no recorded binding: both columns stay
// NULL, which is the legacy state that keeps a running agent's key working
// across the upgrade until its next issuance or generation change replaces it.
// The migration must not guess a binding for an existing hash: a generation can
// change without a key write, so backfilling the current generation could bless
// a previous-generation key.
func TestMigration172LeavesExistingKeysLegacy(t *testing.T) {
	db := databaseAtVersion(t, filepath.Join(t.TempDir(), "m172.sqlite"), 170)
	defer db.Close()
	for i, statement := range []string{
		`INSERT INTO project(id,name,folder,created_at) VALUES ('p1','one','/tmp/m172','2026-01-01T00:00:00Z')`,
		`INSERT INTO machine(id,name,key_hash,approved) VALUES ('m1','host','hash',1)`,
		`INSERT INTO room(id,project_id,kind,title,depth,created_by,created_at) VALUES ('r1','p1','task','work',1,'owner','2026-01-01T00:00:00Z')`,
		`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('c1','p1','m1','/tmp/m172')`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at)
		 SELECT 'a1','bound','p1',id,'fake','test','test','fake','m1','c1','hash','owner','2026-01-01T00:00:00Z' FROM role WHERE role_key='worker' LIMIT 1`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at)
		 SELECT 'a2','nokey','p1',id,'fake','test','test','fake','m1','c1','','owner','2026-01-01T00:00:00Z' FROM role WHERE role_key='worker' LIMIT 1`,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("seed %d: %v", i, err)
		}
	}
	var has172 bool
	for _, m := range migrations {
		if m.version == 172 {
			has172 = true
		}
	}
	if !has172 {
		t.Fatal("migration 172 not found")
	}
	// Migration 172's columns are added by ensureAgentKeyBindingColumns
	// (idempotent, so migration replays in tests work); run it the way
	// migrateUpTo does, inside a transaction.
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := ensureAgentKeyBindingColumns(context.Background(), tx); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	// A replay (the column already present) must not fail.
	tx, err = db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := ensureAgentKeyBindingColumns(context.Background(), tx); err != nil {
		tx.Rollback()
		t.Fatalf("migration 172 replay failed: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var boundMachine, boundGeneration, noKeyMachine, noKeyGeneration []byte
	if err := db.QueryRowContext(context.Background(), `SELECT key_machine_id,key_generation FROM agent WHERE id='a1'`).Scan(&boundMachine, &boundGeneration); err != nil {
		t.Fatal(err)
	}
	if boundMachine != nil || boundGeneration != nil {
		t.Fatalf("migration 172 recorded a binding for an existing key: machine=%v generation=%v", boundMachine, boundGeneration)
	}
	if err := db.QueryRowContext(context.Background(), `SELECT key_machine_id,key_generation FROM agent WHERE id='a2'`).Scan(&noKeyMachine, &noKeyGeneration); err != nil {
		t.Fatal(err)
	}
	if noKeyMachine != nil || noKeyGeneration != nil {
		t.Fatalf("migration 172 recorded a binding without a key: machine=%v generation=%v", noKeyMachine, noKeyGeneration)
	}
	// The legacy state must keep resolving: the toolbox identity lookup accepts
	// a key with no recorded binding until its next issuance or generation
	// change replaces it. The predicate here is the lookup's WHERE clause.
	var resolves int
	if err := db.QueryRowContext(context.Background(), `SELECT EXISTS(SELECT 1 FROM agent a
		WHERE a.key_hash='hash' AND a.revoked_at IS NULL
		AND (a.key_machine_id IS NULL OR (a.key_machine_id=a.machine_id AND a.key_generation=a.generation)))`).Scan(&resolves); err != nil {
		t.Fatal(err)
	}
	if resolves != 1 {
		t.Fatal("a legacy key stopped resolving after the migration")
	}
}
