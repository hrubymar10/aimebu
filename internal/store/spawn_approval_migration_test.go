package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

func TestFreshProjectRolesCarryTheApprovalRule(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	bodies := resolvedRoleBodies(t, s)
	for _, want := range []string{markerApprovalRuleLead} {
		if !strings.Contains(bodies["leader"], want) {
			t.Errorf("fresh leader role lacks %q", want)
		}
	}
	for _, want := range []string{markerApprovalRuleDispatcher, researcherRuleDispatcher} {
		if !strings.Contains(bodies["dispatcher"], want) {
			t.Errorf("fresh dispatcher role lacks %q", want)
		}
	}
	// The researcher sentence about the dispatcher lives only in the
	// leader-dispatcher flow's leader text: the base leader body is what a
	// leader gets in flows with no dispatcher, so it must not name one.
	if strings.Contains(strings.TrimSuffix(bodies["leader"], "\n\n"+compactLeadGuidance), "dispatcher") {
		t.Error("the base leader body mentions the dispatcher")
	}
	if bodies["leader"] != markerLeadRoleBody || bodies["dispatcher"] != dispatcherCloseNoteRoleBody {
		t.Error("fresh built-in bodies differ from the shipped definitions")
	}
	for _, flow := range TeamFlowTemplates() {
		leaderSpawnsWorkers := false
		for _, rule := range flow.SpawnRules {
			if rule.ActorRole == "leader" && flowAllows(rule.AllowedRoles, "worker") {
				leaderSpawnsWorkers = true
			}
		}
		for _, role := range []string{"leader", "dispatcher"} {
			if !leaderSpawnsWorkers && role == "leader" {
				if strings.Contains(flow.RoleTextOverrides[role], "resume_agent") {
					t.Errorf("%s leader must not be instructed to resume workers", flow.Key)
				}
				continue
			}
			if body := flow.RoleTextOverrides[role]; body != "" && !strings.Contains(body, resumeWorkerRule) {
				t.Errorf("%s %s role lacks resume instructions", flow.Key, role)
			}
		}
	}
}

func TestFreshSpawningRolesRequestStructuredApproval(t *testing.T) {
	s, _ := testStore(t, Options{})
	bodies := resolvedRoleBodies(t, s)
	for _, key := range []string{"leader", "dispatcher"} {
		if !strings.Contains(bodies[key], "approve-model tool=<tool> variant=<variant> model=<model>") {
			t.Errorf("%s role does not ask for a structured approval marker", key)
		}
	}
}

func TestMigration174UpdatesOnlyUneditedSpawningRoles(t *testing.T) {
	for _, tc := range []struct {
		name, id, old, want string
		rev                 int
	}{
		{"leader", "role_leader_default", resumeLeadRoleBody, structuredApprovalLeadRoleBody, 1},
		{"dispatcher", "role_dispatcher_default", poolDispatcherRoleBody, structuredApprovalDispatcherRoleBody, 1},
		{"edited leader", "role_leader_default", resumeLeadRoleBody + " owner edit", resumeLeadRoleBody + " owner edit", 2},
		{"edited dispatcher", "role_dispatcher_default", poolDispatcherRoleBody + " owner edit", poolDispatcherRoleBody + " owner edit", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, err := sql.Open("sqlite", sqliteDSN(filepath.Join(t.TempDir(), "approval-role.sqlite")))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			ctx := context.Background()
			if err := migrateUpTo(ctx, db, 170); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`UPDATE role SET body=?,rev=? WHERE id=?`, tc.old, tc.rev, tc.id); err != nil {
				t.Fatal(err)
			}
			if err := migrateUpTo(ctx, db, 174); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 2; i++ {
				if _, err := db.Exec(roleStructuredApprovalMigration()); err != nil {
					t.Fatal(err)
				}
			}
			var got string
			if err := db.QueryRow(`SELECT body FROM role WHERE id=?`, tc.id).Scan(&got); err != nil || got != tc.want {
				t.Fatalf("body=%q, want %q; error=%v", got, tc.want, err)
			}
		})
	}
}

