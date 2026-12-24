package store

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

// The dispatcher-free researcher paragraph the leader-workers and
// leader-advisor flows use, checked as an exact sentence so it also proves the
// leader is not told to route implementation through a dispatcher it lacks.
const dispatcherFreeResearcherRule = `Research and planning questions you may give directly to a researcher: spawn it yourself with role_key only (from the role's pool), read its report and decide.`

// The leader-workers and leader-advisor flows offer the researcher: the
// leader spawns it into general, task rooms and research rooms, while a
// worker actor stays refused by the flow rule.
func TestLeaderAndAdvisorFlowsAllowResearcher(t *testing.T) {
	ctx := context.Background()
	for _, key := range []string{"leader-dispatcher", "leader-advisor-dispatcher"} {
		t.Run(key+" keeps the dispatcher researcher rule", func(t *testing.T) {
			flow, ok := teamFlowTemplate(key)
			if !ok {
				t.Fatalf("missing flow %s", key)
			}
			body := flow.RoleTextOverrides["leader"]
			if !strings.Contains(body, researcherRuleLead) {
				t.Errorf("%s leader override lacks researcherRuleLead", key)
			}
			if !strings.Contains(body, "Implementation work goes through the dispatcher.") {
				t.Errorf("%s leader override lacks the dispatcher sentence", key)
			}
		})
	}
	for _, key := range []string{"leader-workers", "leader-advisor"} {
		t.Run(key, func(t *testing.T) {
			flow, ok := teamFlowTemplate(key)
			if !ok {
				t.Fatalf("missing flow %s", key)
			}
			generalRule, generalOK := flowJoinRule(flow, "general")
			researchRule, researchOK := flowJoinRule(flow, "research")
			taskRule, taskOK := flowJoinRule(flow, "task")
			if !generalOK || !researchOK || !taskOK {
				t.Errorf("%s join rules: general=%v research=%v task=%v", key, generalOK, researchOK, taskOK)
			}
			if !flowAllows(generalRule.AllowedRoles, "researcher") || !flowAllows(researchRule.AllowedRoles, "leader") ||
				!flowAllows(researchRule.AllowedRoles, "researcher") || !flowAllows(taskRule.AllowedRoles, "researcher") {
				t.Errorf("%s researcher join rules: general=%+v research=%+v task=%+v", key, generalRule, researchRule, taskRule)
			}
			if flowAllows(researchRule.AllowedRoles, "advisor") != (key == "leader-advisor") {
				t.Errorf("%s research advisor membership: %+v", key, researchRule)
			}
			if !flowAllows(spawnRuleRoles(flow, "leader"), "researcher") {
				t.Errorf("%s leader cannot spawn researcher: %+v", key, flow.SpawnRules)
			}
			diagramResearcher := false
			for _, room := range flow.Diagram.Rooms {
				if room.Key == "general" && flowAllows(room.Roles, "researcher") {
					diagramResearcher = true
				}
			}
			if !diagramResearcher {
				t.Errorf("%s general diagram does not draw the researcher: %+v", key, flow.Diagram.Rooms)
			}
			body := flow.RoleTextOverrides["leader"]
			if !strings.Contains(body, dispatcherFreeResearcherRule) {
				t.Errorf("%s leader override lacks the dispatcher-free researcher rule", key)
			}
			if strings.Contains(body, "goes through the dispatcher") {
				t.Errorf("%s leader override tells the leader implementation goes through the dispatcher", key)
			}

			f := newMembersFixture(t)
			leader := f.agent(t, "flowlead", "role_leader_default", &f.home)
			worker := f.agent(t, "flowworker", "role_worker_default", &f.other)
			if _, err := f.s.ApplyTeamFlow(ctx, f.project.ID, f.alice, key, 0, nil); err != nil {
				t.Fatal(err)
			}
			var generalID string
			if err := f.s.db.QueryRow(`SELECT id FROM room WHERE project_id=? AND team_flow_room_key='general'`, f.project.ID).Scan(&generalID); err != nil {
				t.Fatal(err)
			}
			research, err := f.s.CreateRoom(ctx, Room{ProjectID: f.project.ID, ParentID: f.home.ID, Kind: "task", Purpose: RoomPurposeResearch, Title: "investigation", CreatedBy: "usr_test"})
			if err != nil {
				t.Fatal(err)
			}
			spawn := func(actorID, roomID, role, keyHash string) error {
				return f.s.Tx(ctx, func(tx *Tx) error {
					_, err := tx.SpawnAgent(SpawnInput{RoomID: roomID, ActorKind: "agent", ActorID: actorID, MachineID: "mch_members", Path: filepath.Join(f.project.Folder, "co"), RoleKey: role, Tool: "fake", Variant: "test", Model: "m", Provider: "p", KeyHash: keyHash, Reason: "testing deliberate staffing of this room"})
					return err
				})
			}
			if err := spawn(leader.ID, f.other.ID, "researcher", key+"_task_research"); err != nil {
				t.Errorf("%s leader spawn researcher in a task room: %v", key, err)
			}
			if err := spawn(leader.ID, generalID, "researcher", key+"_general_research"); err != nil {
				t.Errorf("%s leader spawn researcher in general: %v", key, err)
			}
			if err := spawn(leader.ID, research.ID, "researcher", key+"_research_room"); err != nil {
				t.Errorf("%s leader spawn researcher in a research room: %v", key, err)
			}
			if err := f.s.Tx(ctx, func(tx *Tx) error {
				return tx.flowActorMayTarget(f.project.ID, worker.ID, "researcher", "spawn")
			}); !errors.Is(err, ErrTeamFlowRule) {
				t.Fatalf("%s worker actor researcher spawn: %v, want TeamFlowRuleError", key, err)
			} else if !strings.Contains(err.Error(), "in the "+key+" flow a worker may not spawn agents") {
				t.Fatalf("%s worker actor refusal %q", key, err)
			}
		})
	}
}

