package server

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

// A reviewer spawned into a task room does not get the room's shared worktree (the worker's): it gets a worktree of its own at the room's
// base, and the git guard its turns run under refuses it a ref move in the worker's worktree, which it can still read.
func TestReviewerSpawnsInACheckoutOfItsOwnAndCannotWriteTheWorkers(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	f.enableReviewers("reviewer")
	initRepo(t, f.project.Folder)
	f.connectSupervisor(t, true)
	f.room = f.newTaskRoom("review isolation")

	status, worker := f.spawnSession(t, "rev-worker", map[string]any{"role_key": "worker", "name": "wanda"})
	if status != 201 {
		t.Fatalf("worker: %d %v", status, worker)
	}
	status, reviewer := f.spawnSession(t, "rev-reviewer", map[string]any{"role_key": "reviewer", "name": "rhea"})
	if status != 201 {
		t.Fatalf("reviewer: %d %v", status, reviewer)
	}
	workerPath, err := f.db.AgentCheckoutPath(t.Context(), worker["id"].(string))
	if err != nil {
		t.Fatal(err)
	}
	reviewerPath, err := f.db.AgentCheckoutPath(t.Context(), reviewer["id"].(string))
	if err != nil {
		t.Fatal(err)
	}
	if workerPath != filepath.Join(f.project.Folder, ".aimebu", "worktrees", f.room.ID) {
		t.Fatalf("the worker works in the room's worktree: %q", workerPath)
	}
	if reviewerPath == workerPath || reviewerPath != filepath.Join(f.project.Folder, ".aimebu", "worktrees", f.room.ID+"-rhea") {
		t.Fatalf("the reviewer's checkout %q must be its own, not the worker's %q", reviewerPath, workerPath)
	}
	if own, found, err := f.db.AgentWorktreeOf(t.Context(), reviewer["id"].(string)); err != nil || !found || own.Path != reviewerPath || own.State != "ready" {
		t.Fatalf("the reviewer's worktree is recorded: %+v found=%v err=%v", own, found, err)
	}
	if _, found, _ := f.db.AgentWorktreeOf(t.Context(), worker["id"].(string)); found {
		t.Fatal("the worker has no worktree of its own besides the room's")
	}

	probe := exec.Command("git", "--version")
	if out, err := probe.Output(); err != nil || !strings.Contains(string(out), "git version 2.") {
		t.Skip("no git")
	}
	spec := adapter.TurnSpec{Agent: adapter.AgentSpec{ID: reviewer["id"].(string)}, CheckoutPath: reviewerPath,
		ContextJSON: []byte(`{"you_are":{"id":"` + reviewer["id"].(string) + `","role":"reviewer"}}`)}
	env := adapter.CheckoutGuardEnv(spec, os.Environ(), false, "")
	if !containsEnv(env, "AIMEBU_GUARD_CHECKOUT="+reviewerPath) {
		t.Skip("git older than 2.54: the guard is not set")
	}
	// The author is the checkout's configured identity, so the author guard lets the commit reach the checkout guard this test observes.
	run := func(dir string, args ...string) (string, error) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(env, "GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.invalid", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if out, err := run(workerPath, "commit", "-q", "--allow-empty", "-m", "a reviewer wrote this"); err == nil || !strings.Contains(out, "a reviewer never moves HEAD or a branch") {
		t.Fatalf("a reviewer's commit in the worker's worktree was allowed: err=%v out=%s", err, out)
	}
	if out, err := run(workerPath, "log", "--oneline"); err != nil {
		t.Fatalf("reading the worker's worktree: %v %s", err, out)
	}
	if out, err := run(reviewerPath, "checkout", "-q", "--detach", "HEAD"); err != nil {
		t.Fatalf("moving its own checkout: %v %s", err, out)
	}
}

func containsEnv(env []string, want string) bool {
	for _, item := range env {
		if item == want {
			return true
		}
	}
	return false
}
