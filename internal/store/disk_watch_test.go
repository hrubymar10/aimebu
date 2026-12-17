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
	want := DefaultDiskSettings()
	if got != want || want.Notice != (freespace.Threshold{Unit: freespace.UnitPercentUsed, Value: 85}) ||
		want.Refusal != (freespace.Threshold{Unit: freespace.UnitGiBFree, Value: 3}) {
		t.Fatalf("default settings = %+v, want %+v", got, want)
	}
	override := DiskSettings{
		Notice:  freespace.Threshold{Unit: freespace.UnitPercentUsed, Value: 70},
		Refusal: freespace.Threshold{Unit: freespace.UnitGiBFree, Value: 2.5},
	}
	if err := s.SetDiskSettings(ctx, override); err != nil {
		t.Fatal(err)
	}
	if got, err := s.DiskSettings(ctx); err != nil || got != override {
		t.Fatalf("override settings = %+v %v, want %+v", got, err, override)
	}
	for _, bad := range []DiskSettings{
		{Notice: freespace.Threshold{Unit: freespace.UnitPercentUsed, Value: 90}, Refusal: freespace.Threshold{Unit: freespace.UnitPercentUsed, Value: 90}},
		{Notice: freespace.Threshold{Unit: freespace.UnitPercentUsed, Value: 96}, Refusal: freespace.Threshold{Unit: freespace.UnitPercentUsed, Value: 95}},
		{Notice: freespace.Threshold{Unit: freespace.UnitGiBFree, Value: 2}, Refusal: freespace.Threshold{Unit: freespace.UnitGiBFree, Value: 3}},
		{Notice: freespace.Threshold{Unit: freespace.UnitGiBFree, Value: 3}, Refusal: freespace.Threshold{Unit: freespace.UnitGiBFree, Value: 3}},
		{Notice: freespace.Threshold{Unit: "gb_free", Value: 3}, Refusal: freespace.Threshold{Unit: freespace.UnitGiBFree, Value: 2}},
		{Notice: freespace.Threshold{Unit: freespace.UnitPercentUsed, Value: 100}, Refusal: freespace.Threshold{Unit: freespace.UnitGiBFree, Value: 2}},
	} {
		if err := s.SetDiskSettings(ctx, bad); !errors.Is(err, ErrInvalidDiskSettings) {
			t.Fatalf("invalid settings %+v accepted: %v", bad, err)
		}
	}
	if got, _ := s.DiskSettings(ctx); got != override {
		t.Fatalf("rejected settings changed the stored ones: %+v", got)
	}
	if _, err := s.db.Exec(`UPDATE global_setting SET value='abc' WHERE key=?`, DiskNoticeValueKey); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.DiskSettings(ctx); got.Notice != DefaultDiskSettings().Notice {
		t.Fatalf("corrupt notice value read as %+v, want default notice", got.Notice)
	}
	// A corrupted stored pair (valid thresholds, invalid ordering) reads as both defaults.
	if _, err := s.db.Exec(`UPDATE global_setting SET value='96' WHERE key=?`, DiskNoticeValueKey); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE global_setting SET value='percent_used' WHERE key=?`, DiskRefusalUnitKey); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE global_setting SET value='95' WHERE key=?`, DiskRefusalValueKey); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.DiskSettings(ctx); got != DefaultDiskSettings() {
		t.Fatalf("invalid stored pair read as %+v, want defaults", got)
	}
}

