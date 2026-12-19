package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/sqliteutil"
)

func TestRebaseSnapshotAttachmentsRefusesOutsideSourceRoot(t *testing.T) {
	s, _ := testStore(t, Options{})
	project, room, message := fixture(t, s)
	outside := filepath.Join(t.TempDir(), "other.bin")
	if _, err := s.db.Exec(`INSERT INTO attachment(id,project_id,room_id,message_id,sha256,mime,size,path,created_by,created_at) VALUES ('external',?,?,?,?,?,0,?,?,?)`, project.ID, room.ID, message.ID, "", "text/plain", outside, "owner", timestamp()); err != nil {
		t.Fatal(err)
	}
	snapshot := filepath.Join(t.TempDir(), "snapshot.sqlite")
	if err := s.Snapshot(context.Background(), snapshot); err != nil {
		t.Fatal(err)
	}
	sourceRoot := filepath.Dir(s.dbPath)
	if err := RebaseSnapshotAttachments(context.Background(), snapshot, sourceRoot, filepath.Join(t.TempDir(), "new")); err == nil || !strings.Contains(err.Error(), "outside backup source_root") {
		t.Fatalf("outside path: %v", err)
	}
}

func TestRebaseSnapshotAttachmentsSkipsRemovedOutsideSourceRoot(t *testing.T) {
	s, _ := testStore(t, Options{})
	project, room, message := fixture(t, s)
	outside := filepath.Join(t.TempDir(), "other.bin")
	if _, err := s.db.Exec(`INSERT INTO attachment(id,project_id,room_id,message_id,sha256,mime,size,path,created_by,created_at) VALUES ('legacy',?,?,?,?,?,0,?,?,?)`, project.ID, room.ID, message.ID, "", "text/plain", outside, "owner", timestamp()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE attachment SET removed_at=? WHERE id='legacy'`, timestamp()); err != nil {
		t.Fatal(err)
	}
	snapshot := filepath.Join(t.TempDir(), "snapshot.sqlite")
	if err := s.Snapshot(context.Background(), snapshot); err != nil {
		t.Fatal(err)
	}
	sourceRoot := filepath.Dir(s.dbPath)
	if err := RebaseSnapshotAttachments(context.Background(), snapshot, sourceRoot, filepath.Join(t.TempDir(), "new")); err != nil {
		t.Fatalf("a removed outside-root row must not fail the rebase: %v", err)
	}
	db, err := sql.Open(SQLDriverName, sqliteutil.DSN(snapshot, true))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var path string
	if err := db.QueryRow(`SELECT path FROM attachment WHERE id='legacy'`).Scan(&path); err != nil {
		t.Fatal(err)
	}
	if path != outside {
		t.Fatalf("removed row path = %q, want unchanged %q", path, outside)
	}
}

func TestInferSnapshotAttachmentSourceRootIgnoresRemovedOutsidePath(t *testing.T) {
	s, _ := testStore(t, Options{})
	project, room, message := fixture(t, s)
	sourceRoot := filepath.Dir(s.dbPath)
	inside := filepath.Join(sourceRoot, "server", "attachments", "kept.bin")
	if _, err := s.db.Exec(`INSERT INTO attachment(id,project_id,room_id,message_id,sha256,mime,size,path,created_by,created_at) VALUES ('kept',?,?,?,?,?,0,?,?,?)`, project.ID, room.ID, message.ID, "", "text/plain", inside, "owner", timestamp()); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "other.bin")
	if _, err := s.db.Exec(`INSERT INTO attachment(id,project_id,room_id,message_id,sha256,mime,size,path,created_by,created_at) VALUES ('legacy',?,?,?,?,?,0,?,?,?)`, project.ID, room.ID, message.ID, "", "text/plain", outside, "owner", timestamp()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE attachment SET removed_at=? WHERE id='legacy'`, timestamp()); err != nil {
		t.Fatal(err)
	}
	snapshot := filepath.Join(t.TempDir(), "snapshot.sqlite")
	if err := s.Snapshot(context.Background(), snapshot); err != nil {
		t.Fatal(err)
	}
	root, err := InferSnapshotAttachmentSourceRoot(context.Background(), snapshot, filepath.Join(t.TempDir(), "new"))
	if err != nil {
		t.Fatalf("a removed outside-root row must not break the inference: %v", err)
	}
	if root != sourceRoot {
		t.Fatalf("source root = %q, want %q", root, sourceRoot)
	}
}
