package server

import (
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

func TestProfileOwnerReviewsOwnProposalWithoutAdminPrivilege(t *testing.T) {
	f := newFixture(t)
	f.seed()
	agent, _ := f.createToolAgent(t, "role_worker_default")
	ownerCookie, ownerCSRF := registerSecondUser(t, f, "profiletarget")
	strangerCookie, strangerCSRF := registerSecondUser(t, f, "profilestranger")
	owner, err := f.db.UserByLogin(t.Context(), "profiletarget")
	if err != nil {
		t.Fatal(err)
	}
	stranger, err := f.db.UserByLogin(t.Context(), "profilestranger")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,?,'viewer'),(?,?,'viewer')`, f.project.ID, owner.ID, f.project.ID, stranger.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	response := f.request("PUT", "/api/projects/"+f.project.ID+"/memory-enabled", map[string]bool{"enabled": true}, true)
	response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatalf("enable memory: %d", response.StatusCode)
	}
	note, err := f.db.ManageGlobalKnowledgeWithSource(t.Context(), "user_profile", owner.ID, f.project.ID, "agent", agent.ID, "", 0, "owner should review", false, "", f.room.ID)
	if err != nil {
		t.Fatal(err)
	}
	if note.PendingAction != "add" {
		t.Fatalf("proposal: %+v", note)
	}
	entries, err := f.db.InboxForUser(t.Context(), owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	var card *store.InboxEntry
	for i := range entries {
		if entries[i].NoteID == note.ID {
			card = &entries[i]
		}
	}
	if card == nil || !card.CanDecide {
		t.Fatalf("profile owner's approval card: %+v", entries)
	}
	if err := f.db.AuthorizeInboxDecision(t.Context(), card.ID, owner.ID); err != nil {
		t.Fatalf("owner may decide: %v", err)
	}
	if err := f.db.AuthorizeInboxDecision(t.Context(), card.ID, stranger.ID); !errors.Is(err, store.ErrForbidden) {
		t.Fatalf("unrelated member may not decide: %v", err)
	}
	otherEntries, err := f.db.InboxForUser(t.Context(), stranger.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range otherEntries {
		if entry.NoteID == note.ID {
			t.Fatalf("stranger saw profile approval: %+v", entry)
		}
	}
	path := "/api/global-memory/user_profile/" + note.ID + "/review?scope_key=" + url.QueryEscape(owner.ID)
	response = userRequest(t, f, strangerCookie, strangerCSRF, "GET", path, nil)
	response.Body.Close()
	if response.StatusCode != 403 {
		t.Fatalf("stranger review: %d", response.StatusCode)
	}
	response = userRequest(t, f, strangerCookie, strangerCSRF, "POST", path, map[string]any{"action": "approve", "rev": note.Rev})
	response.Body.Close()
	if response.StatusCode != 403 {
		t.Fatalf("stranger approval: %d", response.StatusCode)
	}
	response = userRequest(t, f, ownerCookie, ownerCSRF, "GET", "/api/global-memory/user_profile", nil)
	var listing struct {
		Records []store.KnowledgeRecord `json:"records"`
		CanEdit bool                    `json:"can_edit"`
	}
	if err := json.NewDecoder(response.Body).Decode(&listing); err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != 200 || listing.CanEdit || len(listing.Records) != 1 || listing.Records[0].ID != note.ID || !listing.Records[0].CanReview {
		t.Fatalf("owner list: %d %+v", response.StatusCode, listing)
	}
	response = userRequest(t, f, ownerCookie, ownerCSRF, "GET", path, nil)
	response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatalf("owner review: %d", response.StatusCode)
	}
	response = userRequest(t, f, ownerCookie, ownerCSRF, "POST", path, map[string]any{"action": "approve", "rev": note.Rev})
	response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatalf("owner approval: %d", response.StatusCode)
	}
	active, err := f.db.ListActiveGlobalKnowledge(t.Context(), "user_profile")
	if err != nil || len(active) != 1 || active[0].Body != "owner should review" {
		t.Fatalf("approved profile: %+v %v", active, err)
	}
	proposed, err := f.db.ManageGlobalKnowledgeWithSource(t.Context(), "user_profile", owner.ID, f.project.ID, "agent", agent.ID, note.ID, note.Rev+1, "unwanted edit", false, "", f.room.ID)
	if err != nil {
		t.Fatal(err)
	}
	response = userRequest(t, f, ownerCookie, ownerCSRF, "POST", path, map[string]any{"action": "reject", "rev": proposed.Rev})
	response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatalf("owner rejection: %d", response.StatusCode)
	}
	active, err = f.db.ListActiveGlobalKnowledge(t.Context(), "user_profile")
	if err != nil || len(active) != 1 || active[0].Body != "owner should review" {
		t.Fatalf("rejected profile: %+v %v", active, err)
	}
}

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
