package usages

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestStoredProfileBackoffHonorsRetryAfterAndCarriesSameDeadline(t *testing.T) {
	cases := []struct {
		name   string
		header func(time.Time) string
		want   time.Duration
	}{
		{"zero falls back", func(time.Time) string { return "0" }, backoffBase},
		{"short header keeps exponential", func(time.Time) string { return "30" }, backoffBase},
		{"long header extends", func(time.Time) string { return "300" }, 5 * time.Minute},
		{"future HTTP date uses reader clock", func(now time.Time) string { return now.Add(5 * time.Minute).Format(http.TimeFormat) }, 5 * time.Minute},
		{"two hour header extends past the cap", func(time.Time) string { return "7200" }, 2 * time.Hour},
		{"far HTTP date extends past the cap", func(now time.Time) string { return now.Add(2 * time.Hour).Format(http.TimeFormat) }, 2 * time.Hour},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := newProfileRig(t)
			now := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
			g.r.now = func() time.Time { return now }
			far := time.Now().Add(48 * time.Hour)
			g.write(g.live, claudeCreds("live-token", far))
			g.write(g.stored, claudeCreds("stored-token", far))
			g.r.Refresh(context.Background())
			now = now.Add(5 * time.Second)
			g.mu.Lock()
			g.fail = http.StatusTooManyRequests
			g.retryAfter = tc.header(now)
			g.mu.Unlock()
			g.r.refreshStored(context.Background(), 1)

			work, ok := g.r.StoredProfile("claude-code", "work")
			if !ok || work.Status != "backing_off" || work.RetryAt == nil {
				t.Fatalf("stored profile = %+v ok=%v", work, ok)
			}
			want := now.Add(tc.want)
			if !work.RetryAt.Equal(want) {
				t.Fatalf("retry_at = %v, want %v", work.RetryAt, want)
			}
			if work.ErrorKind != "rate_limited" || !work.Stale || len(work.Windows) != 1 || work.Windows[0].PercentUsed != 70 {
				t.Fatalf("stored snapshot = %+v", work)
			}
			state, ok := g.r.backoff["claude-code\x00work"]
			if !ok || state.fails != 1 || !state.until.Equal(*work.RetryAt) {
				t.Fatalf("backoff state = %+v ok=%v, retry_at=%v", state, ok, work.RetryAt)
			}
		})
	}
}

func TestLiveClaudeBackoffRespectsDeadlineAndPollsDue(t *testing.T) {
	g := newProfileRig(t)
	now := time.Now().UTC().Truncate(time.Second)
	g.r.now = func() time.Time { return now }
	far := time.Now().Add(48 * time.Hour)
	g.write(g.live, claudeCreds("live-token", far))
	ctx := context.Background()
	g.r.refreshLocalOne(ctx, 1)

	now = now.Add(5 * time.Second)
	g.mu.Lock()
	g.fail = http.StatusTooManyRequests
	g.failLive = true
	g.retryAfter = "0"
	g.mu.Unlock()
	g.r.refreshLocalOne(ctx, 1)
	live := g.r.Snapshot().Providers[1].Profiles[0]
	if live.Status != "backing_off" || live.RetryAt == nil {
		t.Fatalf("first failure = %+v", live)
	}
	until := *live.RetryAt
	if !until.Equal(now.Add(backoffBase)) {
		t.Fatalf("first retry_at = %v, want %v", until, now.Add(backoffBase))
	}
	if live.ErrorKind != "rate_limited" || !live.Stale || len(live.Windows) != 1 || live.Windows[0].PercentUsed != 10 {
		t.Fatalf("first failure snapshot = %+v", live)
	}
	count := g.requestsFor("live-token")

	now = until.Add(-time.Second)
	g.r.pollLiveChanges(ctx)
	if got := g.requestsFor("live-token"); got != count {
		t.Fatalf("requests inside the wait = %d, want %d", got, count)
	}
	now = until
	g.r.pollLiveChanges(ctx)
	if got := g.requestsFor("live-token"); got != count+1 {
		t.Fatalf("requests at the deadline = %d, want %d", got, count+1)
	}
	live = g.r.Snapshot().Providers[1].Profiles[0]
	if live.RetryAt == nil || !live.RetryAt.Equal(now.Add(2*backoffBase)) {
		t.Fatalf("second retry_at = %v, want %v", live.RetryAt, now.Add(2*backoffBase))
	}
	next := *live.RetryAt

	now = next.Add(-5 * time.Second)
	g.write(g.live, claudeCreds("live-token", far.Add(time.Hour)))
	before := g.requestsFor("live-token")
	g.r.pollLiveChanges(ctx)
	if got := g.requestsFor("live-token"); got != before {
		t.Fatalf("a changed file was fetched inside the wait: %d -> %d", before, got)
	}
	now = next
	g.r.pollLiveChanges(ctx)
	if got := g.requestsFor("live-token"); got != before+1 {
		t.Fatalf("requests at the second deadline = %d, want %d", got, before+1)
	}
	live = g.r.Snapshot().Providers[1].Profiles[0]
	if live.RetryAt == nil || !live.RetryAt.Equal(now.Add(4*backoffBase)) {
		t.Fatalf("third retry_at = %v, want %v", live.RetryAt, now.Add(4*backoffBase))
	}
}

