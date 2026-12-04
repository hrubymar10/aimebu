package server

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
	"github.com/hrubymar10/aimebu/v2/internal/usages"
)

// setUsageProfile gives the server a usage reader whose cache reads one status for one provider's active local profile; the reader never
// reaches the network. The cache keeps the fixed provider order, so both local providers are always written.
func setUsageProfile(t *testing.T, f *fixture, provider, status string) {
	t.Helper()
	profile := func(name string) usages.Profile {
		read := "ok"
		if name == provider {
			read = status
		}
		return usages.Profile{ProfileName: "local", Active: true, Status: read}
	}
	snapshot := usages.Response{Providers: []usages.Provider{
		{ProviderName: "codex", Profiles: []usages.Profile{profile("codex")}},
		{ProviderName: "claude-code", Profiles: []usages.Profile{profile("claude-code")}},
	}}
	dir := t.TempDir()
	data, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cache.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	reader, err := usages.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	f.useUsages(reader)
}

// roleDefaultPoolFixture seeds a worker role whose pool names the given tools' native launchers in order, with a machine that runs both.
func roleDefaultPoolFixture(t *testing.T, tools ...string) *fixture {
	t.Helper()
	f := newFixture(t)
	f.seed()
	items := ""
	for _, tool := range tools {
		launcher := f.harness(t, tool, "native")
		if items != "" {
			items += ","
		}
		items += `{"launcher_id":"` + launcher.ID + `","model":"` + roleDefaultModel(tool) + `"}`
		if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE machine_launcher SET enabled=1 WHERE id=?`, launcher.ID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE role SET spawn_defaults_json=? WHERE role_key='worker'`, `[`+items+`]`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	machine := &machineConn{id: f.machineID, sendQueue: make(chan protocol.Frame, 8), done: make(chan struct{}), bound: map[string]int{},
		capabilities: []protocol.CapabilityReport{{Tool: "codex", Environment: adapter.Environment{Variant: "native"}},
			{Tool: "claude", Environment: adapter.Environment{Variant: "native"}}}}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = machine
	f.srv.machineMu.Unlock()
	return f
}

func roleDefaultModel(tool string) string {
	if tool == "codex" {
		return "gpt-6-sol"
	}
	return "haiku"
}

func TestSpawnEffortUsesResolvedPoolTool(t *testing.T) {
	f := roleDefaultPoolFixture(t, "codex")
	spawn := func(key string) (int, string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, f.http.URL+"/api/rooms/"+f.room.ID+"/agents", strings.NewReader(`{"role_key":"worker","effort":"high"}`))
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
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(body)
	}
	if status, body := spawn("pool-effort-codex"); status != http.StatusCreated {
		t.Fatalf("codex pool effort: %d %s", status, body)
	}
	opencode := f.harness(t, "opencode", "native")
	if _, err := f.exec(`UPDATE machine_launcher SET enabled=1 WHERE id=?`, opencode.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.exec(`UPDATE role SET spawn_defaults_json=? WHERE role_key='worker'`,
		`[{"launcher_id":"`+opencode.ID+`","model":"ollama-cloud/gemma4:31b"}]`); err != nil {
		t.Fatal(err)
	}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID].capabilities = append(f.srv.machines[f.machineID].capabilities,
		protocol.CapabilityReport{Tool: "opencode", Environment: adapter.Environment{Variant: "native"}})
	f.srv.machineMu.Unlock()
	if status, body := spawn("pool-effort-opencode"); status != http.StatusBadRequest ||
		!strings.Contains(body, "invalid_effort") || !strings.Contains(body, "opencode") {
		t.Fatalf("opencode pool effort: %d %s", status, body)
	}
}

// spawnRoleDefault spawns a worker with no harness or model named, the pool's own path.
func spawnRoleDefault(t *testing.T, f *fixture, key string) (int, store.AgentCard) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, f.http.URL+"/api/rooms/"+f.room.ID+"/agents", strings.NewReader(`{"role_key":"worker"}`))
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

