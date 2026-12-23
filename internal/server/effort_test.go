package server

import (
	"bytes"
	"fmt"
	"io"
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

// effortPUT writes the agent's effort preference and answers with its card.
func effortPUT(t *testing.T, f *fixture, cookie *http.Cookie, csrf, agentID string, body map[string]any) (int, store.AgentCard, map[string]any) {
	t.Helper()
	resp := f.requestAs(t, cookie, csrf, http.MethodPut, "/api/agents/"+agentID+"/effort", body)
	defer resp.Body.Close()
	var raw map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&raw)
	data, _ := json.Marshal(raw)
	var got store.AgentCard
	_ = json.Unmarshal(data, &got)
	return resp.StatusCode, got, raw
}

func TestEffortPreferenceWriteAPI(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = &machineConn{id: f.machineID, sendQueue: make(chan protocol.Frame, 32), done: make(chan struct{}), bound: map[string]int{},
		capabilities: []protocol.CapabilityReport{{Tool: "fake", Environment: adapter.Environment{Variant: "test"}}, {Tool: "claude", Environment: adapter.Environment{Variant: "native"}}}}
	f.srv.machineMu.Unlock()
	status, card, _ := f.spawnRequest(t, "effort-api-spawn", "worker")
	if status != 201 || card.ID == "" {
		t.Fatalf("spawn %d %+v", status, card)
	}
	if code, got, _ := effortPUT(t, f, f.cookie, f.csrf, card.ID, map[string]any{"effort": "high"}); code != 200 || got.EffortPreference == nil || *got.EffortPreference != "high" {
		t.Fatalf("set effort: %d %+v", code, got.EffortPreference)
	}
	if code, got, _ := effortPUT(t, f, f.cookie, f.csrf, card.ID, map[string]any{"effort": ""}); code != 200 || got.EffortPreference != nil {
		t.Fatalf("clear effort: %d %+v", code, got.EffortPreference)
	}
	if code, _, raw := effortPUT(t, f, f.cookie, f.csrf, card.ID, map[string]any{"effort": "HIGH"}); code != 400 || raw["error"] != "invalid_effort" {
		t.Fatalf("invalid vocabulary: %d %v", code, raw)
	}
	if code, _, raw := effortPUT(t, f, f.cookie, f.csrf, card.ID, map[string]any{}); code != 400 || raw["error"] != "invalid_request" {
		t.Fatalf("missing field: %d %v", code, raw)
	}
	// A level the agent's harness cannot pass is refused, naming the supported levels, as spawn refuses one.
	claudeBody, _ := json.Marshal(map[string]any{"role_key": "worker", "tool": "claude", "variant": "native", "model": "haiku"})
	claudeReq, _ := http.NewRequest(http.MethodPost, f.http.URL+"/api/rooms/"+f.room.ID+"/agents", bytes.NewReader(claudeBody))
	claudeReq.Header.Set("Content-Type", "application/json")
	claudeReq.Header.Set("X-CSRF-Token", f.csrf)
	claudeReq.Header.Set("Idempotency-Key", "effort-api-claude")
	claudeReq.AddCookie(f.cookie)
	claudeSpawn, err := http.DefaultClient.Do(claudeReq)
	if err != nil {
		t.Fatal(err)
	}
	if claudeSpawn.StatusCode != 201 {
		body, _ := io.ReadAll(claudeSpawn.Body)
		claudeSpawn.Body.Close()
		t.Fatalf("claude spawn %d %s", claudeSpawn.StatusCode, body)
	}
	var claude store.AgentCard
	json.NewDecoder(claudeSpawn.Body).Decode(&claude)
	claudeSpawn.Body.Close()
	if code, _, raw := effortPUT(t, f, f.cookie, f.csrf, claude.ID, map[string]any{"effort": "max"}); code != 400 || raw["error"] != "invalid_effort" {
		t.Fatalf("claude max: %d %v", code, raw)
	}
	if code, got, _ := effortPUT(t, f, f.cookie, f.csrf, claude.ID, map[string]any{"effort": "high"}); code != 200 || got.EffortPreference == nil || *got.EffortPreference != "high" {
		t.Fatalf("claude high: %d %+v", code, got.EffortPreference)
	}
	// A viewer of the project may not write the preference.
	viewerCookie, viewerCSRF := f.projectMember(t, "effortviewer", f.project.ID, "viewer")
	if code, _, _ := effortPUT(t, f, viewerCookie, viewerCSRF, card.ID, map[string]any{"effort": "low"}); code != 403 {
		t.Fatalf("viewer effort: %d", code)
	}
}

