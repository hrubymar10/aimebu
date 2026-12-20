package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

func decodeDispatcherQuotaResponse(t *testing.T, resp *http.Response, out any) []byte {
	t.Helper()
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if out != nil {
		if err := json.Unmarshal(body, out); err != nil {
			t.Fatalf("decode %s: %v", body, err)
		}
	}
	return body
}

func TestDispatcherWorkerQuotaSettingsAndPreview(t *testing.T) {
	f := newFixture(t)
	f.seed()
	machine := &machineConn{id: f.machineID, sendQueue: make(chan protocol.Frame, 32), done: make(chan struct{}), bound: map[string]int{}, capabilities: []protocol.CapabilityReport{{Tool: "fake", Environment: adapter.Environment{Variant: "test"}}}}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = machine
	f.srv.machineMu.Unlock()
	// Default is 0 (unlimited).
	resp := f.request(http.MethodGet, "/api/projects/"+f.project.ID+"/settings", nil, true)
	if resp.StatusCode != 200 {
		t.Fatalf("GET settings = %d", resp.StatusCode)
	}
	var settings map[string]any
	decodeDispatcherQuotaResponse(t, resp, &settings)
	if settings["dispatcher_worker_quota"] != float64(0) {
		t.Fatalf("default dispatcher_worker_quota = %v; want 0", settings["dispatcher_worker_quota"])
	}
	resp = f.request(http.MethodPut, "/api/projects/"+f.project.ID+"/settings", map[string]any{"dispatcher_worker_quota": 3}, true)
	if resp.StatusCode != 200 {
		t.Fatalf("PUT dispatcher_worker_quota=3 = %d", resp.StatusCode)
	}
	decodeDispatcherQuotaResponse(t, resp, &settings)
	if settings["dispatcher_worker_quota"] != float64(3) {
		t.Fatalf("stored dispatcher_worker_quota = %v; want 3", settings["dispatcher_worker_quota"])
	}
	for _, bad := range []int{-1, 101} {
		resp = f.request(http.MethodPut, "/api/projects/"+f.project.ID+"/settings", map[string]any{"dispatcher_worker_quota": bad}, true)
		var failure struct {
			Error string `json:"error"`
			Text  string `json:"message"`
		}
		body := decodeDispatcherQuotaResponse(t, resp, &failure)
		if resp.StatusCode != 400 || failure.Error != "invalid_request" || failure.Text != "dispatcher_worker_quota must be between 0 and 100" {
			t.Fatalf("PUT dispatcher_worker_quota=%d = %d %s; want 400 invalid_request", bad, resp.StatusCode, body)
		}
	}
	// The team setup preview reports the effective quota, including a request override.
	previewBody := map[string]any{"flow_key": "leader-workers", "flow_rev": 0, "leader": map[string]any{"machine_id": f.machineID, "tool": "fake", "variant": "test", "model": "test"}, "settings": map[string]any{"dispatcher_worker_quota": 2}}
	resp = f.request(http.MethodPost, "/api/projects/"+f.project.ID+"/team-setup/preview", previewBody, true)
	if resp.StatusCode != 200 {
		t.Fatalf("team setup preview = %d", resp.StatusCode)
	}
	var preview struct {
		Settings map[string]any `json:"settings"`
	}
	decodeDispatcherQuotaResponse(t, resp, &preview)
	if preview.Settings["dispatcher_worker_quota"] != float64(2) {
		t.Fatalf("preview dispatcher_worker_quota = %v; want 2", preview.Settings["dispatcher_worker_quota"])
	}
	resp = f.request(http.MethodPost, "/api/projects/"+f.project.ID+"/team-setup/preview", map[string]any{"flow_key": "leader-workers", "flow_rev": 0, "leader": map[string]any{"machine_id": f.machineID, "tool": "fake", "variant": "test", "model": "test"}}, true)
	if resp.StatusCode != 200 {
		t.Fatalf("team setup preview without override = %d", resp.StatusCode)
	}
	decodeDispatcherQuotaResponse(t, resp, &preview)
	if preview.Settings["dispatcher_worker_quota"] != float64(3) {
		t.Fatalf("preview stored dispatcher_worker_quota = %v; want 3", preview.Settings["dispatcher_worker_quota"])
	}
}

func TestDispatcherQuotaSpawnErrorMapping(t *testing.T) {
	w := httptest.NewRecorder()
	spawnError(w, &store.SpawnLimitError{Kind: "dispatcher_quota", DispatcherID: "agt_d", Dispatcher: "dispa", Workers: 2, Quota: 1})
	if w.Code != 429 || !strings.Contains(w.Body.String(), `"error":"spawn_limit"`) || !strings.Contains(w.Body.String(), "dispa") {
		t.Fatalf("quota spawn error mapping = %d %s; want 429 spawn_limit naming dispa", w.Code, w.Body.String())
	}
}
