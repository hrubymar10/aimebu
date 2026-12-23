package worktree

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// scratchListLimit is the most paths each scratch category lists in one answer. Totals count every path and
// ScratchTruncated says a list was cut; a discarded category must not be truncated, so the person sees and confirms every
// path that will be deleted.
const scratchListLimit = 200

type workStatus struct {
	tracked        int
	untracked      []string
	untrackedTotal int
	ignored        []string
	ignoredTotal   int
	truncated      bool
}

// statusWork classifies a worktree's status into tracked changes, untracked non-ignored paths, and ignored non-build paths
// (aimebu's own runtime ignored files and reclaimable build output are not work). With limit <= 0 every path is listed;
// with a positive limit each list stops at limit and truncated records that something was left out. The totals always
// count everything. In closed-room mode the reserved scratch and cache under .aimebu/tmp is not work either (the sweeps
// may remove it with the worktree), while the scratch listing still reports it so a person can discard it by hand.
func statusWork(ctx context.Context, path string, reclaimable map[string]bool, limit int, closedRoom bool) (workStatus, error) {
	var status workStatus
	output, err := GitCommand(ctx, path, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--ignored").Output()
	if err != nil {
		return status, err
	}
	add := func(list *[]string, total *int, name string) {
		*total++
		if limit <= 0 || len(*list) < limit {
			*list = append(*list, name)
		} else {
			status.truncated = true
		}
	}
	entries := bytes.Split(output, []byte{0})
	for i := 0; i < len(entries) && len(entries[i]) > 0; i++ {
		entry := entries[i]
		if len(entry) < 3 {
			return status, errors.New("malformed Git status output")
		}
		name := string(entry[3:])
		if entry[0] == '!' && entry[1] == '!' {
			if name == ".aimebu" || name == ".aimebu/" {
				// Git may report the whole .aimebu/ directory as one ignored entry. Its subdirectories are aimebu's own runtime
				// (commands, attachments, sessions, the guard shim); a loose file directly in it is a person's scratch file and is work.
				loose, err := looseAdapterFiles(filepath.Join(path, ".aimebu"))
				if err != nil {
					return status, err
				}
				for _, rel := range loose {
					add(&status.ignored, &status.ignoredTotal, rel)
				}
				continue
			}
			if closedRoom && (name == ".aimebu/tmp" || name == ".aimebu/tmp/" || strings.HasPrefix(name, ".aimebu/tmp/")) {
				// Reserved scratch and cache: the sweeps may remove it with the worktree, so it never keeps one.
				continue
			}
			if ignoredAdapterPath(name) || reclaimableIgnored(name, reclaimable) {
				continue
			}
			add(&status.ignored, &status.ignoredTotal, strings.TrimSuffix(name, "/"))
			continue
		}
		if entry[0] == '?' && entry[1] == '?' {
			add(&status.untracked, &status.untrackedTotal, strings.TrimSuffix(name, "/"))
			continue
		}
		status.tracked++
		if entry[0] == 'R' || entry[1] == 'R' || entry[0] == 'C' || entry[1] == 'C' {
			i++ // Porcelain -z adds the original path after a rename or copy.
		}
	}
	return status, nil
}

// scratchResult turns a classification into the fields carried by the worktree status and scratch endpoints. The digest
// covers the category lists and each path's lstat metadata without following symlinks, so a path added, removed or changed
// after the list was shown gives a different digest.
func scratchResult(path, branch, baseRef, baseCommit string, status workStatus) Result {
	digest := sha256.New()
	fmt.Fprintf(digest, "v1\ntracked=%d\nuntracked_total=%d\nignored_total=%d\ntruncated=%t\n",
		status.tracked, status.untrackedTotal, status.ignoredTotal, status.truncated)
	writeDigestPath := func(category, rel string) {
		fmt.Fprintf(digest, "%s\x00%s\x00", category, rel)
		info, err := os.Lstat(filepath.Join(path, filepath.FromSlash(rel)))
		if err != nil {
			fmt.Fprintf(digest, "error=%v\n", err)
			return
		}
		fmt.Fprintf(digest, "mode=%d\nsize=%d\nmtime=%d\n", uint32(info.Mode()), info.Size(), info.ModTime().UnixNano())
	}
	for _, rel := range status.untracked {
		writeDigestPath("untracked", rel)
	}
	for _, rel := range status.ignored {
		writeDigestPath("ignored", rel)
	}
	return Result{
		Path: path, Branch: branch, BaseRef: baseRef, BaseCommit: baseCommit, State: "ready",
		TrackedChanges: status.tracked,
		UntrackedPaths: status.untracked, UntrackedTotal: status.untrackedTotal,
		IgnoredPaths: status.ignored, IgnoredTotal: status.ignoredTotal,
		ScratchTruncated: status.truncated, PathsDigest: hex.EncodeToString(digest.Sum(nil)),
	}
}

// InspectScratch reports the scratch content of a room's worktree without changing anything: tracked changes, untracked
// non-ignored paths, and ignored non-build paths (the same keep rules as the close sweep), capped with totals.
func InspectScratch(ctx context.Context, root, roomID, baseRef, baseCommit string, reclaimable []string) (Result, error) {
	root, _, err := repo(ctx, root)
	if err != nil {
		return Result{}, err
	}
	path, branch, err := pathAndBranch(root, roomID)
	if err != nil {
		return Result{}, err
	}
	result := Result{Path: path, Branch: branch, BaseRef: baseRef, BaseCommit: baseCommit, State: "removed"}
	if err := validateRoomWorktree(ctx, root, path, branch); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return result, nil
		}
		return Result{}, err
	}
	status, err := statusWork(ctx, path, reclaimableSet(reclaimable), scratchListLimit, false)
	if err != nil {
		return Result{}, err
	}
	return scratchResult(path, branch, baseRef, baseCommit, status), nil
}

