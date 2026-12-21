package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/goccy/go-json"
)

// The writer lock (server/.writer.lock, and the supervisor lock prune takes)
// is a flock, which cannot see across hosts: a second server on another host
// of a shared filesystem takes the flock of a lock the first host still holds
// and opens the same SQLite database, corrupting it. So the lock file also
// holds an owner record — the host, pid and boot id of the process that took
// it, with the time it was taken and a heartbeat — written under the flock and
// cleared when it is released. A lock whose record names another host is
// refused while that record's heartbeat is fresh, even where the flock itself
// cannot refuse. A record of this host is never a refusal once the flock is
// held: on one host the flock is the authority, and a live-looking pid in a
// record beside a free flock is a pid another process has come to reuse.
//
// The record is advisory on purpose: a holder that dies without releasing
// leaves a stale record, the flock — still the real lock on one host — decides
// as it always has, and a cross-host lockout lasts only until the heartbeat
// goes stale.
//
// Because the flock cannot order two hosts, one read, judgement and write of
// the record runs under a second, short-lived name beside the lock — the claim
// (writerLockClaimSuffix). It is published by a hard link, so it appears
// complete or not at all, and two hosts cannot both read an empty record before
// either writes one. The claim lives for the length of one decision, so a
// reader of the record also sees a complete one rather than a heartbeat's
// truncate-before-write interval.

const (
	// writerLockFreshLimit is how long another host's record is believed
	// alive: well past two heartbeats, short enough that a host that went
	// away without releasing does not hold the root for long.
	writerLockFreshLimit = 2 * time.Minute
	// writerLockClaimSuffix names the file beside the lock through which
	// one read, judgement and write of the record is made atomic.
	writerLockClaimSuffix = ".claim"
	// writerLockClaimPoll is how long a claimant waits between tries while
	// another process holds the claim.
	writerLockClaimPoll = 10 * time.Millisecond
	// writerLockClaimStale is when a claim belongs to a process that died
	// holding it: a live holder keeps one for the length of one record read
	// and write, so this is far past a live claim.
	writerLockClaimStale = 5 * time.Second
)

// Vars so a test can shorten the cadences; the durations a run uses are the
// defaults here.
var (
	// writerLockHeartbeat is how often a long holder (the server) rewrites
	// its record's heartbeat.
	writerLockHeartbeat = 30 * time.Second
	// writerLockClaimWait bounds how long one acquisition waits for another
	// process's claim.
	writerLockClaimWait = 10 * time.Second
)

// writerLockOwnerRecord is the owner record the lock file holds while a
// process holds the lock.
type writerLockOwnerRecord struct {
	Host  string `json:"host"`
	PID   int    `json:"pid"`
	Boot  string `json:"boot,omitempty"`
	Since string `json:"since"`
	Beat  string `json:"beat"`
}

var hostBootID = sync.OnceValue(func() string {
	if runtime.GOOS != "linux" {
		return ""
	}
	data, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
})

var writerLockHostname = sync.OnceValue(func() string {
	host, err := os.Hostname()
	if err != nil {
		return "unknown"
	}
	return host
})

// thisWriterLockOwner describes the calling process for its own record.
func thisWriterLockOwner() writerLockOwnerRecord {
	now := time.Now().UTC().Format(time.RFC3339)
	return writerLockOwnerRecord{Host: writerLockHostname(), PID: os.Getpid(), Boot: hostBootID(), Since: now, Beat: now}
}

// decodeWriterLockRecord reads a record from the lock file's bytes. ok is
// false when the file is empty or holds no record this build understands (pid
// is accepted as a JSON number or string, so a hand-written record reads too).
func decodeWriterLockRecord(data []byte) (record writerLockOwnerRecord, ok bool) {
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		return writerLockOwnerRecord{}, false
	}
	record.Host, _ = raw["host"].(string)
	switch pid := raw["pid"].(type) {
	case string:
		record.PID, _ = strconv.Atoi(pid)
	case float64:
		record.PID = int(pid)
	}
	record.Boot, _ = raw["boot"].(string)
	record.Since, _ = raw["since"].(string)
	record.Beat, _ = raw["beat"].(string)
	if record.Host == "" || record.PID <= 0 {
		return writerLockOwnerRecord{}, false
	}
	return record, true
}

// writeWriterLockRecord replaces the lock file's content with record. The
// caller holds the flock and, when the record is another host's to read, the
// claim, so no other holder writes at the same time.
func writeWriterLockRecord(file *os.File, record writerLockOwnerRecord) error {
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	if err := file.Truncate(0); err != nil {
		return err
	}
	if _, err := file.WriteAt(data, 0); err != nil {
		return err
	}
	return nil
}

