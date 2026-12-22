package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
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
	// The global pair is fixed: even keys hand-written into global_setting do
	// not change what DiskSettings reports (migration 225 deletes them, and
	// nothing writes them any more).
	for key, value := range map[string]string{
		DiskNoticeUnitKey: "percent_used", DiskNoticeValueKey: "70",
		DiskRefusalUnitKey: "gib_free", DiskRefusalValueKey: "4",
	} {
		if _, err := s.db.Exec(`INSERT INTO global_setting(key,value,updated_at) VALUES (?,?,?)`, key, value, timestamp()); err != nil {
			t.Fatal(err)
		}
	}
	if got, _ := s.DiskSettings(ctx); got != want {
		t.Fatalf("stored keys changed the read: %+v, want the fixed defaults %+v", got, want)
	}
	// An invalid override pair is rejected and changes nothing.
	override := DiskOverride{MachineID: "mch_x", Volume: "/Volumes/Ext", Notice: freespace.Threshold{Unit: freespace.UnitPercentUsed, Value: 60}, Refusal: freespace.Threshold{Unit: freespace.UnitPercentUsed, Value: 75}}
	if _, err := s.db.Exec(`INSERT INTO machine(id,name,key_hash,approved,is_host,last_seen) VALUES ('mch_x','Box','hash',1,0,?)`, timestamp()); err != nil {
		t.Fatal(err)
	}
	if err := s.SetDiskOverrides(ctx, []DiskOverride{override}); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []DiskOverride{
		{MachineID: "mch_x", Volume: "/Volumes/Ext", Notice: freespace.Threshold{Unit: freespace.UnitPercentUsed, Value: 90}, Refusal: freespace.Threshold{Unit: freespace.UnitPercentUsed, Value: 90}},
		{MachineID: "mch_x", Volume: "/Volumes/Ext", Notice: freespace.Threshold{Unit: freespace.UnitPercentUsed, Value: 96}, Refusal: freespace.Threshold{Unit: freespace.UnitPercentUsed, Value: 95}},
		{MachineID: "mch_x", Volume: "/Volumes/Ext", Notice: freespace.Threshold{Unit: freespace.UnitGiBFree, Value: 2}, Refusal: freespace.Threshold{Unit: freespace.UnitGiBFree, Value: 3}},
		{MachineID: "mch_x", Volume: "/Volumes/Ext", Notice: freespace.Threshold{Unit: "gb_free", Value: 3}, Refusal: freespace.Threshold{Unit: freespace.UnitGiBFree, Value: 2}},
		{MachineID: "mch_x", Volume: "/Volumes/Ext", Notice: freespace.Threshold{Unit: freespace.UnitPercentUsed, Value: 100}, Refusal: freespace.Threshold{Unit: freespace.UnitGiBFree, Value: 2}},
		{MachineID: "", Volume: "/Volumes/Ext", Notice: freespace.DefaultNoticeThreshold(), Refusal: freespace.DefaultRefusalThreshold()},
		{MachineID: "mch_missing", Volume: "/Volumes/Ext", Notice: freespace.DefaultNoticeThreshold(), Refusal: freespace.DefaultRefusalThreshold()},
	} {
		if err := s.SetDiskOverrides(ctx, []DiskOverride{bad}); !errors.Is(err, ErrInvalidDiskSettings) {
			t.Fatalf("invalid override %+v accepted: %v", bad, err)
		}
	}
	got2, err := s.DiskOverrides(ctx)
	if err != nil || len(got2) != 1 || got2[0] != override {
		t.Fatalf("overrides after rejected saves = %+v %v, want %+v", got2, err, override)
	}
}

