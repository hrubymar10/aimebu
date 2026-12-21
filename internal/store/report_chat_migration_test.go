package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/answer"
)

func TestMigration167RemovesReportChatsAndKeepsOrdinaryChats(t *testing.T) {
	db := databaseAtVersion(t, filepath.Join(t.TempDir(), "from166.sqlite"), 166)
	defer db.Close()
	for _, statement := range []string{
		`INSERT INTO project(id,name,folder,created_at) VALUES ('p167','one','/tmp/m167','2026-01-01T00:00:00Z')`,
		`INSERT OR REPLACE INTO role(id,key,label,body,role_key) VALUES ('role_167','worker167','Worker','body','worker167')`,
		`INSERT OR REPLACE INTO machine(id,name,key_hash,approved,is_host,last_seen) VALUES ('mch_167','host','hash',1,1,'2026-01-01T00:00:00Z')`,
		`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('chk_167','p167','mch_167','/tmp/m167-checkout')`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at)
		 VALUES ('agt_167','worker','p167','role_167','codex','native','test','test','mch_167','chk_167','hash','test','2026-01-01T00:00:00Z')`,
		`INSERT INTO room(id,project_id,depth,kind,dm_key,title,created_by,created_at) VALUES ('rm_report','p167',0,'dm','bugreport:a:b','old report','test','2026-01-01T00:00:00Z'),('rm_regular','p167',0,'dm','agents:a:b','ordinary','test','2026-01-01T00:00:00Z')`,
		`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES ('usr_167','person','h','{}','2026-01-01T00:00:00Z')`,
		`INSERT INTO room_member(room_id,member_kind,member_id,joined_at) VALUES ('rm_report','user','usr_167','2026-01-01T00:00:00Z'),('rm_regular','user','usr_167','2026-01-01T00:00:00Z')`,
		`UPDATE agent SET home_room_id='rm_regular' WHERE id='agt_167'`,
		`INSERT INTO message(id,seq,room_id,author_kind,author_id,body,targets_json,created_at) VALUES ('msg_bug',1,'rm_report','user','usr_167','old report','[]','2026-01-01T00:00:00Z'),('msg_report',2,'rm_regular','agent','agt_167','report notice','[]','2026-01-01T00:00:00Z'),('msg_regular',3,'rm_regular','user','usr_167','ordinary text','[]','2026-01-01T00:00:00Z')`,
		`INSERT INTO message(id,seq,room_id,author_kind,author_id,body,reply_to,thread_root,targets_json,created_at) VALUES ('msg_reply',4,'rm_regular','user','usr_167','reply','msg_report','msg_report','[]','2026-01-01T00:00:00Z'),('msg_thread',5,'rm_regular','user','usr_167','thread',NULL,'msg_report','[]','2026-01-01T00:00:00Z'),('msg_cross',6,'rm_regular','user','usr_167','cross room reply','msg_bug','msg_bug','[]','2026-01-01T00:00:00Z')`,
		`INSERT INTO bug_report(id,agent_id,project_id,dedup_key,message_id,message_no,room_id,created_at) VALUES ('bug_167','agt_167','p167','key','msg_report',2,'rm_report','2026-01-01T00:00:00Z')`,
		`INSERT INTO note(id,agent_id,message_id,room_id,state,wake_reason,created_at) VALUES ('note_167','agt_167','msg_bug','rm_report','queued','mention','2026-01-01T00:00:00Z')`,
		`INSERT INTO note(id,agent_id,message_id,room_id,state,wake_reason,created_at) VALUES ('note_notice','agt_167','msg_report','rm_regular','queued','mention','2026-01-01T00:00:00Z')`,
		`INSERT INTO attachment(id,project_id,room_id,message_id,sha256,mime,size,path,created_by,created_at) VALUES ('att_notice','p167','rm_regular','msg_report','hash','text/plain',1,'/tmp/notice','test','2026-01-01T00:00:00Z')`,
		`INSERT INTO reaction(message_id,member_kind,member_id,emoji,created_at) VALUES ('msg_bug','user','usr_167','x','2026-01-01T00:00:00Z')`,
		`INSERT INTO agent_room_seen(room_id,agent_id,seq) VALUES ('rm_report','agt_167',1),('rm_regular','agt_167',2)`,
		`INSERT INTO event(id,seq,kind,project_id,room_id,payload_json,created_at) VALUES ('evt_report',3,'message_created','p167','rm_report','{}','2026-01-01T00:00:00Z'),('evt_regular',4,'message_created','p167','rm_regular','{}','2026-01-01T00:00:00Z')`,
		`INSERT INTO event(id,seq,kind,project_id,room_id,payload_json,created_at) VALUES ('evt_notice',5,'message_created','p167','rm_regular','{"message_id":"msg_report"}','2026-01-01T00:00:00Z')`,
		`INSERT INTO room_read_cursor(user_id,room_id,last_read_seq) VALUES ('usr_167','rm_report',1),('usr_167','rm_regular',2)`,
		`INSERT INTO inbox_item(id,project_id,room_id,message_id,requester_kind,requester_id,kind,created_at) VALUES ('inb_report','p167','rm_report','msg_bug','user','usr_167','question','2026-01-01T00:00:00Z'),('inb_notice','p167','rm_regular','msg_report','user','usr_167','question','2026-01-01T00:00:00Z'),('inb_regular','p167','rm_regular',NULL,'user','usr_167','question','2026-01-01T00:00:00Z')`,
		`UPDATE inbox_item SET answer_message_id='msg_report' WHERE id='inb_regular'`,
		`INSERT INTO project_memory(id,project_id,body,author_kind,author_id,created_at,updated_at,source_message_id) VALUES ('mem_167','p167','ordinary memory','user','usr_167','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','msg_report')`,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("seed %s: %v", statement, err)
		}
	}
	before := reportMigrationTableCounts(t, db)
	if err := migrateUpTo(context.Background(), db, 167); err != nil {
		t.Fatal(err)
	}
	assertReportMigrationCounts(t, before, reportMigrationTableCounts(t, db))
	for table, id := range map[string]string{"room": "rm_report", "message": "msg_bug", "event": "evt_report", "inbox_item": "inb_report"} {
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM `+table+` WHERE id=?`, id).Scan(&n); err != nil || n != 0 {
			t.Fatalf("%s report rows=%d: %v", table, n, err)
		}
	}
	for _, id := range []string{"msg_report", "inb_notice"} {
		table := "message"
		if id == "inb_notice" {
			table = "inbox_item"
		}
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM `+table+` WHERE id=?`, id).Scan(&n); err != nil || n != 0 {
			t.Fatalf("%s report notice rows=%d: %v", table, n, err)
		}
	}
	for table, id := range map[string]string{"note": "note_167", "attachment": "att_notice"} {
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM `+table+` WHERE id=?`, id).Scan(&n); err != nil || n != 0 {
			t.Fatalf("%s report rows=%d: %v", table, n, err)
		}
	}
	for table, id := range map[string]string{"room": "rm_regular", "message": "msg_regular", "event": "evt_regular", "inbox_item": "inb_regular"} {
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM `+table+` WHERE id=?`, id).Scan(&n); err != nil || n != 1 {
			t.Fatalf("%s ordinary rows=%d: %v", table, n, err)
		}
	}
	for _, id := range []string{"msg_reply", "msg_thread", "msg_cross"} {
		var reply, root *string
		if err := db.QueryRow(`SELECT reply_to,thread_root FROM message WHERE id=?`, id).Scan(&reply, &root); err != nil || reply != nil || root != nil {
			t.Fatalf("ordinary message %s refs reply=%v root=%v: %v", id, reply, root, err)
		}
	}
	for _, row := range []struct{ table, column, id string }{{"agent", "home_room_id", "agt_167"}, {"inbox_item", "answer_message_id", "inb_regular"}, {"project_memory", "source_message_id", "mem_167"}} {
		var count int
		if err := db.QueryRow(`SELECT COUNT(*) FROM `+row.table+` WHERE id=? AND `+row.column+` IS NULL`, row.id).Scan(&count); err != nil {
			t.Fatal(err)
		}
		want := 1
		if row.table == "agent" {
			want = 0 // The agent keeps its ordinary home room.
		}
		if count != want {
			t.Fatalf("%s %s: null rows=%d, want %d", row.table, row.id, count, want)
		}
	}
	for _, table := range []string{"room_member", "room_read_cursor", "agent_room_seen"} {
		for _, tc := range []struct {
			room string
			want int
		}{{"rm_report", 0}, {"rm_regular", 1}} {
			var n int
			if err := db.QueryRow(`SELECT COUNT(*) FROM `+table+` WHERE room_id=?`, tc.room).Scan(&n); err != nil || n != tc.want {
				t.Fatalf("%s %s rows=%d: %v", table, tc.room, n, err)
			}
		}
	}
	var reactions int
	if err := db.QueryRow(`SELECT COUNT(*) FROM reaction WHERE message_id='msg_bug'`).Scan(&reactions); err != nil || reactions != 0 {
		t.Fatalf("report reactions=%d: %v", reactions, err)
	}
	var tableCount, violations int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='bug_report'`).Scan(&tableCount); err != nil || tableCount != 0 {
		t.Fatalf("report table=%d: %v", tableCount, err)
	}
	rows, err := db.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		violations++
	}
	rows.Close()
	if violations != 0 {
		t.Fatalf("foreign key violations=%d", violations)
	}
}

