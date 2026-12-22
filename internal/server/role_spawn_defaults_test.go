package server

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
	"github.com/hrubymar10/aimebu/v2/internal/usages"
	"github.com/hrubymar10/aimebu/v2/internal/usages/providers"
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
	reader, err := newIsolatedUsages(dir)
	if err != nil {
		t.Fatal(err)
	}
	f.useUsages(reader)
}

// roleDefaultPoolFixture seeds a worker role whose pool names the given tools' native launchers in order, with a machine that runs them.
func roleDefaultPoolFixture(t *testing.T, tools ...string) *fixture {
	t.Helper()
	f := newFixture(t)
	f.seed()
	items := ""
	caps := []protocol.CapabilityReport{}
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
		caps = append(caps, protocol.CapabilityReport{Tool: tool, Environment: adapter.Environment{Variant: "native"}})
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE role SET spawn_defaults_json=? WHERE role_key='worker'`, `[`+items+`]`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// The fake adapter is always listed so a helper can spawn a placeholder agent explicitly (which never advances the rotation cursor).
	caps = append(caps, protocol.CapabilityReport{Tool: "fake", Environment: adapter.Environment{Variant: "test"}})
	machine := &machineConn{id: f.machineID, sendQueue: make(chan protocol.Frame, 8), done: make(chan struct{}), bound: map[string]int{},
		capabilities: caps}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = machine
	f.srv.machineMu.Unlock()
	return f
}

func roleDefaultModel(tool string) string {
	switch tool {
	case "codex":
		return "gpt-6-sol"
	case "claude":
		return "haiku"
	case "pi", "opencode":
		return "ollama-cloud/gemma4:31b"
	default:
		return "test"
	}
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

// setUsageProfileFull gives the server a usage reader whose cache reads the given profile as one provider's active local profile; the reader
// never reaches the network. Unlike setUsageProfile it carries the whole profile, so a test can name windows and error details.
func setUsageProfileFull(t *testing.T, f *fixture, provider string, profile usages.Profile) {
	t.Helper()
	setUsageProfiles(t, f, map[string]usages.Profile{provider: profile})
}

// setUsageProfiles gives the server a usage reader whose cache reads the given profiles as the named providers' active local
// profiles; a provider the map does not name reads a healthy `local` profile. Unlike a second setUsageProfileFull call it keeps
// every provider named so far: each call builds the whole snapshot, so a test that needs two prelimited providers names both.
func setUsageProfiles(t *testing.T, f *fixture, profiles map[string]usages.Profile) {
	t.Helper()
	named := make(map[string]usages.Profile, len(profiles))
	for provider, profile := range profiles {
		profile.Active = true
		if profile.ProfileName == "" {
			profile.ProfileName = "local"
		}
		switch provider {
		case "codex", "claude-code", "ollama-cloud":
			named[provider] = profile
		default:
			t.Fatalf("unsupported provider %q", provider)
		}
	}
	other := usages.Profile{ProfileName: "local", Active: true, Status: "ok"}
	codex, claudeCode := other, other
	if profile, ok := named["codex"]; ok {
		codex = profile
	}
	if profile, ok := named["claude-code"]; ok {
		claudeCode = profile
	}
	snapshot := usages.Response{Providers: []usages.Provider{
		{ProviderName: "codex", Profiles: []usages.Profile{codex}},
		{ProviderName: "claude-code", Profiles: []usages.Profile{claudeCode}},
	}}
	if profile, ok := named["ollama-cloud"]; ok {
		snapshot.Providers = append(snapshot.Providers, usages.Provider{ProviderName: "ollama-cloud", Profiles: []usages.Profile{profile}})
	}
	dir := t.TempDir()
	data, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cache.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	reader, err := newIsolatedUsages(dir)
	if err != nil {
		t.Fatal(err)
	}
	f.useUsages(reader)
}

// A pool entry rejected after the pick in rotation order was never passed over: the spawn reports no skipped entries and the room
// notice stays clean, on the unpinned pick and on a pinned pick alike (docs/api.md: skipped lists the entries the pick passed over).
func TestSpawnPastARejectedEntryReportsNoSkips(t *testing.T) {
	f := roleDefaultPoolFixture(t, "codex", "claude")
	setUsageProfile(t, f, "claude-code", "auth_missing")
	status, card := spawnRoleDefault(t, f, "skip-after-pick")
	if status != http.StatusCreated || !card.DefaultUsed || card.Tool != "codex" || card.Model != "gpt-6-sol" {
		t.Fatalf("healthy first entry must be picked: %d %+v", status, card)
	}
	if len(card.Skipped) != 0 || card.AllUnhealthy {
		t.Fatalf("an entry after the pick is not a skip: %+v", card.Skipped)
	}
	for _, message := range func() []store.Message {
		messages, err := f.db.ListMessagesLatest(t.Context(), f.room.ID, 20)
		if err != nil {
			t.Fatal(err)
		}
		return messages
	}() {
		if strings.Contains(message.Body, "skipped") {
			t.Fatalf("the room notice names an entry the pick never passed over: %q", message.Body)
		}
	}
	// A pinned pick of the healthy first entry reports no skips either (its own walk, the cursor still on that entry).
	f2 := roleDefaultPoolFixture(t, "codex", "claude")
	setUsageProfile(t, f2, "claude-code", "auth_missing")
	request, _ := http.NewRequest(http.MethodPost, f2.http.URL+"/api/rooms/"+f2.room.ID+"/agents",
		strings.NewReader(`{"role_key":"worker","tool":"codex","variant":"native"}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-CSRF-Token", f2.csrf)
	request.Header.Set("Idempotency-Key", "pin-skip-after-pick")
	request.AddCookie(f2.cookie)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	var pinned store.AgentCard
	json.NewDecoder(response.Body).Decode(&pinned)
	response.Body.Close()
	if response.StatusCode != http.StatusCreated || !pinned.DefaultUsed || pinned.Model != "gpt-6-sol" || len(pinned.Skipped) != 0 {
		t.Fatalf("pinned pick past a rejected entry: %d %+v %+v", response.StatusCode, pinned, pinned.Skipped)
	}
}

