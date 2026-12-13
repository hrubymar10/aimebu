package store

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

// askManagerIndexVersion is the migration that adds the routed-ask index, found by its index name so the test never cites a
// migration number (the stacker renumbers migrations).
func askManagerIndexVersion() int {
	for _, m := range migrations {
		if strings.Contains(m.sql, "inbox_ask_manager_due") {
			return m.version
		}
	}
	panic("the routed-ask index migration is missing")
}

// askManagerRoleTestCases: the unedited cases plant the previously shipped default (the current default with the prior shared
// communication paragraph in place) and expect the current default back; the edited cases keep owner text even when it
// contains the prior paragraph.
func askManagerRoleTestCases() []struct {
	name, id, planted, want string
} {
	priorLeader := strings.Replace(reachLeadRoleBody, roleCommunication, priorRoleCommunication, 1)
	priorWorker := strings.Replace(currentWorkerRoleBody, roleCommunication, priorRoleCommunication, 1)
	// The replay runs the whole list, so the council-defaults migration after the ask one rewrites the restored shipped default again;
	// the unedited cases expect that council body, the owner edits stay as they are.
	return []struct{ name, id, planted, want string }{
		{"unedited leader", "role_leader_default", priorLeader, markerLeadRoleBody},
		{"unedited worker", "role_worker_default", priorWorker, selfCompactWorkerRoleBody},
		{"edited leader keeps its text", "role_leader_default", priorLeader + " (owner edit)", priorLeader + " (owner edit)"},
		{"an edit that contains the old paragraph still stays", "role_leader_default", "owner intro\n\n" + priorLeader, "owner intro\n\n" + priorLeader},
	}
}

// The ask-to-manager role migration rewrites only a built-in body that is exactly the previously shipped default.
func TestAskManagerRoleMigrationRewritesOnlyTheShippedDefault(t *testing.T) {
	t.Parallel()
	for _, tc := range askManagerRoleTestCases() {
		t.Run(tc.name, func(t *testing.T) {
			db, err := sql.Open("sqlite", sqliteDSN(t.TempDir()+"/ask-role.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			ctx := context.Background()
			if err := migrateUpTo(ctx, db, askManagerIndexVersion()-1); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`UPDATE role SET body=? WHERE id=?`, tc.planted, tc.id); err != nil {
				t.Fatal(err)
			}
			if err := migrateUpTo(ctx, db, 0); err != nil {
				t.Fatal(err)
			}
			var got string
			if err := db.QueryRow(`SELECT body FROM role WHERE id=?`, tc.id).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("body = %q, want %q", got, tc.want)
			}
		})
	}
}

// The migration is idempotent: a second pass over an already-moved body changes nothing.
func TestAskManagerRoleMigrationReplaysHarmlessly(t *testing.T) {
	t.Parallel()
	db, err := sql.Open("sqlite", sqliteDSN(t.TempDir()+"/ask-role-replay.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	if err := migrateUpTo(ctx, db, askManagerIndexVersion()-1); err != nil {
		t.Fatal(err)
	}
	prior := strings.Replace(reachLeadRoleBody, roleCommunication, priorRoleCommunication, 1)
	if _, err := db.Exec(`UPDATE role SET body=? WHERE id='role_leader_default'`, prior); err != nil {
		t.Fatal(err)
	}
	if err := migrateUpTo(ctx, db, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(roleAskManagerMigration()); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := db.QueryRow(`SELECT body FROM role WHERE id='role_leader_default'`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != markerLeadRoleBody {
		t.Fatalf("replay changed the body: %q", got)
	}
}
