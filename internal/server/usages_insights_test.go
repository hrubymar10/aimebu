package server

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/goccy/go-json"

	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// GET /api/usages/insights answers a signed-in person over the range and zone asked for, scoped to the projects they belong to: another
// project's name and rooms never appear, an unknown range or zone is a 400, and the instance's accounts and quota readings are the owner's
// and the admins' only.
func TestUsageInsightsAuthorizationScopeAndValidation(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	ctx := t.Context()
	// A second project, which this caller's colleague belongs to and this caller does not.
	resp := f.request(http.MethodPost, "/api/projects", map[string]string{"name": "elsewhere", "folder": f.t.TempDir()}, true)
	if resp.StatusCode != 201 {
		t.Fatalf("second project: %d", resp.StatusCode)
	}
	var second store.Project
	if err := json.NewDecoder(resp.Body).Decode(&second); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	resp = f.request(http.MethodPost, "/api/projects/"+second.ID+"/rooms", map[string]string{"title": "private work"}, true)
	if resp.StatusCode != 201 {
		t.Fatalf("second room: %d", resp.StatusCode)
	}
	var secondRoom store.Room
	if err := json.NewDecoder(resp.Body).Decode(&secondRoom); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	spend := func(slug, projectID, roomID string, cost float64) {
		t.Helper()
		if err := f.db.Tx(ctx, func(tx *store.Tx) error {
			if _, err := tx.Exec(`INSERT OR IGNORE INTO checkout(id,project_id,machine_id,canonical_path) VALUES (?,?,?,?)`, "chk_ins_"+slug, projectID, f.machineID, "/tmp/insights-"+slug); err != nil {
				return err
			}
			agent, err := tx.CreateAgent(store.Agent{Slug: slug, ProjectID: projectID, RoleID: "role_worker_default", Tool: "codex", Variant: "test", Model: "gpt-6-sol", Provider: "fake", MachineID: f.machineID, CheckoutID: "chk_ins_" + slug, KeyHash: "placeholder", CreatedBy: "test"})
			if err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT OR IGNORE INTO session(id,agent_id,generation,start_mode,started_at) VALUES (?,?,0,'fresh_with_history','now')`, "ses_ins_"+slug, agent.ID); err != nil {
				return err
			}
			turn, err := tx.RecordTurn(store.Turn{AgentID: agent.ID, SessionID: "ses_ins_" + slug, Generation: 0, RoomID: roomID, Attempt: 1, Mode: "normal", Exec: "pending"})
			if err != nil {
				return err
			}
			// The row the insights endpoint reads: no event is needed, the usage_record carries the spend.
			_, err = tx.Exec(`INSERT INTO usage_record(id,source_event_id,turn_id,agent_id,room_id,project_id,tokens_in,tokens_out,cost_est,model,source,created_at)
				VALUES (?,?,?,?,?,?,10,2,?,'gpt-6-sol','measured',?)`,
				"use_ins_"+slug, "evt_ins_"+slug, turn.ID, agent.ID, roomID, projectID, cost,
				time.Now().UTC().Add(-time.Hour).Format("2006-01-02T15:04:05.000000000Z"))
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	spend("visible", f.project.ID, f.room.ID, 1.25)
	spend("hidden", second.ID, secondRoom.ID, 7.5)
	if _, err := f.exec(`INSERT INTO quota_switcher_decision(tool,at,decision_json) VALUES ('claude','2026-06-15T09:05:00Z',?)`,
		`{"at":"2026-06-15T09:05:00Z","tool":"claude","action":"switch","profiles":{"secret-account-name":{"status":"ok","session":77,"weekly":40}}}`); err != nil {
		t.Fatal(err)
	}

	read := func(cookie *http.Cookie, csrf, query string) (int, map[string]any, string) {
		t.Helper()
		resp := f.requestAs(t, cookie, csrf, http.MethodGet, "/api/usages/insights"+query, nil)
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		raw, _ := json.Marshal(out)
		return resp.StatusCode, out, string(raw)
	}

	// A member reads their own project only: no second project's name or room, and no account or quota name.
	memberCookie, memberCSRF := f.projectMember(t, "insightsmember", f.project.ID, "operator")
	code, body, raw := read(memberCookie, memberCSRF, "?range=30d&tz=Europe/Prague")
	if code != 200 {
		t.Fatalf("member read: %d %v", code, body)
	}
	if strings.Contains(raw, "elsewhere") || strings.Contains(raw, "private work") || strings.Contains(raw, "secret-account-name") {
		t.Fatalf("member read leaked another project or an account: %s", raw)
	}
	kpi, _ := body["kpi"].(map[string]any)
	if kpi == nil || kpi["cost"] != float64(1.25) || kpi["turns"] != float64(1) {
		t.Fatalf("member's own figures: %v", body["kpi"])
	}
	if quota, _ := body["quota"].(map[string]any); quota == nil || quota["available"] != false {
		t.Fatalf("member saw the quota section: %v", body["quota"])
	}
	if kpi["peak_weekly_quota"] == nil || len(kpi["peak_weekly_quota"].([]any)) != 0 {
		t.Fatalf("member saw weekly quota peaks: %v", kpi["peak_weekly_quota"])
	}
	if body["tz"] != "Europe/Prague" || body["range"] != "30d" {
		t.Fatalf("the window is not echoed: %v %v", body["range"], body["tz"])
	}
	hours, _ := body["time_of_day"].(map[string]any)["hours"].([]any)
	if len(hours) != 24 {
		t.Fatalf("hours: %v", body["time_of_day"])
	}
	// The default range is 30d, and an unknown range or zone is refused.
	if code, body, _ := read(memberCookie, memberCSRF, ""); code != 200 || body["range"] != "30d" {
		t.Fatalf("default range: %d %v", code, body["range"])
	}
	if code, _, _ := read(memberCookie, memberCSRF, "?range=1y"); code != 400 {
		t.Fatalf("unknown range: %d", code)
	}
	if code, _, _ := read(memberCookie, memberCSRF, "?tz=Not/AZone"); code != 400 {
		t.Fatalf("unknown zone: %d", code)
	}
	if code, _, _ := read(memberCookie, memberCSRF, "?tz=Asia/Kolkata"); code != 200 {
		t.Fatalf("a half-hour zone is refused: %d", code)
	}
	// The owner reads the instance's accounts and the whole window.
	code, body, _ = read(f.cookie, f.csrf, "?range=30d")
	if code != 200 {
		t.Fatalf("owner read: %d", code)
	}
	if quota, _ := body["quota"].(map[string]any); quota == nil || quota["available"] != true {
		t.Fatalf("owner quota section: %v", body["quota"])
	}
	// A stranger sees nothing at all.
	strangerCookie, strangerCSRF := registerSecondUser(t, f, "insightsstranger")
	code, body, raw = read(strangerCookie, strangerCSRF, "?range=30d")
	if code != 200 {
		t.Fatalf("stranger read: %d", code)
	}
	if kpi, _ := body["kpi"].(map[string]any); kpi == nil || kpi["cost"] != nil || kpi["turns"] != float64(0) {
		t.Fatalf("a stranger has no projects: %v", body["kpi"])
	}
	// The identifiers are unique, where the name is not: a project named "p" is a substring of half the JSON.
	if strings.Contains(raw, "elsewhere") || strings.Contains(raw, f.project.ID) || strings.Contains(raw, f.room.ID) {
		t.Fatalf("a stranger read leaked a project: %s", raw)
	}
	// A signed-out caller is refused.
	signedOut, err := http.Get(f.http.URL + "/api/usages/insights")
	if err != nil {
		t.Fatal(err)
	}
	signedOut.Body.Close()
	if signedOut.StatusCode != http.StatusUnauthorized && signedOut.StatusCode != http.StatusForbidden {
		t.Fatalf("signed-out read: %d", signedOut.StatusCode)
	}
}
