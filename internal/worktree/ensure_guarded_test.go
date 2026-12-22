package worktree

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// gitOut runs a git command inside a worktree the test prepared and answers its output.
func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	output, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git -C %s %v: %v: %s", dir, args, err, output)
	}
	return strings.TrimSpace(string(output))
}

// roomWorktreeFixture makes a repository, creates the room worktree, and leaves its checkout on a feature branch with one
// committed file: the shape a stopped worker leaves behind. It answers the room worktree, its path, and the feature branch.
func roomWorktreeFixture(t *testing.T) (root, path, feature string) {
	t.Helper()
	root = repoFixture(t)
	item, err := Ensure(context.Background(), root, "room_test", "")
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	gitIn(t, item.Path, "checkout", "-qb", "feature")
	if err := os.WriteFile(filepath.Join(item.Path, "room-work.txt"), []byte("room work\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, item.Path, "add", "room-work.txt")
	gitIn(t, item.Path, "commit", "-qm", "feature work")
	return root, item.Path, gitOut(t, root, "rev-parse", "refs/heads/feature")
}

// nilGuard answers every question clean: a guard that never refuses.
func nilGuard(calls *int) Guard {
	return func(ctx context.Context, target string) (bool, bool, error) {
		if calls != nil {
			*calls++
		}
		return false, false, nil
	}
}

func typed(code, message string) error { return problem(code, message) }

func TestEnsureGuardedReturnsACleanWorktreeToItsRoomBranch(t *testing.T) {
	root, path, feature := roomWorktreeFixture(t)
	ctx := context.Background()
	base := gitOut(t, root, "rev-parse", "refs/heads/aimebu/room_test")
	calls := 0
	result, err := EnsureGuarded(ctx, root, "room_test", "", func(ctx context.Context, target string) (bool, bool, error) {
		calls++
		return false, false, nil
	})
	if err != nil || result.State != "ready" || result.Branch != "aimebu/room_test" || result.Path != path {
		t.Fatalf("recovery=%+v %v", result, err)
	}
	if ref := gitOut(t, path, "symbolic-ref", "--quiet", "HEAD"); ref != "refs/heads/aimebu/room_test" {
		t.Fatalf("worktree HEAD after recovery: %q", ref)
	}
	if got := gitOut(t, root, "rev-parse", "refs/heads/feature"); got != feature {
		t.Fatalf("the feature branch moved: %s != %s", got, feature)
	}
	if work := gitOut(t, root, "show", "feature:room-work.txt"); work != "room work" {
		t.Fatalf("the feature work vanished from its branch: %q", work)
	}
	if got := gitOut(t, root, "rev-parse", "refs/heads/aimebu/room_test"); got != base {
		t.Fatalf("the room branch moved: %s != %s", got, base)
	}
	if calls != 1 {
		t.Fatalf("the guard was asked %d times, want 1", calls)
	}
	// Recovery is idempotent: a worktree already on the room branch is answered without asking the guard.
	before := calls
	if _, err := EnsureGuarded(ctx, root, "room_test", "", nilGuard(&calls)); err != nil {
		t.Fatalf("second ensure: %v", err)
	}
	if calls != before {
		t.Fatal("the guard was asked for a worktree already on its room branch")
	}
}

func TestEnsureGuardedCreatesTheRoomBranchWhenItIsGone(t *testing.T) {
	root, path, _ := roomWorktreeFixture(t)
	ctx := context.Background()
	base := gitOut(t, root, "rev-parse", "refs/heads/aimebu/room_test")
	gitIn(t, root, "branch", "-D", "aimebu/room_test")
	result, err := EnsureGuarded(ctx, root, "room_test", "master", nilGuard(nil))
	if err != nil || result.State != "ready" {
		t.Fatalf("recovery=%+v %v", result, err)
	}
	if ref := gitOut(t, path, "symbolic-ref", "--quiet", "HEAD"); ref != "refs/heads/aimebu/room_test" {
		t.Fatalf("worktree HEAD after recovery: %q", ref)
	}
	if got := gitOut(t, root, "rev-parse", "refs/heads/aimebu/room_test"); got != base {
		t.Fatalf("the recreated room branch is not at the base: %s != %s", got, base)
	}
}

func TestEnsureGuardedRefusesADirtyWorktree(t *testing.T) {
	root, path, _ := roomWorktreeFixture(t)
	ctx := context.Background()
	if err := os.WriteFile(filepath.Join(path, "wip.txt"), []byte("uncommitted\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := EnsureGuarded(ctx, root, "room_test", "", nilGuard(nil))
	checkTyped(t, err, "branch_conflict")
	for _, want := range []string{path, "branch feature", "aimebu/room_test", "commit, discard or remove", "never stash"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("refusal %q lacks %q", err.Error(), want)
		}
	}
	if ref := gitOut(t, path, "symbolic-ref", "--quiet", "HEAD"); ref != "refs/heads/feature" {
		t.Fatalf("the worktree moved off the feature branch: %q", ref)
	}
	if work, err := os.ReadFile(filepath.Join(path, "wip.txt")); err != nil || string(work) != "uncommitted\n" {
		t.Fatalf("the uncommitted work changed: %q %v", work, err)
	}
}

func TestEnsureGuardedRefusesADetachedWorktree(t *testing.T) {
	root, path, _ := roomWorktreeFixture(t)
	ctx := context.Background()
	detached := gitOut(t, path, "rev-parse", "HEAD")
	gitIn(t, path, "checkout", "--detach")
	_, err := EnsureGuarded(ctx, root, "room_test", "", nilGuard(nil))
	checkTyped(t, err, "branch_conflict")
	for _, want := range []string{path, "detached HEAD", "aimebu/room_test", "git branch <name> HEAD"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("refusal %q lacks %q", err.Error(), want)
		}
	}
	if got := gitOut(t, path, "rev-parse", "HEAD"); got != detached {
		t.Fatalf("the detached commit moved: %s != %s", got, detached)
	}
}

// A Git read failure of HEAD is never mistaken for a detached HEAD: the gitdir's HEAD file is replaced by a directory, so
// symbolic-ref fails outright, and the answer is the Git error, not the detached refusal.
func TestEnsureGuardedReportsAHeadReadFailureAsAGitError(t *testing.T) {
	root, path, _ := roomWorktreeFixture(t)
	ctx := context.Background()
	gitDir := gitOut(t, path, "rev-parse", "--absolute-git-dir")
	if err := os.Remove(filepath.Join(gitDir, "HEAD")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(gitDir, "HEAD"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := EnsureGuarded(ctx, root, "room_test", "", nilGuard(nil))
	if err == nil {
		t.Fatal("a broken HEAD was answered as a recovery")
	}
	if strings.Contains(err.Error(), "detached HEAD") {
		t.Fatalf("a Git read failure was reported as detached: %v", err)
	}
}

func TestEnsureGuardedNeedsAGuard(t *testing.T) {
	root, path, _ := roomWorktreeFixture(t)
	_, err := EnsureGuarded(context.Background(), root, "room_test", "", nil)
	checkTyped(t, err, "worktree_guard_required")
	if ref := gitOut(t, path, "symbolic-ref", "--quiet", "HEAD"); ref != "refs/heads/feature" {
		t.Fatalf("the worktree moved without a guard: %q", ref)
	}
}

func TestEnsureGuardedKeepsTheGuardTypedCode(t *testing.T) {
	root, path, _ := roomWorktreeFixture(t)
	ctx := context.Background()
	_, err := EnsureGuarded(ctx, root, "room_test", "", func(ctx context.Context, target string) (bool, bool, error) {
		return false, false, typed("worktree_custom", "the guard said no")
	})
	checkTyped(t, err, "worktree_custom")
	for _, want := range []string{"the guard said no", path, "branch feature", "aimebu/room_test"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("refusal %q lacks %q", err.Error(), want)
		}
	}
	if ref := gitOut(t, path, "symbolic-ref", "--quiet", "HEAD"); ref != "refs/heads/feature" {
		t.Fatalf("the worktree moved under a guard refusal: %q", ref)
	}
}

func TestEnsureGuardedWrapsARawGuardError(t *testing.T) {
	root, path, _ := roomWorktreeFixture(t)
	ctx := context.Background()
	_, err := EnsureGuarded(ctx, root, "room_test", "", func(ctx context.Context, target string) (bool, bool, error) {
		return false, false, errors.New("guard storage is down")
	})
	checkTyped(t, err, "worktree_guard_failed")
	for _, want := range []string{"guard storage is down", path, "branch feature", "aimebu/room_test"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("refusal %q lacks %q", err.Error(), want)
		}
	}
}

func TestEnsureGuardedRefusesWhenTheRoomBranchIsCheckedOutElsewhere(t *testing.T) {
	root, path, _ := roomWorktreeFixture(t)
	ctx := context.Background()
	elsewhere := filepath.Join(root, ".aimebu", "elsewhere")
	gitIn(t, root, "worktree", "add", "--", elsewhere, "aimebu/room_test")
	_, err := EnsureGuarded(ctx, root, "room_test", "", nilGuard(nil))
	checkTyped(t, err, "branch_conflict")
	if !strings.Contains(err.Error(), elsewhere) {
		t.Fatalf("refusal %q does not name the other worktree %q", err.Error(), elsewhere)
	}
	if ref := gitOut(t, path, "symbolic-ref", "--quiet", "HEAD"); ref != "refs/heads/feature" {
		t.Fatalf("the worktree moved: %q", ref)
	}
	if ref := gitOut(t, elsewhere, "symbolic-ref", "--quiet", "HEAD"); ref != "refs/heads/aimebu/room_test" {
		t.Fatalf("the other worktree moved: %q", ref)
	}
}

// An ignored file that appears between the cleanliness check and the switch (the guard is the seam) makes the checkout
// fail: the answer is a typed worktree_switch_failed with the observed state, the ignored file is intact, and nothing is
// rolled back.
func TestEnsureGuardedReportsAFailedSwitch(t *testing.T) {
	root, path, _ := roomWorktreeFixture(t)
	ctx := context.Background()
	// The room branch tracks a second file that the feature branch drops, so an ignored file at its path collides with
	// the checkout. The file is committed on the room branch in the worktree itself, before feature2 is cut from it.
	gitIn(t, path, "checkout", "aimebu/room_test")
	if err := os.WriteFile(filepath.Join(path, "kept.txt"), []byte("room branch file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, path, "add", "kept.txt")
	gitIn(t, path, "commit", "-qm", "room branch file")
	gitIn(t, path, "checkout", "-qb", "feature2")
	gitIn(t, path, "rm", "-q", "kept.txt")
	gitIn(t, path, "commit", "-qm", "drop kept")
	_, err := EnsureGuarded(ctx, root, "room_test", "", func(ctx context.Context, target string) (bool, bool, error) {
		if err := os.WriteFile(filepath.Join(path, "kept.txt"), []byte("ignored now\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return false, false, nil
	})
	checkTyped(t, err, "worktree_switch_failed")
	for _, want := range []string{path, "aimebu/room_test", "nothing was rolled back"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("refusal %q lacks %q", err.Error(), want)
		}
	}
	if ref := gitOut(t, path, "symbolic-ref", "--quiet", "HEAD"); ref != "refs/heads/feature2" {
		t.Fatalf("the worktree did not stay on the feature branch after the failed switch: %q", ref)
	}
	if work, err := os.ReadFile(filepath.Join(path, "kept.txt")); err != nil || string(work) != "ignored now\n" {
		t.Fatalf("the ignored file did not survive the failed switch: %q %v", work, err)
	}
}

// checkTyped says the error is the worktree package's typed error with the given code.
func checkTyped(t *testing.T, err error, code string) *Error {
	t.Helper()
	if err == nil {
		t.Fatal("expected an error, got none")
	}
	var problem *Error
	if !errors.As(err, &problem) || problem.Code != code {
		t.Fatalf("error %v (%T) is not typed %s", err, err, code)
	}
	return problem
}
