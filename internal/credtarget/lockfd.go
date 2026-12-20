package credtarget

import "os"

// openLockDir opens the lock directory itself, read-only. The open descriptor
// pins the directory's inode — it stays the inode's last reference even after
// the directory is removed — so a takeover's mkdir can never be handed the
// same inode back while the holder keeps the descriptor, and every later
// verification and refresh can name the pinned directory directly instead of
// resolving the path again (see storageLock). Its refresh is the
// platform-divergent part (see lockfd_*.go).
func openLockDir(path string) (*os.File, error) {
	return os.Open(path)
}
