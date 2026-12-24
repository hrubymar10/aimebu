package adapter

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
	// A shell alias that opens a shell is refused the same way.
	if out, ok := gitIn(t, main, nil, "config", "alias.go", "!echo hi"); !ok {
		t.Fatalf("alias setup: %s", out)
	}
	out, ok = shGit(t, main, env, "git go")
	if ok || !strings.Contains(out, "Work in your task worktree: "+worktree) {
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
