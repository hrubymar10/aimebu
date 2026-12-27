// Package atomicfile publishes files by rename: a reader sees either the old
// file or the new one, never a partial one, and a crash mid-write cannot leave
// a half-written file at the target path. It has no internal imports, so every
// writer that must not corrupt a file through a symlink or lose a sync can
// share one implementation.
package atomicfile

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// maxSymlinkHops bounds how many symbolic links one write follows while
// resolving its target, the same order the kernel's own ELOOP bound uses.
const maxSymlinkHops = 40

// Options controls one Write.
type Options struct {
	// Mode is the published file's mode; zero means 0600. The mode is set
	// on the private temp file before it is published, never by a chmod of
	// a visible existing file. Zero together with PreserveMode is refused:
	// they are two different policies and a caller states one per call.
	Mode os.FileMode
	// PreserveMode publishes an existing target at the mode the resolved
	// target already has (never the mode of a symlink on the way) and a
	// file that does not exist yet at 0600. It is the explicit per-call
	// policy for config and state files that must keep their mode; the
	// default policy forces Mode, so credential targets stay at the mode
	// the caller chose for them.
	PreserveMode bool
	// FollowSymlinks resolves every path component including the final one,
	// so a symlinked file keeps pointing at the same place and the file
	// behind it is replaced. When false, only the parent directory's
	// symlinks are resolved and the rename replaces the final component
	// itself, symlink or not.
	FollowSymlinks bool
}

// Test seams: the sync and rename steps are variables so tests can observe
// their order and inject failures. beforeRenameHook is the seam a test uses
// to act between the temp file's completion and the guarded re-check just
// before the rename; it is nil in production.
var (
	syncFile = (*os.File).Sync
	syncDir  = (*os.File).Sync
	rename   = os.Rename

	beforeRenameHook func()
)

// Write publishes data at path. It writes a unique temp file in the target's
// directory, sets the mode, syncs the file, renames it over the target and
// syncs the parent directory, so both the contents and the rename survive a
// crash. An error leaves the previous file at path as it was; the two syncs
// are the only steps that can fail after the publication happened, and both
// are reported.
func Write(path string, data []byte, opts Options) error {
	target, dir, base, err := resolveTarget(path, opts)
	if err != nil {
		return err
	}
	return publish(target, dir, base, data, opts, nil)
}

// mode is the mode a publication uses: zero means 0600.
func (o Options) mode() os.FileMode {
	if o.Mode == 0 {
		return 0o600
	}
	return o.Mode
}

