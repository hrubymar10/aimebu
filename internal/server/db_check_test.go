package server

import (
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/getsentry/sentry-go"
	"github.com/hrubymar10/aimebu/v2/internal/dbcheck"
	"github.com/hrubymar10/aimebu/v2/internal/store"
	"github.com/hrubymar10/aimebu/v2/internal/telemetry"
)

// dbCheckTransport captures what the check reports, the way the telemetry
// package's own tests do.
type dbCheckTransport struct {
	mu     sync.Mutex
	events []*sentry.Event
}

func (t *dbCheckTransport) Flush(time.Duration) bool              { return true }
func (t *dbCheckTransport) FlushWithContext(context.Context) bool { return true }
func (t *dbCheckTransport) Configure(sentry.ClientOptions)        {}
func (t *dbCheckTransport) Close()                                {}
func (t *dbCheckTransport) SendEvent(event *sentry.Event) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.events = append(t.events, event)
}

func (t *dbCheckTransport) sent() []*sentry.Event {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]*sentry.Event(nil), t.events...)
}

// captureTelemetry makes this test the process's telemetry target and returns
// what it sends.
func captureTelemetry(t *testing.T) *dbCheckTransport {
	t.Helper()
	transport := &dbCheckTransport{}
	tel, err := telemetry.Init(telemetry.Config{DSN: "https://public@example.invalid/1", Environment: "test", Release: "v1"}, transport)
	if err != nil || tel == nil {
		t.Fatalf("telemetry: %v %v", tel, err)
	}
	t.Cleanup(tel.Close)
	telemetry.ResetCaptured()
	return transport
}

// checkEvents narrows the transport's events to the ones this file's check
// sends. The reporter is process-global, and one full-package race run once
// observed two events in the corrupt-database capture while the same test
// passed in two other suites of the same job and in isolated repeats; the
// second event's payload was not captured and its source is not identified.
// The check's event is told by its exception value alone, so a report from
// anywhere else in the process does not count against the count a db-check
// test asserts.
func checkEvents(events []*sentry.Event, exceptionValue string) []*sentry.Event {
	var found []*sentry.Event
	for _, event := range events {
		if len(event.Exception) == 1 && event.Exception[0].Value == exceptionValue {
			found = append(found, event)
		}
	}
	return found
}

// The narrowing keeps the assertion honest: it hides only events that are not
// the check's own failure, never a second report of that failure itself.
func TestDBCheckEventNarrowingCountsADuplicateOwnFailure(t *testing.T) {
	own := func() *sentry.Event {
		return &sentry.Event{Exception: []sentry.Exception{{Value: "db quick_check failed"}}}
	}
	foreign := &sentry.Event{Exception: []sentry.Exception{{Value: "machine frame read failed"}}}
	if got := checkEvents([]*sentry.Event{foreign, own()}, "db quick_check failed"); len(got) != 1 {
		t.Fatalf("one own failure among a foreign report narrowed to %d", len(got))
	}
	if got := checkEvents([]*sentry.Event{own(), own()}, "db quick_check failed"); len(got) != 2 {
		t.Fatalf("a double report of the check's own failure narrowed to %d, want 2 so the one-event assertion fails", len(got))
	}
}

func TestDBCheckIntervalSetting(t *testing.T) {
	for _, tt := range []struct {
		value string
		want  time.Duration
	}{
		{"", dbCheckDefaultInterval},
		{"0", 0},
		{"30m", 30 * time.Minute},
		{"nonsense", dbCheckDefaultInterval},
		{"-5m", dbCheckDefaultInterval},
	} {
		t.Setenv("AIMEBU_DB_CHECK_INTERVAL", tt.value)
		if got := dbCheckInterval(); got != tt.want {
			t.Errorf("interval %q: got %s, want %s", tt.value, got, tt.want)
		}
	}
}

// steppedClock is a fake clock the test drives: a wait on it parks the
// scheduler until the test advances the clock, so the scheduler under test can
// never run ahead of the test's reads. fakeClock (supervisor_handover_test.go)
// advances itself, which its own tests want — a signalled child process needs
// a moment of real time to be reaped — and which is exactly what let the
// scheduler here spin through several ticks and move the clock past the start
// delay before the test's first read under load.
type steppedClock struct {
	mu  sync.Mutex
	now time.Time
	// parked is broadcast whenever a wait parks in After, so the test's
	// Advance can block until the scheduler is waiting on the clock.
	parked sync.Cond
	// release is the wait the scheduler is currently parked in, with the
	// duration it asked for; nil when the scheduler is not waiting on the
	// clock. Advance fires it.
	release chan struct{}
	due     time.Duration
}

