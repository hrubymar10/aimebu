package server

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/freespace"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

func installFakeMachine(f *fixture) {
	machine := &machineConn{id: f.machineID, sendQueue: make(chan protocol.Frame, 32), done: make(chan struct{}), bound: map[string]int{},
		capabilities: []protocol.CapabilityReport{{Tool: "fake", Environment: adapter.Environment{Variant: "test"}}}}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = machine
	f.srv.machineMu.Unlock()
}

func recordDiskWatch(t *testing.T, f *fixture, volume, root string, free, total int64, dataRoot bool, observed time.Time) {
	t.Helper()
	report := store.DiskWatchReport{ObservedAt: observed.UTC().Format(time.RFC3339), Volumes: []store.DiskWatchVolume{{
		Volume: volume, FreeBytes: free, TotalBytes: total, Roots: []string{root}, DataRoot: dataRoot,
	}}}
	if err := f.db.RecordMachineDiskReport(context.Background(), f.machineID, report); err != nil {
		t.Fatal(err)
	}
	f.srv.diskMu.Lock()
	f.srv.diskCache = nil
	f.srv.diskMu.Unlock()
}

// A path inside a nested mount belongs to the longest matching mount, not to
// whatever volume the summary list names first: the root volume and a mount
// under it both cover /data/project, and /data/project's worktree counts for
// the mount it sits in. Volumes are matched by their own roots, whatever
// path spelling the caller passes.
func TestDiskVolumeForPathPrefersTheLongestMount(t *testing.T) {
	parent := t.TempDir()
	mountRoot := filepath.Join(parent, "data")
	if err := os.MkdirAll(mountRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	root := diskVolumeSummary{MachineID: "mch_a", Volume: parent, Label: "Root", Roots: []string{parent}}
	mount := diskVolumeSummary{MachineID: "mch_a", Volume: mountRoot, Label: "Data", Roots: []string{mountRoot}}
	other := diskVolumeSummary{MachineID: "mch_b", Volume: mountRoot, Label: "Other box", Roots: []string{mountRoot}}
	volumes := []diskVolumeSummary{root, mount, other}
	if volume, ok := diskVolumeForPath(volumes, "mch_a", filepath.Join(mountRoot, "project", ".aimebu", "worktrees", "w1")); !ok || volume.Volume != mountRoot {
		t.Fatalf("nested mount = %+v ok=%v, want the %s mount", volume, ok, mountRoot)
	}
	outside := filepath.Join(parent, "etc")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if volume, ok := diskVolumeForPath(volumes, "mch_a", outside); !ok || volume.Volume != parent {
		t.Fatalf("root mount = %+v ok=%v, want the %s volume", volume, ok, parent)
	}
	if volume, ok := diskVolumeForPath(volumes, "mch_b", mountRoot); !ok || volume.MachineID != "mch_b" {
		t.Fatalf("machine filter = %+v ok=%v, want the other box's mount", volume, ok)
	}
	if _, ok := diskVolumeForPath(volumes, "mch_c", mountRoot); ok {
		t.Fatal("a machine without volumes matched one")
	}
}

func TestDiskReportPerVolumeSummaryAndWarnings(t *testing.T) {
	f := newFixture(t)
	f.seed()
	ctx := context.Background()
	var remote, stale store.Machine
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		var err error
		remote, err = tx.CreateMachine(store.Machine{Name: "Box", KeyHash: "remote-disk-box", Approved: true})
		if err != nil {
			return err
		}
		stale, err = tx.CreateMachine(store.Machine{Name: "Old", KeyHash: "remote-disk-old", Approved: true})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := f.db.RecordMachineDiskReport(ctx, remote.ID, store.DiskWatchReport{ObservedAt: now.Format(time.RFC3339), Volumes: []store.DiskWatchVolume{
		{Volume: "/Volumes/WD500", Device: "101", Label: "WD500", FreeBytes: 2 << 30, TotalBytes: 100 << 30, Roots: []string{"/srv/project"}, DataRoot: true},
	}}); err != nil {
		t.Fatal(err)
	}
	if err := f.db.RecordMachineDiskReport(ctx, stale.ID, store.DiskWatchReport{ObservedAt: now.Add(-store.DiskSnapshotMaxAge - time.Minute).Format(time.RFC3339), Volumes: []store.DiskWatchVolume{
		{Volume: "/data", Device: "202", Label: "Data", FreeBytes: 50 << 30, TotalBytes: 100 << 30},
	}}); err != nil {
		t.Fatal(err)
	}
	f.srv.diskMu.Lock()
	f.srv.diskCache = nil
	f.srv.diskMu.Unlock()
	resp := f.request("GET", "/api/disk", nil, false)
	var report diskReport
	if err := json.NewDecoder(resp.Body).Decode(&report); err != nil || resp.StatusCode != 200 {
		t.Fatalf("disk: %d %v", resp.StatusCode, err)
	}
	resp.Body.Close()
	if !report.LowDisk {
		t.Fatalf("low_disk not raised by a refusing volume: %+v", report.Volumes)
	}
	byMachine := map[string]diskVolumeSummary{}
	for _, volume := range report.Volumes {
		byMachine[volume.MachineName] = volume
	}
	box, ok := byMachine["Box"]
	if !ok || box.Volume != "/Volumes/WD500" || box.Label != "WD500" || !box.Notice || !box.Refusing || box.Stale || box.FreeBytes != 2<<30 || box.TotalBytes != 100<<30 {
		t.Fatalf("Box volume summary = %+v (all %+v)", box, report.Volumes)
	}
	old, ok := byMachine["Old"]
	if !ok || old.Label != "Data" || !old.Stale || old.Notice || old.Refusing {
		t.Fatalf("stale volume summary = %+v", old)
	}
	host, ok := byMachine["test-host"]
	if !ok || !host.Host || !host.DataRoot || host.FreeBytes != report.FreeBytes || host.TotalBytes != report.VolumeBytes || len(host.Roots) == 0 {
		t.Fatalf("host summary = %+v; report free=%d volume=%d", host, report.FreeBytes, report.VolumeBytes)
	}
}

func TestDiskSettingsAPIDefaultsAndOverride(t *testing.T) {
	f := newFixture(t)
	resp := f.request("GET", "/api/disk/settings", nil, false)
	var got store.DiskSettings
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	want := store.DefaultDiskSettings()
	if resp.StatusCode != 200 || got != want {
		t.Fatalf("GET /api/disk/settings = %d %+v, want %+v", resp.StatusCode, got, want)
	}
	// The defaults are fixed now: a PUT that carries a global threshold is
	// refused with the message that says so and names the override way out.
	for _, tc := range []struct {
		name string
		body map[string]any
	}{
		{"notice", map[string]any{"notice": map[string]any{"unit": "percent_used", "value": 70}}},
		{"refusal", map[string]any{"refusal": map[string]any{"unit": "gib_free", "value": 4}}},
		{"both with overrides", map[string]any{"notice": map[string]any{"unit": "percent_used", "value": 70}, "overrides": []any{}}},
		// A key present with a JSON nil is refused like a value: the nil pointer
		// field would read it as absent and let the PUT through.
		{"null notice with empty overrides", map[string]any{"notice": nil, "overrides": []any{}}},
		{"null refusal", map[string]any{"refusal": nil}},
		{"empty", map[string]any{}},
	} {
		resp = f.request("PUT", "/api/disk/settings", tc.body, true)
		var failure map[string]string
		_ = json.NewDecoder(resp.Body).Decode(&failure)
		resp.Body.Close()
		if resp.StatusCode != 400 || failure["error"] != "invalid_request" {
			t.Fatalf("%s: %d %v", tc.name, resp.StatusCode, failure)
		}
		if tc.name == "empty" {
			if failure["message"] != "overrides is required" {
				t.Fatalf("empty PUT message = %q", failure["message"])
			}
			continue
		}
		if !strings.Contains(failure["message"], "fixed") || !strings.Contains(failure["message"], "override") {
			t.Fatalf("%s: message %q does not say the defaults are fixed and to set an override", tc.name, failure["message"])
		}
	}
	// The refusal changed nothing: the defaults still read back.
	resp = f.request("GET", "/api/disk/settings", nil, false)
	got = store.DiskSettings{}
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || got != want {
		t.Fatalf("GET after refused PUT = %d %+v, want %+v", resp.StatusCode, got, want)
	}
}

func TestDiskSettingsAPIOverrides(t *testing.T) {
	f := newFixture(t)
	f.seed()
	ctx := context.Background()
	var remote store.Machine
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		var err error
		remote, err = tx.CreateMachine(store.Machine{Name: "Box", KeyHash: "remote-disk-overrides", Approved: true})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	type response struct {
		store.DiskSettings
		Overrides []store.DiskOverride `json:"overrides"`
	}
	get := func() response {
		t.Helper()
		resp := f.request("GET", "/api/disk/settings", nil, false)
		defer resp.Body.Close()
		var got response
		if resp.StatusCode != 200 {
			t.Fatalf("GET /api/disk/settings = %d", resp.StatusCode)
		}
		if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := get(); got.DiskSettings != store.DefaultDiskSettings() || len(got.Overrides) != 0 {
		t.Fatalf("default settings = %+v, want defaults and no overrides", got)
	}
	override := map[string]any{
		"machine_id": remote.ID, "volume": "/Volumes/Ext",
		"notice":  map[string]any{"unit": "percent_used", "value": 60},
		"refusal": map[string]any{"unit": "percent_used", "value": 75},
	}
	resp := f.request("PUT", "/api/disk/settings", map[string]any{
		"overrides": []any{override},
	}, true)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("PUT with override = %d", resp.StatusCode)
	}
	saved := get()
	if saved.Notice != store.DefaultDiskSettings().Notice || saved.Refusal != store.DefaultDiskSettings().Refusal || len(saved.Overrides) != 1 || saved.Overrides[0].MachineID != remote.ID ||
		saved.Overrides[0].Volume != "/Volumes/Ext" || saved.Overrides[0].Notice.Value != 60 || saved.Overrides[0].Refusal.Value != 75 {
		t.Fatalf("saved settings = %+v", saved)
	}
	// An invalid override pair rejects the whole request and changes nothing.
	bad := map[string]any{
		"machine_id": remote.ID, "volume": "/Volumes/Ext",
		"notice":  map[string]any{"unit": "percent_used", "value": 90},
		"refusal": map[string]any{"unit": "percent_used", "value": 80},
	}
	resp = f.request("PUT", "/api/disk/settings", map[string]any{
		"overrides": []any{bad},
	}, true)
	resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Fatalf("invalid override pair status = %d, want 400", resp.StatusCode)
	}
	if got := get(); got.Notice != store.DefaultDiskSettings().Notice || len(got.Overrides) != 1 || got.Overrides[0].Notice.Value != 60 {
		t.Fatalf("rejected PUT changed settings: %+v", got)
	}
	// The volume stops reporting: its override stays for the Machines page to show as not reporting.
	now := time.Now().UTC().Format(time.RFC3339)
	if err := f.db.RecordMachineDiskReport(ctx, remote.ID, store.DiskWatchReport{ObservedAt: now, Volumes: []store.DiskWatchVolume{
		{Volume: "/Volumes/New", FreeBytes: 50 << 30, TotalBytes: 100 << 30},
	}}); err != nil {
		t.Fatal(err)
	}
	if got := get(); len(got.Overrides) != 1 || got.Overrides[0].Volume != "/Volumes/Ext" {
		t.Fatalf("override lost after report without its volume: %+v", got.Overrides)
	}
	resp = f.request("GET", "/api/machines", nil, false)
	var machines struct {
		Machines []machineRow `json:"machines"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&machines); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	found := false
	for _, machine := range machines.Machines {
		if machine.ID != remote.ID {
			continue
		}
		for _, volume := range machine.DiskVolumes {
			if volume.Volume == "/Volumes/New" && volume.Label == "New" {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("machine list lacks reported volume for the override editor: %+v", machines.Machines)
	}
	// Deleting the override (empty list) restores inheritance.
	resp = f.request("PUT", "/api/disk/settings", map[string]any{"overrides": []any{}}, true)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("PUT deleting overrides = %d", resp.StatusCode)
	}
	if got := get(); len(got.Overrides) != 0 {
		t.Fatalf("overrides after delete = %+v", got.Overrides)
	}
}

func TestDiskReportUsesPerVolumeOverrideAndAdmission(t *testing.T) {
	f := newFixture(t)
	f.seed()
	ctx := context.Background()
	var remote store.Machine
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		var err error
		remote, err = tx.CreateMachine(store.Machine{Name: "Box", KeyHash: "remote-disk-levels", Approved: true})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	override := store.DiskOverride{MachineID: remote.ID, Volume: "/Volumes/A", Notice: freespace.Threshold{Unit: freespace.UnitPercentUsed, Value: 40}, Refusal: freespace.Threshold{Unit: freespace.UnitPercentUsed, Value: 60}}
	if err := f.db.SetDiskOverrides(ctx, []store.DiskOverride{override}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := f.db.RecordMachineDiskReport(ctx, remote.ID, store.DiskWatchReport{ObservedAt: now.Format(time.RFC3339), Volumes: []store.DiskWatchVolume{
		{Volume: "/Volumes/A", Label: "A", FreeBytes: 40 << 30, TotalBytes: 100 << 30, Roots: []string{"/srv/a"}},
		{Volume: "/Volumes/B", Label: "B", FreeBytes: 40 << 30, TotalBytes: 100 << 30, Roots: []string{"/srv/b"}},
	}}); err != nil {
		t.Fatal(err)
	}
	config := f.srv.diskWatchForMachine(ctx, &machineConn{id: remote.ID, supportsDiskWatch: true})
	if config == nil || len(config.Volumes) != 1 || config.Volumes[0].Volume != "/Volumes/A" || config.Volumes[0].Notice.Value != 40 {
		t.Fatalf("disk watch config overrides = %+v, want only reported /Volumes/A", config)
	}
	// Same 60% used reading: A is above its 40%/60% override, B is below the fixed built-in defaults.
	if refusal := f.srv.diskAdmissionRefusal(ctx, remote.ID, "/srv/a/turn"); !strings.Contains(refusal, "too full") || !strings.Contains(refusal, "A") {
		t.Fatalf("admission refusal on overridden volume = %q", refusal)
	}
	if refusal := f.srv.diskAdmissionRefusal(ctx, remote.ID, "/srv/b/turn"); refusal != "" {
		t.Fatalf("admission refused volume below its effective level: %q", refusal)
	}
	var noticeRows int
	if err := f.db.DoctorReadDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM machine_disk_notice WHERE machine_id=? AND volume='/Volumes/A'`, remote.ID).Scan(&noticeRows); err != nil || noticeRows != 1 {
		t.Fatalf("overridden volume notice rows=%d err=%v, want 1", noticeRows, err)
	}
	if err := f.db.DoctorReadDB().QueryRowContext(ctx, `SELECT COUNT(*) FROM machine_disk_notice WHERE machine_id=? AND volume='/Volumes/B'`, remote.ID).Scan(&noticeRows); err != nil || noticeRows != 0 {
		t.Fatalf("inherited volume notice rows=%d err=%v, want 0", noticeRows, err)
	}
	f.srv.diskMu.Lock()
	f.srv.diskCache = nil
	f.srv.diskMu.Unlock()
	resp := f.request("GET", "/api/disk", nil, false)
	var report diskReport
	if err := json.NewDecoder(resp.Body).Decode(&report); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if !report.LowDisk {
		t.Fatalf("low_disk not raised by the overridden volume")
	}
	byVolume := map[string]diskVolumeSummary{}
	for _, volume := range report.Volumes {
		if volume.MachineID == remote.ID {
			byVolume[volume.Volume] = volume
		}
	}
	a, b := byVolume["/Volumes/A"], byVolume["/Volumes/B"]
	if !a.Notice || !a.Refusing || a.NoticeThreshold.Value != 40 || a.RefusalThreshold.Value != 60 {
		t.Fatalf("overridden summary = %+v", a)
	}
	if b.Notice || b.Refusing || b.NoticeThreshold != store.DefaultDiskSettings().Notice || b.RefusalThreshold != store.DefaultDiskSettings().Refusal {
		t.Fatalf("inherited summary = %+v", b)
	}
}