// All 167 tables are classified here. Adding a table requires a deliberate
// migration decision before a report-room deletion can run on a live DB.
var reportMigrationUnchangedTables = strings.Fields(`
agent agent_boundary_grant agent_context_clear agent_switch agent_worktree auth_session boundary_pending builtin_role_body_archive checkout cleanup_log command_job cost_reset_marker dispatch_switch_gate dispatcher_round global_memory global_setting harness_model harness_provider import_v1_choice imported_session inbox_item_seen knowledge_revision legacy_agent_role legacy_agent_session legacy_agent_session_history legacy_import_choice legacy_import_config legacy_import_map legacy_import_source legacy_room legacy_room_member machine machine_harness_activity machine_harness_setting machine_launcher machine_launcher_activity machine_pairing machine_project_scope machine_quiet_hours macro macro_default_seen membership message_no_counter message_reference_grant outbox pool_respawn project project_handbook project_handbook_revision project_machine_allowed project_machine_folder project_memory project_role_spawn_default prompt_override provider_account provider_limit provider_limit_retry quota_switcher_config quota_switcher_decision quota_switcher_state receipt request_key role role_body_extension role_spawn_cursor role_spawn_warning room_view_preference room_worktree room_worktree_instance schedule schedule_run scope_control_agent scope_control_failure seq_counter session session_context_delivery settings_project sound supervisor_instance switch_handoff switch_handoff_turn task_note team_flow_migration team_flow_migration_agent team_flow_migration_interrupt turn turn_note turn_room_read update_status_ack usage_limit usage_limit_day usage_record user user_emoji_usage user_invite user_preference user_quick_reaction
`)