func TestSpawnDefaultSkipsRejectedLoginAndReportsIt(t *testing.T) {
	f := roleDefaultPoolFixture(t, "claude", "codex")

	setUsageProfile(t, f, "claude-code", "auth_missing")
	status, card := spawnRoleDefault(t, f, "skip-auth-missing")
	if status != http.StatusCreated || !card.DefaultUsed || card.Model != "gpt-6-sol" || card.Tool != "codex" {
		t.Fatalf("rejected entry must be skipped: %d %+v", status, card)
	}
	if len(card.Skipped) != 1 || card.Skipped[0].Tool != "claude" || card.Skipped[0].Model != "haiku" ||
		card.Skipped[0].Provider != "claude-code" || card.Skipped[0].Reason != "login_rejected" || card.AllUnhealthy {
		t.Fatalf("skip not reported: %+v", card.Skipped)
	}
	defaults, err := f.db.RoleSpawnDefaults(t.Context(), f.project.ID, "worker")
	if err != nil || defaults.NextPosition != 2 {
		t.Fatalf("cursor after skip: %+v %v", defaults, err)
	}
	assertRoomNotice(t, f, "spawned per role default: codex/native/gpt-6-sol (skipped claude/native/haiku: login rejected)")

	f2 := roleDefaultPoolFixture(t, "codex", "claude")
	setUsageProfile(t, f2, "codex", "token_expired")
	status, card = spawnRoleDefault(t, f2, "skip-token-expired")
	if status != http.StatusCreated || !card.DefaultUsed || card.Tool != "claude" || card.Model != "haiku" {
		t.Fatalf("expired token must be skipped: %d %+v", status, card)
	}
	if len(card.Skipped) != 1 || card.Skipped[0].Tool != "codex" || card.Skipped[0].Provider != "codex" ||
		card.Skipped[0].Reason != "login_rejected" {
		t.Fatalf("expired-token skip not reported: %+v", card.Skipped)
	}
	assertRoomNotice(t, f2, "spawned per role default: claude/native/haiku (skipped codex/native/gpt-6-sol: login rejected)")
}

func assertRoomNotice(t *testing.T, f *fixture, want string) {
	t.Helper()
	messages, err := f.db.ListMessagesLatest(t.Context(), f.room.ID, 20)
	if err != nil {
		t.Fatal(err)
	}
	for _, message := range messages {
		if strings.Contains(message.Body, want) {
			return
		}
	}
	t.Fatalf("room notice %q missing: %+v", want, messages)
}

func TestSpawnDefaultKeepsHealthyProvider(t *testing.T) {
	f := roleDefaultPoolFixture(t, "claude", "codex")
	setUsageProfile(t, f, "claude-code", "ok")
	status, card := spawnRoleDefault(t, f, "healthy-provider")
	if status != http.StatusCreated || !card.DefaultUsed || card.Tool != "claude" || card.Model != "haiku" {
		t.Fatalf("healthy provider must be picked first: %d %+v", status, card)
	}
	if len(card.Skipped) != 0 || card.AllUnhealthy {
		t.Fatalf("healthy spawn must not report skips: %+v", card.Skipped)
	}
	messages, err := f.db.ListMessagesLatest(t.Context(), f.room.ID, 20)
	if err != nil {
		t.Fatal(err)
	}
	for _, message := range messages {
		if strings.Contains(message.Body, "skipped") {
			t.Fatalf("healthy spawn must not name skips: %+v", messages)
		}
	}
}

func TestSpawnDefaultUnknownUsageStateIsNotSkipped(t *testing.T) {
	for _, status := range []string{"fetch_error", "timeout", "stale_cache", "not_configured", "scope_missing", "refreshing", ""} {
		f := roleDefaultPoolFixture(t, "claude", "codex")
		setUsageProfile(t, f, "claude-code", status)
		spawnStatus, card := spawnRoleDefault(t, f, "unknown-"+status)
		if spawnStatus != http.StatusCreated || !card.DefaultUsed || card.Tool != "claude" || card.Model != "haiku" {
			t.Fatalf("status %q must not skip the entry: %d %+v", status, spawnStatus, card)
		}
		if len(card.Skipped) != 0 || card.AllUnhealthy {
			t.Fatalf("status %q must not report skips: %+v", status, card.Skipped)
		}
	}
	f := roleDefaultPoolFixture(t, "claude", "codex")
	spawnStatus, card := spawnRoleDefault(t, f, "no-usage-reader")
	if spawnStatus != http.StatusCreated || !card.DefaultUsed || card.Tool != "claude" || len(card.Skipped) != 0 {
		t.Fatalf("no usage reader must not skip anything: %d %+v", spawnStatus, card)
	}
}

