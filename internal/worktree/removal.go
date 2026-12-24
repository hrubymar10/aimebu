package worktree

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

const trashPrefix = ".trash-"

type worktreeAdminEntry struct {
	dir          string
	worktreePath string
	locked       bool
}

// preflightWorktreeRegistration checks that removing target can safely clear its Git worktree registration before the target is
// moved aside: the repository's own worktree folder and Git admin folder must be real directories, every admin entry must be a real
// directory with a regular gitdir file naming a path (absolute or relative to the admin entry), a registration that names target
// must resolve under the project's worktrees folder, and a locked exact entry is refused for every force mode. A target .git
// pointer resolving outside the project's Git worktrees folder is refused. When no exact entry names target, the global prune
// fallback is allowed only if every prunable registration is provably inside that folder.
func preflightWorktreeRegistration(ctx context.Context, root, common, worktreeRoot, target string) error {
	if !realWorktreesFolder(root) {
		return problem("unsafe_path", ".aimebu worktree parent must be a real directory")
	}
	entries, err := scanWorktreeAdminEntries(common)
	if err != nil {
		return err
	}
	want := filepath.Clean(filepath.Join(target, ".git"))
	adminRoot := filepath.Join(common, "worktrees")
	if pointer, ok, err := targetAdminPointer(target); err != nil {
		return err
	} else if ok {
		if sameRealLocation(pointer, adminRoot) {
			return problem("unsafe_path", "the worktree's Git admin entry is not a real directory")
		}
		if !sameRealLocation(filepath.Dir(pointer), adminRoot) {
			return problem("unsafe_path", "the worktree's Git admin entry resolves outside the project's Git worktrees folder")
		}
		found := false
		for _, entry := range entries {
			if !sameRealLocation(entry.dir, pointer) {
				continue
			}
			found = true
			if !sameRealLocation(entry.worktreePath, want) {
				return problem("unsafe_path", "the worktree's Git admin entry records a gitdir outside the project's worktrees folder")
			}
			if !pathUnderRealWorktreeRoot(worktreeRoot, entry.worktreePath) {
				return problem("unsafe_path", "the worktree's recorded gitdir resolves outside the project's worktrees folder")
			}
			if entry.locked {
				return problem("worktree_remove_failed", "worktree is locked")
			}
			break
		}
		if !found {
			return problem("unsafe_path", "the worktree's Git admin entry is missing or not a real directory")
		}
	}
	exact := exactWorktreeAdminEntries(entries, want)
	for _, entry := range exact {
		if !pathUnderRealWorktreeRoot(worktreeRoot, entry.worktreePath) {
			return problem("unsafe_path", "a worktree admin entry resolves outside the project's worktrees folder")
		}
		if entry.locked {
			return problem("worktree_remove_failed", "worktree is locked")
		}
	}
	if len(exact) == 0 {
		return checkWorktreePruneSafe(ctx, root, worktreeRoot)
	}
	return nil
}

// removeWorktreeAtomically moves target to a hidden trash name, unregisters only target's exact confined Git worktree admin entry
// (or runs a confined prune fallback when no exact entry matches), then deletes the trash and verifies both paths are absent.
// If deleting the trash fails, the original path remains absent and the hidden trash remains on disk (reserved, never listed or
// removed as an orphan): sweepLeftoverTrashLocked sweeps it on the next locked mutating worktree operation unless a live
// operation marker names it or the marker folder cannot be read safely, and a sweep failure is left for the next operation.
// The error says the removal failed and the caller must not report it removed.
func removeWorktreeAtomically(ctx context.Context, root, common, target string) error {
	worktreeRoot := filepath.Join(root, ".aimebu", "worktrees")
	if err := preflightWorktreeRegistration(ctx, root, common, worktreeRoot, target); err != nil {
		return err
	}
	trash, err := reserveTrashPath(worktreeRoot)
	if err != nil {
		return problem("worktree_remove_failed", "could not reserve hidden worktree trash: "+err.Error())
	}
	if err := os.Rename(target, trash); err != nil {
		return problem("worktree_remove_failed", "could not move worktree aside: "+err.Error())
	}
	if err := requireAbsent(target); err != nil {
		return problem("worktree_remove_failed", "worktree path still exists after moving it aside")
	}
	if err := unregisterWorktree(ctx, root, common, worktreeRoot, target); err != nil {
		return err
	}
	if err := removeTree(trash); err != nil {
		return problem("worktree_remove_failed", "could not remove hidden worktree trash "+filepath.Base(trash)+": "+err.Error())
	}
	if err := requireAbsent(target); err != nil {
		return problem("worktree_remove_failed", "worktree path still exists after removal")
	}
	if err := requireAbsent(trash); err != nil {
		return problem("worktree_remove_failed", "hidden worktree trash still exists after removal")
	}
	return nil
}

