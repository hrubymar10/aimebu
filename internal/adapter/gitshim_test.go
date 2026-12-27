package adapter

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

// shGit runs one shell line in dir with env (the process's environment plus
// extra, with the process's own PATH dropped so the extra one decides), so the
// git the line finds is the one the env's PATH names first — the guard shim
// when the environment carries it, the real git otherwise.
func shGit(t *testing.T, dir string, extra []string, line string) (string, bool) {
	t.Helper()
	host := os.Environ()[:0]
	for _, item := range os.Environ() {
		if strings.HasPrefix(item, "PATH=") {
			continue
		}
		host = append(host, item)
	}
	cmd := exec.Command("sh", "-c", line)
	cmd.Dir = dir
	cmd.Env = append(host, "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t", "GIT_CONFIG_NOSYSTEM=1")
	cmd.Env = append(cmd.Env, extra...)
	out, err := cmd.CombinedOutput()
	return string(out), err == nil
}

// shimmedEnv gives the environment CheckoutGuardEnv builds for a worker in
// worktree, with the process's own environment underneath.
func shimmedEnv(t *testing.T, worktree, role string) []string {
	t.Helper()
	env := CheckoutGuardEnv(workerSpec(worktree, role), os.Environ(), false, "")
	has := false
	for _, item := range env {
		has = has || strings.HasPrefix(item, "PATH=")
	}
	if !has {
		t.Fatal("the guard environment carries no PATH")
	}
	return env
}

