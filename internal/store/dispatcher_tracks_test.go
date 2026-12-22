package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// seedDispatcherBackfill creates a schema at 208 with the projects and rows the
// backfill has to classify. It covers a normal single-dispatcher project, a
// system project that must stay untouched, archived and non-track rooms, and
// rows whose creator is a person or missing (both stay NULL), plus a worker
// whose dispatcher creator is revoked (still adopted by the sole dispatcher).
func seedDispatcherBackfill(t *testing.T, db *sql.DB) {
	t.Helper()
	statements := []string{
		`INSERT INTO machine(id,name,key_hash,approved,is_host) VALUES ('m212','host','hash',1,1)`,
		`INSERT INTO project(id,name,folder,created_at,team_flow_key) VALUES
			('p212','one','/tmp/p212','2026-01-01T00:00:00Z','leader-dispatcher'),
			('p212s','agents','', '2026-01-01T00:00:00Z','')`,
		`UPDATE project SET system=1 WHERE id='p212s'`,
		`INSERT INTO settings_project(project_id) VALUES ('p212'),('p212s')`,
		`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('c212','p212','m212','/tmp/p212'),('c212s','p212s','m212','/tmp/p212s')`,
		`INSERT INTO room(id,project_id,kind,title,depth,team_flow_room_key,purpose,restricted,created_by,created_at,lifecycle) VALUES
			('r_home','p212','home','One',0,'','task',0,'owner','2026-01-01T00:00:00Z','open'),
			('r_routing','p212','task','routing',1,'routing','general',1,'owner','2026-01-01T00:00:00Z','open'),
			('r_routing_named','p212','task','routing-master',1,'routing-master','general',1,'owner','2026-01-01T00:00:00Z','open'),
			('r_general','p212','task','general',1,'general','general',0,'owner','2026-01-01T00:00:00Z','open'),
			('r_advice','p212','task','advice',1,'advice','general',1,'agt_disp','2026-01-01T00:00:00Z','open'),
			('r_research','p212','task','research',1,'','research',0,'agt_disp','2026-01-01T00:00:00Z','open'),
			('r_task_disp','p212','task','dispatcher task',1,'','task',0,'agt_disp','2026-01-01T00:00:00Z','open'),
			('r_task_lead','p212','task','lead task',1,'','task',0,'agt_lead','2026-01-01T00:00:00Z','open'),
			('r_task_person','p212','task','person task',1,'','task',0,'owner','2026-01-01T00:00:00Z','open'),
			('r_task_closed','p212','task','closed task',1,'','task',0,'agt_disp','2026-01-01T00:00:00Z','closed'),
			('r_dm','p212','dm','dm',0,'','task',0,'owner','2026-01-01T00:00:00Z','open'),
			('r_sys_routing','p212s','task','routing',1,'routing','general',1,'sys_lead','2026-01-01T00:00:00Z','open'),
			('r_sys_task','p212s','task','system task',1,'','task',0,'sys_disp','2026-01-01T00:00:00Z','open')`,
		`UPDATE room SET parent_id='r_home' WHERE id IN ('r_routing','r_general','r_task_disp','r_task_lead','r_task_person')`,
		`UPDATE room SET dm_key='dm:209' WHERE id='r_dm'`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at,home_room_id,desired)
		 SELECT 'agt_lead','lead','p212',id,'fake','test','test','fake','m212','c212','h1','owner','2026-01-01T00:00:00Z','r_home','active' FROM role WHERE role_key='leader' AND project_id IS NULL LIMIT 1`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at,home_room_id,desired)
		 SELECT 'agt_disp','disp','p212',id,'fake','test','test','fake','m212','c212','h2','agt_lead','2026-01-01T00:00:00Z','r_routing','active' FROM role WHERE role_key='dispatcher' AND project_id IS NULL LIMIT 1`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at,home_room_id,desired)
		 SELECT 'agt_adv','adv','p212',id,'fake','test','test','fake','m212','c212','h3','owner','2026-01-01T00:00:00Z','r_general','active' FROM role WHERE role_key='advisor' AND project_id IS NULL LIMIT 1`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at,home_room_id,desired)
		 SELECT 'agt_gone','gone','p212',id,'fake','test','test','fake','m212','c212','h11','agt_lead','2026-01-01T00:00:00Z',NULL,'active' FROM role WHERE role_key='dispatcher' AND project_id IS NULL LIMIT 1`,
		`UPDATE agent SET revoked_at='2026-01-02T00:00:00Z' WHERE id='agt_gone'`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at,home_room_id,desired)
		 SELECT 'agt_w_disp','wd','p212',id,'fake','test','test','fake','m212','c212','h4','agt_disp','2026-01-01T00:00:00Z','r_task_disp','active' FROM role WHERE role_key='worker' AND project_id IS NULL LIMIT 1`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at,home_room_id,desired)
		 SELECT 'agt_w_lead','wl','p212',id,'fake','test','test','fake','m212','c212','h5','agt_lead','2026-01-01T00:00:00Z','r_task_lead','active' FROM role WHERE role_key='worker' AND project_id IS NULL LIMIT 1`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at,home_room_id,desired)
		 SELECT 'agt_w_person','wp','p212',id,'fake','test','test','fake','m212','c212','h6','owner','2026-01-01T00:00:00Z','r_task_person','active' FROM role WHERE role_key='worker' AND project_id IS NULL LIMIT 1`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at,home_room_id,desired)
		 SELECT 'agt_w_nohome','wn','p212',id,'fake','test','test','fake','m212','c212','h7','owner','2026-01-01T00:00:00Z',NULL,'active' FROM role WHERE role_key='worker' AND project_id IS NULL LIMIT 1`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at,home_room_id,desired)
		 SELECT 'agt_w_dm','wm','p212',id,'fake','test','test','fake','m212','c212','h8','agt_disp','2026-01-01T00:00:00Z','r_dm','active' FROM role WHERE role_key='worker' AND project_id IS NULL LIMIT 1`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at,home_room_id,desired)
		 SELECT 'agt_w_gone','wg','p212',id,'fake','test','test','fake','m212','c212','h10','agt_gone','2026-01-01T00:00:00Z',NULL,'active' FROM role WHERE role_key='worker' AND project_id IS NULL LIMIT 1`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at,home_room_id,desired)
		 SELECT 'agt_w_closed','wc','p212',id,'fake','test','test','fake','m212','c212','h9','agt_disp','2026-01-01T00:00:00Z','r_task_closed','active' FROM role WHERE role_key='worker' AND project_id IS NULL LIMIT 1`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at,home_room_id,desired)
		 SELECT 'sys_lead','slead','p212s',id,'fake','test','test','fake','m212','c212s','sh1','owner','2026-01-01T00:00:00Z','r_sys_routing','active' FROM role WHERE role_key='leader' AND project_id IS NULL LIMIT 1`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at,home_room_id,desired)
		 SELECT 'sys_disp','sdisp','p212s',id,'fake','test','test','fake','m212','c212s','sh2','sys_lead','2026-01-01T00:00:00Z','r_sys_routing','active' FROM role WHERE role_key='dispatcher' AND project_id IS NULL LIMIT 1`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at,home_room_id,desired)
		 SELECT 'sys_worker','swork','p212s',id,'fake','test','test','fake','m212','c212s','sh3','sys_disp','2026-01-01T00:00:00Z','r_sys_task','active' FROM role WHERE role_key='worker' AND project_id IS NULL LIMIT 1`,
		`INSERT INTO room_member(room_id,member_kind,member_id,joined_at) VALUES
			('r_home','agent','agt_lead','2026-01-01T00:00:00Z'),
			('r_routing','agent','agt_lead','2026-01-01T00:00:00Z'),
			('r_routing','agent','agt_disp','2026-01-01T00:00:00Z'),
			('r_general','agent','agt_lead','2026-01-01T00:00:00Z'),
			('r_general','agent','agt_disp','2026-01-01T00:00:00Z'),
			('r_sys_routing','agent','sys_lead','2026-01-01T00:00:00Z'),
			('r_sys_routing','agent','sys_disp','2026-01-01T00:00:00Z')`,
	}
	for i, statement := range statements {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("seed %d: %v", i, err)
		}
	}
}