// clearWriterLockRecord empties the lock file's record. Called before the
// flock is released, so the record never outlives its holder.
func clearWriterLockRecord(file *os.File) {
	_ = file.Truncate(0)
}

// readWriterLockRecord reads and decodes the record of an open, flock-held
// lock file, capping the read at 64 KiB: the file normally holds one small
// record, and anything longer is not one. ok is false when there is no record.
func readWriterLockRecord(file *os.File) (writerLockOwnerRecord, bool) {
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > 64<<10 {
		return writerLockOwnerRecord{}, false
	}
	data := make([]byte, info.Size())
	if _, err := file.ReadAt(data, 0); err != nil && !errors.Is(err, io.EOF) {
		return writerLockOwnerRecord{}, false
	}
	return decodeWriterLockRecord(data)
}

// writerLockBeatAge is how long ago the record's last heartbeat was. A record
// without a parsable time is treated as just seen: a refusal never rests on a
// value this build cannot date.
func writerLockBeatAge(record writerLockOwnerRecord) time.Duration {
	beat, err := time.Parse(time.RFC3339, record.Beat)
	if err != nil {
		beat, err = time.Parse(time.RFC3339, record.Since)
		if err != nil {
			return 0
		}
	}
	return time.Since(beat)
}

// writerLockRefusal says why the record must refuse this acquisition, or nil
// when the flock alone decides (the caller holds the flock by then).
func writerLockRefusal(record writerLockOwnerRecord, freshLimit time.Duration) error {
	if record.Host == writerLockHostname() {
		// The flock of this host just succeeded, so no live process of
		// this host holds the lock; the record is stale or its pid has
		// been reused. It is overwritten below.
		return nil
	}
	// Another host: the flock cannot tell us whether its holder lives, so
	// the heartbeat decides. A fresh record is refused.
	age := writerLockBeatAge(record)
	if age < freshLimit {
		return fmt.Errorf("the writer lock is held by a live process on another host (%s), whose last heartbeat was %s ago; stop the server there, or wait for the record to go stale if that host is gone", record.Host, age.Round(time.Second))
	}
	return nil
}

// readWriterLockClaimFile reads the claim file's record with its identity
// pinned: the claim is opened once and the record is read from the open file,
// and the open file itself is returned, so the caller's takedown can prove
// that the file it removes is the very one it read and judged. Content and
// identity come from one open descriptor — a file put in the claim's place
// after the read cannot confuse them, and a filesystem that hands a removed
// file's inode to the next file created at the same path (ext4 does) cannot
// make the takedown's comparison pass for a successor, because the descriptor
// keeps the read inode referenced until the caller closes it (see
// takeDownWriterLockClaim). The open refuses to follow a symlink, so a
// symlink in the claim's place is no claim. ok is false when the file holds
// no record this build understands (too big, not a regular file, undecodable);
// the open file is still returned then, so a takeover can take a corrupt
// claim down the way it takes a stale one down. file is nil only when the
// claim could not be opened at all, and the open error is returned with it
// (a symlink refused by O_NOFOLLOW, the claim gone, a permission refusal),
// so a caller that must report the claim can name why it could not be read;
// the caller closes every non-nil file.
func readWriterLockClaimFile(claimPath string) (writerLockOwnerRecord, *os.File, error, bool) {
	fd, err := syscall.Open(claimPath, syscall.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return writerLockOwnerRecord{}, nil, err, false
	}
	file := os.NewFile(uintptr(fd), claimPath)
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > 64<<10 {
		return writerLockOwnerRecord{}, file, nil, false
	}
	data := make([]byte, info.Size())
	if _, err := file.ReadAt(data, 0); err != nil && !errors.Is(err, io.EOF) {
		return writerLockOwnerRecord{}, file, nil, false
	}
	record, ok := decodeWriterLockRecord(data)
	return record, file, nil, ok
}

// writerLockClaimTakedownHook is a test hook: it runs in
// takeDownWriterLockClaim after the caller has judged the claim and before
// the claim is renamed aside — the window the takedown closes — so a test can
// put a successor's claim at the path deterministically. It is nil outside
// tests.
var writerLockClaimTakedownHook func()

// releaseWriterLockClaim takes this process's claim down and leaves a claim
// another process has put in its place alone: a claim judged abandoned may be
// another's by now. The takedown goes through takeDownWriterLockClaim, so a
// claim that replaced ours between our read and our takedown — same host, even
// a reused pid — is linked back, never removed: the identity the read pinned,
// not the path, decides what is taken down.
func releaseWriterLockClaim(claimPath string, claim writerLockOwnerRecord) {
	holder, file, _, ok := readWriterLockClaimFile(claimPath)
	if file == nil {
		return
	}
	defer file.Close()
	if !ok || holder.Host != claim.Host || holder.PID != claim.PID {
		return
	}
	_ = takeDownWriterLockClaim(claimPath, file)
}

