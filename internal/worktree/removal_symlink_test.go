package worktree

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// aliasProjectRoot makes a second spelling of the project root: a symlink to it under a sibling name, the way an aliased or
// mounted home folder spells the same tree. The caller removes the link with t.Cleanup.
func aliasProjectRoot(t *testing.T, root string) string {
	t.Helper()
	alias := filepath.Join(filepath.Dir(root), "alias-"+filepath.Base(root))
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(alias) })
	return alias
}

// rewriteAdminSpelling rewrites the worktree's .git pointer and its admin entry's recorded gitdir in the alias spelling of the
// project root, so the removal's own canonical paths and the recorded ones name the same real folders differently — the shape
// the sweep sees when Git recorded the paths through an aliased root.
func rewriteAdminSpelling(t *testing.T, root, alias, target, admin string) {
	t.Helper()
	pointer := filepath.Join(alias, ".git", "worktrees", filepath.Base(admin))
	if err := os.WriteFile(filepath.Join(target, ".git"), []byte("gitdir: "+pointer+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	recorded := filepath.Join(alias, ".aimebu", "worktrees", filepath.Base(target), ".git")
	if err := os.WriteFile(filepath.Join(admin, "gitdir"), []byte(recorded+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
}

// A project root reached through a symlink gives the same real folders two spellings: the removal's own paths use the canonical
// one, while the worktree's .git pointer and the admin entry's recorded gitdir may spell them through the alias. The removal must
// compare resolved real paths, accept the worktree, unregister its exact admin entry, and leave no hidden trash.
func TestRemoveAcceptsAdminPathsSpelledThroughASymlinkedProjectRoot(t *testing.T) {
	t.Run("room", func(t *testing.T) {
		root := repoFixture(t)
		ctx := context.Background()
		item, err := Ensure(ctx, root, "room_alias_spell", "")
		if err != nil {
			t.Fatal(err)
		}
		admin := adminEntryDirForTest(t, root, item.Path)
		alias := aliasProjectRoot(t, root)
		rewriteAdminSpelling(t, root, alias, item.Path, admin)
		removed, err := Remove(ctx, root, "room_alias_spell", item.BaseRef, false)
		if err != nil || removed.State != "removed" {
			t.Fatalf("Remove=%+v err=%v", removed, err)
		}
		if _, err := os.Lstat(item.Path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("worktree path still exists: %v", err)
		}
		if _, err := os.Lstat(admin); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("worktree admin entry still exists: %v", err)
		}
		if listed := gitIn(t, root, "worktree", "list", "--porcelain"); strings.Contains(listed, filepath.Base(item.Path)) {
			t.Fatalf("worktree still listed:\n%s", listed)
		}
	})
	t.Run("orphan", func(t *testing.T) {
		root := repoFixture(t)
		ctx := context.Background()
		item, err := Ensure(ctx, root, "room_alias_orphan", "")
		if err != nil {
			t.Fatal(err)
		}
		admin := adminEntryDirForTest(t, root, item.Path)
		alias := aliasProjectRoot(t, root)
		rewriteAdminSpelling(t, root, alias, item.Path, admin)
		removed, err := RemoveOrphan(ctx, root, item.Path, true)
		if err != nil || removed.State != "removed" {
			t.Fatalf("RemoveOrphan=%+v err=%v", removed, err)
		}
		if _, err := os.Lstat(item.Path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("orphan path still exists: %v", err)
		}
		if _, err := os.Lstat(admin); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("worktree admin entry still exists: %v", err)
		}
	})
}

// pathUnderRealWorktreeRoot judges containment on resolved real paths: an inside path spelled through an alias of the root is
// inside, a symlink planted inside the worktrees folder and pointing elsewhere escapes, a missing tail stays lexical, and a
// missing root still compares lexically.
func TestPathUnderRealWorktreeRootResolvesBothSpellings(t *testing.T) {
	root := t.TempDir()
	worktreeRoot := filepath.Join(root, ".aimebu", "worktrees")
	if err := os.MkdirAll(filepath.Join(worktreeRoot, "room_x"), 0700); err != nil {
		t.Fatal(err)
	}
	alias := aliasProjectRoot(t, root)
	if !pathUnderRealWorktreeRoot(worktreeRoot, filepath.Join(alias, ".aimebu", "worktrees", "room_x", ".git")) {
		t.Fatal("an inside path spelled through an alias of the root must be accepted")
	}
	outside := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.MkdirAll(outside, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(worktreeRoot, "escape")); err != nil {
		t.Fatal(err)
	}
	if pathUnderRealWorktreeRoot(worktreeRoot, filepath.Join(worktreeRoot, "escape", ".git")) {
		t.Fatal("a symlink planted inside the worktrees folder and pointing elsewhere must be refused")
	}
	if !pathUnderRealWorktreeRoot(worktreeRoot, filepath.Join(worktreeRoot, "gone_room", ".git")) {
		t.Fatal("a missing tail must stay lexical and inside")
	}
	if !pathUnderRealWorktreeRoot(filepath.Join(worktreeRoot, "missing_root"), filepath.Join(worktreeRoot, "missing_root", "room", ".git")) {
		t.Fatal("a missing root must still compare lexically")
	}
	if pathUnderRealWorktreeRoot(worktreeRoot, worktreeRoot) {
		t.Fatal("the worktrees folder itself is not strictly inside it")
	}
}

// preflightWorktreeRegistration must refuse a .git pointer naming an admin folder outside the project's own worktrees folder,
// whatever the spelling, with unsafe_path.
func TestPreflightRefusesAdminPointerOutsideWorktreesFolder(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	item, err := Ensure(ctx, root, "room_pointer_escape", "")
	if err != nil {
		t.Fatal(err)
	}
	admin := adminEntryDirForTest(t, root, item.Path)
	outside := filepath.Join(t.TempDir(), "elsewhere", ".git", "worktrees", "outside")
	if err := os.WriteFile(filepath.Join(item.Path, ".git"), []byte("gitdir: "+outside+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	rootCommon, err := commonDir(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	err = preflightWorktreeRegistration(ctx, root, rootCommon, filepath.Join(root, ".aimebu", "worktrees"), item.Path)
	if code := testWorktreeErrorCode(err); code != "unsafe_path" {
		t.Fatalf("preflight error=%v code=%q, want unsafe_path", err, code)
	}
	if !strings.Contains(err.Error(), "resolves outside the project's Git worktrees folder") {
		t.Fatalf("preflight error should name the outside admin pointer: %v", err)
	}
	if _, err := os.Stat(filepath.Join(item.Path, "tracked.txt")); err != nil {
		t.Fatalf("worktree changed despite an outside admin pointer: %v", err)
	}
	if _, err := os.Stat(admin); err != nil {
		t.Fatalf("admin entry was touched: %v", err)
	}
}

// A symlink planted inside the admin folder must never pass as the worktree's admin entry: the scan refuses every admin entry
// that is not a real directory, so a pointer through such a link reaches the removal only as an unsafe_path refusal, and the
// worktree is left untouched.
func TestRemoveRefusesAdminPointerThroughSymlinkInsideAdminFolder(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	item, err := Ensure(ctx, root, "room_admin_link_escape", "")
	if err != nil {
		t.Fatal(err)
	}
	adminRoot := filepath.Join(root, ".git", "worktrees")
	outside := filepath.Join(t.TempDir(), "elsewhere", "admin")
	if err := os.MkdirAll(outside, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(adminRoot, "escape")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(item.Path, ".git"), []byte("gitdir: "+filepath.Join(adminRoot, "escape")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	_, err = Remove(ctx, root, "room_admin_link_escape", item.BaseRef, true)
	if code := testWorktreeErrorCode(err); code != "unsafe_path" && code != "path_exists" {
		t.Fatalf("Remove error=%v code=%q, want a refusal", err, code)
	}
	if _, err := os.Stat(filepath.Join(item.Path, "tracked.txt")); err != nil {
		t.Fatalf("worktree changed despite an escaped admin pointer: %v", err)
	}
	if linkInfo, err := os.Lstat(filepath.Join(adminRoot, "escape")); err != nil || linkInfo.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the planted symlink was changed: %v", err)
	}
}

// The prune fallback must refuse a prunable registration whose recorded path resolves outside the worktrees folder through a
// symlink planted inside it, so the global prune can never unregister a registration that really lives elsewhere.
func TestPruneFallbackRefusesRegistrationThroughSymlinkInsideWorktreesFolder(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	worktreeRoot := filepath.Join(root, ".aimebu", "worktrees")
	outside := filepath.Join(t.TempDir(), "elsewhere")
	target := filepath.Join(worktreeRoot, "linked_escape")
	// Git refuses to add a worktree at a symlink, so the worktree is created at a real path inside the folder first and the
	// folder is swapped for a symlink to an outside directory afterwards; the registration then names a path that resolves
	// outside the folder.
	gitIn(t, root, "worktree", "add", "-q", "-b", "linked_escape_branch", target, "HEAD")
	if err := os.RemoveAll(target); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "kept.txt"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, target); err != nil {
		t.Fatal(err)
	}
	listed := gitIn(t, root, "worktree", "list", "--porcelain")
	if !strings.Contains(listed, target) || !strings.Contains(listed, "prunable") {
		t.Fatalf("the swapped worktree must be listed prunable:\n%s", listed)
	}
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
	if _, err := os.Stat(filepath.Join(outside, "kept.txt")); err != nil {
		t.Fatalf("the outside directory behind the symlink was changed: %v", err)
	}
}

// A dangling symlink planted inside the worktrees folder must be refused, not walked past: os.Stat reports it missing, but the
// name exists, so treating it as a plain missing tail would accept an escape the moment the outside target is created.
func TestPathUnderRealWorktreeRootRefusesADanglingSymlinkInside(t *testing.T) {
	root := t.TempDir()
	worktreeRoot := filepath.Join(root, ".aimebu", "worktrees")
	if err := os.MkdirAll(worktreeRoot, 0700); err != nil {
		t.Fatal(err)
	}
	dangling := filepath.Join(worktreeRoot, "dangling")
	if err := os.Symlink(filepath.Join(root, "outside", "missing"), dangling); err != nil {
		t.Fatal(err)
	}
	if pathUnderRealWorktreeRoot(worktreeRoot, dangling) {
		t.Fatal("a dangling symlink inside the worktrees folder must be refused")
	}
	if pathUnderRealWorktreeRoot(worktreeRoot, filepath.Join(dangling, ".git")) {
		t.Fatal("a path through a dangling symlink inside the worktrees folder must be refused")
	}
	// The same link with its outside target created keeps refusing: the escape is real once the target exists.
	if err := os.MkdirAll(filepath.Join(root, "outside", "missing"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "outside", "missing", ".git"), []byte("gitdir: elsewhere\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if pathUnderRealWorktreeRoot(worktreeRoot, filepath.Join(dangling, ".git")) {
		t.Fatal("a path escaping through the now-resolvable symlink must still be refused")
	}
}
