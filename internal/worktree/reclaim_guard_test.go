package worktree

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

// nestedRepoFixture makes dir a real git repository with one commit, the way a vendored or checked-out dependency sits inside a
// build directory.
func nestedRepoFixture(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q", dir}, {"-C", dir, "config", "user.name", "Test"},
		{"-C", dir, "config", "user.email", "test@example.invalid"}} {
		if output, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, output)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "readme.txt"), []byte("nested\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"-C", dir, "add", "readme.txt"}, {"-C", dir, "commit", "-qm", "nested base"}} {
		if output, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, output)
		}
	}
}

// reclaimFixture makes a worktree of a repository that ignores the default build directories, and fills it: fill is called with
// the fixture repository and the worktree's path, and writes the scenario.
func reclaimFixture(t *testing.T, fill func(t *testing.T, root, path string)) (string, string) {
	t.Helper()
	root := repoFixture(t)
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("target\nnode_modules\n.venv\ndist\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, root, "add", ".gitignore")
	gitIn(t, root, "commit", "-qm", "ignore build output")
	item, err := Ensure(context.Background(), root, "room_reclaim_guard", "")
	if err != nil {
		t.Fatal(err)
	}
	fill(t, root, item.Path)
	return root, item.Path
}

func writeTree(t *testing.T, path, rel, content string) {
	t.Helper()
	full := filepath.Join(path, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// issueFor finds the cleanup issue of one candidate path.
func issueFor(issues []CleanupIssue, path string) *CleanupIssue {
	for i := range issues {
		if issues[i].Path == path {
			return &issues[i]
		}
	}
	return nil
}

// The safeguard keeps a build directory that holds an embedded repository, whatever sits beside the repository inside it, and
// still removes the safe sibling: the dry run must not list the kept directory either.
func TestReclaimKeepsAnEmbeddedRepositoryInsideABuildDir(t *testing.T) {
	_, path := reclaimFixture(t, func(t *testing.T, root, path string) {
		nestedRepoFixture(t, filepath.Join(path, ".venv", "src", "lib"))
		writeTree(t, path, ".venv/scratch.txt", "keep\n")
		nestedRepoFixture(t, filepath.Join(path, "node_modules", "pkg"))
		writeTree(t, path, "target/a.bin", "12345")
	})
	ctx := context.Background()
	plan, err := ReclaimBuildOutput(ctx, path, DefaultReclaimableBuildDirs, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Reclaimed) != 1 || filepath.Base(plan.Reclaimed[0].Path) != "target" {
		t.Fatalf("dry run planned %+v, want only target", plan.Reclaimed)
	}
	for _, rel := range []string{".venv", "node_modules"} {
		issue := issueFor(plan.CleanupIssues, rel)
		if issue == nil || issue.Code != cleanupSafetySkip || !strings.Contains(issue.Message, "embedded repository") {
			t.Fatalf("%s: issue=%+v want a safety skip for an embedded repository", rel, issue)
		}
	}
	reclaimed, err := ReclaimBuildOutput(ctx, path, DefaultReclaimableBuildDirs, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(reclaimed.Reclaimed) != 1 || filepath.Base(reclaimed.Reclaimed[0].Path) != "target" {
		t.Fatalf("reclaimed %+v, want only target", reclaimed.Reclaimed)
	}
	for _, rel := range []string{".venv", ".venv/scratch.txt", ".venv/src/lib/readme.txt", "node_modules", "node_modules/pkg/readme.txt"} {
		if _, err := os.Stat(filepath.Join(path, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("%s was removed: %v", rel, err)
		}
	}
	if head, err := exec.Command("git", "-C", filepath.Join(path, ".venv", "src", "lib"), "rev-parse", "--verify", "HEAD").Output(); err != nil || len(strings.TrimSpace(string(head))) != 40 {
		t.Fatalf("the nested repository lost its commit: %q %v", head, err)
	}
	if _, err := os.Stat(filepath.Join(path, "target")); !os.IsNotExist(err) {
		t.Fatalf("safe sibling target survived: %v", err)
	}
}

// A linked worktree's .git is a gitdir pointer file: it is still a .git entry, and the build directory holding it stays.
func TestReclaimKeepsABuildDirWithALinkedWorktreeGitFile(t *testing.T) {
	_, path := reclaimFixture(t, func(t *testing.T, root, path string) {
		if out, err := exec.Command("git", "-C", root, "worktree", "add", "-q", "-b", "linked_nested",
			filepath.Join(path, "node_modules", "pkg")).CombinedOutput(); err != nil {
			t.Fatalf("worktree add: %v %s", err, out)
		}
		writeTree(t, path, "target/a.bin", "12345")
	})
	info, err := os.Lstat(filepath.Join(path, "node_modules", "pkg", ".git"))
	if err != nil || info.Mode().IsDir() {
		t.Fatalf("the linked worktree's .git is not a gitdir file: %v %v", info, err)
	}
	ctx := context.Background()
	plan, err := ReclaimBuildOutput(ctx, path, DefaultReclaimableBuildDirs, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Reclaimed) != 1 || filepath.Base(plan.Reclaimed[0].Path) != "target" {
		t.Fatalf("dry run planned %+v, want only target", plan.Reclaimed)
	}
	if issue := issueFor(plan.CleanupIssues, "node_modules"); issue == nil || issue.Code != cleanupSafetySkip {
		t.Fatalf("node_modules: issue=%+v want a safety skip", issue)
	}
	reclaimed, err := ReclaimBuildOutput(ctx, path, DefaultReclaimableBuildDirs, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(reclaimed.Reclaimed) != 1 {
		t.Fatalf("reclaimed %+v, want only target", reclaimed.Reclaimed)
	}
	if _, err := os.Stat(filepath.Join(path, "node_modules", "pkg", ".git")); err != nil {
		t.Fatalf("the linked worktree was removed: %v", err)
	}
}

// A candidate that sits inside an embedded repository is kept, whether the ancestor .git is a directory or a gitdir pointer file.
func TestReclaimGuardKeepsACandidateInsideAnEmbeddedRepository(t *testing.T) {
	dir := t.TempDir()
	repo := filepath.Join(dir, "wt")
	if out, err := exec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	nested := filepath.Join(repo, "vendored")
	nestedRepoFixture(t, nested)
	pointer := filepath.Join(repo, "linked")
	if err := os.MkdirAll(pointer, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pointer, ".git"), []byte("gitdir: "+filepath.Join(dir, "elsewhere.git")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if why := reclaimGuard(ctx, repo, filepath.Join("vendored", "target")); !strings.Contains(why, "embedded repository") {
		t.Fatalf("candidate under a .git directory: why=%q", why)
	}
	if why := reclaimGuard(ctx, repo, filepath.Join("linked", "target")); !strings.Contains(why, "embedded repository") {
		t.Fatalf("candidate under a .git file: why=%q", why)
	}
	if why := reclaimGuard(ctx, repo, filepath.Join("vendored", "sub", "target")); !strings.Contains(why, "embedded repository") {
		t.Fatalf("deeper candidate under a .git directory: why=%q", why)
	}
	// The worktree's own .git is not an ancestor finding: a plain candidate at the top stays removable.
	writeTree(t, repo, "plain/x", "y")
	if why := reclaimGuard(ctx, repo, "plain"); why != "" {
		t.Fatalf("plain candidate: why=%q", why)
	}
}

// A symlink inside the candidate keeps the candidate, a repository the symlink points at is never touched, and the safe sibling
// still goes. A symlinked candidate and a symlinked ancestor are refused by reclaimGuard (the table below): git reports a
// symlink as a file, so such a path is never a candidate in the first place.
func TestReclaimKeepsSymlinkedPathsAndNeverTouchesTheTarget(t *testing.T) {
	outside := t.TempDir()
	outsideRepo := filepath.Join(outside, "repo")
	nestedRepoFixture(t, outsideRepo)
	_, path := reclaimFixture(t, func(t *testing.T, root, path string) {
		// a symlinked child inside the candidate: node_modules/repo-link points at a repository outside the worktree
		if err := os.MkdirAll(filepath.Join(path, "node_modules"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outsideRepo, filepath.Join(path, "node_modules", "repo-link")); err != nil {
			t.Fatal(err)
		}
		writeTree(t, path, "target/a.bin", "12345")
	})
	ctx := context.Background()
	plan, err := ReclaimBuildOutput(ctx, path, DefaultReclaimableBuildDirs, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Reclaimed) != 1 || filepath.Base(plan.Reclaimed[0].Path) != "target" {
		t.Fatalf("dry run planned %+v, want only target", plan.Reclaimed)
	}
	if issue := issueFor(plan.CleanupIssues, "node_modules"); issue == nil || issue.Code != cleanupSafetySkip || !strings.Contains(issue.Message, "symlink") {
		t.Fatalf("node_modules: issue=%+v want a symlink safety skip", issue)
	}
	if _, err := ReclaimBuildOutput(ctx, path, DefaultReclaimableBuildDirs, false); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"node_modules", "node_modules/repo-link", "node_modules/repo-link/readme.txt"} {
		if _, err := os.Lstat(filepath.Join(path, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("%s was removed: %v", rel, err)
		}
	}
	data, err := os.ReadFile(filepath.Join(outsideRepo, "readme.txt"))
	if err != nil || string(data) != "nested\n" {
		t.Fatalf("the repository the symlink pointed at was changed: %q %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(path, "target")); !os.IsNotExist(err) {
		t.Fatalf("safe sibling target survived: %v", err)
	}
}

// reclaimGuard keeps a candidate on every path it cannot prove plain: a .git entry in an ancestor (file or directory), a
// symlink on the candidate or on an ancestor, a .git entry or a symlink below the candidate, a path it cannot read, the entry
// limit, and a cancelled context.
func TestReclaimGuardRefusesEveryUnprovablePath(t *testing.T) {
	ctx := context.Background()
	t.Run("symlinked candidate", func(t *testing.T) {
		root := t.TempDir()
		outside := t.TempDir()
		if err := os.Symlink(outside, filepath.Join(root, "target")); err != nil {
			t.Fatal(err)
		}
		if why := reclaimGuard(ctx, root, "target"); !strings.Contains(why, "symlink") {
			t.Fatalf("why=%q", why)
		}
	})
	t.Run("symlinked ancestor", func(t *testing.T) {
		root := t.TempDir()
		outside := t.TempDir()
		if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
			t.Fatal(err)
		}
		if why := reclaimGuard(ctx, root, filepath.Join("link", "target")); !strings.Contains(why, "symlink") {
			t.Fatalf("why=%q", why)
		}
	})
	t.Run("unreadable directory", func(t *testing.T) {
		root := t.TempDir()
		locked := filepath.Join(root, "node_modules", "pkg")
		if err := os.MkdirAll(locked, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(root, "node_modules"), 0o300); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(filepath.Join(root, "node_modules"), 0o755) })
		if _, err := os.ReadDir(filepath.Join(root, "node_modules")); err == nil {
			t.Skip("the folder is still readable: this file system ignores the mode")
		}
		if why := reclaimGuard(ctx, root, filepath.Join("node_modules", "pkg")); !strings.Contains(why, "could not read") {
			t.Fatalf("why=%q", why)
		}
	})
	t.Run("entry limit", func(t *testing.T) {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, "node_modules", "pkg"), 0o755); err != nil {
			t.Fatal(err)
		}
		orig := maxNestedScan
		maxNestedScan = 1
		t.Cleanup(func() { maxNestedScan = orig })
		if why := reclaimGuard(ctx, root, "node_modules"); why != "too many files to check" {
			t.Fatalf("why=%q", why)
		}
	})
	t.Run("cancelled context", func(t *testing.T) {
		root := t.TempDir()
		writeTree(t, root, "node_modules/pkg/index.js", "x")
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		t.Cleanup(cancel)
		if why := reclaimGuard(canceled, root, "node_modules"); why != "check interrupted" {
			t.Fatalf("why=%q", why)
		}
	})
}

// A scan that cannot finish keeps the candidate and never reports it as removable: a read failure through the hook, the entry
// limit, and a cancelled context each end in a safety skip.
func TestReclaimKeepsWhenTheScanCannotFinish(t *testing.T) {
	for _, tc := range []struct {
		name string
		slow func(t *testing.T, path string, ctx context.Context) context.Context
		want string
	}{
		{"read failure", func(t *testing.T, path string, ctx context.Context) context.Context {
			orig := walkOpen
			walkOpen = func(p string) (*os.File, error) {
				if strings.HasSuffix(p, filepath.Join("node_modules", "pkg")) {
					return nil, errors.New("injected read failure")
				}
				return orig(p)
			}
			t.Cleanup(func() { walkOpen = orig })
			return ctx
		}, "could not read"},
		{"entry limit", func(t *testing.T, path string, ctx context.Context) context.Context {
			orig := maxNestedScan
			maxNestedScan = 2
			t.Cleanup(func() { maxNestedScan = orig })
			return ctx
		}, "too many files to check"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, path := reclaimFixture(t, func(t *testing.T, root, path string) {
				if err := os.MkdirAll(filepath.Join(path, "node_modules", "pkg"), 0o755); err != nil {
					t.Fatal(err)
				}
				writeTree(t, path, "node_modules/pkg/index.js", "x")
				writeTree(t, path, "target/a.bin", "12345")
			})
			ctx := tc.slow(t, path, context.Background())
			plan, err := ReclaimBuildOutput(ctx, path, DefaultReclaimableBuildDirs, true)
			if err != nil {
				t.Fatalf("%s: dry run failed: %v", tc.name, err)
			}
			if len(plan.Reclaimed) != 1 || filepath.Base(plan.Reclaimed[0].Path) != "target" {
				t.Fatalf("%s: dry run planned %+v, want only target", tc.name, plan.Reclaimed)
			}
			issue := issueFor(plan.CleanupIssues, "node_modules")
			if issue == nil || issue.Code != cleanupSafetySkip || !strings.Contains(issue.Message, tc.want) {
				t.Fatalf("%s: issue=%+v want %q", tc.name, issue, tc.want)
			}
			reclaimed, err := ReclaimBuildOutput(ctx, path, DefaultReclaimableBuildDirs, false)
			if err != nil {
				t.Fatalf("%s: reclaim failed: %v", tc.name, err)
			}
			if len(reclaimed.Reclaimed) != 1 {
				t.Fatalf("%s: reclaimed %+v, want only target", tc.name, reclaimed.Reclaimed)
			}
			if _, err := os.Stat(filepath.Join(path, "node_modules", "pkg", "index.js")); err != nil {
				t.Fatalf("%s: the kept candidate was removed: %v", tc.name, err)
			}
		})
	}
}

// The reclaim runs no git in a candidate and reads no nested repository's config: a filter driver planted there never executes.
func TestReclaimNeverRunsAFilterFromANestedReposConfig(t *testing.T) {
	_, path := reclaimFixture(t, func(t *testing.T, root, path string) {
		nestedRepoFixture(t, filepath.Join(path, ".venv", "lib"))
		script := filepath.Join(path, ".venv", "canary.sh")
		if err := testenv.WriteExecutable(script, []byte("#!/bin/sh\nprintf x >> "+filepath.Join(path, ".venv", "canary.ran")+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		config := filepath.Join(path, ".venv", "lib", ".git", "config")
		data, err := os.ReadFile(config)
		if err != nil {
			t.Fatal(err)
		}
		plant := "[filter \"canary\"]\n\tclean = " + script + "\n\tsmudge = " + script + "\n[core]\n\tattributesfile = " + script + "\n"
		if err := os.WriteFile(config, append(data, []byte(plant)...), 0o600); err != nil {
			t.Fatal(err)
		}
		writeTree(t, path, "target/a.bin", "12345")
	})
	if _, err := ReclaimBuildOutput(context.Background(), path, DefaultReclaimableBuildDirs, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(path, ".venv", "canary.ran")); !os.IsNotExist(err) {
		t.Fatalf("the planted filter ran: %v", err)
	}
	if _, err := os.Stat(filepath.Join(path, ".venv", "lib", ".git", "config")); err != nil {
		t.Fatalf("the nested repository's config was changed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(path, ".venv", "lib", "readme.txt")); err != nil {
		t.Fatalf("the nested repository was removed: %v", err)
	}
}

// A removal fault keeps the preserved result: the worktree stays preserved with its original reason, the directories reclaimed
// before the fault are in the answer, and the failure is a structured cleanup issue.
func TestReclaimFaultKeepsThePreservedResult(t *testing.T) {
	root, path := reclaimFixture(t, func(t *testing.T, root, path string) {
		// an untracked file keeps the worktree, so the closed-room removal preserves it and reclaims the build output
		writeTree(t, path, "scratch.txt", "keep\n")
		writeTree(t, path, "node_modules/pkg/index.js", "x")
		writeTree(t, path, "target/a.bin", "12345")
	})
	orig := removeAll
	removeAll = func(p string) error {
		if strings.HasSuffix(p, string(filepath.Separator)+"target") {
			return errors.New("injected removal failure")
		}
		return orig(p)
	}
	t.Cleanup(func() { removeAll = orig })
	// Candidates sort shallow-first and then by name, so node_modules is removed before target fails.
	result, err := RemoveClosedRoom(context.Background(), root, filepath.Base(path), "", DefaultReclaimableBuildDirs)
	if err != nil {
		t.Fatalf("the removal failed instead of preserving: %v", err)
	}
	if result.State != "preserved" || !strings.Contains(result.Reason, "uncommitted or untracked") {
		t.Fatalf("result=%+v, want preserved with the original reason", result)
	}
	if len(result.Reclaimed) != 1 || filepath.Base(result.Reclaimed[0].Path) != "node_modules" {
		t.Fatalf("reclaimed=%+v, want the partial node_modules", result.Reclaimed)
	}
	issue := issueFor(result.CleanupIssues, "target")
	if issue == nil || issue.Code != cleanupIOError || !strings.Contains(issue.Message, "injected removal failure") {
		t.Fatalf("issues=%+v, want an io_error for target", result.CleanupIssues)
	}
	if _, err := os.Stat(filepath.Join(path, "scratch.txt")); err != nil {
		t.Fatalf("the preserved file was removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(path, "target", "a.bin")); err != nil {
		t.Fatalf("the faulted candidate did not survive: %v", err)
	}
	if _, err := os.Stat(filepath.Join(path, "node_modules", "pkg", "index.js")); !os.IsNotExist(err) {
		t.Fatalf("the candidate before the fault survived: %v", err)
	}
}

// The keep reason being a nested repository skips the reclaim entirely: nothing in the worktree's build output is removed.
func TestRemoveClosedRoomSkipsReclaimWhenTheKeepReasonIsANestedRepository(t *testing.T) {
	root, path := reclaimFixture(t, func(t *testing.T, root, path string) {
		if err := os.MkdirAll(filepath.Join(path, "sub", ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeTree(t, path, "sub/.git/config", "[core]\n")
		writeTree(t, path, "target/a.bin", "12345")
	})
	result, err := RemoveClosedRoom(context.Background(), root, filepath.Base(path), "", DefaultReclaimableBuildDirs)
	if err != nil {
		t.Fatal(err)
	}
	if result.State != "preserved" || !strings.Contains(result.Reason, "embedded repository") {
		t.Fatalf("result=%+v, want preserved for the nested repository", result)
	}
	if len(result.Reclaimed) != 0 || len(result.CleanupIssues) != 0 {
		t.Fatalf("reclaimed=%+v issues=%+v, want the reclaim skipped entirely", result.Reclaimed, result.CleanupIssues)
	}
	if _, err := os.Stat(filepath.Join(path, "target", "a.bin")); err != nil {
		t.Fatalf("build output was reclaimed although the keep reason is a nested repository: %v", err)
	}
}

// Table-driven guarded removal and guarded reclaim (dry run and real) over the safeguard's scenarios. Each step builds its own
// fixture, so one step's removal cannot consume another's build output.
func TestRemoveClosedRoomGuardedAndReclaimTable(t *testing.T) {
	for _, tc := range []struct {
		name string
		// fill builds the scenario in the fresh worktree; work holds the file that keeps it ("" for a clean worktree).
		fill      func(t *testing.T, root, path string)
		work      string
		wantState string
		wantKeep  string   // a part of the preserved reason ("" for a removal)
		wantKept  []string // candidates the reclaim kept, as worktree-relative paths
		wantGone  []string // candidates the reclaim removed
		// rmKept/rmGone assert the removal's own partial reclaim when they are non-nil (a keep for an embedded repository skips
		// the reclaim entirely, so its answer is empty).
		rmKept []string
		rmGone []string
	}{
		{"clean merged worktree is removed", func(t *testing.T, root, path string) {}, "",
			"removed", "", nil, nil, nil, nil},
		{"embedded repository in a build dir", func(t *testing.T, root, path string) {
			nestedRepoFixture(t, filepath.Join(path, "node_modules", "pkg"))
			writeTree(t, path, "target/a.bin", "12345")
		}, "scratch.txt", "preserved", "embedded repository", []string{"node_modules"}, []string{"target"}, []string{}, []string{}},
		{"gitdir pointer in a build dir", func(t *testing.T, root, path string) {
			if err := os.MkdirAll(filepath.Join(path, "node_modules", "pkg"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(path, "node_modules", "pkg", ".git"), []byte("gitdir: /tmp/elsewhere\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			writeTree(t, path, "target/a.bin", "12345")
		}, "scratch.txt", "preserved", "embedded repository", []string{"node_modules"}, []string{"target"}, []string{}, []string{}},
		{"symlink inside a build dir", func(t *testing.T, root, path string) {
			outside := t.TempDir()
			if err := os.MkdirAll(filepath.Join(path, "node_modules"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, filepath.Join(path, "node_modules", "repo-link")); err != nil {
				t.Fatal(err)
			}
			writeTree(t, path, "target/a.bin", "12345")
		}, "scratch.txt", "preserved", "uncommitted or untracked", []string{"node_modules"}, []string{"target"}, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			guard := func(context.Context, string) (bool, bool, error) { return false, false, nil }
			// The dry run of the reclaim lists only what is provably safe and removes nothing.
			_, dryPath := reclaimFixture(t, tc.fill)
			if tc.work != "" {
				writeTree(t, dryPath, tc.work, "keep\n")
			}
			plan, err := ReclaimBuildOutputGuarded(context.Background(), dryPath, DefaultReclaimableBuildDirs, true, guard)
			if err != nil {
				t.Fatal(err)
			}
			for _, dir := range plan.Reclaimed {
				if _, err := os.Stat(dir.Path); err != nil {
					t.Fatalf("dry run removed %s", dir.Path)
				}
			}
			if got := issuePaths(plan.CleanupIssues, tc.wantKept); len(got) != len(tc.wantKept) {
				t.Fatalf("dry run issues=%+v, want kept %v", plan.CleanupIssues, tc.wantKept)
			}
			// The real guarded reclaim removes the same set.
			_, path := reclaimFixture(t, tc.fill)
			if tc.work != "" {
				writeTree(t, path, tc.work, "keep\n")
			}
			done, err := ReclaimBuildOutputGuarded(context.Background(), path, DefaultReclaimableBuildDirs, false, guard)
			if err != nil {
				t.Fatal(err)
			}
			if got := reclaimBase(done.Reclaimed); len(got) != len(tc.wantGone) {
				t.Fatalf("reclaimed=%+v, want %v", done.Reclaimed, tc.wantGone)
			}
			for _, rel := range tc.wantGone {
				if _, err := os.Stat(filepath.Join(path, filepath.FromSlash(rel))); !os.IsNotExist(err) {
					t.Fatalf("%s survived the reclaim", rel)
				}
			}
			for _, rel := range tc.wantKept {
				if _, err := os.Stat(filepath.Join(path, filepath.FromSlash(rel))); err != nil {
					t.Fatalf("%s was removed", rel)
				}
			}
			// The guarded closed-room removal answers the same keep, with the same partial reclaim.
			root, rmPath := reclaimFixture(t, tc.fill)
			if tc.work != "" {
				writeTree(t, rmPath, tc.work, "keep\n")
			}
			result, err := RemoveClosedRoomGuarded(context.Background(), root, filepath.Base(rmPath), "", DefaultReclaimableBuildDirs, guard)
			if err != nil {
				t.Fatal(err)
			}
			if result.State != tc.wantState || (tc.wantKeep != "" && !strings.Contains(result.Reason, tc.wantKeep)) {
				t.Fatalf("result=%+v, want state=%s keep=%q", result, tc.wantState, tc.wantKeep)
			}
			if tc.wantState == "preserved" {
				wantKept, wantGone := tc.wantKept, tc.wantGone
				if tc.rmKept != nil || tc.rmGone != nil {
					wantKept, wantGone = tc.rmKept, tc.rmGone
				}
				if got := issuePaths(result.CleanupIssues, wantKept); len(got) != len(wantKept) {
					t.Fatalf("removal issues=%+v, want kept %v", result.CleanupIssues, wantKept)
				}
				if got := reclaimBase(result.Reclaimed); len(got) != len(wantGone) {
					t.Fatalf("removal reclaimed=%+v, want %v", result.Reclaimed, wantGone)
				}
			}
		})
	}
}

// issuePaths answers the paths of the issues (a candidate the reclaim kept) that name one of want, so the test compares sets.
func issuePaths(issues []CleanupIssue, want []string) []string {
	var got []string
	for _, rel := range want {
		if issue := issueFor(issues, rel); issue != nil {
			got = append(got, rel)
		}
	}
	return got
}

// reclaimBase answers the base names of the reclaimed directories.
func reclaimBase(reclaimed []ReclaimedDir) []string {
	var got []string
	for _, dir := range reclaimed {
		got = append(got, filepath.Base(dir.Path))
	}
	return got
}

// A folder under a worktrees directory that is not itself a Git worktree root (a leftover folder, or a worktree whose admin
// entry was removed) is an expected skip with not_worktree_root: its Git top level is the project repository above it, and a
// reclaim must neither fail every pass over it nor touch the project's own build output.
func TestReclaimBuildOutputSkipsAFolderThatIsNotAWorktreeRoot(t *testing.T) {
	root := repoFixture(t)
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("target\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, root, "add", ".gitignore")
	gitIn(t, root, "commit", "-qm", "ignore build output")
	orphan := filepath.Join(root, ".aimebu", "worktrees", "o11y-grafana")
	writeTree(t, orphan, "target/app.bin", "0123456789")
	stale := filepath.Join(root, ".aimebu", "worktrees", "stale")
	writeTree(t, stale, "target/lib.bin", "0123456789")
	if err := os.WriteFile(filepath.Join(stale, ".git"), []byte("gitdir: "+filepath.Join(root, ".git", "worktrees", "gone")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeTree(t, root, "target/keep.bin", "project")
	ctx := context.Background()
	for name, target := range map[string]string{"leftover folder": orphan, "stale pointer": stale} {
		for _, dryRun := range []bool{true, false} {
			result, err := ReclaimBuildOutput(ctx, target, DefaultReclaimableBuildDirs, dryRun)
			var problem *Error
			if !errors.As(err, &problem) || problem.Code != "not_worktree_root" {
				t.Fatalf("%s dryRun=%v: err=%v result=%+v, want not_worktree_root", name, dryRun, err, result)
			}
			if len(result.Reclaimed) != 0 {
				t.Fatalf("%s dryRun=%v reclaimed %+v", name, dryRun, result.Reclaimed)
			}
		}
	}
	for _, path := range []string{filepath.Join(orphan, "target", "app.bin"), filepath.Join(stale, "target", "lib.bin"), filepath.Join(root, "target", "keep.bin")} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("%s was removed: %v", path, err)
		}
	}
}

// A worktree nested below another worktree's path is still reclaimed from its own top: it removes only its own build
// directories, and leaves the containing worktree's alone.
func TestReclaimBuildOutputReclaimsANestedWorktreeFromItsOwnRoot(t *testing.T) {
	root := repoFixture(t)
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("target\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, root, "add", ".gitignore")
	gitIn(t, root, "commit", "-qm", "ignore build output")
	ctx := context.Background()
	outer, err := Ensure(ctx, root, "room_outer", "")
	if err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(outer.Path, ".aimebu", "worktrees", "nested")
	if err := os.MkdirAll(filepath.Dir(nested), 0o755); err != nil {
		t.Fatal(err)
	}
	gitIn(t, outer.Path, "worktree", "add", "-q", "-b", "nested", nested)
	writeTree(t, outer.Path, "target/outer.bin", "outer")
	writeTree(t, nested, "target/nested.bin", "nested")
	result, err := ReclaimBuildOutput(ctx, nested, DefaultReclaimableBuildDirs, false)
	if err != nil {
		t.Fatal(err)
	}
	resolvedNested, err := filepath.EvalSymlinks(nested)
	if err != nil {
		t.Fatal(err)
	}
	if result.Path != resolvedNested {
		t.Fatalf("result path=%q, want the nested worktree root %q", result.Path, resolvedNested)
	}
	if len(result.Reclaimed) != 1 || result.Reclaimed[0].Path != filepath.Join(resolvedNested, "target") {
		t.Fatalf("reclaimed %+v, want only the nested target directory", result.Reclaimed)
	}
	if _, err := os.Stat(filepath.Join(nested, "target")); !os.IsNotExist(err) {
		t.Fatalf("nested target survived: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outer.Path, "target", "outer.bin")); err != nil {
		t.Fatalf("the outer worktree's target was removed: %v", err)
	}
}

// A real worktree reached through a mount alias of the project root is reclaimed, not skipped: git can spell the worktree's top
// through the alias while the caller's path keeps the other spelling, and the root check judges those two locations by
// filesystem identity, not by their strings.
func TestReclaimBuildOutputAcceptsAWorktreeRootSpelledThroughAMountAlias(t *testing.T) {
	root := repoFixture(t)
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("target\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, root, "add", ".gitignore")
	gitIn(t, root, "commit", "-qm", "ignore build output")
	ctx := context.Background()
	item, err := Ensure(ctx, root, "room_reclaim_alias", "")
	if err != nil {
		t.Fatal(err)
	}
	writeTree(t, item.Path, "target/app.bin", "0123456789")
	aliasTop := filepath.Join(t.TempDir(), "alias-"+filepath.Base(item.Path))
	if err := os.MkdirAll(aliasTop, 0o755); err != nil {
		t.Fatal(err)
	}
	mountAliasPair(t, item.Path, aliasTop)
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = \"-C\" ] && [ \"$2\" = \"$FAKE_ALIAS_TARGET\" ] && [ \"$3\" = \"rev-parse\" ] && [ \"$4\" = \"--show-toplevel\" ]; then\n" +
		"  printf '%s\\n' \"$FAKE_ALIAS_TOP\"\n" +
		"  exit 0\n" +
		"fi\n" +
		"exec \"$REAL_GIT\" \"$@\"\n"
	if err := testenv.WriteExecutable(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_ALIAS_TARGET", item.Path)
	t.Setenv("FAKE_ALIAS_TOP", aliasTop)
	t.Setenv("REAL_GIT", realGit)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	result, err := ReclaimBuildOutput(ctx, item.Path, DefaultReclaimableBuildDirs, false)
	if err != nil {
		t.Fatalf("ReclaimBuildOutput refused a worktree root reached through a mount alias: %v", err)
	}
	if len(result.Reclaimed) != 1 || result.Reclaimed[0].Bytes != 10 {
		t.Fatalf("reclaimed %+v, want target through the mount alias", result.Reclaimed)
	}
	if _, err := os.Stat(filepath.Join(item.Path, "target")); !os.IsNotExist(err) {
		t.Fatalf("the worktree target survived: %v", err)
	}
}
