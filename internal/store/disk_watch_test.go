package store

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/freespace"
)

func TestDiskSettingsDefaultAndOverride(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	ctx := context.Background()
	got, err := s.DiskSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := DiskSettings{NoticeUsedPercent: 85, NoticeFreeBytes: int64(10) << 30, RefusalUsedPercent: 95, RefusalFreeBytes: int64(3) << 30}
	if got != want {
		t.Fatalf("default settings = %+v, want %+v", got, want)
	}
	override := DiskSettings{NoticeUsedPercent: 70, NoticeFreeBytes: int64(20) << 30, RefusalUsedPercent: 90, RefusalFreeBytes: int64(5) << 30}
	if err := s.SetDiskSettings(ctx, override); err != nil {
		t.Fatal(err)
	}
	if got, err := s.DiskSettings(ctx); err != nil || got != override {
		t.Fatalf("override settings = %+v %v, want %+v", got, err, override)
	}
	bad := override
	bad.NoticeUsedPercent = 99 // stricter than the refusal level
	if err := s.SetDiskSettings(ctx, bad); !errors.Is(err, ErrInvalidDiskSettings) {
		t.Fatalf("stricter notice accepted: %v", err)
	}
	if got, _ := s.DiskSettings(ctx); got != override {
		t.Fatalf("rejected settings changed the stored ones: %+v", got)
	}
	if _, err := s.db.Exec(`UPDATE global_setting SET value='abc' WHERE key=?`, DiskNoticeUsedPercentKey); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.DiskSettings(ctx); got.NoticeUsedPercent != DefaultDiskSettings().NoticeUsedPercent {
		t.Fatalf("corrupt percent read as %+v, want default notice percent", got)
	}
}

func TestDiskUsageDefaultsToRoomyTestVolume(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	usage, err := s.diskUsage()
	if err != nil || usage != freespace.RoomyTestVolume() {
		t.Fatalf("diskUsage in a test = %+v err=%v, want the roomy test volume %+v", usage, err, freespace.RoomyTestVolume())
	}
}

