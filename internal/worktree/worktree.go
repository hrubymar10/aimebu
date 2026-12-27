package worktree

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/runtimeignore"
)

type Result struct {
	Path       string `json:"path"`
	Branch     string `json:"branch"`
	BaseRef    string `json:"base_ref"`
	BaseCommit string `json:"base_commit"`
	DirtyBase  int    `json:"dirty_base_count,omitempty"`
	State      string `json:"state"`
	Reason     string `json:"reason,omitempty"`
	// Inspect fills these in; the other operations leave them empty.
	HeadCommit   string         `json:"head_commit,omitempty"`
	SizeBytes    int64          `json:"size_bytes,omitempty"`
	DirtyFiles   int            `json:"dirty_files,omitempty"`
	Merged       bool           `json:"merged,omitempty"`
	LastActivity string         `json:"last_activity,omitempty"`
	Reclaimed    []ReclaimedDir `json:"reclaimed,omitempty"`
	Orphans      []Orphan       `json:"orphans,omitempty"`
	// Scratch fields describe what a person may discard without touching tracked changes or the worktree: tracked changes
	// (which refuse a discard), untracked non-ignored paths, and ignored non-build paths the close sweep also keeps. The lists
	// are capped at scratchListLimit, the totals count every path, and PathsDigest binds a discard to the list shown.
	TrackedChanges   int      `json:"tracked_changes,omitempty"`
	UntrackedPaths   []string `json:"untracked_paths,omitempty"`
	UntrackedTotal   int      `json:"untracked_total,omitempty"`
	IgnoredPaths     []string `json:"ignored_paths,omitempty"`
	IgnoredTotal     int      `json:"ignored_total,omitempty"`
	ScratchTruncated bool     `json:"scratch_truncated,omitempty"`
	PathsDigest      string   `json:"paths_digest,omitempty"`
	ScratchRemoved   int      `json:"scratch_removed,omitempty"`
	// CleanupIssues says what a build-output reclaim inside this worktree kept or could not finish (internal/worktree/reclaim.go):
	// a safety skip (a nested repository, a symlink, a scan that could not finish) or an I/O failure. Empty when the run removed
	// every candidate it proved safe. A server that does not know the field ignores it.
	CleanupIssues []CleanupIssue `json:"cleanup_issues,omitempty"`
}

type Error struct {
	Code string
	Err  error
}

func (e *Error) Error() string           { return e.Err.Error() }
func (e *Error) Unwrap() error           { return e.Err }
func problem(code, message string) error { return &Error{Code: code, Err: errors.New(message)} }

func git(ctx context.Context, root string, args ...string) (string, error) {
	output, err := GitCommand(ctx, root, args...).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(string(output)))
	}
	return strings.TrimSpace(string(output)), nil
}

// gitReason is what git itself said about a failed step: "git rev-parse: exit status 128: fatal: ..." becomes "git rev-parse: fatal: ...".
func gitReason(err error) string {
	text := err.Error()
	if i := strings.Index(text, ": exit status "); i >= 0 {
		if j := strings.Index(text[i+2:], ": "); j >= 0 {
			text = text[:i] + text[i+2+j:]
		}
	}
	return text
}

func repo(ctx context.Context, root string) (string, string, error) {
	canonical, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", "", problem("not_git_repo", "project folder does not exist")
	}
	canonical = filepath.Clean(canonical)
	top, err := git(ctx, canonical, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", "", notUsable(err)
	}
	resolvedTop, err := filepath.EvalSymlinks(top)
	if err != nil || !sameRealLocation(resolvedTop, canonical) {
		return "", "", problem("not_git_root", "project folder must be the Git worktree root")
	}
	exclude, err := git(ctx, canonical, "rev-parse", "--git-path", "info/exclude")
	if err != nil {
		return "", "", err
	}
	if !filepath.IsAbs(exclude) {
		exclude = filepath.Join(canonical, exclude)
	}
	return canonical, exclude, nil
}

// notUsable says why git refused the folder. "Not a repository" is the common answer, but git also refuses a repository it does not trust
// (dubious ownership) or cannot read, and calling that "not a Git repository" sends the owner looking in the wrong place: those say what
// git said.
func notUsable(err error) error {
	text := err.Error()
	if errors.Is(err, exec.ErrNotFound) {
		return problem("git_unusable", "Git is not installed on this machine")
	}
	if strings.Contains(text, "not a git repository") {
		return problem("not_git_repo", "project folder is not a Git repository")
	}
	detail := text
	if i := strings.LastIndex(detail, ": fatal: "); i >= 0 {
		detail = detail[i+len(": fatal: "):]
	} else if i := strings.LastIndex(detail, ": "); i >= 0 {
		detail = detail[i+2:]
	}
	return problem("git_unusable", "Git cannot use the project folder: "+strings.TrimSpace(detail))
}

// Validate checks the mapped project root before a room opts into worktrees.
func Validate(ctx context.Context, root string) error {
	_, _, err := repo(ctx, root)
	return err
}

const (
	worktreeLockWait      = 15 * time.Second
	worktreeLockPollStart = 10 * time.Millisecond
	worktreeLockPollMax   = 100 * time.Millisecond
)

func locked(ctx context.Context, exclude string, fn func() (Result, error)) (Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := os.MkdirAll(filepath.Dir(exclude), 0700); err != nil {
		return Result{}, err
	}
	lockPath := filepath.Join(filepath.Dir(exclude), "aimebu-worktrees.lock")
	file, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return Result{}, err
	}
	defer file.Close()
	deadline := time.Now().Add(worktreeLockWait)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	delay := worktreeLockPollStart
	for {
		err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			return Result{}, err
		}
		if ctx.Err() != nil || !time.Now().Before(deadline) {
			return Result{}, lockWaitError(ctx)
		}
		wait := delay
		if remaining := time.Until(deadline); wait > remaining {
			wait = remaining
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return Result{}, lockWaitError(ctx)
		case <-timer.C:
		}
		if delay < worktreeLockPollMax {
			delay *= 2
			if delay > worktreeLockPollMax {
				delay = worktreeLockPollMax
			}
		}
	}
	defer syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
	return fn()
}

func lockWaitError(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return problem("worktree_locked", "could not acquire the worktree lock: "+err.Error())
	}
	return problem("worktree_locked", "timed out waiting for the worktree lock")
}

