package atomicfile

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

func TestMain(m *testing.M) { testenv.Main(m) }

// seamState records what the seams saw, in order.
type seamState struct {
	events []string
	tmps   []string
	dirErr error // syncDir fails with this error
}

func (s *seamState) install() func() {
	origSyncFile, origSyncDir, origRename := syncFile, syncDir, rename
	syncFile = func(f *os.File) error {
		s.events = append(s.events, "file-sync "+f.Name())
		return nil
	}
	syncDir = func(f *os.File) error {
		if s.dirErr != nil {
			return s.dirErr
		}
		s.events = append(s.events, "dir-sync "+f.Name())
		return nil
	}
	rename = func(from, to string) error {
		s.events = append(s.events, "rename "+from+" -> "+to)
		s.tmps = append(s.tmps, from)
		return os.Rename(from, to)
	}
	return func() { syncFile, syncDir, rename = origSyncFile, origSyncDir, origRename }
}

func write(t *testing.T, path string, data []byte, opts Options) error {
	t.Helper()
	return Write(path, data, opts)
}

// TestWriteSyncsFileBeforeRenameAndDirAfter pins the durability order: the
// temp file is synced before the rename publishes it and the parent directory
// is synced after, and a directory sync that genuinely fails is reported even
// though the publication already happened.
func TestWriteSyncsFileBeforeRenameAndDirAfter(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")

	st := &seamState{}
	restore := st.install()
	defer restore()
	if err := write(t, path, []byte("one"), Options{}); err != nil {
		t.Fatal(err)
	}
	if err := write(t, path, []byte("one-more"), Options{}); err != nil {
		t.Fatal(err)
	}
	if len(st.events) != 6 {
		t.Fatalf("want file-sync, rename, dir-sync twice, in order, got %v", st.events)
	}
	if !strings.HasPrefix(st.events[0], "file-sync "+dir+"/.") {
		t.Fatalf("file sync did not cover the temp file: %v", st.events[0])
	}
	if !strings.Contains(st.events[1], "-> "+path) {
		t.Fatalf("rename did not target the file: %v", st.events[1])
	}
	if !strings.HasPrefix(st.events[2], "dir-sync "+dir) {
		t.Fatalf("directory sync did not cover the parent: %v", st.events[2])
	}
	// A temp file lives in the target's own directory and matches the
	// reserved pattern; two writes never share a name.
	for _, tmp := range st.tmps {
		if filepath.Dir(tmp) != dir {
			t.Fatalf("temp %s is outside the target directory %s", tmp, dir)
		}
		base := filepath.Base(tmp)
		if !strings.HasPrefix(base, ".state.json.") || !strings.HasSuffix(base, ".tmp") {
			t.Fatalf("temp name %s does not match .state.json.*.tmp", base)
		}
	}
	if len(st.tmps) < 2 || st.tmps[0] == st.tmps[len(st.tmps)-1] {
		t.Fatalf("temp names are not unique: %v", st.tmps)
	}
	if raw, err := os.ReadFile(path); err != nil || string(raw) != "one-more" {
		t.Fatalf("published file: %q %v", raw, err)
	}

	st2 := &seamState{dirErr: syscall.ENOSYS}
	restore2 := st2.install()
	defer restore2()
	if err := write(t, path, []byte("two"), Options{}); err == nil {
		t.Fatal("a failing directory sync must be reported")
	}
	if raw, err := os.ReadFile(path); err != nil || string(raw) != "two" {
		t.Fatalf("after a late directory-sync failure the publication must stand: %q %v", raw, err)
	}
}

// TestWriteCleansTempOnError removes the temp file on every failure before the
// rename, including a file sync that failed.
func TestWriteCleansTempOnError(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")

	origSyncFile := syncFile
	syncFile = func(*os.File) error { return syscall.EIO }
	if err := write(t, path, []byte("x"), Options{}); err == nil {
		t.Fatal("a failing file sync must abort the write")
	}
	syncFile = origSyncFile
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a failed write must not publish: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".tmp") {
			t.Fatalf("temp %s survived a failed write", entry.Name())
		}
	}
}

// TestFollowReplacesTargetAndKeepsLink pins the Follow policy: a write to a
// path that is a symlink updates the file behind it and leaves the link
// exactly as it was.
func TestFollowReplacesTargetAndKeepsLink(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(dir, "state.json")
	target := filepath.Join(dir, "state.real.json")
	if err := os.WriteFile(target, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("state.real.json", link); err != nil {
		t.Fatal(err)
	}
	if err := write(t, link, []byte("new"), Options{FollowSymlinks: true}); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("link did not survive: %v %v", fi, err)
	}
	if got, err := os.Readlink(link); err != nil || got != "state.real.json" {
		t.Fatalf("link text changed: %q %v", got, err)
	}
	raw, err := os.ReadFile(target)
	if err != nil || string(raw) != "new" {
		t.Fatalf("target behind the link: %q %v", raw, err)
	}
}

// TestFollowCreatesDanglingTarget pins the dangling-link case: the file
// appears at the missing target and the link stays a link.
func TestFollowCreatesDanglingTarget(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(dir, "state.json")
	if err := os.Symlink("state.missing.json", link); err != nil {
		t.Fatal(err)
	}
	if err := write(t, link, []byte("new"), Options{FollowSymlinks: true}); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("link did not survive: %v %v", fi, err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "state.missing.json"))
	if err != nil || string(raw) != "new" {
		t.Fatalf("target the dangling link points at: %q %v", raw, err)
	}
}

