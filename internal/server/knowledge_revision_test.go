package server

import (
	"context"
	"net/http"
	"net/url"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

func TestKnowledgeRevisionAPIsProjectTaskAndGlobal(t *testing.T) {
	f := newFixture(t)
	f.seed()
	response := f.request("PUT", "/api/projects/"+f.project.ID+"/memory-enabled", map[string]bool{"enabled": true}, true)
	response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatalf("enable memory: %d", response.StatusCode)
	}
	projectPath := "/api/projects/" + f.project.ID + "/memory"
	response = f.request("POST", projectPath, map[string]string{"body": "project one"}, true)
	var projectRecord store.KnowledgeRecord
	if err := json.NewDecoder(response.Body).Decode(&projectRecord); err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != 201 {
		t.Fatalf("add project memory: %d", response.StatusCode)
	}
	response = f.request("PUT", projectPath+"/"+projectRecord.ID, map[string]any{"body": "project two", "rev": 1}, true)
	if err := json.NewDecoder(response.Body).Decode(&projectRecord); err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != 200 || projectRecord.Rev != 2 {
		t.Fatalf("update project memory: %d %+v", response.StatusCode, projectRecord)
	}
	historyPath := projectPath + "/" + projectRecord.ID + "/history"
	response = f.request("GET", historyPath, nil, false)
	var history store.KnowledgeHistory
	if err := json.NewDecoder(response.Body).Decode(&history); err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != 200 || !history.Complete || len(history.Revisions) != 2 || history.Revisions[0].Rev != 2 || history.Revisions[0].Body != "project two" || history.Revisions[1].Body != "project one" {
		t.Fatalf("project history: %d %+v", response.StatusCode, history)
	}
	response = f.request("GET", historyPath+"/1", nil, false)
	var exact store.KnowledgeRevision
	if err := json.NewDecoder(response.Body).Decode(&exact); err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != 200 || exact.Rev != 1 || exact.Body != "project one" {
		t.Fatalf("project exact revocation: %d %+v", response.StatusCode, exact)
	}
	response = f.request("GET", historyPath+"/9", nil, false)
	response.Body.Close()
	if response.StatusCode != 404 {
		t.Fatalf("missing revision = %d, want 404", response.StatusCode)
	}
	response = f.request("GET", historyPath+"/0", nil, false)
	response.Body.Close()
	if response.StatusCode != 400 {
		t.Fatalf("invalid revision = %d, want 400", response.StatusCode)
	}
	response = f.request("DELETE", projectPath+"/"+projectRecord.ID+"?rev=2", nil, true)
	response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatalf("delete project memory: %d", response.StatusCode)
	}
	response = f.request("GET", historyPath, nil, false)
	if err := json.NewDecoder(response.Body).Decode(&history); err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != 200 || len(history.Revisions) != 3 || !history.Revisions[0].Deleted || history.Revisions[2].Body != "project one" {
		t.Fatalf("deleted project history: %d %+v", response.StatusCode, history)
	}
	response = f.request("GET", historyPath+"/1", nil, false)
	if err := json.NewDecoder(response.Body).Decode(&exact); err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != 200 || exact.Body != "project one" {
		t.Fatalf("deleted record exact history: %d %+v", response.StatusCode, exact)
	}
	response = f.request("GET", projectPath, nil, false)
	var listing struct {
		Records []store.KnowledgeRecord `json:"records"`
	}
	if err := json.NewDecoder(response.Body).Decode(&listing); err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != 200 || len(listing.Records) != 0 {
		t.Fatalf("deleted project record still listed: %d %+v", response.StatusCode, listing)
	}

	taskPath := "/api/rooms/" + f.room.ID + "/task-notes"
	response = f.request("POST", taskPath, map[string]string{"body": "task one"}, true)
	var taskRecord store.KnowledgeRecord
	if err := json.NewDecoder(response.Body).Decode(&taskRecord); err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != 201 {
		t.Fatalf("add task note: %d", response.StatusCode)
	}
	response = f.request("PUT", taskPath+"/"+taskRecord.ID, map[string]any{"body": "task two", "rev": 1}, true)
	response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatalf("update task note: %d", response.StatusCode)
	}
	response = f.request("GET", taskPath, nil, false)
	if err := json.NewDecoder(response.Body).Decode(&listing); err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != 200 || len(listing.Records) != 1 || !listing.Records[0].CanHistory {
		t.Fatalf("task notes list can_history: %d %+v", response.StatusCode, listing)
	}
	response = f.request("GET", taskPath+"/"+taskRecord.ID+"/history", nil, false)
	if err := json.NewDecoder(response.Body).Decode(&history); err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != 200 || len(history.Revisions) != 2 || history.Revisions[0].Body != "task two" || history.Revisions[1].Body != "task one" {
		t.Fatalf("task history: %d %+v", response.StatusCode, history)
	}
	response = f.request("GET", taskPath+"/"+taskRecord.ID+"/history/1", nil, false)
	if err := json.NewDecoder(response.Body).Decode(&exact); err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != 200 || exact.Body != "task one" {
		t.Fatalf("task exact revision: %d %+v", response.StatusCode, exact)
	}

	sharedPath := "/api/global-memory/agent_shared_notes"
	response = f.request("POST", sharedPath, map[string]string{"scope_key": "global", "body": "shared one"}, true)
	var sharedRecord store.KnowledgeRecord
	if err := json.NewDecoder(response.Body).Decode(&sharedRecord); err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != 201 {
		t.Fatalf("add shared note: %d", response.StatusCode)
	}
	response = f.request("PUT", sharedPath+"/"+sharedRecord.ID, map[string]any{"scope_key": "global", "body": "shared two", "rev": 1}, true)
	response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatalf("update shared note: %d", response.StatusCode)
	}
	sharedHistoryPath := sharedPath + "/" + sharedRecord.ID + "/history?scope_key=global"
	response = f.request("GET", sharedHistoryPath, nil, false)
	if err := json.NewDecoder(response.Body).Decode(&history); err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != 200 || len(history.Revisions) != 2 || history.Revisions[0].Body != "shared two" {
		t.Fatalf("shared history: %d %+v", response.StatusCode, history)
	}
	response = f.request("GET", sharedPath+"/"+sharedRecord.ID+"/history/1?scope_key=global", nil, false)
	if err := json.NewDecoder(response.Body).Decode(&exact); err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != 200 || exact.Body != "shared one" {
		t.Fatalf("shared exact revision: %d %+v", response.StatusCode, exact)
	}
	response = f.request("GET", sharedPath+"/"+sharedRecord.ID+"/history/7?scope_key=global", nil, false)
	response.Body.Close()
	if response.StatusCode != 404 {
		t.Fatalf("shared missing revision = %d, want 404", response.StatusCode)
	}
}

