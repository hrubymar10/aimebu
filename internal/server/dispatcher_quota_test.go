package server

import (
	"bytes"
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

func TestTeamFlowMigrationRejectsInvalidDispatcherWorkerQuota(t *testing.T) {
	f := newFixture(t)
	f.seed()
	base := "/api/projects/" + f.project.ID + "/team-flow"
	resp := f.request(http.MethodPut, base, map[string]any{"key": "leader-workers", "rev": 0}, true)
	var applied struct {
		Rev int64 `json:"rev"`
	}
	body := decodeDispatcherQuotaResponse(t, resp, &applied)
	if resp.StatusCode != 200 || applied.Rev != 1 {
		t.Fatalf("apply leader-workers = %d %s", resp.StatusCode, body)
	}
	target := map[string]any{"machine_id": f.machineID, "tool": "fake", "variant": "test", "model": "test"}
	for _, tc := range []struct {
		bad   int
		label string
	}{{-1, "neg"}, {101, "high"}} {
		in := map[string]any{"flow_key": "leader-dispatcher", "flow_rev": applied.Rev, "dispatcher": target,
			"settings": map[string]any{"dispatcher_worker_quota": tc.bad}}
		resp := f.request(http.MethodPost, base+"/migration/preview", in, true)
		var failure struct {
			Error string `json:"error"`
			Text  string `json:"message"`
		}
		raw := decodeDispatcherQuotaResponse(t, resp, &failure)
		if resp.StatusCode != 400 || failure.Error != "invalid_request" || !strings.Contains(failure.Text, "dispatcher_worker_quota") {
			t.Fatalf("migration preview quota %d = %d %s; want 400 invalid_request naming dispatcher_worker_quota", tc.bad, resp.StatusCode, raw)
		}
		payload, err := json.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequest(http.MethodPost, f.http.URL+base+"/migrate", bytes.NewReader(payload))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", f.csrf)
		req.Header.Set("Idempotency-Key", "bad-quota-"+tc.label)
		req.AddCookie(f.cookie)
		migrated, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var migrateFailure struct {
			Error string `json:"error"`
			Text  string `json:"message"`
		}
		migrateRaw := decodeDispatcherQuotaResponse(t, migrated, &migrateFailure)
		if migrated.StatusCode != 400 || migrateFailure.Error != "invalid_request" || !strings.Contains(migrateFailure.Text, "dispatcher_worker_quota") {
			t.Fatalf("migration apply quota %d = %d %s; want 400 invalid_request naming dispatcher_worker_quota", tc.bad, migrated.StatusCode, migrateRaw)
		}
	}
	resp = f.request(http.MethodGet, "/api/projects/"+f.project.ID+"/settings", nil, false)
	var settings map[string]any
	settingsBody := decodeDispatcherQuotaResponse(t, resp, &settings)
	if resp.StatusCode != 200 || settings["dispatcher_worker_quota"] != float64(0) {
		t.Fatalf("settings after refused migration = %d %s; want dispatcher_worker_quota 0", resp.StatusCode, settingsBody)
	}
	resp = f.request(http.MethodGet, base+"/migration", nil, false)
	resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Fatalf("migration progress after refused migration = %d; want 404", resp.StatusCode)
	}
	resp = f.request(http.MethodGet, base, nil, false)
	var state struct {
		Key string `json:"key"`
	}
	stateBody := decodeDispatcherQuotaResponse(t, resp, &state)
	if resp.StatusCode != 200 || state.Key != "leader-workers" {
		t.Fatalf("team flow after refused migration = %d %s; want leader-workers", resp.StatusCode, stateBody)
	}
}
