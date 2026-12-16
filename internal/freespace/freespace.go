// Package freespace reports how much room is left on the volume holding
// aimebu's data, and says when that room is too little to run a turn on.
// The refusal levels are constants here until a settings page owns them.
package freespace

import (
	"fmt"
	"path/filepath"
)

// RefusalUsedPercent and RefusalFreeBytes are the levels a Resume on a
// disk-full recovery is refused at: a volume at or above the used share, or
// at or below the free bytes, has no room for a turn's writes yet.
const (
	RefusalUsedPercent = 95
	RefusalFreeBytes   = int64(3) << 30
)

// Usage is one reading of a volume: how many bytes are free to the user and
// how many the volume holds in total. TotalBytes is 0 when the total could
// not be read, which leaves the used share unknown.
type Usage struct {
	Volume     string
	FreeBytes  int64
	TotalBytes int64
}

// Statfs reads the volume holding path. It is the default source behind the
// store's injectable free-space reading.
func Statfs(path string) (Usage, error) {
	stat, err := statfs(path)
	if err != nil {
		return Usage{}, err
	}
	return Usage{
		Volume:     mountPoint(path),
		FreeBytes:  stat.free,
		TotalBytes: stat.total,
	}, nil
}

// AboveRefusal says whether a volume is too full to run a turn on: at or
// above the used share, or at or below the free-byte floor. A reading
// without a total still refuses on the free bytes alone.
func AboveRefusal(usage Usage) bool {
	if usage.FreeBytes <= RefusalFreeBytes {
		return true
	}
	if usage.TotalBytes <= 0 {
		return false
	}
	return PercentUsed(usage) >= RefusalUsedPercent
}

// PercentUsed rounds the used share of a volume to a whole percent. A
// reading without a total reports no share.
func PercentUsed(usage Usage) int {
	if usage.TotalBytes <= 0 || usage.FreeBytes < 0 {
		return 0
	}
	used := usage.TotalBytes - usage.FreeBytes
	if used < 0 {
		return 0
	}
	return int(used * 100 / usage.TotalBytes)
}

// FormatBytes renders a byte count the way the doctor does, so the recovery
// card and the refusal message read the same figures.
func FormatBytes(n int64) string {
	if n < 0 {
		n = 0
	}
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for value := n / unit; value >= unit; value /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

// mountPoint names the volume a path sits on by walking up to the first
// parent whose device differs; the mount root of a path that cannot be
// resolved is the path's drive or its topmost named directory.
func mountPoint(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	volume := volumeRoot(abs)
	for dir := abs; ; dir = filepath.Dir(dir) {
		dev, ok := deviceOf(dir)
		if !ok {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		parentDev, parentOK := deviceOf(parent)
		if !parentOK || parentDev != dev {
			volume = dir
			break
		}
	}
	return volume
}

// volumeRoot is the top a walk can reach: the volume mark on Windows, the
// root directory elsewhere.
func volumeRoot(abs string) string {
	if volume := filepath.VolumeName(abs); volume != "" {
		return volume
	}
	return string(filepath.Separator)
}

// sameDevice reports whether two paths sit on one device, so a walk stops at
// the mount boundary. A path that cannot be resolved ends the walk.
func deviceOf(path string) (uint64, bool) {
	info, err := osStat(path)
	if err != nil {
		return 0, false
	}
	return info.device(), true
}