func ensureDirectories(root string) error {
	for _, path := range []string{filepath.Join(root, ".aimebu"), filepath.Join(root, ".aimebu", "worktrees")} {
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			if err := os.Mkdir(path, 0700); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return problem("unsafe_path", ".aimebu worktree parent must be a real directory")
		}
	}
	return runtimeignore.Ensure(root)
}

func ensureExclude(exclude string) error {
	data, err := os.ReadFile(exclude)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == ".aimebu/" {
			return nil
		}
	}
	file, err := os.OpenFile(exclude, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer file.Close()
	if len(data) > 0 && !bytes.HasSuffix(data, []byte("\n")) {
		if _, err := file.WriteString("\n"); err != nil {
			return err
		}
	}
	if _, err := file.WriteString(".aimebu/\n"); err != nil {
		return err
	}
	return file.Sync()
}

func pathAndBranch(root, roomID string) (string, string, error) {
	if !strings.HasPrefix(roomID, "room_") || strings.ContainsAny(roomID, `/\\.`) {
		return "", "", problem("invalid_room", "invalid room ID for worktree")
	}
	return filepath.Join(root, ".aimebu", "worktrees", roomID), "aimebu/" + roomID, nil
}

// RoomWorktreePath is the folder a task room's worktree lives at under the project folder, the same path
// pathAndBranch derives for ensure and removal. The server uses it to name the folder in a refusal that
// tells the person how to clear it.
func RoomWorktreePath(root, roomID string) (string, error) {
	path, _, err := pathAndBranch(root, roomID)
	return path, err
}

func commonDir(ctx context.Context, root string) (string, error) {
	path, err := git(ctx, root, "rev-parse", "--git-common-dir")
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, path)
	}
	return filepath.EvalSymlinks(path)
}

// maxNestedScan bounds the walk nestedRepos makes without git; a tree with more entries is kept rather than guessed at.
var maxNestedScan = 200000

// nestedRepos answers why a worktree may hold work that dirtyCount cannot see ("" when it can prove there is none). The rule is: when unsure,
// keep. A status never goes into a submodule or an embedded repository (see gitGuards), and it does not look for untracked files inside a
// gitlink's folder either, so the removal would delete such work. A worktree is kept when a gitlink in the index differs from the one
// in HEAD (`ls-files --stage` and `ls-tree`, which run no filter); when a gitlink's folder is not empty (populated, or holding loose files:
// `git worktree add` leaves it empty, so a fresh worktree of a repository that commits a submodule is still removed); when the worktree's git
// dir has a modules/ entry (a submodule was checked out there, and git refuses to remove the worktree even after a deinit); and when a .git is
// anywhere below the top level, since an embedded repository inside a folder the parent tracks is invisible to the status. The walk does not use
// git or follow symlinks, so no nested repository's config is ever read; a path it cannot read, a tree of more than maxNestedScan entries, or a
// cancelled context keeps the worktree.
func nestedRepos(ctx context.Context, path string) (string, error) {
	output, err := GitCommand(ctx, path, "ls-files", "--stage", "-z").Output()
	if err != nil {
		return "", err
	}
	index := map[string]string{}
	for _, entry := range bytes.Split(output, []byte{0}) {
		// <mode> SP <object> SP <stage> TAB <path>
		meta, name, ok := bytes.Cut(entry, []byte{'\t'})
		if !ok || !bytes.HasPrefix(meta, []byte("160000 ")) {
			continue
		}
		fields := strings.Fields(string(meta))
		if len(fields) != 3 || fields[2] != "0" {
			return "contains a changed submodule", nil // a conflicted gitlink
		}
		index[string(name)] = fields[1]
	}
	output, err = GitCommand(ctx, path, "ls-tree", "-r", "-z", "--full-tree", "HEAD").Output()
	if err != nil {
		return "", err
	}
	committed := 0
	for _, entry := range bytes.Split(output, []byte{0}) {
		// <mode> SP <type> SP <object> TAB <path>
		meta, name, ok := bytes.Cut(entry, []byte{'\t'})
		if !ok || !bytes.HasPrefix(meta, []byte("160000 ")) {
			continue
		}
		fields := strings.Fields(string(meta))
		if len(fields) != 3 || index[string(name)] != fields[2] {
			return "contains a changed submodule", nil // changed or removed in the index
		}
		committed++
	}
	if committed != len(index) {
		return "contains a changed submodule", nil // added in the index
	}
	for name := range index {
		if why := gitlinkFolder(path, name); why != "" {
			return why, nil
		}
	}
	gitDir, err := git(ctx, path, "rev-parse", "--git-dir")
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(path, gitDir)
	}
	// Git refuses to remove a worktree whose git dir has modules/ at all, empty or not.
	if _, err := os.Lstat(filepath.Join(gitDir, "modules")); err == nil {
		return "contains a checked-out submodule", nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "could not read the worktree's submodule data", nil
	}
	return walkForRepos(ctx, path), nil
}

// gitlinkFolder answers why the folder of the gitlink name may hold work ("" when it is missing or empty, as `git worktree add` leaves it).
// It reads at most one name, so a huge folder costs no more than an empty one.
func gitlinkFolder(path, name string) string {
	folder := filepath.Join(path, filepath.FromSlash(name))
	info, err := os.Lstat(folder)
	switch {
	case errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR):
		return ""
	case err != nil:
		return "could not read " + name
	case !info.IsDir():
		return "contains files in a submodule folder" // a file or a symlink where the submodule goes
	}
	if _, err := os.Lstat(filepath.Join(folder, ".git")); err == nil {
		return "contains a checked-out submodule"
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "could not read " + name
	}
	dir, err := os.Open(folder)
	if err != nil {
		return "could not read " + name
	}
	defer dir.Close()
	switch _, err := dir.Readdirnames(1); {
	case err == nil:
		return "contains files in a submodule folder"
	case errors.Is(err, io.EOF):
		return ""
	default:
		return "could not read " + name
	}
}

// walkChunk is how many names the walk asks a directory for at a time, so maxNestedScan can stop inside a huge directory.
const walkChunk = 256

// walkOpen opens a directory for the git-free walk; tests swap it to inject a read failure.
var walkOpen = os.Open

// walkForRepos walks the worktree without git and without following symlinks, and answers why it is kept: a .git below the top level, a path
// it cannot read, more than maxNestedScan entries, or a cancelled context ("" when none of these holds). Directories are read in chunks and
// the context is checked at every entry, so the walk ends soon after the deadline and while it holds the repository's lock.
func walkForRepos(ctx context.Context, path string) string {
	return walkGitFree(ctx, path, "", "", true, false)
}

