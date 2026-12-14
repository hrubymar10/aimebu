//go:build !darwin && !linux

package store

// filesystemFreeBytes cannot report free space on this platform; the caller
// skips the up-front check rather than refusing to migrate on a platform the
// project does not build for.
func filesystemFreeBytes(string) (uint64, bool) {
	return 0, false
}
