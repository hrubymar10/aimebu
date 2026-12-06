package server

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// The route is the closed-room source of `aimebu prune-branches`: the server
// reads its own store, and a CLI never opens the database file. The answer is
// decoded into an anonymous shape so the test also compiles against a tree
// without the endpoint (the red run on the parent commit).
func TestDoctorClosedRoomsListsOnlyClosedRoomsWithTheDoctorGuard(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	exec := func(query string, args ...any) {
		t.Helper()
		if err := f.db.Tx(t.Context(), func(tx *store.Tx) error { _, err := tx.Exec(query, args...); return err }); err != nil {
			t.Fatal(err)
		}
	}
	closedID := f.room.ID
	exec(`UPDATE room SET lifecycle='closed',closed_at='2026-12-06 10:00:00' WHERE id=?`, closedID)
	openResp := f.request("POST", "/api/projects/"+f.project.ID+"/rooms", map[string]string{"title": "still open"}, true)
	if openResp.StatusCode != http.StatusOK && openResp.StatusCode != http.StatusCreated {
		t.Fatalf("creating the open room: HTTP %d", openResp.StatusCode)
	}
	openResp.Body.Close()

	root := t.TempDir()
	if _, err := f.srv.EnableDoctorKey(root); err != nil {
		t.Fatal(err)
	}
	key := readDoctorKeyFile(t, root)
	request := func(path, key string) (int, []struct {
		ID        string `json:"id"`
		ProjectID string `json:"project_id"`
		ClosedAt  string `json:"closed_at"`
	}) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, f.http.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var answer struct {
			Rooms []struct {
				ID        string `json:"id"`
				ProjectID string `json:"project_id"`
				ClosedAt  string `json:"closed_at"`
			} `json:"rooms"`
		}
		if resp.StatusCode == http.StatusOK {
			if err := json.NewDecoder(resp.Body).Decode(&answer); err != nil {
				t.Fatal(err)
			}
		}
		return resp.StatusCode, answer.Rooms
	}

	if status, _ := request("/api/doctor/closed-rooms", ""); status != http.StatusForbidden {
		t.Fatalf("no key status=%d, want 403", status)
	}
	if status, _ := request("/api/doctor/closed-rooms", "wrong-key"); status != http.StatusForbidden {
		t.Fatalf("wrong key status=%d, want 403", status)
	}
	status, rooms := request("/api/doctor/closed-rooms", key)
	if status != http.StatusOK {
		t.Fatalf("keyed status=%d, want 200", status)
	}
	if len(rooms) != 1 || rooms[0].ID != closedID {
		t.Fatalf("rooms = %+v, want only the closed %s", rooms, closedID)
	}
	if rooms[0].ProjectID != f.project.ID || rooms[0].ClosedAt != "2026-12-06 10:00:00" {
		t.Fatalf("closed room = %+v, want the project id and the closed_at timestamp", rooms[0])
	}
	status, rooms = request("/api/doctor/closed-rooms?project="+f.project.ID, key)
	if status != http.StatusOK || len(rooms) != 1 || rooms[0].ID != closedID {
		t.Fatalf("project filter status=%d rooms=%+v, want the closed room of the project", status, rooms)
	}
	status, rooms = request("/api/doctor/closed-rooms?project=prj_none", key)
	if status != http.StatusOK || len(rooms) != 0 {
		t.Fatalf("foreign project filter status=%d rooms=%+v, want an empty list", status, rooms)
	}
}
