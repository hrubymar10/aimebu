//go:build darwin

package credtarget

import (
	"os"
	"syscall"
	"time"
)

// refreshLockDir refreshes the pinned lock directory's mtime through its open
// descriptor, never through the path: the path is resolved by the kernel at
// syscall time, so a refresh through it could keep a successor's directory
// fresh (see heartbeat). Darwin's futimes is a syscall on the descriptor
// itself — no path is resolved. The refresh moves the change time too, which
// the caller records right after — the ownership proof's fresh half.
func refreshLockDir(f *os.File, now time.Time) error {
	tv := [2]syscall.Timeval{
		syscall.NsecToTimeval(now.UnixNano()),
		syscall.NsecToTimeval(now.UnixNano()),
	}
	return syscall.Futimes(int(f.Fd()), tv[:])
}
