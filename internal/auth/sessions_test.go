package auth

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestSummarizeUserAgent(t *testing.T) {
	for agent, want := range map[string]string{
		"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 Chrome/130.0.0.0 Safari/537.36":                   "Chrome on macOS",
		"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 Version/18.0 Safari/605.1.15":                   "Safari on macOS",
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/130.0 Safari/537.36 Edg/130.0":                   "Edge on Windows",
		"Mozilla/5.0 (X11; Linux x86_64; rv:132.0) Gecko/20100101 Firefox/132.0":                                              "Firefox on Linux",
		"Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 Version/18.0 Mobile/15E148 Safari/604.1": "Safari on iOS",
		"curl/8.5.0": "curl",
		"":           "Unknown device",
		"something":  "Unknown device",
	} {
		if got := SummarizeUserAgent(agent); got != want {
			t.Errorf("%q = %q, want %q", agent, got, want)
		}
	}
}

func TestChangePasswordKeepsTheCallingSessionAndThrottlesLikeLogin(t *testing.T) {
	service, _, _ := testService(t)
	ctx := context.Background()
	login, err := service.Login(ContextWithClient(context.Background(), Client{RemoteIP: "192.0.2.1", UserAgent: "agent-1"}), "owner", testPassword, "192.0.2.1")
	if err != nil {
		t.Fatal(err)
	}
	other, err := service.Login(ctx, "owner", testPassword, "192.0.2.2")
	if err != nil {
		t.Fatal(err)
	}
	keep, err := service.CheckSession(ctx, login.SessionToken)
	if err != nil {
		t.Fatal(err)
	}
	if keep.UserAgent != "agent-1" || keep.RemoteIP != "192.0.2.1" {
		t.Fatalf("client not kept: %+v", keep)
	}
	if _, err := service.ChangePassword(ctx, login.UserID, keep.ID, "wrong password!", "another long password", "192.0.2.1"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("wrong current = %v", err)
	}
	if _, err := service.ChangePassword(ctx, login.UserID, keep.ID, testPassword, "short", "192.0.2.1"); !errors.Is(err, ErrWeakPassword) {
		t.Fatalf("weak = %v", err)
	}
	n, err := service.ChangePassword(ctx, login.UserID, keep.ID, testPassword, "another long password", "192.0.2.1")
	if err != nil || n != 1 {
		t.Fatalf("change n=%d err=%v", n, err)
	}
	if _, err := service.CheckSession(ctx, other.SessionToken); !errors.Is(err, ErrInvalidSession) {
		t.Fatalf("other session = %v", err)
	}
	if _, err := service.CheckSession(ctx, login.SessionToken); err != nil {
		t.Fatalf("kept session = %v", err)
	}
	if _, err := service.Login(ctx, "owner", "another long password", "192.0.2.3"); err != nil {
		t.Fatalf("new password: %v", err)
	}
	// Failures count against the sign-in's budget: five are free, the next attempt is held.
	for i := 0; i < 5; i++ {
		_, _ = service.ChangePassword(ctx, login.UserID, keep.ID, "bad guess number", "yet another long password", "198.51.100.5")
	}
	_, _ = service.ChangePassword(ctx, login.UserID, keep.ID, "bad guess number", "yet another long password", "198.51.100.5")
	if _, err := service.ChangePassword(ctx, login.UserID, keep.ID, "another long password", "yet another long password", "198.51.100.5"); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("after the free guesses = %v", err)
	}
	if _, err := service.Login(ctx, "owner", "another long password", "198.51.100.5"); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("sign-in from the throttled client = %v (the budget is shared)", err)
	}
}

func TestAuthenticateRecordsLastSeenAtMostOncePerMinute(t *testing.T) {
	service, _, _ := testService(t)
	ctx := context.Background()
	now := time.Now()
	service.Now = func() time.Time { return now }
	login, err := service.Login(ctx, "owner", testPassword, "192.0.2.1")
	if err != nil {
		t.Fatal(err)
	}
	seen := func() string {
		s, err := service.CheckSession(ctx, login.SessionToken)
		if err != nil {
			t.Fatal(err)
		}
		return s.LastSeenAt
	}
	if seen() != "" {
		t.Fatal("a new session has a last-seen time")
	}
	if _, err := service.Authenticate(ctx, login.SessionToken); err != nil {
		t.Fatal(err)
	}
	first := seen()
	if first == "" {
		t.Fatal("not recorded")
	}
	now = now.Add(20 * time.Second)
	_, _ = service.Authenticate(ctx, login.SessionToken)
	if seen() != first {
		t.Fatal("written again within a minute")
	}
	now = now.Add(2 * time.Minute)
	_, _ = service.Authenticate(ctx, login.SessionToken)
	if seen() == first {
		t.Fatal("not refreshed after a minute")
	}
}
