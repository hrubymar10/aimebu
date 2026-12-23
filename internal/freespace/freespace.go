// Package freespace reports how much room is left on a volume. The levels
// themselves are the fixed built-in defaults or a per-volume override
// (`machine_disk_threshold`, internal/store).
package freespace

import (
	"fmt"
	"math"
	"path/filepath"
	"strconv"
)

const (
	UnitPercentUsed = "percent_used"
	UnitGiBFree     = "gib_free"

	GiB            = int64(1) << 30
	MinPercentUsed = 1
	MaxPercentUsed = 99
	MaxGiBFree     = 1 << 20
)

// Threshold is one disk-space level: a used share at or above percent_used,
// or a free-byte floor at or below gib_free.
type Threshold struct {
	Unit  string  `json:"unit"`
	Value float64 `json:"value"`
}

// DefaultNoticeThreshold is the notice level a fresh install uses: 85% used.
func DefaultNoticeThreshold() Threshold {
	return Threshold{Unit: UnitPercentUsed, Value: 85}
}

// DefaultRefusalThreshold is the refusal level a fresh install uses: 3 GiB
// free.
func DefaultRefusalThreshold() Threshold {
	return Threshold{Unit: UnitGiBFree, Value: 3}
}

// Valid reports whether the unit is known and its value is in range:
// percent_used is a whole number from 1 to 99; gib_free is positive, finite
// and at most 1,048,576 GiB.
func (t Threshold) Valid() bool {
	switch t.Unit {
	case UnitPercentUsed:
		return !math.IsNaN(t.Value) && !math.IsInf(t.Value, 0) &&
			t.Value >= MinPercentUsed && t.Value <= MaxPercentUsed && t.Value == math.Trunc(t.Value)
	case UnitGiBFree:
		return !math.IsNaN(t.Value) && !math.IsInf(t.Value, 0) && t.Value > 0 && t.Value <= MaxGiBFree
	default:
		return false
	}
}

// AtOrAbove says whether a volume has reached the threshold: its used share
// at or above percent_used, or its free bytes at or below gib_free. A
// reading without a total still reaches a gib_free threshold on free bytes.
func (t Threshold) AtOrAbove(usage Usage) bool {
	switch t.Unit {
	case UnitPercentUsed:
		if usage.TotalBytes <= 0 || usage.FreeBytes < 0 {
			return false
		}
		return PercentUsed(usage) >= int(t.Value)
	case UnitGiBFree:
		return float64(usage.FreeBytes) <= t.Value*float64(GiB)
	default:
		return false
	}
}

// ValueString renders the value as stored in global_setting: a whole number
// for percent_used, otherwise the shortest decimal that round-trips.
func (t Threshold) ValueString() string {
	if t.Unit == UnitPercentUsed {
		return strconv.Itoa(int(t.Value))
	}
	return strconv.FormatFloat(t.Value, 'f', -1, 64)
}

// Describe names the threshold in a sentence: "85% used" or "3 GiB free".
func (t Threshold) Describe() string {
	switch t.Unit {
	case UnitPercentUsed:
		return t.ValueString() + "% used"
	case UnitGiBFree:
		return t.ValueString() + " GiB free"
	default:
		return t.ValueString() + " " + t.Unit
	}
}

// Usage is one reading of a volume: how many bytes are free to the user and
// how many the volume holds in total. TotalBytes is 0 when the total could
// not be read, which leaves the used share unknown.
type Usage struct {
	Volume     string
	Device     string
	Label      string
	FreeBytes  int64
	TotalBytes int64
}

// CanonicalPath resolves symlinks when the path exists and falls back to a
// cleaned path when it does not, so aliases of one directory name one volume.
func CanonicalPath(path string) string {
	if path == "" {
		return ""
	}
	clean := filepath.Clean(path)
	if resolved, err := filepath.EvalSymlinks(clean); err == nil && resolved != "" {
		return filepath.Clean(resolved)
	}
	return clean
}

// CanonicalVolume is the canonical key of a volume mount path.
func CanonicalVolume(volume string) string {
	return CanonicalPath(volume)
}

// VolumeLabel is the short display label of a volume: the last element of
// its mount path, with the system volume labelled "/".
func VolumeLabel(volume string) string {
	if volume == "" {
		return ""
	}
	clean := filepath.Clean(volume)
	if clean == string(filepath.Separator) || clean == systemDataVolume {
		return string(filepath.Separator)
	}
	base := filepath.Base(clean)
	if base == "." || base == string(filepath.Separator) || base == "" {
		return clean
	}
	return base
}

const systemDataVolume = "/System/Volumes/Data"

// DeviceID returns the decimal st_dev of the volume holding path, or empty
// when the platform cannot read it.
func DeviceID(path string) string {
	canonical := CanonicalPath(path)
	if canonical == "" {
		return ""
	}
	dev, ok := deviceOf(canonical)
	if !ok || dev == 0 {
		return ""
	}
	return strconv.FormatUint(dev, 10)
}

// Measure is the volume measurement seam behind the supervisor's disk
// watchdog and the server's disk-full admission paths. Production reads the
// real volume with Statfs. Test code enables RoomyTestVolume through
// UseRoomyTestVolume (internal/testenv does so in every test process and its
// helper processes), so no test depends on the machine's free disk space; a
// test that exercises a notice or a refusal sets its own reading.
var Measure = Statfs

// UseRoomyTestVolume makes Measure answer RoomyTestVolume for every path and
// returns a function that restores the previous reading. It is the Go seam
// test setup uses instead of an environment variable in production code.
func UseRoomyTestVolume() (restore func()) {
	previous := Measure
	Measure = func(string) (Usage, error) { return RoomyTestVolume(), nil }
	return func() { Measure = previous }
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
	canonical := CanonicalPath(path)
	volume := mountPoint(canonical)
	if stat.mount != "" {
		volume = CanonicalVolume(stat.mount)
	}
	return Usage{
		Volume:     volume,
		Device:     DeviceID(canonical),
		Label:      VolumeLabel(volume),
		FreeBytes:  stat.free,
		TotalBytes: stat.total,
	}, nil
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
	abs = CanonicalPath(abs)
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
