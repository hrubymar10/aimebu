package store

import (
	"context"
	"path/filepath"
	"testing"
)

// Migration 189 adds the completion time to switch_handoff, nullable (a handoff that finished before the column has no time, and the
// store reads that as past the window), and replaying it over a database that already has the column changes nothing.
func TestMigrationAddsSwitchHandoffCompletedAt(t *testing.T) {
	ctx := context.Background()
	db := databaseAtVersion(t, filepath.Join(t.TempDir(), "switch-completed.sqlite"), 188)
	defer db.Close()
	present := func() (int, error) {
		var count int
		err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('switch_handoff') WHERE name='completed_at'`).Scan(&count)
		return count, err
	}
	if count, err := present(); err != nil || count != 0 {
		t.Fatalf("completed_at before migration 189: %d %v", count, err)
	}
	if err := migrateUpTo(ctx, db, 0); err != nil {
		t.Fatal(err)
	}
	if count, err := present(); err != nil || count != 1 {
		t.Fatalf("completed_at after migration 189: %d %v", count, err)
	}
	var notNull int
	if err := db.QueryRowContext(ctx, `SELECT "notnull" FROM pragma_table_info('switch_handoff') WHERE name='completed_at'`).Scan(&notNull); err != nil || notNull != 0 {
		t.Fatalf("completed_at is nullable: %d %v", notNull, err)
	}
	// A replayed 189 meets the column an earlier run added: the migration step skips it and nothing changes.
	if _, err := db.ExecContext(ctx, `DELETE FROM schema_version WHERE version=189`); err != nil {
		t.Fatal(err)
	}
	if err := migrateUpTo(ctx, db, 0); err != nil {
		t.Fatalf("a replayed migration 189: %v", err)
	}
	var version int
	if err := db.QueryRowContext(ctx, `SELECT MAX(version) FROM schema_version`).Scan(&version); err != nil || version != LatestSchemaVersion() {
		t.Fatalf("schema version %d (latest %d): %v", version, LatestSchemaVersion(), err)
	}
}