var reportMigrationCountDeltas = map[string]int{
	"agent_room_seen":  -1,
	"attachment":       -1,
	"event":            -2,
	"inbox_item":       -2,
	"message":          -2,
	"note":             -2,
	"reaction":         -1,
	"room":             -1,
	"room_member":      -1,
	"room_read_cursor": -1,
	"schema_version":   1,
}

func reportMigrationTableCounts(t *testing.T, db interface {
	Query(string, ...any) (*sql.Rows, error)
	QueryRow(string, ...any) *sql.Row
}) map[string]int {
	t.Helper()
	rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	counts := make(map[string]int, len(tables))
	for _, name := range tables {
		var count int
		if err := db.QueryRow(`SELECT COUNT(*) FROM ` + name).Scan(&count); err != nil {
			t.Fatal(err)
		}
		counts[name] = count
	}
	return counts
}

func assertReportMigrationCounts(t *testing.T, before, after map[string]int) {
	t.Helper()
	known := map[string]bool{"bug_report": true}
	for _, table := range reportMigrationUnchangedTables {
		known[table] = true
	}
	for table := range reportMigrationCountDeltas {
		known[table] = true
	}
	for table, count := range before {
		if !known[table] {
			t.Errorf("unclassified table %s", table)
			continue
		}
		if table == "bug_report" {
			if _, ok := after[table]; ok {
				t.Errorf("bug_report table survived")
			}
			continue
		}
		want := count + reportMigrationCountDeltas[table]
		if after[table] != want {
			t.Errorf("%s count before=%d after=%d, want %d", table, count, after[table], want)
		}
	}
	for table := range after {
		if !known[table] {
			t.Errorf("new unclassified table %s", table)
		}
		if _, ok := before[table]; !ok {
			t.Errorf("new table %s", table)
		}
	}
}

