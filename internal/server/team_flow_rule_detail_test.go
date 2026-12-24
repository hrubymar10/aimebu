package server

import (
	"net/http"
	"strings"
	"testing"
)

// A team_flow_rule refusal must name what the caller can do instead: the roles
// its flow lets it spawn and the rooms each may join.
func TestTeamFlowRuleRefusalNamesAllowedRoles(t *testing.T) {
	f := newFixture(t)
	f.seed()
	lead, key := f.createToolAgent(t, "role_leader_default")
	resp := f.request(http.MethodPut, "/api/projects/"+f.project.ID+"/team-flow", map[string]any{"key": "leader-workers", "rev": 0}, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("apply leader-workers flow: %d", resp.StatusCode)
	}
	resp.Body.Close()
	seedFakePool(t, f, "dispatcher")
	connectFakeSupervisor(t, f, map[string]string{lead.ID: key})
	general := generalRoom(t, f)
	args := map[string]any{"room_id": general.ID, "role_key": "dispatcher", "tool": "fake", "variant": "test",
		"model": "test", "reason": "a dispatcher in the workers flow", "request_key": "tfr-1"}
	text, failed := mcpToolCall(t, f, key, "spawn_agent", args)
	if !failed || !strings.Contains(text, "team_flow_rule") ||
		!strings.Contains(text, "worker") || !strings.Contains(text, "reviewer") || !strings.Contains(text, "researcher") ||
		!strings.Contains(text, "dispatcher is not available in this project's flow; the project owner chooses the flow") {
		t.Fatalf("refusal does not name the allowed roles: failed=%v %s", failed, text)
	}
}
