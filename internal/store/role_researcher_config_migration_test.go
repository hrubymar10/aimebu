package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// Migration 196 rewrites only the stored built-in researcher body that still carries exactly the previously shipped
// config-homes sentence: an owner's edit however small stays, and a body already carrying the read-config wording is left
// alone (the rewrite condition does not match it again). A blank stored body — the state migration 139 left the unedited
// built-ins in — stays blank and keeps resolving from the code. Renumbered from 195 after the rc.4 pricing stack
// (held/rc4-pricing-backfill-5d698eba) took 195 first. The database runs the whole chain to head, so after 196 the
// unedited stored body is moved on once more by migration 223 to the handoff-report wording; the replay of
// 196's own SQL no longer matches that body and leaves it in place.
func TestRoleResearcherConfigReadMigrationMovesOnlyUneditedBodies(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, before, after string
	}{
		{"unedited", priorResearcherRoleBody, handoffResearcherRoleBody},
		{"edited", priorResearcherRoleBody + " owner edit", priorResearcherRoleBody + " owner edit"},
		{"already new", researcherRoleBody, handoffResearcherRoleBody},
		{"blank resolves from code", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			db := databaseAtVersion(t, filepath.Join(t.TempDir(), "researcher-config.sqlite"), 194)
			defer db.Close()
			if _, err := db.Exec(`UPDATE role SET body=?,rev=1 WHERE id='role_researcher_default' AND project_id IS NULL`, tc.before); err != nil {
				t.Fatal(err)
			}
			if err := migrateUpTo(ctx, db, 0); err != nil {
				t.Fatal(err)
			}
			check := func(stage string) {
				t.Helper()
				var got string
				if err := db.QueryRow(`SELECT body FROM role WHERE id='role_researcher_default' AND project_id IS NULL`).Scan(&got); err != nil || got != tc.after {
					t.Fatalf("%s: body mismatch: got %q want %q err=%v", stage, got, tc.after, err)
				}
			}
			check("after the chain from 196")
			if _, err := db.Exec(roleResearcherConfigReadMigration()); err != nil {
				t.Fatal(err)
			}
			check("after a replay")
		})
	}
}

func TestResearcherReadConfigWordingInShippedBody(t *testing.T) {
	if !strings.Contains(researcherRoleBody, "You may read configuration files in the real home and the tools' config directories.") {
		t.Error("researcher body lacks the read-config permission")
	}
	if !strings.Contains(researcherRoleBody, "never read or print credential files (auth.json, keys, tokens, session cookies, password files)") {
		t.Error("researcher body lacks the credential-file refusal")
	}
	if strings.Contains(researcherRoleBody, "never touch real credential or configuration homes") {
		t.Error("researcher body still carries the old config-homes sentence")
	}
	if !strings.Contains(priorResearcherRoleBody, "never touch real credential or configuration homes") || strings.Contains(priorResearcherRoleBody, "You may read configuration files") {
		t.Error("priorResearcherRoleBody is not the previously shipped default")
	}
}
