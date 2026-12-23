package worktree

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// mountAliasWorktreeFixture re-spells one existing worktree's Git pointers through a mount spelling of the project root: the
// worktree's .git file names the mount spelling of the Git directory, whose worktrees entry is a working copy of the real one
// that still records the real spelling of the worktree. No portable test environment can create a real mount alias, so the
// identity comparison is taught that the two Git directories are one object; Git answers about the worktree through either
// spelling, while the common directory comes back under the mount spelling and a string comparison cannot unify it.
func mountAliasWorktreeFixture(t *testing.T, root, worktreePath string) string {
	t.Helper()
	mountSpelling := filepath.Join(filepath.Dir(root), "mount-"+filepath.Base(root))
	if err := os.MkdirAll(mountSpelling, 0700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(mountSpelling) })
	if err := os.CopyFS(filepath.Join(mountSpelling, ".git"), os.DirFS(filepath.Join(root, ".git"))); err != nil {
		t.Fatal(err)
	}
	mountAliasPair(t, filepath.Join(root, ".git"), filepath.Join(mountSpelling, ".git"))
	admin := adminEntryDirForTest(t, root, worktreePath)
	pointer := filepath.Join(mountSpelling, ".git", "worktrees", filepath.Base(admin))
	if err := os.WriteFile(filepath.Join(worktreePath, ".git"), []byte("gitdir: "+pointer+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return mountSpelling
}

// anotherRepositoryFixture points worktreePath's .git at a second repository's worktree admin entry and that entry's gitdir
// back at the worktree, so the worktree path reports the other repository's common directory while staying on the same branch
// name: the branch check still passes and the repository check is what must refuse it.
func anotherRepositoryFixture(t *testing.T, worktreePath string) {
	t.Helper()
	other := repoFixture(t)
	ctx := context.Background()
	otherItem, err := Ensure(ctx, other, filepath.Base(worktreePath), "")
	if err != nil {
		t.Fatal(err)
	}
	otherAdmin := adminEntryDirForTest(t, other, otherItem.Path)
	if err := os.WriteFile(filepath.Join(worktreePath, ".git"), []byte("gitdir: "+otherAdmin+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(otherAdmin, "gitdir"), []byte(filepath.Join(worktreePath, ".git")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
}

// Scratch inspect and discard judge the worktree's Git common directory by filesystem identity, not spelling: a worktree
// whose common directory is spelled through a mount alias of the project root is listed and scrubbed like any other.
func TestScratchJudgeCommonDirByMountAliasIdentity(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	item, err := Ensure(ctx, root, "room_scratch_alias", "")
	if err != nil {
		t.Fatal(err)
	}
	mountAliasWorktreeFixture(t, root, item.Path)
	if err := os.WriteFile(filepath.Join(item.Path, "scratch.txt"), []byte("scratch"), 0600); err != nil {
		t.Fatal(err)
	}
	shown, err := InspectScratch(ctx, root, "room_scratch_alias", item.BaseRef, item.BaseCommit, nil)
	if err != nil {
		t.Fatalf("InspectScratch refused a worktree whose common directory is spelled through a mount alias: %v", err)
	}
	if shown.State != "ready" || shown.Path != item.Path || shown.UntrackedTotal != 1 || len(shown.UntrackedPaths) != 1 || shown.UntrackedPaths[0] != "scratch.txt" {
		t.Fatalf("InspectScratch=%+v", shown)
	}
	discarded, err := DiscardScratch(ctx, root, "room_scratch_alias", item.BaseRef, item.BaseCommit, "untracked", shown.PathsDigest, nil, nil)
	if err != nil || discarded.ScratchRemoved != 1 {
		t.Fatalf("DiscardScratch=%+v err=%v", discarded, err)
	}
	if _, err := os.Lstat(filepath.Join(item.Path, "scratch.txt")); !os.IsNotExist(err) {
		t.Fatalf("the scratch file survived the discard: %v", err)
	}
}

// A worktree that genuinely belongs to another repository is still refused by the scratch operations with path_exists.
func TestScratchRefusesAWorktreeOfAnotherRepository(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	item, err := Ensure(ctx, root, "room_scratch_other", "")
	if err != nil {
		t.Fatal(err)
	}
	anotherRepositoryFixture(t, item.Path)
	if _, err := InspectScratch(ctx, root, "room_scratch_other", item.BaseRef, item.BaseCommit, nil); testWorktreeErrorCode(err) != "path_exists" {
		t.Fatalf("InspectScratch error=%v code=%q, want path_exists", err, testWorktreeErrorCode(err))
	}
}

// The registered-worktree list judges the common directory by filesystem identity too: a registered worktree whose Git
// pointers are spelled through a mount alias of the project root stays in the list, and the orphan listing still classes it
// as a registered worktree of the project with its branch and status.
func TestOrphanRegistrationJudgesCommonDirByMountAliasIdentity(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	item, err := Ensure(ctx, root, "room_orphan_alias", "")
	if err != nil {
		t.Fatal(err)
	}
	mountAliasWorktreeFixture(t, root, item.Path)
	rootCommon, err := commonDir(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	registered, err := registeredLinkedWorktrees(ctx, root, rootCommon)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := registered[item.Path]; !ok {
		t.Fatalf("the mount-spelled worktree is not registered: %v", registered)
	}
	orphans, err := ListOrphans(ctx, root, nil)
	if err != nil {
		t.Fatal(err)
	}
	var listed *Orphan
	for i := range orphans {
		if orphans[i].Path == item.Path {
			listed = &orphans[i]
		}
	}
	if listed == nil {
		t.Fatalf("the registered worktree is not listed among the candidates: %+v", orphans)
	}
	if !listed.Registered || listed.GitStatus != "clean" || listed.Branch != "aimebu/room_orphan_alias" {
		t.Fatalf("orphan=%+v all=%+v", listed, orphans)
	}
}

// A worktree that genuinely belongs to another repository is not classed as registered by the orphan classifier.
func TestOrphanRegistrationRefusesAWorktreeOfAnotherRepository(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	item, err := Ensure(ctx, root, "room_orphan_other", "")
	if err != nil {
		t.Fatal(err)
	}
	anotherRepositoryFixture(t, item.Path)
	rootCommon, err := commonDir(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	registered, err := registeredLinkedWorktrees(ctx, root, rootCommon)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := registered[item.Path]; ok {
		t.Fatalf("a worktree of another repository is registered: %v", registered)
	}
	orphans, err := ListOrphans(ctx, root, nil)
	if err != nil {
		t.Fatal(err)
	}
	var listed *Orphan
	for i := range orphans {
		if orphans[i].Path == item.Path {
			listed = &orphans[i]
		}
	}
	if listed == nil || listed.Registered || listed.GitStatus != "not a worktree" {
		t.Fatalf("orphan=%+v all=%+v", listed, orphans)
	}
}

// The removal inspection judges the common directory by filesystem identity too: a worktree whose Git pointers are spelled
// through a mount alias of the project root stays registered, so a forced orphan removal cannot delete it as a stranger.
func TestOrphanRemovalDecisionJudgesCommonDirByMountAliasIdentity(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	item, err := Ensure(ctx, root, "room_orphan_removal_alias", "")
	if err != nil {
		t.Fatal(err)
	}
	mountAliasWorktreeFixture(t, root, item.Path)
	decision, err := InspectOrphanRemoval(ctx, root, item.Path, true)
	if err != nil {
		t.Fatal(err)
	}
	if !decision.Registered || decision.Branch != "aimebu/room_orphan_removal_alias" || decision.Preserved {
		t.Fatalf("a mount-spelled worktree must stay registered for removal: %+v", decision)
	}
}

// A worktree that genuinely belongs to another repository is not registered for removal: a non-force removal preserves it as
// not a git worktree instead of touching a stranger's tree.
func TestOrphanRemovalDecisionRefusesAWorktreeOfAnotherRepository(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	item, err := Ensure(ctx, root, "room_orphan_removal_other", "")
	if err != nil {
		t.Fatal(err)
	}
	anotherRepositoryFixture(t, item.Path)
	decision, err := InspectOrphanRemoval(ctx, root, item.Path, true)
	if err != nil {
		t.Fatal(err)
	}
	if decision.Registered || !decision.Preserved || decision.Reason != "not a git worktree" {
		t.Fatalf("a worktree of another repository must not be registered for removal: %+v", decision)
	}
}
