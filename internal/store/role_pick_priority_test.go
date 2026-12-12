package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

// The pick mode of a role resolves to in_turn unless a person picks another one: a new role, a role saved without a mode, and a
// project without an override all read in_turn. The priority mode is accepted globally and as a project override; a value outside the
// three modes is refused.
func TestRolePickModeDefaultsToInTurnAndAcceptsPriority(t *testing.T) {
	t.Parallel()
	s, project, _, _, _ := wakeFixture(t)
	roleReviewUsers(t, s, project.ID)
	ctx := context.Background()
	scout, err := s.ManageRole(ctx, "usr_owner", RoleDefinition{Key: "scout", Label: "Scout", Body: "scout", Cardinality: "multi"}, false)
	if err != nil {
		t.Fatal(err)
	}
	defaults, err := s.RoleSpawnDefaults(ctx, project.ID, "scout")
	if err != nil || defaults.PickMode != "in_turn" || defaults.GlobalMode != "in_turn" {
		t.Fatalf("a role without an explicit mode must resolve to in_turn: %+v %v", defaults, err)
	}
	scout.PickMode = "priority"
	if _, err := s.ManageRole(ctx, "usr_owner", scout, false); err != nil {
		t.Fatalf("the global role must accept priority: %v", err)
	}
	defaults, err = s.RoleSpawnDefaults(ctx, project.ID, "scout")
	if err != nil || defaults.GlobalMode != "priority" {
		t.Fatalf("the global priority mode must be stored: %+v %v", defaults, err)
	}
	if _, err := s.SetProjectRoleSpawnDefaults(ctx, project.ID, "usr_operator", "scout", false, nil, "priority"); err != nil {
		t.Fatalf("the project override must accept priority: %v", err)
	}
	defaults, err = s.RoleSpawnDefaults(ctx, project.ID, "scout")
	if err != nil || defaults.PickMode != "priority" || defaults.Inherited {
		t.Fatalf("the project override must keep priority: %+v %v", defaults, err)
	}
	if _, err := s.SetProjectRoleSpawnDefaults(ctx, project.ID, "usr_operator", "scout", false, nil, "first"); !errors.Is(err, ErrInvalidSpawnDefaults) {
		t.Fatalf("an unknown pick mode must be refused: %v", err)
	}
}

// Migration 185 widens the pick_mode CHECK of role and project_role_spawn_default to accept priority. The rebuild keeps every row, its
// indexes and the rows that reference the role (a cascade from dropping the role would delete them), and the CHECK still refuses an
// unknown mode.
func TestMigration185WidensPickModeWithoutTouchingChildren(t *testing.T) {
	db := databaseAtVersion(t, filepath.Join(t.TempDir(), "m185.sqlite"), 184)
	defer db.Close()
	for i, statement := range []string{
		`INSERT INTO project(id,name,folder,created_at) VALUES ('p1','one','/tmp/m185','2026-01-01T00:00:00Z')`,
		`INSERT INTO project_role_spawn_default(project_id,role_id,items_json,pick_mode)
			SELECT 'p1',id,'[]','randomly' FROM role WHERE role_key='worker' AND project_id IS NULL`,
		`INSERT INTO role_spawn_cursor(project_id,role_id,next_position)
			SELECT 'p1',id,2 FROM role WHERE role_key='worker' AND project_id IS NULL`,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("seed %d: %v", i, err)
		}
	}
	var roles int
	if err := db.QueryRow(`SELECT COUNT(*) FROM role`).Scan(&roles); err != nil {
		t.Fatal(err)
	}
	if err := migrateUpTo(t.Context(), db, 0); err != nil {
		t.Fatal(err)
	}
	var after int
	if err := db.QueryRow(`SELECT COUNT(*) FROM role`).Scan(&after); err != nil || after != roles {
		t.Fatalf("roles after migration = %d, want %d (%v)", after, roles, err)
	}
	// Replayed over the widened schema (the migration tests rewind the version this way) it is a no-op, not a failure.
	if _, err := db.Exec(`DELETE FROM schema_version WHERE version=185`); err != nil {
		t.Fatal(err)
	}
	if err := migrateUpTo(t.Context(), db, 0); err != nil {
		t.Fatalf("replaying migration 185 over the widened schema: %v", err)
	}
	var mode string
	var next int
	if err := db.QueryRow(`SELECT pick_mode FROM project_role_spawn_default WHERE project_id='p1'`).Scan(&mode); err != nil || mode != "randomly" {
		t.Fatalf("override row lost or changed: %q %v", mode, err)
	}
	if err := db.QueryRow(`SELECT next_position FROM role_spawn_cursor WHERE project_id='p1'`).Scan(&next); err != nil || next != 2 {
		t.Fatalf("cursor row cascaded away or changed: %d %v", next, err)
	}
	for _, statement := range []string{
		`UPDATE project_role_spawn_default SET pick_mode='priority' WHERE project_id='p1'`,
		`UPDATE role SET spawn_pick_mode='priority' WHERE role_key='worker' AND project_id IS NULL`,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("priority must be accepted: %v", err)
		}
	}
	for _, statement := range []string{
		`UPDATE project_role_spawn_default SET pick_mode='first' WHERE project_id='p1'`,
		`UPDATE role SET spawn_pick_mode='first' WHERE role_key='worker' AND project_id IS NULL`,
	} {
		if _, err := db.Exec(statement); err == nil {
			t.Fatal("the CHECK must still refuse an unknown pick mode")
		}
	}
	var indexes int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND tbl_name='role' AND name IN ('role_global_key','role_project_key')`).Scan(&indexes); err != nil || indexes != 2 {
		t.Fatalf("role indexes after rebuild = %d (%v), want 2", indexes, err)
	}
	rows, err := db.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if rows.Next() {
		t.Fatal("the rebuild left a foreign key violation")
	}
}