// validateRoomWorktree checks that path is a real directory holding the room's branch in the same repository as root.
func validateRoomWorktree(ctx context.Context, root, path, branch string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return problem("unsafe_path", "worktree path must be a real directory")
	}
	current, err := git(ctx, path, "symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil || current != branch {
		return problem("branch_conflict", "worktree path does not use the room branch")
	}
	rootCommon, rootErr := commonDir(ctx, root)
	pathCommon, pathErr := commonDir(ctx, path)
	if rootErr != nil || pathErr != nil || !sameRealLocation(rootCommon, pathCommon) {
		return problem("path_exists", "worktree path belongs to another repository")
	}
	return nil
}

// DiscardScratch deletes the listed paths of one scratch category (untracked or ignored) from a room's worktree and leaves
// the worktree itself. It re-checks everything under the worktree lock: the path is the room's branch in the same
// repository, no nested repository, the guard names no active agent/command or other owner, no tracked change exists, the
// list is not truncated, and the digest still matches the classification the person was shown. Every path is checked
// without following symlinks before any of them is removed through the worktree's OS root, so a refused path leaves the
// whole category in place and the error names it.
func DiscardScratch(ctx context.Context, root, roomID, baseRef, baseCommit, category, digest string, reclaimable []string, guard Guard) (Result, error) {
	if category != "untracked" && category != "ignored" {
		return Result{}, problem("invalid_category", "category must be untracked or ignored")
	}
	root, exclude, err := repo(ctx, root)
	if err != nil {
		return Result{}, err
	}
	return locked(ctx, exclude, func() (Result, error) {
		path, branch, err := pathAndBranch(root, roomID)
		if err != nil {
			return Result{}, err
		}
		marker, err := beginOperation(root, "discard_scratch", path)
		if err != nil {
			return Result{}, err
		}
		defer marker.remove()
		if err := checkActiveOperations(filepath.Join(root, ".aimebu", "worktrees", operationMarkerDir), marker); err != nil {
			return Result{}, err
		}
		if err := validateRoomWorktree(ctx, root, path, branch); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return Result{}, problem("not_found", "worktree does not exist")
			}
			return Result{}, err
		}
		nested, err := nestedRepos(ctx, path)
		if err != nil {
			return Result{}, err
		}
		if nested != "" {
			return Result{}, problem("nested_repo", "worktree "+nested+"; scratch discard is refused")
		}
		if err := checkGuard(ctx, guard, path); err != nil {
			return Result{}, err
		}
		status, err := statusWork(ctx, path, reclaimableSet(reclaimable), scratchListLimit, false)
		if err != nil {
			return Result{}, err
		}
		if status.truncated {
			return Result{}, problem("scratch_truncated", "too many scratch files to discard safely; remove them by hand")
		}
		if status.tracked > 0 {
			return Result{}, problem("tracked_changes", "the worktree has tracked changes; scratch discard is refused")
		}
		current := scratchResult(path, branch, baseRef, baseCommit, status)
		if digest == "" || digest != current.PathsDigest {
			return Result{}, problem("scratch_changed", "the scratch list changed since it was shown; reload it and confirm again")
		}
		paths := status.untracked
		if category == "ignored" {
			paths = status.ignored
		}
		result := Result{Path: path, Branch: branch, BaseRef: baseRef, BaseCommit: baseCommit, State: "scratch_discarded"}
		if len(paths) == 0 {
			return result, nil
		}
		args := append([]string{"ls-files", "-z", "--"}, paths...)
		tracked, err := GitCommand(ctx, path, args...).Output()
		if err != nil {
			return Result{}, err
		}
		if len(tracked) > 0 {
			return Result{}, problem("tracked_changes", "a scratch path is tracked; scratch discard is refused")
		}
		workRoot, err := os.OpenRoot(path)
		if err != nil {
			return Result{}, err
		}
		defer workRoot.Close()
		for _, rel := range paths {
			if err := checkScratchPath(workRoot, rel); err != nil {
				return Result{}, err
			}
		}
		for _, rel := range paths {
			if err := removeScratchPath(workRoot, rel); err != nil {
				return Result{}, err
			}
			result.ScratchRemoved++
		}
		return result, nil
	})
}

