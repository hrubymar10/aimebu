package store

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// A team_flow_rule refusal must name what the caller can do instead: the roles
// its flow lets it spawn and the rooms each may join, or the roles the target
// room admits.
func TestFlowSpawnRuleDetailNamesAllowedRolesAndRooms(t *testing.T) {
	workers, _ := teamFlowTemplate("leader-workers")
	detail := flowSpawnRuleDetail(workers, "leader", "dispatcher")
	for _, want := range []string{"leader-workers", "worker", "reviewer", "researcher", "general or task rooms", "dispatcher is not available in this project's flow; the project owner chooses the flow"} {
		if !strings.Contains(detail, want) {
			t.Fatalf("spawn refusal %q misses %q", detail, want)
		}
	}
	if strings.Contains(detail, "needs the ") {
		t.Fatalf("spawn refusal %q names a flow change the caller cannot make", detail)
	}
	dispatcher, _ := teamFlowTemplate("leader-dispatcher")
	detail = flowSpawnRuleDetail(dispatcher, "dispatcher", "leader")
	for _, want := range []string{"worker", "reviewer", "researcher", "no flow lets a dispatcher spawn leader"} {
		if !strings.Contains(detail, want) {
			t.Fatalf("spawn refusal %q misses %q", detail, want)
		}
	}
}

func TestFlowAgentToolRefusalsNameTheAction(t *testing.T) {
	flow, _ := teamFlowTemplate("leader-dispatcher")
	for _, action := range []string{
		"stop", "resume", "pause", "compact", "set the role of", "message", "read output from",
	} {
		t.Run(action, func(t *testing.T) {
			detail := flowActionRuleDetail(flow, "leader", "worker", action)
			for _, want := range []string{
				"leader-dispatcher", "a leader may not " + action + " workers",
				"a dispatcher may " + action + " workers",
			} {
				if !strings.Contains(detail, want) {
					t.Fatalf("%q misses %q", detail, want)
				}
			}
			if strings.Contains(detail, "spawn") {
				t.Fatalf("%q describes spawning instead of %s", detail, action)
			}
		})
	}
}

func TestFlowJoinRuleDetailNamesTheRoomsAdmittedRoles(t *testing.T) {
	dispatcher, _ := teamFlowTemplate("leader-dispatcher")
	detail := flowJoinRuleDetail(dispatcher, "research", "worker")
	for _, want := range []string{"leader-dispatcher", "worker", "a research room", "leader, dispatcher, researcher"} {
		if !strings.Contains(detail, want) {
			t.Fatalf("join refusal %q misses %q", detail, want)
		}
	}
	detail = flowJoinRefusalDetail("leader-workers", "advice", "worker")
	if !strings.Contains(detail, "no advice rooms") {
		t.Fatalf("join refusal %q misses the no-such-room case", detail)
	}
	detail = flowJoinRefusalDetail("unknown-flow", "task", "worker")
	if detail != "this team flow does not allow that role in this room" {
		t.Fatalf("unknown flow refusal %q", detail)
	}
}

// The typed refusal keeps every errors.Is(ErrTeamFlowRule) check working.
func TestTeamFlowRuleErrorWrapsTheSentinel(t *testing.T) {
	err := &TeamFlowRuleError{Detail: "in the leader-workers flow a leader may spawn worker"}
	if err.Error() != "in the leader-workers flow a leader may spawn worker" {
		t.Fatalf("Error() = %q", err.Error())
	}
	if err.Unwrap() != ErrTeamFlowRule {
		t.Fatal("Unwrap lost the sentinel")
	}
}

// set_role goes through the same flow checks: a role the flow does not offer
// the actor, or one whose rooms the agent's rooms do not admit, answers the
// typed refusal with its detail, not the bare sentinel.
func TestSetRoleRefusalNamesTheFlowRule(t *testing.T) {
	s, _, _, worker, lead := wakeFixture(t)
	insertDispatcherRole(t, s)
	if _, err := s.db.Exec(`INSERT OR REPLACE INTO role(id,key,label,body,role_key) VALUES ('role_researcher','researcher','Researcher','research','researcher')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE project SET team_flow_key='leader-workers' WHERE name='wake'`); err != nil {
		t.Fatal(err)
	}
	// The lead needs the spawn capability for authorizeSpawnActor under a flow,
	// and the flow's spawn rules name the actor role "leader": repoint the lead
	// agent at the seeded global leader role (role_key 'leader', cap_can_spawn).
	if _, err := s.db.Exec(`UPDATE role SET cap_can_spawn=1 WHERE id='role_leader_default'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET role_id='role_leader_default' WHERE id=?`, lead.ID); err != nil {
		t.Fatal(err)
	}
	var rev int64
	if err := s.db.QueryRow(`SELECT desired_rev FROM agent WHERE id=?`, worker.ID).Scan(&rev); err != nil {
		t.Fatal(err)
	}
	var card AgentCard
	err := s.Tx(context.Background(), func(tx *Tx) error {
		var err error
		card, err = tx.SetAgentRoleAsTool(worker.ID, lead.ID, "dispatcher", rev)
		return err
	})
	var flowRule *TeamFlowRuleError
	if !errors.As(err, &flowRule) {
		t.Fatalf("set_role to a role the flow does not offer: %v, want a TeamFlowRuleError", err)
	}
	for _, want := range []string{"leader-workers", "a leader may not set the role of dispatchers", "this flow does not allow that action for dispatchers"} {
		if !strings.Contains(flowRule.Detail, want) {
			t.Fatalf("set_role refusal %q misses %q", flowRule.Detail, want)
		}
	}
	if strings.Contains(flowRule.Detail, "spawn") {
		t.Fatalf("set_role refusal describes spawning: %q", flowRule.Detail)
	}
	_ = card
}
