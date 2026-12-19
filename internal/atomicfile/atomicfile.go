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
	// a visible existing file.
	Mode os.FileMode
	// FollowSymlinks resolves every path component including the final one,
	// so a symlinked file keeps pointing at the same place and the file
	// behind it is replaced. When false, only the parent directory's
	// symlinks are resolved and the rename replaces the final component
	// itself, symlink or not.
	FollowSymlinks bool
}

// Test seams: the sync and rename steps are variables so tests can observe
// their order and inject failures.
var (
	syncFile = (*os.File).Sync
	syncDir  = (*os.File).Sync
	rename   = os.Rename
)

// Write publishes data at path. It writes a unique temp file in the target's
// directory, sets the mode, syncs the file, renames it over the target and
// syncs the parent directory, so both the contents and the rename survive a
// crash. An error leaves the previous file at path as it was; the two syncs
// are the only steps that can fail after the publication happened, and both
// are reported.
func Write(path string, data []byte, opts Options) error {
	mode := opts.Mode
	if mode == 0 {
		mode = 0o600
	}
	// Only the configured path's own parent is created. A resolution that
	// lands elsewhere must find its directory already there.
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	r := resolver{wanted: path}
	var dir, base string
	if opts.FollowSymlinks {
		target, err := r.resolve(path)
		if err != nil {
			return err
		}
		dir, base = filepath.Dir(target), filepath.Base(target)
		info, err := os.Stat(dir)
		if err != nil {
			if os.IsNotExist(err) {
				return fmt.Errorf("atomicfile: %s resolves to %s whose directory does not exist; not creating directories outside the configured path: %w", path, target, err)
			}
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("atomicfile: %s resolves to %s under %s, which is not a directory", path, target, dir)
		}
	} else {
		var err error
		dir, base, err = r.resolveParent(path)
		if err != nil {
			return err
		}
	}
	return publish(filepath.Join(dir, base), dir, base, data, mode)
}

// publish writes the temp file and renames it over target.
func publish(target, dir, base string, data []byte, mode os.FileMode) error {
	// A replacement keeps the replaced file's owner when the process is
	// privileged enough to set it, so a root-run server does not hand its
	// files to root (the same rule the credential writers use).
	var owner *syscall.Stat_t
	if os.Geteuid() == 0 {
		if info, err := os.Stat(target); err == nil {
			if st, ok := info.Sys().(*syscall.Stat_t); ok {
				owner = st
			}
		}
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
	if err := rename(name, target); err != nil {
		return err
	}
	done = true
	return syncParent(dir)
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
