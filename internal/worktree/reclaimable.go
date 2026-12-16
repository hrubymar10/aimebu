package worktree

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// DefaultReclaimableBuildDirs is the default value of the project setting "reclaimable build dirs": directory names whose ignored
// contents the close sweep may delete with a closed room's worktree. Build output is regenerable, while any other ignored file is treated
// as work a person may want, so it keeps the worktree.
var DefaultReclaimableBuildDirs = []string{"target", "node_modules", "dist", "build", ".venv", "__pycache__", ".gradle"}

const (
	reclaimableDirsLimit = 64
	reclaimableNameLimit = 128
	maxSizeWalk          = 200000
	keptReasonPaths      = 3
)

// ParseReclaimableBuildDirs parses the stored setting (comma- or newline-separated) into directory names. A name is a single path
// component: it may not be empty, "." or "..", and may not contain a path separator or NUL. Repeated names are dropped.
func ParseReclaimableBuildDirs(text string) ([]string, error) {
	fields := strings.FieldsFunc(text, func(r rune) bool { return r == ',' || r == '\n' || r == '\r' })
	dirs := make([]string, 0, len(fields))
	seen := make(map[string]bool, len(fields))
	for _, field := range fields {
		name := strings.TrimSpace(field)
		if name == "" || seen[name] {
			continue
		}
		if name == "." || name == ".." || strings.ContainsAny(name, `/\`) || strings.ContainsRune(name, 0) {
			return nil, fmt.Errorf("%q is not a directory name", name)
		}
		if len(name) > reclaimableNameLimit {
			return nil, fmt.Errorf("%q is longer than %d bytes", name, reclaimableNameLimit)
		}
		if len(dirs) >= reclaimableDirsLimit {
			return nil, fmt.Errorf("at most %d directory names", reclaimableDirsLimit)
		}
		seen[name] = true
		dirs = append(dirs, name)
	}
	return dirs, nil
}

// ReclaimableBuildDirsText is how the setting is stored and shown: comma separated.
func ReclaimableBuildDirsText(dirs []string) string {
	return strings.Join(dirs, ", ")
}

// reclaimableSet turns the project's directory names into the lookup the status walk uses.
func reclaimableSet(dirs []string) map[string]bool {
	set := make(map[string]bool, len(dirs))
	for _, dir := range dirs {
		set[dir] = true
	}
	return set
}

// reclaimableIgnored says whether an ignored path is reclaimable build output: one of its directory components equals a listed directory
// name, so a nested node_modules counts. The path's last component counts only when the path is a directory (git reports one with a
// trailing slash): an ignored regular file whose own name equals a listed directory name, such as a file named build, is a person's
// file and keeps the worktree.
func reclaimableIgnored(name string, reclaimable map[string]bool) bool {
	if len(reclaimable) == 0 {
		return false
	}
	trimmed := strings.TrimSuffix(name, "/")
	parts := strings.Split(trimmed, "/")
	if len(trimmed) == len(name) {
		parts = parts[:len(parts)-1] // a regular file's own name is never a listed directory
	}
	for _, part := range parts {
		if reclaimable[part] {
			return true
		}
	}
	return false
}

// reclaimableTarget says whether an ignored directory itself is one of the listed build directory names. Reclaim removes only
// directories whose own name is listed, so a tracked directory such as build/ does not make an ignored child reclaimable; the
// closed-room sweep still uses reclaimableIgnored so a nested node_modules removes the worktree.
func reclaimableTarget(name string, reclaimable map[string]bool) bool {
	if len(reclaimable) == 0 {
		return false
	}
	trimmed := strings.TrimSuffix(name, "/")
	if trimmed == "" {
		return false
	}
	if i := strings.LastIndexByte(trimmed, '/'); i >= 0 {
		trimmed = trimmed[i+1:]
	}
	return reclaimable[trimmed]
}

// closedRoomWork reports what keeps a closed room's worktree as work: uncommitted and untracked non-ignored entries, and ignored entries
// that are neither reclaimable build output nor aimebu's own .aimebu/ runtime files. kept is the ignored entries that keep it, in the
// order git prints them, for the preserved reason. A status that fails is an error, as in dirtyCount.
func closedRoomWork(ctx context.Context, path string, reclaimable map[string]bool) (dirty int, kept []string, err error) {
	output, err := GitCommand(ctx, path, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--ignored").Output()
	if err != nil {
		return 0, nil, err
	}
	entries := bytes.Split(output, []byte{0})
	for i := 0; i < len(entries) && len(entries[i]) > 0; i++ {
		entry := entries[i]
		if len(entry) < 3 {
			return 0, nil, errors.New("malformed Git status output")
		}
		name := string(entry[3:])
		if entry[0] == '!' && entry[1] == '!' {
			if name == ".aimebu" || name == ".aimebu/" {
				// Git may report the whole .aimebu/ directory as one ignored entry. Its subdirectories are aimebu's own runtime
				// (commands, attachments, sessions, the guard shim); a loose file directly in it is a person's scratch file and is work.
				loose, err := looseAdapterFiles(filepath.Join(path, ".aimebu"))
				if err != nil {
					return 0, nil, err
				}
				kept = append(kept, loose...)
				continue
			}
			if ignoredAdapterPath(name) || reclaimableIgnored(name, reclaimable) {
				continue
			}
			kept = append(kept, strings.TrimSuffix(name, "/"))
			continue
		}
		dirty++
		if entry[0] == 'R' || entry[1] == 'R' || entry[0] == 'C' || entry[1] == 'C' {
			i++ // Porcelain -z adds the original path after a rename or copy.
		}
	}
	return dirty, kept, nil
}

// ignoredAdapterPath says whether an ignored path is aimebu's own runtime file, which is not the room's work: the adapter writes command
// logs, attachments, harness session state and the git guard's shim under .aimebu/ in subdirectories of its own. A loose file directly in
// .aimebu/ (anything but its own .gitignore) is a person's scratch file, not aimebu's, so it keeps the worktree.
func ignoredAdapterPath(name string) bool {
	name = strings.TrimSuffix(name, "/")
	if name == ".aimebu" {
		return true
	}
	rest, ok := strings.CutPrefix(name, ".aimebu/")
	if !ok {
		return false
	}
	if rest == ".gitignore" {
		return true
	}
	first, _, _ := strings.Cut(rest, "/")
	// Keep this list in step with every directory aimebu or an adapter creates under a checkout's .aimebu/: command logs
	// (internal/supervisor/commands.go:374), attachments (internal/agenttools/attachment_file.go:195), the git guard's shim
	// (internal/adapter/gitshim.go:119, gitShimRelDir), pi sessions and markers (internal/adapter/pi/pi.go:121,
	// internal/adapter/pi/layer.go:58, internal/supervisor/legacy_copy.go:42), opencode
	// (internal/adapter/opencode/opencode.go:135), vibe (internal/adapter/vibe/vibe.go:141) and codex schemas
	// (internal/adapter/codex/codex.go:375). A new harness that writes a runtime directory under .aimebu/ must add it here, or its
	// closed worktrees will look kept for ever.
	switch first {
	case "commands", "attachments", "pi-sessions", "pi", "opencode", "vibe", "guard", "codex-schemas":
		return true
	}
	return false
}

// looseAdapterFiles lists the files directly under .aimebu/ other than its own .gitignore: aimebu keeps its runtime in subdirectories
// there, so a loose file is a scratch file a person wrote, and it keeps the worktree. A missing directory has none.
func looseAdapterFiles(dir string) ([]string, error) {
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		// A symlink or a file where aimebu keeps its runtime directory is not aimebu's; keep the worktree rather than read through it.
		return []string{".aimebu"}, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var loose []string
	for _, entry := range entries {
		if entry.IsDir() || entry.Name() == ".gitignore" {
			continue
		}
		loose = append(loose, ".aimebu/"+entry.Name())
	}
	return loose, nil
}

// keptIgnoredReason names how much non-reclaimable ignored content keeps a closed room's worktree, and the first few paths, so a person
// can clean it up by hand. The size is recursive and bounded by maxSizeWalk entries; a path that cannot be read adds nothing.
func keptIgnoredReason(ctx context.Context, path string, kept []string) string {
	var total int64
	seen := 0
	for _, rel := range kept {
		total += pathSize(ctx, filepath.Join(path, rel), &seen)
		if ctx.Err() != nil {
			break
		}
	}
	shown := kept
	suffix := ""
	if len(shown) > keptReasonPaths {
		shown = shown[:keptReasonPaths]
		suffix = ", ..."
	}
	word := "files"
	if len(kept) == 1 {
		word = "file"
	}
	return fmt.Sprintf("%d ignored %s kept (%s): %s%s", len(kept), word, formatSize(total), strings.Join(shown, ", "), suffix)
}

func pathSize(ctx context.Context, path string, seen *int) int64 {
	info, err := os.Lstat(path)
	if err != nil {
		return 0
	}
	if !info.IsDir() {
		return info.Size()
	}
	var total int64
	_ = filepath.WalkDir(path, func(entry string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil // a file that vanished mid-walk is not an error
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		*seen++
		if *seen > maxSizeWalk {
			return fs.SkipAll
		}
		if d.IsDir() {
			return nil
		}
		if fi, err := d.Info(); err == nil {
			total += fi.Size()
		}
		return nil
	})
	return total
}

func formatSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGT"[exp])
}
