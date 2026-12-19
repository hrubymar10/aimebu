package supervisor

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/freespace"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
)

type diskWatchProbe struct {
	mu       sync.Mutex
	free     int64
	total    int64
	reads    int
	measures int
}

func (p *diskWatchProbe) client(now *time.Time) *Client {
	c := &Client{DiskNow: func() time.Time { return *now }}
	c.DiskFree = func(path string) (freespace.Usage, error) {
		return freespace.Usage{Volume: "/vol", FreeBytes: p.free, TotalBytes: p.total}, nil
	}
	c.DiskReadDir = func(dir string) ([]os.DirEntry, error) {
		p.mu.Lock()
		p.reads++
		p.mu.Unlock()
		return os.ReadDir(dir)
	}
	c.DiskWorktreeMeasure = func(ctx context.Context, root, name string) (int64, error) {
		p.mu.Lock()
		p.measures++
		p.mu.Unlock()
		return int64(len(name)) << 30, nil
	}
	return c
}

func TestDiskWatchWorktreesOnlyMeasuredOnRisingEdgeAndHourly(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"room-a", "room-bb"} {
		if err := os.MkdirAll(filepath.Join(root, ".aimebu", "worktrees", name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	probe := &diskWatchProbe{free: 50 << 30, total: 100 << 30}
	c := probe.client(&now)
	c.applyDiskWatchConfig(protocol.DiskWatchSettings{Roots: []string{root}, Notice: freespace.DefaultNoticeThreshold()})
	// Below the notice level: no directory walk and no worktree measurement.
	frame := c.diskWatchFrame(context.Background())
	if frame.Type != protocol.DiskWatch || len(frame.Volumes) != 1 || len(frame.Volumes[0].Worktrees) != 0 {
		t.Fatalf("below notice frame = %+v", frame)
	}
	if probe.reads != 0 || probe.measures != 0 {
		t.Fatalf("below notice walked worktrees: reads=%d measures=%d", probe.reads, probe.measures)
	}
	// Rising edge: measured once.
	probe.free = 5 << 30
	frame = c.diskWatchFrame(context.Background())
	if len(frame.Volumes) != 1 || len(frame.Volumes[0].Worktrees) != 2 || frame.Volumes[0].Worktrees[0].Name != "room-bb" {
		t.Fatalf("rising edge frame = %+v", frame)
	}
	if probe.reads != 1 || probe.measures != 2 {
		t.Fatalf("rising edge walks: reads=%d measures=%d", probe.reads, probe.measures)
	}
	// Still above, same reading: report carries no worktrees and walks nothing.
	frame = c.diskWatchFrame(context.Background())
	if len(frame.Volumes[0].Worktrees) != 0 {
		t.Fatalf("steady above frame re-measured worktrees: %+v", frame.Volumes[0].Worktrees)
	}
	if probe.reads != 1 || probe.measures != 2 {
		t.Fatalf("steady above walked worktrees: reads=%d measures=%d", probe.reads, probe.measures)
	}
	// Still above an hour later: measured again at most hourly.
	now = now.Add(time.Hour)
	frame = c.diskWatchFrame(context.Background())
	if len(frame.Volumes[0].Worktrees) != 2 || probe.reads != 2 {
		t.Fatalf("hourly frame=%+v reads=%d", frame.Volumes[0].Worktrees, probe.reads)
	}
	// Drop below re-arms the edge; rising again measures immediately.
	probe.free = 50 << 30
	_ = c.diskWatchFrame(context.Background())
	probe.free = 5 << 30
	frame = c.diskWatchFrame(context.Background())
	if len(frame.Volumes[0].Worktrees) != 2 || probe.reads != 3 {
		t.Fatalf("re-armed edge frame=%+v reads=%d", frame.Volumes[0].Worktrees, probe.reads)
	}
}

func TestDiskWatchPerVolumeNoticeRisingEdge(t *testing.T) {
	rootA, rootB := t.TempDir(), t.TempDir()
	for _, root := range []string{rootA, rootB} {
		if err := os.MkdirAll(filepath.Join(root, ".aimebu", "worktrees", "room-a"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	probe := &diskWatchProbe{free: 50 << 30, total: 100 << 30}
	c := probe.client(&now)
	c.DiskFree = func(path string) (freespace.Usage, error) {
		switch freespace.CanonicalPath(path) {
		case freespace.CanonicalPath(rootA):
			return freespace.Usage{Volume: "/Volumes/A", Device: "1", FreeBytes: probe.free, TotalBytes: probe.total}, nil
		default:
			return freespace.Usage{Volume: "/Volumes/B", Device: "2", FreeBytes: probe.free, TotalBytes: probe.total}, nil
		}
	}
	c.applyDiskWatchConfig(protocol.DiskWatchSettings{
		Roots: []string{rootA, rootB}, Notice: freespace.DefaultNoticeThreshold(),
		Volumes: []protocol.DiskWatchNotice{{Volume: "/Volumes/A", Notice: freespace.Threshold{Unit: freespace.UnitPercentUsed, Value: 40}}},
	})
	// 50% used: above volume A's 40% override, below global 85% for volume B.
	frame := c.diskWatchFrame(context.Background())
	if len(frame.Volumes) != 2 {
		t.Fatalf("per-volume frame volumes = %+v", frame.Volumes)
	}
	byVolume := map[string]protocol.DiskWatchVolume{}
	for _, volume := range frame.Volumes {
		byVolume[volume.Volume] = volume
	}
	if len(byVolume["/Volumes/A"].Worktrees) != 1 || len(byVolume["/Volumes/B"].Worktrees) != 0 {
		t.Fatalf("per-volume rising edge = A %+v, B %+v", byVolume["/Volumes/A"].Worktrees, byVolume["/Volumes/B"].Worktrees)
	}
	if probe.reads != 1 {
		t.Fatalf("per-volume rising edge reads=%d, want only volume A walked once", probe.reads)
	}
	frame = c.diskWatchFrame(context.Background())
	if len(frame.Volumes[0].Worktrees)+len(frame.Volumes[1].Worktrees) != 0 || probe.reads != 1 {
		t.Fatalf("steady per-volume frame re-walked: volumes=%+v reads=%d", frame.Volumes, probe.reads)
	}
	probe.free = 80 << 30
	_ = c.diskWatchFrame(context.Background())
	probe.free = 50 << 30
	frame = c.diskWatchFrame(context.Background())
	for _, volume := range frame.Volumes {
		if volume.Volume == "/Volumes/A" && len(volume.Worktrees) != 1 {
			t.Fatalf("re-armed per-volume edge = %+v", volume.Worktrees)
		}
	}
	if probe.reads != 2 {
		t.Fatalf("re-armed per-volume edge reads=%d, want 2", probe.reads)
	}
}

func TestDiskWatchDefaultsToRoomyTestVolume(t *testing.T) {
	root := t.TempDir()
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	c := &Client{DiskNow: func() time.Time { return now }}
	c.applyDiskWatchConfig(protocol.DiskWatchSettings{Roots: []string{root}, Notice: freespace.DefaultNoticeThreshold()})
	frame := c.diskWatchFrame(context.Background())
	roomy := freespace.RoomyTestVolume()
	if len(frame.Volumes) != 1 || frame.Volumes[0].FreeBytes != roomy.FreeBytes || frame.Volumes[0].TotalBytes != roomy.TotalBytes {
		t.Fatalf("default test disk watch volume = %+v, want the roomy test volume %+v", frame.Volumes, roomy)
	}
	if len(frame.Volumes[0].Worktrees) != 0 {
		t.Fatalf("roomy default measured worktrees: %+v", frame.Volumes[0].Worktrees)
	}
}

func TestDiskWatchDeduplicatesSharedVolume(t *testing.T) {
	rootA, rootB, config := t.TempDir(), t.TempDir(), t.TempDir()
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	probe := &diskWatchProbe{free: 5 << 30, total: 100 << 30}
	c := probe.client(&now)
	c.ConfigDir = config
	c.applyDiskWatchConfig(protocol.DiskWatchSettings{Roots: []string{rootA, rootB, rootA}, Notice: freespace.DefaultNoticeThreshold()})
	frame := c.diskWatchFrame(context.Background())
	if len(frame.Volumes) != 1 {
		t.Fatalf("shared volume produced %d entries: %+v", len(frame.Volumes), frame.Volumes)
	}
	roots := frame.Volumes[0].Roots
	if len(roots) != 3 || !frame.Volumes[0].DataRoot {
		t.Fatalf("shared volume roots=%v data_root=%v", roots, frame.Volumes[0].DataRoot)
	}
	reads := probe.reads
	frame = c.diskWatchFrame(context.Background())
	if len(frame.Volumes) != 1 || len(frame.Volumes[0].Worktrees) != 0 || probe.reads != reads {
		t.Fatalf("shared volume steady report = %+v reads=%d (was %d)", frame.Volumes, probe.reads, reads)
	}
}

func TestDiskWatchGroupsByDeviceAndEmitsLabel(t *testing.T) {
	rootA, rootB, rootC := t.TempDir(), t.TempDir(), t.TempDir()
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	c := &Client{DiskNow: func() time.Time { return now }}
	c.DiskFree = func(path string) (freespace.Usage, error) {
		switch freespace.CanonicalPath(path) {
		case freespace.CanonicalPath(rootA):
			return freespace.Usage{Volume: "/Volumes/WD500", Device: "42", FreeBytes: 5 << 30, TotalBytes: 100 << 30}, nil
		case freespace.CanonicalPath(rootB):
			return freespace.Usage{Volume: "/Volumes/WD500-alias", Device: "42", FreeBytes: 5 << 30, TotalBytes: 100 << 30}, nil
		default:
			return freespace.Usage{Volume: "/Volumes/Other", Device: "77", FreeBytes: 5 << 30, TotalBytes: 100 << 30}, nil
		}
	}
	c.applyDiskWatchConfig(protocol.DiskWatchSettings{Roots: []string{rootA, rootB, rootC}, Notice: freespace.DefaultNoticeThreshold()})
	frame := c.diskWatchFrame(context.Background())
	if len(frame.Volumes) != 2 {
		t.Fatalf("device grouping produced %d volumes: %+v", len(frame.Volumes), frame.Volumes)
	}
	first := frame.Volumes[0]
	if first.Device != "42" || first.Label != "WD500" || len(first.Roots) != 2 {
		t.Fatalf("first grouped volume = %+v", first)
	}
	if frame.Volumes[1].Device != "77" || frame.Volumes[1].Label != "Other" {
		t.Fatalf("second grouped volume = %+v", frame.Volumes[1])
	}
}

func TestDiskWatchMergesSymlinkAliasRoots(t *testing.T) {
	target := t.TempDir()
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(target, alias); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	c := &Client{DiskNow: func() time.Time { return now }}
	c.DiskFree = func(path string) (freespace.Usage, error) {
		return freespace.Usage{Volume: freespace.CanonicalVolume(path), FreeBytes: 5 << 30, TotalBytes: 100 << 30}, nil
	}
	c.applyDiskWatchConfig(protocol.DiskWatchSettings{Roots: []string{target, alias}, Notice: freespace.DefaultNoticeThreshold()})
	frame := c.diskWatchFrame(context.Background())
	if len(frame.Volumes) != 1 || len(frame.Volumes[0].Roots) != 2 {
		t.Fatalf("symlink alias frame = %+v", frame.Volumes)
	}
}

func TestDiskWatchPrunesRemovedVolumesFromState(t *testing.T) {
	root := t.TempDir()
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	volume := "/Volumes/First"
	device := "1"
	c := &Client{DiskNow: func() time.Time { return now }}
	c.DiskFree = func(path string) (freespace.Usage, error) {
		return freespace.Usage{Volume: volume, Device: device, FreeBytes: 5 << 30, TotalBytes: 100 << 30}, nil
	}
	c.applyDiskWatchConfig(protocol.DiskWatchSettings{Roots: []string{root}, Notice: freespace.DefaultNoticeThreshold()})
	_ = c.diskWatchFrame(context.Background())
	if len(c.diskState) != 1 {
		t.Fatalf("initial disk state = %+v", c.diskState)
	}
	volume, device = "/Volumes/Second", "2"
	_ = c.diskWatchFrame(context.Background())
	if len(c.diskState) != 1 {
		t.Fatalf("disk state after volume swap = %+v, want only the current volume", c.diskState)
	}
	c.applyDiskWatchConfig(protocol.DiskWatchSettings{Roots: nil, Notice: freespace.DefaultNoticeThreshold()})
	frame := c.diskWatchFrame(context.Background())
	if len(frame.Volumes) != 0 || len(c.diskState) != 0 {
		t.Fatalf("after roots dropped: volumes=%+v state=%+v", frame.Volumes, c.diskState)
	}
}

func TestDiskWatchSkipsOperationMarkerFolder(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"room-a", ".ops"} {
		if err := os.MkdirAll(filepath.Join(root, ".aimebu", "worktrees", name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	probe := &diskWatchProbe{free: 5 << 30, total: 100 << 30}
	c := probe.client(&now)
	c.applyDiskWatchConfig(protocol.DiskWatchSettings{Roots: []string{root}, Notice: freespace.DefaultNoticeThreshold()})
	frame := c.diskWatchFrame(context.Background())
	if len(frame.Volumes) != 1 || len(frame.Volumes[0].Worktrees) != 1 || frame.Volumes[0].Worktrees[0].Name != "room-a" {
		t.Fatalf("worktrees=%+v", frame.Volumes[0].Worktrees)
	}
	if probe.measures != 1 {
		t.Fatalf("measured %d worktrees, want only room-a", probe.measures)
	}
}
