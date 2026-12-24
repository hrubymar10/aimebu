// Package runtimeignore protects generated checkout state from ordinary Git
// cleanup and accidental staging.
package runtimeignore

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// RuntimeDirs are the directory names aimebu and its adapters create under a checkout's .aimebu/ for their own runtime state: command
// logs, saved attachments, the harnesses' session and marker directories and the git guard's shim. The list has one definition: every
// producer builds its path from the helpers below, and the worktree keep rules (internal/worktree's ignoredAdapterPath) accept exactly
// these names, so a new runtime directory cannot drift from the ignore rules — a producer added without a list entry leaves a worktree
// looking kept for ever, and a list entry without a producer is dead weight a review reads out of the diff.
var RuntimeDirs = []string{"commands", "attachments", "pi-sessions", "pi", "opencode", "vibe", "guard", "codex-schemas"}

// SweepIgnoredDirs are the directory names under a checkout's .aimebu/ whose ignored content the closed-room and stopped-agent
// worktree sweeps treat as regenerable scratch rather than work: reserved scratch and cache under tmp, and tool scratch and logs
// under scratch and logs. Only content under these directories is exempt; a loose file directly in .aimebu/ beside them still
// keeps the worktree. The worktree sweep and reclaim rules read this one list, so both sweeps share it.
var SweepIgnoredDirs = []string{"tmp", "scratch", "logs"}

// RuntimeComponents returns the checkout-relative path components of one runtime directory, for the os.Root walkers that descend one
// level at a time and cannot use a joined absolute path.
func RuntimeComponents(name string) []string {
	return []string{".aimebu", name}
}

// RuntimeSubdir returns one runtime directory joined under a checkout.
func RuntimeSubdir(checkout, name string) string {
	return filepath.Join(checkout, ".aimebu", name)
}

// Ensure creates the checkout-local ignore file when it is missing. Existing
// files are left untouched so an owner can keep their own rules.
func Ensure(checkout string) error {
	dir := filepath.Join(checkout, ".aimebu")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s must be a real directory", dir)
	}
	path := filepath.Join(dir, ".gitignore")
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if errors.Is(err, os.ErrExist) {
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s must be a regular file", path)
		}
		return nil
	}
	if err != nil {
		return err
	}
	defer file.Close()
	if _, err := file.WriteString("*\n"); err != nil {
		return err
	}
	return file.Sync()
}
