package providers

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/goccy/go-json"
)

func writeClaudeAuthFixture(t *testing.T, home string, body string) string {
	t.Helper()
	path := filepath.Join(home, ".claude", ".credentials.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func resetClaudeCodeVersionCache(t *testing.T) {
	t.Helper()
	claudeCodeVersionOnce = sync.Once{}
	claudeCodeVersionCached = ""
}

func TestClaudeCodeUAVersionFallback(t *testing.T) {
	resetClaudeCodeVersionCache(t)
	t.Setenv("PATH", t.TempDir())

	if got := claudeCodeUAVersion(); got != claudeCodeVersionFallback {
		t.Fatalf("claudeCodeUAVersion = %q, want %q", got, claudeCodeVersionFallback)
	}
	if got := claudeCodeUserAgent(); got != claudeCodeUserAgentPrefix+claudeCodeVersionFallback {
		t.Fatalf("claudeCodeUserAgent = %q", got)
	}
}

func TestClaudeCodeUAVersionFromCLI(t *testing.T) {
	resetClaudeCodeVersionCache(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "claude")
	if err := os.WriteFile(path, []byte(`#!/bin/sh
if [ "$1" != "--allowed-tools" ] || [ "$2" != "" ] || [ "$3" != "--version" ]; then
  echo "unexpected args: $*" >&2
  exit 7
fi
if [ "$DISABLE_AUTOUPDATER" != "1" ]; then
  echo "DISABLE_AUTOUPDATER=$DISABLE_AUTOUPDATER" >&2
  exit 8
fi
printf '\033[32m2.3.4 (Claude Code)\033[0m\nignored\n'
`), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)

	if got := claudeCodeUAVersion(); got != "2.3.4" {
		t.Fatalf("claudeCodeUAVersion = %q, want 2.3.4", got)
	}
	if got := claudeCodeUserAgent(); got != "claude-code/2.3.4" {
		t.Fatalf("claudeCodeUserAgent = %q", got)
	}
}

func TestClaudeProviderFetchesAndNormalizesUsage(t *testing.T) {
	resetClaudeCodeVersionCache(t)
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("HOME", home)
	t.Setenv("PATH", t.TempDir())
	writeClaudeAuthFixture(t, home, `{
  "claudeAiOauth": {
    "accessToken": "access-secret",
    "refreshToken": "refresh-secret",
    "expiresAt": 1893456000000,
    "scopes": ["user:profile"],
    "rateLimitTier": "pro",
    "subscriptionType": "team"
  }
}`)
	withHTTPTransport(t, func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodGet || req.URL.String() != claudeUsageURL {
			t.Fatalf("unexpected request %s %s", req.Method, req.URL)
		}
		if got := req.Header.Get("Authorization"); got != "Bearer access-secret" {
			t.Fatalf("Authorization = %q", got)
		}
		if got := req.Header.Get("anthropic-beta"); got != claudeOAuthBetaHeader {
			t.Fatalf("anthropic-beta = %q", got)
		}
		if got := req.Header.Get("Accept"); got != "application/json" {
			t.Fatalf("Accept = %q", got)
		}
		if got := req.Header.Get("User-Agent"); got != claudeCodeUserAgentPrefix+claudeCodeVersionFallback {
			t.Fatalf("User-Agent = %q", got)
		}
		return httpJSON(200, `{
  "five_hour": {"utilization": 47.5, "resets_at": "2030-01-01T00:00:00Z"},
  "seven_day": {"utilization": 50, "resets_at": "2030-01-07T00:00:00Z"},
  "seven_day_opus": {"utilization": 61, "resets_at": "2030-01-07T00:00:00Z"},
  "seven_day_sonnet": {"utilization": 72, "resets_at": "2030-01-07T00:00:00Z"},
  "extra_usage": {"is_enabled": true, "used_credits": 1234, "monthly_limit": 5000, "utilization": 24.68, "currency": "USD"}
}`), nil
	})
	snap, err := NewClaudeCodeProvider().Fetch(context.Background(), NewStore(t.TempDir()))
	if err != nil {
		t.Fatalf("Fetch error: %v", err)
	}
	if snap.Status != StatusOK || snap.Plan != "team" {
		t.Fatalf("snapshot = %+v", snap)
	}
	gotKeys := make([]string, 0, len(snap.Windows))
	for _, w := range snap.Windows {
		gotKeys = append(gotKeys, w.Key)
	}
	wantKeys := []string{"session", "weekly", "weekly_opus", "weekly_sonnet"}
	if !reflect.DeepEqual(gotKeys, wantKeys) {
		t.Fatalf("window keys = %v, want %v", gotKeys, wantKeys)
	}
	if snap.Windows[0].PercentUsed != 47.5 {
		t.Fatalf("session percent = %v, want 47.5", snap.Windows[0].PercentUsed)
	}
	if snap.Credits == nil || snap.Credits.Label != "Extra usage monthly cap" || snap.Credits.Balance != 12.34 || snap.Credits.SpendLimit != 50 {
		t.Fatalf("credits = %+v", snap.Credits)
	}
}

