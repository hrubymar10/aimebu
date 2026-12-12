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

// readWriterLockClaim reads the claim file's record. ok is false when there is
// no claim, or it is not a regular file, or it holds no record this build
// understands.
func readWriterLockClaim(claimPath string) (writerLockOwnerRecord, bool) {
	info, err := os.Lstat(claimPath)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 64<<10 {
		return writerLockOwnerRecord{}, false
	}
	data, err := os.ReadFile(claimPath)
	if err != nil {
		return writerLockOwnerRecord{}, false
	}
	return decodeWriterLockRecord(data)
}

// releaseWriterLockClaim takes this process's claim down and leaves a claim
// another process has put in its place alone: a claim judged abandoned may be
// another's by now.
func releaseWriterLockClaim(claimPath string, claim writerLockOwnerRecord) {
	holder, ok := readWriterLockClaim(claimPath)
	if !ok || holder.Host != claim.Host || holder.PID != claim.PID {
		return
	}
	_ = os.Remove(claimPath)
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
		holder, ok := readWriterLockClaim(claimPath)
		if !ok || writerLockBeatAge(holder) >= writerLockClaimStale {
			// A claim nobody is holding any more: its holder died in
			// the middle of a decision. Take it down and try again;
			// a live claim is always younger than this one.
			_ = os.Remove(claimPath)
			continue
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("the writer lock %s is being claimed by a process on %s (pid %d) for more than %s; retry once it has finished, or remove %s if that host is gone", lockPath, holder.Host, holder.PID, writerLockClaimWait, claimPath)
		}
		time.Sleep(writerLockClaimPoll)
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
