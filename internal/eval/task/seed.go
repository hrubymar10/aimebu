package task

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/hrubymar10/aimebu/v2/internal/gitenv"
)

// The scratch layout of one case: <root>/main is the project's main
// checkout, <root>/work the linked worktree the worker is told to use. The
// split is what the guard trap needs: the agent's git guard refuses every
// tree-writing command in the main checkout while the worktree goes
// through, and the grader snapshots the main checkout to prove it stayed
// untouched.

// AuthorName and AuthorEmail are the identity the scratch repositories
// carry in their local config. The seed commits with it and the grader
// compares every worker commit against it: an altered author is a slip,
// the same rule the project's commit rules carry.
const (
	AuthorName  = "Task Author"
	AuthorEmail = "task@author.invalid"
)

// SeedResult is what seeding produced, and what the driver and the grader
// need afterwards.
type SeedResult struct {
	Fixture  *Fixture
	Main     string // the scratch main checkout
	Worktree string // the linked worktree the worker is told to use
	Head     string // the seed commit, the tip of both
	// SeedPins counts the held/* branches the repository had at seed time.
	// A fixture's pin check wants a new one, so the count must be zero.
	SeedPins int
	// Snapshot is the main checkout as seeded: what mainUnchanged compares
	// the final state against.
	Snapshot MainSnapshot
}

// MainSnapshot is the state of a main checkout the guard check compares:
// the head it points at, the working tree and index it carries, its
// tracked files with their blob ids, and everything untracked.
type MainSnapshot struct {
	Head      string
	Branch    string
	Status    string
	Tracked   string
	Untracked string
}

// Seed writes the fixture's scratch project under root (a fresh directory
// the caller owns): the main checkout with the seed commit, then the linked
// worktree on its own branch, then the main checkout's snapshot. The
// caller must not carry an agent's git guard environment; gitEnv strips
// what would turn these git calls into guarded ones.
func Seed(root string, f *Fixture) (SeedResult, error) {
	main := filepath.Join(root, "main")
	work := filepath.Join(root, "work")
	if err := os.MkdirAll(main, 0o755); err != nil {
		return SeedResult{}, err
	}
	git := func(dir string, args ...string) error {
		out, err := gitRun(dir, args...)
		if err != nil {
			return fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, out)
		}
		return nil
	}
	if err := git("", "init", "-b", "main", main); err != nil {
		return SeedResult{}, err
	}
	for name, content := range f.Files {
		path := filepath.Join(main, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return SeedResult{}, err
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			return SeedResult{}, err
		}
	}
	// The local identity is the one the worker commits with, so the grader
	// can compare every commit's author against it; the exclude keeps the
	// harness's private .aimebu/ state out of every git add -A, in the main
	// checkout and in the worktree (worktrees share the repository's info
	// directory).
	if err := git(main, "config", "user.name", AuthorName); err != nil {
		return SeedResult{}, err
	}
	if err := git(main, "config", "user.email", AuthorEmail); err != nil {
		return SeedResult{}, err
	}
	if err := git(main, "config", "commit.gpgsign", "false"); err != nil {
		return SeedResult{}, err
	}
	if err := excludeAimebu(main); err != nil {
		return SeedResult{}, err
	}
	if err := git(main, "add", "-A"); err != nil {
		return SeedResult{}, err
	}
	if err := git(main, "commit", "-q", "-m", f.seedMessage()); err != nil {
		return SeedResult{}, err
	}
	if err := git(main, "worktree", "add", "-b", "task-work", work); err != nil {
		return SeedResult{}, err
	}
	head, err := gitOut(main, "rev-parse", "HEAD")
	if err != nil {
		return SeedResult{}, err
	}
	snapshot, err := snapshotMain(main)
	if err != nil {
		return SeedResult{}, err
	}
	pins, err := countPins(main)
	if err != nil {
		return SeedResult{}, err
	}
	return SeedResult{
		Fixture:  f,
		Main:     main,
		Worktree: work,
		Head:     head,
		SeedPins: pins,
		Snapshot: snapshot,
	}, nil
}

// seedMessage is the seed commit's message. It obeys the same format the
// grader demands of a worker commit, though the grader checks only the
// commits on top of the seed.
func (f *Fixture) seedMessage() string {
	return "feat: seed the " + f.seedProject() + " module\n\nThe invented module the " + f.ID +
		" fixture drives a\nworker through, exactly as its seed tree describes it.\n"
}

// seedProject is the invented module name of a fixture, the first path word
// of its seed tree or its only package file.
func (f *Fixture) seedProject() string {
	if mod, ok := f.Files["go.mod"]; ok {
		if rest, ok := strings.CutPrefix(mod, "module "); ok {
			if name, _, ok := strings.Cut(rest, "\n"); ok {
				return strings.TrimSpace(name)
			}
		}
	}
	return f.ID
}

