//go:build darwin || linux

package store

import "syscall"

// filesystemFreeBytes reports the bytes available to the user on the
// filesystem holding path. Both supported platforms expose the unprivileged
// available-block count and block size through statfs.
func filesystemFreeBytes(path string) (uint64, bool) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil {
		return 0, false
	}
	return uint64(stat.Bavail) * uint64(stat.Bsize), true
}
