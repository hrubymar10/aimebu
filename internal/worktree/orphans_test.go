package worktree

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestListOrphansFindsUnownedWorktreesAndFolders(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	worktreeRoot := filepath.Join(root, ".aimebu", "worktrees")
	if err := os.MkdirAll(worktreeRoot, 0700); err != nil {
		t.Fatal(err)
	}
	orphanPath := filepath.Join(worktreeRoot, "orphan_wt")
	gitIn(t, root, "worktree", "add", "-q", "-b", "orphan_branch", orphanPath, "HEAD")
	if err := os.WriteFile(filepath.Join(orphanPath, "scratch.txt"), []byte("scratch"), 0600); err != nil {
		t.Fatal(err)
	}
	leftover := filepath.Join(worktreeRoot, "leftover")
	if err := os.MkdirAll(leftover, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(leftover, "file.txt"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	owned, err := Ensure(ctx, root, "room_owned", "")
	if err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(owned.Path, "tmp", "parent-base")
	gitIn(t, root, "worktree", "add", "-q", "-b", "nested_branch", nested, "HEAD")
	orphans, err := ListOrphans(ctx, root, map[string]bool{owned.Path: true})
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]Orphan{}
	for _, orphan := range orphans {
		byName[orphan.Name] = orphan
	}
	if _, ok := byName["room_owned"]; ok {
		t.Fatalf("owned worktree listed: %+v", orphans)
	}
	orphan, ok := byName["orphan_wt"]
	if !ok || !orphan.Registered || orphan.GitStatus != "dirty" || orphan.DirtyFiles != 1 || orphan.Branch != "orphan_branch" || orphan.Bytes <= int64(len("scratch")) || orphan.LastModified == "" || orphan.State != "orphan" {
		t.Fatalf("orphan worktree=%+v all=%+v", orphan, orphans)
	}
	left, ok := byName["leftover"]
	if !ok || left.Registered || left.GitStatus != "not a worktree" || left.Bytes != 1 || left.LastModified == "" || left.State != "orphan" {
		t.Fatalf("leftover=%+v all=%+v", left, orphans)
	}
	nestedOrphan, ok := byName["room_owned/tmp/parent-base"]
	if !ok || !nestedOrphan.Registered || nestedOrphan.Branch != "nested_branch" {
		t.Fatalf("nested=%+v all=%+v", nestedOrphan, orphans)
	}
}

func TestRemoveOrphanAppliesKeepRulesAndForce(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	worktreeRoot := filepath.Join(root, ".aimebu", "worktrees")
	if err := os.MkdirAll(worktreeRoot, 0700); err != nil {
		t.Fatal(err)
	}
	dirtyPath := filepath.Join(worktreeRoot, "dirty_wt")
	gitIn(t, root, "worktree", "add", "-q", "-b", "dirty_branch", dirtyPath, "HEAD")
	if err := os.WriteFile(filepath.Join(dirtyPath, "untracked.txt"), []byte("work"), 0600); err != nil {
		t.Fatal(err)
	}
	kept, err := RemoveOrphan(ctx, root, dirtyPath, false)
	if err != nil || kept.State != "preserved" || !strings.Contains(kept.Reason, "uncommitted or generated") {
		t.Fatalf("non-force dirty=%+v err=%v", kept, err)
	}
	if _, err := os.Stat(dirtyPath); err != nil {
		t.Fatalf("dirty orphan removed: %v", err)
	}
	removed, err := RemoveOrphan(ctx, root, dirtyPath, true)
	if err != nil || removed.State != "removed" {
		t.Fatalf("force dirty=%+v err=%v", removed, err)
	}
	if _, err := os.Stat(dirtyPath); !os.IsNotExist(err) {
		t.Fatalf("dirty orphan still there: %v", err)
	}
	if got := gitIn(t, root, "rev-parse", "--verify", "refs/heads/dirty_branch"); got == "" {
		t.Fatal("branch was deleted")
	}
	leftover := filepath.Join(worktreeRoot, "leftover")
	if err := os.MkdirAll(leftover, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(leftover, "file.txt"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	kept, err = RemoveOrphan(ctx, root, leftover, false)
	if err != nil || kept.State != "preserved" || kept.Reason != "not a git worktree" {
		t.Fatalf("non-force leftover=%+v err=%v", kept, err)
	}
	removed, err = RemoveOrphan(ctx, root, leftover, true)
	if err != nil || removed.State != "removed" {
		t.Fatalf("force leftover=%+v err=%v", removed, err)
	}
	if _, err := os.Stat(leftover); !os.IsNotExist(err) {
		t.Fatalf("leftover still there: %v", err)
	}
	outside := filepath.Join(root, "outside")
	gitIn(t, root, "worktree", "add", "-q", "-b", "outside_branch", outside, "HEAD")
	_, err = RemoveOrphan(ctx, root, outside, false)
	var outsideErr *Error
	if !errors.As(err, &outsideErr) || outsideErr.Code != "unsafe_path" {
		t.Fatalf("registered outside the worktrees folder: err=%v", err)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatalf("a person's own worktree was removed: %v", err)
	}
	plain := filepath.Join(root, "plain")
	if err := os.MkdirAll(plain, 0700); err != nil {
		t.Fatal(err)
	}
	_, err = RemoveOrphan(ctx, root, plain, true)
	var wtErr *Error
	if !errors.As(err, &wtErr) || wtErr.Code != "unsafe_path" {
		t.Fatalf("plain error=%v", err)
	}
}

func TestInspectOrphanRemovalAndRemoveIgnoredOption(t *testing.T) {
	ctx := context.Background()
	t.Run("ignored only", func(t *testing.T) {
		root := repoFixture(t)
		if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("ignored.txt\n"), 0600); err != nil {
			t.Fatal(err)
		}
		gitIn(t, root, "add", ".gitignore")
		gitIn(t, root, "commit", "-qm", "ignore")
		item, err := Ensure(ctx, root, "room_ignored_prune", "")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(item.Path, "ignored.txt"), []byte("build output"), 0600); err != nil {
			t.Fatal(err)
		}

		strict, err := InspectOrphanRemoval(ctx, root, item.Path, false)
		if err != nil || !strict.Registered || !strict.Preserved || strict.Branch != item.Branch || !strings.Contains(strict.Reason, "uncommitted or generated") {
			t.Fatalf("strict inspect=%+v err=%v", strict, err)
		}
		loose, err := InspectOrphanRemoval(ctx, root, item.Path, true)
		if err != nil || !loose.Registered || loose.Preserved || loose.Branch != item.Branch {
			t.Fatalf("remove-ignored inspect=%+v err=%v", loose, err)
		}
		kept, err := RemoveOrphanGuarded(ctx, root, item.Path, false, nil)
		if err != nil || kept.State != "preserved" || !strings.Contains(kept.Reason, "uncommitted or generated") {
			t.Fatalf("strict removal=%+v err=%v, want the ignored file preserved", kept, err)
		}
		if _, err := os.Stat(filepath.Join(item.Path, "ignored.txt")); err != nil {
			t.Fatalf("strict removal lost the ignored file: %v", err)
		}
		removed, err := RemoveOrphanGuardedWithOptions(ctx, root, item.Path, OrphanRemovalOptions{RemoveIgnored: true}, nil)
		if err != nil || removed.State != "removed" || removed.Branch != item.Branch {
			t.Fatalf("remove-ignored removal=%+v err=%v", removed, err)
		}
		if _, err := os.Lstat(item.Path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("worktree survived remove-ignored removal: %v", err)
		}
		if got := gitIn(t, root, "rev-parse", "--verify", "refs/heads/"+item.Branch); got == "" {
			t.Fatal("orphan removal deleted the branch")
		}
	})
	t.Run("untracked still kept", func(t *testing.T) {
		root := repoFixture(t)
		item, err := Ensure(ctx, root, "room_untracked_prune", "")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(item.Path, "scratch.txt"), []byte("work"), 0600); err != nil {
			t.Fatal(err)
		}
		decision, err := InspectOrphanRemoval(ctx, root, item.Path, true)
		if err != nil || !decision.Registered || !decision.Preserved || !strings.Contains(decision.Reason, "uncommitted or generated") {
			t.Fatalf("inspect=%+v err=%v", decision, err)
		}
		kept, err := RemoveOrphanGuardedWithOptions(ctx, root, item.Path, OrphanRemovalOptions{RemoveIgnored: true}, nil)
		if err != nil || kept.State != "preserved" || !strings.Contains(kept.Reason, "uncommitted or generated") {
			t.Fatalf("removal=%+v err=%v, want the untracked file preserved", kept, err)
		}
		if _, err := os.Stat(filepath.Join(item.Path, "scratch.txt")); err != nil {
			t.Fatalf("untracked file was lost: %v", err)
		}
	})
	t.Run("nested repository still kept", func(t *testing.T) {
		root := repoFixture(t)
		if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("nested/\n"), 0600); err != nil {
			t.Fatal(err)
		}
		gitIn(t, root, "add", ".gitignore")
		gitIn(t, root, "commit", "-qm", "ignore")
		item, err := Ensure(ctx, root, "room_nested_prune", "")
		if err != nil {
			t.Fatal(err)
		}
		nested := filepath.Join(item.Path, "nested")
		if err := os.MkdirAll(filepath.Join(nested, ".git"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(nested, "payload.txt"), []byte("keep"), 0600); err != nil {
			t.Fatal(err)
		}
		decision, err := InspectOrphanRemoval(ctx, root, item.Path, true)
		if err != nil || !decision.Registered || !decision.Preserved || decision.Reason != "contains an embedded repository" {
			t.Fatalf("inspect=%+v err=%v", decision, err)
		}
		kept, err := RemoveOrphanGuardedWithOptions(ctx, root, item.Path, OrphanRemovalOptions{RemoveIgnored: true}, nil)
		if err != nil || kept.State != "preserved" || kept.Reason != "contains an embedded repository" {
			t.Fatalf("removal=%+v err=%v, want the nested repository preserved", kept, err)
		}
		if _, err := os.Stat(filepath.Join(nested, "payload.txt")); err != nil {
			t.Fatalf("nested repository was lost: %v", err)
		}
	})
}

