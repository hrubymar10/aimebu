package worktree

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/hrubymar10/aimebu/v2/internal/runtimeignore"
)

type ReclaimedDir struct {
	Path  string `json:"path"`
	Bytes int64  `json:"bytes"`
}

// CleanupIssue says what a build-output reclaim could not do, so a kept worktree never silently loses its build directories.
// safety_skip is a candidate the safeguard kept on purpose: a nested repository in, above or below it, a symlink on its way,
// or a scan that could not finish (an unreadable path, too many entries, a cancelled context). io_error is a candidate the run
// stopped on: its size walk or its removal failed, and the directories removed before it are still in the answer.
type CleanupIssue struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Path    string `json:"path,omitempty"`
}

const (
	cleanupSafetySkip = "safety_skip"
	cleanupIOError    = "io_error"
)

// removeAll removes a candidate directory tree; tests swap it to inject a removal failure.
var removeAll = os.RemoveAll

// Guard is the supervisor's last look before a worktree folder is changed: whether an active process (a turn or a
// run_command job) works in it, or whether a room or agent record owns it.
type Guard func(ctx context.Context, target string) (inUse, owned bool, err error)

func checkGuard(ctx context.Context, guard Guard, target string) error {
	if guard == nil {
		return nil
	}
	inUse, owned, err := guard(ctx, target)
	if err != nil {
		return err
	}
	if inUse {
		return problem("worktree_in_use", "an active agent or command still works in this worktree")
	}
	if owned {
		return problem("worktree_owned", "a room or agent record owns this worktree")
	}
	return nil
}

// ReclaimBuildOutput plans (dryRun) or removes the ignored reclaimable build directories of the worktree at path. The answer
// carries the directories removed (or, for a dry run, the ones it would remove) in Reclaimed, and CleanupIssues naming the
// candidates it kept (a safety skip) or the failure that stopped the run. The error is non-nil only when the run stopped early;
// whatever it removed before that is still in the answer, so a partial reclaim never loses the caller's own result.
func ReclaimBuildOutput(ctx context.Context, path string, reclaimable []string, dryRun bool) (Result, error) {
	return ReclaimBuildOutputGuarded(ctx, path, reclaimable, dryRun, nil)
}

// reclaimRoot resolves path to its own Git worktree root. repo() refuses a folder below another repository's top level with
// not_git_root (and a broken or stale worktree pointer with not_git_repo), which for a reclaim names the ordinary case of a
// leftover folder under an orphan worktrees directory or a folder whose worktree registration is gone: the folder belongs to
// no worktree of its own, so reclaim skips it with not_worktree_root instead of failing without end. A Git that cannot run at
// all stays a failure.
func reclaimRoot(ctx context.Context, path string) (string, string, error) {
	root, exclude, err := repo(ctx, path)
	var problem *Error
	if errors.As(err, &problem) {
		if problem.Code == "not_git_root" || problem.Code == "not_git_repo" ||
			problem.Code == "git_unusable" && strings.Contains(problem.Error(), "gitfile does not point to a valid repository") {
			return "", "", &Error{Code: "not_worktree_root", Err: errors.New("folder is not a Git worktree root")}
		}
	}
	return root, exclude, err
}

// ReclaimBuildOutputGuarded is ReclaimBuildOutput with the supervisor's last look (Guard) before anything changes.
func ReclaimBuildOutputGuarded(ctx context.Context, path string, reclaimable []string, dryRun bool, guard Guard) (Result, error) {
	root, exclude, err := reclaimRoot(ctx, path)
	if err != nil {
		return Result{}, err
	}
	result := Result{Path: root}
	_, err = locked(ctx, exclude, func() (Result, error) {
		if err := checkGuard(ctx, guard, root); err != nil {
			return Result{}, err
		}
		if !dryRun {
			projectRoot, err := projectWorktreeRoot(ctx, root)
			if err != nil {
				return Result{}, err
			}
			marker, err := beginOperation(projectRoot, "reclaim", root)
			if err != nil {
				return Result{}, err
			}
			defer marker.remove()
			if err := checkActiveOperations(filepath.Join(projectRoot, ".aimebu", "worktrees", operationMarkerDir), marker); err != nil {
				return Result{}, err
			}
			sweepLeftoverTrashLocked(projectRoot)
		}
		result.Reclaimed, result.CleanupIssues, err = reclaimBuildOutputLocked(ctx, root, reclaimable, dryRun)
		return Result{}, err
	})
	return result, err
}