// Migration 212 adds NULLABLE owner columns and backfills open task rooms,
// routing rooms (routing and routing-*), and working agents without ever
// guessing the oldest dispatcher or touching a system project.
func TestMigration212BackfillsDispatcherOwnership(t *testing.T) {
	t.Parallel()
	db := databaseAtVersion(t, filepath.Join(t.TempDir(), "m212.sqlite"), 208)
	defer db.Close()
	seedDispatcherBackfill(t, db)
	if err := migrateUpTo(context.Background(), db, 213); err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct{ table, id, owner string }{
		{"room", "r_home", ""},
		{"room", "r_general", ""},
		{"room", "r_advice", ""},
		{"room", "r_research", ""},
		{"room", "r_task_closed", ""},
		{"room", "r_dm", ""},
		{"room", "r_routing", "agt_disp"},
		{"room", "r_routing_named", "agt_disp"},
		{"room", "r_task_disp", "agt_disp"},
		{"room", "r_task_lead", "agt_lead"},
		{"room", "r_task_person", "agt_disp"},
		{"agent", "agt_lead", ""},
		{"agent", "agt_adv", ""},
		{"agent", "agt_disp", "agt_lead"},
		{"agent", "agt_w_disp", "agt_disp"},
		{"agent", "agt_w_lead", "agt_lead"},
		{"agent", "agt_w_person", ""},
		{"agent", "agt_w_nohome", ""},
		{"agent", "agt_w_gone", "agt_disp"},
		{"agent", "agt_w_dm", "agt_disp"},
		{"agent", "agt_w_closed", "agt_disp"},
		{"room", "r_sys_routing", ""},
		{"room", "r_sys_task", ""},
		{"agent", "sys_lead", ""},
		{"agent", "sys_disp", ""},
		{"agent", "sys_worker", ""},
	} {
		var got sql.NullString
		query := `SELECT assigner_agent_id FROM ` + want.table + ` WHERE id=?`
		if err := db.QueryRow(query, want.id).Scan(&got); err != nil {
			t.Fatalf("%s %s: %v", want.table, want.id, err)
		}
		if got.String != want.owner || (want.owner == "" && got.Valid) {
			t.Errorf("%s %s owner = %q (valid=%v), want %q", want.table, want.id, got.String, got.Valid, want.owner)
		}
	}
	// The dispatcher role's cardinality is flow policy: the flow-policy slice
	// makes it multi (bounded by the fixed safety bound, not singleton).
	var cardinality string
	if err := db.QueryRow(`SELECT cardinality FROM role WHERE role_key='dispatcher' AND project_id IS NULL`).Scan(&cardinality); err != nil || cardinality != "multi" {
		t.Errorf("dispatcher cardinality = %q, %v; want multi", cardinality, err)
	}
}

