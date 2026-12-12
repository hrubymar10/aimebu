package server

import (
	"context"
	"errors"
	"log"
	"log/slog"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/appconfig"
	"github.com/hrubymar10/aimebu/v2/internal/dbcheck"
	"github.com/hrubymar10/aimebu/v2/internal/store"
	"github.com/hrubymar10/aimebu/v2/internal/telemetry"
)

// The server's own periodic integrity check: `PRAGMA quick_check` on a read
// connection, two minutes after start and then once per interval, so a database
// that rots under a running server is noticed by the server itself instead of
// waiting for the next `aimebu doctor`. See docs/reference.md and
// docs/doctor.md.
//
// The check only reads, and the store runs in WAL mode, so writers are never
// blocked while it runs (internal/store's QuickCheckFile, and
// TestQuickCheckDoesNotBlockWriters). It is bounded by dbCheckTimeout; a run
// that outlives the next interval is skipped rather than queued, because two
// overlapping checks answer nothing the first one does not.
const (
	// dbCheckStartDelay puts the first check after the start-up work (the
	// migrations, the supervisor handshake, the first requests) so its cost
	// lands on a settled server.
	dbCheckStartDelay = 2 * time.Minute
	// dbCheckDefaultInterval is one check per hour.
	dbCheckDefaultInterval = time.Hour
	// dbCheckAlertDedupe keeps an unchanged failing result from filling the
	// owner's notices every hour: the first one says it, and the check keeps
	// trying quietly until it passes.
	dbCheckAlertDedupe = time.Hour
)

// dbCheckTimeout bounds one check: a database large enough to need longer is
// reported as a warning (the next run tries again), never as a failure. A
// variable so a test can shorten it.
var dbCheckTimeout = 10 * time.Minute

// dbCheckInterval is the configured interval: AIMEBU_DB_CHECK_INTERVAL (a Go
// duration, one hour by default, 0 disables the check entirely). A value that
// does not parse keeps the default instead of switching the check off silently.
func dbCheckInterval() time.Duration {
	raw := strings.TrimSpace(appconfig.Lookup("AIMEBU_DB_CHECK_INTERVAL"))
	if raw == "" {
		return dbCheckDefaultInterval
	}
	interval, err := time.ParseDuration(raw)
	if err != nil || interval < 0 {
		log.Printf("db quick_check: %q is not a duration; checking every %s", raw, dbCheckDefaultInterval)
		return dbCheckDefaultInterval
	}
	return interval
}

// StartDBCheck runs the periodic check for the life of ctx. It does nothing
// when the interval is 0 or the server has no store (a test may build one
// without).
func (s *Server) StartDBCheck(ctx context.Context) {
	interval := dbCheckInterval()
	if interval <= 0 || s.Store == nil {
		return
	}
	checker := s.newDBChecker(interval)
	telemetry.Go(ctx, func() { checker.Run(ctx) })
}

// newDBChecker is the periodic check of this server's database. Tests replace
// its wait (a fake clock) and its run (to count ticks).
func (s *Server) newDBChecker(interval time.Duration) *dbChecker {
	return &dbChecker{interval: interval, startDelay: dbCheckStartDelay, run: s.runDBCheck}
}

// dbChecker is the loop around the check: the start delay, then the interval,
// with at most one check in flight. The check runs in its own goroutine, so a
// slow one does not hold the loop (a shutdown cancels it through ctx) and the
// next tick is skipped while it is still going.
type dbChecker struct {
	interval   time.Duration
	startDelay time.Duration
	// after is the wait between ticks; nil is time.After, and tests replace it
	// with a fake clock.
	after func(time.Duration) <-chan time.Time
	// run is one check; tests replace it to count ticks.
	run     func(ctx context.Context)
	running atomic.Bool
}

// Run ticks until ctx ends. Shutdown stops it at its next wait, and the check
// in flight is cancelled through ctx.
func (c *dbChecker) Run(ctx context.Context) {
	delay := c.startDelay
	for {
		select {
		case <-ctx.Done():
			return
		case <-c.wait(delay):
		}
		delay = c.interval
		if !c.running.CompareAndSwap(false, true) {
			continue // the previous check is still going: this tick is skipped
		}
		telemetry.Go(ctx, func() {
			defer c.running.Store(false)
			c.run(ctx)
		})
	}
}

