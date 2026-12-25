package usages

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// pollRetryFixture wires a Reader's claude polls to a loopback endpoint the
// test scripts per request, with the live and stored credential files under
// the test's temp dir. Every environment variable a credential path falls back
// to points into the temp dir before the Reader is built, so no test here can
// read a real login or send one anywhere but the loopback.
type pollRetryFixture struct {
	t     *testing.T
	dir   string
	cred  string
	r     *Reader
	calls atomic.Int32
	// recent is what the Reader's refresh-activity hook reports: a refresh of
	// the tool is in flight or finished within the last minute.
	recent atomic.Bool
	// respond scripts the answer for the call number it is given.
	respond func(call int, w http.ResponseWriter)
	// during, when set for a call, runs while that request is being handled:
	// the moment a rotation committed to a credential file would land.
	during map[int]func()
}

func newPollRetryFixture(t *testing.T, respond func(call int, w http.ResponseWriter), during map[int]func()) *pollRetryFixture {
	t.Helper()
	f := &pollRetryFixture{t: t, dir: t.TempDir(), respond: respond, during: during}
	f.cred = filepath.Join(f.dir, "claude.json")
	f.writeCred(f.cred, "claude-token", "refresh-1")
	t.Setenv("HOME", f.dir)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(f.dir, "claude-config"))
	t.Setenv("CODEX_HOME", filepath.Join(f.dir, "codex-home"))
	t.Setenv("AIMEBU_CONFIG_DIR", filepath.Join(f.dir, "aimebu-config"))
	t.Setenv("AIMEBU_SENTRY_DSN", "off")
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call := int(f.calls.Add(1))
		if hook := f.during[call]; hook != nil {
			hook()
		}
		f.respond(call, w)
	}))
	t.Cleanup(endpoint.Close)
	reader, err := New(filepath.Join(f.dir, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	reader.claudePath = f.cred
	reader.claudeURL = endpoint.URL
	// No codex login exists under the temp CODEX_HOME, so the codex poll stops
	// at the missing login and sends nothing anywhere; the loopback URL is the
	// belt to that brace.
	reader.codexPath = filepath.Join(f.dir, "codex-home", "auth.json")
	reader.codexURL = endpoint.URL
	reader.refreshActivity = func(string) bool { return f.recent.Load() }
	f.r = reader
	return f
}

// writeCred replaces a credentials file with the named access and refresh
// token, the way a rotation committed to that file would.
func (f *pollRetryFixture) writeCred(path, access, refresh string) {
	f.t.Helper()
	data, err := json.Marshal(map[string]any{"claudeAiOauth": map[string]any{
		"accessToken": access, "refreshToken": refresh,
		"expiresAt": time.Now().Add(time.Hour).UnixMilli(),
	}})
	if err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		f.t.Fatal(err)
	}
}

// refreshAndObserve polls once and feeds the snapshot to an alert tracker,
// returning the rejection episodes the observation started.
func (f *pollRetryFixture) refreshAndObserve(tracker *AlertTracker) []RejectedLogin {
	f.t.Helper()
	f.r.Refresh(context.Background())
	return f.observe(tracker)
}

func (f *pollRetryFixture) observe(tracker *AlertTracker) []RejectedLogin {
	f.t.Helper()
	snap := f.r.Snapshot()
	snap.Providers[0].Enabled = false // codex has no login under test; only claude is under observation
	snap.Settings.AlertWarningRemaining, snap.Settings.AlertCriticalRemaining = 20, 10
	if _, err := tracker.Observe(snap); err != nil {
		f.t.Fatal(err)
	}
	return tracker.DrainRejectedLogins()
}

// liveClaude is the live claude row of the fixture's last snapshot.
func (f *pollRetryFixture) liveClaude() Profile {
	f.t.Helper()
	return f.r.Snapshot().Providers[1].Profiles[0]
}

// storedSpare adds one stored (inactive) claude profile with its own credential
// copy and returns the copy's path. With it, a Refresh polls the live login
// first (call 1) and the stored profile second (call 2).
func (f *pollRetryFixture) storedSpare() string {
	f.t.Helper()
	stored := filepath.Join(f.dir, "stored.json")
	f.writeCred(stored, "stored-token", "stored-refresh-1")
	f.r.SetProfiles(func() ([]StoredProfile, error) {
		return []StoredProfile{{Tool: "claude", Name: "spare", Active: false, HasCredentials: true, CredPath: stored, Email: "spare@example.com"}}, nil
	}, nil)
	return stored
}