func TestDiskNoticeAnnouncesOnceUntilLevelDropsAndRises(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	ctx := context.Background()
	project, home, _ := fixture(t, s)
	if _, err := s.db.Exec(`INSERT INTO machine(id,name,key_hash,approved,is_host,last_seen) VALUES ('mch_disk','mac-one','hash',1,0,?)`, timestamp()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO project_machine_folder(project_id,machine_id,folder) VALUES (?,'mch_disk',?)`, project.ID, project.Folder); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	report := func(volume string, free, total int64) {
		t.Helper()
		if err := s.RecordMachineDiskReport(ctx, "mch_disk", DiskWatchReport{
			ObservedAt: now.Format(time.RFC3339),
			Volumes: []DiskWatchVolume{{Volume: volume, FreeBytes: free, TotalBytes: total, Roots: []string{project.Folder},
				Worktrees: []DiskWorktree{{Name: "room_1-a", Bytes: 3 << 30}, {Name: "room_2-b", Bytes: 1 << 30}}}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	notices := func() int {
		t.Helper()
		var n int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM message WHERE room_id=? AND author_kind='system' AND body LIKE 'Disk space is low%'`, home.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	events := func() int {
		t.Helper()
		var n int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='disk_space_low' AND payload_json LIKE '%"machine_id":"mch_disk"%'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// Absolute notice threshold only: 9 GiB free of 50 GiB is 82% used, below 85%, but free is under 10 GiB.
	report("/data", 9<<30, 50<<30)
	if notices() != 1 || events() != 1 {
		t.Fatalf("first low reading: notices=%d events=%d, want one of each", notices(), events())
	}
	var body string
	if err := s.db.QueryRow(`SELECT body FROM message WHERE room_id=? AND author_kind='system' ORDER BY created_at DESC LIMIT 1`, home.ID).Scan(&body); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"mac-one", "/data", "room_1-a", "3.0 GiB", "room_2-b", "Health"} {
		if !strings.Contains(body, want) {
			t.Fatalf("notice %q misses %q", body, want)
		}
	}
	// Same reading again, as after a supervisor restart: the persisted bit suppresses a second notice.
	report("/data", 8<<30, 50<<30)
	if notices() != 1 || events() != 1 {
		t.Fatalf("repeated low reading: notices=%d events=%d, want one of each", notices(), events())
	}
	// Below the notice level re-arms; nothing is announced while below.
	report("/data", 30<<30, 50<<30)
	if notices() != 1 || events() != 1 {
		t.Fatalf("reading below notice level announced: notices=%d events=%d", notices(), events())
	}
	// Rising above again announces once more (percent refusal-level notice here).
	report("/data", 4<<30, 100<<30)
	if notices() != 2 || events() != 2 {
		t.Fatalf("rising edge again: notices=%d events=%d, want two", notices(), events())
	}
	stored, err := s.MachineDiskVolumes(ctx, "mch_disk", now)
	if err != nil || len(stored) != 1 || !stored[0].Notice || stored[0].Stale {
		t.Fatalf("stored volume = %+v err=%v", stored, err)
	}
	if stale, err := s.MachineDiskVolumes(ctx, "mch_disk", now.Add(DiskSnapshotMaxAge+time.Minute)); err != nil || len(stale) != 1 || !stale[0].Stale {
		t.Fatalf("stale volume = %+v err=%v", stale, err)
	}
}

func TestDiskNoticeSharedVolumeOncePerMachine(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	ctx := context.Background()
	project, home, _ := fixture(t, s)
	if _, err := s.db.Exec(`INSERT INTO machine(id,name,key_hash,approved,is_host,last_seen) VALUES ('mch_disk2','mac-two','hash',1,0,?)`, timestamp()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO project_machine_folder(project_id,machine_id,folder) VALUES (?,'mch_disk2',?)`, project.ID, project.Folder); err != nil {
		t.Fatal(err)
	}
	// Two roots on one shared volume are one volume entry and one owner event.
	if err := s.RecordMachineDiskReport(ctx, "mch_disk2", DiskWatchReport{ObservedAt: time.Now().UTC().Format(time.RFC3339),
		Volumes: []DiskWatchVolume{{Volume: "/shared", FreeBytes: 1 << 30, TotalBytes: 100 << 30,
			Roots: []string{project.Folder, project.Folder + "/.aimebu/worktrees"}}}}); err != nil {
		t.Fatal(err)
	}
	var notices, events int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM message WHERE room_id=? AND author_kind='system' AND body LIKE 'Disk space is low%'`, home.ID).Scan(&notices); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='disk_space_low'`).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if notices != 1 || events != 1 {
		t.Fatalf("shared volume roots: notices=%d events=%d, want one each", notices, events)
	}
	volumes, err := s.MachineDiskVolumes(ctx, "mch_disk2", time.Now())
	if err != nil || len(volumes) != 1 || len(volumes[0].Roots) != 2 {
		t.Fatalf("volumes = %+v err=%v", volumes, err)
	}
}

func TestDiskFullCardAndResumeUseTheAgentMachinesVolume(t *testing.T) {
	t.Parallel()
	s, f, owner, _ := workerRecoveryFixture(t)
	ctx := context.Background()
	checkout, err := s.AgentCheckoutPath(ctx, f.agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	var machineName string
	if err := s.db.QueryRow(`SELECT name FROM machine WHERE id=?`, f.agent.MachineID).Scan(&machineName); err != nil {
		t.Fatal(err)
	}
	report := func(free int64, observed time.Time) {
		t.Helper()
		if err := s.RecordMachineDiskReport(ctx, f.agent.MachineID, DiskWatchReport{ObservedAt: observed.UTC().Format(time.RFC3339),
			Volumes: []DiskWatchVolume{{Volume: "/remote-disk", FreeBytes: free, TotalBytes: 100 << 30, Roots: []string{f.project.Folder, filepath.Dir(checkout)}}}}); err != nil {
			t.Fatal(err)
		}
	}
	report(1<<30, time.Now())
	s.diskVolume = func(string) (freespace.Usage, error) {
		return freespace.Usage{Volume: "/host-data", FreeBytes: 90 << 30, TotalBytes: 100 << 30}, nil
	}
	if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, adapter.ExitInfo{ExitCode: 1, ErrorEvent: "write failed: " + syscall.ENOSPC.Error()}); err != nil {
		t.Fatal(err)
	}
	items, err := s.InboxForUser(ctx, owner)
	if err != nil || len(items) != 1 {
		t.Fatalf("human inbox=%+v err=%v", items, err)
	}
	for _, want := range []string{"/remote-disk", machineName, "Health"} {
		if !strings.Contains(items[0].Question, want) {
			t.Fatalf("card question %q misses %q", items[0].Question, want)
		}
	}
	if _, _, err := s.DecideRecovery(ctx, items[0].ID, owner, "machine-resume", "resume", int(items[0].Rev)); err == nil {
		t.Fatal("resume on the agent machine's full volume was taken")
	} else {
		var refused *DiskFullRefusalError
		if !errors.As(err, &refused) || !strings.Contains(err.Error(), "/remote-disk") || !strings.Contains(err.Error(), machineName) {
			t.Fatalf("resume err = %v, want refusal naming the machine volume", err)
		}
	}
	// A stale machine snapshot is unknown and never blocks the Resume.
	report(1<<30, time.Now().Add(-DiskSnapshotMaxAge-time.Minute))
	decision, _, err := s.DecideRecovery(ctx, items[0].ID, owner, "machine-resume", "resume", int(items[0].Rev))
	if err != nil || decision.TurnID == "" {
		t.Fatalf("resume with stale snapshot: %+v %v", decision, err)
	}
}

func TestDiskFullResumeReadsTheSavedRefusalThresholds(t *testing.T) {
	t.Parallel()
	s, f, owner, _ := workerRecoveryFixture(t)
	ctx := context.Background()
	if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, adapter.ExitInfo{ExitCode: 1, ErrorEvent: "write failed: " + syscall.ENOSPC.Error()}); err != nil {
		t.Fatal(err)
	}
	items, err := s.InboxForUser(ctx, owner)
	if err != nil || len(items) != 1 {
		t.Fatalf("human inbox=%+v err=%v", items, err)
	}
	// 60% used of 100 GiB with 40 GiB free: far below the default refusal level, but above a saved refusal level of 50%.
	saved := DiskSettings{NoticeUsedPercent: 40, NoticeFreeBytes: int64(50) << 30, RefusalUsedPercent: 50, RefusalFreeBytes: int64(5) << 30}
	saved.NoticeFreeBytes = int64(45) << 30
	if err := s.SetDiskSettings(ctx, saved); err != nil {
		t.Fatal(err)
	}
	s.diskVolume = func(string) (freespace.Usage, error) {
		return freespace.Usage{Volume: "/data", FreeBytes: 40 << 30, TotalBytes: 100 << 30}, nil
	}
	if _, _, err := s.DecideRecovery(ctx, items[0].ID, owner, "settings-resume", "resume", int(items[0].Rev)); err == nil {
		t.Fatal("resume ignored the saved refusal setting")
	} else if !strings.Contains(err.Error(), "50%") {
		t.Fatalf("refusal %q does not name the saved percent level", err.Error())
	}
}
