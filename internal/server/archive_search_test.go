package server

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

func TestArchiveSearchEndpointProjectAndDMPrivacy(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	exec := func(query string, args ...any) {
		t.Helper()
		if err := f.db.Tx(t.Context(), func(tx *store.Tx) error { _, err := tx.Exec(query, args...); return err }); err != nil {
			t.Fatal(err)
		}
	}
	message, err := f.db.InsertMessage(t.Context(), store.Message{RoomID: f.room.ID, AuthorKind: "system", AuthorID: "system", Body: "find archive needle"})
	if err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE room SET lifecycle='closed' WHERE id=?`, f.room.ID)
	path := "/api/projects/" + f.project.ID + "/archive/search?q=" + url.QueryEscape("needle")
	resp := f.request(http.MethodGet, path, nil, false)
	var hits []store.ArchiveHit
	if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&hits) != nil || len(hits) != 1 || hits[0].MessageID != message.ID {
		t.Fatalf("owner search: %d %+v", resp.StatusCode, hits)
	}
	resp.Body.Close()
	resp = f.request(http.MethodGet, "/api/projects/"+f.project.ID+"/archive/search?q=", nil, false)
	if resp.StatusCode != 400 {
		t.Fatalf("blank query: %d", resp.StatusCode)
	}
	resp.Body.Close()
	cookie, csrf := registerSecondUser(t, f, "archive-peer")
	resp = f.requestAs(t, cookie, csrf, http.MethodGet, path, nil)
	if resp.StatusCode != 403 {
		t.Fatalf("nonmember search: %d", resp.StatusCode)
	}
	resp.Body.Close()
	peer, err := f.db.UserByLogin(t.Context(), "archive-peer")
	if err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,?,'operator')`, f.project.ID, peer.ID)
	dm, err := f.db.CreateRoom(t.Context(), store.Room{ProjectID: f.project.ID, Kind: "dm", DMKey: "archive-private", Title: "Private", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	owner, err := f.db.UserByLogin(t.Context(), "owner")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.AddMember(t.Context(), dm.ID, "user", owner.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.InsertMessage(t.Context(), store.Message{RoomID: dm.ID, AuthorKind: "user", AuthorID: owner.ID, Body: "needle private"}); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE room SET lifecycle='closed' WHERE id=?`, dm.ID)
	resp = f.requestAs(t, cookie, csrf, http.MethodGet, path, nil)
	hits = nil
	if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&hits) != nil || len(hits) != 1 || hits[0].RoomID != f.room.ID {
		t.Fatalf("other member saw private DM: %d %+v", resp.StatusCode, hits)
	}
	resp.Body.Close()
}

// The route checks access BEFORE it validates the query (the 2fb98837 defect: the early 400 "q required" answered a cross-project caller and
// told a non-member something about the route's shape), so the refusals come first: a non-member's empty q is still 403, a non-owner's
// bug_chats=1 is 403 with or without q, and only the owner's empty q gets the 400.
func TestArchiveSearchChecksAccessBeforeTheQuery(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	cookie, csrf := registerSecondUser(t, f, "archive-stranger")
	cases := []struct {
		name string
		path string
		code int
	}{
		{"non-member, empty q", "/api/projects/" + f.project.ID + "/archive/search?q=", 403},
		{"non-member, no q at all", "/api/projects/" + f.project.ID + "/archive/search", 403},
		{"non-owner bug_chats, empty q", "/api/projects/" + f.project.ID + "/archive/search?bug_chats=1&q=", 403},
		{"non-owner bug_chats, no q", "/api/projects/" + f.project.ID + "/archive/search?bug_chats=1", 403},
	}
	for _, c := range cases {
		resp := f.requestAs(t, cookie, csrf, http.MethodGet, c.path, nil)
		if resp.StatusCode != c.code {
			t.Errorf("%s: %d, want %d", c.name, resp.StatusCode, c.code)
		}
		resp.Body.Close()
	}
	// The owner (the fixture's requester is the instance owner) still gets the query validation on the bug-chat form: no q, 400.
	resp := f.request(http.MethodGet, "/api/projects/"+f.project.ID+"/archive/search?bug_chats=1", nil, false)
	if resp.StatusCode != 400 {
		t.Errorf("owner bug_chats with no q: %d, want 400", resp.StatusCode)
	}
	resp.Body.Close()
}
