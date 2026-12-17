package freespace

import "testing"

func TestAtOrAbove(t *testing.T) {
	t.Parallel()
	const usedPercent, freeBytes = 95, int64(3) << 30
	for _, tc := range []struct {
		name  string
		usage Usage
		want  bool
	}{
		{"below both levels", Usage{Volume: "/", FreeBytes: 100 << 30, TotalBytes: 1000 << 30}, false},
		{"free at the floor", Usage{Volume: "/", FreeBytes: freeBytes, TotalBytes: 1000 << 30}, true},
		{"free under the floor", Usage{Volume: "/", FreeBytes: 1 << 30, TotalBytes: 100 << 30}, true},
		{"used at the share", Usage{Volume: "/", FreeBytes: 50 << 30, TotalBytes: 1000 << 30}, true},
		{"no total, room to spare", Usage{Volume: "/", FreeBytes: 10 << 30}, false},
		{"no total, none free", Usage{Volume: "/", FreeBytes: 0}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := AtOrAbove(tc.usage, usedPercent, freeBytes); got != tc.want {
				t.Fatalf("AtOrAbove(%+v) = %t, want %t", tc.usage, got, tc.want)
			}
		})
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

func TestStatfsReadsTheVolumeOfATempDir(t *testing.T) {
	t.Parallel()
	usage, err := Statfs(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if usage.FreeBytes <= 0 || usage.TotalBytes <= 0 || usage.Volume == "" {
		t.Fatalf("usage = %+v", usage)
	}
	if usage.FreeBytes > usage.TotalBytes {
		t.Fatalf("free above total: %+v", usage)
	}
}