func TestDiskOverridesPerMachineVolume(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	ctx := context.Background()
	if _, err := s.db.Exec(`INSERT INTO machine(id,name,key_hash,approved,is_host,last_seen) VALUES ('mch_ov','Box','hash',1,0,?),('mch_ov2','Other','hash',1,0,?)`, timestamp(), timestamp()); err != nil {
		t.Fatal(err)
	}
	override := DiskOverride{MachineID: "mch_ov", Volume: "/Volumes/Ext/", Notice: freespace.Threshold{Unit: freespace.UnitPercentUsed, Value: 60}, Refusal: freespace.Threshold{Unit: freespace.UnitPercentUsed, Value: 75}}
	if err := s.SetDiskOverrides(ctx, []DiskOverride{override}); err != nil {
		t.Fatal(err)
	}
	got, err := s.DiskOverrides(ctx)
	if err != nil || len(got) != 1 || got[0].MachineID != "mch_ov" || got[0].Volume != "/Volumes/Ext" || got[0].Notice.Value != 60 || got[0].Refusal.Value != 75 {
		t.Fatalf("DiskOverrides = %+v %v", got, err)
	}
	if got, err := s.EffectiveDiskSettings(ctx, "mch_ov", "/Volumes/Ext"); err != nil || got != (DiskSettings{Notice: override.Notice, Refusal: override.Refusal}) {
		t.Fatalf("overridden effective settings = %+v %v", got, err)
	}
	if got, err := s.EffectiveDiskSettings(ctx, "mch_ov", "/Volumes/Other"); err != nil || got != DefaultDiskSettings() {
		t.Fatalf("inherited effective settings = %+v %v, want the fixed defaults %+v", got, err, DefaultDiskSettings())
	}
	if got, err := s.EffectiveDiskSettings(ctx, "mch_ov2", "/Volumes/Ext"); err != nil || got != DefaultDiskSettings() {
		t.Fatalf("other machine effective settings = %+v %v, want the fixed defaults %+v", got, err, DefaultDiskSettings())
	}
	for _, bad := range []struct {
		name      string
		overrides []DiskOverride
	}{
		{"invalid pair", []DiskOverride{{MachineID: "mch_ov", Volume: "/Volumes/Ext", Notice: freespace.Threshold{Unit: freespace.UnitPercentUsed, Value: 90}, Refusal: freespace.Threshold{Unit: freespace.UnitPercentUsed, Value: 80}}}},
		{"duplicate canonical volume", []DiskOverride{override, override}},
		{"unknown machine", []DiskOverride{{MachineID: "mch_missing", Volume: "/Volumes/Ext", Notice: freespace.DefaultNoticeThreshold(), Refusal: freespace.DefaultRefusalThreshold()}}},
	} {
		if err := s.SetDiskOverrides(ctx, bad.overrides); !errors.Is(err, ErrInvalidDiskSettings) {
			t.Fatalf("%s: error=%v, want ErrInvalidDiskSettings", bad.name, err)
		}
		if got, _ := s.DiskOverrides(ctx); len(got) != 1 || got[0].Volume != "/Volumes/Ext" || got[0].Notice.Value != 60 {
			t.Fatalf("%s changed stored overrides: %+v", bad.name, got)
		}
	}
	// An override whose volume stops reporting is kept, not silently deleted.
	now := time.Now().UTC().Format(time.RFC3339)
	if err := s.RecordMachineDiskReport(ctx, "mch_ov", DiskWatchReport{ObservedAt: now, Volumes: []DiskWatchVolume{{Volume: "/Volumes/New", FreeBytes: 50 << 30, TotalBytes: 100 << 30}}}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.DiskOverrides(ctx); len(got) != 1 || got[0].Volume != "/Volumes/Ext" {
		t.Fatalf("override disappeared after a report without its volume: %+v", got)
	}
	if err := s.RevokeMachine(ctx, "mch_ov"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.DiskOverrides(ctx); len(got) != 0 {
		t.Fatalf("revoking the machine left overrides: %+v", got)
	}
	if got, _ := s.EffectiveDiskSettings(ctx, "mch_ov", "/Volumes/Ext"); got != DefaultDiskSettings() {
		t.Fatalf("after revoke effective settings = %+v, want the fixed defaults %+v", got, DefaultDiskSettings())
	}
}

func TestDiskReportUsesPerVolumeOverrideForNotices(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	ctx := context.Background()
	project, home, _ := fixture(t, s)
	if _, err := s.db.Exec(`INSERT INTO machine(id,name,key_hash,approved,is_host,last_seen) VALUES ('mch_ovn','Box','hash',1,0,?)`, timestamp()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO project_machine_folder(project_id,machine_id,folder) VALUES (?,'mch_ovn',?)`, project.ID, project.Folder); err != nil {
		t.Fatal(err)
	}
	override := DiskOverride{MachineID: "mch_ovn", Volume: "/Volumes/Strict", Notice: freespace.Threshold{Unit: freespace.UnitPercentUsed, Value: 40}, Refusal: freespace.Threshold{Unit: freespace.UnitPercentUsed, Value: 60}}
	if err := s.SetDiskOverrides(ctx, []DiskOverride{override}); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordMachineDiskReport(ctx, "mch_ovn", DiskWatchReport{ObservedAt: time.Now().UTC().Format(time.RFC3339), Volumes: []DiskWatchVolume{
		{Volume: "/Volumes/Strict", FreeBytes: 50 << 30, TotalBytes: 100 << 30, Roots: []string{project.Folder}},
		{Volume: "/Volumes/Relaxed", FreeBytes: 50 << 30, TotalBytes: 100 << 30, Roots: []string{project.Folder}},
	}}); err != nil {
		t.Fatal(err)
	}
	var noticeRows int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM machine_disk_notice WHERE machine_id='mch_ovn' AND volume='/Volumes/Strict'`).Scan(&noticeRows); err != nil || noticeRows != 1 {
		t.Fatalf("strict volume notice rows=%d err=%v, want 1", noticeRows, err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM machine_disk_notice WHERE machine_id='mch_ovn' AND volume='/Volumes/Relaxed'`).Scan(&noticeRows); err != nil || noticeRows != 0 {
		t.Fatalf("relaxed volume notice rows=%d err=%v, want 0", noticeRows, err)
	}
	var notices int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM message WHERE room_id=? AND author_kind='system' AND body LIKE 'Disk space is low%'`, home.ID).Scan(&notices); err != nil || notices != 1 {
		t.Fatalf("notice messages=%d err=%v, want 1", notices, err)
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
}

// seedKnownVolumes gives a version-224 database one machine with two reported
// volumes, one of which already carries an override.
func seedKnownVolumes(t *testing.T, db *sql.DB) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO machine(id,name,key_hash,approved,is_host,last_seen) VALUES ('mch_mig','Box','hash',1,0,'now')`); err != nil {
		t.Fatal(err)
	}
	for _, volume := range []string{"/Volumes/Free", "/Volumes/Tuned"} {
		if _, err := db.Exec(`INSERT INTO machine_disk_volume(machine_id,volume,free_bytes,total_bytes,observed_at) VALUES ('mch_mig',?,?,?,'now')`,
			volume, 50<<30, 100<<30); err != nil {
			t.Fatal(err)
		}
	}
	// The /Volumes/Tuned override deliberately differs from any global pair the
	// migration tests seed, so a surviving row proves the NOT EXISTS guard kept
	// the stored override instead of overwriting it with the converted pair.
	if _, err := db.Exec(`INSERT INTO machine_disk_threshold(machine_id,volume,notice_unit,notice_value,refusal_unit,refusal_value,updated_at)
		VALUES ('mch_mig','/Volumes/Tuned','percent_used','60','gib_free','5','now')`); err != nil {
		t.Fatal(err)
	}
}

func TestMigration225MovesCustomDefaultsIntoOverrides(t *testing.T) {
	t.Parallel()
	db := databaseAtVersion(t, filepath.Join(t.TempDir(), "m225-custom.sqlite"), 224)
	defer db.Close()
	seedKnownVolumes(t, db)
	for key, value := range map[string]string{
		DiskNoticeUnitKey: "percent_used", DiskNoticeValueKey: "70",
		DiskRefusalUnitKey: "percent_used", DiskRefusalValueKey: "90",
	} {
		if _, err := db.Exec(`INSERT INTO global_setting(key,value,updated_at) VALUES (?,?,?)`, key, value, "now"); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	if err := migrateUpTo(ctx, db, 225); err != nil {
		t.Fatal(err)
	}
	left := 0
	if err := db.QueryRow(`SELECT COUNT(*) FROM global_setting WHERE key IN (?,?,?,?,?,?,?,?)`,
		DiskNoticeUnitKey, DiskNoticeValueKey, DiskRefusalUnitKey, DiskRefusalValueKey,
		legacyDiskNoticeUsedPercentKey, legacyDiskNoticeFreeBytesKey, legacyDiskRefusalUsedPercentKey, legacyDiskRefusalFreeBytesKey).Scan(&left); err != nil || left != 0 {
		t.Fatalf("global disk keys left=%d err=%v, want none", left, err)
	}
	rows, err := db.Query(`SELECT machine_id,volume,notice_unit,notice_value,refusal_unit,refusal_value FROM machine_disk_threshold ORDER BY volume`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type row struct {
		machine, volume, noticeUnit, noticeValue, refusalUnit, refusalValue string
	}
	var got []row
	for rows.Next() {
		var item row
		if err := rows.Scan(&item.machine, &item.volume, &item.noticeUnit, &item.noticeValue, &item.refusalUnit, &item.refusalValue); err != nil {
			t.Fatal(err)
		}
		got = append(got, item)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := []row{
		{"mch_mig", "/Volumes/Free", "percent_used", "70", "percent_used", "90"},
		{"mch_mig", "/Volumes/Tuned", "percent_used", "60", "gib_free", "5"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("overrides after migration = %+v, want %+v", got, want)
	}
}

func TestMigration225DropsDefaultKeysWithoutOverrides(t *testing.T) {
	t.Parallel()
	db := databaseAtVersion(t, filepath.Join(t.TempDir(), "m225-default.sqlite"), 224)
	defer db.Close()
	seedKnownVolumes(t, db)
	for key, value := range map[string]string{
		DiskNoticeUnitKey: "percent_used", DiskNoticeValueKey: "85",
		DiskRefusalUnitKey: "gib_free", DiskRefusalValueKey: "3",
	} {
		if _, err := db.Exec(`INSERT INTO global_setting(key,value,updated_at) VALUES (?,?,?)`, key, value, "now"); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	if err := migrateUpTo(ctx, db, 225); err != nil {
		t.Fatal(err)
	}
	left := 0
	if err := db.QueryRow(`SELECT COUNT(*) FROM global_setting WHERE key LIKE 'disk.%'`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("global disk keys left=%d err=%v, want none", left, err)
	}
	rows := 0
	if err := db.QueryRow(`SELECT COUNT(*) FROM machine_disk_threshold`).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("override rows=%d err=%v, want only the pre-existing one", rows, err)
	}
}

func TestMigration225WithoutKeysChangesNothing(t *testing.T) {
	t.Parallel()
	db := databaseAtVersion(t, filepath.Join(t.TempDir(), "m225-empty.sqlite"), 224)
	defer db.Close()
	seedKnownVolumes(t, db)
	ctx := context.Background()
	if err := migrateUpTo(ctx, db, 225); err != nil {
		t.Fatal(err)
	}
	rows := 0
	if err := db.QueryRow(`SELECT COUNT(*) FROM machine_disk_threshold`).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("override rows=%d err=%v, want only the pre-existing one", rows, err)
	}
}

func TestMigration225DropsAnInvalidPairWithoutOverrides(t *testing.T) {
	t.Parallel()
	db := databaseAtVersion(t, filepath.Join(t.TempDir(), "m225-invalid.sqlite"), 224)
	defer db.Close()
	seedKnownVolumes(t, db)
	for key, value := range map[string]string{
		DiskNoticeUnitKey: "percent_used", DiskNoticeValueKey: "96",
		DiskRefusalUnitKey: "percent_used", DiskRefusalValueKey: "90",
	} {
		if _, err := db.Exec(`INSERT INTO global_setting(key,value,updated_at) VALUES (?,?,?)`, key, value, "now"); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	if err := migrateUpTo(ctx, db, 225); err != nil {
		t.Fatal(err)
	}
	left := 0
	if err := db.QueryRow(`SELECT COUNT(*) FROM global_setting WHERE key LIKE 'disk.%'`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("global disk keys left=%d err=%v, want none", left, err)
	}
	rows := 0
	if err := db.QueryRow(`SELECT COUNT(*) FROM machine_disk_threshold`).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("override rows=%d err=%v, want only the pre-existing one", rows, err)
	}
}

func TestMigration225HalfPairIsDropped(t *testing.T) {
	t.Parallel()
	db := databaseAtVersion(t, filepath.Join(t.TempDir(), "m225-half.sqlite"), 224)
	defer db.Close()
	seedKnownVolumes(t, db)
	for key, value := range map[string]string{
		DiskNoticeUnitKey: "percent_used", DiskNoticeValueKey: "75",
	} {
		if _, err := db.Exec(`INSERT INTO global_setting(key,value,updated_at) VALUES (?,?,?)`, key, value, "now"); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	if err := migrateUpTo(ctx, db, 225); err != nil {
		t.Fatal(err)
	}
	left := 0
	if err := db.QueryRow(`SELECT COUNT(*) FROM global_setting WHERE key LIKE 'disk.%'`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("global disk keys left=%d err=%v, want none", left, err)
	}
	rows := 0
	if err := db.QueryRow(`SELECT COUNT(*) FROM machine_disk_threshold`).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("override rows=%d err=%v, want only the pre-existing one", rows, err)
	}
}

func TestMigration225CustomisedPairWithoutVolumesInsertsNothing(t *testing.T) {
	t.Parallel()
	db := databaseAtVersion(t, filepath.Join(t.TempDir(), "m225-novolumes.sqlite"), 224)
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO machine(id,name,key_hash,approved,is_host,last_seen) VALUES ('mch_mig','Box','hash',1,0,'now')`); err != nil {
		t.Fatal(err)
	}
	for key, value := range map[string]string{
		DiskNoticeUnitKey: "percent_used", DiskNoticeValueKey: "70",
		DiskRefusalUnitKey: "percent_used", DiskRefusalValueKey: "90",
	} {
		if _, err := db.Exec(`INSERT INTO global_setting(key,value,updated_at) VALUES (?,?,?)`, key, value, "now"); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	if err := migrateUpTo(ctx, db, 225); err != nil {
		t.Fatal(err)
	}
	left := 0
	if err := db.QueryRow(`SELECT COUNT(*) FROM global_setting WHERE key LIKE 'disk.%'`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("global disk keys left=%d err=%v, want none", left, err)
	}
	rows := 0
	if err := db.QueryRow(`SELECT COUNT(*) FROM machine_disk_threshold`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("override rows=%d err=%v, want none with no machine_disk_volume rows", rows, err)
	}
}

func TestMigration225MapsLegacyKeysToo(t *testing.T) {
	t.Parallel()
	db := databaseAtVersion(t, filepath.Join(t.TempDir(), "m225-legacy.sqlite"), 224)
	defer db.Close()
	seedKnownVolumes(t, db)
	if _, err := db.Exec(`INSERT INTO global_setting(key,value,updated_at) VALUES (?,?,'now')`, legacyDiskNoticeUsedPercentKey, "70"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO global_setting(key,value,updated_at) VALUES (?,?,'now')`, legacyDiskRefusalUsedPercentKey, "90"); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := migrateUpTo(ctx, db, 225); err != nil {
		t.Fatal(err)
	}
	left := 0
	if err := db.QueryRow(`SELECT COUNT(*) FROM global_setting WHERE key LIKE 'disk.%'`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("global disk keys left=%d err=%v, want none", left, err)
	}
	var value string
	if err := db.QueryRow(`SELECT notice_value FROM machine_disk_threshold WHERE machine_id='mch_mig' AND volume='/Volumes/Free'`).Scan(&value); err != nil || value != "70" {
		t.Fatalf("legacy notice value migrated = %q err=%v, want 70", value, err)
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
	// The saved levels live in the volume's own override now: the notice unit
	// under test is a gib_free pair on the reported /data volume.
	if _, err := s.db.Exec(`INSERT INTO machine(id,name,key_hash,approved,is_host,last_seen) VALUES ('mch_disk3','mac-three','hash',1,0,?)`, timestamp()); err != nil {
		t.Fatal(err)
	}
	if err := s.SetDiskOverrides(ctx, []DiskOverride{{
		MachineID: "mch_disk3", Volume: "/data",
		Notice:  freespace.Threshold{Unit: freespace.UnitGiBFree, Value: 10},
		Refusal: freespace.Threshold{Unit: freespace.UnitGiBFree, Value: 4},
	}}); err != nil {
		t.Fatal(err)
	}
	report := func(free int64) {
		t.Helper()
		if err := s.RecordMachineDiskReport(ctx, "mch_disk3", DiskWatchReport{ObservedAt: time.Now().UTC().Format(time.RFC3339),
			Volumes: []DiskWatchVolume{{Volume: "/data", FreeBytes: free, TotalBytes: 50 << 30}}}); err != nil {
			t.Fatal(err)
		}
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
			Volumes: []DiskWatchVolume{{Volume: "/remote-disk", Label: "Remote", FreeBytes: free, TotalBytes: 100 << 30, Roots: []string{f.project.Folder, filepath.Dir(checkout)}}}}); err != nil {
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
	if err != nil {
		t.Fatal(err)
	}
	var recovery, alert *InboxEntry
	for i := range items {
		switch items[i].Kind {
		case "recovery":
			recovery = &items[i]
		case "system_alert":
			alert = &items[i]
		}
	}
	if recovery == nil || alert == nil {
		t.Fatalf("human inbox=%+v, want the recovery card and the low-disk system alert", items)
	}
	for _, want := range []string{"Remote (/remote-disk)", machineName, "Health"} {
		if !strings.Contains(recovery.Question, want) {
			t.Fatalf("card question %q misses %q", recovery.Question, want)
		}
	}
	if _, _, err := s.DecideRecovery(ctx, recovery.ID, owner, "machine-resume", "resume", int(recovery.Rev)); err == nil {
		t.Fatal("resume on the agent machine's full volume was taken")
	} else {
		var refused *DiskFullRefusalError
		if !errors.As(err, &refused) || !strings.Contains(err.Error(), "Remote (/remote-disk)") || !strings.Contains(err.Error(), machineName) {
			t.Fatalf("resume err = %v, want refusal naming the machine volume label and path", err)
		}
	}
	// A stale machine snapshot is unknown and never blocks the Resume.
	report(1<<30, time.Now().Add(-DiskSnapshotMaxAge-time.Minute))
	decision, _, err := s.DecideRecovery(ctx, recovery.ID, owner, "machine-resume", "resume", int(recovery.Rev))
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
	// 60% used of 100 GiB with 40 GiB free: far below the default refusal level, but above a
	// refusal override of 50% on the machine's data volume (the agent's machine is mch_test).
	if err := s.SetDiskOverrides(ctx, []DiskOverride{{
		MachineID: "mch_test", Volume: "/data",
		Notice:  freespace.Threshold{Unit: freespace.UnitPercentUsed, Value: 40},
		Refusal: freespace.Threshold{Unit: freespace.UnitPercentUsed, Value: 50},
	}}); err != nil {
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

func TestDiskNoticeFiresAgainAfterVolumeLeavesAndReturns(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	ctx := context.Background()
	project, home, _ := fixture(t, s)
	if _, err := s.db.Exec(`INSERT INTO machine(id,name,key_hash,approved,is_host,last_seen) VALUES ('mch_gap','mac-gap','hash',1,0,?)`, timestamp()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO project_machine_folder(project_id,machine_id,folder) VALUES (?,'mch_gap',?)`, project.ID, project.Folder); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	report := func(volume string) {
		t.Helper()
		volumes := []DiskWatchVolume{}
		if volume != "" {
			volumes = append(volumes, DiskWatchVolume{Volume: volume, FreeBytes: 7 << 30, TotalBytes: 50 << 30, Roots: []string{project.Folder}})
		}
		if err := s.RecordMachineDiskReport(ctx, "mch_gap", DiskWatchReport{ObservedAt: now, Volumes: volumes}); err != nil {
			t.Fatal(err)
		}
	}
	counts := func() (notices, events int) {
		t.Helper()
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM message WHERE room_id=? AND author_kind='system' AND body LIKE 'Disk space is low%'`, home.ID).Scan(&notices); err != nil {
			t.Fatal(err)
		}
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='disk_space_low' AND payload_json LIKE '%"machine_id":"mch_gap"%'`).Scan(&events); err != nil {
			t.Fatal(err)
		}
		return notices, events
	}
	report("/data")
	if n, e := counts(); n != 1 || e != 1 {
		t.Fatalf("first low reading: notices=%d events=%d", n, e)
	}
	report("")
	var pending int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM machine_disk_notice WHERE machine_id='mch_gap'`).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 0 {
		t.Fatalf("volume left the report but left %d notice rows behind", pending)
	}
	report("/data")
	if n, e := counts(); n != 2 || e != 2 {
		t.Fatalf("volume returned low: notices=%d events=%d, want a fresh notice and event", n, e)
	}
}

func TestDiskReportMergesAliasAndStoresCanonicalVolumes(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	ctx := context.Background()
	target := t.TempDir()
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(target, alias); err != nil {
		t.Fatal(err)
	}
	project, err := s.CreateProject(ctx, Project{Name: "alias", Folder: target})
	if err != nil {
		t.Fatal(err)
	}
	home, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "home", Title: "Home", CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	// The host machine reports the filesystem the server sits on, so its
	// volume keys are canonicalised here: an alias and its target merge.
	if _, err := s.db.Exec(`INSERT INTO machine(id,name,key_hash,approved,is_host,last_seen) VALUES ('mch_dev','mac-dev','hash',1,1,?)`, timestamp()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO project_machine_folder(project_id,machine_id,folder) VALUES (?,'mch_dev',?)`, project.ID, target); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if err := s.RecordMachineDiskReport(ctx, "mch_dev", DiskWatchReport{ObservedAt: now, Volumes: []DiskWatchVolume{
		{Volume: alias, Device: "101", Label: "AliasDisk", FreeBytes: 7 << 30, TotalBytes: 50 << 30, Roots: []string{alias}},
		{Volume: target, Device: "101", FreeBytes: 6 << 30, TotalBytes: 50 << 30, Roots: []string{target, target + "/sub"}},
		{Volume: "/vol/dev202", Device: "202", Label: "SecondDisk", FreeBytes: 5 << 30, TotalBytes: 100 << 30, Roots: []string{"/vol/dev202"}},
	}}); err != nil {
		t.Fatal(err)
	}
	var notices, events, pending int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM message WHERE room_id=? AND author_kind='system' AND body LIKE 'Disk space is low%'`, home.ID).Scan(&notices); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='disk_space_low' AND payload_json LIKE '%"machine_id":"mch_dev"%'`).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM machine_disk_notice WHERE machine_id='mch_dev'`).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if notices != 1 || events != 2 || pending != 2 {
		t.Fatalf("alias report: notices=%d events=%d noticeRows=%d, want 1,2,2", notices, events, pending)
	}
	stored, err := s.MachineDiskVolumes(ctx, "mch_dev", time.Now().UTC())
	if err != nil || len(stored) != 2 {
		t.Fatalf("stored volumes=%+v err=%v", stored, err)
	}
	byVolume := map[string]MachineDiskVolume{}
	for _, volume := range stored {
		byVolume[volume.Volume] = volume
	}
	merged := byVolume[target]
	if merged.Label != "AliasDisk" || len(merged.Roots) != 3 || merged.FreeBytes != 6<<30 {
		t.Fatalf("merged alias volume = %+v", merged)
	}
	if byVolume["/vol/dev202"].Label != "SecondDisk" {
		t.Fatalf("second canonical volume = %+v", byVolume["/vol/dev202"])
	}
}

// A remote machine's volume names are its own: the report's paths are stored
// as that machine sent them (cleaned), never resolved against the server's
// filesystem, where an alias of the same directory would merge two volumes
// of that machine into one.
func TestDiskReportStoresARemoteMachinesVolumesAsReported(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	ctx := context.Background()
	target := t.TempDir()
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(target, alias); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO machine(id,name,key_hash,approved,is_host,last_seen) VALUES ('mch_dev','mac-dev','hash',1,0,?)`, timestamp()); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if err := s.RecordMachineDiskReport(ctx, "mch_dev", DiskWatchReport{ObservedAt: now, Volumes: []DiskWatchVolume{
		{Volume: alias, Device: "101", FreeBytes: 7 << 30, TotalBytes: 50 << 30, Roots: []string{alias}},
		{Volume: target, Device: "101", FreeBytes: 6 << 30, TotalBytes: 50 << 30, Roots: []string{target}},
	}}); err != nil {
		t.Fatal(err)
	}
	stored, err := s.MachineDiskVolumes(ctx, "mch_dev", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if len(stored) != 2 {
		t.Fatalf("stored volumes=%+v, want the two as reported", stored)
	}
	byVolume := map[string]MachineDiskVolume{}
	for _, volume := range stored {
		byVolume[volume.Volume] = volume
	}
	if _, ok := byVolume[alias]; !ok {
		t.Fatalf("the alias volume was resolved against the local filesystem: %+v", stored)
	}
	if _, ok := byVolume[target]; !ok {
		t.Fatalf("the target volume changed its spelling: %+v", stored)
	}
}

