package freespace

import (
	"os"
	"path/filepath"
	"testing"
)

func TestThresholdAtOrAbove(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		level Threshold
		usage Usage
		want  bool
	}{
		{"percent below", Threshold{Unit: UnitPercentUsed, Value: 95}, Usage{Volume: "/", FreeBytes: 100 << 30, TotalBytes: 1000 << 30}, false},
		{"percent at share", Threshold{Unit: UnitPercentUsed, Value: 95}, Usage{Volume: "/", FreeBytes: 50 << 30, TotalBytes: 1000 << 30}, true},
		{"percent no total", Threshold{Unit: UnitPercentUsed, Value: 95}, Usage{Volume: "/", FreeBytes: 0}, false},
		{"free below", Threshold{Unit: UnitGiBFree, Value: 3}, Usage{Volume: "/", FreeBytes: 4 << 30, TotalBytes: 1000 << 30}, false},
		{"free at floor", Threshold{Unit: UnitGiBFree, Value: 3}, Usage{Volume: "/", FreeBytes: 3 << 30, TotalBytes: 1000 << 30}, true},
		{"free under floor", Threshold{Unit: UnitGiBFree, Value: 3}, Usage{Volume: "/", FreeBytes: 1 << 30, TotalBytes: 100 << 30}, true},
		{"free no total", Threshold{Unit: UnitGiBFree, Value: 3}, Usage{Volume: "/", FreeBytes: 10 << 30}, false},
		{"free no total none", Threshold{Unit: UnitGiBFree, Value: 3}, Usage{Volume: "/", FreeBytes: 0}, true},
		{"fractional gib", Threshold{Unit: UnitGiBFree, Value: 2.5}, Usage{Volume: "/", FreeBytes: 2<<30 + 512<<20}, true},
		{"unknown unit", Threshold{Unit: "gb_free", Value: 1}, Usage{Volume: "/", FreeBytes: 0}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.level.AtOrAbove(tc.usage); got != tc.want {
				t.Fatalf("%+v.AtOrAbove(%+v) = %t, want %t", tc.level, tc.usage, got, tc.want)
			}
		})
	}
}

func TestThresholdValid(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		level Threshold
		want  bool
	}{
		{Threshold{Unit: UnitPercentUsed, Value: 1}, true},
		{Threshold{Unit: UnitPercentUsed, Value: 99}, true},
		{Threshold{Unit: UnitPercentUsed, Value: 0}, false},
		{Threshold{Unit: UnitPercentUsed, Value: 100}, false},
		{Threshold{Unit: UnitPercentUsed, Value: 85.5}, false},
		{Threshold{Unit: UnitGiBFree, Value: 0.5}, true},
		{Threshold{Unit: UnitGiBFree, Value: 1048576}, true},
		{Threshold{Unit: UnitGiBFree, Value: 0}, false},
		{Threshold{Unit: UnitGiBFree, Value: -1}, false},
		{Threshold{Unit: UnitGiBFree, Value: 1048577}, false},
		{Threshold{Unit: "gb_free", Value: 3}, false},
	} {
		if got := tc.level.Valid(); got != tc.want {
			t.Fatalf("%+v.Valid() = %t, want %t", tc.level, got, tc.want)
		}
	}
}

func TestThresholdFormatting(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		level    Threshold
		value    string
		describe string
	}{
		{Threshold{Unit: UnitPercentUsed, Value: 85}, "85", "85% used"},
		{Threshold{Unit: UnitGiBFree, Value: 3}, "3", "3 GiB free"},
		{Threshold{Unit: UnitGiBFree, Value: 2.5}, "2.5", "2.5 GiB free"},
	} {
		if got := tc.level.ValueString(); got != tc.value {
			t.Fatalf("%+v.ValueString() = %q, want %q", tc.level, got, tc.value)
		}
		if got := tc.level.Describe(); got != tc.describe {
			t.Fatalf("%+v.Describe() = %q, want %q", tc.level, got, tc.describe)
		}
	}
}

func TestPercentUsed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		usage Usage
		want  int
	}{
		{Usage{FreeBytes: 250, TotalBytes: 1000}, 75},
		{Usage{FreeBytes: 0, TotalBytes: 1000}, 100},
		{Usage{FreeBytes: 1000, TotalBytes: 1000}, 0},
		{Usage{FreeBytes: 10}, 0},
	} {
		if got := PercentUsed(tc.usage); got != tc.want {
			t.Fatalf("PercentUsed(%+v) = %d, want %d", tc.usage, got, tc.want)
		}
	}
}