func TestLiveClaudeBackoffHonorsRetryAfterPastCap(t *testing.T) {
	g := newProfileRig(t)
	now := time.Now().UTC().Truncate(time.Second)
	g.r.now = func() time.Time { return now }
	far := time.Now().Add(48 * time.Hour)
	g.write(g.live, claudeCreds("live-token", far))
	ctx := context.Background()
	g.r.refreshLocalOne(ctx, 1)

	now = now.Add(5 * time.Second)
	g.mu.Lock()
	g.fail = http.StatusTooManyRequests
	g.failLive = true
	g.retryAfter = "7200"
	g.mu.Unlock()
	g.r.refreshLocalOne(ctx, 1)
	live := g.r.Snapshot().Providers[1].Profiles[0]
	if live.Status != "backing_off" || live.RetryAt == nil {
		t.Fatalf("first failure = %+v", live)
	}
	until := *live.RetryAt
	if !until.Equal(now.Add(2 * time.Hour)) {
		t.Fatalf("retry_at = %v, want %v", until, now.Add(2*time.Hour))
	}
	count := g.requestsFor("live-token")
	now = until.Add(-time.Second)
	g.r.pollLiveChanges(ctx)
	if got := g.requestsFor("live-token"); got != count {
		t.Fatalf("requests inside the wait = %d, want %d", got, count)
	}
	now = until
	g.r.pollLiveChanges(ctx)
	if got := g.requestsFor("live-token"); got != count+1 {
		t.Fatalf("requests at the deadline = %d, want %d", got, count+1)
	}
}

func TestLiveClaudeBackoffClearsOnSuccessAndDefinitiveLogin(t *testing.T) {
	g := newProfileRig(t)
	now := time.Now().UTC().Truncate(time.Second)
	g.r.now = func() time.Time { return now }
	far := time.Now().Add(48 * time.Hour)
	g.write(g.live, claudeCreds("live-token", far))
	ctx := context.Background()
	g.r.refreshLocalOne(ctx, 1)

	now = now.Add(5 * time.Second)
	g.mu.Lock()
	g.fail = http.StatusTooManyRequests
	g.failLive = true
	g.mu.Unlock()
	g.r.refreshLocalOne(ctx, 1)
	live := g.r.Snapshot().Providers[1].Profiles[0]
	if live.RetryAt == nil {
		t.Fatalf("first failure = %+v", live)
	}
	now = *live.RetryAt
	g.mu.Lock()
	g.fail = 0
	g.failLive = false
	g.mu.Unlock()
	g.r.refreshLocalOne(ctx, 1)
	live = g.r.Snapshot().Providers[1].Profiles[0]
	if live.Status != "ok" || live.RetryAt != nil {
		t.Fatalf("after recovery = %+v", live)
	}
	before := g.requestsFor("live-token")
	g.r.refreshLocalOne(ctx, 1)
	if got := g.requestsFor("live-token"); got != before+1 {
		t.Fatalf("recovery left a wait behind: %d -> %d", before, got)
	}

	now = now.Add(5 * time.Second)
	g.mu.Lock()
	g.fail = http.StatusTooManyRequests
	g.failLive = true
	g.mu.Unlock()
	g.r.refreshLocalOne(ctx, 1)
	live = g.r.Snapshot().Providers[1].Profiles[0]
	if live.RetryAt == nil {
		t.Fatalf("second failure = %+v", live)
	}
	now = *live.RetryAt
	g.mu.Lock()
	g.fail = 0
	g.failLive = false
	g.liveStatus = http.StatusUnauthorized
	g.mu.Unlock()
	g.r.refreshLocalOne(ctx, 1)
	live = g.r.Snapshot().Providers[1].Profiles[0]
	if live.Status != "auth_missing" || live.RetryAt != nil {
		t.Fatalf("after rejection = %+v", live)
	}
	before = g.requestsFor("live-token")
	g.mu.Lock()
	g.liveStatus = 0
	g.mu.Unlock()
	g.r.refreshLocalOne(ctx, 1)
	live = g.r.Snapshot().Providers[1].Profiles[0]
	if live.Status != "ok" || live.RetryAt != nil {
		t.Fatalf("after re-login = %+v", live)
	}
	if got := g.requestsFor("live-token"); got != before+1 {
		t.Fatalf("definitive rejection left a wait behind: %d -> %d", before, got)
	}
}

