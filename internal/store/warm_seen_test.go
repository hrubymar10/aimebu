package store

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func warmSeenTestPath(dir string) string {
	return filepath.Join(dir, "machine-warm-seen.json")
}

func TestWarmSeenPersistsAcrossStoreReopenAndDeletes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "aimebu.sqlite")
	s, err := Open(ctx, path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	record := WarmSeenRecord{Count: 2, At: "2026-12-24T10:00:00Z"}
	if err := s.SetWarmSeen(ctx, "mch_a", record); err != nil {
		t.Fatal(err)
	}
	if got, ok := s.WarmSeen("mch_a"); !ok || got != record {
		t.Fatalf("saved record = %+v, %t", got, ok)
	}
	info, err := os.Stat(warmSeenTestPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("warm-seen file mode = %o, want 0600", info.Mode().Perm())
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".tmp") {
			t.Fatalf("temporary save file left behind: %s", entry.Name())
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := reopened.WarmSeen("mch_a"); !ok || got != record {
		t.Fatalf("record after reopen = %+v, %t", got, ok)
	}
	if err := reopened.DeleteWarmSeen(ctx, "mch_a"); err != nil {
		t.Fatal(err)
	}
	if _, ok := reopened.WarmSeen("mch_a"); ok {
		t.Fatal("deleted record is still held")
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err = Open(ctx, path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if _, ok := reopened.WarmSeen("mch_a"); ok {
		t.Fatal("deleted record came back after reopen")
	}
}

func TestWarmSeenSaveDoesNotWaitForMainWriterTransaction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	s, err := Open(ctx, filepath.Join(dir, "aimebu.sqlite"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	done := make(chan error, 1)
	go func() {
		done <- s.Tx(ctx, func(tx *Tx) error {
			if _, err := tx.Exec(`INSERT INTO global_setting(key,value,updated_at) VALUES ('writer_probe','1',?)
				ON CONFLICT(key) DO UPDATE SET value=excluded.value`, timestamp()); err != nil {
				return err
			}
			close(entered)
			<-release
			return nil
		})
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("main writer transaction did not begin")
	}
	record := WarmSeenRecord{Count: 3, At: "2026-12-24T11:00:00Z"}
	started := time.Now()
	if err := s.SetWarmSeen(ctx, "mch_busy", record); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(started); elapsed >= time.Second {
		t.Fatalf("SetWarmSeen took %s while the main writer transaction was held", elapsed)
	}
	if got, ok := s.WarmSeen("mch_busy"); !ok || got != record {
		t.Fatalf("record while main writer held = %+v, %t", got, ok)
	}
	unblock()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("held transaction: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("held transaction did not finish")
	}
}

func TestWarmSeenCorruptStateFileStartsEmpty(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	if err := os.WriteFile(warmSeenTestPath(dir), []byte("{not json"), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(ctx, filepath.Join(dir, "aimebu.sqlite"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, ok := s.WarmSeen("mch_a"); ok {
		t.Fatal("corrupt state file produced a record")
	}
	record := WarmSeenRecord{Count: 1, At: "2026-12-24T12:00:00Z"}
	if err := s.SetWarmSeen(ctx, "mch_a", record); err != nil {
		t.Fatal(err)
	}
	if got, ok := s.WarmSeen("mch_a"); !ok || got != record {
		t.Fatalf("record after corrupt file = %+v, %t", got, ok)
	}
}

func TestWarmSeenSaveFailureLeavesStateUnchanged(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	s, err := Open(ctx, filepath.Join(dir, "aimebu.sqlite"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	record := WarmSeenRecord{Count: 1, At: "2026-12-24T13:00:00Z"}
	if err := s.SetWarmSeen(ctx, "mch_a", record); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(warmSeenTestPath(dir)); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(warmSeenTestPath(dir), 0700); err != nil {
		t.Fatal(err)
	}
	if err := s.SetWarmSeen(ctx, "mch_b", WarmSeenRecord{Count: 2, At: "2026-12-24T13:01:00Z"}); err == nil {
		t.Fatal("SetWarmSeen succeeded over a directory")
	}
	if _, ok := s.WarmSeen("mch_b"); ok {
		t.Fatal("failed save changed the in-memory map")
	}
	if got, ok := s.WarmSeen("mch_a"); !ok || got != record {
		t.Fatalf("failed save changed an existing record: %+v, %t", got, ok)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".tmp") {
			t.Fatalf("temporary save file left behind after failure: %s", entry.Name())
		}
	}
}

func TestWarmSeenFileAbsentOnlyWhenNeverWritten(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "aimebu.sqlite")
	path := filepath.Join(dir, "machine-warm-seen.json")
	s, err := Open(ctx, dbPath, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !s.WarmSeenFileAbsent() {
		t.Fatal("a store opened without a state file reports the file present")
	}
	if err := s.SetWarmSeen(ctx, "mch_a", WarmSeenRecord{Count: 1, At: "2026-12-24T14:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	if s.WarmSeenFileAbsent() {
		t.Fatal("a written state file is still reported absent")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{not json"), 0600); err != nil {
		t.Fatal(err)
	}
	corrupt, err := Open(ctx, dbPath, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer corrupt.Close()
	if corrupt.WarmSeenFileAbsent() {
		t.Fatal("a corrupt state file is reported absent")
	}
	if _, ok := corrupt.WarmSeen("mch_a"); ok {
		t.Fatal("a corrupt state file produced a record")
	}
}