func TestSpawnDefaultAllEntriesUnhealthyFallsBackAndSaysSo(t *testing.T) {
	f := roleDefaultPoolFixture(t, "claude", "codex")
	dir := t.TempDir()
	snapshot := usages.Response{Providers: []usages.Provider{
		{ProviderName: "claude-code", Profiles: []usages.Profile{{ProfileName: "local", Active: true, Status: "auth_missing"}}},
		{ProviderName: "codex", Profiles: []usages.Profile{{ProfileName: "local", Active: true, Status: "token_expired"}}},
	}}
	data, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cache.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	reader, err := usages.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	f.useUsages(reader)
	status, card := spawnRoleDefault(t, f, "all-unhealthy")
	if status != http.StatusCreated || !card.DefaultUsed || card.Tool != "claude" || card.Model != "haiku" {
		t.Fatalf("all unhealthy must fall back to the first entry: %d %+v", status, card)
	}
	if !card.AllUnhealthy || len(card.Skipped) != 2 {
		t.Fatalf("all-unhealthy fallback must say so: %+v skipped=%+v", card, card.Skipped)
	}
	defaults, err := f.db.RoleSpawnDefaults(t.Context(), f.project.ID, "worker")
	if err != nil || defaults.NextPosition != 1 {
		t.Fatalf("cursor after fallback: %+v %v", defaults, err)
	}
	assertRoomNotice(t, f, "spawned per role default: claude/native/haiku (every configured default entry is unhealthy: "+
		"claude/native/haiku: login rejected; codex/native/gpt-6-sol: login rejected)")
}

