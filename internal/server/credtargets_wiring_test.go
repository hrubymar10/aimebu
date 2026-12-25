package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/switcher"
	"github.com/hrubymar10/aimebu/v2/internal/usages"
	"github.com/hrubymar10/aimebu/v2/internal/usages/providers"
)

// TestReactiveRefreshRetriesARejectedPollWithTheRotatedLogin is an end-to-end
// test of the rejected-poll retry on the real server wiring: a poll the
// provider rejected during a reactive refresh (the alert pass answering a
// rejected active login through StartTokenCopies and StartUsageAlerts) retries
// once with the rotated login and ends ok. The retry here is authorised by the
// live file's rotation (the fingerprint path), not by the refresher hook — the
// hook's wiring is covered by TestServerWiringGatesTheRetryOnTheRefresher and
// TestRefreshActivityFollowsRealRuns in internal/usages, not by this test.
func TestReactiveRefreshRetriesARejectedPollWithTheRotatedLogin(t *testing.T) {
	// Far beyond the 60-minute refresh lead: the scheduler's due passes never
	// touch the profile, so the only run is the reactive refresh the priming
	// rejection starts. That keeps the ordering deterministic.
	f, m, live := startupEnv(t, 6*time.Hour)
	if err := os.WriteFile(live, []byte(startupClaudeCreds("claude-token", "claude-token", time.Now().Add(6*time.Hour))), 0o600); err != nil {
		t.Fatal(err)
	}
	migrateClaude(t, m)

	// The endpoint rejects the old login always and accepts only the rotated
	// one, so a poll can end ok only through a retry that sends the login the
	// rotation left in the live file. A second old-login request inside the
	// window (a retry that reread a stale login) is refused, not rewarded.
	var earlyToken, windowOldToken, retryToken atomic.Int32
	var inWindow atomic.Bool
	windowArrived := make(chan struct{}, 1)
	var transportErrSlot atomic.Value
	reset := time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339)
	okBody := fmt.Sprintf(`{"five_hour":{"utilization":25,"resets_at":%q}}`, reset)
	rejected401 := func() (*http.Response, error) {
		return errorResponse(http.StatusUnauthorized, `{"error":"login rejected"}`), nil
	}
	reader, err := newIsolatedUsages(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f.useUsages(reader)
	reader.SetHTTPClient(&http.Client{Transport: usageFlowTransport(func(req *http.Request) (*http.Response, error) {
		token := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
		if token == "" {
			return nil, errors.New("no login header on the usage request")
		}
		if token == "acc-r1" {
			retryToken.Add(1)
			return jsonResponse(okBody), nil
		}
		if token != "claude-token" {
			return errorResponse(http.StatusNotFound, `{"error":"not under test"}`), nil
		}
		if !inWindow.Load() {
			earlyToken.Add(1)
			return rejected401()
		}
		if windowOldToken.Add(1) != 1 {
			return rejected401()
		}
		// The window poll: hold it until the rotation has been fanned out to
		// the live file — the early commit clears the journal before the
		// fan-out, so the file, not the journal, is the proof — then answer
		// 401, so the poll retries with the login it rereads.
		select {
		case windowArrived <- struct{}{}:
		default:
		}
		deadline := time.Now().Add(30 * time.Second)
		for {
			data, err := os.ReadFile(live)
			if err == nil && strings.Contains(string(data), "acc-r1") {
				break
			}
			if time.Now().After(deadline) {
				transportErrSlot.Store(errors.New("the rotated login never reached the live credentials file"))
				return rejected401()
			}
			time.Sleep(5 * time.Millisecond)
		}
		return rejected401()
	})})

	// The priming poll runs before any server wiring exists: with no run and
	// no hook, the old login reads rejected and is stored — the incident's
	// starting state, and the state the reactive refresh answers.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	reader.ForceRefreshProvider(ctx, providers.ProviderClaudeCode)

	// The reactive refresh's CLI records the refresh journal at start (the
	// appear half of appear-then-clear), rotates once the gate is released,
	// and then stays blocked on proceed until the poll's outcome is in.
	entered := make(chan struct{}, 1)
	gate := make(chan struct{})
	mid := make(chan struct{})
	proceed := make(chan struct{})
	var journalAtRunStart atomic.Bool
	var journalErrSlot atomic.Value
	cli := &wiredReactiveCLI{gate: gate, entered: entered, mid: mid, proceed: proceed,
		mgr: m, journalSeen: &journalAtRunStart, journalErr: &journalErrSlot}

	release := func(ch chan struct{}) {
		select {
		case <-ch:
		default:
			close(ch)
		}
	}
	t.Cleanup(func() {
		release(gate)
		release(proceed)
		cancel()
		f.srv.WaitTokenCopies()
	})
	tr := f.srv.StartTokenCopies(ctx, func(tr *usages.TargetRefresher) {
		tr.SetExecutor("claude", cli)
		tr.SetPreflight(func() bool { return true }, func(context.Context) bool { return true })
		tr.SetEnabled(func() bool { return true })
	})
	if tr == nil {
		t.Fatal("StartTokenCopies did not build a refresher")
	}
	if err := f.srv.StartUsageAlerts(ctx, t.TempDir()); err != nil {
		t.Fatal(err)
	}

	// The alert pass answers the stored rejection with the reactive refresh:
	// the incident's own path, through the real wiring.
	select {
	case <-entered:
	case <-time.After(15 * time.Second):
		t.Fatalf("no reactive refresh started (journal at start seen: %v)", journalAtRunStart.Load())
	}

	// A poll inside the run's window, while the live file still carries the
	// old login.
	inWindow.Store(true)
	passed := make(chan struct{}, 1)
	go func() { reader.ForceRefreshProvider(ctx, providers.ProviderClaudeCode); close(passed) }()
	select {
	case <-windowArrived:
	case <-time.After(15 * time.Second):
		t.Fatalf("the window poll never reached the endpoint (old-login requests before the window: %d)", earlyToken.Load())
	}
	// Release the CLI: it rotates, the early commit clears the journal, the
	// fan-out rewrites the live file, the held window poll reads 401, and the
	// retry rereads the rotated login — still inside the run, because the CLI
	// stays blocked on proceed.
	release(gate)
	select {
	case <-mid:
	case <-time.After(15 * time.Second):
		t.Fatal("the CLI never rotated")
	}
	select {
	case <-passed:
	case <-time.After(30 * time.Second):
		t.Fatal("the window poll never returned")
	}
	// The request counts are read here, before the run is released: once the
	// reactive run returns rotated, the server re-polls the usage in the
	// background, which would add requests no assertion can own.
	if got := earlyToken.Load(); got != 1 {
		t.Fatalf("old-login requests before the window = %d, want exactly the one priming poll", got)
	}
	if got := windowOldToken.Load(); got != 1 {
		t.Fatalf("window old-login requests = %d, want exactly the poll (the retry must send the rotated login)", got)
	}
	if got := retryToken.Load(); got != 1 {
		t.Fatalf("rotated-login requests = %d, want exactly the one retry sending acc-r1", got)
	}
	// Only then does the run finish; the journal entry must have existed at
	// CLI start and be gone now: the fan-out the transport waited for follows
	// the early commit that clears it.
	if v := journalErrSlot.Load(); v != nil {
		t.Fatalf("reading the refresh journal at CLI start failed: %v", v)
	}
	if v := transportErrSlot.Load(); v != nil {
		t.Fatalf("waiting for the rotated login in the live file failed: %v", v)
	}
	if !journalAtRunStart.Load() {
		t.Fatal("the journal entry must exist when the CLI starts, so its clearing proves the early commit")
	}
	// The stored state is read while the runner is still blocked on proceed,
	// so only the window poll's own result is observed: once the reactive run
	// returns rotated, the server re-polls the usage in the background, which
	// would race these assertions.
	var liveStatus string
	var liveWindows int
	found := false
	snap := reader.Snapshot()
	for _, prov := range snap.Providers {
		for _, pr := range prov.Profiles {
			if prov.ProviderName == providers.ProviderClaudeCode && pr.Active {
				liveStatus, liveWindows, found = pr.Status, len(pr.Windows), true
			}
		}
	}
	if !found {
		t.Fatal("no active claude profile in the snapshot")
	}
	if liveStatus != "ok" || liveWindows == 0 {
		t.Fatalf("the live login must end ok through the retry that sent the rotated login, got status %q with %d windows", liveStatus, liveWindows)
	}
	if f.srv.providerLoginRejected(providers.ProviderClaudeCode) {
		t.Fatal("the reactive rejected state must clear once the retried poll stored the rotated login's usage")
	}
	// The real StartUsageAlerts tracker must hold no rejected-login episode:
	// the window poll's rejection sat inside a run's window and the retry
	// cleared it, so nothing was ever raised (the priming poll predates the
	// tracker's first observation, which the reactive refresh's pass makes).
	if rej := f.srv.usageAlerts.DrainRejectedLogins(); len(rej) != 0 {
		t.Fatalf("no rejected-login episode may be raised through the real wiring: %+v", rej)
	}
	// Only then does the run finish.
	release(proceed)
	// The context is cancelled before the join: WaitTokenCopies returns when
	// the token-copy goroutines have wound down after the cancellation, and
	// with a live context it would wait for a shutdown that never comes.
	cancel()
	f.srv.WaitTokenCopies()
	if n, err := countJournalEntries(m); err != nil || n != 0 {
		t.Fatalf("the journal must be cleared after the early commit, got %d entries (%v)", n, err)
	}
}