func TestMigration203MapsLegacyDiskThresholds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		old     map[string]string
		notice  string
		refusal string
	}{
		{
			name: "customized new-default units win ties",
			old: map[string]string{
				legacyDiskNoticeUsedPercentKey: "70", legacyDiskNoticeFreeBytesKey: "21474836480",
				legacyDiskRefusalFreeBytesKey: "5368709120", legacyDiskRefusalUsedPercentKey: "90",
			},
			notice: "percent_used", refusal: "gib_free",
		},
		{
			name: "notice falls back to free floor",
			old: map[string]string{
				legacyDiskNoticeUsedPercentKey: "85", legacyDiskNoticeFreeBytesKey: "8589934592",
				legacyDiskRefusalFreeBytesKey: "3221225472", legacyDiskRefusalUsedPercentKey: "90",
			},
			notice: "gib_free", refusal: "percent_used",
		},
		{
			name: "invalid mapped pair falls back to both defaults",
			old: map[string]string{
				legacyDiskNoticeUsedPercentKey: "96", legacyDiskNoticeFreeBytesKey: "10737418240",
				legacyDiskRefusalUsedPercentKey: "90",
			},
			notice: "percent_used", refusal: "gib_free",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := databaseAtVersion(t, filepath.Join(t.TempDir(), "m203.sqlite"), 202)
			defer db.Close()
			for key, value := range tc.old {
				if _, err := db.Exec(`INSERT INTO global_setting(key,value,updated_at) VALUES (?,?,'now')`, key, value); err != nil {
					t.Fatal(err)
				}
			}
			ctx := context.Background()
			if err := migrateUpTo(ctx, db, 203); err != nil {
				t.Fatal(err)
			}
			oldRows := 0
			if err := db.QueryRow(`SELECT COUNT(*) FROM global_setting WHERE key IN (?,?,?,?)`,
				legacyDiskNoticeUsedPercentKey, legacyDiskNoticeFreeBytesKey, legacyDiskRefusalUsedPercentKey, legacyDiskRefusalFreeBytesKey).Scan(&oldRows); err != nil || oldRows != 0 {
				t.Fatalf("legacy keys left=%d err=%v", oldRows, err)
			}
			var noticeUnit, noticeValue, refusalUnit, refusalValue string
			if err := db.QueryRow(`SELECT value FROM global_setting WHERE key=?`, DiskNoticeUnitKey).Scan(&noticeUnit); err != nil {
				t.Fatal(err)
			}
			if err := db.QueryRow(`SELECT value FROM global_setting WHERE key=?`, DiskNoticeValueKey).Scan(&noticeValue); err != nil {
				t.Fatal(err)
			}
			if err := db.QueryRow(`SELECT value FROM global_setting WHERE key=?`, DiskRefusalUnitKey).Scan(&refusalUnit); err != nil {
				t.Fatal(err)
			}
			if err := db.QueryRow(`SELECT value FROM global_setting WHERE key=?`, DiskRefusalValueKey).Scan(&refusalValue); err != nil {
				t.Fatal(err)
			}
			if noticeUnit != tc.notice || refusalUnit != tc.refusal {
				t.Fatalf("mapped units notice=%q refusal=%q, want %q and %q", noticeUnit, refusalUnit, tc.notice, tc.refusal)
			}
			switch tc.name {
			case "customized new-default units win ties":
				if noticeValue != "70" || refusalValue != "5" {
					t.Fatalf("mapped values notice=%q refusal=%q, want 70 and 5", noticeValue, refusalValue)
				}
			case "notice falls back to free floor":
				if noticeValue != "8" || refusalValue != "90" {
					t.Fatalf("mapped values notice=%q refusal=%q, want 8 and 90", noticeValue, refusalValue)
				}
			case "invalid mapped pair falls back to both defaults":
				if noticeValue != "85" || refusalValue != "3" {
					t.Fatalf("fallback values notice=%q refusal=%q, want defaults 85 and 3", noticeValue, refusalValue)
				}
			}
		})
	}
}