// A remote machine's volume roots belong to that machine's filesystem: a
// symlink with the same spelling on the server must never make a remote path
// match another volume and refuse work on it.
func TestDiskAdmissionMatchesRemotePathsWithoutResolvingServerSymlinks(t *testing.T) {
	f := newFixture(t)
	f.seed()
	ctx := context.Background()
	var remote store.Machine
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		var err error
		remote, err = tx.CreateMachine(store.Machine{Name: "Remote box", KeyHash: "remote-disk-symlink", Approved: true})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	parent := t.TempDir()
	realRoot := filepath.Join(parent, "z")
	linkRoot := filepath.Join(parent, "a")
	if err := os.MkdirAll(realRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realRoot, linkRoot); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if err := f.db.SetDiskOverrides(ctx, []store.DiskOverride{{
		MachineID: remote.ID, Volume: "/Volumes/A",
		Notice:  freespace.Threshold{Unit: freespace.UnitPercentUsed, Value: 80},
		Refusal: freespace.Threshold{Unit: freespace.UnitPercentUsed, Value: 90},
	}}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if err := f.db.RecordMachineDiskReport(ctx, remote.ID, store.DiskWatchReport{ObservedAt: now, Volumes: []store.DiskWatchVolume{
		{Volume: "/Volumes/A", Label: "A", FreeBytes: 1 << 30, TotalBytes: 100 << 30, Roots: []string{linkRoot}},
		{Volume: "/Volumes/Z", Label: "Z", FreeBytes: 50 << 30, TotalBytes: 100 << 30, Roots: []string{realRoot}},
	}}); err != nil {
		t.Fatal(err)
	}
	if refusal := f.srv.diskAdmissionRefusal(ctx, remote.ID, filepath.Join(realRoot, "worktree")); refusal != "" {
		t.Fatalf("remote path under /z was refused because the server's /a symlinks to it: %s", refusal)
	}
	if refusal := f.srv.diskAdmissionRefusal(ctx, remote.ID, filepath.Join(linkRoot, "worktree")); !strings.Contains(refusal, "too full") || !strings.Contains(refusal, "A") {
		t.Fatalf("remote path under /a was not refused on the full A volume: %q", refusal)
	}
}

func TestDiskWatchHelloReportAndStaleFlag(t *testing.T) {
	f := newFixture(t)
	f.seed()
	installFakeMachine(f)
	header := http.Header{}
	header.Set("X-Machine-ID", f.machineID)
	header.Set("Authorization", "Bearer "+f.machineKey)
	conn, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(f.http.URL, "http")+"/api/machine", &websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	raw, _ := json.Marshal(protocol.Frame{V: protocol.Version, Type: protocol.Hello, MachineID: f.machineID, JournalID: "journal-disk",
		SupportsStopReplay: true, SupportsDiskWatch: true})
	if err := conn.Write(ctx, websocket.MessageText, raw); err != nil {
		t.Fatal(err)
	}
	_, ackRaw, err := conn.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var ack protocol.Frame
	if err := json.Unmarshal(ackRaw, &ack); err != nil || ack.Type != protocol.HelloAck {
		t.Fatalf("ack=%+v err=%v", ack, err)
	}
	if ack.DiskWatch == nil {
		t.Fatal("hello_ack to a disk-watch supervisor has no disk_watch config")
	}
	if len(ack.DiskWatch.Roots) != 1 || ack.DiskWatch.Roots[0] != filepath.Clean(f.project.Folder) {
		t.Fatalf("disk watch roots = %v, want project folder", ack.DiskWatch.Roots)
	}
	if ack.DiskWatch.Notice != (freespace.Threshold{Unit: freespace.UnitPercentUsed, Value: 85}) {
		t.Fatalf("disk watch notice settings = %+v", ack.DiskWatch)
	}
	// A report over the wire stores the reading, posts one notice and shows up on /api/disk.
	now := time.Now().UTC()
	report := protocol.Frame{V: protocol.Version, Type: protocol.DiskWatch, ObservedAt: now.Format(time.RFC3339),
		Volumes: []protocol.DiskWatchVolume{{Volume: "/data", FreeBytes: 2 << 30, TotalBytes: 100 << 30,
			Roots: []string{f.project.Folder}, DataRoot: true,
			Worktrees: []protocol.DiskWatchWorktree{{Name: "room_1-worker", Bytes: 7 << 30}}}}}
	raw, _ = json.Marshal(report)
	if err := conn.Write(ctx, websocket.MessageText, raw); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		var n int
		if err := f.db.DoctorReadDB().QueryRowContext(context.Background(), `SELECT COUNT(*) FROM message WHERE author_kind='system' AND body LIKE 'Disk space is low%'`).Scan(&n); err == nil && n > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("disk watch report did not post a notice")
		}
		time.Sleep(10 * time.Millisecond)
	}
	resp := f.request("GET", "/api/disk", nil, false)
	var disk struct {
		Thresholds store.DiskSettings `json:"thresholds"`
		Volumes    []struct {
			Volume    string `json:"volume"`
			FreeBytes int64  `json:"free_bytes"`
			Stale     bool   `json:"stale"`
			Notice    bool   `json:"notice"`
			MachineID string `json:"machine_id"`
			Machine   string `json:"machine_name"`
		} `json:"machine_volumes"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&disk); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if disk.Thresholds.Notice != (freespace.Threshold{Unit: freespace.UnitPercentUsed, Value: 85}) || len(disk.Volumes) != 1 || disk.Volumes[0].Volume != "/data" ||
		disk.Volumes[0].Stale || !disk.Volumes[0].Notice || disk.Volumes[0].MachineID != f.machineID || disk.Volumes[0].Machine == "" {
		t.Fatalf("GET /api/disk thresholds=%+v volumes=%+v", disk.Thresholds, disk.Volumes)
	}
	// A snapshot older than 15 minutes is flagged stale and never blocks a new spawn.
	recordDiskWatch(t, f, "/data", f.project.Folder, 2<<30, 100<<30, true, now.Add(-20*time.Minute))
	status, _, rawSpawn := f.spawnRequest(t, "stale-disk-spawn", "worker")
	if status == 409 && rawSpawn["error"] == "disk_full" {
		t.Fatalf("a stale snapshot refused a spawn: %v", rawSpawn)
	}
	resp = f.request("GET", "/api/disk", nil, false)
	disk.Volumes = nil
	if err := json.NewDecoder(resp.Body).Decode(&disk); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if len(disk.Volumes) != 1 || !disk.Volumes[0].Stale {
		t.Fatalf("old snapshot not stale in /api/disk: %+v", disk.Volumes)
	}
}

func TestDiskWatchConfigPushedOnSettingsChange(t *testing.T) {
	f := newFixture(t)
	f.seed()
	conn, ack := f.dialMachineWithDiskWatch(t)
	defer conn.CloseNow()
	if ack.DiskWatch == nil {
		t.Fatal("hello_ack has no disk_watch")
	}
	// The per-volume notice reaches the push only for a volume the machine reports, so one reading first.
	recordDiskWatch(t, f, "/data", f.project.Folder, 50<<30, 100<<30, true, time.Now())
	resp := f.request("PUT", "/api/disk/settings", map[string]any{"overrides": []any{map[string]any{
		"machine_id": f.machineID, "volume": "/data",
		"notice":  map[string]any{"unit": "percent_used", "value": 70},
		"refusal": map[string]any{"unit": "percent_used", "value": 90},
	}}}, true)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("PUT settings status %d", resp.StatusCode)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		_, raw, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("waiting for disk_watch_config: %v", err)
		}
		var frame protocol.Frame
		if err := json.Unmarshal(raw, &frame); err != nil {
			t.Fatal(err)
		}
		if frame.Type == protocol.DiskWatchConfig {
			if frame.DiskWatch == nil || len(frame.DiskWatch.Volumes) != 1 || frame.DiskWatch.Volumes[0].Volume != "/data" ||
				frame.DiskWatch.Volumes[0].Notice != (freespace.Threshold{Unit: freespace.UnitPercentUsed, Value: 70}) {
				t.Fatalf("pushed config = %+v", frame.DiskWatch)
			}
			return
		}
	}
}

func (f *fixture) dialMachineWithDiskWatch(t *testing.T) (*websocket.Conn, protocol.Frame) {
	t.Helper()
	header := http.Header{}
	header.Set("X-Machine-ID", f.machineID)
	header.Set("Authorization", "Bearer "+f.machineKey)
	conn, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(f.http.URL, "http")+"/api/machine", &websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	raw, _ := json.Marshal(protocol.Frame{V: protocol.Version, Type: protocol.Hello, MachineID: f.machineID,
		JournalID: "journal-disk", SupportsStopReplay: true, SupportsDiskWatch: true})
	if err := conn.Write(ctx, websocket.MessageText, raw); err != nil {
		t.Fatal(err)
	}
	_, raw, err = conn.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var ack protocol.Frame
	if err := json.Unmarshal(raw, &ack); err != nil || ack.Type != protocol.HelloAck {
		t.Fatalf("ack=%+v err=%v", ack, err)
	}
	return conn, ack
}

func TestDiskFullRefusesSpawnAtPercentAndAbsoluteThresholds(t *testing.T) {
	for _, tc := range []struct {
		name        string
		override    bool
		free, total int64
	}{
		{"default gib_free threshold", false, 2 << 30, 20 << 30}, // 90% used, 2 GiB free
		{"override percent threshold", true, 4 << 30, 100 << 30}, // 96% used, 4 GiB free
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.seed()
			installFakeMachine(f)
			if tc.override {
				resp := f.request("PUT", "/api/disk/settings", map[string]any{"overrides": []any{map[string]any{
					"machine_id": f.machineID, "volume": "/data",
					"notice":  map[string]any{"unit": "percent_used", "value": 85},
					"refusal": map[string]any{"unit": "percent_used", "value": 95},
				}}}, true)
				resp.Body.Close()
				if resp.StatusCode != 200 {
					t.Fatalf("PUT override status %d", resp.StatusCode)
				}
			}
			recordDiskWatch(t, f, "/data", f.project.Folder, tc.free, tc.total, true, time.Now())
			status, _, raw := f.spawnRequest(t, "disk-spawn-"+tc.name, "worker")
			if status != http.StatusConflict || raw["error"] != "disk_full" {
				t.Fatalf("spawn on full disk: status=%d body=%v", status, raw)
			}
			message, _ := raw["message"].(string)
			for _, want := range []string{"/data", "Health", "GiB"} {
				if !strings.Contains(message, want) {
					t.Fatalf("refusal %q misses %q", message, want)
				}
			}
		})
	}
}

func TestDiskFullRefusesRunCommandAtPercentAndAbsoluteThresholds(t *testing.T) {
	for _, tc := range []struct {
		name        string
		override    bool
		free, total int64
	}{
		{"default gib_free threshold", false, 2 << 30, 20 << 30},
		{"override percent threshold", true, 4 << 30, 100 << 30},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.seed()
			if tc.override {
				resp := f.request("PUT", "/api/disk/settings", map[string]any{"overrides": []any{map[string]any{
					"machine_id": f.machineID, "volume": "/project-vol",
					"notice":  map[string]any{"unit": "percent_used", "value": 85},
					"refusal": map[string]any{"unit": "percent_used", "value": 95},
				}}}, true)
				resp.Body.Close()
				if resp.StatusCode != 200 {
					t.Fatalf("PUT override status %d", resp.StatusCode)
				}
			}
			agent, key := f.createToolAgentNamed(t, "role_worker_default", "diskworker")
			checkout := filepath.Join(f.project.Folder, "checkout")
			if err := f.db.Tx(context.Background(), func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE checkout SET canonical_path=? WHERE id='chk_tools'`, checkout)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			// The project's volume on this machine is full; the data-root volume is not.
			recordDiskWatch(t, f, "/project-vol", f.project.Folder, tc.free, tc.total, false, time.Now())
			f.dialCommandMachine(t, nil, nil)
			resp := f.toolPost(t, "/api/agent/commands", key, "disk-cmd-"+tc.name, map[string]any{"cmd": "make test", "room_id": f.room.ID})
			var body map[string]any
			if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusConflict || body["error"] != "disk_full" {
				t.Fatalf("run_command on full disk: status=%d body=%v", resp.StatusCode, body)
			}
			message, _ := body["message"].(string)
			for _, want := range []string{"/project-vol", "Health", "GiB"} {
				if !strings.Contains(message, want) {
					t.Fatalf("refusal %q misses %q", message, want)
				}
			}
			// The refusal did not touch the agent: it is still active and its checkout remains the one it had.
			if card, err := f.db.AgentCardByID(context.Background(), agent.ID); err != nil || card.Desired != "active" {
				t.Fatalf("agent after refusal = %+v err=%v", card, err)
			}
		})
	}
}

