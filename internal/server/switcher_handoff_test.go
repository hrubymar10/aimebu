package server

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/switcher"
	"github.com/hrubymar10/aimebu/v2/internal/usages"
)

// A switch on the switcher routes hands the outgoing live snapshot to the
// profile that stopped being active, and the routes that keep the live login
// (an import, a rename) leave the live row alone.
func TestSwitcherRoutesHandTheUsageRowToTheOutgoingProfile(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("CODEX_HOME", filepath.Join(root, ".codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(root, ".claude"))
	t.Setenv("AIMEBU_CONFIG_DIR", filepath.Join(root, ".aimebu2"))
	f := newFixture(t)
	m, err := switcher.New(filepath.Join(root, ".aimebu2", "switcher"))
	if err != nil {
		t.Fatal(err)
	}
	m.SetHomeDir(root)
	f.srv.Switcher = m
	live := filepath.Join(root, ".codex", "auth.json")
	if err := os.MkdirAll(filepath.Dir(live), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(live, []byte(`{"tokens":{"access_token":"main","refresh_token":"main-refresh"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	if err := m.Import("codex", "main"); err != nil {
		t.Fatal(err)
	}
	if err := m.Add("codex", "spare"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m.StoredCredPath("codex", "spare"), []byte(`{"tokens":{"access_token":"spare","refresh_token":"spare-refresh"}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// A reader whose live codex row already knows its windows, from its cache.
	refreshed := time.Now().UTC().Add(-2 * time.Minute)
	snapshot := usages.Response{Providers: []usages.Provider{
		{ProviderName: "codex", Label: "Codex", Enabled: true, Profiles: []usages.Profile{{
			ProfileName: "local", Active: true, Status: "ok", HasCredentials: true,
			Windows: []usages.Window{{Key: "session", PercentUsed: 42}}, LastRefreshAt: &refreshed,
		}}},
	}}
	dir := t.TempDir()
	data, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cache.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	reader, err := newIsolatedUsages(dir)
	if err != nil {
		t.Fatal(err)
	}
	reader.SetProfiles(m.UsageProfiles, m.WithLock)
	f.useUsages(reader)
	row := func(name string) (usages.Profile, bool) {
		out := reader.Snapshot()
		for _, p := range out.Providers[0].Profiles {
			if p.ProfileName == name {
				return p, true
			}
		}
		return usages.Profile{}, false
	}
	liveWindows := func(p usages.Profile) bool {
		return len(p.Windows) == 1 && p.Windows[0].PercentUsed == 42 && p.LastRefreshAt != nil && p.LastRefreshAt.Equal(refreshed)
	}

	// An import adopts the login that is live, so the live row keeps its data
	// (its status moves with the re-poll the route starts, which fails offline
	// in tests; the snapshot itself must survive).
	resp := f.request(http.MethodPost, "/api/switcher/codex/import", map[string]string{"name": "second"}, true)
	resp.Body.Close()
	if resp.StatusCode != 201 {
		t.Fatalf("import = %d", resp.StatusCode)
	}
	if p, ok := row("local"); !ok || !liveWindows(p) {
		t.Fatalf("import dropped the live row: %+v ok=%v", p, ok)
	}

	// A rename never touches the live file, so the live row keeps its data.
	resp = f.request(http.MethodPost, "/api/switcher/codex/profiles/spare/rename", map[string]string{"name": "target"}, true)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("rename = %d", resp.StatusCode)
	}
	if p, ok := row("local"); !ok || !liveWindows(p) {
		t.Fatalf("rename dropped the live row: %+v ok=%v", p, ok)
	}

	// The switch hands the live snapshot to the profile that stopped being
	// active — after the import that is "second": its row keeps the windows,
	// stale, under its own name.
	resp = f.request(http.MethodPost, "/api/switcher/codex/use", map[string]any{"name": "target", "force": true}, true)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("use = %d", resp.StatusCode)
	}
	f.srv.WaitUsageRefreshes()
	handed, ok := row("second")
	if !ok || handed.Active || !liveWindows(handed) || !handed.Stale {
		t.Fatalf("the outgoing profile's row after the switch = %+v ok=%v", handed, ok)
	}
	if p := rowOrLocal(t, reader); p.ProfileName != "local" {
		t.Fatalf("the live row after the switch = %+v", p)
	}

	// Removing the active profile clears the live login; it hands off nothing,
	// so no row for the removed profile appears.
	resp = f.request(http.MethodDelete, "/api/switcher/codex/profiles/target", nil, true)
	resp.Body.Close()
	if resp.StatusCode != 204 {
		t.Fatalf("remove = %d", resp.StatusCode)
	}
	f.srv.WaitUsageRefreshes()
	if _, ok := row("target"); ok {
		t.Fatal("the removed profile came back with the live snapshot")
	}
}

func rowOrLocal(t *testing.T, reader *usages.Reader) usages.Profile {
	t.Helper()
	out := reader.Snapshot()
	return out.Providers[0].Profiles[0]
}
