package credtarget

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/atomicfile"
	"github.com/hrubymar10/aimebu/v2/internal/usages"
)

// ErrLockBusy is returned when the target's write lock could not be taken
// within the timeout; the caller skips the tick and retries later.
var ErrLockBusy = errors.New("credtarget: storage-write lock busy")

// ErrLockLost is returned when the lock could not be kept exclusively ours while
// the caller worked under it: the heartbeat could not refresh the lock directory,
// the directory turned out to be gone or to belong to another holder (a stalled
// holder's lock is taken over once it looks stale), or the caller refused a
// mutating step because of it. The caller either aborted before touching the
// target, or the write completed without the guarantee that the other holders'
// exclusion held, so it treats the target as unverified and writes it again on
// its next pass.
var ErrLockLost = errors.New("credtarget: storage-write lock lost")

// ErrRefreshTokenPresent is returned when the file on disk still holds a refresh
// token: a /login landed in the target and the server has not imported it yet.
// Overwriting it would destroy the only copy of that login, so WriteTarget
// refuses; only a caller that has rescued and imported it may replace it, through
// WriteImportedLogin.
//
// It wraps usages.ErrTargetHoldsLogin, which is how the refresher recognises it
// without importing this package.
var ErrRefreshTokenPresent = fmt.Errorf("credtarget: target holds a refresh token that has not been imported: %w", usages.ErrTargetHoldsLogin)

// ErrTargetChanged is returned when the target's contents changed between the
// read that built the write and the publish: another writer stored something
// in between (a running Codex session rewrites auth.json without honouring
// any lock). The write was abandoned without publishing; a caller may simply
// write again, which re-reads the file and rebuilds from what is there now.
// The same error reports a clear that refused because the file changed under
// it.
//
// It wraps atomicfile.ErrChanged, which is how the compare-and-swap inside the
// publisher reports the mismatch.
var ErrTargetChanged = fmt.Errorf("credtarget: target changed while it was written: %w", atomicfile.ErrChanged)

// maxWriteAttempts bounds how often a target write re-reads and retries when
// the compare-and-swap finds the file changed: the first attempt plus two
// retries. A target that keeps changing under the writer is abandoned with
// ErrTargetChanged instead of spinning.
const maxWriteAttempts = 3

const (
	defaultLockTimeout       = 3 * time.Second
	defaultHeartbeatInterval = 5 * time.Second
	// storageLockStale is how old a lock directory's mtime may get before it is
	// taken over. It matches Claude's own use of proper-lockfile (stale 15 s,
	// updated every 7.5 s), so a crashed holder is replaced by the same rule.
	storageLockStale = 15 * time.Second
)

// Writer writes targets atomically.
type Writer struct {
	// LockTimeout bounds the wait for <configdir>/.storage-write.lock
	// (claude only). Zero means three seconds.
	LockTimeout time.Duration
	// HeartbeatInterval is how often a held lock's mtime is refreshed so it is
	// never taken for stale. Zero means five seconds, which must stay below half
	// of the stale window.
	HeartbeatInterval time.Duration
	afterLock         func() // test hook: runs while the lock is held
	beforeStaleRemove func() // test hook: runs between judging a lock stale and removing it
	beforeHeartbeat   func() // test hook: runs at the top of each heartbeat tick, before the identity check
	beforeWrite       func() // test hook: runs right before the file is published or removed, after the last guard checks
}

// WriteTarget builds and writes t's new content from the full credential. It
// never overwrites a refresh token that has not been imported: if the file on
// disk holds one it returns ErrRefreshTokenPresent and changes nothing, so the
// refresher and Switch can fan out freely without ever destroying a fresh login.
//
// Claude: take `<configdir>/.storage-write.lock` with proper-lockfile
// semantics (a directory created with mkdir, its mtime refreshed while held,
// stale after 15 s, released with rmdir), re-read the file under the lock
// (workers write mcpOAuth into it under the same lock), BuildTarget(existing,
// full), then a temp file in the SAME directory (0600, owner preserved when
// running privileged), fsync, rename. Codex: the same write without the lock
// (codex has no cross-process lock). A missing target is created (file 0600,
// directory 0700 if it had to be made).
//
// Because Codex honours no lock, the write carries a compare-and-swap guard:
// the file that was read is snapshotted (existence and the SHA-256 of its full
// contents; the file's mode is not part of the signal), and the publish
// re-checks the snapshot right before the rename. A file that changed in
// between — a running Codex session wrote it — is never clobbered: the write
// re-reads the file, rebuilds and retries, at most twice (three attempts),
// with the guards re-run on every attempt. A target that keeps changing is
// abandoned with ErrTargetChanged; an unimported login that appeared is
// refused immediately with ErrRefreshTokenPresent, without a retry. The
// window between the check and the rename itself is not closed — no Codex-side
// lock exists to close it with — so a change landing inside it can still
// publish; the write narrows the lost-update window, it does not eliminate it.
//
// The write is skipped when the built content equals what is on disk, so an
// idle tick never touches the file's mtime; the comparison is against the built
// token-only document, so a file that holds a refresh token always differs. A
// symlink at the target path is replaced by a regular file; the file it pointed
// to is not modified.
func (w *Writer) WriteTarget(t Target, full []byte) error {
	return w.write(t, full, false, false, nil)
}

