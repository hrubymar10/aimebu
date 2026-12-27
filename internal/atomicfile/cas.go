package atomicfile

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// ErrChanged reports that a file is no longer what a Snapshot captured, so a
// publication or removal that compared against that snapshot was abandoned:
// the file on disk is left exactly as the other writer left it.
var ErrChanged = errors.New("atomicfile: the file changed since its snapshot was taken")

// Snapshot is the change signal of one file: whether the file exists and the
// SHA-256 of its full contents. It is comparable; the zero Snapshot describes
// a file that does not exist. The file's mode is deliberately not part of the
// signal: a mode fix is a property of the write that publishes, not a sign
// that another writer touched the file.
type Snapshot struct {
	exists bool
	sum    [sha256.Size]byte
}

// Missing is the snapshot of a path that holds no file.
func Missing() Snapshot { return Snapshot{} }

// SnapshotOf captures data as the contents of an existing file, for a caller
// that already holds the bytes it read.
func SnapshotOf(data []byte) Snapshot {
	return Snapshot{exists: true, sum: sha256.Sum256(data)}
}

// Take reads path and captures what Publish and Remove compare against.
// A missing file is the zero Snapshot; any other read error is reported.
func Take(path string) (Snapshot, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Missing(), nil
	}
	if err != nil {
		return Snapshot{}, err
	}
	return SnapshotOf(data), nil
}

// Publish writes data at path only while the file still matches snap: the
// snapshot is verified again from the resolved target after the new contents
// have been written, synced and closed — immediately before the rename — and
// a file that changed in between — or appeared, vanished, or was replaced
// since snap was captured — is left alone and ErrChanged is returned, so the
// caller can re-read, rebuild and try again. Everything else is Write: the
// temp file, the syncs, the rename, the chosen symlink policy, and the
// reported directory sync. The re-check and the rename are two steps, so a
// change that lands inside that window still publishes; Publish narrows the
// lost-update window, it does not close it.
func Publish(path string, snap Snapshot, data []byte, opts Options) error {
	target, dir, base, err := resolveTarget(path, opts)
	if err != nil {
		return err
	}
	return publish(target, dir, base, data, opts, func() error {
		return verifySnapshot(target, snap)
	})
}

// RemoveOptions controls one Remove.
type RemoveOptions struct {
	// FollowSymlinks resolves the path's whole symlink chain and removes the
	// file at the end of it, leaving every link on the way in place; a
	// resolved target that is already missing (a dangling link, an absent
	// path) is a successful no-op. When false, the final component itself is
	// removed, symlink or not, as os.Remove does.
	FollowSymlinks bool
}

// Remove removes the file at path only while its contents still match snap:
// a file that changed since the snapshot refuses with ErrChanged and stays,
// and an already missing file is a successful no-op. The parent directory of
// the removed file is synced, so the removal itself survives a crash. Like
// Publish, the check and the removal are two steps, so a change landing
// inside that window can still be removed; Remove narrows the lost-delete
// window, it does not close it.
func Remove(path string, snap Snapshot, opts RemoveOptions) error {
	target := path
	if opts.FollowSymlinks {
		r := resolver{wanted: path}
		resolved, err := r.resolve(path)
		if err != nil {
			return err
		}
		target = resolved
		// A dangling link or an absent path has nothing at the end of it to
		// remove, and whatever snap described is gone already: the outcome
		// the removal wanted. The link, if there is one, stays.
		if _, err := os.Lstat(target); err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
	} else {
		current, err := Take(path)
		if err != nil {
			return err
		}
		if current != snap {
			return fmt.Errorf("atomicfile: %s: %w", path, ErrChanged)
		}
		if !snap.exists {
			return nil
		}
		if err := os.Remove(path); err != nil {
			return err
		}
		return syncParent(filepath.Dir(path))
	}
	if err := verifySnapshot(target, snap); err != nil {
		return err
	}
	if err := os.Remove(target); err != nil {
		return err
	}
	return syncParent(filepath.Dir(target))
}

