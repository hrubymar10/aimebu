package supervisor

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/hrubymar10/aimebu/v2/internal/freespace"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/telemetry"
	"github.com/hrubymar10/aimebu/v2/internal/worktree"
)

// diskWatchDefaultInterval is the statfs-only cadence of the disk watchdog;
// tests shorten it through Client.DiskWatchInterval.
const diskWatchDefaultInterval = 5 * time.Minute

// diskWorktreeHourly is the shortest gap between two worktree measurements on
// a volume that stays above the notice level.
const diskWorktreeHourly = time.Hour

type diskVolumeWatchState struct {
	Above        bool
	LastMeasured time.Time
}

func (c *Client) diskFree(path string) (freespace.Usage, error) {
	if c.DiskFree != nil {
		return c.DiskFree(path)
	}
	return freespace.Measure(path)
}

func (c *Client) diskWorktreeSize(ctx context.Context, root, name string) (int64, error) {
	if c.DiskWorktreeMeasure != nil {
		return c.DiskWorktreeMeasure(ctx, root, name)
	}
	result, err := worktree.Inspect(ctx, root, name, "")
	if err != nil {
		return 0, err
	}
	return result.SizeBytes, nil
}

func (c *Client) applyDiskWatchConfig(config protocol.DiskWatchSettings) {
	c.diskMu.Lock()
	c.diskConfig = config
	c.diskConfig.Roots = append([]string(nil), config.Roots...)
	c.diskConfig.Volumes = append([]protocol.DiskWatchNotice(nil), config.Volumes...)
	c.diskConfigured = true
	c.diskMu.Unlock()
	c.wakeDiskWatch()
}

func (c *Client) wakeDiskWatch() {
	c.diskMu.Lock()
	wake := c.diskWake
	c.diskMu.Unlock()
	if wake == nil {
		return
	}
	select {
	case wake <- struct{}{}:
	default:
	}
}

func (c *Client) diskWatchConfig() protocol.DiskWatchSettings {
	c.diskMu.Lock()
	defer c.diskMu.Unlock()
	config := c.diskConfig
	config.Roots = append([]string(nil), config.Roots...)
	config.Volumes = append([]protocol.DiskWatchNotice(nil), config.Volumes...)
	return config
}

func (c *Client) startDiskWatch(ctx context.Context, conn *websocket.Conn) {
	c.diskMu.Lock()
	if c.diskWake == nil {
		c.diskWake = make(chan struct{}, 1)
	}
	wake := c.diskWake
	if c.diskState == nil {
		c.diskState = map[string]*diskVolumeWatchState{}
	}
	c.diskMu.Unlock()
	go func() {
		defer telemetry.Recover(ctx)
		c.diskWatchLoop(ctx, conn, wake)
	}()
}

func (c *Client) diskWatchLoop(ctx context.Context, conn *websocket.Conn, wake chan struct{}) {
	interval := c.DiskWatchInterval
	if interval <= 0 {
		interval = diskWatchDefaultInterval
	}
	c.reportDiskWatch(ctx, conn)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			c.reportDiskWatch(ctx, conn)
		case <-wake:
			c.reportDiskWatch(ctx, conn)
		}
	}
}

func (c *Client) diskNow() time.Time {
	if c.DiskNow != nil {
		return c.DiskNow()
	}
	return time.Now()
}

type diskRootGroup struct {
	key      string
	volume   string
	usage    freespace.Usage
	roots    []string
	dataRoot bool
	projects map[string]bool
}

func (c *Client) reportDiskWatch(ctx context.Context, conn *websocket.Conn) {
	frame := c.diskWatchFrame(ctx)
	if err := c.send(ctx, conn, frame); err != nil {
		// The connection loop notices a broken socket.
		return
	}
}