// walkGitFree walks the tree below path/rel without git and without following symlinks, in chunks of walkChunk names, and answers the first
// reason the walk cannot vouch for the tree ("" when it can): a .git entry, file or directory (an embedded repository; the top folder's own
// .git is skipped only when skipTopGit, since a linked worktree's .git is a gitdir file), a symlink when refuseSymlinks is set (otherwise a
// symlink is counted and skipped, never followed), a path it cannot read, more than maxNestedScan entries, or a cancelled context. display
// names the top folder in read errors: empty keeps walkForRepos's wording ("the worktree", then paths relative to it), a non-empty value
// names that path and everything below it relative to it. Directories are read in chunks and the context is checked at every entry, so the
// walk ends soon after the deadline and while it holds the repository's lock.
func walkGitFree(ctx context.Context, path, rel, display string, skipTopGit, refuseSymlinks bool) string {
	seen := 1 // the top folder
	base := rel
	name := func(rel string) string {
		if display == "" {
			return displayPath(rel)
		}
		inner := strings.TrimPrefix(rel, base)
		if inner == "" {
			return display
		}
		return display + "/" + strings.TrimPrefix(inner, "/")
	}
	var walk func(rel string) string
	walk = func(rel string) string {
		dir, err := walkOpen(filepath.Join(path, filepath.FromSlash(rel)))
		if err != nil {
			return "could not read " + name(rel)
		}
		defer dir.Close()
		for {
			entries, err := dir.ReadDir(walkChunk)
			for _, entry := range entries {
				if ctx.Err() != nil {
					return "check interrupted"
				}
				child := entry.Name()
				if rel != "" {
					child = rel + "/" + child
				}
				if skipTopGit && child == ".git" {
					continue // the worktree's own, a file or a folder
				}
				if seen++; seen > maxNestedScan {
					return "too many files to check"
				}
				if entry.Name() == ".git" {
					return "contains an embedded repository"
				}
				if refuseSymlinks && entry.Type()&fs.ModeSymlink != 0 {
					return "spans a symlink at " + child
				}
				if entry.IsDir() { // never a symlink: a DirEntry does not follow one
					if why := walk(child); why != "" {
						return why
					}
				}
			}
			switch {
			case errors.Is(err, io.EOF):
				return ""
			case err != nil:
				return "could not read " + name(rel)
			}
			if ctx.Err() != nil {
				return "check interrupted"
			}
		}
	}
	return walk(rel)
}

func displayPath(rel string) string {
	if rel == "" {
		return "the worktree"
	}
	return rel
}

// removalBases lists what the merged check compares the room branch with, resolved when the removal runs: the recorded base when it still
// names a local branch (that branch's current tip, since the base the room was cut from may have advanced), the branch the project folder
// has checked out, and origin's default branch. A recorded commit — a raw SHA, or HEAD recorded while the project folder was detached — can
// never contain the room's later commits on its own, so the project folder's branch and the remote's default branch carry the check
// instead. The list is deduplicated and keeps only refs that resolve to a commit; empty means no base could be named and the worktree
// stays.
func removalBases(ctx context.Context, root, baseRef string) []string {
	var candidates []string
	if baseRef != "" {
		if _, err := git(ctx, root, "show-ref", "--verify", "--quiet", "refs/heads/"+baseRef); err == nil {
			candidates = append(candidates, baseRef)
		}
	}
	if ref, err := git(ctx, root, "symbolic-ref", "--quiet", "--short", "HEAD"); err == nil && ref != "" {
		candidates = append(candidates, ref)
	}
	// --short keeps the remote in the name (origin/main), so the ref resolves even when no local branch of that name exists.
	if ref, err := git(ctx, root, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"); err == nil && ref != "" {
		candidates = append(candidates, ref)
	}
	seen := make(map[string]bool, len(candidates))
	bases := make([]string, 0, len(candidates))
	for _, ref := range candidates {
		if seen[ref] {
			continue
		}
		seen[ref] = true
		if _, err := git(ctx, root, "rev-parse", "--verify", "--quiet", "--end-of-options", ref+"^{commit}"); err != nil {
			continue // skip a candidate that does not resolve
		}
		bases = append(bases, ref)
	}
	return bases
}

// treeMatchesAnyBase reports whether the room branch's tree is exactly the tree of the recorded base commit or any resolved base tip.
// An exact tree match is stronger than a patch-id match for the net result: a branch whose commits cancel out, or that is only an empty
// commit, has the same tree as its base although `git cherry` still sees unlanded commits. Comparing against the recorded base commit also
// catches a branch with no net change after the base has moved on. A base that does not resolve (a raw commit that is gone, or a candidate
// skipped by removalBases) is skipped; an unreadable branch is an error.
func treeMatchesAnyBase(ctx context.Context, root, branch, baseCommit string, bases []string) (bool, error) {
	branchTree, err := git(ctx, root, "rev-parse", "--verify", "--end-of-options", branch+"^{tree}")
	if err != nil {
		return false, err
	}
	matches := func(rev string) bool {
		if rev == "" {
			return false
		}
		tree, err := git(ctx, root, "rev-parse", "--verify", "--end-of-options", rev+"^{tree}")
		return err == nil && tree == branchTree
	}
	if matches(baseCommit) {
		return true, nil
	}
	for _, base := range bases {
		if matches(base) {
			return true, nil
		}
	}
	return false, nil
}

// mergedIntoAny reports whether the room branch is merged into any of the bases (see removalBases): a project whose rooms are cut from a
// local, never pushed branch is merged once that branch carries the room's commits, even when the remote's default branch does not. A base
// `git cherry` cannot read is skipped; when every candidate failed, the last error is returned so the removal reports it rather than guesses.
func mergedIntoAny(ctx context.Context, root, branch string, bases []string) (bool, error) {
	var lastErr error
	tried := false
	for _, base := range bases {
		merged, err := branchMerged(ctx, root, base, branch)
		if err != nil {
			lastErr = err
			continue
		}
		tried = true
		if merged {
			return true, nil
		}
	}
	if !tried {
		return false, lastErr
	}
	return false, nil
}

// branchMerged says whether every commit the room branch has that the base lacks has a patch-equivalent commit in the base: `git cherry`
// prints a `+` line for a commit whose patch the base does not carry and `-` for one it does, so a pin cherry-picked into the base, or one
// re-created there with a different message or committer, counts as landed although no SHA on the branch is an ancestor of the base. A
// squash of several commits combines their diffs into one commit whose patch-id matches none of them, so it does not count. A strict
// ancestor is the trivial case: cherry lists nothing at all. It runs no filter and reads no config.
func branchMerged(ctx context.Context, root, base, branch string) (bool, error) {
	output, err := git(ctx, root, "cherry", base, branch)
	if err != nil {
		return false, err
	}
	for _, line := range strings.Split(output, "\n") {
		if strings.HasPrefix(line, "+") {
			return false, nil
		}
	}
	return true, nil
}

