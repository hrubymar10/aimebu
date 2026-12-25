package usages

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/goccy/go-json"
)

// signalFanOut is a TargetFanOut that records every call like recordingFanOut
// and marks the moment its first call happens, so a test can prove the live
// target was rewritten while the refresh CLI was still running.
type signalFanOut struct {
	rec    *recordingFanOut
	once   sync.Once
	called chan struct{}
}

func newSignalFanOut() *signalFanOut {
	return &signalFanOut{rec: &recordingFanOut{}, called: make(chan struct{})}
}

func (f *signalFanOut) FanOut(tool, profile string, full []byte) error {
	f.once.Do(func() { close(f.called) })
	return f.rec.FanOut(tool, profile, full)
}

func (f *signalFanOut) snapshot() []fanOutCall { return f.rec.snapshot() }

// The CLI rewrites its throwaway credential copy as soon as it rotates the login
// and keeps doing its `-p` work for a while after. The moment the copy holds a
// newer login, the rotated credentials are committed to the store and fanned out
// to the live target, before the executor returns: the store is committed first,
// the target second, both while the CLI is still running.
func TestTokenRefresherCommitsAndFansOutWhileTheCLIIsStillRunning(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	proceed := make(chan struct{})
	runner := &scriptedRunner{fn: func(call int, dir string) (refreshRunResult, error) {
		if err := os.WriteFile(filepath.Join(dir, ".credentials.json"), []byte(claudeFull("new-access", "new-refresh", now.Add(8*time.Hour))), 0o600); err != nil {
			t.Error(err)
		}
		<-proceed
		return refreshRunResult{Started: true}, nil
	}}
	h := &refreshHarness{t: t, root: t.TempDir(), clock: &fakeClock{now: now}, runner: runner, fan: &recordingFanOut{}, profiles: map[string][]StoredProfile{}}
	sig := newSignalFanOut()
	h.fanOut = sig
	h.newRefresher()
	p := h.addProfile("claude", "main", true, claudeFull("old-a", "refresh-a", now.Add(time.Minute)))

	passed := make(chan error, 1)
	go func() { passed <- h.r.RefreshDue(context.Background()) }()

	select {
	case <-sig.called:
	case <-time.After(30 * time.Second):
		t.Fatal("the live target was not rewritten while the CLI was still running")
	}
	if !strings.Contains(h.stored(p), "new-refresh") {
		t.Fatalf("the store was not committed before the target: %s", h.stored(p))
	}
	select {
	case <-passed:
		t.Fatal("the refresh pass ended while the CLI was still running")
	default:
	}
	close(proceed)
	if err := <-passed; err != nil {
		t.Fatalf("the refresh pass failed: %v", err)
	}
	if files := h.rescueFiles("claude", "main"); len(files) != 0 {
		t.Fatalf("rescue file left behind after the commit: %v", files)
	}
	if len(h.r.stateStore().journal()) != 0 {
		t.Fatal("journal not cleared after the success")
	}
	if got := sig.snapshot(); len(got) != 1 || !strings.Contains(string(got[0].full), "new-refresh") {
		t.Fatalf("fan-out calls = %+v", got)
	}
	if kinds := h.stateAlertKinds(); len(kinds) != 0 {
		t.Fatalf("alerts = %v", kinds)
	}
}