func TestClaudeUsageRequestTimeout(t *testing.T) {
	resetClaudeCodeVersionCache(t)
	t.Setenv("PATH", t.TempDir())
	withTimeoutHTTPTransport(t, timeoutRoundTrip)
	_, _, status, _, err := claudeCodeProvider{}.fetchUsage(context.Background(), claudeCredentials{AccessToken: "access-secret"})
	if err == nil {
		t.Fatal("fetchClaudeUsage succeeded")
	}
	if status != StatusTimeout {
		t.Fatalf("status = %s, want %s", status, StatusTimeout)
	}
}

func TestClaudeUsageRetriesEmptyValuesOnce(t *testing.T) {
	resetClaudeCodeVersionCache(t)
	t.Setenv("PATH", t.TempDir())
	calls := 0
	withHTTPTransport(t, func(req *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			return httpJSON(200, `{}`), nil
		}
		return httpJSON(200, `{"five_hour":{"utilization":4,"resets_at":"2030-01-01T00:00:00Z"}}`), nil
	})
	raw, _, _, _, err := claudeCodeProvider{}.fetchUsage(context.Background(), claudeCredentials{AccessToken: "access-secret"})
	if err != nil {
		t.Fatalf("fetchClaudeUsage: %v", err)
	}
	if calls != 2 {
		t.Fatalf("calls = %d, want 2", calls)
	}
	if raw.FiveHour == nil || raw.FiveHour.Utilization == nil || *raw.FiveHour.Utilization != 4 {
		t.Fatalf("raw = %+v", raw)
	}
}

func TestClaudeUsageTreatsScopedLimitsAsValues(t *testing.T) {
	resetClaudeCodeVersionCache(t)
	t.Setenv("PATH", t.TempDir())
	calls := 0
	withHTTPTransport(t, func(req *http.Request) (*http.Response, error) {
		calls++
		return httpJSON(200, `{"limits":[{"kind":"weekly_scoped","group":"weekly","percent":5,"resets_at":"2030-01-07T00:00:00Z","scope":{"model":{"display_name":"Fable"}}}]}`), nil
	})
	raw, _, _, _, err := claudeCodeProvider{}.fetchUsage(context.Background(), claudeCredentials{AccessToken: "access-secret"})
	if err != nil {
		t.Fatalf("fetchClaudeUsage: %v", err)
	}
	if calls != 1 {
		t.Fatalf("calls = %d, want 1", calls)
	}
	limits := decodeClaudeLimits(raw.Limits, nil)
	if len(limits) != 1 || limits[0].Percent == nil || *limits[0].Percent != 5 {
		t.Fatalf("limits = %+v", limits)
	}
}