func TestKnowledgeRevisionProfileHistoryOwnerAdminAndPeerDivergence(t *testing.T) {
	f := newFixture(t)
	f.seed()
	ownerCookie, ownerCSRF := registerSecondUser(t, f, "profileowner")
	peerCookie, peerCSRF := registerSecondUser(t, f, "profilepeer")
	lonerCookie, lonerCSRF := registerSecondUser(t, f, "profileloner")
	owner, err := f.db.UserByLogin(t.Context(), "profileowner")
	if err != nil {
		t.Fatal(err)
	}
	peer, err := f.db.UserByLogin(t.Context(), "profilepeer")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.Tx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,?,'viewer'),(?,?,'viewer')`, f.project.ID, owner.ID, f.project.ID, peer.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	response := f.request("POST", "/api/global-memory/user_profile", map[string]string{"scope_key": owner.ID, "body": "owner profile first"}, true)
	var record store.KnowledgeRecord
	if err := json.NewDecoder(response.Body).Decode(&record); err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != 201 {
		t.Fatalf("create profile: %d", response.StatusCode)
	}
	response = f.request("PUT", "/api/global-memory/user_profile/"+record.ID, map[string]any{"scope_key": owner.ID, "body": "owner profile second", "rev": 1}, true)
	response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatalf("update profile: %d", response.StatusCode)
	}
	historyPath := "/api/global-memory/user_profile/" + record.ID + "/history?scope_key=" + url.QueryEscape(owner.ID)
	response = userRequest(t, f, ownerCookie, ownerCSRF, "GET", historyPath, nil)
	var history store.KnowledgeHistory
	if err := json.NewDecoder(response.Body).Decode(&history); err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != 200 || len(history.Revisions) != 2 {
		t.Fatalf("profile owner history: %d %+v", response.StatusCode, history)
	}
	response = userRequest(t, f, ownerCookie, ownerCSRF, "GET", "/api/global-memory/user_profile/"+record.ID+"/history/1?scope_key="+url.QueryEscape(owner.ID), nil)
	var exact store.KnowledgeRevision
	if err := json.NewDecoder(response.Body).Decode(&exact); err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != 200 || exact.Body != "owner profile first" {
		t.Fatalf("profile owner exact revision: %d %+v", response.StatusCode, exact)
	}
	// The profile's own person sees history; a peer who shares a project sees the current profile but no history.
	response = userRequest(t, f, ownerCookie, ownerCSRF, "GET", "/api/global-memory/user_profile", nil)
	var ownListing struct {
		Records []store.KnowledgeRecord `json:"records"`
	}
	if err := json.NewDecoder(response.Body).Decode(&ownListing); err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatalf("profile owner list: %d", response.StatusCode)
	}
	foundOwn := false
	for _, item := range ownListing.Records {
		if item.ID == record.ID {
			foundOwn = item.CanHistory
		}
	}
	if !foundOwn {
		t.Fatalf("profile owner's own record should allow history: %+v", ownListing.Records)
	}
	response = userRequest(t, f, peerCookie, peerCSRF, "GET", "/api/global-memory/user_profile", nil)
	var peerListing struct {
		Records []store.KnowledgeRecord `json:"records"`
	}
	if err := json.NewDecoder(response.Body).Decode(&peerListing); err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatalf("peer list: %d", response.StatusCode)
	}
	foundPeer := false
	for _, item := range peerListing.Records {
		if item.ID == record.ID {
			foundPeer = true
			if item.CanHistory {
				t.Fatalf("peer's visible profile should hide history: %+v", item)
			}
		}
	}
	if !foundPeer {
		t.Fatalf("peer list should show the shared active profile: %+v", peerListing.Records)
	}
	response = userRequest(t, f, peerCookie, peerCSRF, "GET", historyPath, nil)
	response.Body.Close()
	if response.StatusCode != 403 {
		t.Fatalf("peer profile history = %d, want 403", response.StatusCode)
	}
	response = userRequest(t, f, peerCookie, peerCSRF, "GET", "/api/global-memory/user_profile/knw_missing/history?scope_key="+url.QueryEscape(owner.ID), nil)
	response.Body.Close()
	if response.StatusCode != 403 {
		t.Fatalf("peer missing profile history = %d, want 403 (auth before existence)", response.StatusCode)
	}
	response = f.request("GET", historyPath, nil, false)
	response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatalf("admin profile history: %d", response.StatusCode)
	}
	// Shared-note history follows GlobalKnowledgeAccess: project members may read it, a user without a project may not.
	response = f.request("POST", "/api/global-memory/agent_shared_notes", map[string]string{"scope_key": "global", "body": "shared history"}, true)
	var shared store.KnowledgeRecord
	if err := json.NewDecoder(response.Body).Decode(&shared); err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	sharedHistory := "/api/global-memory/agent_shared_notes/" + shared.ID + "/history?scope_key=global"
	response = userRequest(t, f, peerCookie, peerCSRF, "GET", sharedHistory, nil)
	response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatalf("member shared history: %d", response.StatusCode)
	}
	response = userRequest(t, f, lonerCookie, lonerCSRF, "GET", sharedHistory, nil)
	response.Body.Close()
	if response.StatusCode != 403 {
		t.Fatalf("non-member shared history: %d", response.StatusCode)
	}
	response = userRequest(t, f, lonerCookie, lonerCSRF, "GET", "/api/global-memory/agent_shared_notes/knw_missing/history?scope_key=global", nil)
	response.Body.Close()
	if response.StatusCode != 403 {
		t.Fatalf("non-member missing shared history: %d", response.StatusCode)
	}
	response = f.request("GET", "/api/global-memory/user_profile/"+record.ID+"/history", nil, false)
	response.Body.Close()
	if response.StatusCode != 400 {
		t.Fatalf("profile history without scope_key = %d, want 400", response.StatusCode)
	}
	_ = http.MethodGet
}
