package providers

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

func detailRetryAfter(t *testing.T, detail *ErrorDetail) time.Duration {
	t.Helper()
	if detail == nil {
		t.Fatal("detail is nil")
	}
	field := reflect.ValueOf(detail).Elem().FieldByName("RetryAfter")
	if !field.IsValid() {
		t.Fatal("ErrorDetail has no typed RetryAfter metadata")
	}
	if field.Type() != reflect.TypeOf(time.Duration(0)) {
		t.Fatalf("RetryAfter type = %s, want time.Duration", field.Type())
	}
	return time.Duration(field.Int())
}

func TestClaude429ReturnsFirstResponseWithoutRetry(t *testing.T) {
	resetClaudeCodeVersionCache(t)
	t.Setenv("PATH", t.TempDir())
	calls := 0
	withHTTPTransport(t, func(req *http.Request) (*http.Response, error) {
		calls++
		if got := req.Header.Get("Authorization"); got != "Bearer access-secret" {
			t.Fatalf("Authorization = %q", got)
		}
		resp := httpJSON(http.StatusTooManyRequests, `{"error":"rate_limit_error"}`)
		resp.Header.Set("Retry-After", "0")
		return resp, nil
	})
	_, detail, status, unauthorized, err := claudeCodeProvider{}.fetchUsageOnce(context.Background(), claudeCredentials{AccessToken: "access-secret"})
	if calls != 1 {
		t.Fatalf("Claude 429 requests = %d, want 1", calls)
	}
	if status != StatusFetchError || unauthorized || err == nil {
		t.Fatalf("status=%s unauthorized=%v err=%v", status, unauthorized, err)
	}
	if detail == nil || detail.Fields["usage.http_status"] != "http_429" {
		t.Fatalf("detail = %+v", detail)
	}
}

func TestClaudeRetryAfterMetadataUsesInjectedClock(t *testing.T) {
	resetClaudeCodeVersionCache(t)
	t.Setenv("PATH", t.TempDir())
	fixed := time.Now().Add(-2 * time.Hour).UTC().Truncate(time.Second)
	oldNow := claudeNow
	claudeNow = func() time.Time { return fixed }
	t.Cleanup(func() { claudeNow = oldNow })

	cases := []struct {
		name         string
		header       string
		want         time.Duration
		wantPositive bool
	}{
		{name: "http date", header: fixed.Add(5 * time.Minute).Format(http.TimeFormat), want: 5 * time.Minute},
		{name: "delta seconds", header: "120", want: 2 * time.Minute},
		{name: "zero", header: "0", want: 0},
		{name: "past http date", header: fixed.Add(-5 * time.Minute).Format(http.TimeFormat), want: 0},
		{name: "negative seconds", header: "-30", want: 0},
		{name: "malformed", header: "later", want: 0},
		{name: "overflow", header: "999999999999999999999999999", wantPositive: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			withHTTPTransport(t, func(*http.Request) (*http.Response, error) {
				calls++
				resp := httpJSON(http.StatusTooManyRequests, `{"error":"rate_limit_error"}`)
				resp.Header.Set("Retry-After", tc.header)
				return resp, nil
			})
			_, detail, status, unauthorized, err := claudeCodeProvider{}.fetchUsageOnce(context.Background(), claudeCredentials{AccessToken: "access-secret"})
			if calls != 1 || status != StatusFetchError || unauthorized || err == nil {
				t.Fatalf("calls=%d status=%s unauthorized=%v err=%v", calls, status, unauthorized, err)
			}
			got := detailRetryAfter(t, detail)
			if tc.wantPositive {
				if got <= 0 {
					t.Fatalf("RetryAfter = %s, want a positive duration", got)
				}
			} else if got != tc.want {
				t.Fatalf("RetryAfter = %s, want %s", got, tc.want)
			}
			payload, err := json.Marshal(detail)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(payload), "RetryAfter") || strings.Contains(string(payload), "retry_after") || strings.Contains(string(payload), tc.header) {
				t.Fatalf("metadata leaked into JSON: %s", payload)
			}
		})
	}
}

func TestCodex429RetriesAndKeepsRetryAfterMetadata(t *testing.T) {
	resetClaudeCodeVersionCache(t)
	t.Setenv("PATH", t.TempDir())
	calls := 0
	withHTTPTransport(t, func(*http.Request) (*http.Response, error) {
		calls++
		resp := httpJSON(http.StatusTooManyRequests, `{"error":"rate_limit_error"}`)
		resp.Header.Set("Retry-After", "1")
		return resp, nil
	})
	_, detail, status, err := (&codexProvider{}).fetchUsage(context.Background(), codexCredentials{AccessToken: "access-secret"})
	if calls != 2 {
		t.Fatalf("Codex 429 requests = %d, want 2 (default retry)", calls)
	}
	if status != StatusFetchError || err == nil {
		t.Fatalf("status=%s err=%v", status, err)
	}
	if got := detailRetryAfter(t, detail); got != time.Second {
		t.Fatalf("RetryAfter = %s, want 1s", got)
	}
	if detail == nil || detail.Fields["usage.http_status"] != "http_429" {
		t.Fatalf("detail = %+v", detail)
	}
}

func TestDefaultRetryPolicyStillRetries429(t *testing.T) {
	calls := 0
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		calls++
		return httpJSON(http.StatusTooManyRequests, `{}`), nil
	})}
	req, err := http.NewRequest(http.MethodGet, "http://example.test/usage", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := doWithRetry(context.Background(), client, req, RetryPolicy{
		MaxRetries: 1,
		sleep:      func(context.Context, time.Duration) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if calls != 2 || resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("calls=%d status=%d, want default retry of 429", calls, resp.StatusCode)
	}
}