func TestPathOnVolumeNeverMatchesSameDeviceOutsideRoots(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	ctx := context.Background()
	parent := t.TempDir()
	root := filepath.Join(parent, "volume-root")
	other := filepath.Join(parent, "other-root")
	outside := filepath.Join(parent, "outside")
	for _, dir := range []string{root, other, outside} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	reportedDevice := freespace.DeviceID(root)
	if reportedDevice == "" || freespace.DeviceID(outside) != reportedDevice {
		t.Skipf("probe paths do not share a readable device: root=%q outside=%q", reportedDevice, freespace.DeviceID(outside))
	}
	if _, err := s.db.Exec(`INSERT INTO machine(id,name,key_hash,approved,is_host,last_seen) VALUES ('mch_remote_stat','mac-remote','hash',1,0,?)`, timestamp()); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordMachineDiskReport(ctx, "mch_remote_stat", DiskWatchReport{ObservedAt: time.Now().UTC().Format(time.RFC3339), Volumes: []DiskWatchVolume{
		{Volume: "/Volumes/Remote", Device: reportedDevice, Label: "Remote", FreeBytes: 7 << 30, TotalBytes: 50 << 30, Roots: []string{root}},
		{Volume: "/Volumes/Other", Device: reportedDevice, Label: "Other", FreeBytes: 20 << 30, TotalBytes: 50 << 30, Roots: []string{other}},
	}}); err != nil {
		t.Fatal(err)
	}
	stored, err := s.MachineDiskVolumes(ctx, "mch_remote_stat", time.Now().UTC())
	if err != nil || len(stored) != 2 {
		t.Fatalf("stored volumes=%+v err=%v", stored, err)
	}
	byVolume := map[string]MachineDiskVolume{}
	for _, volume := range stored {
		byVolume[volume.Volume] = volume
	}
	remote := byVolume["/Volumes/Remote"]
	if remote.PathOnVolume(outside) {
		t.Fatalf("PathOnVolume matched outside path %q on the same device %q as reported root %q", outside, reportedDevice, root)
	}
	if !remote.PathOnVolume(root) {
		t.Fatalf("PathOnVolume missed reported root %q", root)
	}
	if best, ok := machineDiskVolumeBest(stored, outside); ok {
		t.Fatalf("machineDiskVolumeBest matched outside path %q as %+v", outside, best)
	}
	var deviceColumns int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('machine_disk_volume') WHERE name='device'`).Scan(&deviceColumns); err != nil {
		t.Fatal(err)
	}
	if deviceColumns != 0 {
		t.Fatalf("machine_disk_volume still persists a device column")
	}
}

func TestDiskNoticeNamesDeviceAndLabel(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	ctx := context.Background()
	project, home, _ := fixture(t, s)
	if _, err := s.db.Exec(`INSERT INTO machine(id,name,key_hash,approved,is_host,last_seen) VALUES ('mch_label','mac-label','hash',1,0,?)`, timestamp()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO project_machine_folder(project_id,machine_id,folder) VALUES (?,'mch_label',?)`, project.ID, project.Folder); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordMachineDiskReport(ctx, "mch_label", DiskWatchReport{ObservedAt: time.Now().UTC().Format(time.RFC3339), Volumes: []DiskWatchVolume{
		{Volume: "/Volumes/WD500", Device: "101", Label: "WD500", FreeBytes: 7 << 30, TotalBytes: 50 << 30, Roots: []string{project.Folder}},
	}}); err != nil {
		t.Fatal(err)
	}
	var body string
	if err := s.db.QueryRow(`SELECT body FROM message WHERE room_id=? AND author_kind='system' AND body LIKE 'Disk space is low%'`, home.ID).Scan(&body); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, "mac-label") || !strings.Contains(body, "WD500 (/Volumes/WD500)") {
		t.Fatalf("notice body = %q, want the machine, volume label and path", body)
	}
	var payloadJSON string
	if err := s.db.QueryRow(`SELECT payload_json FROM event WHERE kind='disk_space_low' AND payload_json LIKE '%"machine_id":"mch_label"%'`).Scan(&payloadJSON); err != nil {
		t.Fatal(err)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(payloadJSON), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["device"] != "101" || payload["label"] != "WD500" || payload["volume"] != "/Volumes/WD500" ||
		payload["free_bytes"] != float64(7<<30) || payload["total_bytes"] != float64(50<<30) || payload["used_percent"] != float64(86) {
		t.Fatalf("disk_space_low payload = %+v, want device and label beside the existing volume and usage keys", payload)
	}
	for _, key := range []string{"machine_id", "machine_name", "worktrees", "projects", "notice"} {
		if _, ok := payload[key]; !ok {
			t.Fatalf("disk_space_low payload lacks existing key %q: %+v", key, payload)
		}
	}
}

