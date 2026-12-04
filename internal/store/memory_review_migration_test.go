package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

func TestMigration169PreservesEveryTableAndBackfillsApprovedMemory(t *testing.T) {
	db := databaseAtVersion(t, filepath.Join(t.TempDir(), "memory-review.sqlite"), 168)
	defer db.Close()
	for _, statement := range []string{
		`INSERT INTO project(id,name,folder,created_at) VALUES ('p169','review','/tmp/review','2026-01-01T00:00:00Z')`,
		`INSERT INTO project_memory(id,project_id,body,rev,author_kind,author_id,created_at,updated_at) VALUES ('project_note','p169','accepted project',1,'user','owner','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`,
		`INSERT INTO global_memory(id,scope,scope_key,body,rev,author_kind,author_id,active,created_at,updated_at) VALUES ('accepted_profile','user_profile','owner','accepted profile',1,'user','owner',1,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z'),('inactive_profile','user_profile','owner','not active',1,'user','owner',0,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	before := reportMigrationTableCounts(t, db)
	if err := migrateUpTo(context.Background(), db, 169); err != nil {
		t.Fatal(err)
	}
	after := reportMigrationTableCounts(t, db)
	newVersions := 0
	for _, migration := range migrations {
		if migration.version == 169 {
			newVersions++
		}
	}
	for name, count := range before {
		want := count
		if name == "schema_version" {
			want += newVersions
		}
		if after[name] != want {
			t.Errorf("%s rows changed: %d → %d, want %d", name, count, after[name], want)
		}
	}
	for name := range after {
		if _, ok := before[name]; !ok {
			t.Errorf("new table %s", name)
		}
	}
	for _, row := range []struct{ table, id, approved string }{
		{"global_memory", "accepted_profile", "accepted profile"},
	} {
		var got sql.NullString
		if err := db.QueryRow(`SELECT approved_body FROM `+row.table+` WHERE id=?`, row.id).Scan(&got); err != nil || !got.Valid || got.String != row.approved {
			t.Errorf("%s %s approved body = %v, %v", row.table, row.id, got, err)
		}
	}
	var inactive sql.NullString
	if err := db.QueryRow(`SELECT approved_body FROM global_memory WHERE id='inactive_profile'`).Scan(&inactive); err != nil || inactive.Valid {
		t.Errorf("inactive profile has approved text: %v, %v", inactive, err)
	}
	var projectReviewColumns int
	if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('project_memory') WHERE name IN ('approved_body','pending_action','proposal_room_id')`).Scan(&projectReviewColumns); err != nil || projectReviewColumns != 0 {
		t.Errorf("project facts gained review columns: %d, %v", projectReviewColumns, err)
	}
}
