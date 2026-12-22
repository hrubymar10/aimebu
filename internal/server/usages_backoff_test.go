package server

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/usages"
	"github.com/hrubymar10/aimebu/v2/internal/usages/providers"
)

type usageTestCalls struct {
	mu     sync.Mutex
	counts map[string]int
}

func (c *usageTestCalls) add(token string) {
	c.mu.Lock()
	c.counts[token]++
	c.mu.Unlock()
}

func (c *usageTestCalls) get(token string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.counts[token]
}

func newClaudeCodexUsageServer(t *testing.T, claudeStatus int, claudeRetryAfter string) (*fixture, *usages.Reader, *usageTestCalls) {
	t.Helper()
	home := t.TempDir()
	claudeDir := filepath.Join(home, ".claude")
	codexDir := filepath.Join(home, ".codex")
	if err := os.MkdirAll(claudeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(codexDir, 0o700); err != nil {
		t.Fatal(err)
	}
	far := time.Now().Add(48 * time.Hour)
	claudeData := fmt.Sprintf(`{"claudeAiOauth":{"accessToken":"claude-token","expiresAt":%d,"subscriptionType":"max"}}`, far.UnixMilli())
	if err := os.WriteFile(filepath.Join(claudeDir, ".credentials.json"), []byte(claudeData), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(codexDir, "auth.json"), []byte(`{"tokens":{"access_token":"codex-token","account_id":"acct"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", claudeDir)
	t.Setenv("CODEX_HOME", codexDir)
	reset := time.Now().Add(48 * time.Hour).UTC().Format(time.RFC3339)
	claudeBody := fmt.Sprintf(`{"five_hour":{"utilization":10,"resets_at":%q}}`, reset)
	codexBody := fmt.Sprintf(`{"plan_type":"plus","rate_limit":{"primary_window":{"used_percent":20,"reset_at":%d,"limit_window_seconds":18000}}}`, time.Now().Add(5*time.Hour).Unix())
	calls := &usageTestCalls{counts: map[string]int{}}
	f := newFixture(t)
	reader, err := newIsolatedUsages(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f.useUsages(reader)
	reader.SetHTTPClient(&http.Client{Transport: usageFlowTransport(func(req *http.Request) (*http.Response, error) {
		token := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
		calls.add(token)
		status := http.StatusOK
		header := http.Header{"Content-Type": []string{"application/json"}}
		body := claudeBody
		if token == "codex-token" {
			body = codexBody
		}
		if token == "claude-token" && claudeStatus != 0 {
			status = claudeStatus
		}
		if status == http.StatusTooManyRequests && claudeRetryAfter != "" {
			header.Set("Retry-After", claudeRetryAfter)
		}
		return &http.Response{StatusCode: status, Status: fmt.Sprintf("%d %s", status, http.StatusText(status)), Header: header, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
	})})
	return f, reader, calls
}

func profileNamed(response usages.Response, provider, name string) usages.Profile {
	for _, item := range response.Providers {
		if item.ProviderName != provider {
			continue
		}
		for _, profile := range item.Profiles {
			if profile.ProfileName == name {
				return profile
			}
		}
	}
	return usages.Profile{}
}

func TestUsageRefreshFetchesOnlyRequestedLocalProvider(t *testing.T) {
	cases := []struct {
		name      string
		provider  string
		requested string
		other     string
	}{
		{"codex", providers.ProviderCodex, "codex-token", "claude-token"},
		{"claude", providers.ProviderClaudeCode, "claude-token", "codex-token"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, reader, calls := newClaudeCodexUsageServer(t, 0, "")
			reader.Refresh(context.Background())
			beforeRequested, beforeOther := calls.get(tc.requested), calls.get(tc.other)
			resp := f.request("POST", "/api/usages/refresh", map[string]string{"provider": tc.provider}, true)
			resp.Body.Close()
			if resp.StatusCode != 200 {
				t.Fatalf("refresh status = %d, want 200", resp.StatusCode)
			}
			if got := calls.get(tc.requested); got != beforeRequested+1 {
				t.Fatalf("requested provider GETs = %d, want %d", got, beforeRequested+1)
			}
			if got := calls.get(tc.other); got != beforeOther {
				t.Fatalf("other provider GETs = %d, want %d", got, beforeOther)
			}
		})
	}
}

func TestOwnerForcedRefreshBypassesLiveBackoffOnceAndDoublesIt(t *testing.T) {
	f, reader, calls := newClaudeCodexUsageServer(t, http.StatusTooManyRequests, "0")
	ctx := context.Background()
	reader.Refresh(ctx)
	live := profileNamed(reader.Snapshot(), providers.ProviderClaudeCode, "local")
	if live.Status != "backing_off" || live.RetryAt == nil {
		t.Fatalf("live before the forced refresh = %+v", live)
	}
	first := *live.RetryAt
	beforeClaude, beforeCodex := calls.get("claude-token"), calls.get("codex-token")
	resp := f.request("POST", "/api/usages/refresh", map[string]string{"provider": providers.ProviderClaudeCode}, true)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("forced refresh status = %d, want 200", resp.StatusCode)
	}
	if got := calls.get("claude-token"); got != beforeClaude+1 {
		t.Fatalf("forced refresh GETs = %d, want %d", got, beforeClaude+1)
	}
	if got := calls.get("codex-token"); got != beforeCodex {
		t.Fatalf("forced Claude refresh touched Codex: %d GETs, want %d", got, beforeCodex)
	}
	live = profileNamed(reader.Snapshot(), providers.ProviderClaudeCode, "local")
	if live.Status != "backing_off" || live.ErrorKind != "rate_limited" || live.RetryAt == nil {
		t.Fatalf("live after the forced refresh = %+v", live)
	}
	second := *live.RetryAt
	if diff := second.Sub(first); diff < 2*time.Minute {
		t.Fatalf("forced failure wait grew by %s, want at least 2m (first %v, second %v)", diff, first, second)
	}
}
