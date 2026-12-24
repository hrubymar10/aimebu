package server

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/switcher"
	"github.com/hrubymar10/aimebu/v2/internal/usages"
)

// needs_login is the server's judgement that Install anyway applies: parked
// accounts and expired access tokens whose tool refresh path is blocked, even
// when the account is also backing off after a failed refresh. Expired tokens
// that still have a usable refresh token, those only backing off after a failed
// refresh without a blocked path, and a hand-seeded token-only stored credential
// (not a supported store state) keep the ordinary switch.
func TestUsagesResponseReportsNeedsLoginForParkedOrBlockedStates(t *testing.T) {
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
	if err := m.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	live := filepath.Join(root, ".claude", ".credentials.json")
	if err := os.MkdirAll(filepath.Dir(live), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(live, []byte(startupClaudeCreds("acc-A", "ref-A", time.Now().Add(6*time.Hour))), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m.Import(switcher.ToolClaude, "A"); err != nil {
		t.Fatal(err)
	}
	expired := time.Now().Add(-time.Hour)
	for _, name := range []string{"B", "C", "D"} {
		if err := m.Add(switcher.ToolClaude, name); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(m.StoredCredPath(switcher.ToolClaude, name), []byte(startupClaudeCreds("acc-"+name, "ref-"+name, expired)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	migrateClaude(t, m)
	if err := m.Add(switcher.ToolClaude, "E"); err != nil {
		t.Fatal(err)
	}
	tokenOnly := fmt.Sprintf(`{"claudeAiOauth":{"accessToken":"acc-E","expiresAt":%d}}`, expired.UnixMilli())
	if err := os.WriteFile(m.StoredCredPath(switcher.ToolClaude, "E"), []byte(tokenOnly), 0o600); err != nil {
		t.Fatal(err)
	}
	f.srv.Switcher = m

	reader, err := newIsolatedUsages(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f.useUsages(reader)
	reader.SetProfiles(m.UsageProfiles, m.WithLock)
	reader.Refresh(context.Background())
	alerts := []usages.CredentialAlert{
		{Kind: usages.AccountReauthRequired, Tool: switcher.ToolClaude, Profile: "B", Role: "store", Message: "Sign in again"},
		{Kind: usages.AccountRefreshFailed, Tool: switcher.ToolClaude, Profile: "C", Role: "store", Message: "Refreshing keeps failing"},
		{Kind: "expired", Tool: switcher.ToolClaude, Profile: "D", Role: "store", Message: "Expired"},
	}
	reader.SetCredentialAlerts(func() []usages.CredentialAlert { return alerts })

	type row struct {
		Status     string `json:"status"`
		NeedsLogin bool   `json:"needs_login"`
	}
	readRows := func() map[string]row {
		t.Helper()
		resp := f.request(http.MethodGet, "/api/usages", nil, false)
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /api/usages = %d: %s", resp.StatusCode, raw)
		}
		var answer struct {
			Providers []struct {
				ProviderName string `json:"provider_name"`
				Profiles     []struct {
					ProfileName string `json:"profile_name"`
					Status      string `json:"status"`
					NeedsLogin  bool   `json:"needs_login"`
				} `json:"profiles"`
			} `json:"providers"`
		}
		if err := json.Unmarshal(raw, &answer); err != nil {
			t.Fatal(err)
		}
		out := map[string]row{}
		for _, provider := range answer.Providers {
			if provider.ProviderName != "claude-code" {
				continue
			}
			for _, profile := range provider.Profiles {
				out[profile.ProfileName] = row{Status: profile.Status, NeedsLogin: profile.NeedsLogin}
			}
		}
		return out
	}

	rows := readRows()
	for _, name := range []string{"B", "C", "D", "E"} {
		if rows[name].Status != "token_expired" {
			t.Fatalf("profile %s status = %q, want token_expired; rows = %+v", name, rows[name].Status, rows)
		}
	}
	if rows["A"].NeedsLogin {
		t.Fatal("the active profile offers Install anyway")
	}
	if !rows["B"].NeedsLogin {
		t.Fatal("a parked account must report needs_login")
	}
	if rows["C"].NeedsLogin {
		t.Fatal("refresh_failed with an expired access token must not report needs_login")
	}
	if rows["D"].NeedsLogin {
		t.Fatal("an expired access token with a usable refresh token must keep the ordinary switch")
	}
	if rows["E"].NeedsLogin {
		t.Fatal("a token-only stored credential is not a supported profile state and must not report needs_login")
	}

	alerts = append(alerts, usages.CredentialAlert{Kind: "refresher_conflict", Tool: switcher.ToolClaude, Role: "live", Message: "blocked"})
	rows = readRows()
	if !rows["D"].NeedsLogin {
		t.Fatal("an expired access token whose refresh path is blocked must report needs_login")
	}
	if !rows["C"].NeedsLogin {
		t.Fatal("an expired access token whose refresh path is blocked must report needs_login even with refresh_failed")
	}
}
