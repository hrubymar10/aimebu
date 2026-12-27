package credtarget

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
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
	// afterOwnershipVerify is a test hook: it runs in the stale-takeover branch
	// and in release, right after the directory renamed aside has verified as
	// the one that was judged stale (or ours) and before it is removed — the
	// last moment at which a contender's takeover can still race the removal.
	afterOwnershipVerify func()
	// beforeAsideRename is a test hook: it runs in the stale-takeover branch
	// and in release, immediately before the directory at the lock path is
	// renamed aside — the last moment at which the judged directory can be
	// replaced by a contender's, which is what makes the moved directory fail
	// its re-judgement.
	beforeAsideRename func()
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
// token-only document, so a file that holds a refresh token always differs.
// A symlink at the target path is followed, never replaced: the write resolves
// the link's chain and publishes at the file it points to (creating it when it
// dangles), so a live credential that is itself a symlink stays a symlink and
// the harness's own view of the file keeps working. The mode repair of an
// equal-content target is a compare-and-swap step too, and lands on the
// resolved target as well.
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
			lost, relErr := lock.release()
			if err == nil {
				if relErr != nil {
					err = relErr
				} else if lost {
					err = ErrLockLost
				}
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
				// The mode fix is a compare-and-swap step too: the repaired
				// file must still be the one we read, and the fix lands on
				// the file a live symlink resolves to. A file that changed
				// under us falls through to the guarded publish, which
				// re-reads and republishes at the right mode.
				if fixErr := atomicfile.RepairMode(t.Path, snap, 0o600); errors.Is(fixErr, atomicfile.ErrChanged) {
					break
				} else if fixErr != nil {
					return fmt.Errorf("fix mode: %w", fixErr)
				}
				return nil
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
		publishErr := atomicfile.Publish(t.Path, snap, built, atomicfile.Options{Mode: 0o600, FollowSymlinks: true})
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

// storageLock is a held <configdir>/.storage-write.lock. id pins the identity
// of the directory the holder created and ctime the change time it was created
// with (both compared with what is on disk): once a contender has taken the
// stale lock over and created its own directory, the stalled holder must never
// refresh or remove the successor's lock. The change time is the ownership
// proof that survives a filesystem reusing the freed inode of a removed
// directory (ext4 hands it back to rmdir + mkdir of the same path, which would
// make a takeover's directory pass the dev+inode check): the takeover's
// directory was created later, so its ctime differs from the one recorded at
// acquisition, and nothing inside the lock directory marks it ours — Claude's
// proper-lockfile and the old binary clear a stale lock with a bare rmdir,
// which a file inside would block forever (ENOTEMPTY). The holder's own
// heartbeat refresh changes the ctime too, so the heartbeat records the fresh
// ctime right after its own refresh (see heartbeat).
//
// The identity and the change time are checked together with an open
// descriptor of the directory, pinned at acquisition (see openLockDir): the
// descriptor keeps the directory's inode alive as its last reference, so a
// takeover's mkdir can never be handed the same inode back while the lock is
// held — the inode-reuse trick cannot fool a holder that still names the old
// directory through the descriptor — and the refresh goes through the
// descriptor too, never through the path, so the holder cannot keep a
// successor's directory fresh. A directory whose identity and change time both
// pass (however that came about) is still refused while the descriptor names
// a directory the path no longer does: identity and change time are recorded
// beliefs, the descriptor is the proof. The mutex serializes every
// verification, refresh and record, so a concurrent check never observes the
// half of a heartbeat refresh where the change time has moved but the fresh
// one is not recorded yet (see heartbeat).
type storageLock struct {
	path                 string
	id                   os.FileInfo
	ctime                atomic.Int64 // nanoseconds; the change time recorded for id
	fd                   *os.File     // the pinned directory; the ownership proof names it, never the path alone
	mu                   sync.Mutex   // serializes owns/check/release against the heartbeat's refresh and record
	stop                 chan struct{}
	done                 chan struct{}
	compromised          atomic.Bool
	beforeHeartbeat      func() // test hook, carried over from the Writer that took the lock
	afterOwnershipVerify func() // test hook, runs after a directory renamed aside has verified, before its removal
	beforeAsideRename    func() // test hook, runs immediately before a directory is renamed aside, in the stale takeover and in release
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
			// Leftovers of a holder that crashed between renaming its directory
			// aside and removing it (see renameAside) sit under private aside
			// names next to the lock and block nobody: the next acquisition of
			// this lock collects the ones old enough that no in-flight removal
			// can still own them.
			cleanAsides(path)
			// Pin the directory with an open descriptor before anything can
			// replace it: while the descriptor is open, the directory's inode
			// stays referenced, so a successor's mkdir after a takeover is
			// never handed the same inode back, and the holder's every later
			// verification and refresh names the pinned directory instead of
			// resolving the path again (see storageLock, ownsVerified,
			// heartbeat).
			fd, fdErr := openLockDir(path)
			if fdErr != nil {
				return nil, fdErr
			}
			// Pin the identity of the directory we just created, before anything can
			// replace it. Lstat, not Stat, so a symlink put in its place is never
			// taken for ours. A failure here means we could not pin what we would
			// hold: refuse the lock instead of starting a heartbeat that could keep
			// a successor's directory fresh (a directory left behind goes stale and
			// is taken over by the usual rule).
			id, statErr := os.Lstat(path)
			if statErr != nil {
				fd.Close()
				return nil, statErr
			}
			// The descriptor must name the very directory the path does: a
			// contender that replaced the directory between the mkdir and the
			// pin has won this round, and neither its directory nor ours is
			// ours to hold.
			pinned, pinErr := fd.Stat()
			if pinErr != nil {
				fd.Close()
				return nil, pinErr
			}
			if !os.SameFile(pinned, id) {
				fd.Close()
				return nil, fmt.Errorf("credtarget: the lock directory was replaced between its creation and its pinning: %s", path)
			}
			// Pin the ownership too: the directory's change time (ctime), read
			// in the same breath as the identity, is the proof that survives a
			// filesystem reusing the freed inode of a removed directory (see
			// storageLock). A failure here means we could not pin what we would
			// hold: refuse the lock instead of starting a heartbeat that could keep
			// a successor's directory fresh (a directory left behind goes stale and
			// is taken over by the usual rule).
			ctime, ctimeOK := lockChangeTimeNS(pinned)
			if !ctimeOK {
				fd.Close()
				return nil, fmt.Errorf("credtarget: the lock directory's change time cannot be read on this platform: %s", path)
			}
			lock = &storageLock{path: path, id: id, fd: fd, stop: make(chan struct{}), done: make(chan struct{}), beforeHeartbeat: w.beforeHeartbeat, afterOwnershipVerify: w.afterOwnershipVerify, beforeAsideRename: w.beforeAsideRename}
			lock.ctime.Store(ctime)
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
			// above, so the removal is made safe by renaming the directory aside
			// under a private name and re-judging the moved directory there: the
			// rename moves whichever directory really sits at the path, and the
			// moved directory must still be the very one that was judged stale —
			// same file, same mtime, and the same change time the judgment
			// recorded. The judged directory is pinned with its own descriptor
			// before the rename: while the descriptor is open the kernel keeps
			// the directory's inode referenced, so a replacement between the
			// judgement and the rename cannot be handed the same inode back, and
			// the identity of what was judged is sound by construction — the
			// judgement runs through the descriptor's stat with a cross-check
			// that the path still names the directory the descriptor holds, and
			// the moved directory is re-judged against that same stat (the
			// rename itself changes a directory's change time, so the moved
			// directory is re-judged by identity and mtime, both of which a
			// rename preserves; the change time is judged before the rename).
			// A takeover's fresh directory, created in the window between
			// the judgment and the rename, fails the comparison — its mtime is the
			// creation's, not the judged staleness's, even where the filesystem
			// handed back the same inode — and stays aside, never removed; only
			// the directory that was judged stale is ever removed. Its holder
			// detects the loss at its next check (its descriptor no longer names
			// the directory at the path) and aborts before it writes.
			// An in-place refresh by a foreign holder — a Chtimes that keeps the
			// old mtime — fails the change-time comparison earlier, before the
			// rename. A legacy directory — Claude's proper-lockfile or an older
			// aimebu — is judged and removed by the same rule; it carries nothing
			// of ours to check beyond the metadata.
			//
			// Every dead end here falls through to the deadline check below
			// instead of looping back on its own: a lock that keeps reading as
			// stale — a foreign holder refreshing it in place, a removal that
			// keeps failing — must time out with ErrLockBusy, never spin.
			removed := false
			judgedCT, judgedCTOk := lockChangeTimeNS(info)
			if judgedCTOk {
				if w.beforeStaleRemove != nil {
					w.beforeStaleRemove()
				}
				// The judged directory is pinned with its own descriptor: while
				// it is open, the kernel keeps the directory's inode referenced,
				// so a contender's replacement between the judgement and the
				// rename cannot be handed the same inode back, and the identity
				// of what was judged is sound by construction, not by a
				// mtime-vs-creation argument. The judgement runs through the
				// descriptor's stat (same file as the judged info, same mtime,
				// same change time) with a cross-check that the path still names
				// the directory the descriptor holds; the rename then moves the
				// path, the moved directory is re-judged against the very stat
				// the descriptor gave, and the descriptor is closed only after
				// the decision.
				judgedFD, fdErr := openLockDir(path)
				if fdErr == nil {
					pinned, pinErr := judgedFD.Stat()
					if pinErr == nil && os.SameFile(info, pinned) && pinned.ModTime().Equal(info.ModTime()) {
						if pinnedCT, pinnedCTOk := lockChangeTimeNS(pinned); pinnedCTOk && pinnedCT == judgedCT {
							again, againErr := os.Stat(path)
							if againErr == nil && os.SameFile(pinned, again) && again.ModTime().Equal(info.ModTime()) {
								if w.beforeAsideRename != nil {
									w.beforeAsideRename()
								}
								aside, asideErr := renameAside(path)
								if asideErr == nil {
									moved, movedErr := os.Lstat(aside)
									if movedErr == nil && os.SameFile(pinned, moved) && moved.ModTime().Equal(pinned.ModTime()) {
										if w.afterOwnershipVerify != nil {
											w.afterOwnershipVerify()
										}
										if rmErr := os.Remove(aside); rmErr == nil || errors.Is(rmErr, fs.ErrNotExist) {
											removed = true
										}
									} else {
										// Whatever the rename moved aside is not
										// the directory that was judged stale
										// through the descriptor: between the
										// cross-check and the rename a contender
										// replaced the directory, and the moved
										// one is theirs — it stays aside, where
										// it is invisible to every consumer of
										// the lock, and it is never moved back: a
										// plain rename would replace an *empty*
										// directory a contender has created at
										// the path, and no call the standard
										// library offers on every supported
										// platform moves a directory without
										// that possibility. The contender whose
										// directory was moved aside detects the
										// loss at its next check (its descriptor
										// no longer names the directory at the
										// path) and aborts before it writes — a
										// safe failure, not corruption — while
										// the rename here changed its directory's
										// change time, so it reads its lock as
										// lost by the change-time proof as well.
										// The aside is collected by the next
										// acquisition of this lock once it ages
										// past the stale window (cleanAsides),
										// and the loop above then judges
										// whatever really sits at the path.
									}
								}
							}
						}
					}
					judgedFD.Close()
				}
			}
			if removed {
				continue // the lock is gone: retry the mkdir at once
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

// renameAside moves whatever sits at path to a private directory name next to
// it, so that its removal can be judged on the moved directory itself: the
// rename is what makes the check and the remove one atomic step (see lockDir
// and release). The name is random, so contenders racing on the same lock never
// pick the same aside. The rename changes the moved directory's change time and
// preserves its mtime, so a caller that judges the moved directory judges it by
// identity and mtime, never by the change time it recorded before the rename.
func renameAside(path string) (string, error) {
	for attempt := 0; attempt < 5; attempt++ {
		aside := fmt.Sprintf("%s.aside-%016x", path, rand.Uint64())
		err := os.Rename(path, aside)
		if err == nil {
			return aside, nil
		}
		// The private name was taken meanwhile (a directory or a file sits
		// there): pick another. Anything else — a vanished source included — is
		// the caller's to judge.
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		return "", err
	}
	return "", fmt.Errorf("credtarget: no free aside name found for %s", path)
}

// cleanAsides removes the aside directories of this lock path that a holder
// left behind by dying between its rename aside and its removal, or that a
// stale takeover or a release moved aside and did not remove because the
// moved directory failed its re-judgement (a contender's directory, which the
// contender then reads as lost): everything named
// like the lock path with an .aside- suffix and older than the stale window,
// which no in-flight verification or removal can still own — those finish in
// a breath. The removal is a remove-tree: a lock directory carries nothing of
// ours (nothing is ever written inside one), the aside name is private
// (a random suffix no bystander picks), so an aside that is not empty has
// something inside it that does not belong — a legacy tool's stray file, or a
// contender's directory someone wrote into against the protocol — and it is
// removed with its content instead of blocking every later collection with
// ENOTEMPTY forever. Best effort: an entry that vanishes first, a read error —
// all are left for the next pass.
func cleanAsides(path string) {
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		return
	}
	prefix := filepath.Base(path) + ".aside-"
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), prefix) {
			continue
		}
		info, infoErr := entry.Info()
		if infoErr != nil || time.Since(info.ModTime()) <= storageLockStale {
			continue
		}
		_ = os.RemoveAll(filepath.Join(filepath.Dir(path), entry.Name()))
	}
}

