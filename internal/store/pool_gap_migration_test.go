package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// Migration 180 keeps every pool entry whose model its launcher does not currently list as available: a machine may be offline
// or a detection stale at the upgrade, and the upgrade must not silently destroy a person's chosen pools. The spawn skips such
// an entry, and the empty-pool checks count only usable entries. The migration only clears the retired is_default flag.
func TestMigrationKeepsUnavailablePoolEntriesAndTheDefaultFlag(t *testing.T) {
	t.Parallel()
	db := databaseAtVersion(t, filepath.Join(t.TempDir(), "pools.sqlite"), 179)
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`INSERT INTO machine(id,name,key_hash,approved,is_host) VALUES ('mch_a','host','k',1,1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO machine_launcher(id,machine_id,tool,name,command,enabled) VALUES ('l_cx','mch_a','codex','native','codex',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO harness_model(launcher_id,slug,label,is_default,position,source,available) VALUES
		('l_cx','gpt-6-sol','Sol',1,0,'manual',1),('l_cx','gpt-6-gone','Gone',0,1,'detected',0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO project(id,name,folder,created_at,team_flow_key) VALUES ('prj_a','a','/tmp/a','2026-01-01T00:00:00Z','leader-workers')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT OR REPLACE INTO role(id,key,label,body,role_key,spawn_defaults_json) VALUES
		('role_w','worker','Worker','w','worker','[{"launcher_id":"l_cx","model":"gpt-6-sol"},{"launcher_id":"l_cx","model":"gpt-6-gone"}]')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO project_role_spawn_default(project_id,role_id,items_json,pick_mode) VALUES
		('prj_a','role_w','[{"launcher_id":"l_cx","model":"gpt-6-sol","effort":"high"},{"launcher_id":"l_cx","model":"gpt-6-gone"}]','in_turn')`); err != nil {
		t.Fatal(err)
	}
	if err := migrate(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	var global, override, defaults string
	if err := db.QueryRow(`SELECT spawn_defaults_json FROM role WHERE role_key='worker'`).Scan(&global); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(global, "gpt-6-sol") || !strings.Contains(global, "gpt-6-gone") {
		t.Errorf("the migration keeps both entries, the unavailable one included: %s", global)
	}
	if err := db.QueryRow(`SELECT items_json FROM project_role_spawn_default WHERE project_id='prj_a'`).Scan(&override); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(override, `"effort":"high"`) || !strings.Contains(override, "gpt-6-gone") {
		t.Errorf("the override keeps its listed entry with its effort and the unavailable one: %s", override)
	}
	if err := db.QueryRow(`SELECT COALESCE(SUM(is_default),0) FROM harness_model`).Scan(&defaults); err != nil {
		t.Fatal(err)
	}
	if defaults != "0" {
		t.Errorf("the default flag is cleared: %s", defaults)
	}
}