func TestRoleResumeMigrationChainsAfterCloseout(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, oldLead, oldDispatcher, afterCloseout, wantLead, wantDispatcher string
		leadRev                                                               int
	}{
		{"unchanged", currentLeadRoleBody, priorResumeDispatcherRoleBody, shippedLeadRoleBody, markerLeadRoleBody, dispatcherCloseNoteRoleBody, 1},
		{"edited leader", currentLeadRoleBody + " owner edit", priorResumeDispatcherRoleBody, currentLeadRoleBody + " owner edit", currentLeadRoleBody + " owner edit", dispatcherCloseNoteRoleBody, 2},
		{"edited dispatcher", currentLeadRoleBody, "owner dispatcher text", shippedLeadRoleBody, markerLeadRoleBody, "owner dispatcher text", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, err := sql.Open("sqlite", sqliteDSN(filepath.Join(t.TempDir(), "before-resume.sqlite")))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if err := migrateUpTo(context.Background(), db, 147); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`UPDATE role SET body=?,rev=? WHERE id='role_leader_default'`, tc.oldLead, tc.leadRev); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`UPDATE role SET body=? WHERE id='role_dispatcher_default'`, tc.oldDispatcher); err != nil {
				t.Fatal(err)
			}
			if err := migrateUpTo(context.Background(), db, 148); err != nil {
				t.Fatal(err)
			}
			var afterCloseout string
			if err := db.QueryRow(`SELECT body FROM role WHERE id='role_leader_default'`).Scan(&afterCloseout); err != nil {
				t.Fatal(err)
			}
			if afterCloseout != tc.afterCloseout {
				t.Fatal("migration 148 changed an edited leader or missed the built-in leader")
			}
			if err := migrate(context.Background(), db); err != nil {
				t.Fatal(err)
			}
			var lead, dispatcher string
			if err := db.QueryRow(`SELECT body FROM role WHERE id='role_leader_default'`).Scan(&lead); err != nil {
				t.Fatal(err)
			}
			if err := db.QueryRow(`SELECT body FROM role WHERE id='role_dispatcher_default'`).Scan(&dispatcher); err != nil {
				t.Fatal(err)
			}
			if lead != tc.wantLead || dispatcher != tc.wantDispatcher {
				t.Fatalf("after migration leader=%q dispatcher=%q", lead, dispatcher)
			}
		})
	}
}

func TestRoleResumeMigrationPreservesRestoredEditedBodies(t *testing.T) {
	t.Parallel()
	db, err := sql.Open("sqlite", sqliteDSN(filepath.Join(t.TempDir(), "restored-role.sqlite")))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	if err := migrateUpTo(ctx, db, 148); err != nil {
		t.Fatal(err)
	}
	for _, role := range []struct{ id, body string }{
		{"role_leader_default", priorResumeLeadRoleBody},
		{"role_dispatcher_default", priorResumeDispatcherRoleBody},
	} {
		if _, err := db.Exec(`UPDATE role SET body=?,rev=2 WHERE id=?`, role.body, role.id); err != nil {
			t.Fatal(err)
		}
	}
	if err := migrateUpTo(ctx, db, 149); err != nil {
		t.Fatal(err)
	}
	for _, role := range []struct{ id, body string }{
		{"role_leader_default", priorResumeLeadRoleBody},
		{"role_dispatcher_default", priorResumeDispatcherRoleBody},
	} {
		var got string
		if err := db.QueryRow(`SELECT body FROM role WHERE id=?`, role.id).Scan(&got); err != nil || got != role.body {
			t.Fatalf("%s changed after owner restored its body: err=%v", role.id, err)
		}
	}
}

