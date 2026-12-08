package main

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/server"
	"github.com/hrubymar10/aimebu/v2/internal/sqliteutil"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// The archive the server's "Create full backup now" writes restores with `aimebu restore`, and keeps what a CLI backup keeps.
func TestServerFullBackupRestoresWithTheCLI(t *testing.T) {
	root, _ := backupFixture(t)
	db, err := store.Open(context.Background(), filepath.Join(root, "server", "aimebu.sqlite"), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	srv := server.New(db)
	srv.DataRoot = root
	srv.Version = "aimebu v2.9.9-test"
	result := srv.FullBackupNow(context.Background())
	if !result.OK {
		t.Fatalf("server backup failed: %s", result.Error)
	}
	if filepath.Dir(result.Path) != filepath.Join(root, "backups") {
		t.Fatalf("archive outside backups/: %s", result.Path)
	}
	// The older file in backups/ is left alone: the UI never applies --keep.
	if _, err := os.Stat(filepath.Join(root, "backups", "older.tar.gz")); err != nil {
		t.Fatalf("a file in backups/ was removed: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	manifest, err := extractVerified(result.Path, t.TempDir())
	if err != nil || manifest.SchemaVersion != store.LatestSchemaVersion() || manifest.SourceRoot != root {
		t.Fatalf("manifest: %+v %v", manifest, err)
	}
	target := filepath.Join(t.TempDir(), "restored")
	if err := restoreArchive(context.Background(), target, result.Path, true, os.Stderr); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(target, "server", "secret.key")); err != nil || string(got) != "private" {
		t.Fatalf("restored key: %q %v", got, err)
	}
	restored, err := sql.Open("sqlite", sqliteutil.DSN(filepath.Join(target, "server", "aimebu.sqlite"), true))
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	var title string
	if err := restored.QueryRow(`SELECT title FROM room WHERE id='room_backup'`).Scan(&title); err != nil || title != "backup room" {
		t.Fatalf("restored room = %q, %v", title, err)
	}
}