func (c *dbChecker) wait(d time.Duration) <-chan time.Time {
	if c.after != nil {
		return c.after(d)
	}
	return time.After(d)
}

// dbCheckPath is the file the periodic check reads: the store's own database,
// unless a test points DBCheckPath at a corrupt copy.
func (s *Server) dbCheckPath() string {
	if s.DBCheckPath != "" {
		return s.DBCheckPath
	}
	if s.Store == nil {
		return ""
	}
	return s.Store.DatabasePath()
}

// serverDataDir is the directory the store keeps its files in (<config
// root>/server), next to the database: where the check's record belongs.
func (s *Server) serverDataDir() string {
	if s.Store == nil {
		return ""
	}
	return filepath.Dir(s.Store.DatabasePath())
}

// runDBCheck runs one check, writes its record and reports a bad one. The
// record goes out for a completed check whatever it says, so doctor can tell
// "unhealthy" from "not checked"; a timeout and a shutdown write nothing, since
// neither says anything about the database.
func (s *Server) runDBCheck(ctx context.Context) {
	now := s.DBCheckNow
	if now == nil {
		now = time.Now
	}
	checkCtx, cancel := context.WithTimeout(ctx, dbCheckTimeout)
	defer cancel()
	started := now()
	lines, err := store.QuickCheckFile(checkCtx, s.dbCheckPath(), dbcheck.ResultLines)
	finished := now()
	if ctx.Err() != nil {
		return // shutting down: a cancelled check says nothing about the database
	}
	if errors.Is(err, context.DeadlineExceeded) || checkCtx.Err() != nil {
		log.Printf("db quick_check: no answer within %s; not recorded, the next run tries again", dbCheckTimeout)
		telemetry.WarnCause(context.Background(), "store", "db quick_check timed out")
		return
	}
	// A check that stopped halfway (SQLite answered some lines and then
	// failed) keeps both: what it found and what stopped it.
	result := lines
	if err != nil {
		result = append(append([]string{}, lines...), "error: "+err.Error())
	}
	record := dbcheck.Record{At: finished.UTC(), Result: dbcheck.Summarize(result), DurationMS: finished.Sub(started).Milliseconds()}
	if writeErr := dbcheck.Write(s.serverDataDir(), record); writeErr != nil {
		log.Printf("db quick_check: record: %v", writeErr)
	}
	if record.Healthy() {
		slog.Debug("db quick_check ok", "duration_ms", record.DurationMS)
		s.forgetDBCheckAlert()
		return
	}
	// The result is SQLite's own structural verdict on pages and b-trees; it
	// never holds row data. It goes to the log, to Sentry as a tag beside the
	// fixed message, and to the owner's notices.
	log.Printf("db quick_check failed: %s", record.Result)
	telemetry.ReportErrorWithTags(context.Background(), "store", errors.New("db quick_check failed"), map[string]string{"quick_check": record.Result})
	s.noticeDBCheckFailure(ctx, record.Result, finished)
}

// noticeDBCheckFailure puts a failed check in the owner's system-event feed, as
// the owner-only operational notices other health problems use (the store
// records it without a project, so only the owner sees it). The same failing
// result is announced once an hour: the check repeats every interval, and the
// feed already holds the first notice.
func (s *Server) noticeDBCheckFailure(ctx context.Context, result string, now time.Time) {
	s.dbCheckMu.Lock()
	repeated := s.dbCheckAlert == result && now.Sub(s.dbCheckAlertAt) < dbCheckAlertDedupe
	if !repeated {
		s.dbCheckAlert, s.dbCheckAlertAt = result, now
	}
	s.dbCheckMu.Unlock()
	if repeated {
		return
	}
	if err := s.Store.RecordDBCheckFailure(ctx, result); err != nil {
		log.Printf("db quick_check: record the notice: %v", err)
	}
}

// forgetDBCheckAlert lets the next failure be announced again after a check
// that passed.
func (s *Server) forgetDBCheckAlert() {
	s.dbCheckMu.Lock()
	s.dbCheckAlert = ""
	s.dbCheckMu.Unlock()
}