func dirtyCount(ctx context.Context, root string, ignored bool) (int, error) {
	args := []string{"status", "--porcelain=v1", "-z", "--untracked-files=all"}
	if ignored {
		args = append(args, "--ignored")
	}
	output, err := GitCommand(ctx, root, args...).Output()
	if err != nil {
		return 0, err
	}
	entries := bytes.Split(output, []byte{0})
	count := 0
	for i := 0; i < len(entries) && len(entries[i]) > 0; i++ {
		entry := entries[i]
		if len(entry) < 3 {
			return 0, errors.New("malformed Git status output")
		}
		// Adapter runtime files are created by aimebu inside each worktree.
		// Tracked changes still count, even if their path is under .aimebu.
		if !(ignored && entry[0] == '!' && entry[1] == '!' &&
			(strings.HasPrefix(string(entry[3:]), ".aimebu/") || string(entry[3:]) == ".aimebu")) {
			count++
		}
		if entry[0] == 'R' || entry[1] == 'R' || entry[0] == 'C' || entry[1] == 'C' {
			i++ // Porcelain -z adds the original path after a rename or copy.
		}
	}
	return count, nil
}

// Ensure creates the room's worktree or answers its current state. A path that holds another branch is refused with the
// plain branch_conflict refusal, whatever shape the checkout there has; it never changes anything at the path.
func Ensure(ctx context.Context, root, roomID, baseRef string) (Result, error) {
	return ensure(ctx, root, roomID, baseRef, nil, false)
}

// EnsureGuarded is Ensure with the supervisor's last look (Guard) and one recovery the strict Ensure must not do on its
// own: when the existing path is a worktree of this repository left on another local branch, a clean one (only aimebu's
// own ignored runtime files beside it, no nested repository, its HEAD attached) is switched back to the room branch with
// a non-force checkout, with the guard asked under the worktree lock immediately before anything changes; the branch it
// was on and every commit on it stay. A dirty, detached or otherwise unusable checkout, and every guard refusal, is a
// typed refusal that names the path, the state it found and the room branch, and leaves the checkout untouched; a failed
// or cancelled switch is a typed worktree_switch_failed that reports the resulting state and makes no rollback promise.
// A missing guard is a typed worktree_guard_required, never a silent skip. A worktree already on the room branch is
// answered ready without asking the guard, the same answer Ensure gives.
func EnsureGuarded(ctx context.Context, root, roomID, baseRef string, guard Guard) (Result, error) {
	return ensure(ctx, root, roomID, baseRef, guard, true)
}

func ensure(ctx context.Context, root, roomID, baseRef string, guard Guard, guarded bool) (Result, error) {
	root, exclude, err := repo(ctx, root)
	if err != nil {
		return Result{}, err
	}
	return locked(ctx, exclude, func() (Result, error) {
		path, branch, err := pathAndBranch(root, roomID)
		if err != nil {
			return Result{}, err
		}
		if baseRef == "" {
			baseRef, err = git(ctx, root, "symbolic-ref", "--quiet", "--short", "HEAD")
			if err != nil {
				baseRef = "HEAD"
			}
		}
		_, branchErr := git(ctx, root, "show-ref", "--verify", "--quiet", "refs/heads/"+branch)
		commit, err := git(ctx, root, "rev-parse", "--verify", "--end-of-options", baseRef+"^{commit}")
		if err != nil {
			if branchErr != nil {
				return Result{}, problem("invalid_base", fmt.Sprintf("base ref %q must name a committed revision (%s)", baseRef, gitReason(err)))
			}
			commit, err = git(ctx, root, "rev-parse", "--verify", "--end-of-options", branch+"^{commit}")
			if err != nil {
				return Result{}, err
			}
		}
		marker, err := beginOperation(root, "ensure", path)
		if err != nil {
			return Result{}, err
		}
		defer marker.remove()
		sweepLeftoverTrashLocked(root)
		if err := ensureDirectories(root); err != nil {
			return Result{}, err
		}
		if err := ensureExclude(exclude); err != nil {
			return Result{}, err
		}
		dirty, err := dirtyCount(ctx, root, false)
		if err != nil {
			return Result{}, err
		}
		result := Result{Path: path, Branch: branch, BaseRef: baseRef, BaseCommit: commit, DirtyBase: dirty, State: "ready"}
		if info, err := os.Lstat(path); err == nil {
			if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
				return Result{}, problem("path_exists", "worktree path is occupied")
			}
			actual, err := git(ctx, path, "rev-parse", "--show-toplevel")
			if err != nil || filepath.Clean(actual) != path {
				return Result{}, problem("path_exists", "worktree path is occupied by another directory")
			}
			// The common-dir check comes before the branch refusal, so a worktree of another repository at the path is
			// reported as its own problem and not as a branch this room does not use.
			rootCommon, rootErr := commonDir(ctx, root)
			pathCommon, pathErr := commonDir(ctx, path)
			if rootErr != nil || pathErr != nil || !sameRealLocation(rootCommon, pathCommon) {
				return Result{}, problem("path_exists", "worktree path belongs to another repository")
			}
			if guarded {
				return ensureRecovered(ctx, path, root, roomID, branch, commit, result, guard)
			}
			current, err := git(ctx, path, "symbolic-ref", "--quiet", "--short", "HEAD")
			if err != nil || current != branch {
				return Result{}, problem("branch_conflict", "worktree path uses another branch")
			}
			return result, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return Result{}, err
		}
		if branchErr == nil {
			if _, err := git(ctx, root, "worktree", "add", "--", path, branch); err != nil {
				return Result{}, problem("branch_conflict", "adding the room's existing branch as a worktree failed: "+gitReason(err))
			}
		} else {
			if _, err := git(ctx, root, "worktree", "add", "-b", branch, "--", path, commit); err != nil {
				return Result{}, problem("worktree_create_failed", "creating the worktree from "+baseRef+" ("+commit+") failed: "+gitReason(err))
			}
		}
		return result, nil
	})
}