func claudeOK(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"five_hour": map[string]any{
		"utilization": 25, "resets_at": time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339)}})
}

func claudeReject(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = w.Write([]byte(`{"error":"login rejected"}`))
}

func newTracker(t *testing.T) *AlertTracker {
	t.Helper()
	tracker, err := NewAlertTracker(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return tracker
}

// The refresh-activity window the rejected-poll retry is gated on, driven
// through a real refresher rather than seeded state: a run is active while it
// runs — including after its early commit, which clears the journal while the
// CLI still runs — and stays active for the window after it finishes, on every
// outcome.
func TestRefreshActivityFollowsRealRuns(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	t.Run("in flight across an early commit", func(t *testing.T) {
		mid := make(chan struct{})
		proceed := make(chan struct{})
		// The journal entry is written before the executor starts, so the runner
		// records that it was present when the CLI began; the test asserts it
		// after the clear, proving the entry appeared and was cleared by the
		// early commit while the CLI still ran.
		var journalAtRunStart atomic.Bool
		var h *refreshHarness
		runner := &scriptedRunner{fn: func(call int, dir string) (refreshRunResult, error) {
			journalAtRunStart.Store(len(h.r.stateStore().journal()) > 0)
			// The CLI rotates at once and then keeps running: the watcher's early
			// commit lands (and clears the journal) while the run is still going.
			if err := os.WriteFile(filepath.Join(dir, ".credentials.json"), []byte(claudeFull("new-a", "new-refresh", now.Add(8*time.Hour))), 0o600); err != nil {
				t.Error(err)
			}
			close(mid)
			<-proceed
			return refreshRunResult{Started: true}, nil
		}}
		h = &refreshHarness{t: t, root: t.TempDir(), clock: &fakeClock{now: now}, runner: runner, fan: &recordingFanOut{}, profiles: map[string][]StoredProfile{}}
		h.fanOut = h.fan
		h.newRefresher()
		h.addProfile("claude", "main", true, claudeFull("old-a", "spent-refresh", now.Add(-time.Hour)))
		passed := make(chan error, 1)
		go func() { passed <- h.r.RefreshDue(context.Background()) }()
		<-mid
		// The early commit has landed: the journal is gone while the CLI still
		// runs — exactly the window the persisted state cannot describe. Wait
		// for the clear itself (the runner recorded that the entry existed at
		// CLI start), not a single length check that could race the write.
		deadline := time.Now().Add(30 * time.Second)
		for len(h.r.stateStore().journal()) != 0 {
			if time.Now().After(deadline) {
				t.Fatal("the run never reached its early commit")
			}
			time.Sleep(5 * time.Millisecond)
		}
		if !journalAtRunStart.Load() {
			t.Fatal("the journal entry must exist when the CLI starts, so its clearing proves the early commit")
		}
		if !h.r.RefreshActivity("claude") {
			t.Fatal("a run in flight after its early commit must read as activity")
		}
		if h.r.RefreshActivity("codex") {
			t.Fatal("another tool's run must not read as this tool's activity")
		}
		close(proceed)
		// The runner rotated, so the pass succeeds.
		if err := <-passed; err != nil {
			t.Fatalf("the refresh pass failed: %v", err)
		}
	})
	t.Run("finished within the window on a success", func(t *testing.T) {
		runner := &scriptedRunner{fn: func(call int, dir string) (refreshRunResult, error) {
			if err := os.WriteFile(filepath.Join(dir, ".credentials.json"), []byte(claudeFull("new-a", "new-refresh", now.Add(8*time.Hour))), 0o600); err != nil {
				t.Error(err)
			}
			return refreshRunResult{Started: true}, nil
		}}
		h := &refreshHarness{t: t, root: t.TempDir(), clock: &fakeClock{now: now}, runner: runner, fan: &recordingFanOut{}, profiles: map[string][]StoredProfile{}}
		h.fanOut = h.fan
		h.newRefresher()
		h.addProfile("claude", "main", true, claudeFull("old-a", "spent-refresh", now.Add(-time.Hour)))
		if err := h.r.RefreshDue(context.Background()); err != nil {
			t.Fatalf("the refresh pass failed: %v", err)
		}
		if !h.r.RefreshActivity("claude") {
			t.Fatal("a run that just finished successfully must read as activity")
		}
		h.clock.now = now.Add(refreshRecentWindow - time.Second)
		if !h.r.RefreshActivity("claude") {
			t.Fatal("a successful run finished inside the window must read as activity")
		}
		h.clock.now = now.Add(refreshRecentWindow + time.Second)
		if h.r.RefreshActivity("claude") {
			t.Fatal("a successful run finished outside the window must not read as activity")
		}
	})
	t.Run("finished within the window on a failure", func(t *testing.T) {
		runner := &scriptedRunner{fn: func(int, string) (refreshRunResult, error) {
			return refreshRunResult{Started: false}, errors.New("docker: daemon error")
		}}
		h := &refreshHarness{t: t, root: t.TempDir(), clock: &fakeClock{now: now}, runner: runner, fan: &recordingFanOut{}, profiles: map[string][]StoredProfile{}}
		h.fanOut = h.fan
		h.newRefresher()
		h.addProfile("claude", "main", true, claudeFull("old-a", "spent-refresh", now.Add(-time.Hour)))
		_ = h.r.RefreshDue(context.Background())
		if !h.r.RefreshActivity("claude") {
			t.Fatal("a run that just failed must read as activity too")
		}
	})
	t.Run("idle before any run", func(t *testing.T) {
		h := &refreshHarness{t: t, root: t.TempDir(), clock: &fakeClock{now: now}, runner: &scriptedRunner{fn: func(int, string) (refreshRunResult, error) { return refreshRunResult{}, nil }}, fan: &recordingFanOut{}, profiles: map[string][]StoredProfile{}}
		h.newRefresher()
		if h.r.RefreshActivity("claude") {
			t.Fatal("an idle refresher must not read as activity")
		}
	})
}

// The rejected-poll retry gated on a real refresher's activity hook, at unit
// level: the fan-out here is a recording fan, so the Reader's credential
// fingerprint never changes and the hook is the only thing that can allow the
// retry. The poll starts only after the run's early commit has cleared the
// journal, so the hook must answer from the run tracking, not the persisted
// state — the moment a run is in flight past its early commit is exactly what
// the parent's persisted toolActivity state cannot describe (the test is red
// there). The hook's wiring into the server is exercised end to end by
// TestReactiveRefreshRetriesARejectedPollWithTheRotatedLogin in internal/server.
func TestServerWiringGatesTheRetryOnTheRefresher(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	mid := make(chan struct{})
	proceed := make(chan struct{})
	cleared := make(chan struct{})
	// The journal entry is written before the executor starts, so the runner
	// records that it was present when the CLI began; the test asserts it
	// after the clear, proving the entry appeared and was cleared by the
	// early commit while the CLI still ran.
	var journalAtRunStart atomic.Bool
	var h *refreshHarness
	runner := &scriptedRunner{fn: func(call int, dir string) (refreshRunResult, error) {
		journalAtRunStart.Store(len(h.r.stateStore().journal()) > 0)
		// The CLI rotates at once and then keeps running: the watcher's early
		// commit lands (and clears the journal) while the run is still going.
		if err := os.WriteFile(filepath.Join(dir, ".credentials.json"), []byte(claudeFull("new-a", "new-refresh", now.Add(8*time.Hour))), 0o600); err != nil {
			t.Error(err)
		}
		close(mid)
		<-proceed
		return refreshRunResult{Started: true}, nil
	}}
	h = &refreshHarness{t: t, root: t.TempDir(), clock: &fakeClock{now: now}, runner: runner, fan: &recordingFanOut{}, profiles: map[string][]StoredProfile{}}
	h.fanOut = h.fan
	h.newRefresher()
	h.addProfile("claude", "main", true, claudeFull("old-a", "spent-refresh", now.Add(-time.Hour)))
	var f *pollRetryFixture
	f = newPollRetryFixture(t, func(call int, w http.ResponseWriter) {
		if call == 1 {
			claudeReject(w)
			return
		}
		claudeOK(w)
	}, nil)
	// Wire the Reader to the refresher the way the server does. The hand-set
	// hook is the point of this unit test: with the recording fan the hook is
	// the only thing that can allow the retry, so the test isolates the hook
	// itself; the real wiring is the server test's subject.
	f.r.SetRefreshActivity(h.r.RefreshActivity)
	passed := make(chan error, 1)
	go func() { passed <- h.r.RefreshDue(context.Background()) }()
	rejected := make(chan []RejectedLogin, 1)
	go func() {
		<-cleared // the poll starts only after the early commit has cleared the journal
		rejected <- f.refreshAndObserve(newTracker(t))
	}()
	// Wait for the CLI first: the journal is written before the executor
	// starts, so once the CLI is running the entry must be visible. Waiting
	// for the clear alone would end early when the main goroutine outruns the
	// pass and sees the empty journal from before the run.
	deadline := time.Now().Add(30 * time.Second)
	for !journalAtRunStart.Load() {
		if time.Now().After(deadline) {
			t.Fatal("the run never started: no journal entry was seen when the CLI began")
		}
		time.Sleep(5 * time.Millisecond)
	}
	// Then the entry appears (recorded above) and the early commit clears it
	// while the CLI still runs, so the hook must answer from the run tracking,
	// not the persisted state.
	for len(h.r.stateStore().journal()) != 0 {
		if time.Now().After(deadline) {
			t.Fatal("the run never reached its early commit")
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(cleared)
	// The poll's own result arrives while the runner is still blocked on
	// proceed: the retry was gated on an in-flight run, not a finished one.
	if got := <-rejected; len(got) != 0 {
		t.Fatalf("a rejection inside a real run's window must not alert: %+v", got)
	}
	if got := f.calls.Load(); got != 2 {
		t.Fatalf("requests = %d, want poll plus exactly one retry", got)
	}
	// Only then does the run finish.
	close(proceed)
	if err := <-passed; err != nil {
		t.Fatalf("the refresh pass failed: %v", err)
	}
}

// A poll the provider rejected while a refresh was replacing its login must not
// ring the bell: the rotation commits to the live file while the request runs,
// the credential hash the retry reads differs from the one the poll sent, and
// the retry with that login reads ok. Exactly one retry — and the snapshot the
// retry brought back is the one the row keeps.
func TestPollRejectedInsideARotationRetriesOnceAndDoesNotAlert(t *testing.T) {
	var f *pollRetryFixture
	f = newPollRetryFixture(t, func(call int, w http.ResponseWriter) {
		if call == 1 {
			claudeReject(w)
			return
		}
		claudeOK(w)
	}, map[int]func(){1: func() { f.writeCred(f.cred, "claude-token-2", "refresh-2") }})
	rejected := f.refreshAndObserve(newTracker(t))
	if len(rejected) != 0 {
		t.Fatalf("a rejection inside the rotation window must not alert: %+v", rejected)
	}
	if got := f.calls.Load(); got != 2 {
		t.Fatalf("requests = %d, want poll plus exactly one retry", got)
	}
	p := f.liveClaude()
	if len(p.Windows) == 0 {
		t.Fatalf("the retried poll's usage must be stored, got status %q with no windows", p.Status)
	}
}

// A rejection that clears on the immediate retry — a refresh of the tool is in
// flight or just finished, the hash has not changed yet — raises nothing either.
func TestPollRejectedWithARefreshRecentRetriesOnceAndDoesNotAlert(t *testing.T) {
	f := newPollRetryFixture(t, func(call int, w http.ResponseWriter) {
		if call == 1 {
			claudeReject(w)
			return
		}
		claudeOK(w)
	}, nil)
	f.recent.Store(true)
	rejected := f.refreshAndObserve(newTracker(t))
	if len(rejected) != 0 {
		t.Fatalf("a rejection the retry clears must not alert: %+v", rejected)
	}
	if got := f.calls.Load(); got != 2 {
		t.Fatalf("requests = %d, want poll plus exactly one retry", got)
	}
}

// A rejection with no refresh of the tool in flight or recent, and no hash
// change under the poll, is not retried at all: the poll alerts once on its
// single request, and further polls add nothing to the episode.
func TestPollRejectedWithoutARefreshAlertsOnceWithoutARetry(t *testing.T) {
	f := newPollRetryFixture(t, func(_ int, w http.ResponseWriter) {
		claudeReject(w)
	}, nil)
	tracker := newTracker(t)
	rejected := f.refreshAndObserve(tracker)
	if got := f.calls.Load(); got != 1 {
		t.Fatalf("requests = %d, want a single poll with no refresh to blame", got)
	}
	if len(rejected) != 1 {
		t.Fatalf("rejections = %d, want exactly one episode", len(rejected))
	}
	if rejected[0].Profile != "local" {
		t.Fatalf("the alert must name the polled profile: %+v", rejected[0])
	}
	rejected = f.refreshAndObserve(tracker)
	if got := f.calls.Load(); got != 2 {
		t.Fatalf("requests = %d, want one request per poll", got)
	}
	if len(rejected) != 0 {
		t.Fatalf("the open episode must not ring again: %+v", rejected)
	}
}

// A poll rejected twice inside the window — the file changed under the first
// request and the current login is rejected too — alerts once, naming the
// token the retry sent: the current one, not the one already replaced.
func TestPollRejectedTwiceInsideTheWindowAlertsNamingTheCurrentToken(t *testing.T) {
	var f *pollRetryFixture
	f = newPollRetryFixture(t, func(_ int, w http.ResponseWriter) {
		claudeReject(w)
	}, map[int]func(){1: func() { f.writeCred(f.cred, "claude-token-2", "refresh-2") }})
	rejected := f.refreshAndObserve(newTracker(t))
	if got := f.calls.Load(); got != 2 {
		t.Fatalf("requests = %d, want poll plus exactly one retry", got)
	}
	if len(rejected) != 1 {
		t.Fatalf("rejections = %d, want exactly one episode after the retry confirmed the rejection", len(rejected))
	}
	if want := tokenTail("claude-token-2"); rejected[0].TokenTail != want {
		t.Fatalf("the alert must name the current token's tail %q, got %q", want, rejected[0].TokenTail)
	}
}

// A stored profile polled inside its own rotation window gets the same retry:
// the commit lands on its copy while the request runs, the retry reads ok, and
// no bell event is raised.
func TestStoredPollRejectedInsideARotationRetriesOnceAndDoesNotAlert(t *testing.T) {
	f := newPollRetryFixture(t, func(call int, w http.ResponseWriter) {
		if call == 2 {
			// Call 1 is the live poll (its login is healthy and stays so);
			// call 2 is the stored profile's poll, rejected.
			claudeReject(w)
			return
		}
		claudeOK(w)
	}, nil)
	stored := f.storedSpare()
	// The stored poll's rotation lands on the stored copy while its request
	// runs; the retry reads the rotated copy and succeeds (call 3).
	f.during = map[int]func(){2: func() { f.writeCred(stored, "stored-token-2", "stored-refresh-2") }}
	rejected := f.refreshAndObserve(newTracker(t))
	if len(rejected) != 0 {
		t.Fatalf("a stored profile's rejection inside the rotation window must not alert: %+v", rejected)
	}
	if got := f.calls.Load(); got != 3 {
		t.Fatalf("requests = %d, want live poll, stored poll and its one retry", got)
	}
}

// A stored profile's rejection with no change to its copy and no refresh of the
// tool in flight or recent is not retried: the poll alerts once on its single
// request.
func TestStoredPollRejectedWithoutAChangeAlertsOnceWithoutARetry(t *testing.T) {
	f := newPollRetryFixture(t, func(call int, w http.ResponseWriter) {
		if call == 1 {
			claudeOK(w)
			return
		}
		claudeReject(w)
	}, nil)
	f.storedSpare()
	rejected := f.refreshAndObserve(newTracker(t))
	if got := f.calls.Load(); got != 2 {
		t.Fatalf("requests = %d, want live poll and stored poll with no retry", got)
	}
	if len(rejected) != 1 {
		t.Fatalf("rejections = %d, want exactly one episode for the stored profile", len(rejected))
	}
	if rejected[0].Profile != "spare" {
		t.Fatalf("the alert must name the stored profile: %+v", rejected[0])
	}
}