// Update is the read-modify-write publication: it reads path, builds the next
// contents from what it read, publishes them against a snapshot of that read
// (Publish), and on a detected change starts over from a fresh read, at most
// attempts publications deep — attempts 1 re-reads once and never retries; a
// caller that keeps changing under it is abandoned with ErrChanged instead of
// spun on. A build that reports write=false ends the update successfully with
// nothing published. Update reports whether it published. The caller states
// the symlink and mode policy once, in opts; the retries only re-read and
// rebuild, they never reuse a stale snapshot.
func Update(path string, opts Options, attempts int, build func(existing []byte, exists bool) (data []byte, write bool, err error)) (published bool, err error) {
	if attempts < 1 {
		attempts = 1
	}
	for attempt := 0; attempt < attempts; attempt++ {
		existing, readErr := os.ReadFile(path)
		exists := !errors.Is(readErr, fs.ErrNotExist)
		if readErr != nil && exists {
			return false, readErr
		}
		data, write, err := build(existing, exists)
		if err != nil {
			return false, err
		}
		if !write {
			return false, nil
		}
		snap := Missing()
		if exists {
			snap = SnapshotOf(existing)
		}
		if publishErr := Publish(path, snap, data, opts); publishErr == nil {
			return true, nil
		} else if !errors.Is(publishErr, ErrChanged) {
			return false, publishErr
		}
	}
	return false, fmt.Errorf("atomicfile: %s: %w", path, ErrChanged)
}

// RepairMode sets the mode of the file the symlink chain at path resolves to,
// while its contents still match snap: a file that changed (or vanished)
// refuses with ErrChanged, so a mode repair is never applied blindly over a
// concurrent write — the caller re-reads and republishes instead, which
// publishes the mode it wants anyway. The link, if there is one, stays; the
// resolved target is chmodded and fsynced, so the repair survives a crash.
func RepairMode(path string, snap Snapshot, mode os.FileMode) error {
	r := resolver{wanted: path}
	target, err := r.resolve(path)
	if err != nil {
		return err
	}
	if err := verifySnapshot(target, snap); err != nil {
		return err
	}
	info, err := os.Lstat(target)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("atomicfile: %s: %w", path, ErrChanged)
		}
		return err
	}
	if info.Mode().Perm() == mode.Perm() {
		return nil
	}
	if err := os.Chmod(target, mode.Perm()); err != nil {
		return fmt.Errorf("atomicfile: chmod %s: %w", target, err)
	}
	f, err := os.Open(target)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := syncFile(f); err != nil {
		if errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.ENOTSUP) {
			return nil
		}
		return fmt.Errorf("atomicfile: sync %s: %w", target, err)
	}
	return nil
}

// verifySnapshot re-reads target and reports ErrChanged when it no longer
// matches snap. Publish runs it as the rename's guard, from inside publish
// and only once the temp file is complete, so the check sits as close to the
// rename as the two-step design allows.
func verifySnapshot(target string, snap Snapshot) error {
	current, err := Take(target)
	if err != nil {
		return err
	}
	if current != snap {
		return fmt.Errorf("atomicfile: %s: %w", target, ErrChanged)
	}
	return nil
}

// resolveTarget is the resolution Write and Publish share: create the
// configured path's own parent, resolve the symlink policy, and return the
// target path with its directory and final component.
func resolveTarget(path string, opts Options) (target, dir, base string, err error) {
	// Only the configured path's own parent is created. A resolution that
	// lands elsewhere must find its directory already there.
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", "", "", err
	}
	r := resolver{wanted: path}
	if opts.FollowSymlinks {
		resolved, err := r.resolve(path)
		if err != nil {
			return "", "", "", err
		}
		dir, base = filepath.Dir(resolved), filepath.Base(resolved)
		info, err := os.Stat(dir)
		if err != nil {
			if os.IsNotExist(err) {
				return "", "", "", fmt.Errorf("atomicfile: %s resolves to %s whose directory does not exist; not creating directories outside the configured path: %w", path, resolved, err)
			}
			return "", "", "", err
		}
		if !info.IsDir() {
			return "", "", "", fmt.Errorf("atomicfile: %s resolves to %s under %s, which is not a directory", path, resolved, dir)
		}
	} else {
		dir, base, err = r.resolveParent(path)
		if err != nil {
			return "", "", "", err
		}
	}
	return filepath.Join(dir, base), dir, base, nil
}