// worktreeHead reads the full symbolic ref of HEAD in the worktree at path. Detached is true only for Git's own detached
// answer (exit 1 with no output); every other failure is an error, so a Git read failure is never mistaken for a
// detached HEAD.
func worktreeHead(ctx context.Context, path string) (ref string, detached bool, err error) {
	output, runErr := GitCommand(ctx, path, "symbolic-ref", "--quiet", "HEAD").Output()
	text := strings.TrimSpace(string(output))
	if runErr == nil {
		return text, false, nil
	}
	var exitErr *exec.ExitError
	if errors.As(runErr, &exitErr) && exitErr.ExitCode() == 1 && text == "" {
		return "", true, nil
	}
	detail := ""
	if errors.As(runErr, &exitErr) && len(exitErr.Stderr) > 0 {
		detail = ": " + strings.TrimSpace(string(exitErr.Stderr))
	}
	return "", false, fmt.Errorf("git symbolic-ref: %w%s", runErr, detail)
}

// worktreeStateLabel names the state a worktree's HEAD is in, for a refusal that must tell a person what it found:
// "branch <name>" for an attached HEAD, "detached HEAD" otherwise (including a HEAD it could not read).
func worktreeStateLabel(ref string, detached bool) string {
	if detached || ref == "" {
		return "detached HEAD"
	}
	return "branch " + strings.TrimPrefix(ref, "refs/heads/")
}

// pausedOperation names the in-progress Git operation the checkout's git dir still holds ("" when none): a paused rebase
// or apply, a merge, cherry-pick, revert or bisect mid-flight. A paused rebase also looks like a detached HEAD, so the
// closed-room removal asks it before the branch-shape decisions and keeps the worktree whatever the checkout's shape is;
// the sweep re-asks later, and a person finishes or aborts the operation.
func pausedOperation(ctx context.Context, path string) (string, error) {
	dir, err := git(ctx, path, "rev-parse", "--git-dir")
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(path, dir)
	}
	for _, marker := range []struct{ file, name string }{
		{"rebase-merge", "a paused rebase"},
		{"rebase-apply", "a rebase or apply"},
		{"MERGE_HEAD", "a merge"},
		{"CHERRY_PICK_HEAD", "a cherry-pick"},
		{"REVERT_HEAD", "a revert"},
		{"BISECT_LOG", "a bisect"},
	} {
		_, statErr := os.Lstat(filepath.Join(dir, marker.file))
		if errors.Is(statErr, os.ErrNotExist) {
			continue
		}
		if statErr != nil {
			return "", statErr
		}
		return marker.name + " is in progress in the worktree", nil
	}
	return "", nil
}

// localBranchHolds says whether any local branch contains the commit, through `git for-each-ref --contains` over
// refs/heads/ only: tags, remote-tracking refs and stashes do not count as reachable, so a commit only they hold keeps
// the worktree. A repository with no local branches holds nothing, so it answers false there too.
func localBranchHolds(ctx context.Context, root, commit string) (bool, error) {
	output, err := git(ctx, root, "for-each-ref", "--contains", commit, "--count=1", "refs/heads/")
	if err != nil {
		return false, err
	}
	return output != "", nil
}

