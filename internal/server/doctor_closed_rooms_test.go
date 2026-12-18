package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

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

// The orphan scan is best effort: a scan that cannot finish inside its budget leaves the rooms complete and answers a warning
// (prune-branches prunes without the orphan list), and ?project= scopes the scan the same way it scopes the rooms.
func TestDoctorClosedRoomsOrphanScanIsBestEffortAndScoped(t *testing.T) {
	// serial: it replaces the scan and shrinks the scan budget, which parallel tests read
	f := newFixture(t)
	f.seed()
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE room SET lifecycle='closed',closed_at='2026-12-06 10:00:00' WHERE id=?`, f.room.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if _, err := f.srv.EnableDoctorKey(root); err != nil {
		t.Fatal(err)
	}
	key := readDoctorKeyFile(t, root)

	var mu sync.Mutex
	var scanned []string
	f.srv.orphanScan = func(ctx context.Context, projectID string) []diskOrphan {
		mu.Lock()
		scanned = append(scanned, projectID)
		mu.Unlock()
		time.Sleep(50 * time.Millisecond) // longer than the shrunken budget
		return nil
	}
	t.Cleanup(func() { f.srv.orphanScan = nil })
	origBudget := orphanScanBudget
	orphanScanBudget = 10 * time.Millisecond
	t.Cleanup(func() { orphanScanBudget = origBudget })

	request := func(path string) (int, int, []string) {
		req, err := http.NewRequest(http.MethodGet, f.http.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+key)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var answer struct {
			Rooms []struct {
				ID string `json:"id"`
			} `json:"rooms"`
			Warnings []string `json:"warnings"`
		}
		if resp.StatusCode == http.StatusOK {
			if err := json.NewDecoder(resp.Body).Decode(&answer); err != nil {
				t.Fatal(err)
			}
		}
		return resp.StatusCode, len(answer.Rooms), answer.Warnings
	}

	status, rooms, warnings := request("/api/doctor/closed-rooms")
	if status != http.StatusOK || rooms != 1 {
		t.Fatalf("status=%d rooms=%d, want the closed room served", status, rooms)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "orphan worktree scan did not finish") {
		t.Fatalf("warnings=%+v, want the unfinished-scan warning", warnings)
	}
	mu.Lock()
	lastScan := ""
	if len(scanned) > 0 {
		lastScan = scanned[len(scanned)-1]
	}
	mu.Unlock()
	if lastScan != "" {
		t.Fatalf("unscoped request scanned project %q, want all projects", lastScan)
	}

	status, rooms, warnings = request("/api/doctor/closed-rooms?project=" + f.project.ID)
	if status != http.StatusOK || rooms != 1 || len(warnings) != 1 {
		t.Fatalf("scoped status=%d rooms=%d warnings=%+v, want the room and the warning", status, rooms, warnings)
	}
	mu.Lock()
	lastScan = scanned[len(scanned)-1]
	mu.Unlock()
	if lastScan != f.project.ID {
		t.Fatalf("scoped request scanned project %q, want %q", lastScan, f.project.ID)
	}

	// A scan that finishes in time answers the orphans and no warning.
	origScan := f.srv.orphanScan
	f.srv.orphanScan = func(ctx context.Context, projectID string) []diskOrphan {
		return []diskOrphan{{Name: "leftover", Path: "/tmp/leftover", ProjectID: projectID}}
	}
	t.Cleanup(func() { f.srv.orphanScan = origScan })
	orphanScanBudget = origBudget
	status, rooms, warnings = request("/api/doctor/closed-rooms?project=" + f.project.ID)
	if status != http.StatusOK || rooms != 1 || len(warnings) != 0 {
		t.Fatalf("fast scan status=%d rooms=%d warnings=%+v, want no warnings", status, rooms, warnings)
	}
}
