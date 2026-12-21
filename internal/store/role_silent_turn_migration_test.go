package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// The shipped dispatcher role text carries the silent-turn etiquette paragraph: a wake from a handoff, a mention or a
// message never ends with an empty answer, because the requester it consumed is not warned again until the dispatcher
// posts in that room.
func TestDispatcherSilentTurnRuleInShippedBody(t *testing.T) {
	body := builtinRoles()["role_dispatcher_default"].Body
	if !strings.Contains(body, dispatcherSilentTurnRule) {
		t.Error("the shipped dispatcher body lacks the silent-turn etiquette paragraph")
	}
	if body != dispatcherCloseNoteRoleBody {
		t.Error("builtinRoles does not serve dispatcherCloseNoteRoleBody for the dispatcher")
	}
	if !strings.Contains(markerDispatcherRoleBody, compactDispatcherGuidance) || strings.Contains(markerDispatcherRoleBody, priorDispatcherSilentTurnRule) {
		t.Error("markerDispatcherRoleBody is not the previously shipped default migration 204 matches")
	}
}

// The leader-dispatcher flow's dispatcher text carries the paragraph too, after the shipped body pieces.
func TestDispatcherSilentTurnRuleInFlowText(t *testing.T) {
	found := false
	for _, flow := range TeamFlowTemplates() {
		override, ok := flow.RoleTextOverrides["dispatcher"]
		if !ok || !flowHasCoreRole(flow.Key, "dispatcher") {
			continue
		}
		found = true
		if !strings.Contains(override, dispatcherSilentTurnRule) {
			t.Errorf("the %s dispatcher text lacks the silent-turn etiquette paragraph", flow.Key)
		}
		if !strings.Contains(override, compactDispatcherGuidance) || !strings.Contains(override, councilDispatcherDuties) {
			t.Errorf("the %s dispatcher text lost its shipped body pieces", flow.Key)
		}
	}
	if !found {
		t.Fatal("no dispatcher flow overrides its dispatcher text")
	}
}

// Migration 204 rewrites only the stored built-in dispatcher body that still carries exactly the previously shipped
// default: an owner's edit however small stays, and a body already carrying the etiquette paragraph is left alone (the
// rewrite condition does not match it again). A blank stored body — the state migration 139 left the unedited built-ins
// in — stays blank and keeps resolving from the code.
func TestRoleSilentTurnDispatcherMigrationMovesOnlyUneditedBodies(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, before, after string
	}{
		{"unedited", markerDispatcherRoleBody, silentTurnDispatcherRoleBody},
		{"edited", markerDispatcherRoleBody + " owner edit", markerDispatcherRoleBody + " owner edit"},
		{"already new", silentTurnDispatcherRoleBody, silentTurnDispatcherRoleBody},
		{"blank resolves from code", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			db := databaseAtVersion(t, filepath.Join(t.TempDir(), "dispatcher-etiquette.sqlite"), 203)
			defer db.Close()
			if _, err := db.Exec(`UPDATE role SET body=?,rev=1 WHERE id='role_dispatcher_default' AND project_id IS NULL`, tc.before); err != nil {
				t.Fatal(err)
			}
			if err := migrateUpTo(ctx, db, 204); err != nil {
				t.Fatal(err)
			}
			check := func(stage string) {
				t.Helper()
				var got string
				if err := db.QueryRow(`SELECT body FROM role WHERE id='role_dispatcher_default' AND project_id IS NULL`).Scan(&got); err != nil || got != tc.after {
					t.Fatalf("%s: body mismatch: got %q want %q err=%v", stage, got, tc.after, err)
				}
			}
			check("after migration 204")
			if _, err := db.Exec(roleSilentTurnDispatcherMigration()); err != nil {
				t.Fatal(err)
			}
			check("after a replay")
		})
	}
}