func TestFormatBytes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		n    int64
		want string
	}{
		{0, "0 B"},
		{512, "512 B"},
		{int64(3) << 30, "3.0 GiB"},
		{int64(3)<<30 + 200<<20, "3.2 GiB"},
	} {
		if got := FormatBytes(tc.n); got != tc.want {
			t.Fatalf("FormatBytes(%d) = %q, want %q", tc.n, got, tc.want)
		}
	}
}

func TestMeasureDefaultsToRoomyTestVolumeInTests(t *testing.T) {
	t.Parallel()
	usage, err := Measure(t.TempDir())
	if err != nil || usage != RoomyTestVolume() {
		t.Fatalf("Measure in a test = %+v err=%v, want the roomy test volume %+v", usage, err, RoomyTestVolume())
	}
}

// productionMeasure is the package's default Measure captured before TestMain installs the roomy test seam, so this test reads the
// production default rather than the seam that hides a reintroduced environment check.
var productionMeasure = Measure

// sameVolume reports whether two readings describe the same volume with the
// same total size. FreeBytes is deliberately left out: two live reads can
// straddle a write on the volume, and the write moves the free byte count
// between the reads (the observed failure moved it by 4096 bytes on macOS),
// so the readings cannot be compared byte for byte.
func sameVolume(a, b Usage) bool {
	return a.Volume == b.Volume && a.Device == b.Device && a.Label == b.Label && a.TotalBytes == b.TotalBytes
}

func TestMeasureIsNotControlledByTheEnvironment(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("AIMEBU_TESTENV", "")
	unset, err := productionMeasure(dir)
	if err != nil {
		t.Fatalf("production Measure with AIMEBU_TESTENV unset: %v", err)
	}
	t.Setenv("AIMEBU_TESTENV", "1")
	set, err := productionMeasure(dir)
	if err != nil {
		t.Fatalf("production Measure with AIMEBU_TESTENV set: %v", err)
	}
	if !sameVolume(set, unset) {
		t.Fatalf("production Measure changed with AIMEBU_TESTENV: unset=%+v set=%+v", unset, set)
	}
	stat, err := Statfs(dir)
	if err != nil {
		t.Fatalf("Statfs(%s): %v", dir, err)
	}
	if !sameVolume(unset, stat) {
		t.Fatalf("production Measure = %+v, want the Statfs reading %+v", unset, stat)
	}
}

func TestUseRoomyTestVolumeRestoresThePreviousReading(t *testing.T) {
	previous := Measure
	defer func() { Measure = previous }()
	sentinel := Usage{Volume: "/sentinel", FreeBytes: 1, TotalBytes: 2}
	Measure = func(string) (Usage, error) { return sentinel, nil }
	restore := UseRoomyTestVolume()
	if got, err := Measure("/anywhere"); err != nil || got != RoomyTestVolume() {
		t.Fatalf("Measure under UseRoomyTestVolume = %+v err=%v, want %+v", got, err, RoomyTestVolume())
	}
	restore()
	if got, err := Measure("/anywhere"); err != nil || got != sentinel {
		t.Fatalf("Measure after restore = %+v err=%v, want the previous reading %+v", got, err, sentinel)
	}
}

func TestStatfsReadsTheVolumeOfATempDir(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	usage, err := Statfs(dir)
	if err != nil {
		t.Fatal(err)
	}
	if usage.FreeBytes <= 0 || usage.TotalBytes <= 0 || usage.Volume == "" || usage.Device == "" {
		t.Fatalf("usage = %+v", usage)
	}
	if usage.FreeBytes > usage.TotalBytes {
		t.Fatalf("free above total: %+v", usage)
	}
	link := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	aliased, err := Statfs(link)
	if err != nil {
		t.Fatal(err)
	}
	if aliased.Volume != usage.Volume || aliased.Device != usage.Device {
		t.Fatalf("symlink usage = %+v, want the same volume/device as %+v", aliased, usage)
	}
}

func TestVolumeLabelAndCanonicalPath(t *testing.T) {
	t.Parallel()
	if got := VolumeLabel("/"); got != "/" {
		t.Fatalf("VolumeLabel(/) = %q", got)
	}
	if got := VolumeLabel("/System/Volumes/Data"); got != "/" {
		t.Fatalf("VolumeLabel(system data) = %q", got)
	}
	if got := VolumeLabel("/Volumes/WD500/"); got != "WD500" {
		t.Fatalf("VolumeLabel(/Volumes/WD500/) = %q", got)
	}
	target, link := t.TempDir(), filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if got := CanonicalPath(link); got != CanonicalPath(target) {
		t.Fatalf("CanonicalPath(%q)=%q, want %q", link, got, CanonicalPath(target))
	}
}
