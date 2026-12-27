package switcher

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"github.com/goccy/go-json"

	"github.com/hrubymar10/aimebu/v2/internal/atomicfile"
)

const stateVersion = 1

// State is the single source of truth for all switcher runtime state. It is
// read and written atomically; every mutator that touches this file holds
// switcher/.lock for the entire read-modify-write cycle.
type State struct {
	Version int               `json:"version"`
	Enabled bool              `json:"enabled"`
	Active  map[string]string `json:"active"` // tool → profile name, absent = none active
}

func emptyState() State {
	return State{Version: stateVersion, Active: map[string]string{}}
}

func (m *Manager) statePath() string { return filepath.Join(m.root, "state.json") }

// loadState reads state.json. If the file is absent a fresh empty state is
// returned. An unknown version is rejected loudly rather than parsed
// optimistically — a future version of the file would be silently corrupted.
func (m *Manager) loadState() (State, error) {
	data, err := os.ReadFile(m.statePath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return emptyState(), nil
		}
		return State{}, fmt.Errorf("read state.json: %w", err)
	}
	var s State
	if err := json.Unmarshal(data, &s); err != nil {
		return State{}, fmt.Errorf("parse state.json: %w", err)
	}
	if s.Version != stateVersion {
		return State{}, fmt.Errorf("state.json: unsupported version %d (expected %d)", s.Version, stateVersion)
	}
	if s.Active == nil {
		s.Active = map[string]string{}
	}
	return s, nil
}

// saveState writes state.json atomically (temp file + rename) with mode 0600.
func (m *Manager) saveState(s State) error {
	if err := os.MkdirAll(m.root, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return atomicWriteFollow(m.statePath(), data, 0o600)
}

// atomicWrite publishes metadata files (backups, captured profile copies) by
// temp file + rename: a crash mid-write can never leave a half-written file
// at path. A path that ends in a symlink is replaced, not followed — these
// writers snapshot a profile's copy, and the stored copy of the active
// profile is itself a link to the live file that must become a regular
// snapshot, never be written through.
//
// Writes to LIVE harness credential files do not go through here: they use
// writeLiveCred, writeLiveCAS and clearLive below, which follow a live
// credential symlink instead of replacing it.
// instead of replacing it.
func atomicWrite(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	ok = true
	return nil
}

// atomicWriteFollow publishes aimebu's own metadata files (state.json, the
// manual choice, alert identities, profile labels, the token-copies marker)
// through internal/atomicfile with the follow policy, so a symlinked path
// keeps pointing at the file behind it.
func atomicWriteFollow(path string, data []byte, mode os.FileMode) error {
	return atomicfile.Write(path, data, atomicfile.Options{Mode: mode, FollowSymlinks: true})
}

// liveWriteOptions is the explicit policy of every write to a live harness
// credential file: the file is forced to 0600 (the documented safer default
// for credentials) and the path's symlink chain is resolved and followed —
// a live credential that is itself a symlink keeps pointing where it did,
// and the file behind it is replaced, never the link.
func liveWriteOptions() atomicfile.Options {
	return atomicfile.Options{Mode: 0o600, FollowSymlinks: true}
}

// writeLiveCred publishes data at a live harness credential path against a fresh
// snapshot of what the path holds at that moment, re-reading and publishing
// again after a detected change, at most attempts times (atomicfile.Update).
// A change that lands inside the last check-to-rename window can still
// publish: the compare-and-swap narrows the lost-update window, it does not
// close it.
func writeLiveCred(path string, data []byte, attempts int) error {
	_, err := atomicfile.Update(path, liveWriteOptions(), attempts, func([]byte, bool) ([]byte, bool, error) {
		return data, true, nil
	})
	return err
}

// writeLiveCAS publishes data at a live harness credential path only while
// the file still matches snap: a file that changed since the snapshot is left
// alone and the conflict is returned, never retried — a restore or a rollback
// must not publish over data it has not seen. The caller re-reads and decides
// what the changed file means.
func writeLiveCAS(path string, snap atomicfile.Snapshot, data []byte) error {
	return atomicfile.Publish(path, snap, data, liveWriteOptions())
}

// writeLiveCASFresh is writeLiveCAS against a snapshot taken now: one fresh
// look at what the path holds, then publish or refuse, with no retry on a
// stale snapshot. It is the shape of a rollback: the bytes go back only over
// what is really there.
func writeLiveCASFresh(path string, data []byte) error {
	snap, err := atomicfile.Take(path)
	if err != nil {
		return err
	}
	return writeLiveCAS(path, snap, data)
}

// clearLive removes the file a live harness credential path resolves to,
// leaving a symlink on the way in place, only while its contents still match
// snap: a file that changed since the snapshot is left alone and the conflict
// is returned. An already missing file (a dangling link, an absent path) is a
// no-op.
func clearLive(path string, snap atomicfile.Snapshot) error {
	err := atomicfile.Remove(path, snap, atomicfile.RemoveOptions{FollowSymlinks: true})
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// clearLiveFresh is clearLive against a snapshot taken now.
func clearLiveFresh(path string) error {
	snap, err := atomicfile.Take(path)
	if err != nil {
		return err
	}
	return clearLive(path, snap)
}

// fileLock wraps a flock'd file descriptor.
type fileLock struct {
	f      *os.File
	legacy *os.File
}

// acquireLock takes an existing v1 lock first when it differs from the local
// lock, then creates and locks the local file. Both switchers share live creds.
func (m *Manager) acquireLock() (*fileLock, error) {
	home, err := m.ResolveHome()
	if err != nil {
		return nil, err
	}
	legacyPath := filepath.Join(home, ".aimebu", "switcher", ".lock")
	legacy, err := os.Open(legacyPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if legacy != nil {
		legacyInfo, err := legacy.Stat()
		if err != nil {
			_ = legacy.Close()
			return nil, err
		}
		localInfo, err := os.Stat(m.lockPath())
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			_ = legacy.Close()
			return nil, err
		}
		if err == nil && os.SameFile(legacyInfo, localInfo) {
			_ = legacy.Close()
			legacy = nil
		} else if err := syscall.Flock(int(legacy.Fd()), syscall.LOCK_EX); err != nil {
			_ = legacy.Close()
			return nil, err
		}
	}
	releaseLegacy := func() {
		if legacy != nil {
			_ = syscall.Flock(int(legacy.Fd()), syscall.LOCK_UN)
			_ = legacy.Close()
		}
	}
	if err := os.MkdirAll(m.root, 0o700); err != nil {
		releaseLegacy()
		return nil, err
	}
	f, err := os.OpenFile(m.lockPath(), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		releaseLegacy()
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		_ = f.Close()
		releaseLegacy()
		return nil, err
	}
	return &fileLock{f: f, legacy: legacy}, nil
}

func (l *fileLock) unlock() error {
	if l == nil || l.f == nil {
		return nil
	}
	err := syscall.Flock(int(l.f.Fd()), syscall.LOCK_UN)
	closeErr := l.f.Close()
	l.f = nil
	if l.legacy != nil {
		_ = syscall.Flock(int(l.legacy.Fd()), syscall.LOCK_UN)
		_ = l.legacy.Close()
		l.legacy = nil
	}
	if err != nil {
		return err
	}
	return closeErr
}