// branchCheckedOutPaths lists the worktree paths where the branch named fullRef is checked out, from
// `git worktree list --porcelain`; a detached worktree lists no branch line and is never named.
func branchCheckedOutPaths(ctx context.Context, root, fullRef string) ([]string, error) {
	output, err := git(ctx, root, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	var paths []string
	path, branch := "", ""
	flush := func() {
		if path != "" && branch == fullRef {
			paths = append(paths, path)
		}
	}
	for _, line := range strings.Split(output, "\n") {
		switch {
		case strings.HasPrefix(line, "worktree "):
			flush()
			path = strings.TrimSpace(strings.TrimPrefix(line, "worktree "))
			branch = ""
		case strings.HasPrefix(line, "branch "):
			branch = strings.TrimSpace(strings.TrimPrefix(line, "branch "))
		case line == "":
			flush()
			path, branch = "", ""
		}
	}
	flush()
	return paths, nil
}

// sameWorktreePath says whether two spellings of a worktree path name the same folder, through their symlinks when both
// resolve (a temp folder on macOS is a link); a spelling that does not resolve keeps its cleaned form.
func sameWorktreePath(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if resolved, err := filepath.EvalSymlinks(a); err == nil {
		a = filepath.Clean(resolved)
	}
	if resolved, err := filepath.EvalSymlinks(b); err == nil {
		b = filepath.Clean(resolved)
	}
	return a == b
}

// ensureRecovered returns an existing worktree at path to its room branch. It runs with the worktree lock held, after
// the shared checks proved the path is a real worktree of this repository; commit is the base commit a new room branch
// would be created from, and result carries the metadata Ensure answers. A checkout already on the room branch is
// answered without asking the guard, so agents keep sharing the room while another works in it; every other state is
// either refused before anything changes, or switched back under the guard.
func ensureRecovered(ctx context.Context, path, root, roomID, branch, commit string, result Result, guard Guard) (Result, error) {
	fullRef := "refs/heads/" + branch
	ref, detached, err := worktreeHead(ctx, path)
	if err != nil {
		return Result{}, err
	}
	if ref == fullRef {
		return result, nil
	}
	if guard == nil {
		return Result{}, problem("worktree_guard_required", "returning the worktree "+path+" to the room branch "+branch+" needs the worktree guard, and none was given")
	}
	current := worktreeStateLabel(ref, detached)
	situation := "the worktree " + path + " is on " + current + "; the room branch is " + branch
	if detached {
		return Result{}, problem("branch_conflict", situation+" in a detached HEAD state; name the detached commit on a branch of its own first (for example git branch <name> HEAD), then retry; nothing was changed")
	}
	dirty, err := dirtyCount(ctx, path, true)
	if err != nil {
		return Result{}, err
	}
	if dirty > 0 {
		return Result{}, problem("branch_conflict", fmt.Sprintf("%s and holds %d uncommitted, untracked or ignored files; commit, discard or remove that work on its branch (never stash), or wait for active work there to finish, then retry; nothing was changed", situation, dirty))
	}
	if nested, err := nestedRepos(ctx, path); err != nil {
		return Result{}, err
	} else if nested != "" {
		return Result{}, problem("branch_conflict", situation+" and "+nested+"; remove the nested work (or its folder) by hand, then retry; nothing was changed")
	}
	if _, branchErr := git(ctx, root, "show-ref", "--verify", "--quiet", fullRef); branchErr == nil {
		others, err := branchCheckedOutPaths(ctx, root, fullRef)
		if err != nil {
			return Result{}, err
		}
		for _, other := range others {
			if !sameWorktreePath(other, path) {
				return Result{}, problem("branch_conflict", situation+", which is checked out in another worktree at "+other+"; check the room branch out here (or remove that worktree) first; nothing was changed")
			}
		}
	}
	if err := checkGuard(ctx, guard, path); err != nil {
		return Result{}, guardRefused(err, situation)
	}
	args := []string{"switch", "--quiet", "--no-guess", "--no-overwrite-ignore", "--no-recurse-submodules"}
	if _, err := git(ctx, root, "show-ref", "--verify", "--quiet", fullRef); err == nil {
		args = append(args, branch)
	} else {
		args = append(args, "-c", branch, commit)
	}
	if _, err := git(ctx, path, args...); err != nil {
		return Result{}, switchOutcome(ctx, path, branch, gitReason(err))
	}
	after, afterDetached, err := worktreeHead(ctx, path)
	if err != nil {
		return Result{}, switchOutcome(ctx, path, branch, err.Error())
	}
	if afterDetached || after != fullRef {
		return Result{}, switchOutcome(ctx, path, branch, "the checkout did not end on "+fullRef)
	}
	return result, nil
}

// guardRefused keeps a typed guard answer's code (worktree_in_use, worktree_owned, or whatever the guard answered) and
// enriches it with where the checkout stood and how to clear the refusal; a guard error with no code becomes a typed
// worktree_guard_failed with the same context.
func guardRefused(err error, situation string) error {
	remedy := map[string]string{
		"worktree_in_use": "stop the agent or wait for its command to finish, then retry",
		"worktree_owned":  "remove or detach the room or agent record that owns the folder, then retry",
	}
	var gitErr *Error
	if errors.As(err, &gitErr) {
		message := gitErr.Err.Error() + " (" + situation
		if help, ok := remedy[gitErr.Code]; ok {
			message += "; " + help
		}
		return &Error{Code: gitErr.Code, Err: fmt.Errorf("%s; nothing was changed)", message)}
	}
	return problem("worktree_guard_failed", err.Error()+" ("+situation+"; nothing was changed)")
}

// switchOutcome answers a failed or cancelled checkout as a typed worktree_switch_failed that reports the state the
// worktree is actually in now: a failed checkout can leave partial changes, so no rollback is promised and nothing is
// cleaned up behind Git's back; the person sees the path, the room branch, Git's reason, and the observed HEAD and
// dirty count.
func switchOutcome(ctx context.Context, path, branch, cause string) error {
	ref, detached, err := worktreeHead(ctx, path)
	state := "unreadable"
	if err == nil {
		state = worktreeStateLabel(ref, detached)
	}
	head := "unknown"
	if commit, headErr := git(ctx, path, "rev-parse", "--verify", "HEAD^{commit}"); headErr == nil {
		head = commit
	}
	dirty := -1
	if count, countErr := dirtyCount(ctx, path, true); countErr == nil {
		dirty = count
	}
	return problem("worktree_switch_failed", fmt.Sprintf("returning the worktree %s to the room branch %s failed: %s; it is now on %s (HEAD %s, %d uncommitted, untracked or ignored files); the checkout may have left partial changes, and nothing was rolled back or cleaned up", path, branch, cause, state, head, dirty))
}

func Remove(ctx context.Context, root, roomID, baseRef string, force bool) (Result, error) {
	return remove(ctx, root, roomID, baseRef, "", force, false, nil, nil)
}

// RemoveWithBase is Remove with the room's recorded base commit named: the merged rule also counts a branch whose tree is exactly that
// commit's tree, even after the base branch has moved on. An empty baseCommit keeps the older rule.
func RemoveWithBase(ctx context.Context, root, roomID, baseRef, baseCommit string, force bool) (Result, error) {
	return remove(ctx, root, roomID, baseRef, baseCommit, force, false, nil, nil)
}

// RemoveClosedRoom removes a closed task room's worktree the way the close sweep does. It applies the same safety checks as Remove, with
// one difference: an ignored file is not work when it is aimebu's own .aimebu/ runtime file or when one of its path components is one of
// the project's reclaimable build directories (internal/worktree/reclaimable.go), because a non-force removal already
// deletes ignored files. Any other ignored file, and every uncommitted or untracked non-ignored file, keeps the worktree; a keep for
// ignored files names their size and first paths, so a person can clean them up by hand. A live room's manual removal keeps Remove's
// stricter rule and preserves every ignored file.
//
// The closed-room removal also reads the checkout's branch shape instead of refusing every HEAD that is not the room branch: a
// repository of another kind at the path is still refused outright (nothing in it is reclaimed), and a Git operation in progress (a
// paused rebase, a merge, a cherry-pick, a revert, a bisect) keeps the worktree as preserved with the reclaim of the build output;
// the same keep answers a detached HEAD whose commit no local branch holds (tags, remote-tracking refs and stashes do not count as
// reachable), a HEAD on an unborn branch, a HEAD whose ref is not a local branch, and a HEAD that cannot be read. A proven-clean
// worktree on another named local branch is removed with both branches kept, as is one detached at a commit a local branch holds; the
// reason says what stayed. The kept branch rules run before the dirty counts, so a keep never reclaims below a nested repository.
func RemoveClosedRoom(ctx context.Context, root, roomID, baseRef string, reclaimable []string) (Result, error) {
	return remove(ctx, root, roomID, baseRef, "", false, true, reclaimable, nil)
}

// RemoveClosedRoomWithBase is RemoveClosedRoom with the room's recorded base commit named (see RemoveWithBase).
func RemoveClosedRoomWithBase(ctx context.Context, root, roomID, baseRef, baseCommit string, reclaimable []string) (Result, error) {
	return remove(ctx, root, roomID, baseRef, baseCommit, false, true, reclaimable, nil)
}

// RemoveClosedRoomGuarded is RemoveClosedRoom with the supervisor's last look: when the guard reports an active agent or command in
// the folder, another owner, or fails, nothing is reclaimed and the keep stands as it was (the next sweep asks again). On a clean
// worktree the guard runs once more before the removal itself, so a queued or running command that has its working directory in
// the folder blocks the removal even though the keep rules would accept it: they can only prove what is on disk, and a live process the
// records name is not on disk.
func RemoveClosedRoomGuarded(ctx context.Context, root, roomID, baseRef string, reclaimable []string, guard Guard) (Result, error) {
	return remove(ctx, root, roomID, baseRef, "", false, true, reclaimable, guard)
}

// RemoveClosedRoomGuardedWithBase is RemoveClosedRoomGuarded with the room's recorded base commit named (see RemoveWithBase).
func RemoveClosedRoomGuardedWithBase(ctx context.Context, root, roomID, baseRef, baseCommit string, reclaimable []string, guard Guard) (Result, error) {
	return remove(ctx, root, roomID, baseRef, baseCommit, false, true, reclaimable, guard)
}

func remove(ctx context.Context, root, roomID, baseRef, baseCommit string, force, closedRoom bool, reclaimable []string, guard Guard) (Result, error) {
	root, exclude, err := repo(ctx, root)
	if err != nil {
		return Result{}, err
	}
	return locked(ctx, exclude, func() (Result, error) {
		path, branch, err := pathAndBranch(root, roomID)
		if err != nil {
			return Result{}, err
		}
		marker, err := beginOperation(root, "remove", path)
		if err != nil {
			return Result{}, err
		}
		defer marker.remove()
		if err := checkActiveOperations(filepath.Join(root, ".aimebu", "worktrees", operationMarkerDir), marker); err != nil {
			return Result{}, err
		}
		sweepLeftoverTrashLocked(root)
		result := Result{Path: path, Branch: branch, BaseRef: baseRef, BaseCommit: baseCommit, State: "removed"}
		// keepPreserved keeps the worktree with its reason and still reclaims the build output it safely can, so the preserved
		// state and what it did reclaim both survive a reclaim that cannot finish (the issues name what stayed and why).
		// skipReclaim leaves the build output alone entirely: the keep reason is itself a nested repository, so every candidate
		// below it would be kept anyway and the nested work is the one thing nothing may touch.
		keepPreserved := func(reason string, skipReclaim bool) (Result, error) {
			if closedRoom && !skipReclaim && checkGuard(ctx, guard, path) == nil {
				reclaimed, issues, reclaimErr := reclaimBuildOutputLocked(ctx, path, reclaimable, false)
				if reclaimErr != nil && len(issues) == 0 {
					// A failure before any candidate (the git status itself) still says the reclaim did not run.
					issues = append(issues, CleanupIssue{Code: cleanupIOError, Message: reclaimErr.Error()})
				}
				result.Reclaimed, result.CleanupIssues = reclaimed, issues
			}
			result.State, result.Reason = "preserved", reason
			return result, nil
		}
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			return result, nil
		} else if err != nil {
			return Result{}, err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return Result{}, problem("unsafe_path", "worktree path must be a real directory")
		}
		// The common-dir check comes before the branch handling, so a worktree of another repository at the path is refused
		// outright and nothing in it is reclaimed (the same precedence Ensure applies).
		rootCommon, rootErr := commonDir(ctx, root)
		pathCommon, pathErr := commonDir(ctx, path)
		if rootErr != nil || pathErr != nil || !sameRealLocation(rootCommon, pathCommon) {
			return Result{}, problem("path_exists", "worktree path belongs to another repository")
		}
		// otherBranch names a real local branch a closed-room worktree's HEAD is attached to that is not the room's, and
		// detachedAt names the commit a detached HEAD stands on that some local branch holds; both stay empty when HEAD is on
		// the room branch or when the caller keeps the plain refusal below (a live room's manual removal, or a forced one).
		var otherBranch, detachedAt string
		if closedRoom && !force {
			ref, headDetached, headErr := worktreeHead(ctx, path)
			if headErr != nil {
				// A HEAD that cannot be read is a keep, not a failure: when unsure, keep, and the re-check asks again.
				return keepPreserved("the worktree's HEAD could not be read ("+headErr.Error()+")", false)
			}
			if why, whyErr := pausedOperation(ctx, path); whyErr != nil {
				return Result{}, whyErr
			} else if why != "" {
				return keepPreserved(why, false)
			}
			if headDetached {
				detachedAt, err = git(ctx, path, "rev-parse", "--verify", "HEAD^{commit}")
				if err != nil {
					return Result{}, err
				}
				held, heldErr := localBranchHolds(ctx, root, detachedAt)
				if heldErr != nil {
					return Result{}, heldErr
				}
				if !held {
					return keepPreserved("detached HEAD at "+detachedAt+"; no local branch holds it", false)
				}
				// The removal goes on: the commit and its history stay reachable from the local branch that holds it.
			} else if ref != "refs/heads/"+branch {
				if !strings.HasPrefix(ref, "refs/heads/") {
					return keepPreserved("HEAD is on "+ref+", not a local branch", false)
				}
				otherBranch = strings.TrimPrefix(ref, "refs/heads/")
				if _, branchErr := git(ctx, root, "show-ref", "--verify", "--quiet", ref); branchErr != nil {
					return keepPreserved("on unborn branch "+otherBranch, false)
				}
			}
		} else {
			current, err := git(ctx, path, "symbolic-ref", "--quiet", "--short", "HEAD")
			if err != nil || current != branch {
				return Result{}, problem("branch_conflict", "worktree path does not use the room branch")
			}
		}
		if !force {
			// The nested-repository check runs before the dirty counts, so a keep for a nested repository never reclaims: the
			// safeguard would keep every candidate under the nested repository anyway, and the embedded work is what nothing
			// may touch.
			nested, err := nestedRepos(ctx, path)
			if err != nil {
				return Result{}, err
			}
			if nested != "" {
				return keepPreserved(nested, true)
			}
			if closedRoom {
				dirty, kept, err := closedRoomWork(ctx, path, reclaimableSet(reclaimable))
				if err != nil {
					return Result{}, err
				}
				if dirty > 0 {
					return keepPreserved(fmt.Sprintf("%d uncommitted or untracked files", dirty), false)
				}
				if len(kept) > 0 {
					return keepPreserved(keptIgnoredReason(ctx, path, kept), false)
				}
			} else {
				dirty, err := dirtyCount(ctx, path, true)
				if err != nil {
					return Result{}, err
				}
				if dirty > 0 {
					return keepPreserved(fmt.Sprintf("%d uncommitted or generated files", dirty), false)
				}
			}
			// The branch keeps every commit whether or not its merge can be proven, and reopening the room re-adds the worktree
			// from it (Ensure), so a proven-clean closed-room worktree is removed even when the branch is unmerged or no base
			// candidate resolves; the reason words which held instead of keeping the folder. A live room's manual removal keeps
			// the stricter merged rule and preserves the worktree. A worktree on another local branch, or detached at a commit a
			// local branch holds, skips the question entirely: the branch that holds the work is kept either way.
			if otherBranch == "" && detachedAt == "" {
				bases := removalBases(ctx, root, baseRef)
				merged, err := treeMatchesAnyBase(ctx, root, branch, baseCommit, bases)
				if err != nil {
					return Result{}, err
				}
				if !merged && len(bases) > 0 {
					merged, err = mergedIntoAny(ctx, root, branch, bases)
					if err != nil {
						return Result{}, err
					}
				}
				if !merged {
					if !closedRoom {
						if len(bases) == 0 {
							return keepPreserved("base branch is unknown", false)
						}
						return keepPreserved("room branch has unmerged commits", false)
					}
					if len(bases) == 0 {
						result.Reason = "base branch unknown; worktree reclaimed, branch kept"
					} else {
						result.Reason = "branch unmerged; worktree reclaimed, branch kept"
					}
				}
			}
		}
		// The clean, merged closed-room worktree's last look: a queued or running command with its working
		// directory inside is still work the folder holds, and the removal itself cannot see it on disk.
		if closedRoom && !force {
			if err := checkGuard(ctx, guard, path); err != nil {
				return Result{}, err
			}
		}
		if otherBranch != "" {
			result.Reason = "on branch " + otherBranch + "; worktree reclaimed, branches kept"
		} else if detachedAt != "" {
			result.Reason = "detached HEAD at " + detachedAt + "; worktree reclaimed, branches kept"
		}
		if err := removeWorktreeAtomically(ctx, root, rootCommon, path); err != nil {
			return Result{}, err
		}
		return result, nil
	})
}