// ownsVerified reports whether the lock directory is still the one this holder
// created, and returns the FileInfo of the directory at the path that this very
// check verified — release compares the directory it renamed aside against this
// same verified directory, never against a stat taken after the check: a stat
// taken later can name a successor (whose identity a filesystem reusing the
// removed directory's inode makes pass, see storageLock), and the check's
// verified directory is the latest truth the holder owns.
//
// The check runs through the descriptor pinned at acquisition: the descriptor
// must still name the recorded identity with the recorded change time, and the
// path must still name the very directory the descriptor holds — a descriptor
// of a directory that a takeover removed (renamed aside and deleted) under us
// must never pass as holding the path, whatever its recorded identity and
// change time say. Both checks read metadata only; nothing is ever created
// inside the lock directory. It takes no lock of its own: every caller holds
// l.mu across the check and whatever follows from it (see storageLock).
func (l *storageLock) ownsVerified() (os.FileInfo, bool) {
	if l.fd == nil {
		return nil, false
	}
	pinned, err := l.fd.Stat()
	if err != nil {
		return nil, false
	}
	if !os.SameFile(l.id, pinned) {
		return nil, false
	}
	recorded := l.ctime.Load()
	if recorded == 0 {
		return nil, false
	}
	pinnedCT, ok := lockChangeTimeNS(pinned)
	if !ok || pinnedCT != recorded {
		return nil, false
	}
	current, err := os.Lstat(l.path)
	if err != nil || !os.SameFile(pinned, current) {
		return nil, false
	}
	return current, true
}

