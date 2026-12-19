package atomicfile

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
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
	return publish(target, dir, base, data, opts.mode(), func() error {
		return verifySnapshot(target, snap)
	})
}

// Remove removes the file at path only while its contents still match snap:
// a file that changed since the snapshot refuses with ErrChanged and stays,
// and an already missing file is a successful no-op. Like Publish, the check
// and the removal are two steps.
func Remove(path string, snap Snapshot) error {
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
	return os.Remove(path)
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