func TestMigration203WithoutLegacyKeysLeavesSettingsUnset(t *testing.T) {
	t.Parallel()
	db := databaseAtVersion(t, filepath.Join(t.TempDir(), "m203-empty.sqlite"), 202)
	defer db.Close()
	ctx := context.Background()
	if err := migrateUpTo(ctx, db, 203); err != nil {
		t.Fatal(err)
	}
	newRows := 0
	if err := db.QueryRow(`SELECT COUNT(*) FROM global_setting WHERE key IN (?,?,?,?)`,
		DiskNoticeUnitKey, DiskNoticeValueKey, DiskRefusalUnitKey, DiskRefusalValueKey).Scan(&newRows); err != nil || newRows != 0 {
		t.Fatalf("new setting rows=%d err=%v, want none written", newRows, err)
	}
	got, err := diskSettingsQuery(ctx, db)
	if err != nil || got != DefaultDiskSettings() {
		t.Fatalf("settings=%+v err=%v, want defaults", got, err)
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
	// Default notice is percent_used: 7 GiB free of 50 GiB is 86% used.
	report("/data", 7<<30, 50<<30)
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
	report("/data", 6<<30, 50<<30)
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

func TestDiskNoticeUsesTheSavedThresholdUnit(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	ctx := context.Background()
	if err := s.SetDiskSettings(ctx, DiskSettings{
		Notice:  freespace.Threshold{Unit: freespace.UnitGiBFree, Value: 10},
		Refusal: freespace.Threshold{Unit: freespace.UnitGiBFree, Value: 4},
	}); err != nil {
		t.Fatal(err)
	}
	report := func(free int64) {
		t.Helper()
		if err := s.RecordMachineDiskReport(ctx, "mch_disk3", DiskWatchReport{ObservedAt: time.Now().UTC().Format(time.RFC3339),
			Volumes: []DiskWatchVolume{{Volume: "/data", FreeBytes: free, TotalBytes: 50 << 30}}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(`INSERT INTO machine(id,name,key_hash,approved,is_host,last_seen) VALUES ('mch_disk3','mac-three','hash',1,0,?)`, timestamp()); err != nil {
		t.Fatal(err)
	}
	report(11 << 30)
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='disk_space_low'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("11 GiB free is below the saved 10 GiB notice, got %d notices", n)
	}
	report(9 << 30)
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='disk_space_low'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("9 GiB free is at or below the saved 10 GiB notice, got %d notices", n)
	}
	var payload string
	if err := s.db.QueryRow(`SELECT payload_json FROM event WHERE kind='disk_space_low'`).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"notice":{"unit":"gib_free","value":10}`, `"used_percent":82`} {
		if !strings.Contains(payload, want) {
			t.Fatalf("payload %q misses %q", payload, want)
		}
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
	saved := DiskSettings{
		Notice:  freespace.Threshold{Unit: freespace.UnitPercentUsed, Value: 40},
		Refusal: freespace.Threshold{Unit: freespace.UnitPercentUsed, Value: 50},
	}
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

// The disk-space line is a system notice in every affected project's home room: it stays in history and counts as unread,
// but it must not move the home room's activity, which stays at the newest message a person or agent wrote.
func TestDiskNoticeDoesNotMoveRoomActivity(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	ctx := context.Background()
	project, home, _ := fixture(t, s)
	if _, err := s.db.Exec(`INSERT INTO machine(id,name,key_hash,approved,is_host,last_seen) VALUES ('mch_diskact','mac-one','hash',1,0,?)`, timestamp()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO project_machine_folder(project_id,machine_id,folder) VALUES (?,'mch_diskact',?)`, project.ID, project.Folder); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertMessage(ctx, Message{RoomID: home.ID, AuthorKind: "user", AuthorID: "usr_test", Body: "said something"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE message SET created_at='2026-01-02T00:00:00.000Z' WHERE room_id=?`, home.ID); err != nil {
		t.Fatal(err)
	}
	// Default notice is percent_used: 7 GiB free of 50 GiB is 86% used.
	if err := s.RecordMachineDiskReport(ctx, "mch_diskact", DiskWatchReport{
		ObservedAt: time.Now().UTC().Format(time.RFC3339),
		Volumes: []DiskWatchVolume{{Volume: "/data", FreeBytes: 7 << 30, TotalBytes: 50 << 30, Roots: []string{project.Folder},
			Worktrees: []DiskWorktree{{Name: "room_1-a", Bytes: 3 << 30}}}},
	}); err != nil {
		t.Fatal(err)
	}
	var notices int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM message WHERE room_id=? AND author_kind='system' AND body LIKE 'Disk space is low%'`, home.ID).Scan(&notices); err != nil {
		t.Fatal(err)
	}
	if notices != 1 {
		t.Fatalf("notices=%d, want one", notices)
	}
	rooms, err := s.RoomsForProject(ctx, project.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, room := range rooms {
		if room.ID == home.ID && room.LastActivityAt != "2026-01-02T00:00:00.000Z" {
			t.Fatalf("the disk notice moved the home room's activity to %q", room.LastActivityAt)
		}
	}
}