// Migration 213 flips the built-in dispatcher role to multi cardinality only,
// leaves a project's own dispatcher role alone and replays harmlessly.
func TestMigration213DispatcherCardinalityReplay(t *testing.T) {
	t.Parallel()
	db := databaseAtVersion(t, filepath.Join(t.TempDir(), "m213.sqlite"), 212)
	defer db.Close()
	var cardinality string
	if err := db.QueryRow(`SELECT cardinality FROM role WHERE id='role_dispatcher_default'`).Scan(&cardinality); err != nil {
		t.Fatal(err)
	}
	if cardinality != "singleton" {
		t.Fatalf("dispatcher cardinality at 212 = %q, want singleton", cardinality)
	}
	if _, err := db.Exec(`INSERT INTO project(id,name,folder,created_at) VALUES ('prj_custom','custom','/tmp/custom','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatalf("insert project: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO role(id,key,project_id,role_key,label,emoji,body,extends,cardinality,cap_is_lead,cap_can_spawn,cap_singleton_writer)
		VALUES ('role_custom_dispatcher','dispatcher@prj_custom','prj_custom','dispatcher','Custom','x','','', 'singleton',0,0,0)`); err != nil {
		t.Fatalf("insert project dispatcher role: %v", err)
	}
	if err := migrateUpTo(context.Background(), db, 213); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT cardinality FROM role WHERE id='role_dispatcher_default'`).Scan(&cardinality); err != nil || cardinality != "multi" {
		t.Fatalf("dispatcher cardinality after 213 = %q, %v; want multi", cardinality, err)
	}
	if err := db.QueryRow(`SELECT cardinality FROM role WHERE id='role_custom_dispatcher'`).Scan(&cardinality); err != nil || cardinality != "singleton" {
		t.Fatalf("project dispatcher role cardinality = %q, %v; want singleton", cardinality, err)
	}
	if _, err := db.Exec(`DELETE FROM schema_version WHERE version=213`); err != nil {
		t.Fatal(err)
	}
	if err := migrateUpTo(context.Background(), db, 213); err != nil {
		t.Fatalf("migration 213 replay: %v", err)
	}
	if err := db.QueryRow(`SELECT cardinality FROM role WHERE id='role_dispatcher_default'`).Scan(&cardinality); err != nil || cardinality != "multi" {
		t.Fatalf("dispatcher cardinality after replay = %q, %v; want multi", cardinality, err)
	}
	if err := db.QueryRow(`SELECT cardinality FROM role WHERE id='role_custom_dispatcher'`).Scan(&cardinality); err != nil || cardinality != "singleton" {
		t.Fatalf("project dispatcher role cardinality after replay = %q, %v; want singleton", cardinality, err)
	}
}

// The backfill prefers a live dispatcher over a stopped one, never picks the
// oldest, and leaves an ambiguous row NULL with its report line.
func TestMigration212BackfillAmbiguityAndStoppedDispatchers(t *testing.T) {
	db := databaseAtVersion(t, filepath.Join(t.TempDir(), "m212-ambiguous.sqlite"), 208)
	defer db.Close()
	statements := []string{
		`INSERT INTO machine(id,name,key_hash,approved,is_host) VALUES ('m1','host','hash',1,1)`,
		`INSERT INTO project(id,name,folder,created_at,team_flow_key) VALUES
			('pm','multi','/tmp/pm','2026-01-01T00:00:00Z','leader-dispatcher'),
			('pstop','stopped','/tmp/pstop','2026-01-01T00:00:00Z','leader-dispatcher')`,
		`INSERT INTO settings_project(project_id) VALUES ('pm'),('pstop')`,
		`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('cm','pm','m1','/tmp/pm'),('cs','pstop','m1','/tmp/pstop')`,
		`INSERT INTO room(id,project_id,kind,title,depth,team_flow_room_key,purpose,restricted,created_by,created_at) VALUES
			('rm_home','pm','home','multi',0,'','task',0,'owner','2026-01-01T00:00:00Z'),
			('rm_routing','pm','task','routing',1,'routing','general',1,'owner','2026-01-01T00:00:00Z'),
			('rm_task_person','pm','task','person task',1,'','task',0,'owner','2026-01-01T00:00:00Z'),
			('rm_task_creator','pm','task','created task',1,'','task',0,'m_d1','2026-01-01T00:00:00Z'),
			('rs_home','pstop','home','stopped',0,'','task',0,'owner','2026-01-01T00:00:00Z'),
			('rs_routing','pstop','task','routing',1,'routing','general',1,'owner','2026-01-01T00:00:00Z'),
			('rs_task_person','pstop','task','person task',1,'','task',0,'owner','2026-01-01T00:00:00Z')`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at,home_room_id,desired)
		 SELECT 'm_lead','mlead','pm',id,'fake','test','test','fake','m1','cm','a1','owner','2026-01-01T00:00:00Z','rm_home','active' FROM role WHERE role_key='leader' AND project_id IS NULL LIMIT 1`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at,home_room_id,desired)
		 SELECT 'm_d1','md1','pm',id,'fake','test','test','fake','m1','cm','a2','m_lead','2026-01-01T00:00:00Z','rm_routing','active' FROM role WHERE role_key='dispatcher' AND project_id IS NULL LIMIT 1`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at,home_room_id,desired)
		 SELECT 'm_d2','md2','pm',id,'fake','test','test','fake','m1','cm','a3','m_lead','2026-01-01T00:00:01Z','rm_routing','active' FROM role WHERE role_key='dispatcher' AND project_id IS NULL LIMIT 1`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at,home_room_id,desired)
		 SELECT 'm_l2','ml2','pm',id,'fake','test','test','fake','m1','cm','a4','owner','2026-01-01T00:00:00Z','rm_home','active' FROM role WHERE role_key='leader' AND project_id IS NULL LIMIT 1`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at,home_room_id,desired)
		 SELECT 'm_w','mw','pm',id,'fake','test','test','fake','m1','cm','a5','owner','2026-01-01T00:00:00Z',NULL,'active' FROM role WHERE role_key='worker' AND project_id IS NULL LIMIT 1`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at,home_room_id,desired)
		 SELECT 's_lead','slead','pstop',id,'fake','test','test','fake','m1','cs','s1','owner','2026-01-01T00:00:00Z','rs_home','active' FROM role WHERE role_key='leader' AND project_id IS NULL LIMIT 1`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at,home_room_id,desired)
		 SELECT 's_dstop','sdstop','pstop',id,'fake','test','test','fake','m1','cs','s2','s_lead','2026-01-01T00:00:00Z','rs_routing','stopped' FROM role WHERE role_key='dispatcher' AND project_id IS NULL LIMIT 1`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at,home_room_id,desired)
		 SELECT 's_dlive','sdlive','pstop',id,'fake','test','test','fake','m1','cs','s3','s_lead','2026-01-01T00:00:01Z','rs_routing','active' FROM role WHERE role_key='dispatcher' AND project_id IS NULL LIMIT 1`,
		`INSERT INTO room_member(room_id,member_kind,member_id,joined_at) VALUES
			('rm_routing','agent','m_d1','2026-01-01T00:00:00Z'),
			('rm_routing','agent','m_d2','2026-01-01T00:00:01Z'),
			('rs_routing','agent','s_dstop','2026-01-01T00:00:00Z'),
			('rs_routing','agent','s_dlive','2026-01-01T00:00:01Z')`,
	}
	for i, statement := range statements {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("seed %d: %v", i, err)
		}
	}
	var lines []string
	var logOutput bytes.Buffer
	oldOutput := log.Writer()
	log.SetOutput(&logOutput)
	err := migrateUpTo(context.Background(), db, 212)
	log.SetOutput(oldOutput)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(logOutput.String(), "\n") {
		if at := strings.Index(line, "migration 212:"); at >= 0 {
			lines = append(lines, line[at:])
		}
	}
	for _, want := range []string{
		"migration 212: room rm_routing left NULL (owned by the lead): multiple resident dispatchers=2; dispatchers=2 leads=2",
		"migration 212: room rm_task_person left NULL (owned by the lead): no eligible creator; dispatchers=2 leads=2",
	} {
		found := false
		for _, line := range lines {
			if line == want {
				found = true
			}
		}
		if !found {
			t.Errorf("report missing %q in %v", want, lines)
		}
	}
	// rm_routing has two resident active dispatchers: ambiguous, not oldest.
	// rs_routing has one live dispatcher (stopped one ignored): live owns it.
	for _, want := range []struct{ table, id, owner string }{
		{"room", "rm_routing", ""},
		{"room", "rm_task_creator", "m_d1"},
		{"room", "rm_task_person", ""},
		{"room", "rs_routing", "s_dlive"},
		{"room", "rs_task_person", "s_dlive"},
		{"agent", "s_dstop", "s_lead"},
		{"agent", "s_dlive", "s_lead"},
	} {
		var got sql.NullString
		if err := db.QueryRow(`SELECT assigner_agent_id FROM `+want.table+` WHERE id=?`, want.id).Scan(&got); err != nil {
			t.Fatalf("%s %s: %v", want.table, want.id, err)
		}
		if got.String != want.owner || (want.owner == "" && got.Valid) {
			t.Errorf("%s %s owner = %q (valid=%v), want %q", want.table, want.id, got.String, got.Valid, want.owner)
		}
	}
	// A replay after dropping the columns and indexes keeps the same result and
	// accepts the same schema upgrade again.
	for _, statement := range []string{`DROP INDEX room_assigner`, `DROP INDEX agent_assigner`, `ALTER TABLE room DROP COLUMN assigner_agent_id`, `ALTER TABLE agent DROP COLUMN assigner_agent_id`, `DELETE FROM schema_version WHERE version=212`} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := migrateUpTo(context.Background(), db, 212); err != nil {
		t.Fatalf("replay migration 212: %v", err)
	}
	var again sql.NullString
	if err := db.QueryRow(`SELECT assigner_agent_id FROM room WHERE id='rs_routing'`).Scan(&again); err != nil || again.String != "s_dlive" {
		t.Fatalf("replayed owner = %q, %v; want s_dlive", again.String, err)
	}
}

// The read-only ownership fields appear on agent cards (by id, room list and
// transaction card) and in list_agents, with the owning agent's slug.
func TestAgentCardAndListAgentsExposeOwner(t *testing.T) {
	t.Parallel()
	s, _, room, one, lead := wakeFixture(t)
	ctx := context.Background()
	if _, err := s.db.Exec(`UPDATE agent SET assigner_agent_id=? WHERE id=?`, lead.ID, one.ID); err != nil {
		t.Fatal(err)
	}
	checkJSON := func(name string, value any) {
		t.Helper()
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		var object map[string]any
		if err := json.Unmarshal(raw, &object); err != nil {
			t.Fatal(err)
		}
		if object["assigner_agent_id"] != lead.ID || object["assigner_slug"] != lead.Slug {
			t.Errorf("%s owner = %v/%v, want %s/%s", name, object["assigner_agent_id"], object["assigner_slug"], lead.ID, lead.Slug)
		}
	}
	card, err := s.AgentCardByID(ctx, one.ID)
	if err != nil {
		t.Fatal(err)
	}
	checkJSON("AgentCardByID", card)
	cards, err := s.AgentCardsForRoom(ctx, room.ID)
	if err != nil {
		t.Fatal(err)
	}
	foundCard := false
	for _, c := range cards {
		if c.ID == one.ID {
			foundCard = true
			checkJSON("AgentCardsForRoom", c)
		}
	}
	if !foundCard {
		t.Fatal("worker card missing from room agent list")
	}
	var txCard AgentCard
	if err := s.Tx(ctx, func(tx *Tx) error {
		var err error
		txCard, err = tx.agentCardByID(one.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	checkJSON("Tx.agentCardByID", txCard)
	page, err := s.ProjectAgentsForTool(ctx, lead.ProjectID, AgentListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	foundList := false
	for _, a := range page.Agents {
		if a.ID == one.ID {
			foundList = true
			checkJSON("ProjectAgentsForTool", a)
		}
	}
	if !foundList {
		t.Fatal("worker missing from list_agents")
	}
}

// seedParityProject builds a schema at 208 with a single-dispatcher project
// whose recipient rules today resolve recovery, ask, idle and stop notices
// from the creating agent and the flow's lead/dispatcher.
func seedParityProject(t *testing.T, db *sql.DB) {
	t.Helper()
	statements := []string{
		`INSERT INTO machine(id,name,key_hash,approved,is_host) VALUES ('mp','host','hash',1,1)`,
		`INSERT INTO project(id,name,folder,created_at,team_flow_key) VALUES ('pp','single','/tmp/pp','2026-01-01T00:00:00Z','leader-dispatcher')`,
		`INSERT INTO settings_project(project_id,worker_recovery_to_lead,worker_recovery_escalate_minutes) VALUES ('pp',1,30)`,
		`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('cp','pp','mp','/tmp/pp')`,
		`INSERT INTO room(id,project_id,kind,title,depth,team_flow_room_key,purpose,restricted,created_by,created_at) VALUES
			('rp_home','pp','home','single',0,'','task',0,'owner','2026-01-01T00:00:00Z'),
			('rp_routing','pp','task','routing',1,'routing','general',1,'owner','2026-01-01T00:00:00Z'),
			('rp_general','pp','task','general',1,'general','general',0,'owner','2026-01-01T00:00:00Z'),
			('rp_task_disp','pp','task','dispatcher task',1,'','task',0,'p_disp','2026-01-01T00:00:01Z'),
			('rp_task_lead','pp','task','lead task',1,'','task',0,'p_lead','2026-01-01T00:00:02Z'),
			('rp_task_person','pp','task','person task',1,'','task',0,'owner','2026-01-01T00:00:03Z')`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at,home_room_id,desired)
		 SELECT 'p_lead','plead','pp',id,'fake','test','test','fake','mp','cp','k1','owner','2026-01-01T00:00:00Z','rp_home','active' FROM role WHERE role_key='leader' AND project_id IS NULL LIMIT 1`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at,home_room_id,desired)
		 SELECT 'p_disp','pdisp','pp',id,'fake','test','test','fake','mp','cp','k2','p_lead','2026-01-01T00:00:01Z','rp_routing','active' FROM role WHERE role_key='dispatcher' AND project_id IS NULL LIMIT 1`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at,home_room_id,desired)
		 SELECT 'p_w_disp','pwd','pp',id,'fake','test','test','fake','mp','cp','k3','p_disp','2026-01-01T00:00:02Z','rp_task_disp','active' FROM role WHERE role_key='worker' AND project_id IS NULL LIMIT 1`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at,home_room_id,desired)
		 SELECT 'p_w_lead','pwl','pp',id,'fake','test','test','fake','mp','cp','k4','p_lead','2026-01-01T00:00:03Z','rp_task_lead','active' FROM role WHERE role_key='worker' AND project_id IS NULL LIMIT 1`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at,home_room_id,desired)
		 SELECT 'p_w_person','pwp','pp',id,'fake','test','test','fake','mp','cp','k5','owner','2026-01-01T00:00:04Z','rp_task_person','active' FROM role WHERE role_key='worker' AND project_id IS NULL LIMIT 1`,
		`INSERT INTO session(id,agent_id,generation,native_session_id,start_mode,started_at) VALUES ('sp_lead','p_lead',0,NULL,'fresh_with_history','2026-01-01T00:00:00Z')`,
		`INSERT INTO session(id,agent_id,generation,native_session_id,start_mode,started_at) VALUES ('sp_disp','p_disp',0,NULL,'fresh_with_history','2026-01-01T00:00:00Z')`,
		`INSERT INTO session(id,agent_id,generation,native_session_id,start_mode,started_at) VALUES ('sp_wd','p_w_disp',0,NULL,'fresh_with_history','2026-01-01T00:00:00Z')`,
		`INSERT INTO session(id,agent_id,generation,native_session_id,start_mode,started_at) VALUES ('sp_wl','p_w_lead',0,NULL,'fresh_with_history','2026-01-01T00:00:00Z')`,
		`INSERT INTO session(id,agent_id,generation,native_session_id,start_mode,started_at) VALUES ('sp_wp','p_w_person',0,NULL,'fresh_with_history','2026-01-01T00:00:00Z')`,
		`INSERT INTO turn(id,agent_id,session_id,generation,room_id,attempt,mode,exec,outcome,settle,started_at,ended_at) VALUES
			('tp_wd','p_w_disp','sp_wd',0,'rp_task_disp',1,'normal','exited','completed','settled','2026-01-01T00:01:00Z','2026-01-01T00:02:00Z'),
			('tp_wl','p_w_lead','sp_wl',0,'rp_task_lead',1,'normal','exited','completed','settled','2026-01-01T00:01:00Z','2026-01-01T00:02:00Z'),
			('tp_wp','p_w_person','sp_wp',0,'rp_task_person',1,'normal','exited','completed','settled','2026-01-01T00:01:00Z','2026-01-01T00:02:00Z')`,
		`INSERT INTO room_member(room_id,member_kind,member_id,joined_at) VALUES
			('rp_home','agent','p_lead','2026-01-01T00:00:00Z'),
			('rp_routing','agent','p_lead','2026-01-01T00:00:00Z'),
			('rp_routing','agent','p_disp','2026-01-01T00:00:00Z'),
			('rp_general','agent','p_lead','2026-01-01T00:00:00Z'),
			('rp_general','agent','p_disp','2026-01-01T00:00:00Z'),
			('rp_task_disp','agent','p_disp','2026-01-01T00:00:00Z'),
			('rp_task_disp','agent','p_w_disp','2026-01-01T00:00:00Z'),
			('rp_task_lead','agent','p_w_lead','2026-01-01T00:00:00Z'),
			('rp_task_person','agent','p_w_person','2026-01-01T00:00:00Z')`,
	}
	for i, statement := range statements {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("seed parity %d: %v", i, err)
		}
	}
}

