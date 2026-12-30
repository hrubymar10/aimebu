package live

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/hrubymar10/aimebu/v2/internal/gitenv"
)

// gitCommand keeps scratch repositories independent of the host's Git settings.
// The identity is only for commits made while building scenario fixtures.
func gitCommand(dir string, args ...string) *exec.Cmd {
	full := append([]string{"-C", dir, "-c", "user.name=eval", "-c", "user.email=eval@example.invalid", "-c", "commit.gpgsign=false"}, args...)
	cmd := exec.Command("git", full...)
	cmd.Env = append(gitenv.WithoutRepository(os.Environ()), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
	return cmd
}

// ensureScratchExclude keeps the harness's private state out of plain git add -A.
func ensureScratchExclude(dir string) error {
	out, err := gitCommand(dir, "rev-parse", "--git-path", "info/exclude").Output()
	if err != nil {
		return fmt.Errorf("locating scratch Git exclude: %w", err)
	}
	path := strings.TrimSpace(string(out))
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}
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
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer file.Close()
	if len(data) > 0 && data[len(data)-1] != '\n' {
		if _, err := file.WriteString("\n"); err != nil {
			return err
		}
	}
	_, err = file.WriteString(".aimebu/\n")
	return err
}

// requireOwnCheckoutGitDir refuses when the inherited git environment points git at a repository other than the checkout at dir. A tag
// or branch operation in resetBranches must only ever touch the case's own checkout: a hook exports GIT_DIR, and following it would delete
// branches in the repository the person ran the hook from. A linked worktree's own git directory is its admin directory under the common
// directory (dir/.git is then a file pointing there), so both the resolved git dir and the common dir must match the checkout's own.
func requireOwnCheckoutGitDir(dir string) error {
	ownGit, ownCommon, err := checkoutGitDirs(dir, gitenv.WithoutRepository(os.Environ()))
	if err != nil {
		return fmt.Errorf("refusing to delete branches: resolving the checkout's git directory %s: %w", dir, err)
	}
	effectiveGit, effectiveCommon, err := checkoutGitDirs(dir, os.Environ())
	if err != nil {
		return fmt.Errorf("refusing to delete branches in %s: the inherited git environment does not name this checkout's git directory: %w", dir, err)
	}
	ownGit, err = canonicalGitDir(ownGit)
	if err != nil {
		return err
	}
	ownCommon, err = canonicalGitDir(ownCommon)
	if err != nil {
		return err
	}
	effectiveGit, err = canonicalGitDir(effectiveGit)
	if err != nil {
		return err
	}
	effectiveCommon, err = canonicalGitDir(effectiveCommon)
	if err != nil {
		return err
	}
	if effectiveGit != ownGit || effectiveCommon != ownCommon {
		return fmt.Errorf("refusing to delete branches in %s: the inherited git environment names git directory %s (common %s), which does not belong to this checkout's own git directory %s (common %s)", dir, effectiveGit, effectiveCommon, ownGit, ownCommon)
	}
	return nil
}

// checkoutGitDirs asks git, with env, which git and common directories it uses for dir.
func checkoutGitDirs(dir string, env []string) (string, string, error) {
	cmd := exec.Command("git", "-C", dir, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir")
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		return "", "", err
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 2 || strings.TrimSpace(lines[0]) == "" || strings.TrimSpace(lines[1]) == "" {
		return "", "", fmt.Errorf("git rev-parse returned %q, want git dir and common dir", strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(lines[0]), strings.TrimSpace(lines[1]), nil
}

func canonicalGitDir(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		return real, nil
	}
	return abs, nil
}
