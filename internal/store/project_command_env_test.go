package store

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

// Migration 179 seeded the Go toolchain names into every project that predates the setting, so a project's jobs keep seeing them; a project
// created afterwards starts with an empty list and passes only what its owner names.
func TestMigration179SeedsExistingProjectsWithTheGoNames(t *testing.T) {
	ctx := context.Background()
	db := databaseAtVersion(t, filepath.Join(t.TempDir(), "env.sqlite"), 178)
	defer db.Close()
	if _, err := db.ExecContext(ctx, `INSERT INTO project(id,name,folder,created_at) VALUES ('p1','one','/tmp/one','2026-01-01T00:00:00Z'),('p2','two','/tmp/two','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO settings_project(project_id) VALUES ('p1'),('p2')`); err != nil {
		t.Fatal(err)
	}
	if err := migrateUpTo(ctx, db, 0); err != nil {
		t.Fatal(err)
	}
	want := strings.Join(adapter.CommandEnvNamesGo, ",")
	for _, id := range []string{"p1", "p2"} {
		var got string
		if err := db.QueryRowContext(ctx, `SELECT command_env_names FROM settings_project WHERE project_id=?`, id).Scan(&got); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		if got != want {
			t.Fatalf("%s was seeded with %q, want %q", id, got, want)
		}
	}
	// A project created after the migration starts empty.
	s := &Store{db: db}
	fresh, err := s.CreateProject(ctx, Project{Name: "fresh", Folder: "/tmp/fresh"})
	if err != nil {
		t.Fatal(err)
	}
	var freshNames string
	if err := db.QueryRowContext(ctx, `SELECT command_env_names FROM settings_project WHERE project_id=?`, fresh.ID).Scan(&freshNames); err != nil {
		t.Fatal(err)
	}
	if freshNames != "" {
		t.Fatalf("a new project starts with %q, want empty", freshNames)
	}
}

// The setting is a name list: the shared parser's rules, refused on save. A saved list round-trips and is what a command frame carries.
func TestCommandEnvNamesSettingValidatedOnSave(t *testing.T) {
	s, project, _, _, _ := wakeFixture(t)
	ctx := context.Background()
	const owner = "usr_envowner"
	if _, err := s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES (?,'env-owner','hash','{}','now')`, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,?,'owner')`, project.ID, owner); err != nil {
		t.Fatal(err)
	}
	set := func(text string) error {
		_, err := s.SetProjectRecoverySettings(ctx, project.ID, owner, ProjectSettingsUpdate{CommandEnvNames: &text})
		return err
	}
	if err := set("GOPATH,GOCACHE,GOPROXY"); err != nil {
		t.Fatalf("valid list refused: %v", err)
	}
	settings, err := s.GetProjectRecoverySettings(ctx, project.ID, owner)
	if err != nil || settings.CommandEnvNames != "GOPATH,GOCACHE,GOPROXY" {
		t.Fatalf("round trip: %q %v", settings.CommandEnvNames, err)
	}
	for _, bad := range []string{"GITHUB_TOKEN", "GOPATH,GOPATH", "1ST_NAME", "HAS-DASH"} {
		if err := set(bad); !errors.Is(err, ErrInvalidTransition) {
			t.Errorf("SetProjectRecoverySettings(%q) answered %v, want ErrInvalidTransition", bad, err)
		}
	}
	// A refused save leaves the stored list as it was.
	settings, err = s.GetProjectRecoverySettings(ctx, project.ID, owner)
	if err != nil || settings.CommandEnvNames != "GOPATH,GOCACHE,GOPROXY" {
		t.Fatalf("the refused save changed the setting: %q %v", settings.CommandEnvNames, err)
	}
}
