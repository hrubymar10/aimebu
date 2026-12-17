// Package freespace reports how much room is left on a volume. The levels
// themselves live in the global disk settings (internal/store).
package freespace

import (
	"fmt"
	"os"
	"path/filepath"
)

// Usage is one reading of a volume: how many bytes are free to the user and
// how many the volume holds in total. TotalBytes is 0 when the total could
// not be read, which leaves the used share unknown.
type Usage struct {
	Volume     string
	FreeBytes  int64
	TotalBytes int64
}

// Measure is the volume measurement seam behind the supervisor's disk
// watchdog and the server's disk-full admission paths. Production reads the
// real volume with Statfs. A test process, marked AIMEBU_TESTENV=1 by
// internal/testenv and inherited by every child a test starts, gets
// RoomyTestVolume by default, so no test depends on the machine's free disk
// space; a test that exercises a notice or a refusal sets its own reading.
var Measure = measure

func measure(path string) (Usage, error) {
	if os.Getenv("AIMEBU_TESTENV") == "1" {
		return RoomyTestVolume(), nil
	}
	return Statfs(path)
}

// RoomyTestVolume is the default test reading: half used with 500 GiB free,
// below both the notice and the refusal levels.
func RoomyTestVolume() Usage {
	return Usage{Volume: "/test-volume", FreeBytes: 500 << 30, TotalBytes: 1000 << 30}
}

// Statfs reads the volume holding path. It is the production measurement
// behind Measure.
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

// AtOrAbove says whether a volume has reached a level: at or above the
// used share, or at or below the free-byte floor. A reading without a total
// still reaches the level on the free bytes alone.
func AtOrAbove(usage Usage, usedPercent int, freeBytes int64) bool {
	if usage.FreeBytes <= freeBytes {
		return true
	}
	if usage.TotalBytes <= 0 {
		return false
	}
	return PercentUsed(usage) >= usedPercent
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
