package store

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func resultAgent(result TeamSetupResult, role string) string {
	for _, agent := range result.Agents {
		if agent.Role == role {
			return agent.AgentID
		}
	}
	return ""
}

func flowRoomIDByKey(t *testing.T, s *Store, projectID, key string) string {
	t.Helper()
	var id string
	if err := s.db.QueryRow(`SELECT id FROM room WHERE project_id=? AND team_flow_room_key=? AND lifecycle='open' ORDER BY created_at,id LIMIT 1`, projectID, key).Scan(&id); err != nil {
		t.Fatalf("room %s: %v", key, err)
	}
	return id
}

func roomJoined(t *testing.T, s *Store, roomID, agentID string) bool {
	t.Helper()
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM room_member WHERE room_id=? AND member_kind='agent' AND member_id=? AND left_at IS NULL`, roomID, agentID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n != 0
}

func combinedSetupFixture(t *testing.T) (*membersFixture, TeamSetupResult) {
	t.Helper()
	f := newMembersFixture(t)
	ctx := context.Background()
	target := TeamSetupTarget{MachineID: "mch_members", Path: f.project.Folder, Tool: "fake", Variant: "test", Model: "test", Provider: "fake"}
	in := TeamSetupInput{FlowKey: "leader-advisor-dispatcher", Leader: target, Dispatcher: &target, Advisor: &target}
	var result TeamSetupResult
	if err := f.s.Tx(ctx, func(tx *Tx) error {
		var err error
		result, err = tx.CreateTeamSetup(f.project.ID, f.alice, in)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return f, result
}

func TestCombinedFlowTemplateAndSetup(t *testing.T) {
	templates := TeamFlowTemplates()
	if len(templates) != 5 {
		t.Fatalf("template count: %d", len(templates))
	}
	var combined TeamFlowTemplate
	for i, template := range templates {
		if template.Key == "leader-advisor-dispatcher" {
			combined = template
			if i != 3 {
				t.Fatalf("combined template index %d, want 3", i)
			}
		}
	}
	if combined.Label != "Leader, advisor and dispatcher" || templates[4].Key != "custom" {
		t.Fatalf("template order/labels: %+v", templates)
	}
	if !flowAllows(combined.CoreRoles, "leader") || !flowAllows(combined.CoreRoles, "dispatcher") || !flowAllows(combined.CoreRoles, "advisor") || len(combined.CoreRoles) != 3 {
		t.Fatalf("core roles: %+v", combined.CoreRoles)
	}
	if !flowAllows(combined.GrantRoles, "leader") || !flowAllows(combined.GrantRoles, "dispatcher") || flowAllows(combined.GrantRoles, "advisor") {
		t.Fatalf("grant roles: %+v", combined.GrantRoles)
	}
	wantRooms := []string{"home", "routing", "advice", "general"}
	if len(combined.Rooms) != len(wantRooms) {
		t.Fatalf("rooms: %+v", combined.Rooms)
	}
	for i, key := range wantRooms {
		if combined.Rooms[i].Key != key {
			t.Fatalf("room %d: %+v", i, combined.Rooms[i])
		}
		if (key == "routing" || key == "advice") && !combined.Rooms[i].Restricted {
			t.Fatalf("%s must be restricted", key)
		}
	}
	if body := combined.RoleTextOverrides["leader"]; !strings.Contains(body, "Each dispatcher works only in its own track and escalates blockers and decisions to you in its own routing room") || !strings.Contains(body, "Only you may consult the advisor; dispatchers and workers cannot") || !strings.Contains(body, leadSafety) || !strings.Contains(body, roleCommunication) {
		t.Fatalf("combined leader override missing required text")
	}
	if body := combined.RoleTextOverrides["advisor"]; !strings.Contains(body, "Only the leader consults you; dispatchers and workers cannot, and you stay out of routing, general and task rooms.") || !strings.Contains(body, roleSafety) || !strings.Contains(body, roleCommunication) {
		t.Fatalf("combined advisor override missing required text")
	}
	for _, rule := range combined.JoinRules {
		if rule.RoomKind == "general" && flowAllows(rule.AllowedRoles, "advisor") {
			t.Fatal("the advisor must not join general in the combined flow")
		}
	}
	for _, room := range combined.Diagram.Rooms {
		if room.Key == "general" && flowAllows(room.Roles, "advisor") {
			t.Fatal("the combined diagram must not draw the advisor in general")
		}
	}
	if body := flowMigrationNotice("leader-workers", "leader-advisor-dispatcher", "leader", false, true); !strings.Contains(body, "The team flow changed from leader-workers to leader-advisor-dispatcher for your leader role. You remain the project leader. Use home, routing and advice; the dispatchers manage task rooms and only you consult the advisor.") {
		t.Fatalf("combined leader migration notice: %q", body)
	}

	f, result := combinedSetupFixture(t)
	ctx := context.Background()
	if len(result.Agents) != 3 || result.Agents[0].Role != "leader" || result.Agents[1].Role != "dispatcher" || result.Agents[2].Role != "advisor" {
		t.Fatalf("setup agents: %+v", result.Agents)
	}
	if len(result.CreatedRooms) != 3 {
		t.Fatalf("setup created rooms: %+v", result.CreatedRooms)
	}
	leader, dispatcher, advisor := result.Agents[0].AgentID, result.Agents[1].AgentID, result.Agents[2].AgentID
	rooms := map[string]string{"home": f.home.ID, "task": f.other.ID}
	for _, room := range result.CreatedRooms {
		rooms[room.TeamFlowRoomKey] = room.ID
		if (room.TeamFlowRoomKey == "routing" || room.TeamFlowRoomKey == "advice") && !room.Restricted {
			t.Fatalf("%s must be restricted: %+v", room.TeamFlowRoomKey, room)
		}
	}
	for _, key := range []string{"routing", "advice", "general"} {
		if rooms[key] == "" {
			t.Fatalf("missing setup room %s", key)
		}
	}
	for _, room := range []string{"home", "routing", "advice", "general"} {
		if !roomJoined(t, f.s, rooms[room], leader) {
			t.Fatalf("leader missing from %s", room)
		}
	}
	if roomJoined(t, f.s, rooms["task"], leader) {
		t.Fatal("leader auto-joined a pre-existing task room")
	}
	for _, room := range []string{"routing", "general"} {
		if !roomJoined(t, f.s, rooms[room], dispatcher) {
			t.Fatalf("dispatcher missing from %s", room)
		}
	}
	for _, room := range []string{"home", "advice", "task"} {
		if roomJoined(t, f.s, rooms[room], dispatcher) {
			t.Fatalf("dispatcher unexpectedly joined %s", room)
		}
	}
	if !roomJoined(t, f.s, rooms["advice"], advisor) {
		t.Fatal("advisor missing from advice")
	}
	for _, room := range []string{"home", "routing", "general", "task"} {
		if roomJoined(t, f.s, rooms[room], advisor) {
			t.Fatalf("advisor unexpectedly joined %s", room)
		}
	}
	if metered, err := meteredLiveAgents(ctx, f.s.db, f.project.ID, "", "leader-advisor-dispatcher"); err != nil || metered != 0 {
		t.Fatalf("core roles counted against max_live_agents: %d %v", metered, err)
	}
	for _, tc := range []struct {
		name, room, agent string
	}{
		{"leader task", rooms["task"], leader},
		{"dispatcher advice", rooms["advice"], dispatcher},
		{"advisor routing", rooms["routing"], advisor},
		{"advisor general", rooms["general"], advisor},
	} {
		err := f.s.AddMember(ctx, tc.room, "agent", tc.agent)
		var rule *TeamFlowRuleError
		if !errors.As(err, &rule) {
			t.Fatalf("%s: %v, want team_flow_rule", tc.name, err)
		}
	}
	if _, err := f.s.db.Exec(`UPDATE agent SET desired='active',observed='idle' WHERE id=?`, dispatcher); err != nil {
		t.Fatal(err)
	}
	var task Room
	if err := f.s.Tx(ctx, func(tx *Tx) error {
		var err error
		task, err = tx.CreateTaskRoomAsTool(dispatcher, f.project.ID, "", "track one", RoomPurposeTask)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if task.ParentID != f.home.ID {
		t.Fatalf("task parent %q, want home %q", task.ParentID, f.home.ID)
	}
	if !roomJoined(t, f.s, task.ID, dispatcher) {
		t.Fatal("dispatcher not seated in its task room")
	}
	if roomJoined(t, f.s, task.ID, leader) || roomJoined(t, f.s, task.ID, advisor) {
		t.Fatal("leader or advisor joined the dispatcher's task room")
	}
	var workerID string
	if err := f.s.Tx(ctx, func(tx *Tx) error {
		card, err := tx.SpawnAgent(SpawnInput{RoomID: task.ID, ActorKind: "agent", ActorID: dispatcher, MachineID: "mch_members", Path: f.project.Folder, Slug: "trackworker", RoleKey: "worker", Tool: "fake", Variant: "test", Model: "test", Provider: "fake", KeyHash: "track_hash", Reason: "test the dispatcher track"})
		workerID = card.ID
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if metered, err := meteredLiveAgents(ctx, f.s.db, f.project.ID, "", "leader-advisor-dispatcher"); err != nil || metered != 1 {
		t.Fatalf("only the worker should count: %d %v", metered, err)
	}
	var owner string
	if err := f.s.db.QueryRow(`SELECT COALESCE(assigner_agent_id,'') FROM agent WHERE id=?`, workerID).Scan(&owner); err != nil || owner != dispatcher {
		t.Fatalf("worker owner %q, want dispatcher %q (%v)", owner, dispatcher, err)
	}

	// Only the project leader may consult the advisor.
	for _, tc := range []struct {
		name, caller string
	}{
		{"dispatcher", dispatcher},
		{"worker", workerID},
	} {
		err := f.s.Tx(ctx, func(tx *Tx) error {
			_, err := tx.DMAgentAsTool(tc.caller, advisor, "please advise", true)
			return err
		})
		const wantRefusal = "only the project leader may consult the advisor; bring the question to the leader instead"
		if err == nil || !strings.Contains(err.Error(), wantRefusal) {
			t.Fatalf("%s consult advisor: %v, want %q", tc.name, err, wantRefusal)
		}
		if got := AgentDMRefusalText(err); got != wantRefusal || !IsAgentDMRefusal(got) {
			t.Fatalf("%s refusal text: %q", tc.name, got)
		}
	}

	// The combined template rejects missing and extra core targets.
	baseTarget := TeamSetupTarget{MachineID: "mch_members", Tool: "fake", Model: "test"}
	wrong := TeamSetupInput{FlowKey: "leader-advisor-dispatcher", Leader: baseTarget}
	if err := validateTeamSetupShape(wrong); !errors.Is(err, ErrTeamSetupInvalid) || !strings.Contains(err.Error(), "dispatcher required for this flow") {
		t.Fatalf("missing dispatcher: %v", err)
	}
	wrong.Dispatcher = &baseTarget
	if err := validateTeamSetupShape(wrong); !errors.Is(err, ErrTeamSetupInvalid) || !strings.Contains(err.Error(), "advisor required for this flow") {
		t.Fatalf("missing advisor: %v", err)
	}
	wrong = TeamSetupInput{FlowKey: "leader-advisor", Leader: baseTarget, Dispatcher: &baseTarget}
	if err := validateTeamSetupShape(wrong); !errors.Is(err, ErrTeamSetupInvalid) || !strings.Contains(err.Error(), "dispatcher is not used in this flow") {
		t.Fatalf("extra dispatcher: %v", err)
	}
}

func TestCombinedFlowMigrationFromSingleRoleFlows(t *testing.T) {
	for _, from := range []string{"leader-workers", "leader-dispatcher", "leader-advisor"} {
		t.Run(from, func(t *testing.T) {
			f, setup := flowMigrationFixture(t, from)
			ctx := context.Background()
			leaderID := resultAgent(setup, "leader")
			if leaderID == "" {
				t.Fatal("setup leader missing")
			}
			// A leader task-room seat in the advisor flow is a conflict for the combined flow.
			if from == "leader-advisor" {
				if err := f.s.AddMember(ctx, f.other.ID, "agent", leaderID); err != nil {
					t.Fatal(err)
				}
			}
			target := &TeamSetupTarget{MachineID: "mch_members", Path: f.project.Folder, Tool: "fake", Variant: "test", Model: "test", Provider: "fake"}
			in := TeamFlowMigrationInput{FlowKey: "leader-advisor-dispatcher", FlowRev: setup.Flow.Rev}
			switch from {
			case "leader-workers":
				in.Dispatcher, in.Advisor = target, target
			case "leader-dispatcher":
				in.Advisor = target
			case "leader-advisor":
				in.Dispatcher = target
			}
			planWithoutTarget, err := f.s.PreviewTeamFlowMigration(ctx, f.project.ID, f.alice, TeamFlowMigrationInput{FlowKey: "leader-advisor-dispatcher", FlowRev: setup.Flow.Rev})
			if err != nil || planWithoutTarget.CanApply {
				t.Fatalf("plan without new-role targets: %+v %v", planWithoutTarget, err)
			}
			preview, err := f.s.PreviewTeamFlowMigration(ctx, f.project.ID, f.alice, in)
			if err != nil {
				t.Fatal(err)
			}
			if !preview.CanApply {
				t.Fatalf("preview cannot apply: %+v", preview)
			}
			hasNew := map[string]bool{}
			for _, role := range preview.Roles {
				if role.Status == "new" {
					hasNew[role.RoleKey] = true
				}
				if role.Agents == nil {
					t.Fatalf("role %s agents nil", role.RoleKey)
				}
			}
			if from == "leader-workers" && (!hasNew["dispatcher"] || !hasNew["advisor"]) {
				t.Fatalf("A->D new roles: %+v", hasNew)
			}
			if from == "leader-dispatcher" && (hasNew["dispatcher"] || !hasNew["advisor"]) {
				t.Fatalf("B->D new roles: %+v", hasNew)
			}
			if from == "leader-advisor" && (!hasNew["dispatcher"] || hasNew["advisor"]) {
				t.Fatalf("C->D new roles: %+v", hasNew)
			}
			if from == "leader-advisor" {
				advisorID := resultAgent(setup, "advisor")
				if advisorID == "" {
					t.Fatal("setup advisor missing")
				}
				generalID := flowRoomIDByKey(t, f.s, f.project.ID, "general")
				foundLeader, foundAdvisor := false, false
				for _, conflict := range preview.Conflicts {
					if conflict.AgentID == leaderID && conflict.RoomID == f.other.ID {
						foundLeader = true
					}
					if conflict.AgentID == advisorID && conflict.RoomID == generalID {
						foundAdvisor = true
					}
				}
				if !foundLeader || !foundAdvisor {
					t.Fatalf("C->D preview conflicts missing leader task room or advisor general: %+v", preview.Conflicts)
				}
				in.RemoveMemberships = []FlowRemoval{{AgentID: leaderID, RoomID: f.other.ID}, {AgentID: advisorID, RoomID: generalID}}
			}
			if err := f.s.Tx(ctx, func(tx *Tx) error {
				_, err := tx.BeginTeamFlowMigration(f.project.ID, f.alice, in)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := f.s.AdvanceTeamFlowMigrations(ctx); err != nil {
				t.Fatal(err)
			}
			if from == "leader-advisor" && roomJoined(t, f.s, f.other.ID, leaderID) {
				t.Fatal("leader task-room membership was not removed in C->D")
			}
			var liveAdvisor string
			if err := f.s.db.QueryRow(`SELECT a.id FROM agent a JOIN role r ON r.id=a.role_id WHERE a.project_id=? AND r.role_key='advisor' AND a.revoked_at IS NULL AND a.desired='active' ORDER BY a.id LIMIT 1`, f.project.ID).Scan(&liveAdvisor); err != nil {
				t.Fatalf("live advisor after %s->D: %v", from, err)
			}
			if !roomJoined(t, f.s, flowRoomIDByKey(t, f.s, f.project.ID, "advice"), liveAdvisor) {
				t.Fatalf("%s->D advisor not in advice", from)
			}
			if roomJoined(t, f.s, flowRoomIDByKey(t, f.s, f.project.ID, "general"), liveAdvisor) {
				t.Fatalf("%s->D advisor remains in general", from)
			}
			if _, err := f.s.db.Exec(`UPDATE agent SET desired='active',observed='idle' WHERE project_id=?`, f.project.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := f.s.AdvanceTeamFlowMigrations(ctx); err != nil {
				t.Fatal(err)
			}
			progress, err := f.s.TeamFlowMigrationProgress(ctx, f.project.ID, f.alice)
			if err != nil || progress.State != "done" {
				t.Fatalf("migration progress: %+v %v", progress, err)
			}
			state, err := f.s.TeamFlowState(ctx, f.project.ID, f.alice)
			if err != nil || state.Key != "leader-advisor-dispatcher" || state.Rev != setup.Flow.Rev+1 {
				t.Fatalf("state: %+v %v", state, err)
			}
			if flowRoomIDByKey(t, f.s, f.project.ID, "routing") == "" || flowRoomIDByKey(t, f.s, f.project.ID, "advice") == "" {
				t.Fatal("combined rooms missing after migration")
			}
			for _, role := range []string{"dispatcher", "advisor"} {
				var live int
				if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM agent a JOIN role r ON r.id=a.role_id WHERE a.project_id=? AND r.role_key=? AND a.revoked_at IS NULL AND a.desired='active'`, f.project.ID, role).Scan(&live); err != nil || live != 1 {
					t.Fatalf("%s live after migration: %d %v", role, live, err)
				}
			}
			homeMessages, err := f.s.ListMessagesAfter(ctx, f.home.ID, 0)
			if err != nil {
				t.Fatal(err)
			}
			leaderNotice := false
			for _, message := range homeMessages {
				if strings.Contains(message.Body, "You remain the project leader. Use home, routing and advice; the dispatchers manage task rooms and only you consult the advisor.") {
					leaderNotice = true
				}
			}
			if !leaderNotice {
				t.Fatal("combined leader migration notice missing from home")
			}
		})
	}
}