// errorResponse and jsonResponse build the http.Response a usageFlowTransport
// hands back, in the shape the provider fetch reads.
func errorResponse(status int, body string) *http.Response {
	header := http.Header{"Content-Type": []string{"application/json"}}
	return &http.Response{StatusCode: status, Status: fmt.Sprintf("%d %s", status, http.StatusText(status)), Header: header, Body: io.NopCloser(strings.NewReader(body))}
}

func jsonResponse(body string) *http.Response {
	return errorResponse(http.StatusOK, body)
}

// countJournalEntries reads the refresh state file through the switcher
// manager's root, the file the server's wiring uses. It never fails a test:
// helpers run on non-test goroutines, so errors travel to the caller.
func countJournalEntries(m *switcher.Manager) (int, error) {
	data, err := os.ReadFile(filepath.Join(m.Root(), "refresh-state.json"))
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	var state struct {
		Journal map[string]json.RawMessage `json:"journal"`
	}
	if err := json.Unmarshal(data, &state); err != nil {
		return 0, err
	}
	return len(state.Journal), nil
}

// wiredReactiveCLI stands in for `claude -p` on the reactive refresh: it
// records the refresh journal at CLI start, signals the test, rotates once the
// gate is released, and then stays blocked until proceed is released, so the
// run is still in flight while the early commit and the fan-out land and the
// retry happens.
type wiredReactiveCLI struct {
	startupCLI
	gate        chan struct{}
	entered     chan struct{}
	mid         chan struct{}
	proceed     chan struct{}
	mgr         *switcher.Manager
	journalSeen *atomic.Bool
	journalErr  *atomic.Value
}

func (c *wiredReactiveCLI) Refresh(ctx context.Context, dir, flag string) error {
	n, err := countJournalEntries(c.mgr)
	if err != nil {
		c.journalErr.Store(err)
	} else if n > 0 {
		c.journalSeen.Store(true)
	}
	select {
	case c.entered <- struct{}{}:
	default:
	}
	if c.gate != nil {
		<-c.gate
	}
	if err := c.startupCLI.Refresh(ctx, dir, flag); err != nil {
		return err
	}
	close(c.mid)
	<-c.proceed
	return nil
}
