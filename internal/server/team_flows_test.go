package server

import (
	"context"
	"net/http"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// Asking what models a launcher offers leaks which harnesses a machine runs, so the machine_id/launcher_id form of
// recommended-models needs the same machine reach starting an agent there needs (UserMayUseMachine); without it the answer is 404.
func TestTeamFlowRecommendedModelsRequiresMachineReach(t *testing.T) {
	f := newFixture(t)
	f.seed()
	launchers, err := f.db.MachineLaunchers(context.Background(), f.machineID)
	if err != nil || len(launchers) == 0 {
		t.Fatalf("launchers: %v", err)
	}
	launcherID := launchers[0].ID
	path := "/api/team-flows/recommended-models?machine_id=" + f.machineID + "&launcher_id=" + launcherID
	viewerCookie, viewerCSRF := registerSecondUser(t, f, "models-viewer")
	viewer, err := f.db.UserByLogin(context.Background(), "models-viewer")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,?,?)`, f.project.ID, viewer.ID, "viewer"); err != nil {
		t.Fatal(err)
	}
	for _, machineID := range []string{f.machineID, "mch_missing"} {
		path := "/api/team-flows/recommended-models?machine_id=" + machineID + "&launcher_id=" + launcherID
		resp := f.requestAs(t, viewerCookie, viewerCSRF, http.MethodGet, path, nil)
		var body map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound || body["error"] != "not_found" || body["message"] != "machine not found" {
			t.Fatalf("viewer recommended-models on %s: %d %v", machineID, resp.StatusCode, body)
		}
	}
	operatorCookie, operatorCSRF := registerSecondUser(t, f, "models-operator")
	operator, err := f.db.UserByLogin(context.Background(), "models-operator")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,?,?)`, f.project.ID, operator.ID, "operator"); err != nil {
		t.Fatal(err)
	}
	resp := f.requestAs(t, operatorCookie, operatorCSRF, http.MethodGet, path, nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("operator recommended-models: %d", resp.StatusCode)
	}
}

func TestTeamFlowPreviewRequiresOperator(t *testing.T) {
	f := newFixture(t)
	f.seed()
	cookie, csrf := registerSecondUser(t, f, "flow-viewer")
	viewer, err := f.db.UserByLogin(context.Background(), "flow-viewer")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,?,?)`, f.project.ID, viewer.ID, "viewer"); err != nil {
		t.Fatal(err)
	}
	resp := f.requestAs(t, cookie, csrf, http.MethodPost, "/api/projects/"+f.project.ID+"/team-flow/preview", map[string]string{"key": "leader-dispatcher"})
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("viewer preview: %d", resp.StatusCode)
	}
}

func TestTeamFlowAPISetupAndRoomKey(t *testing.T) {
	f := newFixture(t)
	f.seed()
	resp := f.request(http.MethodGet, "/api/team-flows", nil, false)
	var catalog struct {
		Templates []store.TeamFlowTemplate `json:"templates"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&catalog); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || len(catalog.Templates) != 4 {
		t.Fatalf("catalog: %d %+v", resp.StatusCode, catalog)
	}
	path := "/api/projects/" + f.project.ID + "/team-flow"
	resp = f.request(http.MethodGet, path, nil, false)
	var state store.TeamFlowState
	if err := json.NewDecoder(resp.Body).Decode(&state); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || state.Key != "" || state.ReviewPending {
		t.Fatalf("new state: %d %+v", resp.StatusCode, state)
	}
	resp = f.request(http.MethodPost, path+"/preview", map[string]any{"key": "leader-dispatcher"}, true)
	var preview store.TeamFlowPreview
	if err := json.NewDecoder(resp.Body).Decode(&preview); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || len(preview.CreateRooms) != 1 || preview.CreateRooms[0].Key != "routing" {
		t.Fatalf("preview: %d %+v", resp.StatusCode, preview)
	}
	resp = f.request(http.MethodPut, path, map[string]any{"key": "leader-dispatcher", "rev": 0}, true)
	var applied store.TeamFlowApplied
	if err := json.NewDecoder(resp.Body).Decode(&applied); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || applied.Rev != 1 || len(applied.CreatedRooms) != 1 || applied.CreatedRooms[0].TeamFlowRoomKey != "routing" {
		t.Fatalf("apply: %d %+v", resp.StatusCode, applied)
	}
	resp = f.request(http.MethodPut, path, map[string]any{"key": "custom", "rev": 0}, true)
	resp.Body.Close()
	if resp.StatusCode != 409 {
		t.Fatalf("stale revision: %d", resp.StatusCode)
	}
	resp = f.request(http.MethodPut, path, map[string]any{"key": "custom", "rev": 1, "remove_memberships": []map[string]string{{"agent_id": "agt_missing", "room_id": f.room.ID}}}, true)
	var stale map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&stale); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 409 || stale["error"] != "stale_conflict" {
		t.Fatalf("stale selection: %d %+v", resp.StatusCode, stale)
	}
	resp = f.request(http.MethodGet, "/api/messages/referenced/1?source_message_id=missing", nil, false)
	var reference store.AgentMessage
	if err := json.NewDecoder(resp.Body).Decode(&reference); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || reference.Available {
		t.Fatalf("missing grant: %d %+v", resp.StatusCode, reference)
	}
}

func TestNewProjectOwnerCanApplyTeamFlowFromCreateResponse(t *testing.T) {
	f := newFixture(t)
	resp := f.request(http.MethodPost, "/api/projects", map[string]string{"name": "new flow", "folder": t.TempDir()}, true)
	var project store.Project
	if err := json.NewDecoder(resp.Body).Decode(&project); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated || project.Role != "owner" {
		t.Fatalf("create project: %d %+v", resp.StatusCode, project)
	}
	resp = f.request(http.MethodPut, "/api/projects/"+project.ID+"/team-flow", map[string]any{"key": "custom", "rev": 0}, true)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("new owner applies flow: %d", resp.StatusCode)
	}
}
