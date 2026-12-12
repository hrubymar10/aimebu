package store

import (
	"context"
	"database/sql"
	"encoding/binary"
	"fmt"
	"os"
	"strings"
	"testing"
)

// result is one check's answer, read by the test's goroutine.
type result struct {
	lines []string
	err   error
}

// writeEvents commits n events in one transaction, the way a test grows a
// database to a size worth checking.
func writeEvents(t *testing.T, s *Store, n int, payload string) {
	t.Helper()
	if err := s.Tx(context.Background(), func(tx *Tx) error {
		for i := 0; i < n; i++ {
			if _, err := tx.AppendEvent(Event{Kind: "quick_check_test", PayloadJSON: fmt.Sprintf(`{"n":%d,"blob":%q}`, i, payload)}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestQuickCheckAnswersOKForAHealthyDatabase(t *testing.T) {
	s, path := testStore(t, Options{})
	writeEvents(t, s, 20, "")
	lines, err := QuickCheckFile(context.Background(), path, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != 1 || lines[0] != "ok" {
		t.Fatalf("healthy database: %q", lines)
	}
}

// A damaged file answers something other than "ok": either SQLite's own
// findings (a header that counts freelist pages nothing holds) or, for pages
// that are simply gone, the malformed-image error. The check must never call
// either of them healthy.
func TestQuickCheckReportsACorruptDatabase(t *testing.T) {
	t.Run("findings", func(t *testing.T) {
		s, path := testStore(t, Options{})
		writeEvents(t, s, 50, "")
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		// The header's freelist count (offset 36) claims pages the database
		// does not have on its freelist: quick_check walks it and reports.
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		binary.BigEndian.PutUint32(data[36:40], 0xffffffff)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		lines, err := QuickCheckFile(context.Background(), path, 5)
		if err != nil {
			t.Fatalf("a header that disagrees with the file is a result, not an error: %v", err)
		}
		if len(lines) == 0 || strings.TrimSpace(lines[0]) == "ok" {
			t.Fatalf("a corrupt database answered %q", lines)
		}
		if !strings.Contains(strings.Join(lines, "\n"), "Freelist") {
			t.Fatalf("the check names the freelist: %q", lines)
		}
	})
	t.Run("missing pages", func(t *testing.T) {
		s, path := testStore(t, Options{})
		writeEvents(t, s, 50, "")
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		// Pages the header still counts are gone: the file is shorter than
		// the database it claims to be.
		if err := os.Truncate(path, info.Size()*6/10); err != nil {
			t.Fatal(err)
		}
		lines, err := QuickCheckFile(context.Background(), path, 5)
		if err == nil {
			t.Fatalf("a truncated database answered %q without an error", lines)
		}
		if !strings.Contains(err.Error(), "malformed") {
			t.Fatalf("truncated database: %v", err)
		}
	})
}

// The store runs in WAL mode, so the read-only connection the periodic check
// holds never blocks a writer: a write committed while the check is reading
// must succeed instead of waiting out the five-second busy timeout.
//
// Two halves, because the first one alone cannot be timed reliably: the real
// check runs while writes go on (any of them erroring means the check held a
// lock it must not), and then a reader's snapshot is held open exactly as the
// check's read transaction does, with writes committed underneath it and the
// check reading beside it.
func TestQuickCheckDoesNotBlockWriters(t *testing.T) {
	s, path := testStore(t, Options{})
	writeEvents(t, s, 200, strings.Repeat("x", 4<<10))

	done := make(chan result, 1)
	go func() {
		lines, err := QuickCheckFile(context.Background(), path, 5)
		done <- result{lines, err}
	}()
	var check result
	for running := true; running; {
		if err := s.Tx(context.Background(), func(tx *Tx) error {
			_, err := tx.AppendEvent(Event{Kind: "quick_check_test", PayloadJSON: `{"during":"check"}`})
			return err
		}); err != nil {
			t.Fatalf("write beside the check: %v", err)
		}
		select {
		case check = <-done:
			running = false
		default:
		}
	}
	if check.err != nil {
		t.Fatalf("check beside a writer: %v", check.err)
	}
	if len(check.lines) != 1 || check.lines[0] != "ok" {
		t.Fatalf("check beside a writer answered %q", check.lines)
	}

	// The snapshot the check's scan holds: a read-only transaction with a read
	// already taken, opened on the same DSN QuickCheckFile uses.
	reader, err := sql.Open(SQLDriverName, readOnlyDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	reader.SetMaxOpenConns(1)
	ctx := context.Background()
	conn, err := reader.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN"); err != nil {
		t.Fatal(err)
	}
	var before, after int
	if err := conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM event").Scan(&before); err != nil {
		t.Fatal(err)
	}
	writeEvents(t, s, 25, "")
	// The write committed: it was not blocked by the reader's snapshot, and
	// the reader keeps reading the snapshot it began with.
	if err := conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM event").Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("the reader's snapshot moved under it: %d rows, then %d", before, after)
	}
	lines, err := QuickCheckFile(ctx, path, 5)
	if err != nil {
		t.Fatalf("check beside a reader's snapshot: %v", err)
	}
	if len(lines) != 1 || lines[0] != "ok" {
		t.Fatalf("check beside a reader's snapshot answered %q", lines)
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}