// forceWritable makes a tree deletable after a removal failed on a path it may not change: every directory gains owner
// read and exec so the walk can descend (owner write alone cannot rescue a 0000 or 0100 directory), every regular file
// gains owner write, and a symlink is skipped, never followed. A path that vanished under the walk is not an error.
func forceWritable(path string, info os.FileInfo) error {
	if info.Mode()&os.ModeSymlink != 0 {
		return nil
	}
	if info.IsDir() {
		if err := os.Chmod(path, info.Mode().Perm()|0o700); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		dir, err := os.Open(path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		entries, err := dir.Readdirnames(-1)
		dir.Close()
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		for _, name := range entries {
			child := filepath.Join(path, name)
			childInfo, err := os.Lstat(child)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return err
			}
			if err := forceWritable(child, childInfo); err != nil {
				return err
			}
		}
		return nil
	}
	if info.Mode().IsRegular() {
		if err := os.Chmod(path, info.Mode().Perm()|0o200); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// removeTree removes path, and when the first attempt fails (a read-only Go module cache file, a 0000-mode directory),
// makes the tree writable once and tries again; the second failure is returned as it is.
func removeTree(path string) error {
	err := removeAll(path)
	if err == nil {
		return nil
	}
	info, statErr := os.Lstat(path)
	if statErr != nil || forceWritable(path, info) != nil {
		return err
	}
	return removeAll(path)
}

// sweepLeftoverTrashLocked removes leftover hidden .trash-* directories under the project's worktrees folder. The caller holds
// the worktree lock. A trash directory that overlaps a live operation marker's target is left alone, and a marker folder that
// cannot be read safely skips the whole sweep. Cleanup failures are left for the next worktree operation; they never fail the
// operation that tried to sweep.
func sweepLeftoverTrashLocked(root string) {
	if !realWorktreesFolder(root) {
		return
	}
	worktreeRoot := filepath.Join(root, ".aimebu", "worktrees")
	entries, err := os.ReadDir(worktreeRoot)
	if err != nil {
		return
	}
	live, err := liveOperationTargets(filepath.Join(worktreeRoot, operationMarkerDir))
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, trashPrefix) {
			continue
		}
		trash := filepath.Join(worktreeRoot, name)
		info, err := os.Lstat(trash)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		named := false
		for _, target := range live {
			if operationTargetsOverlap(trash, target) {
				named = true
				break
			}
		}
		if named {
			continue
		}
		_ = removeTree(trash)
	}
}

func reserveTrashPath(worktreeRoot string) (string, error) {
	for i := 0; i < 8; i++ {
		nonce, err := newOperationNonce()
		if err != nil {
			return "", err
		}
		path := filepath.Join(worktreeRoot, trashPrefix+nonce)
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			return path, nil
		} else if err != nil {
			return "", err
		}
	}
	return "", errors.New("could not allocate a free hidden trash name")
}

func requireAbsent(path string) error {
	_, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return errors.New("path still exists")
}

func scanWorktreeAdminEntries(common string) ([]worktreeAdminEntry, error) {
	adminRoot := filepath.Join(common, "worktrees")
	info, err := os.Lstat(adminRoot)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, problem("unsafe_path", "Git worktree admin folder must be a real directory")
	}
	dirEntries, err := os.ReadDir(adminRoot)
	if err != nil {
		return nil, err
	}
	entries := make([]worktreeAdminEntry, 0, len(dirEntries))
	for _, item := range dirEntries {
		dir := filepath.Join(adminRoot, item.Name())
		dirInfo, err := os.Lstat(dir)
		if err != nil {
			return nil, err
		}
		if !dirInfo.IsDir() || dirInfo.Mode()&os.ModeSymlink != 0 {
			return nil, problem("unsafe_path", "Git worktree admin entry must be a real directory")
		}
		gitdirFile := filepath.Join(dir, "gitdir")
		gitdirInfo, err := os.Lstat(gitdirFile)
		if err != nil {
			return nil, err
		}
		if !gitdirInfo.Mode().IsRegular() || gitdirInfo.Mode()&os.ModeSymlink != 0 {
			return nil, problem("unsafe_path", "Git worktree admin gitdir must be a regular file")
		}
		data, err := os.ReadFile(gitdirFile)
		if err != nil {
			return nil, err
		}
		recorded := strings.TrimSpace(string(data))
		if recorded == "" {
			return nil, problem("unsafe_path", "Git worktree admin gitdir must name a path")
		}
		if !filepath.IsAbs(recorded) {
			recorded = filepath.Join(dir, recorded)
		}
		locked := false
		if _, err := os.Lstat(filepath.Join(dir, "locked")); err == nil {
			locked = true
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		entries = append(entries, worktreeAdminEntry{dir: dir, worktreePath: filepath.Clean(recorded), locked: locked})
	}
	return entries, nil
}

