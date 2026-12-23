package worktree

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type Orphan struct {
	Name         string `json:"name"`
	Path         string `json:"path"`
	Bytes        int64  `json:"bytes"`
	LastModified string `json:"last_modified"`
	GitStatus    string `json:"git_status"`
	State        string `json:"state"`
	Branch       string `json:"branch,omitempty"`
	DirtyFiles   int    `json:"dirty_files,omitempty"`
	Error        string `json:"error,omitempty"`
	Registered   bool   `json:"-"`
}

// orphanName is the orphan's path relative to the worktrees folder (room_x/tmp/base for a nested one): unique within a repository, since
// every orphan lies under that folder (ListOrphans). The base name stands in only for a path outside it, which is never listed.
func orphanName(worktreeRoot, path string) string {
	if underFolder(worktreeRoot, path) {
		rel, _ := filepath.Rel(worktreeRoot, filepath.Clean(path))
		return filepath.ToSlash(rel)
	}
	return filepath.Base(path)
}

func canonicalOrphanPath(path string) string {
	clean := filepath.Clean(path)
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		return resolved
	}
	return clean
}

// realWorktreesFolder says whether root/.aimebu/worktrees can be trusted as the project's worktrees folder: neither it nor .aimebu is a
// symlink. A container that mounts the project can plant such a link, and every path under it would then name a directory outside the
// project (ensureDirectories refuses the same condition). A folder that does not exist yet is fine.
func realWorktreesFolder(root string) bool {
	for _, path := range []string{filepath.Join(root, ".aimebu"), filepath.Join(root, ".aimebu", "worktrees")} {
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			return true
		}
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return false
		}
	}
	return true
}

// realBetween says whether no directory from worktreeRoot (exclusive) down to target's parent is a symlink, so a lexical path under
// the worktrees folder is also its real location.
func realBetween(worktreeRoot, target string) bool {
	dir := filepath.Dir(target)
	for dir != worktreeRoot && strings.HasPrefix(dir, worktreeRoot+string(filepath.Separator)) {
		info, err := os.Lstat(dir)
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			return false
		}
		dir = filepath.Dir(dir)
	}
	return true
}

