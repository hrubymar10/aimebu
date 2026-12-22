package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

func roleHandoffOutcomeMigrationVersion(t *testing.T) int {
	t.Helper()
	text := roleHandoffOutcomeMigration()
	for _, m := range migrations {
		if m.sql == text {
			return m.version
		}
	}
	t.Fatal("roleHandoffOutcomeMigration is not in the migrations list")
	return 0
}

// TestRoleHandoffOutcomeMigrationRewritesOnlyUneditedBodies covers the reviewer and researcher defaults: an exact
// old-body match is moved onto the handoff wording, an owner's edit or a project-scoped role stays untouched, the
// pre-existing archive row is never overwritten, and a replay changes nothing. Each scenario runs on its own database:
// role.id is the global row's primary key, so an unedited and an edited global body cannot coexist for one role.
func TestRoleHandoffOutcomeMigrationRewritesOnlyUneditedBodies(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	version := roleHandoffOutcomeMigrationVersion(t)
	for _, tc := range []struct {
		roleID string
		old    string
		want   string
	}{
		{"role_reviewer_default", councilReviewerRoleBody, handoffReviewerRoleBody},
		{"role_researcher_default", researcherRoleBody, handoffResearcherRoleBody},
	} {
		t.Run(tc.roleID, func(t *testing.T) {
			fresh := func(t *testing.T) *sql.DB {
				t.Helper()
				db := databaseAtVersion(t, filepath.Join(t.TempDir(), "role-handoff.sqlite"), version-1)
				t.Cleanup(func() { db.Close() })
				return db
			}
			seedProjectCopy := func(t *testing.T, db *sql.DB, body string) {
				t.Helper()
				if _, err := db.Exec(`INSERT INTO project(id,name,folder,created_at) VALUES ('prj_seed','seed','seed',?)`, timestamp()); err != nil {
					t.Fatal(err)
				}
				if _, err := db.Exec(`INSERT INTO role(id,key,role_key,label,body,cardinality,project_id)
					VALUES (?||'-project',?||'-project-key','Copy','Copy',?,'multi','prj_seed')`, tc.roleID, tc.roleID, body); err != nil {
					t.Fatal(err)
				}
			}
			t.Run("unedited global moves onto the handoff wording", func(t *testing.T) {
				db := fresh(t)
				if _, err := db.Exec(`UPDATE role SET body=? WHERE id=? AND project_id IS NULL`, tc.old, tc.roleID); err != nil {
					t.Fatal(err)
				}
				seedProjectCopy(t, db, tc.old)
				// Migration 139 already archived every built-in body it cleared, so a row for this role exists at
				// version-1 and the migration's INSERT OR IGNORE must leave it alone.
				var earlierArchive string
				if err := db.QueryRow(`SELECT body FROM builtin_role_body_archive WHERE role_id=?`, tc.roleID).Scan(&earlierArchive); err != nil {
					t.Fatal(err)
				}
				if err := migrateUpTo(ctx, db, version); err != nil {
					t.Fatal(err)
				}
				var global string
				if err := db.QueryRow(`SELECT body FROM role WHERE id=? AND project_id IS NULL`, tc.roleID).Scan(&global); err != nil {
					t.Fatal(err)
				}
				if global != tc.want {
					t.Fatalf("the unedited global body was not moved onto the handoff wording:\n%q", global)
				}
				var scoped string
				if err := db.QueryRow(`SELECT body FROM role WHERE id=? AND project_id='prj_seed'`, tc.roleID+"-project").Scan(&scoped); err != nil {
					t.Fatal(err)
				}
				if scoped != tc.old {
					t.Fatalf("a project-scoped body was rewritten: %q", scoped)
				}
				var archived string
				if err := db.QueryRow(`SELECT body FROM builtin_role_body_archive WHERE role_id=?`, tc.roleID).Scan(&archived); err != nil {
					t.Fatal(err)
				}
				if archived != earlierArchive {
					t.Fatalf("a pre-existing archive row was overwritten: %q", archived)
				}
				if err := migrateUpTo(ctx, db, version); err != nil {
					t.Fatalf("migration replay: %v", err)
				}
				var archives int
				if err := db.QueryRow(`SELECT COUNT(*) FROM builtin_role_body_archive WHERE role_id=?`, tc.roleID).Scan(&archives); err != nil || archives != 1 {
					t.Fatalf("replay changed the archive count=%d err=%v", archives, err)
				}
				var replayed string
				if err := db.QueryRow(`SELECT body FROM role WHERE id=? AND project_id IS NULL`, tc.roleID).Scan(&replayed); err != nil {
					t.Fatal(err)
				}
				if replayed != tc.want {
					t.Fatalf("replay changed the migrated body:\n%q", replayed)
				}
			})
			t.Run("an owner edit stays untouched", func(t *testing.T) {
				db := fresh(t)
				edited := tc.old + " owner edit"
				if _, err := db.Exec(`UPDATE role SET body=? WHERE id=? AND project_id IS NULL`, edited, tc.roleID); err != nil {
					t.Fatal(err)
				}
				if err := migrateUpTo(ctx, db, version); err != nil {
					t.Fatal(err)
				}
				var global string
				if err := db.QueryRow(`SELECT body FROM role WHERE id=? AND project_id IS NULL`, tc.roleID).Scan(&global); err != nil {
					t.Fatal(err)
				}
				if global != edited {
					t.Fatalf("an owner edit was rewritten: %q", global)
				}
			})
		})
	}
}

// TestRoleHandoffOutcomeDefaultsShipTheHandoffRule checks the shipped bodies the builtin resolver delivers: the reviewer
// final verdict and the researcher final report are handoffs whose outcome is required only under supports_handoff_outcome.
func TestRoleHandoffOutcomeDefaultsShipTheHandoffRule(t *testing.T) {
	for _, tc := range []struct {
		roleID, body string
	}{
		{"role_reviewer_default", handoffReviewerRoleBody},
		{"role_researcher_default", handoffResearcherRoleBody},
	} {
		def, ok := builtinRoles()[tc.roleID]
		if !ok || def.Body != tc.body {
			t.Fatalf("%s: the shipped default does not carry the handoff body", tc.roleID)
		}
		if !containsAll(tc.body, "as a handoff", "done", "partial", "supports_handoff_outcome") {
			t.Fatalf("%s: the handoff body lacks the verdict or outcome wording:\n%s", tc.roleID, tc.body)
		}
	}
}

func containsAll(s string, subs ...string) bool {
	for _, sub := range subs {
		if !strings.Contains(s, sub) {
			return false
		}
	}
	return true
}
