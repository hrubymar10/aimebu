package server

import (
	"bytes"
	"net/http"
	"strings"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

func TestEffortCatalogAndSpawnValidation(t *testing.T) {
	f := newFixture(t)
	f.seed()
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = &machineConn{id: f.machineID, sendQueue: make(chan protocol.Frame, 32), done: make(chan struct{}), bound: map[string]int{}, capabilities: []protocol.CapabilityReport{{Tool: "fake", Environment: adapter.Environment{Variant: "test"}}}}
	f.srv.machineMu.Unlock()
	seedFakePool(t, f, "worker")
	codex := f.harness(t, "codex", "native")
	pool := f.request(http.MethodPut, "/api/projects/"+f.project.ID+"/role-spawn-defaults/worker", map[string]any{"inherit": false, "default_agents": []map[string]string{{"launcher_id": codex.ID, "model": "gpt-6-sol", "effort": "low"}}, "pick_mode": "in_turn"}, true)
	defer pool.Body.Close()
	if pool.StatusCode != 200 {
		t.Fatalf("pool status %d", pool.StatusCode)
	}
	var poolBody struct {
		DefaultAgents []struct {
			Effort *string `json:"effort"`
		} `json:"default_agents"`
	}
	if err := json.NewDecoder(pool.Body).Decode(&poolBody); err != nil {
		t.Fatal(err)
	}
	if len(poolBody.DefaultAgents) != 1 || poolBody.DefaultAgents[0].Effort == nil || *poolBody.DefaultAgents[0].Effort != "low" {
		t.Fatalf("pool effort: %+v", poolBody)
	}
	resp := f.request(http.MethodGet, "/api/spawn-catalog", nil, false)
	defer resp.Body.Close()
	var catalog struct {
		Tools []spawnCatalogTool `json:"tools"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&catalog); err != nil {
		t.Fatal(err)
	}
	for _, tool := range catalog.Tools {
		for _, model := range tool.Models {
			if tool.Tool == "codex" && len(model.EffortLevels) == 0 {
				t.Fatal("Codex effort missing")
			}
			if tool.Tool == "vibe" && len(model.EffortLevels) != 0 {
				t.Fatal("Vibe control advertised")
			}
		}
	}
	bad := f.request(http.MethodPost, "/api/rooms/"+f.room.ID+"/agents", map[string]any{"role_key": "worker", "tool": "fake", "variant": "test", "model": "test", "effort": "HIGH"}, true)
	defer bad.Body.Close()
	if bad.StatusCode != 400 {
		t.Fatalf("invalid effort status %d", bad.StatusCode)
	}
	bad = f.request(http.MethodPost, "/api/rooms/"+f.room.ID+"/agents", map[string]any{"role_key": "worker", "tool": "claude", "variant": "native", "model": "haiku", "effort": "max"}, true)
	defer bad.Body.Close()
	if bad.StatusCode != 400 {
		t.Fatalf("unsupported claude effort status %d", bad.StatusCode)
	}
	body, err := json.Marshal(map[string]any{"role_key": "worker", "tool": "fake", "variant": "test", "model": "test", "effort": "high"})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, f.http.URL+"/api/rooms/"+f.room.ID+"/agents", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", f.csrf)
	req.Header.Set("Idempotency-Key", "effort-spawn")
	req.AddCookie(f.cookie)
	created, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer created.Body.Close()
	if created.StatusCode != 201 {
		t.Fatalf("spawn status %d", created.StatusCode)
	}
	var card struct {
		EffortPreference *string `json:"effort_preference"`
	}
	if err := json.NewDecoder(created.Body).Decode(&card); err != nil {
		t.Fatal(err)
	}
	if card.EffortPreference == nil || *card.EffortPreference != "high" {
		t.Fatalf("spawn effort = %v", card.EffortPreference)
	}
}

// An explicit clear (effort: "") spawns with no preference at all: the pool entry's effort does not stand in for it, unlike an omitted
// field, which leaves the pool default to apply.
func TestSpawnExplicitEffortClearOverridesThePool(t *testing.T) {
	f := roleDefaultPoolFixture(t, "codex")
	// The pool entry carries an effort: the clear must beat it, and an omitted field must not.
	if _, err := f.exec(`UPDATE role SET spawn_defaults_json=? WHERE role_key='worker'`,
		`[{"launcher_id":"`+f.harness(t, "codex", "native").ID+`","model":"gpt-6-sol","effort":"low"}]`); err != nil {
		t.Fatal(err)
	}
	spawn := func(key, body string) (int, store.AgentCard) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, f.http.URL+"/api/rooms/"+f.room.ID+"/agents", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", f.csrf)
		req.Header.Set("Idempotency-Key", key)
		req.AddCookie(f.cookie)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var card store.AgentCard
		if err := json.NewDecoder(resp.Body).Decode(&card); err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, card
	}
	status, cleared := spawn("effort-clear", `{"role_key":"worker","effort":""}`)
	if status != http.StatusCreated {
		t.Fatalf("cleared spawn status %d", status)
	}
	if cleared.EffortPreference != nil {
		t.Fatalf("the explicit clear stored a preference: %v", *cleared.EffortPreference)
	}
	status, pool := spawn("effort-pool", `{"role_key":"worker"}`)
	if status != http.StatusCreated {
		t.Fatalf("pool spawn status %d", status)
	}
	if pool.EffortPreference == nil || *pool.EffortPreference != "low" {
		t.Fatalf("an omitted field loses the pool effort: %v", pool.EffortPreference)
	}
}
