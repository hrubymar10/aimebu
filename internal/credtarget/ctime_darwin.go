//go:build darwin

package credtarget

import (
	"os"
	"syscall"
	"time"
)

// lockChangeTimeNS reads the directory's change time (ctime) in nanoseconds
// since the epoch, the ownership proof's second half: see storageLock. ok is
// false on platforms whose FileInfo carries no stat block with a ctime; a
// caller that cannot read it refuses to hold a lock rather than hold one it
// could not prove. Darwin names the field Ctimespec; Linux's stat block
// carries the same timestamp as Ctim (see ctime_linux.go).
func lockChangeTimeNS(info os.FileInfo) (int64, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return time.Unix(st.Ctimespec.Sec, st.Ctimespec.Nsec).UnixNano(), true
}