func TestSpawnExplicitChoiceUnaffectedByRejectedLogin(t *testing.T) {
	f := roleDefaultPoolFixture(t, "claude", "codex")
	setUsageProfile(t, f, "claude-code", "auth_missing")
	req, _ := http.NewRequest(http.MethodPost, f.http.URL+"/api/rooms/"+f.room.ID+"/agents",
		strings.NewReader(`{"role_key":"worker","tool":"claude","variant":"native","model":"haiku"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", f.csrf)
	req.Header.Set("Idempotency-Key", "explicit-rejected-login")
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
	if resp.StatusCode != http.StatusCreated || card.DefaultUsed || card.Tool != "claude" || card.Model != "haiku" || len(card.Skipped) != 0 || card.AllUnhealthy {
		t.Fatalf("explicit spawn must be unchanged: %d %+v", resp.StatusCode, card)
	}
}

func TestSpawnUsesRoleDefaultAndReplaysSameChoice(t *testing.T) {
	f := newFixture(t)
	f.seed()
	codex := f.harness(t, "codex", "native")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE machine_launcher SET enabled=1 WHERE id=?`, codex.ID); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE role SET spawn_defaults_json=? WHERE role_key='worker'`,
			`[{"launcher_id":"`+codex.ID+`","model":"gpt-6-sol"}]`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	machine := &machineConn{id: f.machineID, sendQueue: make(chan protocol.Frame, 64), done: make(chan struct{}), bound: map[string]int{},
		capabilities: []protocol.CapabilityReport{{Tool: "codex", Environment: adapter.Environment{Variant: "native"}}}}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = machine
	f.srv.machineMu.Unlock()
	// A machine that exists and has a folder for the project, but no harness for the default: the request names it, so the default's machine
	// does not replace it. (A machine that does not exist is 404 machine_not_found, before any default is looked at.)
	var other store.Machine
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		var err error
		if other, err = tx.CreateMachine(store.Machine{Name: "other-box", KeyHash: "key-other", Approved: true}); err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO project_machine_folder(project_id,machine_id,folder) VALUES (?,?,?)`, f.project.ID, other.ID, "/srv/other")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	wrongMachine, _ := http.NewRequest(http.MethodPost, f.http.URL+"/api/rooms/"+f.room.ID+"/agents",
		strings.NewReader(`{"role_key":"worker","machine_id":"`+other.ID+`"}`))
	wrongMachine.Header.Set("Content-Type", "application/json")
	wrongMachine.Header.Set("X-CSRF-Token", f.csrf)
	wrongMachine.Header.Set("Idempotency-Key", "role-default-wrong-machine")
	wrongMachine.AddCookie(f.cookie)
	wrongResponse, err := http.DefaultClient.Do(wrongMachine)
	if err != nil {
		t.Fatal(err)
	}
	wrongResponse.Body.Close()
	if wrongResponse.StatusCode != http.StatusBadRequest {
		t.Fatalf("requested machine must not be replaced by default: %d", wrongResponse.StatusCode)
	}
	spawn := func() (int, store.AgentCard) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, f.http.URL+"/api/rooms/"+f.room.ID+"/agents", strings.NewReader(`{"role_key":"worker"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", f.csrf)
		req.Header.Set("Idempotency-Key", "role-default-spawn")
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
	status, first := spawn()
	if status != http.StatusCreated || first.ID == "" || !first.DefaultUsed || first.Model != "gpt-6-sol" || first.DefaultSelection == nil || first.DefaultSelection.LauncherID != codex.ID {
		t.Fatalf("default spawn: %d %+v", status, first)
	}
	status, replay := spawn()
	if status != http.StatusCreated || replay.ID != first.ID || !replay.DefaultUsed || replay.DefaultSelection == nil || replay.DefaultSelection.LauncherID != codex.ID {
		t.Fatalf("keyed replay: %d %+v", status, replay)
	}
	defaults, err := f.db.RoleSpawnDefaults(t.Context(), f.project.ID, "worker")
	if err != nil || defaults.NextPosition != 1 {
		t.Fatalf("cursor after replay: %+v %v", defaults, err)
	}
	messages, err := f.db.ListMessagesLatest(t.Context(), f.room.ID, 20)
	if err != nil {
		t.Fatal(err)
	}
	foundNote := false
	for _, message := range messages {
		foundNote = foundNote || strings.Contains(message.Body, "spawned per role default: codex/native/gpt-6-sol")
	}
	if !foundNote {
		t.Fatalf("default spawn has no room notice: %+v", messages)
	}
}

func TestSpawnExplicitDefaultWithOmittedModel(t *testing.T) {
	f := newFixture(t)
	f.seed()
	codex := f.harness(t, "codex", "native")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE machine_launcher SET enabled=1 WHERE id=?`, codex.ID); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE role SET spawn_defaults_json=? WHERE role_key='worker'`,
			`[{"launcher_id":"`+codex.ID+`","model":"gpt-6-sol"}]`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	machine := &machineConn{id: f.machineID, sendQueue: make(chan protocol.Frame, 8), done: make(chan struct{}), bound: map[string]int{},
		capabilities: []protocol.CapabilityReport{{Tool: "codex", Environment: adapter.Environment{Variant: "native"}}}}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = machine
	f.srv.machineMu.Unlock()
	request, _ := http.NewRequest(http.MethodPost, f.http.URL+"/api/rooms/"+f.room.ID+"/agents",
		strings.NewReader(`{"role_key":"worker","tool":"codex","variant":"native","launcher_id":"`+codex.ID+`","machine_id":"`+f.machineID+`"}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-CSRF-Token", f.csrf)
	request.Header.Set("Idempotency-Key", "role-default-omitted-model")
	request.AddCookie(f.cookie)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	var card store.AgentCard
	if err := json.Unmarshal(body, &card); err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusCreated || !card.DefaultUsed || card.Model != "gpt-6-sol" {
		t.Fatalf("omitted model should use role default: %d %+v body=%s", response.StatusCode, card, body)
	}
	defaults, err := f.db.RoleSpawnDefaults(t.Context(), f.project.ID, "worker")
	if err != nil || defaults.NextPosition != 1 {
		t.Fatalf("cursor after omitted model: %+v %v", defaults, err)
	}
}

