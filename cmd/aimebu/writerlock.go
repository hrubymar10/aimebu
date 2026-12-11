package main

import (
	"errors"
	"fmt"
	"io"
	"os"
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

const (
	// writerLockHeartbeat is how often a long holder (the server) rewrites
	// its record's heartbeat.
	writerLockHeartbeat = 30 * time.Second
	// writerLockFreshLimit is how long another host's record is believed
	// alive: well past two heartbeats, short enough that a host that went
	// away without releasing does not hold the root for long.
	writerLockFreshLimit = 2 * time.Minute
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

// writeWriterLockRecord replaces the lock file's content with this process's
// record. The caller holds the flock, so no other holder writes at the same
// time.
func writeWriterLockRecord(file *os.File) error {
	data, err := json.Marshal(thisWriterLockOwner())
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

// acquireWriterLock is the shared body of the lock takers: the caller has the
// file open and the flock held, and this either leaves this process's record
// in it or undoes the flock and refuses. A failed record write leaves the
// flock held and the file as it was: the flock stays the real lock, the record
// is the cross-host extra.
func acquireWriterLock(file *os.File, freshLimit time.Duration) error {
	if record, ok := readWriterLockRecord(file); ok {
		if err := writerLockRefusal(record, freshLimit); err != nil {
			_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
			_ = file.Close()
			return err
		}
	}
	_ = writeWriterLockRecord(file)
	return nil
}

// writerLockHeartbeatLoop rewrites this holder's record until stop is closed,
// for holders that keep the lock for as long as they run (the server).
func writerLockHeartbeatLoop(file *os.File, stop <-chan struct{}) {
	ticker := time.NewTicker(writerLockHeartbeat)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			_ = writeWriterLockRecord(file)
		}
	}
}

// startWriterLockHeartbeat starts the loop and returns the func that stops it.
func startWriterLockHeartbeat(file *os.File) (stop func()) {
	done := make(chan struct{})
	go writerLockHeartbeatLoop(file, done)
	var once sync.Once
	return func() { once.Do(func() { close(done) }) }
}