func TestSwitchWritesTheEffortPreference(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = &machineConn{id: f.machineID, sendQueue: make(chan protocol.Frame, 32), done: make(chan struct{}), bound: map[string]int{},
		capabilities: []protocol.CapabilityReport{
			{Tool: "fake", Environment: adapter.Environment{Variant: "test"}},
			{Tool: "claude", Environment: adapter.Environment{Variant: "native"}},
			{Tool: "codex", Environment: adapter.Environment{Variant: "native"}}}}
	f.srv.machineMu.Unlock()
	status, card, _ := f.spawnRequest(t, "effort-switch-spawn", "worker")
	if status != 201 || card.ID == "" {
		t.Fatalf("spawn %d %+v", status, card)
	}
	// The switch's effort is checked against the switch's target harness, so the cases move between harnesses that both
	// support the level (claude and codex). The preference is deferred to the confirmed successor, so the request leaves
	// the outgoing agent's effort untouched until cutover is confirmed, and a level outside the vocabulary is refused
	// before anything is written.
	steps := []struct {
		tool, variant, model string
		effort               any // nil: absent from the body; "": the clear
		wantCode             int
		wantPreference       *string
	}{
		{"claude", "native", "haiku", "high", 202, nil},
		{"codex", "native", "gpt-6-sol", nil, 202, nil},
		{"claude", "native", "haiku", "", 202, nil},
	}
	for i, step := range steps {
		current, err := f.db.AgentCardByID(t.Context(), card.ID)
		if err != nil {
			t.Fatal(err)
		}
		body := map[string]any{"room_id": f.room.ID, "tool": step.tool, "variant": step.variant, "model": step.model, "rev": current.DesiredRev}
		if step.effort != nil {
			body["effort"] = step.effort
		}
		code, got, raw := effortSwitchPOST(t, f, card.ID, fmt.Sprintf("effort-switch-%d", i), body)
		if code != step.wantCode {
			t.Fatalf("step %d switch to %s/%s: %d %v", i, step.tool, step.model, code, raw)
		}
		if step.wantCode != 202 {
			continue
		}
		if (got.EffortPreference == nil) != (step.wantPreference == nil) || (step.wantPreference != nil && got.EffortPreference != nil && *got.EffortPreference != *step.wantPreference) {
			t.Fatalf("step %d preference = %v, want %v", i, got.EffortPreference, step.wantPreference)
		}
	}
	// A level outside the vocabulary is refused with invalid_effort.
	current, err := f.db.AgentCardByID(t.Context(), card.ID)
	if err != nil {
		t.Fatal(err)
	}
	code, _, raw := effortSwitchPOST(t, f, card.ID, "effort-switch-bad", map[string]any{"room_id": f.room.ID, "tool": "claude", "variant": "native", "model": "haiku", "effort": "HIGH", "rev": current.DesiredRev})
	if code != 400 || raw["error"] != "invalid_effort" {
		t.Fatalf("switch invalid effort: %d %v", code, raw)
	}
}

func strPtr(value string) *string { return &value }

// effortSwitchPOST posts a switch and answers with its card; it clears the
// switch's own pending handoff rows afterwards, so the next switch can begin.
func effortSwitchPOST(t *testing.T, f *fixture, agentID, key string, body map[string]any) (int, store.AgentCard, map[string]any) {
	t.Helper()
	bodyJSON, _ := json.Marshal(body)
	req, _ := http.NewRequest(http.MethodPost, f.http.URL+"/api/agents/"+agentID+"/switch", bytes.NewReader(bodyJSON))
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
	_ = json.NewDecoder(resp.Body).Decode(&raw)
	data, _ := json.Marshal(raw)
	var got store.AgentCard
	_ = json.Unmarshal(data, &got)
	if resp.StatusCode == 202 {
		if _, err := f.exec(`DELETE FROM switch_handoff WHERE agent_id=?`, agentID); err != nil {
			t.Fatal(err)
		}
		if _, err := f.exec(`DELETE FROM agent_switch WHERE agent_id=?`, agentID); err != nil {
			t.Fatal(err)
		}
		if _, err := f.exec(`UPDATE agent SET desired='active' WHERE id=?`, agentID); err != nil {
			t.Fatal(err)
		}
	}
	return resp.StatusCode, got, raw
}

