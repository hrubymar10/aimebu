package worktree

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

func repoFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for _, args := range [][]string{{"init", "-q", root}, {"-C", root, "config", "user.name", "Test"},
		{"-C", root, "config", "user.email", "test@example.invalid"}} {
		if output, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, output)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "tracked.txt"), []byte("base\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "tracked.txt"}, {"commit", "-qm", "base"}} {
		if output, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, output)
		}
	}
	return root
}

func TestEnsureDirtyBaseAndSafeCleanup(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	if err := os.WriteFile(filepath.Join(root, "tracked.txt"), []byte("uncommitted\n"), 0600); err != nil {
		t.Fatal(err)
	}
	first, err := Ensure(ctx, root, "room_test", "")
	if err != nil {
		t.Fatal(err)
	}
	if first.DirtyBase != 1 || first.State != "ready" || first.Branch != "aimebu/room_test" {
		t.Fatalf("first=%+v", first)
	}
	data, err := os.ReadFile(filepath.Join(first.Path, "tracked.txt"))
	if err != nil || string(data) != "base\n" {
		t.Fatalf("worktree omitted committed base: %q %v", data, err)
	}
	second, err := Ensure(ctx, root, "room_test", first.BaseRef)
	if err != nil || second.Path != first.Path {
		t.Fatalf("retry=%+v %v", second, err)
	}
	exclude, err := os.ReadFile(filepath.Join(root, ".git", "info", "exclude"))
	if err != nil || strings.Count(string(exclude), ".aimebu/\n") != 1 {
		t.Fatalf("exclude=%q %v", exclude, err)
	}
	if err := os.WriteFile(filepath.Join(first.Path, "untracked.txt"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	kept, err := Remove(ctx, root, "room_test", first.BaseRef, false)
	if err != nil || kept.State != "preserved" {
		t.Fatalf("dirty cleanup=%+v %v", kept, err)
	}
	if err := os.Remove(filepath.Join(first.Path, "untracked.txt")); err != nil {
		t.Fatal(err)
	}
	removed, err := Remove(ctx, root, "room_test", first.BaseRef, false)
	if err != nil || removed.State != "removed" {
		t.Fatalf("clean cleanup=%+v %v", removed, err)
	}
	if _, err := os.Stat(first.Path); !os.IsNotExist(err) {
		t.Fatalf("path after remove: %v", err)
	}
	restored, err := Ensure(ctx, root, "room_test", first.BaseRef)
	if err != nil || restored.Path != first.Path {
		t.Fatalf("restore=%+v %v", restored, err)
	}
}

func TestAdapterFilesDoNotPreventCleanWorktreeRemoval(t *testing.T) {
	root := repoFixture(t)
	item, err := Ensure(t.Context(), root, "room_adapter", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(item.Path, ".aimebu", "codex-schemas"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(item.Path, ".aimebu", "codex-schemas", "result.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	removed, err := Remove(t.Context(), root, item.Branch[len("aimebu/"):], item.BaseRef, false)
	if err != nil || removed.State != "removed" {
		t.Fatalf("remove=%+v %v", removed, err)
	}
}

func TestEnsureCreatesMissingGitInfoDirectory(t *testing.T) {
	root := repoFixture(t)
	if err := os.RemoveAll(filepath.Join(root, ".git", "info")); err != nil {
		t.Fatal(err)
	}
	if _, err := Ensure(t.Context(), root, "room_missing_info", ""); err != nil {
		t.Fatal(err)
	}
}

func TestPreserveUnmergedCommitsAndRejectOccupiedPath(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	item, err := Ensure(ctx, root, "room_other", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(item.Path, "tracked.txt"), []byte("room\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "tracked.txt"}, {"commit", "-qm", "room"}} {
		if output, err := exec.Command("git", append([]string{"-C", item.Path}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, output)
		}
	}
	kept, err := Remove(ctx, root, "room_other", item.BaseRef, false)
	if err != nil || kept.State != "preserved" || kept.Reason != "room branch has unmerged commits" {
		t.Fatalf("unmerged=%+v %v", kept, err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".aimebu", "worktrees", "room_occupied"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := Ensure(ctx, root, "room_occupied", ""); err == nil {
		t.Fatal("occupied path accepted")
	}
	if err := os.Symlink(item.Path, filepath.Join(root, ".aimebu", "worktrees", "room_symlink")); err != nil {
		t.Fatal(err)
	}
	if _, err := Remove(ctx, root, "room_symlink", item.BaseRef, true); err == nil {
		t.Fatal("symlink path accepted for removal")
	}
}

func TestDirtyBaseCountsRenameAndExcludesLocalBusFiles(t *testing.T) {
	root := repoFixture(t)
	if err := os.MkdirAll(filepath.Join(root, ".aimebu"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".aimebu", "local.txt"), []byte("local"), 0600); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command("git", "-C", root, "mv", "tracked.txt", "renamed.txt").CombinedOutput(); err != nil {
		t.Fatalf("rename: %v %s", err, output)
	}
	item, err := Ensure(t.Context(), root, "room_rename", "")
	if err != nil || item.DirtyBase != 1 {
		t.Fatalf("renamed base count=%+v err=%v", item, err)
	}
}

// Git refuses a folder for reasons other than "not a repository" (it does not trust the owner, it cannot read it); the answer says what
// git said, so the owner does not go looking for a repository that is there.
func TestNotUsableSaysWhatGitSaid(t *testing.T) {
	cases := map[string]struct{ code, contains string }{
		"git rev-parse: exit status 128: fatal: not a git repository (or any of the parent directories): .git": {"not_git_repo", "not a Git repository"},
		"git rev-parse: exit status 128: fatal: detected dubious ownership in repository at '/srv/repo'":       {"git_unusable", "detected dubious ownership in repository at '/srv/repo'"},
		"git rev-parse: exit status 128: fatal: cannot change to '/srv/repo': Permission denied":               {"git_unusable", "cannot change to '/srv/repo': Permission denied"},
	}
	for text, want := range cases {
		err := notUsable(errors.New(text))
		var problem *Error
		if !errors.As(err, &problem) || problem.Code != want.code || !strings.Contains(problem.Error(), want.contains) {
			t.Errorf("%q -> %v", text, err)
		}
	}
	if err := notUsable(fmt.Errorf("git rev-parse: %w", exec.ErrNotFound)); !strings.Contains(err.Error(), "not installed") {
		t.Errorf("no git: %v", err)
	}
}

// A removed worktree's branch is set aside under a name of its own, so a worktree made later under the same name starts from the base, and the work is
// still on the old branch.
func TestRetireSetsTheKeptBranchAside(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	item, err := Ensure(ctx, root, "room_a-ada", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(item.Path, "tracked.txt"), []byte("ada\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "tracked.txt"}, {"commit", "-qm", "ada"}} {
		if output, err := exec.Command("git", append([]string{"-C", item.Path}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, output)
		}
	}
	if _, err := Retire(ctx, root, "room_a-ada"); err == nil {
		t.Fatal("a branch with a worktree standing was set aside")
	}
	if _, err := Remove(ctx, root, "room_a-ada", item.BaseRef, true); err != nil {
		t.Fatal(err)
	}
	first, err := Retire(ctx, root, "room_a-ada")
	if err != nil || first.Branch != "aimebu/room_a-ada-removed-1" || first.State != "removed" {
		t.Fatalf("retire = %+v %v", first, err)
	}
	if again, err := Retire(ctx, root, "room_a-ada"); err != nil || again.Branch != "" {
		t.Fatalf("a second call sets nothing aside: %+v %v", again, err)
	}
	// The work is on the old branch; the name is free and a new worktree under it starts from the base.
	if out, err := exec.Command("git", "-C", root, "log", "--format=%s", "-1", "aimebu/room_a-ada-removed-1").Output(); err != nil || strings.TrimSpace(string(out)) != "ada" {
		t.Fatalf("the work is on the set-aside branch: %q %v", out, err)
	}
	fresh, err := Ensure(ctx, root, "room_a-ada", item.BaseRef)
	if err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(fresh.Path, "tracked.txt")); err != nil || string(data) != "base\n" {
		t.Fatalf("a new worktree under the same name starts from the base: %q %v", data, err)
	}
	// A second agent with the same name that is removed in turn gets the next number.
	if _, err := Remove(ctx, root, "room_a-ada", item.BaseRef, true); err != nil {
		t.Fatal(err)
	}
	if second, err := Retire(ctx, root, "room_a-ada"); err != nil || second.Branch != "aimebu/room_a-ada-removed-2" {
		t.Fatalf("second retire = %+v %v", second, err)
	}
	if none, err := Retire(ctx, root, "room_never"); err != nil || none.Branch != "" {
		t.Fatalf("no branch, nothing to do: %+v %v", none, err)
	}
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// Work in a submodule or an embedded repository is invisible to a status that never goes into one, and git refuses to remove a worktree with a
// populated submodule, so Remove keeps such a worktree instead of failing; no program the repositories name may run while it checks.
func TestRemovePreservesWorktreeWithNestedRepository(t *testing.T) {
	root := repoFixture(t)
	marks := plantRepoPrograms(t, root)
	ctx := t.Context()
	// The test's own plain git calls may run the planted programs; only the ones made while Remove checks count.
	reset := func() {
		t.Helper()
		for _, name := range planted(t, marks) {
			if err := os.Remove(filepath.Join(marks, name)); err != nil {
				t.Fatal(err)
			}
		}
	}
	expectKept := func(room, baseRef, reason string) {
		t.Helper()
		reset()
		kept, err := Remove(ctx, root, room, baseRef, false)
		if err != nil || kept.State != "preserved" || kept.Reason != reason {
			t.Fatalf("%s: %+v %v, want preserved %q", room, kept, err, reason)
		}
		if got := planted(t, marks); len(got) != 0 {
			t.Fatalf("%s: the check ran planted programs: %v", room, got)
		}
	}
	embeddedRepo := func(dir string) {
		t.Helper()
		runGit(t, filepath.Dir(dir), "init", "-q", dir)
		runGit(t, dir, "config", "user.name", "Test")
		runGit(t, dir, "config", "user.email", "test@example.invalid")
		if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("one\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		runGit(t, dir, "add", "f.txt")
		runGit(t, dir, "commit", "-qm", "inner")
		filter := filepath.Join(t.TempDir(), "filter.sh")
		if err := testenv.WriteExecutable(filter, []byte("#!/bin/sh\ntouch '"+filepath.Join(marks, "inner-filter")+"'\ncat\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		runGit(t, dir, "config", "filter.x.clean", filter)
		if err := os.WriteFile(filepath.Join(dir, ".gitattributes"), []byte("* filter=x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("two\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// The nested-repository check runs before the dirty count, so the keep reason is the embedded repository itself and the
	// reclaim is skipped entirely: every candidate below it would be kept anyway, and the nested work is what nothing may touch.
	embedded, err := Ensure(ctx, root, "room_embedded", "")
	if err != nil {
		t.Fatal(err)
	}
	embeddedRepo(filepath.Join(embedded.Path, "inner"))
	expectKept("room_embedded", embedded.BaseRef, "contains an embedded repository")
	reset()
	if why, err := nestedRepos(ctx, embedded.Path); err != nil || why != "contains an embedded repository" {
		t.Fatalf("nestedRepos at the top level=%q %v", why, err)
	}
	if got := planted(t, marks); len(got) != 0 {
		t.Fatalf("the walk ran planted programs: %v", got)
	}

	// Ignored files under .aimebu/ do not count as dirty, so an embedded repository there is found by the walk.
	adapter, err := Ensure(ctx, root, "room_adapter_repo", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(adapter.Path, ".aimebu", "tool"), 0o755); err != nil {
		t.Fatal(err)
	}
	embeddedRepo(filepath.Join(adapter.Path, ".aimebu", "tool", "inner"))
	reset()
	if why, err := nestedRepos(ctx, adapter.Path); err != nil || why != "contains an embedded repository" {
		t.Fatalf("nestedRepos under .aimebu/=%q %v", why, err)
	}
	expectKept("room_adapter_repo", adapter.BaseRef, "contains an embedded repository")

	// A staged gitlink the base does not have.
	sub, err := Ensure(ctx, root, "room_submodule", "")
	if err != nil {
		t.Fatal(err)
	}
	runGit(t, sub.Path, "update-index", "--add", "--cacheinfo", "160000,"+runGit(t, root, "rev-parse", "HEAD")+",vendor/lib")
	expectKept("room_submodule", sub.BaseRef, "contains a changed submodule")

	// A forced removal is the owner's explicit choice: git removes a worktree with nested repositories when forced.
	for _, room := range []string{"room_embedded", "room_adapter_repo", "room_submodule"} {
		forced, err := Remove(ctx, root, room, "", true)
		if err != nil || forced.State != "removed" {
			t.Fatalf("forced removal of %s: %+v %v", room, forced, err)
		}
		if _, err := os.Stat(forced.Path); !os.IsNotExist(err) {
			t.Fatalf("%s still there after a forced removal: %v", room, err)
		}
	}

	clean, err := Ensure(ctx, root, "room_clean_nested", "")
	if err != nil {
		t.Fatal(err)
	}
	removed, err := Remove(ctx, root, "room_clean_nested", clean.BaseRef, false)
	if err != nil || removed.State != "removed" {
		t.Fatalf("clean worktree: %+v %v", removed, err)
	}
}

// A repository that commits a submodule gets worktrees whose submodule is not populated (`git worktree add` never populates one): such a
// clean, merged worktree is removed. One whose submodule is populated, or whose gitlink differs from the commit, is kept.
func TestRemoveWithCommittedSubmodule(t *testing.T) {
	root := repoFixture(t)
	ctx := t.Context()
	committedSubmodule(t, root)
	marks := plantRepoPrograms(t, root)

	fresh, err := Ensure(ctx, root, "room_fresh", "")
	if err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(filepath.Join(fresh.Path, "lib")); err != nil || len(entries) != 0 {
		t.Fatalf("a fresh worktree has an empty submodule folder: %v %v", entries, err)
	}
	if why, err := nestedRepos(ctx, fresh.Path); err != nil || why != "" {
		t.Fatalf("nestedRepos on a fresh worktree=%q %v", why, err)
	}
	for _, name := range planted(t, marks) {
		if err := os.Remove(filepath.Join(marks, name)); err != nil {
			t.Fatal(err)
		}
	}
	removed, err := Remove(ctx, root, "room_fresh", fresh.BaseRef, false)
	if err != nil || removed.State != "removed" {
		t.Fatalf("clean worktree of a repository with a submodule: %+v %v", removed, err)
	}
	if got := planted(t, marks); len(got) != 0 {
		t.Fatalf("the check ran planted programs: %v", got)
	}
	if _, err := os.Stat(removed.Path); !os.IsNotExist(err) {
		t.Fatalf("worktree still there: %v", err)
	}

	populated, err := Ensure(ctx, root, "room_populated", "")
	if err != nil {
		t.Fatal(err)
	}
	// What a submodule update leaves: a repository in the gitlink's folder.
	runGit(t, populated.Path, "init", "-q", "lib")
	kept, err := Remove(ctx, root, "room_populated", populated.BaseRef, false)
	if err != nil || kept.State != "preserved" || kept.Reason != "contains a checked-out submodule" {
		t.Fatalf("populated submodule: %+v %v", kept, err)
	}

	moved, err := Ensure(ctx, root, "room_moved", "")
	if err != nil {
		t.Fatal(err)
	}
	runGit(t, moved.Path, "update-index", "--cacheinfo", "160000,"+runGit(t, root, "rev-parse", "HEAD")+",lib")
	kept, err = Remove(ctx, root, "room_moved", moved.BaseRef, false)
	if err != nil || kept.State != "preserved" || kept.Reason != "contains a changed submodule" {
		t.Fatalf("staged gitlink change: %+v %v", kept, err)
	}

	gone, err := Ensure(ctx, root, "room_gone", "")
	if err != nil {
		t.Fatal(err)
	}
	runGit(t, gone.Path, "update-index", "--force-remove", "lib")
	kept, err = Remove(ctx, root, "room_gone", gone.BaseRef, false)
	if err != nil || kept.State != "preserved" || kept.Reason != "contains a changed submodule" {
		t.Fatalf("staged gitlink removal: %+v %v", kept, err)
	}

	for _, room := range []string{"room_populated", "room_moved", "room_gone"} {
		forced, err := Remove(ctx, root, room, "", true)
		if err != nil || forced.State != "removed" {
			t.Fatalf("forced removal of %s: %+v %v", room, forced, err)
		}
		if _, err := os.Stat(forced.Path); !os.IsNotExist(err) {
			t.Fatalf("%s still there after a forced removal: %v", room, err)
		}
	}
}

// committedSubmodule commits a gitlink lib to root, with its .gitmodules: the commit a submodule add would make, without the clone (the tests'
// PATH has no transport helpers).
func committedSubmodule(t *testing.T, root string) {
	t.Helper()
	lib := repoFixture(t)
	if err := os.WriteFile(filepath.Join(root, ".gitmodules"), []byte("[submodule \"lib\"]\n\tpath = lib\n\turl = "+lib+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(t, root, "add", ".gitmodules")
	runGit(t, root, "update-index", "--add", "--cacheinfo", "160000,"+runGit(t, lib, "rev-parse", "HEAD")+",lib")
	runGit(t, root, "commit", "-qm", "add lib")
}

// The status does not look for untracked files inside a gitlink's folder, so a file put in an unpopulated submodule folder would be deleted
// with the worktree: it is kept.
func TestRemoveKeepsFilesInAnUnpopulatedSubmoduleFolder(t *testing.T) {
	root := repoFixture(t)
	committedSubmodule(t, root)
	item, err := Ensure(t.Context(), root, "room_loose", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(item.Path, "lib", "user.txt"), []byte("work\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if n, err := dirtyCount(t.Context(), item.Path, true); err != nil || n != 0 {
		t.Fatalf("the premise: the status does not see the file: %d %v", n, err)
	}
	kept, err := Remove(t.Context(), root, "room_loose", item.BaseRef, false)
	if err != nil || kept.State != "preserved" || kept.Reason != "contains files in a submodule folder" {
		t.Fatalf("file in a submodule folder: %+v %v", kept, err)
	}
	if data, err := os.ReadFile(filepath.Join(item.Path, "lib", "user.txt")); err != nil || string(data) != "work\n" {
		t.Fatalf("the file is still there: %q %v", data, err)
	}
}

// A repository made inside a folder the parent tracks is invisible to the status (the folder is not untracked) and to ls-files (no gitlink),
// so its own branches would be deleted with the worktree: the walk keeps it.
func TestRemoveKeepsAnEmbeddedRepositoryInATrackedFolder(t *testing.T) {
	root := repoFixture(t)
	if err := os.MkdirAll(filepath.Join(root, "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "pkg", "a"), []byte("a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(t, root, "add", "pkg/a")
	runGit(t, root, "commit", "-qm", "pkg")
	item, err := Ensure(t.Context(), root, "room_inner", "")
	if err != nil {
		t.Fatal(err)
	}
	pkg := filepath.Join(item.Path, "pkg")
	runGit(t, item.Path, "init", "-q", "pkg")
	runGit(t, pkg, "config", "user.name", "Test")
	runGit(t, pkg, "config", "user.email", "test@example.invalid")
	runGit(t, pkg, "add", "a")
	runGit(t, pkg, "commit", "-qm", "inner")
	initial := runGit(t, pkg, "symbolic-ref", "--short", "HEAD")
	runGit(t, pkg, "switch", "-qc", "other")
	runGit(t, pkg, "commit", "-q", "--allow-empty", "-m", "only on other")
	runGit(t, pkg, "switch", "-q", initial)
	if n, err := dirtyCount(t.Context(), item.Path, true); err != nil || n != 0 {
		t.Fatalf("the premise: the status is clean: %d %v", n, err)
	}
	kept, err := Remove(t.Context(), root, "room_inner", item.BaseRef, false)
	if err != nil || kept.State != "preserved" || kept.Reason != "contains an embedded repository" {
		t.Fatalf("embedded repository in a tracked folder: %+v %v", kept, err)
	}
	if got := runGit(t, pkg, "log", "--format=%s", "-1", "other"); got != "only on other" {
		t.Fatalf("the inner branch is still there: %q", got)
	}
}

// A deinitialized submodule leaves its folder empty but its repository in the worktree's git dir, under modules/; git refuses to remove such a
// worktree, so Remove keeps it with a reason instead of failing.
func TestRemoveKeepsADeinitializedSubmodule(t *testing.T) {
	root := repoFixture(t)
	committedSubmodule(t, root)
	item, err := Ensure(t.Context(), root, "room_deinit", "")
	if err != nil {
		t.Fatal(err)
	}
	gitDir := runGit(t, item.Path, "rev-parse", "--absolute-git-dir")
	// What `git submodule update --init` and then `git submodule deinit lib` leave behind (the fixture cannot clone).
	if err := os.MkdirAll(filepath.Join(gitDir, "modules", "lib"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gitDir, "modules", "lib", "HEAD"), []byte("ref: refs/heads/master\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", root, "worktree", "remove", "--", item.Path).CombinedOutput(); err == nil {
		t.Fatalf("the premise: git refuses the removal: %s", out)
	}
	kept, err := Remove(t.Context(), root, "room_deinit", item.BaseRef, false)
	if err != nil || kept.State != "preserved" || kept.Reason != "contains a checked-out submodule" {
		t.Fatalf("deinitialized submodule: %+v %v", kept, err)
	}
	forced, err := Remove(t.Context(), root, "room_deinit", "", true)
	if err != nil || forced.State != "removed" {
		t.Fatalf("forced removal: %+v %v", forced, err)
	}
}

// A path the walk cannot read may hide a repository: the worktree is kept, and that is an answer, not an error.
func TestRemoveKeepsAWorktreeWithAnUnreadablePath(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root: a path cannot be made unreadable")
	}
	root := repoFixture(t)
	if err := os.MkdirAll(filepath.Join(root, "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "pkg", "a"), []byte("a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGit(t, root, "add", "pkg/a")
	runGit(t, root, "commit", "-qm", "pkg")
	item, err := Ensure(t.Context(), root, "room_unreadable", "")
	if err != nil {
		t.Fatal(err)
	}
	locked := filepath.Join(item.Path, "pkg")
	if err := os.Chmod(locked, 0o300); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	if _, err := os.ReadDir(locked); err == nil {
		t.Skip("the folder is still readable: this file system ignores the mode")
	}
	kept, err := Remove(t.Context(), root, "room_unreadable", item.BaseRef, false)
	if err != nil || kept.State != "preserved" || kept.Reason != "could not read pkg" {
		t.Fatalf("unreadable path: %+v %v", kept, err)
	}
}

// Over the walk's bound the worktree is kept rather than guessed at.
func TestRemoveKeepsATreeTooLargeToCheck(t *testing.T) {
	root := repoFixture(t)
	item, err := Ensure(t.Context(), root, "room_large", "")
	if err != nil {
		t.Fatal(err)
	}
	saved := maxNestedScan
	maxNestedScan = 1
	t.Cleanup(func() { maxNestedScan = saved })
	kept, err := Remove(t.Context(), root, "room_large", item.BaseRef, false)
	if err != nil || kept.State != "preserved" || kept.Reason != "too many files to check" {
		t.Fatalf("tree over the bound: %+v %v", kept, err)
	}
}

// A cancelled context ends the walk with the worktree kept and nothing deleted.
func TestWalkForReposHonoursTheContext(t *testing.T) {
	root := repoFixture(t)
	item, err := Ensure(t.Context(), root, "room_cancelled", "")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if why := walkForRepos(ctx, item.Path); why != "check interrupted" {
		t.Fatalf("walk with a cancelled context=%q", why)
	}
	if why := walkForRepos(t.Context(), item.Path); why != "" {
		t.Fatalf("walk with a live context=%q", why)
	}
	if _, err := os.Stat(item.Path); err != nil {
		t.Fatalf("the worktree must remain: %v", err)
	}
}

// Reasons name a path inside the worktree, never a host path.
func TestWalkReasonsAreRelativeToTheWorktree(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "a", "b"), 0o755); err != nil {
		t.Fatal(err)
	}
	locked := filepath.Join(dir, "a", "b")
	if err := os.Chmod(locked, 0o300); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	if _, err := os.ReadDir(locked); err == nil {
		t.Skip("the folder is still readable: this file system ignores the mode")
	}
	if why := walkForRepos(t.Context(), dir); why != "could not read a/b" {
		t.Fatalf("reason=%q", why)
	}
}

func gitIn(t *testing.T, root string, args ...string) string {
	t.Helper()
	output, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v %s", args, err, output)
	}
	return strings.TrimSpace(string(output))
}

// TestEnsureBaseRefKinds makes a worktree from every kind of base ref a caller can send (room creation and a spawn's base_ref both end here).
// Each ref that names a commit works; one that does not says which git step failed and why.
func TestEnsureBaseRefKinds(t *testing.T) {
	ctx := context.Background()
	for _, test := range []struct {
		name  string
		setup func(t *testing.T, root string) (ref string)
		fail  string // a part of the error, or "" when the worktree is made
	}{
		{"branch", func(t *testing.T, root string) string { gitIn(t, root, "branch", "feature"); return "feature" }, ""},
		{"full sha", func(t *testing.T, root string) string { return gitIn(t, root, "rev-parse", "HEAD") }, ""},
		{"short sha", func(t *testing.T, root string) string { return gitIn(t, root, "rev-parse", "--short", "HEAD") }, ""},
		{"tag", func(t *testing.T, root string) string { gitIn(t, root, "tag", "v1"); return "v1" }, ""},
		{"annotated tag", func(t *testing.T, root string) string { gitIn(t, root, "tag", "-a", "-m", "x", "v2"); return "v2" }, ""},
		{"remote-only branch", func(t *testing.T, root string) string {
			gitIn(t, root, "update-ref", "refs/remotes/origin/rel", "HEAD")
			return "origin/rel"
		}, ""},
		{"branch checked out in another worktree", func(t *testing.T, root string) string {
			gitIn(t, root, "worktree", "add", "-q", "-b", "elsewhere", filepath.Join(t.TempDir(), "other"))
			return "elsewhere"
		}, ""},
		{"missing ref", func(t *testing.T, root string) string { return "nope" }, "git rev-parse: fatal"},
		{"option-like ref", func(t *testing.T, root string) string { return "--all" }, "git rev-parse"},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := repoFixture(t)
			ref := test.setup(t, root)
			result, err := Ensure(ctx, root, "room_ref", ref)
			if test.fail != "" {
				var typed *Error
				if !errors.As(err, &typed) || typed.Code != "invalid_base" || !strings.Contains(err.Error(), test.fail) || !strings.Contains(err.Error(), `"`+ref+`"`) {
					t.Fatalf("err=%v", err)
				}
				return
			}
			if err != nil || result.State != "ready" || result.BaseCommit != gitIn(t, root, "rev-parse", "HEAD") {
				t.Fatalf("result=%+v err=%v", result, err)
			}
		})
	}
}

func TestEnsureBaseRefThatMovesKeepsTheRoomsBranch(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	gitIn(t, root, "branch", "moving")
	first, err := Ensure(ctx, root, "room_move", "moving")
	if err != nil {
		t.Fatal(err)
	}
	gitIn(t, root, "commit", "-q", "--allow-empty", "-m", "next")
	gitIn(t, root, "branch", "-f", "moving", "HEAD")
	again, err := Ensure(ctx, root, "room_move", "moving")
	if err != nil || again.Path != first.Path || again.State != "ready" {
		t.Fatalf("again=%+v err=%v", again, err)
	}
}

func TestEnsureSaysWhichGitStepFailed(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	// The room's branch exists and is checked out at another path: adding it again is refused by git.
	gitIn(t, root, "worktree", "add", "-q", "-b", "aimebu/room_busy", filepath.Join(t.TempDir(), "busy"))
	_, err := Ensure(ctx, root, "room_busy", "")
	var typed *Error
	if !errors.As(err, &typed) || typed.Code != "branch_conflict" || !strings.Contains(err.Error(), "git worktree: ") || !strings.Contains(err.Error(), "fatal: ") || !strings.Contains(err.Error(), "aimebu/room_busy") {
		t.Fatalf("err=%v", err)
	}
}

// A room worktree whose commits landed in the base as cherry-picks (pins are
// cherry-picked, and a re-signed master re-creates every commit) is merged:
// the check is patch equivalence, not ancestry.
func TestRemoveCountsAPatchEquivalentCommitAsMerged(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	item, err := Ensure(ctx, root, "room_eq", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(item.Path, "tracked.txt"), []byte("room\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, item.Path, "add", "tracked.txt")
	gitIn(t, item.Path, "commit", "-qm", "room work")
	pin := gitIn(t, item.Path, "rev-parse", "HEAD")
	gitIn(t, root, "cherry-pick", pin)
	// A different message leaves the same patch, so the SHA differs and the patch-id does not.
	gitIn(t, root, "commit", "-q", "--amend", "-m", "landed differently")
	removed, err := Remove(ctx, root, "room_eq", item.BaseRef, false)
	if err != nil || removed.State != "removed" {
		t.Fatalf("patch-equivalent=%+v err=%v", removed, err)
	}
}

// Only some of the branch's commits landed: the worktree stays, as unmerged
// work does.
func TestRemovePreservesAPartiallyLandedBranch(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	item, err := Ensure(ctx, root, "room_partial", "")
	if err != nil {
		t.Fatal(err)
	}
	for i, content := range []string{"first\n", "second\n"} {
		if err := os.WriteFile(filepath.Join(item.Path, fmt.Sprintf("file%d.txt", i)), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		gitIn(t, item.Path, "add", ".")
		gitIn(t, item.Path, "commit", "-qm", fmt.Sprintf("room %d", i))
	}
	first := gitIn(t, item.Path, "rev-parse", "HEAD~")
	gitIn(t, root, "cherry-pick", first)
	kept, err := Remove(ctx, root, "room_partial", item.BaseRef, false)
	if err != nil || kept.State != "preserved" || kept.Reason != "room branch has unmerged commits" {
		t.Fatalf("partially landed=%+v err=%v", kept, err)
	}
}

// A squash of several room commits is one commit whose patch matches none of
// them: the branch is not merged and the worktree stays.
func TestRemovePreservesASquashedBranch(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	item, err := Ensure(ctx, root, "room_squash", "")
	if err != nil {
		t.Fatal(err)
	}
	for i, content := range []string{"one\n", "two\n"} {
		if err := os.WriteFile(filepath.Join(item.Path, fmt.Sprintf("file%d.txt", i)), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		gitIn(t, item.Path, "add", ".")
		gitIn(t, item.Path, "commit", "-qm", fmt.Sprintf("room %d", i))
	}
	gitIn(t, root, "merge", "--squash", item.Branch)
	gitIn(t, root, "commit", "-qm", "squashed the room")
	// The base moves on after the squash, so its tree no longer equals the branch tree: only the patch-id check decides, and the
	// squash's patch matches neither branch commit.
	if err := os.WriteFile(filepath.Join(root, "tracked.txt"), []byte("base moved\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, root, "add", "tracked.txt")
	gitIn(t, root, "commit", "-qm", "base moves on")
	kept, err := Remove(ctx, root, "room_squash", item.BaseRef, false)
	if err != nil || kept.State != "preserved" || kept.Reason != "room branch has unmerged commits" {
		t.Fatalf("squashed=%+v err=%v", kept, err)
	}
}

// A squash whose resulting tree is exactly the base tip's tree introduced no net change: tree equality counts it as landed even though
// none of the branch's commit patches matches the squash commit.
func TestRemoveCountsASquashedBranchWithTheBaseTreeAsMerged(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	item, err := Ensure(ctx, root, "room_squash_tree", "")
	if err != nil {
		t.Fatal(err)
	}
	for i, content := range []string{"one\n", "two\n"} {
		if err := os.WriteFile(filepath.Join(item.Path, fmt.Sprintf("file%d.txt", i)), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		gitIn(t, item.Path, "add", ".")
		gitIn(t, item.Path, "commit", "-qm", fmt.Sprintf("room %d", i))
	}
	gitIn(t, root, "merge", "--squash", item.Branch)
	gitIn(t, root, "commit", "-qm", "squashed the room")
	removed, err := Remove(ctx, root, "room_squash_tree", item.BaseRef, false)
	if err != nil || removed.State != "removed" {
		t.Fatalf("squashed to base tree=%+v err=%v", removed, err)
	}
}

// A branch that commits work and then reverts it has the base tree again, even
// though git cherry still lists both commits as unlanded: exact tree equality
// counts it as landed.
func TestRemoveCountsABranchThatRevertsToItsBaseTreeAsMerged(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	item, err := Ensure(ctx, root, "room_revert", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(item.Path, "tracked.txt"), []byte("room\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, item.Path, "add", "tracked.txt")
	gitIn(t, item.Path, "commit", "-qm", "change")
	if err := os.WriteFile(filepath.Join(item.Path, "tracked.txt"), []byte("base\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, item.Path, "add", "tracked.txt")
	gitIn(t, item.Path, "commit", "-qm", "revert")
	removed, err := Remove(ctx, root, "room_revert", item.BaseRef, false)
	if err != nil || removed.State != "removed" {
		t.Fatalf("reverted-to-base=%+v err=%v", removed, err)
	}
}

// A branch with only an empty commit changes nothing, so its tree equals the
// base tree; git cherry calls the empty commit unlanded, tree equality does not.
func TestRemoveCountsAnEmptyCommitBranchAsMerged(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	item, err := Ensure(ctx, root, "room_empty", "")
	if err != nil {
		t.Fatal(err)
	}
	gitIn(t, item.Path, "commit", "-q", "--allow-empty", "-m", "nothing changes")
	removed, err := Remove(ctx, root, "room_empty", item.BaseRef, false)
	if err != nil || removed.State != "removed" {
		t.Fatalf("empty-commit=%+v err=%v", removed, err)
	}
}

// The branch reached the current base tip's tree by different commits, so
// none of its patches match the base's single commit: exact tree equality
// with the resolved base tip counts it as landed before the patch-id check.
func TestRemoveCountsABranchWithTheCurrentBaseTreeAsMerged(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	item, err := Ensure(ctx, root, "room_tree", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, content := range []string{"one\n", "two\n"} {
		if err := os.WriteFile(filepath.Join(item.Path, "tracked.txt"), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		gitIn(t, item.Path, "add", "tracked.txt")
		gitIn(t, item.Path, "commit", "-qm", "room step")
	}
	if err := os.WriteFile(filepath.Join(root, "tracked.txt"), []byte("two\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, root, "add", "tracked.txt")
	gitIn(t, root, "commit", "-qm", "base reaches the same tree")
	removed, err := Remove(ctx, root, "room_tree", item.BaseRef, false)
	if err != nil || removed.State != "removed" {
		t.Fatalf("same-tree=%+v err=%v", removed, err)
	}
}

// A recorded base ref that is a commit, not a branch (a raw SHA, or HEAD
// while the project folder was detached), can never contain the room's later
// commits, so the check uses the project's default branch.
func TestRemoveUsesTheDefaultBranchForARecordedCommit(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	baseSHA := gitIn(t, root, "rev-parse", "HEAD")
	item, err := Ensure(ctx, root, "room_sha", baseSHA)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(item.Path, "tracked.txt"), []byte("room\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, item.Path, "add", "tracked.txt")
	gitIn(t, item.Path, "commit", "-qm", "room work")
	// The same patch landed on the default branch (master): removed.
	gitIn(t, root, "cherry-pick", gitIn(t, item.Path, "rev-parse", "HEAD"))
	removed, err := Remove(ctx, root, "room_sha", baseSHA, false)
	if err != nil || removed.State != "removed" {
		t.Fatalf("sha base merged=%+v err=%v", removed, err)
	}
	// A second room whose patch never landed: preserved against the default branch.
	other, err := Ensure(ctx, root, "room_sha_kept", baseSHA)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other.Path, "other.txt"), []byte("kept\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, other.Path, "add", "other.txt")
	gitIn(t, other.Path, "commit", "-qm", "never landed")
	kept, err := Remove(ctx, root, "room_sha_kept", baseSHA, false)
	if err != nil || kept.State != "preserved" || kept.Reason != "room branch has unmerged commits" {
		t.Fatalf("sha base unmerged=%+v err=%v", kept, err)
	}
}

// A recorded branch name is resolved when the removal runs, not when the
// worktree was made: commits the base gained since do not unmerge the room.
func TestRemoveResolvesTheBaseBranchAtRemovalTime(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	item, err := Ensure(ctx, root, "room_late", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(item.Path, "tracked.txt"), []byte("room\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, item.Path, "add", "tracked.txt")
	gitIn(t, item.Path, "commit", "-qm", "room work")
	gitIn(t, root, "cherry-pick", gitIn(t, item.Path, "rev-parse", "HEAD"))
	// The base advanced after the pin landed.
	gitIn(t, root, "commit", "-q", "--allow-empty", "-m", "later base work")
	removed, err := Remove(ctx, root, "room_late", item.BaseRef, false)
	if err != nil || removed.State != "removed" {
		t.Fatalf("moved base=%+v err=%v", removed, err)
	}
}

// A project whose rooms are cut from a local, never pushed branch (rust) keeps
// its room branches current there, while origin's default branch (main) never
// sees them. The recorded base was a SHA, so the merged check must accept the
// branch the project folder has checked out, not only the remote's default.
// The branch itself survives the removal.
func TestRemoveMergesIntoLocalNonDefaultBase(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	baseSHA := gitIn(t, root, "rev-parse", "HEAD")
	gitIn(t, root, "branch", "main", baseSHA)
	gitIn(t, root, "branch", "rust", baseSHA)
	gitIn(t, root, "update-ref", "refs/remotes/origin/main", baseSHA)
	gitIn(t, root, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	gitIn(t, root, "checkout", "-q", "rust")
	item, err := Ensure(ctx, root, "room_rust", baseSHA)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(item.Path, "tracked.txt"), []byte("room\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, item.Path, "add", "tracked.txt")
	gitIn(t, item.Path, "commit", "-qm", "room work")
	roomTip := gitIn(t, item.Path, "rev-parse", "HEAD")
	// The room's commit lands on the project's own branch (rust), never on main.
	gitIn(t, root, "merge", "--ff-only", roomTip)
	if got := gitIn(t, root, "rev-parse", "rust"); got != roomTip {
		t.Fatalf("rust=%s want room tip %s", got, roomTip)
	}
	removed, err := Remove(ctx, root, "room_rust", baseSHA, false)
	if err != nil || removed.State != "removed" {
		t.Fatalf("fast-forwarded into rust kept the worktree: %+v err=%v", removed, err)
	}
	if _, err := os.Stat(item.Path); !os.IsNotExist(err) {
		t.Fatalf("worktree path still there after removal: %v", err)
	}
	if got := gitIn(t, root, "rev-parse", "--verify", "refs/heads/"+item.Branch); got != roomTip {
		t.Fatalf("branch tip=%s want %s", got, roomTip)
	}
}

// A room cut from a local, never pushed branch (rust) whose commit is
// cherry-picked there (a new SHA, same patch) counts as merged even though
// origin's default branch (main) never sees it.
func TestRemoveMergesCherryPickedIntoLocalNonDefaultBase(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	baseSHA := gitIn(t, root, "rev-parse", "HEAD")
	gitIn(t, root, "branch", "main", baseSHA)
	gitIn(t, root, "branch", "rust", baseSHA)
	gitIn(t, root, "update-ref", "refs/remotes/origin/main", baseSHA)
	gitIn(t, root, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	gitIn(t, root, "checkout", "-q", "rust")
	gitIn(t, root, "commit", "-q", "--allow-empty", "-m", "rust work before the room")
	item, err := Ensure(ctx, root, "room_rust_pick", baseSHA)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(item.Path, "tracked.txt"), []byte("room pick\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, item.Path, "add", "tracked.txt")
	gitIn(t, item.Path, "commit", "-qm", "room pick")
	roomTip := gitIn(t, item.Path, "rev-parse", "HEAD")
	// Cherry-pick onto the project's current branch (rust); main stays at baseSHA.
	gitIn(t, root, "cherry-pick", roomTip)
	picked := gitIn(t, root, "rev-parse", "HEAD")
	if picked == roomTip {
		t.Fatalf("cherry-pick kept the same SHA: %s", picked)
	}
	if got := gitIn(t, root, "rev-parse", "main"); got != baseSHA {
		t.Fatalf("main moved from base: %s want %s", got, baseSHA)
	}
	removed, err := Remove(ctx, root, "room_rust_pick", baseSHA, false)
	if err != nil || removed.State != "removed" {
		t.Fatalf("cherry-picked into rust kept the worktree: %+v err=%v", removed, err)
	}
	if _, err := os.Stat(item.Path); !os.IsNotExist(err) {
		t.Fatalf("worktree path still there after removal: %v", err)
	}
}

// A built closed room's worktree is removed although its build output is ignored: a non-force removal deletes ignored
// files, and a target/ or a nested node_modules/ is regenerable. The branch itself is kept.
func TestRemoveClosedRoomReclaimsBuildDirs(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("target/\nnode_modules/\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, root, "add", ".gitignore")
	gitIn(t, root, "commit", "-qm", "ignore the build")
	item, err := Ensure(ctx, root, "room_build", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(item.Path, "target"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(item.Path, "target", "out"), []byte("built\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(item.Path, "pkg", "node_modules"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(item.Path, "pkg", "node_modules", "dep"), []byte("dep\n"), 0600); err != nil {
		t.Fatal(err)
	}
	tip := gitIn(t, item.Path, "rev-parse", "HEAD")
	removed, err := RemoveClosedRoom(ctx, root, "room_build", item.BaseRef, DefaultReclaimableBuildDirs)
	if err != nil || removed.State != "removed" {
		t.Fatalf("reclaimable build output kept the worktree: %+v err=%v", removed, err)
	}
	if _, err := os.Stat(item.Path); !os.IsNotExist(err) {
		t.Fatalf("worktree path still there after removal: %v", err)
	}
	if got := gitIn(t, root, "rev-parse", "--verify", "refs/heads/"+item.Branch); got != tip {
		t.Fatalf("branch tip=%s want %s", got, tip)
	}
}

// An ignored file that is not reclaimable build output keeps the worktree, and the reason names it so a person can clean it up by hand;
// a reclaimable target/ beside it does not.
func TestRemoveClosedRoomKeepsOtherIgnoredFiles(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("target/\nscratch.go\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, root, "add", ".gitignore")
	gitIn(t, root, "commit", "-qm", "ignore build and scratch")
	item, err := Ensure(ctx, root, "room_scratch", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(item.Path, "target"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(item.Path, "target", "out"), []byte("built\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(item.Path, "scratch.go"), []byte("package main\n"), 0600); err != nil {
		t.Fatal(err)
	}
	kept, err := RemoveClosedRoom(ctx, root, "room_scratch", item.BaseRef, DefaultReclaimableBuildDirs)
	if err != nil || kept.State != "preserved" {
		t.Fatalf("ignored scratch file was dropped: %+v err=%v", kept, err)
	}
	if !strings.Contains(kept.Reason, "1 ignored file kept") || !strings.Contains(kept.Reason, "scratch.go") {
		t.Fatalf("reason does not name the kept file: %q", kept.Reason)
	}
	if _, err := os.Stat(item.Path); err != nil {
		t.Fatalf("worktree path gone after a preserved removal: %v", err)
	}
}

// The project's list decides which directories are reclaimable: with only "out", an ignored dist/ still keeps the worktree.
func TestRemoveClosedRoomRespectsCustomReclaimableDirs(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("out/\ndist/\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, root, "add", ".gitignore")
	gitIn(t, root, "commit", "-qm", "ignore out and dist")
	item, err := Ensure(ctx, root, "room_custom", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"out", "dist"} {
		if err := os.MkdirAll(filepath.Join(item.Path, dir), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(item.Path, dir, "x"), []byte(dir+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	kept, err := RemoveClosedRoom(ctx, root, "room_custom", item.BaseRef, []string{"out"})
	if err != nil || kept.State != "preserved" || !strings.Contains(kept.Reason, "dist") {
		t.Fatalf("a custom list did not keep dist/: %+v err=%v", kept, err)
	}
	if err := os.RemoveAll(filepath.Join(item.Path, "dist")); err != nil {
		t.Fatal(err)
	}
	removed, err := RemoveClosedRoom(ctx, root, "room_custom", item.BaseRef, []string{"out"})
	if err != nil || removed.State != "removed" {
		t.Fatalf("the custom list did not reclaim out/: %+v err=%v", removed, err)
	}
}

// The closed-room removal still keeps a worktree with an untracked, non-ignored file.
func TestRemoveClosedRoomPreservesUntrackedFile(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	item, err := Ensure(ctx, root, "room_untracked", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(item.Path, "untracked.txt"), []byte("keep\n"), 0600); err != nil {
		t.Fatal(err)
	}
	kept, err := RemoveClosedRoom(ctx, root, "room_untracked", item.BaseRef, DefaultReclaimableBuildDirs)
	if err != nil || kept.State != "preserved" {
		t.Fatalf("untracked file was dropped: %+v err=%v", kept, err)
	}
	if _, err := os.Stat(item.Path); err != nil {
		t.Fatalf("worktree path gone after a preserved removal: %v", err)
	}
}

// A manual removal from a live room keeps today's rule: every ignored file is work to preserve, build output included.
func TestRemoveKeepsIgnoredFilesForManualRemoval(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("target/\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, root, "add", ".gitignore")
	gitIn(t, root, "commit", "-qm", "ignore the build")
	item, err := Ensure(ctx, root, "room_manual_ignored", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(item.Path, "target"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(item.Path, "target", "out"), []byte("built\n"), 0600); err != nil {
		t.Fatal(err)
	}
	kept, err := Remove(ctx, root, "room_manual_ignored", item.BaseRef, false)
	if err != nil || kept.State != "preserved" {
		t.Fatalf("manual removal dropped ignored files: %+v err=%v", kept, err)
	}
	if _, err := os.Stat(item.Path); err != nil {
		t.Fatalf("worktree path gone after a preserved removal: %v", err)
	}
}

// A loose scratch file directly under .aimebu/ is a person's work, not aimebu's runtime, so it keeps the worktree and the reason names it;
// aimebu's own runtime subdirectories under .aimebu/ do not keep it.
func TestRemoveClosedRoomKeepsLooseScratchFileUnderAimebu(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	item, err := Ensure(ctx, root, "room_scratch_aimebu", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(item.Path, ".aimebu", "commands"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(item.Path, ".aimebu", "commands", "job.log"), []byte("runtime\n"), 0600); err != nil {
		t.Fatal(err)
	}
	scratch := filepath.Join(item.Path, ".aimebu", "rust-check-ab12.log")
	if err := os.WriteFile(scratch, []byte("scratch\n"), 0600); err != nil {
		t.Fatal(err)
	}
	kept, err := RemoveClosedRoom(ctx, root, "room_scratch_aimebu", item.BaseRef, DefaultReclaimableBuildDirs)
	if err != nil || kept.State != "preserved" {
		t.Fatalf("loose .aimebu/ scratch file was dropped: %+v err=%v", kept, err)
	}
	if !strings.Contains(kept.Reason, ".aimebu/rust-check-ab12.log") || strings.Contains(kept.Reason, "commands") {
		t.Fatalf("reason does not name the scratch file alone: %q", kept.Reason)
	}
	if err := os.Remove(scratch); err != nil {
		t.Fatal(err)
	}
	removed, err := RemoveClosedRoom(ctx, root, "room_scratch_aimebu", item.BaseRef, DefaultReclaimableBuildDirs)
	if err != nil || removed.State != "removed" {
		t.Fatalf("aimebu runtime alone kept the worktree: %+v err=%v", removed, err)
	}
}

// A clean closed-room worktree whose branch is unmerged is removed by the sweep rule with the branch kept, but not while the guard
// says an active command works in it or another record owns it: the guard's answer decides, and a refused look leaves the folder, its
// build output and the branch untouched.
func TestRemoveClosedRoomGuardedSkipsCleanUnmergedRemovalWhileInUse(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("target/\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, root, "add", ".gitignore")
	gitIn(t, root, "commit", "-qm", "ignore the build")
	item, err := Ensure(ctx, root, "room_guarded_build", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(item.Path, "work.txt"), []byte("work\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, item.Path, "add", "work.txt")
	gitIn(t, item.Path, "commit", "-qm", "unmerged work")
	out := filepath.Join(item.Path, "target", "out")
	if err := os.MkdirAll(filepath.Dir(out), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out, []byte("built\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name         string
		code         string
		inUse, owned bool
		guardErr     error
	}{
		{"in use", "worktree_in_use", true, false, nil},
		{"owned by another record", "worktree_owned", false, true, nil},
		{"guard failed", "", false, false, errors.New("server did not answer")},
	} {
		_, err := RemoveClosedRoomGuarded(ctx, root, "room_guarded_build", item.BaseRef, DefaultReclaimableBuildDirs,
			func(context.Context, string) (bool, bool, error) { return tc.inUse, tc.owned, tc.guardErr })
		if tc.code == "" {
			if err == nil {
				t.Fatalf("%s: a failed guard must refuse the removal", tc.name)
			}
		} else {
			var problem *Error
			if !errors.As(err, &problem) || problem.Code != tc.code {
				t.Fatalf("%s: got %v, want %s", tc.name, err, tc.code)
			}
		}
		if _, statErr := os.Stat(out); statErr != nil {
			t.Fatalf("%s: build output removed beneath a guarded worktree: %v", tc.name, statErr)
		}
		if _, statErr := os.Stat(item.Path); statErr != nil {
			t.Fatalf("%s: worktree removed beneath a guarded look: %v", tc.name, statErr)
		}
	}
	removed, err := RemoveClosedRoomGuarded(ctx, root, "room_guarded_build", item.BaseRef, DefaultReclaimableBuildDirs,
		func(context.Context, string) (bool, bool, error) { return false, false, nil })
	if err != nil || removed.State != "removed" || removed.Reason != "branch unmerged; worktree reclaimed, branch kept" {
		t.Fatalf("idle worktree: removed=%+v err=%v", removed, err)
	}
	if _, statErr := os.Stat(item.Path); !os.IsNotExist(statErr) {
		t.Fatalf("idle removal left the directory: %v", statErr)
	}
	gitIn(t, root, "rev-parse", "--verify", "refs/heads/"+item.Branch)
}

// A clean, merged closed-room worktree whose folder a queued or running command still works in is refused before Git runs: the
// removal answers the guard's typed error, the directory and the branch stand, and nothing is reclaimed. With the guard idle the
// same removal removes the worktree.
func TestRemoveClosedRoomGuardedRefusesCleanRemovalWhileInUse(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	item, err := Ensure(ctx, root, "room_guarded_clean", "")
	if err != nil {
		t.Fatal(err)
	}
	inUse := true
	_, err = RemoveClosedRoomGuarded(ctx, root, "room_guarded_clean", item.BaseRef, DefaultReclaimableBuildDirs,
		func(context.Context, string) (bool, bool, error) { return inUse, false, nil })
	var problem *Error
	if !errors.As(err, &problem) || problem.Code != "worktree_in_use" {
		t.Fatalf("a clean worktree with a live command must be refused, got %v", err)
	}
	if _, statErr := os.Stat(item.Path); statErr != nil {
		t.Fatalf("refused removal removed the directory: %v", statErr)
	}
	gitIn(t, root, "rev-parse", "--verify", "refs/heads/"+item.Branch)
	inUse = false
	removed, err := RemoveClosedRoomGuarded(ctx, root, "room_guarded_clean", item.BaseRef, DefaultReclaimableBuildDirs,
		func(context.Context, string) (bool, bool, error) { return inUse, false, nil })
	if err != nil || removed.State != "removed" {
		t.Fatalf("an idle guard must not keep a clean worktree: %+v err=%v", removed, err)
	}
	if _, statErr := os.Stat(item.Path); !os.IsNotExist(statErr) {
		t.Fatalf("idle removal left the directory: %v", statErr)
	}
}

// Reserved scratch and cache below .aimebu/tmp never keeps a closed-room worktree: the sweeps may remove it with the
// worktree, the way they may remove reclaimable build output, and the branch keeps every commit.
func TestRemoveClosedRoomReclaimsTheReservedTmpScratch(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	item, err := Ensure(ctx, root, "room_tmp_scratch", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(item.Path, ".aimebu", "tmp", "gohome"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(item.Path, ".aimebu", "tmp", "gohome", "gitconfig"), []byte("cache\n"), 0600); err != nil {
		t.Fatal(err)
	}
	scratch := filepath.Join(item.Path, ".aimebu", "tmp", "gohome", "gitconfig")
	tip := gitIn(t, item.Path, "rev-parse", "HEAD")
	removed, err := RemoveClosedRoom(ctx, root, "room_tmp_scratch", item.BaseRef, DefaultReclaimableBuildDirs)
	if err != nil || removed.State != "removed" {
		t.Fatalf("reserved .aimebu/tmp scratch kept the worktree: %+v err=%v", removed, err)
	}
	if _, statErr := os.Stat(scratch); !os.IsNotExist(statErr) {
		t.Fatalf("the scratch file survived the removal: %v", statErr)
	}
	if got := gitIn(t, root, "rev-parse", "--verify", "refs/heads/"+item.Branch); got != tip {
		t.Fatalf("branch tip=%s want %s", got, tip)
	}
}

// gitMayFail runs a git command that is allowed to fail (a conflicting rebase stops paused) and answers its output either way.
func gitMayFail(t *testing.T, dir string, args ...string) string {
	t.Helper()
	output, _ := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	return strings.TrimSpace(string(output))
}

// A closed room's worktree a worker left clean on its own local branch is removed: both branches keep every commit (the
// room's and the worker's), so nothing is lost, and the reason says what stayed.
func TestRemoveClosedRoomRemovesACleanWorktreeOnAnotherBranch(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	item, err := Ensure(ctx, root, "room_stray_clean", "")
	if err != nil {
		t.Fatal(err)
	}
	gitIn(t, item.Path, "checkout", "-qb", "agent-rogue")
	tip := gitIn(t, item.Path, "rev-parse", "HEAD")
	removed, err := RemoveClosedRoom(ctx, root, "room_stray_clean", item.BaseRef, DefaultReclaimableBuildDirs)
	if err != nil || removed.State != "removed" {
		t.Fatalf("a clean worktree on another branch was kept: %+v err=%v", removed, err)
	}
	if removed.Reason != "on branch agent-rogue; worktree reclaimed, branches kept" {
		t.Fatalf("reason=%q", removed.Reason)
	}
	if _, statErr := os.Stat(item.Path); !os.IsNotExist(statErr) {
		t.Fatalf("worktree path still there after removal: %v", statErr)
	}
	if got := gitIn(t, root, "rev-parse", "--verify", "refs/heads/"+item.Branch); got != tip {
		t.Fatalf("room branch tip=%s want %s", got, tip)
	}
	if got := gitIn(t, root, "rev-parse", "--verify", "refs/heads/agent-rogue"); got != tip {
		t.Fatalf("agent branch tip=%s want %s", got, tip)
	}
}

// A worktree on another branch that holds work the keeps still name (here an ignored scratch directory) stays preserved,
// and the reclaim of the build output runs for it too: target/ goes, the scratch and both branches stay.
func TestRemoveClosedRoomKeepsADirtyWorktreeOnAnotherBranchAndReclaimsBuildDirs(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("target/\ntmp/\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, root, "add", ".gitignore")
	gitIn(t, root, "commit", "-qm", "ignore build and scratch")
	item, err := Ensure(ctx, root, "room_stray_dirty", "")
	if err != nil {
		t.Fatal(err)
	}
	gitIn(t, item.Path, "checkout", "-qb", "agent-rogue")
	if err := os.MkdirAll(filepath.Join(item.Path, "target"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(item.Path, "target", "out"), []byte("built\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(item.Path, "tmp"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(item.Path, "tmp", "scratch"), []byte("keep\n"), 0600); err != nil {
		t.Fatal(err)
	}
	kept, err := RemoveClosedRoom(ctx, root, "room_stray_dirty", item.BaseRef, DefaultReclaimableBuildDirs)
	if err != nil || kept.State != "preserved" {
		t.Fatalf("the dirty worktree on another branch was dropped: %+v err=%v", kept, err)
	}
	if !strings.Contains(kept.Reason, "1 ignored file kept") || !strings.Contains(kept.Reason, "tmp/") {
		t.Fatalf("reason does not name the kept scratch: %q", kept.Reason)
	}
	if _, statErr := os.Stat(filepath.Join(item.Path, "target", "out")); !os.IsNotExist(statErr) {
		t.Fatalf("the reclaim did not run for the kept worktree: %v", statErr)
	}
	if _, statErr := os.Stat(filepath.Join(item.Path, "tmp", "scratch")); statErr != nil {
		t.Fatalf("the kept scratch was removed: %v", statErr)
	}
	gitIn(t, root, "rev-parse", "--verify", "refs/heads/"+item.Branch)
	gitIn(t, root, "rev-parse", "--verify", "refs/heads/agent-rogue")
}

// A closed room's worktree whose HEAD is detached at a commit a local branch holds is removed: the branch keeps the
// commit, so the checkout carries nothing a branch has lost, and the reason says what stayed.
func TestRemoveClosedRoomRemovesADetachedWorktreeALocalBranchHolds(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	item, err := Ensure(ctx, root, "room_detached_held", "")
	if err != nil {
		t.Fatal(err)
	}
	gitIn(t, item.Path, "checkout", "--detach", item.BaseRef)
	tip := gitIn(t, item.Path, "rev-parse", "HEAD")
	removed, err := RemoveClosedRoom(ctx, root, "room_detached_held", item.BaseRef, DefaultReclaimableBuildDirs)
	if err != nil || removed.State != "removed" {
		t.Fatalf("a detached worktree a branch holds was kept: %+v err=%v", removed, err)
	}
	if removed.Reason != "detached HEAD at "+tip+"; worktree reclaimed, branches kept" {
		t.Fatalf("reason=%q", removed.Reason)
	}
	if _, statErr := os.Stat(item.Path); !os.IsNotExist(statErr) {
		t.Fatalf("worktree path still there after removal: %v", statErr)
	}
}

// A detached HEAD at a commit no local branch holds keeps the worktree: removing it would orphan the commit. The keep is
// a preserved answer, not an error, the reason names the commit, and the reclaim of the build output still runs.
func TestRemoveClosedRoomKeepsADetachedWorktreeNoLocalBranchHolds(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("target/\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, root, "add", ".gitignore")
	gitIn(t, root, "commit", "-qm", "ignore the build")
	item, err := Ensure(ctx, root, "room_detached_loose", "")
	if err != nil {
		t.Fatal(err)
	}
	gitIn(t, item.Path, "checkout", "--detach")
	if err := os.WriteFile(filepath.Join(item.Path, "loose.txt"), []byte("unreachable\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, item.Path, "add", "loose.txt")
	gitIn(t, item.Path, "commit", "-qm", "detached work")
	sha := gitIn(t, item.Path, "rev-parse", "HEAD")
	if err := os.MkdirAll(filepath.Join(item.Path, "target"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(item.Path, "target", "out"), []byte("built\n"), 0600); err != nil {
		t.Fatal(err)
	}
	kept, err := RemoveClosedRoom(ctx, root, "room_detached_loose", item.BaseRef, DefaultReclaimableBuildDirs)
	if err != nil || kept.State != "preserved" {
		t.Fatalf("an unreachable detached worktree was dropped: %+v err=%v", kept, err)
	}
	if !strings.Contains(kept.Reason, sha) || !strings.Contains(kept.Reason, "no local branch holds it") {
		t.Fatalf("reason does not name the detached commit: %q", kept.Reason)
	}
	if _, statErr := os.Stat(filepath.Join(item.Path, "target", "out")); !os.IsNotExist(statErr) {
		t.Fatalf("the reclaim did not run for the kept worktree: %v", statErr)
	}
	if _, statErr := os.Stat(filepath.Join(item.Path, "loose.txt")); statErr != nil {
		t.Fatalf("the detached work was removed: %v", statErr)
	}
	if got := gitIn(t, root, "rev-parse", "--verify", sha+"^{commit}"); got != sha {
		t.Fatalf("the detached commit is gone: %q", got)
	}
}

// A detached commit only a tag, a remote-tracking ref or a stash holds keeps the worktree: those refs do not count as
// reachable, so the removal must not read them as one.
func TestRemoveClosedRoomKeepsADetachedWorktreeOnlyAnotherRefHolds(t *testing.T) {
	for _, test := range []struct {
		name  string
		hooks func(t *testing.T, root, path, sha string)
	}{
		{"tag", func(t *testing.T, root, path, sha string) { gitIn(t, root, "tag", "keeper", sha) }},
		{"remote-tracking", func(t *testing.T, root, path, sha string) {
			gitIn(t, root, "update-ref", "refs/remotes/origin/keeper", sha)
		}},
		{"stash", func(t *testing.T, root, path, sha string) {
			// A stash commit S is born (over the same parent) and the checkout is moved onto it, so only refs/stash holds S.
			if err := os.WriteFile(filepath.Join(path, "tracked.txt"), []byte("dirty\n"), 0600); err != nil {
				t.Fatal(err)
			}
			gitMayFail(t, path, "stash", "push", "-qm", "wip")
			gitIn(t, path, "checkout", "--detach", "refs/stash")
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := repoFixture(t)
			ctx := context.Background()
			item, err := Ensure(ctx, root, "room_ref_"+test.name, "")
			if err != nil {
				t.Fatal(err)
			}
			gitIn(t, item.Path, "checkout", "--detach")
			if err := os.WriteFile(filepath.Join(item.Path, "loose.txt"), []byte("unreachable\n"), 0600); err != nil {
				t.Fatal(err)
			}
			gitIn(t, item.Path, "add", "loose.txt")
			gitIn(t, item.Path, "commit", "-qm", "detached work")
			sha := gitIn(t, item.Path, "rev-parse", "HEAD")
			test.hooks(t, root, item.Path, sha)
			kept, err := RemoveClosedRoom(ctx, root, "room_ref_"+test.name, item.BaseRef, DefaultReclaimableBuildDirs)
			if err != nil || kept.State != "preserved" {
				t.Fatalf("a worktree only a non-branch ref holds was dropped: %+v err=%v", kept, err)
			}
			if !strings.Contains(kept.Reason, "no local branch holds it") {
				t.Fatalf("reason does not name the detached commit: %q", kept.Reason)
			}
			if _, statErr := os.Stat(filepath.Join(item.Path, "loose.txt")); statErr != nil {
				t.Fatalf("the detached work was removed: %v", statErr)
			}
		})
	}
}

// A worktree whose HEAD names a branch that does not exist yet (an unborn branch, as after a checkout --orphan) keeps the
// worktree as a preserved answer, not an error: the sweep re-asks later, and a person finishes or abandons the branch.
func TestRemoveClosedRoomKeepsAnUnbornBranch(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	item, err := Ensure(ctx, root, "room_unborn_branch", "")
	if err != nil {
		t.Fatal(err)
	}
	gitIn(t, item.Path, "checkout", "--orphan", "fresh")
	kept, err := RemoveClosedRoom(ctx, root, "room_unborn_branch", item.BaseRef, DefaultReclaimableBuildDirs)
	if err != nil || kept.State != "preserved" {
		t.Fatalf("an unborn branch kept the worktree as an error: %+v err=%v", kept, err)
	}
	if !strings.Contains(kept.Reason, "on unborn branch fresh") {
		t.Fatalf("reason=%q", kept.Reason)
	}
	if _, statErr := os.Stat(item.Path); statErr != nil {
		t.Fatalf("the worktree was removed: %v", statErr)
	}
	if output, cmdErr := exec.Command("git", "-C", root, "show-ref", "--verify", "--quiet", "refs/heads/fresh").CombinedOutput(); cmdErr == nil {
		t.Fatalf("the unborn branch came to exist: %q", strings.TrimSpace(string(output)))
	}
}

// A worktree with a Git operation in progress (a paused rebase, with or without an autostash) keeps the worktree as a
// preserved answer: a paused rebase also looks like a detached HEAD, and the folder is mid-operation a person has to
// finish or abort.
func TestRemoveClosedRoomKeepsAWorktreeWithAnOperationInProgress(t *testing.T) {
	for _, test := range []struct{ name, scratch string }{
		{"paused rebase", ""},
		{"paused rebase with autostash", "wip"},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := repoFixture(t)
			ctx := context.Background()
			item, err := Ensure(ctx, root, "room_rebase", "")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(item.Path, "tracked.txt"), []byte("room\n"), 0600); err != nil {
				t.Fatal(err)
			}
			gitIn(t, item.Path, "add", "tracked.txt")
			gitIn(t, item.Path, "commit", "-qm", "room change")
			gitIn(t, root, "checkout", "-qb", "conflicter")
			if err := os.WriteFile(filepath.Join(root, "tracked.txt"), []byte("other\n"), 0600); err != nil {
				t.Fatal(err)
			}
			gitIn(t, root, "add", "tracked.txt")
			gitIn(t, root, "commit", "-qm", "conflicting change")
			if test.scratch != "" {
				if err := os.WriteFile(filepath.Join(item.Path, test.scratch+".txt"), []byte("scratch\n"), 0600); err != nil {
					t.Fatal(err)
				}
				if out := gitMayFail(t, item.Path, "-c", "rebase.autoStash=true", "rebase", "conflicter"); !strings.Contains(out, "conflict") {
					t.Fatalf("the rebase did not stop paused: %q", out)
				}
			} else if out := gitMayFail(t, item.Path, "rebase", "conflicter"); !strings.Contains(out, "conflict") {
				t.Fatalf("the rebase did not stop paused: %q", out)
			}
			kept, err := RemoveClosedRoom(ctx, root, "room_rebase", item.BaseRef, DefaultReclaimableBuildDirs)
			if err != nil || kept.State != "preserved" {
				t.Fatalf("an operation in progress kept the worktree as an error: %+v err=%v", kept, err)
			}
			if !strings.Contains(kept.Reason, "rebase is in progress") {
				t.Fatalf("reason=%q", kept.Reason)
			}
			if _, statErr := os.Stat(item.Path); statErr != nil {
				t.Fatalf("the worktree was removed: %v", statErr)
			}
		})
	}
}

// A foreign repository at the worktree path is refused outright (the repository-identity check runs ahead of the branch
// shape) and nothing in it is reclaimed.
func TestRemoveClosedRoomRefusesAForeignRepositoryAndReclaimsNothing(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("target/\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, root, "add", ".gitignore")
	gitIn(t, root, "commit", "-qm", "ignore the build")
	item, err := Ensure(ctx, root, "room_foreign", "")
	if err != nil {
		t.Fatal(err)
	}
	// The person replaced the worktree folder with a repository of its own.
	if err := os.RemoveAll(item.Path); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(item.Path, 0700); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q", item.Path}, {"-C", item.Path, "config", "user.name", "Other"},
		{"-C", item.Path, "config", "user.email", "other@example.invalid"}} {
		if output, cmdErr := exec.Command("git", args...).CombinedOutput(); cmdErr != nil {
			t.Fatalf("git %v: %v %s", args, cmdErr, output)
		}
	}
	if err := os.WriteFile(filepath.Join(item.Path, "theirs.txt"), []byte("theirs\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, item.Path, "add", "theirs.txt")
	gitIn(t, item.Path, "commit", "-qm", "theirs")
	if err := os.MkdirAll(filepath.Join(item.Path, "target"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(item.Path, "target", "out"), []byte("built\n"), 0600); err != nil {
		t.Fatal(err)
	}
	_, err = RemoveClosedRoom(ctx, root, "room_foreign", item.BaseRef, DefaultReclaimableBuildDirs)
	var typed *Error
	if !errors.As(err, &typed) || typed.Code != "path_exists" || !strings.Contains(err.Error(), "another repository") {
		t.Fatalf("a foreign repository was not refused as its own problem: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(item.Path, "target", "out")); statErr != nil {
		t.Fatalf("the foreign repository was touched: %v", statErr)
	}
}

// A forced removal that hits a directory nobody may change (mode 0000) is not given up on: the tree is made writable once and
// the removal is tried again, so the worktree is still removed and the branch kept. (A worktree an ordinary removal would keep
// for an unreadable directory goes through the same trash on a force, which skips the keep rules.)
func TestForcedRemoveRemovesATreeA0000DirectoryKeptBehind(t *testing.T) {
	root := repoFixture(t)
	ctx := context.Background()
	item, err := Ensure(ctx, root, "room_mode_lock", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(item.Path, "locked"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(item.Path, "locked", "output"), []byte("built\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(item.Path, "locked"), 0000); err != nil {
		t.Fatal(err)
	}
	tip := gitIn(t, item.Path, "rev-parse", "HEAD")
	removed, err := Remove(ctx, root, "room_mode_lock", item.BaseRef, true)
	if err != nil || removed.State != "removed" {
		t.Fatalf("a 0000-mode directory kept the worktree: %+v err=%v", removed, err)
	}
	if _, statErr := os.Stat(item.Path); !os.IsNotExist(statErr) {
		t.Fatalf("worktree path still there after removal: %v", statErr)
	}
	if got := gitIn(t, root, "rev-parse", "--verify", "refs/heads/"+item.Branch); got != tip {
		t.Fatalf("branch tip=%s want %s", got, tip)
	}
}

// Ignored content under .aimebu/scratch and .aimebu/logs is reclaimable scratch for the closed-room sweep, like .aimebu/tmp and
// build output: a clean worktree holding only those and target/ is removed. A loose file directly in .aimebu/ still keeps it.
func TestRemoveClosedRoomTreatsScratchAndLogsAsSweepExempt(t *testing.T) {
	ctx := context.Background()
	t.Run("clean worktree removed", func(t *testing.T) {
		root := repoFixture(t)
		if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("target/\n"), 0600); err != nil {
			t.Fatal(err)
		}
		gitIn(t, root, "add", ".gitignore")
		gitIn(t, root, "commit", "-qm", "ignore build")
		item, err := Ensure(ctx, root, "room_scratch_logs", "")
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
		write(".aimebu/scratch/x.log", "scratch\n")
		write(".aimebu/logs/run.log", "log\n")
		write("target/out", "built\n")
		removed, err := RemoveClosedRoom(ctx, root, "room_scratch_logs", item.BaseRef, DefaultReclaimableBuildDirs)
		if err != nil || removed.State != "removed" {
			t.Fatalf("scratch, logs and build output kept the worktree: %+v err=%v", removed, err)
		}
		if _, err := os.Stat(item.Path); !os.IsNotExist(err) {
			t.Fatalf("worktree path still exists after removal: %v", err)
		}
	})
	t.Run("loose aimebu file keeps it", func(t *testing.T) {
		root := repoFixture(t)
		item, err := Ensure(ctx, root, "room_loose_note", "")
		if err != nil {
			t.Fatal(err)
		}
		note := filepath.Join(item.Path, ".aimebu", "note.txt")
		if err := os.MkdirAll(filepath.Dir(note), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(note, []byte("mine\n"), 0600); err != nil {
			t.Fatal(err)
		}
		kept, err := RemoveClosedRoom(ctx, root, "room_loose_note", item.BaseRef, DefaultReclaimableBuildDirs)
		if err != nil || kept.State != "preserved" {
			t.Fatalf("loose .aimebu/note.txt did not keep the worktree: %+v err=%v", kept, err)
		}
		if _, err := os.Stat(item.Path); err != nil {
			t.Fatalf("worktree path gone after preserved removal: %v", err)
		}
		if _, err := os.Stat(note); err != nil {
			t.Fatalf("the loose note was removed: %v", err)
		}
	})
	t.Run("dirty worktree kept and exempt dirs reclaimed", func(t *testing.T) {
		root := repoFixture(t)
		if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("target/\n"), 0600); err != nil {
			t.Fatal(err)
		}
		gitIn(t, root, "add", ".gitignore")
		gitIn(t, root, "commit", "-qm", "ignore build")
		item, err := Ensure(ctx, root, "room_dirty_reclaim", "")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(item.Path, "tracked.txt"), []byte("uncommitted\n"), 0600); err != nil {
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
		write(".aimebu/scratch/x.log", "scratch\n")
		write(".aimebu/logs/run.log", "log\n")
		write("target/out", "built\n")
		kept, err := RemoveClosedRoom(ctx, root, "room_dirty_reclaim", item.BaseRef, DefaultReclaimableBuildDirs)
		if err != nil || kept.State != "preserved" {
			t.Fatalf("dirty worktree was not kept: %+v err=%v", kept, err)
		}
		if data, err := os.ReadFile(filepath.Join(item.Path, "tracked.txt")); err != nil || string(data) != "uncommitted\n" {
			t.Fatalf("the dirty tracked file changed: %q err=%v", data, err)
		}
		for _, rel := range []string{".aimebu/scratch", ".aimebu/logs", "target"} {
			if _, err := os.Stat(filepath.Join(item.Path, filepath.FromSlash(rel))); !os.IsNotExist(err) {
				t.Fatalf("exempt or build dir %s survived the reclaim: %v", rel, err)
			}
		}
	})
}