func TestDiskWatchRootsIncludeExternalWorktreeInstances(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	ctx := context.Background()
	project, _, _ := fixture(t, s)
	task, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "task", Title: "Task", CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO machine(id,name,key_hash,approved,is_host,last_seen) VALUES ('mch_roots','mac-roots','hash',1,0,?)`, timestamp()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO project_machine_folder(project_id,machine_id,folder) VALUES (?,'mch_roots',?)`, project.ID, project.Folder); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO room_worktree(room_id,base_ref,branch_name,relative_path,state,created_at,updated_at) VALUES (?,'main','b','p','ready','t','t')`, task.ID); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path, state string
	}{
		{"/tmp/external-worktree", "ready"},
		{"/tmp/removed-worktree", "removed"},
	} {
		room, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "task", Title: "Task " + tc.state, CreatedBy: "usr_test"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`INSERT INTO room_worktree(room_id,base_ref,branch_name,relative_path,state,created_at,updated_at) VALUES (?,'main','b','p','ready','t','t')`, room.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`INSERT INTO room_worktree_instance(room_id,machine_id,canonical_path,state,updated_at) VALUES (?,'mch_roots',?,?,'t')`, room.ID, tc.path, tc.state); err != nil {
			t.Fatal(err)
		}
	}
	roots, err := s.MachineDiskWatchRoots(ctx, "mch_roots")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, root := range roots {
		if root == "/tmp/external-worktree" {
			found = true
		}
		if root == "/tmp/removed-worktree" {
			t.Fatalf("removed worktree instance included in roots: %v", roots)
		}
	}
	if !found {
		t.Fatalf("external worktree instance missing from roots: %v", roots)
	}
}

// A remote machine's folder and worktree paths are only cleaned, never resolved through symlinks on the server: a symlink on the server
// that happens to point at the remote folder must not make a sibling remote path look like it is inside the folder.
func TestDiskWatchRootsKeepRemotePathsLiteral(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	ctx := context.Background()
	project, _, _ := fixture(t, s)
	parent := t.TempDir()
	realFolder := filepath.Join(parent, "remote-real")
	linkFolder := filepath.Join(parent, "remote-link")
	worktree := filepath.Join(realFolder, "wt")
	for _, dir := range []string{realFolder, worktree} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(realFolder, linkFolder); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := s.db.Exec(`INSERT INTO machine(id,name,key_hash,approved,is_host,last_seen) VALUES ('mch_remote_link','remote-link','hash',1,0,?)`, timestamp()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO project_machine_folder(project_id,machine_id,folder) VALUES (?,'mch_remote_link',?)`, project.ID, linkFolder); err != nil {
		t.Fatal(err)
	}
	task, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "task", Title: "Task", CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO room_worktree(room_id,base_ref,branch_name,relative_path,state,created_at,updated_at) VALUES (?,'main','b','p','ready','t','t')`, task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO room_worktree_instance(room_id,machine_id,canonical_path,state,updated_at) VALUES (?,'mch_remote_link',?,'ready','t')`, task.ID, worktree); err != nil {
		t.Fatal(err)
	}
	roots, err := s.MachineDiskWatchRoots(ctx, "mch_remote_link")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{filepath.Clean(linkFolder): true, filepath.Clean(worktree): true}
	if len(roots) != len(want) {
		t.Fatalf("remote roots = %v, want the literal folder %q and worktree %q", roots, linkFolder, worktree)
	}
	for _, root := range roots {
		if !want[root] {
			t.Fatalf("remote roots = %v, unexpected %q", roots, root)
		}
	}
}