// underFolder says whether path lies strictly inside folder (nested levels included), by name.
func underFolder(folder, path string) bool {
	rel, err := filepath.Rel(folder, filepath.Clean(path))
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func ListOrphans(ctx context.Context, root string, owned map[string]bool) ([]Orphan, error) {
	root, _, err := repo(ctx, root)
	if err != nil {
		return nil, err
	}
	rootCommon, err := commonDir(ctx, root)
	if err != nil {
		return nil, err
	}
	ownedCanonical := make(map[string]bool, len(owned)*2)
	for path := range owned {
		ownedCanonical[filepath.Clean(path)] = true
		ownedCanonical[canonicalOrphanPath(path)] = true
	}
	worktreeRoot := filepath.Join(root, ".aimebu", "worktrees")
	opsRoot := filepath.Join(worktreeRoot, operationMarkerDir)
	registered, err := registeredLinkedWorktrees(ctx, root, rootCommon)
	if err != nil {
		return nil, err
	}
	type candidate struct {
		path       string
		registered bool
		branch     string
	}
	candidates := map[string]candidate{}
	folderIsReal := realWorktreesFolder(root)
	for path, branch := range registered {
		// Only a folder under the worktrees folder is an orphan: a worktree anyone registered elsewhere (a gate or feature
		// worktree made by hand) is the person's own, never listed and never reclaimed.
		if !folderIsReal || !underFolder(worktreeRoot, path) || !realBetween(worktreeRoot, filepath.Clean(path)) {
			continue
		}
		if filepath.Clean(path) == opsRoot || underFolder(opsRoot, path) {
			continue
		}
		if reservedTrashPath(worktreeRoot, path) {
			continue
		}
		if ownedCanonical[filepath.Clean(path)] || ownedCanonical[canonicalOrphanPath(path)] {
			continue
		}
		info, err := os.Lstat(path)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		candidates[filepath.Clean(path)] = candidate{path: filepath.Clean(path), registered: true, branch: branch}
	}
	var entries []os.DirEntry
	if folderIsReal {
		entries, err = os.ReadDir(worktreeRoot)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	for _, entry := range entries {
		if entry.Name() == operationMarkerDir || strings.HasPrefix(entry.Name(), trashPrefix) {
			continue
		}
		if !entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		path := filepath.Join(worktreeRoot, entry.Name())
		if _, ok := candidates[filepath.Clean(path)]; ok {
			continue
		}
		if ownedCanonical[filepath.Clean(path)] || ownedCanonical[canonicalOrphanPath(path)] {
			continue
		}
		container := false
		for registeredPath := range registered {
			if strings.HasPrefix(filepath.Clean(registeredPath), filepath.Clean(path)+string(filepath.Separator)) {
				container = true
				break
			}
		}
		if container {
			continue
		}
		info, err := os.Lstat(path)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		candidates[filepath.Clean(path)] = candidate{path: filepath.Clean(path), branch: ""}
	}
	orphans := make([]Orphan, 0, len(candidates))
	for _, item := range candidates {
		orphans = append(orphans, inspectOrphan(ctx, rootCommon, worktreeRoot, item.path, item.registered, item.branch))
	}
	sort.Slice(orphans, func(i, j int) bool {
		if orphans[i].Name != orphans[j].Name {
			return orphans[i].Name < orphans[j].Name
		}
		return orphans[i].Path < orphans[j].Path
	})
	return orphans, nil
}

func registeredLinkedWorktrees(ctx context.Context, root, rootCommon string) (map[string]string, error) {
	output, err := git(ctx, root, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	worktrees := map[string]string{}
	var path, branch string
	flush := func() {
		if path == "" {
			return
		}
		clean := filepath.Clean(path)
		if canonicalOrphanPath(clean) != root {
			if common, err := commonDir(ctx, clean); err == nil && sameRealLocation(common, rootCommon) {
				worktrees[clean] = branch
			}
		}
		path, branch = "", ""
	}
	for _, line := range strings.Split(output, "\n") {
		switch {
		case strings.HasPrefix(line, "worktree "):
			flush()
			path = strings.TrimPrefix(line, "worktree ")
		case strings.HasPrefix(line, "branch refs/heads/"):
			branch = strings.TrimPrefix(line, "branch refs/heads/")
		case line == "":
			flush()
		}
	}
	flush()
	return worktrees, nil
}

func inspectOrphan(ctx context.Context, rootCommon, worktreeRoot, path string, registered bool, branch string) Orphan {
	orphan := Orphan{Name: orphanName(worktreeRoot, path), Path: path, State: "orphan", Registered: registered, GitStatus: "not a worktree"}
	top, topErr := git(ctx, path, "rev-parse", "--show-toplevel")
	isWorktree := false
	if topErr == nil && canonicalOrphanPath(top) == canonicalOrphanPath(path) {
		if common, err := commonDir(ctx, path); err == nil && sameRealLocation(common, rootCommon) {
			isWorktree = true
		}
	}
	if isWorktree {
		if branch == "" {
			if current, err := git(ctx, path, "symbolic-ref", "--quiet", "--short", "HEAD"); err == nil {
				branch = current
			}
		}
		orphan.Branch = branch
		dirty, err := dirtyCount(ctx, path, true)
		if err != nil {
			orphan.GitStatus, orphan.Error = "error", err.Error()
		} else {
			orphan.DirtyFiles = dirty
			if dirty > 0 {
				orphan.GitStatus = "dirty"
			} else {
				orphan.GitStatus = "clean"
			}
		}
	}
	latest := time.Time{}
	if info, err := os.Lstat(path); err == nil {
		latest = info.ModTime()
	}
	_ = filepath.WalkDir(path, func(entry string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if d.IsDir() && d.Name() == ".git" {
			return fs.SkipDir
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		if info.ModTime().After(latest) {
			latest = info.ModTime()
		}
		if !d.IsDir() {
			orphan.Bytes += info.Size()
		}
		return nil
	})
	if !latest.IsZero() {
		orphan.LastModified = latest.UTC().Format(time.RFC3339)
	}
	return orphan
}

// OrphanRemovalOptions controls how an orphan worktree is removed. The zero value preserves ignored files on a non-force
// removal, matching the close sweep; aimebu prune-branches sets RemoveIgnored to keep its documented old semantics.
type OrphanRemovalOptions struct {
	Force bool
	// RemoveIgnored removes ignored files with the worktree instead of preserving the worktree for them. Tracked changes,
	// untracked files, and nested repositories still preserve a non-force removal.
	RemoveIgnored bool
}

// OrphanRemovalDecision is what a non-force removal decides for a path. Registered is false when path is not a worktree of
// the project; Preserved is true when the worktree would be kept, with Reason saying why.
type OrphanRemovalDecision struct {
	Registered bool
	Branch     string
	Preserved  bool
	Reason     string
}

// InspectOrphanRemoval reports the decision a non-force removal with the same removeIgnored setting would make, without
// changing anything. It is the single predicate the removal and dry-run callers such as prune-branches share.
func InspectOrphanRemoval(ctx context.Context, root, path string, removeIgnored bool) (OrphanRemovalDecision, error) {
	root, _, err := repo(ctx, root)
	if err != nil {
		return OrphanRemovalDecision{}, err
	}
	target, err := filepath.Abs(path)
	if err != nil {
		return OrphanRemovalDecision{}, err
	}
	target = filepath.Clean(target)
	rootCommon, err := commonDir(ctx, root)
	if err != nil {
		return OrphanRemovalDecision{}, err
	}
	return inspectOrphanRemoval(ctx, rootCommon, target, true, removeIgnored)
}

func inspectOrphanRemoval(ctx context.Context, rootCommon, target string, checkPreservation, removeIgnored bool) (OrphanRemovalDecision, error) {
	decision := OrphanRemovalDecision{}
	top, topErr := git(ctx, target, "rev-parse", "--show-toplevel")
	if topErr == nil && canonicalOrphanPath(top) == canonicalOrphanPath(target) {
		if common, err := commonDir(ctx, target); err == nil && sameRealLocation(common, rootCommon) {
			decision.Registered = true
		}
	}
	if !decision.Registered {
		if checkPreservation {
			decision.Preserved, decision.Reason = true, "not a git worktree"
			return decision, nil
		}
		if current, err := git(ctx, target, "symbolic-ref", "--quiet", "--short", "HEAD"); err == nil {
			decision.Branch = current
		}
		return decision, nil
	}
	if current, err := git(ctx, target, "symbolic-ref", "--quiet", "--short", "HEAD"); err == nil {
		decision.Branch = current
	}
	if !checkPreservation {
		return decision, nil
	}
	reason, err := preservationReason(ctx, target, removeIgnored)
	if err != nil {
		return OrphanRemovalDecision{}, err
	}
	if reason != "" {
		decision.Preserved, decision.Reason = true, reason
	}
	return decision, nil
}

func preservationReason(ctx context.Context, target string, removeIgnored bool) (string, error) {
	dirty, err := dirtyCount(ctx, target, !removeIgnored)
	if err != nil {
		return "", err
	}
	if dirty > 0 {
		return fmt.Sprintf("%d uncommitted or generated files", dirty), nil
	}
	return nestedRepos(ctx, target)
}

func RemoveOrphan(ctx context.Context, root, path string, force bool) (Result, error) {
	return RemoveOrphanGuardedWithOptions(ctx, root, path, OrphanRemovalOptions{Force: force}, nil)
}

func RemoveOrphanGuarded(ctx context.Context, root, path string, force bool, guard Guard) (Result, error) {
	return RemoveOrphanGuardedWithOptions(ctx, root, path, OrphanRemovalOptions{Force: force}, guard)
}

func RemoveOrphanGuardedWithOptions(ctx context.Context, root, path string, opts OrphanRemovalOptions, guard Guard) (Result, error) {
	root, exclude, err := repo(ctx, root)
	if err != nil {
		return Result{}, err
	}
	target, err := filepath.Abs(path)
	if err != nil {
		return Result{}, err
	}
	target = filepath.Clean(target)
	result := Result{Path: target}
	return locked(ctx, exclude, func() (Result, error) {
		if err := checkGuard(ctx, guard, target); err != nil {
			return Result{}, err
		}
		marker, err := beginOperation(root, "remove_orphan", target)
		if err != nil {
			return Result{}, err
		}
		defer marker.remove()
		if err := checkActiveOperations(filepath.Join(root, ".aimebu", "worktrees", operationMarkerDir), marker); err != nil {
			return Result{}, err
		}
		info, err := os.Lstat(target)
		if errors.Is(err, os.ErrNotExist) {
			result.State = "removed"
			return result, nil
		}
		if err != nil {
			return Result{}, err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return Result{}, problem("unsafe_path", "orphan worktree path must be a real directory")
		}
		if canonicalOrphanPath(target) == root {
			return Result{}, problem("unsafe_path", "the project checkout is not an orphan worktree")
		}
		worktreeRoot := filepath.Join(root, ".aimebu", "worktrees")
		if !underFolder(worktreeRoot, target) {
			return Result{}, problem("unsafe_path", "path is not under the project's worktrees folder")
		}
		if !realWorktreesFolder(root) || !realBetween(worktreeRoot, target) {
			return Result{}, problem("unsafe_path", ".aimebu worktree parent must be a real directory")
		}
		opsRoot := filepath.Join(worktreeRoot, operationMarkerDir)
		if target == opsRoot || underFolder(opsRoot, target) {
			return Result{}, problem("unsafe_path", "the worktree operation markers folder is not an orphan worktree")
		}
		if reservedTrashPath(worktreeRoot, target) {
			return Result{}, problem("unsafe_path", "the hidden worktree trash is not an orphan worktree")
		}
		rootCommon, err := commonDir(ctx, root)
		if err != nil {
			return Result{}, err
		}
		decision, err := inspectOrphanRemoval(ctx, rootCommon, target, !opts.Force, opts.RemoveIgnored)
		if err != nil {
			return Result{}, err
		}
		result.Branch = decision.Branch
		if !opts.Force && decision.Preserved {
			result.State, result.Reason = "preserved", decision.Reason
			return result, nil
		}
		if err := removeWorktreeAtomically(ctx, root, rootCommon, target); err != nil {
			return Result{}, err
		}
		result.State = "removed"
		return result, nil
	})
}
