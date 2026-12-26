package usages

import (
	"bytes"
	"context"
	"log"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/usages/providers"
)

// captureLog runs fn with the standard logger writing into a buffer, and
// returns the lines it wrote.
func captureLog(t *testing.T, fn func()) []string {
	t.Helper()
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)
	fn()
	var lines []string
	for _, line := range strings.Split(strings.TrimRight(buf.String(), "\n"), "\n") {
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// Every failed usage poll of an inactive profile logs one line with the login
// and the failure's class, and never a credential; the line is rate-limited,
// so a long outage cannot flood the log.
func TestFailedStoredPollLogsTheLoginAndTheCauseOncePerWindow(t *testing.T) {
	g := newProfileRig(t)
	now := time.Now()
	g.r.now = func() time.Time { return now }
	g.r.Refresh(context.Background())
	g.mu.Lock()
	g.fail = http.StatusTooManyRequests
	g.mu.Unlock()

	lines := captureLog(t, func() { g.r.refreshStored(context.Background(), 1) })
	if len(lines) != 1 {
		t.Fatalf("first failure logged %d lines: %q", len(lines), lines)
	}
	if !strings.Contains(lines[0], "usages: claude-code/work") || !strings.Contains(lines[0], "rate_limited (HTTP 429)") {
		t.Fatalf("the line must name the login and the cause: %q", lines[0])
	}
	if strings.Contains(lines[0], "stored-token") {
		t.Fatalf("the line must never carry a credential: %q", lines[0])
	}

	// A failure inside the window logs nothing, however often the poller ticks.
	for i := 0; i < 3; i++ {
		now = now.Add(time.Minute)
		lines = captureLog(t, func() { g.r.refreshStored(context.Background(), 1) })
		if len(lines) != 0 {
			t.Fatalf("a failure inside the window logged %d lines: %q", len(lines), lines)
		}
	}

	// Past the interval the next failure is visible again.
	now = now.Add(pollFailureLogInterval)
	lines = captureLog(t, func() { g.r.refreshStored(context.Background(), 1) })
	if len(lines) != 1 {
		t.Fatalf("a failure past the interval logged %d lines: %q", len(lines), lines)
	}
}

// The cause names an HTTP status only when the provider reported a numeric
// one, matching the page's /^http_\d+$/ helper: anything else stays a bare
// class.
func TestPollFailureCauseNamesOnlyANumericHTTPStatus(t *testing.T) {
	for value, want := range map[string]string{
		"http_429":  "rate_limited (HTTP 429)",
		"http_4o2":  "rate_limited",
		"http_429x": "rate_limited",
		"http_":     "rate_limited",
		"429":       "rate_limited",
	} {
		p := Profile{ErrorKind: "rate_limited", ErrorDetail: &providers.ErrorDetail{Fields: map[string]string{"claude.http_status": value}}}
		if got := pollFailureCause(p); got != want {
			t.Errorf("pollFailureCause(http_status=%q) = %q, want %q", value, got, want)
		}
	}
}

// The failure-log throttle survives a successful poll, so a failure a minute
// after a success is still inside the first failure's window; the live
// account's failed poll logs under its own name.
func TestFailedLivePollLogsAndSuccessKeepsTheWindow(t *testing.T) {
	g := newProfileRig(t)
	now := time.Now()
	g.r.now = func() time.Time { return now }
	g.mu.Lock()
	g.fail = http.StatusInternalServerError
	g.failLive = true
	g.mu.Unlock()

	lines := captureLog(t, func() { g.r.refreshLocalOne(context.Background(), 1) })
	if len(lines) != 1 || !strings.Contains(lines[0], "usages: claude-code/local") || !strings.Contains(lines[0], "fetch_failed (HTTP 500)") {
		t.Fatalf("the live poll's failure line = %q", lines)
	}
	// Inside the window nothing more is logged.
	lines = captureLog(t, func() { g.r.refreshLocalOne(context.Background(), 1) })
	if len(lines) != 0 {
		t.Fatalf("a second failure inside the window logged %d lines: %q", len(lines), lines)
	}
	// A success does not clear the throttle; a failure a minute later stays
	// inside the same window. Wait out the first failure's backoff so the
	// success is actually polled.
	now = now.Add(2 * time.Minute)
	g.mu.Lock()
	g.fail, g.failLive = 0, false
	g.mu.Unlock()
	lines = captureLog(t, func() { g.r.refreshLocalOne(context.Background(), 1) })
	if len(lines) != 0 {
		t.Fatalf("a success logged %d lines: %q", len(lines), lines)
	}
	now = now.Add(time.Minute)
	g.mu.Lock()
	g.fail, g.failLive = http.StatusInternalServerError, true
	g.mu.Unlock()
	lines = captureLog(t, func() { g.r.refreshLocalOne(context.Background(), 1) })
	if len(lines) != 0 {
		t.Fatalf("a failure a minute after a success logged %d lines: %q", len(lines), lines)
	}
	// Past the interval the next failure is visible again.
	now = now.Add(2 * time.Minute)
	lines = captureLog(t, func() { g.r.refreshLocalOne(context.Background(), 1) })
	if len(lines) != 1 {
		t.Fatalf("a failure past the interval logged %d lines: %q", len(lines), lines)
	}
}

// The failure-log throttle survives a successful stored-profile poll: fail,
// succeed, then fail a minute later still logs one line, not two.
func TestStoredPollLogThrottleSurvivesASuccessfulPoll(t *testing.T) {
	g := newProfileRig(t)
	now := time.Now()
	g.r.now = func() time.Time { return now }
	g.r.Refresh(context.Background())
	g.mu.Lock()
	g.fail = http.StatusTooManyRequests
	g.mu.Unlock()

	var lines []string
	lines = append(lines, captureLog(t, func() { g.r.refreshStored(context.Background(), 1) })...)
	// Wait out the first failure's backoff, then let the poll succeed.
	now = now.Add(backoffBase)
	g.mu.Lock()
	g.fail = 0
	g.mu.Unlock()
	lines = append(lines, captureLog(t, func() { g.r.refreshStored(context.Background(), 1) })...)
	work, ok := g.r.StoredProfile("claude-code", "work")
	if !ok || work.Status != "ok" {
		t.Fatalf("stored profile after the success = %+v ok=%v", work, ok)
	}
	// A failure a minute later is still inside the first failure's window.
	now = now.Add(time.Minute)
	g.mu.Lock()
	g.fail = http.StatusTooManyRequests
	g.mu.Unlock()
	lines = append(lines, captureLog(t, func() { g.r.refreshStored(context.Background(), 1) })...)
	if len(lines) != 1 {
		t.Fatalf("fail, succeed, fail logged %d lines: %q", len(lines), lines)
	}
}

// A login the provider rejects (401 at the usage endpoint) comes back as a
// snapshot with auth_missing and no error, so it must not pass for a
// successful poll: the live row logs its cause like any other failed poll,
// once per window.
func TestRejectedLiveLoginLogsThePollFailure(t *testing.T) {
	g := newProfileRig(t)
	now := time.Now()
	g.r.now = func() time.Time { return now }
	g.mu.Lock()
	g.fail = http.StatusUnauthorized
	g.failLive = true
	g.mu.Unlock()

	lines := captureLog(t, func() { g.r.refreshLocalOne(context.Background(), 1) })
	if len(lines) != 1 || !strings.Contains(lines[0], "usages: claude-code/local") || !strings.Contains(lines[0], "auth_missing") {
		t.Fatalf("a rejected live login logged %d lines: %q", len(lines), lines)
	}
	// Inside the window a repeat logs nothing.
	now = now.Add(time.Minute)
	lines = captureLog(t, func() { g.r.refreshLocalOne(context.Background(), 1) })
	if len(lines) != 0 {
		t.Fatalf("a repeat inside the window logged %d lines: %q", len(lines), lines)
	}
}