func TestClaudeProviderDoesNotRefreshCLIStoredCredentials(t *testing.T) {
	resetClaudeCodeVersionCache(t)
	t.Setenv("PATH", t.TempDir())
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("HOME", home)
	original := `{
  "futureTop": "preserved-root",
  "claudeAiOauth": {
    "futureToken": "preserved-token",
    "accessToken": "old-access",
    "refreshToken": "old-refresh",
    "expiresAt": 1000,
    "rateLimitTier": "pro",
    "subscriptionType": "team"
  }
}`
	path := writeClaudeAuthFixture(t, home, original)
	withHTTPTransport(t, func(req *http.Request) (*http.Response, error) {
		switch req.URL.String() {
		case claudeUsageURL:
			if got := req.Header.Get("Authorization"); got != "Bearer old-access" {
				t.Fatalf("Authorization = %q", got)
			}
			return httpJSON(http.StatusUnauthorized, `{"error":"expired-secret"}`), nil
		default:
			t.Fatalf("unexpected URL %s", req.URL)
			return nil, nil
		}
	})
	snap, err := NewClaudeCodeProvider().Fetch(context.Background(), NewStore(t.TempDir()))
	if err != nil {
		t.Fatalf("Fetch = %+v err=%v", snap, err)
	}
	if snap.Status != StatusAuthMissing {
		t.Fatalf("status = %s, want %s", snap.Status, StatusAuthMissing)
	}
	if !strings.Contains(snap.Error, "Run `claude`") {
		t.Fatalf("error = %q", snap.Error)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != original {
		t.Fatalf("credentials file changed:\n%s", data)
	}
	assertMode(t, path, 0o600)
}

func TestClaudeAuthMissingAndScopeMissing(t *testing.T) {
	resetClaudeCodeVersionCache(t)
	t.Setenv("PATH", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("HOME", t.TempDir())
	snap, err := NewClaudeCodeProvider().Fetch(context.Background(), NewStore(t.TempDir()))
	if err != nil {
		t.Fatalf("Fetch error: %v", err)
	}
	if snap.Status != StatusAuthMissing {
		t.Fatalf("missing auth status = %s", snap.Status)
	}

	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("HOME", home)
	writeClaudeAuthFixture(t, home, `{"claudeAiOauth":{"accessToken":"access-secret","refreshToken":"refresh-secret"}}`)
	withHTTPTransport(t, func(req *http.Request) (*http.Response, error) {
		return httpJSON(http.StatusForbidden, `{"error":"scope-secret"}`), nil
	})
	snap, err = NewClaudeCodeProvider().Fetch(context.Background(), NewStore(t.TempDir()))
	if err != nil {
		t.Fatalf("Fetch error: %v", err)
	}
	if snap.Status != StatusScopeMissing {
		t.Fatalf("scope status = %+v", snap)
	}
	assertNotContains(t, jsonString(t, snap), "scope-secret", "access-secret", "refresh-secret")
}

func TestClaudeUsageClassifiesChallengeAndLoginLoss(t *testing.T) {
	t.Run("cloudflare challenge", func(t *testing.T) {
		withHTTPTransport(t, func(req *http.Request) (*http.Response, error) {
			resp := httpJSON(http.StatusForbidden, `<html><title>Just a moment...</title><script src="/cdn-cgi/challenge-platform/x.js"></script></html>`)
			resp.Header.Set("CF-Mitigated", "challenge")
			return resp, nil
		})
		_, detail, status, unauthorized, err := claudeCodeProvider{}.fetchUsageOnce(context.Background(), claudeCredentials{AccessToken: "access-secret"})
		if err == nil || status != StatusFetchError || unauthorized {
			t.Fatalf("status=%s unauthorized=%v err=%v", status, unauthorized, err)
		}
		if detail == nil || detail.Fields["usage.challenge"] != "cloudflare" || detail.Fields["usage.status"] != "http_403" {
			t.Fatalf("detail = %#v", detail)
		}
		assertNotContains(t, err.Error(), "access-secret", "challenge-platform")
	})

	t.Run("expired login on forbidden response", func(t *testing.T) {
		withHTTPTransport(t, func(req *http.Request) (*http.Response, error) {
			return httpJSON(http.StatusForbidden, `{"type":"authentication_error","message":"login-secret"}`), nil
		})
		_, detail, status, unauthorized, err := claudeCodeProvider{}.fetchUsageOnce(context.Background(), claudeCredentials{AccessToken: "access-secret"})
		if err == nil || status != StatusAuthMissing || !unauthorized {
			t.Fatalf("status=%s unauthorized=%v err=%v", status, unauthorized, err)
		}
		assertNotContains(t, err.Error(), "access-secret", "login-secret")
		if detail == nil {
			t.Fatal("missing redacted response detail")
		}
	})
}

func TestNormalizeClaudeUsageSpendOnlyWithoutMonthlyCap(t *testing.T) {
	for _, tt := range []struct {
		name    string
		payload string
		balance float64
	}{
		{name: "amount", payload: `"used_credits": 1234`, balance: 12.34},
		{name: "zero amount", payload: `"used_credits": 0`, balance: 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var raw claudeUsageRaw
			if err := json.Unmarshal([]byte(`{
  "extra_usage": {"is_enabled": true, `+tt.payload+`, "monthly_limit": null, "currency": "USD"}
}`), &raw); err != nil {
				t.Fatal(err)
			}
			snap, detail, err := normalizeClaudeUsage(raw, claudeCredentials{})
			if err != nil {
				t.Fatal(err)
			}
			if detail != nil && len(detail.Fields) != 0 {
				t.Fatalf("detail = %+v", detail)
			}
			if len(snap.Windows) != 0 {
				t.Fatalf("windows = %+v, want no monthly_spend window without a cap", snap.Windows)
			}
			if snap.Credits == nil || snap.Credits.Label != "This month" || snap.Credits.Balance != tt.balance || snap.Credits.SpendLimit != 0 {
				t.Fatalf("credits = %+v, want a This month row with balance %g and no limit", snap.Credits, tt.balance)
			}
		})
	}
}

func TestNormalizeClaudeUsageKeepsPercentScale(t *testing.T) {
	value := 47.5
	snap, detail, err := normalizeClaudeUsage(claudeUsageRaw{
		FiveHour: &claudeWindowRaw{Utilization: &value, ResetsAt: "2030-01-01T00:00:00Z"},
	}, claudeCredentials{})
	if err != nil {
		t.Fatal(err)
	}
	if detail != nil {
		t.Fatalf("detail = %+v", detail)
	}
	if len(snap.Windows) != 1 || snap.Windows[0].Key != "session" || snap.Windows[0].PercentUsed != 47.5 {
		t.Fatalf("windows = %+v, want session=47.5", snap.Windows)
	}
}

func TestNormalizeClaudeUsageUsesOAuthAppsWeeklyFallback(t *testing.T) {
	session := 12.0
	weekly := 34.0
	snap, detail, err := normalizeClaudeUsage(claudeUsageRaw{
		FiveHour:          &claudeWindowRaw{Utilization: &session, ResetsAt: "2030-01-01T00:00:00Z"},
		SevenDayOAuthApps: &claudeWindowRaw{Utilization: &weekly, ResetsAt: "2030-01-07T00:00:00Z"},
	}, claudeCredentials{})
	if err != nil {
		t.Fatal(err)
	}
	if detail != nil {
		t.Fatalf("detail = %+v", detail)
	}
	gotKeys := []string{snap.Windows[0].Key, snap.Windows[1].Key}
	if !reflect.DeepEqual(gotKeys, []string{"session", "weekly"}) {
		t.Fatalf("keys = %v", gotKeys)
	}
	if snap.Windows[1].PercentUsed != 34 {
		t.Fatalf("weekly percent = %v, want 34", snap.Windows[1].PercentUsed)
	}
}

func TestNormalizeClaudeUsagePrefersSevenDayOverOAuthApps(t *testing.T) {
	session := 12.0
	weekly := 34.0
	oauthApps := 56.0
	snap, detail, err := normalizeClaudeUsage(claudeUsageRaw{
		FiveHour:          &claudeWindowRaw{Utilization: &session, ResetsAt: "2030-01-01T00:00:00Z"},
		SevenDay:          &claudeWindowRaw{Utilization: &weekly, ResetsAt: "2030-01-07T00:00:00Z"},
		SevenDayOAuthApps: &claudeWindowRaw{Utilization: &oauthApps, ResetsAt: "2030-01-07T00:00:00Z"},
	}, claudeCredentials{})
	if err != nil {
		t.Fatal(err)
	}
	if detail != nil {
		t.Fatalf("detail = %+v", detail)
	}
	gotKeys := []string{snap.Windows[0].Key, snap.Windows[1].Key}
	if !reflect.DeepEqual(gotKeys, []string{"session", "weekly"}) {
		t.Fatalf("keys = %v", gotKeys)
	}
	if snap.Windows[1].PercentUsed != 34 {
		t.Fatalf("weekly percent = %v, want seven_day 34", snap.Windows[1].PercentUsed)
	}
}

func TestNormalizeClaudeUsageDetailsMissingWeeklyFallback(t *testing.T) {
	session := 12.0
	sonnet := 56.0
	snap, detail, err := normalizeClaudeUsage(claudeUsageRaw{
		FiveHour:       &claudeWindowRaw{Utilization: &session, ResetsAt: "2030-01-01T00:00:00Z"},
		SevenDaySonnet: &claudeWindowRaw{Utilization: &sonnet, ResetsAt: "2030-01-07T00:00:00Z"},
	}, claudeCredentials{})
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Windows) != 2 || snap.Windows[0].Key != "session" || snap.Windows[1].Key != "weekly_sonnet" {
		t.Fatalf("windows = %+v", snap.Windows)
	}
	if detail == nil || detail.Fields["seven_day"] != "missing" || detail.Fields["seven_day_oauth_apps"] != "missing" {
		t.Fatalf("detail = %+v", detail)
	}
}

