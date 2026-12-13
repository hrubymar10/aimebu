package store

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/worktree"
)

// The project setting keeps the reclaimable build directory names: the default when the project has never set it, and the saved list
// round-tripped through GetProjectRecoverySettings and ProjectReclaimableBuildDirs. An invalid name is refused.
func TestReclaimableBuildDirsSetting(t *testing.T) {
	s, project, _, _, _ := wakeFixture(t)
	ctx := context.Background()
	const owner = "usr_reclaimowner"
	if _, err := s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES (?,'reclaim-owner','hash','{}','now')`, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,?,'owner')`, project.ID, owner); err != nil {
		t.Fatal(err)
	}
	defaults, err := s.ProjectReclaimableBuildDirs(ctx, project.ID)
	if err != nil || !slices.Equal(defaults, worktree.DefaultReclaimableBuildDirs) {
		t.Fatalf("default list=%v err=%v", defaults, err)
	}
	set := func(text string) error {
		_, err := s.SetProjectRecoverySettings(ctx, project.ID, owner, ProjectSettingsUpdate{ReclaimableBuildDirs: &text})
		return err
	}
	if err := set("out, cache"); err != nil {
		t.Fatalf("valid list refused: %v", err)
	}
	settings, err := s.GetProjectRecoverySettings(ctx, project.ID, owner)
	if err != nil || settings.ReclaimableBuildDirs != "out, cache" {
		t.Fatalf("round trip: %q %v", settings.ReclaimableBuildDirs, err)
	}
	if dirs, err := s.ProjectReclaimableBuildDirs(ctx, project.ID); err != nil || !slices.Equal(dirs, []string{"out", "cache"}) {
		t.Fatalf("saved list=%v err=%v", dirs, err)
	}
	for _, bad := range []string{"a/b", `a\b`, ".", ".."} {
		if err := set(bad); !errors.Is(err, ErrInvalidTransition) {
			t.Errorf("SetProjectRecoverySettings(%q) answered %v, want ErrInvalidTransition", bad, err)
		}
	}
	// Clearing the list is valid and means every ignored file keeps a worktree.
	if err := set(""); err != nil {
		t.Fatalf("clearing refused: %v", err)
	}
	if dirs, err := s.ProjectReclaimableBuildDirs(ctx, project.ID); err != nil || len(dirs) != 0 {
		t.Fatalf("cleared list=%v err=%v", dirs, err)
	}
}

// Migration 188 adds the column with the default list for every project that already had a settings row, so behaviour after the upgrade
// reclaims the same build output the code defaults to.
func TestMigrationAddsReclaimableBuildDirsDefault(t *testing.T) {
	ctx := context.Background()
	db := databaseAtVersion(t, filepath.Join(t.TempDir(), "reclaim.sqlite"), 186)
	defer db.Close()
	if _, err := db.ExecContext(ctx, `INSERT INTO project(id,name,folder,created_at) VALUES ('p1','one','/tmp/one','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO settings_project(project_id) VALUES ('p1')`); err != nil {
		t.Fatal(err)
	}
	if err := migrateUpTo(ctx, db, 0); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := db.QueryRowContext(ctx, `SELECT reclaimable_build_dirs FROM settings_project WHERE project_id='p1'`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	want := worktree.ReclaimableBuildDirsText(worktree.DefaultReclaimableBuildDirs)
	if got != want {
		t.Fatalf("migrated default=%q want %q", got, want)
	}
}