// publish writes the temp file and renames it over target. guard, when not
// nil, runs between the temp file's completion and the rename: a mismatch it
// reports aborts the publication and the temp file is removed, leaving the
// target as the other writer left it.
func publish(target, dir, base string, data []byte, opts Options, guard func() error) error {
	mode, owner, err := publication(target, opts)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+base+".*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	done := false
	defer func() {
		if !done {
			_ = tmp.Close()
			_ = os.Remove(name)
		}
	}()
	if err := tmp.Chmod(mode); err != nil {
		return err
	}
	if owner != nil && (owner.Uid != 0 || owner.Gid != 0) {
		if err := tmp.Chown(int(owner.Uid), int(owner.Gid)); err != nil {
			return err
		}
	}
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	// The contents must be on the disk before the rename publishes them: a
	// crash after a rename of unsynced data would leave an empty or torn
	// file at the target.
	if err := syncFile(tmp); err != nil {
		return fmt.Errorf("atomicfile: sync %s: %w", name, err)
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	// The seam first, so a mutation a test injects here is what the guard sees.
	if beforeRenameHook != nil {
		beforeRenameHook()
	}
	// The guarded re-check: as close to the rename as the two-step design
	// allows, and always after the new contents are complete on the disk.
	if guard != nil {
		if err := guard(); err != nil {
			return err
		}
	}
	if err := rename(name, target); err != nil {
		return err
	}
	done = true
	return syncParent(dir)
}

// publication decides the mode and the owner one publication must give the
// file at target, from the caller's explicit policy and what is at the target
// now. The owner of an existing file is preserved: privileged enough, the
// temp file is chowned to it; as an unprivileged user the caller must already
// be the owner, and a foreign owner is a clear error instead of a silent
// change of ownership — a rename would hand the file to the process's user,
// and quietly taking a file away from its owner is never the safer side.
// Platforms whose FileInfo carries no owner stat nothing to preserve and skip
// the check.
func publication(target string, opts Options) (mode os.FileMode, owner *syscall.Stat_t, err error) {
	if opts.PreserveMode && opts.Mode != 0 {
		return 0, nil, errors.New("atomicfile: Mode and PreserveMode are two policies; set one per call")
	}
	mode = opts.mode()
	info, statErr := os.Stat(target)
	if statErr != nil {
		if os.IsNotExist(statErr) {
			if opts.PreserveMode {
				mode = 0o600 // a new file is published private, whatever the policy
			}
			return mode, nil, nil
		}
		return 0, nil, statErr
	}
	if opts.PreserveMode {
		mode = info.Mode().Perm()
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		owner = st
		if os.Geteuid() != 0 && st.Uid != uint32(os.Geteuid()) {
			return 0, nil, fmt.Errorf("atomicfile: %s is owned by uid %d, not by this process's uid %d, and its owner cannot be preserved without privileges", target, st.Uid, os.Geteuid())
		}
	}
	return mode, owner, nil
}

// syncParent makes the rename itself durable by syncing the directory it
// happened in. A filesystem that cannot sync a directory reports EINVAL or
// ENOTSUP; every other error is real and is reported even though the
// publication already happened.
func syncParent(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("atomicfile: open %s to sync it: %w", dir, err)
	}
	defer d.Close()
	if err := syncDir(d); err != nil {
		if errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.ENOTSUP) {
			return nil
		}
		return fmt.Errorf("atomicfile: sync directory %s: %w", dir, err)
	}
	return nil
}

// resolver resolves the symlinks in one path with a shared hop budget.
type resolver struct {
	wanted string // the configured path, for error messages
	hops   int
}

// resolve walks path component by component, expanding every symlink it meets
// (a relative link target resolves against the link's own directory) and
// returns the fully resolved path. A missing final component resolves to
// itself: the caller then creates the file there, which is how a write to a
// dangling symlink lands at the missing target and leaves the link alone.
func (r *resolver) resolve(path string) (string, error) {
	path = filepath.Clean(path)
	if !filepath.IsAbs(path) {
		abs, err := filepath.Abs(path)
		if err != nil {
			return "", err
		}
		path = abs
	}
	dir := filepath.Dir(path)
	if dir == path {
		return path, nil
	}
	parent, err := r.resolve(dir)
	if err != nil {
		return "", err
	}
	full := filepath.Join(parent, filepath.Base(path))
	info, err := os.Lstat(full)
	if err != nil {
		if os.IsNotExist(err) {
			return full, nil
		}
		return "", err
	}
	if info.Mode()&os.ModeSymlink == 0 {
		return full, nil
	}
	return r.expand(full, parent)
}

// expand reads one symlink and continues the walk at its target.
func (r *resolver) expand(link, linkDir string) (string, error) {
	target, err := os.Readlink(link)
	if err != nil {
		return "", err
	}
	r.hops++
	if r.hops > maxSymlinkHops {
		return "", fmt.Errorf("atomicfile: %s: too many levels of symbolic links (over %d): %w", r.wanted, maxSymlinkHops, syscall.ELOOP)
	}
	if !filepath.IsAbs(target) {
		// A relative target resolves against the link's directory. linkDir
		// is already fully resolved, so joining against it cannot walk back
		// through a symlink.
		target = filepath.Join(linkDir, target)
	}
	return r.resolve(target)
}

// resolveParent resolves the directory containing path, following symlink
// components in it, and returns that directory with path's final component,
// which it leaves unresolved: the rename then replaces the final component
// itself, symlink or not, and never the file behind it.
func (r *resolver) resolveParent(path string) (dir, base string, err error) {
	resolved, err := r.resolve(filepath.Dir(path))
	if err != nil {
		return "", "", err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", "", err
	}
	if !info.IsDir() {
		return "", "", fmt.Errorf("atomicfile: %s: parent %s is not a directory", path, resolved)
	}
	return resolved, filepath.Base(path), nil
}