func newSteppedClock(now time.Time) *steppedClock {
	c := &steppedClock{now: now}
	c.parked.L = &c.mu
	return c
}

// After parks the caller until the test advances the clock, then returns the
// wait's channel, already fired at the advanced time.
func (c *steppedClock) After(d time.Duration) <-chan time.Time {
	release := make(chan struct{})
	c.mu.Lock()
	c.release = release
	c.due = d
	c.parked.Broadcast()
	c.mu.Unlock()
	<-release
	fired := make(chan time.Time, 1)
	fired <- c.Now()
	return fired
}

// Advance fires the wait the scheduler is parked in, moving the clock by that
// wait's duration, and returns the new time. It blocks until a wait is
// outstanding, so the test can step the scheduler one wait at a time and read
// the clock in between without the scheduler moving it.
func (c *steppedClock) Advance() time.Time {
	c.mu.Lock()
	for c.release == nil {
		c.parked.Wait()
	}
	c.mu.Unlock()
	c.advance()
	return c.Now()
}

// TryAdvance is Advance without the wait: it reports whether there was a wait
// to fire. Shutdown uses it to nudge the scheduler while its context is
// already ending, where there may be nothing left to nudge.
func (c *steppedClock) TryAdvance() bool {
	c.mu.Lock()
	if c.release == nil {
		c.mu.Unlock()
		return false
	}
	c.mu.Unlock()
	return c.advance()
}

// advance moves the clock by the outstanding wait's duration and releases it.
// It reports whether there was one.
func (c *steppedClock) advance() bool {
	c.mu.Lock()
	if c.release == nil {
		c.mu.Unlock()
		return false
	}
	c.now = c.now.Add(c.due)
	release := c.release
	c.release = nil
	c.due = 0
	c.mu.Unlock()
	release <- struct{}{}
	return true
}

func (c *steppedClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *steppedClock) elapsed(since time.Time) time.Duration { return c.Now().Sub(since) }

// stopScheduler cancels the scheduler and waits for its loop to notice the
// ended context. The loop is parked in its next wait, and each nudge fires one
// wait: Run's own select between the ended context and a fired tick is the
// scheduler's, so a nudge can be spent on a final tick before the loop
// returns, and the test nudges until it does. A nudge spent on a tick starts
// one more check, so the test's runs channel is drained alongside, keeping
// such a check's send from parking on the buffer nobody else empties.
func stopScheduler(t *testing.T, clock *steppedClock, done <-chan struct{}, cancel context.CancelFunc, runs <-chan struct{}) {
	t.Helper()
	cancel()
	deadline := time.Now().Add(10 * time.Second)
	for {
		select {
		case <-done:
			return
		default:
		}
		if runs != nil {
			select {
			case <-runs:
			default:
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("the scheduler kept running after its context ended")
		}
		clock.TryAdvance()
		time.Sleep(time.Millisecond)
	}
}

// waitIdle waits until the check in flight, if any, has fully finished —
// including the deferred running.Store that ends it — so the next Advance
// cannot be consumed by a skipped tick: a wake that lands while the previous
// check's store has not run yet fails the scheduler's CompareAndSwap and the
// tick spawns nothing, which would strand the test's next read on a run that
// never comes.
func waitIdle(checker *dbChecker) {
	for checker.running.Load() {
		time.Sleep(time.Millisecond)
	}
}

func TestDBCheckSchedulerRunsAfterTheStartDelayThenEveryInterval(t *testing.T) {
	clock := newSteppedClock(time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC))
	begin := clock.Now()
	runs := make(chan struct{}, 16)
	checker := (&Server{}).newDBChecker(time.Hour)
	checker.after = clock.After
	checker.run = func(context.Context) { runs <- struct{}{} }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		checker.Run(ctx)
		close(done)
	}()
	// The clock moves only when the test advances it, so each check runs
	// exactly one wait after the previous one: between the advances the
	// scheduler is parked and the reads below cannot see it run ahead. Each
	// advance comes only after the previous check has fully finished, so a
	// wake cannot be spent on a skipped tick.
	clock.Advance()
	<-runs
	if got := clock.elapsed(begin); got != dbCheckStartDelay {
		t.Fatalf("first check at %s, want %s", got, dbCheckStartDelay)
	}
	waitIdle(checker)
	clock.Advance()
	<-runs
	if got := clock.elapsed(begin); got != dbCheckStartDelay+time.Hour {
		t.Fatalf("second check at %s, want one interval later", got)
	}
	waitIdle(checker)
	clock.Advance()
	<-runs
	if got := clock.elapsed(begin); got != dbCheckStartDelay+2*time.Hour {
		t.Fatalf("third check at %s, want one interval later", got)
	}
	// Shutdown stops the loop at its next wait.
	stopScheduler(t, clock, done, cancel, runs)
}

