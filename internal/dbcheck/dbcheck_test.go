package dbcheck

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

func TestMain(m *testing.M) { testenv.Main(m) }

func TestWriteReadRoundTripKeepsTheRecordPrivate(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "server")
	at := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	if err := Write(dir, Record{At: at, Result: OK, DurationMS: 12}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(Path(dir))
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("record mode %o, want 600", perm)
	}
	record, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !record.At.Equal(at) || record.Result != OK || record.DurationMS != 12 {
		t.Fatalf("record round trip: %+v", record)
	}
	if !record.Healthy() {
		t.Fatalf("ok is healthy: %+v", record)
	}
	// A second write replaces the record rather than appending to it, and
	// leaves no temp file behind.
	if err := Write(dir, Record{At: at.Add(time.Hour), Result: "*** in database main ***", DurationMS: 7}); err != nil {
		t.Fatal(err)
	}
	replaced, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if replaced.Healthy() {
		t.Fatalf("a corrupt result is not healthy: %+v", replaced)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != FileName {
		t.Fatalf("the directory holds the record alone: %v", entries)
	}
}

func TestReadMissingRecordIsNotExist(t *testing.T) {
	if _, err := Read(t.TempDir()); !os.IsNotExist(err) {
		t.Fatalf("missing record: %v", err)
	}
}

func TestSummarizeBoundsTheResult(t *testing.T) {
	lines := []string{"one", "two", "three", "four", "five", "six"}
	if got := Summarize(lines); got != "one\ntwo\nthree\nfour\nfive" {
		t.Fatalf("first five lines: %q", got)
	}
	if got := Summarize(nil); got != "no result" {
		t.Fatalf("an empty answer is named: %q", got)
	}
	long := make([]string, 1)
	long[0] = string(make([]byte, MaxResultBytes+100))
	if got := Summarize(long); len(got) != MaxResultBytes {
		t.Fatalf("bounded to %d bytes, got %d", MaxResultBytes, len(got))
	}
}

func TestAgeNeverGoesNegative(t *testing.T) {
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	if got := (Record{At: now.Add(-3 * time.Hour)}).Age(now); got != 3*time.Hour {
		t.Fatalf("age %s", got)
	}
	if got := (Record{At: now.Add(time.Hour)}).Age(now); got != 0 {
		t.Fatalf("a future record has no age, got %s", got)
	}
}
