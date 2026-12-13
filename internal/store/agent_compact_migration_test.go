package store

import (
	"context"
	"path/filepath"
	"testing"
)

func TestCompactRequesterMigrationKeepsAgentRequestAndReplays(t *testing.T) {
	db := databaseAtVersion(t, filepath.Join(t.TempDir(), "compact.sqlite"), 192)
	defer db.Close()
	for _, statement := range []string{
		`INSERT INTO project(id,name,folder,created_at) VALUES ('p_compact','test','/tmp/compact','2026-01-01T00:00:00Z')`,
		`INSERT INTO machine(id,name,key_hash,approved) VALUES ('m_compact','host','hash',1)`,
		`INSERT INTO room(id,project_id,kind,title,depth,created_by,created_at) VALUES ('r_compact','p_compact','task','work',1,'owner','2026-01-01T00:00:00Z')`,
		`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('c_compact','p_compact','m_compact','/tmp/compact')`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at)
		 SELECT 'agt_compact_target','target','p_compact',id,'pi','native','test','test','m_compact','c_compact','hash','owner','2026-01-01T00:00:00Z' FROM role WHERE role_key='worker' LIMIT 1`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at)
		 SELECT 'agt_compact_actor','actor','p_compact',id,'pi','native','test','test','m_compact','c_compact','hash','owner','2026-01-01T00:00:00Z' FROM role WHERE role_key='worker' LIMIT 1`,
		`INSERT INTO agent_context_compact(id,agent_id,generation,requested_by,requested_at)
		 VALUES ('cmp_old','agt_compact_target',0,'agt_compact_actor','2026-01-01T00:00:00Z')`,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := migrate(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	for round := 0; round < 2; round++ {
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if err := ensureCompactRequesterColumns(context.Background(), tx); err != nil {
			tx.Rollback()
			t.Fatalf("replay %d: %v", round, err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	var kind, requester string
	if err := db.QueryRow(`SELECT requested_by_kind,requested_by_id FROM agent_context_compact WHERE id='cmp_old'`).Scan(&kind, &requester); err != nil || kind != "agent" || requester != "agt_compact_actor" {
		t.Fatalf("migrated requester=%q/%q err=%v", kind, requester, err)
	}
	if _, err := db.Exec(`UPDATE agent_context_compact SET requested_by_kind='user',requested_by_id='usr_compact' WHERE id='cmp_old'`); err != nil {
		t.Fatalf("person requester rejected: %v", err)
	}
}