func TestDBCheckSchedulerSkipsATickWhileTheCheckIsStillRunning(t *testing.T) {
	clock := newSteppedClock(time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC))
	begin := clock.Now()
	release := make(chan struct{})
	var runs atomic.Int64
	checker := (&Server{}).newDBChecker(time.Hour)
	checker.after = clock.After
	checker.run = func(context.Context) {
		runs.Add(1)
		<-release
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		checker.Run(ctx)
		close(done)
	}()
	// The first wait is the start delay; it starts the check the test holds
	// open. Three more waits come due while it runs: each is skipped rather
	// than queued behind it, and the clock only moves when the test advances
	// it. Each advance returns only once the clock is fired, and the
	// scheduler parks on its next wait only after it decided to skip, so the
	// steps cannot race the skip.
	clock.Advance()
	for clock.elapsed(begin) < dbCheckStartDelay+3*time.Hour {
		clock.Advance()
	}
	deadline := time.Now().Add(10 * time.Second)
	for runs.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("the held check never started; the clock is at %s", clock.elapsed(begin))
		}
		time.Sleep(time.Millisecond)
	}
	if got := runs.Load(); got != 1 {
		t.Fatalf("%d checks ran while the first was held, want 1", got)
	}
	close(release)
	stopScheduler(t, clock, done, cancel, nil)
}