// Migration 230 moves only unedited stored copies of the leader-workers and
// leader-advisor leader overrides onto the text with the dispatcher-free
// researcher rule; an owner's edit, a project-scoped copy and an existing
// archive row stay as they are, and a replay changes nothing.
func TestFlowResearcherMigrationMovesOnlyUneditedLeaderBodies(t *testing.T) {
	ctx := context.Background()
	oldA := councilFinalLeadRoleBody + "\n\n" + markerApprovalRuleLead + "\n\nGeneral is the shared room for project announcements and coordination. Keep task work in task rooms.\n\n" + resumeWorkerRule + "\n\n" + compactLeadGuidance
	oldC := councilFinalLeadRoleBody + "\n\n" + markerApprovalRuleLead + "\n\nConsult the advisor in advice before writing a plan for a non-trivial task, making a consequential decision about behavior, data, spend, or irreversible operations, after two failed attempts at the same problem, and before handing a large change to the human. Each consult must state the goal, current state, options considered, a concrete question, and relevant message IDs. Decide cosmetic and routine matters yourself. Report the advisor's input to the human only when it changed the plan. Ask for a review of the final handoff only when needed. General is the shared project room; keep task work in task rooms.\n\n" + resumeWorkerRule + "\n\n" + compactLeadGuidance
	newA := councilFinalLeadRoleBody + "\n\n" + markerApprovalRuleLead + "\n\nGeneral is the shared room for project announcements and coordination. Keep task work in task rooms.\n\n" + resumeWorkerRule + "\n\n" + dispatcherFreeResearcherRule + "\n\n" + compactLeadGuidance
	newC := councilFinalLeadRoleBody + "\n\n" + markerApprovalRuleLead + "\n\nConsult the advisor in advice before writing a plan for a non-trivial task, making a consequential decision about behavior, data, spend, or irreversible operations, after two failed attempts at the same problem, and before handing a large change to the human. Each consult must state the goal, current state, options considered, a concrete question, and relevant message IDs. Decide cosmetic and routine matters yourself. Report the advisor's input to the human only when it changed the plan. Ask for a review of the final handoff only when needed. General is the shared project room; keep task work in task rooms.\n\n" + resumeWorkerRule + "\n\n" + dispatcherFreeResearcherRule + "\n\n" + compactLeadGuidance
	for _, tc := range []struct {
		name, seeded, want string
	}{
		{"unedited leader-workers moves", oldA, newA},
		{"unedited leader-advisor moves", oldC, newC},
		{"edited leader-workers stays", oldA + " owner edit", oldA + " owner edit"},
		{"edited leader-advisor stays", oldC + " owner edit", oldC + " owner edit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := databaseAtVersion(t, filepath.Join(t.TempDir(), "flow-researcher-role.sqlite"), 229)
			defer db.Close()
			if _, err := db.Exec(`UPDATE role SET body=?,rev=1 WHERE id='role_leader_default' AND project_id IS NULL`, tc.seeded); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`INSERT INTO project(id,name,folder,created_at) VALUES ('prj_seed','seed','seed',?)`, timestamp()); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`INSERT INTO role(id,key,role_key,label,body,cardinality,project_id)
				VALUES ('role_leader_seed','leader-seed','leader','Leader copy',?,'singleton','prj_seed')`, tc.seeded); err != nil {
				t.Fatal(err)
			}
			var earlierArchive string
			if err := db.QueryRow(`SELECT body FROM builtin_role_body_archive WHERE role_id='role_leader_default'`).Scan(&earlierArchive); err != nil {
				t.Fatal(err)
			}
			if err := migrateUpTo(ctx, db, 230); err != nil {
				t.Fatal(err)
			}
			var got string
			if err := db.QueryRow(`SELECT body FROM role WHERE id='role_leader_default' AND project_id IS NULL`).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("migration 230 left body %q, want %q", got, tc.want)
			}
			var scoped string
			if err := db.QueryRow(`SELECT body FROM role WHERE id='role_leader_seed' AND project_id='prj_seed'`).Scan(&scoped); err != nil {
				t.Fatal(err)
			}
			if scoped != tc.seeded {
				t.Fatalf("migration 230 rewrote a project-scoped copy: %q", scoped)
			}
			var archived string
			if err := db.QueryRow(`SELECT body FROM builtin_role_body_archive WHERE role_id='role_leader_default'`).Scan(&archived); err != nil {
				t.Fatal(err)
			}
			if archived != earlierArchive {
				t.Fatalf("pre-existing archive row was overwritten: %q", archived)
			}
			var sqlText string
			for _, m := range migrations {
				if m.version == 230 {
					sqlText = m.sql
				}
			}
			if sqlText == "" {
				t.Fatal("migration 230 is not in the migrations list")
			}
			for i := 0; i < 2; i++ {
				if _, err := db.Exec(sqlText); err != nil {
					t.Fatalf("migration 230 replay: %v", err)
				}
			}
			var replayed string
			if err := db.QueryRow(`SELECT body FROM role WHERE id='role_leader_default' AND project_id IS NULL`).Scan(&replayed); err != nil {
				t.Fatal(err)
			}
			if replayed != tc.want {
				t.Fatalf("replay changed the migrated body: %q", replayed)
			}
			if err := db.QueryRow(`SELECT body FROM builtin_role_body_archive WHERE role_id='role_leader_default'`).Scan(&archived); err != nil || archived != earlierArchive {
				t.Fatalf("replay changed the archive row: %q %v", archived, err)
			}
		})
	}
}