func exactWorktreeAdminEntries(entries []worktreeAdminEntry, want string) []worktreeAdminEntry {
	var exact []worktreeAdminEntry
	for _, entry := range entries {
		if sameRealLocation(entry.worktreePath, want) {
			exact = append(exact, entry)
		}
	}
	return exact
}

// realLocation is one path's place on disk: prefix is the path's longest existing prefix with every symlink resolved, and tail
// holds the missing trailing components kept lexical, so two spellings of one real path compare equal even when a trailing
// component does not exist (a worktree already moved aside, a stale registration whose folder is gone).
type realLocation struct {
	prefix string
	tail   string
}

// sameRealFile reports whether two existing paths are the same filesystem object. It is a variable so a test can model a mount
// alias — two spellings of one real directory that no portable test environment can create.
var sameRealFile = func(a, b string) bool {
	ai, err := os.Stat(a)
	if err != nil {
		return false
	}
	bi, err := os.Stat(b)
	if err != nil {
		return false
	}
	return os.SameFile(ai, bi)
}

// realLocationOf resolves path's longest existing prefix with filepath.EvalSymlinks and keeps the missing tail lexical. It fails
// closed: a name that exists but cannot be stated — a dangling symlink — is refused instead of walked past, a prefix that cannot
// be resolved reports not ok, and a missing tail may only hold plain names, never a dot component.
func realLocationOf(path string) (realLocation, bool) {
	path = filepath.Clean(path)
	current := path
	var tail []string
	for {
		_, err := os.Stat(current)
		if err == nil {
			break
		}
		if !errors.Is(err, os.ErrNotExist) {
			return realLocation{}, false
		}
		if _, lerr := os.Lstat(current); lerr == nil || !errors.Is(lerr, os.ErrNotExist) {
			// The name exists but cannot be stated (a dangling symlink), or its state cannot be read at all: refuse it rather
			// than treat it as a missing name. Only an Lstat that agrees the name is absent may walk to the parent.
			return realLocation{}, false
		}
		parent, name := filepath.Split(current)
		if name == "" {
			return realLocation{}, false
		}
		tail = append([]string{name}, tail...)
		current = filepath.Clean(parent)
	}
	resolved, err := filepath.EvalSymlinks(current)
	if err != nil {
		return realLocation{}, false
	}
	for _, name := range tail {
		if name == "" || name == "." || name == ".." {
			return realLocation{}, false
		}
	}
	return realLocation{prefix: resolved, tail: strings.Join(tail, string(filepath.Separator))}, true
}

// sameRealLocation reports whether two paths name the same real location: their existing prefixes are the same filesystem object
// (so two spellings of one real folder — a symlink, or a mount alias EvalSymlinks cannot unify — compare equal) and their
// lexical missing tails match. A side whose location cannot be resolved compares unequal, so an unresolvable path never passes.
func sameRealLocation(a, b string) bool {
	locA, okA := realLocationOf(a)
	locB, okB := realLocationOf(b)
	return okA && okB && locA.tail == locB.tail && sameRealFile(locA.prefix, locB.prefix)
}

func targetAdminPointer(target string) (string, bool, error) {
	gitEntry := filepath.Join(target, ".git")
	info, err := os.Lstat(gitEntry)
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return "", false, nil
	}
	data, err := os.ReadFile(gitEntry)
	if err != nil {
		return "", false, err
	}
	line := strings.TrimSpace(string(data))
	if !strings.HasPrefix(line, "gitdir:") {
		return "", false, nil
	}
	pointer := strings.TrimSpace(strings.TrimPrefix(line, "gitdir:"))
	if pointer == "" {
		return "", false, problem("unsafe_path", "the worktree's .git file has no admin path")
	}
	if !filepath.IsAbs(pointer) {
		pointer = filepath.Join(target, pointer)
	}
	return filepath.Clean(pointer), true, nil
}