func TestUpgradedProjectRolesCarryTheApprovalRule(t *testing.T) {
	t.Parallel()
	db, path := priorRoleDatabase(t)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(context.Background(), path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	bodies := resolvedRoleBodies(t, s)
	if !strings.Contains(bodies["leader"], markerApprovalRuleLead) || !strings.Contains(bodies["dispatcher"], markerApprovalRuleDispatcher) {
		t.Error("an upgraded database lacks the approval rules in the built-in roles")
	}
	if !strings.Contains(bodies["dispatcher"], researcherRuleDispatcher) {
		t.Error("an upgraded database lacks the dispatcher's researcher rule")
	}
	if strings.Contains(strings.TrimSuffix(bodies["leader"], "\n\n"+compactLeadGuidance), "dispatcher") {
		t.Error("the upgraded base leader body mentions the dispatcher")
	}
}

func TestSpawnApprovalMigrationRewritesOnlyTheUneditedDefaults(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		leaderBody     string
		leaderRev      int
		dispatcherBody string
		dispatcherRev  int
		wantLeader     string
		wantDispatcher string
	}{
		"unedited":          {leadRoleBody, 1, dispatcherRoleBody, 0, currentLeadRoleBody, currentDispatcherRoleBody},
		"edited leader":     {leadRoleBody + " edit", 2, dispatcherRoleBody, 0, leadRoleBody + " edit", currentDispatcherRoleBody},
		"edited dispatcher": {leadRoleBody, 1, "owner edit", 1, currentLeadRoleBody, "owner edit"},
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := testStore(t, Options{})
			if _, err := s.db.Exec(`UPDATE role SET body=?,rev=? WHERE id='role_leader_default'`, test.leaderBody, test.leaderRev); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec(`UPDATE role SET body=?,rev=? WHERE id='role_dispatcher_default'`, test.dispatcherBody, test.dispatcherRev); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec(roleSpawnApprovalMigration()); err != nil {
				t.Fatal(err)
			}
			for id, want := range map[string]string{"role_leader_default": test.wantLeader, "role_dispatcher_default": test.wantDispatcher} {
				var got string
				if err := s.db.QueryRow(`SELECT body FROM role WHERE id=?`, id).Scan(&got); err != nil || got != want {
					t.Errorf("%s body=%q err=%v", id, got, err)
				}
			}
		})
	}
}

// TestSpawnApprovalMigrationAddsTheResearcherRule moves the dispatcher body
// migration 134 wrote to the one that also carries the who-spawns-what rule;
// the leader body is left as migration 134 wrote it.
func TestSpawnApprovalMigrationAddsTheResearcherRule(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		leaderBody     string
		leaderRev      int
		dispatcherBody string
		dispatcherRev  int
		wantLeader     string
		wantDispatcher string
	}{
		"unedited":          {currentLeadRoleBody, 1, currentDispatcherRoleBody, 0, currentLeadRoleBody, finalDispatcherRoleBody},
		"edited leader":     {currentLeadRoleBody + " edit", 2, currentDispatcherRoleBody, 0, currentLeadRoleBody + " edit", finalDispatcherRoleBody},
		"edited dispatcher": {currentLeadRoleBody, 1, "owner edit", 1, currentLeadRoleBody, "owner edit"},
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := testStore(t, Options{})
			if _, err := s.db.Exec(`UPDATE role SET body=?,rev=? WHERE id='role_leader_default'`, test.leaderBody, test.leaderRev); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec(`UPDATE role SET body=?,rev=? WHERE id='role_dispatcher_default'`, test.dispatcherBody, test.dispatcherRev); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec(roleResearcherMigration()); err != nil {
				t.Fatal(err)
			}
			for id, want := range map[string]string{"role_leader_default": test.wantLeader, "role_dispatcher_default": test.wantDispatcher} {
				var got string
				if err := s.db.QueryRow(`SELECT body FROM role WHERE id=?`, id).Scan(&got); err != nil || got != want {
					t.Errorf("%s body=%q err=%v", id, got, err)
				}
			}
		})
	}
}