// TestFollowRefusesMissingOutsideTree pins the guard against creating
// arbitrary directories: a dangling link whose target directory is missing is
// an error, not a directory tree creation.
func TestFollowRefusesMissingOutsideTree(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(dir, "state.json")
	if err := os.Symlink(filepath.Join(dir, "absent", "state.json"), link); err != nil {
		t.Fatal(err)
	}
	if err := write(t, link, []byte("new"), Options{FollowSymlinks: true}); err == nil {
		t.Fatal("a dangling target with a missing directory must fail")
	}
	if _, err := os.Stat(filepath.Join(dir, "absent")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the write created a directory outside the configured path: %v", err)
	}
}

// TestFollowChainAndLoop covers a chain of relative links resolving to the
// real target and the hop bound: a link loop errors with ELOOP and publishes
// nothing.
func TestFollowChainAndLoop(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "real.json")
	if err := os.WriteFile(target, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	prev := "real.json"
	for i := 2; i >= 0; i-- {
		link := filepath.Join(dir, "l"+string(rune('0'+i)))
		if err := os.Symlink(prev, link); err != nil {
			t.Fatal(err)
		}
		prev = "l" + string(rune('0'+i))
	}
	entry := filepath.Join(dir, "state.json")
	if err := os.Symlink(prev, entry); err != nil {
		t.Fatal(err)
	}
	if err := write(t, entry, []byte("new"), Options{FollowSymlinks: true}); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(target); err != nil || string(raw) != "new" {
		t.Fatalf("chain did not reach the real target: %q %v", raw, err)
	}

	// A loop of more than the bound links must fail with ELOOP and leave
	// every link as it was.
	loopDir := t.TempDir()
	const loopLen = maxSymlinkHops + 5
	for i := 0; i < loopLen; i++ {
		name := filepath.Join(loopDir, "l"+strconv.Itoa(i))
		next := "l" + strconv.Itoa((i+1)%loopLen)
		if err := os.Symlink(next, name); err != nil {
			t.Fatal(err)
		}
	}
	loopEntry := filepath.Join(loopDir, "state.json")
	if err := os.Symlink("l0", loopEntry); err != nil {
		t.Fatal(err)
	}
	err := write(t, loopEntry, []byte("new"), Options{FollowSymlinks: true})
	if !errors.Is(err, syscall.ELOOP) {
		t.Fatalf("link loop: want ELOOP, got %v", err)
	}
	if _, statErr := os.Lstat(filepath.Join(loopDir, ".state.json.0.tmp")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("a failed resolution must publish nothing: %v", statErr)
	}
	if fi, err := os.Lstat(loopEntry); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("loop entry changed: %v %v", fi, err)
	}
}

// TestReplaceReplacesFinalSymlink pins the Replace policy: the rename replaces
// a final symlink itself and never the file behind it, while symlinks in the
// parent are still resolved.
func TestReplaceReplacesFinalSymlink(t *testing.T) {
	dir := t.TempDir()
	real := t.TempDir() // the parent is reached through a symlink
	if err := os.Symlink(real, filepath.Join(dir, "elsewhere")); err != nil {
		t.Fatal(err)
	}
	// The final component is itself a symlink to another file in the same
	// real directory.
	link := filepath.Join(dir, "elsewhere", "cred.json")
	behind := filepath.Join(real, "somewhere-else.json")
	if err := os.WriteFile(behind, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("somewhere-else.json", filepath.Join(real, "cred.json")); err != nil {
		t.Fatal(err)
	}
	if err := write(t, link, []byte("new"), Options{FollowSymlinks: false}); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("final symlink was not replaced by a regular file: %v %v", fi, err)
	}
	if raw, err := os.ReadFile(link); err != nil || string(raw) != "new" {
		t.Fatalf("replaced file: %q %v", raw, err)
	}
	if raw, err := os.ReadFile(behind); err != nil || string(raw) != "old" {
		t.Fatalf("the file behind the replaced symlink must be untouched: %q %v", raw, err)
	}
}

// TestWriteModes pins the default mode and an explicit one; the mode is set
// before publication, so the visible file never carries another mode.
func TestWriteModes(t *testing.T) {
	dir := t.TempDir()
	if err := write(t, filepath.Join(dir, "a"), []byte("x"), Options{}); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(filepath.Join(dir, "a")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("default mode: %v %v", fi, err)
	}
	if err := write(t, filepath.Join(dir, "b"), []byte("x"), Options{Mode: 0o644}); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(filepath.Join(dir, "b")); err != nil || fi.Mode().Perm() != 0o644 {
		t.Fatalf("explicit mode: %v %v", fi, err)
	}
}

// TestWritePreservesOwner keeps the replaced file's owner when running as
// root; unprivileged runs skip it, the chown would fail.
func TestWritePreservesOwner(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("owner preservation needs euid 0")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	if err := write(t, path, []byte("x"), Options{}); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(path, 1234, 1234); err != nil {
		t.Fatal(err)
	}
	if err := write(t, path, []byte("y"), Options{}); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if sys, ok := st.Sys().(*syscall.Stat_t); !ok || sys.Uid != 1234 || sys.Gid != 1234 {
		t.Fatalf("replacement lost the owner: %+v", st.Sys())
	}
}

// TestWriteCreatesParentDirs lets Write make the configured path's own parent,
// and no more: a caller may hand it a path two levels deep.
func TestWriteCreatesParentDirs(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "nested", "state.json")
	if err := write(t, path, []byte("x"), Options{}); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(path); err != nil || string(raw) != "x" {
		t.Fatalf("nested write: %q %v", raw, err)
	}
}