// Retire sets the branch of a worktree that is gone aside under a name nothing will use again, so the name it had can be given to someone else: the work
// on it is kept, and a worktree made later under the same name starts from the base and not from these commits. It renames aimebu/<name> to
// aimebu/<name>-removed-<n>, n being the first number not taken, and reports the new name in Branch (empty when there was no branch to set aside).
// It refuses while a worktree still stands at the name's path, and it is safe to call again.
func Retire(ctx context.Context, root, roomID string) (Result, error) {
	root, exclude, err := repo(ctx, root)
	if err != nil {
		return Result{}, err
	}
	return locked(ctx, exclude, func() (Result, error) {
		path, branch, err := pathAndBranch(root, roomID)
		if err != nil {
			return Result{}, err
		}
		marker, err := beginOperation(root, "retire", path)
		if err != nil {
			return Result{}, err
		}
		defer marker.remove()
		sweepLeftoverTrashLocked(root)
		result := Result{Path: path, State: "removed"}
		if _, err := os.Lstat(path); err == nil {
			return Result{}, problem("worktree_exists", "the worktree is still there: remove it before its branch is set aside")
		} else if !errors.Is(err, os.ErrNotExist) {
			return Result{}, err
		}
		if _, err := git(ctx, root, "show-ref", "--verify", "--quiet", "refs/heads/"+branch); err != nil {
			return result, nil // no branch: nothing to set aside
		}
		for n := 1; n < 1000; n++ {
			next := fmt.Sprintf("%s-removed-%d", branch, n)
			if _, err := git(ctx, root, "show-ref", "--verify", "--quiet", "refs/heads/"+next); err == nil {
				continue
			}
			if _, err := git(ctx, root, "branch", "-m", "--", branch, next); err != nil {
				return Result{}, problem("branch_rename_failed", err.Error())
			}
			result.Branch = next
			return result, nil
		}
		return Result{}, problem("branch_rename_failed", "no free name to set the branch aside under")
	})
}

