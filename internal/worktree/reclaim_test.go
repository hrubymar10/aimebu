package worktree

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestReclaimBuildOutputRemovesOnlyIgnoredBuildDirs(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("target\nnode_modules\nbuild\n*.log\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "src", "target"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "src", "target", "tracked.txt"), []byte("tracked\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, root, "add", ".gitignore")
	gitIn(t, root, "add", "-f", "src/target/tracked.txt")
	gitIn(t, root, "commit", "-qm", "ignore build output")
	item, err := Ensure(ctx, root, "room_reclaim", "")
	if err != nil {
		t.Fatal(err)
	}
	write := func(rel, content string) {
		t.Helper()
		path := filepath.Join(item.Path, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("target/a.bin", "12345")
	write("nested/app/node_modules/pkg.js", "abc")
	write("build/deep/f", "abcd")
	write("sub/target", "xx")
	write("other/build", "yyyy")
	write("debug.log", "zzz")
	write("untracked.txt", "keep")
	write("src/target/generated.bin", "generated")
	planned, err := ReclaimBuildOutput(ctx, item.Path, DefaultReclaimableBuildDirs, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(planned.CleanupIssues) != 0 {
		t.Fatalf("clean tree reported issues: %+v", planned.CleanupIssues)
	}
	plan := planned.Reclaimed
	if len(plan) != 3 {
		t.Fatalf("planned: %+v", plan)
	}
	var total int64
	for _, dir := range plan {
		total += dir.Bytes
		if _, err := os.Stat(dir.Path); err != nil {
			t.Fatalf("dry run removed %s: %v", dir.Path, err)
		}
	}
	if total != int64(len("12345")+len("abc")+len("abcd")) {
		t.Fatalf("planned bytes %d: %+v", total, plan)
	}
	reclaimed, err := ReclaimBuildOutput(ctx, item.Path, DefaultReclaimableBuildDirs, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(reclaimed.Reclaimed) != 3 {
		t.Fatalf("reclaimed: %+v", reclaimed.Reclaimed)
	}
	for _, rel := range []string{"target", "nested/app/node_modules", "build"} {
		if _, err := os.Stat(filepath.Join(item.Path, filepath.FromSlash(rel))); !os.IsNotExist(err) {
			t.Fatalf("%s still there: %v", rel, err)
		}
	}
	for _, rel := range []string{"sub/target", "other/build", "debug.log", "untracked.txt", "src/target/tracked.txt", "src/target/generated.bin"} {
		if _, err := os.Stat(filepath.Join(item.Path, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("%s was removed: %v", rel, err)
		}
	}
}

func TestReclaimBuildOutputHonoursCustomListAndSkipsAimebu(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("target\nnode_modules\n.aimebu/commands/\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, root, "add", ".gitignore")
	gitIn(t, root, "commit", "-qm", "ignore")
	item, err := Ensure(ctx, root, "room_custom", "")
	if err != nil {
		t.Fatal(err)
	}
	for rel, content := range map[string]string{"target/a": "aaaa", "node_modules/b": "bb", ".aimebu/commands/c": "cccc"} {
		path := filepath.Join(item.Path, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	reclaimed, err := ReclaimBuildOutput(ctx, item.Path, []string{"node_modules", ".aimebu"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(reclaimed.Reclaimed) != 1 || reclaimed.Reclaimed[0].Bytes != 2 {
		t.Fatalf("reclaimed: %+v", reclaimed.Reclaimed)
	}
	if _, err := os.Stat(filepath.Join(item.Path, "target", "a")); err != nil {
		t.Fatalf("unlisted target removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(item.Path, ".aimebu", "commands", "c")); err != nil {
		t.Fatalf("aimebu runtime removed: %v", err)
	}
}

func TestReclaimBuildOutputGuardedStopsOnOwnershipOrUse(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("target\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, root, "add", ".gitignore")
	gitIn(t, root, "commit", "-qm", "ignore")
	item, err := Ensure(ctx, root, "room_guarded", "")
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(item.Path, "target")
	if err := os.MkdirAll(target, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "a"), []byte("abc"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name         string
		inUse, owned bool
		want         string
	}{
		{"owned", false, true, "worktree_owned"},
		{"in use", true, false, "worktree_in_use"},
	} {
		_, err := ReclaimBuildOutputGuarded(ctx, item.Path, DefaultReclaimableBuildDirs, false, func(context.Context, string) (bool, bool, error) {
			return tc.inUse, tc.owned, nil
		})
		var wtErr *Error
		if !errors.As(err, &wtErr) || wtErr.Code != tc.want {
			t.Fatalf("%s: err=%v want %s", tc.name, err, tc.want)
		}
		if _, err := os.Stat(target); err != nil {
			t.Fatalf("%s: cleaned despite guard: %v", tc.name, err)
		}
	}
	reclaimed, err := ReclaimBuildOutputGuarded(ctx, item.Path, DefaultReclaimableBuildDirs, false, func(context.Context, string) (bool, bool, error) {
		return false, false, nil
	})
	if err != nil || len(reclaimed.Reclaimed) != 1 || reclaimed.Reclaimed[0].Bytes != 3 {
		t.Fatalf("guarded reclaim=%+v err=%v", reclaimed, err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("target survived guarded reclaim: %v", err)
	}
}

func TestReclaimBuildOutputKeepsTrackedDirWithIgnoredSubdir(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("build/local-data/\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "build"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "build", "x.go"), []byte("package build\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, root, "add", ".gitignore", "build/x.go")
	gitIn(t, root, "commit", "-qm", "track build source")
	item, err := Ensure(ctx, root, "room_tracked_build", "")
	if err != nil {
		t.Fatal(err)
	}
	localData := filepath.Join(item.Path, "build", "local-data")
	if err := os.MkdirAll(localData, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(localData, "keep.txt"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, dryRun := range []bool{true, false} {
		reclaimed, err := ReclaimBuildOutput(ctx, item.Path, DefaultReclaimableBuildDirs, dryRun)
		if err != nil {
			t.Fatalf("dryRun=%v: %v", dryRun, err)
		}
		if len(reclaimed.Reclaimed) != 0 {
			t.Fatalf("dryRun=%v: reclaimed %+v", dryRun, reclaimed.Reclaimed)
		}
		for _, rel := range []string{"build/x.go", "build/local-data/keep.txt"} {
			if _, err := os.Stat(filepath.Join(item.Path, filepath.FromSlash(rel))); err != nil {
				t.Fatalf("dryRun=%v: %s was removed: %v", dryRun, rel, err)
			}
		}
	}
}

func TestReclaimBuildOutputDoesNotFollowSymlinkedDir(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("target\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, root, "add", ".gitignore")
	gitIn(t, root, "commit", "-qm", "ignore target")
	item, err := Ensure(ctx, root, "room_symlink", "")
	if err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	outsideTarget := filepath.Join(outside, "target")
	if err := os.MkdirAll(outsideTarget, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outsideTarget, "keep.txt"), []byte("outside"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(item.Path, "target")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	reclaimed, err := ReclaimBuildOutput(ctx, item.Path, DefaultReclaimableBuildDirs, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(reclaimed.Reclaimed) != 0 {
		t.Fatalf("reclaimed through symlink: %+v", reclaimed.Reclaimed)
	}
	info, err := os.Lstat(link)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("symlink was changed: info=%v err=%v", info, err)
	}
	data, err := os.ReadFile(filepath.Join(outsideTarget, "keep.txt"))
	if err != nil || string(data) != "outside" {
		t.Fatalf("outside target changed: %q err=%v", data, err)
	}
}

// The reserved scratch directory .aimebu/tmp is reclaimable like build output, whatever shape git reports it in: when .aimebu
// holds a tracked file git names the ignored directory below it, and when nothing in .aimebu is tracked git collapses the whole
// directory into one entry, which the probe maps back to .aimebu/tmp. The runtime files beside it never are.
func TestReclaimBuildOutputReclaimsTheReservedTmpScratchInBothGitShapes(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	if err := os.MkdirAll(filepath.Join(root, ".aimebu"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".aimebu", "keep.txt"), []byte("tracked\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, root, "add", "-f", ".aimebu/keep.txt")
	gitIn(t, root, "commit", "-qm", "a tracked runtime file")
	item, err := Ensure(ctx, root, "room_tmp_named", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(item.Path, ".aimebu", "tmp", "gohome"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(item.Path, ".aimebu", "tmp", "gohome", "gitconfig"), []byte("cache\n"), 0600); err != nil {
		t.Fatal(err)
	}
	reclaimed, err := ReclaimBuildOutput(ctx, item.Path, DefaultReclaimableBuildDirs, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(reclaimed.Reclaimed) != 1 || filepath.Base(reclaimed.Reclaimed[0].Path) != "tmp" {
		t.Fatalf("the named .aimebu/tmp entry was not reclaimed: %+v", reclaimed.Reclaimed)
	}
	if _, statErr := os.Stat(filepath.Join(item.Path, ".aimebu", "tmp")); !os.IsNotExist(statErr) {
		t.Fatalf(".aimebu/tmp survived the reclaim: %v", statErr)
	}

	collapsed, err := Ensure(ctx, root, "room_tmp_collapsed", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(collapsed.Path, ".aimebu", "tmp", "cache"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(collapsed.Path, ".aimebu", "tmp", "cache", "blob"), []byte("cache\n"), 0600); err != nil {
		t.Fatal(err)
	}
	reclaimed, err = ReclaimBuildOutput(ctx, collapsed.Path, DefaultReclaimableBuildDirs, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(reclaimed.Reclaimed) != 1 || filepath.Base(reclaimed.Reclaimed[0].Path) != "tmp" {
		t.Fatalf("the collapsed .aimebu entry was not mapped to .aimebu/tmp: %+v", reclaimed.Reclaimed)
	}
	if _, statErr := os.Stat(filepath.Join(collapsed.Path, ".aimebu", "tmp")); !os.IsNotExist(statErr) {
		t.Fatalf(".aimebu/tmp survived the reclaim: %v", statErr)
	}
}

// A reclaim that hits a tree nobody may change (a read-only directory holding a read-only file, the Go module cache's shape)
// is not given up on: the tree is made writable once and the removal is tried again, so the candidate is reclaimed instead of
// kept with an issue.
func TestReclaimBuildOutputMakesAReadOnlyTreeRemovable(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("target/\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, root, "add", ".gitignore")
	gitIn(t, root, "commit", "-qm", "ignore the build")
	item, err := Ensure(ctx, root, "room_reclaim_ro", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(item.Path, "target", "cache"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(item.Path, "target", "cache", "dep"), []byte("dep\n"), 0400); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(item.Path, "target", "cache"), 0500); err != nil {
		t.Fatal(err)
	}
	reclaimed, err := ReclaimBuildOutput(ctx, item.Path, DefaultReclaimableBuildDirs, false)
	if err != nil {
		t.Fatalf("a read-only tree kept the candidate: %v %+v", err, reclaimed.CleanupIssues)
	}
	if len(reclaimed.Reclaimed) != 1 {
		t.Fatalf("reclaimed: %+v", reclaimed.Reclaimed)
	}
	if _, statErr := os.Stat(filepath.Join(item.Path, "target")); !os.IsNotExist(statErr) {
		t.Fatalf("target survived the reclaim: %v", statErr)
	}
}

// The shared sweep-exempt directories under .aimebu (tmp, scratch, logs) are reclaimable in both Git shapes and even when the
// project's reclaimable build directory list is empty; anything else under .aimebu, such as another agent evidence directory,
// stays untouched.
func TestReclaimBuildOutputReclaimsSharedSweepDirsInBothGitShapes(t *testing.T) {
	ctx := context.Background()
	write := func(t *testing.T, itemPath, rel, content string) {
		t.Helper()
		path := filepath.Join(itemPath, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(t *testing.T, itemPath string) {
		t.Helper()
		for _, rel := range []string{".aimebu/scratch", ".aimebu/logs", ".aimebu/tmp"} {
			if _, err := os.Stat(filepath.Join(itemPath, filepath.FromSlash(rel))); !os.IsNotExist(err) {
				t.Fatalf("%s survived the reclaim: %v", rel, err)
			}
		}
		if _, err := os.Stat(filepath.Join(itemPath, ".aimebu", "evidence", "e.txt")); err != nil {
			t.Fatalf("non-exempt .aimebu evidence was removed: %v", err)
		}
	}
	t.Run("named", func(t *testing.T) {
		root := repoFixture(t)
		if err := os.MkdirAll(filepath.Join(root, ".aimebu"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, ".aimebu", "keep.txt"), []byte("tracked\n"), 0600); err != nil {
			t.Fatal(err)
		}
		gitIn(t, root, "add", "-f", ".aimebu/keep.txt")
		gitIn(t, root, "commit", "-qm", "a tracked runtime file")
		item, err := Ensure(ctx, root, "room_sweep_dirs_named", "")
		if err != nil {
			t.Fatal(err)
		}
		write(t, item.Path, ".aimebu/scratch/s.txt", "scratch\n")
		write(t, item.Path, ".aimebu/logs/l.txt", "log\n")
		write(t, item.Path, ".aimebu/tmp/t.txt", "cache\n")
		write(t, item.Path, ".aimebu/evidence/e.txt", "keep\n")
		reclaimed, err := ReclaimBuildOutput(ctx, item.Path, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if len(reclaimed.Reclaimed) != 3 {
			t.Fatalf("named shape reclaimed=%+v issues=%+v", reclaimed.Reclaimed, reclaimed.CleanupIssues)
		}
		check(t, item.Path)
	})
	t.Run("collapsed", func(t *testing.T) {
		root := repoFixture(t)
		item, err := Ensure(ctx, root, "room_sweep_dirs_collapsed", "")
		if err != nil {
			t.Fatal(err)
		}
		write(t, item.Path, ".aimebu/scratch/s.txt", "scratch\n")
		write(t, item.Path, ".aimebu/logs/l.txt", "log\n")
		write(t, item.Path, ".aimebu/tmp/t.txt", "cache\n")
		write(t, item.Path, ".aimebu/evidence/e.txt", "keep\n")
		reclaimed, err := ReclaimBuildOutput(ctx, item.Path, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if len(reclaimed.Reclaimed) != 3 {
			t.Fatalf("collapsed shape reclaimed=%+v issues=%+v", reclaimed.Reclaimed, reclaimed.CleanupIssues)
		}
		check(t, item.Path)
	})
}
