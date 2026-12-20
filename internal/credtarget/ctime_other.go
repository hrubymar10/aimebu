//go:build !darwin && !linux

package credtarget

import "os"

// lockChangeTimeNS has no change time to read on platforms whose FileInfo
// carries no stat block with a ctime; ok is false, and a caller that cannot
// read it refuses to hold a lock rather than hold one it could not prove (see
// storageLock).
func lockChangeTimeNS(info os.FileInfo) (int64, bool) {
	return 0, false
}
