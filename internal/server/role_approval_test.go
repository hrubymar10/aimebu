package server

import (
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// roleApprovalFixture is a project with reviewer agents off, a lead that may spawn, and a fake pool for the reviewer role.
func roleApprovalFixture(t *testing.T) (*fixture, store.Agent, string) {
	t.Helper()
	f := newFixture(t)
	f.seed()
	lead, key := f.createToolAgent(t, "role_leader_default")
	seedFakePool(t, f, "reviewer")
	connectFakeSupervisor(t, f, map[string]string{lead.ID: key})
	if err := f.db.SetGlobalSettingValue(t.Context(), store.ReviewerAgentsGlobalKey, "0"); err != nil {
		t.Fatal(err)
	}
	return f, lead, key
}

func reviewerSpawn(f *fixture, requestKey, approvedBy string) map[string]any {
	out := map[string]any{"room_id": f.room.ID, "role_key": "reviewer", "request_key": requestKey}
	if approvedBy != "" {
		out["approved_by"] = approvedBy
	}
	return out
}

// A disabled role is refused without a person's approval, and the refusal names the marker to ask for.
func TestRoleApprovalRefusesADisabledRoleWithoutApproval(t *testing.T) {
	t.Parallel()
	f, _, key := roleApprovalFixture(t)
	text, failed := mcpToolCall(t, f, key, "spawn_agent", reviewerSpawn(f, "role-none", ""))
	if !failed || !strings.HasPrefix(text, "HTTP 409") || !strings.Contains(text, "reviewer_agents_disabled") ||
		!strings.Contains(text, "approve-role role=reviewer") {
		t.Fatalf("spawn without approval: failed=%v %s", failed, text)
	}
	// Free text approves nothing.
	_, free := personMessage(t, f, f.room.ID, "yes, go ahead and spawn the reviewer")
	text, failed = mcpToolCall(t, f, key, "spawn_agent", reviewerSpawn(f, "role-free", strconv.Itoa(int(free))))
	if !failed || !strings.Contains(text, "reviewer_agents_disabled") || !strings.Contains(text, "no approve-role marker line") {
		t.Fatalf("free text approval: failed=%v %s", failed, text)
	}
	// A marker for another role approves this one not.
	_, other := personMessage(t, f, f.room.ID, "approve-role role=worker")
	text, failed = mcpToolCall(t, f, key, "spawn_agent", reviewerSpawn(f, "role-other", strconv.Itoa(int(other))))
	if !failed || !strings.Contains(text, "reviewer_agents_disabled") || !strings.Contains(text, "approves role worker, not reviewer") {
		t.Fatalf("marker of another role: failed=%v %s", failed, text)
	}
}

// A person's marker opens the role for one spawn, leading @mentions ignored, and the card records the approving message.
func TestRoleApprovalAllowsADisabledRoleWithAPersonsMarker(t *testing.T) {
	t.Parallel()
	f, _, key := roleApprovalFixture(t)
	id, _ := personMessage(t, f, f.room.ID, "@zeno approve-role role=Reviewer")
	card := spawnViaTool(t, f, key, reviewerSpawn(f, "role-ok", id))
	if card.RoleKey != "reviewer" || card.ApprovedBy != id {
		t.Fatalf("card role=%q approved_by=%q, want reviewer %q", card.RoleKey, card.ApprovedBy, id)
	}
	// The approval is for this project's role only: the setting is still off, and a spawn without it is refused again.
	if text, failed := mcpToolCall(t, f, key, "spawn_agent", reviewerSpawn(f, "role-again", "")); !failed || !strings.Contains(text, "reviewer_agents_disabled") {
		t.Fatalf("spawn after the approved one: failed=%v %s", failed, text)
	}
	// An approval older than 24 hours expires.
	if _, err := f.exec(`UPDATE message SET created_at=? WHERE id=?`, time.Now().UTC().Add(-48*time.Hour).Format(time.RFC3339Nano), id); err != nil {
		t.Fatal(err)
	}
	if text, failed := mcpToolCall(t, f, key, "spawn_agent", reviewerSpawn(f, "role-old", id)); !failed || !strings.Contains(text, "expired after 24 hours") {
		t.Fatalf("expired approval: failed=%v %s", failed, text)
	}
}

// A marker an agent wrote approves nothing.
func TestRoleApprovalRefusesAnAgentWrittenMarker(t *testing.T) {
	t.Parallel()
	f, lead, key := roleApprovalFixture(t)
	message, err := f.db.InsertMessage(t.Context(), store.Message{RoomID: f.room.ID, AuthorKind: "agent", AuthorID: lead.ID, Body: "approve-role role=reviewer"})
	if err != nil {
		t.Fatal(err)
	}
	text, failed := mcpToolCall(t, f, key, "spawn_agent", reviewerSpawn(f, "role-agent", message.ID))
	if !failed || !strings.Contains(text, "reviewer_agents_disabled") || !strings.Contains(text, "not a message written by a person") {
		t.Fatalf("agent-written marker: failed=%v %s", failed, text)
	}
}

// A standing approval keeps approving past 24 hours until it is revoked.
func TestRoleApprovalStandingApproval(t *testing.T) {
	t.Parallel()
	f, _, key := roleApprovalFixture(t)
	id, _ := personMessage(t, f, f.room.ID, "approve-role role=reviewer standing=true")
	// standing=true on a message that is not a standing approval is refused.
	if text, failed := mcpToolCall(t, f, key, "spawn_agent", reviewerSpawn(f, "role-st-0", id)); !failed || !strings.Contains(text, "standing") ||
		!strings.Contains(text, "approve-role role=reviewer standing=true") {
		t.Fatalf("standing marker without the grant: failed=%v %s", failed, text)
	}
	grant := f.request(http.MethodPost, "/api/messages/"+id+"/standing-approval", map[string]any{}, true)
	grant.Body.Close()
	if grant.StatusCode != 200 {
		t.Fatalf("grant: %d", grant.StatusCode)
	}
	if _, err := f.exec(`UPDATE message SET created_at=? WHERE id=?`, time.Now().UTC().Add(-48*time.Hour).Format(time.RFC3339Nano), id); err != nil {
		t.Fatal(err)
	}
	card := spawnViaTool(t, f, key, reviewerSpawn(f, "role-st-1", id))
	if card.ApprovedByScope != "standing" {
		t.Fatalf("card scope=%q", card.ApprovedByScope)
	}
	revoke := f.request(http.MethodPost, "/api/messages/"+id+"/revoke-approval", map[string]any{}, true)
	revoke.Body.Close()
	if revoke.StatusCode != 200 {
		t.Fatalf("revoke: %d", revoke.StatusCode)
	}
	if text, failed := mcpToolCall(t, f, key, "spawn_agent", reviewerSpawn(f, "role-st-2", id)); !failed || !strings.Contains(text, "revoked") {
		t.Fatalf("revoked approval: failed=%v %s", failed, text)
	}
}
