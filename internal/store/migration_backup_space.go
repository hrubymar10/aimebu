package store

import "github.com/hrubymar10/aimebu/v2/internal/freespace"

// diskFreeBytes reports the bytes available to the user on the filesystem that
// holds path, or ok=false where the volume cannot be read. It is a variable so
// tests pin the answer instead of filling a disk; the production default
// measures through freespace.Measure.
var diskFreeBytes = func(path string) (uint64, bool) {
	usage, err := freespace.Measure(path)
	if err != nil || usage.FreeBytes < 0 {
		return 0, false
	}
	return uint64(usage.FreeBytes), true
}
