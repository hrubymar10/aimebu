package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// body reads a response for an error message (the caller closes the body as well; a second Close is nothing).
func (f *fixture) body(resp *http.Response) string {
	data, _ := io.ReadAll(resp.Body)
	return string(data)
}

// clearPools empties the global pools of the named role keys (the fixture's first-project creation auto-decided them).
func clearPools(t *testing.T, f *fixture, keys ...string) {
	t.Helper()
	list := "'" + strings.Join(keys, "','") + "'"
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE role SET spawn_defaults_json='[]' WHERE role_key IN (` + list + `)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// spawnPost is a person's spawn with a fresh idempotency key.
func (f *fixture) spawnPost(t *testing.T, roomID string, payload map[string]any) *http.Response {
	t.Helper()
	data, _ := json.Marshal(payload)
	req, _ := http.NewRequest("POST", f.http.URL+"/api/rooms/"+roomID+"/agents", bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", t.Name()+strings.Replace(t.Name(), "/", "", 1)+fmt.Sprintf("-%d", time.Now().UnixNano()))
	req.AddCookie(f.cookie)
	req.Header.Set("X-CSRF-Token", f.csrf)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	return resp
}

// seedPool puts one explicit entry into a role's global pool, the way the tests name a pool (the launcher must list the model).
func seedPool(t *testing.T, f *fixture, roleKey, launcherID, model string) {
	t.Helper()
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE role SET spawn_defaults_json='[{"launcher_id":"` + launcherID + `","model":"` + model + `"}]' WHERE role_key='` + roleKey + `'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// A spawn that needs a role's pool and finds it empty is refused with 409 empty_pool, naming the role and the settings paths that fix
// it; there is no silent default. An explicit harness and model spawn is not the pool's business.
func TestSpawnIntoAnEmptyPoolIsRefused(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	clearPools(t, f, "leader", "worker")
	resp := f.spawnPost(t, f.room.ID, map[string]any{"role_key": "worker"})
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("empty pool spawn: %d %s", resp.StatusCode, f.body(resp))
	}
	var refusal struct{ Error, Message string }
	json.NewDecoder(resp.Body).Decode(&refusal)
	if refusal.Error != "empty_pool" {
		t.Fatalf("error: %q", refusal.Error)
	}
	for _, want := range []string{"Worker role has no models", "Settings → Agents → Harnesses & models", "Default agents per role"} {
		if !strings.Contains(refusal.Message, want) {
			t.Errorf("the refusal lacks %q: %q", want, refusal.Message)
		}
	}
	// An explicit harness and model is not a pool spawn: it goes its own way.
	machine := &machineConn{id: f.machineID, sendQueue: make(chan protocol.Frame, 32), done: make(chan struct{}), bound: map[string]int{},
		capabilities: []protocol.CapabilityReport{{Tool: "fake", Environment: adapter.Environment{Variant: "test"}}}}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = machine
	f.srv.machineMu.Unlock()
	resp2 := f.spawnPost(t, f.room.ID, map[string]any{"role_key": "worker", "tool": "fake", "variant": "test", "model": "test"})
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusCreated {
		t.Fatalf("explicit spawn into an empty-pool role: %d %s", resp2.StatusCode, f.body(resp2))
	}
}

// A spawn naming a launcher but no model is refused with 400 model_required: there is no default model to fill in.
func TestSpawnWithALauncherAndNoModelIsRefused(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	launcher := f.harness(t, "codex", "native")
	resp := f.spawnPost(t, f.room.ID, map[string]any{"role_key": "worker", "launcher_id": launcher.ID})
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("launcher without model: %d %s", resp.StatusCode, f.body(resp))
	}
	var refusal struct{ Error string }
	json.NewDecoder(resp.Body).Decode(&refusal)
	if refusal.Error != "model_required" {
		t.Fatalf("error: %q", refusal.Error)
	}
	// A tool and variant without a model is the same refusal.
	resp2 := f.spawnPost(t, f.room.ID, map[string]any{"role_key": "worker", "tool": "codex", "variant": "native"})
	defer resp2.Body.Close()
	var refusal2 struct{ Error string }
	json.NewDecoder(resp2.Body).Decode(&refusal2)
	if resp2.StatusCode != http.StatusBadRequest || refusal2.Error != "model_required" {
		t.Fatalf("variant without model: %d %q", resp2.StatusCode, refusal2.Error)
	}
}

// PoolGaps lists the leader and worker roles always, and a third role only once an open room of the project uses it.
func TestPoolGapsListRequiredRoles(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	clearPools(t, f, "leader", "worker")
	resp := f.request("GET", "/api/pool-gaps", nil, false)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("pool gaps: %d", resp.StatusCode)
	}
	var answer []struct {
		ProjectID string          `json:"project_id"`
		Gaps      []store.PoolGap `json:"gaps"`
	}
	json.NewDecoder(resp.Body).Decode(&answer)
	if len(answer) != 1 || answer[0].ProjectID != f.project.ID {
		t.Fatalf("projects: %+v", answer)
	}
	keys := map[string]bool{}
	for _, gap := range answer[0].Gaps {
		keys[gap.RoleKey] = true
	}
	if !keys["leader"] || !keys["worker"] {
		t.Fatalf("the leader and worker roles are required: %v", keys)
	}
	if keys["reviewer"] {
		t.Fatalf("an unused role is not required: %v", keys)
	}
	// A reviewer seated in the open room makes its role required.
	launcher := f.harness(t, "codex", "native")
	seedPool(t, f, "worker", launcher.ID, "gpt-6-sol")
	seedPool(t, f, "leader", launcher.ID, "gpt-6-sol")
	if _, key := f.createToolAgent(t, "role_reviewer_default"); key == "" {
		t.Fatal("no reviewer key")
	}
	resp2 := f.request("GET", "/api/pool-gaps", nil, false)
	defer resp2.Body.Close()
	var answer2 []struct {
		Gaps []store.PoolGap `json:"gaps"`
	}
	json.NewDecoder(resp2.Body).Decode(&answer2)
	keys2 := map[string]bool{}
	for _, gap := range answer2[0].Gaps {
		keys2[gap.RoleKey] = true
	}
	if !keys2["reviewer"] {
		t.Fatalf("a used role is required: %v", keys2)
	}
	if keys2["worker"] || keys2["leader"] {
		t.Fatalf("filled pools are no gaps: %v", keys2)
	}
}