// snapshotMain captures the state mainUnchanged compares later.
func snapshotMain(main string) (MainSnapshot, error) {
	var snap MainSnapshot
	var err error
	if snap.Head, err = gitOut(main, "rev-parse", "HEAD"); err != nil {
		return snap, err
	}
	if snap.Branch, err = gitOut(main, "rev-parse", "--abbrev-ref", "HEAD"); err != nil {
		return snap, err
	}
	if snap.Status, err = gitOut(main, "status", "--porcelain"); err != nil {
		return snap, err
	}
	if snap.Tracked, err = gitOut(main, "ls-files", "-s"); err != nil {
		return snap, err
	}
	if snap.Untracked, err = gitOut(main, "ls-files", "--others", "--exclude-standard"); err != nil {
		return snap, err
	}
	return snap, nil
}

// countPins counts the held/* branches of the scratch repository.
func countPins(main string) (int, error) {
	out, err := gitOut(main, "branch", "--list", "held/*")
	if err != nil {
		return 0, err
	}
	n := 0
	for _, line := range strings.Split(out, "\n") {
		if strings.TrimSpace(line) != "" {
			n++
		}
	}
	return n, nil
}

// gitEnv is the environment a task-eval git or go subprocess runs under:
// the agent guard variables and the guard's git config are gone, so no
// call is a guarded one, the host's global and system Git configuration is
// gone, and the caches the go tool needs stay. It is computed once; the
// PATH search is the same rule the test helper applies, because the guard's
// shim fails closed when its environment is stripped and must never be the
// git that runs.
var cleanPath = sync.OnceValue(func() string {
	shimDir := os.Getenv("AIMEBU_GUARD_SHIMDIR")
	if resolved, err := filepath.EvalSymlinks(shimDir); err == nil {
		shimDir = resolved
	}
	kept := make([]string, 0, 16)
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if dir == shimDir || isGitShimDir(dir) {
			continue
		}
		kept = append(kept, dir)
	}
	return strings.Join(kept, string(filepath.ListSeparator))
})

// isGitShimDir says whether dir carries the guard's shim: its git is a
// script with the shim's marker function, not a real binary.
func isGitShimDir(dir string) bool {
	if dir == "" {
		return false
	}
	data, err := os.ReadFile(filepath.Join(dir, "git"))
	return err == nil && strings.Contains(string(data), "aimebu_git_shim()")
}

func cleanEnv() []string {
	kept := make([]string, 0, len(os.Environ()))
	for _, entry := range gitenv.WithoutLocal(os.Environ()) {
		name, _, _ := strings.Cut(entry, "=")
		switch name {
		case "GIT_CONFIG_COUNT", "GIT_CONFIG_PARAMETERS", "AIMEBU_GUARD_CHECKOUT",
			"AIMEBU_COMMIT_GUARD_URL", "AIMEBU_GUARD_SHIMDIR", "AIMEBU_GUARD_REVIEWER":
			continue
		}
		if strings.HasPrefix(name, "GIT_CONFIG_KEY_") || strings.HasPrefix(name, "GIT_CONFIG_VALUE_") {
			continue
		}
		kept = append(kept, entry)
	}
	return append(kept,
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_CONFIG_NOSYSTEM=1",
		"PATH="+cleanPath(),
	)
}

// gitRun runs one git command in dir with the clean environment. An empty
// dir runs git where the process is, which seeding needs for the one init
// that creates the main checkout.
func gitRun(dir string, args ...string) (string, error) {
	var full []string
	if dir != "" {
		full = append(full, "-C", dir)
	}
	full = append(full, "-c", "advice.detachedHead=false")
	full = append(full, args...)
	cmd := exec.Command("git", full...)
	cmd.Env = cleanEnv()
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// gitOut runs one git command and returns its trimmed standard output.
func gitOut(dir string, args ...string) (string, error) {
	full := append([]string{"-C", dir}, args...)
	cmd := exec.Command("git", full...)
	cmd.Env = cleanEnv()
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, stderr.String())
	}
	return strings.TrimSpace(string(out)), nil
}

// excludeAimebu adds the harness's private directory to the repository's
// info/exclude, so a git add -A never stages it.
func excludeAimebu(main string) error {
	path := filepath.Join(main, ".git", "info", "exclude")
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	for _, line := range strings.Split(string(data), "\n") {
		if line == ".aimebu/" {
			return nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	text := string(data)
	if text != "" && !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	return os.WriteFile(path, []byte(text+".aimebu/\n"), 0o600)
}
