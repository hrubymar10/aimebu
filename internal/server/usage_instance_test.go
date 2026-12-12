package server

import (
	"net/http"
	"testing"
	"time"

	"github.com/goccy/go-json"

	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// GET /api/usage sums every project's usage for the owner and the global admins; a member or a stranger gets 403. The sums cover two
// projects, and the recent windows hold only what the last 15 and 60 minutes reported.
func TestInstanceUsageAuthorizationAndSums(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	ctx := t.Context()
	// A second project with its own room.
	resp := f.request(http.MethodPost, "/api/projects", map[string]string{"name": "second", "folder": f.t.TempDir()}, true)
	if resp.StatusCode != 201 {
		t.Fatalf("second project: %d", resp.StatusCode)
	}
	var second store.Project
	if err := json.NewDecoder(resp.Body).Decode(&second); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	resp = f.request(http.MethodPost, "/api/projects/"+second.ID+"/rooms", map[string]string{"title": "task"}, true)
	if resp.StatusCode != 201 {
		t.Fatalf("second room: %d", resp.StatusCode)
	}
	var secondRoom store.Room
	if err := json.NewDecoder(resp.Body).Decode(&secondRoom); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	// An agent, a session, a turn and a usage event apiece; the frame is what a harness reports.
	turnWith := func(slug, projectID, roomID, tool string, events ...map[string]any) {
		t.Helper()
		var agent store.Agent
		if err := f.db.Tx(ctx, func(tx *store.Tx) error {
			if _, err := tx.Exec(`INSERT OR IGNORE INTO checkout(id,project_id,machine_id,canonical_path) VALUES (?,?,?,?)`, "chk_usage_"+slug, projectID, f.machineID, "/tmp/usage-"+slug); err != nil {
				return err
			}
			var err error
			agent, err = tx.CreateAgent(store.Agent{Slug: slug, ProjectID: projectID, RoleID: "role_worker_default", Tool: tool, Variant: "test", Model: "test", Provider: "fake", MachineID: f.machineID, CheckoutID: "chk_usage_" + slug, KeyHash: "placeholder", CreatedBy: "test"})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := f.db.Tx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT OR IGNORE INTO session(id,agent_id,generation,start_mode,started_at) VALUES (?,?,0,'fresh_with_history','now')`, "ses_usage_"+slug, agent.ID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		turn, err := f.db.RecordTurn(ctx, store.Turn{AgentID: agent.ID, SessionID: "ses_usage_" + slug, Generation: 0, RoomID: roomID, Attempt: 1, Mode: "normal", Exec: "pending"})
		if err != nil {
			t.Fatal(err)
		}
		for i, fields := range events {
			frame, _ := json.Marshal(map[string]any{"type": "usage", "usage": fields})
			if err := f.db.RecordTurnEvent(ctx, turn.ID, agent.ID, slug+"-"+string(rune('a'+i)), "usage", "", frame); err != nil {
				t.Fatal(err)
			}
		}
	}
	turnWith("worker", f.project.ID, f.room.ID, "codex",
		map[string]any{"tokens_in": 10, "tokens_out": 2, "cost_estimate": 0.01, "model": "m1"},
		map[string]any{"tokens_in": 5, "tokens_out": 1, "cost_estimate": 0.005, "model": "m1"})
	turnWith("helper", second.ID, secondRoom.ID, "claude",
		map[string]any{"tokens_in": 100, "tokens_out": 20, "cost_estimate": 1.0, "model": "m2"})
	turnWith("older", f.project.ID, f.room.ID, "codex",
		map[string]any{"tokens_in": 500, "tokens_out": 50, "cost_estimate": 0.02, "model": "m3"})
	old := time.Now().UTC().Add(-20 * time.Minute).Format("2006-01-02T15:04:05.000000000Z")
	if _, err := f.exec(`UPDATE usage_record SET created_at=? WHERE source_event_id='older-a'`, old); err != nil {
		t.Fatal(err)
	}

	read := func(cookie *http.Cookie, csrf, rangeQuery string) (int, map[string]any) {
		t.Helper()
		resp := f.requestAs(t, cookie, csrf, http.MethodGet, "/api/usage"+rangeQuery, nil)
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}
	code, body := read(f.cookie, f.csrf, "?range=7d")
	if code != 200 {
		t.Fatalf("owner read: %d %v", code, body)
	}
	if body["scope"] != "instance" || body["turns"] != float64(3) || body["tokens_in"] != float64(615) || body["cost_coverage"] != "known" {
		t.Fatalf("owner sums: %v", body)
	}
	projects, _ := body["by_project"].([]any)
	if len(projects) != 2 {
		t.Fatalf("by project: %v", body["by_project"])
	}
	names := map[string]float64{}
	for _, item := range projects {
		group := item.(map[string]any)
		names[group["label"].(string)] = group["cost"].(float64)
	}
	if len(names) != 2 || names["second"] != 1.0 || names["p"] != 0.035 {
		t.Fatalf("the sums do not cover both projects: %v", names)
	}
	harnesses, _ := body["by_harness"].([]any)
	if len(harnesses) != 2 || harnesses[0].(map[string]any)["label"] != "claude" {
		t.Fatalf("by harness: %v", body["by_harness"])
	}
	recent, _ := body["recent_input"].([]any)
	if len(recent) != 2 || recent[0].(map[string]any)["minutes"] != float64(15) {
		t.Fatalf("recent windows: %v", body["recent_input"])
	}
	fifteen, _ := recent[0].(map[string]any)["models"].([]any)
	if len(fifteen) != 2 || fifteen[0].(map[string]any)["label"] != "m2" || fifteen[0].(map[string]any)["tokens_in"] != float64(100) || fifteen[1].(map[string]any)["label"] != "m1" {
		t.Fatalf("15-minute models: %v", recent[0])
	}
	sixty, _ := recent[1].(map[string]any)["models"].([]any)
	if len(sixty) != 3 || sixty[0].(map[string]any)["label"] != "m3" {
		t.Fatalf("60-minute models: %v", recent[1])
	}
	// A global admin reads it too; a member and a stranger do not.
	adminCookie, adminCSRF := registerSecondUser(t, f, "usageadmin")
	if _, err := f.exec(`UPDATE user SET admin=1 WHERE login='usageadmin'`); err != nil {
		t.Fatal(err)
	}
	if code, _ := read(adminCookie, adminCSRF, "?range=7d"); code != 200 {
		t.Fatalf("admin read: %d", code)
	}
	memberCookie, memberCSRF := f.projectMember(t, "member", f.project.ID, "operator")
	if code, _ := read(memberCookie, memberCSRF, ""); code != 403 {
		t.Fatalf("member read: %d", code)
	}
	strangerCookie, strangerCSRF := registerSecondUser(t, f, "stranger")
	if code, _ := read(strangerCookie, strangerCSRF, ""); code != 403 {
		t.Fatalf("stranger read: %d", code)
	}
	if code, _ := read(f.cookie, f.csrf, "?range=week"); code != 400 {
		t.Fatalf("bad range: %d", code)
	}
}