// A14-9: the dispatcher's duties are part of the shipped default (which an unedited built-in role resolves to, see
// TestOldRoleBodiesBecomeCurrentDefaults) and of the leader-dispatcher flow's dispatcher text, which replaces the body on delivery.
func TestDispatcherDutiesAreInTheDefaultAndTheFlowText(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	bodies := resolvedRoleBodies(t, s)
	flow, ok := teamFlowTemplate("leader-dispatcher")
	if !ok {
		t.Fatal("no leader-dispatcher flow")
	}
	for name, body := range map[string]string{"default body": bodies["dispatcher"], "flow text": flow.RoleTextOverrides["dispatcher"]} {
		for _, want := range []string{
			"goes to the leader as a proposal first", "never ask people through a worker",
			"list_recoveries and resolve_recovery", "more than about 30 minutes", "replace it right away",
			"through its own shell tool", "run_command only for long jobs",
			"as file:line", "check those citations before you pass it on", "when a citation does not hold",
			"accept test evidence only for the exact commit being accepted", "suite summary, not just the tail",
		} {
			if !strings.Contains(body, want) {
				t.Errorf("%s lacks %q", name, want)
			}
		}
	}
	if strings.Contains(bodies["leader"], "list_recoveries") {
		t.Error("the leader body gained the dispatcher's duties")
	}
}

// Migration 186 rewrites the unedited leader and dispatcher bodies that migration 184 wrote, and only those: an owner's edit stays,
// and a replay of the statement finds nothing left to change.
func TestRoleMarkerApprovalMigrationMovesOnlyUneditedBodies(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, lead, dispatcher, wantLead, wantDispatcher string
	}{
		{"unedited", councilLeadRoleBody, councilDispatcherRoleBody, priorCompactLeadRoleBody, priorCompactDispatcherRoleBody},
		{"edited leader", councilLeadRoleBody + " owner edit", councilDispatcherRoleBody, councilLeadRoleBody + " owner edit", priorCompactDispatcherRoleBody},
		{"edited dispatcher", councilLeadRoleBody, "owner dispatcher text", priorCompactLeadRoleBody, "owner dispatcher text"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			db, err := sql.Open("sqlite", sqliteDSN(filepath.Join(t.TempDir(), "marker186.sqlite")))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if err := migrateUpTo(ctx, db, 184); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`UPDATE role SET body=? WHERE id='role_leader_default'`, tc.lead); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`UPDATE role SET body=? WHERE id='role_dispatcher_default'`, tc.dispatcher); err != nil {
				t.Fatal(err)
			}
			if err := migrateUpTo(ctx, db, 186); err != nil {
				t.Fatal(err)
			}
			check := func(stage string) {
				t.Helper()
				for id, want := range map[string]string{"role_leader_default": tc.wantLead, "role_dispatcher_default": tc.wantDispatcher} {
					var got string
					if err := db.QueryRow(`SELECT body FROM role WHERE id=?`, id).Scan(&got); err != nil {
						t.Fatal(err)
					}
					if got != want {
						t.Fatalf("%s: %s body is not the expected one", stage, id)
					}
				}
			}
			check("after migration 186")
			if _, err := db.Exec(roleMarkerApprovalMigration()); err != nil {
				t.Fatal(err)
			}
			check("after a replay")
			if err := migrateUpTo(ctx, db, 191); err != nil {
				t.Fatal(err)
			}
			for id, want := range map[string]string{
				"role_leader_default":     strings.Replace(tc.wantLead, priorCompactLeadRoleBody, markerLeadRoleBody, 1),
				"role_dispatcher_default": strings.Replace(tc.wantDispatcher, priorCompactDispatcherRoleBody, markerDispatcherRoleBody, 1),
			} {
				var got string
				if err := db.QueryRow(`SELECT body FROM role WHERE id=?`, id).Scan(&got); err != nil || got != want {
					t.Fatalf("after migration 191: %s body mismatch: err=%v", id, err)
				}
			}
		})
	}
}
