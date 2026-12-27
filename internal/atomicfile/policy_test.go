package atomicfile

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
)

// TestRemoveFollowsTheSymlinkChain removes the file a link resolves to and
// leaves the link: a clear of a live credential that is itself a symlink must
// not cut the harness's view of the path, and a second remove of the now
// dangling link is a no-op.
func TestRemoveFollowsTheSymlinkChain(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "real.json")
	link := filepath.Join(dir, "link.json")
	if err := os.WriteFile(target, []byte("live"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	snap, err := Take(link)
	if err != nil {
		t.Fatal(err)
	}
	if err := Remove(link, snap, RemoveOptions{FollowSymlinks: true}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(link)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the link did not survive the removal: %v %v", info, err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("the resolved target was not removed: %v", err)
	}
	// The dangling link is a successful no-op, twice.
	if err := Remove(link, snap, RemoveOptions{FollowSymlinks: true}); err != nil {
		t.Fatalf("Remove of a dangling link = %v", err)
	}
	if err := Remove(link, snap, RemoveOptions{FollowSymlinks: true}); err != nil {
		t.Fatalf("a second Remove of a dangling link = %v", err)
	}
	// A path with no link and no file is a no-op too.
	if err := Remove(filepath.Join(dir, "absent"), Missing(), RemoveOptions{FollowSymlinks: true}); err != nil {
		t.Fatalf("Remove of an absent path = %v", err)
	}
}

// TestRemoveFollowRefusesAChangedTarget: a clear never deletes a file it did
// inspect; a file that changed since the snapshot is left as the other writer
// left it and the conflict is reported.
func TestRemoveFollowRefusesAChangedTarget(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "real.json")
	link := filepath.Join(dir, "link.json")
	if err := os.WriteFile(target, []byte("read"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	snap, err := Take(link)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("racer"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Remove(link, snap, RemoveOptions{FollowSymlinks: true}); !errors.Is(err, ErrChanged) {
		t.Fatalf("Remove = %v, want ErrChanged", err)
	}
	if got, _ := os.ReadFile(target); string(got) != "racer" {
		t.Fatalf("the changed target was removed: %q", got)
	}
	// A file that appeared behind a link after a missing snapshot is a
	// conflict too: we snapshotted nothing, so nothing is ours to remove.
	if err := Remove(link, Missing(), RemoveOptions{FollowSymlinks: true}); !errors.Is(err, ErrChanged) {
		t.Fatalf("Remove against a missing snapshot = %v, want ErrChanged", err)
	}
	if got, _ := os.ReadFile(target); string(got) != "racer" {
		t.Fatalf("the appeared target was removed: %q", got)
	}
}

// TestRemoveFollowSyncsTheTargetDir pins the durability of the removal: the
// directory that held the resolved target is synced after it, and a directory
// sync that genuinely fails is reported even though the removal happened.
func TestRemoveFollowSyncsTheTargetDir(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real")
	link := filepath.Join(dir, "link")
	if err := os.WriteFile(real, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	snap, err := Take(link)
	if err != nil {
		t.Fatal(err)
	}
	var synced atomic.Bool
	realSyncDir := syncDir
	syncDir = func(f *os.File) error {
		synced.Store(true)
		return realSyncDir(f)
	}
	defer func() { syncDir = realSyncDir }()
	if err := Remove(link, snap, RemoveOptions{FollowSymlinks: true}); err != nil {
		t.Fatal(err)
	}
	if !synced.Load() {
		t.Fatal("the target's directory was not synced after the removal")
	}
	// A failing directory sync is reported after the removal happened.
	if err := os.WriteFile(real, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	snap, err = Take(link)
	if err != nil {
		t.Fatal(err)
	}
	syncDir = func(*os.File) error { return syscall.EIO }
	if err := Remove(link, snap, RemoveOptions{FollowSymlinks: true}); err == nil {
		t.Fatal("a failing directory sync was not reported")
	}
	if _, err := os.Stat(real); !os.IsNotExist(err) {
		t.Fatal("the removal did not happen")
	}
	syncDir = realSyncDir
}

// TestPreserveMode pins the explicit mode policy: an existing file keeps its
// mode, a new file is published at 0600, the forced policy keeps forcing, and
// naming both policies in one call is refused.
func TestPreserveMode(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a")
	if err := os.WriteFile(path, []byte("old"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := Write(path, []byte("new"), Options{PreserveMode: true}); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o640 {
		t.Fatalf("existing mode not preserved: %v %v", info, err)
	}
	fresh := filepath.Join(dir, "b")
	if err := Write(fresh, []byte("new"), Options{PreserveMode: true}); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(fresh); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("a new file is not 0600: %v %v", info, err)
	}
	if err := Write(fresh, []byte("new"), Options{Mode: 0o644}); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(fresh); err != nil || info.Mode().Perm() != 0o644 {
		t.Fatalf("forced mode ignored: %v %v", info, err)
	}
	if err := Write(filepath.Join(dir, "c"), []byte("x"), Options{Mode: 0o644, PreserveMode: true}); err == nil {
		t.Fatal("Mode and PreserveMode together were not refused")
	}
}

// TestPreserveModeKeepsTheLinkedTargetMode: the preserved mode is the one the
// file behind the link has, never the link's own (a symlink always reads as
// lrwxrwxrwx).
func TestPreserveModeKeepsTheLinkedTargetMode(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	link := filepath.Join(dir, "link")
	if err := os.WriteFile(target, []byte("old"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := Write(link, []byte("new"), Options{PreserveMode: true, FollowSymlinks: true}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(target)
	if err != nil || info.Mode().Perm() != 0o640 {
		t.Fatalf("the target's mode was not preserved: %v %v", info, err)
	}
	if li, err := os.Lstat(link); err != nil || li.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the link did not survive the write: %v %v", li, err)
	}
}

// TestWriteRefusesAFileOwnedByAnotherUser needs a foreign-owned file, which
// only a privileged test can construct; the root-run suite covers the chown
// side in TestWritePreservesOwner.
func TestWriteRefusesAFileOwnedByAnotherUser(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("constructing a foreign-owned file needs euid 0")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(path, 1234, 1234); err != nil {
		t.Fatal(err)
	}
	err := Write(path, []byte("y"), Options{})
	if err == nil || !strings.Contains(err.Error(), "owned by uid 1234") {
		t.Fatalf("a foreign owner was not refused: %v", err)
	}
	if got, _ := os.ReadFile(path); string(got) != "x" {
		t.Fatalf("the refused write changed the file: %q", got)
	}
}

// TestUpdateRebuildsFromAFreshRead: a file that changed between the read and
// the publish is re-read and the build runs again on the fresh content; a
// build that wants no write leaves the file alone; a file that keeps changing
// is abandoned with ErrChanged, never spun on.
func TestUpdateRebuildsFromAFreshRead(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	if err := os.WriteFile(path, []byte("v1"), 0o600); err != nil {
		t.Fatal(err)
	}
	var builds atomic.Int64
	published, err := Update(path, Options{}, 3, func(existing []byte, exists bool) ([]byte, bool, error) {
		builds.Add(1)
		if builds.Load() == 1 {
			_ = os.WriteFile(path, []byte("racer"), 0o600)
		}
		return []byte(string(existing) + "|next"), true, nil
	})
	if err != nil || !published {
		t.Fatalf("Update = %t, %v", published, err)
	}
	if got, _ := os.ReadFile(path); string(got) != "racer|next" {
		t.Fatalf("the rebuild did not start from the fresh read: %q", got)
	}
	if n := builds.Load(); n != 2 {
		t.Fatalf("builds = %d, want 2", n)
	}
	// A build that wants no write is a successful no-op.
	published, err = Update(path, Options{}, 3, func([]byte, bool) ([]byte, bool, error) { return nil, false, nil })
	if err != nil || published {
		t.Fatalf("a no-write build = %t, %v", published, err)
	}
	// Exhaustion: three attempts, then ErrChanged, the last racer's file left.
	var attempts atomic.Int64
	_, err = Update(path, Options{}, 3, func(existing []byte, exists bool) ([]byte, bool, error) {
		n := attempts.Add(1)
		_ = os.WriteFile(path, []byte("racer-"+string(rune('0'+n))), 0o600)
		return []byte("ours"), true, nil
	})
	if !errors.Is(err, ErrChanged) {
		t.Fatalf("an ever-changing file = %v, want ErrChanged", err)
	}
	if n := attempts.Load(); n != 3 {
		t.Fatalf("attempts = %d, want 3", n)
	}
	if got, _ := os.ReadFile(path); string(got) != "racer-3" {
		t.Fatalf("the last racer's file was not left alone: %q", got)
	}
	// No-retry caller: one attempt only.
	var once atomic.Int64
	_, err = Update(path, Options{}, 1, func(existing []byte, exists bool) ([]byte, bool, error) {
		once.Add(1)
		_ = os.WriteFile(path, []byte("changed-again"), 0o600)
		return []byte("ours"), true, nil
	})
	if !errors.Is(err, ErrChanged) || once.Load() != 1 {
		t.Fatalf("attempts 1 = %v after %d builds, want one attempt and ErrChanged", err, once.Load())
	}
}

// TestRepairMode fixes an existing file's mode through its link, refuses a
// file whose content changed, and reports a missing file as changed so the
// caller republishes instead.
func TestRepairMode(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	link := filepath.Join(dir, "link")
	if err := os.WriteFile(target, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	snap, err := Take(link)
	if err != nil {
		t.Fatal(err)
	}
	if err := RepairMode(link, snap, 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(target)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("the mode was not fixed: %v %v", info, err)
	}
	if li, err := os.Lstat(link); err != nil || li.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the link did not survive the repair: %v %v", li, err)
	}
	// A file that changed since the snapshot is refused.
	if err := os.WriteFile(target, []byte("racer"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RepairMode(link, snap, 0o600); !errors.Is(err, ErrChanged) {
		t.Fatalf("RepairMode = %v, want ErrChanged", err)
	}
	// A vanished file is a change too: the caller publishes instead.
	snap, err = Take(link)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if err := RepairMode(link, snap, 0o600); !errors.Is(err, ErrChanged) {
		t.Fatalf("RepairMode of a vanished file = %v, want ErrChanged", err)
	}
}

// crashChildMarker marks the child process of
// TestWriteSurvivesACrashBeforeTheRename.
const crashChildMarker = "AIMEBU_TEST_ATOMICFILE_CRASH"

// TestWriteSurvivesACrashBeforeTheRename runs the test binary as a
// subprocess that dies between the temp file's completion and the rename: the
// target keeps its old content, the temp file is left behind, and a later
// write of the same path still works and cleans up.
func TestWriteSurvivesACrashBeforeTheRename(t *testing.T) {
	if os.Getenv(crashChildMarker) == "1" {
		dir := t.TempDir()
		path := filepath.Join(dir, "state.json")
		if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
			os.Exit(3)
		}
		beforeRenameHook = func() { os.Exit(1) }
		if err := Write(path, []byte("new"), Options{}); err == nil {
			os.Exit(4)
		}
		os.Exit(5)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := os.Args[0]
	out, err := runCrashChild(cmd, t)
	if err == nil {
		t.Fatalf("the crash child exited 0: %s", out)
	}
	if got, readErr := os.ReadFile(path); readErr != nil || string(got) != "old" {
		t.Fatalf("the crashed write damaged the target: %q %v", got, readErr)
	}
	// The next write of the same path works, publishes and leaves no temp.
	if err := Write(path, []byte("new"), Options{}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); string(got) != "new" {
		t.Fatalf("the follow-up write did not publish: %q", got)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("leftover temp files after the follow-up write: %v", entries)
	}
}

// runCrashChild runs one instance of the test binary as the crash child.
func runCrashChild(binary string, t *testing.T) (string, error) {
	t.Helper()
	child := exec.Command(binary, "-test.run=TestWriteSurvivesACrashBeforeTheRename", "-test.count=1")
	child.Env = append(os.Environ(), crashChildMarker+"=1")
	out, err := child.CombinedOutput()
	return string(out), err
}
