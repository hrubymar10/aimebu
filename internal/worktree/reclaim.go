package worktree

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type ReclaimedDir struct {
	Path  string `json:"path"`
	Bytes int64  `json:"bytes"`
}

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

func ReclaimBuildOutput(ctx context.Context, path string, reclaimable []string, dryRun bool) ([]ReclaimedDir, error) {
	return ReclaimBuildOutputGuarded(ctx, path, reclaimable, dryRun, nil)
}

func ReclaimBuildOutputGuarded(ctx context.Context, path string, reclaimable []string, dryRun bool, guard Guard) ([]ReclaimedDir, error) {
	root, exclude, err := repo(ctx, path)
	if err != nil {
		return nil, err
	}
	var reclaimed []ReclaimedDir
	_, err = locked(exclude, func() (Result, error) {
		if err := checkGuard(ctx, guard, root); err != nil {
			return Result{}, err
		}
		var reclaimErr error
		reclaimed, reclaimErr = reclaimBuildOutputLocked(ctx, root, reclaimable, dryRun)
		return Result{}, reclaimErr
	})
	return reclaimed, err
}

func reclaimBuildOutputLocked(ctx context.Context, root string, reclaimable []string, dryRun bool) ([]ReclaimedDir, error) {
	var reclaimed []ReclaimedDir
	set := reclaimableSet(reclaimable)
	if len(set) == 0 {
		return nil, nil
	}
	output, err := GitCommand(ctx, root, "status", "--porcelain=v1", "-z", "--ignored=matching").Output()
	if err != nil {
		return nil, err
	}
	var candidates []string
	entries := bytes.Split(output, []byte{0})
	for i := 0; i < len(entries) && len(entries[i]) > 0; i++ {
		entry := entries[i]
		if len(entry) < 3 {
			return nil, errors.New("malformed Git status output")
		}
		if entry[0] == 'R' || entry[1] == 'R' || entry[0] == 'C' || entry[1] == 'C' {
			i++
		}
		if entry[0] != '!' || entry[1] != '!' {
			continue
		}
		name := string(entry[3:])
		if !strings.HasSuffix(name, "/") || !reclaimableIgnored(name, set) {
			continue
		}
		rel := strings.TrimSuffix(name, "/")
		if rel == "" || rel == "." || rel == ".git" || rel == ".aimebu" || strings.HasPrefix(rel, ".git/") || strings.HasPrefix(rel, ".aimebu/") {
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
	var accepted []string
	for _, rel := range candidates {
		nested := false
		for _, parent := range accepted {
			if rel == parent || strings.HasPrefix(rel, parent+"/") {
				nested = true
				break
			}
		}
		if nested {
			continue
		}
		abs := filepath.Join(root, filepath.FromSlash(rel))
		clean := filepath.Clean(abs)
		prefix := root + string(filepath.Separator)
		if !strings.HasPrefix(clean, prefix) {
			return nil, problem("unsafe_path", "ignored build directory escapes the worktree")
		}
		info, err := os.Lstat(clean)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		bytesFreed, err := reclaimSize(ctx, clean)
		if err != nil {
			return nil, err
		}
		accepted = append(accepted, rel)
		if !dryRun {
			if err := os.RemoveAll(clean); err != nil {
				return nil, fmt.Errorf("could not remove %s: %w", rel, err)
			}
		}
		reclaimed = append(reclaimed, ReclaimedDir{Path: clean, Bytes: bytesFreed})
	}
	return reclaimed, nil
}

func reclaimSize(ctx context.Context, path string) (int64, error) {
	var total int64
	err := filepath.WalkDir(path, func(entry string, d fs.DirEntry, walkErr error) error {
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