func TestMigration167RehomesAgentFromReportChat(t *testing.T) {
	db := databaseAtVersion(t, filepath.Join(t.TempDir(), "from166-home.sqlite"), 166)
	defer db.Close()
	for _, statement := range []string{
		`INSERT INTO project(id,name,folder,created_at) VALUES ('p167','one','/tmp/m167','2026-01-01T00:00:00Z')`,
		`INSERT OR REPLACE INTO role(id,key,label,body,role_key) VALUES ('role_167','worker167','Worker','body','worker167')`,
		`INSERT OR REPLACE INTO machine(id,name,key_hash,approved,is_host,last_seen) VALUES ('mch_167','host','hash',1,1,'2026-01-01T00:00:00Z')`,
		`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('chk_167','p167','mch_167','/tmp/m167-checkout')`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at) VALUES ('agt_167','worker','p167','role_167','codex','native','test','test','mch_167','chk_167','hash','test','2026-01-01T00:00:00Z')`,
		`INSERT INTO room(id,project_id,depth,kind,dm_key,title,created_by,created_at) VALUES ('rm_report','p167',0,'dm','bugreport:a:b','old report','test','2026-01-01T00:00:00Z'),('rm_home','p167',0,'home',NULL,'project home','test','2026-01-01T00:00:00Z')`,
		`UPDATE agent SET home_room_id='rm_report' WHERE id='agt_167'`,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("seed %s: %v", statement, err)
		}
	}
	if err := migrateUpTo(context.Background(), db, 0); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM agent WHERE id='agt_167' AND home_room_id='rm_home'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("agent was not rehomed: %d %v", count, err)
	}
}

func TestMigration167RemovesReportTurnOwnedCrossRoomRows(t *testing.T) {
	ctx := context.Background()
	db := databaseAtVersion(t, filepath.Join(t.TempDir(), "from166-cross-room.sqlite"), 166)
	defer db.Close()
	for _, statement := range []string{
		`INSERT INTO project(id,name,folder,created_at) VALUES ('p167','one','/tmp/m167','2026-01-01T00:00:00Z')`,
		`INSERT OR REPLACE INTO role(id,key,label,body,role_key) VALUES ('role_167','worker167','Worker','body','worker167')`,
		`INSERT OR REPLACE INTO machine(id,name,key_hash,approved,is_host,last_seen) VALUES ('mch_167','host','hash',1,1,'2026-01-01T00:00:00Z')`,
		`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('chk_167','p167','mch_167','/tmp/m167-checkout')`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at)
		 VALUES ('agt_167','worker','p167','role_167','codex','native','test','test','mch_167','chk_167','hash','test','2026-01-01T00:00:00Z'),('agt_168','worker2','p167','role_167','codex','native','test','test','mch_167','chk_167','hash','test','2026-01-01T00:00:00Z')`,
		`INSERT INTO room(id,project_id,depth,kind,dm_key,title,created_by,created_at) VALUES ('rm_report','p167',0,'dm','bugreport:a:b','old report','test','2026-01-01T00:00:00Z'),('rm_regular','p167',0,'home',NULL,'ordinary','test','2026-01-01T00:00:00Z')`,
		`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES ('ses_167','agt_167',0,'fresh_with_history','2026-01-01T00:00:00Z')`,
		`INSERT INTO agent_switch(agent_id,room_id,tool,variant,model,provider,state,requested_at) VALUES ('agt_167','rm_report','codex','native','test','test','draining','2026-01-01T00:00:00Z'),('agt_168','rm_report','codex','native','test','test','starting','2026-01-01T00:00:00Z')`,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("seed %s: %v", statement, err)
		}
	}
	s := &Store{db: db, readDB: db}
	reportTurn, err := s.RecordTurn(ctx, Turn{AgentID: "agt_167", SessionID: "ses_167", RoomID: "rm_report", Attempt: 1, Mode: "normal", Exec: "running"})
	if err != nil {
		t.Fatal(err)
	}
	ordinaryTurn, err := s.RecordTurn(ctx, Turn{AgentID: "agt_167", SessionID: "ses_167", RoomID: "rm_regular", Attempt: 1, Mode: "normal", Exec: "exited"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RecordTurnRoomReads(ctx, reportTurn.ID, "rm_regular"); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordTurnRoomReads(ctx, ordinaryTurn.ID, "rm_report"); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.insertOutbox(nil, answerTurn{id: reportTurn.ID, agentID: "agt_167", roomID: "rm_report"}, AnswerInput{Digest: "report-turn-reply"}, 0,
			answer.Message{Room: "rm_regular", Body: "ordinary target"}, "proposed", "")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO usage_record(id,source_event_id,turn_id,agent_id,room_id,project_id,source,created_at)
		VALUES ('usg_167','evt_167',?,'agt_167','rm_regular','p167','measured','2026-01-01T00:00:00Z')`, reportTurn.ID); err != nil {
		t.Fatal(err)
	}
	before := reportMigrationFKViolations(t, db)
	if err := migrateUpTo(ctx, db, 0); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"agent_switch", "outbox", "turn_room_read", "usage_record"} {
		var count int
		if err := db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&count); err != nil || count != 0 {
			t.Fatalf("%s left %d rows: %v", table, count, err)
		}
	}
	var ordinaryTurns, agents int
	if err := db.QueryRow(`SELECT COUNT(*) FROM turn WHERE id=?`, ordinaryTurn.ID).Scan(&ordinaryTurns); err != nil || ordinaryTurns != 1 {
		t.Fatalf("ordinary turn count=%d: %v", ordinaryTurns, err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM agent WHERE id IN ('agt_167','agt_168') AND desired='active'`).Scan(&agents); err != nil || agents != 2 {
		t.Fatalf("agents changed with switches: %d %v", agents, err)
	}
	if after := reportMigrationFKViolations(t, db); after != before {
		t.Fatalf("foreign key violations before=%d after=%d", before, after)
	}
}

func reportMigrationFKViolations(t *testing.T, db *sql.DB) int {
	t.Helper()
	rows, err := db.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		count++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return count
}
