//go:build !darwin && !linux

package credtarget

import (
	"errors"
	"os"
	"time"
)

// refreshLockDir cannot refresh through a descriptor on a platform where the
// lock cannot be held in the first place: lockChangeTimeNS reports no change
// time there, so an acquisition refuses the lock instead of holding one it
// could not prove, and openLockDir is never reached by a lock-holder (see
// storageLock). The error is never reached as a lock-holder's refresh, it only
// has to compile.
func refreshLockDir(f *os.File, now time.Time) error {
	return errors.New("credtarget: refreshing a lock directory is not supported on this platform")
}