func unregisterWorktree(ctx context.Context, root, common, worktreeRoot, target string) error {
	entries, err := scanWorktreeAdminEntries(common)
	if err != nil {
		return err
	}
	want := filepath.Clean(filepath.Join(target, ".git"))
	exact := exactWorktreeAdminEntries(entries, want)
	if len(exact) > 0 {
		for _, entry := range exact {
			if !pathUnderRealWorktreeRoot(worktreeRoot, entry.worktreePath) {
				return problem("unsafe_path", "a worktree admin entry resolves outside the project's worktrees folder")
			}
			if entry.locked {
				return problem("worktree_remove_failed", "worktree is locked")
			}
		}
		for _, entry := range exact {
			if err := os.RemoveAll(entry.dir); err != nil {
				return problem("worktree_remove_failed", "could not unregister worktree: "+err.Error())
			}
			if _, err := os.Lstat(entry.dir); !errors.Is(err, os.ErrNotExist) {
				return problem("worktree_remove_failed", "worktree admin entry still exists after unregistering")
			}
		}
		return nil
	}
	if err := checkWorktreePruneSafe(ctx, root, worktreeRoot); err != nil {
		return err
	}
	if _, err := git(ctx, root, "worktree", "prune", "--expire=now"); err != nil {
		return problem("worktree_remove_failed", "could not prune stale worktree registration: "+gitReason(err))
	}
	entries, err = scanWorktreeAdminEntries(common)
	if err != nil {
		return err
	}
	if len(exactWorktreeAdminEntries(entries, want)) > 0 {
		return problem("worktree_remove_failed", "stale worktree registration still exists after pruning")
	}
	return nil
}

// checkWorktreePruneSafe refuses a prune when any worktree Git would prune is not provably inside the project's own worktrees
// folder, so the global prune fallback can never unregister a person's outside worktree registration.
func checkWorktreePruneSafe(ctx context.Context, root, worktreeRoot string) error {
	output, err := git(ctx, root, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return err
	}
	var path string
	prunable := false
	check := func() error {
		defer func() { path, prunable = "", false }()
		if !prunable {
			return nil
		}
		if !pathUnderRealWorktreeRoot(worktreeRoot, path) {
			return problem("unsafe_path", "refusing to prune a stale worktree registration outside the project's worktrees folder: "+path)
		}
		return nil
	}
	for _, record := range strings.Split(output, "\x00") {
		switch {
		case record == "":
			if err := check(); err != nil {
				return err
			}
		case strings.HasPrefix(record, "worktree "):
			if err := check(); err != nil {
				return err
			}
			path = strings.TrimPrefix(record, "worktree ")
		case record == "prunable" || strings.HasPrefix(record, "prunable "):
			prunable = true
		}
	}
	return check()
}

// pathUnderRealWorktreeRoot reports whether path's real location lies strictly inside worktreeRoot's real location. Both are
// resolved through symlinks on their longest existing prefix and compared by filesystem identity, walking the path's resolved
// ancestors, so two spellings of one real folder — a symlink or a mount alias — compare equal, and a path whose real location
// escapes the folder, including through a symlink planted inside, is refused. A missing tail stays lexical (a stale
// registration's worktree is gone), so only the existing prefix resolves; a prefix that cannot be resolved fails closed.
func pathUnderRealWorktreeRoot(worktreeRoot, path string) bool {
	rootLoc, rootOk := realLocationOf(worktreeRoot)
	if !rootOk {
		return false
	}
	loc, pathOk := realLocationOf(path)
	if !pathOk {
		return false
	}
	if rootLoc.tail != "" {
		// The worktrees folder itself is spelled with a missing tail, so nothing under it exists yet: only a path whose
		// existing prefix is the same directory as the root's existing prefix and whose tail extends the root's own tail
		// lies inside it.
		return sameRealFile(loc.prefix, rootLoc.prefix) &&
			loc.tail != rootLoc.tail && strings.HasPrefix(loc.tail, rootLoc.tail+string(filepath.Separator))
	}
	current := loc.prefix
	for {
		if current != loc.prefix || loc.tail != "" {
			if sameRealFile(current, rootLoc.prefix) {
				return true
			}
		}
		parent := filepath.Dir(current)
		if parent == current {
			return false
		}
		current = parent
	}
}

func reservedTrashPath(worktreeRoot, path string) bool {
	rel, err := filepath.Rel(filepath.Clean(worktreeRoot), filepath.Clean(path))
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	first, _, _ := strings.Cut(filepath.ToSlash(rel), "/")
	return strings.HasPrefix(first, trashPrefix)
}