// takeDownWriterLockClaim removes the claim the caller judged — its own on a
// release, a stale one on a takeover — without ever removing a successor's
// claim. The claim is renamed aside under a private name (the rename is the
// one atomic step on the path) and the moved file is compared against the
// still-open descriptor of the read that judged it: while that descriptor is
// open the kernel keeps the judged inode referenced, so a filesystem that
// hands a removed file's inode to the next file created at the same path
// (ext4 does) cannot make a successor's claim pass the comparison. The
// identity recorded at the read alone would not survive that reuse — the open
// descriptor is the proof, the same pattern as the storage lock's open
// directory descriptor (internal/credtarget).
//
// When the moved file is not the judged one, a contender put its own claim at
// the path between the judgement and the rename; the moved claim is linked
// back to the path and the aside name is removed on every path — also when
// the link-back fails with EEXIST, where a newer claimant already holds the
// path with a complete claim and the moved claim's record is redundant. The
// window between the rename and the link-back leaves the path briefly empty,
// and a third claimant can link its own claim there first; the two claimants'
// overlap is the same window the claim's short staleness already bounds. A
// rename that finds nothing at the path reports success: the claim is already
// gone, and nothing of ours was removed.
func takeDownWriterLockClaim(claimPath string, judged *os.File) error {
	if writerLockClaimTakedownHook != nil {
		writerLockClaimTakedownHook()
	}
	// The aside name is reserved by creating it, so two contenders never
	// rename onto the same private name, and the name cannot be mistaken for
	// a publication's temporary (its pattern differs from the
	// <claim>-tmp-* one os.CreateTemp makes for the publication).
	reservation, err := os.CreateTemp(filepath.Dir(claimPath), filepath.Base(claimPath)+".aside-*")
	if err != nil {
		return err
	}
	aside := reservation.Name()
	reservation.Close()
	renameErr := os.Rename(claimPath, aside)
	if renameErr != nil {
		_ = os.Remove(aside) // the empty reservation
		if errors.Is(renameErr, fs.ErrNotExist) {
			return nil
		}
		return renameErr
	}
	moved, movedErr := os.Lstat(aside)
	judgedInfo, judgedErr := judged.Stat()
	if movedErr == nil && judgedErr == nil && os.SameFile(judgedInfo, moved) {
		// The judged claim is the one the rename moved: take it down.
		if rmErr := os.Remove(aside); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) {
			return rmErr
		}
		return nil
	}
	// Whatever the rename moved aside is not the claim that was judged: a
	// contender replaced it between the judgement and the rename. Link the
	// moved claim back to the path, and remove the aside name either way —
	// with the link refused by a newer claimant's claim at the path, the
	// moved claim's record is redundant and its last name goes with the
	// aside.
	linkErr := os.Link(aside, claimPath)
	_ = os.Remove(aside)
	if linkErr != nil && !errors.Is(linkErr, fs.ErrExist) {
		return linkErr
	}
	if movedErr != nil {
		return movedErr
	}
	return judgedErr
}