// reclaimBuildOutputLocked plans or removes the ignored reclaimable build directories below root (the caller holds the
// repository's lock). It answers the directories removed (or, for a dry run, the ones it would remove), the issues for the
// candidates it kept, and an error only when the run stopped early: the git status failed, or a candidate's size walk or
// removal failed (that candidate's issue names it, and what was removed before it is in the answer).
func reclaimBuildOutputLocked(ctx context.Context, root string, reclaimable []string, dryRun bool) (reclaimed []ReclaimedDir, issues []CleanupIssue, err error) {
	set := reclaimableSet(reclaimable)
	output, err := GitCommand(ctx, root, "status", "--porcelain=v1", "-z", "--ignored=matching").Output()
	if err != nil {
		return nil, nil, err
	}
	var candidates []string
	entries := bytes.Split(output, []byte{0})
	for i := 0; i < len(entries) && len(entries[i]) > 0; i++ {
		entry := entries[i]
		if len(entry) < 3 {
			return nil, nil, errors.New("malformed Git status output")
		}
		if entry[0] == 'R' || entry[1] == 'R' || entry[0] == 'C' || entry[1] == 'C' {
			i++
		}
		if entry[0] != '!' || entry[1] != '!' {
			continue
		}
		name := string(entry[3:])
		if !strings.HasSuffix(name, "/") {
			continue
		}
		rel := strings.TrimSuffix(name, "/")
		if rel == "" || rel == "." || rel == ".git" || strings.HasPrefix(rel, ".git/") {
			continue
		}
		if rel == ".aimebu" {
			// Git collapses the whole .aimebu into one ignored entry when nothing inside is tracked, hiding what is below
			// it: the sweep-exempt directories inside it are still candidates, the runtime files beside them never are.
			for _, dir := range runtimeignore.SweepIgnoredDirs {
				candidates = append(candidates, ".aimebu/"+dir)
			}
			continue
		}
		if sweepIgnoredPath(name) {
			// Exempt scratch, cache and logs below the shared sweep directories are reclaimable like build output; the
			// safeguard below still proves the tree plain before anything is removed.
		} else if strings.HasPrefix(rel, ".aimebu/") {
			continue
		} else if !reclaimableTarget(name, set) {
			continue
		}
		candidates = append(candidates, rel)
	}
	sort.Slice(candidates, func(i, j int) bool {
		di, dj := strings.Count(candidates[i], "/"), strings.Count(candidates[j], "/")
		if di != dj {
			return di < dj
		}
		return candidates[i] < candidates[j]
	})
	// A child candidate may not be removed after its parent was removed either (already gone) or kept: the parent's safeguard
	// answer covers everything below it, so a kept parent keeps its whole subtree.
	kept := func(parents []string, rel string) bool {
		for _, parent := range parents {
			if rel == parent || strings.HasPrefix(rel, parent+"/") {
				return true
			}
		}
		return false
	}
	var accepted, skippedParents []string
	for _, rel := range candidates {
		if kept(accepted, rel) || kept(skippedParents, rel) {
			continue
		}
		abs := filepath.Join(root, filepath.FromSlash(rel))
		clean := filepath.Clean(abs)
		prefix := root + string(filepath.Separator)
		if !strings.HasPrefix(clean, prefix) {
			return reclaimed, issues, problem("unsafe_path", "ignored build directory escapes the worktree")
		}
		info, err := os.Lstat(clean)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			issues = append(issues, CleanupIssue{Code: cleanupIOError, Message: err.Error(), Path: rel})
			return reclaimed, issues, err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		// The safeguard runs before the size walk, before the candidate is accepted and before a dry run reports it: a
		// candidate that cannot be proven plain is kept, never reported as removable.
		if why := reclaimGuard(ctx, root, rel); why != "" {
			issues = append(issues, CleanupIssue{Code: cleanupSafetySkip, Message: why, Path: rel})
			skippedParents = append(skippedParents, rel)
			continue
		}
		bytesFreed, err := reclaimSize(ctx, clean)
		if err != nil {
			issues = append(issues, CleanupIssue{Code: cleanupIOError, Message: err.Error(), Path: rel})
			return reclaimed, issues, err
		}
		accepted = append(accepted, rel)
		if !dryRun {
			if err := removeTree(clean); err != nil {
				issues = append(issues, CleanupIssue{Code: cleanupIOError, Message: err.Error(), Path: rel})
				return reclaimed, issues, fmt.Errorf("could not remove %s: %w", rel, err)
			}
		}
		reclaimed = append(reclaimed, ReclaimedDir{Path: clean, Bytes: bytesFreed})
	}
	return reclaimed, issues, nil
}

// reclaimGuard answers why a candidate build directory must stay ("" when the reclaim may remove it). It runs no git and reads
// no nested repository's config: every path component between the worktree root and the candidate is lstat'ed (a symlink keeps
// the candidate), every directory between them is read for a .git entry (the candidate would sit inside an embedded repository),
// and the tree below the candidate is walked the same git-free way (walkGitFree), refusing a .git entry or a symlink anywhere
// below it. A path that cannot be read, more than maxNestedScan entries, or a cancelled context keeps the candidate too: when
// unsure, keep.
func reclaimGuard(ctx context.Context, root, rel string) string {
	parts := strings.Split(rel, "/")
	abs := root
	for i, part := range parts[:len(parts)-1] {
		abs = filepath.Join(abs, part)
		where := strings.Join(parts[:i+1], "/")
		info, err := os.Lstat(abs)
		if err != nil {
			return "could not read " + where
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "spans a symlink at " + where
		}
		if !info.IsDir() {
			return "spans a file at " + where
		}
		entries, err := os.ReadDir(abs)
		if err != nil {
			return "could not read " + where
		}
		for _, entry := range entries {
			if entry.Name() == ".git" {
				return "an embedded repository at " + where + "/.git"
			}
		}
	}
	clean := filepath.Join(root, filepath.FromSlash(rel))
	info, err := os.Lstat(clean)
	if err != nil {
		return "could not read " + rel
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "spans a symlink at " + rel
	}
	if !info.IsDir() {
		return "spans a file at " + rel
	}
	return walkGitFree(ctx, root, rel, rel, false, true)
}

func reclaimSize(ctx context.Context, path string) (int64, error) {
	var total int64
	err := filepath.WalkDir(path, func(entry string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		total += info.Size()
		return nil
	})
	return total, err
}
