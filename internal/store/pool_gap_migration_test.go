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
