package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

// A18-1: the pool rule is part of the shipped dispatcher body and of the leader-dispatcher flow's dispatcher text, and a flow without a
// dispatcher role does not gain it.
func TestDispatcherPoolRuleIsInTheDefaultAndTheFlowText(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	bodies := resolvedRoleBodies(t, s)
	if !strings.Contains(bodies["dispatcher"], dispatcherPoolRule) {
		t.Error("a fresh dispatcher role lacks the pool rule")
	}
	if bodies["dispatcher"] != structuredApprovalDispatcherRoleBody {
		t.Error("the fresh dispatcher body differs from the shipped definition")
	}
	for _, flow := range TeamFlowTemplates() {
		body := flow.RoleTextOverrides["dispatcher"]
		if body == "" {
			continue
		}
		if flow.Key != "leader-dispatcher" {
			t.Errorf("%s carries a dispatcher text without a dispatcher role", flow.Key)
			continue
		}
		if !strings.Contains(body, dispatcherPoolRule) {
			t.Errorf("the %s dispatcher text lacks the pool rule", flow.Key)
		}
	}
}

// Migration 151 moves only the exact dispatcher body migration 149 wrote: an edited body (or a bumped revision) is the owner's and stays.
func TestDispatcherPoolMigrationRewritesOnlyTheUneditedDefault(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		body        string
		rev         int
		wantRewrite bool
	}{
		{"unchanged", priorPoolDispatcherRoleBody, 1, true},
		{"edited", priorPoolDispatcherRoleBody + " owner edit", 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, err := sql.Open("sqlite", sqliteDSN(filepath.Join(t.TempDir(), "pool.sqlite")))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			ctx := context.Background()
			if err := migrateUpTo(ctx, db, 149); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`UPDATE role SET body=?,rev=? WHERE id='role_dispatcher_default'`, tc.body, tc.rev); err != nil {
				t.Fatal(err)
			}
			if err := migrate(ctx, db); err != nil {
				t.Fatal(err)
			}
			var got string
			if err := db.QueryRow(`SELECT body FROM role WHERE id='role_dispatcher_default'`).Scan(&got); err != nil {
				t.Fatal(err)
			}
			want := tc.body
			if tc.wantRewrite {
				want = structuredApprovalDispatcherRoleBody
			}
			if got != want {
				t.Fatalf("after migration the dispatcher body is %q, want %q", got, want)
			}
		})
	}
}

// An owner who restores the previous shipped body after migrating keeps it: the migration runs once and never matches again.
func TestDispatcherPoolMigrationPreservesARestoredBody(t *testing.T) {
	t.Parallel()
	db, err := sql.Open("sqlite", sqliteDSN(filepath.Join(t.TempDir(), "restored-pool.sqlite")))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	if err := migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE role SET body=?,rev=2 WHERE id='role_dispatcher_default'`, priorPoolDispatcherRoleBody); err != nil {
		t.Fatal(err)
	}
	if err := migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := db.QueryRow(`SELECT body FROM role WHERE id='role_dispatcher_default'`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != priorPoolDispatcherRoleBody {
		t.Fatalf("a restored body was rewritten: %q", got)
	}
}