// Auto-decide fills the empty pools from the recommended list, matched against the detected models, and flags the entries recommended.
func TestAutoDecideFillsTheEmptyPools(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	clearPools(t, f, "leader", "worker")
	resp := f.request("POST", "/api/pool-gaps/auto-decide", map[string]string{"project_id": f.project.ID}, true)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("auto-decide: %d %s", resp.StatusCode, f.body(resp))
	}
	var answer struct {
		Report []string        `json:"report"`
		Gaps   []store.PoolGap `json:"gaps"`
	}
	json.NewDecoder(resp.Body).Decode(&answer)
	if len(answer.Gaps) != 0 {
		t.Fatalf("pools left empty: %+v (report %v)", answer.Gaps, answer.Report)
	}
	// The leader pool names opus (the first pattern that matches a detected model), the worker pool sonnet.
	roles, err := f.db.ListRoles(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	pools := map[string]store.RoleDefinition{}
	for _, role := range roles {
		pools[role.Key] = role
	}
	if len(pools["leader"].DefaultAgents) != 1 || pools["leader"].DefaultAgents[0].Model != "opus" || !pools["leader"].DefaultAgents[0].Recommended {
		t.Fatalf("leader pool: %+v", pools["leader"].DefaultAgents)
	}
	if len(pools["worker"].DefaultAgents) != 1 || pools["worker"].DefaultAgents[0].Model != "sonnet" || !pools["worker"].DefaultAgents[0].Recommended {
		t.Fatalf("worker pool: %+v", pools["worker"].DefaultAgents)
	}
	// The gaps endpoint now answers nothing for this project.
	resp2 := f.request("GET", "/api/pool-gaps", nil, false)
	defer resp2.Body.Close()
	var answer2 []json.RawMessage
	json.NewDecoder(resp2.Body).Decode(&answer2)
	if len(answer2) != 0 {
		t.Fatalf("gaps after auto-decide: %v", answer2)
	}
}

// The recommended-models list is the built-in one until the owner saves a copy; a save replaces it and an empty save restores it.
func TestRecommendedModelsRoundTrip(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	resp := f.request("GET", "/api/recommended-models", nil, false)
	defer resp.Body.Close()
	var first struct {
		Groups  []store.RecommendedRoleModels `json:"groups"`
		BuiltIn bool                          `json:"built_in"`
	}
	json.NewDecoder(resp.Body).Decode(&first)
	if !first.BuiltIn || len(first.Groups) == 0 {
		t.Fatalf("built-in list: %+v", first)
	}
	save := f.request("PUT", "/api/recommended-models", map[string]any{"groups": []store.RecommendedRoleModels{{Roles: []string{"worker"}, Patterns: []string{"gpt-6-mini"}}}}, true)
	defer save.Body.Close()
	if save.StatusCode != http.StatusOK {
		t.Fatalf("save: %d %s", save.StatusCode, f.body(save))
	}
	var second struct {
		Groups  []store.RecommendedRoleModels `json:"groups"`
		BuiltIn bool                          `json:"built_in"`
	}
	json.NewDecoder(save.Body).Decode(&second)
	if second.BuiltIn || len(second.Groups) != 1 || second.Groups[0].Patterns[0] != "gpt-6-mini" {
		t.Fatalf("saved list: %+v", second)
	}
	reset := f.request("PUT", "/api/recommended-models", map[string]any{"groups": []store.RecommendedRoleModels{}}, true)
	defer reset.Body.Close()
	var third struct {
		BuiltIn bool `json:"built_in"`
	}
	json.NewDecoder(reset.Body).Decode(&third)
	if !third.BuiltIn {
		t.Fatalf("reset to built-in: %+v", third)
	}
}

// A project cannot be created while the leader or worker pool is empty; the first project's creation auto-decides them instead.
func TestProjectCreationPoolGuard(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed() // the first project's creation auto-decided the startup pools from the seeded models
	// The startup pools are set (the auto-decide ran), so a second project is created freely.
	resp := f.request("POST", "/api/projects", map[string]string{"name": "second", "folder": f.t.TempDir()}, true)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("second project: %d %s", resp.StatusCode, f.body(resp))
	}
	// With the pools emptied again, the next project is refused with the fix named.
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE role SET spawn_defaults_json='[]' WHERE role_key IN ('leader','worker')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	resp2 := f.request("POST", "/api/projects", map[string]string{"name": "third", "folder": f.t.TempDir()}, true)
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusConflict {
		t.Fatalf("third project: %d %s", resp2.StatusCode, f.body(resp2))
	}
	var refusal struct{ Error, Message string }
	json.NewDecoder(resp2.Body).Decode(&refusal)
	if refusal.Error != "empty_pool" || !strings.Contains(refusal.Message, "has no models") {
		t.Fatalf("refusal: %+v", refusal)
	}
}