// Inspect reports a room worktree without changing anything: whether it exists, how big it is, whether it has uncommitted or generated
// files, where its branch stands against baseRef, and when it was last touched. It is what the cleanup decides on.
func Inspect(ctx context.Context, root, roomID, baseRef string) (Result, error) {
	return InspectWithBase(ctx, root, roomID, baseRef, "")
}

// InspectWithBase is Inspect with the room's recorded base commit named, so the merge state also counts an exact tree match with it.
func InspectWithBase(ctx context.Context, root, roomID, baseRef, baseCommit string) (Result, error) {
	root, _, err := repo(ctx, root)
	if err != nil {
		return Result{}, err
	}
	path, branch, err := pathAndBranch(root, roomID)
	if err != nil {
		return Result{}, err
	}
	result := Result{Path: path, Branch: branch, BaseRef: baseRef, State: "removed"}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return result, nil
	} else if err != nil {
		return Result{}, err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return Result{}, problem("unsafe_path", "worktree path must be a real directory")
	}
	current, err := git(ctx, path, "symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil || current != branch {
		return Result{}, problem("branch_conflict", "worktree path does not use the room branch")
	}
	rootCommon, rootErr := commonDir(ctx, root)
	pathCommon, pathErr := commonDir(ctx, path)
	if rootErr != nil || pathErr != nil || !sameRealLocation(rootCommon, pathCommon) {
		return Result{}, problem("path_exists", "worktree path belongs to another repository")
	}
	result.State = "ready"
	if result.HeadCommit, err = git(ctx, path, "rev-parse", "--verify", "HEAD^{commit}"); err != nil {
		return Result{}, err
	}
	if result.DirtyFiles, err = dirtyCount(ctx, path, true); err != nil {
		return Result{}, err
	}
	bases := removalBases(ctx, root, baseRef)
	if merged, err := treeMatchesAnyBase(ctx, root, branch, baseCommit, bases); err == nil {
		result.Merged = merged
	}
	if !result.Merged && len(bases) > 0 {
		result.Merged, _ = mergedIntoAny(ctx, root, branch, bases)
	}
	latest := time.Time{}
	if stamp, err := git(ctx, path, "log", "-1", "--format=%ct", "HEAD"); err == nil {
		if seconds, err := strconv.ParseInt(stamp, 10, 64); err == nil {
			latest = time.Unix(seconds, 0)
		}
	}
	err = filepath.WalkDir(path, func(entry string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil // a file that vanished mid-walk is not an error
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if d.IsDir() && d.Name() == ".git" {
			return fs.SkipDir // the worktree's own .git is a file; a nested repository's history is not this room's work
		}
		if fi, err := d.Info(); err == nil && !d.IsDir() {
			result.SizeBytes += fi.Size()
			if fi.ModTime().After(latest) {
				latest = fi.ModTime()
			}
		}
		return nil
	})
	if err != nil {
		return Result{}, err
	}
	if !latest.IsZero() {
		result.LastActivity = latest.UTC().Format(time.RFC3339)
	}
	return result, nil
}