func TestRemoveOrphanGuardedRefusesOwnedOrActiveBeforeTouching(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	worktreeRoot := filepath.Join(root, ".aimebu", "worktrees")
	if err := os.MkdirAll(worktreeRoot, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(worktreeRoot, "guarded")
	if err := os.MkdirAll(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "keep.txt"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name         string
		inUse, owned bool
		code         string
	}{
		{"owned", false, true, "worktree_owned"},
		{"in use", true, false, "worktree_in_use"},
	} {
		_, err := RemoveOrphanGuarded(ctx, root, path, true, func(context.Context, string) (bool, bool, error) {
			return tc.inUse, tc.owned, nil
		})
		var wtErr *Error
		if !errors.As(err, &wtErr) || wtErr.Code != tc.code {
			t.Fatalf("%s: err=%v want %s", tc.name, err, tc.code)
		}
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("%s: removed despite guard: %v", tc.name, err)
		}
	}
	removed, err := RemoveOrphanGuarded(ctx, root, path, true, func(context.Context, string) (bool, bool, error) {
		return false, false, nil
	})
	if err != nil || removed.State != "removed" {
		t.Fatalf("guarded remove=%+v err=%v", removed, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("guarded orphan survived: %v", err)
	}
}

// A symlinked .aimebu/worktrees (or .aimebu) is not the project's worktrees folder: its children are neither listed nor removed, so
// a link planted from a container that mounts the project cannot make a host directory look like an orphan or take the delete.
func TestOrphansRefuseASymlinkedWorktreesParent(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	outside := t.TempDir()
	victim := filepath.Join(outside, "victim")
	if err := os.MkdirAll(victim, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(victim, "precious.txt"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".aimebu"), 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, ".aimebu", "worktrees")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	orphans, err := ListOrphans(ctx, root, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, orphan := range orphans {
		if orphan.Name == "victim" {
			t.Fatalf("a folder behind a symlinked worktrees parent is listed: %+v", orphans)
		}
	}
	_, err = RemoveOrphan(ctx, root, filepath.Join(link, "victim"), true)
	var wtErr *Error
	if !errors.As(err, &wtErr) || wtErr.Code != "unsafe_path" {
		t.Fatalf("remove through a symlinked parent: err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(victim, "precious.txt")); err != nil {
		t.Fatalf("outside folder was changed: %v", err)
	}
}

// A worktree registered anywhere outside <root>/.aimebu/worktrees (a gate or feature worktree a person made by hand) is not an orphan:
// it is never listed, so nothing that works from the list (Health, the daily reclaim) can touch it. A nested one under the folder is.
func TestListOrphansIgnoresWorktreesRegisteredOutsideTheFolder(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	mine := filepath.Join(t.TempDir(), "gate")
	gitIn(t, root, "worktree", "add", "-q", "-b", "gate_branch", mine, "HEAD")
	beside := filepath.Join(root, "feature")
	gitIn(t, root, "worktree", "add", "-q", "-b", "feature_branch", beside, "HEAD")
	inside := filepath.Join(root, ".aimebu", "worktrees", "room_x", "tmp", "base")
	gitIn(t, root, "worktree", "add", "-q", "-b", "nested_branch", inside, "HEAD")
	orphans, err := ListOrphans(ctx, root, nil)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, orphan := range orphans {
		names[orphan.Name] = true
	}
	if names["gate"] || names["feature"] || len(orphans) != 1 || !names["room_x/tmp/base"] {
		t.Fatalf("orphans=%+v", orphans)
	}
}

// Two nested orphans with the same base name carry distinct names (their paths relative to the worktrees folder), and each is removable
// on its own.
func TestNestedOrphansWithTheSameBaseNameStayDistinct(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	worktreeRoot := filepath.Join(root, ".aimebu", "worktrees")
	first := filepath.Join(worktreeRoot, "a", "tmp", "base")
	second := filepath.Join(worktreeRoot, "b", "tmp", "base")
	gitIn(t, root, "worktree", "add", "-q", "-b", "first_branch", first, "HEAD")
	gitIn(t, root, "worktree", "add", "-q", "-b", "second_branch", second, "HEAD")
	orphans, err := ListOrphans(ctx, root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(orphans) != 2 || orphans[0].Name != "a/tmp/base" || orphans[0].Path != first || orphans[1].Name != "b/tmp/base" || orphans[1].Path != second {
		t.Fatalf("orphans=%+v", orphans)
	}
	removed, err := RemoveOrphan(ctx, root, second, false)
	if err != nil || removed.State != "removed" {
		t.Fatalf("second=%+v err=%v", removed, err)
	}
	if _, err := os.Stat(first); err != nil {
		t.Fatalf("the other nested orphan went with it: %v", err)
	}
	if removed, err := RemoveOrphan(ctx, root, first, false); err != nil || removed.State != "removed" {
		t.Fatalf("first=%+v err=%v", removed, err)
	}
}
