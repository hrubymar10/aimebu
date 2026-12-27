package atomicfile

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestTakeCapturesExistenceAndContents(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing")
	got, err := Take(missing)
	if err != nil || got != Missing() {
		t.Fatalf("missing file: (%v, %+v), want zero snapshot", err, got)
	}
	path := filepath.Join(dir, "file")
	if err := os.WriteFile(path, []byte("one"), 0o600); err != nil {
		t.Fatal(err)
	}
	one, err := Take(path)
	if err != nil || !one.exists {
		t.Fatalf("take: (%v, %+v)", err, one)
	}
	again, err := Take(path)
	if err != nil || one != again {
		t.Fatalf("the same contents must capture the same snapshot: %+v vs %+v", one, again)
	}
	if err := os.WriteFile(path, []byte("two"), 0o600); err != nil {
		t.Fatal(err)
	}
	two, err := Take(path)
	if err != nil || one == two {
		t.Fatal("changed contents must change the snapshot")
	}
	// A mode change alone does not change the signal.
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	relaxed, err := Take(path)
	if err != nil || relaxed != two {
		t.Fatal("the mode is not part of the change signal")
	}
}

func TestPublishRefusesAChangedFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "file")
	if err := os.WriteFile(path, []byte("read"), 0o600); err != nil {
		t.Fatal(err)
	}
	snap, err := Take(path)
	if err != nil {
		t.Fatal(err)
	}
	// Another writer replaces the file after it was read.
	if err := os.WriteFile(path, []byte("racer"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Publish(path, snap, []byte("ours"), Options{}); !errors.Is(err, ErrChanged) {
		t.Fatalf("Publish = %v, want ErrChanged", err)
	}
	if got, _ := os.ReadFile(path); string(got) != "racer" {
		t.Fatalf("the racer's file was clobbered: %q", got)
	}
	// After a re-read the same call succeeds.
	snap, err = Take(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := Publish(path, snap, []byte("ours"), Options{}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); string(got) != "ours" {
		t.Fatalf("the matching publish did not land: %q", got)
	}
}

func TestPublishRefusesAFileChangedJustBeforeTheRename(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "file")
	if err := os.WriteFile(path, []byte("read"), 0o600); err != nil {
		t.Fatal(err)
	}
	snap, err := Take(path)
	if err != nil {
		t.Fatal(err)
	}
	// The seam places the racer in the last window before the guarded
	// re-check: after the temp file is written, synced and closed, before the
	// snapshot is verified again and the rename runs.
	racerWritten := false
	beforeRenameHook = func() {
		racerWritten = true
		if err := os.WriteFile(path, []byte("racer"), 0o600); err != nil {
			t.Error(err)
		}
	}
	defer func() { beforeRenameHook = nil }()
	if err := Publish(path, snap, []byte("ours"), Options{}); !errors.Is(err, ErrChanged) {
		t.Fatalf("Publish = %v, want ErrChanged", err)
	}
	if !racerWritten {
		t.Fatal("the seam did not run before the rename")
	}
	if got, _ := os.ReadFile(path); string(got) != "racer" {
		t.Fatalf("the racer's file was clobbered: %q", got)
	}
	// Without the hook, and from a fresh snapshot, the same publish lands.
	beforeRenameHook = nil
	snap, err = Take(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := Publish(path, snap, []byte("ours"), Options{}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); string(got) != "ours" {
		t.Fatalf("the matching publish did not land: %q", got)
	}
}

func TestPublishRefusesAFileThatAppearedOrVanished(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "file")
	// A file that appeared where none was read is a change: the snapshot was
	// taken while the path was empty, the file exists by the time we publish.
	if err := os.WriteFile(path, []byte("racer"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Publish(path, Missing(), []byte("ours"), Options{}); !errors.Is(err, ErrChanged) {
		t.Fatalf("Publish over an appeared file = %v, want ErrChanged", err)
	}
	if got, _ := os.ReadFile(path); string(got) != "racer" {
		t.Fatalf("the appeared file was replaced: %q", got)
	}
	// A file that vanished after it was read is a change too.
	if err := os.WriteFile(path, []byte("read"), 0o600); err != nil {
		t.Fatal(err)
	}
	snap, err := Take(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := Publish(path, snap, []byte("ours"), Options{}); !errors.Is(err, ErrChanged) {
		t.Fatalf("Publish over a vanished file = %v, want ErrChanged", err)
	}
}

func TestRemoveRefusesAChangedFileAndAcceptsTheMatch(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "file")
	if err := os.WriteFile(path, []byte("read"), 0o600); err != nil {
		t.Fatal(err)
	}
	snap, err := Take(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("racer"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Remove(path, snap, RemoveOptions{}); !errors.Is(err, ErrChanged) {
		t.Fatalf("Remove = %v, want ErrChanged", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the changed file was removed: %v", err)
	}
	snap, err = Take(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := Remove(path, snap, RemoveOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("the matching file was not removed: %v", err)
	}
	// Removing against the missing snapshot is a no-op, twice.
	if err := Remove(path, Missing(), RemoveOptions{}); err != nil {
		t.Fatalf("Remove of an already missing file = %v", err)
	}
	if err := Remove(path, Missing(), RemoveOptions{}); err != nil {
		t.Fatalf("a second Remove of a missing file = %v", err)
	}
}

func TestPublishKeepsTheSymlinkPoliciesOfWrite(t *testing.T) {
	dir := t.TempDir()
	// Replace: a final symlink is replaced, not followed.
	link := filepath.Join(dir, "link")
	behind := filepath.Join(dir, "behind")
	if err := os.WriteFile(behind, []byte("read"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(behind, link); err != nil {
		t.Fatal(err)
	}
	snap, err := Take(link)
	if err != nil {
		t.Fatal(err)
	}
	if err := Publish(link, snap, []byte("ours"), Options{}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(link)
	if err != nil || info.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("the link was followed instead of replaced: %v %v", info, err)
	}
	if got, _ := os.ReadFile(behind); string(got) != "read" {
		t.Fatalf("the file behind the link was modified: %q", got)
	}
	// Follow: the file behind a fresh link is replaced, the link stays.
	follow := filepath.Join(dir, "follow")
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("read"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, follow); err != nil {
		t.Fatal(err)
	}
	snap, err = Take(follow)
	if err != nil {
		t.Fatal(err)
	}
	if err := Publish(follow, snap, []byte("ours"), Options{FollowSymlinks: true}); err != nil {
		t.Fatal(err)
	}
	info, err = os.Lstat(follow)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the link was replaced: %v %v", info, err)
	}
	if got, _ := os.ReadFile(target); string(got) != "ours" {
		t.Fatalf("the file behind the link was not replaced: %q", got)
	}
}
