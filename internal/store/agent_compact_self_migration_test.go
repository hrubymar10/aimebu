package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// Migration 194 rewrites only the unedited built-in bodies that migrations 184 and 191 left: an owner's edit however
// small stays, and a body already carrying the self-compaction guidance is left alone (the rewrite condition does not
// match it again). The full chain ends at migration 200, which moves the unedited worker body on to the one with the
// needs_attention etiquette sentence.
func TestRoleSelfCompactGuidanceMigrationMovesOnlyUneditedBodies(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                          string
		leader, dispatcher, worker    string
		wantLeader, wantDisp, wantWrk string
	}{
		{
			"unedited",
			priorSelfCompactLeadRoleBody, priorSelfCompactDispatcherRoleBody, priorSelfCompactWorkerRoleBody,
			markerLeadRoleBody, silentTurnDispatcherRoleBody, etiquetteWorkerRoleBody,
		},
		{
			"edited leader",
			priorSelfCompactLeadRoleBody + " owner edit", priorSelfCompactDispatcherRoleBody, priorSelfCompactWorkerRoleBody,
			priorSelfCompactLeadRoleBody + " owner edit", silentTurnDispatcherRoleBody, etiquetteWorkerRoleBody,
		},
		{
			"edited dispatcher",
			priorSelfCompactLeadRoleBody, "owner dispatcher text", priorSelfCompactWorkerRoleBody,
			markerLeadRoleBody, "owner dispatcher text", etiquetteWorkerRoleBody,
		},
		{
			"edited worker",
			priorSelfCompactLeadRoleBody, priorSelfCompactDispatcherRoleBody, councilWorkerRoleBody + " owner edit",
			markerLeadRoleBody, silentTurnDispatcherRoleBody, councilWorkerRoleBody + " owner edit",
		},
		{
			"already new",
			markerLeadRoleBody, markerDispatcherRoleBody, etiquetteWorkerRoleBody,
			markerLeadRoleBody, silentTurnDispatcherRoleBody, etiquetteWorkerRoleBody,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			db := databaseAtVersion(t, filepath.Join(t.TempDir(), "selfcompact194.sqlite"), 193)
			defer db.Close()
			for id, body := range map[string]string{
				"role_leader_default":     tc.leader,
				"role_dispatcher_default": tc.dispatcher,
				"role_worker_default":     tc.worker,
			} {
				if _, err := db.Exec(`UPDATE role SET body=?,rev=1 WHERE id=?`, body, id); err != nil {
					t.Fatal(err)
				}
			}
			if err := migrateUpTo(ctx, db, 0); err != nil {
				t.Fatal(err)
			}
			check := func(stage string) {
				t.Helper()
				for id, want := range map[string]string{
					"role_leader_default":     tc.wantLeader,
					"role_dispatcher_default": tc.wantDisp,
					"role_worker_default":     tc.wantWrk,
				} {
					var got string
					if err := db.QueryRow(`SELECT body FROM role WHERE id=?`, id).Scan(&got); err != nil || got != want {
						t.Fatalf("%s: %s body mismatch: err=%v", stage, id, err)
					}
				}
			}
			check("after migration 194")
			if _, err := db.Exec(roleSelfCompactGuidanceMigration()); err != nil {
				t.Fatal(err)
			}
			check("after a replay")
			for _, body := range []string{markerLeadRoleBody, silentTurnDispatcherRoleBody, selfCompactWorkerRoleBody} {
				if !strings.Contains(body, "Compact your own session with compact_agent") && !strings.Contains(body, "Compact yourself between parts of a long task") {
					t.Error("the shipped bodies lost the self-compaction guidance")
				}
			}
		})
	}
}

func TestSelfCompactGuidanceInShippedBodies(t *testing.T) {
	if !strings.Contains(compactLeadGuidance, "Compact your own session with compact_agent at the end of a work round or after a release.") {
		t.Error("lead guidance lacks the self-compaction sentence")
	}
	if !strings.Contains(compactDispatcherGuidance, "Compact your own session with compact_agent at the end of a work round or after a release.") {
		t.Error("dispatcher guidance lacks the self-compaction sentence")
	}
	if !strings.Contains(selfCompactWorkerRoleBody, "Compact yourself between parts of a long task when earlier context is no longer needed.") {
		t.Error("worker body lacks the self-compaction line")
	}
}