func TestNormalizeClaudeUsageIncludesScopedWeeklyLimits(t *testing.T) {
	session := 12.0
	weekly := 34.0
	snap, detail, err := normalizeClaudeUsage(claudeUsageRaw{
		FiveHour: &claudeWindowRaw{Utilization: &session, ResetsAt: "2030-01-01T00:00:00Z"},
		SevenDay: &claudeWindowRaw{Utilization: &weekly, ResetsAt: "2030-01-07T00:00:00Z"},
		Limits: []json.RawMessage{
			json.RawMessage(`{"kind":"session","group":"session","percent":12,"resets_at":"2030-01-01T00:00:00Z","is_active":false}`),
			json.RawMessage(`{"kind":"weekly_scoped","group":"weekly","percent":5,"resets_at":"2030-01-07T00:00:00Z","scope":{"model":{"display_name":"Fable"}},"is_active":false}`),
			json.RawMessage(`{"kind":"weekly_scoped","group":"weekly","percent":8,"resets_at":"2030-01-07T00:00:00Z","scope":{"model":{"id":"team/research","display_name":"Team Research"}},"is_active":false}`),
		},
	}, claudeCredentials{})
	if err != nil {
		t.Fatal(err)
	}
	if detail != nil {
		t.Fatalf("detail = %+v", detail)
	}
	gotKeys := make([]string, 0, len(snap.Windows))
	for _, w := range snap.Windows {
		gotKeys = append(gotKeys, w.Key)
	}
	wantKeys := []string{"session", "weekly", "weekly_scoped:fable", "weekly_scoped:team-research"}
	if !reflect.DeepEqual(gotKeys, wantKeys) {
		t.Fatalf("keys = %v, want %v", gotKeys, wantKeys)
	}
	if snap.Windows[2].PercentUsed != 5 || snap.Windows[2].WindowDurationSeconds != 7*24*3600 {
		t.Fatalf("fable window = %+v", snap.Windows[2])
	}
}

