package server

import (
	"net/http"
	"testing"

	"github.com/goccy/go-json"
)

// Granting or revoking a standing approval writes into the room the message
// sits in, so the route asks the same access its sibling reactions route does:
// a person removed from the project, or demoted to viewer, keeps a working
// login and must not keep a working approval grant on an old message — the
// author included.
func TestStandingApprovalNeedsRoomWriteAccess(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	cookie, csrf := f.projectMember(t, "author", f.project.ID, "operator")
	author := func(method, path string, body any) *http.Response {
		return userRequest(t, f, cookie, csrf, method, path, body)
	}
	// Two messages of the author: one to revoke, one to grant on, so the
	// refusals below are about access, not about a missing message.
	ids := make([]string, 0, 2)
	for _, body := range []string{"approve the docker native build", "approve the docker native rebuild"} {
		resp := author(http.MethodPost, "/api/rooms/"+f.room.ID+"/messages", map[string]string{"body": body})
		var message struct {
			ID string `json:"id"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&message); err != nil || resp.StatusCode/100 != 2 || message.ID == "" {
			t.Fatalf("author message: %d %v", resp.StatusCode, err)
		}
		resp.Body.Close()
		ids = append(ids, message.ID)
	}
	grant := func(messageID string) int {
		resp := author(http.MethodPost, "/api/messages/"+messageID+"/standing-approval", nil)
		resp.Body.Close()
		return resp.StatusCode
	}
	revoke := func(messageID string) int {
		resp := author(http.MethodPost, "/api/messages/"+messageID+"/revoke-approval", nil)
		resp.Body.Close()
		return resp.StatusCode
	}
	if status := grant(ids[1]); status != 200 {
		t.Fatalf("the author grants on own message: %d, want 200", status)
	}
	// A revoke needs a standing grant first: make both messages standing, prove the author's grant and revoke work, then leave ids[1]
	// standing for the grant refusals and clear ids[0] before every revoke refusal (a revoked message answers 409, not 403).
	if status := grant(ids[0]); status != 200 {
		t.Fatalf("the author grants on the first message: %d, want 200", status)
	}
	if status := revoke(ids[0]); status != 200 {
		t.Fatalf("the author revokes own message: %d, want 200", status)
	}
	clear := func(messageID string) {
		t.Helper()
		if _, err := f.exec(`UPDATE message SET approval_revoked_at=NULL WHERE id=?`, messageID); err != nil {
			t.Fatal(err)
		}
	}
	clear(ids[0])
	authorID := mustUserID(t, f, "author")
	// The project drops the author: the login keeps working, the approval must not.
	resp := f.request(http.MethodDelete, "/api/projects/"+f.project.ID+"/members/"+authorID, nil, true)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("remove the author: %d", resp.StatusCode)
	}
	if status := grant(ids[1]); status != 403 {
		t.Errorf("a removed author grants a standing approval: %d, want 403", status)
	}
	clear(ids[0])
	if status := revoke(ids[0]); status != 403 {
		t.Errorf("a removed author revokes a standing approval: %d, want 403", status)
	}
	// Back as a viewer the author still reads the room, and must still not write an approval into it.
	if _, err := f.exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,?, 'viewer')`, f.project.ID, authorID); err != nil {
		t.Fatal(err)
	}
	if status := grant(ids[1]); status != 403 {
		t.Errorf("a demoted author grants a standing approval: %d, want 403", status)
	}
	clear(ids[0])
	if status := revoke(ids[0]); status != 403 {
		t.Errorf("a demoted author revokes a standing approval: %d, want 403", status)
	}
	// The project's owner keeps the revoke of another author's approval.
	if _, err := f.exec(`UPDATE message SET approval_revoked_at=NULL WHERE id=?`, ids[0]); err != nil {
		t.Fatal(err)
	}
	resp = f.request(http.MethodPost, "/api/messages/"+ids[0]+"/revoke-approval", nil, true)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("the project owner revokes the author's approval: %d, want 200", resp.StatusCode)
	}
}

func mustUserID(t *testing.T, f *fixture, login string) string {
	t.Helper()
	user, err := f.db.UserByLogin(t.Context(), login)
	if err != nil {
		t.Fatal(err)
	}
	return user.ID
}