// WriteImportedLogin is WriteTarget for a caller that has already rescued and
// imported the refresh token the file may hold: the reconciler stripping a
// target after a /login import, and migrate-copies after it saved the live
// credential to the store. It is a separate method rather than a flag so that
// nothing shared can be flipped: every other caller keeps the guard.
func (w *Writer) WriteImportedLogin(t Target, full []byte) error {
	return w.write(t, full, true, false, nil)
}

// LoginGuard decides, from the target's content read under the storage-write lock, whether a login replacement may
// still go ahead. exists is false when the file is gone. Returning (false, nil) skips the write quietly; an error
// aborts it.
type LoginGuard func(existing []byte, exists bool) (write bool, err error)

// WriteImportedLoginIf is WriteImportedLogin with a last look under the storage-write lock (Claude): the guard sees the
// content that is really there, so a rotation or a new /login written by the target's owner between the caller's own
// check and the write is never destroyed, and a removed target is not recreated.
func (w *Writer) WriteImportedLoginIf(t Target, full []byte, guard LoginGuard) error {
	return w.write(t, full, true, false, guard)
}

// WriteFullTarget restores a full credential on disable. A pending /login is
// never overwritten; the reconciler must import it first.
func (w *Writer) WriteFullTarget(t Target, full []byte) error {
	return w.write(t, full, false, true, nil)
}