func TestNormalizeClaudeUsageIgnoresMalformedScopedWeeklyLimits(t *testing.T) {
	session := 12.0
	snap, detail, err := normalizeClaudeUsage(claudeUsageRaw{
		FiveHour: &claudeWindowRaw{Utilization: &session, ResetsAt: "2030-01-01T00:00:00Z"},
		Limits: []json.RawMessage{
			json.RawMessage(`{"kind":"weekly_scoped","group":"weekly","percent":"5","scope":{"model":{"display_name":"Fable"}}}`),
			json.RawMessage(`null`),
			json.RawMessage(`{"kind":"weekly_scoped","group":"weekly","percent":true,"scope":{"model":{"display_name":"Story"}}}`),
			json.RawMessage(`{"kind":"weekly_scoped","group":"weekly","percent":12,"scope":{}}`),
			json.RawMessage(`{"kind":"weekly_scoped","group":"monthly","percent":12,"scope":{"model":{"display_name":"Ignored"}}}`),
		},
	}, claudeCredentials{})
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Windows) != 1 || snap.Windows[0].Key != "session" {
		t.Fatalf("windows = %+v", snap.Windows)
	}
	if detail == nil || detail.Fields["limits.0.percent"] != "missing" || detail.Fields["limits.1"] != "invalid" || detail.Fields["limits.2.percent"] != "missing" || detail.Fields["limits.3.scope.model"] != "missing" {
		t.Fatalf("detail = %+v", detail)
	}
}

func TestClaudeExtraUsageAmountUsesMinorUnits(t *testing.T) {
	if got := claudeExtraUsageAmount(1234); got != 12.34 {
		t.Fatalf("amount = %v, want 12.34", got)
	}
}