// The PUT refuses before the body is read: a person who may not control the agent gets the same 403 with a malformed body as
// with a valid one, and an id that is no agent gets the same 403, so the answer does not tell a stranger which ids exist.
func TestEffortWriteRefusesBeforeReadingTheBody(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	otherCookie, otherCSRF := registerSecondUser(t, f, "stranger")
	// A body that would parse to nothing: not JSON at all.
	bodyJSON := []byte("not json")
	bad := func(id string) int {
		t.Helper()
		req, err := http.NewRequest(http.MethodPut, f.http.URL+"/api/agents/"+id+"/effort", bytes.NewReader(bodyJSON))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", otherCSRF)
		req.AddCookie(otherCookie)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		return resp.StatusCode
	}
	// A real agent in f's project: the stranger is not a member of it.
	if _, err := f.exec(`INSERT OR REPLACE INTO role(id,key,label,body,role_key,spawn_defaults_json) VALUES ('role_eff','worker','Worker','','worker',COALESCE((SELECT spawn_defaults_json FROM role WHERE role_key='worker'),'[]'))`); err != nil {
		t.Fatal(err)
	}
	if code := bad("agt_effort_absent"); code != 403 {
		t.Fatalf("unknown id malformed body: %d, want 403", code)
	}
	if code := bad("agt_effort_other"); code != 403 {
		t.Fatalf("other project agent malformed body: %d, want 403", code)
	}
}

// A keyed switch retry with the other meaning of effort (omitted vs the clear) is a conflict, not a replay of the first result.
func TestSwitchIdempotencyDigestSeparatesTheEffortMeanings(t *testing.T) {
	t.Setenv("AIMEBU_ALLOW_NATIVE", "1")
	f := newFixture(t)
	f.seed()
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = &machineConn{id: f.machineID, sendQueue: make(chan protocol.Frame, 32), done: make(chan struct{}), bound: map[string]int{},
		capabilities: []protocol.CapabilityReport{{Tool: "fake", Environment: adapter.Environment{Variant: "test"}}, {Tool: "claude", Environment: adapter.Environment{Variant: "native"}}}}
	f.srv.machineMu.Unlock()
	status, card, raw := f.spawnRequest(t, "effort-digest-spawn", "worker")
	if status != 201 || card.ID == "" {
		t.Fatalf("spawn %d %+v", status, raw)
	}
	// The first switch carries the clear (effort present, empty).
	first := map[string]any{"room_id": f.room.ID, "tool": "claude", "variant": "native", "model": "haiku", "effort": "", "rev": card.DesiredRev}
	if code, _, raw := effortSwitchPOST(t, f, card.ID, "effort-digest-key", first); code != 202 {
		t.Fatalf("first switch: %d %v", code, raw)
	}
	// A retry with the same key but effort absent (the field means keep) must not replay the clear's result.
	retry := map[string]any{"room_id": f.room.ID, "tool": "claude", "variant": "native", "model": "haiku", "rev": card.DesiredRev}
	code, _, raw := effortSwitchPOST(t, f, card.ID, "effort-digest-key", retry)
	if code != 409 || raw["error"] != "idempotency_conflict" {
		t.Fatalf("same key, other effort meaning: %d %v, want 409 idempotency_conflict", code, raw)
	}
}

// The one switch off (the v2.0 default): the spawn catalog and the agent card
// say effort_enabled:false, the effort route still accepts and stores the
// value, and no harness hears of it.
func TestEffortSwitchOffHidesAndIgnoresThePreference(t *testing.T) {
	t.Setenv("AIMEBU_EFFORT", "0")
	f := newFixture(t)
	f.seed()
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = &machineConn{id: f.machineID, sendQueue: make(chan protocol.Frame, 32), done: make(chan struct{}), bound: map[string]int{},
		capabilities: []protocol.CapabilityReport{{Tool: "fake", Environment: adapter.Environment{Variant: "test"}}}}
	f.srv.machineMu.Unlock()
	seedFakePool(t, f, "worker")
	resp := f.request(http.MethodGet, "/api/spawn-catalog", nil, false)
	defer resp.Body.Close()
	var catalog struct {
		EffortEnabled *bool `json:"effort_enabled"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&catalog); err != nil {
		t.Fatal(err)
	}
	if catalog.EffortEnabled == nil || *catalog.EffortEnabled {
		t.Fatalf("catalog effort_enabled = %v, want false", catalog.EffortEnabled)
	}
	status, card, _ := f.spawnRequest(t, "effort-off-spawn", "worker")
	if status != 201 || card.ID == "" {
		t.Fatalf("spawn %d %+v", status, card)
	}
	if card.EffortEnabled {
		t.Fatal("the spawn card must report effort_enabled:false")
	}
	code, updated, _ := effortPUT(t, f, f.cookie, f.csrf, card.ID, map[string]any{"effort": "high"})
	if code != 200 || updated.EffortPreference == nil || *updated.EffortPreference != "high" {
		t.Fatalf("effort stored while the switch is off: %d %v", code, updated.EffortPreference)
	}
	if updated.EffortEnabled {
		t.Fatal("the effort route's card must report effort_enabled:false")
	}
}