func TestDiskFullSettingsOverrideAppliesToAdmission(t *testing.T) {
	f := newFixture(t)
	f.seed()
	installFakeMachine(f)
	resp := f.request("PUT", "/api/disk/settings", map[string]any{
		"overrides": []any{map[string]any{
			"machine_id": f.machineID, "volume": "/data",
			"notice":  map[string]any{"unit": "percent_used", "value": 50},
			"refusal": map[string]any{"unit": "percent_used", "value": 70},
		}},
	}, true)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("PUT settings status %d", resp.StatusCode)
	}
	// 75% used (7.5 GiB free of 30 GiB): used exceeds the saved refusal level of 70%.
	recordDiskWatch(t, f, "/data", f.project.Folder, int64(7.5*float64(1<<30)), 30<<30, true, time.Now())
	status, _, raw := f.spawnRequest(t, "override-spawn", "worker")
	if status != http.StatusConflict || raw["error"] != "disk_full" {
		t.Fatalf("spawn against overridden threshold: status=%d body=%v", status, raw)
	}
}

func TestDiskFullRefusalDoesNotStopRunningTurns(t *testing.T) {
	f := newFixture(t)
	installFakeMachine(f)
	agent, turn, _, _ := f.execution(t)
	recordDiskWatch(t, f, "/data", f.project.Folder, 1<<30, 100<<30, true, time.Now())
	status, _, raw := f.spawnRequest(t, "running-spawn", "worker")
	if status != http.StatusConflict || raw["error"] != "disk_full" {
		t.Fatalf("spawn on full disk: status=%d body=%v", status, raw)
	}
	card, err := f.db.AgentCardByID(context.Background(), agent.ID)
	if err != nil || card.Desired != "active" {
		t.Fatalf("agent after disk refusal = %+v err=%v", card, err)
	}
	var settle string
	if err := f.db.DoctorReadDB().QueryRowContext(context.Background(), `SELECT COALESCE(settle,'') FROM turn WHERE id=?`, turn.ID).Scan(&settle); err != nil {
		t.Fatal(err)
	}
	if settle == "settled" {
		t.Fatalf("the existing turn was settled by the disk refusal")
	}
}