func TestCombinedFlowDispatcherFailoverToLead(t *testing.T) {
	f, setup := flowMigrationFixture(t, "leader-advisor-dispatcher")
	ctx := context.Background()
	leaderID, dispatcherID := resultAgent(setup, "leader"), resultAgent(setup, "dispatcher")
	if leaderID == "" || dispatcherID == "" || resultAgent(setup, "advisor") == "" {
		t.Fatalf("setup agents: %+v", setup.Agents)
	}
	if _, err := f.s.db.Exec(`UPDATE agent SET desired='active',observed='idle' WHERE id=?`, dispatcherID); err != nil {
		t.Fatal(err)
	}
	var task Room
	if err := f.s.Tx(ctx, func(tx *Tx) error {
		var err error
		task, err = tx.CreateTaskRoomAsTool(dispatcherID, f.project.ID, "", "track failover", RoomPurposeTask)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var workerID string
	if err := f.s.Tx(ctx, func(tx *Tx) error {
		card, err := tx.SpawnAgent(SpawnInput{RoomID: task.ID, ActorKind: "agent", ActorID: dispatcherID, MachineID: "mch_members", Path: f.project.Folder, Slug: "failworker", RoleKey: "worker", Tool: "fake", Variant: "test", Model: "test", Provider: "fake", KeyHash: "fail_hash", Reason: "test combined failover"})
		workerID = card.ID
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE agent SET desired='active',observed='idle' WHERE id=?`, leaderID); err != nil {
		t.Fatal(err)
	}
	var rev int64
	if err := f.s.db.QueryRow(`SELECT desired_rev FROM agent WHERE id=?`, dispatcherID).Scan(&rev); err != nil {
		t.Fatal(err)
	}
	if err := f.s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.setAgentDesired(dispatcherID, "user", f.alice, "stopped", rev, false, false)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var taskOwner, workerOwner, workerDesired string
	if err := f.s.db.QueryRow(`SELECT COALESCE(assigner_agent_id,'') FROM room WHERE id=?`, task.ID).Scan(&taskOwner); err != nil {
		t.Fatal(err)
	}
	if err := f.s.db.QueryRow(`SELECT COALESCE(assigner_agent_id,''),desired FROM agent WHERE id=?`, workerID).Scan(&workerOwner, &workerDesired); err != nil {
		t.Fatal(err)
	}
	// The no-move failover keeps the track with the stopped dispatcher: the
	// task room and the worker stay owned by it and the worker stays active;
	// only the lead's acting authority, the notice and the audit event move.
	if taskOwner != dispatcherID || workerOwner != dispatcherID {
		t.Fatalf("failover owners task=%q worker=%q, want kept %q", taskOwner, workerOwner, dispatcherID)
	}
	if workerDesired != "active" {
		t.Fatalf("worker desired after failover: %q", workerDesired)
	}
	var noticeNotes int
	if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM note n JOIN message m ON m.id=n.message_id WHERE n.agent_id=? AND n.wake_reason='dispatcher_failover' AND m.room_id=?`, leaderID, f.home.ID).Scan(&noticeNotes); err != nil {
		t.Fatal(err)
	}
	if noticeNotes == 0 {
		t.Fatal("failover notice was not sent to the lead")
	}
	var events int
	if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE project_id=? AND kind='dispatcher_failover' AND agent_id=?`, f.project.ID, dispatcherID).Scan(&events); err != nil || events == 0 {
		t.Fatalf("failover event missing: %d %v", events, err)
	}
}

func TestAdvisorTextsKeepGeneralOnlyWhereJoined(t *testing.T) {
	const wakeGeneral = "Wake and answer when someone addresses you in advice, general, or home, or when a human sends you a direct message."
	const wakeAdviceOnly = "Wake and answer when someone addresses you in advice or home, or when a human sends you a direct message."
	var advised, combined TeamFlowTemplate
	for _, template := range TeamFlowTemplates() {
		switch template.Key {
		case "leader-advisor":
			advised = template
		case "leader-advisor-dispatcher":
			combined = template
		}
	}
	t.Run("leader-advisor advisor wake clause", func(t *testing.T) {
		body := advised.RoleTextOverrides["advisor"]
		if !strings.HasPrefix(body, "You are the project advisor. "+wakeGeneral+" ") || body != advisorRoleBody+"\n\n"+roleSafety+"\n\n"+roleCommunication {
			t.Fatalf("leader-advisor advisor role body: %q", body)
		}
	})
	t.Run("leader-advisor-dispatcher advisor wake clause", func(t *testing.T) {
		body := combined.RoleTextOverrides["advisor"]
		if !strings.HasPrefix(body, "You are the project advisor. "+wakeAdviceOnly+" ") || strings.Contains(body, wakeGeneral) {
			t.Fatalf("leader-advisor-dispatcher advisor wake clause: %q", body)
		}
	})
	for _, tc := range []struct{ name, flowKey, want string }{
		{"leader-advisor advisor notice", "leader-advisor", "The team flow changed from leader-workers to leader-advisor for your advisor role. Report to the leader in advice. Use advice and general for consultation."},
		{"leader-advisor-dispatcher advisor notice", "leader-advisor-dispatcher", "The team flow changed from leader-workers to leader-advisor-dispatcher for your advisor role. Report to the leader in advice. Use advice for consultation."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			notice := flowMigrationNotice("leader-workers", tc.flowKey, "advisor", false, true)
			head := strings.SplitN(notice, "\n\n", 2)[0]
			if head != tc.want {
				t.Fatalf("notice head = %q, want %q", head, tc.want)
			}
		})
	}
}