// corruptDatabaseCopy writes a database of its own, closes it, and damages its
// header the way a rotten file is damaged: it counts freelist pages nothing
// holds, which `PRAGMA quick_check` walks and reports.
func corruptDatabaseCopy(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "corrupt.sqlite")
	db, err := store.Open(context.Background(), path, store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Tx(context.Background(), func(tx *store.Tx) error {
		for i := 0; i < 50; i++ {
			if _, err := tx.AppendEvent(store.Event{Kind: "db_check_test", PayloadJSON: `{}`}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	binary.BigEndian.PutUint32(data[36:40], 0xffffffff)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// A failing check reports itself the three ways the server reports a health
// problem: the record doctor reads, a Sentry error, and the owner's notices.
func TestDBCheckReportsACorruptDatabase(t *testing.T) {
	transport := captureTelemetry(t)
	f := newFixture(t)
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	f.srv.DBCheckNow = func() time.Time { return now }
	corrupt := corruptDatabaseCopy(t)
	f.srv.DBCheckPath = corrupt
	f.srv.runDBCheck(context.Background())

	record, err := dbcheck.Read(f.srv.serverDataDir())
	if err != nil {
		t.Fatalf("the run left no record: %v", err)
	}
	if record.Healthy() {
		t.Fatalf("a corrupt database was recorded healthy: %+v", record)
	}
	if !strings.Contains(record.Result, "Freelist") {
		t.Fatalf("the record carries SQLite's verdict, got %q", record.Result)
	}
	if !record.At.Equal(now) {
		t.Fatalf("record timestamp %s, want %s", record.At, now)
	}

	telemetry.Current().Flush(time.Second)
	events := checkEvents(transport.sent(), "db quick_check failed")
	if len(events) != 1 {
		t.Fatalf("%d Sentry events for the check's failure, want one: %+v", len(events), events)
	}
	// The message is fixed (one issue for one cause), the finding rides
	// beside it in a tag.
	if len(events[0].Exception) != 1 || events[0].Exception[0].Value != "db quick_check failed" {
		t.Fatalf("Sentry event is not the check's failure: %+v", events[0].Exception)
	}
	if got := events[0].Fingerprint; len(got) != 1 || got[0] != "store: db quick_check failed" {
		t.Fatalf("Sentry fingerprint %v", got)
	}
	if tag := events[0].Tags["quick_check"]; !strings.Contains(tag, "Freelist") {
		t.Fatalf("the event carries the first lines of the result: %v", events[0].Tags)
	}

	owner, err := f.db.UserByLogin(context.Background(), "owner")
	if err != nil {
		t.Fatal(err)
	}
	feed, err := f.db.RecentSystemEvents(context.Background(), owner.ID, 20)
	if err != nil {
		t.Fatal(err)
	}
	notices := 0
	for _, event := range feed {
		if event.Kind == "db_check_failed" {
			notices++
			if !strings.Contains(event.PayloadJSON, "Freelist") {
				t.Fatalf("the notice carries the result: %s", event.PayloadJSON)
			}
			if !event.Notable {
				t.Fatal("a failed check must reach the bell, not only the feed")
			}
		}
	}
	if notices != 1 {
		t.Fatalf("%d notices, want one: %+v", notices, feed)
	}

	// The same failure minutes later is not announced again; the check
	// repeats every interval and the feed already holds it.
	f.srv.runDBCheck(context.Background())
	again, err := f.db.RecentSystemEvents(context.Background(), owner.ID, 20)
	if err != nil {
		t.Fatal(err)
	}
	if count := countKind(again, "db_check_failed"); count != 1 {
		t.Fatalf("%d notices after a repeated failure, want 1", count)
	}

	// A passing check records itself and re-arms the notice: a later failure
	// is announced again.
	f.srv.DBCheckPath = ""
	f.srv.runDBCheck(context.Background())
	if healthy, err := dbcheck.Read(f.srv.serverDataDir()); err != nil || !healthy.Healthy() {
		t.Fatalf("a passing check records ok: %+v %v", healthy, err)
	}
	f.srv.DBCheckPath = corrupt
	f.srv.runDBCheck(context.Background())
	feed, err = f.db.RecentSystemEvents(context.Background(), owner.ID, 20)
	if err != nil {
		t.Fatal(err)
	}
	if count := countKind(feed, "db_check_failed"); count != 2 {
		t.Fatalf("%d notices after a recovered failure, want 2", count)
	}
}

func countKind(events []store.Event, kind string) int {
	count := 0
	for _, event := range events {
		if event.Kind == kind {
			count++
		}
	}
	return count
}

// A healthy run is quiet: an ok record, a debug line, no event.
func TestDBCheckRecordsAHealthyRunQuietly(t *testing.T) {
	transport := captureTelemetry(t)
	f := newFixture(t)
	f.srv.runDBCheck(context.Background())
	record, err := dbcheck.Read(f.srv.serverDataDir())
	if err != nil {
		t.Fatal(err)
	}
	if !record.Healthy() {
		t.Fatalf("a healthy database recorded %+v", record)
	}
	telemetry.Current().Flush(time.Second)
	if events := transport.sent(); len(checkEvents(events, "db quick_check failed")) != 0 {
		t.Fatalf("a healthy check reported %+v", events)
	}
	owner, err := f.db.UserByLogin(context.Background(), "owner")
	if err != nil {
		t.Fatal(err)
	}
	if feed, err := f.db.RecentSystemEvents(context.Background(), owner.ID, 20); err != nil {
		t.Fatal(err)
	} else if count := countKind(feed, "db_check_failed"); count != 0 {
		t.Fatalf("a healthy check left %d notices", count)
	}
}

// A shutdown is not a failure: the cancelled check records nothing and reports
// nothing.
func TestDBCheckDuringShutdownIsQuiet(t *testing.T) {
	transport := captureTelemetry(t)
	f := newFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f.srv.DBCheckPath = corruptDatabaseCopy(t)
	f.srv.runDBCheck(ctx)
	if _, err := dbcheck.Read(f.srv.serverDataDir()); !os.IsNotExist(err) {
		t.Fatalf("a cancelled check wrote a record: %v", err)
	}
	telemetry.Current().Flush(time.Second)
	if events := transport.sent(); len(checkEvents(events, "db quick_check failed")) != 0 {
		t.Fatalf("a cancelled check reported %+v", events)
	}
}