func TestDiskFullKeyedCommandReplayReturnsStoredJob(t *testing.T) {
	f := newFixture(t)
	f.seed()
	_, key := f.createToolAgentNamed(t, "role_worker_default", "replayworker")
	checkout := filepath.Join(f.project.Folder, "checkout")
	if err := f.db.Tx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE checkout SET canonical_path=? WHERE id='chk_tools'`, checkout)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	conn := f.dialCommandMachine(t, nil, nil)
	answer, run := f.startCommandCall(t, conn, key, "disk-replay-command")
	writeCommandFrame(t, conn, commandStartedFrame(run))
	if call := waitCommandCall(t, answer); call.status != http.StatusCreated {
		t.Fatalf("first command status=%d body=%s", call.status, call.body)
	}
	recordDiskWatch(t, f, "/project-vol", f.project.Folder, 1<<30, 100<<30, false, time.Now())
	resp := f.toolPost(t, "/api/agent/commands", key, "disk-replay-command", map[string]any{"cmd": "make test", "room_id": f.room.ID})
	var job store.CommandJob
	if err := json.NewDecoder(resp.Body).Decode(&job); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || job.ID != run.JobID {
		t.Fatalf("keyed replay on full disk: status=%d job=%+v want %s", resp.StatusCode, job, run.JobID)
	}
	resp = f.toolPost(t, "/api/agent/commands", key, "disk-fresh-command", map[string]any{"cmd": "make test", "room_id": f.room.ID})
	var refusal map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&refusal); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict || refusal["error"] != "disk_full" {
		t.Fatalf("fresh command on full disk: status=%d body=%v", resp.StatusCode, refusal)
	}
}

func TestDiskDefaultsAllowSpawnAndRunCommandAtNoticeOnly(t *testing.T) {
	f := newFixture(t)
	f.seed()
	installFakeMachine(f)
	recordDiskWatch(t, f, "/data", f.project.Folder, 16<<30, 400<<30, true, time.Now())
	status, card, raw := f.spawnRequest(t, "notice-only-spawn", "worker")
	if status != http.StatusCreated || card.ID == "" {
		t.Fatalf("spawn at 96%% used with 16 GiB free under defaults: status=%d body=%v", status, raw)
	}
	_, key := f.createToolAgentNamed(t, "role_worker_default", "noticeonlyworker")
	checkout := filepath.Join(f.project.Folder, "checkout")
	if err := f.db.Tx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE checkout SET canonical_path=? WHERE id='chk_tools'`, checkout)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	conn := f.dialCommandMachine(t, nil, nil)
	answer, run := f.startCommandCall(t, conn, key, "notice-only-command")
	writeCommandFrame(t, conn, commandStartedFrame(run))
	if call := waitCommandCall(t, answer); call.status != http.StatusCreated {
		t.Fatalf("run_command at 96%% used with 16 GiB free under defaults: status=%d body=%s", call.status, call.body)
	}
}

