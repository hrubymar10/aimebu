package server

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// A successful grant or revoke posts one system confirmation in the approval
// message's room, in the same transaction, and the confirmation wakes the
// agents the approval message mentions or replies to — or the room's lead when
// it names neither — so a waiting agent learns the grant is saved. A refused
// or repeated grant posts nothing.

func confirmationCount(t *testing.T, f *fixture, roomID, like string) int {
	t.Helper()
	var count int
	if err := f.db.DoctorReadDB().QueryRowContext(t.Context(),
		`SELECT COUNT(*) FROM message WHERE room_id=? AND author_kind='system' AND body LIKE ?`, roomID, like).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func confirmationWakes(t *testing.T, f *fixture, agentID, roomID, like string) int {
	t.Helper()
	var count int
	if err := f.db.DoctorReadDB().QueryRowContext(t.Context(),
		`SELECT COUNT(*) FROM note n JOIN message m ON m.id=n.message_id
		WHERE n.agent_id=? AND m.room_id=? AND m.author_kind='system' AND m.body LIKE ?`, agentID, roomID, like).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestStandingApprovalConfirmationWakesMentionedAgent(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	worker, _ := f.createToolAgent(t, "role_worker_default")
	markerID, markerNo := personMessage(t, f, f.room.ID, "@toolagent approve-model tool=fake variant=test model=test")
	grant := func(messageID string) int {
		resp := f.request(http.MethodPost, "/api/messages/"+messageID+"/standing-approval", nil, true)
		defer resp.Body.Close()
		return resp.StatusCode
	}
	if status := grant(markerID); status != 200 {
		t.Fatalf("the author grants: %d, want 200", status)
	}
	made := fmt.Sprintf("%% made #%d a standing approval", markerNo)
	if got := confirmationCount(t, f, f.room.ID, made); got != 1 {
		t.Fatalf("grant confirmations: %d, want 1", got)
	}
	if got := confirmationWakes(t, f, worker.ID, f.room.ID, made); got != 1 {
		t.Fatalf("the mentioned agent woke %d times, want 1", got)
	}
	// A repeated grant is a no-op: no second confirmation, no second wake.
	if status := grant(markerID); status != 200 {
		t.Fatalf("a repeated grant: %d, want 200", status)
	}
	if got := confirmationCount(t, f, f.room.ID, made); got != 1 {
		t.Fatalf("confirmations after a repeated grant: %d, want 1", got)
	}
	// The revoke posts its own confirmation and wakes the agent again.
	revoke := func(messageID string) int {
		resp := f.request(http.MethodPost, "/api/messages/"+messageID+"/revoke-approval", nil, true)
		defer resp.Body.Close()
		return resp.StatusCode
	}
	if status := revoke(markerID); status != 200 {
		t.Fatalf("the author revokes: %d, want 200", status)
	}
	revoked := fmt.Sprintf("%% revoked the standing approval on #%d", markerNo)
	if got := confirmationCount(t, f, f.room.ID, revoked); got != 1 {
		t.Fatalf("revoke confirmations: %d, want 1", got)
	}
	if got := confirmationWakes(t, f, worker.ID, f.room.ID, revoked); got != 1 {
		t.Fatalf("the mentioned agent woke %d times on the revoke, want 1", got)
	}
}

func TestStandingApprovalConfirmationWakesRepliedAgent(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	worker, _ := f.createToolAgent(t, "role_worker_default")
	parent, err := f.db.InsertMessage(t.Context(), store.Message{RoomID: f.room.ID, AuthorKind: "agent", AuthorID: worker.ID, Body: "on it"})
	if err != nil {
		t.Fatal(err)
	}
	resp := f.request(http.MethodPost, "/api/rooms/"+f.room.ID+"/messages", map[string]string{"body": "approve-model tool=fake variant=test model=test", "reply_to": parent.ID}, true)
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		t.Fatalf("the author answers the agent: %d", resp.StatusCode)
	}
	var marker store.Message
	if err := json.NewDecoder(resp.Body).Decode(&marker); err != nil || marker.ID == "" {
		t.Fatalf("reply message: %v", err)
	}
	grantResp := f.request(http.MethodPost, "/api/messages/"+marker.ID+"/standing-approval", nil, true)
	grantResp.Body.Close()
	if grantResp.StatusCode != 200 {
		t.Fatalf("the author grants: %d, want 200", grantResp.StatusCode)
	}
	made := fmt.Sprintf("%% made #%d a standing approval", marker.No)
	if got := confirmationCount(t, f, f.room.ID, made); got != 1 {
		t.Fatalf("grant confirmations: %d, want 1", got)
	}
	if got := confirmationWakes(t, f, worker.ID, f.room.ID, made); got != 1 {
		t.Fatalf("the agent the approval replies to woke %d times, want 1", got)
	}
}

func TestStandingApprovalConfirmationWakesLeadWithoutTargets(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	lead, _ := f.createToolAgent(t, "role_leader_default")
	worker, _ := f.createToolAgentNamed(t, "role_worker_default", "bystander")
	markerID, markerNo := personMessage(t, f, f.room.ID, "approve-model tool=fake variant=test model=test")
	grantResp := f.request(http.MethodPost, "/api/messages/"+markerID+"/standing-approval", nil, true)
	grantResp.Body.Close()
	if grantResp.StatusCode != 200 {
		t.Fatalf("the author grants: %d, want 200", grantResp.StatusCode)
	}
	made := fmt.Sprintf("%% made #%d a standing approval", markerNo)
	if got := confirmationCount(t, f, f.room.ID, made); got != 1 {
		t.Fatalf("grant confirmations: %d, want 1", got)
	}
	if got := confirmationWakes(t, f, lead.ID, f.room.ID, made); got != 1 {
		t.Fatalf("the room's lead woke %d times, want 1", got)
	}
	if got := confirmationWakes(t, f, worker.ID, f.room.ID, made); got != 0 {
		t.Fatalf("an unaddressed agent woke %d times, want 0", got)
	}
}

func TestRefusedStandingApprovalPostsNothing(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	worker, _ := f.createToolAgent(t, "role_worker_default")
	markerID, markerNo := personMessage(t, f, f.room.ID, "approve-model tool=fake variant=test model=test")
	cookie, csrf := f.projectMember(t, "bystander", f.project.ID, "operator")
	resp := f.requestAs(t, cookie, csrf, http.MethodPost, "/api/messages/"+markerID+"/standing-approval", nil)
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("a non-author grants: %d, want 403", resp.StatusCode)
	}
	made := fmt.Sprintf("%% made #%d a standing approval", markerNo)
	if got := confirmationCount(t, f, f.room.ID, made); got != 0 {
		t.Fatalf("a refused grant posted %d confirmations, want 0", got)
	}
	if got := confirmationWakes(t, f, worker.ID, f.room.ID, made); got != 0 {
		t.Fatalf("a refused grant woke the agent %d times, want 0", got)
	}
}
