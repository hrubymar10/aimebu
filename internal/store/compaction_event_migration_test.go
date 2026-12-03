package store

import (
	"path/filepath"
	"strings"
	"testing"
)

// Migration 166 backfills the tool and model a compaction event was observed under from the agent's current row, which is
// what the old learned-threshold matching read; an event whose agent row is gone matches nothing. Running it twice changes
// nothing the second time.
func TestMigration166BackfillsCompactionToolAndModel(t *testing.T) {
	db := databaseAtVersion(t, filepath.Join(t.TempDir(), "m166.sqlite"), 165)
	defer db.Close()
	for i, statement := range []string{
		`INSERT INTO project(id,name,folder,created_at) VALUES ('p1','one','/tmp/m166a','2026-01-01T00:00:00Z')`,
		`INSERT OR REPLACE INTO role(id,key,label,body,role_key) VALUES ('role_m166','worker','Worker','body','worker')`,
		`INSERT OR REPLACE INTO machine(id,name,key_hash,approved,is_host,last_seen) VALUES ('mch_m166','host','hash',1,1,'2026-01-01T00:00:00Z')`,
		`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('chk_m166','p1','mch_m166','/tmp/m166-checkout')`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at)
			VALUES ('agt_m166','worker','p1','role_m166','codex','native','gpt-6-luna','test','mch_m166','chk_m166','hash','usr_test','2026-01-01T00:00:00Z')`,
		`INSERT INTO event(id,seq,kind,project_id,agent_id,payload_json,created_at) VALUES
		 ('evt_m166_a',1,'agent_context_compacted','p1','agt_m166','{"pre_tokens":"400k","post_tokens":"40k"}','2026-01-01T00:00:01Z'),
		 ('evt_m166_b',2,'agent_context_compacted','p1','agt_m166_gone','{"pre_tokens":"9k","post_tokens":"1k"}','2026-01-01T00:00:02Z'),
		 ('evt_m166_c',3,'supervisor_activity','p1','agt_m166','{}','2026-01-01T00:00:03Z')`,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("seed %d: %v", i, err)
		}
	}
	var sql166 string
	for _, m := range migrations {
		if m.version == 166 {
			sql166 = m.sql
		}
	}
	if sql166 == "" {
		t.Fatal("migration 166 not found")
	}
	for pass := 0; pass < 2; pass++ {
		if _, err := db.Exec(sql166); err != nil {
			t.Fatal(err)
		}
		rows, err := db.Query(`SELECT id,payload_json FROM event ORDER BY id`)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for rows.Next() {
			var id, payload string
			if err := rows.Scan(&id, &payload); err != nil {
				t.Fatal(err)
			}
			got[id] = payload
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if payload := got["evt_m166_a"]; !strings.Contains(payload, `"tool":"codex"`) || !strings.Contains(payload, `"model":"gpt-6-luna"`) {
			t.Fatalf("pass %d: the live agent's compaction names its tool and model: %s", pass, payload)
		}
		if payload := got["evt_m166_b"]; strings.Contains(payload, `"tool"`) {
			t.Fatalf("pass %d: a compaction whose agent row is gone gains no tool: %s", pass, payload)
		}
		if payload := got["evt_m166_c"]; strings.Contains(payload, `"tool"`) {
			t.Fatalf("pass %d: another event kind is left alone: %s", pass, payload)
		}
	}
}