// filesFixture builds a main checkout with two commits whose trees differ in
// file contents and in which paths exist (a.txt changes, b.txt appears,
// c.txt disappears), plus a linked worktree on its own branch, the way a
// project's main checkout and a task worktree stand. The worktree holds the
// second commit.
func filesFixture(t *testing.T) (main, worktree string) {
	t.Helper()
	if !hostGitHooks().ok() {
		t.Skip("git older than 2.54: no config-based hooks")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	main = filepath.Join(root, "main")
	if err := os.MkdirAll(filepath.Join(main, ".aimebu"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(main, "a.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(main, "c.txt"), []byte("keep\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q", "-b", "master"}, {"config", "user.email", "t@t"}, {"config", "user.name", "t"}, {"add", "."}, {"commit", "-q", "-m", "one"},
		{"worktree", "add", "-q", "-b", "task", filepath.Join(main, ".aimebu", "wt")}} {
		if out, ok := gitIn(t, main, nil, args...); !ok {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	// .aimebu/ stays out of git the way the store's checkout ignores it (main's info/exclude), so the guard's own directory never
	// shows in `git status`.
	exclude := filepath.Join(main, ".git", "info", "exclude")
	if err := os.MkdirAll(filepath.Dir(exclude), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exclude, []byte(".aimebu/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	worktree = filepath.Join(main, ".aimebu", "wt")
	// The second commit is written in the worktree, the way a worker's commits land.
	if err := os.WriteFile(filepath.Join(worktree, "a.txt"), []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(worktree, "b.txt"), []byte("new\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(worktree, "c.txt")); err != nil {
		t.Fatal(err)
	}
	if out, ok := gitIn(t, worktree, nil, "add", "-A"); !ok {
		t.Fatalf("git add in the worktree: %s", out)
	}
	if out, ok := gitIn(t, worktree, nil, "commit", "-q", "-m", "two"); !ok {
		t.Fatalf("git commit in the worktree: %s", out)
	}
	// The main checkout fast-forwards to the worktree's commit, the way the lead keeps it current: its HEAD is now the newer
	// revision and an older one exists for `git checkout <older commit>` to name. A patch file sits untracked beside the
	// tracked files, for the apply and update-index cases.
	if out, ok := gitIn(t, main, nil, "merge", "-q", "--ff-only", "task"); !ok {
		t.Fatalf("git merge --ff-only in main: %s", out)
	}
	if err := os.WriteFile(filepath.Join(main, "p.patch"), []byte("diff --git a/p.patched b/p.patched\nnew file mode 100644\nindex 0000000..7898192\n--- /dev/null\n+++ b/p.patched\n@@ -0,0 +1 @@\n+patched\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return main, worktree
}

// checkoutState is what a refusal has to leave untouched: HEAD, the index's
// staged entries, the content of every tracked file and which paths exist.
func checkoutState(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	if out, _ := gitIn(t, dir, nil, "rev-parse", "HEAD"); true {
		b.WriteString("HEAD " + strings.TrimSpace(out) + "\n")
	}
	if out, _ := gitIn(t, dir, nil, "ls-files", "-s"); true {
		b.WriteString("INDEX\n" + out)
	}
	if entries, err := os.ReadDir(dir); err == nil {
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".") {
				continue
			}
			b.WriteString("PATH " + e.Name() + "\n")
		}
	}
	if data, err := os.ReadFile(filepath.Join(dir, "a.txt")); err == nil {
		b.WriteString("a.txt " + string(data))
	}
	if data, err := os.ReadFile(filepath.Join(dir, "b.txt")); err == nil {
		b.WriteString("b.txt " + string(data))
	}
	return b.String()
}

// The reported failure, reproduced in a scratch repository that mimics a main
// checkout plus a linked worktree: a worker whose shell cd's into the main
// checkout and runs `git checkout -q <older commit>` gets the reference
// transaction refused, and (the bug) the working files stay rewritten. With
// the shim on PATH the command is refused before git touches anything: HEAD,
// the staged entries, the file contents and the existing paths are what they
// were, against the two fixture revisions.
func TestGitShimLeavesTheMainCheckoutUntouched(t *testing.T) {
	main, worktree := filesFixture(t)
	env := shimmedEnv(t, worktree, "worker")
	before := checkoutState(t, main)
	out, ok := shGit(t, main, env, "git checkout -q HEAD~1")
	if ok || !strings.Contains(out, "Work in your task worktree: "+worktree) {
		t.Fatalf("git checkout in main: ok=%t out=%q", ok, out)
	}
	if after := checkoutState(t, main); after != before {
		t.Fatalf("the main checkout changed through the refused checkout:\nbefore:\n%s\nafter:\n%s", before, after)
	}
	// A shell alias that opens a shell is refused, now in the first alias loop before any pass-through; the message names the shell alias
	// and the git it would run past the shim.
	if out, ok := gitIn(t, main, nil, "config", "alias.go", "!echo hi"); !ok {
		t.Fatalf("alias setup: %s", out)
	}
	out, ok = shGit(t, main, env, "git go")
	if ok || !strings.Contains(out, "aimebu: refused") || !strings.Contains(out, "shell alias") {
		t.Fatalf("a shell alias in main: ok=%t out=%q", ok, out)
	}
	if after := checkoutState(t, main); after != before {
		t.Fatalf("the main checkout changed through the refused alias:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

// An agent without a worktree (a dispatcher) has the project's main checkout as its own AIMEBU_GUARD_CHECKOUT; the shim used to let every
// subcommand through there. Now its tree-writing list is refused in that own main checkout (a cherry-pick -n, which moves no ref and so
// never reaches the hook, included), reading still works, and the scratch-worktree way out the refusal names still works: a detached
// `git worktree add` from the main checkout is allowed, and the new linked worktree is the agent's to work in.
func TestGitShimRefusesTheMainCheckoutForADispatcher(t *testing.T) {
	main, _ := filesFixture(t)
	env := shimmedEnv(t, main, "dispatcher")
	before := checkoutState(t, main)
	for _, line := range []string{
		"git cherry-pick -n HEAD~1",
		"git commit -q --allow-empty -m x",
		"git reset -q --hard HEAD~1",
		"git checkout -q HEAD~1",
	} {
		out, ok := shGit(t, main, env, line)
		if ok || !strings.Contains(out, "project's main checkout") || !strings.Contains(out, "git worktree add <tmp> <sha>") || !strings.Contains(out, "temporary clone") {
			t.Fatalf("%s in the dispatcher's own main checkout: ok=%t out=%q", line, ok, out)
		}
		if after := checkoutState(t, main); after != before {
			t.Fatalf("%s changed the main checkout:\nbefore:\n%s\nafter:\n%s", line, before, after)
		}
	}
	for _, line := range []string{"git log --oneline", "git show -s --format=%H HEAD", "git status --porcelain", "git rev-parse HEAD", "git diff --stat"} {
		if out, ok := shGit(t, main, env, line); !ok {
			t.Fatalf("%s in the dispatcher's own main checkout was refused: %s", line, out)
		}
	}
	scratch := filepath.Join(filepath.Dir(main), "dispatcher-wt")
	if out, ok := shGit(t, main, env, "git worktree add --detach "+scratch+" HEAD~1"); !ok {
		t.Fatalf("git worktree add --detach from the dispatcher's own main checkout: %s", out)
	}
	if out, _ := shGit(t, scratch, env, "git rev-parse --abbrev-ref HEAD"); strings.TrimSpace(out) != "HEAD" {
		t.Fatalf("the scratch worktree is not detached: %q", out)
	}
	if out, ok := shGit(t, scratch, env, "git checkout -q -b scratch/x"); !ok {
		t.Fatalf("a new branch in the scratch worktree was refused: %s", out)
	}
}

// Through the shim, from a main checkout with no linked worktree at all: `git worktree add --detach` passes (git registers the half-built
// worktree before the HEAD transaction), and a tree-writing subcommand stays refused in that checkout.
func TestGitShimAllowsFirstWorktreeAddInAMainCheckoutWithoutWorktrees(t *testing.T) {
	main := mainOnlyFixture(t)
	env := shimmedEnv(t, main, "dispatcher")
	scratch := filepath.Join(filepath.Dir(main), "first-wt")
	if out, ok := shGit(t, main, env, "git worktree add --detach "+scratch+" HEAD~1"); !ok {
		t.Fatalf("shimmed git worktree add --detach with no linked worktree: %s", out)
	}
	if out, _ := shGit(t, scratch, env, "git rev-parse --abbrev-ref HEAD"); strings.TrimSpace(out) != "HEAD" {
		t.Fatalf("the first scratch worktree is not detached: %q", out)
	}
	if out, ok := shGit(t, main, env, "git checkout -q --detach HEAD~1"); ok || !strings.Contains(out, "project's main checkout") {
		t.Fatalf("shimmed checkout --detach in the main checkout: ok=%t out=%q", ok, out)
	}
}

// Every subcommand that writes a working tree or an index is refused in the
// main checkout before git runs, and the checkout is exactly what it was
// after each refusal; the same shapes stay allowed in the agent's own
// worktree and in a repository of its own.
func TestGitShimRefusesEachTreeWritingSubcommand(t *testing.T) {
	cases := []struct{ name, line string }{
		{"checkout", "git checkout -q HEAD~1"},
		{"switch", "git switch --detach -q HEAD~1"},
		{"restore", "git restore --source=HEAD~1 -- a.txt"},
		{"reset", "git reset -q --hard HEAD~1"},
		{"read-tree", "git read-tree -u --reset HEAD~1"},
		{"merge", "git merge -q HEAD~1"},
		{"rebase", "git rebase -q HEAD~1"},
		{"cherry-pick", "git cherry-pick HEAD~1"},
		{"revert", "git revert --no-edit HEAD"},
		{"am", "git am p.patch"},
		{"clean", "git clean -qfd"},
		{"rm", "git rm -q a.txt"},
		{"mv", "git mv a.txt renamed.txt"},
		{"commit", "git commit -q --allow-empty -m x"},
		{"apply --index", "git apply --index p.patch"},
		{"apply --cached", "git apply --cached p.patch"},
		{"update-index", "git update-index --add p.patch"},
		{"sparse-checkout", "git sparse-checkout set --skip-checks a.txt"},
		{"-C into main", "git -C " + "$MAIN" + " checkout -q HEAD~1"},
		{"--git-dir at main", "GIT_DIR=$MAIN/.git git checkout -q HEAD~1"},
		{"its index through GIT_INDEX_FILE", "GIT_INDEX_FILE=$MAIN/.git/index git add p.patch"},
		{"command-line alias", "git -c alias.co=checkout co -q HEAD~1"},
		{"config alias", "git co -q HEAD~1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			main, worktree := filesFixture(t)
			// The config-alias case needs an alias in the repository's config.
			if tc.name == "config alias" {
				if out, ok := gitIn(t, main, nil, "config", "alias.co", "checkout"); !ok {
					t.Fatalf("alias setup: %s", out)
				}
			}
			env := shimmedEnv(t, worktree, "worker")
			line := strings.ReplaceAll(tc.line, "$MAIN", main)
			if tc.name == "-C into main" {
				// run from the worktree, aiming -C at the main checkout
				before := checkoutState(t, main)
				out, ok := shGit(t, worktree, env, line)
				if ok || !strings.Contains(out, "Work in your task worktree: "+worktree) {
					t.Fatalf("%s: ok=%t out=%q", tc.name, ok, out)
				}
				if after := checkoutState(t, main); after != before {
					t.Fatalf("%s changed the main checkout", tc.name)
				}
				return
			}
			before := checkoutState(t, main)
			out, ok := shGit(t, main, env, line)
			if ok || !strings.Contains(out, "Work in your task worktree: "+worktree) {
				t.Fatalf("%s: ok=%t out=%q", tc.name, ok, out)
			}
			if after := checkoutState(t, main); after != before {
				t.Fatalf("%s changed the main checkout:\nbefore:\n%s\nafter:\n%s", tc.name, before, after)
			}
		})
	}
}

// A run in the agent's own worktree (a commit, a branch, a reset), a scratch
// repository and a clone all go through, and the shim stays invisible to git
// status: the worktree is clean after the shim is written, because .aimebu/ is
// ignored. Every git stash form is refused even here (the next test).
func TestGitShimLetsTheAgentWork(t *testing.T) {
	main, worktree := filesFixture(t)
	env := shimmedEnv(t, worktree, "worker")
	for _, tc := range []struct{ dir, line string }{
		{worktree, "git checkout -q -b shim/x"},
		{worktree, "git checkout -q task"},
		{worktree, "git reset -q --hard HEAD~1 && git reset -q --hard task"},
		{worktree, "echo more >> a.txt && git checkout -q task -- a.txt"},
		{main, "git log --oneline"},
	} {
		if out, ok := shGit(t, tc.dir, env, tc.line); !ok {
			t.Fatalf("%s in %s: %s", tc.line, tc.dir, out)
		}
	}
	if out, _ := shGit(t, worktree, env, "git status --porcelain"); strings.TrimSpace(out) != "" {
		t.Fatalf("the worktree is not clean with the shim written: %q", out)
	}
	// A repository of its own is untouched by the rule.
	scratch := filepath.Join(filepath.Dir(main), "scratch")
	if err := os.MkdirAll(scratch, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{"git init -q", "git commit -q --allow-empty -m x", "git checkout -q -b other"} {
		if out, ok := shGit(t, scratch, env, line); !ok {
			t.Fatalf("%s in a scratch repository: %s", line, out)
		}
	}
	// The worktree keeps committing normally with the shim on PATH.
	if out, ok := shGit(t, worktree, env, "echo again >> a.txt && git add a.txt && git commit -q -m again && git log --oneline -1"); !ok {
		t.Fatalf("the worktree does not commit through the shim: %s", out)
	}
}

// Every git stash form is refused in every checkout the agent works in — its own worktree, the project's main checkout, a scratch
// repository of its own, a reviewer's own checkout — also behind leading options and through an alias that resolves to stash, before
// git runs, with a message that says why (the stash is shared by every worktree of the repository) and what to do instead. The
// classification the other refusals go through sits behind the allow-lines that let the agent's own worktree straight through, so the
// stash gate runs before them; on the parent commit a stash push in the agent's own worktree went through and moved the change into the
// shared stash. Every shim run is bounded like the recursion tests' (a 10s deadline and a process-group kill, writeShim through
// testenv.WriteExecutable), because the stash gate sits inside the shim the recursion work made dangerous to run unbounded.
func TestGitShimRefusesStashEverywhere(t *testing.T) {
	main, worktree := mainWorktreeFixture(t)
	bin := gitBinDir(t)
	sep := string(os.PathListSeparator)
	shimDir := filepath.Join(filepath.Dir(main), "shim")
	writeShim(t, shimDir, worktree)
	shim := filepath.Join(shimDir, "git")
	env := recursionEnv(t, shimDir+sep+bin, worktree, "")
	for name, value := range map[string]string{"alias.sv": "stash", "alias.s1": "s2", "alias.s2": "stash"} {
		if out, ok := gitIn(t, main, nil, "config", name, value); !ok {
			t.Fatalf("%s setup: %s", name, out)
		}
	}
	scratch := filepath.Join(filepath.Dir(main), "scratch")
	if err := os.MkdirAll(scratch, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q"}, {"commit", "-q", "--allow-empty", "-m", "x"}} {
		if out, ok := gitIn(t, scratch, nil, args...); !ok {
			t.Fatalf("git %v in the scratch repository: %s", args, out)
		}
	}
	reviewerTree := filepath.Join(filepath.Dir(main), "reviewer-wt")
	if out, ok := gitIn(t, main, nil, "worktree", "add", "-q", "--detach", reviewerTree, "HEAD"); !ok {
		t.Fatalf("reviewer worktree: %s", out)
	}
	reviewerShimDir := filepath.Join(filepath.Dir(main), "reviewer-shim")
	writeShim(t, reviewerShimDir, reviewerTree)
	renv := recursionEnv(t, reviewerShimDir+sep+bin, reviewerTree, "")
	// The change the refused push was meant to take, written before the refusal so the test can watch it stay.
	if err := os.WriteFile(filepath.Join(worktree, "a.txt"), []byte("two\nmore\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitDirEnv := append(append([]string{}, env...), "GIT_DIR="+main+"/.git")
	for _, tc := range []struct {
		name, dir string
		env       []string
		args      []string
	}{
		{"bare", worktree, env, []string{"stash"}},
		{"push", worktree, env, []string{"stash", "push"}},
		{"save", worktree, env, []string{"stash", "save", "wip"}},
		{"pop", worktree, env, []string{"stash", "pop"}},
		{"apply", worktree, env, []string{"stash", "apply"}},
		{"drop", worktree, env, []string{"stash", "drop"}},
		{"clear", worktree, env, []string{"stash", "clear"}},
		{"list", worktree, env, []string{"stash", "list"}},
		{"show", worktree, env, []string{"stash", "show"}},
		{"branch", worktree, env, []string{"stash", "branch", "x"}},
		{"create", worktree, env, []string{"stash", "create"}},
		{"store", worktree, env, []string{"stash", "store", "HEAD"}},
		{"in the main checkout", main, env, []string{"stash", "list"}},
		{"-C at the worktree", main, env, []string{"-C", worktree, "stash"}},
		{"-C at main", worktree, env, []string{"-C", main, "stash", "pop"}},
		{"--git-dir at main", worktree, env, []string{"--git-dir=" + main + "/.git", "stash"}},
		{"-c pair", worktree, env, []string{"-c", "core.abbrev=12", "stash"}},
		{"GIT_DIR at main", worktree, gitDirEnv, []string{"stash", "list"}},
		{"command-line alias", worktree, env, []string{"-c", "alias.sv=stash", "sv"}},
		{"config alias", worktree, env, []string{"sv"}},
		{"config alias chain", worktree, env, []string{"s1"}},
		{"in a scratch repository", scratch, env, []string{"stash"}},
		{"a reviewer in its own checkout", reviewerTree, renv, []string{"stash"}},
		{"a reviewer in the worker's worktree", worktree, renv, []string{"stash", "pop"}},
		{"a reviewer in the main checkout", main, renv, []string{"stash", "list"}},
	} {
		out, err, timedOut := runShimBounded(t, tc.dir, shim, tc.args, tc.env, 10*time.Second)
		if timedOut {
			t.Fatalf("%s (%v) timed out at the 10s deadline (out=%q)", tc.name, tc.args, out)
		}
		if err == nil {
			t.Fatalf("%s (%v) ran git: %s", tc.name, tc.args, out)
		}
		if !strings.Contains(out, "aimebu: refused: git stash writes the stash") || !strings.Contains(out, "every worktree of the repository") || !strings.Contains(out, "git archive") || !strings.Contains(out, "git show") {
			t.Fatalf("%s (%v) refusal = %q", tc.name, tc.args, out)
		}
	}
	// Nothing reached the shared stash: the change the refused push was meant to take is still in the worktree, and the stash of the
	// shared repository is empty.
	if out, _ := gitIn(t, worktree, nil, "status", "--porcelain"); !strings.Contains(out, "M a.txt") {
		t.Fatalf("the refused push did not leave the change in the worktree: %q", out)
	}
	if out, _ := gitIn(t, main, nil, "stash", "list"); strings.TrimSpace(out) != "" {
		t.Fatalf("the shared stash is not empty after the refusals: %q", out)
	}
	// The alternatives the refusal names keep working through the shim.
	for _, args := range [][]string{{"show", "HEAD:a.txt"}, {"archive", "HEAD"}, {"log", "--oneline", "--grep", "stash"}, {"status", "--porcelain"}} {
		out, err, timedOut := runShimBounded(t, worktree, shim, args, env, 10*time.Second)
		if timedOut {
			t.Fatalf("git %v timed out at the 10s deadline (out=%q)", args, out)
		}
		if err != nil {
			t.Fatalf("git %v through the shim was refused or failed: %v: %s", args, err, out)
		}
	}
}

// A reviewer's shim is stricter: a tree-writing subcommand is refused in every
// working tree of the project's repository that is not the reviewer's own,
// the worker's linked worktree included, with the reviewer's wording.
func TestGitShimRefusesAReviewerEverywhereButItsOwn(t *testing.T) {
	main, workerTree := filesFixture(t)
	reviewerTree := filepath.Join(filepath.Dir(main), "reviewer-wt")
	if out, ok := gitIn(t, main, nil, "worktree", "add", "-q", "--detach", reviewerTree, "HEAD"); !ok {
		t.Fatalf("reviewer worktree: %s", out)
	}
	env := shimmedEnv(t, reviewerTree, "reviewer")
	for _, tc := range []struct{ dir, line string }{
		{workerTree, "git checkout -q HEAD~1"},
		{main, "git checkout -q HEAD~1"},
	} {
		out, ok := shGit(t, tc.dir, env, tc.line)
		if ok || !strings.Contains(out, "a reviewer never changes another checkout's files or index") || !strings.Contains(out, "Your own checkout is "+reviewerTree) {
			t.Fatalf("%s in %s: ok=%t out=%q", tc.line, tc.dir, ok, out)
		}
	}
	if out, _ := shGit(t, workerTree, env, "git rev-parse HEAD"); strings.TrimSpace(out) == "" {
		t.Fatal("the worker's worktree lost its HEAD")
	}
	if out, ok := shGit(t, reviewerTree, env, "git checkout -q --detach HEAD~1 && git checkout -q --detach task"); !ok {
		t.Fatalf("the reviewer's own checkout was refused: %s", out)
	}
}

// A reviewer whose own checkout IS the project's main checkout gets the same refusal the worker half gives: the own-checkout exemption
// is a linked worktree's alone, so the tree-writing subcommand is refused before git touches anything, in the canonical spelling of the
// main checkout and in a symlinked one alike. The reviewer's own linked worktree still detaches, and a read in main passes.
func TestGitShimRefusesAReviewerWhoseOwnCheckoutIsTheMainCheckout(t *testing.T) {
	main, _ := filesFixture(t)
	reviewerTree := filepath.Join(filepath.Dir(main), "reviewer-wt")
	if out, ok := gitIn(t, main, nil, "worktree", "add", "-q", "--detach", reviewerTree, "HEAD"); !ok {
		t.Fatalf("reviewer worktree: %s", out)
	}
	env := shimmedEnv(t, main, "reviewer")
	before := checkoutState(t, main)
	alias := filepath.Dir(main) + "-alias"
	if err := os.Symlink(filepath.Dir(main), alias); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{main, filepath.Join(alias, "main")} {
		out, ok := shGit(t, dir, env, "git checkout -q --detach HEAD~1")
		if ok || !strings.Contains(out, "a reviewer never changes its working files, index, HEAD or a branch") {
			t.Fatalf("git checkout --detach in %s (the reviewer's own main checkout): ok=%t out=%q", dir, ok, out)
		}
	}
	if after := checkoutState(t, main); after != before {
		t.Fatalf("the main checkout changed through the reviewer's detach:\nbefore:\n%s\nafter:\n%s", before, after)
	}
	if out, ok := shGit(t, main, env, "git rev-parse HEAD"); !ok {
		t.Fatalf("a read in main was refused: %s", out)
	}
	own := shimmedEnv(t, reviewerTree, "reviewer")
	if out, ok := shGit(t, reviewerTree, own, "git checkout -q --detach HEAD~1"); !ok {
		t.Fatalf("the reviewer's own linked worktree was refused: %s", out)
	}
}

// With the guard environment stripped (AIMEBU_GUARD_CHECKOUT unset or empty — the shape internal/testenv produces for a test process, which
// also removes the shim from PATH; a process that keeps the shim but loses the variable is past that helper), the shim fails closed: it
// refuses before git runs, naming the missing variable, instead of resolving `own` to the caller's tree and passing the command through
// unguarded, and the main checkout is exactly what it was.
func TestGitShimFailsClosedWithoutTheGuardCheckout(t *testing.T) {
	main, worktree := filesFixture(t)
	env := shimmedEnv(t, worktree, "worker")
	stripped := make([]string, 0, len(env)+1)
	for _, item := range env {
		if !strings.HasPrefix(item, "AIMEBU_GUARD_CHECKOUT=") {
			stripped = append(stripped, item)
		}
	}
	// An empty value overrides whatever the process's own environment carries: the shim reads -z, so empty is unset.
	stripped = append(stripped, "AIMEBU_GUARD_CHECKOUT=")
	before := checkoutState(t, main)
	out, ok := shGit(t, main, stripped, "git checkout -q HEAD~1")
	if ok || !strings.Contains(out, "AIMEBU_GUARD_CHECKOUT is not set") || !strings.Contains(out, "was stripped") {
		t.Fatalf("git checkout with the guard environment stripped: ok=%t out=%q", ok, out)
	}
	if after := checkoutState(t, main); after != before {
		t.Fatalf("the main checkout changed through the stripped-env checkout:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

// A native worker's environment puts the shim first on PATH and keeps the rest of the value; a reviewer's adds the reviewer mark; a
// Docker environment carries the shim's directory as the variable the supervisor exports as a PATH prefix on a job's command line, and
// leaves PATH alone (a launcher's session refuses to forward PATH).
func TestGitShimEnvShape(t *testing.T) {
	_, worktree := filesFixture(t)
	env := CheckoutGuardEnv(workerSpec(worktree, "worker"), []string{"PATH=/usr/bin:/bin", "A=1"}, false, "")
	joined := strings.Join(env, "\n")
	if !strings.Contains(joined, "PATH="+filepath.Join(worktree, ".aimebu", "guard")+":/usr/bin:/bin") {
		t.Errorf("the shim is not first on PATH: %s", joined)
	}
	if strings.Contains(joined, ShimGuardEnvName) || strings.Contains(joined, ShimDirEnvName) {
		t.Errorf("a worker's environment carries a reviewer mark or a shim directory: %s", joined)
	}
	reviewer := CheckoutGuardEnv(workerSpec(worktree, "reviewer"), []string{"PATH=/usr/bin:/bin"}, false, "")
	if !strings.Contains(strings.Join(reviewer, "\n"), ShimGuardEnvName+"=1") {
		t.Errorf("a reviewer's environment carries no reviewer mark: %s", strings.Join(reviewer, "\n"))
	}
	spec := workerSpec(worktree, "worker")
	spec.LauncherPath = "/x/pi-docker-test"
	spec.VisibleCheckoutPath = "/box/wt"
	docker := CheckoutGuardEnv(spec, []string{"HARNESS_DOCKER_FORWARD_ENV=AIMEBU_AGENT_KEY"}, true, "pi-docker-test")
	dockerJoined := strings.Join(docker, "\n")
	if !strings.Contains(dockerJoined, ShimDirEnvName+"=/box/wt/.aimebu/guard") {
		t.Errorf("a Docker environment carries no shim directory: %s", dockerJoined)
	}
	if !strings.Contains(dockerJoined, ShimDirEnvName+",") {
		t.Errorf("the shim directory is not in the forward list: %s", dockerJoined)
	}
	for _, item := range docker {
		if strings.HasPrefix(item, "PATH=") {
			t.Errorf("a Docker environment changed PATH: %s", item)
		}
	}
}

// A Docker turn's launcher gets HARNESS_DOCKER_PATH_PREPEND in its own
// environment, naming the shim directory, so a launcher that supports the
// variable puts the shim in front of the container's PATH: a worker's and a
// reviewer's launch carry it, a lead's and a native launch do not. The shim
// is written before the launcher's environment is built: the variable names a
// directory that exists when the environment is handed over. A launcher that
// does not know the variable ignores it, so aimebu needs no version check.
func TestDockerTurnLaunchCarriesTheShimPathPrepend(t *testing.T) {
	guardGitVersions.Store("docker\x00pi-docker-test\x00", guardGit{})
	main, worktree := filesFixture(t)
	shimDir := filepath.Join("/box/wt", ".aimebu", "guard")
	dockerSpec := func(role, visible string) TurnSpec {
		spec := workerSpec(worktree, role)
		spec.LauncherPath = "/x/pi-docker-test"
		spec.VisibleCheckoutPath = visible
		return spec
	}
	for _, role := range []string{"worker", "reviewer"} {
		env := CheckoutGuardEnv(dockerSpec(role, "/box/wt"), []string{"A=1"}, true, "pi-docker-test")
		joined := strings.Join(env, "\n")
		if !strings.Contains(joined, "HARNESS_DOCKER_PATH_PREPEND="+shimDir) {
			t.Errorf("a %s's Docker launch carries no shim path prepend: %s", role, joined)
		}
		if _, err := os.Stat(filepath.Join(worktree, ".aimebu", "guard", "git")); err != nil {
			t.Errorf("the shim was not on disk when the launcher's environment was built: %v", err)
		}
		if strings.Contains(joined, "HARNESS_DOCKER_FORWARD_ENV=") && strings.Contains(joined, "HARNESS_DOCKER_PATH_PREPEND") {
			// the variable belongs to the launcher's own environment; the forward list may not name it
			for _, item := range env {
				if v, ok := strings.CutPrefix(item, "HARNESS_DOCKER_FORWARD_ENV="); ok && strings.Contains(v, "HARNESS_DOCKER_PATH_PREPEND") {
					t.Errorf("the shim path prepend is in the forward list: %s", item)
				}
			}
		}
	}
	if env := CheckoutGuardEnv(dockerSpec("lead", "/box/wt"), []string{"A=1"}, true, "pi-docker-test"); strings.Contains(strings.Join(env, "\n"), "HARNESS_DOCKER_PATH_PREPEND") {
		t.Errorf("a lead's Docker launch carries the shim path prepend: %v", env)
	}
	env := CheckoutGuardEnv(workerSpec(worktree, "worker"), []string{"A=1"}, false, "")
	if strings.Contains(strings.Join(env, "\n"), "HARNESS_DOCKER_PATH_PREPEND") {
		t.Errorf("a native launch carries the shim path prepend: %v", env)
	}
	_ = main
}

// The lead's fast-forward in the main checkout stays allowed: a lead gets no
// guard environment at all, so no shim stands on its PATH.
func TestGitShimKeepsTheLeadFFPath(t *testing.T) {
	main, worktree := filesFixture(t)
	if env := CheckoutGuardEnv(workerSpec(worktree, "lead"), os.Environ(), false, ""); strings.Join(env, "\n") != strings.Join(os.Environ(), "\n") {
		t.Fatalf("a lead's environment was changed: %v", env)
	}
	if out, ok := gitIn(t, worktree, nil, "commit", "-q", "--allow-empty", "-m", "ahead"); !ok {
		t.Fatalf("worktree commit: %s", out)
	}
	if out, ok := gitIn(t, main, nil, "merge", "--ff-only", "task"); !ok {
		t.Fatalf("the lead's fast-forward in the main checkout was refused: %s", out)
	}
}

// shimDirect runs the shim file itself, with no shell in between, the way
// Go's exec, Node's execFileSync and `go build` start git: a script without a
// shebang fails there with ENOEXEC.
func shimDirect(t *testing.T, dir string, env []string, args ...string) (string, error) {
	t.Helper()
	shim := ""
	for _, item := range env {
		if v, ok := strings.CutPrefix(item, "PATH="); ok {
			shim = filepath.Join(strings.Split(v, string(os.PathListSeparator))[0], "git")
		}
	}
	cmd := exec.Command(shim, args...)
	cmd.Dir = dir
	cmd.Env = append(env, "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// The shim runs without a shell around it, and the global options it parsed
// reach the git it execs: `--version`, `-c name=value`, `--git-dir` with
// `--work-tree`, and a chain of `-C` all behave as they do with no shim.
func TestGitShimRunsDirectlyAndKeepsGlobalOptions(t *testing.T) {
	main, worktree := filesFixture(t)
	env := shimmedEnv(t, worktree, "worker")
	if out, err := shimDirect(t, worktree, env, "--version"); err != nil || !strings.HasPrefix(out, "git version") {
		t.Fatalf("git --version through the shim: %v: %s", err, out)
	}
	if out, err := shimDirect(t, worktree, env, "-c", "user.name=Zed", "-c", "user.email=z@z", "config", "--get-regexp", `^user\.(name|email)$`); err != nil || !strings.Contains(out, "user.name Zed") || !strings.Contains(out, "user.email z@z") {
		t.Fatalf("git -c user.* through the shim: %v: %s", err, out)
	}
	if out, err := shimDirect(t, worktree, env, "-c", "core.abbrev=12", "log", "-1", "--format=%an %h"); err != nil || !strings.HasPrefix(out, "t ") || len(strings.TrimSpace(out)) != len("t ")+12 {
		t.Fatalf("-c core.abbrev did not reach git: %v: %q", err, out)
	}
	gitDir := filepath.Join(main, ".git")
	if out, err := shimDirect(t, os.TempDir(), env, "--git-dir", gitDir, "--work-tree", main, "rev-parse", "--is-inside-work-tree"); err != nil && !strings.Contains(out, "aimebu: refused") {
		t.Fatalf("--git-dir/--work-tree through the shim: %v: %s", err, out)
	}
	if out, err := shimDirect(t, main, env, "-C", ".aimebu", "-C", "wt", "rev-parse", "--show-toplevel"); err != nil || strings.TrimSpace(out) != worktree {
		t.Fatalf("a chain of -C through the shim: %v: %q (want %s)", err, out, worktree)
	}
}

// The shim takes the agent's own checkout from the copy written into it, not from AIMEBU_GUARD_CHECKOUT in the environment: an agent that
// sets the variable to the main checkout gets its checkout refused before git runs, and the main checkout stays exactly what it was.
func TestGitShimIgnoresTheCheckoutVariableAnAgentSets(t *testing.T) {
	main, worktree := filesFixture(t)
	env := append(shimmedEnv(t, worktree, "worker"), checkoutGuardEnvName+"="+main)
	before := checkoutState(t, main)
	out, ok := shGit(t, main, env, "git checkout -q HEAD~1")
	if ok || !strings.Contains(out, "main checkout that is not yours") {
		t.Fatalf("git checkout in main with the variable set to main: ok=%t out=%q", ok, out)
	}
	if after := checkoutState(t, main); after != before {
		t.Fatalf("the main checkout changed through a shim the agent re-pointed:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

// commonConfigHas reads a key from the fixture's common config with the real
// git (no shim), reporting the value and whether the key is set.
func commonConfigHas(t *testing.T, main, key string) (string, bool) {
	t.Helper()
	out, ok := gitIn(t, main, nil, "config", "--file", filepath.Join(main, ".git", "config"), "--get", key)
	return strings.TrimSpace(out), ok
}

// shimPathOf finds the shim file the environment's PATH names first.
func shimPathOf(env []string) string {
	for _, item := range env {
		if v, ok := strings.CutPrefix(item, "PATH="); ok {
			return filepath.Join(strings.Split(v, string(os.PathListSeparator))[0], "git")
		}
	}
	return ""
}

// A config write whose target is the protected repository's common config is refused before git runs — the default set form, --add,
// --replace-all, --unset, --edit and a --file naming the common config itself, from the agent's own worktree, from the main checkout and
// from a scratch directory with no .git of its own under the worktree (git config there walks up to the worktree's common config, the route
// that once set core.bare in it), and with an inherited GIT_DIR pointing at the main repo. Reads stay allowed, and so do the writes that do
// not land in the common config: --global (the temporary HOME), --worktree and a --file outside the repository. A git init in the scratch
// directory creates a repository of its own, and a config write inside the new repo is the agent's own business.
func TestGitShimRefusesConfigWritesToTheCommonConfig(t *testing.T) {
	main, worktree := filesFixture(t)
	env := shimmedEnv(t, worktree, "worker")
	scratch := filepath.Join(worktree, ".aimebu", "cfg-scratch")
	if err := os.MkdirAll(scratch, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, dir, line string }{
		{"default set form", worktree, "git config guardtest.key value"},
		{"--add", worktree, "git config --add guardtest.key value"},
		{"--replace-all", worktree, "git config --replace-all guardtest.key value"},
		{"--unset", worktree, "git config --unset guardtest.key"},
		{"--unset-all", worktree, "git config --unset-all guardtest.key"},
		{"--edit", worktree, "GIT_EDITOR=true git config --edit"},
		{"--local", worktree, "git config --local guardtest.key value"},
		{"--file at the common config", worktree, "git config --file " + main + "/.git/config guardtest.key value"},
		{"from a scratch dir under the worktree", scratch, "git config guardtest.key value"},
		{"inherited GIT_DIR", worktree, "GIT_DIR=" + main + "/.git git config guardtest.key value"},
	} {
		out, ok := shGit(t, tc.dir, env, tc.line)
		if ok || !strings.Contains(out, "aimebu: refused") || !strings.Contains(out, "common config") {
			t.Fatalf("%s was not refused: ok=%t out=%q", tc.name, ok, out)
		}
		if v, has := commonConfigHas(t, main, "guardtest.key"); has {
			t.Fatalf("%s wrote the common config: %q", tc.name, v)
		}
	}
	// The dispatcher works in the main checkout itself; its config writes aim at the same common config.
	denv := shimmedEnv(t, main, "dispatcher")
	if out, ok := shGit(t, main, denv, "git config guardtest.key value"); ok || !strings.Contains(out, "common config") {
		t.Fatalf("a config write from the main checkout: ok=%t out=%q", ok, out)
	}
	if _, has := commonConfigHas(t, main, "guardtest.key"); has {
		t.Fatal("the main checkout's config write landed")
	}
	for _, tc := range []struct{ name, dir, line string }{
		{"read --get", worktree, "git config --get user.name"},
		{"read --list", worktree, "git config --list"},
		{"read -l", worktree, "git config -l"},
		{"read --file at the common config", worktree, "git config --file " + main + "/.git/config --get user.email"},
	} {
		// ok alone decides: a refusal exits nonzero, and the --list output legitimately carries the guard hook's own text, refusal
		// strings included, so the output must not be searched for them.
		if out, ok := shGit(t, tc.dir, env, tc.line); !ok {
			t.Fatalf("%s was refused: %s", tc.name, out)
		}
	}
	if out, ok := shGit(t, worktree, env, "git config --global guardtest.key globalvalue"); !ok {
		t.Fatalf("a --global write was refused: %s", out)
	}
	if v, _ := gitIn(t, worktree, nil, "config", "--global", "--get", "guardtest.key"); strings.TrimSpace(v) != "globalvalue" {
		t.Fatalf("the --global write did not land in the global config: %q", v)
	}
	if _, has := commonConfigHas(t, main, "guardtest.key"); has {
		t.Fatal("the --global write reached the common config")
	}
	other := filepath.Join(worktree, ".aimebu", "other.cfg")
	if out, ok := shGit(t, worktree, env, "git config --file "+other+" guardtest.key filevalue"); !ok {
		t.Fatalf("a --file write outside the repository was refused: %s", out)
	}
	if v, _ := gitIn(t, worktree, nil, "config", "--file", other, "--get", "guardtest.key"); strings.TrimSpace(v) != "filevalue" {
		t.Fatalf("the --file write did not land: %q", v)
	}
	if _, has := commonConfigHas(t, main, "guardtest.key"); has {
		t.Fatal("the --file write reached the common config")
	}
	// --worktree writes the per-worktree config once the extension is on, and the common config stays untouched.
	if out, ok := gitIn(t, main, nil, "config", "extensions.worktreeConfig", "true"); !ok {
		t.Fatalf("extension setup: %s", out)
	}
	if out, ok := shGit(t, worktree, env, "git config --worktree guardtest.key worktreevalue"); !ok {
		t.Fatalf("a --worktree write was refused: %s", out)
	}
	if v, _ := gitIn(t, worktree, nil, "config", "--worktree", "--get", "guardtest.key"); strings.TrimSpace(v) != "worktreevalue" {
		t.Fatalf("the --worktree write did not land: %q", v)
	}
	if _, has := commonConfigHas(t, main, "guardtest.key"); has {
		t.Fatal("the --worktree write reached the common config")
	}
	// A git init in the scratch directory gives it a repository of its own; from then on its config writes are its own.
	if out, ok := shGit(t, scratch, env, "git init -q && git config guardtest.key scratchvalue"); !ok {
		t.Fatalf("git init and a config write in the scratch repository were refused: %s", out)
	}
	if v, _ := gitIn(t, scratch, nil, "config", "--get", "guardtest.key"); strings.TrimSpace(v) != "scratchvalue" {
		t.Fatalf("the scratch repository did not take the write: %q", v)
	}
	if _, has := commonConfigHas(t, main, "guardtest.key"); has {
		t.Fatal("the scratch repository's write reached the common config")
	}
}

// A write of core.bare or core.worktree is refused on every route into the protected repository's config files — the default form,
// --add, --worktree and a --file inside the git dir — while the same write against an unrelated key or an outside file goes through where
// the route itself is allowed, and the main checkout's config keeps answering.
func TestGitShimRefusesCoreBareAndCoreWorktreeWrites(t *testing.T) {
	main, worktree := filesFixture(t)
	env := shimmedEnv(t, worktree, "worker")
	if out, ok := gitIn(t, main, nil, "config", "extensions.worktreeConfig", "true"); !ok {
		t.Fatalf("extension setup: %s", out)
	}
	for _, tc := range []struct{ name, line string }{
		{"default", "git config core.bare true"},
		{"--add", "git config --add core.bare true"},
		{"value form", "git config core.bare=false"},
		{"uppercase key", "git config CORE.BARE true"},
		{"core.worktree", "git config core.worktree /somewhere/else"},
		{"--worktree route", "git config --worktree core.bare true"},
		{"--file inside the git dir", "git config --file " + main + "/.git/config core.bare true"},
		{"--file at the worktree config", "git config --file " + main + "/.git/worktrees/wt/config.worktree core.bare true"},
		{"unset", "git config --unset core.bare"},
	} {
		out, ok := shGit(t, worktree, env, tc.line)
		if ok || !strings.Contains(out, "aimebu: refused") {
			t.Fatalf("%s was not refused: ok=%t out=%q", tc.name, ok, out)
		}
	}
	// git init writes bare=false into the config, so "not landed" is checked against the true value, and the worktree key is checked for
	// existence outright.
	if v, has := commonConfigHas(t, main, "core.bare"); has && strings.EqualFold(v, "true") {
		t.Fatalf("core.bare landed in the common config: %q", v)
	}
	if _, has := commonConfigHas(t, main, "core.worktree"); has {
		t.Fatal("core.worktree landed in the common config")
	}
	// A core.bare write to a file outside the repository goes through: the route is --file, the target is not the protected repo's config.
	outside := filepath.Join(worktree, ".aimebu", "outside.cfg")
	if out, ok := shGit(t, worktree, env, "git config --file "+outside+" core.bare true"); !ok {
		t.Fatalf("a core.bare write outside the repository was refused: %s", out)
	}
	if v, _ := gitIn(t, worktree, nil, "config", "--file", outside, "--get", "core.bare"); strings.TrimSpace(v) != "true" {
		t.Fatalf("the outside core.bare write did not land: %q", v)
	}
	if v, has := commonConfigHas(t, main, "core.bare"); has && strings.EqualFold(v, "true") {
		t.Fatalf("the outside write reached the common config: %q", v)
	}
}

// git init and git clone are refused when the git directory they would use resolves into the protected repository's git dir — a --bare
// target that is the git dir or the main checkout itself, a re-init of the main checkout or of a worktree of it, an explicit GIT_DIR or
// --separate-git-dir inside it, a clone into a directory inside it — while a plain init in a scratch directory under the worktree and a
// clone next to it create repositories of their own, and the main checkout's config and HEAD survive every refusal.
func TestGitShimRefusesInitAndCloneIntoTheProtectedGitDir(t *testing.T) {
	main, worktree := filesFixture(t)
	env := shimmedEnv(t, worktree, "worker")
	headBefore := ""
	if out, _ := gitIn(t, main, nil, "rev-parse", "HEAD"); true {
		headBefore = strings.TrimSpace(out)
	}
	for _, tc := range []struct{ name, dir, line string }{
		{"init --bare the git dir", worktree, "git init -q --bare " + main + "/.git"},
		{"init the git dir", worktree, "git init -q " + main + "/.git"},
		{"init --bare the main checkout", worktree, "git init -q --bare " + main},
		{"init in the main checkout", main, "git init -q"},
		{"init in the worktree", worktree, "git init -q"},
		{"init . in the worktree", worktree, "git init -q ."},
		{"init with GIT_DIR at the git dir", worktree, "GIT_DIR=" + main + "/.git git init -q " + worktree + "/.aimebu/innocent"},
		{"init with --git-dir at the git dir", worktree, "git --git-dir=" + main + "/.git init -q " + worktree + "/.aimebu/innocent"},
		{"init --separate-git-dir inside", worktree, "git init -q --separate-git-dir=" + main + "/.git/separated " + worktree + "/.aimebu/innocent"},
		{"clone into the git dir", worktree, "git clone -q " + main + " " + main + "/.git/embedded"},
	} {
		out, ok := shGit(t, tc.dir, env, tc.line)
		if ok || !strings.Contains(out, "aimebu: refused") || !strings.Contains(out, "git directory inside the protected repository") {
			t.Fatalf("%s was not refused: ok=%t out=%q", tc.name, ok, out)
		}
	}
	if v, has := commonConfigHas(t, main, "core.bare"); has && strings.EqualFold(v, "true") {
		t.Fatalf("an init or clone set core.bare: %q", v)
	}
	if out, _ := gitIn(t, main, nil, "rev-parse", "HEAD"); strings.TrimSpace(out) != headBefore || out == "" {
		t.Fatalf("the main checkout's HEAD moved: %q (was %s)", strings.TrimSpace(out), headBefore)
	}
	if _, err := os.Stat(filepath.Join(main, ".git", "separated")); err == nil {
		t.Fatal("a --separate-git-dir inside the git dir was created")
	}
	if _, err := os.Stat(filepath.Join(main, ".git", "embedded")); err == nil {
		t.Fatal("a clone inside the git dir was created")
	}
	// A scratch repository of the agent's own, under the worktree and beside the fixture, is the agent's own business.
	scratch := filepath.Join(worktree, ".aimebu", "init-scratch")
	if out, ok := shGit(t, worktree, env, "git init -q "+scratch+" && git -C "+scratch+" config guardtest.key v"); !ok {
		t.Fatalf("git init in a scratch directory under the worktree was refused: %s", out)
	}
	clone := filepath.Join(worktree, ".aimebu", "clone-scratch")
	out, ok := shGit(t, worktree, env, "git clone -q "+main+" "+clone)
	if !ok {
		if strings.Contains(out, "aimebu: refused") {
			t.Fatalf("a clone next to the worktree was refused: %s", out)
		}
		if !strings.Contains(out, "is not a git command. See 'git --help'.") && !strings.Contains(out, "fatal: Could not read from remote repository.") {
			t.Fatalf("a clone next to the worktree failed for an unknown reason: %s", out)
		}
		// A local clone's transport is broken on some git builds (its upload-pack child misparses command-line config, checkoutguard_test.go
		// carries the same caveat), which fails the clone without aimebu. The shim's decision is what this test holds: git itself started
		// the clone, so the gate let it through, and the fresh destination repository is exercised by the init case above.
		t.Logf("the local clone transport failed without aimebu: %s", out)
	} else if out, _ := gitIn(t, clone, nil, "rev-parse", "HEAD"); strings.TrimSpace(out) == "" {
		t.Fatal("the clone has no HEAD")
	}
	if v, has := commonConfigHas(t, main, "core.bare"); has && strings.EqualFold(v, "true") {
		t.Fatalf("the scratch work set core.bare: %q", v)
	}
}

// The defensive half: with core.bare=true in the common config the main checkout has no working tree as far as git is concerned, the
// working-tree probes the rest of the guard builds on fail there, and the shim refuses every command with a message that names the state —
// from the main checkout and from the agent's own worktree — while the read of that one key stays possible, so the broken state stays
// visible and the person can be told exactly what to fix. Once the key is unset the fixture answers normally again.
func TestGitShimDefendsAgainstCoreBare(t *testing.T) {
	main, worktree := filesFixture(t)
	env := shimmedEnv(t, worktree, "worker")
	if out, ok := gitIn(t, main, nil, "config", "core.bare", "true"); !ok {
		t.Fatalf("poison setup: %s", out)
	}
	for _, tc := range []struct{ name, dir, line string }{
		{"status in the worktree", worktree, "git status --porcelain"},
		{"log in the worktree", worktree, "git log --oneline"},
		{"rev-parse in the worktree", worktree, "git rev-parse HEAD"},
		{"checkout in the main checkout", main, "git checkout -q HEAD~1"},
		{"status in the main checkout", main, "git status --porcelain"},
		{"another config read", worktree, "git config --get user.name"},
		{"config list", worktree, "git config --list"},
		{"a config write", worktree, "git config guardtest.key value"},
		{"worktree add from the main checkout", main, "git worktree add --detach " + worktree + "/.aimebu/defwt HEAD"},
	} {
		out, ok := shGit(t, tc.dir, env, tc.line)
		if ok || !strings.Contains(out, "core.bare is set") || !strings.Contains(out, "tell the person in your home room") {
			t.Fatalf("%s was not refused by the defensive gate: ok=%t out=%q", tc.name, ok, out)
		}
	}
	// The read of that one key stays possible, from the worktree and from the main checkout.
	for _, tc := range []struct{ name, dir, line, want string }{
		{"read from the worktree", worktree, "git config --get core.bare", "true"},
		{"read --get-all from the worktree", worktree, "git config --get-all core.bare", "true"},
		{"read from the main checkout", main, "git config --get core.bare", "true"},
	} {
		out, ok := shGit(t, tc.dir, env, tc.line)
		if !ok || strings.TrimSpace(out) != tc.want {
			t.Fatalf("%s did not answer: ok=%t out=%q", tc.name, ok, out)
		}
	}
	// The refusal never touched the repository: with the key unset the fixture answers as before.
	if out, ok := gitIn(t, main, nil, "config", "--unset", "core.bare"); !ok {
		t.Fatalf("unpoison setup: %s", out)
	}
	if out, ok := shGit(t, worktree, env, "git status --porcelain"); !ok {
		t.Fatalf("the worktree did not answer after the fix: %s", out)
	}
}

// The review round's holes, each reproduced by a reviewer against the previous pin fb17f3b1 and closed here: the common-dir probes
// follow the git dir the command names and refuse one that does not answer instead of passing through (B1), every path a gate compares
// is canonicalised so a .. segment or a symlink cannot steer it (B2), the git 2.98 config subcommand forms are classified (B3), the
// environment can no longer point the allowed --global/--system scopes at the protected config (B4), an unknown value-taking option
// cannot mislabel the key past the core.* scan (B5), and a truncated option is refused instead of looping forever (B6); the allow cases
// pin the false refusals the old parser drew (--git-dir at an unrelated repository, the config get read, git clone --branch, git init
// --object-format). Each numbered case was not refused (or was falsely refused, or hung) on fb17f3b1; on the parent 63a5adcc2, which
// has none of the gates, the refusal cases fail a fortiori. The inherited-GIT_DIR refusal and the GIT_CONFIG_GLOBAL-elsewhere allow are
// regression guards the old shim already satisfied.
func TestGitShimReviewRoundHoles(t *testing.T) {
	main, worktree := filesFixture(t)
	env := shimmedEnv(t, worktree, "worker")
	outside := filepath.Join(filepath.Dir(main), "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(filepath.Dir(main), "other")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, ok := gitIn(t, other, nil, "init", "-q"); !ok {
		t.Fatalf("the unrelated fixture repository: %s", out)
	}
	gitlink := filepath.Join(filepath.Dir(main), "gitlink")
	if err := os.Symlink(filepath.Join(main, ".git"), gitlink); err != nil {
		t.Fatal(err)
	}
	globalcfg := filepath.Join(worktree, ".aimebu", "review-global.cfg")
	if err := os.WriteFile(globalcfg, []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, dir, line string }{
		// B1: the probes follow the git dir the command names, and a named git dir that does not answer is refused.
		{"B1 --git-dir at the git dir from a repository-less directory", outside, "git --git-dir=" + main + "/.git config core.bare true"},
		{"B1 --git-dir= at the git dir from a repository-less directory", outside, "git --git-dir=" + main + "/.git config guardtest.bypass yes"},
		{"B1 init through a git dir that does not answer", outside, "git --git-dir=" + main + "/.git/embedded init --bare"},
		// B2: every path is canonicalised before it is compared with the git dir.
		{"B2 init --bare through a .. segment", worktree, "git init -q --bare " + main + "/.aimebu/../.git/via-dotdot"},
		{"B2 init --bare through a symlink to the git dir", worktree, "git init -q --bare " + gitlink + "/via-link"},
		{"B2 --file through a .. segment", worktree, "git config --file " + main + "/.aimebu/../.git/sub.cfg core.bare true"},
		{"B2 --separate-git-dir through a symlink to the git dir", worktree, "git init -q --separate-git-dir " + gitlink + "/sep " + outside + "/septgt"},
		{"B2 inherited GIT_DIR through a .. segment", outside, "GIT_DIR=" + main + "/.aimebu/../.git/gdsub git init -q " + outside + "/newrepo"},
		// B3: the git 2.98 config subcommand forms are classified.
		{"B3 config set --worktree core.bare", worktree, "git config set --worktree core.bare true"},
		{"B3 config set --file inside the git dir", worktree, "git config set --file " + main + "/.git/worktrees/wt/config.worktree core.bare true"},
		{"B3 config unset --worktree core.bare", worktree, "git config unset --worktree core.bare"},
		// B4: the environment can point the allowed scopes at the protected config.
		{"B4 GIT_CONFIG_GLOBAL at the common config", worktree, "GIT_CONFIG_GLOBAL=" + main + "/.git/config git config --global core.bare true"},
		{"B4 GIT_CONFIG_SYSTEM at the common config", worktree, "GIT_CONFIG_SYSTEM=" + main + "/.git/config git config --system guardtest.syscfg yes"},
		// B5: an unknown value-taking option cannot mislabel the key.
		{"B5 --type before the key on the --worktree route", worktree, "git config --worktree --type bool core.bare true"},
	} {
		out, ok := shGit(t, tc.dir, env, tc.line)
		if ok || !strings.Contains(out, "aimebu: refused") {
			t.Fatalf("%s was not refused: ok=%t out=%q", tc.name, ok, out)
		}
	}
	// The refusals left nothing behind in the protected git dir.
	for _, name := range []string{"via-dotdot", "via-link", "sub.cfg", "sep", "gdsub", "embedded"} {
		if _, err := os.Stat(filepath.Join(main, ".git", name)); err == nil {
			t.Fatalf("%s was created inside the protected git dir", name)
		}
	}
	if v, has := commonConfigHas(t, main, "core.bare"); has && strings.EqualFold(v, "true") {
		t.Fatalf("a refused write set core.bare: %q", v)
	}
	if v, has := commonConfigHas(t, main, "guardtest.bypass"); has {
		t.Fatalf("a refused --git-dir write landed in the common config: %q", v)
	}
	if _, has := commonConfigHas(t, main, "guardtest.syscfg"); has {
		t.Fatal("the refused GIT_CONFIG_SYSTEM write landed in the common config")
	}
	// The forms that must keep working: an unrelated --git-dir, the read subcommands of the new syntax, a --global write whose
	// environment target is outside the git dir, and the value-taking init options. The newer config subcommand syntax and
	// init --object-format depend on the host git's version, so those assert only the shim's decision, not git's own answer.
	for _, tc := range []struct {
		name, dir, line string
		requireOK       bool
	}{
		{"L2 --git-dir at an unrelated repository", worktree, "git --git-dir=" + other + "/.git config guardtest.other yes", true},
		{"B3 config get reads", worktree, "git config get user.name", false},
		{"B3 config list reads", worktree, "git config list", false},
		{"B4 GIT_CONFIG_GLOBAL outside the git dir", worktree, "GIT_CONFIG_GLOBAL=" + globalcfg + " git config --global guardtest.globalreview yes", true},
		{"L1 init --object-format", worktree, "git init -q --object-format sha1 " + worktree + "/.aimebu/review-init", false},
	} {
		out, ok := shGit(t, tc.dir, env, tc.line)
		// A successful config list prints the guard hook's own command text, which carries "aimebu: refused";
		// only a non-zero exit with that phrase is the shim refusing the command.
		if !ok && strings.Contains(out, "aimebu: refused") {
			t.Fatalf("%s was refused: %s", tc.name, out)
		}
		if tc.requireOK && !ok {
			t.Fatalf("%s failed: %s", tc.name, out)
		}
	}
	// L1: git clone --branch master — the --branch value is consumed, so the clone is not refused; the local-clone transport may still
	// fail on its own (the same caveat the init/clone test carries), and only the shim's decision is asserted.
	clone := filepath.Join(worktree, ".aimebu", "review-clone")
	out, ok := shGit(t, worktree, env, "git clone -q --branch master "+main+" "+clone)
	if !ok {
		if strings.Contains(out, "aimebu: refused") {
			t.Fatalf("git clone --branch master was refused: %s", out)
		}
		if !strings.Contains(out, "is not a git command. See 'git --help'.") && !strings.Contains(out, "fatal: Could not read from remote repository.") {
			t.Fatalf("git clone --branch master failed for an unknown reason: %s", out)
		}
		t.Logf("the local clone transport failed without aimebu: %s", out)
	}
	// B6: a truncated option is refused, not an endless shift loop.
	shim := shimPathOf(env)
	if shim == "" {
		t.Fatal("the environment carries no shim on PATH")
	}
	for _, args := range [][]string{{"config", "--blob"}, {"config", "--default"}, {"config", "--file"}, {"-c"}, {"--git-dir"}} {
		out, err, timedOut := runShimBounded(t, worktree, shim, args, env, 10*time.Second)
		if timedOut {
			t.Fatalf("git %v hung past the deadline: the parser never advanced (out=%q)", args, out)
		}
		if err == nil || !strings.Contains(out, "cannot be classified") {
			t.Fatalf("git %v was not refused as unclassifiable: err=%v out=%q", args, err, out)
		}
	}
}

// The second review round's holes, each reproduced by the reviewer against the previous pin 66af830e and closed here: a shell alias whose
// body starts with ! ran before the alias rejection in the own-worktree, reviewer and repository-less branches, and the git it ran inside
// was real git past the shim (B7), git 2.98's separate-form global option --attr-source left its value as the subcommand and skipped every
// gate (B8, closed structurally: an unknown global option is refused, not shifted as valueless), a symlink in the final path component of
// a config target was not followed (B9), and an init destination whose .. segment sits behind a part that does not exist yet resolved to
// the wrong place (sorrel's first-use residual, closed in canon so every gate refuses it, not only init). L1's remaining value-taking
// init/clone options (--ref-storage-format, --object-storage-format, --revision) are consumed, so they no longer draw the false
// would-put-a-git-dir-inside refusal. Red cases fail on 66af830e's shim; the main-checkout alias case and the allow cases are regression
// guards the old shim already satisfied.
func TestGitShimSecondReviewHoles(t *testing.T) {
	main, worktree := filesFixture(t)
	env := shimmedEnv(t, worktree, "worker")
	renv := shimmedEnv(t, worktree, "reviewer")
	mainenv := shimmedEnv(t, main, "worker")
	outside := filepath.Join(filepath.Dir(main), "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	linkcfg := filepath.Join(outside, "linkcfg")
	if err := os.Symlink(filepath.Join(main, ".git", "config"), linkcfg); err != nil {
		t.Fatal(err)
	}
	// The shell alias that lives in the repository's config file rather than on the command line.
	if out, ok := gitIn(t, worktree, nil, "config", "alias.evil", "!git config guardtest.revcfg yes"); !ok {
		t.Fatalf("the repository-config alias fixture: %s", out)
	}
	for _, tc := range []struct {
		name, dir string
		env       []string
		line      string
	}{
		// B7: the ! alias is refused before any pass-through, in every branch.
		{"B7 -c shell alias from the worktree", worktree, env, "git -c alias.bad='!git config core.bare true' bad"},
		{"B7 -c shell alias under the reviewer mark", worktree, renv, "git -c alias.bad='!git config guardtest.rev yes' bad"},
		{"B7 -c shell alias from a repository-less directory", outside, env, "git -c alias.bad='!git config --file " + main + "/.git/config core.bare true' bad"},
		{"B7 shell alias from the repository config", worktree, env, "git evil"},
		{"B7 shell alias in the main checkout", main, mainenv, "git -c alias.bad='!git config guardtest.m yes' bad"},
		// B8: an unknown global option fails closed, and the separate form of a value-taking one is consumed.
		{"B8 unknown global option", worktree, env, "git --totally-unknown-option config --get user.name"},
		{"B8 --attr-source config write from the worktree", worktree, env, "git --attr-source HEAD config guardtest.attrsrc yes"},
		{"B8 --attr-source --file write from a repository-less directory", outside, env, "git --attr-source HEAD config --file " + main + "/.git/config core.bare true"},
		{"B8 --attr-source init inside the git dir", outside, env, "git --attr-source HEAD init -q --bare " + main + "/.git/attrsrc2"},
		// B9: a final symlink to a file is followed.
		{"B9 --file through a file symlink", worktree, env, "git config --file " + linkcfg + " guardtest.symlink yes"},
		{"B9 --file core.bare through a file symlink", worktree, env, "git config --file " + linkcfg + " core.bare true"},
		{"B9 GIT_CONFIG_GLOBAL through a file symlink", worktree, env, "GIT_CONFIG_GLOBAL=" + linkcfg + " git config --global guardtest.symglob yes"},
		{"B9 GIT_CONFIG_SYSTEM through a file symlink", worktree, env, "GIT_CONFIG_SYSTEM=" + linkcfg + " git config --system guardtest.symsys yes"},
		// The first-use .. path: the .. sits behind no-such, which git would create before collapsing it.
		{"first-use .. init target", worktree, env, "git init -q " + main + "/no-such/../.git/firstuse"},
	} {
		out, ok := shGit(t, tc.dir, tc.env, tc.line)
		if ok || !strings.Contains(out, "aimebu: refused") {
			t.Fatalf("%s was not refused: ok=%t out=%q", tc.name, ok, out)
		}
	}
	// Nothing a refusal aimed at the protected repository landed there.
	for _, name := range []string{"attrsrc2", "firstuse", "no-such"} {
		if _, err := os.Stat(filepath.Join(main, name)); err == nil {
			t.Fatalf("%s was created inside the protected repository", name)
		}
		if _, err := os.Stat(filepath.Join(main, ".git", name)); err == nil {
			t.Fatalf("%s was created inside the protected git dir", name)
		}
	}
	if v, has := commonConfigHas(t, main, "core.bare"); has && strings.EqualFold(v, "true") {
		t.Fatalf("a refused write set core.bare: %q", v)
	}
	for _, key := range []string{"guardtest.revcfg", "guardtest.rev", "guardtest.m", "guardtest.attrsrc", "guardtest.symlink", "guardtest.symglob", "guardtest.symsys"} {
		if v, has := commonConfigHas(t, main, key); has {
			t.Fatalf("a refused write landed in the common config: %s=%q", key, v)
		}
	}
	// The version and help forms past the valueless allow-list keep working.
	for _, tc := range []struct{ name, dir, line string }{
		{"B8 --version", worktree, "git --version"},
		{"B8 --help", worktree, "PAGER=cat GIT_PAGER=cat git --help"},
		{"B8 help", worktree, "PAGER=cat GIT_PAGER=cat git help"},
	} {
		if out, ok := shGit(t, tc.dir, env, tc.line); !ok {
			t.Fatalf("%s was refused: %s", tc.name, out)
		}
	}
	// The shim consumes the remaining value-taking init/clone options; a host git that does not know a spelling fails on its own
	// ("unknown option"), which is git's answer, not the shim's refusal, so only the shim's decision is asserted. The local-clone
	// transport of --revision may fail on its own too, for the same reason.
	for _, tc := range []struct{ name, dir, line string }{
		{"L1 init --ref-storage-format", worktree, "git init -q --ref-storage-format reftable " + outside + "/rsf"},
		{"L1 init --object-storage-format", worktree, "git init -q --object-storage-format filesystem " + outside + "/osf"},
		{"L1 clone --revision", worktree, "git clone -q --revision HEAD " + main + " " + filepath.Join(worktree, ".aimebu", "second-review-clone")},
	} {
		if out, ok := shGit(t, tc.dir, env, tc.line); strings.Contains(out, "aimebu: refused") {
			t.Fatalf("%s was refused (ok=%t): %s", tc.name, ok, out)
		}
	}
}

// The third review round's holes, each reproduced by the reviewer against the previous pin d5fcdef6 and closed here: a non-shell alias's
// own arguments never reached the config/init/clone gates, because the gates parse the argv the caller typed — whose first word is the
// alias name, not the alias body (B10, closed by refusing any alias that resolves, through chains, to config, init or clone: the gates
// classify those subcommands by the arguments the caller typed, and the ones an alias hides are arguments the gates never saw), and the
// alias probe and the working-tree probes ignored a git dir the command names, so a repository-config alias set in the protected repo ran
// with real git from a directory with no repository of its own through --git-dir (B11, closed by carrying that git dir into the alias
// probe and the working-tree probes). The allow cases pin the false refusals closing the residual drew before: the = forms of
// --work-tree/--namespace/--super-prefix are consumed like their separate forms, a benign alias still runs, and a config read through a
// named git dir from a repository-less directory is still allowed.
func TestGitShimThirdReviewHoles(t *testing.T) {
	main, worktree := filesFixture(t)
	env := shimmedEnv(t, worktree, "worker")
	mainenv := shimmedEnv(t, main, "worker")
	outside := filepath.Join(filepath.Dir(main), "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	// The repository-config aliases the B11 cases need, set in the protected repo's config with the real git, the way an existing
	// repository can carry them.
	for name, value := range map[string]string{"alias.revshell": "!git config guardtest.aliasgit yes", "alias.revbare": "config core.bare true"} {
		if out, ok := gitIn(t, main, nil, "config", name, value); !ok {
			t.Fatalf("the repository-config alias fixture (%s): %s", name, out)
		}
	}
	for _, tc := range []struct {
		name, dir string
		env       []string
		line      string
	}{
		// B10: the resolved alias's arguments never passed the config/init/clone gates.
		{"B10 -c alias config write from the worktree", worktree, env, "git -c alias.cb='config core.bare true' cb"},
		{"B10 -c alias config write from the main checkout", main, mainenv, "git -c alias.cw='config guardtest.malias yes' cw"},
		{"B10 -c alias config --file write from a repository-less directory", outside, env, "git -c alias.cf='config --file " + main + "/.git/config guardtest.aliasfile yes' cf"},
		{"B10 -c alias init inside the git dir", outside, env, "git -c alias.ii='init --bare " + main + "/.git/aliasinit' ii"},
		{"B10 alias chain to config", worktree, env, "git -c alias.a=zz -c alias.zz='config core.bare true' a"},
		{"B10 repository alias to config", worktree, env, "git revbare"},
		// B11: the alias probe now follows the git dir the command names, so the repository-config alias is seen and refused.
		{"B11 --git-dir shell alias from a repository-less directory", outside, env, "git --git-dir=" + main + "/.git revshell"},
		{"B11 --git-dir config alias from a repository-less directory", outside, env, "git --git-dir=" + main + "/.git revbare"},
		{"B11 inherited GIT_DIR shell alias from a repository-less directory", outside, env, "GIT_DIR=" + main + "/.git git revshell"},
	} {
		out, ok := shGit(t, tc.dir, tc.env, tc.line)
		if ok || !strings.Contains(out, "aimebu: refused") {
			t.Fatalf("%s was not refused: ok=%t out=%q", tc.name, ok, out)
		}
	}
	// Nothing a refusal aimed at the protected repository landed there.
	if v, has := commonConfigHas(t, main, "core.bare"); has && strings.EqualFold(v, "true") {
		t.Fatalf("a refused alias write set core.bare: %q", v)
	}
	for _, key := range []string{"guardtest.malias", "guardtest.aliasfile", "guardtest.aliasgit", "guardtest.aliasplain"} {
		if v, has := commonConfigHas(t, main, key); has {
			t.Fatalf("a refused alias write landed in the common config: %s=%q", key, v)
		}
	}
	if _, err := os.Stat(filepath.Join(main, ".git", "aliasinit")); err == nil {
		t.Fatal("the refused alias init was created inside the protected git dir")
	}
	for _, tc := range []struct{ name, dir, line, want string }{
		{"B12 --work-tree= form", worktree, "git --work-tree=. status --porcelain", ""},
		{"B12 --namespace= form", worktree, "git --namespace=ns config --get user.name", "t"},
		{"B11 config read through the named git dir", outside, "git --git-dir=" + main + "/.git config --get core.bare", "false"},
	} {
		if out, ok := shGit(t, tc.dir, env, tc.line); !ok || strings.TrimSpace(out) != tc.want {
			t.Fatalf("%s did not go through: ok=%t out=%q", tc.name, ok, out)
		}
	}
	// --super-prefix= is consumed too; git itself may refuse the option outside a submodule, and only the shim's decision is asserted.
	if out, _ := shGit(t, worktree, env, "git --super-prefix=sp status --porcelain"); strings.Contains(out, "aimebu: refused") {
		t.Fatalf("B12 --super-prefix= was refused: %s", out)
	}
	// A benign command-line alias still runs; the repository's shell alias is refused above, and a non-shell repository alias to a
	// subcommand other than the gated three would run as before.
	if out, ok := shGit(t, worktree, env, "git -c alias.st='status --porcelain' st"); !ok {
		t.Fatalf("a benign command-line alias was refused: %s", out)
	}
}

// The final round's fixes, each reproduced by a reviewer or the dispatcher against the previous pin 1b763b95 and closed here: the alias
// loops capped at five hops and then passed the original argv through, so a six-hop chain was expanded by the caller's git past the shim
// (the cap now fails closed — a chain still unresolved at the cap is refused in both loops, the pre-classification one and the
// main-checkout branch's), and the named git dir reached the probes unquoted, so a path with a space split and the repository alias was
// missed (the git dir is sq-quoted into the alias probe and double-quoted at the direct probe sites, and a named git dir whose probes
// cannot answer is refused). The 5-hop chain stays refused (it resolves within the cap) and a benign 2-hop alias still runs.
func TestGitShimFourthReviewHoles(t *testing.T) {
	main, worktree := filesFixture(t)
	env := shimmedEnv(t, worktree, "worker")
	mainenv := shimmedEnv(t, main, "worker")
	outside := filepath.Join(filepath.Dir(main), "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	// A symlink to the common git dir whose path carries a space, for the unquoted-git-dir case.
	spacedir := filepath.Join(filepath.Dir(main), "space dir")
	if err := os.MkdirAll(spacedir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(main, ".git"), filepath.Join(spacedir, ".git")); err != nil {
		t.Fatal(err)
	}
	if out, ok := gitIn(t, main, nil, "config", "alias.revbar", "config core.bare true"); !ok {
		t.Fatalf("the repository-config alias fixture: %s", out)
	}
	for _, tc := range []struct {
		name, dir string
		env       []string
		line      string
	}{
		// The depth cap failed open: a 6-hop chain left the resolved command unclassified and real git expanded the rest.
		{"6-hop chain to config from the worktree", worktree, env, "git -c alias.a1=a2 -c alias.a2=a3 -c alias.a3=a4 -c alias.a4=a5 -c alias.a5=a6 -c alias.a6='config core.bare true' a1"},
		{"6-hop chain to checkout in the main checkout", main, mainenv, "git -c alias.m1=m2 -c alias.m2=m3 -c alias.m3=m4 -c alias.m4=m5 -c alias.m5=m6 -c alias.m6='checkout -b mc6test' m1"},
		// The named git dir split at the space in the probe, so the repository alias was missed.
		{"--git-dir with a space, repository alias", outside, env, "git --git-dir='" + spacedir + "/.git' revbar"},
	} {
		out, ok := shGit(t, tc.dir, tc.env, tc.line)
		if ok || !strings.Contains(out, "aimebu: refused") {
			t.Fatalf("%s was not refused: ok=%t out=%q", tc.name, ok, out)
		}
	}
	if v, has := commonConfigHas(t, main, "core.bare"); has && strings.EqualFold(v, "true") {
		t.Fatalf("a refused chain write set core.bare: %q", v)
	}
	if out, _ := gitIn(t, main, nil, "branch", "--list", "mc6test"); strings.Contains(out, "mc6test") {
		t.Fatal("the refused chain created the branch in the main checkout")
	}
	// The boundary: a 5-hop chain still resolves inside the cap and is refused as the config alias it is, and a benign 2-hop alias still
	// runs.
	if out, ok := shGit(t, worktree, env, "git -c alias.b1=b2 -c alias.b2=b3 -c alias.b3=b4 -c alias.b4=b5 -c alias.b5='config core.bare true' b1"); ok || !strings.Contains(out, "aimebu: refused") {
		t.Fatalf("the 5-hop chain was not refused: ok=%t out=%q", ok, out)
	}
	if v, has := commonConfigHas(t, main, "core.bare"); has && strings.EqualFold(v, "true") {
		t.Fatalf("the 5-hop chain write set core.bare: %q", v)
	}
	if out, ok := shGit(t, worktree, env, "git -c alias.g1=g2 -c alias.g2='status --porcelain' g1"); !ok {
		t.Fatalf("a benign 2-hop alias was refused: %s", out)
	}
	// A read through the spaced git dir still works: the quoted probe answers.
	if out, ok := shGit(t, outside, env, "git --git-dir='"+spacedir+"/.git' config --get core.bare"); !ok || strings.TrimSpace(out) != "false" {
		t.Fatalf("the read through the spaced git dir did not go through: ok=%t out=%q", ok, out)
	}
}

// The remote/submodule gate: git remote add/set-url/set-branches/rename/remove/rm and git submodule add/set-url/update/sync/deinit write
// the shared common config (remote.<name>.url and friends), and the owner pushes from the main checkout, so an agent changing a remote URL
// there could redirect his push. The gate reuses the config gate's common-dir classification: writes to the protected repository are refused
// before git runs, whatever the route (--git-dir, GIT_DIR, -C), while its reads (remote, remote -v, remote show, remote get-url, submodule
// status, submodule foreach, submodule set-branch — it writes .gitmodules, not the common config) stay allowed, and the same writes in a
// repository that is not the protected one still run. Every run is bounded like
// the stash test's (the gate sits inside the shim), and the main-checkout branch is exercised with a bare shim environment: the fixture
// main checkout is foreign to a worker whose guard checkout is the worktree, but a worker whose own checkout IS the main checkout (the
// dispatcher's shape) reaches the branch only when the checkout comparison passes, so the environment carries AIMEBU_GUARD_CHECKOUT=main.
func TestGitShimRefusesRemoteAndSubmoduleWritesToTheProtectedRepo(t *testing.T) {
	main, worktree := mainWorktreeFixture(t)
	bin := gitBinDir(t)
	sep := string(os.PathListSeparator)
	shimDir := filepath.Join(filepath.Dir(main), "shim")
	writeShim(t, shimDir, worktree)
	shim := filepath.Join(shimDir, "git")
	env := recursionEnv(t, shimDir+sep+bin, worktree, "")
	gitDirEnv := append(append([]string{}, env...), "GIT_DIR="+main+"/.git")
	outside := filepath.Join(filepath.Dir(main), "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, dir string
		env       []string
		args      []string
	}{
		{"remote add from the worktree", worktree, env, []string{"remote", "add", "up", "https://example.test/up.git"}},
		{"remote add with --git-dir", outside, env, []string{"--git-dir=" + main + "/.git", "remote", "add", "up", "https://example.test/up.git"}},
		{"remote add with GIT_DIR", outside, gitDirEnv, []string{"remote", "add", "up", "https://example.test/up.git"}},
		{"remote add with -C", worktree, env, []string{"-C", main, "remote", "add", "up", "https://example.test/up.git"}},
		{"remote rename", worktree, env, []string{"remote", "rename", "up", "ups"}},
		{"remote set-url", worktree, env, []string{"remote", "set-url", "up", "https://example.test/other.git"}},
		{"remote set-branches", worktree, env, []string{"remote", "set-branches", "up", "main"}},
		{"remote remove", worktree, env, []string{"remote", "remove", "ups"}},
		{"remote rm", worktree, env, []string{"remote", "rm", "ups"}},
		{"remote add --mirror", worktree, env, []string{"remote", "add", "--mirror=fetch", "up", "https://example.test/up.git"}},
		{"remote add after -v", worktree, env, []string{"remote", "-v", "add", "up", "https://example.test/up.git"}},
		{"submodule add", worktree, env, []string{"submodule", "add", "https://example.test/s.git", "s"}},
		{"submodule init", worktree, env, []string{"submodule", "init"}},
		{"submodule update", worktree, env, []string{"submodule", "update", "--init"}},
		{"submodule set-url", worktree, env, []string{"submodule", "set-url", "s", "https://example.test/s2.git"}},
		{"submodule set-url with --git-dir", outside, env, []string{"--git-dir=" + main + "/.git", "submodule", "set-url", "s", "https://example.test/s2.git"}},
		{"submodule set-url with GIT_DIR", outside, gitDirEnv, []string{"submodule", "set-url", "s", "https://example.test/s2.git"}},
		{"submodule set-url with -C", worktree, env, []string{"-C", main, "submodule", "set-url", "s", "https://example.test/s2.git"}},
		{"submodule sync", worktree, env, []string{"submodule", "sync"}},
		{"submodule deinit", worktree, env, []string{"submodule", "deinit", "-f", "s"}},
		{"remote add through an alias", worktree, env, []string{"-c", "alias.up=remote", "up"}},
	} {
		out, _, timedOut := runShimBounded(t, tc.dir, shim, tc.args, tc.env, 30*time.Second)
		if timedOut {
			t.Fatalf("%s hung: %s", tc.name, out)
		}
		if !strings.Contains(out, "aimebu: refused") {
			t.Fatalf("%s was not refused: out=%q", tc.name, out)
		}
		if tc.args[0] == "-c" {
			// An alias is refused for hiding its arguments from the classification, the way config/init/clone aliases are.
			if !strings.Contains(out, "resolves to git remote") {
				t.Fatalf("%s refusal = %q", tc.name, out)
			}
		} else if !strings.Contains(out, "could redirect his push") {
			t.Fatalf("%s refusal = %q", tc.name, out)
		}
	}
	// The refusals wrote nothing into the common config.
	if v, _ := gitIn(t, main, nil, "config", "--file", filepath.Join(main, ".git", "config"), "--get-regexp", `^remote\.|^submodule\.`); strings.TrimSpace(v) != "" {
		t.Fatalf("a refused remote/submodule write landed in the common config: %q", v)
	}
	// The main-checkout branch: a worker whose own checkout is the main checkout is refused there too.
	mainshimDir := filepath.Join(filepath.Dir(main), "mainshim")
	writeShim(t, mainshimDir, main)
	mainenv := recursionEnv(t, mainshimDir+sep+bin, main, "")
	if out, _, _ := runShimBounded(t, main, shim, []string{"remote", "add", "up", "https://example.test/up.git"}, mainenv, 30*time.Second); !strings.Contains(out, "could redirect his push") {
		t.Fatalf("a remote add from the worker's own main checkout was not refused: out=%q", out)
	}
	// The reads stay allowed, and a remote add in a repository that is not the protected one still runs.
	other := filepath.Join(filepath.Dir(main), "other")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, ok := gitIn(t, other, nil, "init", "-q"); !ok {
		t.Fatalf("the unrelated fixture repository: %s", out)
	}
	for _, tc := range []struct {
		name, dir string
		env       []string
		args      []string
	}{
		{"remote list", worktree, env, []string{"remote"}},
		{"remote -v", worktree, env, []string{"remote", "-v"}},
		{"remote get-url of a missing remote", worktree, env, []string{"remote", "get-url", "up"}},
		{"remote show", worktree, env, []string{"remote", "show", "up"}},
		{"submodule status", worktree, env, []string{"submodule", "status"}},
		// set-branch writes .gitmodules in the working tree, not the common config; allowed like the reads (git itself may refuse
		// it here — no submodules exist — and only the shim's decision is asserted against).
		{"submodule set-branch", worktree, env, []string{"submodule", "set-branch", "-b", "dev", "s"}},
		{"remote update", worktree, env, []string{"remote", "update", "up"}},
		{"remote add in an unrelated repository", other, env, []string{"remote", "add", "up", "https://example.test/up.git"}},
		{"remote add with --git-dir at an unrelated repository", worktree, env, []string{"--git-dir=" + other + "/.git", "remote", "add", "alt", "https://example.test/alt.git"}},
	} {
		// The get-url/show/update cases may fail in git itself (no such remote); only the shim's refusal is asserted against.
		out, err, timedOut := runShimBounded(t, tc.dir, shim, tc.args, tc.env, 30*time.Second)
		if timedOut {
			t.Fatalf("%s hung: %s", tc.name, out)
		}
		if err != nil && strings.Contains(out, "aimebu: refused") {
			t.Fatalf("%s was refused: %s", tc.name, out)
		}
	}
	if v, _ := gitIn(t, other, nil, "config", "--get", "remote.up.url"); strings.TrimSpace(v) != "https://example.test/up.git" {
		t.Fatalf("the unrelated repository's remote add did not land: %q", v)
	}
}

// The range review's holes, each reproduced on the parent 6d8c63093: the remote write gate lacked the rm alias, the valueless
// global-option allow-list lacked -v, -h, --no-advice and --list-cmds=<value>, and init/clone did not consume the newer --ref-format
// spelling. The three tables are red on that parent's shim and green here.
func TestGitShimRangeReviewHoles(t *testing.T) {
	main, worktree := filesFixture(t)
	env := shimmedEnv(t, worktree, "worker")
	outside := filepath.Join(filepath.Dir(main), "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}

	t.Run("remote_submodule_write_gate", func(t *testing.T) {
		if out, ok := gitIn(t, main, nil, "remote", "add", "up", "https://example.test/up.git"); !ok {
			t.Fatalf("the fixture remote: %s", out)
		}
		for _, tc := range []struct{ name, line string }{
			{"remote rm", "git remote rm up"},
			{"remote remove", "git remote remove up"},
		} {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				out, ok := shGit(t, worktree, env, tc.line)
				if ok || !strings.Contains(out, "aimebu: refused") || !strings.Contains(out, "could redirect his push") {
					t.Fatalf("%s was not refused: ok=%t out=%q", tc.name, ok, out)
				}
			})
		}
		if v, has := commonConfigHas(t, main, "remote.up.url"); !has || v != "https://example.test/up.git" {
			t.Fatalf("a refused write changed the protected remote: %q (has=%t)", v, has)
		}
	})

	t.Run("global_options", func(t *testing.T) {
		for _, tc := range []struct {
			name, line string
			refuse     bool
		}{
			{"-v", "git -v", false},
			{"-h", "git -h", false},
			{"--no-advice", "git --no-advice --version", false},
			{"--list-cmds=<value>", "git --list-cmds=main", false},
			{"unknown option still fails closed", "git --totally-unknown-option config --get user.name", true},
		} {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				out, ok := shGit(t, worktree, env, tc.line)
				if tc.refuse {
					if ok || !strings.Contains(out, "aimebu: refused") {
						t.Fatalf("%s passed the guard: ok=%t out=%q", tc.name, ok, out)
					}
					return
				}
				// A global option the host git does not know fails in git itself; only the shim's decision is asserted.
				if strings.Contains(out, "aimebu: refused") {
					t.Fatalf("%s was refused: out=%q", tc.name, out)
				}
			})
		}
	})

	t.Run("init_clone_ref_format", func(t *testing.T) {
		clone := filepath.Join(worktree, ".aimebu", "range-clone")
		for _, tc := range []struct{ name, line string }{
			{"init --ref-format separate", "git init -q --ref-format reftable " + outside + "/rf-sep"},
			{"init --ref-format=value", "git init -q --ref-format=reftable " + outside + "/rf-eq"},
			{"init --ref-storage-format separate", "git init -q --ref-storage-format reftable " + outside + "/rsf-sep"},
			{"init --ref-storage-format=value", "git init -q --ref-storage-format=reftable " + outside + "/rsf-eq"},
			{"clone --ref-format separate", "git clone -q --ref-format reftable " + main + " " + clone + "-sep"},
			{"clone --ref-format=value", "git clone -q --ref-format=reftable " + main + " " + clone + "-eq"},
		} {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				out, _ := shGit(t, worktree, env, tc.line)
				// The host git may not know a spelling; only the shim's classification is asserted, not git's own answer.
				if strings.Contains(out, "aimebu: refused") {
					t.Fatalf("%s was refused: out=%q", tc.name, out)
				}
				if strings.Contains(out, "carries more directory arguments") {
					t.Fatalf("%s was classified as extra positionals: out=%q", tc.name, out)
				}
			})
		}
	})
}

// A host git older than the newest spellings rejects a version-dependent init/clone or global flag with "error: unknown option" and a
// non-zero exit, which is git's answer, not the shim's refusal. A wrapper behind the shim rejects those spellings the way an older git
// does, so the shim's tests prove they assert the shim's decision and not the host git's version. The wrapper passes every other command
// straight to the real git.
func TestGitShimVersionDependentFlagsWithAnOldGit(t *testing.T) {
	realGit := filepath.Join(gitBinDir(t), "git")
	wrap := t.TempDir()
	script := "#!/bin/sh\n" +
		"prev=\n" +
		"for arg in \"$@\"; do\n" +
		"  if [ \"$arg\" = \"--\" ]; then break; fi\n" +
		"  if [ \"$prev\" = \"config\" ]; then\n" +
		"    case \"$arg\" in\n" +
		"      get|list)\n" +
		"        printf \"error: unknown subcommand '%s'\\n\" \"$arg\" >&2\n" +
		"        exit 129;;\n" +
		"    esac\n" +
		"  fi\n" +
		"  case \"$arg\" in\n" +
		"    --ref-format|--ref-format=*|--ref-storage-format|--ref-storage-format=*|--object-format|--object-format=*|--object-storage-format|--object-storage-format=*|--revision|--revision=*|--no-advice|--list-cmds|--list-cmds=*)\n" +
		"      bad=${arg#--}; bad=${bad%%=*}\n" +
		"      printf \"error: unknown option '%s'\\n\" \"$bad\" >&2\n" +
		"      exit 129;;\n" +
		"  esac\n" +
		"  prev=$arg\n" +
		"done\n" +
		"exec '" + strings.ReplaceAll(realGit, "'", "'\\''") + "' \"$@\"\n"
	if err := testenv.WriteExecutable(filepath.Join(wrap, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", wrap+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Run("second review holes", func(t *testing.T) { TestGitShimSecondReviewHoles(t) })
	t.Run("range review holes", func(t *testing.T) { TestGitShimRangeReviewHoles(t) })
	t.Run("review round holes", func(t *testing.T) { TestGitShimReviewRoundHoles(t) })
}

// shimmedFactEnv gives the environment GuardEnv builds for a reviewer in worktree with the deliver's own-worktree fact on the
// spec (nil: the field an older server leaves absent), with the process's own environment underneath.
func shimmedFactEnv(t *testing.T, worktree string, own *bool) []string {
	t.Helper()
	spec := workerSpec(worktree, "reviewer")
	spec.AgentOwnWorktree = own
	env := GuardEnv(spec, os.Environ(), false, "")
	has := false
	for _, item := range env {
		has = has || strings.HasPrefix(item, "PATH=")
	}
	if !has {
		t.Fatal("the guard environment carries no PATH")
	}
	return env
}

// shimmedFactValueEnv is shimmedFactEnv for a reviewer whose spec carries no fact, with an arbitrary value written over the
// own-worktree variable (the empty and garbage spellings a broken delivery could carry).
func shimmedFactValueEnv(t *testing.T, worktree, value string) []string {
	return append(shimmedFactEnv(t, worktree, nil), OwnWorktreeEnvName+"="+value)
}

// The reviewer's shim exemption follows the own-worktree fact the environment names (AIMEBU_GUARD_OWN_WORKTREE), like the
// reviewer's hook: with the fact true, or absent (an older server's delivery, the permissive fallback), the exemption is the
// linked worktree's alone as before; with the fact false — or any set value other than 1, an empty one or garbage included —
// the server has not granted
// this checkout, so the tree-writing subcommand is refused before git runs — in the reviewer's own linked worktree, and in the room's shared
// one (the worker's, a linked worktree of the project) that a sweep points a reviewer back at. The project's main checkout is
// refused in every state.
func TestGitShimReviewerExemptionFollowsTheOwnWorktreeFact(t *testing.T) {
	main, workerTree := filesFixture(t)
	reviewerTree := filepath.Join(filepath.Dir(main), "reviewer-wt")
	if out, ok := gitIn(t, main, nil, "worktree", "add", "-q", "--detach", reviewerTree, "HEAD"); !ok {
		t.Fatalf("reviewer worktree: %s", out)
	}
	one, zero := true, false
	env1 := shimmedFactEnv(t, reviewerTree, &one)
	if out, ok := shGit(t, reviewerTree, env1, "git checkout -q --detach HEAD~1 && git checkout -q --detach task"); !ok {
		t.Fatalf("the reviewer's own worktree with the fact true was refused: %s", out)
	}
	env0 := shimmedFactEnv(t, reviewerTree, &zero)
	before := checkoutState(t, reviewerTree)
	out, ok := shGit(t, reviewerTree, env0, "git checkout -q --detach HEAD~1")
	if ok || !strings.Contains(out, "a linked worktree the server has not made yours") {
		t.Fatalf("the reviewer's own worktree with the fact false: ok=%t out=%q", ok, out)
	}
	if after := checkoutState(t, reviewerTree); after != before {
		t.Fatalf("the reviewer's own worktree changed through the fact-false detach:\nbefore:\n%s\nafter:\n%s", before, after)
	}
	envSwept := shimmedFactEnv(t, workerTree, &zero)
	wbefore := checkoutState(t, workerTree)
	out, ok = shGit(t, workerTree, envSwept, "git checkout -q --detach HEAD~1")
	if ok || !strings.Contains(out, "a linked worktree the server has not made yours") {
		t.Fatalf("the room's shared worktree with the fact false: ok=%t out=%q", ok, out)
	}
	if wafter := checkoutState(t, workerTree); wafter != wbefore {
		t.Fatalf("the room's shared worktree changed through the fact-false detach:\nbefore:\n%s\nafter:\n%s", wbefore, wafter)
	}
	envOld := shimmedFactEnv(t, workerTree, nil)
	if out, ok := shGit(t, workerTree, envOld, "git checkout -q --detach HEAD~1"); !ok {
		t.Fatalf("the room's shared worktree with the fact absent (the permissive fallback) was refused: %s", out)
	}
	// Any set value other than 1 closes the exemption too: an empty value and garbage are set values, and the gate reads = 1
	// so neither fails open.
	for name, value := range map[string]string{"empty": "", "garbage": "maybe"} {
		out, ok = shGit(t, reviewerTree, shimmedFactValueEnv(t, reviewerTree, value), "git checkout -q --detach HEAD~1")
		if ok || !strings.Contains(out, "a linked worktree the server has not made yours") {
			t.Fatalf("the reviewer's own worktree with the fact %s: ok=%t out=%q", name, ok, out)
		}
		out, ok = shGit(t, workerTree, shimmedFactValueEnv(t, workerTree, value), "git checkout -q --detach HEAD~1")
		if ok || !strings.Contains(out, "a linked worktree the server has not made yours") {
			t.Fatalf("the room's shared worktree with the fact %s: ok=%t out=%q", name, ok, out)
		}
	}
	// A working-file-only move is caught by the closed exemption the same way a HEAD move is.
	out, ok = shGit(t, reviewerTree, env0, "git restore a.txt")
	if ok || !strings.Contains(out, "a linked worktree the server has not made yours") {
		t.Fatalf("a working-file-only restore in the reviewer's own worktree with the fact false: ok=%t out=%q", ok, out)
	}
	out, ok = shGit(t, main, env0, "git checkout -q --detach HEAD~1")
	if ok || !strings.Contains(out, "a reviewer never changes another checkout's files or index") {
		t.Fatalf("the main checkout with the fact false: ok=%t out=%q", ok, out)
	}
	// A reviewer whose own checkout IS the main checkout, with the fact false: the shim's main wording stands (the fact-denied
	// wording is for a linked worktree, and main is not one).
	out, ok = shGit(t, main, shimmedFactEnv(t, main, &zero), "git checkout -q --detach HEAD~1")
	if ok || !strings.Contains(out, "a reviewer never changes its working files, index, HEAD or a branch") {
		t.Fatalf("the reviewer's own main checkout with the fact false: ok=%t out=%q", ok, out)
	}
}
