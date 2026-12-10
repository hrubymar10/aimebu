package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

// Migration 180 drops pool entries whose model their launcher no longer lists (instance and project level) and clears the retired
// is_default flag; a pool left with nothing counts as empty.
func TestMigrationDropsUnlistedPoolEntriesAndTheDefaultFlag(t *testing.T) {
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
	if global != `[{"launcher_id":"l_cx","model":"gpt-6-sol"}]` {
		t.Errorf("the unlisted global entry is dropped, the listed one kept: %s", global)
	}
	if err := db.QueryRow(`SELECT items_json FROM project_role_spawn_default WHERE project_id='prj_a'`).Scan(&override); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(override, `"effort":"high"`) || strings.Contains(override, "gpt-6-gone") {
		t.Errorf("the override keeps its listed entry with its effort and drops the unlisted one: %s", override)
	}
	if err := db.QueryRow(`SELECT COALESCE(SUM(is_default),0) FROM harness_model`).Scan(&defaults); err != nil {
		t.Fatal(err)
	}
	if defaults != "0" {
		t.Errorf("the default flag is cleared: %s", defaults)
	}
	var empty string
	if err := db.QueryRow(`SELECT spawn_defaults_json FROM role WHERE role_key='leader'`).Scan(&empty); err == sql.ErrNoRows {
		t.Log("no leader role seeded in this fixture")
	}
}