// owns reports whether the lock directory is still the one this holder created:
// it must exist, be the same file, and carry the change time this holder
// recorded at acquisition (and after every own heartbeat refresh), all checked
// through the descriptor pinned at acquisition and against the path (see
// ownsVerified). Any stat failure, ENOENT included, means it is not; Lstat, not
// Stat, so a symlink in its place is never ours either. The change time is what
// a filesystem that reuses a removed directory's inode (ext4 hands it back to
// rmdir + mkdir of the same path) cannot fool: the takeover's directory passes
// the identity check, but it was created later, so its change time differs from
// the one recorded at acquisition — and a change time cannot be set back.
func (l *storageLock) owns() bool {
	_, ok := l.ownsVerified()
	return ok
}

// check reports ErrLockLost when the lock is no longer exclusively ours — it was
// compromised earlier, or the directory on disk is gone or belongs to another
// holder — and marks it compromised, so release never touches the successor's
// directory. The check and its verdict are serialized against the heartbeat's
// refresh and record under the lock's mutex, so a check running beside a
// heartbeat tick never observes the half of a refresh where the directory's
// change time has moved and the fresh one is not recorded yet — it would report
// a lock that is still ours as lost (see heartbeat).
func (l *storageLock) check() error {
	l.mu.Lock()
	lost := l.compromised.Load() || !l.owns()
	l.mu.Unlock()
	if lost {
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
			// never keep the successor's lock fresh. The verify, the refresh and
			// the record run together under the lock's mutex, so a concurrent
			// check or release never observes the half of a refresh where the
			// directory's change time has moved and the fresh one is not
			// recorded yet — it would report a lock that is still ours as lost.
			// The refresh goes through the pinned descriptor, never through the
			// path: the path is resolved by the kernel at syscall time, so a
			// refresh through it could keep a successor's directory fresh (a
			// takeover that landed inside the old check-then-Chtimes window and
			// reused the removed directory's inode would pass the identity
			// re-check and be adopted, refreshed and finally removed by this
			// holder's release), while a refresh of the pinned directory can
			// only ever touch the directory we hold — a takeover that landed
			// before the verify is refused by it, and one that lands inside
			// the refresh touches a directory the descriptor no longer names
			// at the path, which the next verify reports as lost. The refresh
			// changes the change time, so the fresh change time is read back
			// from the same pinned directory and recorded right after it.
			// The hook runs before the mutex is taken: it is the caller's hook
			// and may take the mutex itself (a test hook that re-checks the
			// lock from another goroutine's eyes), and a hook called under the
			// mutex would deadlock against it.
			if l.beforeHeartbeat != nil {
				l.beforeHeartbeat()
			}
			l.mu.Lock()
			if _, ok := l.ownsVerified(); !ok {
				l.mu.Unlock()
				l.compromised.Store(true)
				return
			}
			if err := refreshLockDir(l.fd, now); err != nil {
				l.mu.Unlock()
				l.compromised.Store(true)
				return
			}
			refreshed, err := l.fd.Stat()
			if err != nil || !os.SameFile(l.id, refreshed) {
				l.mu.Unlock()
				l.compromised.Store(true)
				return
			}
			refreshedCT, ok := lockChangeTimeNS(refreshed)
			if !ok {
				l.mu.Unlock()
				l.compromised.Store(true)
				return
			}
			l.ctime.Store(refreshedCT)
			l.mu.Unlock()
		}
	}
}

