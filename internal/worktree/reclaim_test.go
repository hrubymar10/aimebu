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
	if len(planned) != 3 {
		t.Fatalf("planned: %+v", planned)
	}
	var total int64
	for _, dir := range planned {
		total += dir.Bytes
		if _, err := os.Stat(dir.Path); err != nil {
			t.Fatalf("dry run removed %s: %v", dir.Path, err)
		}
	}
	if total != int64(len("12345")+len("abc")+len("abcd")) {
		t.Fatalf("planned bytes %d: %+v", total, planned)
	}
	reclaimed, err := ReclaimBuildOutput(ctx, item.Path, DefaultReclaimableBuildDirs, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(reclaimed) != 3 {
		t.Fatalf("reclaimed: %+v", reclaimed)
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
	if len(reclaimed) != 1 || reclaimed[0].Bytes != 2 {
		t.Fatalf("reclaimed: %+v", reclaimed)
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
	if err != nil || len(reclaimed) != 1 || reclaimed[0].Bytes != 3 {
		t.Fatalf("guarded reclaim=%+v err=%v", reclaimed, err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("target survived guarded reclaim: %v", err)
	}
}
