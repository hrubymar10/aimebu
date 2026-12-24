package worktree

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func adminEntryDirForTest(t *testing.T, root, target string) string {
	t.Helper()
	adminRoot := filepath.Join(root, ".git", "worktrees")
	entries, err := os.ReadDir(adminRoot)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Clean(filepath.Join(target, ".git"))
	for _, entry := range entries {
		dir := filepath.Join(adminRoot, entry.Name())
		data, err := os.ReadFile(filepath.Join(dir, "gitdir"))
		if err != nil {
			continue
		}
		recorded := strings.TrimSpace(string(data))
		if recorded == "" {
			continue
		}
		if !filepath.IsAbs(recorded) {
			recorded = filepath.Join(dir, recorded)
		}
		if filepath.Clean(recorded) == want {
			return dir
		}
	}
	t.Fatalf("no Git worktree admin entry records %s", want)
	return ""
}

func TestRemoveLeavesNoRegistrationAndNoHiddenTrash(t *testing.T) {
	root := repoFixture(t)
	item, err := Ensure(context.Background(), root, "room_atomic", "")
	if err != nil {
		t.Fatal(err)
	}
	admin := adminEntryDirForTest(t, root, item.Path)
	removed, err := Remove(context.Background(), root, "room_atomic", item.BaseRef, false)
	if err != nil || removed.State != "removed" {
		t.Fatalf("remove=%+v err=%v", removed, err)
	}
	if _, err := os.Lstat(item.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("worktree path still exists: %v", err)
	}
	if _, err := os.Lstat(admin); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("worktree admin entry still exists: %v", err)
	}
	if listed := gitIn(t, root, "worktree", "list", "--porcelain"); strings.Contains(listed, item.Path) {
		t.Fatalf("worktree still listed:\n%s", listed)
	}
	entries, err := os.ReadDir(filepath.Join(root, ".aimebu", "worktrees"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".trash-") {
			t.Fatalf("successful removal left hidden trash %q", entry.Name())
		}
	}
}

func TestRemoveAllFailureAfterRenameLeavesOnlyHiddenTrash(t *testing.T) {
	root := repoFixture(t)
	item, err := Ensure(context.Background(), root, "room_trash_fail", "")
	if err != nil {
		t.Fatal(err)
	}
	admin := adminEntryDirForTest(t, root, item.Path)
	orig := removeAll
	removeAll = func(path string) error {
		if strings.HasPrefix(filepath.Base(path), ".trash-") {
			return errors.New("injected trash removal failure")
		}
		return os.RemoveAll(path)
	}
	t.Cleanup(func() { removeAll = orig })
	_, err = Remove(context.Background(), root, "room_trash_fail", item.BaseRef, true)
	if err == nil {
		t.Fatal("removal reported success although hidden trash deletion failed")
	}
	if code := testWorktreeErrorCode(err); code != "worktree_remove_failed" {
		t.Fatalf("error=%v code=%q, want worktree_remove_failed", err, code)
	}
	if _, err := os.Lstat(item.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("original worktree path is visible after failed trash deletion: %v", err)
	}
	if _, err := os.Lstat(admin); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("registration remains after moving the worktree aside: %v", err)
	}
	entries, err := os.ReadDir(filepath.Join(root, ".aimebu", "worktrees"))
	if err != nil {
		t.Fatal(err)
	}
	trash := ""
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".trash-") {
			if trash != "" {
				t.Fatalf("multiple hidden trash entries left: %v", entries)
			}
			trash = filepath.Join(root, ".aimebu", "worktrees", entry.Name())
		}
	}
	if trash == "" {
		t.Fatal("failed trash deletion left no hidden trash for retry")
	}
	if _, err := os.Stat(filepath.Join(trash, "tracked.txt")); err != nil {
		t.Fatalf("hidden trash does not hold the whole worktree: %v", err)
	}
	orphans, err := ListOrphans(context.Background(), root, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, orphan := range orphans {
		if strings.HasPrefix(orphan.Name, ".trash-") {
			t.Fatalf("hidden trash listed as an orphan: %+v", orphan)
		}
	}
}