func TestLiveClaudeRefreshGuardsConcurrentAttempts(t *testing.T) {
	g := newProfileRig(t)
	far := time.Now().Add(48 * time.Hour)
	g.write(g.live, claudeCreds("live-token", far))
	started := make(chan struct{})
	release := make(chan struct{})
	var mu sync.Mutex
	blocked := false
	g.mu.Lock()
	g.onRequest = func(token string) {
		if token != "live-token" {
			return
		}
		mu.Lock()
		first := !blocked
		blocked = true
		mu.Unlock()
		if first {
			close(started)
			<-release
		}
	}
	g.mu.Unlock()
	done := make(chan struct{})
	go func() {
		g.r.refreshLocalOne(context.Background(), 1)
		close(done)
	}()
	<-started
	g.r.refreshLocalOne(context.Background(), 1)
	close(release)
	<-done
	if got := g.requestsFor("live-token"); got != 1 {
		t.Fatalf("concurrent live requests = %d, want 1", got)
	}
}

func countClaudeHour(t *testing.T, rotate bool) (int, int) {
	t.Helper()
	g := newProfileRig(t)
	start := time.Now().UTC().Truncate(time.Second)
	far := time.Now().Add(48 * time.Hour)
	g.write(g.live, claudeCreds("live-token", far))
	g.write(g.stored, claudeCreds("stored-token", far))
	now := start
	g.r.now = func() time.Time { return now }
	g.mu.Lock()
	g.fail = http.StatusTooManyRequests
	g.failLive = true
	g.retryAfter = "0"
	g.mu.Unlock()
	ctx := context.Background()
	lastFull := start
	g.r.Refresh(ctx)
	for elapsed := 5 * time.Second; elapsed < time.Hour; elapsed += 5 * time.Second {
		now = start.Add(elapsed)
		if rotate {
			g.write(g.live, claudeCreds("live-token", far.Add(elapsed)))
		}
		if now.Sub(lastFull) >= time.Duration(g.r.response.Settings.RefreshIntervalSec)*time.Second {
			lastFull = now
			g.r.Refresh(ctx)
		} else {
			g.r.pollLiveChanges(ctx)
		}
	}
	return g.requestsFor("live-token"), g.requestsFor("stored-token")
}

func TestClaudeUsage429HourStable(t *testing.T) {
	live, stored := countClaudeHour(t, false)
	t.Logf("stable live GETs=%d stored GETs=%d", live, stored)
	if live != 5 || stored != 5 {
		t.Fatalf("GETs over a stable hour: live=%d stored=%d, want 5 and 5", live, stored)
	}
}

func TestClaudeUsage429HourRotation(t *testing.T) {
	live, stored := countClaudeHour(t, true)
	t.Logf("rotating live GETs=%d stored GETs=%d", live, stored)
	if live != 5 || stored != 5 {
		t.Fatalf("GETs over a rotating hour: live=%d stored=%d, want 5 and 5", live, stored)
	}
}

func TestBackingOffProfilePublishesRetryFields(t *testing.T) {
	g := newProfileRig(t)
	now := time.Now().UTC().Truncate(time.Second)
	g.r.now = func() time.Time { return now }
	far := time.Now().Add(48 * time.Hour)
	g.write(g.live, claudeCreds("live-token", far))
	ctx := context.Background()
	g.r.Refresh(ctx)
	before := g.r.Snapshot().Providers[1].Profiles[0]
	g.r.mu.Lock()
	g.r.response.Providers[1].Profiles[0].Credits = &Credits{Label: "Credits", Balance: 9.5}
	g.r.mu.Unlock()

	now = now.Add(5 * time.Second)
	g.mu.Lock()
	g.fail = http.StatusTooManyRequests
	g.failLive = true
	g.retryAfter = "300"
	g.mu.Unlock()
	g.r.refreshLocalOne(ctx, 1)
	snap := g.r.Snapshot()
	live := snap.Providers[1].Profiles[0]
	if live.Status != "backing_off" || live.ErrorKind != "rate_limited" || live.RetryAt == nil || !live.Stale {
		t.Fatalf("backing off live = %+v", live)
	}
	if live.Plan != before.Plan || live.Plan == "" || live.LastRefreshAt == nil || before.LastRefreshAt == nil || !live.LastRefreshAt.Equal(*before.LastRefreshAt) {
		t.Fatalf("backing off lost plan or last refresh: before=%+v after=%+v", before, live)
	}
	if live.Credits == nil || live.Credits.Balance != 9.5 || len(live.Windows) != 1 || live.Windows[0].PercentUsed != 10 {
		t.Fatalf("backing off lost the last snapshot: %+v", live)
	}
	admin := snap.ForAdmin().Providers[1].Profiles[0]
	if admin.Status != "backing_off" || admin.ErrorKind != "rate_limited" || admin.RetryAt == nil || !admin.RetryAt.Equal(*live.RetryAt) || !admin.Stale {
		t.Fatalf("admin backing off = %+v", admin)
	}
	if admin.Plan != live.Plan || admin.Credits == nil || admin.Credits.Balance != 9.5 || len(admin.Windows) != 1 {
		t.Fatalf("admin lost the last snapshot: %+v", admin)
	}
	data, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "RetryAfter") {
		t.Fatalf("typed retry metadata leaked to JSON: %s", data)
	}
}
