package server

import (
	"net/url"
	"strings"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

func TestGlobalMemoryReviewKeepsAcceptedTextUntilDecision(t *testing.T) {
	f := newFixture(t)
	f.seed()
	agent, key := f.createToolAgent(t, "role_worker_default")
	f.startMemoryTurn(t, agent)
	response := f.request("PUT", "/api/projects/"+f.project.ID+"/memory-enabled", map[string]bool{"enabled": true}, true)
	response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatalf("enable memory: %d", response.StatusCode)
	}
	response = f.toolPost(t, "/api/agent/memory", key, "", map[string]string{"scope": "agent_shared_notes", "scope_key": "global", "body": "accepted text"})
	var created store.KnowledgeRecord
	if err := json.NewDecoder(response.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != 201 {
		t.Fatalf("create proposal: %d", response.StatusCode)
	}
	path := "/api/global-memory/agent_shared_notes/" + created.ID + "/review?scope_key=" + url.QueryEscape("global")
	response = f.request("GET", path, nil, false)
	var review store.KnowledgeRecord
	if err := json.NewDecoder(response.Body).Decode(&review); err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != 200 || review.PendingAction != "add" || review.ProposalRoomID != f.room.ID || review.ApprovedBody != "" {
		t.Fatalf("review add: %d %+v", response.StatusCode, review)
	}
	if review.ProposalRoomTitle != f.room.Title {
		t.Fatalf("member's review lost room title: %+v", review)
	}
	adminCookie, adminCSRF := registerSecondUser(t, f, "outsideadmin")
	admin, err := f.db.UserByLogin(t.Context(), "outsideadmin")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE user SET admin=1 WHERE id=?`, admin.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	response = userRequest(t, f, adminCookie, adminCSRF, "GET", path, nil)
	var outside store.KnowledgeRecord
	if err := json.NewDecoder(response.Body).Decode(&outside); err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != 200 || outside.ProposalRoomID != "" || outside.ProposalRoomTitle != "" || outside.Body != "accepted text" {
		t.Fatalf("outside admin saw calling room or lost review: %d %+v", response.StatusCode, outside)
	}
	response = f.request("POST", path, map[string]any{"action": "approve", "rev": review.Rev}, true)
	response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatalf("approve add: %d", response.StatusCode)
	}
	updated, err := f.db.ManageGlobalKnowledgeWithSource(t.Context(), "agent_shared_notes", "global", f.project.ID, "agent", agent.ID, created.ID, created.Rev+1, "proposed text", false, "", f.room.ID)
	if err != nil {
		t.Fatal(err)
	}
	response = f.request("GET", path, nil, false)
	if err := json.NewDecoder(response.Body).Decode(&review); err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != 200 || review.Rev != updated.Rev || review.ApprovedBody != "accepted text" || review.Body != "proposed text" || review.PendingAction != "update" {
		t.Fatalf("review edit: %d %+v", response.StatusCode, review)
	}
	response = f.toolRequest(t, "/api/agent/memory?scope=agent_shared_notes&scope_key=global", key)
	var listing struct {
		Records []store.KnowledgeRecord `json:"records"`
	}
	if err := json.NewDecoder(response.Body).Decode(&listing); err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != 200 || len(listing.Records) != 1 || listing.Records[0].Body != "accepted text" || listing.Records[0].PendingAction != "" || listing.Records[0].ProposalRoomID != "" {
		t.Fatalf("agent list exposed pending review: %d %+v", response.StatusCode, listing.Records)
	}
	response = f.request("POST", path, map[string]any{"action": "reject", "rev": review.Rev, "reason": "Keep the accepted wording"}, true)
	response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatalf("reject edit: %d", response.StatusCode)
	}
	active, err := f.db.ListActiveGlobalKnowledge(t.Context(), "agent_shared_notes")
	if err != nil || len(active) != 1 || active[0].Body != "accepted text" || active[0].PendingAction != "" {
		t.Fatalf("accepted text after rejection: %+v, %v", active, err)
	}
	var notice string
	if err := f.db.DoctorReadDB().QueryRowContext(t.Context(), `SELECT body FROM message WHERE room_id=? AND author_kind='system' AND body LIKE 'Your memory proposal was rejected:%' ORDER BY created_at DESC LIMIT 1`, f.room.ID).Scan(&notice); err != nil || !strings.Contains(notice, "Keep the accepted wording") {
		t.Fatalf("rejection reason did not reach calling room: %q, %v", notice, err)
	}
}