// takeWriterLockClaim makes one read, judgement and write of the lock file's
// record atomic where the flock does not order two hosts, and returns the func
// that releases it. The claim is published by hard-linking a fully written
// temporary file to the claim path: the link fails when a claim is already
// there, and a reader never sees a half-written one. A filesystem that cannot
// hard-link keeps the behaviour before the claim existed — the flock and the
// record's heartbeat decide on their own.
func takeWriterLockClaim(lockPath string) (release func(), err error) {
	claimPath := lockPath + writerLockClaimSuffix
	claim := thisWriterLockOwner()
	data, err := json.Marshal(claim)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(writerLockClaimWait)
	for {
		temporary, err := os.CreateTemp(filepath.Dir(claimPath), filepath.Base(claimPath)+"-tmp-")
		if err != nil {
			return nil, err
		}
		temporaryPath := temporary.Name()
		_, writeErr := temporary.Write(data)
		closeErr := temporary.Close()
		if writeErr != nil {
			_ = os.Remove(temporaryPath)
			return nil, writeErr
		}
		if closeErr != nil {
			_ = os.Remove(temporaryPath)
			return nil, closeErr
		}
		// The link takes a second name for the finished record; the
		// temporary name goes at once and the claim keeps the content.
		linkErr := os.Link(temporaryPath, claimPath)
		_ = os.Remove(temporaryPath)
		if linkErr == nil {
			return func() { releaseWriterLockClaim(claimPath, claim) }, nil
		}
		if !errors.Is(linkErr, fs.ErrExist) {
			return func() {}, nil
		}
		holder, file, openErr, ok := readWriterLockClaimFile(claimPath)
		if file == nil {
			// The claim cannot be opened at all (a symlink refused by
			// O_NOFOLLOW, the claim gone, a permission refusal): nobody's
			// record was read, so the holder is unknown — never print the
			// zero record. The path may be free now, but nothing here says
			// the link will take — name the open error and try again until
			// the deadline.
			if time.Now().After(deadline) {
				return nil, fmt.Errorf("the writer lock %s is claimed, but its claim could not be read for more than %s (%v); remove %s if that claim is not a live holder's", lockPath, writerLockClaimWait, openErr, claimPath)
			}
			time.Sleep(writerLockClaimPoll)
			continue
		}
		if ok && writerLockBeatAge(holder) < writerLockClaimStale {
			// A live claim: wait for it, as before.
			file.Close()
			if time.Now().After(deadline) {
				return nil, fmt.Errorf("the writer lock %s is being claimed by a process on %s (pid %d) for more than %s; retry once it has finished, or remove %s if that host is gone", lockPath, holder.Host, holder.PID, writerLockClaimWait, claimPath)
			}
			time.Sleep(writerLockClaimPoll)
			continue
		}
		// A stale claim, or a file at the claim path that holds no readable
		// record: take it down through the identity the read pinned, and
		// retry the link. A live claim that replaced the stale one between
		// the read and the takedown is linked back by the takedown and
		// waited for on the next pass; a claim already gone frees the path
		// at once.
		takedownErr := takeDownWriterLockClaim(claimPath, file)
		file.Close()
		if takedownErr != nil {
			if time.Now().After(deadline) {
				return nil, fmt.Errorf("the stale claim of the writer lock %s could not be taken down for more than %s: %w; remove %s if that host is gone", lockPath, writerLockClaimWait, takedownErr, claimPath)
			}
			time.Sleep(writerLockClaimPoll)
		}
		continue
	}
}

// acquireWriterLock is the shared body of the lock takers: the caller has the
// file open and the flock held, and this either leaves this process's record
// in it or undoes the flock and refuses. A failed record write leaves the
// flock held and the file as it was: the flock stays the real lock, the record
// is the cross-host extra. takeClaim is false for a caller that only reads the
// record (a probe of another process's lock): it publishes no record, so it has
// none to claim.
func acquireWriterLock(file *os.File, freshLimit time.Duration, takeClaim bool) error {
	if takeClaim {
		release, err := takeWriterLockClaim(file.Name())
		if err != nil {
			_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
			_ = file.Close()
			return err
		}
		defer release()
	}
	if record, ok := readWriterLockRecord(file); ok {
		if err := writerLockRefusal(record, freshLimit); err != nil {
			_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
			_ = file.Close()
			return err
		}
	}
	_ = writeWriterLockRecord(file, thisWriterLockOwner())
	return nil
}

// beatWriterLockRecord refreshes a long holder's record under the claim and
// reports whether the lock is still this holder's: false when another host
// claimed it after judging this holder stale, whose record this one must not
// overwrite. The record's Since stays the time the lock was taken; only Beat
// moves.
func beatWriterLockRecord(file *os.File, record *writerLockOwnerRecord) bool {
	release, err := takeWriterLockClaim(file.Name())
	if err != nil {
		// Another process held the claim for too long: the next beat
		// tries again, and the record that is there still refuses a live
		// other host for writerLockFreshLimit.
		return true
	}
	defer release()
	if current, ok := readWriterLockRecord(file); ok && (current.Host != record.Host || current.PID != record.PID) {
		return false
	}
	record.Beat = time.Now().UTC().Format(time.RFC3339)
	_ = writeWriterLockRecord(file, *record)
	return true
}

// writerLockHeartbeatLoop rewrites this holder's record until stop is closed,
// for holders that keep the lock for as long as they run (the server).
func writerLockHeartbeatLoop(file *os.File, stop <-chan struct{}, record writerLockOwnerRecord) {
	ticker := time.NewTicker(writerLockHeartbeat)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			if !beatWriterLockRecord(file, &record) {
				return
			}
		}
	}
}

// startWriterLockHeartbeat starts the loop and returns the func that stops it.
// That func waits for the loop to exit, so no write of this holder's can land
// after it returns: the caller clears the record and releases the flock next,
// and a late beat would recreate an owner record its holder no longer has.
func startWriterLockHeartbeat(file *os.File) (stop func()) {
	record := thisWriterLockOwner()
	if release, err := takeWriterLockClaim(file.Name()); err == nil {
		if current, ok := readWriterLockRecord(file); ok && current.Host == record.Host && current.PID == record.PID {
			// The record this process wrote when it took the lock: keep
			// when that was, so the record keeps saying when.
			record.Since = current.Since
		}
		release()
	}
	done := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		writerLockHeartbeatLoop(file, done, record)
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			close(done)
			<-finished
		})
	}
}