func TestLeadSpawnMatchesDefaultByVariantWithoutLauncherID(t *testing.T) {
	f := newFixture(t)
	f.seed()
	codex := f.harness(t, "codex", "native")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE machine_launcher SET enabled=1 WHERE id=?`, codex.ID); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE role SET spawn_defaults_json=? WHERE role_key='reviewer'`,
			`[{"launcher_id":"`+codex.ID+`","model":"gpt-6-sol"}]`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	machine := &machineConn{id: f.machineID, sendQueue: make(chan protocol.Frame, 8), done: make(chan struct{}), bound: map[string]int{},
		capabilities: []protocol.CapabilityReport{{Tool: "codex", Environment: adapter.Environment{Variant: "native"}},
			{Tool: "fake", Environment: adapter.Environment{Variant: "test"}}}}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = machine
	f.srv.machineMu.Unlock()
	_, key := f.createToolAgent(t, "role_leader_default")
	response := f.toolPost(t, "/api/agent/agents", key, "role-default-variant", map[string]string{
		"room_id": f.room.ID, "role_key": "reviewer", "tool": "codex", "variant": "native", "model": "gpt-6-sol",
	})
	defer response.Body.Close()
	var card store.AgentCard
	if err := json.NewDecoder(response.Body).Decode(&card); err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusCreated || !card.DefaultUsed || card.DefaultSelection == nil ||
		card.DefaultSelection.LauncherID != codex.ID {
		t.Fatalf("lead default without launcher ID: %d %+v", response.StatusCode, card)
	}
}

func TestMatchingRoleDefaultInheritsOnlyOmittedMachine(t *testing.T) {
	f := newFixture(t)
	launcher := f.harness(t, "codex", "native")
	selection := roleSpawnSelection{Request: spawnRequest{MachineID: "mch_remote", Tool: "codex", Variant: "native",
		LauncherID: launcher.ID, Model: "gpt-6-sol"}}
	request := spawnRequest{Tool: "codex", Variant: "native", Model: "gpt-6-sol"}
	if err := f.srv.inheritRoleDefaultMachine(t.Context(), &request, selection); err != nil || request.MachineID != "mch_remote" {
		t.Fatalf("matching choice did not inherit machine: %+v %v", request, err)
	}
	request = spawnRequest{MachineID: "mch_explicit", Tool: "codex", Variant: "native", Model: "gpt-6-sol"}
	if err := f.srv.inheritRoleDefaultMachine(t.Context(), &request, selection); err != nil || request.MachineID != "mch_explicit" {
		t.Fatalf("explicit machine was replaced: %+v %v", request, err)
	}
	request = spawnRequest{Tool: "codex", Variant: "native", Model: "gpt-6-luna"}
	if err := f.srv.inheritRoleDefaultMachine(t.Context(), &request, selection); err != nil || request.MachineID != "" {
		t.Fatalf("different model inherited default machine: %+v %v", request, err)
	}
}

