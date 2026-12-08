package backup

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

func TestMain(m *testing.M) { testenv.Main(m) }

func TestNameUsesTheSecondFieldOfTheVersion(t *testing.T) {
	at := time.Date(2026, 12, 8, 10, 11, 12, 13, time.UTC)
	for version, want := range map[string]string{
		"aimebu v2.1.0 abc123": "aimebu-v2.1.0-20261208T101112.000000013Z.tar.gz",
		"v2":                   "aimebu-v2-20261208T101112.000000013Z.tar.gz",
	} {
		if got := Name(version, at); got != want {
			t.Errorf("Name(%q) = %q, want %q", version, got, want)
		}
	}
}

func TestIncompleteNamesEveryGap(t *testing.T) {
	if got := (Manifest{}).Incomplete(); len(got) != 0 {
		t.Fatalf("complete manifest: %v", got)
	}
	m := Manifest{MissingAttachments: []string{"a"}, SkippedJournals: []string{"j"}, SkippedConversationLogs: []string{"c"}}
	if got := strings.Join(m.Incomplete(), ","); got != "missing attachments,skipped journals,skipped conversation logs" {
		t.Fatalf("incomplete = %q", got)
	}
}

func TestLockFileIsExclusiveAndRefusesASymlink(t *testing.T) {
	dir := t.TempDir()
	first, err := LockFile(filepath.Join(dir, "x.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if second, err := LockFile(filepath.Join(dir, "x.lock")); err == nil {
		UnlockFile(second)
		t.Fatal("a held lock was taken twice")
	}
	UnlockFile(first)
	if again, err := LockFile(filepath.Join(dir, "x.lock")); err != nil {
		t.Fatal(err)
	} else {
		UnlockFile(again)
	}
	if err := os.Symlink(filepath.Join(dir, "x.lock"), filepath.Join(dir, "link.lock")); err != nil {
		t.Fatal(err)
	}
	if l, err := LockFile(filepath.Join(dir, "link.lock")); err == nil {
		UnlockFile(l)
		t.Fatal("a symlink lock was accepted")
	}
}

func TestMakeWritesAnArchiveWithoutADatabaseAndRemovesItOnFailure(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "config.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	var manifest Manifest
	output := filepath.Join(root, "backups", "aimebu-v2-x.tar.gz")
	params := Params{Root: root, Version: "aimebu v2.0.0", LockJournal: LockFile}
	if err := Make(context.Background(), params, output, &bytes.Buffer{}, Options{Manifest: &manifest}); err != nil {
		t.Fatal(err)
	}
	if manifest.Version != "aimebu v2.0.0" || len(manifest.Files) != 1 || manifest.Files[0].Path != "config.json" {
		t.Fatalf("manifest = %+v", manifest)
	}
	failing := params
	failing.Prepare = func(context.Context, string) (func(), error) { return nil, os.ErrPermission }
	bad := filepath.Join(root, "backups", "aimebu-v2-y.tar.gz")
	if err := Make(context.Background(), failing, bad, &bytes.Buffer{}, Options{}); err == nil {
		t.Fatal("a failed snapshot was reported as success")
	}
	if _, err := os.Stat(bad); !os.IsNotExist(err) {
		t.Fatalf("the failed archive was left: %v", err)
	}
}