type parityRecipientSet struct {
	RecoveryID, RecoveryRoom string
	AskID, AskRoom           string
	IdleID                   string
	StopNotes                []string
}

func parityRecipients(t *testing.T, path string) map[string]parityRecipientSet {
	t.Helper()
	ctx := context.Background()
	db, err := sql.Open(SQLDriverName, sqliteDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	s := &Store{db: db, maxDepth: defaultMaxDepth}
	workers := []string{"p_w_disp", "p_w_lead", "p_w_person"}
	out := map[string]parityRecipientSet{}
	if err := s.Tx(ctx, func(tx *Tx) error {
		for _, worker := range workers {
			roomID := map[string]string{"p_w_disp": "rp_task_disp", "p_w_lead": "rp_task_lead", "p_w_person": "rp_task_person"}[worker]
			manager, room, _, err := tx.workerRecoveryLead("pp", roomID, worker)
			if err != nil {
				return err
			}
			ask, err := tx.workerAskManager("pp", roomID, worker)
			if err != nil {
				return err
			}
			idle, err := tx.workerIdleManager(worker, "pp", "")
			if err != nil {
				return err
			}
			out[worker] = parityRecipientSet{RecoveryID: manager, RecoveryRoom: room, AskID: ask.ID, AskRoom: ask.Room, IdleID: idle}
			if err := tx.noteLeadOfStop(worker, "", ""); err != nil {
				return err
			}
		}
		rows, err := tx.tx.QueryContext(ctx, `SELECT n.agent_id,n.room_id,n.wake_reason FROM note n ORDER BY n.agent_id,n.room_id,n.wake_reason`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var agentID, roomID, reason string
			if err := rows.Scan(&agentID, &roomID, &reason); err != nil {
				return err
			}
			set := out["_notes"]
			set.StopNotes = append(set.StopNotes, fmt.Sprintf("%s@%s:%s", agentID, roomID, reason))
			out["_notes"] = set
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	sort.Strings(out["_notes"].StopNotes)
	return out
}

// The migration is a no-op for a single-dispatcher project's recipient rules:
// a copied pre-212 database answers the same recovery, ask, idle and stop
// recipients after migration 212 as the single-dispatcher rules did before it.
func TestMigration212SingleDispatcherParityOnCopiedDB(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	base := filepath.Join(dir, "base.sqlite")
	db := databaseAtVersion(t, base, 208)
	seedParityProject(t, db)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	post := filepath.Join(dir, "post.sqlite")
	data, err := os.ReadFile(base)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(post, data, 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := Open(context.Background(), post, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	var version int
	postDB, err := sql.Open(SQLDriverName, post)
	if err != nil {
		t.Fatal(err)
	}
	if err := postDB.QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	postDB.Close()
	if want := LatestSchemaVersion(); version != want {
		t.Fatalf("migrated copy version = %d, want %d", version, want)
	}
	after := parityRecipients(t, post)
	want := map[string]parityRecipientSet{
		"p_w_disp": {RecoveryID: "p_disp", RecoveryRoom: "rp_task_disp", AskID: "p_disp", AskRoom: "rp_task_disp", IdleID: "p_disp"},
		"p_w_lead": {RecoveryID: "p_lead", RecoveryRoom: "rp_home", AskID: "p_lead", AskRoom: "rp_home", IdleID: "p_lead"},
		// A person-spawned worker stays unowned after the backfill, matching the
		// live rules: its recovery falls to the project lead, its ask goes to
		// the people and no idle notice fires.
		"p_w_person": {RecoveryID: "p_lead", RecoveryRoom: "rp_home", AskID: "", AskRoom: "", IdleID: ""},
		"_notes": {StopNotes: []string{
			"p_disp@rp_routing:worker_stopped", "p_disp@rp_routing:worker_stopped",
			"p_disp@rp_task_disp:worker_stopped", "p_lead@rp_home:worker_stopped",
			"p_lead@rp_home:worker_stopped", "p_lead@rp_home:worker_stopped",
		}},
	}
	if !reflect.DeepEqual(want, after) {
		t.Fatalf("single-dispatcher recipient sets changed by migration 212:\nwant=%+v\ngot=%+v", want, after)
	}
	rows, err := sql.Open(SQLDriverName, post)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for _, want := range []struct{ table, id, owner string }{
		{"room", "rp_routing", "p_disp"},
		{"room", "rp_task_disp", "p_disp"},
		{"room", "rp_task_lead", "p_lead"},
		{"room", "rp_task_person", "p_disp"},
		{"agent", "p_lead", ""},
		{"agent", "p_disp", "p_lead"},
		{"agent", "p_w_disp", "p_disp"},
		{"agent", "p_w_lead", "p_lead"},
		{"agent", "p_w_person", ""},
	} {
		var got sql.NullString
		if err := rows.QueryRow(`SELECT assigner_agent_id FROM `+want.table+` WHERE id=?`, want.id).Scan(&got); err != nil {
			t.Fatalf("%s %s: %v", want.table, want.id, err)
		}
		if got.String != want.owner || (want.owner == "" && got.Valid) {
			t.Errorf("%s %s owner = %q (valid=%v), want %q", want.table, want.id, got.String, got.Valid, want.owner)
		}
	}
}
