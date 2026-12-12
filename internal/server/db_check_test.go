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

func TestDBCheckSchedulerRunsAfterTheStartDelayThenEveryInterval(t *testing.T) {
	clock := &fakeClock{now: time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)}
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
	<-runs
	if got := clock.elapsed(begin); got != dbCheckStartDelay {
		t.Fatalf("first check at %s, want %s", got, dbCheckStartDelay)
	}
	<-runs
	if got := clock.elapsed(begin); got != dbCheckStartDelay+time.Hour {
		t.Fatalf("second check at %s, want one interval later", got)
	}
	<-runs
	if got := clock.elapsed(begin); got != dbCheckStartDelay+2*time.Hour {
		t.Fatalf("third check at %s, want one interval later", got)
	}
	// Shutdown stops the loop at its next wait.
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the scheduler kept running after its context ended")
	}
}

func TestDBCheckSchedulerSkipsATickWhileTheCheckIsStillRunning(t *testing.T) {
	clock := &fakeClock{now: time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)}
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
	// The first check is held open while three more ticks come due: each is
	// skipped rather than queued behind it, and the clock only moves when a
	// tick has been waited out.
	deadline := time.Now().Add(30 * time.Second)
	for clock.elapsed(begin) < dbCheckStartDelay+3*time.Hour {
		if time.Now().After(deadline) {
			t.Fatalf("the scheduler stopped ticking at %s", clock.elapsed(begin))
		}
		time.Sleep(time.Millisecond)
	}
	if got := runs.Load(); got != 1 {
		t.Fatalf("%d checks ran while the first was held, want 1", got)
	}
	close(release)
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the scheduler kept running after its context ended")
	}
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
	events := transport.sent()
	if len(events) != 1 {
		t.Fatalf("%d Sentry events, want one: %+v", len(events), events)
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
	if events := transport.sent(); len(events) != 0 {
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
	if events := transport.sent(); len(events) != 0 {
		t.Fatalf("a cancelled check reported %+v", events)
	}
}