func TestDiskDefaultsRaiseNoticeNotRefusalAtNoticeOnly(t *testing.T) {
	f := newFixture(t)
	f.seed()
	installFakeMachine(f)
	recordDiskWatch(t, f, "/data", f.project.Folder, 16<<30, 400<<30, true, time.Now())
	var payload string
	if err := f.db.DoctorReadDB().QueryRowContext(context.Background(), `SELECT payload_json FROM event WHERE kind='disk_space_low' ORDER BY rowid DESC LIMIT 1`).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"volume":"/data"`, `"used_percent":96`, `"notice":{"unit":"percent_used","value":85}`} {
		if !strings.Contains(payload, want) {
			t.Fatalf("disk_space_low payload %q misses %q", payload, want)
		}
	}
	var notices int
	if err := f.db.DoctorReadDB().QueryRowContext(context.Background(), `SELECT COUNT(*) FROM message WHERE author_kind='system' AND body LIKE 'Disk space is low%'`).Scan(&notices); err != nil || notices == 0 {
		t.Fatalf("disk notice messages = %d err=%v, want at least one", notices, err)
	}
	previous := freespace.Measure
	freespace.Measure = func(string) (freespace.Usage, error) {
		return freespace.Usage{Volume: "/data", FreeBytes: 16 << 30, TotalBytes: 400 << 30}, nil
	}
	defer func() { freespace.Measure = previous }()
	resp := f.request("GET", "/api/disk", nil, false)
	var report diskReport
	if err := json.NewDecoder(resp.Body).Decode(&report); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("GET /api/disk status %d", resp.StatusCode)
	}
	if report.Thresholds != store.DefaultDiskSettings() {
		t.Fatalf("disk thresholds = %+v, want defaults %+v", report.Thresholds, store.DefaultDiskSettings())
	}
	if !report.LowDisk {
		t.Fatalf("low_disk is false at 96%% used with the default 85%% notice: %+v", report)
	}
	// The host summary is read through the same seam the stub answers, so it
	// carries the stub's volume and reading, not the machine's real disk.
	for _, volume := range report.Volumes {
		if !volume.Host {
			continue
		}
		if volume.Volume != "/data" || volume.FreeBytes != 16<<30 || volume.TotalBytes != 400<<30 || !volume.Notice {
			t.Fatalf("host summary = %+v, want the stub's /data reading at 96%% used", volume)
		}
	}
	if len(report.MachineVolumes) != 1 || !report.MachineVolumes[0].Notice || report.MachineVolumes[0].Volume != "/data" {
		t.Fatalf("machine volumes = %+v, want /data marked notice", report.MachineVolumes)
	}
	if message := f.srv.diskAdmissionRefusal(context.Background(), f.machineID, f.project.Folder); message != "" {
		t.Fatalf("admission refused at 96%% used with 16 GiB free under defaults: %s", message)
	}
}

func TestDiskDefaultsRefusalStillFiresAtSameVolumeWith2GiBFree(t *testing.T) {
	f := newFixture(t)
	f.seed()
	installFakeMachine(f)
	recordDiskWatch(t, f, "/data", f.project.Folder, 2<<30, 400<<30, true, time.Now())
	status, _, raw := f.spawnRequest(t, "refusal-400g-spawn", "worker")
	if status != http.StatusConflict || raw["error"] != "disk_full" {
		t.Fatalf("spawn at 2 GiB free of 400 GiB under defaults: status=%d body=%v", status, raw)
	}
	_, key := f.createToolAgentNamed(t, "role_worker_default", "refusal400worker")
	checkout := filepath.Join(f.project.Folder, "checkout")
	if err := f.db.Tx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE checkout SET canonical_path=? WHERE id='chk_tools'`, checkout)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	f.dialCommandMachine(t, nil, nil)
	resp := f.toolPost(t, "/api/agent/commands", key, "refusal-400g-command", map[string]any{"cmd": "make test", "room_id": f.room.ID})
	var refusal map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&refusal); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict || refusal["error"] != "disk_full" {
		t.Fatalf("run_command at 2 GiB free of 400 GiB under defaults: status=%d body=%v", resp.StatusCode, refusal)
	}
}

func TestLowDiskSystemAlertIsExposedReadOnlyInInbox(t *testing.T) {
	f := newFixture(t)
	f.seed()
	recordDiskWatch(t, f, "/Volumes/Test", f.project.Folder, 5<<30, 100<<30, false, time.Now())
	resp := f.request(http.MethodGet, "/api/inbox", nil, false)
	defer resp.Body.Close()
	var items []struct {
		Kind          string `json:"kind"`
		Subtype       string `json:"subtype"`
		CanDecide     bool   `json:"can_decide"`
		RoomLifecycle string `json:"room_lifecycle"`
		Question      string `json:"question"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&items); err != nil || resp.StatusCode != 200 {
		t.Fatalf("inbox: %d %v", resp.StatusCode, err)
	}
	if len(items) != 1 || items[0].Kind != "system_alert" || items[0].Subtype != "disk_space_low" || items[0].CanDecide ||
		items[0].RoomLifecycle != "open" || items[0].Question == "" {
		t.Fatalf("inbox entries=%+v", items)
	}
}
