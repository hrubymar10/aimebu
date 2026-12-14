package adapter

// The git shim's real-git lookup, its PATH helper and its recursion counter must never let two guard directories call each other, and no
// environment variable may bypass the guard. A smoke test once put two shim directories on PATH; each shim skipped only its own directory,
// so shim A exec'd shim B and B exec'd A without end, ~128k processes accumulated and the host ran out of PIDs. These tests are the
// regression proof: two shim directories on PATH reach the real git, a nested guarded environment terminates, a forged bypass marker is
// ignored, a forged or real recursion depth is refused rather than passed through, and gitShimEnv leaves exactly one shim on PATH. Every
// run is bounded by a context deadline and killed as a whole process group, and recursion is also capped with `ulimit -u`, so a red run
// cannot fork-bomb.

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

// gitBinDir is the restricted PATH directory TestMain installed, which holds the real git and the shell tools the shim runs (sed, dirname,
// env, grep). Putting it last finds the real git behind the shims.
func gitBinDir(t *testing.T) string {
	t.Helper()
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("no git on the restricted PATH: %v", err)
	}
	return filepath.Dir(gitPath)
}

// recursionFixture builds a small git repository (no config hooks needed) and returns it with gitBinDir. Both paths are symlink-resolved
// so the shim's file-identity comparisons and git's --show-toplevel agree.
func recursionFixture(t *testing.T) (repo, bin string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo = filepath.Join(root, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, ok := gitIn(t, repo, nil, "init", "-q", "-b", "master"); !ok {
		t.Fatalf("git init: %s", out)
	}
	if out, ok := gitIn(t, repo, nil, "commit", "-q", "--allow-empty", "-m", "one"); !ok {
		t.Fatalf("git commit: %s", out)
	}
	return repo, gitBinDir(t)
}

// mainWorktreeFixture builds the shape the guard protects: a main checkout and a linked worktree of the same repository on its own branch.
// It needs no config hooks, only the shim's own file-identity comparisons.
func mainWorktreeFixture(t *testing.T) (main, worktree string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	main = filepath.Join(root, "main")
	if err := os.MkdirAll(filepath.Join(main, ".aimebu"), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, ok := gitIn(t, main, nil, "init", "-q", "-b", "master"); !ok {
		t.Fatalf("git init: %s", out)
	}
	if err := os.WriteFile(filepath.Join(main, "a.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, ok := gitIn(t, main, nil, "add", "."); !ok {
		t.Fatalf("git add: %s", out)
	}
	if out, ok := gitIn(t, main, nil, "commit", "-q", "-m", "one"); !ok {
		t.Fatalf("git commit: %s", out)
	}
	worktree = filepath.Join(main, ".aimebu", "wt")
	if out, ok := gitIn(t, main, nil, "worktree", "add", "-q", "-b", "task", worktree); !ok {
		t.Fatalf("git worktree add: %s", out)
	}
	return main, worktree
}

// writeShim writes the shim for checkout (the agent's own checkout, baked into the script) into dir.
func writeShim(t *testing.T, dir, checkout string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := testenv.WriteExecutable(filepath.Join(dir, "git"), []byte(gitShimScriptFor(checkout)), 0o755); err != nil {
		t.Fatal(err)
	}
}

// writeTwoShims writes the shim for repo into two separate directories, the shape the smoke test put on PATH.
func writeTwoShims(t *testing.T, repo string) (dirA, dirB string) {
	t.Helper()
	root := filepath.Dir(repo)
	dirA = filepath.Join(root, "shimA")
	dirB = filepath.Join(root, "shimB")
	writeShim(t, dirA, repo)
	writeShim(t, dirB, repo)
	return dirA, dirB
}

// recursionEnv is a minimal environment for the shim: a PATH that starts with the shims and ends at the restricted bin (so the shell tools
// and the real git are found), the guard variables the shim needs, and no inherited AIMEBU_GUARD_DEPTH unless depth names one.
func recursionEnv(t *testing.T, path, checkout, depth string) []string {
	t.Helper()
	env := []string{
		"PATH=" + path,
		"HOME=" + t.TempDir(),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t",
		"AIMEBU_GUARD_CHECKOUT=" + checkout,
	}
	if depth != "" {
		env = append(env, "AIMEBU_GUARD_DEPTH="+depth)
	}
	return env
}

// cappedBuffer keeps only the head of a command's output, so a recursing shim that spews errors cannot exhaust test memory.
type cappedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	c.mu.Lock()
	defer c.mu.Unlock()
	if room := 64<<10 - c.buf.Len(); room > 0 {
		if len(p) > room {
			p = p[:room]
		}
		c.buf.Write(p)
	}
	return n, nil
}

func (c *cappedBuffer) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.String()
}

// runShimBounded runs one shim under a hard deadline. The shim leads its own process group, so a recursing shim (which forks command
// substitutions that wait on each other) is killed whole at the deadline; `ulimit -u` caps the count in the meantime. timedOut reports
// whether the deadline was the reason it stopped.
func runShimBounded(t *testing.T, dir, shim string, args, env []string, limit time.Duration) (out string, err error, timedOut bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	script := `ulimit -u 4096 2>/dev/null || true; exec "$@"`
	cmdArgs := append([]string{"-c", script, "shim"}, append([]string{shim}, args...)...)
	cmd := exec.CommandContext(ctx, "sh", cmdArgs...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = 2 * time.Second
	buf := &cappedBuffer{}
	cmd.Stdout = buf
	cmd.Stderr = buf
	err = cmd.Run()
	return buf.String(), err, ctx.Err() == context.DeadlineExceeded
}

// Two different shim directories on PATH: each shim's `git rev-parse --show-toplevel` and `git status --porcelain` must finish and reach
// the real git. Before the lookup fix each shim called the other as the "real" git and never returned. (`git stash list` was the read
// here until the stash refusal: every stash form is refused now, so a plain status stands in.)
func TestGitShimNeverRecursesWithTwoShimDirsOnPath(t *testing.T) {
	repo, bin := recursionFixture(t)
	dirA, dirB := writeTwoShims(t, repo)
	sep := string(os.PathListSeparator)
	env := recursionEnv(t, dirA+sep+dirB+sep+bin, repo, "")
	for _, shim := range []string{filepath.Join(dirA, "git"), filepath.Join(dirB, "git")} {
		for _, args := range [][]string{{"rev-parse", "--show-toplevel"}, {"status", "--porcelain"}} {
			out, err, timedOut := runShimBounded(t, repo, shim, args, env, 10*time.Second)
			if timedOut {
				t.Fatalf("%s %v recursed and was killed at the 10s deadline (out=%q): the lookup did not skip the other shim", shim, args, out)
			}
			if err != nil {
				t.Fatalf("%s %v: %v: %s", shim, args, err, out)
			}
			if args[0] == "rev-parse" {
				if got := strings.TrimSpace(out); got != repo {
					t.Fatalf("%s rev-parse --show-toplevel = %q, want %q", shim, got, repo)
				}
				continue
			}
			if got := strings.TrimSpace(out); got != "" {
				t.Fatalf("%s status --porcelain = %q, want empty", shim, got)
			}
		}
	}
}

// A guarded environment started from a guarded environment (AIMEBU_GUARD_DEPTH already 1) must still reach the real git: the lookup skips
// both shims, and one more level is below the refusal threshold. Before the lookup fix this recursed like the two-directory case.
func TestGitShimStopsANestedGuardedEnvironment(t *testing.T) {
	repo, bin := recursionFixture(t)
	dirA, dirB := writeTwoShims(t, repo)
	sep := string(os.PathListSeparator)
	env := recursionEnv(t, dirA+sep+dirB+sep+bin, repo, "1")
	for _, shim := range []string{filepath.Join(dirA, "git"), filepath.Join(dirB, "git")} {
		out, err, timedOut := runShimBounded(t, repo, shim, []string{"rev-parse", "--show-toplevel"}, env, 10*time.Second)
		if timedOut {
			t.Fatalf("nested %s recursed and was killed at the 10s deadline (out=%q): the lookup did not skip the other shim", shim, out)
		}
		if err != nil {
			t.Fatalf("nested %s: %v: %s", shim, err, out)
		}
		if got := strings.TrimSpace(out); got != repo {
			t.Fatalf("nested %s rev-parse --show-toplevel = %q, want %q", shim, got, repo)
		}
	}
}

// The old AIMEBU_GUARD_ACTIVE marker was a bypass: setting it made the shim exec the real git before any classification. It is gone, and a
// tree-writing subcommand in the main checkout is still refused when an agent sets that variable.
func TestGitShimActiveEnvCannotBypassTheGuard(t *testing.T) {
	main, worktree := mainWorktreeFixture(t)
	shimDir := filepath.Join(filepath.Dir(main), "shim")
	writeShim(t, shimDir, worktree)
	sep := string(os.PathListSeparator)
	env := recursionEnv(t, shimDir+sep+gitBinDir(t), worktree, "")
	env = append(env, "AIMEBU_GUARD_ACTIVE=1")
	before, ok := gitIn(t, main, nil, "rev-parse", "HEAD")
	if !ok {
		t.Fatalf("git rev-parse HEAD: %s", before)
	}
	out, err, timedOut := runShimBounded(t, main, filepath.Join(shimDir, "git"), []string{"commit", "-q", "--allow-empty", "-m", "x"}, env, 10*time.Second)
	if timedOut {
		t.Fatalf("the bypass test timed out at the 10s deadline (out=%q)", out)
	}
	if err == nil {
		t.Fatalf("AIMEBU_GUARD_ACTIVE=1 let the shim run git commit in the main checkout: %s", out)
	}
	if !strings.Contains(out, "main checkout that is not yours") && !strings.Contains(out, "Work in your task worktree") {
		t.Fatalf("git commit in the main checkout with AIMEBU_GUARD_ACTIVE=1: unexpected refusal: %s", out)
	}
	if after, ok := gitIn(t, main, nil, "rev-parse", "HEAD"); !ok || after != before {
		t.Fatalf("the main checkout's HEAD moved through the bypass: %q -> %q", before, after)
	}
}

// A real workflow nests more than the old threshold of 3 allowed: `git rebase -x 'git commit --amend --no-edit'` reaches rebase (one shim),
// exec commit (a second), a commit hook calling git (a third), and an alias or hook can add more. A commit whose pre-commit hook calls git
// is the smallest true nesting; it must pass at depth 1 and 2, and a synthetic chain at deeper levels must pass up to 15. The agent's own
// checkout is a linked worktree: the project's main checkout is foreign to a non-lead agent, its own included, so a commit there is refused.
func TestGitShimAllowsALegitimateNestedChain(t *testing.T) {
	repo, bin := recursionFixture(t)
	worktree := filepath.Join(filepath.Dir(repo), "wt")
	if out, ok := gitIn(t, repo, nil, "worktree", "add", "-q", "-b", "task", worktree); !ok {
		t.Fatalf("git worktree add: %s", out)
	}
	shimDir := filepath.Join(filepath.Dir(repo), "shim")
	writeShim(t, shimDir, worktree)
	sep := string(os.PathListSeparator)
	shim := filepath.Join(shimDir, "git")
	hook := "#!/bin/sh\ngit rev-parse --git-dir >/dev/null || exit 1\nexit 0\n"
	if err := testenv.WriteExecutable(filepath.Join(repo, ".git", "hooks", "pre-commit"), []byte(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	env := recursionEnv(t, shimDir+sep+bin, worktree, "")
	out, err, timedOut := runShimBounded(t, worktree, shim, []string{"commit", "-q", "--allow-empty", "-m", "two"}, env, 10*time.Second)
	if timedOut {
		t.Fatalf("a commit whose pre-commit hook calls git recursed and was killed at the 10s deadline (out=%q)", out)
	}
	if err != nil {
		t.Fatalf("a commit whose pre-commit hook calls git was refused or failed: %v: %s", err, out)
	}
	for _, depth := range []string{"4", "5", "15"} {
		env := recursionEnv(t, shimDir+sep+bin, repo, depth)
		out, err, timedOut := runShimBounded(t, repo, shim, []string{"status", "--porcelain"}, env, 10*time.Second)
		if timedOut {
			t.Fatalf("a legitimate chain at AIMEBU_GUARD_DEPTH=%q timed out at the 10s deadline", depth)
		}
		if err != nil {
			t.Fatalf("a legitimate chain at AIMEBU_GUARD_DEPTH=%q was refused: %v: %s", depth, err, out)
		}
	}
}

// A forged or runaway recursion depth is refused, never passed through, so even a shim chain that formed would stop; an invalid value is a
// fail-closed refusal too. The threshold is 16: 15 is the deepest legitimate level that passes.
func TestGitShimRefusesRecursionDepth(t *testing.T) {
	repo, bin := recursionFixture(t)
	shimDir := filepath.Join(filepath.Dir(repo), "shim")
	writeShim(t, shimDir, repo)
	sep := string(os.PathListSeparator)
	shim := filepath.Join(shimDir, "git")
	const want = "git guard recursion detected: two guard shims are calling each other; check PATH for duplicate .aimebu/guard dirs"
	for _, depth := range []string{"16", "99", "abc", "1x", "-1"} {
		env := recursionEnv(t, shimDir+sep+bin, repo, depth)
		out, err, timedOut := runShimBounded(t, repo, shim, []string{"status", "--porcelain"}, env, 10*time.Second)
		if timedOut {
			t.Fatalf("AIMEBU_GUARD_DEPTH=%q timed out at the 10s deadline", depth)
		}
		if err == nil {
			t.Fatalf("AIMEBU_GUARD_DEPTH=%q was not refused; git ran: %s", depth, out)
		}
		if !strings.Contains(out, want) {
			t.Fatalf("AIMEBU_GUARD_DEPTH=%q refusal = %q, want %q", depth, out, want)
		}
	}
	for _, depth := range []string{"0", "1", "2"} {
		env := recursionEnv(t, shimDir+sep+bin, repo, depth)
		out, err, timedOut := runShimBounded(t, repo, shim, []string{"status", "--porcelain"}, env, 10*time.Second)
		if timedOut {
			t.Fatalf("AIMEBU_GUARD_DEPTH=%q timed out at the 10s deadline", depth)
		}
		if err != nil {
			t.Fatalf("AIMEBU_GUARD_DEPTH=%q refused a normal run: %v: %s", depth, err, out)
		}
	}
}

// The shell lookup and isGitShimDir read only the head of a `git` file, as a real git binary must never be read whole or mistaken for a
// shim. The marker counts only where a shim carries it, in the head.
func TestRealGitBinaryIsNotAShim(t *testing.T) {
	bin := gitBinDir(t)
	if isGitShimDir(bin) {
		t.Fatalf("the real git binary in %s was mistaken for a shim", bin)
	}
	dir := t.TempDir()
	late := []byte("#!/bin/sh\n" + strings.Repeat(" ", 5000) + "aimebu_git_shim()\n")
	if err := testenv.WriteExecutable(filepath.Join(dir, "git"), late, 0o755); err != nil {
		t.Fatal(err)
	}
	if isGitShimDir(dir) {
		t.Fatalf("a marker past the 4 KiB head made a non-shim look like a shim")
	}
	shimDir := t.TempDir()
	writeShim(t, shimDir, dir)
	if !isGitShimDir(shimDir) {
		t.Fatalf("a written shim was not recognized by its head marker")
	}
}

// gitShimEnv must drop every guard directory already on PATH (recognized by the shim's marker line, not by its path) and add the new one
// first, so exactly one shim stands in front of git. A non-guard PATH entry stays.
func TestGitShimEnvDropsStaleGuardDirs(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	newShim := filepath.Join(root, "new")
	staleA := filepath.Join(root, "staleA")
	staleB := filepath.Join(root, "staleB")
	realDir := filepath.Join(root, "real")
	writeShim(t, newShim, root)
	writeShim(t, staleA, root)
	writeShim(t, staleB, root)
	// A directory whose git is not an aimebu shim (no marker line) must survive.
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := testenv.WriteExecutable(filepath.Join(realDir, "git"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	sep := string(os.PathListSeparator)
	env := []string{"PATH=" + staleA + sep + staleB + sep + realDir, "A=1"}
	got := gitShimEnv(env, newShim)
	path := ""
	for _, item := range got {
		if v, ok := strings.CutPrefix(item, "PATH="); ok {
			path = v
		}
	}
	if path == "" {
		t.Fatalf("gitShimEnv returned no PATH: %v", got)
	}
	parts := filepath.SplitList(path)
	if len(parts) == 0 || parts[0] != newShim {
		t.Fatalf("the new shim is not first on PATH: %q", path)
	}
	haveReal := false
	counts := map[string]int{}
	for _, d := range parts {
		counts[d]++
		if d == staleA || d == staleB {
			t.Fatalf("a stale guard directory survived on PATH: %q", path)
		}
		if d == realDir {
			haveReal = true
		}
	}
	if counts[newShim] != 1 {
		t.Fatalf("the new shim appears %d times on PATH: %q", counts[newShim], path)
	}
	if !haveReal {
		t.Fatalf("a non-guard PATH entry was dropped: %q", path)
	}
}