// release lets go of the lock and reports whether it was lost while it was held
// — the heartbeat failed, or the directory on disk was no longer ours — and any
// error of the removal itself other than the directory already being gone. A
// lost lock is never removed — the directory belongs to whoever holds it now —
// and even a lock compromised earlier is still removed when the directory is
// verifiably ours (a transient heartbeat error does not make the directory
// someone else's).
//
// The removal is made safe the same way the stale takeover is: the directory is
// renamed aside under a private name and re-judged there — same file, same
// mtime as when the ownership check verified it — before it is removed, so a
// takeover landing between the ownership check and a plain remove can never
// make the release delete the successor's fresh directory. A directory that
// fails the judgement stays aside under its private name — it is never moved
// back: a plain rename would replace an *empty* directory a contender has
// already created at the path (POSIX allows renaming a directory onto an empty
// directory), and no call the standard library offers on every supported
// platform moves a directory without that possibility — and the contender
// whose directory was moved aside detects the loss at its next check and
// aborts before it writes. The ownership check is
// the last word on what is ours: the
// directory it verified is the one the moved directory is judged against, never
// a stat taken after the check (see ownsVerified), and the descriptor pinned at
// acquisition closes only after the removal is decided.
func (l *storageLock) release() (lost bool, err error) {
	close(l.stop)
	<-l.done
	// The heartbeat has joined (it never holds the mutex past its tick), so the
	// mutex now makes the verify, the re-judgement and the removal one step to
	// every concurrent check.
	l.mu.Lock()
	defer l.mu.Unlock()
	defer func() {
		if l.fd != nil {
			l.fd.Close()
			l.fd = nil
		}
	}()
	verified, ok := l.ownsVerified()
	if !ok {
		l.compromised.Store(true)
		return true, nil
	}
	if l.beforeAsideRename != nil {
		l.beforeAsideRename()
	}
	aside, asideErr := renameAside(l.path)
	if asideErr != nil {
		if errors.Is(asideErr, fs.ErrNotExist) {
			// Gone between our check and our rename: not ours to remove, and
			// nothing of ours was.
			l.compromised.Store(true)
			return true, nil
		}
		l.compromised.Store(true)
		return true, asideErr
	}
	moved, movedErr := os.Lstat(aside)
	if movedErr != nil || !os.SameFile(verified, moved) || !moved.ModTime().Equal(verified.ModTime()) {
		// Whatever the rename moved aside is not the directory we held: between
		// the ownership check and the rename a contender replaced the directory,
		// and the moved one is theirs. It stays aside — it is never moved back:
		// a plain rename would replace an *empty* directory a contender has
		// created at the path (POSIX allows renaming a directory onto an empty
		// directory), and no call the standard library offers on every
		// supported platform moves a directory without that possibility — and
		// we report the lock lost. The contender whose
		// directory was moved aside detects the loss at its next check (its
		// descriptor no longer names the directory at the path) and aborts
		// before it writes — a safe failure, not corruption — while the rename
		// here changed its directory's change time, so it reads its lock as
		// lost by the change-time proof as well. The aside is collected by the
		// next acquisition of this lock once it ages past the stale window
		// (cleanAsides).
		l.compromised.Store(true)
		return true, nil
	}
	if l.afterOwnershipVerify != nil {
		l.afterOwnershipVerify()
	}
	if rmErr := os.Remove(aside); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) {
		// The directory could not be removed: it sits aside under a private
		// name, empty, and the next pass takes it over by the usual staleness
		// rule once its mtime ages out. Report it.
		l.compromised.Store(true)
		return true, rmErr
	}
	return l.compromised.Load(), nil
}
