package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// The shipped worker role text carries the needs_attention etiquette sentence:
// a person must act and the manager cannot, or the card is not set.
func TestWorkerNeedsAttentionEtiquetteInShippedBody(t *testing.T) {
	body := builtinRoles()["role_worker_default"].Body
	if !strings.Contains(body, needsAttentionEtiquette) {
		t.Error("the shipped worker body lacks the needs_attention etiquette sentence")
	}
	if body != etiquetteWorkerRoleBody {
		t.Error("builtinRoles does not serve etiquetteWorkerRoleBody for the worker")
	}
	if !strings.Contains(selfCompactWorkerRoleBody, workerCompactGuidance) || strings.Contains(selfCompactWorkerRoleBody, needsAttentionEtiquette) {
		t.Error("selfCompactWorkerRoleBody is not the previously shipped default migration 200 matches")
	}
}

// Migration 200 rewrites only the stored built-in worker body that still carries exactly the previously shipped
// self-compaction default: an owner's edit however small stays, and a body already carrying the etiquette sentence is
// left alone (the rewrite condition does not match it again). A blank stored body — the state migration 139 left the
// unedited built-ins in — stays blank and keeps resolving from the code.
func TestRoleNeedsAttentionEtiquetteMigrationMovesOnlyUneditedBodies(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, before, after string
	}{
		{"unedited", selfCompactWorkerRoleBody, etiquetteWorkerRoleBody},
		{"edited", selfCompactWorkerRoleBody + " owner edit", selfCompactWorkerRoleBody + " owner edit"},
		{"already new", etiquetteWorkerRoleBody, etiquetteWorkerRoleBody},
		{"blank resolves from code", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			db := databaseAtVersion(t, filepath.Join(t.TempDir(), "worker-etiquette.sqlite"), 199)
			defer db.Close()
			if _, err := db.Exec(`UPDATE role SET body=?,rev=1 WHERE id='role_worker_default' AND project_id IS NULL`, tc.before); err != nil {
				t.Fatal(err)
			}
			if err := migrateUpTo(ctx, db, 0); err != nil {
				t.Fatal(err)
			}
			check := func(stage string) {
				t.Helper()
				var got string
				if err := db.QueryRow(`SELECT body FROM role WHERE id='role_worker_default' AND project_id IS NULL`).Scan(&got); err != nil || got != tc.after {
					t.Fatalf("%s: body mismatch: got %q want %q err=%v", stage, got, tc.after, err)
				}
			}
			check("after migration 200")
			if _, err := db.Exec(roleNeedsAttentionEtiquetteMigration()); err != nil {
				t.Fatal(err)
			}
			check("after a replay")
		})
	}
}