func (w *Writer) write(t Target, full []byte, loginImported, restoreFull bool, guard LoginGuard) (err error) {
	if t.Tool != ToolClaude && t.Tool != ToolCodex {
		return fmt.Errorf("credtarget: unknown tool %q", t.Tool)
	}
	if !filepath.IsAbs(t.Path) {
		return fmt.Errorf("credtarget: target path %q is not absolute", t.Path)
	}
	dir := filepath.Dir(t.Path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	var lock *storageLock
	if t.Tool == ToolClaude {
		held, lockErr := w.lockStorage(dir)
		if lockErr != nil {
			return lockErr
		}
		lock = held
		defer func() {
			if lost := lock.release(); lost && err == nil {
				err = ErrLockLost
			}
		}()
	}
	// The lock, where one is taken, is held across every attempt: a retry
	// re-reads the same file under the same exclusion, it does not queue again.
	for attempt := 1; ; attempt++ {
		if w.afterLock != nil {
			w.afterLock()
		}
		// The lock we hold may no longer be ours (a stalled hold lets a contender take
		// the stale directory over): refuse to work from a lock we do not own, before
		// anything is read or written.
		if lock != nil {
			if checkErr := lock.check(); checkErr != nil {
				return checkErr
			}
		}
		existing, readErr := os.ReadFile(t.Path)
		exists := !errors.Is(readErr, fs.ErrNotExist)
		if readErr != nil && exists {
			return readErr
		}
		// The compare-and-swap signal: what we read must still be what is
		// published over. Existence and the SHA-256 of the full contents; the
		// file's mode is not part of the signal — a mode fix is decided below,
		// not treated as another writer's change.
		snap := atomicfile.Missing()
		if exists {
			snap = atomicfile.SnapshotOf(existing)
		}
		if guard != nil {
			proceed, guardErr := guard(existing, exists)
			if guardErr != nil || !proceed {
				return guardErr
			}
		}
		if !loginImported && refreshTokenOnDisk(t.Tool, existing) {
			return fmt.Errorf("%w: %s", ErrRefreshTokenPresent, t.Path)
		}
		var built []byte
		if restoreFull {
			built, err = BuildFullTarget(t.Tool, existing, full)
		} else {
			built, err = BuildTarget(t.Tool, existing, full)
		}
		if err != nil {
			return err
		}
		if exists && bytes.Equal(existing, built) {
			info, statErr := os.Stat(t.Path)
			switch {
			case statErr == nil && info.Mode().Perm() != 0o600:
				if lock != nil {
					if checkErr := lock.check(); checkErr != nil {
						return checkErr
					}
				}
				return os.Chmod(t.Path, 0o600)
			case statErr == nil:
				return nil
			}
			// The file vanished between the read and the stat: fall through to
			// the guarded publish, which refuses (and retries) unless it is
			// still the file we read.
		}
		// Last look before the mutating action: the lock must still be ours, or the
		// replacement is aborted leaving the target as it was.
		if lock != nil {
			if checkErr := lock.check(); checkErr != nil {
				return checkErr
			}
		}
		if w.beforeWrite != nil {
			w.beforeWrite()
		}
		publishErr := atomicfile.Publish(t.Path, snap, built, atomicfile.Options{Mode: 0o600})
		if publishErr == nil {
			return nil
		}
		if !errors.Is(publishErr, atomicfile.ErrChanged) {
			return publishErr
		}
		if attempt >= maxWriteAttempts {
			return fmt.Errorf("%w: %s", ErrTargetChanged, t.Path)
		}
		// The file changed under us: start over from what is on disk now. The
		// guards run again on the fresh read, so a login that appeared in the
		// meantime is still refused, immediately and without another attempt.
	}
}

// mapChanged turns the publisher's compare-and-swap mismatch into the
// credential writer's own error, with the target path named.
func mapChanged(err error, path string) error {
	if errors.Is(err, atomicfile.ErrChanged) {
		return fmt.Errorf("%w: %s", ErrTargetChanged, path)
	}
	return err
}

// refreshTokenOnDisk reports whether a credential document holds a usable refresh
// token: claude, a non-empty `refreshToken` (or `refresh_token`) in its OAuth
// section; codex, a non-empty `tokens.refresh_token` (or `refreshToken`).
func refreshTokenOnDisk(tool string, data []byte) bool {
	if len(bytes.TrimSpace(data)) == 0 {
		return false
	}
	doc, err := parseObject(data)
	if err != nil {
		return false
	}
	var sections []string
	var keys []string
	if tool == ToolClaude {
		sections, keys = []string{claudeSection, claudeSectionLegacy}, claudeRefreshKeys
	} else {
		sections, keys = []string{codexTokens}, []string{codexRefreshKey, "refreshToken"}
	}
	for _, name := range sections {
		raw, ok := doc.value(name)
		if !ok {
			continue
		}
		section, err := parseObject(raw)
		if err != nil {
			continue
		}
		for _, key := range keys {
			if value, ok := section.value(key); ok {
				var token string
				if json.Unmarshal(value, &token) == nil && token != "" {
					return true
				}
			}
		}
	}
	return false
}

// StorageWriteLockPath is `<configdir>/.storage-write.lock`.
func StorageWriteLockPath(configDir string) string { return configDir + "/.storage-write.lock" }

// OAuthRefreshLockPath is `<configdir>/.oauth_refresh.lock`, the lock Claude holds while it refreshes its OAuth token.
func OAuthRefreshLockPath(configDir string) string { return configDir + "/.oauth_refresh.lock" }

// storageLock is a held <configdir>/.storage-write.lock. id pins the identity of
// the directory the holder created (compared with os.SameFile): once a contender
// has taken the stale lock over and created its own directory, the stalled holder
// must never refresh or remove the successor's lock.
type storageLock struct {
	path            string
	id              os.FileInfo
	stop            chan struct{}
	done            chan struct{}
	compromised     atomic.Bool
	beforeHeartbeat func() // test hook, carried over from the Writer that took the lock
}

// lockStorage takes Claude's write lock for configDir the way Node's
// proper-lockfile does: the lock is a directory next to the file it protects
// (mkdir is atomic), named after the resolved path, kept alive by refreshing its
// mtime, and taken over once that mtime is older than the stale window.
func (w *Writer) lockStorage(configDir string) (*storageLock, error) {
	return w.lockDir(configDir, StorageWriteLockPath)
}

// lockDir is lockStorage for any of Claude's lock directories: lockPath names it from the resolved config directory.
func (w *Writer) lockDir(configDir string, lockPath func(string) string) (*storageLock, error) {
	real, err := filepath.EvalSymlinks(configDir)
	if err != nil {
		real = configDir
	}
	path := lockPath(real)
	timeout := w.LockTimeout
	if timeout <= 0 {
		timeout = defaultLockTimeout
	}
	deadline := time.Now().Add(timeout)
	var lock *storageLock
	for {
		err := os.Mkdir(path, 0o700)
		if err == nil {
			// Pin the identity of the directory we just created, before anything can
			// replace it. Lstat, not Stat, so a symlink put in its place is never
			// taken for ours. A failure here means we could not pin what we would
			// hold: refuse the lock instead of starting a heartbeat that could keep
			// a successor's directory fresh (a directory left behind goes stale and
			// is taken over by the usual rule).
			id, statErr := os.Lstat(path)
			if statErr != nil {
				return nil, statErr
			}
			lock = &storageLock{path: path, id: id, stop: make(chan struct{}), done: make(chan struct{}), beforeHeartbeat: w.beforeHeartbeat}
			break
		}
		if !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
		info, statErr := os.Stat(path)
		switch {
		case statErr != nil && errors.Is(statErr, fs.ErrNotExist):
			continue // released between our mkdir and our stat
		case statErr == nil && time.Since(info.ModTime()) > storageLockStale:
			// The holder died or stalled: remove its lock and try again. Only one
			// contender can win the following mkdir. Another contender may have
			// taken over the same stale lock and created a fresh one since the stat
			// above, so look again right before removing and only remove the very
			// directory (same file, same mtime) that was judged stale.
			if w.beforeStaleRemove != nil {
				w.beforeStaleRemove()
			}
			if again, againErr := os.Stat(path); againErr != nil || !os.SameFile(info, again) || !again.ModTime().Equal(info.ModTime()) {
				continue
			}
			if rmErr := os.Remove(path); rmErr == nil || errors.Is(rmErr, fs.ErrNotExist) {
				continue
			}
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("%w: %s", ErrLockBusy, path)
		}
		time.Sleep(time.Duration(10+rand.IntN(40)) * time.Millisecond)
	}
	// lock was pinned inside the loop together with the identity of the directory
	// it created; start its heartbeat only now that the identity is known.
	interval := w.HeartbeatInterval
	if interval <= 0 {
		interval = defaultHeartbeatInterval
	}
	go lock.heartbeat(interval)
	return lock, nil
}

// owns reports whether the lock directory is still the one this holder created:
// it must exist and be the same file. Any stat failure, ENOENT included, means
// it is not; Lstat, not Stat, so a symlink in its place is never ours either.
func (l *storageLock) owns() bool {
	current, err := os.Lstat(l.path)
	if err != nil {
		return false
	}
	return os.SameFile(l.id, current)
}

// check reports ErrLockLost when the lock is no longer exclusively ours — it was
// compromised earlier, or the directory on disk is gone or belongs to another
// holder — and marks it compromised, so release never touches the successor's
// directory.
func (l *storageLock) check() error {
	if l.compromised.Load() || !l.owns() {
		l.compromised.Store(true)
		return ErrLockLost
	}
	return nil
}

func (l *storageLock) heartbeat(interval time.Duration) {
	defer close(l.done)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-l.stop:
			return
		case now := <-ticker.C:
			// Refresh only a directory that is still ours: a stalled holder must
			// never keep the successor's lock fresh. The identity is checked again
			// after Chtimes too, for a takeover inside the stat→Chtimes window.
			if l.beforeHeartbeat != nil {
				l.beforeHeartbeat()
			}
			if !l.owns() {
				l.compromised.Store(true)
				return
			}
			if err := os.Chtimes(l.path, now, now); err != nil {
				l.compromised.Store(true)
				return
			}
			if !l.owns() {
				l.compromised.Store(true)
				return
			}
		}
	}
}

// release lets go of the lock and reports whether it was lost while it was held:
// the heartbeat failed, or the directory on disk was no longer ours. A lost lock
// is never removed — the directory belongs to whoever holds it now — and even a
// lock compromised earlier is still removed when the directory is verifiably ours
// (a transient heartbeat error does not make the directory someone else's).
func (l *storageLock) release() (lost bool) {
	close(l.stop)
	<-l.done
	current, err := os.Lstat(l.path)
	if err != nil || !os.SameFile(l.id, current) {
		l.compromised.Store(true)
		return true
	}
	if rmErr := os.Remove(l.path); rmErr != nil && errors.Is(rmErr, fs.ErrNotExist) {
		// Gone between our stat and our remove: not ours to judge, report it lost.
		l.compromised.Store(true)
		return true
	}
	return l.compromised.Load()
}