// A random pick happens after the whole pool walk, so every entry the walk rejected was passed over by this spawn: the picked
// selection reports all of them, an unpinned and a pinned pick alike, the way random mode reported them before the per-pick
// skip prefixes existed.
func TestSpawnRandomPickReportsEverySkippedEntry(t *testing.T) {
	f := roleDefaultPoolFixture(t, "codex", "claude")
	setUsageProfile(t, f, "claude-code", "auth_missing")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE role SET spawn_pick_mode='randomly' WHERE role_key='worker'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	status, card := spawnRoleDefault(t, f, "random-skip-reported")
	if status != http.StatusCreated || !card.DefaultUsed || card.Tool != "codex" || card.Model != "gpt-6-sol" {
		t.Fatalf("the only healthy entry must be picked: %d %+v", status, card)
	}
	if len(card.Skipped) != 1 || card.Skipped[0].Tool != "claude" || card.Skipped[0].Model != "haiku" ||
		card.Skipped[0].Provider != "claude-code" || card.Skipped[0].Reason != "login_rejected" || card.AllUnhealthy {
		t.Fatalf("a random pick must report the entry its walk rejected: %+v", card.Skipped)
	}
	assertRoomNotice(t, f, "spawned per role default: codex/native/gpt-6-sol (skipped claude/native/haiku: login rejected)")

	// A pinned random pick reports the same: the pin matched the healthy codex entry, and the rejected claude entry was passed over.
	f2 := roleDefaultPoolFixture(t, "codex", "claude")
	setUsageProfile(t, f2, "claude-code", "auth_missing")
	if err := f2.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE role SET spawn_pick_mode='randomly' WHERE role_key='worker'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	request, _ := http.NewRequest(http.MethodPost, f2.http.URL+"/api/rooms/"+f2.room.ID+"/agents",
		strings.NewReader(`{"role_key":"worker","tool":"codex","variant":"native"}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-CSRF-Token", f2.csrf)
	request.Header.Set("Idempotency-Key", "random-pin-skip-reported")
	request.AddCookie(f2.cookie)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	var pinned store.AgentCard
	json.NewDecoder(response.Body).Decode(&pinned)
	response.Body.Close()
	if response.StatusCode != http.StatusCreated || !pinned.DefaultUsed || pinned.Tool != "codex" || pinned.Model != "gpt-6-sol" ||
		len(pinned.Skipped) != 1 || pinned.Skipped[0].Tool != "claude" || pinned.Skipped[0].Reason != "login_rejected" {
		t.Fatalf("a pinned random pick must report the rejected entry: %d %+v %+v", response.StatusCode, pinned, pinned.Skipped)
	}
	assertRoomNotice(t, f2, "spawned per role default: codex/native/gpt-6-sol (skipped claude/native/haiku: login rejected)")
}

// A pool whose first entry's provider has an exhausted usage window must pick the next healthy entry and say the skip was a usage limit:
// the same behavior the login_rejected skip already has (TestSpawnDefaultSkipsRejectedLoginAndReportsIt).
func TestSpawnDefaultSkipsUsageLimitedEntry(t *testing.T) {
	f := roleDefaultPoolFixture(t, "codex", "claude")
	reset := time.Now().Add(time.Hour).UTC()
	setUsageProfileFull(t, f, "codex", usages.Profile{Status: "ok",
		Windows: []usages.Window{{Key: "weekly", PercentUsed: 100, ResetAt: &reset}}})
	status, card := spawnRoleDefault(t, f, "skip-usage-limited")
	if status != http.StatusCreated || !card.DefaultUsed || card.Tool != "claude" || card.Model != "haiku" {
		t.Fatalf("usage-limited entry must be skipped: %d %+v", status, card)
	}
	if len(card.Skipped) != 1 || card.Skipped[0].Tool != "codex" || card.Skipped[0].Model != "gpt-6-sol" ||
		card.Skipped[0].Provider != "codex" || card.Skipped[0].Reason != "usage_limited" || card.AllUnhealthy {
		t.Fatalf("usage-limit skip not reported: %+v", card.Skipped)
	}
	assertRoomNotice(t, f, "spawned per role default: claude/native/haiku (skipped codex/native/gpt-6-sol: usage limited)")
}

// A plain HTTP 429 is a transient rate limit, not a usage cap: the entry stays eligible and is picked as today.
func TestSpawnDefaultKeepsTransientRateLimited(t *testing.T) {
	f := roleDefaultPoolFixture(t, "codex", "claude")
	setUsageProfileFull(t, f, "codex", usages.Profile{Status: "fetch_error", ErrorKind: "rate_limited",
		ErrorDetail: &providers.ErrorDetail{Fields: map[string]string{"usage.http_status": "http_429"}}})
	status, card := spawnRoleDefault(t, f, "transient-rate-limited")
	if status != http.StatusCreated || !card.DefaultUsed || card.Tool != "codex" || card.Model != "gpt-6-sol" {
		t.Fatalf("transient rate limit must not skip the entry: %d %+v", status, card)
	}
	if len(card.Skipped) != 0 || card.AllUnhealthy {
		t.Fatalf("transient rate limit must not report skips: %+v", card.Skipped)
	}
}

// limitPoolAgent seeds an agent of tool on the host machine whose last turn met the provider's usage limit (a 429 usage_limit_reached),
// in force until an hour from now, the way the store records it (internal/store/provider_limit.go).
func limitPoolAgent(t *testing.T, f *fixture, key, tool string) {
	t.Helper()
	host, err := f.srv.Store.HostMachine(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// An explicit (non-default) spawn never advances the rotation cursor, so the test's own default spawn still starts at the first entry.
	status, card, raw := f.spawnRequest(t, key, "worker")
	if status != 201 || card.ID == "" {
		t.Fatalf("spawn=%d %+v", status, raw)
	}
	stamp := func(at time.Time) string { return at.UTC().Format("2006-01-02T15:04:05.000000000Z") }
	turnID := "turn_" + key
	if err := f.db.Tx(context.Background(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE agent SET tool=?, machine_id=? WHERE id=?`, tool, host.ID, card.ID); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO turn(id,agent_id,session_id,generation,room_id,attempt,mode,exec,outcome,settle)
			SELECT ?,?,s.id,0,?,1,'normal','exited','failed','settled' FROM session s WHERE s.agent_id=? LIMIT 1`,
			turnID, card.ID, f.room.ID, card.ID); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO provider_limit(agent_id,turn_id,detected_at,reset_at,tool) VALUES (?,?,?,?,?)`,
			card.ID, turnID, stamp(time.Now()), stamp(time.Now().Add(time.Hour)), tool)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// A profile that failed its last fetch keeps the previous windows but carries the errored status (`fetch_error` or `timeout`,
// internal/usages/extra.go:64, internal/usages/usages.go:485-489): the retained cap is not this account's confirmed state, so it must never
// skip. The entry stays eligible.
func TestSpawnDefaultKeepsErroredRetainedWindow(t *testing.T) {
	f := roleDefaultPoolFixture(t, "codex", "claude")
	reset := time.Now().Add(time.Hour).UTC()
	setUsageProfileFull(t, f, "codex", usages.Profile{Status: "fetch_error", ErrorKind: "fetch_failed", Stale: true,
		Windows: []usages.Window{{Key: "weekly", PercentUsed: 100, ResetAt: &reset}}})
	status, card := spawnRoleDefault(t, f, "errored-retained-window")
	if status != http.StatusCreated || !card.DefaultUsed || card.Tool != "codex" || len(card.Skipped) != 0 {
		t.Fatalf("errored profile with retained windows must not skip the entry: %d %+v", status, card)
	}
}

// A provider limit the store still has on record for a tool on the launcher's machine — the agent's last turn met the provider's usage
// limit — must skip that pool entry with reason usage_limited, even without a fresh usage snapshot.
func TestSpawnDefaultSkipsProviderLimitRecord(t *testing.T) {
	f := roleDefaultPoolFixture(t, "codex", "claude")
	limitPoolAgent(t, f, "pool-limit-seed", "codex")
	status, card := spawnRoleDefault(t, f, "skip-limit-record")
	if status != http.StatusCreated || !card.DefaultUsed || card.Tool != "claude" || card.Model != "haiku" {
		t.Fatalf("limit-record entry must be skipped: %d %+v", status, card)
	}
	if len(card.Skipped) != 1 || card.Skipped[0].Tool != "codex" || card.Skipped[0].Reason != "usage_limited" {
		t.Fatalf("limit-record skip not reported: %+v", card.Skipped)
	}
}

// The brief's named case: a pool with ollama at its limit (pi serving ollama-cloud/gemma4:31b) gives a pick from another entry.
func TestSpawnDefaultSkipsOllamaAtLimit(t *testing.T) {
	f := roleDefaultPoolFixture(t, "pi", "codex")
	limitPoolAgent(t, f, "pool-ollama-limit", "pi")
	status, card := spawnRoleDefault(t, f, "skip-ollama-limit")
	if status != http.StatusCreated || !card.DefaultUsed || card.Tool != "codex" || card.Model != "gpt-6-sol" {
		t.Fatalf("ollama at its limit must be skipped: %d %+v", status, card)
	}
	if len(card.Skipped) != 1 || card.Skipped[0].Tool != "pi" || card.Skipped[0].Model != "ollama-cloud/gemma4:31b" ||
		card.Skipped[0].Provider != "ollama-cloud" || card.Skipped[0].Reason != "usage_limited" {
		t.Fatalf("ollama skip not reported: %+v", card.Skipped)
	}
	assertRoomNotice(t, f, "spawned per role default: codex/native/gpt-6-sol (skipped pi/native/ollama-cloud/gemma4:31b: usage limited)")
}

// snapshotProvider maps each spawn tool to the provider name the usage snapshot reports it under: pi serves ollama-cloud, vibe serves
// mistral, opencode stays its own provider (boundedAdapters pairs it with "opencode" and its models can name other providers), claude
// runs under claude-code, codex by its own name.
func TestSnapshotProviderMapsPoolTools(t *testing.T) {
	cases := map[string]string{"pi": "ollama-cloud", "vibe": "mistral", "opencode": "opencode", "claude": "claude-code", "codex": "codex"}
	for tool, want := range cases {
		if got := snapshotProvider(tool); got != want {
			t.Fatalf("snapshotProvider(%q) = %q, want %q", tool, got, want)
		}
	}
}

// An exhausted ollama-cloud window for the active profile (what pi serves) skips through the snapshot alone. The same logic keeps the
// non-cases out: an expired reset, an errored profile whose retained windows still show a cap (internal/usages/usages.go:485-490 keeps the
// previous windows under the errored status), a transient HTTP 429 without an exhausted window, and a profile that is not active.
func TestProviderWindowExhaustedOllamaSnapshot(t *testing.T) {
	now := time.Now()
	live := now.Add(time.Hour).UTC()
	past := now.Add(-time.Minute).UTC()
	ok := func(windows ...usages.Window) usages.Response {
		return usages.Response{Providers: []usages.Provider{{ProviderName: "ollama-cloud",
			Profiles: []usages.Profile{{ProfileName: "local", Active: true, Status: "ok", Windows: windows}}}}}
	}
	if !providerWindowExhausted(ok(usages.Window{Key: "session", PercentUsed: 100, ResetAt: &live}), "ollama-cloud", now) {
		t.Fatal("an exhausted, unexpired window must read as a cap")
	}
	if providerWindowExhausted(ok(usages.Window{Key: "session", PercentUsed: 100, ResetAt: &past}), "ollama-cloud", now) {
		t.Fatal("an expired reset must not read as a cap")
	}
	if providerWindowExhausted(ok(usages.Window{Key: "session", PercentUsed: 90, ResetAt: &live}), "ollama-cloud", now) {
		t.Fatal("a window with headroom must not read as a cap")
	}
	errored := usages.Response{Providers: []usages.Provider{{ProviderName: "ollama-cloud",
		Profiles: []usages.Profile{{ProfileName: "local", Active: true, Status: "fetch_error", Stale: true,
			Windows: []usages.Window{{Key: "session", PercentUsed: 100, ResetAt: &live}}}}}}}
	if providerWindowExhausted(errored, "ollama-cloud", now) {
		t.Fatal("an errored profile with retained windows must not read as a cap")
	}
	rateLimited := usages.Response{Providers: []usages.Provider{{ProviderName: "ollama-cloud",
		Profiles: []usages.Profile{{ProfileName: "local", Active: true, Status: "fetch_error", ErrorKind: "rate_limited",
			ErrorDetail: &providers.ErrorDetail{Fields: map[string]string{"usage.http_status": "http_429"}}}}}}}
	if providerWindowExhausted(rateLimited, "ollama-cloud", now) {
		t.Fatal("a transient 429 must not read as a cap")
	}
	inactive := usages.Response{Providers: []usages.Provider{{ProviderName: "ollama-cloud",
		Profiles: []usages.Profile{{ProfileName: "local", Active: false, Status: "ok",
			Windows: []usages.Window{{Key: "session", PercentUsed: 100, ResetAt: &live}}}}}}}
	if providerWindowExhausted(inactive, "ollama-cloud", now) {
		t.Fatal("an inactive profile must not read as a cap")
	}
	missing := usages.Response{Providers: []usages.Provider{{ProviderName: "codex", Profiles: []usages.Profile{}}}}
	if providerWindowExhausted(missing, "ollama-cloud", now) {
		t.Fatal("a provider the snapshot does not carry must not read as a cap")
	}
}

// The wiring the fixtures can reach: the snapshot branch of providerUsageLimited answers true for codex and claude-code, whose snapshots the
// Reader loads from its cache (internal/usages/usages.go:203 loads only providers 0 and 1), and the ollama snapshot branch above covers the
// providerWindowExhausted logic the same call path runs for pi.

// An expired provider limit no longer gates anything: the entry is picked.
func TestSpawnDefaultKeepsExpiredLimitRecord(t *testing.T) {
	f := roleDefaultPoolFixture(t, "codex", "claude")
	limitPoolAgent(t, f, "pool-limit-seed", "codex")
	if err := f.db.Tx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE provider_limit SET reset_at=? WHERE turn_id='turn_pool-limit-seed'`,
			time.Now().Add(-time.Minute).UTC().Format("2006-01-02T15:04:05.000000000Z"))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	status, card := spawnRoleDefault(t, f, "expired-limit-record")
	if status != http.StatusCreated || !card.DefaultUsed || card.Tool != "codex" || len(card.Skipped) != 0 {
		t.Fatalf("expired limit must not skip the entry: %d %+v", status, card)
	}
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
	reader, err := newIsolatedUsages(dir)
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

// A named launcher pins the model to the request: the pool must never answer a launcher's spawn with another entry's model, so the
// request is an incomplete one and is refused (568.3), even when the launcher is itself a pool entry.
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
	if response.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "model_required") {
		t.Fatalf("launcher without model must be refused: %d %s", response.StatusCode, body)
	}
	defaults, err := f.db.RoleSpawnDefaults(t.Context(), f.project.ID, "worker")
	if err != nil || defaults.NextPosition != 0 {
		t.Fatalf("cursor after refusal: %+v %v", defaults, err)
	}
}

// A spawn that pins the harness (tool and variant, no launcher, no model) is answered by the pool entry that matches the pin, and a pin
// that reaches past the cursor's entry leaves the rotation untouched: the next unpinned spawn still picks the cursor's entry.
func TestSpawnPinnedVariantPastCursorLeavesTheRotation(t *testing.T) {
	f := roleDefaultPoolFixture(t, "codex", "claude", "opencode")
	if _, err := f.exec(`UPDATE role SET spawn_pick_mode='in_turn' WHERE role_key='worker'`); err != nil {
		t.Fatal(err)
	}
	request, _ := http.NewRequest(http.MethodPost, f.http.URL+"/api/rooms/"+f.room.ID+"/agents",
		strings.NewReader(`{"role_key":"worker","tool":"claude","variant":"native"}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-CSRF-Token", f.csrf)
	request.Header.Set("Idempotency-Key", "pin-past-cursor")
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
	if response.StatusCode != http.StatusCreated || !card.DefaultUsed || card.Tool != "claude" || card.Model != "haiku" ||
		card.DefaultSelection == nil {
		t.Fatalf("pinned variant must use the matching pool entry: %d %s", response.StatusCode, body)
	}
	defaults, err := f.db.RoleSpawnDefaults(t.Context(), f.project.ID, "worker")
	if err != nil || defaults.NextPosition != 0 {
		t.Fatalf("cursor must stay on the unpinned entry: %+v %v", defaults, err)
	}
	// The rotation is untouched: the next unpinned spawn picks the cursor's entry (codex), not the next one after the pinned spawn.
	status, next := spawnRoleDefault(t, f, "pin-past-cursor-next")
	if status != http.StatusCreated || !next.DefaultUsed || next.Tool != "codex" || next.Model != "gpt-6-sol" {
		t.Fatalf("unpinned spawn after pin: %d %+v", status, next)
	}
	defaults, err = f.db.RoleSpawnDefaults(t.Context(), f.project.ID, "worker")
	if err != nil || defaults.NextPosition != 1 {
		t.Fatalf("cursor after unpinned spawn: %+v %v", defaults, err)
	}
}

// A spawn that pins the harness the cursor's own entry runs is that entry: the spawn is the default and the cursor advances past it.
func TestSpawnPinnedVariantAtCursorAdvancesIt(t *testing.T) {
	f := roleDefaultPoolFixture(t, "codex", "claude", "opencode")
	if _, err := f.exec(`UPDATE role SET spawn_pick_mode='in_turn' WHERE role_key='worker'`); err != nil {
		t.Fatal(err)
	}
	request, _ := http.NewRequest(http.MethodPost, f.http.URL+"/api/rooms/"+f.room.ID+"/agents",
		strings.NewReader(`{"role_key":"worker","tool":"codex","variant":"native"}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-CSRF-Token", f.csrf)
	request.Header.Set("Idempotency-Key", "pin-at-cursor")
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
	if response.StatusCode != http.StatusCreated || !card.DefaultUsed || card.Tool != "codex" || card.Model != "gpt-6-sol" {
		t.Fatalf("pinned variant at the cursor: %d %s", response.StatusCode, body)
	}
	defaults, err := f.db.RoleSpawnDefaults(t.Context(), f.project.ID, "worker")
	if err != nil || defaults.NextPosition != 1 {
		t.Fatalf("cursor must advance past the pinned entry: %+v %v", defaults, err)
	}
}

// A spawn that names only a model is answered by the pool entry configured with that model (523.1).
func TestSpawnModelOnlyUsesThePoolEntryWithThatModel(t *testing.T) {
	f := roleDefaultPoolFixture(t, "codex", "claude")
	if _, err := f.exec(`UPDATE role SET spawn_pick_mode='in_turn' WHERE role_key='worker'`); err != nil {
		t.Fatal(err)
	}
	request, _ := http.NewRequest(http.MethodPost, f.http.URL+"/api/rooms/"+f.room.ID+"/agents",
		strings.NewReader(`{"role_key":"worker","model":"haiku"}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-CSRF-Token", f.csrf)
	request.Header.Set("Idempotency-Key", "model-only-pin")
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
	if response.StatusCode != http.StatusCreated || !card.DefaultUsed || card.Tool != "claude" || card.Model != "haiku" ||
		card.DefaultSelection == nil {
		t.Fatalf("model-only pin must use the pool entry with that model: %d %s", response.StatusCode, body)
	}
	defaults, err := f.db.RoleSpawnDefaults(t.Context(), f.project.ID, "worker")
	if err != nil || defaults.NextPosition != 0 {
		t.Fatalf("cursor must stay on the unpinned entry: %+v %v", defaults, err)
	}
	// The rotation is untouched: the next unpinned spawn picks the cursor's entry (codex), not the next one after the pinned spawn.
	status, next := spawnRoleDefault(t, f, "model-only-pin-next")
	if status != http.StatusCreated || !next.DefaultUsed || next.Tool != "codex" || next.Model != "gpt-6-sol" {
		t.Fatalf("unpinned spawn after model-only pin: %d %+v", status, next)
	}
	defaults, err = f.db.RoleSpawnDefaults(t.Context(), f.project.ID, "worker")
	if err != nil || defaults.NextPosition != 1 {
		t.Fatalf("cursor after unpinned spawn: %+v %v", defaults, err)
	}
}

// A model-only pin no pool entry answers is refused with 400 model_required on both routes, the pool's own refusal for a pinned
// harness without a model (docs/contract.md); a tool alone stays 400 invalid_request.
func TestSpawnModelOnlyPinWithoutAMatchIsRefusedModelRequired(t *testing.T) {
	f := roleDefaultPoolFixture(t, "codex")
	request, _ := http.NewRequest(http.MethodPost, f.http.URL+"/api/rooms/"+f.room.ID+"/agents",
		strings.NewReader(`{"role_key":"worker","model":"gpt-6-nope"}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-CSRF-Token", f.csrf)
	request.Header.Set("Idempotency-Key", "model-only-no-match")
	request.AddCookie(f.cookie)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	var refusal struct{ Error string }
	json.NewDecoder(response.Body).Decode(&refusal)
	response.Body.Close()
	if response.StatusCode != http.StatusBadRequest || refusal.Error != "model_required" {
		t.Fatalf("model-only pin without a match: %d %q", response.StatusCode, refusal.Error)
	}
	// The agent route answers the same way, before any approval marker.
	_, key := f.createToolAgent(t, "role_leader_default")
	resp := f.toolPost(t, "/api/agent/agents", key, "model-only-no-match-agent",
		map[string]string{"room_id": f.room.ID, "role_key": "worker", "model": "gpt-6-nope"})
	var refusal2 struct{ Error string }
	json.NewDecoder(resp.Body).Decode(&refusal2)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest || refusal2.Error != "model_required" {
		t.Fatalf("agent route model-only pin without a match: %d %q", resp.StatusCode, refusal2.Error)
	}
	// A tool alone is not a pin: it stays the incomplete-choice refusal.
	resp3 := f.spawnPost(t, f.room.ID, map[string]any{"role_key": "worker", "tool": "codex"})
	var refusal3 struct{ Error string }
	json.NewDecoder(resp3.Body).Decode(&refusal3)
	resp3.Body.Close()
	if resp3.StatusCode != http.StatusBadRequest || refusal3.Error != "invalid_request" {
		t.Fatalf("tool alone: %d %q", resp3.StatusCode, refusal3.Error)
	}
}

// A model-only pin may name the model the way a caller does — a friendly label or a case difference — and still picks the pool
// entry whose slug it names, on both routes and without a reason or an approval (docs/api.md: the model may be a friendly name).
func TestSpawnModelOnlyPinResolvesLabelAndCase(t *testing.T) {
	f := roleDefaultPoolFixture(t, "codex", "claude")
	if _, err := f.exec(`UPDATE role SET spawn_pick_mode='priority' WHERE role_key='worker'`); err != nil {
		t.Fatal(err)
	}
	for i, model := range []string{"GPT-6 Sol", "GPT-6-SOL"} {
		key := fmt.Sprintf("model-pin-label-%d", i)
		request, _ := http.NewRequest(http.MethodPost, f.http.URL+"/api/rooms/"+f.room.ID+"/agents",
			strings.NewReader(`{"role_key":"worker","model":"`+model+`"}`))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-CSRF-Token", f.csrf)
		request.Header.Set("Idempotency-Key", key)
		request.AddCookie(f.cookie)
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(response.Body)
		response.Body.Close()
		var card store.AgentCard
		json.Unmarshal(raw, &card)
		if response.StatusCode != http.StatusCreated || !card.DefaultUsed || card.Tool != "codex" || card.Model != "gpt-6-sol" ||
			card.DefaultSelection == nil || card.DefaultSelection.Model != "gpt-6-sol" {
			t.Fatalf("model-only pin %q must pick the entry whose model it names: %d %s", model, response.StatusCode, raw)
		}
	}
	// The agent route resolves the same way, before the approval gate: an in-pool pin needs no approved_by.
	_, key := f.createToolAgent(t, "role_leader_default")
	resp := f.toolPost(t, "/api/agent/agents", key, "model-pin-label-agent",
		map[string]string{"room_id": f.room.ID, "role_key": "worker", "model": "GPT-6 Sol", "reason": "a second worker for the queue"})
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var card store.AgentCard
	json.Unmarshal(raw, &card)
	if resp.StatusCode != http.StatusCreated || !card.DefaultUsed || card.Model != "gpt-6-sol" {
		t.Fatalf("agent route model-only pin by label: %d %+v", resp.StatusCode, card)
	}
}

func TestLeadSpawnMatchesDefaultByVariantWithoutLauncherID(t *testing.T) {
	f := newFixture(t)
	f.seed()
	// The spawn targets the reviewer role: reviewers are kept enabled here (the new project default is off).
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE settings_project SET reviewer_agents='on' WHERE project_id=?`, f.project.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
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

// 568.1: the role-default login gate reads the provider the usage snapshot reports. Pi's models live under ollama-cloud there
// (boundedAdapters pairs them), so a pi entry whose ollama-cloud login is already known rejected is skipped, not picked.
func TestNextRoleSpawnDefaultSkipsARejectedOllamaCloudLogin(t *testing.T) {
	f := newFixture(t)
	f.seed()
	ctx := context.Background()
	pi := f.harness(t, "pi", "native")
	codex := f.harness(t, "codex", "native")
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE machine_launcher SET enabled=1 WHERE id IN (?,?)`, pi.ID, codex.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.exec(`UPDATE role SET spawn_defaults_json=?,spawn_pick_mode='in_turn' WHERE role_key='worker'`,
		`[{"launcher_id":"`+pi.ID+`","model":"ollama-cloud/gemma4:31b"},{"launcher_id":"`+codex.ID+`","model":"gpt-6-sol"}]`); err != nil {
		t.Fatal(err)
	}
	machine := &machineConn{id: f.machineID, sendQueue: make(chan protocol.Frame, 8), done: make(chan struct{}), bound: map[string]int{},
		capabilities: []protocol.CapabilityReport{{Tool: "pi", Environment: adapter.Environment{Variant: "native"}},
			{Tool: "codex", Environment: adapter.Environment{Variant: "native"}}}}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = machine
	f.srv.machineMu.Unlock()
	// The snapshot must read ollama-cloud auth_missing the way a real reader reports it: the
	// provider's own refresh answers that for an unparseable cookie, and usages.New's
	// cache load keeps only the first two providers, so a cache-written profile cannot reach
	// the walk. Build that reader: an isolated one whose refresh has run once — its config
	// gives ollama-cloud a cookie normalizeOllamaCookieHeader cannot parse, so the refresh
	// answers auth_missing before any network call — and disables the codex and claude-code
	// providers so their real refreshes (an isolated home has no credentials) cannot turn the
	// codex pool entry into another skip. Hand the reader to the server.
	reader, err := newIsolatedUsages(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reader.ExtraStore().UpdateConfig(func(cfg *providers.Config) error {
		cfg.Providers[providers.ProviderCodex] = providers.ProviderConfig{Enabled: false}
		cfg.Providers[providers.ProviderClaudeCode] = providers.ProviderConfig{Enabled: false}
		cfg.Providers[providers.ProviderOllamaCloud] = providers.ProviderConfig{Enabled: true, Cookie: "not-a-cookie"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	reader.Refresh(ctx)
	f.useUsages(reader)
	for _, item := range reader.Snapshot().Providers {
		if item.ProviderName == "ollama-cloud" {
			if len(item.Profiles) == 0 || item.Profiles[0].Status != "auth_missing" {
				t.Fatalf("the fixture reader must read ollama-cloud auth_missing: %+v", item.Profiles)
			}
		}
	}
	selection, ok, err := f.srv.nextRoleSpawnDefault(ctx, f.project.ID, "worker", "")
	if err != nil || !ok {
		t.Fatalf("walk: %t %v", ok, err)
	}
	if selection.Choice.LauncherID != codex.ID || len(selection.Skipped) != 1 ||
		selection.Skipped[0].Tool != "pi" || selection.Skipped[0].Provider != "ollama-cloud" ||
		selection.Skipped[0].Reason != "login_rejected" {
		t.Fatalf("a rejected ollama-cloud login must skip the pi entry: picked %+v skipped %+v", selection.Choice, selection.Skipped)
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
	// The deviation targets the reviewer role: reviewers are kept enabled here (the new project default is off).
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE settings_project SET reviewer_agents='on' WHERE project_id=?`, f.project.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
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
	approval, err := f.db.InsertMessage(t.Context(), store.Message{RoomID: f.room.ID, AuthorKind: "user", AuthorID: "usr_owner", Body: "approve-model tool=fake variant=test model=test"})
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

// ptrTime returns a pointer to at, so a profile literal can name a reading time inline.
func ptrTime(at time.Time) *time.Time { return &at }

// setUsageProfileWindows gives the server a usage reader whose cache reads one provider's active local profile with the given
// session and weekly windows (percent and reset), read at the given time; the reader never reaches the network.
func setUsageProfileWindows(t *testing.T, f *fixture, provider string, readAt time.Time, session, weekly float64, sessionReset, weeklyReset *time.Time) {
	t.Helper()
	windows := []usages.Window{}
	if session >= 0 {
		windows = append(windows, usages.Window{Key: "session", PercentUsed: session, ResetAt: sessionReset})
	}
	if weekly >= 0 {
		windows = append(windows, usages.Window{Key: "weekly", PercentUsed: weekly, ResetAt: weeklyReset})
	}
	setUsageProfileFull(t, f, provider, usages.Profile{Status: "ok", LastRefreshAt: &readAt, Windows: windows})
}

// The prelimit skip: a pool entry whose provider's latest fresh reading puts any session or weekly window at or above the
// project's threshold (default 90) must be skipped like a limited one, before the pool picks it.
func TestSpawnDefaultPrelimitSkipsAtOrAboveThreshold(t *testing.T) {
	for _, tc := range []struct {
		percent float64
		pick    string
		model   string
	}{
		{92, "claude", "haiku"},
		{90, "claude", "haiku"},
		{85, "codex", "gpt-6-sol"},
	} {
		f := roleDefaultPoolFixture(t, "codex", "claude")
		reset := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
		setUsageProfileWindows(t, f, "codex", time.Now(), tc.percent, 0, &reset, nil)
		status, card := spawnRoleDefault(t, f, fmt.Sprintf("prelimit-%v", tc.percent))
		if status != http.StatusCreated || !card.DefaultUsed || card.Tool != tc.pick || card.Model != tc.model {
			t.Fatalf("%v%% session: entry must be %q: %d %+v", tc.percent, tc.pick, status, card)
		}
		if tc.percent >= 90 {
			if len(card.Skipped) != 1 || card.Skipped[0].Tool != "codex" || card.Skipped[0].Reason != "usage_prelimit" ||
				card.Skipped[0].Provider != "codex" || card.AllUnhealthy {
				t.Fatalf("%v%% session: skip not reported as usage_prelimit: %+v", tc.percent, card.Skipped)
			}
			assertRoomNotice(t, f, "spawned per role default: claude/native/haiku (skipped codex/native/gpt-6-sol: usage prelimit (session "+
				fmt.Sprintf("%v", tc.percent)+"% resets "+reset.Format(time.RFC3339)+"))")
		} else if len(card.Skipped) != 0 {
			t.Fatalf("%v%% session must not skip: %+v", tc.percent, card.Skipped)
		}
	}
}

// A weekly window at or above the threshold skips the entry too.
func TestSpawnDefaultPrelimitSkipsWeeklyWindow(t *testing.T) {
	f := roleDefaultPoolFixture(t, "codex", "claude")
	reset := time.Now().Add(48 * time.Hour).UTC().Truncate(time.Second)
	setUsageProfileWindows(t, f, "codex", time.Now(), 40, 97, nil, &reset)
	status, card := spawnRoleDefault(t, f, "prelimit-weekly")
	if status != http.StatusCreated || !card.DefaultUsed || card.Tool != "claude" ||
		len(card.Skipped) != 1 || card.Skipped[0].Reason != "usage_prelimit" {
		t.Fatalf("weekly window at 97%% must skip the entry: %d %+v", status, card)
	}
}

// Only a fresh reading counts: a reading older than 15 minutes, or one with no reading time at all, never skips.
func TestSpawnDefaultPrelimitKeepsStaleReading(t *testing.T) {
	for _, tc := range []struct {
		name    string
		readAt  time.Time
		hasRead bool
	}{
		{"stale-20-minutes", time.Now().Add(-20 * time.Minute), true},
		{"no-reading-time", time.Time{}, false},
	} {
		f := roleDefaultPoolFixture(t, "codex", "claude")
		reset := time.Now().Add(time.Hour).UTC()
		profile := usages.Profile{Status: "ok", Windows: []usages.Window{{Key: "session", PercentUsed: 92, ResetAt: &reset}}}
		if tc.hasRead {
			profile.LastRefreshAt = &tc.readAt
		}
		setUsageProfileFull(t, f, "codex", profile)
		status, card := spawnRoleDefault(t, f, "prelimit-stale-"+tc.name)
		if status != http.StatusCreated || !card.DefaultUsed || card.Tool != "codex" || len(card.Skipped) != 0 {
			t.Fatalf("%s: a %s reading must not skip the entry: %d %+v", tc.name, tc.name, status, card)
		}
	}
}

// A window whose reset has already passed is spent, not pending: it does not skip.
func TestSpawnDefaultPrelimitKeepsPassedReset(t *testing.T) {
	f := roleDefaultPoolFixture(t, "codex", "claude")
	passed := time.Now().Add(-time.Minute).UTC()
	setUsageProfileWindows(t, f, "codex", time.Now(), 92, 0, &passed, nil)
	status, card := spawnRoleDefault(t, f, "prelimit-passed-reset")
	if status != http.StatusCreated || !card.DefaultUsed || card.Tool != "codex" || len(card.Skipped) != 0 {
		t.Fatalf("a passed reset must not skip the entry: %d %+v", status, card)
	}
}

// When every pool entry sits at or above the threshold, the pool keeps today's all-unhealthy fallback and names every
// window and when it resets.
func TestSpawnDefaultPrelimitAllEntriesSkippedNamesWindows(t *testing.T) {
	f := roleDefaultPoolFixture(t, "codex", "claude")
	sessionReset := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Minute)
	weeklyReset := time.Now().Add(72 * time.Hour).UTC().Truncate(time.Minute)
	setUsageProfiles(t, f, map[string]usages.Profile{
		"codex":       {Status: "ok", LastRefreshAt: ptrTime(time.Now()), Windows: []usages.Window{{Key: "session", PercentUsed: 92, ResetAt: &sessionReset}}},
		"claude-code": {Status: "ok", LastRefreshAt: ptrTime(time.Now()), Windows: []usages.Window{{Key: "weekly", PercentUsed: 95, ResetAt: &weeklyReset}}},
	})
	status, card := spawnRoleDefault(t, f, "prelimit-all-skipped")
	if status != http.StatusCreated || !card.DefaultUsed || card.Tool != "codex" || !card.AllUnhealthy || len(card.Skipped) != 2 {
		t.Fatalf("all-skipped pool must fall back and say so: %d %+v", status, card)
	}
	assertRoomNotice(t, f, "every configured default entry is unhealthy: codex/native/gpt-6-sol: usage prelimit (session 92% resets "+
		sessionReset.Format(time.RFC3339)+"); claude/native/haiku: usage prelimit (weekly 95% resets "+weeklyReset.Format(time.RFC3339)+")")
}

// An explicit spawn with tool, variant and model is never blocked by the prelimit reading: only the pool's default pick is.
func TestSpawnExplicitChoiceUnaffectedByPrelimit(t *testing.T) {
	f := roleDefaultPoolFixture(t, "claude", "codex")
	reset := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	setUsageProfileWindows(t, f, "claude-code", time.Now(), 0, 98, nil, &reset)
	req, _ := http.NewRequest(http.MethodPost, f.http.URL+"/api/rooms/"+f.room.ID+"/agents",
		strings.NewReader(`{"role_key":"worker","tool":"claude","variant":"native","model":"haiku"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", f.csrf)
	req.Header.Set("Idempotency-Key", "explicit-prelimit")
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
	if resp.StatusCode != http.StatusCreated || card.DefaultUsed || card.Tool != "claude" || len(card.Skipped) != 0 || card.AllUnhealthy {
		t.Fatalf("explicit spawn must be unchanged: %d %+v", resp.StatusCode, card)
	}
}

// The threshold is a project setting next to the other spawn settings: default 90, configurable per project, and a lower
// threshold skips an entry the default would keep.
func TestProjectUsageSkipThresholdSetting(t *testing.T) {
	f := roleDefaultPoolFixture(t, "codex", "claude")
	path := "/api/projects/" + f.project.ID + "/settings"
	get := map[string]any{}
	response := f.request("GET", path, nil, false)
	if err := json.NewDecoder(response.Body).Decode(&get); err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if got, ok := get["usage_skip_threshold"].(float64); !ok || got != 90 {
		t.Fatalf("default usage_skip_threshold = %v (%t)", get["usage_skip_threshold"], ok)
	}
	bad := f.request("PUT", path, map[string]int{"usage_skip_threshold": 101}, true)
	if bad.StatusCode != http.StatusBadRequest {
		bad.Body.Close()
		t.Fatalf("usage_skip_threshold 101 must be refused: %d", bad.StatusCode)
	}
	save := f.request("PUT", path, map[string]int{"usage_skip_threshold": 80}, true)
	save.Body.Close()
	if save.StatusCode != 200 {
		t.Fatalf("PUT usage_skip_threshold: %d", save.StatusCode)
	}
	reset := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	setUsageProfileWindows(t, f, "codex", time.Now(), 85, 0, &reset, nil)
	status, card := spawnRoleDefault(t, f, "prelimit-threshold-80")
	if status != http.StatusCreated || !card.DefaultUsed || card.Tool != "claude" ||
		len(card.Skipped) != 1 || card.Skipped[0].Reason != "usage_prelimit" {
		t.Fatalf("85%% session must skip under threshold 80: %d %+v", status, card)
	}
}
