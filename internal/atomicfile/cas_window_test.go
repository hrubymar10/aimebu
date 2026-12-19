package atomicfile

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// TestPublishRefusesAFileChangedWhileItIsWritten races the publisher from
// inside its own write: the target is replaced while the new contents are
// being written and synced. That is after the check Publish once ran at its
// start — the racer was overwritten and the publication reported success —
// and before the re-check Publish now runs right before the rename, so the
// publication must refuse with ErrChanged and leave the file the racer wrote.
func TestPublishRefusesAFileChangedWhileItIsWritten(t *testing.T) {
	path := filepath.Join(t.TempDir(), "auth.json")
	orig := []byte(`{"mode":"orig"}`)
	if err := os.WriteFile(path, orig, 0o600); err != nil {
		t.Fatal(err)
	}
	snap, err := Take(path)
	if err != nil {
		t.Fatal(err)
	}
	racer := []byte(`{"mode":"racer"}`)
	realSync := syncFile
	syncFile = func(f *os.File) error {
		if err := realSync(f); err != nil {
			return err
		}
		return os.WriteFile(path, racer, 0o600)
	}
	defer func() { syncFile = realSync }()
	err = Publish(path, snap, []byte(`{"mode":"new"}`), Options{})
	if !errors.Is(err, ErrChanged) {
		t.Fatalf("Publish = %v, want ErrChanged", err)
	}
	got, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if !bytes.Equal(got, racer) {
		t.Fatalf("the file the racer wrote was overwritten:\n%s", got)
	}
}