func TestSpawnInheritsMatchingRoleDefaultMachine(t *testing.T) {
	t.Setenv("AIMEBU_FORCE_ENABLE_REMOTE_MACHINES", "1") // this test pairs and uses a remote machine
	f := newFixture(t)
	f.seed()
	var remote store.Machine
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		var err error
		remote, err = tx.CreateMachine(store.Machine{Name: "remote-default", KeyHash: "remote-key", Approved: true})
		if err != nil {
			return err
		}
		if _, err = tx.Exec(`INSERT INTO project_machine_folder(project_id,machine_id,folder) VALUES (?,?,?)`,
			f.project.ID, remote.ID, "/remote/project"); err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO project_machine_allowed(project_id,machine_id,approved_by,approved_at)
			SELECT ?,?,id,? FROM user WHERE login='owner'`, f.project.ID, remote.ID, "now")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	launcher, err := f.db.SaveLauncher(t.Context(), "owner", store.Launcher{
		MachineID: remote.ID, Tool: "codex", Name: "native", Command: "codex", Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.ReplaceHarnessModels(t.Context(), "owner", remote.ID, launcher.ID,
		[]store.HarnessModel{{Slug: "gpt-6-sol", Label: "GPT-6 Sol", Default: true}}); err != nil {
		t.Fatal(err)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE role SET spawn_defaults_json=? WHERE role_key='worker'`,
			`[{"launcher_id":"`+launcher.ID+`","model":"gpt-6-sol"}]`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	machine := &machineConn{id: remote.ID, sendQueue: make(chan protocol.Frame, 8), done: make(chan struct{}), bound: map[string]int{},
		supportsPathProbe: true, capabilities: []protocol.CapabilityReport{{Tool: "codex", Environment: adapter.Environment{Variant: "native"}}}}
	f.srv.machineMu.Lock()
	f.srv.machines[remote.ID] = machine
	f.srv.machineMu.Unlock()
	t.Cleanup(func() { close(machine.done) })
	go func() {
		for {
			select {
			case request := <-machine.sendQueue:
				if request.Type != protocol.PathProbe {
					continue
				}
				machine.harnessMu.Lock()
				waiter := machine.pathPending[request.ReqID]
				machine.harnessMu.Unlock()
				waiter <- protocol.Frame{V: protocol.Version, Type: protocol.PathResult, ReqID: request.ReqID, CanonicalPath: request.CheckoutPath}
			case <-machine.done:
				return
			}
		}
	}()
	request, _ := http.NewRequest(http.MethodPost, f.http.URL+"/api/rooms/"+f.room.ID+"/agents",
		strings.NewReader(`{"role_key":"worker","tool":"codex","variant":"native","model":"gpt-6-sol"}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-CSRF-Token", f.csrf)
	request.Header.Set("Idempotency-Key", "inherit-remote-default")
	request.AddCookie(f.cookie)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	var card store.AgentCard
	if err := json.Unmarshal(body, &card); err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusCreated || card.MachineID != remote.ID || !card.DefaultUsed {
		t.Fatalf("matching role default must choose remote machine: %d %+v body=%s", response.StatusCode, card, body)
	}
}

func TestNextRoleSpawnDefaultSkipsUnavailableAndAdvances(t *testing.T) {
	f := newFixture(t)
	f.seed()
	ctx := context.Background()
	codex := f.harness(t, "codex", "native")
	claude := f.harness(t, "claude", "native")
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE machine_launcher SET enabled=1 WHERE id IN (?,?)`, codex.ID, claude.ID)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE role SET spawn_defaults_json=?,spawn_pick_mode='in_turn' WHERE role_key='worker'`,
			`[{"launcher_id":"`+claude.ID+`","model":"haiku"},{"launcher_id":"`+codex.ID+`","model":"gpt-6-sol"},{"launcher_id":"`+codex.ID+`","model":"gpt-6-luna"}]`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	machine := &machineConn{id: f.machineID, sendQueue: make(chan protocol.Frame, 8), done: make(chan struct{}), bound: map[string]int{},
		capabilities: []protocol.CapabilityReport{{Tool: "codex", Environment: adapter.Environment{Variant: "native"}}}}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = machine
	f.srv.machineMu.Unlock()
	first, ok, err := f.srv.nextRoleSpawnDefault(ctx, f.project.ID, "worker", "")
	if err != nil || !ok || first.Choice.LauncherID != codex.ID || first.Choice.Model != "gpt-6-sol" || first.Steps != 2 {
		t.Fatalf("first: %+v %t %v", first, ok, err)
	}
	if _, ok, err := f.srv.nextRoleSpawnDefault(ctx, f.project.ID, "worker", "mch_other"); err != nil || ok {
		t.Fatalf("other machine must have no default: %t %v", ok, err)
	}
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		return tx.AdvanceRoleSpawnCursor(f.project.ID, first.Defaults.RoleID, first.Defaults.NextPosition, first.Steps)
	}); err != nil {
		t.Fatal(err)
	}
	second, ok, err := f.srv.nextRoleSpawnDefault(ctx, f.project.ID, "worker", "")
	if err != nil || !ok || second.Choice.Model != "gpt-6-luna" || second.Steps != 1 {
		t.Fatalf("second: %+v %t %v", second, ok, err)
	}
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE role SET spawn_pick_mode='randomly' WHERE role_key='worker'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 8; i++ {
		item, ok, err := f.srv.nextRoleSpawnDefault(ctx, f.project.ID, "worker", "")
		if err != nil || !ok || item.Choice.LauncherID != codex.ID {
			t.Fatalf("random available: %+v %t %v", item, ok, err)
		}
	}
	f.srv.machineMu.Lock()
	delete(f.srv.machines, f.machineID)
	f.srv.machineMu.Unlock()
	_, ok, err = f.srv.nextRoleSpawnDefault(ctx, f.project.ID, "worker", "")
	if err != nil || ok {
		t.Fatalf("offline fallback: %t %v", ok, err)
	}
}

func TestSpawnDefaultUnavailableWarnsAndAcceptsManualChoice(t *testing.T) {
	f := newFixture(t)
	f.seed()
	codex := f.harness(t, "codex", "native")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE role SET spawn_defaults_json=? WHERE role_key='worker'`,
			`[{"launcher_id":"`+codex.ID+`","model":"gpt-6-sol"}]`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	machine := &machineConn{id: f.machineID, sendQueue: make(chan protocol.Frame, 8), done: make(chan struct{}), bound: map[string]int{},
		capabilities: []protocol.CapabilityReport{{Tool: "fake", Environment: adapter.Environment{Variant: "test"}}}}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = machine
	f.srv.machineMu.Unlock()
	req, _ := http.NewRequest(http.MethodPost, f.http.URL+"/api/rooms/"+f.room.ID+"/agents", strings.NewReader(`{"role_key":"worker"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", f.csrf)
	req.Header.Set("Idempotency-Key", "missing-default")
	req.AddCookie(f.cookie)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("omitted unavailable default: %d", resp.StatusCode)
	}
	status, _, raw := f.spawnRequest(t, "manual-after-default", "worker")
	if status != http.StatusCreated {
		t.Fatalf("manual choice: %d %+v", status, raw)
	}
	messages, err := f.db.ListMessagesLatest(t.Context(), f.room.ID, 20)
	if err != nil {
		t.Fatal(err)
	}
	var unavailable, manual bool
	for _, message := range messages {
		unavailable = unavailable || strings.Contains(message.Body, "No configured default agent for worker is available")
		manual = manual || strings.Contains(message.Body, "manual harness and model were used")
	}
	if !unavailable || !manual {
		t.Fatalf("missing room warnings: %+v", messages)
	}
}

func TestLeadSpawnDeviationRequiresReason(t *testing.T) {
	f := newFixture(t)
	f.seed()
	codex := f.harness(t, "codex", "native")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE machine_launcher SET enabled=1 WHERE id=?`, codex.ID); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE role SET spawn_defaults_json=? WHERE role_key='reviewer'`,
			`[{"launcher_id":"`+codex.ID+`","model":"gpt-6-sol"}]`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	machine := &machineConn{id: f.machineID, sendQueue: make(chan protocol.Frame, 8), done: make(chan struct{}), bound: map[string]int{},
		capabilities: []protocol.CapabilityReport{{Tool: "codex", Environment: adapter.Environment{Variant: "native"}}, {Tool: "fake", Environment: adapter.Environment{Variant: "test"}}}}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = machine
	f.srv.machineMu.Unlock()
	selection, available, err := f.srv.nextRoleSpawnDefault(t.Context(), f.project.ID, "reviewer", "")
	if err != nil || !available || selection.Choice.LauncherID != codex.ID {
		t.Fatalf("configured default: %+v %t %v", selection, available, err)
	}
	_, key := f.createToolAgent(t, "role_leader_default")
	manual := map[string]string{"room_id": f.room.ID, "role_key": "reviewer", "tool": "fake", "variant": "test", "model": "test"}
	// A choice outside the role's pool is refused with model_not_approved
	// first: a reason alone no longer gets an agent past the pool.
	resp := f.toolPost(t, "/api/agent/agents", key, "deviation-no-reason", manual)
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("outside the pool: %d", resp.StatusCode)
	}
	manual["reason"] = "A small isolated review is enough"
	resp = f.toolPost(t, "/api/agent/agents", key, "deviation-reason-only", manual)
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("reason alone outside the pool: %d", resp.StatusCode)
	}
	// A person's message approving the exact choice lets the spawn through.
	approval, err := f.db.InsertMessage(t.Context(), store.Message{RoomID: f.room.ID, AuthorKind: "user", AuthorID: "usr_owner", Body: "fake with the test model is fine for this review"})
	if err != nil {
		t.Fatal(err)
	}
	manual["approved_by"] = approval.ID
	resp = f.toolPost(t, "/api/agent/agents", key, "deviation-with-reason", manual)
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("approved deviation: %d", resp.StatusCode)
	}
	messages, err := f.db.ListMessagesLatest(t.Context(), f.room.ID, 20)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, message := range messages {
		found = found || strings.Contains(message.Body, manual["reason"])
	}
	if !found {
		t.Fatalf("deviation reason missing from room: %+v", messages)
	}
}

// A role-default pool that names a launcher on a remote machine must not break the whole walk while remote
// machines are disabled: the entry is skipped (ordered and random alike), and a spawn with machine_id omitted
// still succeeds on the host. Regression for the role-default walk aborting on the disabled-machine refusal.
func TestRoleDefaultPoolSkipsDisabledRemoteEntry(t *testing.T) {
	f := newFixture(t)
	f.seed()
	codex := f.harness(t, "codex", "native")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE machine_launcher SET enabled=1 WHERE id=?`, codex.ID); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var remote store.Machine
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		var err error
		remote, err = tx.CreateMachine(store.Machine{Name: "remote-pool", KeyHash: "remote-key", Approved: true})
		if err != nil {
			return err
		}
		if _, err = tx.Exec(`INSERT INTO project_machine_folder(project_id,machine_id,folder) VALUES (?,?,?)`,
			f.project.ID, remote.ID, "/remote/project"); err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO project_machine_allowed(project_id,machine_id,approved_by,approved_at)
			SELECT ?,?,id,? FROM user WHERE login='owner'`, f.project.ID, remote.ID, "now")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	remoteLauncher, err := f.db.SaveLauncher(t.Context(), "owner", store.Launcher{
		MachineID: remote.ID, Tool: "claude", Name: "native", Command: "claude", Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	hostConn := &machineConn{id: f.machineID, sendQueue: make(chan protocol.Frame, 8), done: make(chan struct{}), bound: map[string]int{},
		capabilities: []protocol.CapabilityReport{{Tool: "codex", Environment: adapter.Environment{Variant: "native"}}}}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = hostConn
	f.srv.machineMu.Unlock()
	t.Cleanup(func() { close(hostConn.done) })
	// The remote entry first, the host entry second: an ordered walk reaches the remote one on the first step.
	setDefaults := func(mode string) {
		t.Helper()
		if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE role SET spawn_defaults_json=?,spawn_pick_mode=? WHERE role_key='worker'`,
				`[{"launcher_id":"`+remoteLauncher.ID+`","model":"sonnet"},{"launcher_id":"`+codex.ID+`","model":"gpt-6-sol"}]`, mode)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	// Ordered: the walk skips the disabled remote entry and answers with the host entry.
	setDefaults("in_turn")
	item, ok, err := f.srv.nextRoleSpawnDefault(t.Context(), f.project.ID, "worker", "")
	if err != nil || !ok || item.Choice.LauncherID != codex.ID {
		t.Fatalf("ordered walk skipped nothing or answered wrongly: %+v %t %v", item, ok, err)
	}
	// Random: any order of the walk must answer with the host entry, never the disabled remote one.
	setDefaults("randomly")
	for i := 0; i < 6; i++ {
		item, ok, err := f.srv.nextRoleSpawnDefault(t.Context(), f.project.ID, "worker", "")
		if err != nil || !ok || item.Choice.LauncherID != codex.ID {
			t.Fatalf("random walk picked a disabled remote entry or failed: %+v %t %v", item, ok, err)
		}
	}
	// A spawn with machine_id omitted succeeds on the host instead of failing the walk.
	request, _ := http.NewRequest(http.MethodPost, f.http.URL+"/api/rooms/"+f.room.ID+"/agents",
		strings.NewReader(`{"role_key":"worker","tool":"codex","variant":"native","model":"gpt-6-sol"}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-CSRF-Token", f.csrf)
	request.Header.Set("Idempotency-Key", "spawn-skip-remote-default")
	request.AddCookie(f.cookie)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	var card store.AgentCard
	if err := json.Unmarshal(body, &card); err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusCreated || card.MachineID != f.machineID {
		t.Fatalf("spawn with machine_id omitted = %d %+v body=%s", response.StatusCode, card, body)
	}
}