// A pool entry whose model is not listed stays in the pool but cannot start a spawn: the empty-pool checks count only usable
// entries, so a pool whose every entry is unavailable is a gap (the popup asks for its refill), and the entry becomes usable
// again — the gap closes — when its model is listed again.
func TestPoolGapCountsOnlyUsableEntries(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	ctx := context.Background()
	project, err := s.CreateProject(ctx, Project{Name: "gaps", Folder: "/tmp/gaps"})
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`INSERT INTO machine(id,name,key_hash,approved,is_host) VALUES ('mch_gap','host','k',1,1)`,
		`INSERT INTO machine_launcher(id,machine_id,tool,name,command,enabled) VALUES ('lnch_gap','mch_gap','codex','native','codex',1)`,
		`INSERT INTO harness_model(launcher_id,slug,label,position,source,available) VALUES ('lnch_gap','gpt-6-gone','Gone',0,'detected',0)`,
		`UPDATE role SET spawn_defaults_json='[{"launcher_id":"lnch_gap","model":"gpt-6-gone"}]' WHERE role_key='worker'`,
	} {
		if _, err := s.db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	hasWorker := func(gaps []PoolGap) bool {
		for _, gap := range gaps {
			if gap.RoleKey == "worker" {
				return true
			}
		}
		return false
	}
	gaps, err := s.PoolGaps(ctx, project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !hasWorker(gaps) {
		t.Fatalf("a pool whose every entry is unavailable is a gap: %+v", gaps)
	}
	if _, err := s.db.Exec(`UPDATE harness_model SET available=1 WHERE launcher_id='lnch_gap' AND slug='gpt-6-gone'`); err != nil {
		t.Fatal(err)
	}
	gaps, err = s.PoolGaps(ctx, project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if hasWorker(gaps) {
		t.Fatalf("the entry is usable again once its model is listed, so the gap is gone: %+v", gaps)
	}
}

// A project's override replaces the global pool in the spawn path (effectivePool, RoleSpawnDefaults), so the gap checks read the
// pool in force: an override that is empty, or lists only models no launcher lists any more, is a gap while the global pool is
// usable, because a spawn of that role in the project would fail on the override. A usable override closes a gap the global pool
// would leave open.
func TestPoolGapReadsThePoolInForceForProjectOverrides(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	ctx := context.Background()
	project, err := s.CreateProject(ctx, Project{Name: "override-gaps", Folder: "/tmp/override-gaps"})
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`INSERT INTO machine(id,name,key_hash,approved,is_host) VALUES ('mch_ovr','host','k',1,1)`,
		`INSERT INTO machine_launcher(id,machine_id,tool,name,command,enabled) VALUES ('lnch_ovr','mch_ovr','codex','native','codex',1)`,
		`INSERT INTO harness_model(launcher_id,slug,label,position,source,available) VALUES
			('lnch_ovr','gpt-6-sol','Sol',0,'detected',1),('lnch_ovr','gpt-6-vale','Vale',1,'detected',1),('lnch_ovr','gpt-6-gone','Gone',2,'detected',0)`,
		`UPDATE role SET spawn_defaults_json='[{"launcher_id":"lnch_ovr","model":"gpt-6-sol"}]' WHERE role_key='worker'`,
	} {
		if _, err := s.db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	workerGap := func() (PoolGap, bool) {
		t.Helper()
		gaps, err := s.PoolGaps(ctx, project.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, gap := range gaps {
			if gap.RoleKey == "worker" {
				return gap, true
			}
		}
		return PoolGap{}, false
	}
	if gap, ok := workerGap(); ok {
		t.Fatalf("a usable global pool with no override is no gap: %+v", gap)
	}
	// The project's override is empty: the spawn reads an empty pool although the global pool is usable, so the gap belongs to
	// the override and the popup must ask for it.
	if _, err := s.db.Exec(`INSERT INTO project_role_spawn_default(project_id,role_id,items_json,pick_mode)
		SELECT ?,id,'[]','in_turn' FROM role WHERE role_key='worker'`, project.ID); err != nil {
		t.Fatal(err)
	}
	gap, ok := workerGap()
	if !ok {
		t.Fatal("an empty project override is a gap while the global pool is usable")
	}
	if !gap.Override {
		t.Fatalf("the gap must name the override it belongs to: %+v", gap)
	}
	// The same holds when the override lists only models no launcher lists any more.
	if _, err := s.db.Exec(`UPDATE project_role_spawn_default SET items_json='[{"launcher_id":"lnch_ovr","model":"gpt-6-gone"}]'
		WHERE project_id=?`, project.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := workerGap(); !ok {
		t.Fatal("an override whose every entry is unavailable is a gap while the global pool is usable")
	}
	// The event the popup opens on follows the same pool, so the seat that makes a role used reports the gap the spawn hits.
	const roomID = "room_ovr"
	if _, err := s.db.Exec(`INSERT INTO room(id,project_id,depth,kind,title,created_by,created_at)
		VALUES (?,?,0,'home','Override gaps','usr_ovr','2026-01-01T00:00:00Z')`, roomID, project.ID); err != nil {
		t.Fatal(err)
	}
	var roleID string
	if err := s.db.QueryRow(`SELECT id FROM role WHERE role_key='worker'`).Scan(&roleID); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error { return tx.notifyPoolGap(project.ID, roomID, roleID) }); err != nil {
		t.Fatal(err)
	}
	var reported int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE project_id=? AND room_id=? AND kind='pool_gap_detected'`, project.ID, roomID).Scan(&reported); err != nil {
		t.Fatal(err)
	}
	if reported != 1 {
		t.Fatalf("the unusable override reported %d gap events, want 1", reported)
	}
	// A usable override closes the gap even though the global pool is what it was.
	if _, err := s.db.Exec(`UPDATE project_role_spawn_default SET items_json='[{"launcher_id":"lnch_ovr","model":"gpt-6-vale"}]'
		WHERE project_id=?`, project.ID); err != nil {
		t.Fatal(err)
	}
	if gap, ok := workerGap(); ok {
		t.Fatalf("a usable override closes the gap: %+v", gap)
	}
}