func checkScratchPath(workRoot *os.Root, rel string) error {
	if !safeScratchPath(rel) {
		return problem("unsafe_path", fmt.Sprintf("scratch path %q is not a safe relative path", rel))
	}
	parts := strings.Split(rel, "/")
	prefix := ""
	var final os.FileInfo
	for i, part := range parts {
		if prefix == "" {
			prefix = part
		} else {
			prefix += "/" + part
		}
		info, err := workRoot.Lstat(prefix)
		if errors.Is(err, os.ErrNotExist) {
			return problem("scratch_changed", fmt.Sprintf("scratch path %q changed since it was shown; reload it and confirm again", rel))
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return problem("unsafe_path", fmt.Sprintf("scratch path %q contains a symlink", rel))
		}
		if i < len(parts)-1 && !info.IsDir() {
			return problem("unsafe_path", fmt.Sprintf("scratch path %q has a non-directory parent", rel))
		}
		final = info
	}
	if final.IsDir() {
		return problem("unsafe_path", fmt.Sprintf("scratch path %q is a directory", rel))
	}
	return nil
}

func removeScratchPath(workRoot *os.Root, rel string) error {
	if err := workRoot.Remove(rel); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return problem("scratch_changed", fmt.Sprintf("scratch path %q changed since it was shown; reload it and confirm again", rel))
		}
		return err
	}
	return nil
}

func safeScratchPath(rel string) bool {
	if rel == "" || rel == "." || strings.ContainsRune(rel, 0) || !filepath.IsLocal(filepath.FromSlash(rel)) {
		return false
	}
	clean := filepath.ToSlash(filepath.Clean(filepath.FromSlash(rel)))
	return clean == rel && !strings.HasPrefix(rel, "../")
}
