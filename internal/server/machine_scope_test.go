package server

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

func TestMachineScopeRouteAndSpawnRefusal(t *testing.T) {
	f := newFixture(t)
	f.seed()
	other, err := f.db.CreateProject(t.Context(), store.Project{Name: "other", Folder: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	response := f.request("PUT", "/api/machines/"+f.machineID+"/scope", map[string]any{"scope_mode": "listed", "allowed_project_ids": []string{other.ID}, "disabled": false}, true)
	if response.StatusCode != 200 {
		data, _ := io.ReadAll(response.Body)
		t.Fatalf("scope write: %d %s", response.StatusCode, data)
	}
	response.Body.Close()
	response = f.request("GET", "/api/machines?project_id="+f.project.ID, nil, false)
	data, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != 200 || strings.Contains(string(data), f.machineID) {
		t.Fatalf("project machine list: %d %s", response.StatusCode, data)
	}
	code, _, body := f.spawnRequest(t, "scope-spawn", "worker")
	if code != 409 || body["error"] != "machine_scope" {
		t.Fatalf("spawn: %d %+v", code, body)
	}
	response = f.request("PUT", "/api/machines/"+f.machineID+"/scope", map[string]any{"scope_mode": "all", "allowed_project_ids": []string{}, "disabled": true}, true)
	if response.StatusCode != 200 {
		data, _ := io.ReadAll(response.Body)
		t.Fatalf("disable: %d %s", response.StatusCode, data)
	}
	response.Body.Close()
	code, _, body = f.spawnRequest(t, "scope-disabled", "worker")
	if code != 409 || body["error"] != "machine_scope" {
		t.Fatalf("disabled spawn: %d %+v", code, body)
	}
}

func TestRoleDefaultSkipsMachineOutsideProjectScope(t *testing.T) {
	f := roleDefaultPoolFixture(t, "codex")
	other, err := f.db.CreateProject(t.Context(), store.Project{Name: "other", Folder: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.SetMachineScope(t.Context(), f.machineID, "listed", []string{other.ID}, false); err != nil {
		t.Fatal(err)
	}
	_, available, err := f.srv.nextRoleSpawnDefault(t.Context(), f.project.ID, "worker", "")
	if err != nil || available {
		t.Fatalf("default outside scope: available=%t err=%v", available, err)
	}
	code, card := spawnRoleDefault(t, f, "scope-pool")
	if code == 201 {
		t.Fatalf("default spawned outside scope: %+v", card)
	}
}

func TestAgentSwitchPreviewRejectsMachineOutsideProjectScope(t *testing.T) {
	f, card := recoverySwitchFixture(t)
	other, err := f.db.CreateProject(t.Context(), store.Project{Name: "other", Folder: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	var outside store.Machine
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		var err error
		outside, err = tx.CreateMachine(store.Machine{Name: "outside", KeyHash: "outside-key", Approved: true})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	f.srv.machineMu.Lock()
	f.srv.machines[outside.ID] = &machineConn{id: outside.ID, sendQueue: make(chan protocol.Frame, 32), done: make(chan struct{}), bound: map[string]int{},
		capabilities: []protocol.CapabilityReport{{Tool: "fake", Environment: adapter.Environment{Variant: "test"}}, {Tool: "claude", Environment: adapter.Environment{Variant: "native"}}}}
	f.srv.machineMu.Unlock()
	t.Cleanup(func() {
		f.srv.machineMu.Lock()
		delete(f.srv.machines, outside.ID)
		f.srv.machineMu.Unlock()
	})
	if err := f.db.SetMachineScope(t.Context(), outside.ID, "listed", []string{other.ID}, false); err != nil {
		t.Fatal(err)
	}
	body := map[string]any{"room_id": f.room.ID, "tool": "claude", "variant": "native", "model": "haiku", "machine_id": outside.ID, "rev": card.DesiredRev}
	if code, raw := previewPOST(t, f, card.ID, body); code != 409 || raw["error"] != "machine_scope" {
		t.Fatalf("preview outside machine scope: %d %+v", code, raw)
	}
	if code, raw := switchPostToMachine(t, f, card, outside.ID, "scope-switch"); code != 409 || raw["error"] != "machine_scope" {
		t.Fatalf("switch outside machine scope: %d %+v", code, raw)
	}
}

func switchPostToMachine(t *testing.T, f *fixture, card store.AgentCard, machineID, key string) (int, map[string]any) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"room_id": f.room.ID, "tool": "claude", "variant": "native", "model": "haiku", "machine_id": machineID, "rev": card.DesiredRev})
	req, _ := http.NewRequest(http.MethodPost, f.http.URL+"/api/agents/"+card.ID+"/switch", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", f.csrf)
	req.Header.Set("Idempotency-Key", key)
	req.AddCookie(f.cookie)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var raw map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, raw
}
