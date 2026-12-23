package worktree

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// mountAliasPair models a mount alias: two spellings of one real directory that the filesystem does not unify — not through a
// symlink, so EvalSymlinks returns each spelling unchanged, the way a mounted volume spells the same tree a project root also
// spells directly. No portable test environment can create one, so the identity comparison is taught that the two given paths
// are the same object; every other pair keeps the real os.SameFile behaviour.
func mountAliasPair(t *testing.T, a, b string) {
	t.Helper()
	prev := sameRealFile
	canonicalA, canonicalB := filepath.Clean(a), filepath.Clean(b)
	t.Cleanup(func() { sameRealFile = prev })
	sameRealFile = func(x, y string) bool {
		canonicalX, canonicalY := filepath.Clean(x), filepath.Clean(y)
		if (canonicalX == canonicalA && canonicalY == canonicalB) || (canonicalX == canonicalB && canonicalY == canonicalA) {
			return true
		}
		return prev(x, y)
	}
}

// mountSpellingFixture builds the shape the sweep sees when a project root is reachable under two mount spellings: the worktree's
// .git pointer and its admin entry's recorded gitdir are spelled through the second spelling, and every directory and file the
// removal compares exists under both spellings. In a real mount alias the two spellings are one object; here the identity
// comparison is taught that pair by pair, and moveMountSpellingAside keeps the two spellings of the worktree in step when the
// worktree itself is moved.
func mountSpellingFixture(t *testing.T, root, mountSpelling, target, admin string) (mountRoom string) {
	t.Helper()
	mountAdminEntry := filepath.Join(mountSpelling, ".git", "worktrees", filepath.Base(admin))
	mountRoom = filepath.Join(mountSpelling, ".aimebu", "worktrees", filepath.Base(target))
	for _, dir := range []string{mountAdminEntry, mountRoom} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, pair := range [][2]string{
		{filepath.Join(root, ".git", "worktrees"), filepath.Join(mountSpelling, ".git", "worktrees")},
		{admin, mountAdminEntry},
		{filepath.Join(root, ".aimebu", "worktrees"), filepath.Join(mountSpelling, ".aimebu", "worktrees")},
		{target, mountRoom},
		{filepath.Join(target, ".git"), filepath.Join(mountRoom, ".git")},
	} {
		mountAliasPair(t, pair[0], pair[1])
	}
	pointer := mountAdminEntry
	if err := os.WriteFile(filepath.Join(target, ".git"), []byte("gitdir: "+pointer+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mountRoom, ".git"), []byte("gitdir: elsewhere\n"), 0600); err != nil {
		t.Fatal(err)
	}
	recorded := filepath.Join(mountRoom, ".git")
	if err := os.WriteFile(filepath.Join(admin, "gitdir"), []byte(recorded+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return mountRoom
}

// moveMountSpellingAside moves the worktree aside the way removeWorktreeAtomically does and takes the mount spelling of the
// worktree with it, the way one real folder moved aside is gone under every spelling of it.
func moveMountSpellingAside(t *testing.T, target, trash, mountRoom string) {
	t.Helper()
	if err := os.Rename(target, trash); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(mountRoom); err != nil {
		t.Fatal(err)
	}
}

// A project root reachable under two mount spellings gives the same real folders two names that EvalSymlinks cannot unify: the
// removal's own paths use one spelling while the worktree's .git pointer and the admin entry's recorded gitdir use the other —
// the shape the agent sweep saw in the reported refusal. The preflight must judge directory identity and accept the worktree,
// and the unregister must still find its exact admin entry after the worktree has been moved aside, when the recorded gitdir
// exists only as a lexical tail over the aliased worktrees folder.
func TestPreflightAndUnregisterAcceptAdminPathsSpelledThroughAMountAlias(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	item, err := Ensure(ctx, root, "room_mount_alias", "")
	if err != nil {
		t.Fatal(err)
	}
	admin := adminEntryDirForTest(t, root, item.Path)
	mountSpelling := filepath.Join(filepath.Dir(root), "mount-"+filepath.Base(root))
	if err := os.MkdirAll(mountSpelling, 0700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(mountSpelling) })
	mountRoom := mountSpellingFixture(t, root, mountSpelling, item.Path, admin)
	rootCommon, err := commonDir(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	worktreeRoot := filepath.Join(root, ".aimebu", "worktrees")
	if err := preflightWorktreeRegistration(ctx, root, rootCommon, worktreeRoot, item.Path); err != nil {
		t.Fatalf("preflight refused a mount-spelled registration: %v", err)
	}
	trash := filepath.Join(worktreeRoot, ".trash-mount-alias")
	moveMountSpellingAside(t, item.Path, trash, mountRoom)
	t.Cleanup(func() { os.RemoveAll(trash) })
	if err := unregisterWorktree(ctx, root, rootCommon, worktreeRoot, item.Path); err != nil {
		t.Fatalf("unregister refused a mount-spelled registration after the worktree was moved aside: %v", err)
	}
	if _, err := os.Lstat(admin); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("worktree admin entry still exists: %v", err)
	}
}

// pathUnderRealWorktreeRoot judges containment on directory identity, not path spelling: an inside path spelled through a mount
// alias of the worktrees folder is inside, and a real escape is still refused even though the aliasing holds.
func TestPathUnderRealWorktreeRootJudgesMountAliasIdentity(t *testing.T) {
	root := t.TempDir()
	realFolder := filepath.Join(root, "real")
	mountFolder := filepath.Join(root, "mounted")
	for _, folder := range []string{
		filepath.Join(realFolder, "room_x"),
		filepath.Join(mountFolder, "room_x"),
	} {
		if err := os.MkdirAll(filepath.Join(folder, ".git"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	mountAliasPair(t, realFolder, mountFolder)
	if !pathUnderRealWorktreeRoot(realFolder, filepath.Join(mountFolder, "room_x", ".git")) {
		t.Fatal("an inside path spelled through a mount alias of the worktrees folder must be accepted")
	}
	if pathUnderRealWorktreeRoot(realFolder, realFolder) {
		t.Fatal("the worktrees folder itself is not strictly inside it")
	}
	outside := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.MkdirAll(filepath.Join(outside, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	if pathUnderRealWorktreeRoot(realFolder, filepath.Join(outside, ".git")) {
		t.Fatal("a path outside the worktrees folder must be refused even with the aliasing in place")
	}
	if err := os.Symlink(outside, filepath.Join(mountFolder, "escape")); err != nil {
		t.Fatal(err)
	}
	if pathUnderRealWorktreeRoot(realFolder, filepath.Join(mountFolder, "escape", ".git")) {
		t.Fatal("a symlink planted inside the aliased spelling and pointing elsewhere must be refused")
	}
	if !pathUnderRealWorktreeRoot(filepath.Join(realFolder, "gone_room"), filepath.Join(mountFolder, "gone_room", "room", ".git")) {
		t.Fatal("a missing tail must stay lexical across mount spellings too")
	}
	if pathUnderRealWorktreeRoot(filepath.Join(realFolder, "gone_room"), filepath.Join(mountFolder, "other_room", "room", ".git")) {
		t.Fatal("a path under a different missing tail of the same prefix must be refused")
	}
}

// sameRealLocation compares locations by identity, so one real folder's two mount spellings compare equal while different
// folders and different lexical tails do not, and an unresolvable side never passes.
func TestSameRealLocationJudgesMountAliasIdentity(t *testing.T) {
	root := t.TempDir()
	realFolder := filepath.Join(root, "real", "folder")
	mountFolder := filepath.Join(root, "mounted", "folder")
	other := filepath.Join(root, "other", "folder")
	for _, folder := range []string{realFolder, mountFolder, other} {
		if err := os.MkdirAll(folder, 0700); err != nil {
			t.Fatal(err)
		}
	}
	mountAliasPair(t, realFolder, mountFolder)
	if !sameRealLocation(realFolder, mountFolder) {
		t.Fatal("two mount spellings of one real folder must compare equal")
	}
	if !sameRealLocation(filepath.Join(realFolder, "gone"), filepath.Join(mountFolder, "gone")) {
		t.Fatal("a missing tail must compare equal across mount spellings")
	}
	if sameRealLocation(realFolder, other) {
		t.Fatal("two different folders must not compare equal")
	}
	if sameRealLocation(filepath.Join(realFolder, "gone"), filepath.Join(mountFolder, "other")) {
		t.Fatal("different missing tails of the same prefix must not compare equal")
	}
	if sameRealLocation(realFolder, filepath.Join(root, "real", "missing")) {
		t.Fatal("an unresolvable side must never pass")
	}
}

// Ensure and Inspect judge the worktree's Git common directory by filesystem identity, not spelling: a worktree whose
// registration is spelled through a mount alias of the project root must be accepted as the same repository, while a
// worktree that really belongs to another repository is still refused with path_exists.
func TestEnsureAndInspectJudgeCommonDirByMountAliasIdentity(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	item, err := Ensure(ctx, root, "room_common_alias", "")
	if err != nil {
		t.Fatal(err)
	}
	admin := adminEntryDirForTest(t, root, item.Path)
	mountSpelling := filepath.Join(filepath.Dir(root), "mount-"+filepath.Base(root))
	if err := os.MkdirAll(mountSpelling, 0700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(mountSpelling) })
	// The mount-spelled Git directory must be a working repository for git to answer from the worktree, so it starts as a
	// copy of the real one; the fixture then rewrites the pointers to the mount spelling and the seam declares the two
	// copies one object.
	if err := os.CopyFS(filepath.Join(mountSpelling, ".git"), os.DirFS(filepath.Join(root, ".git"))); err != nil {
		t.Fatal(err)
	}
	mountSpellingFixture(t, root, mountSpelling, item.Path, admin)
	mountAliasPair(t, filepath.Join(root, ".git"), filepath.Join(mountSpelling, ".git"))
	rootCommon, err := commonDir(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	pathCommon, err := commonDir(ctx, item.Path)
	if err != nil {
		t.Fatal(err)
	}
	if rootCommon == pathCommon {
		t.Fatalf("fixture did not spell the path's common directory through the mount alias: both %q", rootCommon)
	}
	again, err := Ensure(ctx, root, "room_common_alias", "")
	if err != nil || again.Path != item.Path {
		t.Fatalf("Ensure refused a worktree whose common directory is spelled through a mount alias: result=%+v err=%v", again, err)
	}
	inspected, err := Inspect(ctx, root, "room_common_alias", item.BaseRef)
	if err != nil || inspected.State != "ready" {
		t.Fatalf("Inspect refused a worktree whose common directory is spelled through a mount alias: result=%+v err=%v", inspected, err)
	}
}

// A worktree that genuinely belongs to another repository is still refused by Ensure and Remove, with path_exists.
func TestEnsureAndRemoveRefuseAWorktreeOfAnotherRepository(t *testing.T) {
	root := repoFixture(t)
	other := repoFixture(t)
	ctx := context.Background()
	item, err := Ensure(ctx, root, "room_common_other", "")
	if err != nil {
		t.Fatal(err)
	}
	otherItem, err := Ensure(ctx, other, "room_common_other_side", "")
	if err != nil {
		t.Fatal(err)
	}
	otherAdmin := adminEntryDirForTest(t, other, otherItem.Path)
	// Point this worktree's .git at the other repository's admin entry, and that admin entry's gitdir back at this
	// worktree, so the worktree path reports the other repository's common directory.
	if err := os.WriteFile(filepath.Join(item.Path, ".git"), []byte("gitdir: "+otherAdmin+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(otherAdmin, "gitdir"), []byte(filepath.Join(item.Path, ".git")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Ensure(ctx, root, "room_common_other", ""); testWorktreeErrorCode(err) != "path_exists" {
		t.Fatalf("Ensure error=%v code=%q, want path_exists", err, testWorktreeErrorCode(err))
	}
	if _, err := Remove(ctx, root, "room_common_other", item.BaseRef, true); testWorktreeErrorCode(err) != "path_exists" {
		t.Fatalf("Remove error=%v code=%q, want path_exists", err, testWorktreeErrorCode(err))
	}
}

// realLocationOf fails closed on a dangling symlink: os.Stat reports it missing, but the name exists and cannot be
// stated, so the path is unresolvable rather than a missing tail with a parent that may agree.
func TestRealLocationOfRefusesADanglingSymlink(t *testing.T) {
	root := t.TempDir()
	dangling := filepath.Join(root, "dangling")
	if err := os.Symlink(filepath.Join(root, "outside", "missing"), dangling); err != nil {
		t.Fatal(err)
	}
	if _, ok := realLocationOf(dangling); ok {
		t.Fatal("realLocationOf accepted a dangling symlink")
	}
	if sameRealLocation(dangling, filepath.Join(root, "outside", "missing")) {
		t.Fatal("sameRealLocation accepted a dangling symlink on one side")
	}
}