func TestNormalizeClaudeUsageSupportsSpendLimitOnly(t *testing.T) {
	oldNow := claudeNow
	claudeNow = func() time.Time { return time.Date(2029, 12, 15, 12, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { claudeNow = oldNow })
	used := 763.0
	limit := 2000.0
	enabled := true
	snap, detail, err := normalizeClaudeUsage(claudeUsageRaw{
		ExtraUsage: &claudeExtraUsageRaw{
			IsEnabled:    &enabled,
			UsedCredits:  &used,
			MonthlyLimit: &limit,
		},
	}, claudeCredentials{SubscriptionType: "team"})
	if err != nil {
		t.Fatal(err)
	}
	if detail != nil {
		t.Fatalf("detail = %+v", detail)
	}
	// The cap becomes the spend-only account's only meter: a monthly_spend window with a
	// calendar-month pace and a midnight-UTC-on-the-1st reset, beside the credit row.
	if len(snap.Windows) != 1 || snap.Windows[0].Key != "monthly_spend" {
		t.Fatalf("windows = %+v", snap.Windows)
	}
	if got := snap.Windows[0].PercentUsed; got != 763.0/2000.0*100 {
		t.Fatalf("percent = %v", got)
	}
	if snap.Windows[0].ResetAt == nil || snap.Windows[0].Pace == nil || snap.Windows[0].WindowDurationSeconds < 28*24*3600 {
		t.Fatalf("window = %+v", snap.Windows[0])
	}
	if snap.Credits == nil || snap.Credits.Balance != 7.63 || snap.Credits.SpendLimit != 20 {
		t.Fatalf("credits = %+v", snap.Credits)
	}
}

func TestClaudeMonthlySpendResetsMidnightUTCOnTheFirst(t *testing.T) {
	cases := []struct {
		now  time.Time
		want time.Time
	}{
		{time.Date(2026, 11, 20, 15, 4, 0, 0, time.UTC), time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)},
		{time.Date(2026, 12, 31, 23, 59, 0, 0, time.UTC), time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)},
		{time.Date(2026, 3, 1, 0, 0, 30, 0, time.FixedZone("test", -8*3600)), time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)},
	}
	for _, tc := range cases {
		if got := claudeMonthlySpendReset(tc.now); !got.Equal(tc.want) {
			t.Errorf("reset(%s) = %s, want %s", tc.now, got, tc.want)
		}
	}
}

func TestClaudeFetchErrorRedactsSecrets(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("HOME", home)
	t.Setenv("PATH", t.TempDir())
	writeClaudeAuthFixture(t, home, `{"claudeAiOauth":{"accessToken":"access-secret","refreshToken":"refresh-secret"}}`)
	withHTTPTransport(t, func(req *http.Request) (*http.Response, error) {
		return httpJSON(http.StatusInternalServerError, `{"message":"raw-live-value"}`), nil
	})
	_, err := NewClaudeCodeProvider().Fetch(context.Background(), NewStore(t.TempDir()))
	var wrapped *SnapshotError
	if !errors.As(err, &wrapped) || wrapped.Snapshot.Status != StatusFetchError {
		t.Fatalf("Fetch error = %v", err)
	}
	assertNotContains(t, jsonString(t, wrapped.Snapshot), "access-secret", "refresh-secret", "raw-live-value")
	assertNotContains(t, err.Error(), "access-secret", "refresh-secret", "raw-live-value")
}

func TestClaudeSnakeCaseCredentials(t *testing.T) {
	home := t.TempDir()
	path := writeClaudeAuthFixture(t, home, `{
  "claude_ai_oauth": {
    "access_token": "access-secret",
    "refresh_token": "refresh-secret",
    "expires_at": 1893456000000,
    "rate_limit_tier": "pro",
    "subscription_type": "team"
  }
}`)
	creds, detail, err := loadClaudeAuth(path)
	if err != nil {
		t.Fatalf("loadClaudeAuth error: %v detail=%+v", err, detail)
	}
	if creds.AccessToken != "access-secret" || creds.RefreshToken != "refresh-secret" || creds.RateLimitTier != "pro" || creds.SubscriptionType != "team" {
		t.Fatalf("creds = %+v", creds)
	}
	if creds.ExpiresAt == nil || !creds.ExpiresAt.Equal(time.UnixMilli(1893456000000).UTC()) {
		t.Fatalf("expiresAt = %+v", creds.ExpiresAt)
	}
}

func TestClaudeAuthPathFollowsConfigDir(t *testing.T) {
	t.Setenv("HOME", "/h")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	if got, err := claudeAuthPath(); err != nil || got != filepath.Join("/h", ".claude", ".credentials.json") {
		t.Errorf("unset config dir: %q %v", got, err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", "/custom/cfg")
	if got, err := claudeAuthPath(); err != nil || got != filepath.Join("/custom/cfg", ".credentials.json") {
		t.Errorf("set config dir: %q %v", got, err)
	}
}