// A CLI that rotates twice in one run leaves the store on the first rotation
// after the early commit; the second one is committed the same way, from the
// login the holders were moved to, so the store ends on the newest pair.
func TestTokenRefresherEarlyCommitFollowsASecondRotation(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	mid := make(chan struct{})
	release := make(chan struct{})
	runner := &scriptedRunner{fn: func(call int, dir string) (refreshRunResult, error) {
		if err := os.WriteFile(filepath.Join(dir, ".credentials.json"), []byte(claudeFull("mid-access", "mid-refresh", now.Add(4*time.Hour))), 0o600); err != nil {
			t.Error(err)
		}
		close(mid)
		<-release
		if err := os.WriteFile(filepath.Join(dir, ".credentials.json"), []byte(claudeFull("new-access", "new-refresh", now.Add(8*time.Hour))), 0o600); err != nil {
			t.Error(err)
		}
		return refreshRunResult{Started: true}, nil
	}}
	h := &refreshHarness{t: t, root: t.TempDir(), clock: &fakeClock{now: now}, runner: runner, fan: &recordingFanOut{}, profiles: map[string][]StoredProfile{}}
	sig := newSignalFanOut()
	h.fanOut = sig
	h.newRefresher()
	p := h.addProfile("claude", "main", true, claudeFull("old-a", "refresh-a", now.Add(time.Minute)))

	passed := make(chan error, 1)
	go func() { passed <- h.r.RefreshDue(context.Background()) }()
	<-mid
	deadline := time.Now().Add(30 * time.Second)
	for !strings.Contains(h.stored(p), "mid-refresh") {
		if time.Now().After(deadline) {
			t.Fatal("the first rotation was not committed while the CLI was still running")
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(release)
	if err := <-passed; err != nil {
		t.Fatalf("the refresh pass failed: %v", err)
	}
	if !strings.Contains(h.stored(p), "new-refresh") {
		t.Fatalf("the second rotation was not committed: %s", h.stored(p))
	}
	if files := h.rescueFiles("claude", "main"); len(files) != 0 {
		t.Fatalf("rescue file left behind: %v", files)
	}
	if len(h.r.stateStore().journal()) != 0 {
		t.Fatal("journal not cleared")
	}
	calls := sig.snapshot()
	if len(calls) == 0 || !strings.Contains(string(calls[len(calls)-1].full), "new-refresh") {
		t.Fatalf("the live target did not end on the newest rotation: %+v", calls)
	}
}

// The server dies between an early commit and the CLI's exit, with the journal
// still naming the spent token: the store already holds the rotated pair, and
// the recovery pass must keep it, drop the journal and never put the spent login
// back. (A successful early commit clears the journal and the rescue file
// itself; this test crafts the journal a crash in the commit's compare-and-swap
// window leaves, which is what recovery has to be proven against.)
func TestTokenRefresherEarlyCommitSurvivesACrashBeforeTheCLIExit(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	runner := &scriptedRunner{fn: func(int, string) (refreshRunResult, error) { return refreshRunResult{Started: true}, nil }}
	h := newRefreshHarness(t, runner)
	p := h.addProfile("claude", "main", true, claudeFull("new-access", "new-refresh", now.Add(8*time.Hour)))
	// The early commit already moved the profile to the rotated pair; the rescue
	// file and the journal are what a crash inside the commit window leaves behind
	// (a commit that ran to the end clears both itself).
	rescue := filepath.Join(h.root, "backups", "claude", RotatedRescueName("main", now))
	if err := os.MkdirAll(filepath.Dir(rescue), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rescue, []byte(claudeFull("new-access", "new-refresh", now.Add(8*time.Hour))), 0o600); err != nil {
		t.Fatal(err)
	}
	journalKeyed(h, "claude", "main", journalRotated, "refresh-a", rescue, "")

	r2 := h.newRefresher() // the restarted server
	r2.recover(context.Background())
	if !strings.Contains(h.stored(p), "new-refresh") || strings.Contains(h.stored(p), "refresh-a") {
		t.Fatalf("the recovery put the spent login back: %s", h.stored(p))
	}
	if len(r2.stateStore().journal()) != 0 {
		t.Fatal("journal not cleared")
	}
	if got := h.fan.snapshot(); len(got) != 0 {
		t.Fatalf("a recovery with nothing to repeat must not touch the targets: %+v", got)
	}
	if runner.callCount() != 0 {
		t.Fatal("recovery must never run the CLI")
	}
}

// ── round 2: the journal and the holders across the rotations of one run ────

// A rotation whose commit fails after an EARLIER one succeeded, and the run then exits on it: the settle commit must retry the failed
// rotation — not report success while a holder still stands on the earlier one with its refresh token spent.
func TestTokenRefresherSettleFinalRetriesAFailedRotationAfterASucceededOne(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	mid := make(chan struct{})
	proceed := make(chan struct{})
	finalWritten := make(chan struct{})
	finalRead := make(chan struct{})
	runner := &scriptedRunner{fn: func(call int, dir string) (refreshRunResult, error) {
		if err := os.WriteFile(filepath.Join(dir, ".credentials.json"), []byte(claudeFull("mid-access", "mid-refresh", now.Add(4*time.Hour))), 0o600); err != nil {
			t.Error(err)
		}
		close(mid)
		<-proceed
		if err := os.WriteFile(filepath.Join(dir, ".credentials.json"), []byte(claudeFull("new-access", "new-refresh", now.Add(8*time.Hour))), 0o600); err != nil {
			t.Error(err)
		}
		close(finalWritten)
		<-finalRead
		return refreshRunResult{Started: true}, nil
	}}
	h := &refreshHarness{t: t, root: t.TempDir(), clock: &fakeClock{now: now}, runner: runner, fan: &recordingFanOut{}, profiles: map[string][]StoredProfile{}}
	h.fanOut = newSignalFanOut()
	var locks atomic.Int64
	// Call 1 is the watcher's commit of the mid rotation (lands); call 2 is its
	// commit of the final rotation (fails, the case under test); call 3 is the
	// settle retry of it.
	h.withLock = func(fn func() error) error {
		if n := locks.Add(1); n == 2 {
			return errors.New("the account lock failed")
		}
		return fn()
	}
	h.newRefresher()
	main := h.addProfile("claude", "main", true, claudeFull("old-a", "spent-refresh", now.Add(time.Minute)))

	passed := make(chan error, 1)
	go func() { passed <- h.r.RefreshDue(context.Background()) }()
	<-mid
	deadline := time.Now().Add(30 * time.Second)
	for !strings.Contains(h.stored(main), "mid-refresh") {
		if time.Now().After(deadline) {
			t.Fatal("the first commit never reached the holder")
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(proceed)
	<-finalWritten
	deadline = time.Now().Add(30 * time.Second)
	for !journalNamesRotation(t, h, tokenHash("claude", "new-refresh")) {
		if time.Now().After(deadline) {
			t.Fatal("the watcher never attempted the second rotation's commit")
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(finalRead)
	if err := <-passed; err != nil {
		t.Fatalf("the refresh pass failed: %v", err)
	}
	if got := h.stored(main); !strings.Contains(got, "new-refresh") || strings.Contains(got, "spent-refresh") || strings.Contains(got, "mid-refresh") {
		t.Fatalf("the holder must end on the newest rotation, on %q", got)
	}
	if len(h.r.stateStore().journal()) != 0 {
		t.Fatal("journal not cleared")
	}
}

// The watcher must not commit a throwaway copy that carries no newer login:
// before the CLI rotates, the copy is the run's start with the access token's
// expiry forced stale (the run's own preparation), and committing that would
// rewrite the holder with a worse login. The first poll is gated on the run's
// start, the later ones on the newest tried rotation.
func TestSpendWatcherDoesNotCommitATempCopyThatIsNotAdvanced(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	runner := &scriptedRunner{fn: func(int, string) (refreshRunResult, error) { return refreshRunResult{Started: true}, nil }}
	h := newRefreshHarness(t, runner)
	p := h.addProfile("codex", "work", true, codexFull(now.Add(time.Hour), "old", "refresh-old", now.Add(-time.Hour)))
	before := h.stored(p)
	w := newSpendWatcher(h.r, p, []byte(codexFull(now.Add(time.Hour), "old", "refresh-old", now.Add(-time.Hour))),
		tokenHash("codex", "refresh-old"), h.r.account("codex", tokenHash("codex", "refresh-old")), now, "", nil)
	// The temp copy as the run's preparation leaves it: same refresh token, expiry forced further back.
	dir := t.TempDir()
	tmp := filepath.Join(dir, "auth.json")
	if err := os.WriteFile(tmp, []byte(codexFull(now.Add(-time.Hour), "old", "refresh-old", now.Add(-2*time.Hour))), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.watch(ctx, tmp); close(done) }()
	time.Sleep(2*spendWatchPoll + 100*time.Millisecond) // two polls must find nothing to commit
	cancel()
	<-done
	if h.stored(p) != before {
		t.Fatal("the watcher committed the run's own expired prep copy over the holder")
	}
	if len(h.r.stateStore().journal()) != 0 {
		t.Fatalf("the watcher journaled a commit of the prep copy: %v", h.r.stateStore().journal())
	}
}

// A second rotation whose commit ALSO fails on one holder (the other lands), and the run then exits on that same rotation: the settle
// commit must retry it against every rotation the run has observed — the journal and the holder search keep naming the failed attempt's
// rotation — so the holder an intermediate rotation caught up is not stranded on it with no recovery record.
func TestTokenRefresherSecondRotationSurvivesASecondFailedCommit(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	mid := make(chan struct{})
	proceed := make(chan struct{})
	finalWritten := make(chan struct{})
	finalRead := make(chan struct{})
	runner := &scriptedRunner{fn: func(call int, dir string) (refreshRunResult, error) {
		if err := os.WriteFile(filepath.Join(dir, ".credentials.json"), []byte(claudeFull("mid-access", "mid-refresh", now.Add(4*time.Hour))), 0o600); err != nil {
			t.Error(err)
		}
		close(mid)
		<-proceed
		if err := os.WriteFile(filepath.Join(dir, ".credentials.json"), []byte(claudeFull("new-access", "new-refresh", now.Add(8*time.Hour))), 0o600); err != nil {
			t.Error(err)
		}
		close(finalWritten)
		<-finalRead
		return refreshRunResult{Started: true}, nil
	}}
	h := &refreshHarness{t: t, root: t.TempDir(), clock: &fakeClock{now: now}, runner: runner, fan: &recordingFanOut{}, profiles: map[string][]StoredProfile{}}
	h.fanOut = newSignalFanOut()
	var locks atomic.Int64
	// Call 1 is main's early commit (fails); call 2 is backup's early commit
	// (lands, backup moves to the mid rotation); call 3 is main's commit of the
	// second rotation (lands); call 4 is backup's commit of it (fails, the case
	// under test); the settle retry is call 5.
	h.withLock = func(fn func() error) error {
		switch n := locks.Add(1); n {
		case 1, 4:
			return errors.New("the account lock failed")
		default:
			return fn()
		}
	}
	h.newRefresher()
	main := h.addProfile("claude", "main", true, claudeFull("old-a", "spent-refresh", now.Add(time.Minute)))
	backup := h.addProfile("claude", "backup", false, claudeFull("old-b", "spent-refresh", now.Add(2*time.Minute)))

	passed := make(chan error, 1)
	go func() { passed <- h.r.RefreshDue(context.Background()) }()
	<-mid
	// The first commit ran: the holder the lock failure spared already carries the mid rotation.
	deadline := time.Now().Add(30 * time.Second)
	for !strings.Contains(h.stored(backup), "mid-refresh") {
		if time.Now().After(deadline) {
			t.Fatal("the first commit never reached the second holder")
		}
		time.Sleep(5 * time.Millisecond)
	}
	// The CLI's second rotation lands while the run is still going, and the run
	// waits until the watcher has committed it as far as it can — one holder
	// moved, one failed — so the settle path below meets the exact state under test.
	close(proceed)
	<-finalWritten
	finalHash := tokenHash("claude", "new-refresh")
	deadline = time.Now().Add(30 * time.Second)
	for !journalNamesRotation(t, h, finalHash) {
		if time.Now().After(deadline) {
			t.Fatal("the watcher never attempted the second rotation's commit")
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(finalRead)
	if err := <-passed; err != nil {
		t.Fatalf("the refresh pass failed: %v", err)
	}
	for _, p := range []StoredProfile{main, backup} {
		if got := h.stored(p); !strings.Contains(got, "new-refresh") || strings.Contains(got, "spent-refresh") || strings.Contains(got, "mid-refresh") {
			t.Fatalf("%s must end on the newest rotation, on %q", p.Name, got)
		}
	}
	if len(h.r.stateStore().journal()) != 0 {
		t.Fatal("journal not cleared")
	}
	// The compare-and-swap's own rescue copy from the failed attempt stays by
	// design (a lock failure keeps one); only the journal's rescue is cleared on
	// success, so no rescue assertion is made here.
}

// journalNamesRotation says whether the run's journal entry names the given
// rotation hash beside the spent token — the mark a commit of that rotation
// writes before its compare-and-swap runs.
func journalNamesRotation(t *testing.T, h *refreshHarness, hash string) bool {
	t.Helper()
	for _, e := range h.r.stateStore().journal() {
		if e.Tool == "claude" && e.Name == "main" {
			for _, seen := range e.AlsoSpent {
				if seen == hash {
					return true
				}
			}
		}
	}
	return false
}

// A CLI that rotates twice in one run whose FIRST commit failed on one holder: the second rotation must advance every holder, whichever
// earlier token it still carries, and the run must succeed with no holder left on the spent (revoked) token.
func TestTokenRefresherSecondRotationAdvancesEveryHolderAfterAFailedEarlyCommit(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	mid := make(chan struct{})
	proceed := make(chan struct{})
	runner := &scriptedRunner{fn: func(call int, dir string) (refreshRunResult, error) {
		if err := os.WriteFile(filepath.Join(dir, ".credentials.json"), []byte(claudeFull("mid-access", "mid-refresh", now.Add(4*time.Hour))), 0o600); err != nil {
			t.Error(err)
		}
		close(mid)
		<-proceed
		if err := os.WriteFile(filepath.Join(dir, ".credentials.json"), []byte(claudeFull("new-access", "new-refresh", now.Add(8*time.Hour))), 0o600); err != nil {
			t.Error(err)
		}
		return refreshRunResult{Started: true}, nil
	}}
	h := &refreshHarness{t: t, root: t.TempDir(), clock: &fakeClock{now: now}, runner: runner, fan: &recordingFanOut{}, profiles: map[string][]StoredProfile{}}
	h.fanOut = newSignalFanOut()
	var locks atomic.Int64
	h.withLock = func(fn func() error) error {
		if locks.Add(1) == 1 {
			return errors.New("the account lock failed")
		}
		return fn()
	}
	h.newRefresher()
	main := h.addProfile("claude", "main", true, claudeFull("old-a", "spent-refresh", now.Add(time.Minute)))
	backup := h.addProfile("claude", "backup", false, claudeFull("old-b", "spent-refresh", now.Add(2*time.Minute)))

	passed := make(chan error, 1)
	go func() { passed <- h.r.RefreshDue(context.Background()) }()
	<-mid
	// The first commit ran: the holder the lock failure spared already carries the mid rotation.
	deadline := time.Now().Add(30 * time.Second)
	for !strings.Contains(h.stored(backup), "mid-refresh") {
		if time.Now().After(deadline) {
			t.Fatal("the first commit never reached the second holder")
		}
		time.Sleep(5 * time.Millisecond)
	}
	// The CLI's second rotation lands while the run is still going; the watcher commits it or the final commit after the run does.
	close(proceed)
	if err := <-passed; err != nil {
		t.Fatalf("the refresh pass failed: %v", err)
	}
	for _, p := range []StoredProfile{main, backup} {
		if got := h.stored(p); !strings.Contains(got, "new-refresh") || strings.Contains(got, "spent-refresh") || strings.Contains(got, "mid-refresh") {
			t.Fatalf("%s must end on the newest rotation, on %q", p.Name, got)
		}
	}
}

// After a failed early commit, the run's final commit must still succeed: it commits the final rotation from the spent token and then
// advances whatever holder the failed attempt moved to the intermediate one, without a commit_aborted and without a stray rescue file.
func TestSpendWatcherSettleFinalAfterAFailedEarlyCommit(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	runner := &scriptedRunner{fn: func(int, string) (refreshRunResult, error) { return refreshRunResult{Started: true}, nil }}
	h := newRefreshHarness(t, runner)
	p := h.addProfile("claude", "main", true, claudeFull("old-a", "spent-refresh", now.Add(time.Minute)))
	w := newSpendWatcher(h.r, p, []byte(claudeFull("old-a", "spent-refresh", now.Add(time.Minute))),
		tokenHash("claude", "spent-refresh"), h.r.account("claude", tokenHash("claude", "spent-refresh")), now, "", nil)
	w.mu.Lock()
	w.tried = []byte(claudeFull("mid-access", "mid-refresh", now.Add(4*time.Hour))) // the failed early commit's rotation
	w.mu.Unlock()
	final := []byte(claudeFull("new-access", "new-refresh", now.Add(8*time.Hour)))
	if err := w.settleFinal(final); err != nil {
		t.Fatalf("the final commit must succeed after a failed early commit: %v", err)
	}
	if got := h.stored(p); !strings.Contains(got, "new-refresh") {
		t.Fatalf("the profile must end on the final rotation: %s", got)
	}
	if len(h.r.stateStore().journal()) != 0 {
		t.Fatal("journal not cleared")
	}
	if files := h.rescueFiles("claude", "main"); len(files) != 0 {
		t.Fatalf("rescue file left behind: %v", files)
	}
	for _, kind := range h.stateAlertKinds() {
		if strings.HasPrefix(kind, "commit_aborted") {
			t.Fatalf("a completed commit must not raise commit_aborted: %v", h.stateAlertKinds())
		}
	}
}

// A commit of a later rotation journals the spent token the run spent (with every earlier rotation of the run beside it) for the window
// its compare-and-swap runs, so a crash in that window leaves recovery a journal that finds every holder; a successful commit clears the
// journal, so the test reads it through commits whose lock fails after the journal was written: first the mid rotation's commit fails,
// then the final rotation's commit fails too — the second entry must still name the mid rotation the first commit observed.
func TestSpendWatcherCommitFromKeepsTheSpentTokenInTheJournal(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	runner := &scriptedRunner{fn: func(int, string) (refreshRunResult, error) { return refreshRunResult{Started: true}, nil }}
	h := newRefreshHarness(t, runner)
	h.withLock = func(func() error) error { return errors.New("the account lock failed") }
	p := h.addProfile("claude", "main", true, claudeFull("old-a", "spent-refresh", now.Add(time.Minute)))
	w := newSpendWatcher(h.r, p, []byte(claudeFull("old-a", "spent-refresh", now.Add(time.Minute))),
		tokenHash("claude", "spent-refresh"), h.r.account("claude", tokenHash("claude", "spent-refresh")), now, "", nil)
	mid := []byte(claudeFull("mid-access", "mid-refresh", now.Add(4*time.Hour)))
	final := []byte(claudeFull("new-access", "new-refresh", now.Add(8*time.Hour)))
	if err := w.settleFinal(mid); err == nil {
		t.Fatal("the mid commit was expected to fail on the account lock")
	}
	if err := w.settleFinal(final); err == nil {
		t.Fatal("the final commit was expected to fail on the account lock")
	}
	raw, err := os.ReadFile(filepath.Join(h.root, "refresh-state.json"))
	if err != nil {
		t.Fatal(err)
	}
	var state struct {
		Journal map[string]struct {
			SpentHash string   `json:"spent_hash"`
			AlsoSpent []string `json:"also_spent"`
		} `json:"journal"`
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	entry, ok := state.Journal["claude/main"]
	if !ok {
		t.Fatalf("no journal entry: %s", raw)
	}
	if entry.SpentHash != tokenHash("claude", "spent-refresh") {
		t.Fatalf("the journal must keep naming the spent token, got %q", entry.SpentHash)
	}
	var hasMid bool
	for _, h2 := range entry.AlsoSpent {
		if h2 == tokenHash("claude", "mid-refresh") {
			hasMid = true
		}
	}
	if !hasMid {
		t.Fatalf("the journal must record the intermediate token: %v", entry.AlsoSpent)
	}
}

// A crash after a partial advance across an intermediate rotation recovers every holder: the ones still on the spent token and the ones
// an intermediate rotation reached. The journal is crafted as the fixed commitRun leaves it (see the previous test) — one entry per run,
// naming the spent token; a crash between the two commits of one live run cannot be simulated deterministically in-process, so this
// stands in for it.
func TestTokenRefresherRecoveryAdvancesHoldersOnAnIntermediateRotation(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	runner := &scriptedRunner{fn: func(int, string) (refreshRunResult, error) { return refreshRunResult{Started: true}, nil }}
	h := newRefreshHarness(t, runner)
	main := h.addProfile("claude", "main", true, claudeFull("mid-access", "mid-refresh", now.Add(4*time.Hour)))
	backup := h.addProfile("claude", "backup", false, claudeFull("old-b", "spent-refresh", now.Add(time.Minute)))
	rescue := filepath.Join(h.root, "backups", "claude", RotatedRescueName("main", now))
	if err := os.MkdirAll(filepath.Dir(rescue), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rescue, []byte(claudeFull("new-access", "new-refresh", now.Add(8*time.Hour))), 0o600); err != nil {
		t.Fatal(err)
	}
	state := fmt.Sprintf(`{"version":1,"journal":{"claude/main":{"tool":"claude","name":"main","phase":"rotated","spent_hash":%q,"rescue":%q,"started_at":%q,"also_spent":[%q]}},"accounts":{}}`,
		tokenHash("claude", "spent-refresh"), rescue, now.UTC().Format(time.RFC3339Nano), tokenHash("claude", "mid-refresh"))
	if err := os.WriteFile(filepath.Join(h.root, "refresh-state.json"), []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}

	r2 := h.newRefresher() // the restarted server
	r2.recover(context.Background())
	for _, p := range []StoredProfile{main, backup} {
		if got := h.stored(p); !strings.Contains(got, "new-refresh") {
			t.Fatalf("%s was not advanced to the newest rotation: %s", p.Name, got)
		}
	}
	if len(r2.stateStore().journal()) != 0 {
		t.Fatal("journal not cleared")
	}
	if runner.callCount() != 0 {
		t.Fatal("recovery must never run the CLI")
	}
}