func TestStaleRegistrationOutsideWorktreesIsRefusedByForceRemoval(t *testing.T) {
	t.Run("room", func(t *testing.T) {
		root := repoFixture(t)
		item, err := Ensure(context.Background(), root, "room_outside_reg", "")
		if err != nil {
			t.Fatal(err)
		}
		admin := adminEntryDirForTest(t, root, item.Path)
		outside := filepath.Join(t.TempDir(), "outside", ".git")
		if err := os.WriteFile(filepath.Join(admin, "gitdir"), []byte(outside+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		_, err = Remove(context.Background(), root, "room_outside_reg", item.BaseRef, true)
		if code := testWorktreeErrorCode(err); code != "unsafe_path" {
			t.Fatalf("Remove error=%v code=%q, want unsafe_path", err, code)
		}
		if _, err := os.Stat(item.Path); err != nil {
			t.Fatalf("worktree changed despite an outside admin gitdir: %v", err)
		}
		if _, err := os.Stat(admin); err != nil {
			t.Fatalf("outside admin entry was touched: %v", err)
		}
	})
	t.Run("orphan", func(t *testing.T) {
		root := repoFixture(t)
		ctx := context.Background()
		worktreeRoot := filepath.Join(root, ".aimebu", "worktrees")
		orphan := filepath.Join(worktreeRoot, "tampered_orphan")
		gitIn(t, root, "worktree", "add", "-q", "-b", "tampered_orphan_branch", orphan, "HEAD")
		admin := adminEntryDirForTest(t, root, orphan)
		outside := filepath.Join(t.TempDir(), "outside", ".git")
		if err := os.WriteFile(filepath.Join(admin, "gitdir"), []byte(outside+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		_, err := RemoveOrphan(ctx, root, orphan, true)
		if code := testWorktreeErrorCode(err); code != "unsafe_path" {
			t.Fatalf("RemoveOrphan error=%v code=%q, want unsafe_path", err, code)
		}
		if _, err := os.Stat(orphan); err != nil {
			t.Fatalf("orphan changed despite an outside admin gitdir: %v", err)
		}
		if _, err := os.Stat(admin); err != nil {
			t.Fatalf("outside admin entry was touched: %v", err)
		}
	})
}

func TestPruneFallbackRefusesOutsideStaleRegistration(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	outside := filepath.Join(root, "outside")
	gitIn(t, root, "worktree", "add", "-q", "-b", "outside_stale_branch", outside, "HEAD")
	outsideAdmin := adminEntryDirForTest(t, root, outside)
	if err := os.RemoveAll(outside); err != nil {
		t.Fatal(err)
	}
	worktreeRoot := filepath.Join(root, ".aimebu", "worktrees")
	leftover := filepath.Join(worktreeRoot, "leftover")
	if err := os.MkdirAll(leftover, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(leftover, "file.txt"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	_, err := RemoveOrphan(ctx, root, leftover, true)
	if code := testWorktreeErrorCode(err); code != "unsafe_path" {
		t.Fatalf("RemoveOrphan error=%v code=%q, want unsafe_path", err, code)
	}
	if _, err := os.Stat(leftover); err != nil {
		t.Fatalf("leftover changed despite an outside prunable registration: %v", err)
	}
	if _, err := os.Stat(outsideAdmin); err != nil {
		t.Fatalf("outside registration was pruned: %v", err)
	}
}

func TestPruneFallbackCleansInRepoStaleRegistration(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	worktreeRoot := filepath.Join(root, ".aimebu", "worktrees")
	ghost := filepath.Join(worktreeRoot, "ghost")
	gitIn(t, root, "worktree", "add", "-q", "-b", "ghost_branch", ghost, "HEAD")
	ghostAdmin := adminEntryDirForTest(t, root, ghost)
	if err := os.RemoveAll(ghost); err != nil {
		t.Fatal(err)
	}
	leftover := filepath.Join(worktreeRoot, "leftover")
	if err := os.MkdirAll(leftover, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(leftover, "file.txt"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	removed, err := RemoveOrphan(ctx, root, leftover, true)
	if err != nil || removed.State != "removed" {
		t.Fatalf("RemoveOrphan=%+v err=%v", removed, err)
	}
	if _, err := os.Lstat(leftover); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("leftover still exists: %v", err)
	}
	if _, err := os.Lstat(ghostAdmin); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("in-repo stale registration was not pruned: %v", err)
	}
}

func TestListOrphansSkipsReservedTrashAndRemovalRefusesIt(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	worktreeRoot := filepath.Join(root, ".aimebu", "worktrees")
	trash := filepath.Join(worktreeRoot, ".trash-reserved")
	if err := os.MkdirAll(trash, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(trash, "file.txt"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	orphans, err := ListOrphans(ctx, root, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, orphan := range orphans {
		if strings.HasPrefix(orphan.Name, ".trash-") || orphan.Path == trash {
			t.Fatalf("reserved trash listed as orphan: %+v", orphan)
		}
	}
	_, err = RemoveOrphan(ctx, root, trash, true)
	if code := testWorktreeErrorCode(err); code != "unsafe_path" {
		t.Fatalf("RemoveOrphan on trash error=%v code=%q, want unsafe_path", err, code)
	}
	if _, err := os.Stat(filepath.Join(trash, "file.txt")); err != nil {
		t.Fatalf("reserved trash was changed: %v", err)
	}
}

func TestRemoveWithRelativeWorktreePaths(t *testing.T) {
	for _, tc := range []struct {
		name  string
		force bool
	}{
		{"no force", false},
		{"force", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := repoFixture(t)
			ctx := context.Background()
			gitIn(t, root, "config", "worktree.useRelativePaths", "true")
			item, err := Ensure(ctx, root, "room_relative", "")
			if err != nil {
				t.Fatal(err)
			}
			admin := adminEntryDirForTest(t, root, item.Path)
			data, err := os.ReadFile(filepath.Join(admin, "gitdir"))
			if err != nil {
				t.Fatal(err)
			}
			if filepath.IsAbs(strings.TrimSpace(string(data))) {
				t.Fatalf("admin gitdir is absolute despite worktree.useRelativePaths=true: %q", data)
			}
			removed, err := Remove(ctx, root, "room_relative", item.BaseRef, tc.force)
			if err != nil || removed.State != "removed" {
				t.Fatalf("Remove=%+v err=%v", removed, err)
			}
			if _, err := os.Lstat(item.Path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("worktree path still exists: %v", err)
			}
			if _, err := os.Lstat(admin); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("worktree admin entry still exists: %v", err)
			}
		})
	}
}

func TestRemoveRefusesLockedWorktreeForEveryForceMode(t *testing.T) {
	for _, tc := range []struct {
		name  string
		force bool
	}{
		{"no force", false},
		{"force", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := repoFixture(t)
			ctx := context.Background()
			item, err := Ensure(ctx, root, "room_locked", "")
			if err != nil {
				t.Fatal(err)
			}
			gitIn(t, root, "worktree", "lock", "--reason", "test lock", item.Path)
			admin := adminEntryDirForTest(t, root, item.Path)
			_, err = Remove(ctx, root, "room_locked", item.BaseRef, tc.force)
			if code := testWorktreeErrorCode(err); code != "worktree_remove_failed" {
				t.Fatalf("Remove error=%v code=%q, want worktree_remove_failed", err, code)
			}
			if !strings.Contains(err.Error(), "locked") {
				t.Fatalf("error does not mention locked: %v", err)
			}
			if _, err := os.Stat(filepath.Join(item.Path, "tracked.txt")); err != nil {
				t.Fatalf("locked worktree target was touched: %v", err)
			}
			if _, err := os.Stat(filepath.Join(admin, "locked")); err != nil {
				t.Fatalf("locked admin marker was touched: %v", err)
			}
			if listed := gitIn(t, root, "worktree", "list", "--porcelain"); !strings.Contains(listed, item.Path) {
				t.Fatalf("locked worktree is no longer registered: %s", listed)
			}
		})
	}
	t.Run("orphan force", func(t *testing.T) {
		root := repoFixture(t)
		ctx := context.Background()
		item, err := Ensure(ctx, root, "room_locked_orphan", "")
		if err != nil {
			t.Fatal(err)
		}
		gitIn(t, root, "worktree", "lock", "--reason", "test lock", item.Path)
		admin := adminEntryDirForTest(t, root, item.Path)
		_, err = RemoveOrphan(ctx, root, item.Path, true)
		if code := testWorktreeErrorCode(err); code != "worktree_remove_failed" {
			t.Fatalf("RemoveOrphan error=%v code=%q, want worktree_remove_failed", err, code)
		}
		if _, err := os.Stat(filepath.Join(item.Path, "tracked.txt")); err != nil {
			t.Fatalf("locked orphan target was touched: %v", err)
		}
		if _, err := os.Stat(admin); err != nil {
			t.Fatalf("locked orphan admin entry was touched: %v", err)
		}
	})
}

func TestForceOrphanRemovalRefusesGitdirPointerOutsideRepo(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	worktreeRoot := filepath.Join(root, ".aimebu", "worktrees")
	target := filepath.Join(worktreeRoot, "foreign_pointer")
	if err := os.MkdirAll(target, 0700); err != nil {
		t.Fatal(err)
	}
	outsideAdmin := filepath.Join(t.TempDir(), "other", ".git", "worktrees", "other")
	if err := os.MkdirAll(outsideAdmin, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, ".git"), []byte("gitdir: "+outsideAdmin+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "work.txt"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	_, err := RemoveOrphan(ctx, root, target, true)
	if code := testWorktreeErrorCode(err); code != "unsafe_path" {
		t.Fatalf("RemoveOrphan error=%v code=%q, want unsafe_path", err, code)
	}
	if _, err := os.Stat(filepath.Join(target, "work.txt")); err != nil {
		t.Fatalf("target with a foreign .git pointer was touched: %v", err)
	}
}

// A hidden trash left behind when its deletion failed is swept by the next worktree operation; the failure of the sweep itself
// never fails that operation.
func TestLeftoverTrashIsSweptOnNextWorktreeOperation(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	item, err := Ensure(ctx, root, "room_trash_sweep", "")
	if err != nil {
		t.Fatal(err)
	}
	trashRoot := filepath.Join(root, ".aimebu", "worktrees")
	orig := removeAll
	failures := 2 // removeTree tries removeAll once and once again after forceWritable
	removeAll = func(path string) error {
		if strings.HasPrefix(filepath.Base(path), ".trash-") && failures > 0 {
			failures--
			return errors.New("injected trash removal failure")
		}
		return orig(path)
	}
	t.Cleanup(func() { removeAll = orig })
	_, err = Remove(ctx, root, "room_trash_sweep", item.BaseRef, true)
	if code := testWorktreeErrorCode(err); code != "worktree_remove_failed" {
		t.Fatalf("first removal error=%v code=%q, want worktree_remove_failed", err, code)
	}
	leftover := ""
	entries, err := os.ReadDir(trashRoot)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".trash-") {
			leftover = filepath.Join(trashRoot, entry.Name())
		}
	}
	if leftover == "" {
		t.Fatal("failed trash deletion left no hidden trash to sweep")
	}
	// The next operation (removing the now-visible-missing room worktree) sweeps the leftover trash first.
	second, err := Remove(ctx, root, "room_trash_sweep", item.BaseRef, true)
	if err != nil || second.State != "removed" {
		t.Fatalf("second removal=%+v err=%v", second, err)
	}
	if _, err := os.Lstat(leftover); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("leftover trash survived the next operation: %v", err)
	}
}

func TestLeftoverTrashNamedByLiveOperationMarkerIsSkipped(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	trashRoot := filepath.Join(root, ".aimebu", "worktrees")
	trash := filepath.Join(trashRoot, ".trash-0123456789abcdef0123456789abcdef")
	if err := os.MkdirAll(trash, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(trash, "file.txt"), []byte("keep\\n"), 0600); err != nil {
		t.Fatal(err)
	}
	markerPath := writeTestOperationMarker(t, root, "remove", trash, os.Getpid(), currentProcessStartString(t), "live-trash")
	if _, err := Ensure(ctx, root, "room_trash_live", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(trash, "file.txt")); err != nil {
		t.Fatalf("trash named by a live operation marker was swept: %v", err)
	}
	if err := os.Remove(markerPath); err != nil {
		t.Fatal(err)
	}
	if _, err := Ensure(ctx, root, "room_trash_live", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(trash); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("trash was not swept after its live marker went away: %v", err)
	}
}
