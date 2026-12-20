//go:build linux

package credtarget

import (
	"os"
	"syscall"
	"time"
	"unsafe"
)

// refreshLockDir refreshes the pinned lock directory's mtime through its open
// descriptor, never through the path: the path is resolved by the kernel at
// syscall time, so a refresh through it could keep a successor's directory
// fresh (see heartbeat). Linux's utimensat with a NULL pathname operates on
// the file the descriptor names — what futimens does (the stdlib's Futimes
// goes through /proc/self/fd, a path resolution, and would not do). The
// refresh moves the change time too, which the caller records right after —
// the ownership proof's fresh half.
func refreshLockDir(f *os.File, now time.Time) error {
	ts := [2]syscall.Timespec{
		syscall.NsecToTimespec(now.UnixNano()),
		syscall.NsecToTimespec(now.UnixNano()),
	}
	_, _, errno := syscall.Syscall6(syscall.SYS_UTIMENSAT, f.Fd(), 0, uintptr(unsafe.Pointer(&ts[0])), 0, 0, 0)
	if errno != 0 {
		return errno
	}
	return nil
}