func (c *Client) diskWatchFrame(ctx context.Context) protocol.Frame {
	config := c.diskWatchConfig()
	notice := config.Notice
	if !notice.Valid() {
		notice = freespace.DefaultNoticeThreshold()
	}
	notices := map[string]freespace.Threshold{}
	for _, item := range config.Volumes {
		if item.Notice.Valid() && item.Volume != "" {
			notices[freespace.CanonicalVolume(item.Volume)] = item.Notice
		}
	}
	noticeFor := func(volume string) freespace.Threshold {
		if override, ok := notices[freespace.CanonicalVolume(volume)]; ok {
			return override
		}
		return notice
	}
	// statfs every root, grouping roots that share a volume so the report
	// carries one entry per volume with all of its roots.
	groups := map[string]*diskRootGroup{}
	order := []string{}
	add := func(path string, dataRoot bool, project string) {
		if path == "" {
			return
		}
		path = filepath.Clean(path)
		usage, err := c.diskFree(path)
		if err != nil || usage.Volume == "" {
			return
		}
		volume := freespace.CanonicalVolume(usage.Volume)
		if volume == "" {
			return
		}
		key := strings.TrimSpace(usage.Device)
		if key == "" {
			key = volume
		}
		group, ok := groups[key]
		if !ok {
			usage.Volume = volume
			group = &diskRootGroup{key: key, volume: volume, usage: usage, projects: map[string]bool{}}
			groups[key] = group
			order = append(order, key)
		}
		if dataRoot {
			group.dataRoot = true
		}
		if project != "" {
			group.projects[project] = true
		}
		found := false
		for _, existing := range group.roots {
			if existing == path {
				found = true
				break
			}
		}
		if !found {
			group.roots = append(group.roots, path)
		}
	}
	if c.ConfigDir != "" {
		add(c.ConfigDir, true, "")
	}
	projectRoots := map[string]string{}
	for _, root := range config.Roots {
		root = strings.TrimSpace(root)
		if root == "" {
			continue
		}
		root = filepath.Clean(root)
		projectRoots[root] = root
		add(root, false, root)
		worktreeDir := filepath.Join(root, ".aimebu", "worktrees")
		if info, err := os.Stat(worktreeDir); err == nil && info.IsDir() {
			add(worktreeDir, false, root)
		}
	}
	now := c.diskNow()
	c.diskMu.Lock()
	state := c.diskState
	if state == nil {
		state = map[string]*diskVolumeWatchState{}
		c.diskState = state
	}
	c.diskMu.Unlock()
	volumes := make([]protocol.DiskWatchVolume, 0, len(order))
	seen := map[string]bool{}
	for _, key := range order {
		seen[key] = true
		group := groups[key]
		usage := freespace.Usage{Volume: group.volume, Device: group.usage.Device, FreeBytes: group.usage.FreeBytes, TotalBytes: group.usage.TotalBytes}
		above := noticeFor(group.volume).AtOrAbove(usage)
		c.diskMu.Lock()
		vs := state[key]
		if vs == nil {
			vs = &diskVolumeWatchState{}
			state[key] = vs
		}
		measure := false
		if above {
			if !vs.Above || vs.LastMeasured.IsZero() || now.Sub(vs.LastMeasured) >= diskWorktreeHourly {
				measure = true
			}
		}
		if measure {
			vs.LastMeasured = now
		}
		vs.Above = above
		c.diskMu.Unlock()
		item := protocol.DiskWatchVolume{Volume: group.volume, Device: group.usage.Device, Label: freespace.VolumeLabel(group.volume),
			FreeBytes: group.usage.FreeBytes, TotalBytes: group.usage.TotalBytes,
			Roots: group.roots, DataRoot: group.dataRoot}
		if measure {
			item.Worktrees = c.measureDiskWorktrees(ctx, group.projects)
		}
		volumes = append(volumes, item)
	}
	c.diskMu.Lock()
	for key := range state {
		if !seen[key] {
			delete(state, key)
		}
	}
	c.diskMu.Unlock()
	return protocol.Frame{V: protocol.Version, Type: protocol.DiskWatch, ObservedAt: now.UTC().Format(time.RFC3339), Volumes: volumes}
}

func (c *Client) measureDiskWorktrees(ctx context.Context, projects map[string]bool) []protocol.DiskWatchWorktree {
	out := []protocol.DiskWatchWorktree{}
	for root := range projects {
		dir := filepath.Join(root, ".aimebu", "worktrees")
		var entries []os.DirEntry
		var err error
		if c.DiskReadDir != nil {
			entries, err = c.DiskReadDir(dir)
		} else {
			entries, err = os.ReadDir(dir)
		}
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if ctx.Err() != nil {
				break
			}
			if !entry.IsDir() || entry.Name() == ".ops" {
				continue
			}
			bytes, err := c.diskWorktreeSize(ctx, root, entry.Name())
			if err != nil {
				continue
			}
			out = append(out, protocol.DiskWatchWorktree{Name: entry.Name(), Bytes: bytes})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Bytes != out[j].Bytes {
			return out[i].Bytes > out[j].Bytes
		}
		return out[i].Name < out[j].Name
	})
	if len(out) > 10 {
		out = out[:10]
	}
	return out
}
